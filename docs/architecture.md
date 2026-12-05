# Architecture & Design Decisions

This document describes the architecture, key design decisions, trade-offs, and post-`v0.1` roadmap for **kura** (*蔵*, storehouse/vault).

---

## 1. Design Philosophy

`kura` backs up macOS dotfiles, developer tool configs, and local application settings from a single declarative YAML file without managing live symlink farms (`stow`, `chezmoi`, `yadm`) or requiring template engines.

Key principles:

- **macOS-first craftsmanship:** Leverage APFS copy-on-write (`clonefile(2)`), preserve POSIX modes and extended attributes, respect APFS case-insensitivity, and surface actionable macOS TCC (Full Disk Access) guidance.
- **Plain, inspectable backups:** Destinations are ordinary filesystem directories—compatible with external drives, NAS mounts, local Git repositories, iCloud Drive, and cloud sync folders without built-in cloud SDKs.
- **Predictable failure modes:** Strictly validate configuration schemas before touching disk, guard against recursive self-containment and destination collisions, replace targets atomically, and return deterministic POSIX exit codes (`0`, `1`, `2`).

---

## 2. Package Architecture

`kura` enforces a unidirectional dependency layout separating CLI parsing, formatting, planning, execution, configuration, and macOS primitives:

```mermaid
flowchart TD
    Main["main.go (signal context, embedded starter config, ldflags)"] --> Cmd["cmd/ (Cobra CLI & exit codes)"]
    Cmd --> Output["internal/output (TTY/JSON reporter & slog)"]
    Cmd --> Config["internal/config (YAML v1 schema & validation)"]
    Cmd --> Backup["internal/backup (Planner & Runner)"]
    Cmd --> Fsutil["internal/fsutil (APFS clonefile, stream, xattr, symlinks)"]
    Cmd --> Macos["internal/macos (paths, canonicalization, TCC diagnostics)"]
    Backup --> Config
    Backup --> Fsutil
    Backup --> Macos
    Config --> Macos
    Fsutil --> Macos
    Output --> Backup
    Output --> Config
```

### Separation of Planning and Execution

- **Planning (`internal/backup/planner.go`):** Walks configured sources read-only, evaluates `doublestar` exclude globs, detects symlink cycles, enforces self-containment and collision guards, and yields an immutable `Plan` (`Operations`, `Skipped`, `Issues`).
- **Execution (`internal/backup/runner.go`):** Consumes a `Plan` and an `fsutil.Copier` interface (`DarwinCopier` in production, mocks in unit tests).

Because planning is isolated from execution, `kura backup`, `kura backup --dry-run`, `kura validate`, and future `kura diff` share the exact same resolution, exclusion, and collision logic.

---

## 3. Architectural Decisions & Trade-Offs

### ADR-1: macOS-First Pure Go (`CGO_ENABLED=0`, `//go:build darwin`)

- **Decision:** Build exclusively for macOS (`darwin/arm64` and `darwin/amd64`) using pure Go (`CGO_ENABLED=0`) and `//go:build darwin` files around macOS syscalls (`golang.org/x/sys/unix`).
- **Trade-off:** Non-Darwin builds intentionally fail to compile `internal/fsutil` in `v0.1` rather than shipping lowest-common-denominator `io.Copy`-only fallbacks. In exchange, release binaries cross-compile cleanly on a Linux CI runner (`ubuntu-latest`) with zero macOS build runner minutes, and Go's internal linker automatically embeds Apple Silicon ad-hoc signatures (`adhoc,linker-signed`).

### ADR-2: Copy-Based Backups with `$HOME`-Mirrored Paths

- **Decision:** Mirror `$HOME`-relative paths by default (`mirror_paths: true`), placing sources outside `$HOME` under `<destination>/_root/<abs_path>` and supporting explicit `dest:` overrides per source.
- **Trade-off:** Uses separate copies rather than live symlinks, avoiding symlink-farm drift. Mirroring paths eliminates flat filename collisions (e.g., `~/.config/ghostty/config` vs. `~/.ssh/config`) while preserving a browsable backup directory tree. When `mirror_paths: false` is explicitly chosen, flat `<destination>/<basename>` collisions fail pre-flight validation with exit code `2`.

### ADR-3: APFS `clonefile(2)` + Atomic Sibling Replacement + `0600` Streaming Fallback

