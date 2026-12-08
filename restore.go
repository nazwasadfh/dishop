package main

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"
)

const restoreUsage = `Usage: dishop restore [options] [FILE]

Restore a .hop file on this system. Without FILE the newest file in ~/hops
is used. Every step is shown and confirmed before anything changes; files
that get replaced are backed up first.

Options:
      --only LIST          restore only these sections (packages,dotfiles,system,secrets),
                           or "keyring" for just the saved keyring secrets
      --skip LIST          do not restore these sections
      --risky              also restore boot/package-manager files without asking
      --no-rewrite-home    keep paths of the old home directory as they are
      --keep-junk          restore leftovers too, without asking about each one
  -n, --dry-run            show what would be done without changing anything
  -y, --yes                accept the default answer to every question

The passphrase is read from the terminal or from DISHOP_PASSPHRASE.
`

type restoreCtx struct {
	m         *Manifest
	file      string
	pass      string
	p         *prompter
	dry, yes  bool
	risky     bool
	home      string
	user      string
	oldHome   string
	rewrite   bool
	homeRe    *regexp.Regexp
	backupDir string
	exe       string
	secretSet map[string]bool
	keepJunk  bool
	pkgPlan   *pkgPlan
	skipPkgs  map[string]bool
}

// restorePlan is what the user agreed to.
type restorePlan struct {
	packages  bool
	dotfiles  bool
	secrets   bool
	keyring   bool
	sysFiles  map[string]bool
	services  []string
	dm        string
	groups    []string
	shell     string
	timezone  string
	userUnits []string
	skipHome  []string // leftover home paths the user chose not to restore
}

func cmdRestore(args []string) error {
	var only, skip string
	var dry, yes, risky, noRewrite, keepJunk bool
	fset := flag.NewFlagSet("restore", flag.ContinueOnError)
	fset.Usage = func() { fmt.Fprint(os.Stderr, restoreUsage) }
	fset.StringVar(&only, "only", "", "")
	fset.StringVar(&skip, "skip", "", "")
	fset.BoolVar(&risky, "risky", false, "")
	fset.BoolVar(&noRewrite, "no-rewrite-home", false, "")
	fset.BoolVar(&keepJunk, "keep-junk", false, "")
	fset.BoolVar(&dry, "n", false, "")
	fset.BoolVar(&dry, "dry-run", false, "")
	fset.BoolVar(&yes, "y", false, "")
	fset.BoolVar(&yes, "yes", false, "")
	pos, err := parseArgs(fset, args)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(pos) > 1 {
		return errors.New("restore takes one file")
	}
	if os.Geteuid() == 0 {
		return errors.New("run dishop as your normal user; it uses sudo for the parts that need root")
	}
	if !yes && !dry && !term.IsTerminal(int(os.Stdin.Fd())) {
		return errors.New("standard input is not a terminal; use --yes to accept the defaults")
	}

	u, err := user.Current()
	if err != nil {
		return err
	}
	home := u.HomeDir
	if h := os.Getenv("HOME"); h != "" {
		home = h // lets "HOME=/tmp/x dishop restore" try a restore safely
	}

	file := ""
	if len(pos) == 1 {
		file = expandHome(pos[0], home)
	} else {
		if file, err = newestHop(filepath.Join(home, "hops")); err != nil {
			return err
		}
		info("using the newest snapshot: %s", file)
	}
	selected, err := selectSections(only, skip)
	if err != nil {
		return err
	}

	h, err := readHopHeader(file)
	if err != nil {
		return err
	}
	pass, err := passphraseFor(h)
	if err != nil {
		return err
	}
	m, err := readManifest(file, pass)
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}

	rc := &restoreCtx{
		m: m, file: file, pass: pass, p: newPrompter(yes || dry), dry: dry, yes: yes,
		risky: risky, keepJunk: keepJunk, skipPkgs: map[string]bool{}, home: home, user: u.Username, oldHome: m.Host.Home, exe: exe,
		backupDir: filepath.Join(home, ".local/share/dishop/backups", time.Now().Format("2006-01-02_15-04-05")),
		secretSet: map[string]bool{},
	}
	for _, f := range m.Home {
		if f.Secret {
			rc.secretSet[f.Path] = true
		}
	}
	rc.rewrite = !noRewrite && rc.oldHome != "" && rc.oldHome != home
	if rc.rewrite {
		rc.homeRe = mustHomeRe(rc.oldHome)
	}

	printOverview(file, h, m)
	want := func(s string) bool { return m.has(s) && selected[s] }

	// Ask everything first, then do the work, so the user can walk away.
	plan := &restorePlan{sysFiles: map[string]bool{}}
	if want(secPackages) && m.Packages != nil {
		rc.planPackages(plan)
	}
	if want(secSystem) && m.System != nil {
		rc.planSystem(plan, want(secSecrets))
	}
	if want(secDotfiles) || want(secSecrets) {
		rc.planHome(plan, want(secDotfiles), want(secSecrets))
	}
	if m.Keyring != nil && selected[restoreKeyring] {
		rc.planKeyring(plan)
	}
	if !keepJunk {
		rc.planJunk(plan)
	}
	if !plan.any() {
		fmt.Println("Nothing to do.")
		return nil
	}
	if !rc.p.ask(bold("Start restoring now?"), true, nil) {
		return errors.New("aborted")
	}

	if plan.packages {
		rc.applyPackages(m.Packages)
	}
	if err := rc.applyFiles(plan); err != nil {
		return err
	}
	if plan.keyring {
		rc.applyKeyring()
	}
	rc.applySettings(plan)

	step("Finished")
	if dry {
		info("%s", dim("dry run: nothing was changed"))
		return nil
	}
	if plan.dotfiles || plan.secrets {
		info("replaced home files were moved to %s", rc.backupDir)
	}
	if len(plan.sysFiles) > 0 {
		info("replaced system files were copied to %s/", systemBackupRoot)
	}
	info("reboot (or at least log out and back in) to load everything")
	if plan.secrets && rc.restoredKeyringFiles(plan) {
		info("keyrings unlock with the login password of the OLD system; if it differs, change the")
		info("keyring password (Seahorse / KWalletManager) so browsers can read their saved logins")
	}
	return nil
}

