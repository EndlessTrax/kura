# Security Policy

## Supported Versions

| Version | Supported |
| :--- | :---: |
| `v0.1.x` | Yes |

---

## Reporting a Vulnerability

Please **do not** open a public GitHub issue for security vulnerabilities.

Report security issues privately via GitHub Security Advisories:

- **Report URL:** <https://github.com/EndlessTrax/kura/security/advisories/new>

Include as much detail as possible: affected `kura version`, macOS version, steps to reproduce, and potential impact.

---

## Security Model & Guarantees

Because `kura` regularly handles sensitive files such as `~/.ssh`, `~/.gnupg`, `~/.aws`, and `~/.kube`, the following safeguards are enforced by design:

- **Zero Runtime Network Activity:** `kura` makes no outbound network requests and collects no telemetry.
- **Restrictive Secret Staging:** Cross-volume streaming fallback creates sibling temporary files with `O_CREATE|O_EXCL|O_WRONLY` at mode `0600` before transferring data or setting final permissions—preventing transient world-readable exposure of private keys.
- **Permission Preservation:** Restrictive directory modes (such as `0700` on `~/.ssh`) and file permissions (`0600`, `0400`) are preserved at the destination.
- **Atomic Replacement:** Files and symlinks are staged as sibling temp entries (`.<name>.kura-tmp-<hex>`) and committed via `os.Rename`, preventing partial/truncated overwrites on interruption.
- **Path Traversal & Recursion Guards:**
  - Explicit `dest:` targets reject leading `/`, `.`, and `..` traversal escaping the backup destination.
  - Self-containment checks (case-insensitive for APFS) reject destinations placed inside source directories or followed symlink directory targets.
  - Default `symlinks: preserve` recreates links verbatim without traversing external paths; `symlinks: follow` enforces active `(dev, ino)` cycle detection.
  - Non-regular special files (FIFOs, sockets, device nodes) are skipped without opening.
- **macOS Extended Attribute Hygiene:** Strips `com.apple.quarantine` from cloned/copied backups and avoids propagating `com.apple.provenance`.
- **Supply-Chain Hardening:**
  - Minimal dependency graph (4 direct Go modules: `cobra`, `yaml/v3`, `x/sys`, `doublestar/v4`).
  - Reproducible `CGO_ENABLED=0 -trimpath` builds with published `checksums.txt` SHA256 digests.
  - All third-party GitHub Actions workflows pinned to full 40-character commit SHAs.
