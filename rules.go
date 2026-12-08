package main

import (
	"path"
	"strings"
)

// Patterns are slash-separated globs matched against paths relative to the
// home directory (or to / for system files). "*" matches inside one path
// component, "**" matches any number of components. A pattern without a
// slash matches a file or directory of that name anywhere.

// defaultHomeExcludes lists caches and other data that is large, rebuilt
// automatically, or tied to the old machine.
var defaultHomeExcludes = []string{
	// Generic caches, logs and build leftovers, wherever they are.
	"Cache", "cache", "Caches", "caches", "CacheStorage", "Code Cache", "GPUCache",
	"GrShaderCache", "GraphiteDawnCache", "DawnCache", "DawnGraphiteCache",
	"DawnWebGPUCache", "ShaderCache", "shader-cache", "CachedData",
	"CachedExtensions", "CachedExtensionVSIXs", "CachedProfilesData",
	"Service Worker", "blob_storage", "IndexedDB", "File System",
	"Crashpad", "Crash Reports", "crashes", "minidumps", "logs", "*.log", "*.log.[0-9]", "LOG", "LOG.old",
	"node_modules", "__pycache__", "*.pyc", ".pytest_cache", ".mypy_cache", ".ruff_cache",
	"*.swp", "*.hop", "*.hop.part", "*cache", "*Cache", "*.cache", "*cache.sqlite*",
	".tmp", "tmp", "temp", "Temp",
	// Locks and sockets of running programs.
	"SingletonLock", "SingletonSocket", "SingletonCookie", ".parentlock", "lock",
	// Chromium-based browsers: downloadable components and models.
	"optimization_guide_*", "Safe Browsing*", "component_crx_cache", "extensions_crx_cache",
	"OnDeviceHeadSuggestModel", "screen_ai", "WasmTtsEngine", "OptimizationHints",
	"BrowserMetrics*", "Download Service", "VideoDecodeStats", "hyphen-data", "MEIPreload",
	"Subresource Filter", "segmentation_platform", "ZxcvbnData", "TrustTokenKeyCommitments",
	"CertificateRevocation", "FirstPartySetsPreloaded", "OriginTrials", "PKIMetadata",
	"SSLErrorAssistant", "Crowd Deny", "FileTypePolicies", "MaskedDomainListPreloaded",
	"AutofillStates", "PrivacySandboxAttestationsPreloaded", "TpcdMetadata",
	"CookieReadinessList", "OpenCookieDatabase", "WidevineCdm", "*_model_store",
	// Brave: components (32-letter ids), the bundled Tor client and adblock lists.
	".config/BraveSoftware/*/????????????????????????????????", ".config/BraveSoftware/*/tor",
	// Firefox-based browsers: caches and telemetry. Site storage is skipped,
	// extension storage (moz-extension+++...) is kept.
	"cache2", "startupCache", "thumbnails", "datareporting", "saved-telemetry-pings",
	"safebrowsing", "gmp-*", "suggest.sqlite*", "**/storage/default/http*", "**/storage/temporary",
	"**/storage/to-be-removed",
	// VS Code and its forks: per-workspace state and local history.
	"workspaceStorage", "**/User/History",

	// Whole directories that are re-downloaded, rebuilt or far too big.
	".cache", ".local/share/Trash", ".local/share/Steam", ".steam", ".steampath", ".steampid",
	".local/share/flatpak", ".local/share/containers", ".local/share/docker",
	".local/share/baloo", ".local/share/akonadi", ".local/share/gvfs-metadata",
	".local/share/libvirt", ".local/share/gnome-boxes", ".local/share/bottles",
	".local/share/lutris", ".local/share/umu", ".local/share/waydroid",
	".local/share/virtualenv", ".local/share/pnpm", ".local/share/uv", ".local/share/pipx", ".local/share/nvim/lazy",
	".local/share/nvim/mason", ".local/share/nvim/site/parser", ".local/share/Zeal", ".local/share/dishop",
	".local/share/Trash", ".local/lib",
	".cargo", ".rustup", ".npm", ".bun", ".deno", ".yarn", ".pnpm-store", ".gradle", ".m2",
	".nuget", ".dotnet", ".conda", ".ollama", ".lmstudio", ".wine", ".java", ".android",
	".nv", ".ccache", ".pyenv", ".nvm", ".sdkman", ".vagrant.d", ".minikube",
	".platformio", ".arduino15", ".espressif", ".gem", ".cpan", ".opam", ".stack",
	".ghcup", ".cabal", ".julia", ".rye", ".dbus", ".gvfs", ".Trash-*", ".snapshots",
	".vscode/extensions", ".vscode-oss/extensions", ".cursor/extensions",
	".windsurf/extensions", ".thunderbird/*/ImapMail",
	".var/app/*/cache", ".var/app/*/.ld.so",
	// Session files tied to the old machine.
	".xsession-errors*", ".zcompdump*", ".Xauthority", ".ICEauthority", ".wget-hsts",
	".sudo_as_admin_successful", ".esd_auth", ".pulse-cookie", ".lesshst",
}

