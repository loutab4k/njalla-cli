# njalla-cli

Security profiles: core, desktop-cli

Standalone Go CLI for Njalla DNS using only the Go standard library (no third-party Go dependencies; minimum `go 1.22` in [go.mod](go.mod)). Record changes default to preview; `-apply` writes a synchronized private backup and journal first, with no automatic retries or rollbacks.

## Architecture and Safety

- [main.go](main.go) parses commands, selects credentials, and orchestrates execution; [plan.go](plan.go) owns record validation, matching, and preconditions; [client.go](client.go) talks to the fixed API endpoint with redirects blocked; [credentials.go](credentials.go) reads env token or macOS Keychain; [storage.go](storage.go) writes private exports, backups, and journals.
- See [docs/architecture.md](docs/architecture.md) for the execution order, concurrency limits, and security boundary, and [README.md](README.md) for the documentation map ([docs/getting-started.md](docs/getting-started.md), [docs/operations.md](docs/operations.md), [docs/reference.md](docs/reference.md)).
- Update [docs/reference.md](docs/reference.md) and the affected task guide whenever changing flags, record rules, or output fields.

## Verification

Run from the repository root (no credentials or live Njalla API calls required):

- `go vet ./...`
- `go test -race ./...` (local `httptest` servers and temporary files)
- `golangci-lint run`
- `python3 scripts/check-docs.py` (links, headings, JSON, shell syntax, offline `validate -plan` on examples)
- `gofmt -l *.go` and `sh -n install.sh`
- `~/Projects/dotfiles/shared/bin/project-gate` (runs `go vet ./...`, `go test -race ./...`, `golangci-lint run`, and validates `Security profiles:`)

## Agent Notes

- Read [AGENT_LEARNINGS.md](AGENT_LEARNINGS.md) before drafting docs or claiming test coverage; cite a specific test before calling behavior covered.
- Do not change live DNS during verification; keep validation outputs out of the repository.
