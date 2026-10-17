# Command and plan reference

This page describes the local CLI contract. Provider permissions can restrict the records visible to any command.

## Commands

Flags follow the command. Commands that parse flags reject extra positional arguments and unsupported flags. `help` and `version` produce text. Data commands produce JSON. Interactive `login` also invokes the native Keychain prompt.

| Command | Required input | Optional flags | Effect |
|---|---|---|---|
| `help` | None | Top-level `-h`, `--help`, or command `-h` also shows help | Offline usage text |
| `version` | None | None | Offline version text |
| `login` | macOS interactive terminal | `-profile` | Create or replace a Keychain credential |
| `auth` | A credential | `-profile` | Validate local credential availability and format, without API access |
| `domains` | A credential | `-profile` | Call `list-domains` |
| `list` | `-domain` | `-name`, `-type`, `-out`, `-profile` | Read and optionally filter records |
| `export` | `-domain`, `-out` | `-profile` | Save an unfiltered snapshot |
| `set` | `-domain`, `-content` | `-name`, `-type`, `-id`, `-ttl`, `-prio`, `-apply`, `-backup-dir`, `-profile` | Create or update one record |
| `add` | `-domain`, `-content` | `-name`, `-type`, `-ttl`, `-prio`, `-apply`, `-backup-dir`, `-profile` | Create an additional record |
| `delete` | `-domain` and either `-id` or both `-name` and `-type` | `-apply`, `-backup-dir`, `-profile` | Delete one record |
| `batch` | `-plan` | `-apply`, `-backup-dir`, `-profile` | Preview or apply a validated plan |
| `validate` | `-plan` | None | Check a plan offline |

`set`, `add`, `delete`, and `batch` do not write DNS unless `-apply` is true. `set` returns `unchanged` without a write when all desired values match.

### Selection and defaults

- Domain names are lowercased and lose one trailing dot. Zones must be ASCII hostnames containing a dot.
- `list` compares names without case sensitivity. Its type filter is uppercased. Empty filters match all records.
- `set` without an ID selects by name and type. Missing name defaults to `@`. Missing type defaults to `A`.
- With `set -id`, omitted name and type are taken from the existing record. Explicit name or type values describe the replacement record, not extra selection guards.
- `set` preserves existing TTL and MX priority when omitted. New records default to TTL 3600. `-ttl 0` remains zero.
- `add` defaults to name `@` and type `A`. Exact duplicate records and CNAME conflicts fail preflight.
- Multiple matches for `set` or `delete` fail. An unknown ID fails instead of creating a record.
- `delete` rejects simultaneous ID and name or type flags. Without an ID, both selector values must be nonempty. A missing target is an error.

### Credentials

| Setting | Meaning |
|---|---|
| `NJALLA_API_TOKEN` | Nonempty value overrides Keychain on every platform |
| `-profile` | Keychain account name, default `default` |
| Keychain service | `njalla-cli` |
| Profile syntax | 1–64 ASCII letters, digits, dots, hyphens, or underscores |
| Token syntax | Nonempty printable ASCII without whitespace |
| Keychain read timeout | 10 seconds |

`login` stores credentials through `/usr/bin/security` on macOS. It does not call Njalla to validate permissions. The CLI does not load token files or `.env` files. `auth` reports `source: environment` or `source: keychain`, with `network_used: false`.

## Plan schema

A plan is one JSON object with `version: 1` and 1–1000 ordered `operations`:

```json
{
  "version": 1,
  "operations": [
    {
      "action": "edit",
      "domain": "example.com",
      "id": "ID_FROM_EXPORT",
      "expect": {"name": "www", "type": "A", "content": "192.0.2.10", "ttl": 300},
      "record": {"name": "www", "type": "A", "content": "192.0.2.20", "ttl": 300}
    }
  ]
}
```

| Action | Required fields | Forbidden fields |
|---|---|---|
| `add` | `domain`, `record` | `id`, `expect` |
| `edit` | `domain`, `id`, `expect`, `record` | None |
| `delete` | `domain`, `id`, `expect` | `record` |

`expect` is the complete old writable record. `record` is the complete replacement, not a patch. Neither object contains `id` or `domain`. IDs are strings of 1–128 printable ASCII characters without whitespace. The same domain and ID cannot be targeted twice in one plan.

Unknown fields, duplicate JSON keys, multiple documents, and invalid operations fail validation. Field names must use their exact lowercase spelling. A plan is limited to 8 MiB. Type values in plans must be uppercase. CLI type flags are normalized separately.