// homeKnown are always kept, however big they are (after the excludes above).
var homeKnown = []string{
	".config/BraveSoftware", ".config/google-chrome*", ".config/chromium",
	".config/vivaldi*", ".config/microsoft-edge*", ".config/opera*", ".config/thorium",
	".mozilla", ".config/mozilla", ".librewolf", ".zen", ".waterfox", ".floorp", ".thunderbird",
	".ssh", ".gnupg", ".password-store", ".pki",
	".local/share/fonts", ".local/share/applications", ".local/share/icons",
	".local/share/themes", ".local/share/keyrings", ".local/share/kwalletd",
	".local/share/color-schemes", ".local/share/plasma", ".local/share/konsole",
	".local/share/kxmlgui5", ".local/share/aurorae", ".local/share/wallpapers",
	".local/share/backgrounds", ".local/bin", ".fonts", ".themes", ".icons",
	".config/dconf",
}

// homeSecrets are keys, tokens, keyrings and saved browser logins. They are
// kept only with the secrets section and make the .hop encrypted.
var homeSecrets = []string{
	".ssh", ".gnupg", ".password-store", ".pki", ".local/share/keyrings",
	".local/share/kwalletd", ".netrc", ".git-credentials", ".docker/config.json",
	".kube", ".aws", ".config/gh/hosts.yml", ".config/rclone/rclone.conf",
	"**/Login Data", "**/Login Data-journal", "**/Login Data For Account*",
	"**/Cookies", "**/Cookies-journal", "**/Web Data", "**/Web Data-journal",
	"**/logins.json", "**/logins-backup.json", "**/key4.db", "**/cookies.sqlite*",
}

// systemExcludes are never saved: they identify the old machine, are
// generated, or would break the new install.
var systemExcludes = []string{
	"etc/passwd", "etc/passwd-", "etc/group", "etc/group-", "etc/shadow*", "etc/gshadow*",
	"etc/subuid*", "etc/subgid*", "etc/fstab", "etc/crypttab", "etc/machine-id",
	"etc/machine-info", "etc/hostname", "etc/hostid", "etc/mtab", "etc/ld.so.cache",
	"etc/localtime", "etc/adjtime", "etc/.pwd.lock", "etc/.updated", "etc/resolv.conf",
	"etc/os-release", "etc/*-release", "etc/shells", "etc/pacman.d/gnupg",
	"etc/ssh/ssh_host_*", "etc/ca-certificates/extracted", "etc/ssl/certs",
	"etc/udev/hwdb.bin", "etc/mkinitcpio.d", "etc/lvm/archive", "etc/lvm/backup",
	"etc/zfs/zpool.cache", "etc/docker/key.json", "etc/.git", "etc/.etckeeper",
	"etc/xml/catalog", "etc/texmf/ls-R", "etc/secureboot", "etc/printcap",
	"etc/blkid.tab", "etc/brlapi.key", "etc/NetworkManager/NetworkManager-intern.conf",
	"etc/systemd/system/*.wants", "etc/systemd/system/*.requires",
	"etc/systemd/system/*.upholds", "etc/systemd/user/*.wants",
	"etc/systemd/system/display-manager.service", "etc/systemd/system/dbus-*.service",
	"etc/systemd/system/default.target", "etc/pki/fwupd*", "etc/cups/subscriptions.conf*",
	"**/*.pacnew", "**/*.pacsave", "**/*.pacorig", "**/*.dishop-bak", "**/*~",
}

