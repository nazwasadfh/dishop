package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
	"golang.org/x/term"
)

const saveUsage = `Usage: dishop save [options]

Snapshot packages, dotfiles, system configuration and secrets into one .hop
file. Default output: ~/hops/<DD>_<Mon>_<YYYY>_<hh:mm>.hop

Options:
  -o, --output PATH        write to PATH (a directory gets the default file name)
      --no-packages        do not save package lists
      --no-dotfiles        do not save configuration files from the home directory
      --no-system          do not save /etc, services, groups, shell and timezone
      --no-secrets         do not save keys, keyrings, saved logins and Wi-Fi passwords
      --keyring-files      copy the encrypted keyring files instead of exporting
                           the decrypted keyring (they then need the old password)
      --encrypt            encrypt even when no secrets are saved
      --no-encrypt         do not encrypt, even with secrets (not recommended)
      --include PATH       always save PATH (in home or /etc); can be repeated
      --exclude PATTERN    skip paths matching PATTERN; can be repeated
      --auto-limit SIZE    skip automatic directories larger than SIZE (default 100M, 0 = off)
      --level LEVEL        compression: fast, default, better (default) or best
      --no-sudo            do not use sudo; root-only files in /etc are skipped
  -n, --dry-run            show what would be saved without writing anything
  -y, --yes                do not ask questions

Settings can also be put in ~/.config/dishop/config, one per line:
  include ~/Documents/notes
  exclude .config/discord
  auto-limit 200M

The passphrase is read from the terminal or from DISHOP_PASSPHRASE.
`

type saveOptions struct {
	output                                      string
	noPackages, noDotfiles, noSystem, noSecrets bool
	encrypt, noEncrypt, keyringFiles            bool
	includes, excludes                          stringList
	autoLimit                                   string
	level                                       string
	noSudo, dryRun, yes                         bool
}