// mustHomeRe matches the old home directory as a whole path component, so
// /home/old is replaced but /home/oldish is not.
func mustHomeRe(oldHome string) *regexp.Regexp {
	return regexp.MustCompile(regexp.QuoteMeta(oldHome) + `([^A-Za-z0-9_.-]|$)`)
}

func (p *restorePlan) any() bool {
	return p.packages || p.dotfiles || p.secrets || p.keyring || len(p.sysFiles) > 0 || len(p.services) > 0 ||
		p.dm != "" || len(p.groups) > 0 || p.shell != "" || p.timezone != "" || len(p.userUnits) > 0
}

// restoreKeyring can be chosen with --only/--skip like a section. It belongs
// to the secrets section, but can be restored on its own: the keyring service
// only runs inside a desktop session, while files are best restored from a console.
const restoreKeyring = "keyring"

func selectSections(only, skip string) (map[string]bool, error) {
	sel := map[string]bool{}
	targets := append(slices.Clone(allSections), restoreKeyring)
	parse := func(list string) ([]string, error) {
		var res []string
		for _, s := range strings.Split(list, ",") {
			s = strings.TrimSpace(s)
			if s == "" {
				continue
			}
			if !contains(targets, s) {
				return nil, fmt.Errorf("unknown section %q (use %s)", s, strings.Join(targets, ", "))
			}
			res = append(res, s)
		}
		return res, nil
	}
	o, err := parse(only)
	if err != nil {
		return nil, err
	}
	if len(o) == 0 {
		o = targets
	}
	for _, s := range o {
		sel[s] = true
	}
	sk, err := parse(skip)
	if err != nil {
		return nil, err
	}
	for _, s := range sk {
		delete(sel, s)
		if s == secSecrets {
			delete(sel, restoreKeyring)
		}
	}
	return sel, nil
}

func newestHop(dir string) (string, error) {
	matches, _ := filepath.Glob(filepath.Join(dir, "*.hop"))
	if len(matches) == 0 {
		return "", fmt.Errorf("no .hop file given and none found in %s", dir)
	}
	var best string
	var bestTime time.Time
	for _, m := range matches {
		if st, err := os.Stat(m); err == nil && st.ModTime().After(bestTime) {
			best, bestTime = m, st.ModTime()
		}
	}
	return best, nil
}

