# Operate DNS and connect products

## Create a token for a product

1. Open the API token form in your Njalla account.
2. Set **Domains** to the product's zones, one per line.
3. Set **API Methods** to the methods needed by the product. For the full CLI workflow:

   ```text
   list-domains
   list-records
   add-record
   edit-record
   remove-record
   ```

4. To restrict write types, enter supported types in **API Record Types**, one per line. The CLI's supported types are in the [record reference](reference.md#record-fields).
5. Leave **API Record Prefixes** empty for general zone administration. For a token limited to a prefix, do not treat the returned records as a full zone inventory.
6. If all callers use known static egress addresses, restrict the token to those addresses in the field described as accepting IP addresses or CIDR networks.
7. Save the token in Keychain or your product's secret store. Do not place it in a plan, command argument, chat, or repository.

For read-only use, omit the three mutation methods. The CLI does not create tokens or change provider permissions. Njalla's detailed [API documentation](https://njal.la/api/) requires an account login.

## Select an account on macOS

Create a profile for the product:

```sh
njalla-cli login -profile my-product
njalla-cli auth -profile my-product
njalla-cli list -domain example.com -profile my-product
```

A nonempty `NJALLA_API_TOKEN` overrides the profile. To use only the Keychain profile, clear the override in the current shell:

```sh
unset NJALLA_API_TOKEN
njalla-cli auth -profile my-product
```

To replace the stored token, run `login` again for the same profile. Replacing a Keychain value does not revoke the old token in Njalla. To revoke a token, use the Njalla account interface.

## Connect Linux or CI

Install the binary on the runner. Build for the runner's operating system and CPU, for example Linux amd64:

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o njalla-cli-linux-amd64 .
```

Configure the runner's secret store to inject `NJALLA_API_TOKEN`. The CLI does not load `.env` files. `login` is macOS-only. For a manual macOS zsh environment override, enter the token without putting it in shell history:

```zsh
read -s 'NJALLA_API_TOKEN?Njalla API token: '; echo
export NJALLA_API_TOKEN
```

Keep the binary outside product source trees. `./install.sh` honors `BIN_DIR` for its destination.

In product automation, keep plans with the product and backups in persistent private storage. The following CI step requires a reviewed `dns-plan.json` and an injected token. It stops before writes unless `DNS_APPLY` is explicitly `true`:

```sh
set -eu
: "${NJALLA_API_TOKEN:?Inject the token from the CI secret store}"
: "${DNS_PLAN:?Set the path to the reviewed JSON plan}"
njalla-cli validate -plan "$DNS_PLAN"
njalla-cli batch -plan "$DNS_PLAN"
if [ "${DNS_APPLY:-false}" = true ]; then
    : "${DNS_BACKUP_DIR:?Set a persistent private backup directory}"
    njalla-cli batch -plan "$DNS_PLAN" -apply -backup-dir "$DNS_BACKUP_DIR"
fi
```

Serialize jobs that change the same zone. The CLI has no cross-process lock. Do not retry a failed apply automatically. Preserve stdout, stderr, and the private backup as restricted artifacts. DNS record values may contain sensitive data.

## Change one record

Replace the example zone and address with your target values. Preview first:

```sh
njalla-cli set -domain example.com -name www -type A -content 192.0.2.20 -ttl 300
```

Inspect the returned operation and its old values. To apply the same desired value:

```sh
njalla-cli set -domain example.com -name www -type A -content 192.0.2.20 -ttl 300 -apply
```

A repeated `set` with identical values returns `status: unchanged`. To select one record among several with the same name and type, use its ID from `list`:

```sh
njalla-cli set -domain example.com -id ID_FROM_LIST -content 192.0.2.20
```

To create an additional address, use `add` instead of `set`:

```sh
njalla-cli add -domain example.com -name www -type A -content 192.0.2.21 -ttl 300
```

To delete, select an ID or an explicit name and type. Preview before adding `-apply`:

```sh
njalla-cli delete -domain example.com -id ID_FROM_LIST
```

Do not publish an AAAA record until the target service works over IPv6. An assigned IPv6 address alone does not prove routing, firewall, or HTTPS availability.

## Apply a reviewed batch

1. Export the zone to a new filename:

   ```sh
   njalla-cli export -domain example.com -out records-before.json
   ```

2. Copy an [example plan](../examples/changes.json) and replace the zone, IDs, and record values. Copy `expect` from the current record using the [plan schema](reference.md#plan-schema).
3. Validate locally, then check live preconditions:

   ```sh
   njalla-cli validate -plan changes.json
   njalla-cli batch -plan changes.json
   ```

4. Review the preview. It does not freeze the provider state or authorize a later change.
5. Apply with a persistent private backup directory:

   ```sh
   njalla-cli batch -plan changes.json -apply -backup-dir ./backups
   ```

6. Read the zone again and check public DNS. Use a new export filename because existing files are never overwritten:

   ```sh
   njalla-cli export -domain example.com -out records-after.json
   dig @1.1.1.1 www.example.com A
   dig @8.8.8.8 www.example.com A
   ```

If a local VPN intercepts DNS, repeat resolution from an independent host or DNS-over-HTTPS resolver. For an address change, also check the target service with the correct hostname and TLS certificate.

## Recover a stopped batch

Do not rerun the original batch. Earlier writes may have succeeded, including the last unacknowledged request.

1. Find the backup directory in stderr. Retain `backup.json` and `journal.jsonl`.
2. Read stdout for `acknowledged_operations`, `stopped_at_operation`, and `current_operation_may_have_applied`.
3. Export every affected zone using a new filename.
4. Compare the current records with the plan and journal. An `attempt` without an `acknowledged` event has an uncertain outcome. A missing acknowledgement does not prove that no write happened.
5. Prepare a new plan for only the remaining changes. For a rollback, use the current IDs and current values as `expect`, with the old values as the desired record.
6. Validate and preview the new plan before applying.

Deleting and recreating a record can change its ID. A backup is informational JSON, not an importable plan. Do not pass `backup.json` directly to `batch`.

## Resolve common failures

| Symptom | Action |
|---|---|
| `no credential` | Set the environment variable or run macOS `login` for the intended profile. |
| Unexpected credential source | Check `auth`, then remove an unintended environment override. Never print the token. |
| Njalla API error or HTTP status | Check the token's domain, method, type, prefix, and IP restrictions in Njalla. Read live state before retrying a failed write. |
| Multiple matching records | List the zone and select the intended ID. |
| Record not found or not visible | Check the zone, ID, and token scope. Do not infer absence from a restricted token. |
| Pre-write check failed | Re-export and review changes made by another writer. Prepare a new plan. |
| Cannot create output file | Choose a new filename. Existing exports and leaf symlinks are not overwritten. |
| Cannot create backup directory | Ensure its parent exists and the selected path is a directory, not a symlink. |
| API response differs from requested values | Inspect current DNS and the journal before proceeding. Do not treat the request as failed without checking. |
| JSON parsing failed in automation | Parse stdout separately from stderr. Check the exit code before consuming a success result. |