func cmdSave(args []string) error {
	var o saveOptions
	fset := flag.NewFlagSet("save", flag.ContinueOnError)
	fset.Usage = func() { fmt.Fprint(os.Stderr, saveUsage) }
	fset.StringVar(&o.output, "o", "", "")
	fset.StringVar(&o.output, "output", "", "")
	fset.BoolVar(&o.noPackages, "no-packages", false, "")
	fset.BoolVar(&o.noDotfiles, "no-dotfiles", false, "")
	fset.BoolVar(&o.noSystem, "no-system", false, "")
	fset.BoolVar(&o.noSecrets, "no-secrets", false, "")
	fset.BoolVar(&o.encrypt, "encrypt", false, "")
	fset.BoolVar(&o.noEncrypt, "no-encrypt", false, "")
	fset.BoolVar(&o.keyringFiles, "keyring-files", false, "")
	fset.Var(&o.includes, "include", "")
	fset.Var(&o.excludes, "exclude", "")
	fset.StringVar(&o.autoLimit, "auto-limit", "", "")
	fset.StringVar(&o.level, "level", "better", "")
	fset.BoolVar(&o.noSudo, "no-sudo", false, "")
	fset.BoolVar(&o.dryRun, "n", false, "")
	fset.BoolVar(&o.dryRun, "dry-run", false, "")
	fset.BoolVar(&o.yes, "y", false, "")
	fset.BoolVar(&o.yes, "yes", false, "")
	pos, err := parseArgs(fset, args)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected argument %q (use -o to choose the output file)", pos[0])
	}
	if o.encrypt && o.noEncrypt {
		return errors.New("--encrypt and --no-encrypt cannot be used together")
	}
	if os.Geteuid() == 0 {
		return errors.New("run dishop as your normal user; it uses sudo for the parts that need root")
	}

	u, err := user.Current()
	if err != nil {
		return err
	}
	home := u.HomeDir
	cfg, err := loadConfig(home)
	if err != nil {
		return err
	}
	includes := append(cfg.includes, o.includes...)
	excludes := append(cfg.excludes, o.excludes...)
	limitStr := o.autoLimit
	if limitStr == "" {
		limitStr = cfg.autoLimit
	}
	if limitStr == "" {
		limitStr = "100M"
	}
	autoLimit, err := parseSize(limitStr)
	if err != nil {
		return err
	}
	level, err := zstdLevel(o.level)
	if err != nil {
		return err
	}

	var sections []string
	for _, s := range []struct {
		name string
		off  bool
	}{{secPackages, o.noPackages}, {secDotfiles, o.noDotfiles}, {secSystem, o.noSystem}, {secSecrets, o.noSecrets}} {
		if !s.off {
			sections = append(sections, s.name)
		}
	}
	if len(sections) == 0 {
		return errors.New("every section is disabled, nothing to save")
	}
	has := func(s string) bool { return contains(sections, s) }

	out, err := outputPath(o.output, home)
	if err != nil {
		return err
	}

	// Split --include into home paths and system paths, and --exclude into
	// home patterns and system patterns.
	var homeIncl, sysExtra, homeExcl, sysExcl []string
	for _, inc := range includes {
		abs, err := filepath.Abs(expandHome(inc, home))
		if err != nil {
			return err
		}
		switch {
		case within(abs, home) && abs != home:
			rel, _ := filepath.Rel(home, abs)
			homeIncl = append(homeIncl, filepath.ToSlash(rel))
		case strings.HasPrefix(abs, "/etc/") || strings.HasPrefix(abs, "/var/lib/"):
			sysExtra = append(sysExtra, abs)
		default:
			return fmt.Errorf("--include %s: only paths inside your home directory, /etc or /var/lib can be saved", inc)
		}
	}
	for _, ex := range excludes {
		ex = expandHome(ex, home)
		switch {
		case filepath.IsAbs(ex) && within(ex, home):
			rel, _ := filepath.Rel(home, ex)
			homeExcl = append(homeExcl, filepath.ToSlash(rel))
		case filepath.IsAbs(ex):
			sysExcl = append(sysExcl, strings.TrimPrefix(ex, "/"))
		default:
			homeExcl = append(homeExcl, ex)
		}
	}

	hostname, _ := os.Hostname()
	distro, distroID := osRelease()
	kernel, _ := os.ReadFile("/proc/sys/kernel/osrelease")
	m := &Manifest{
		Format:   hopFormat,
		Dishop:   version,
		Created:  time.Now(),
		Sections: sections,
		Host: HostInfo{
			Hostname: hostname, User: u.Username, UID: os.Getuid(), Home: home,
			Distro: distro, DistroID: distroID, Kernel: strings.TrimSpace(string(kernel)),
			Desktop: os.Getenv("XDG_CURRENT_DESKTOP"),
		},
	}
	p := newPrompter(o.yes || o.dryRun)

	if (has(secDotfiles) || has(secSecrets)) && !o.dryRun {
		if running := runningBrowsers(); len(running) > 0 {
			warn("%s running; close it for a consistent copy of logins, cookies and history", strings.Join(running, ", "))
			if !p.yes && !p.ask("Continue anyway?", false, nil) {
				return errors.New("aborted")
			}
		}
	}

	if has(secPackages) {
		step("Collecting package lists")
		if m.Packages, err = collectPackages(); err != nil {
			return err
		}
		pk := m.Packages
		fp := 0
		if pk.Flatpak != nil {
			fp = len(pk.Flatpak.Apps)
		}
		info("%d repository packages, %d foreign (AUR) packages, %d Flatpak apps, %d editors with extensions",
			len(pk.Native), len(pk.Foreign), fp, len(pk.Editors))
	}

	var sysTar []byte
	if has(secSystem) {
		step("Collecting system configuration")
		m.System, sysTar, err = collectSystem(systemOptions{
			secrets: has(secSecrets), extras: sysExtra, excludes: sysExcl,
			noSudo: o.noSudo, home: home, user: u.Username,
		})
		if err != nil {
			return err
		}
		risky := 0
		for _, f := range m.System.Files {
			if f.Risky {
				risky++
			}
		}
		info("%s (%d boot/package-manager related), %s, %s, shell %s, timezone %s",
			plural(len(m.System.Files), "file"), risky, plural(len(m.System.Services), "enabled service"),
			plural(len(m.System.Groups), "group"), orNone(m.System.Shell), orNone(m.System.Timezone))
	}

	var hr *homeResult
	if has(secDotfiles) || has(secSecrets) {
		step("Scanning home directory")
		hr, err = collectHome(homeOptions{
			home: home, dotfiles: has(secDotfiles), secrets: has(secSecrets),
			includes: homeIncl, excludes: homeExcl, autoLimit: autoLimit, skipAbs: []string{out, out + ".part"},
		})
		if err != nil {
			return err
		}
		m.Skipped = hr.skipped
		for _, f := range hr.files {
			m.Home = append(m.Home, fileEntryOf(f))
		}
		printHomeSummary(hr, autoLimit)
	}

	var keyring *KeyringDump
	if has(secSecrets) && !o.keyringFiles {
		step("Exporting the keyring")
		if o.dryRun {
			info("%s", dim("dry run: the keyring is not read"))
		} else if keyring, err = exportKeyring(); err != nil {
			warn("%v; the encrypted keyring files are copied instead", err)
			keyring = nil
		} else {
			m.Keyring = keyring.info()
			info("%s from %s (%s)", plural(m.Keyring.Items, "secret"),
				plural(len(m.Keyring.Collections), "keyring"), strings.Join(m.Keyring.Collections, ", "))
			// The export replaces the keyring files, which would only unlock
			// with the old password and clash with the new system's keyring.
			if hr != nil {
				hr.files = slices.DeleteFunc(hr.files, func(f homeFile) bool { return keyringFileRules.match(f.rel) })
				m.Home = slices.DeleteFunc(m.Home, func(f FileEntry) bool { return keyringFileRules.match(f.Path) })
			}
		}
	}

	step("Looking for leftovers")
	m.Junk = findJunk(m, hr, homeIncl)
	if len(m.Junk) == 0 {
		info("nothing looks unnecessary")
	} else {
		var size int64
		for _, j := range m.Junk {
			size += j.Size
		}
		info("%s (%s) look unnecessary; restore will ask about each of them", plural(len(m.Junk), "item"), humanSize(size))
	}

	// Totals for the header.
	var files int
	var rawSize int64
	anySecret := keyring != nil
	for _, f := range m.Home {
		if f.Type == "" {
			files++
			rawSize += f.Size
		}
		anySecret = anySecret || f.Secret
	}
	if m.System != nil {
		for _, f := range m.System.Files {
			files++
			rawSize += f.Size
			anySecret = anySecret || f.Secret
		}
	}
	encrypt := o.encrypt || (anySecret && !o.noEncrypt)
	if anySecret && !encrypt {
		warn("the .hop will contain keys and saved passwords WITHOUT encryption")
	}

	step("Summary")
	info("sections:  %s", strings.Join(sections, ", "))
	info("files:     %d (%s before compression)", files, humanSize(rawSize))
	info("encrypted: %v", encrypt)
	info("output:    %s", out)
	if o.dryRun {
		info("%s", dim("dry run: nothing was written"))
		return nil
	}

	var pass string
	if encrypt {
		fmt.Println("   Choose a passphrase. You will need it to restore this .hop.")
		if pass, err = readPassphrase(true); err != nil {
			return err
		}
	}

	if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
		return err
	}
	h := Header{
		Format: hopFormat, Dishop: version, Created: m.Created, Hostname: hostname,
		User: u.Username, Distro: distro, Encrypted: encrypt, Compression: "zstd",
		Sections: sections, Files: files, RawSize: rawSize,
	}
	step("Writing %s", filepath.Base(out))
	if err := writeHop(out, h, pass, level, m, keyring, hr, sysTar); err != nil {
		return err
	}
	st, err := os.Stat(out)
	if err != nil {
		return err
	}
	fmt.Printf("%s saved %s (%s)\n", green("done:"), out, bold(humanSize(st.Size())))
	fmt.Printf("   restore it on the new system with: dishop restore %s\n", shellJoin([]string{filepath.Base(out)}))
	return nil
}