func printOverview(file string, h Header, m *Manifest) {
	step("Snapshot %s", filepath.Base(file))
	desk := ""
	if m.Host.Desktop != "" {
		desk = ", " + m.Host.Desktop
	}
	info("made %s on %s@%s (%s%s) with dishop %s", m.Created.Local().Format("02 Jan 2006 15:04"),
		m.Host.User, m.Host.Hostname, m.Host.Distro, desk, m.Dishop)
	info("sections: %s; encrypted: %v", strings.Join(m.Sections, ", "), h.Encrypted)
	if p := m.Packages; p != nil {
		fp := 0
		if p.Flatpak != nil {
			fp = len(p.Flatpak.Apps)
		}
		ext := 0
		for _, e := range p.Editors {
			ext += len(e)
		}
		info("packages: %d repository, %d AUR/foreign, %d Flatpak, %d editor extensions",
			len(p.Native), len(p.Foreign), fp, ext)
	}
	if s := m.System; s != nil {
		info("system:   %s, %s, %s, shell %s, timezone %s", plural(len(s.Files), "file"),
			plural(len(s.Services), "service"), plural(len(s.Groups), "group"), orNone(s.Shell), orNone(s.Timezone))
	}
	var dot, sec int
	var size int64
	for _, f := range m.Home {
		if f.Type == "d" {
			continue
		}
		if f.Secret {
			sec++
		} else {
			dot++
		}
		size += f.Size
	}
	if len(m.Home) > 0 {
		info("home:     %d dotfiles, %d secret files, %s", dot, sec, humanSize(size))
	}
	if k := m.Keyring; k != nil {
		info("keyring:  %s from %s", plural(k.Items, "secret"), strings.Join(k.Collections, ", "))
	}
}

func (rc *restoreCtx) planPackages(plan *restorePlan) {
	step("Packages")
	pp := computePkgPlan(rc.m.Packages)
	rc.pkgPlan = pp
	ext := 0
	for _, e := range pp.editors {
		ext += len(e)
	}
	info("to install: %d from repositories, %d from the AUR, %d Flatpak apps, %d editor extensions",
		len(pp.repo), len(pp.aur), len(pp.flatpaks), ext)
	if len(pp.noRepos) > 0 {
		warn("repositories of the old system missing here: %s; their packages are taken from the AUR when possible",
			strings.Join(pp.noRepos, ", "))
	}
	if len(pp.skipped) > 0 {
		info("skipped, specific to the old distro or a custom kernel: %s", strings.Join(pp.skipped, " "))
	}
	if pp.empty() {
		info("everything is already installed")
		return
	}
	list := func() {
		show := func(title string, items []string) {
			if len(items) > 0 {
				fmt.Printf("   %s (%d):\n", bold(title), len(items))
				printWrapped(items)
			}
		}
		show("repositories", pp.repo)
		show("AUR", pp.aur)
		var fps []string
		for _, a := range pp.flatpaks {
			fps = append(fps, a.ID)
		}
		show("Flatpak", fps)
		for ed, e := range pp.editors {
			show(ed+" extensions", e)
		}
	}
	plan.packages = rc.p.ask("Install the missing packages?", true, list)
}

