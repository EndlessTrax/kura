# Contributing to kura

Thank you for your interest in contributing to **kura**. Please review this guide alongside [AGENTS.md](./AGENTS.md) before opening a pull request.

---

## Prerequisites

- **macOS (APFS)** — required for running real `clonefile(2)`, extended attribute, and case-insensitive path integration tests (`//go:build darwin`).
- **Go 1.26+**
- **golangci-lint v2** (matching [`.golangci.yml`](./.golangci.yml))
- **Git commit signing** configured (`git commit -S` via SSH or GPG)

---

## Development Workflow

1. Branch off an up-to-date `main` (`git checkout -b feat/<short-name>` or `fix/<short-name>`). Never commit directly to `main`.
2. Keep pull requests minimal, modular, and scoped to a single change. For larger changes (more than 2 files, public interface changes, or config schema changes), describe the design trade-offs, invariants, and verification plan first.
3. Use **signed Conventional Commits** (`<type>(<scope>): <imperative summary>`), e.g.:
   - `feat(config): ...`
   - `fix(fsutil): ...`
   - `docs: ...`

---

## Local Verification

Before pushing or opening a pull request, run:

```bash
gofmt -w .
go vet ./...
golangci-lint run
go test -race -count=1 -cover ./...
CGO_ENABLED=0 go build ./...
```

### Testing Expectations

- All tests must pass with `-race` enabled and without skipped or relaxed assertions.
- Filesystem tests in `internal/fsutil` and `internal/backup` should use real APFS `t.TempDir()` fixtures and assert zero leftover `.kura-tmp-*` files.
- Never commit secrets, API tokens, or local `.env` files.
