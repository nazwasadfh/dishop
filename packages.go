package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// editorBinaries are VS Code style editors whose extension lists are saved.
var editorBinaries = []string{"code", "code-oss", "codium", "vscodium", "cursor", "windsurf"}

// collectPackages records explicitly installed packages, Flatpaks and
// editor extensions. Only names are stored; nothing is downloaded on save.
func collectPackages() (*Packages, error) {
	native, err := output("pacman", "-Qqen")
	if err != nil {
		return nil, err
	}
	p := &Packages{
		Foreign: lines(outputLoose("pacman", "-Qqem")),
		Repos:   lines(outputLoose("pacman-conf", "--repo-list")),
	}

	// Remember which repository each package came from, so restore can tell
	// the user which repositories the new system lacks.
	repoOf := map[string]string{}
	for _, l := range lines(outputLoose("pacman", "-Sl")) {
		f := strings.Fields(l)
		if len(f) >= 4 && strings.HasPrefix(f[3], "[installed") {
			if _, ok := repoOf[f[1]]; !ok {
				repoOf[f[1]] = f[0]
			}
		}
	}
	for _, n := range lines(native) {
		p.Native = append(p.Native, Pkg{Name: n, Repo: repoOf[n]})
	}

	if have("flatpak") {
		fp := &Flatpak{}
		for _, l := range lines(outputLoose("flatpak", "remotes", "--columns=name,url,options")) {
			f := strings.Split(l, "\t")
			if len(f) >= 3 {
				fp.Remotes = append(fp.Remotes, FlatpakRemote{Name: f[0], URL: f[1], Installation: installationOf(f[2])})
			}
		}
		for _, l := range lines(outputLoose("flatpak", "list", "--app", "--columns=application,origin,installation")) {
			f := strings.Split(l, "\t")
			if len(f) >= 3 {
				fp.Apps = append(fp.Apps, FlatpakApp{ID: f[0], Origin: f[1], Installation: installationOf(f[2])})
			}
		}
		if len(fp.Apps) > 0 {
			p.Flatpak = fp
		}
	}

	for _, ed := range editorBinaries {
		if !have(ed) {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		out, err := exec.CommandContext(ctx, ed, "--list-extensions").Output()
		cancel()
		if err != nil {
			continue
		}
		if exts := lines(string(out)); len(exts) > 0 {
			if p.Editors == nil {
				p.Editors = map[string][]string{}
			}
			p.Editors[ed] = exts
		}
	}
	return p, nil
}

func installationOf(options string) string {
	if strings.Contains(options, "user") {
		return "user"
	}
	return "system"
}

// pkgPlan is what restore still has to install on this system.
type pkgPlan struct {
	repo     []string // in this system's repositories
	aur      []string // to build from the AUR
	skipped  []string // distro-specific packages missing here
	remotes  []FlatpakRemote
	flatpaks []FlatpakApp
	editors  map[string][]string
	noRepos  []string // repositories of the old system missing here
}

func (pp *pkgPlan) empty() bool {
	return len(pp.repo)+len(pp.aur)+len(pp.flatpaks)+len(pp.editors) == 0
}

func computePkgPlan(p *Packages) *pkgPlan {
	avail := toSet(lines(outputLoose("pacman", "-Slq")))
	installed := toSet(lines(outputLoose("pacman", "-Qq")))
	pp := &pkgPlan{editors: map[string][]string{}}

	classify := func(name string) {
		switch {
		case installed[name]:
		case avail[name]:
			pp.repo = append(pp.repo, name)
		case isDistroSpecific(name):
			pp.skipped = append(pp.skipped, name)
		default:
			pp.aur = append(pp.aur, name)
		}
	}
	for _, n := range p.Native {
		classify(n.Name)
	}
	for _, n := range p.Foreign {
		classify(n)
	}

	here := toSet(lines(outputLoose("pacman-conf", "--repo-list")))
	for _, r := range p.Repos {
		if !here[r] {
			pp.noRepos = append(pp.noRepos, r)
		}
	}

	if p.Flatpak != nil {
		have := map[string]bool{}
		if hasFlatpak() {
			have = toSet(lines(outputLoose("flatpak", "list", "--app", "--columns=application")))
		} else if avail["flatpak"] && !contains(pp.repo, "flatpak") {
			pp.repo = append(pp.repo, "flatpak")
		}
		for _, a := range p.Flatpak.Apps {
			if !have[a.ID] {
				pp.flatpaks = append(pp.flatpaks, a)
			}
		}
		pp.remotes = p.Flatpak.Remotes
	}

	for ed, exts := range p.Editors {
		if missing := missingExtensions(ed, exts); len(missing) > 0 {
			pp.editors[ed] = missing
		}
	}
	sort.Strings(pp.repo)
	sort.Strings(pp.aur)
	sort.Strings(pp.skipped)
	return pp
}

func withoutSet(list []string, skip map[string]bool) []string {
	var res []string
	for _, s := range list {
		if !skip[s] {
			res = append(res, s)
		}
	}
	return res
}

func hasFlatpak() bool { return have("flatpak") }

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// applyPackages installs everything in the plan: repository packages first,
// then the AUR, Flatpaks and editor extensions.
func (rc *restoreCtx) applyPackages(p *Packages) {
	step("Installing packages")
	noconfirm := []string{}
	if rc.yes {
		noconfirm = []string{"--noconfirm"}
	}

	// Sync and upgrade first so the install below is not a partial upgrade.
	if err := rc.sudo(append([]string{"pacman", "-Syu"}, noconfirm...)...); err != nil {
		warn("system upgrade failed: %v", err)
	}
	pp := computePkgPlan(p) // the databases may have changed
	pp.repo = withoutSet(pp.repo, rc.skipPkgs)
	pp.aur = withoutSet(pp.aur, rc.skipPkgs)

	if len(pp.repo) > 0 {
		args := append([]string{"pacman", "-S", "--needed"}, noconfirm...)
		if err := rc.sudo(append(args, pp.repo...)...); err != nil {
			warn("installing repository packages failed: %v", err)
			if rc.p.ask("Retry one package at a time and skip the ones that fail?", true, nil) {
				failed := rc.installOneByOne(func(pkg string) error {
					return rc.sudo("pacman", "-S", "--needed", "--noconfirm", pkg)
				}, pp.repo)
				if len(failed) > 0 {
					warn("not installed: %s", strings.Join(failed, " "))
				}
			}
		}
	}

	if len(pp.aur) > 0 {
		helper := findAURHelper()
		if helper == "" && rc.p.ask("No AUR helper found. Build and install paru from the AUR now?", true, nil) {
			if err := rc.bootstrapParu(); err != nil {
				warn("installing paru failed: %v", err)
			}
			helper = findAURHelper()
		}
		if helper == "" {
			warn("skipping %s; install them later with an AUR helper:", plural(len(pp.aur), "AUR package"))
			printWrapped(pp.aur)
		} else {
			args := append([]string{helper, "-S", "--needed"}, noconfirm...)
			if err := rc.run(append(args, pp.aur...)...); err != nil {
				warn("installing AUR packages failed: %v", err)
				if rc.p.ask("Retry one AUR package at a time and skip the ones that fail?", true, nil) {
					failed := rc.installOneByOne(func(pkg string) error {
						return rc.run(helper, "-S", "--needed", "--noconfirm", pkg)
					}, pp.aur)
					if len(failed) > 0 {
						warn("not installed: %s", strings.Join(failed, " "))
					}
				}
			}
		}
	}

	if len(pp.flatpaks) > 0 {
		rc.installFlatpaks(pp)
	}
	for ed, exts := range pp.editors {
		rc.installEditorExtensions(ed, exts)
	}
}

func (rc *restoreCtx) installOneByOne(install func(string) error, pkgs []string) []string {
	var failed []string
	for _, pkg := range pkgs {
		if err := install(pkg); err != nil {
			failed = append(failed, pkg)
		}
	}
	return failed
}

func findAURHelper() string {
	for _, h := range []string{"paru", "yay", "pikaur", "trizen", "aura"} {
		if have(h) {
			return h
		}
	}
	return ""
}

// bootstrapParu builds paru-bin from the AUR with makepkg.
func (rc *restoreCtx) bootstrapParu() error {
	if err := rc.sudo("pacman", "-S", "--needed", "--noconfirm", "base-devel", "git"); err != nil {
		return err
	}
	if rc.dry {
		info("%s", dim("would build paru-bin from https://aur.archlinux.org/paru-bin.git"))
		return nil
	}
	dir, err := os.MkdirTemp("", "dishop-paru-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	src := filepath.Join(dir, "paru-bin")
	if err := rc.run("git", "clone", "--depth=1", "https://aur.archlinux.org/paru-bin.git", src); err != nil {
		return err
	}
	cmd := exec.Command("makepkg", "-si", "--noconfirm")
	cmd.Dir = src
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

func (rc *restoreCtx) installFlatpaks(pp *pkgPlan) {
	if !hasFlatpak() && !rc.dry {
		warn("flatpak is not installed; skipping %s", plural(len(pp.flatpaks), "Flatpak app"))
		return
	}
	needed := map[string]bool{}
	for _, a := range pp.flatpaks {
		needed[a.Installation+"/"+a.Origin] = true
	}
	for _, r := range pp.remotes {
		if !needed[r.Installation+"/"+r.Name] {
			continue
		}
		url := r.URL
		// A bare repository URL has no signing key; flathub publishes a
		// .flatpakrepo file that has one.
		if strings.HasPrefix(url, "https://dl.flathub.org/repo") {
			url = "https://dl.flathub.org/repo/flathub.flatpakrepo"
			if strings.Contains(r.URL, "beta") {
				url = "https://dl.flathub.org/beta-repo/flathub-beta.flatpakrepo"
			}
		}
		if err := rc.run("flatpak", "remote-add", "--if-not-exists", "--"+r.Installation, r.Name, url); err != nil {
			warn("could not add Flatpak remote %s (%s); add it by hand", r.Name, r.URL)
		}
	}
	groups := map[string][]string{}
	for _, a := range pp.flatpaks {
		k := a.Installation + "\x00" + a.Origin
		groups[k] = append(groups[k], a.ID)
	}
	for k, ids := range groups {
		inst, origin, _ := strings.Cut(k, "\x00")
		args := append([]string{"flatpak", "install", "-y", "--noninteractive", "--" + inst, origin}, ids...)
		if err := rc.run(args...); err != nil {
			warn("some Flatpak apps from %s were not installed: %v", origin, err)
		}
	}
}

// missingExtensions returns the extensions not yet installed in editor ed.
// When the editor itself is missing all of them are returned: it may be
// installed together with the packages.
func missingExtensions(ed string, exts []string) []string {
	if !have(ed) {
		return exts
	}
	present := map[string]bool{}
	for _, e := range lines(outputLoose(ed, "--list-extensions")) {
		present[strings.ToLower(e)] = true
	}
	var res []string
	for _, e := range exts {
		if !present[strings.ToLower(e)] {
			res = append(res, e)
		}
	}
	return res
}

func (rc *restoreCtx) installEditorExtensions(ed string, exts []string) {
	if !have(ed) {
		if !rc.dry {
			warn("%s is not installed; skipping its %s", ed, plural(len(exts), "extension"))
		}
		return
	}
	args := []string{ed}
	for _, e := range missingExtensions(ed, exts) {
		args = append(args, "--install-extension", e)
	}
	if len(args) == 1 {
		return
	}
	info("installing %s for %s", plural((len(args)-1)/2, "extension"), ed)
	if err := rc.run(args...); err != nil {
		warn("some %s extensions failed to install: %v", ed, err)
	}
}