func (rc *restoreCtx) planSystem(plan *restorePlan, secrets bool) {
	s := rc.m.System
	step("System configuration")
	var safe, risky []FileEntry
	for _, f := range s.Files {
		if f.Secret && !secrets {
			continue
		}
		if f.Risky {
			risky = append(risky, f)
		} else {
			safe = append(safe, f)
		}
	}
	if len(safe) > 0 {
		list := func() {
			for _, f := range safe {
				mark := ""
				if f.Secret {
					mark = dim(" (secret)")
				}
				fmt.Printf("     /%s%s\n", f.Path, mark)
			}
		}
		if rc.p.ask(fmt.Sprintf("Restore %s to /etc? (replaced files are backed up)", plural(len(safe), "system file")), true, list) {
			for _, f := range safe {
				plan.sysFiles[f.Path] = true
			}
		}
	}
	if len(risky) > 0 {
		info("%s touch booting, login or the package manager and may not suit this distro:", plural(len(risky), "file"))
		for _, f := range risky {
			if rc.risky || rc.p.ask(fmt.Sprintf("  restore /%s?", f.Path), false, nil) {
				plan.sysFiles[f.Path] = true
			}
		}
	}

	enabled := toSet(wantedUnits("/etc/systemd/system"))
	var units []string
	for _, u := range s.Services {
		if !enabled[u] {
			units = append(units, u)
		}
	}
	if len(units) > 0 && rc.p.ask(fmt.Sprintf("Enable %s? (units missing on this system are skipped)", plural(len(units), "system service")), true,
		func() { printWrapped(units) }) {
		plan.services = units
	}

	if s.DisplayManager != "" {
		_, cur := enabledSystemUnits()
		switch {
		case cur == s.DisplayManager:
		case cur == "":
			if rc.p.ask(fmt.Sprintf("Enable the display manager %s?", s.DisplayManager), true, nil) {
				plan.dm = s.DisplayManager
			}
		default:
			if rc.p.ask(fmt.Sprintf("Switch the display manager from %s to %s?", cur, s.DisplayManager), false, nil) {
				plan.dm = s.DisplayManager
			}
		}
	}

	mine := toSet(userGroups())
	var groups []string
	for _, g := range s.Groups {
		if !mine[g] {
			groups = append(groups, g)
		}
	}
	if len(groups) > 0 && rc.p.ask(fmt.Sprintf("Add %s to the groups %s? (missing groups are skipped)", rc.user, strings.Join(groups, ", ")), true, nil) {
		plan.groups = groups
	}
	if s.Shell != "" && s.Shell != loginShell(rc.user) &&
		rc.p.ask(fmt.Sprintf("Change the login shell to %s?", s.Shell), true, nil) {
		plan.shell = s.Shell
	}
	if s.Timezone != "" && s.Timezone != currentTimezone() &&
		rc.p.ask(fmt.Sprintf("Set the timezone to %s?", s.Timezone), true, nil) {
		plan.timezone = s.Timezone
	}
	if len(s.UserServices) > 0 {
		plan.userUnits = s.UserServices // asked together with the dotfiles below
	}
}

// planJunk asks about every saved item that looks like a leftover. The
// default answer is to skip it.
func (rc *restoreCtx) planJunk(plan *restorePlan) {
	var items []JunkItem
	for _, j := range rc.m.Junk {
		switch j.Kind {
		case junkHome:
			if !plan.dotfiles && !plan.secrets {
				continue
			}
		case junkSystem:
			if !anyUnder(plan.sysFiles, j.Path) {
				continue
			}
		case junkPackage:
			if !plan.packages || rc.pkgPlan == nil || !(contains(rc.pkgPlan.repo, j.Path) || contains(rc.pkgPlan.aur, j.Path)) {
				continue
			}
		default:
			continue
		}
		items = append(items, j)
	}
	if len(items) == 0 {
		return
	}

	step("Probably unnecessary")
	info("%s look like leftovers. Answer y to restore one anyway;", plural(len(items), "saved item"))
	info("a = restore this and all remaining, s = skip this and all remaining.")
	var skipped int
	var skippedSize int64
	sticky := 0 // 1: keep all remaining, 2: skip all remaining
	for _, j := range items {
		keep := sticky == 1
		if sticky == 0 {
			keep, sticky = rc.p.askItem("  " + j.describe() + " restore?")
		}
		if keep {
			continue
		}
		skipped++
		skippedSize += j.Size
		switch j.Kind {
		case junkHome:
			plan.skipHome = append(plan.skipHome, j.Path)
		case junkSystem:
			for p := range plan.sysFiles {
				if within(p, j.Path) {
					delete(plan.sysFiles, p)
				}
			}
		case junkPackage:
			rc.skipPkgs[j.Path] = true
		}
	}
	info("skipping %s (%s)", plural(skipped, "leftover"), humanSize(skippedSize))
}

func underAny(rel string, dirs []string) bool {
	for _, d := range dirs {
		if within(rel, d) {
			return true
		}
	}
	return false
}

func anyUnder(set map[string]bool, dir string) bool {
	for p := range set {
		if within(p, dir) {
			return true
		}
	}
	return false
}

