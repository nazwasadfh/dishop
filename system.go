package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Hidden subcommands. dishop runs itself through sudo for the parts that
// need root, so it asks for the password at most once per phase.
const (
	helperCollect = "__collect-system"
	helperApply   = "__apply-system"
)

// maxSystemFile skips unusually big files in /etc (generated databases).
const maxSystemFile = 16 << 20

type systemOptions struct {
	secrets  bool
	extras   []string // extra absolute paths to save (from --include /etc/...)
	excludes []string // extra exclude patterns, relative to /
	noSudo   bool
	home     string
	user     string
}

// collectSystem saves changed and added files in /etc plus the system
// settings (services, groups, shell, timezone). The files are read by a
// helper that runs as root when sudo is available; the returned bytes are
// a tar archive of them.
func collectSystem(o systemOptions) (*SystemInfo, []byte, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, nil, err
	}
	args := []string{helperCollect}
	if !o.secrets {
		args = append(args, "--no-secrets")
	}
	for _, e := range o.extras {
		args = append(args, "--extra", e)
	}
	for _, e := range o.excludes {
		args = append(args, "--exclude", e)
	}

	var out bytes.Buffer
	ran := false
	if !o.noSudo && os.Geteuid() != 0 && have("sudo") {
		info("reading /etc needs root, sudo may ask for your password")
		cmd := exec.Command("sudo", append([]string{"--", exe}, args...)...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, &out, os.Stderr
		if err := cmd.Run(); err != nil {
			warn("sudo failed (%v); saving only the system files readable without root", err)
			out.Reset()
		} else {
			ran = true
		}
	}
	if !ran {
		cmd := exec.Command(exe, args...)
		cmd.Stdout, cmd.Stderr = &out, os.Stderr
		if err := cmd.Run(); err != nil {
			return nil, nil, fmt.Errorf("collecting system files: %w", err)
		}
	}

	si := &SystemInfo{}
	tr := tar.NewReader(bytes.NewReader(out.Bytes()))
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("reading system files: %w", err)
		}
		si.Files = append(si.Files, systemEntry(hdr))
	}
	si.Services, si.DisplayManager = enabledSystemUnits()
	si.UserServices = enabledUserUnits(o.home)
	si.Groups = userGroups()
	si.Shell = loginShell(o.user)
	si.Timezone = currentTimezone()
	return si, out.Bytes(), nil
}

func systemEntry(hdr *tar.Header) FileEntry {
	e := FileEntry{Path: strings.TrimSuffix(hdr.Name, "/"), Size: hdr.Size}
	switch hdr.Typeflag {
	case tar.TypeSymlink:
		e.Type = "l"
	case tar.TypeDir:
		e.Type = "d"
	}
	e.Secret = systemSecretRules.matchSelfOrParent(e.Path)
	e.Risky = systemRiskyRules.matchSelfOrParent(e.Path)
	return e
}

// helperCollectSystem runs (usually as root) and writes a tar archive of the
// system files worth saving to stdout. Warnings go to stderr.
func helperCollectSystem(args []string) error {
	fset := flag.NewFlagSet(helperCollect, flag.ContinueOnError)
	noSecrets := fset.Bool("no-secrets", false, "")
	var extras, excludes stringList
	fset.Var(&extras, "extra", "")
	fset.Var(&excludes, "exclude", "")
	if err := fset.Parse(args); err != nil {
		return err
	}

	excl := newRules(systemExcludes, excludes)
	paths := systemCandidates(extras, excl)

	bw := bufio.NewWriterSize(os.Stdout, 1<<20)
	tw := tar.NewWriter(bw)
	names := newOwnerNames()
	for _, p := range paths {
		rel := strings.TrimPrefix(p, "/")
		if *noSecrets && systemSecretRules.matchSelfOrParent(rel) {
			continue
		}
		if err := writeSystemFile(tw, p, rel, names); err != nil {
			warn("skipping %s: %v", p, err)
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return bw.Flush()
}

// systemCandidates lists files in /etc that differ from what packages
// installed: modified package config files and files no package owns.
func systemCandidates(extras []string, excl *rules) []string {
	set := map[string]bool{}

	// Package config files ("backup" files) that were edited.
	qii, err := output("pacman", "-Qii")
	if err != nil {
		warn("pacman -Qii: %v", err)
	}
	for _, l := range strings.Split(qii, "\n") {
		l = strings.TrimSpace(l)
		if !strings.HasSuffix(l, "[modified]") {
			continue
		}
		l = strings.TrimSpace(strings.TrimSuffix(l, "[modified]"))
		if i := strings.Index(l, "/etc/"); i >= 0 {
			set[l[i:]] = true
		}
	}

	// Files in /etc that no package owns: written by the user or by tools.
	owned := map[string]bool{}
	for _, p := range lines(outputLoose("pacman", "-Qlq")) {
		if strings.HasPrefix(p, "/etc/") {
			owned[strings.TrimSuffix(p, "/")] = true
		}
	}
	addTree := func(root string, onlyUnowned bool) {
		filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if d != nil && d.IsDir() && p != root {
					return fs.SkipDir
				}
				return nil
			}
			rel := strings.TrimPrefix(p, "/")
			if excl.matchSelfOrParent(rel) {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			t := d.Type()
			isLink := t&fs.ModeSymlink != 0
			if !t.IsRegular() && !isLink {
				return nil
			}
			// Symlinks in systemd directories are enabled units; they are
			// restored with "systemctl enable" instead.
			if isLink && strings.HasPrefix(rel, "etc/systemd/") {
				return nil
			}
			if onlyUnowned && owned[p] {
				return nil
			}
			set[p] = true
			return nil
		})
	}
	addTree("/etc", true)
	for _, d := range systemExtraDirs {
		addTree(d, false)
	}
	for _, e := range extras {
		addTree(e, false)
	}

	var res []string
	for p := range set {
		if !excl.matchSelfOrParent(strings.TrimPrefix(p, "/")) {
			res = append(res, p)
		}
	}
	sort.Strings(res)
	return res
}

