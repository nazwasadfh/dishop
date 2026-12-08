package main

import (
	"bytes"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

type homeOptions struct {
	home      string
	dotfiles  bool     // keep regular configuration files
	secrets   bool     // keep keys, keyrings and browser logins
	includes  []string // paths relative to home that are always kept
	excludes  []string // extra exclude patterns
	autoLimit int64    // skip automatic directories bigger than this (0 = no limit)
	skipAbs   []string // absolute paths never to read (the output file)
}

type homeFile struct {
	rel    string
	abs    string
	info   fs.FileInfo
	link   string
	secret bool
	unit   string
}

type homeResult struct {
	files    []homeFile
	skipped  []SkippedDir
	unitSize map[string]int64
}

type homeCollector struct {
	o        homeOptions
	excl     *rules
	seen     map[string]bool
	skipAbs  map[string]bool
	files    []homeFile
	linkDirs []string
	// Running size per unit, so a directory over the automatic limit is cut
	// off while walking instead of being read completely.
	unitSize  map[string]int64
	over      map[string]bool
	unlimited map[string]bool
}

// collectHome walks the hidden entries of the home directory (plus the
// forced includes and the targets of symlinks that point elsewhere inside
// home) and decides what goes into the snapshot.
func collectHome(o homeOptions) (*homeResult, error) {
	c := &homeCollector{
		o:         o,
		excl:      newRules(defaultHomeExcludes, o.excludes),
		seen:      map[string]bool{},
		skipAbs:   toSet(o.skipAbs),
		unitSize:  map[string]int64{},
		over:      map[string]bool{},
		unlimited: map[string]bool{},
	}

	// Forced includes first, so their files are not filtered by the excludes
	// that would apply to them through a parent directory.
	for _, inc := range o.includes {
		c.walk(inc, inc, true)
	}
	entries, err := os.ReadDir(o.home)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			c.walk(e.Name(), "", false)
		}
	}
	// Dotfile managers (stow, chezmoi symlink mode, a ~/dotfiles repo) leave
	// symlinks pointing into non-hidden folders. Keep their targets too.
	for i := 0; i < len(c.linkDirs); i++ {
		c.walk(c.linkDirs[i], c.linkDirs[i], false)
	}
	if o.dotfiles {
		c.addReferencedImages()
	}

	res := &homeResult{unitSize: c.unitSize}
	for u := range c.over {
		res.skipped = append(res.skipped, SkippedDir{Path: u, Size: c.unitSize[u], Reason: "larger than the automatic limit"})
	}
	for _, f := range c.files {
		if c.over[f.unit] && !c.isForced(f.rel) {
			continue
		}
		res.files = append(res.files, f)
	}
	sort.Slice(res.files, func(i, j int) bool { return res.files[i].rel < res.files[j].rel })
	sort.Slice(res.skipped, func(i, j int) bool { return res.skipped[i].Size > res.skipped[j].Size })
	return res, nil
}

func (c *homeCollector) isForced(rel string) bool {
	for _, inc := range c.o.includes {
		if within(rel, inc) {
			return true
		}
	}
	return false
}

// isUnlimited reports whether the automatic size limit does not apply to unit.
func (c *homeCollector) isUnlimited(unit string) bool {
	v, ok := c.unlimited[unit]
	if !ok {
		v = c.o.autoLimit <= 0 || unit == refUnit || homeKnownRules.matchSelfOrParent(unit) || c.isForced(unit)
		c.unlimited[unit] = v
	}
	return v
}