func (rc *restoreCtx) planHome(plan *restorePlan, dotfiles, secrets bool) {
	step("Home directory")
	type stat struct {
		files, conflicts int
		size             int64
	}
	var dot, sec stat
	units := map[string]int{}
	for _, f := range rc.m.Home {
		if f.Type == "d" {
			continue
		}
		st := &dot
		if f.Secret {
			st = &sec
		}
		st.files++
		st.size += f.Size
		units[unitOf(f.Path)]++
		if fi, err := os.Lstat(filepath.Join(rc.home, f.Path)); err == nil {
			if f.Type != "" || !fi.Mode().IsRegular() || fi.Size() != f.Size {
				st.conflicts++
			}
		}
	}
	listUnits := func() {
		var names []string
		for n := range units {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			fmt.Printf("     ~/%s %s\n", n, dim(fmt.Sprintf("(%d)", units[n])))
		}
	}
	if os.Getenv("WAYLAND_DISPLAY") != "" || os.Getenv("DISPLAY") != "" {
		warn("a desktop session is running; it may overwrite restored settings when you log out.")
		warn("For the best result run the restore from a text console (Ctrl+Alt+F3) and reboot afterwards.")
	}
	if dotfiles && dot.files > 0 {
		q := fmt.Sprintf("Restore %d dotfiles (%s) into %s?", dot.files, humanSize(dot.size), rc.home)
		if dot.conflicts > 0 {
			q += fmt.Sprintf(" (%d existing files that differ are moved to the backup folder)", dot.conflicts)
		}
		plan.dotfiles = rc.p.ask(q, true, listUnits)
	}
	if secrets && sec.files > 0 {
		plan.secrets = rc.p.ask(fmt.Sprintf("Restore %d secret files (SSH/GPG keys, keyrings, browser logins)?", sec.files), true, nil)
	}
	if (plan.dotfiles || plan.secrets) && rc.rewrite {
		rc.rewrite = rc.p.ask(fmt.Sprintf("Your home directory changed from %s to %s. Update this path inside restored text files?", rc.oldHome, rc.home), true, nil)
	}
	if !plan.dotfiles {
		plan.userUnits = nil // they live in ~/.config/systemd/user
	} else if len(plan.userUnits) > 0 && !rc.p.ask(fmt.Sprintf("Enable %s?", plural(len(plan.userUnits), "user service")), true,
		func() { printWrapped(plan.userUnits) }) {
		plan.userUnits = nil
	}
}

// applyFiles reads the archive once, restoring home files directly and
// staging system files for the root helper.
func (rc *restoreCtx) applyFiles(plan *restorePlan) error {
	needHome := plan.dotfiles || plan.secrets
	needSys := len(plan.sysFiles) > 0
	if !needHome && !needSys {
		return nil
	}
	step("Restoring files")
	if rc.dry {
		if needHome {
			info("%s", dim("would restore the selected files into "+rc.home))
		}
		if needSys {
			info("%s", dim(fmt.Sprintf("would restore %s via sudo", plural(len(plan.sysFiles), "system file"))))
		}
		return nil
	}

	r, err := openHop(rc.file, rc.pass)
	if err != nil {
		return err
	}
	defer r.Close()

	var stage string
	var staged []stagedEntry
	if needSys {
		if stage, err = os.MkdirTemp("", "dishop-stage-"); err != nil {
			return err
		}
		defer os.RemoveAll(stage)
	}

	type dirMode struct {
		path string
		mode fs.FileMode
	}
	var dirs []dirMode
	var restored, unchanged, failed int
	for {
		hdr, err := r.tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("reading archive: %w", err)
		}
		name := strings.TrimSuffix(hdr.Name, "/")
		switch {
		case strings.HasPrefix(name, "home/"):
			rel := strings.TrimPrefix(name, "home/")
			secret := rc.secretSet[rel]
			if underAny(rel, plan.skipHome) {
				continue
			}
			if (secret && !plan.secrets) || (!secret && !plan.dotfiles) {
				continue
			}
			changed, err := rc.restoreHomeEntry(hdr, r.tr, rel)
			switch {
			case err != nil:
				warn("~/%s: %v", rel, err)
				failed++
			case changed:
				restored++
			default:
				unchanged++
			}
			if hdr.Typeflag == tar.TypeDir && err == nil {
				dirs = append(dirs, dirMode{filepath.Join(rc.home, rel), hdr.FileInfo().Mode().Perm()})
			}
		case strings.HasPrefix(name, "system/"):
			rel := strings.TrimPrefix(name, "system/")
			if !plan.sysFiles[rel] || !systemRestoreAllowed(rel) {
				continue
			}
			e, err := rc.stageSystemEntry(stage, hdr, r.tr, rel)
			if err != nil {
				warn("/%s: %v", rel, err)
				continue
			}
			staged = append(staged, e)
		}
	}
	// Directory permissions last, so read-only directories do not block their contents.
	for i := len(dirs) - 1; i >= 0; i-- {
		os.Chmod(dirs[i].path, dirs[i].mode)
	}
	if needHome {
		info("home: %d files restored, %d already identical, %d failed", restored, unchanged, failed)
	}

	if len(staged) > 0 {
		data, err := json.Marshal(staged)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(stage, "plan.json"), data, 0o600); err != nil {
			return err
		}
		info("installing system files, sudo may ask for your password")
		if err := rc.sudo(rc.exe, helperApply, stage); err != nil {
			warn("restoring system files: %v", err)
		}
	}
	return nil
}

