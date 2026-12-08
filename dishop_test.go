package main

import (
	"archive/tar"
	"encoding/json"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

func TestRules(t *testing.T) {
	r := newRules([]string{"Cache", ".local/share/Steam", "**/storage/default/http*", "*.log", ".config/BraveSoftware/*/????????????????????????????????"})
	cases := map[string]bool{
		".config/discord/Cache":                     true,
		".config/discord/Cache/data_0":              false, // match() checks the path itself only
		".config/discord/settings.json":             false,
		".local/share/Steam":                        true,
		".local/share/Steamy":                       false,
		"x/.local/share/Steam":                      false, // anchored to home
		".mozilla/firefox/p/storage/default/https+": true,
		".mozilla/firefox/p/storage/default/moz-ex": false,
		".xsession.log":                             true,
		".config/BraveSoftware/Brave-Browser/aoojcmojmmcbpfgoecoadbdpnagfchel": true,
		".config/BraveSoftware/Brave-Browser/Default":                          false,
	}
	for p, want := range cases {
		if got := r.match(p); got != want {
			t.Errorf("match(%q) = %v, want %v", p, got, want)
		}
	}
	if !r.matchSelfOrParent(".config/discord/Cache/data_0") {
		t.Error("matchSelfOrParent should match below an excluded directory")
	}
}

func TestSecretsAndRisky(t *testing.T) {
	for _, p := range []string{".ssh/id_ed25519", ".config/BraveSoftware/Brave-Browser/Default/Login Data", ".mozilla/firefox/x/key4.db", ".local/share/keyrings/login.keyring"} {
		if !homeSecretRules.matchSelfOrParent(p) {
			t.Errorf("%s should be secret", p)
		}
	}
	if homeSecretRules.matchSelfOrParent(".config/BraveSoftware/Brave-Browser/Default/Preferences") {
		t.Error("Preferences should not be secret")
	}
	if !systemRiskyRules.matchSelfOrParent("etc/pacman.d/mirrorlist") || !systemRiskyRules.matchSelfOrParent("etc/X11/xorg.conf.d/20-nvidia.conf") {
		t.Error("pacman and GPU files should be risky")
	}
	if systemRiskyRules.matchSelfOrParent("etc/X11/xorg.conf.d/00-keyboard.conf") || systemRiskyRules.matchSelfOrParent("etc/locale.gen") {
		t.Error("keyboard layout and locale.gen should not be risky")
	}
	if !newRules(systemExcludes).matchSelfOrParent("etc/systemd/system/multi-user.target.wants/sshd.service") {
		t.Error("enablement symlinks should be excluded")
	}
}

func TestDistroSpecific(t *testing.T) {
	for _, p := range []string{"cachyos-settings", "garuda-hooks", "linux-cachyos-headers", "chaotic-keyring", "endeavouros-mirrorlist"} {
		if !isDistroSpecific(p) {
			t.Errorf("%s should be distro-specific", p)
		}
	}
	for _, p := range []string{"firefox", "linux-firmware", "linux-zen", "paru"} {
		if isDistroSpecific(p) {
			t.Errorf("%s should not be distro-specific", p)
		}
	}
}

func TestUnitOf(t *testing.T) {
	cases := map[string]string{
		".config":                     ".config",
		".config/nvim/init.lua":       ".config/nvim",
		".local/share/fonts/a.ttf":    ".local/share/fonts",
		".local/bin/tool":             ".local/bin",
		".var/app/org.x.Y/config/a":   ".var/app/org.x.Y",
		".zshrc":                      ".zshrc",
		".mozilla/firefox/profile/xy": ".mozilla",
	}
	for in, want := range cases {
		if got := unitOf(in); got != want {
			t.Errorf("unitOf(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSafeRelAndWithin(t *testing.T) {
	for p, want := range map[string]bool{"a/b": true, "../a": false, "/etc": false, "a/../../b": false, "": false, "..": false} {
		if safeRel(p) != want {
			t.Errorf("safeRel(%q) != %v", p, want)
		}
	}
	if !within("/home/a/x", "/home/a") || within("/home/ab", "/home/a") || !within("/home/a", "/home/a") {
		t.Error("within is wrong")
	}
}

func TestSplitUnits(t *testing.T) {
	ok, missing := splitUnits([]string{"getty@tty2.service", "sshd.service", "nope.service"},
		map[string]bool{"getty@.service": true, "sshd.service": true})
	if strings.Join(ok, ",") != "getty@tty2.service,sshd.service" || strings.Join(missing, ",") != "nope.service" {
		t.Errorf("got ok=%v missing=%v", ok, missing)
	}
}

func TestParseSize(t *testing.T) {
	for in, want := range map[string]int64{"100M": 100 << 20, "1.5G": 3 << 29, "512k": 512 << 10, "0": 0, "2MiB": 2 << 20} {
		if got, err := parseSize(in); err != nil || got != want {
			t.Errorf("parseSize(%q) = %d, %v", in, got, err)
		}
	}
	if _, err := parseSize("lots"); err == nil {
		t.Error("expected an error")
	}
}

// TestHopRoundTrip writes an encrypted .hop and reads it back.
func TestHopRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "t.hop")
	h := Header{Format: hopFormat, Encrypted: true, Compression: "zstd", Created: time.Now()}
	w, err := createHop(path, h, "secret pass", zstd.SpeedFastest)
	if err != nil {
		t.Fatal(err)
	}
	m := &Manifest{Format: hopFormat, Sections: []string{secDotfiles}, Home: []FileEntry{{Path: ".zshrc", Size: 5}}}
	mj, _ := json.Marshal(m)
	w.tw.WriteHeader(&tar.Header{Name: manifestTar, Size: int64(len(mj)), Mode: 0o600, Typeflag: tar.TypeReg})
	w.tw.Write(mj)
	w.tw.WriteHeader(&tar.Header{Name: "home/.zshrc", Size: 5, Mode: 0o644, Typeflag: tar.TypeReg})
	w.tw.Write([]byte("hello"))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := readManifest(path, "wrong"); err == nil || !strings.Contains(err.Error(), "wrong passphrase") {
		t.Fatalf("expected wrong passphrase error, got %v", err)
	}
	got, err := readManifest(path, "secret pass")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Home) != 1 || got.Home[0].Path != ".zshrc" {
		t.Fatalf("bad manifest: %+v", got)
	}
	r, err := openHop(path, "secret pass")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	r.tr.Next()
	hdr, err := r.tr.Next()
	if err != nil || hdr.Name != "home/.zshrc" {
		t.Fatalf("bad entry %v %v", hdr, err)
	}
	if b, _ := io.ReadAll(r.tr); string(b) != "hello" {
		t.Fatalf("bad content %q", b)
	}
}

// TestRestoreHomeEntry checks backups, path rewriting and the symlink guard.
func TestRestoreHomeEntry(t *testing.T) {
	home := t.TempDir()
	outside := t.TempDir()
	rc := &restoreCtx{home: home, oldHome: "/home/old", rewrite: true, backupDir: filepath.Join(home, "bak")}
	rc.homeRe = mustHomeRe(rc.oldHome)

	os.MkdirAll(filepath.Join(home, ".config"), 0o755)
	os.WriteFile(filepath.Join(home, ".config/a.conf"), []byte("mine"), 0o644)

	content := "path=/home/old/x\nother=/home/oldish\n"
	hdr := &tar.Header{Name: "home/.config/a.conf", Size: int64(len(content)), Mode: 0o600, Typeflag: tar.TypeReg, ModTime: time.Now()}
	changed, err := rc.restoreHomeEntry(hdr, strings.NewReader(content), ".config/a.conf")
	if err != nil || !changed {
		t.Fatalf("restore: %v %v", changed, err)
	}
	b, _ := os.ReadFile(filepath.Join(home, ".config/a.conf"))
	if want := "path=" + home + "/x\nother=/home/oldish\n"; string(b) != want {
		t.Errorf("rewrite: got %q want %q", b, want)
	}
	if bak, _ := os.ReadFile(filepath.Join(home, "bak/.config/a.conf")); string(bak) != "mine" {
		t.Errorf("backup missing, got %q", bak)
	}
	if fi, _ := os.Stat(filepath.Join(home, ".config/a.conf")); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode())
	}

	// Same entry again: nothing changes.
	changed, err = rc.restoreHomeEntry(hdr, strings.NewReader(content), ".config/a.conf")
	if err != nil || changed {
		t.Errorf("second restore should be a no-op: %v %v", changed, err)
	}

	// A symlink leading out of home must not be written through.
	link := &tar.Header{Name: "home/.evil", Linkname: outside, Typeflag: tar.TypeSymlink, Mode: 0o777}
	if _, err := rc.restoreHomeEntry(link, nil, ".evil"); err != nil {
		t.Fatal(err)
	}
	f := &tar.Header{Name: "home/.evil/x", Size: 1, Mode: 0o644, Typeflag: tar.TypeReg}
	if _, err := rc.restoreHomeEntry(f, strings.NewReader("x"), ".evil/x"); err == nil {
		t.Error("writing through a symlink out of home should fail")
	}
	if _, err := os.Stat(filepath.Join(outside, "x")); err == nil {
		t.Error("file was written outside home")
	}
}

