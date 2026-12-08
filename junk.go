package main

// Leftover detection ("anti-junk"). While saving, dishop marks things that
// are probably not needed anymore: configuration of apps that are no longer
// installed, backup copies, orphaned /etc folders and unused packages. They
// are still saved, but restore asks about each of them and skips them by
// default.

import (
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Kinds of JunkItem.
const (
	junkHome    = "home"
	junkSystem  = "system"
	junkPackage = "package"
)

// JunkItem is a saved item that is probably unnecessary.
type JunkItem struct {
	Kind   string    `json:"kind"`
	Path   string    `json:"path"` // home path, system path (relative to /) or package name
	Size   int64     `json:"size,omitempty"`
	Files  int       `json:"files,omitempty"`
	Reason string    `json:"reason"`
	Last   time.Time `json:"last,omitzero"` // last modification or use
}

// unusedAfter is how long a package's programs must be unused to be marked.
const unusedAfter = 180 * 24 * time.Hour

// backupNames are names of backup and temporary copies.
var backupNames = []string{
	"*.bak", "*.old", "*.orig", "*.rej", "*~", "*.tmp", ".#*", "#*#", "*.save",
	"*.backup", "*.dishop-bak", "*.pacnew", "*.pacsave",
}

func isBackupName(name string) bool {
	for _, p := range backupNames {
		if ok, _ := path.Match(p, name); ok {
			return true
		}
	}
	return false
}

// genericHome are home paths that belong to the desktop or the shell rather
// than to one app, so "no app matches the name" says nothing about them.
var genericHome = newRules([]string{
	".config", ".local", ".local/share", ".local/state", ".var", ".var/app",
	".config/autostart", ".config/environment.d", ".config/user-dirs.*", ".config/mimeapps.list",
	".config/menus", ".config/gtk-*", ".config/Trolltech.conf", ".config/QtProject.conf",
	".config/xsettingsd", ".config/kdedefaults", ".config/k*rc", ".config/plasma*",
	".config/*-mimeapps.list", ".config/kdeglobals", ".config/QtProject", ".config/gtkrc*", ".config/monitors.xml", ".config/dishop", ".config/systemd",
	".config/session", ".config/xdg-desktop-portal*", ".config/qt5ct", ".config/qt6ct",
	".local/share/applications", ".local/share/mime", ".local/share/sounds",
	".local/share/recently-used.xbel", ".local/share/user-places.xbel*",
	".local/share/desktop-directories", ".local/share/xorg", ".local/share/kxmlgui5",
	".local/share/plasma*", ".local/share/color-schemes", ".local/share/wallpapers",
	".local/share/backgrounds", ".local/share/aurorae", ".local/share/icons",
	".local/share/themes", ".local/share/fonts", ".local/share/keyrings",
	".profile", ".bash_profile", ".bash_logout", ".Xresources", ".Xdefaults", ".xprofile",
	".xinitrc", ".xsession", ".xsessionrc", ".face", ".face.icon", ".directory", ".gtkrc-2.0",
	".dmrc", ".inputrc", ".selected_editor", ".hushlogin", ".icons", ".themes", ".fonts",
	".mozilla", ".pki", ".ssh", ".gnupg", ".netrc", ".histfile", ".editorconfig",
	".*history", ".*_history", ".*hst", ".shell.pre-oh-my-zsh", ".aliases", ".env", ".envrc",
})

// genericEtc are /etc entries used by the base system.
var genericEtc = toSet([]string{
	"vconsole.conf", "locale.conf", "locale.gen", "environment", "hosts", "sysctl.conf",
	"sysctl.d", "modules-load.d", "modprobe.d", "udev", "X11", "xdg", "profile.d", "systemd",
	"tmpfiles.d", "sudoers.d", "default", "conf.d", "security", "pam.d", "ssl", "fonts",
	"skel", "binfmt.d", "motd", "issue", "timezone", "environment.d", "polkit-1", "dbus-1",
	"pacman.d", "kernel", "cmdline.d", "mkinitcpio.conf.d", "dracut.conf.d", "sysusers.d",
	"credstore", "credstore.encrypted", "machine-info", "profile", "zsh", "bash.bashrc",
})

// essentialPackages are never called unused: they are needed even when
// their programs are rarely run (boot loaders, file system tools, ...).
var essentialPackages = newRules([]string{
	"base", "base-devel", "linux*", "*-firmware", "*-ucode", "grub", "efibootmgr", "refind",
	"limine", "mkinitcpio", "dracut", "booster", "sudo", "doas", "opendoas", "networkmanager",
	"iwd", "dhcpcd", "pacman*", "btrfs-progs", "e2fsprogs", "dosfstools", "xfsprogs",
	"f2fs-tools", "ntfs-3g", "exfatprogs", "cryptsetup", "lvm2", "mdadm", "os-prober",
	"sbctl", "snapper", "timeshift", "man-db", "man-pages", "git", "*-keyring", "paru*", "yay*",
	"flatpak", "plymouth", "zram-generator", "fwupd",
})

// appIndex holds the names of everything installed: packages, programs,
// desktop entries and Flatpak apps, normalized to lowercase letters and digits.
type appIndex struct {
	names    []string
	set      map[string]bool
	flatpaks map[string]bool
}

func buildAppIndex(home string) *appIndex {
	ix := &appIndex{set: map[string]bool{}, flatpaks: map[string]bool{}}
	add := func(name string) {
		for _, n := range nameVariants(name) {
			if len(n) >= 3 && !ix.set[n] {
				ix.set[n] = true
				ix.names = append(ix.names, n)
			}
		}
	}
	for _, p := range lines(outputLoose("pacman", "-Qq")) {
		add(p)
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			add(e.Name())
		}
	}
	for _, dir := range []string{"/usr/share/applications", filepath.Join(home, ".local/share/applications"),
		"/var/lib/flatpak/exports/share/applications", filepath.Join(home, ".local/share/flatpak/exports/share/applications")} {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			add(strings.TrimSuffix(e.Name(), ".desktop"))
		}
	}
	if have("flatpak") {
		for _, id := range lines(outputLoose("flatpak", "list", "--columns=application")) {
			ix.flatpaks[id] = true
			add(id)
		}
	}
	return ix
}