Preflight evaluates operations in order against the visible snapshot, including earlier operations in the plan. It rejects duplicate records, stale expectations, missing targets, and CNAME conflicts. Preconditions compare writable values exactly, including name case, target trailing dots, TTL, and MX priority.

### Record fields

| Field | Contract |
|---|---|
| `name` | Relative ASCII name, `@`, `*`, or a wildcard such as `*.sub`. Full names ending in the zone and names with a trailing dot fail. Use punycode for IDNs. Underscores are accepted for TXT and CNAME. |
| `type` | `A`, `AAAA`, `CNAME`, `TXT`, `MX`, or `NS` |
| `content` | 1–65535 bytes, without control characters |
| `ttl` | Required integer, 0–2147483647 seconds. Plan records have no implicit TTL. |
| `prio` | Required for MX, integer 1–65535. Forbidden for other writable types. |

A content value must be IPv4 for A, or unscoped IPv6 for AAAA. IPv4-mapped IPv6 is rejected. CNAME, MX, and NS content must be an ASCII hostname, with an optional trailing dot. TXT content cannot contain double quotes. These are CLI validation rules, not an exhaustive specification of provider capabilities.

Unsupported types remain visible in snapshots and participate in conflict checks. The CLI cannot edit or delete them. A record with null TTL cannot satisfy the writable record contract.

## Output and exit status

Exit code 0 means the command completed. Exit code 1 means the CLI reported an error. Process termination and shell-level failures can produce other statuses.

| Result | Important fields |
|---|---|
| Zone snapshot | `version`, `created_at`, `domain`, `records` |
| Domain list | `domains` array, with raw provider domain fields |
| Offline validation | `status: valid`, `operations`, `network_used: false` |
| Preview | `mode: dry-run`, `operations`, `warning` |
| No change | `status: unchanged`, `domain`, `mode: no-op` |
| Export | `status: exported`, `records` count |
| Apply success | `status: applied`, `acknowledged_operations`, `warning` |
| Partial failure | `status: stopped`, `acknowledged_operations`, `stopped_at_operation`, `current_operation_may_have_applied`, `reason`, `next_step` |

During apply, stderr receives a JSON object with `status: prepared` and `backup_directory`. Ordinary errors are text on stderr. A stopped batch can emit JSON on stdout and an error on stderr. If output or journal writes fail, the full report may be unavailable.

The provider acknowledgement is checked against the desired record for add and edit. Delete also reads the zone again and checks that the ID is absent. Public DNS propagation and service reachability are outside this success result.

## Backups and exports

| Artifact | Contents | Permissions on creation |
|---|---|---|
| Export JSON | Snapshot with raw provider record fields | `0600` |
| Run directory `njalla-*` | One apply attempt | `0700` |
| `backup.json` | Version, timestamp, warning, plan, and per-zone snapshots | `0600` |
| `journal.jsonl` | Prepared event, attempt and acknowledgement events, final or stopped result | `0600` |

Files are created exclusively. Existing files and leaf symlinks are not overwritten. The selected backup directory must be an existing directory or a new final directory whose parent exists. The CLI rejects a symlink as that directory, but does not promise symlink-free ancestor paths.

By default, apply uses `njalla-cli` under Go's `os.UserCacheDir`: `$HOME/Library/Caches` on macOS, or `$XDG_CACHE_HOME` and otherwise `$HOME/.cache` on Linux. An explicit `-backup-dir` overrides this location. Caches may be purged. Persistent operational backups require an explicit retained directory.

Backup files can contain private TXT values and other sensitive DNS content. They include only records visible to the token. There is no built-in retention, automatic rollback, or account-wide backup.

## Network behavior

- Endpoint: `https://njal.la/api/1/`, fixed in the executable.
- Protocol: JSON-RPC over HTTPS, using the `Njalla` authorization scheme.
- HTTP client timeout: 20 seconds per request, not per batch.
- API response limit: 8 MiB.
- Redirects: rejected without forwarding credentials.
- Retries: none, including read requests.
- Signals: interrupt and SIGTERM cancel the active context. An interrupted write may already have applied.
- Error output omits upstream bodies, headers, and messages. Responses and serialized outputs are checked for literal or JSON-decoded reflection of the token.

## Sources

Local owners are [main.go](../main.go), [plan.go](../plan.go), [client.go](../client.go), [credentials.go](../credentials.go), and [storage.go](../storage.go).

External references are [Njalla API setup](https://guides.njal.la/guide/python-initial-api-setup), [Njalla API documentation](https://njal.la/api/), and [Go UserCacheDir](https://pkg.go.dev/os#UserCacheDir). The API documentation redirects to sign-in without an account. The local contract above is established by source and offline checks, not by claims of complete provider coverage.