// TestApplySystemEntry exercises the root helper's file logic on a temp dir.
func TestApplySystemEntry(t *testing.T) {
	dir := t.TempDir()
	me, _ := user.Current()
	src := filepath.Join(dir, "src")
	target := filepath.Join(dir, "etc/foo.conf")
	backup := filepath.Join(dir, "bak/etc/foo.conf")
	os.WriteFile(src, []byte("new"), 0o600)
	os.MkdirAll(filepath.Dir(target), 0o755)
	os.WriteFile(target, []byte("old"), 0o644)

	grp, _ := user.LookupGroupId(me.Gid)
	e := stagedEntry{Path: "etc/foo.conf", Type: 'f', Mode: 0o640, Uname: me.Username, Gname: grp.Name}
	changed, backedUp, err := applySystemEntry(e, src, target, backup)
	if err != nil || !changed || !backedUp {
		t.Fatalf("apply: %v %v %v", changed, backedUp, err)
	}
	if b, _ := os.ReadFile(target); string(b) != "new" {
		t.Errorf("content %q", b)
	}
	if b, _ := os.ReadFile(backup); string(b) != "old" {
		t.Errorf("backup %q", b)
	}
	if fi, _ := os.Stat(target); fi.Mode().Perm() != 0o640 {
		t.Errorf("mode %v", fi.Mode())
	}
	if changed, _, _ := applySystemEntry(e, src, target, backup); changed {
		t.Error("identical file should be left alone")
	}
	if !systemRestoreAllowed("etc/x") || systemRestoreAllowed("usr/bin/x") || systemRestoreAllowed("etc/../usr/x") {
		t.Error("systemRestoreAllowed is wrong")
	}
}

