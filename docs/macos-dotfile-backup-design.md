# Design Document: Kura — macOS-Native Dotfile Backup CLI & Custom Homebrew Tap

- **Status:** Finalized (Ready for Implementation)
- **Author:** Ricky White
- **Name / Repo:** `kura` (*蔵*, storehouse/vault) — `EndlessTrax/kura`
- **Target Platform:** macOS (`darwin/arm64` Apple Silicon & `darwin/amd64` Intel)
- **Language:** Go (`CGO_ENABLED=0`, pure Go)
- **Distribution:** Personal Homebrew Tap (`EndlessTrax/homebrew-tap`)
- **Predecessor:** `EndlessTrax/kachi` (Python/Nuitka Windows-first CLI)

---

## 1. Motivation & Lessons Learned from Kachi

`kachi` proved out a clean core idea: a small, declarative YAML file organized into profiles that backs up dotfiles, configs, and arbitrary directories without the complexity of symlink-farm managers (`stow`, `chezmoi`, `yadm`).

However, reviving `kachi` for macOS exposes structural friction from its Windows-first Python/Nuitka origins. Starting fresh in Go specifically for macOS lets us fix those foundational issues cleanly:

| Kachi Limitation | New macOS-Native Design |
| :--- | :--- |
| **Filename collisions:** Copied files flat to `<dest>/<basename>`, so `~/.config/ghostty/config` and `~/.ssh/config` overwrote each other. | **Mirrored relative paths by default** (e.g., `<dest>/.config/ghostty/config`, `<dest>/.ssh/config`), with optional explicit target overrides. |
| **CWD-dependent paths:** Relative paths like `.gitconfig` resolved against the current working directory instead of `$HOME`, and `~` was not expanded. | Expand `~` and `$ENV_VAR`; anchor relative source paths consistently to `$HOME`. |
| **Redundant `default` profile execution:** `default` was both inherited by every profile *and* run as its own profile, duplicating work on full runs. | Separate top-level `defaults:` block for shared sources, destination, and options—never executed as a standalone profile unless explicitly configured. |
| **Silent exit code `0` on partial failures:** Logged errors and still exited `0`, breaking shell scripts and scheduled automation. | Strict POSIX exit codes (`0` success, `1` runtime/partial failure, `2` usage/config error). |
| **Heavy binary builds & OS compromises:** Multi-OS Nuitka C-compilation matrix, fragile shell install scripts, and lowest-common-denominator `shutil` copies. | Pure Go (`CGO_ENABLED=0`) cross-compiled on a single Linux runner, APFS-aware copying, and native `brew install` via a personal Homebrew tap. |

---

## 2. Goals & Non-Goals

### Goals

1. **macOS-first craftsmanship:** Respect APFS copy-on-write (`clonefile`), POSIX permissions, symlinks, extended attributes (`xattr`), macOS TCC/Full Disk Access boundaries, and standard macOS paths.
2. **Simple, predictable UX:** Declarative YAML configuration, clear dry-run previews, fast execution, and zero surprises when backing up sensitive files (e.g., `~/.ssh`, `~/.gnupg`, `~/.config`).
3. **Zero-friction installation & updates:** Single `brew install endlesstrax/tap/kura` with automatic `zsh` completions, no Go toolchain downloaded onto user machines, and no Gatekeeper popups or paid Apple Developer certificate required.
4. **Reusable personal tap:** Design `EndlessTrax/homebrew-tap` from day one to host *N* CLI tools that can be installed individually or together.
5. **Automation-ready:** Clean exit codes, `--json` output, quiet/verbose logging, and a clear path to a dedicated `kura schedule` (`launchd`) command in v0.3+.

### Non-Goals (v1)

- **No Windows or Linux support initially:** Design and optimize strictly for macOS (`//go:build darwin`).
- **No symlink management or templating:** Unlike `chezmoi` or `stow`, this tool copies/backs up existing files rather than managing live dotfiles via symlinks or Jinja/Go templates.
- **No built-in cloud provider SDKs (S3/R2/Dropbox):** Destinations are local filesystem paths—which naturally covers external drives, NAS mounts, local git repos, and synced folders like iCloud Drive (`~/Library/Mobile Documents/com~apple~CloudDocs/...`) or `~/Library/CloudStorage/...`.
- **No GUI / menu bar app:** Pure CLI first.

---

## 3. macOS Conventions & Filesystem Design

### 3.1 Standard Directory Layout

