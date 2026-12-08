# dishop

**dishop** moves your setup between Arch-based distributions (Arch, CachyOS,
EndeavourOS, Garuda, Manjaro, ...). `dishop save` puts your packages,
dotfiles, system configuration and secrets into one compact `.hop` file.
`dishop restore` installs and applies that file on a fresh system, so the
new system looks and behaves like the old one.

It is not a disk image. It keeps the things that make a system *yours*
and leaves out caches, games, toolchains and other data that can be
downloaded again. A typical `.hop` is a few hundred MB, not 30 GB.

```
$ dishop save
:: Collecting package lists
   372 repository packages, 33 foreign (AUR) packages, 1 Flatpak apps, 4 editors with extensions
:: Collecting system configuration
   102 files (16 boot/package-manager related), 20 enabled services, 8 groups, shell /bin/zsh, timezone Europe/Warsaw
:: Scanning home directory
   10977 files (981.9 MiB), 81 of them secret
...
done: saved /home/me/hops/08_Dec_2026_20:02.hop (481.7 MiB)

$ dishop restore 08_Dec_2026_20:02.hop      # on the new system
```

## What goes into a .hop

| Section    | Contents |
|------------|----------|
| `packages` | Explicitly installed repository packages (with the repository they came from), AUR/foreign packages, Flatpak apps and remotes, extensions of VS Code, VSCodium, Code - OSS, Cursor and Windsurf. Only names are stored, never package files. |
| `dotfiles` | Hidden files and folders in your home directory: `~/.config`, `~/.local/share`, `~/.local/bin`, `~/.local/state`, shell rc files, fonts, themes, icons, Flatpak app config (`~/.var/app`), and browser profiles (Brave, Chrome, Chromium, Vivaldi, Edge, Opera, Firefox, LibreWolf, Zen, Floorp, Waterfox, Thunderbird). Also wallpapers and other images that your config files point to, and the targets of symlinks from dotfile managers such as stow. |
| `system`   | Files in `/etc` that you changed (edited package config files) or added (files no package owns), `/var/lib/iwd`, enabled systemd services (template instances included), the display manager, your user groups, login shell and timezone. |
| `secrets`  | `~/.ssh`, `~/.gnupg`, `~/.password-store`, `~/.pki`, the decrypted keyring (see below), KWallet files, saved browser passwords and cookies (so you stay logged in), `.netrc`, `.git-credentials`, the `gh`, Docker, kube, AWS and rclone credentials, and the Wi-Fi/VPN passwords of NetworkManager, iwd and WireGuard. |

Each section can be turned off: `--no-packages`, `--no-dotfiles`, `--no-system`, `--no-secrets`.

### Keeping it small

dishop never saves your personal folders (`~/Documents`, `~/Pictures`,
`~/Downloads`, ...); copy those as usual. Inside the hidden folders it skips:

- caches of every kind (`Cache`, `GPUCache`, `Code Cache`, `cache2`, `*cache`, `~/.cache`, ...), logs, crash dumps, temp folders
- data that is downloaded again: browser components and models, Brave's
  bundled Tor, Firefox site storage, Neovim plugins (`lazy`, `mason`,
  treesitter parsers), VS Code extension files (the list of extensions is
  saved instead)
- big runtimes and toolchains: `~/.cargo`, `~/.rustup`, `~/.npm`, `~/.gradle`, `~/.m2`, `~/.conda`, `~/.ollama`, Wine prefixes, uv/pipx ...
- Steam, Lutris, Bottles, Flatpak runtimes, containers, VMs, Trash

Beyond that there is no hard size limit, only a soft rule. Each
application folder (a child of `~/.config`, `~/.local/share`,
`~/.local/state` or `~/.var/app`, or a hidden folder directly in `~`) that
is larger than **100 MB** after these exclusions is skipped. dishop then
tells you what it skipped:

```
   skipped (over 100.0 MiB, force with --include or raise --auto-limit):
     >582.1 MiB  ~/.config/discord
     >  1.4 GiB  ~/.minecraft
```

Browser profiles, keyrings, fonts, themes and `~/.local/bin` are exempt
from this rule. Use `--include ~/.minecraft` to keep a folder anyway, or
`--auto-limit 0` to turn the rule off.

## Leftovers (anti-junk)

Old systems collect leftovers. While saving, dishop marks items that are
probably not needed anymore:

- **app folders without an app**: a child of `~/.config`, `~/.local/share`,
  `~/.local/state`, or a hidden folder in `~`, whose name matches no
  installed package, no program in `PATH`, no desktop entry and no Flatpak
  (for example `~/.config/deluge` after uninstalling Deluge)
- **Flatpak data** in `~/.var/app/<id>` of apps that are not installed
- **backup and temporary copies**: `*.bak`, `*.old`, `*.orig`, `*.save`, `*~`, ...
- **/etc leftovers**: files and folders no package owns and no installed app uses, plus backup copies such as `/etc/default/grub.bak`
- **packages**: `-debug` packages, and explicitly installed packages
  that nothing depends on and whose programs have not run for six months.
  The last check relies on file access times, so it is skipped when `/usr`
  is mounted with `noatime`.