func TestJunkHelpers(t *testing.T) {
	ix := &appIndex{set: map[string]bool{}, flatpaks: map[string]bool{}}
	for _, n := range []string{"zsh", "kwin", "brave-bin", "r2modman-bin", "xinit", "easyeffects"} {
		for _, v := range nameVariants(n) {
			ix.set[v] = true
			ix.names = append(ix.names, v)
		}
	}
	for _, n := range []string{".zshrc", "kwinrc", "BraveSoftware", "r2modmanPlus-local", ".xinitrc", "com.github.wwmm.easyeffects", "ab"} {
		if !ix.matches(n) {
			t.Errorf("%s should match an installed app", n)
		}
	}
	for _, n := range []string{"BetterDiscord", "deluge", "falkon.conf"} {
		if ix.matches(n) {
			t.Errorf("%s should not match", n)
		}
	}
	for n, want := range map[string]bool{"a.bak": true, "x~": true, "LOG.old": true, "init.lua": false, "notes.md": false} {
		if isBackupName(n) != want {
			t.Errorf("isBackupName(%q) != %v", n, want)
		}
	}
	if !genericHome.match(".config/kdeglobals") || !genericHome.match(".zhistory") || genericHome.match(".config/deluge") {
		t.Error("genericHome is wrong")
	}
}

func TestSelectSectionsKeyring(t *testing.T) {
	all, _ := selectSections("", "")
	if !all[restoreKeyring] || !all[secSecrets] {
		t.Fatalf("default selection misses the keyring: %v", all)
	}
	only, _ := selectSections("keyring", "")
	if !only[restoreKeyring] || only[secSecrets] || only[secDotfiles] {
		t.Fatalf("--only keyring: %v", only)
	}
	skip, _ := selectSections("", "secrets")
	if skip[restoreKeyring] {
		t.Fatalf("--skip secrets keeps the keyring: %v", skip)
	}
	if !keyringFileRules.match(".local/share/keyrings/login.keyring") || keyringFileRules.match(".local/share/keyrings/user.keystore") {
		t.Fatal("keyring file rules")
	}
}
