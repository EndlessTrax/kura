# Configuration & JSON Output Reference

Default configuration path: `${XDG_CONFIG_HOME:-$HOME/.config}/kura/config.yaml` (overridable via `-c, --config`).

Starter example: [examples/config.yaml](../examples/config.yaml).

---

## 1. Schema Reference (`version: 1`)

`kura` uses strict YAML v1 decoding (`KnownFields(true)` plus AST validation on `sources`). Unknown keys, duplicate keys within a source mapping, wrong types, multi-document YAML streams, and unquoted `~` nulls in `sources` fail immediately with line and column context (exit code `2`).

### Top-Level Fields

| Field | Type | Required | Description |
| :--- | :--- | :---: | :--- |
| `version` | `int` | Yes | Must be `1`. |
| `defaults` | object | No | Shared defaults inherited by profiles. |
| `profiles` | `map<string, profile>` | Yes | At least one non-empty named profile must be defined. |

### `defaults` Fields

| Field | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `destination` | `string` | `""` | Default backup destination directory (inherited when a profile omits `destination`). |
| `mirror_paths` | `bool` | `true` | Mirror `$HOME`-relative layout (`<dest>/<rel>`), or flatten to `<dest>/<basename>` when `false`. |
| `symlinks` | `string` | `"preserve"` | `"preserve"` (recreate symlinks verbatim) or `"follow"` (dereference targets with cycle detection). |
| `use_default_excludes` | `bool` | `true` | Automatically exclude standard macOS metadata (`**/.DS_Store`, `**/._*`, `**/.Spotlight-V100`, `**/.Trashes`, `**/.fseventsd`). |
| `exclude` | `[]string` | `[]` | `doublestar` glob patterns applied across all profiles (always inherited; `use_default_excludes` toggles only the built-in macOS globs). |
| `sources` | `[]SourceEntry` | `[]` | Shared source files or directories inherited when `inherit_defaults: true`. |

### `profiles.<name>` Fields

| Field | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `destination` | `string` | `defaults.destination` | Profile backup destination directory (required if `defaults.destination` is unset). |
| `mirror_paths` | `bool` | `defaults.mirror_paths` | Override `mirror_paths` for this profile. |
| `symlinks` | `string` | `defaults.symlinks` | Override symlink policy (`"preserve"` or `"follow"`). |
| `use_default_excludes` | `bool` | `defaults.use_default_excludes` | Override built-in macOS metadata excludes for this profile. |
| `inherit_defaults` | `bool` | `true` | When `false`, skips `defaults.sources` (still inherits `defaults.destination`, `defaults.symlinks`, `defaults.mirror_paths`, `defaults.use_default_excludes`, and `defaults.exclude` unless overridden). |
| `exclude` | `[]string` | `[]` | Additional profile-scoped exclude glob patterns. |
| `sources` | `[]SourceEntry` | `[]` | Profile sources (a profile must resolve to at least one source after inheritance). |

### `SourceEntry` Format

Each element of `sources` may be either a plain string path or an object mapping:

```yaml
sources:
  - "~/.zshrc"
  - path: "~/.ssh"
    exclude:
      - "**/known_hosts.old"
  - path: "~/.Brewfile"
    dest: "homebrew/Brewfile"
```

| Field | Type | Required | Description |
| :--- | :--- | :---: | :--- |
| `path` | `string` | Yes | Source file or directory path. |
| `dest` | `string` | No | Relative target path inside `<destination>`. Rejects leading `/`, `.`, and `..` traversal outside `<destination>`. |
| `exclude` | `[]string` | No | Exclude glob patterns scoped strictly to this source entry. |

---

## 2. Path Expansion & Destination Mapping

### Expansion Order

1. Environment variables (`$VAR` / `${VAR}`) expand via `os.ExpandEnv`.
2. Leading `~` or `~/` expands against `$HOME` (`~otheruser` is rejected with an error).
3. Relative paths (neither starting with `/` nor `~`) are anchored to `$HOME` (for example, `.gitconfig` resolves to `$HOME/.gitconfig`).
4. Paths expanding to an empty or whitespace-only string are rejected.

> **Tip:** Always quote `"~"` or `"~/..."` in YAML. Unquoted `~` is parsed by YAML as `null` (`!!null`) and rejected in `sources`.

Note for `--config`: when passed explicitly on the CLI (`kura -c my.yaml`), relative config paths resolve from the current working directory unless prefixed with `~/` or `~`.

### Destination Mapping Rules

1. **Explicit `dest:` set:** Maps to `<destination>/<dest>`. Must remain strictly relative inside `<destination>`.
2. **`mirror_paths: true` (default):**
   - Sources under `$HOME` map to `<destination>/<home_relative_path>` (case-preserved; segment comparison is case-insensitive on APFS).
   - Sources outside `$HOME` (such as `/etc/hosts`) map to `<destination>/_root/<abs_without_leading_slash>` (e.g., `<destination>/_root/etc/hosts`).