Leftovers are still saved, so nothing is lost. During the restore, dishop
lists each one with the reason, its size and when it last changed, and
asks whether to restore it. The default is **no**:

```
:: Probably unnecessary
   66 saved items look like leftovers. Answer y to restore one anyway;
   a = restore this and all remaining, s = skip this and all remaining.
?   ~/.config/deluge (no installed app matches this name, 6 files, 5.8 KiB, last changed Jul 2026) restore? [y/N/a/s]
?   ~/.config/starship.toml.bak (backup or temporary copy, 2.4 KiB, last changed Nov 2026) restore? [y/N/a/s]
?   package yay-bin-debug (debug symbols) restore? [y/N/a/s]
```

With `--yes` all leftovers are skipped. `--keep-junk` restores them
without asking. `dishop info --junk FILE` lists them.

The name check is deliberately lenient: when in doubt, a folder counts as
used. Desktop-wide files (`kdeglobals`, `gtk-3.0`, `mimeapps.list`,
shell histories, ...) are never marked.

## Keyring

Browsers based on Chromium (Brave, Chrome, Vivaldi, ...) and many apps
(VS Code, Discord, GNOME Online Accounts, ...) encrypt their saved
passwords and tokens with a key kept in the keyring. The keyring files
themselves are encrypted with your login password, so copying them to a
system with another password leaves them locked and the browser cannot
read its saved logins.

dishop therefore exports the keyring **decrypted** through the Secret
Service API (GNOME Keyring, KWallet 6, KeePassXC), stores it inside the
encrypted `.hop` and adds every entry to the keyring of the new system,
which is unlocked by its own login password. A locked keyring is unlocked
first, so the desktop may show its password dialog. The keyring files
(`~/.local/share/keyrings/*.keyring`) are then left out. Entries for the
same app are replaced on restore, so importing twice creates no
duplicates.

The keyring service runs only inside a desktop session. If you restore
from a text console, the restore says so; log in to the desktop afterwards
and run `dishop restore --only keyring FILE`.

When no keyring service is running during the save, or with
`--keyring-files`, the encrypted keyring files are copied instead. They
then unlock with the old login password only.

## Encryption

