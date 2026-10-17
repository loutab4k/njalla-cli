# Write safety and module ownership

The CLI is one Go executable with no runtime database or background worker. Products integrate through the process interface, environment credentials, and JSON files. No product-specific domain or server address belongs in the implementation.

## Ownership

| File | Responsibility |
|---|---|
| [main.go](../main.go) | Parse commands, select credentials, and orchestrate execution and results |
| [plan.go](../plan.go) | Own the writable record contract, selection, validation, preconditions, and operation parameters |
| [client.go](../client.go) | Exchange provider requests and preserve visible record snapshots |
| [credentials.go](../credentials.go) | Select environment credentials or use macOS Keychain |
| [storage.go](../storage.go) | Create private exports, backups, and synchronized journal entries |
| [install.sh](../install.sh) | Build and install one standalone binary |

`singleRecordPlan` translates short commands into the same plan consumed by `executeBatch`. There is one write execution path. `recordForWrite` owns the treatment of non-MX priority. `recordMatches` owns name and type matching.

## Execution order

```text
command and flags
  -> credential selection
  -> local plan validation and visible zone snapshots
  -> complete preflight
  -> preview, or private backup and prepared journal
  -> for each operation:
       reread zone and check preconditions
       sync attempt to journal
       send one provider request
       validate acknowledgement, reread after delete
       sync acknowledgement to journal
  -> final result
```

A short command reads the zone to construct its plan before the shared execution path fetches snapshots. A repeated identical `set` stops at a no-op result before backup creation.

The snapshot and journal make recovery inspectable. The CLI synchronizes the backup, initial journal, and directory entries before the first DNS write. An attempt is synchronized before its request. Acknowledgements are synchronized after the provider response. A filesystem error stops further writes.

## Concurrency and uncertainty

The provider can change between the final read and the write. Local preflight is optimistic concurrency, not a provider-enforced compare-and-swap. Two callers can both pass the same check. Serialize operational writers outside the CLI.

Batch operations run sequentially and stop on the first failure. Completed operations remain applied. A timeout, transport failure, malformed response, or journal failure can leave the latest outcome uncertain. Automatic retries could duplicate an `add`, so the client has no retry loop. Recovery requires a new snapshot and a new plan.

An automatic rollback has the same uncertainty and race conditions as a forward change. The project therefore stores an informational backup and requires an explicit reverse plan. A provider acknowledgement says nothing about recursive caches or the application behind an address.

## Security boundary

The executable accepts a token from the environment or macOS Keychain. Keychain uses an absolute system executable path and a hidden interactive prompt, without the token in process arguments. A Keychain profile separates credentials by name. A profile is not an authorization boundary because a nonempty environment token overrides it.

The API endpoint is fixed and redirects are blocked. Upstream errors are reduced to local messages or numeric status codes. Reflection checks prevent the configured token from entering normal JSON output, exports, or journals. These checks do not turn DNS values into public data or replace access control on stored artifacts.

The token limits visibility and write authority. The CLI cannot prove that its snapshot represents the complete zone. Prefix-limited tokens are useful for constrained tasks but cannot establish a general inventory.

## Maintain the project

Run the checks from the project root:

```sh
python3 scripts/check-docs.py
go test -race ./...
go vet ./...
gofmt -l *.go
sh -n install.sh
```

The Go tests use local `httptest` servers and temporary files. They cover wire formats, record validation, preflight, partial failure, token reflection, file protections, and short-command behavior. They do not test account permissions, live propagation, or the interactive Keychain prompt.

The documentation checker verifies local document links and headings, parses JSON examples, checks shell snippet syntax, builds a temporary executable, and validates the supplied plan examples. It never executes documented live DNS commands. Python 3, Go, and a POSIX shell are developer check requirements, not CLI runtime dependencies. The zsh snippet syntax check runs when zsh is available and reports a skip otherwise.

When changing a flag, record rule, or output field, update its canonical section in the [reference](reference.md) and the affected task guide in the same change. Keep the README as navigation. The source has no generated reference or separate schema file, so maintainers must compare the reference with the implementation.

Go 1.22 is the declared minimum in [go.mod](../go.mod). A check on a newer compiler does not establish compatibility with the minimum version. Keep validation results out of the repository; the docs make no claim of production readiness.