3. **`mirror_paths: false`:**
   - Maps to `<destination>/<basename>`. Any collision fails with exit code `2`.

---

## 3. Inheritance, Overrides & Excludes

### Profile Source Overrides

- When `inherit_defaults: true` and a profile lists a source whose expanded path matches an entry in `defaults.sources` (using APFS case-insensitive comparison), the profile entry **overrides** the inherited default entry in place—replacing its `dest:` and source-level `exclude:` rather than triggering a duplicate/collision error.
- Duplicate source paths within `defaults.sources` or within a single profile's own `sources` list are rejected.

### Exclude Layering & Glob Behavior

Effective excludes for each source are merged and deduplicated in order:

1. Built-in macOS excludes (when `use_default_excludes: true`): `**/.DS_Store`, `**/._*`, `**/.Spotlight-V100`, `**/.Trashes`, `**/.fseventsd`
2. `defaults.exclude`
3. `profiles.<name>.exclude`
4. `source.exclude`

Patterns are validated at load time using `doublestar/v4` (`/` separators). During directory walks, matching directories (including patterns ending in `/**` or `/`, such as `**/node_modules/**` or `**/.git/**`) are pruned immediately before descending into subdirectories.

---

## 4. Safety Guards

- **Self-containment:** Any profile whose destination lies inside (or equals) a source directory or a followed-mode symlink target directory fails with exit code `2`.
- **Collisions:** Destination paths are normalized and compared case-insensitively (APFS semantics) both at config load time and during directory walks. Cross-profile collisions between distinct sources fail with exit code `2`, while multiple profiles inheriting the same `defaults.sources` entry at a shared destination deduplicate cleanly.

---

## 5. `--json` Output Schemas

When `--json` is passed, `kura` emits a single JSON document to `stdout`. Structured `slog` logs (if emitted) write to `stderr`.

### `kura backup --json`

```json
{
  "dry_run": false,
  "aborted": false,
  "profiles": [
    {
      "profile": "shell",
      "planned": 3,
      "copied": 2,
      "cloned": 2,
      "streamed": 0,
      "symlinks": 0,
      "dirs": 1,
      "skipped": 1,
      "errors": 0
    }
  ],
  "totals": {
    "planned": 3,
    "copied": 2,
    "cloned": 2,
    "streamed": 0,
    "symlinks": 0,
    "dirs": 1,
    "skipped": 1,
    "errors": 0
  },
  "results": [
    {
      "profile": "shell",
      "kind": "file",
      "source_path": "/Users/you/.zshrc",
      "dest_path": "/Users/you/Backups/dotfiles/.zshrc",
      "method": "clonefile"
    }
  ],
  "skipped": [
    {
      "profile": "shell",
      "source_path": "/Users/you/.config/.DS_Store",
      "dest_path": "/Users/you/Backups/dotfiles/.config/.DS_Store",
      "reason": "excluded",
      "detail": "**/.DS_Store"
    }
  ],
  "errors": [
    {
      "profile": "shell",
      "source_path": "/Users/you/.missing",
      "dest_path": "/Users/you/Backups/dotfiles/.missing",
      "error": "stat ...: no such file or directory"
    }
  ]
}
```

- `results` is included when `--dry-run` or `--verbose` is set.
- `skipped` is included when `--verbose` is set and at least one entry was skipped.
- `errors` is included only when `len(errors) > 0`.

### `kura list --json`

```json
{
  "config_path": "/Users/you/.config/kura/config.yaml",
  "profiles": [
    {
      "name": "shell",
      "destination": "/Users/you/Backups/dotfiles",
      "sources": 6,
      "mirror_paths": true,
      "symlinks": "preserve",
      "inherit_defaults": true
    }
  ]
}
```

### `kura validate --json`

```json
{
  "config_path": "/Users/you/.config/kura/config.yaml",
  "valid": true,
  "profile_count": 1,
  "source_count": 6,
  "destinations": [
    {
      "profile": "shell",
      "destination": "/Users/you/Backups/dotfiles",
      "reachable": true,
      "writable": true
    }
  ],
  "warnings": [
    "profile shell source \"/Users/you/.missing\": ..."
  ]
}
```

(`error` on each destination object and `warnings` on the root object are omitted when empty.)

### `kura init --json`

```json
{
  "path": "/Users/you/.config/kura/config.yaml",
  "overwritten": false
}
```

### `kura version --json`

```json
{
  "version": "v0.1.0",
  "commit": "abcdef1",
  "date": "2026-12-05T00:00:00Z",
  "go_version": "go1.27.4",
  "os": "darwin",
  "arch": "arm64"
}
```

### Command Errors (`--json`)

When a command exits non-zero before emitting a command payload (for example, invalid YAML or unknown `--profile`), `stdout` receives:

```json
{
  "error": "config \"...\": ...",
  "exit_code": 2
}
```
