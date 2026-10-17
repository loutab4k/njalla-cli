# Inspect your first DNS zone

You will install the CLI, connect an account, and read a zone. This tutorial does not change DNS.

You need a Njalla API token for the account you want to inspect. The examples assume macOS and a token that can call `list-domains` and `list-records` for your zone. Go 1.22 or later and a POSIX shell are needed only for the installation methods that build from source; the installed binary does not need Go.

## Install the binary

1. Install with Homebrew and check the version:

   ```sh
   brew install loutab4k/tap/njalla-cli
   njalla-cli version
   ```

   The version command prints the executable name and version.

   Without Homebrew, either install with Go, which places the binary in `GOBIN` (default `$(go env GOPATH)/bin`):

   ```sh
   go install github.com/loutab4k/njalla-cli@latest
   export PATH="$(go env GOPATH)/bin:$PATH"
   ```

   Or run the installer from a checkout of the repository. It prints its destination; the default is `~/.local/bin/njalla-cli`:

   ```sh
   ./install.sh
   export PATH="$HOME/.local/bin:$PATH"
   ```

   With either method, run `njalla-cli version` to check the installed binary.

2. Clone the repository for its example plans, then validate one offline:

   ```sh
   git clone https://github.com/loutab4k/njalla-cli.git
   cd njalla-cli
   njalla-cli validate -plan examples/changes.json
   ```

   Expect `status: valid`, `operations: 3`, and `network_used: false` in JSON. The example uses reserved example addresses and placeholder IDs. Do not apply it to a real account.

## Save the API token

1. Run:

   ```sh
   njalla-cli login
   ```

2. At `password data for new item:`, paste the Njalla API token and press Enter. This prompt comes from macOS Keychain. Input is hidden. Enter the same token again if the system requests confirmation. Do not enter your Njalla account password.
3. Check the selected credential source:

   ```sh
   njalla-cli auth
   ```

   With no `NJALLA_API_TOKEN` environment override, expect `source: keychain`, `profile: default`, and `network_used: false`. This checks local credentials, not account permissions.

## Read a zone

1. Verify real API access:

   ```sh
   njalla-cli domains
   ```

   The result contains a `domains` array. A restricted token might not allow this method even when it can read a specific zone.

2. Replace `example.com` with a domain allowed by your token:

   ```sh
   njalla-cli list -domain example.com
   ```

   Expect a snapshot with `version`, `created_at`, `domain`, and `records`. Records retain their provider fields and IDs.

3. Filter the same zone:

   ```sh
   njalla-cli list -domain example.com -name www -type A
   ```

   No matches produces an empty `records` array. A token with limited visibility cannot prove that the zone has no other records.

Continue with [operations and integration](operations.md) to preview and apply a change, use Linux, or connect another product.