// restoreHomeEntry writes one archive entry below the home directory. It
// returns false when the file was already identical.
func (rc *restoreCtx) restoreHomeEntry(hdr *tar.Header, r io.Reader, rel string) (bool, error) {
	if !safeRel(rel) {
		return false, errors.New("unsafe path in archive")
	}
	target := filepath.Join(rc.home, rel)
	parent := filepath.Dir(target)
	if err := rc.checkInsideHome(parent); err != nil {
		return false, err
	}
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return false, err
	}
	cur, curErr := os.Lstat(target)
	exists := curErr == nil

	switch hdr.Typeflag {
	case tar.TypeDir:
		if exists {
			if cur.IsDir() {
				return false, nil
			}
			if st, err := os.Stat(target); err == nil && st.IsDir() {
				return false, nil // a symlink to a directory (dotfile manager): keep it
			}
			if err := rc.backup(target, rel); err != nil {
				return false, err
			}
		}
		return true, os.MkdirAll(target, 0o755)

	case tar.TypeSymlink:
		link := hdr.Linkname
		if rc.rewrite && (link == rc.oldHome || strings.HasPrefix(link, rc.oldHome+"/")) {
			link = rc.home + strings.TrimPrefix(link, rc.oldHome)
		}
		if exists {
			if cur.Mode()&fs.ModeSymlink != 0 {
				if l, _ := os.Readlink(target); l == link {
					return false, nil
				}
			}
			if err := rc.backup(target, rel); err != nil {
				return false, err
			}
		}
		return true, os.Symlink(link, target)

	case tar.TypeReg:
		const maxRewrite = 4 << 20
		var data []byte
		var src io.Reader = r
		if hdr.Size <= maxRewrite {
			b, err := io.ReadAll(r)
			if err != nil {
				return false, err
			}
			if rc.rewrite && bytes.IndexByte(b, 0) < 0 {
				b = rc.homeRe.ReplaceAll(b, []byte(strings.ReplaceAll(rc.home, "$", "$$")+"${1}"))
			}
			data = b
			if exists && cur.Mode().IsRegular() && cur.Size() == int64(len(b)) && cur.Mode().Perm() == hdr.FileInfo().Mode().Perm() {
				if old, err := os.ReadFile(target); err == nil && bytes.Equal(old, b) {
					return false, nil
				}
			}
			src = bytes.NewReader(data)
		}
		tmp, err := os.CreateTemp(parent, ".dishop-*")
		if err != nil {
			return false, err
		}
		defer os.Remove(tmp.Name())
		if _, err := io.Copy(tmp, src); err != nil {
			tmp.Close()
			return false, err
		}
		if err := tmp.Chmod(hdr.FileInfo().Mode().Perm()); err != nil {
			tmp.Close()
			return false, err
		}
		if err := tmp.Close(); err != nil {
			return false, err
		}
		// Big files were not compared in memory above; compare them on disk.
		if data == nil && exists && cur.Mode().IsRegular() && cur.Size() == hdr.Size &&
			cur.Mode().Perm() == hdr.FileInfo().Mode().Perm() && filesEqual(tmp.Name(), target) {
			return false, nil
		}
		if exists {
			if err := rc.backup(target, rel); err != nil {
				return false, err
			}
		}
		os.Chtimes(tmp.Name(), hdr.ModTime, hdr.ModTime)
		return true, os.Rename(tmp.Name(), target)
	}
	return false, nil
}

// filesEqual compares two files chunk by chunk.
func filesEqual(a, b string) bool {
	fa, err := os.Open(a)
	if err != nil {
		return false
	}
	defer fa.Close()
	fb, err := os.Open(b)
	if err != nil {
		return false
	}
	defer fb.Close()
	ba, bb := make([]byte, 256<<10), make([]byte, 256<<10)
	for {
		na, ea := io.ReadFull(fa, ba)
		nb, eb := io.ReadFull(fb, bb)
		if na != nb || !bytes.Equal(ba[:na], bb[:nb]) {
			return false
		}
		if ea != nil || eb != nil {
			return (ea == io.EOF || ea == io.ErrUnexpectedEOF) && (eb == io.EOF || eb == io.ErrUnexpectedEOF)
		}
	}
}

