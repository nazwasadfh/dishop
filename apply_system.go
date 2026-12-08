package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// systemBackupRoot holds the originals of system files replaced by restore.
const systemBackupRoot = "/var/lib/dishop/backups"

// helperApplySystem runs as root. It copies the staged system files to
// their places, keeping a copy of every file it replaces, and runs the
// follow-up commands some files need (locale-gen, daemon-reload).
func helperApplySystem(args []string) error {
	if os.Geteuid() != 0 {
		return errNotRoot
	}
	if len(args) != 1 {
		return fmt.Errorf("usage: dishop %s STAGING_DIR", helperApply)
	}
	stage := args[0]
	data, err := os.ReadFile(filepath.Join(stage, "plan.json"))
	if err != nil {
		return err
	}
	var entries []stagedEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return err
	}

	backupDir := filepath.Join(systemBackupRoot, time.Now().Format("2006-01-02_15-04-05"))
	var restored, unchanged, failed, backedUp int
	touched := map[string]bool{}
	for _, e := range entries {
		if !systemRestoreAllowed(e.Path) {
			warn("refusing to write /%s", e.Path)
			failed++
			continue
		}
		target := "/" + e.Path
		src := filepath.Join(stage, "root", e.Path)
		changed, didBackup, err := applySystemEntry(e, src, target, filepath.Join(backupDir, e.Path))
		if didBackup {
			backedUp++
		}
		switch {
		case err != nil:
			warn("%s: %v", target, err)
			failed++
		case changed:
			restored++
			touched[e.Path] = true
		default:
			unchanged++
		}
	}

	info("%d system files restored, %d already identical, %d failed", restored, unchanged, failed)
	if backedUp > 0 {
		info("originals of replaced files: %s", backupDir)
	}

	// Follow-up commands for files that are only read through a generator or daemon.
	var reloadSystemd, reloadUdev bool
	for p := range touched {
		reloadSystemd = reloadSystemd || strings.HasPrefix(p, "etc/systemd/")
		reloadUdev = reloadUdev || strings.HasPrefix(p, "etc/udev/")
	}
	if touched["etc/locale.gen"] {
		runLogged("locale-gen")
	}
	if reloadSystemd {
		runLogged("systemctl", "daemon-reload")
	}
	if reloadUdev {
		runLogged("udevadm", "control", "--reload")
	}
	if failed > 0 {
		return fmt.Errorf("%d system files could not be restored", failed)
	}
	return nil
}

// applySystemEntry puts one file in place. It reports whether the target
// changed and whether the previous version was backed up.
func applySystemEntry(e stagedEntry, src, target, backup string) (changed, backedUp bool, err error) {
	uid, gid := resolveOwner(e)
	cur, curErr := os.Lstat(target)
	exists := curErr == nil

	switch e.Type {
	case 'l':
		if exists && cur.Mode()&fs.ModeSymlink != 0 {
			if l, _ := os.Readlink(target); l == e.Link {
				return false, false, nil
			}
		}
		if exists {
			if cur.IsDir() {
				return false, false, fmt.Errorf("a directory is in the way")
			}
			if err := backupSystemFile(target, backup); err != nil {
				return false, false, err
			}
			backedUp = true
			if err := os.Remove(target); err != nil {
				return false, backedUp, err
			}
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return false, backedUp, err
		}
		if err := os.Symlink(e.Link, target); err != nil {
			return false, backedUp, err
		}
		return true, backedUp, os.Lchown(target, uid, gid)

	default:
		mode := fs.FileMode(e.Mode).Perm() | fs.FileMode(e.Mode)&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky)
		if exists && cur.Mode().IsRegular() && sameContent(src, target) &&
			cur.Mode().Perm() == mode.Perm() {
			return false, false, nil
		}
		if exists {
			if cur.IsDir() {
				return false, false, fmt.Errorf("a directory is in the way")
			}
			if err := backupSystemFile(target, backup); err != nil {
				return false, false, err
			}
			backedUp = true
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return false, backedUp, err
		}
		if err := installFile(src, target, os.FileMode(e.Mode).Perm(), uid, gid); err != nil {
			return false, backedUp, err
		}
		return true, backedUp, nil
	}
}

func resolveOwner(e stagedEntry) (int, int) {
	uid, gid := e.UID, e.GID
	if e.Uname != "" {
		if u, err := user.Lookup(e.Uname); err == nil {
			uid, _ = strconv.Atoi(u.Uid)
		}
	}
	if e.Gname != "" {
		if g, err := user.LookupGroup(e.Gname); err == nil {
			gid, _ = strconv.Atoi(g.Gid)
		}
	}
	return uid, gid
}

// installFile writes src to target atomically (temp file + rename).
func installFile(src, target string, perm fs.FileMode, uid, gid int) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Dir(target), ".dishop-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := io.Copy(tmp, in); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chown(tmp.Name(), uid, gid); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), perm); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), target)
}

// backupSystemFile copies target (a file or symlink) to backup.
func backupSystemFile(target, backup string) error {
	if err := os.MkdirAll(filepath.Dir(backup), 0o700); err != nil {
		return err
	}
	fi, err := os.Lstat(target)
	if err != nil {
		return err
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		l, err := os.Readlink(target)
		if err != nil {
			return err
		}
		return os.Symlink(l, backup)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		return err
	}
	return os.WriteFile(backup, data, fi.Mode().Perm())
}

// sameContent compares two small files byte by byte.
func sameContent(a, b string) bool {
	fa, err1 := os.Stat(a)
	fb, err2 := os.Stat(b)
	if err1 != nil || err2 != nil || fa.Size() != fb.Size() || fa.Size() > 64<<20 {
		return false
	}
	da, err1 := os.ReadFile(a)
	db, err2 := os.ReadFile(b)
	return err1 == nil && err2 == nil && bytes.Equal(da, db)
}

func runLogged(name string, args ...string) {
	info("running %s", shellJoin(append([]string{name}, args...)))
	cmd := exec.Command(name, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		warn("%s failed: %v", name, err)
	}
}