// systemRisky are boot, login and package-manager files. Restoring them on a
// different distro can break booting or updates, so restore asks one by one
// and defaults to "no".
var systemRisky = []string{
	"etc/pacman.conf", "etc/pacman.d", "etc/mkinitcpio.conf", "etc/mkinitcpio.conf.d",
	"etc/dracut.conf", "etc/dracut.conf.d", "etc/default/grub", "etc/default/grub-btrfs",
	"etc/grub.d", "etc/kernel", "etc/cmdline.d", "etc/sudoers", "etc/sudoers.d",
	"etc/pam.d", "etc/security/pam_*", "etc/hosts", "etc/nsswitch.conf", "etc/X11/xorg.conf",
	"etc/X11/xorg.conf.d/*nvidia*", "etc/X11/xorg.conf.d/*amd*", "etc/X11/xorg.conf.d/*intel*",
	"etc/X11/xorg.conf.d/*radeon*", "etc/X11/xorg.conf.d/*modesetting*", "etc/X11/xorg.conf.d/*gpu*",
	"etc/X11/xorg.conf.d/*monitor*", "etc/X11/xorg.conf.d/*screen*", "etc/X11/xorg.conf.d/*device*",
	"etc/modprobe.d", "etc/modules-load.d", "etc/snapper",
	"etc/conf.d/snapper", "etc/tpm2-tss", "etc/plymouth", "etc/crypttab.initramfs",
	"etc/sbctl", "etc/limine*", "etc/refind*", "etc/systemd/boot", "etc/booster.yaml",
}

var systemSecrets = []string{
	"etc/NetworkManager/system-connections", "var/lib/iwd", "etc/wireguard",
	"etc/ppp/*-secrets", "etc/openvpn", "etc/ipsec.secrets", "etc/samba/private",
}

// systemExtraDirs are read in addition to /etc.
var systemExtraDirs = []string{"/var/lib/iwd"}

// distroSpecific matches packages that belong to the old distro or are custom
// kernels. When they are missing from the new system's repositories they are
// skipped instead of being built from the AUR.
var distroSpecific = []string{
	"cachyos-*", "*-cachyos", "linux-cachyos*", "garuda-*", "endeavouros-*", "eos-*",
	"manjaro-*", "artix-*", "arcolinux-*", "rebornos-*", "chaotic-*", "blackarch-*",
	"*-keyring", "*-mirrorlist", "linux-xanmod*", "linux-tkg*", "linux-lqx*",
	"linux-clear*", "linux-mainline*", "linux-git*", "linux-rt*", "linux-vfio*",
}

// rules is a compiled pattern list.
type rules struct {
	pats [][]string
}

func newRules(lists ...[]string) *rules {
	r := &rules{}
	for _, l := range lists {
		for _, p := range l {
			p = strings.Trim(strings.TrimSpace(p), "/")
			if p == "" {
				continue
			}
			if !strings.Contains(p, "/") {
				p = "**/" + p
			}
			r.pats = append(r.pats, strings.Split(p, "/"))
		}
	}
	return r
}

// match reports whether rel itself matches a pattern.
func (r *rules) match(rel string) bool {
	parts := strings.Split(rel, "/")
	for _, p := range r.pats {
		if matchParts(p, parts) {
			return true
		}
	}
	return false
}

// matchSelfOrParent reports whether rel or one of its parent directories matches.
func (r *rules) matchSelfOrParent(rel string) bool {
	parts := strings.Split(rel, "/")
	for i := len(parts); i > 0; i-- {
		for _, p := range r.pats {
			if matchParts(p, parts[:i]) {
				return true
			}
		}
	}
	return false
}

func matchParts(pat, parts []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			if len(pat) == 1 {
				return true
			}
			for i := 0; i <= len(parts); i++ {
				if matchParts(pat[1:], parts[i:]) {
					return true
				}
			}
			return false
		}
		if len(parts) == 0 {
			return false
		}
		if ok, _ := path.Match(pat[0], parts[0]); !ok {
			return false
		}
		pat, parts = pat[1:], parts[1:]
	}
	return len(parts) == 0
}

var (
	homeSecretRules   = newRules(homeSecrets)
	homeKnownRules    = newRules(homeKnown)
	systemSecretRules = newRules(systemSecrets)
	systemRiskyRules  = newRules(systemRisky)
	distroRules       = newRules(distroSpecific)
)

func isDistroSpecific(pkg string) bool { return distroRules.match(pkg) }

// unitOf returns the directory a home path is accounted to when applying the
// automatic size limit: a child of ~/.config, ~/.local/share, ~/.local/state,
// ~/.var/app, or a top-level entry of the home directory.
func unitOf(rel string) string {
	parts := strings.Split(rel, "/")
	n := 1
	switch parts[0] {
	case ".config":
		n = 2
	case ".local", ".var":
		n = 2
		if len(parts) > 1 && (parts[1] == "share" || parts[1] == "state" || parts[1] == "app") {
			n = 3
		}
	}
	n = min(n, len(parts))
	return strings.Join(parts[:n], "/")
}