// checkInsideHome makes sure that dir, through any symlinks on the way,
// stays inside the home directory, so a crafted archive cannot write
// elsewhere by first restoring a symlink and then a file "below" it.
func (rc *restoreCtx) checkInsideHome(dir string) error {
	p := dir
	for {
		if _, err := os.Lstat(p); err == nil || p == rc.home || p == "/" {
			break
		}
		p = filepath.Dir(p)
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return err
	}
	homeReal, err := filepath.EvalSymlinks(rc.home)
	if err != nil {
		return err
	}
	if !within(real, homeReal) {
		return errors.New("parent directory leads outside the home directory")
	}
	return nil
}

// backup moves an existing path into the backup folder.
func (rc *restoreCtx) backup(target, rel string) error {
	dst := filepath.Join(rc.backupDir, rel)
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	err := os.Rename(target, dst)
	var errno syscall.Errno
	if errors.As(err, &errno) && errno == syscall.EXDEV {
		// Another filesystem: keep the old version next to the file instead.
		err = os.Rename(target, target+".dishop-bak")
	}
	return err
}

func (rc *restoreCtx) stageSystemEntry(stage string, hdr *tar.Header, r io.Reader, rel string) (stagedEntry, error) {
	e := stagedEntry{
		Path: rel, Mode: hdr.Mode, UID: hdr.Uid, GID: hdr.Gid, Uname: hdr.Uname, Gname: hdr.Gname,
	}
	switch hdr.Typeflag {
	case tar.TypeSymlink:
		e.Type, e.Link = 'l', hdr.Linkname
		return e, nil
	case tar.TypeReg:
		e.Type = 'f'
	default:
		return e, errors.New("unsupported file type")
	}
	dst := filepath.Join(stage, "root", rel)
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return e, err
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return e, err
	}
	if rc.rewrite && bytes.IndexByte(b, 0) < 0 {
		b = rc.homeRe.ReplaceAll(b, []byte(strings.ReplaceAll(rc.home, "$", "$$")+"${1}"))
	}
	return e, os.WriteFile(dst, b, 0o600)
}

// applySettings enables services and applies groups, shell and timezone.
// Units and groups are checked only now, because the packages installed
// above may have added them.
func (rc *restoreCtx) applySettings(plan *restorePlan) {
	if len(plan.services) == 0 && plan.dm == "" && len(plan.groups) == 0 && plan.shell == "" &&
		plan.timezone == "" && len(plan.userUnits) == 0 {
		return
	}
	step("Applying system settings")

	if len(plan.services) > 0 || plan.dm != "" {
		known := unitFiles(false)
		ok, missing := splitUnits(plan.services, known)
		if len(ok) > 0 {
			if err := rc.sudo(append([]string{"systemctl", "enable"}, ok...)...); err != nil {
				for _, u := range ok {
					if rc.sudo("systemctl", "enable", u) != nil {
						missing = append(missing, u)
					}
				}
			}
		}
		if len(missing) > 0 {
			warn("services not enabled (not installed here): %s", strings.Join(missing, " "))
		}
		if plan.dm != "" {
			if known[plan.dm] {
				if err := rc.sudo("systemctl", "enable", "-f", plan.dm); err != nil {
					warn("enabling %s failed: %v", plan.dm, err)
				}
			} else {
				warn("display manager %s is not installed", plan.dm)
			}
		}
	}

	if len(plan.groups) > 0 {
		var ok, missing []string
		for _, g := range plan.groups {
			if _, err := user.LookupGroup(g); err == nil {
				ok = append(ok, g)
			} else {
				missing = append(missing, g)
			}
		}
		if len(ok) > 0 {
			if err := rc.sudo("usermod", "-aG", strings.Join(ok, ","), rc.user); err != nil {
				warn("adding groups failed: %v", err)
			}
		}
		if len(missing) > 0 {
			warn("groups that do not exist here: %s", strings.Join(missing, " "))
		}
	}

	if plan.shell != "" {
		shells, _ := os.ReadFile("/etc/shells")
		if _, err := os.Stat(plan.shell); err != nil && !rc.dry {
			warn("shell %s is not installed; login shell left unchanged", plan.shell)
		} else if !contains(lines(string(shells)), plan.shell) && !rc.dry {
			warn("%s is not listed in /etc/shells; login shell left unchanged", plan.shell)
		} else if err := rc.sudo("chsh", "-s", plan.shell, rc.user); err != nil {
			warn("changing the shell failed: %v", err)
		}
	}

	if plan.timezone != "" {
		if err := rc.sudo("timedatectl", "set-timezone", plan.timezone); err != nil {
			warn("setting the timezone failed: %v", err)
		}
	}

	if len(plan.userUnits) > 0 {
		rc.run("systemctl", "--user", "daemon-reload")
		ok, missing := splitUnits(plan.userUnits, unitFiles(true))
		if len(ok) > 0 {
			if err := rc.run(append([]string{"systemctl", "--user", "enable"}, ok...)...); err != nil {
				warn("enabling user services failed: %v", err)
			}
		}
		if len(missing) > 0 {
			warn("user services not enabled (not installed here): %s", strings.Join(missing, " "))
		}
	}
}

