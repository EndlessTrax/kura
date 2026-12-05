## Summary

<!-- Describe what this PR changes and why. -->

## Architectural Decisions & Trade-offs

<!-- Note concurrency, failure modes, dependency changes, or backwards-compatibility impacts. -->

## Verification

<!-- Paste exact verification commands run and their real observed output. -->

- [ ] `gofmt -w .`
- [ ] `go vet ./...`
- [ ] `golangci-lint run`
- [ ] `go test -race -count=1 -cover ./...`
- [ ] `CGO_ENABLED=0 go build ./...`

## Checklist

- [ ] Commits are signed (`git commit -S`) and follow Conventional Commits
- [ ] Changes stay scoped to the task without unrelated refactors
- [ ] Relevant documentation updated