// walk adds root (relative to home) and everything below it. An empty unit
// means "derive the unit from the path". A forced root is kept even if an
// exclude pattern matches the root itself.
func (c *homeCollector) walk(root, unit string, forced bool) {
	absRoot := filepath.Join(c.o.home, root)
	filepath.WalkDir(absRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				warn("cannot read %s: %v", p, err)
			}
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(c.o.home, p)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		skip := func() error {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if c.seen[rel] {
			return skip()
		}
		c.seen[rel] = true
		if c.skipAbs[p] || (!(forced && p == absRoot) && c.excl.match(rel)) {
			return skip()
		}
		secret := homeSecretRules.matchSelfOrParent(rel)
		if secret && !c.o.secrets {
			return skip()
		}
		t := d.Type()
		isLink := t&fs.ModeSymlink != 0
		if !t.IsDir() && !t.IsRegular() && !isLink {
			return nil // sockets, pipes, devices
		}
		u := unit
		if u == "" {
			u = unitOf(rel)
		}
		if c.over[u] {
			return skip()
		}
		if !secret && !c.o.dotfiles {
			return nil // keep descending: secrets may live below
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if info.Mode().IsRegular() {
			c.unitSize[u] += info.Size()
			if c.unitSize[u] > c.o.autoLimit && !c.isUnlimited(u) {
				c.over[u] = true
				return nil
			}
		}
		f := homeFile{rel: rel, abs: p, info: info, secret: secret, unit: u}
		if isLink {
			f.link, _ = os.Readlink(p)
			c.noteLink(p, f.link)
		}
		c.files = append(c.files, f)
		return nil
	})
}

// noteLink remembers the target of a symlink when it is a directory or file
// inside home that the normal walk would not reach.
func (c *homeCollector) noteLink(p, link string) {
	if !c.o.dotfiles || link == "" {
		return
	}
	if !filepath.IsAbs(link) {
		link = filepath.Join(filepath.Dir(p), link)
	}
	target, err := filepath.EvalSymlinks(link)
	if err != nil || target == c.o.home || !within(target, c.o.home) {
		return
	}
	rel, err := filepath.Rel(c.o.home, target)
	if err != nil {
		return
	}
	rel = filepath.ToSlash(rel)
	if strings.HasPrefix(rel, ".") || c.seen[rel] {
		return // hidden paths are walked anyway
	}
	if st, err := os.Stat(target); err == nil && st.IsDir() && !strings.Contains(rel, "/") {
		return // a whole top-level folder such as ~/Documents is user data, not configuration
	}
	c.linkDirs = append(c.linkDirs, rel)
}

// refUnit collects images referenced by configuration files.
const refUnit = "(referenced images)"

var imageRef = regexp.MustCompile(`(?i)(?:file://)?((?:~|\$HOME|/home/[^/\s"'<>]+)/[^\s"'<>]+?\.(?:png|jpe?g|webp|gif|bmp|svg|jxl|avif))`)

// addReferencedImages finds wallpapers, avatars and icons that configuration
// files point to (for example a wallpaper in ~/Pictures) and adds them, so
// the desktop looks the same after restoring.
func (c *homeCollector) addReferencedImages() {
	const maxScan = 256 << 10
	const maxImage = 64 << 20
	found := map[string]bool{}
	for _, f := range c.files {
		if f.secret || !f.info.Mode().IsRegular() || f.info.Size() > maxScan {
			continue
		}
		if !strings.HasPrefix(f.rel, ".config/") && !strings.HasPrefix(f.rel, ".local/share/plasma") && strings.Contains(f.rel, "/") {
			continue
		}
		data, err := os.ReadFile(f.abs)
		if err != nil || bytes.IndexByte(data[:min(len(data), 1024)], 0) >= 0 {
			continue
		}
		for _, m := range imageRef.FindAllSubmatch(data, -1) {
			p := string(m[1])
			if u, err := url.PathUnescape(p); err == nil {
				p = u
			}
			switch {
			case strings.HasPrefix(p, "~/"):
				p = filepath.Join(c.o.home, p[2:])
			case strings.HasPrefix(p, "$HOME/"):
				p = filepath.Join(c.o.home, p[6:])
			}
			found[filepath.Clean(p)] = true
		}
	}
	for p := range found {
		if !within(p, c.o.home) {
			continue
		}
		rel, err := filepath.Rel(c.o.home, p)
		if err != nil || c.seen[filepath.ToSlash(rel)] {
			continue
		}
		rel = filepath.ToSlash(rel)
		info, err := os.Lstat(p)
		if err != nil || !info.Mode().IsRegular() || info.Size() > maxImage || c.excl.match(rel) {
			continue
		}
		c.seen[rel] = true
		c.files = append(c.files, homeFile{rel: rel, abs: p, info: info, unit: refUnit})
	}
}