func writeHop(out string, h Header, pass string, level zstd.EncoderLevel, m *Manifest, keyring *KeyringDump, hr *homeResult, sysTar []byte) error {
	tmp := out + ".part"
	os.Remove(tmp)
	w, err := createHop(tmp, h, pass, level)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			w.abort()
		}
	}()

	mj, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if err := w.tw.WriteHeader(&tar.Header{
		Name: manifestTar, Mode: 0o600, Size: int64(len(mj)), ModTime: m.Created, Typeflag: tar.TypeReg,
	}); err != nil {
		return err
	}
	if _, err := w.tw.Write(mj); err != nil {
		return err
	}
	if keyring != nil {
		kj, err := json.Marshal(keyring)
		if err != nil {
			return err
		}
		if err := w.tw.WriteHeader(&tar.Header{
			Name: keyringTar, Mode: 0o600, Size: int64(len(kj)), ModTime: m.Created, Typeflag: tar.TypeReg,
		}); err != nil {
			return err
		}
		if _, err := w.tw.Write(kj); err != nil {
			return err
		}
	}

	prog := newProgress(h.RawSize)
	if hr != nil {
		for _, f := range hr.files {
			n, err := addHomeFile(w.tw, f)
			if err != nil {
				if isWriteError(err) {
					return err
				}
				warn("skipping ~/%s: %v", f.rel, err)
			}
			prog.add(n)
		}
	}
	if len(sysTar) > 0 {
		tr := tar.NewReader(bytes.NewReader(sysTar))
		for {
			hdr, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return err
			}
			hdr.Name = "system/" + hdr.Name
			if err := w.tw.WriteHeader(hdr); err != nil {
				return err
			}
			n, err := io.Copy(w.tw, tr)
			if err != nil {
				return err
			}
			prog.add(n)
		}
	}
	prog.done()
	if err := w.Close(); err != nil {
		return err
	}
	ok = true
	return os.Rename(tmp, out)
}