// normName keeps only lowercase letters and digits.
func normName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// nameVariants returns the normalized name and, for reverse-DNS names such
// as com.github.wwmm.easyeffects, its longer parts.
func nameVariants(name string) []string {
	name = strings.TrimPrefix(name, ".")
	res := []string{normName(name)}
	if strings.Count(name, ".") >= 2 {
		for _, part := range strings.Split(name, ".") {
			if len(part) >= 4 {
				res = append(res, normName(part))
			}
		}
	}
	return res
}

// matches reports whether name plausibly belongs to something installed.
// It errs on the side of "yes": a missed leftover costs little, while
// calling a needed folder junk would be annoying.
func (ix *appIndex) matches(name string) bool {
	name = strings.TrimPrefix(name, ".")
	if ext := filepath.Ext(name); len(ext) >= 2 && len(ext) <= 6 && strings.Count(name, ".") == 1 {
		name = strings.TrimSuffix(name, ext) // foo.conf -> foo
	}
	for _, n := range nameVariants(name) {
		if len(n) < 3 || ix.set[n] {
			return true
		}
		for _, c := range ix.names {
			switch {
			case len(c) == 3 && strings.HasPrefix(n, c):
				return true
			case len(c) >= 4 && (strings.Contains(n, c) || (len(n) >= 4 && strings.Contains(c, n))):
				return true
			case commonPrefix(n, c) >= 5:
				return true
			}
		}
	}
	return false
}

func commonPrefix(a, b string) int {
	n := 0
	for n < len(a) && n < len(b) && a[n] == b[n] {
		n++
	}
	return n
}

// findJunk marks leftovers among the saved items.
func findJunk(m *Manifest, hr *homeResult, includes []string) []JunkItem {
	ix := buildAppIndex(m.Host.Home)
	var res []JunkItem
	if hr != nil {
		res = append(res, homeJunk(hr, ix, includes)...)
	}
	if m.System != nil {
		res = append(res, systemJunk(m.System.Files, ix)...)
	}
	if m.Packages != nil {
		res = append(res, packageJunk(m.Packages)...)
	}
	return res
}

func homeJunk(hr *homeResult, ix *appIndex, includes []string) []JunkItem {
	type agg struct {
		size  int64
		files int
		last  time.Time
	}
	units := map[string]*agg{}
	var order []string
	for _, f := range hr.files {
		if f.unit == refUnit {
			continue
		}
		a := units[f.unit]
		if a == nil {
			a = &agg{}
			units[f.unit] = a
			order = append(order, f.unit)
		}
		if !f.info.IsDir() {
			a.files++
			a.size += f.info.Size()
			if t := f.info.ModTime(); t.After(a.last) {
				a.last = t
			}
		}
	}

	forced := func(rel string) bool {
		for _, inc := range includes {
			if within(rel, inc) || within(inc, rel) {
				return true
			}
		}
		return false
	}

	var res []JunkItem
	junkUnit := map[string]bool{}
	for _, u := range order {
		a := units[u]
		if a.files == 0 || forced(u) || genericHome.match(u) || homeKnownRules.matchSelfOrParent(u) {
			continue
		}
		reason := ""
		if id, ok := strings.CutPrefix(u, ".var/app/"); ok {
			if !ix.flatpaks[id] {
				reason = "data of a Flatpak app that is not installed"
			}
		} else if !ix.matches(path.Base(u)) {
			reason = "no installed app matches this name"
		}
		if reason != "" {
			junkUnit[u] = true
			res = append(res, JunkItem{Kind: junkHome, Path: u, Size: a.size, Files: a.files, Reason: reason, Last: a.last})
		}
	}

	for _, f := range hr.files {
		if !f.info.Mode().IsRegular() || junkUnit[f.unit] || forced(f.rel) || !isBackupName(path.Base(f.rel)) {
			continue
		}
		res = append(res, JunkItem{Kind: junkHome, Path: f.rel, Size: f.info.Size(), Files: 1,
			Reason: "backup or temporary copy", Last: f.info.ModTime()})
	}
	return res
}

