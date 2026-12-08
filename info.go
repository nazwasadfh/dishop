package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
)

const infoUsage = `Usage: dishop info [options] FILE

Show what a .hop file contains.

Options:
      --header      show only the unencrypted header (no passphrase needed)
      --files       list every saved file
      --packages    list every saved package
      --junk        list the saved items that look unnecessary
`

func cmdInfo(args []string) error {
	var headerOnly, files, packages, junk bool
	fset := flag.NewFlagSet("info", flag.ContinueOnError)
	fset.Usage = func() { fmt.Fprint(os.Stderr, infoUsage) }
	fset.BoolVar(&headerOnly, "header", false, "")
	fset.BoolVar(&files, "files", false, "")
	fset.BoolVar(&packages, "packages", false, "")
	fset.BoolVar(&junk, "junk", false, "")
	pos, err := parseArgs(fset, args)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		fset.Usage()
		return errors.New("info needs exactly one file")
	}
	file := pos[0]

	h, err := readHopHeader(file)
	if err != nil {
		return err
	}
	st, err := os.Stat(file)
	if err != nil {
		return err
	}
	step("%s", file)
	info("created:   %s on %s@%s (%s)", h.Created.Local().Format("02 Jan 2006 15:04"), h.User, h.Hostname, h.Distro)
	info("sections:  %s", strings.Join(h.Sections, ", "))
	info("files:     %d, %s uncompressed, %s on disk", h.Files, humanSize(h.RawSize), humanSize(st.Size()))
	info("encrypted: %v", h.Encrypted)
	if headerOnly {
		return nil
	}

	pass, err := passphraseFor(h)
	if err != nil {
		return err
	}
	m, err := readManifest(file, pass)
	if err != nil {
		return err
	}
	printOverview(file, h, m)
	if len(m.Skipped) > 0 {
		info("skipped when saving:")
		for _, s := range m.Skipped {
			info("  >%8s  ~/%s (%s)", humanSize(s.Size), s.Path, s.Reason)
		}
	}

	if len(m.Junk) > 0 {
		info("leftovers: %s look unnecessary (see --junk)", plural(len(m.Junk), "item"))
	}
	if junk {
		step("Probably unnecessary")
		for _, j := range m.Junk {
			fmt.Println("   " + j.describe())
		}
	}

	if packages && m.Packages != nil {
		step("Packages")
		var native []string
		for _, p := range m.Packages.Native {
			native = append(native, p.Name)
		}
		fmt.Printf("   %s (%d):\n", bold("repositories"), len(native))
		printWrapped(native)
		fmt.Printf("   %s (%d):\n", bold("foreign/AUR"), len(m.Packages.Foreign))
		printWrapped(m.Packages.Foreign)
		if fp := m.Packages.Flatpak; fp != nil {
			var ids []string
			for _, a := range fp.Apps {
				ids = append(ids, a.ID)
			}
			fmt.Printf("   %s (%d):\n", bold("Flatpak"), len(ids))
			printWrapped(ids)
		}
		eds := make([]string, 0, len(m.Packages.Editors))
		for ed := range m.Packages.Editors {
			eds = append(eds, ed)
		}
		sort.Strings(eds)
		for _, ed := range eds {
			fmt.Printf("   %s (%d):\n", bold(ed+" extensions"), len(m.Packages.Editors[ed]))
			printWrapped(m.Packages.Editors[ed])
		}
	}

	if files {
		step("Files")
		flags := func(f FileEntry) string {
			var fl []string
			if f.Secret {
				fl = append(fl, "secret")
			}
			if f.Risky {
				fl = append(fl, "risky")
			}
			if len(fl) == 0 {
				return ""
			}
			return dim(" [" + strings.Join(fl, ",") + "]")
		}
		if m.System != nil {
			for _, f := range m.System.Files {
				fmt.Printf("%9s  /%s%s\n", sizeCol(f), f.Path, flags(f))
			}
		}
		for _, f := range m.Home {
			fmt.Printf("%9s  ~/%s%s\n", sizeCol(f), f.Path, flags(f))
		}
	}
	return nil
}

func sizeCol(f FileEntry) string {
	switch f.Type {
	case "d":
		return "dir"
	case "l":
		return "link"
	}
	return humanSize(f.Size)
}
