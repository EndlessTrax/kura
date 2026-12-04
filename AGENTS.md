# AGENTS.md

Repository governance and engineering standards for all AI coding assistants and human contributors. Keep this file concise; place deep design docs under `docs/`.

## 1. Architecture-First Workflow

- **Plan before editing:** For any change touching more than 2 files, modifying public interfaces, or altering data schemas, present a concise implementation plan (affected files, interfaces, invariants, and rollback/test strategy) and wait for human approval before editing.
- **Minimal, modular diffs:** Keep changes tightly scoped to the requested task. Do not refactor unrelated code or reformat untouched files.
- **Explicit trade-offs:** Call out concurrency, failure modes, dependency additions, and backwards-compatibility impacts explicitly.

## 2. Go Standards

- **Formatting & static checks:** Run `gofmt -w .`, `go vet ./...`, and `golangci-lint run` (if configured).
- **Testing & race safety:** Run `go test -race ./...` for all modified packages.
- **Idioms:** Wrap errors with context (`fmt.Errorf("context: %w", err)`), never silently discard errors, propagate `context.Context` as the first parameter for I/O or cancellable work, and ensure every spawned goroutine has a bounded lifetime.

## 3. Git & Signed Conventional Commits

- **Conventional Commits required:** Format all commits as `<type>(<scope>): <imperative summary>` where `<type>` is one of `feat`, `fix`, `refactor`, `docs`, `test`, `perf`, `build`, `ci`, or `chore`.
- **Signed commits only:** All commits must be cryptographically signed (`git commit -S` with GPG or SSH signing configured). Never pass `--no-gpg-sign` or `--no-verify` to bypass hooks or signing.
- **Branch hygiene:** Never commit directly to `main` or `master`, and never run destructive Git commands (`git push --force`, `git reset --hard`, `git clean -fd`) without explicit human authorization.

## 4. Security & Manual PR Review Gates

- **Zero secrets:** Never commit API keys, tokens, `.env` files, or credentials. Verify `.gitignore` before staging new config files.
- **Human review gate:** Every change must be reviewed manually by a human before merge. Agents must **never** auto-merge pull requests, approve PRs, or resolve human review threads.
- **PR handoff summary:** When finishing a task, provide:
  1. Summary of architectural decisions and files changed.
  2. Exact verification commands run and their real observed output (never fabricate test results).
  3. Any remaining risks, assumptions, or follow-up items for the human reviewer.