func writeSystemFile(tw *tar.Writer, p, rel string, names *ownerNames) error {
	fi, err := os.Lstat(p)
	if err != nil {
		return err
	}
	var link string
	var f *os.File
	switch {
	case fi.Mode()&fs.ModeSymlink != 0:
		if link, err = os.Readlink(p); err != nil {
			return err
		}
	case fi.Mode().IsRegular():
		if fi.Size() > maxSystemFile {
			return fmt.Errorf("larger than %s", humanSize(maxSystemFile))
		}
		if f, err = os.Open(p); err != nil {
			return err
		}
		defer f.Close()
	default:
		return nil
	}
	hdr, err := tar.FileInfoHeader(fi, link)
	if err != nil {
		return err
	}
	hdr.Name = rel
	hdr.Uname, hdr.Gname = names.user(hdr.Uid), names.group(hdr.Gid)
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	if f != nil {
		return copyExact(tw, f, hdr.Size)
	}
	return nil
}

// copyExact copies exactly size bytes. A file that shrank while being read
// is padded with zeros so the archive stays valid; one that grew is cut.
func copyExact(dst io.Writer, src io.Reader, size int64) error {
	n, err := io.CopyN(dst, src, size)
	if err != nil && err != io.EOF {
		return err
	}
	if n < size {
		_, err = io.CopyN(dst, zeroReader{}, size-n)
		return err
	}
	return nil
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// ownerNames caches uid/gid to name lookups.
type ownerNames struct {
	users, groups map[int]string
}

func newOwnerNames() *ownerNames {
	return &ownerNames{users: map[int]string{}, groups: map[int]string{}}
}

func (o *ownerNames) user(id int) string {
	if n, ok := o.users[id]; ok {
		return n
	}
	n := ""
	if u, err := user.LookupId(strconv.Itoa(id)); err == nil {
		n = u.Username
	}
	o.users[id] = n
	return n
}

func (o *ownerNames) group(id int) string {
	if n, ok := o.groups[id]; ok {
		return n
	}
	n := ""
	if g, err := user.LookupGroupId(strconv.Itoa(id)); err == nil {
		n = g.Name
	}
	o.groups[id] = n
	return n
}

// enabledSystemUnits reads the units enabled in /etc/systemd/system. Reading
// the .wants symlinks (instead of list-unit-files) keeps template instances
// such as getty@tty2.service.
func enabledSystemUnits() (units []string, dm string) {
	units = wantedUnits("/etc/systemd/system")
	if t, err := os.Readlink("/etc/systemd/system/display-manager.service"); err == nil {
		dm = filepath.Base(t)
	}
	var res []string
	for _, u := range units {
		if u != dm {
			res = append(res, u)
		}
	}
	return res, dm
}

func enabledUserUnits(home string) []string {
	return wantedUnits(filepath.Join(home, ".config/systemd/user"))
}

func wantedUnits(dir string) []string {
	set := map[string]bool{}
	for _, suffix := range []string{"*.wants", "*.requires", "*.upholds"} {
		dirs, _ := filepath.Glob(filepath.Join(dir, suffix))
		for _, d := range dirs {
			entries, _ := os.ReadDir(d)
			for _, e := range entries {
				set[e.Name()] = true
			}
		}
	}
	res := make([]string, 0, len(set))
	for u := range set {
		res = append(res, u)
	}
	sort.Strings(res)
	return res
}

// userGroups returns the supplementary groups of the current user.
func userGroups() []string {
	primary := strings.TrimSpace(outputLoose("id", "-gn"))
	var res []string
	for _, g := range strings.Fields(outputLoose("id", "-Gn")) {
		if g != primary {
			res = append(res, g)
		}
	}
	return res
}

func loginShell(name string) string {
	fields := strings.Split(strings.TrimSpace(outputLoose("getent", "passwd", name)), ":")
	if len(fields) >= 7 {
		return fields[6]
	}
	return ""
}

func currentTimezone() string {
	t, err := os.Readlink("/etc/localtime")
	if err != nil {
		return ""
	}
	if _, tz, ok := strings.Cut(t, "zoneinfo/"); ok {
		return tz
	}
	return ""
}

// stagedEntry describes one system file prepared for the root helper.
type stagedEntry struct {
	Path  string `json:"path"` // relative to /
	Type  byte   `json:"type"`
	Mode  int64  `json:"mode"`
	UID   int    `json:"uid"`
	GID   int    `json:"gid"`
	Uname string `json:"uname"`
	Gname string `json:"gname"`
	Link  string `json:"link,omitempty"`
}

// systemRestoreAllowed limits where the root helper may write.
func systemRestoreAllowed(rel string) bool {
	return safeRel(rel) && (strings.HasPrefix(rel, "etc/") || strings.HasPrefix(rel, "var/lib/"))
}

var errNotRoot = errors.New("this helper must run as root")
