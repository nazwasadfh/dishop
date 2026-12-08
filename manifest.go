package main

import "time"

// Section names. A .hop file holds any combination of them.
const (
	secPackages = "packages"
	secDotfiles = "dotfiles"
	secSystem   = "system"
	secSecrets  = "secrets"
)

var allSections = []string{secPackages, secDotfiles, secSystem, secSecrets}

// Manifest describes everything stored in a .hop file. It is the first entry
// of the archive (manifest.json), so restore can plan before it reads any file.
type Manifest struct {
	Format   int          `json:"format"`
	Dishop   string       `json:"dishop"`
	Created  time.Time    `json:"created"`
	Host     HostInfo     `json:"host"`
	Sections []string     `json:"sections"`
	Packages *Packages    `json:"packages,omitempty"`
	System   *SystemInfo  `json:"system,omitempty"`
	Home     []FileEntry  `json:"home,omitempty"`
	Skipped  []SkippedDir `json:"skipped,omitempty"`
	// Keyring summarizes the exported keyring; its secrets are in keyring.json.
	Keyring *KeyringInfo `json:"keyring,omitempty"`
	// Junk lists saved items that are probably not needed anymore.
	Junk []JunkItem `json:"junk,omitempty"`
}

func (m *Manifest) has(section string) bool {
	for _, s := range m.Sections {
		if s == section {
			return true
		}
	}
	return false
}

type HostInfo struct {
	Hostname string `json:"hostname"`
	User     string `json:"user"`
	UID      int    `json:"uid"`
	Home     string `json:"home"`
	Distro   string `json:"distro"`
	DistroID string `json:"distro_id"`
	Kernel   string `json:"kernel"`
	Desktop  string `json:"desktop,omitempty"`
}

type Packages struct {
	// Native are explicitly installed packages from sync repositories.
	Native []Pkg `json:"native"`
	// Foreign are explicitly installed packages not found in any repository (AUR, local builds).
	Foreign []string `json:"foreign"`
	// Repos are the repositories configured in pacman.conf.
	Repos   []string `json:"repos"`
	Flatpak *Flatpak `json:"flatpak,omitempty"`
	// Editors maps an editor binary (code, codium, ...) to its installed extensions.
	Editors map[string][]string `json:"editors,omitempty"`
}

type Pkg struct {
	Name string `json:"name"`
	Repo string `json:"repo,omitempty"`
}

type Flatpak struct {
	Remotes []FlatpakRemote `json:"remotes"`
	Apps    []FlatpakApp    `json:"apps"`
}

type FlatpakRemote struct {
	Name         string `json:"name"`
	URL          string `json:"url"`
	Installation string `json:"installation"`
}

type FlatpakApp struct {
	ID           string `json:"id"`
	Origin       string `json:"origin"`
	Installation string `json:"installation"`
}

type SystemInfo struct {
	// Files are paths relative to / (etc/pacman.conf, ...).
	Files []FileEntry `json:"files"`
	// Services are enabled system units, including template instances.
	Services       []string `json:"services"`
	DisplayManager string   `json:"display_manager,omitempty"`
	UserServices   []string `json:"user_services,omitempty"`
	Groups         []string `json:"groups,omitempty"`
	Shell          string   `json:"shell,omitempty"`
	Timezone       string   `json:"timezone,omitempty"`
}

// FileEntry is one archived path. Short JSON keys keep big manifests small.
type FileEntry struct {
	Path   string `json:"p"`
	Size   int64  `json:"s,omitempty"`
	Type   string `json:"t,omitempty"` // "" regular file, "d" directory, "l" symlink
	Secret bool   `json:"x,omitempty"`
	Risky  bool   `json:"r,omitempty"`
}

// SkippedDir is a directory left out of the snapshot, reported so the user can force it in.
type SkippedDir struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	Reason string `json:"reason"`
}
