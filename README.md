# kura (蔵)

**kura** is a declarative, macOS-native CLI for backing up dotfiles, developer configs, and local application settings without symlink farms or templating engines.

Written in pure Go (`CGO_ENABLED=0`), it uses APFS copy-on-write (`clonefile(2)`), falls back to metadata-preserving streaming copies on external volumes/shares, filters macOS security attributes (`com.apple.quarantine`, `com.apple.provenance`), replaces targets atomically, and respects macOS privacy (TCC) boundaries.

---

## Features

- **APFS Copy-on-Write (`clonefile`):** Near-instant zero-extra-block backups on the same APFS volume, with automatic fallback to atomic streaming copies across drives (`EXDEV`/`ENOTSUP`/`EOPNOTSUPP`/`EINVAL`).
- **Metadata & Extended Attribute Hygiene:** Preserves POSIX modes (`0600`/`0700` for SSH keys and sensitive directories), timestamps, and custom extended attributes while stripping `com.apple.quarantine` and `com.apple.provenance`.
- **Predictable Path Resolution:** Expands `~` and `$ENV_VAR`, anchors relative paths to `$HOME`, mirrors `$HOME`-relative layouts by default (`_root/...` for paths outside `$HOME`), and catches path traversal or destination collisions before copying.
- **Profile Inheritance & Overrides:** Shared `defaults:` configuration with per-profile overrides (`inherit_defaults`, `symlinks: preserve | follow`, `mirror_paths`, `exclude`, `dest:`).
- **Automation-Ready:** Strict POSIX exit codes (`0`, `1`, `2`), `--dry-run`, `--fail-fast`, `--quiet`/`--verbose`, and single-document `--json` output.

---

## Installation

### Homebrew (Recommended)

```bash
brew install endlesstrax/tap/kura
```

Homebrew automatically installs shell completions (`zsh`, `bash`, and `fish`).

### From Source

Requires Go 1.26+ on macOS:

```bash
CGO_ENABLED=0 go install github.com/EndlessTrax/kura@latest
```

---

## Quickstart

```bash
# 1. Generate a starter configuration at ~/.config/kura/config.yaml
kura init

# 2. Edit the config and validate syntax, collisions, and destination writability
kura validate

# 3. Inspect configured profiles and resolved destinations
kura list

# 4. Preview planned operations without modifying the filesystem
kura backup --dry-run

# 5. Run backups for all profiles (or specific profiles)
kura backup
kura backup -p shell -p macos-apps
```

---

## Commands & Flags

### Subcommands (v0.1)

| Command | Description |
| :--- | :--- |
| `kura backup` | Run backups for all profiles (or targeted `-p/--profile` flags). |
| `kura list` | Print configured profiles, resolved destinations, and source counts. |
| `kura validate` | Strictly validate config syntax, paths, collisions, and destination reachability without writing files. |
| `kura init` | Write starter config to `${XDG_CONFIG_HOME:-$HOME/.config}/kura/config.yaml` (`--force` to overwrite). |
| `kura completion [zsh\|bash\|fish]` | Output shell completion scripts. |
| `kura version` | Print version, commit, build date, Go version, and platform. |

### Global Flags

| Flag | Description |
| :--- | :--- |
| `-c, --config <path>` | Custom config file path (defaults to `${XDG_CONFIG_HOME:-$HOME/.config}/kura/config.yaml`) |
| `-q, --quiet` | Warnings and errors only |
| `-v, --verbose` | Verbose per-file output (shows `clonefile`, `stream`, `symlink`, and skipped entries) |
| `--json` | Emit a single structured JSON document on stdout |
| `--no-color` | Disable ANSI colors (also disabled when `NO_COLOR` is set or stdout is not a TTY) |

### `kura backup` Flags

| Flag | Description |
| :--- | :--- |
| `-p, --profile <name>` | Profile to back up (repeatable, e.g. `-p shell -p work`) |
| `-n, --dry-run` | Plan and report operations without modifying the filesystem |
| `--fail-fast` | Abort on the first runtime error instead of continuing remaining items |