// unitFiles lists the unit files systemd knows about.
func unitFiles(userMode bool) map[string]bool {
	args := []string{"list-unit-files", "--no-legend", "--no-pager"}
	if userMode {
		args = append([]string{"--user"}, args...)
	}
	set := map[string]bool{}
	for _, l := range lines(outputLoose("systemctl", args...)) {
		if f := strings.Fields(l); len(f) > 0 {
			set[f[0]] = true
		}
	}
	return set
}

// splitUnits separates units that exist from those that do not. An
// instance such as getty@tty2.service exists when its template does.
func splitUnits(units []string, known map[string]bool) (ok, missing []string) {
	for _, u := range units {
		name := u
		if at := strings.Index(u, "@"); at >= 0 {
			if dot := strings.LastIndex(u, "."); dot > at {
				name = u[:at+1] + u[dot:]
			}
		}
		if known[u] || known[name] {
			ok = append(ok, u)
		} else {
			missing = append(missing, u)
		}
	}
	return ok, missing
}

// run executes a command with the terminal attached, or only prints it in a dry run.
func (rc *restoreCtx) run(args ...string) error {
	if rc.dry {
		info("%s", dim("would run: "+shellJoin(args)))
		return nil
	}
	fmt.Println(dim("   $ " + shellJoin(args)))
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

func (rc *restoreCtx) sudo(args ...string) error {
	return rc.run(append([]string{"sudo"}, args...)...)
}

func (rc *restoreCtx) planKeyring(plan *restorePlan) {
	step("Keyring")
	k := rc.m.Keyring
	info("%s saved from %s: browser password keys, app logins and tokens",
		plural(k.Items, "secret"), strings.Join(k.Collections, ", "))
	if !secretServiceAvailable() {
		warn("no keyring service runs here (a text console has none); after logging in to")
		warn("the desktop, add the secrets with: dishop restore --only keyring %s", shellJoin([]string{rc.file}))
		return
	}
	plan.keyring = rc.p.ask(fmt.Sprintf("Add %s to the keyring of this system? (existing entries for the same apps are replaced)",
		plural(k.Items, "secret")), true, nil)
}

func (rc *restoreCtx) applyKeyring() {
	step("Restoring the keyring")
	if rc.dry {
		info("%s", dim(fmt.Sprintf("would add %s to the keyring", plural(rc.m.Keyring.Items, "secret"))))
		return
	}
	d, err := readKeyringDump(rc.file, rc.pass)
	if err != nil {
		warn("keyring: %v", err)
		return
	}
	info("the keyring may ask for your password")
	added, failed, err := importKeyring(d)
	if err != nil {
		warn("keyring: %v", err)
		return
	}
	info("keyring: %d secrets added, %d failed", added, failed)
}

// restoredKeyringFiles reports whether encrypted keyring files were restored,
// which unlock only with the old login password.
func (rc *restoreCtx) restoredKeyringFiles(plan *restorePlan) bool {
	for _, f := range rc.m.Home {
		if f.Secret && f.Type == "" && !underAny(f.Path, plan.skipHome) &&
			(within(f.Path, ".local/share/keyrings") || within(f.Path, ".local/share/kwalletd")) {
			return true
		}
	}
	return false
}