// writeErr marks errors of the archive itself, which abort the save, as
// opposed to errors reading one source file, which only skip that file.
type writeErr struct{ error }

func isWriteError(err error) bool {
	var we writeErr
	return errors.As(err, &we)
}

func addHomeFile(tw *tar.Writer, f homeFile) (int64, error) {
	var src *os.File
	if f.info.Mode().IsRegular() {
		var err error
		if src, err = os.Open(f.abs); err != nil {
			return 0, err
		}
		defer src.Close()
	}
	hdr, err := tar.FileInfoHeader(f.info, f.link)
	if err != nil {
		return 0, err
	}
	hdr.Name = "home/" + f.rel
	if f.info.IsDir() {
		hdr.Name += "/"
	}
	hdr.Uname, hdr.Gname = "", ""
	if err := tw.WriteHeader(hdr); err != nil {
		return 0, writeErr{err}
	}
	if src == nil {
		return 0, nil
	}
	if err := copyExact(tw, src, hdr.Size); err != nil {
		return 0, writeErr{err}
	}
	return hdr.Size, nil
}

func fileEntryOf(f homeFile) FileEntry {
	e := FileEntry{Path: f.rel, Secret: f.secret}
	switch {
	case f.info.IsDir():
		e.Type = "d"
	case f.link != "":
		e.Type = "l"
	default:
		e.Size = f.info.Size()
	}
	return e
}

func printHomeSummary(hr *homeResult, limit int64) {
	var files, secrets int
	var size int64
	units := map[string]int64{}
	for _, f := range hr.files {
		if f.info.Mode().IsRegular() {
			files++
			size += f.info.Size()
			units[f.unit] += f.info.Size()
		}
		if f.secret && !f.info.IsDir() {
			secrets++
		}
	}
	info("%d files (%s), %d of them secret", files, humanSize(size), secrets)

	type us struct {
		name string
		size int64
	}
	var top []us
	for n, s := range units {
		top = append(top, us{n, s})
	}
	sort.Slice(top, func(i, j int) bool { return top[i].size > top[j].size })
	if len(top) > 8 {
		top = top[:8]
	}
	if len(top) > 0 {
		info("largest:")
		for _, t := range top {
			info("  %9s  ~/%s", humanSize(t.size), t.name)
		}
	}
	if len(hr.skipped) > 0 {
		info("skipped (over %s, force with --include or raise --auto-limit):", humanSize(limit))
		for _, s := range hr.skipped {
			info("  >%8s  ~/%s", humanSize(s.Size), s.Path)
		}
	}
}

