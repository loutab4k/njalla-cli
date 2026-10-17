# njalla-cli

A standalone command-line tool for Njalla DNS. Use the same binary from your terminal, product scripts, or CI. The project uses the Go standard library and has no third-party Go dependencies.

Record changes default to a preview. Applying a change requires `-apply` and creates a private backup and journal first. A batch is not atomic, and an API acknowledgement does not prove DNS propagation.

## Install

```sh
brew install loutab4k/tap/njalla-cli
```

Without Homebrew, use `go install github.com/loutab4k/njalla-cli@latest` or `./install.sh` from a checkout. See [Getting started](docs/getting-started.md).

## Choose a guide

| Your goal | Document |
|---|---|
| Install the CLI and inspect your first zone | [Getting started](docs/getting-started.md) |
| Connect another product, change DNS, or recover a failed batch | [Operations and integration](docs/operations.md) |
| Look up commands, flags, JSON fields, and limits | [Command and plan reference](docs/reference.md) |
| Understand ownership, write safety, and trade-offs | [Architecture](docs/architecture.md) |

Documentation follows [Diátaxis](https://diataxis.fr/): a tutorial, task guides, reference, and explanation. CLI behavior is verified against the local source. Provider API details remain subject to the permissions and behavior of your Njalla account.

## Check a checkout

Run these commands from this project directory:

```sh
python3 scripts/check-docs.py
go test -race ./...
go vet ./...
```

The documentation check builds a temporary binary and validates the example plans without credentials or network calls to Njalla. The Go tests use local HTTP test servers. Neither command changes live DNS.