---

## Configuration

Default path: `${XDG_CONFIG_HOME:-$HOME/.config}/kura/config.yaml`. See [examples/config.yaml](./examples/config.yaml) for a starter file and [docs/configuration.md](./docs/configuration.md) for the complete schema and `--json` output reference:

```yaml
version: 1

defaults:
  destination: "~/Backups/dotfiles"
  mirror_paths: true
  symlinks: preserve
  use_default_excludes: true
  exclude:
    - "**/.git/**"
    - "**/node_modules/**"
  sources:
    - "~/.gitconfig"
    - "~/.zshrc"

profiles:
  shell:
    sources:
      - "~/.config/starship.toml"
      - path: "~/.ssh"
        exclude:
          - "**/known_hosts.old"
```

### Key Rules

- **Strict YAML v1:** Unknown fields and invalid types fail immediately with line/column errors.
- **Profile Inheritance & Overrides:** Profiles inherit `defaults` unless `inherit_defaults: false` is set (which skips `defaults.sources` while still inheriting `defaults.destination` and `defaults.symlinks` when omitted). Listing a source path in a profile that matches an inherited `defaults.sources` entry overrides that entry in place.
- **Destination Mapping:** When `mirror_paths: true` (default), sources under `$HOME` mirror their `$HOME`-relative path and paths outside `$HOME` map under `<destination>/_root/...`. Setting `dest:` on a source object overrides its relative path inside `<destination>`. Setting `mirror_paths: false` flattens entries to `<destination>/<basename>` and rejects collisions.
- **Default macOS Excludes:** When `use_default_excludes: true` (default), `**/.DS_Store`, `**/._*`, `**/.Spotlight-V100`, `**/.Trashes`, and `**/.fseventsd` are skipped automatically.

---

## Exit Codes

| Code | Meaning |
| :---: | :--- |
| `0` | Success (all targeted sources backed up with zero errors) |
| `1` | Runtime error (missing source, permission/TCC error, I/O failure, or unreachable/unwritable destination) |
| `2` | CLI usage error, invalid YAML/schema, unknown profile, path traversal, or destination collision |

---

## macOS Privacy (TCC & Full Disk Access)

macOS Transparency, Consent, and Control (TCC) protects directories including `~/Desktop`, `~/Documents`, `~/Downloads`, `~/Library/Safari`, `~/Library/Mobile Documents` (iCloud Drive), `~/Library/Mail`, `~/Library/Messages`, and `/Volumes/*`.

If `kura` hits `EPERM` or `EACCES` on a TCC-protected path, it wraps the error with a reminder to grant **Full Disk Access** in **System Settings → Privacy & Security → Full Disk Access** (note that interactive CLI runs inherit your terminal app's grant, while non-interactive `launchd` jobs require granting the `kura` binary itself).

---

## Documentation & Roadmap

- [Architecture & Design Decisions](./docs/architecture.md) — package layout, APFS copy pipeline, strict YAML guarantees, and design trade-offs
- [Configuration & JSON Reference](./docs/configuration.md) — full schema, path expansion/mapping rules, overrides, and `--json` schemas
- [Security Policy](./SECURITY.md) — vulnerability reporting and filesystem security guarantees
- [Contributing Guide](./CONTRIBUTING.md) — local macOS verification, signed Conventional Commits, and PR expectations

### Roadmap

- **v0.1 (Current):** `backup`, `list`, `validate`, `init`, `completion`, `version`
- **v0.2 (Planned):** `diff`, `doctor`, optional `delete_extraneous` sync, post-backup hooks
- **v0.3+ (Planned):** `restore` (with safety snapshots), APFS `clonefile` snapshots, `kura schedule` (`launchd`)

---

## License

MIT — see [LICENSE](./LICENSE).