func outputPath(o, home string) (string, error) {
	name := time.Now().Format("02_Jan_2006_15:04")
	if o == "" {
		return uniquePath(filepath.Join(home, "hops", name), ".hop"), nil
	}
	o, err := filepath.Abs(expandHome(o, home))
	if err != nil {
		return "", err
	}
	if st, err := os.Stat(o); err == nil && st.IsDir() {
		return uniquePath(filepath.Join(o, name), ".hop"), nil
	}
	if _, err := os.Stat(o); err == nil {
		return "", fmt.Errorf("%s already exists", o)
	}
	return o, nil
}

// uniquePath returns base+ext, or base_2+ext, base_3+ext... if it exists.
func uniquePath(base, ext string) string {
	p := base + ext
	for i := 2; ; i++ {
		if _, err := os.Lstat(p); errors.Is(err, os.ErrNotExist) {
			return p
		}
		p = fmt.Sprintf("%s_%d%s", base, i, ext)
	}
}

func zstdLevel(s string) (zstd.EncoderLevel, error) {
	switch s {
	case "fast", "fastest":
		return zstd.SpeedFastest, nil
	case "default":
		return zstd.SpeedDefault, nil
	case "better", "":
		return zstd.SpeedBetterCompression, nil
	case "best":
		return zstd.SpeedBestCompression, nil
	}
	return 0, fmt.Errorf("unknown compression level %q (use fast, default, better or best)", s)
}

type fileConfig struct {
	includes, excludes []string
	autoLimit          string
}

// loadConfig reads ~/.config/dishop/config if it exists.
func loadConfig(home string) (fileConfig, error) {
	var c fileConfig
	path := filepath.Join(home, ".config/dishop/config")
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, _ := strings.Cut(line, " ")
		val = strings.TrimSpace(val)
		switch key {
		case "include":
			c.includes = append(c.includes, val)
		case "exclude":
			c.excludes = append(c.excludes, val)
		case "auto-limit":
			c.autoLimit = val
		default:
			return c, fmt.Errorf("%s:%d: unknown setting %q", path, n, key)
		}
	}
	return c, sc.Err()
}

// runningBrowsers lists browsers and mail clients that keep their profile
// databases open.
func runningBrowsers() []string {
	names := map[string]string{
		"brave": "Brave", "chrome": "Chrome", "chromium": "Chromium", "vivaldi-bin": "Vivaldi",
		"msedge": "Edge", "opera": "Opera", "firefox": "Firefox", "librewolf": "LibreWolf",
		"zen": "Zen", "zen-bin": "Zen", "floorp": "Floorp", "waterfox": "Waterfox",
		"thunderbird": "Thunderbird",
	}
	found := map[string]bool{}
	dirs, _ := filepath.Glob("/proc/[0-9]*/comm")
	for _, d := range dirs {
		b, err := os.ReadFile(d)
		if err != nil {
			continue
		}
		if n, ok := names[strings.TrimSpace(string(b))]; ok {
			found[n] = true
		}
	}
	var res []string
	for n := range found {
		res = append(res, n)
	}
	sort.Strings(res)
	if len(res) == 1 {
		res[0] += " is"
	} else if len(res) > 1 {
		res[len(res)-1] += " are"
	}
	return res
}

func orNone(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// progress prints a single updating line while writing.
type progress struct {
	total, done_ int64
	last         time.Time
	tty          bool
}

func newProgress(total int64) *progress {
	return &progress{total: total, tty: term.IsTerminal(int(os.Stdout.Fd()))}
}

func (p *progress) add(n int64) {
	p.done_ += n
	if !p.tty || time.Since(p.last) < 200*time.Millisecond {
		return
	}
	p.last = time.Now()
	pct := 100.0
	if p.total > 0 {
		pct = float64(p.done_) * 100 / float64(p.total)
	}
	fmt.Printf("\r   %5.1f%%  %s / %s   ", min(pct, 100), humanSize(p.done_), humanSize(p.total))
}

func (p *progress) done() {
	if p.tty {
		fmt.Print("\r\x1b[K")
	}
}