func systemJunk(files []FileEntry, ix *appIndex) []JunkItem {
	owned := map[string]bool{}
	for _, p := range lines(outputLoose("pacman", "-Qlq")) {
		if strings.HasPrefix(p, "/etc/") {
			owned[strings.TrimSuffix(p, "/")] = true
		}
	}
	dirs := map[string]*JunkItem{}
	var res []JunkItem
	for _, f := range files {
		if f.Type == "d" || !strings.HasPrefix(f.Path, "etc/") {
			continue
		}
		parts := strings.Split(f.Path, "/")
		switch {
		case isBackupName(parts[len(parts)-1]):
			res = append(res, JunkItem{Kind: junkSystem, Path: f.Path, Size: f.Size, Files: 1, Reason: "backup copy of a config file"})
		case owned["/"+f.Path] || genericEtc[parts[1]]:
		case len(parts) >= 3:
			top := "etc/" + parts[1]
			if owned["/"+top] || ix.matches(parts[1]) {
				continue
			}
			j := dirs[top]
			if j == nil {
				j = &JunkItem{Kind: junkSystem, Path: top, Reason: "no installed package uses this folder"}
				dirs[top] = j
			}
			j.Files++
			j.Size += f.Size
		default:
			if !ix.matches(parts[1]) {
				res = append(res, JunkItem{Kind: junkSystem, Path: f.Path, Size: f.Size, Files: 1, Reason: "no installed package uses it"})
			}
		}
	}
	for _, j := range dirs {
		res = append(res, *j)
	}
	sort.Slice(res, func(i, j int) bool { return res[i].Path < res[j].Path })
	return res
}

func packageJunk(p *Packages) []JunkItem {
	var res []JunkItem
	all := append([]string{}, p.Foreign...)
	for _, n := range p.Native {
		all = append(all, n.Name)
	}
	for _, n := range all {
		if strings.HasSuffix(n, "-debug") {
			res = append(res, JunkItem{Kind: junkPackage, Path: n, Reason: "debug symbols"})
		}
	}
	return append(res, unusedPackages()...)
}

// unusedPackages finds explicitly installed packages that no other package
// needs and whose programs have not been run for a long time. It relies on
// file access times, so it is skipped when /usr is mounted with noatime.
func unusedPackages() []JunkItem {
	if noatime("/usr/bin") {
		return nil
	}
	var leaves []string
	for _, n := range lines(outputLoose("pacman", "-Qqet")) {
		if !essentialPackages.match(n) && !strings.HasSuffix(n, "-debug") {
			leaves = append(leaves, n)
		}
	}
	if len(leaves) == 0 {
		return nil
	}
	lastUse := map[string]time.Time{}
	for _, l := range lines(outputLoose("pacman", append([]string{"-Ql"}, leaves...)...)) {
		pkg, file, ok := strings.Cut(l, " ")
		if !ok || !strings.HasPrefix(file, "/usr/bin/") || strings.HasSuffix(file, "/") {
			continue
		}
		fi, err := os.Stat(file)
		if err != nil {
			continue
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok {
			continue
		}
		if t := time.Unix(st.Atim.Sec, st.Atim.Nsec); t.After(lastUse[pkg]) {
			lastUse[pkg] = t
		}
	}
	cutoff := time.Now().Add(-unusedAfter)
	var res []JunkItem
	for pkg, t := range lastUse {
		if t.Before(cutoff) {
			res = append(res, JunkItem{Kind: junkPackage, Path: pkg, Reason: "its programs were not run for a long time", Last: t})
		}
	}
	sort.Slice(res, func(i, j int) bool { return res[i].Path < res[j].Path })
	return res
}

// noatime reports whether the file system holding p is mounted without
// access time updates.
func noatime(p string) bool {
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return true
	}
	best, opts := "", ""
	for _, l := range strings.Split(string(data), "\n") {
		f := strings.Fields(l)
		if len(f) < 6 {
			continue
		}
		mp := f[4]
		if within(p, mp) && len(mp) >= len(best) {
			best, opts = mp, f[5]
		}
	}
	return opts == "" || strings.Contains(","+opts+",", ",noatime,")
}

// describe renders a JunkItem for the restore question.
func (j JunkItem) describe() string {
	var name string
	switch j.Kind {
	case junkHome:
		name = "~/" + j.Path
	case junkSystem:
		name = "/" + j.Path
	default:
		name = "package " + j.Path
	}
	details := []string{j.Reason}
	if j.Files > 1 {
		details = append(details, plural(j.Files, "file"))
	}
	if j.Size > 0 {
		details = append(details, humanSize(j.Size))
	}
	if !j.Last.IsZero() {
		verb := "last changed "
		if j.Kind == junkPackage {
			verb = "last used "
		}
		details = append(details, verb+j.Last.Local().Format("Jan 2006"))
	}
	return bold(name) + dim(" ("+strings.Join(details, ", ")+")")
}