- **Decision:** Prefer `unix.Clonefile(src, tmpDst, unix.CLONE_NOFOLLOW)` onto an uncreated sibling temporary path (`.<name>.kura-tmp-<16hex>`, prefix truncated to 180 bytes to stay within APFS's 255-byte `NAME_MAX`), then atomically commit via `os.Rename`. Fall back on `EXDEV`, `ENOTSUP`, `EOPNOTSUPP`, or `EINVAL` to a context-aware streaming copy into a `0o600` (`O_CREATE|O_EXCL|O_WRONLY`) sibling temp file (`Sync` → `Close` → `copyXattrs` → `Chmod` → `Chtimes` → `os.Rename`).
- **Trade-off:** Atomic sibling staging requires write permission for temp files in the target directory, but guarantees interrupted runs never leave truncated backups and secrets (e.g., `~/.ssh` private keys) are never transiently world-readable on disk.

### ADR-4: Extended Attribute Hygiene

- **Decision:** Preserve custom extended attributes (e.g., Finder tags) while filtering out `com.apple.quarantine` and `com.apple.provenance`.
- **Implementation Nuance:** On cloned read-only (`0400`) files, `stripBlockedXattrs` temporarily grants owner write (`u+w`) to remove `com.apple.quarantine`, then restores the original file mode and `mtime`. Kernel-protected `com.apple.provenance` (macOS 13+) tolerates `EPERM`/`EACCES` on `removexattr` so APFS clones do not fail spuriously, while streaming fallback omits both attributes before copying.

### ADR-5: Strict YAML v1 Decoding & Profile Override Semantics

- **Decision:** Decode YAML with `yaml.Decoder` `KnownFields(true)` and custom `SourceEntry.UnmarshalYAML` / `SourceList.UnmarshalYAML` implementations.
- **Why Custom `SourceEntry` & `SourceList` Unmarshalers Were Needed:**
  1. In `go.yaml.in/yaml/v3`, `KnownFields(true)` does not propagate automatically into custom `UnmarshalYAML` implementations—`SourceEntry.UnmarshalYAML` therefore parses the AST node directly and rejects unknown mapping keys, duplicate keys, and wrong types with exact `line, column` positions.
  2. `yaml/v3`'s default slice decoder skips `!!null` nodes before invoking element unmarshalers; `SourceList.UnmarshalYAML` inspects every sequence element so an accidental unquoted `~` in `sources:` is caught and rejected instead of silently dropped.
- **Profile Override Semantics:** When `inherit_defaults: true` (default) and a profile declares a source whose resolved path matches an entry in `defaults.sources`, the profile entry replaces the inherited default entry in place rather than failing as a collision.

### ADR-6: APFS Case-Insensitive Safety & Traversal Guarantees

- **Canonicalization:** `macos.Canonicalize` resolves symlinks along the longest existing ancestor (`filepath.EvalSymlinks`), handling macOS aliases (`/var` → `/private/var`, `/tmp` → `/private/tmp`) even when destination subdirectories do not yet exist.
- **Case-Insensitive Guards:** `macos.IsSubpath` and planner/config collision keys compare path segments case-insensitively (`strings.EqualFold` / `strings.ToLower`) matching default case-insensitive APFS volumes.
- **Early Exclude Pruning:** Directory globs ending in `/**` or `/` also match the directory itself (`TrimSuffix`), pruning subtrees like `**/node_modules/**` and `**/.git/**` via `os.Lstat` before descending into unreadable subdirectories.
- **Symlinks & Special Files:** `symlinks: preserve` (default) recreates links verbatim without traversing targets; `symlinks: follow` tracks active `(dev, ino)` pairs in `fsutil.CycleDetector` (`EnterInfo`/`Leave`), breaking cycles while permitting diamond DAGs. Non-regular special files (FIFOs, sockets, devices) are skipped safely without blocking.

### ADR-7: Sequential Execution in `v0.1`

- **Decision:** `backup.Runner` executes planned operations sequentially rather than spawning worker goroutines.
- **Trade-off:** Same-volume APFS `clonefile` operations complete in sub-millisecond time, so sequential execution avoids concurrent `os.MkdirAll`/`Chmod` races, guarantees deterministic `--fail-fast` stopping order, and cleanly bounds goroutine lifetimes under `SIGINT`/`SIGTERM` cancellation. Parallel streaming for cross-volume external drives remains an additive optimization if needed later.

### ADR-8: Strict Exit Codes & Single-Document `--json` Hygiene

- **Exit Codes:** `0` (success), `1` (runtime/partial/TCC/I/O/unwritable destination error), `2` (CLI usage, invalid YAML/schema, unknown profile, traversal, or collision error).
- **Stream Hygiene:** In `--json` mode, `stdout` emits exactly one valid JSON object per invocation (whether a command succeeds, fails validation, or hits runtime errors), while `slog` diagnostics write strictly to `stderr`.

### ADR-9: Prebuilt Binary Homebrew Tap & SHA-Pinned CI

- **Decision:** Distribute via prebuilt `darwin/arm64` and `darwin/amd64` tarballs published on GitHub Releases and installed via `EndlessTrax/homebrew-tap` (`Formula/kura.rb`).
- **Trade-off:** Users download ~5 MB binaries with Homebrew-managed completions (`generate_completions_from_executable`) and zero Gatekeeper quarantine (Formulas do not receive `com.apple.quarantine`) without needing Go installed locally. CI runs on `macos-latest` for real APFS `clonefile`/`xattr` testing, releases cross-compile on `ubuntu-latest` opening automated PRs to `EndlessTrax/homebrew-tap`, and all third-party GitHub Actions are pinned to full 40-character commit SHAs.

---

## 4. Future Roadmap

### `v0.2` — Daily-Driver Inspection & Hooks

- **`kura diff`:** Compare live source files against backup destinations by existence, size, `mtime`, and optional content hash without copying.
- **`kura doctor`:** Audit config health, APFS/clonefile support per destination volume, macOS TCC/Full Disk Access permissions on configured paths, broken symlinks, and missing sources.
- **Directory Sync Cleanup:** Opt-in `delete_extraneous: true` support to prune files from backup destinations that were removed or newly excluded from source directories.
- **Post-Backup Hooks:** Optional per-profile or top-level hooks (e.g., `git add -A && git commit` inside git-backed backup destinations).

### `v0.3+` — Safe Recovery, Local Snapshots & Scheduling

- **`kura restore`:** Restore files from a backup destination back to `$HOME`, requiring `--dry-run` preview or explicit confirmation and creating a pre-restore safety backup before overwriting live dotfiles.
- **APFS Versioned Snapshots:** Optional timestamped snapshot mode leveraging APFS `clonefile` with retention pruning (e.g., `keep_last: 10`) for near-zero-space local history.
- **`kura schedule [install|uninstall|status]`:** Manage a per-user `launchd` LaunchAgent plist (`~/Library/LaunchAgents/com.endlesstrax.kura.plist`) with logs directed to `~/Library/Logs/kura/backup.log`.