| Purpose | Path | Rationale |
| :--- | :--- | :--- |
| **Config file** | `${XDG_CONFIG_HOME:-$HOME/.config}/kura/config.yaml` | Standard for macOS developer CLIs (`gh`, `ghostty`, `starship`, `lazygit`) and easy to include inside dotfile backups/git repos. |
| **Scheduled run logs** | `~/Library/Logs/kura/backup.log` | Native macOS location visible in Console.app, avoids polluting `~/.config`. |
| **LaunchAgent plist** *(v0.3+)* | `~/Library/LaunchAgents/com.endlesstrax.kura.plist` | Standard per-user macOS scheduling mechanism via `kura schedule`. |
| **Shell completions** | Managed by Homebrew (`$(brew --prefix)/share/zsh/site-functions/_kura`) | Automatically wired into macOS default `zsh`. |

### 3.2 APFS-Aware Copy Engine (`//go:build darwin`)

Every file copy follows a safe, macOS-native pipeline:

1. **Same-volume APFS Copy-on-Write (`clonefile`):**
   - Attempt `unix.Clonefile(src, tmpDst, unix.CLONE_NOFOLLOW)` via `golang.org/x/sys/unix`.
   - On the same APFS volume, this is near-instant, consumes zero extra disk blocks until modified, and natively clones file data, mode bits, timestamps, and extended attributes.
2. **Cross-volume Fallback:**
   - If `Clonefile` returns `EXDEV`, `ENOTSUP`, `EOPNOTSUPP`, or `EINVAL` (e.g., external USB/exFAT drive, SMB share, or certain cloud-backed mounts), fall back to streaming copy (`io.Copy`) + explicit preservation of file mode (`Chmod`), mtime (`Chtimes`), and extended attributes (`Listxattr`/`Getxattr`/`Setxattr`).
3. **Atomic Replacement:**
   - Always clone/write to a sibling temporary file in the destination directory (`.<name>.kura-tmp-XXXXXX`), sync if streaming, and `os.Rename` over the target path. An interrupted run never leaves half-written or truncated backup files.
4. **Extended Attribute Hygiene:**
   - Preserve meaningful macOS xattrs (e.g., Finder tags, custom metadata), while skipping transient security/quarantine attributes (`com.apple.quarantine`, `com.apple.provenance`) that shouldn't be propagated onto backups.
5. **Symlink Handling:**
   - Defaults to `preserve` (configured under `defaults.symlinks`) and overridable per profile (`profiles.<name>.symlinks: preserve | follow`).
   - `preserve` recreates the symlink (`os.Readlink` + atomic temp symlink + `os.Rename`) without traversing outside the source tree.
   - `follow` dereferences the target file/directory with cycle detection via `(dev, ino)` tracking.
6. **Self-Containment & Case-Insensitive APFS Guard:**
   - macOS APFS defaults to case-insensitive, case-preserving. Canonicalize source and destination paths (`filepath.EvalSymlinks` on existing prefixes + normalized comparison) and refuse/skip any source that contains the backup destination to prevent infinite recursion.
7. **Default macOS Excludes:**
   - Built-in default ignores (overridable via `use_default_excludes: false`):
     - `**/.DS_Store`
     - `**/._*` (AppleDouble resource fork files)
     - `**/.Spotlight-V100`
     - `**/.Trashes`
     - `**/.fseventsd`

### 3.3 macOS TCC (Privacy & Permissions) Diagnostics

macOS Transparency, Consent, and Control (TCC) restricts access to protected locations such as `~/Desktop`, `~/Documents`, `~/Downloads`, `~/Library/Safari`, `~/Library/Mobile Documents`, and `/Volumes/*`.