When a `.hop` contains secrets (the default), its contents are encrypted
with [age](https://age-encryption.org) using a passphrase (scrypt), and
the file is created with mode `0600`. Only a small plain-text header with
the date, hostname, distro and file count is left readable. This lets
`dishop info --header` work without the passphrase.

- `--no-secrets` leaves secrets out; the file is then not encrypted unless you pass `--encrypt`.
- `--no-encrypt` stores secrets without encryption. Avoid it.
- For scripts, set the passphrase in `DISHOP_PASSPHRASE`.

## Restoring

```
dishop restore [FILE]          # FILE defaults to the newest .hop in ~/hops
```

The restore asks all of its questions first and only then starts working.
You can leave it running after the last answer. In order, it:

1. **Packages**: upgrades the system (`pacman -Syu`, so nothing is a
   partial upgrade) and installs the missing repository packages. Missing
   packages are taken from the AUR with paru, yay, pikaur, trizen or aura;
   if none is installed, dishop offers to build `paru-bin`. It then adds
   the Flatpak remotes and installs the apps, followed by the editor
   extensions. Packages that belong to the old distro or are custom
   kernels (`cachyos-*`, `garuda-*`, `linux-xanmod`, `*-keyring`, ...)
   are skipped when the new repositories don't have them. If a big
   install fails, dishop offers to retry one package at a time.
2. **Files**: restores the dotfiles and secrets into your home directory.
   A file that already exists and differs is first moved to
   `~/.local/share/dishop/backups/<date>/`. Identical files are left
   alone, so running a restore twice is safe. System files are copied
   into place as root. The originals go to `/var/lib/dishop/backups/<date>/`,
   and `locale-gen` / `systemctl daemon-reload` run when needed.
3. **Leftovers**: skipped unless you keep them (see above).
4. **Keyring**: adds the saved secrets to the keyring (see above).
5. **Settings**: enables the services (units missing on the new system
   are reported and skipped), the display manager, your groups, login
   shell, timezone and user services.

Some system files touch booting, login or the package manager:
`pacman.conf`, mirrorlists, `mkinitcpio.conf`, GRUB, PAM, sudoers,
`modprobe.d`, GPU xorg configs, snapper. dishop asks about each of these
separately and suggests **no**. Pass `--risky` to restore them without
asking.

Never saved: files that identify the old machine or would break the new
one, such as `/etc/fstab`, `/etc/crypttab`, `passwd`/`shadow`/`group`,
`machine-id`, `hostname`, SSH host keys, the pacman keyring and kernel
presets.

If your username or home directory is different on the new system, dishop
updates the old path (`/home/old`) in restored text files and symlinks
(it asks first; `--no-rewrite-home` turns this off).

Tips:

- Run the restore from a text console (Ctrl+Alt+F3) rather than a running
  desktop session, then reboot. Desktop environments write their settings
  on logout and could undo part of the restore.
- After a console restore, log in to the desktop and run
  `dishop restore --only keyring FILE` so browsers find their saved logins.
- Restored KWallet files (or keyring files saved with `--keyring-files`)
  unlock with the login password of the **old** system. If your new
  password differs, change the wallet password in KWalletManager or Seahorse.
- To try a restore without touching your real home directory:
  `HOME=/tmp/test dishop restore --only dotfiles,secrets file.hop`
- `--dry-run` shows everything that would happen and changes nothing.

## Usage

```
dishop save    [options]          snapshot this system into a .hop file
dishop restore [options] [FILE]   restore a .hop file on this system
dishop info    [options] FILE     show what a .hop file contains
```

`dishop save`

| Option | Meaning |
|--------|---------|
| `-o, --output PATH` | output file or directory (default `~/hops/<DD>_<Mon>_<YYYY>_<hh:mm>.hop`) |
| `--no-packages`, `--no-dotfiles`, `--no-system`, `--no-secrets` | leave a section out |
| `--keyring-files` | copy the encrypted keyring files instead of exporting the keyring |
| `--encrypt` / `--no-encrypt` | force encryption on / off |
| `--include PATH` | always save PATH (inside home, `/etc` or `/var/lib`); repeatable |
| `--exclude PATTERN` | skip matching paths; repeatable (see patterns below) |
| `--auto-limit SIZE` | soft per-folder limit, default `100M`, `0` turns it off |
| `--level fast\|default\|better\|best` | zstd compression level (default `better`) |
| `--no-sudo` | do not use sudo; `/etc` files only root can read are skipped |
| `-n, --dry-run` | show what would be saved |
| `-y, --yes` | do not ask questions |

`dishop restore`

| Option | Meaning |
|--------|---------|
| `--only LIST` / `--skip LIST` | choose sections, e.g. `--only dotfiles,secrets`; `keyring` selects just the keyring |
| `--risky` | also restore boot/package-manager files without asking |
| `--no-rewrite-home` | keep paths of the old home directory unchanged |
| `--keep-junk` | restore leftovers too, without asking about each one |
| `-n, --dry-run` | show what would be done |
| `-y, --yes` | accept the default answer to every question |

`dishop info`

| Option | Meaning |
|--------|---------|
| `--header` | show the unencrypted header only (no passphrase) |
| `--files` | list every saved file (secret and risky ones are marked) |
| `--packages` | list every saved package |
| `--junk` | list the saved items that look unnecessary |

### Patterns

Patterns are globs matched against paths relative to your home directory.
`*` matches within one path component and `**` matches any number of
components. A pattern without a slash matches that name anywhere:

```
--exclude node_modules              # any folder or file named node_modules
--exclude .config/discord           # exactly ~/.config/discord
--exclude '**/Default/History'      # browser history in every Chromium profile
--exclude /etc/pacman.d/hooks       # absolute paths apply to system files
```

### Config file

Options that you always use can go in `~/.config/dishop/config`. This file
is saved in the `.hop` as well:

```
# ~/.config/dishop/config
include ~/Documents/notes
include ~/.minecraft/saves
exclude .config/discord
auto-limit 200M
```

## Installing

You need Go 1.27 or newer to build.

```
git clone <this repository> dishop && cd dishop
make
sudo make install          # installs /usr/local/bin/dishop
```

At runtime dishop uses `pacman`, `pacman-conf`, `systemctl` and `sudo`.
It also uses `flatpak`, `git` and `makepkg` when they are needed.

## The .hop format

```
DISHOP/1\n
{"format":1,"created":"...","encrypted":true,...}\n      plain-text header (JSON)
<payload>                                                 tar -> zstd -> age (if encrypted)
```

The tar archive starts with `manifest.json` (package lists, services, the
list of files, ...). It is followed by `home/<path>` entries (relative to
the home directory) and `system/<path>` entries (relative to `/`). You can
inspect an unencrypted `.hop` with standard tools:

```
tail -n +3 file.hop | zstd -d | tar -tv
```

## Development

```
make test      # go vet + go test
```

The code lives in a single Go package:

| File | Purpose |
|------|---------|
| `save.go`, `home.go` | `dishop save`, walking the home directory |
| `system.go` | collecting `/etc`, services and groups; the root helper for saving |
| `packages.go` | package lists, installing packages on restore |
| `restore.go` | `dishop restore` |
| `apply_system.go` | the root helper that puts system files in place |
| `rules.go` | default excludes, secret and risky paths, glob matching |
| `junk.go` | leftover detection |
| `keyring.go` | keyring export and import (Secret Service over D-Bus) |
| `format.go`, `manifest.go` | the `.hop` file format |

## License

MIT