- When a read/stat fails with `EPERM` or `EACCES` on a known TCC-protected prefix, the tool should not emit a cryptic OS error alone—it should surface a concise hint pointing to **System Settings → Privacy & Security → Full Disk Access** (noting that interactive runs inherit the terminal app's grant, while `launchd` runs require granting the binary itself).

---

## 4. Configuration Specification

Default location: `${XDG_CONFIG_HOME:-$HOME/.config}/kura/config.yaml` (overridable via `--config`).

### 4.1 Example Configuration

```yaml
version: 1

defaults:
  destination: "~/Backups/dotfiles"
  mirror_paths: true          # Preserve $HOME-relative directory layout (recommended)
  symlinks: preserve          # preserve | follow
  use_default_excludes: true  # Skip .DS_Store, ._*, .Trashes, etc.
  exclude:
    - "**/.git/**"
    - "**/node_modules/**"
    - "**/*.log"
  sources:
    - "~/.gitconfig"
    - "~/.zshrc"
    - "~/.zprofile"

profiles:
  shell:
    sources:
      - "~/.config/starship.toml"
      - "~/.config/ghostty"
      - path: "~/.ssh"
        exclude:
          - "**/known_hosts.old"

  macos-apps:
    destination: "~/Library/Mobile Documents/com~apple~CloudDocs/Backups/macos-apps"
    sources:
      - "~/Library/Application Support/Code/User/settings.json"
      - "~/Library/Application Support/Code/User/keybindings.json"
      - path: "~/.Brewfile"
        dest: "homebrew/Brewfile"  # Optional explicit relative target inside destination

  work:
    inherit_defaults: false   # Opt out of defaults.sources (still inherits defaults.destination if omitted)
    symlinks: follow          # Optional per-profile override (default: preserve)
    destination: "/Volumes/WorkBackup/dotfiles"
    sources:
      - "~/.aws/config"
      - "~/.kube/config"
```

### 4.2 Path Resolution & Destination Mapping Rules

1. **Expansion:**
   - Leading `~/` expands to `os.UserHomeDir()`.
   - Environment variables (`$XDG_CONFIG_HOME`, `$USER`) expand via `os.ExpandEnv`.
   - Relative source paths (without leading `/` or `~`) resolve relative to `$HOME`.
2. **Destination Mapping (when `mirror_paths: true`, the default):**
   - A source under `$HOME` (e.g., `~/.config/ghostty/config`) maps to `<destination>/.config/ghostty/config`.
   - A source outside `$HOME` (e.g., `/etc/hosts`) maps to `<destination>/_root/etc/hosts`.
   - If a source entry sets an explicit `dest:` field, it maps to `<destination>/<dest>` (validated to prevent `..` path traversal outside `<destination>`).
   - If `mirror_paths: false`, sources copy directly to `<destination>/<basename>` with a pre-flight validation error if two sources would collide on the same destination path.
3. **Strict Parsing:**
   - Parse with `yaml.Decoder` and `KnownFields(true)` so typos (e.g., `backup_destination` vs `destination`) fail immediately with exact line/column context.
   - `version` field enables clean forward-compatible schema evolution.

---

## 5. CLI Design & User Experience

### 5.1 Command Tree

| Command | Phase | Description |
| :--- | :--- | :--- |
| `kura backup` | **v0.1** | Run backups for all profiles (or specific `--profile` flags). |
| `kura list` | **v0.1** | Print configured profiles, resolved destinations, and source counts. |
| `kura validate` | **v0.1** | Strictly validate config syntax, path expansions, collision checks, and destination reachability without copying. |
| `kura init` | **v0.1** | Scaffold `~/.config/kura/config.yaml` with curated macOS dotfile examples (refuses to overwrite unless `--force`). |
| `kura completion [zsh\|bash\|fish]` | **v0.1** | Output shell completion scripts (invoked automatically by Homebrew during install). |
| `kura version` | **v0.1** | Print version, git commit, Go version, and build date. |
| `kura diff` | **v0.2** | Show added, modified, and missing files compared to the backup destination. |
| `kura doctor` | **v0.2** | Diagnose config health, APFS/clonefile support on destinations, and macOS TCC/Full Disk Access permissions. |
| `kura restore` | **v0.3** | Restore files from a backup destination back to `$HOME` with mandatory `--dry-run` preview / confirmation and pre-restore safety snapshot. |
| `kura schedule [install\|uninstall\|status]` | **v0.3+** | Manage a per-user `launchd` LaunchAgent plist in `~/Library/LaunchAgents/`. |

### 5.2 Key Flags

- **Global flags:**
  - `-c, --config <path>`: Custom config file path
  - `-q, --quiet`: Warnings and errors only
  - `-v, --verbose`: Debug-level per-file logging (shows whether `clonefile` or streaming copy was used)
  - `--json`: Structured JSON output for scripting/automation
  - `--no-color`: Disable ANSI colors (also automatically disabled when `NO_COLOR` is set or stdout is not a TTY)
- **`backup` flags:**
  - `-p, --profile <name>`: Profile to back up (repeatable, e.g., `-p shell -p macos-apps`)
  - `-n, --dry-run`: Plan and report every copy/skip/error without modifying the filesystem
  - `--fail-fast`: Abort on the first error instead of continuing remaining sources

### 5.3 Exit Codes

| Code | Meaning |
| :---: | :--- |
| `0` | Success (all targeted sources backed up with 0 errors) |
| `1` | Runtime error (one or more sources missing, permission/TCC error, I/O error, destination unwritable) |
| `2` | CLI usage error, invalid YAML/schema, unknown profile name, or path collision |

---

## 6. Go Architecture & Dependencies

### 6.1 Technology Stack

- **Go:** Latest stable Go (1.24+), built with `CGO_ENABLED=0` so cross-compilation from Linux CI works out of the box and Go's internal linker automatically embeds an Apple Silicon ad-hoc signature (`adhoc,linker-signed`).
- **Dependencies (intentionally minimal):**
  - `github.com/spf13/cobra` — subcommands, flag parsing, and native completion generation.
  - `go.yaml.in/yaml/v3` — official YAML Organization maintained fork (replaces archived `gopkg.in/yaml.v3`).
  - `golang.org/x/sys/unix` — macOS `Clonefile`, xattr syscalls (`Listxattr`, `Getxattr`, `Setxattr`), and errno checks.
  - `github.com/bmatcuk/doublestar/v4` — `**` glob exclude matching.
  - `log/slog` *(stdlib)* — structured logging feeding both human TTY and `--json` reporters.

### 6.2 Repository Layout

```text
kura/
├── cmd/
│   ├── root.go              # Root cobra command, global flags, exit code handling
│   ├── backup.go            # `backup` command
│   ├── init.go              # `init` command
│   ├── list.go              # `list` command
│   ├── validate.go          # `validate` command
│   └── version.go           # `version` command (ldflags-injected build info)
├── internal/
│   ├── config/
│   │   ├── schema.go        # Config/Profile/Source structs + YAML unmarshaling (string or object)
│   │   ├── loader.go        # Path resolution, defaults inheritance, strict validation
│   │   └── loader_test.go
│   ├── backup/
│   │   ├── planner.go       # Expands profiles into concrete CopyOperations, applies excludes & collision checks
│   │   ├── runner.go        # Executes plan (supports dry-run, fail-fast, structured Summary)
│   │   └── runner_test.go
│   ├── fsutil/
│   │   ├── copy_darwin.go   # //go:build darwin — Clonefile, streaming fallback, atomic rename
│   │   ├── xattr_darwin.go  # //go:build darwin — xattr copy + quarantine filtering
│   │   ├── symlink.go       # Safe preserve/follow symlink helpers + cycle detection
│   │   └── copy_darwin_test.go
│   ├── macos/
│   │   ├── paths.go         # Default XDG/Library paths, canonical path helpers
│   │   └── tcc.go           # EPERM/EACCES detection on TCC-protected prefixes + guidance
│   └── output/
│       └── reporter.go      # TTY-aware summary/progress printer + JSON formatter
├── examples/
│   └── config.yaml
├── .github/
│   └── workflows/
│       ├── ci.yml           # go test -race + golangci-lint on macos-latest
│       └── release.yml      # Tag build -> GitHub Release -> update EndlessTrax/homebrew-tap
├── .golangci.yml
├── go.mod
├── go.sum
├── LICENSE
├── main.go
└── README.md
```

### 6.3 Core Interfaces (for Clean Testability)

```go
// Copier performs a single atomic file or symlink backup operation.
type Copier interface {
    CopyFile(ctx context.Context, src, dst string) (CopyMethod, error)
    CopySymlink(ctx context.Context, src, dst string) error
}

// Operation represents one resolved item produced by the Planner.
type Operation struct {
    Profile     string
    SourcePath  string
    DestPath    string
    Kind        EntryKind // File, Dir, Symlink
    SymlinkMode SymlinkMode
}
```

Separating **planning** (`internal/backup/planner.go`) from **execution** (`internal/backup/runner.go`) means `--dry-run`, `validate`, and future `diff` all share the exact same resolution, exclusion, and collision logic.

---

## 7. Custom Homebrew Tap (`EndlessTrax/homebrew-tap`) & Release Pipeline

### 7.1 Multi-Tool Tap Structure

A single personal tap repo (`EndlessTrax/homebrew-tap`) holds all of your CLI tools, installable individually or together:

```text
EndlessTrax/homebrew-tap/
├── Formula/
│   ├── kura.rb             # This dotfile backup CLI
│   ├── <future-tool-2>.rb    # Any future CLI tool
│   └── endlesstrax-suite.rb  # Optional meta-formula depending on all tools
├── Casks/                    # Optional: if you ever distribute macOS GUI apps
├── Brewfile.example          # Example Brewfile for bootstrapping a new Mac
└── README.md
```

**Installing individually:**

```bash
brew install endlesstrax/tap/kura
```

**Installing multiple / all tools:**

- Via `Brewfile` (`brew bundle`):

  ```ruby
  tap "endlesstrax/tap"
  brew "kura"
  brew "<future-tool-2>"
  ```

- Or via an optional meta-formula (`brew install endlesstrax/tap/endlesstrax-suite`) whose body lists `depends_on "endlesstrax/tap/kura"` for each tool.

### 7.2 Why Prebuilt Binary Formula (vs. Source Formula vs. Cask)

| Approach | Downloads Go on user Mac? | Gatekeeper / Quarantine? | Apple Dev ID ($99/yr) needed? | CI Complexity |
| :--- | :---: | :---: | :---: | :---: |
| **Prebuilt Binary Formula *(Chosen)*** | **No** (~5 MB download) | **No** (Formulas aren't quarantined) | **No** (Go linker ad-hoc signs `arm64`) | **Low** (1 Linux runner) |
| Source-built Formula (`depends_on "go" => :build`) | Yes (~200+ MB) | No | No | Low |
| Homebrew Cask (`homebrew_casks`) | No | **Yes** (unless `xattr` hook or notarized) | Yes (for clean UX) | Low |
| Source Formula + Homebrew Bottles | No | No | No | Medium–High (macOS runners) |

*Note on Gatekeeper:* Because Homebrew downloads and installs Formulas without attaching `com.apple.quarantine`, and Go's linker embeds an ad-hoc signature for `darwin/arm64` automatically, `brew install endlesstrax/tap/kura` works seamlessly on Apple Silicon and Intel Macs with zero warnings. Only **browser-downloaded** release binaries (clicked in Safari/Chrome) would require paid Apple Developer ID signing and notarization.

### 7.3 Formula Template (`Formula/kura.rb`)

```ruby
class Kura < Formula
  desc "Declarative macOS-native backup CLI for dotfiles and configs"
  homepage "https://github.com/EndlessTrax/kura"
  version "0.1.0"
  license "MIT"

  depends_on :macos

  on_arm do
    url "https://github.com/EndlessTrax/kura/releases/download/v0.1.0/kura_0.1.0_darwin_arm64.tar.gz"
    sha256 "ARM64_SHA256_HERE"
  end

  on_intel do
    url "https://github.com/EndlessTrax/kura/releases/download/v0.1.0/kura_0.1.0_darwin_amd64.tar.gz"
    sha256 "AMD64_SHA256_HERE"
  end

  def install
    bin.install "kura"
    generate_completions_from_executable(bin/"kura", "completion")
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/kura version")
  end
end
```

### 7.4 Automated CI & Release Pipeline

#### Continuous Integration (`.github/workflows/ci.yml`)

- **Triggers:** Push to `main`, pull requests.
- **Runner:** `macos-latest` (Apple Silicon — ensures real APFS `clonefile`, `xattr`, and case-insensitive path tests run on real macOS).
- **Steps:** `actions/setup-go`, `golangci-lint`, `go test -race -cover ./...`.

#### Release Automation (`.github/workflows/release.yml`)

- **Trigger:** Pushing a semver tag (`v*.*.*`).
- **Runner:** `ubuntu-latest` (fast, cheap, zero macOS runner minutes needed for builds).
- **Build & Publish Steps:**
  1. Cross-compile with `CGO_ENABLED=0` for `GOOS=darwin GOARCH=arm64` and `GOOS=darwin GOARCH=amd64`, injecting `-ldflags="-s -w -X main.version=${TAG} -X main.commit=${SHA} -X main.date=${DATE}"`.
  2. Package `kura_<ver>_darwin_arm64.tar.gz` and `kura_<ver>_darwin_amd64.tar.gz` (containing the `kura` binary, `LICENSE`, and `README.md`) plus `checksums.txt`.
  3. Create GitHub Release (`gh release create`) with auto-generated release notes and upload the tarballs + `checksums.txt`.
  4. Render the updated `Formula/kura.rb` with the new version and both SHA256 hashes, then commit & push (or open a PR) to `EndlessTrax/homebrew-tap` using a fine-grained GitHub PAT (`HOMEBREW_TAP_TOKEN`) scoped solely to `Contents: write` on `EndlessTrax/homebrew-tap`.

*(Using a simple ~30-line shell/template step in `release.yml` avoids GoReleaser's `brews` deprecation warning while keeping complete control over the exact Formula output—and scales cleanly as you add more tools to the tap.)*

---

## 8. Testing & Verification Strategy

1. **Unit Tests (`internal/config`, `internal/backup`):**
   - YAML parsing for both string and object source entries, `KnownFields(true)` rejection of typos, `defaults` inheritance & `inherit_defaults: false`.
   - `~` / `$ENV` / `$HOME`-relative expansion, traversal guards on custom `dest:`, collision detection when `mirror_paths: false`.
   - Exclude pattern matching (`**/.DS_Store`, custom globs) and `--dry-run` ensuring zero filesystem writes.
2. **Real macOS Filesystem Integration Tests (`internal/fsutil`, run on `macos-latest`):**
   - Verify `unix.Clonefile` succeeds on APFS `t.TempDir()` and produces independent copy-on-write files (mutating source afterwards does not mutate backup).
   - Verify cross-device / fallback streaming copy preserves file contents, mode (`0600`, `0755`), mtime, and custom xattrs while stripping `com.apple.quarantine`.
   - Verify atomic replacement leaves previous backup intact if writing fails mid-stream.
   - Verify symlink `preserve` vs. `follow` and cycle detection.
   - Verify self-containment rejection when destination is inside a source directory (including mixed-case APFS variants).
3. **Homebrew Tap Verification:**
   - Test locally before tagging a release: `brew install --formula ./Formula/kura.rb`
   - Run `brew audit --strict endlesstrax/tap/kura` and `brew test endlesstrax/tap/kura`.
   - Verify `zsh` completion file exists at `$(brew --prefix)/share/zsh/site-functions/_kura`.

---

## 9. Implementation Roadmap

### Phase 1 — MVP (`v0.1.0`)

- Initialize Go module and project layout.
- Implement `config` loader/validator (YAML v1 schema, `defaults`, strict decoding, path expansion).
- Implement macOS `fsutil` copy engine (`Clonefile` + fallback, atomic replace, xattrs, symlinks, default macOS excludes).
- Implement `backup`, `list`, `validate`, `init`, `completion`, and `version` commands with TTY & `--json` output and proper exit codes.
- Create `EndlessTrax/homebrew-tap` with `Formula/kura.rb`, set up `HOMEBREW_TAP_TOKEN`, and ship `v0.1.0` end-to-end via GitHub Actions.

### Phase 2 — Daily-Driver Polish (`v0.2.0`)

- Add `diff` command (compare live sources against backup destination by size/mtime/hash).
- Add `doctor` command (TCC/Full Disk Access check, APFS volume check, broken symlink / missing source audit).
- Add optional `delete_extraneous: true` sync mode for directories and optional post-backup shell hooks (e.g., `git add -A && git commit` for git-backed backup destinations).

### Phase 3 — Recovery, Snapshots & Scheduling (`v0.3.0+`)

- Add safe `restore` command (requires `--dry-run` preview or explicit `--yes`, writes a pre-restore safety backup before overwriting live dotfiles).
- Add optional timestamped snapshot mode leveraging APFS `clonefile` + retention pruning (`keep_last: 10`) for near-zero-space versioned local backups.
- Add dedicated `kura schedule [install|uninstall|status]` command for managing a per-user `launchd` LaunchAgent plist (`~/Library/LaunchAgents/com.endlesstrax.kura.plist`).

---

## 10. Finalized Decisions

- **Tool & Repo Name:** `kura` (`EndlessTrax/kura`).
- **Tap Repo Name:** `EndlessTrax/homebrew-tap` (`brew install endlesstrax/tap/kura`).
- **Default Symlink Policy:** `preserve` by default (`defaults.symlinks`), overridable per profile (`profiles.<name>.symlinks`).
- **Scheduling Mechanism:** Dedicated `kura schedule` subcommand managing `~/Library/LaunchAgents/com.endlesstrax.kura.plist`, deferred to **v0.3+**.
- **v0.1 Scope:** Backup-only MVP (`backup`, `list`, `validate`, `init`, `completion`, `version`).
- **Legacy `kachi` Repo:** Leave `EndlessTrax/kachi` as-is for Windows use.
