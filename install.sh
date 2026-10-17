#!/bin/sh
set -eu
root=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)
bin_dir=${BIN_DIR:-"$HOME/.local/bin"}
build_dir=$(mktemp -d "${TMPDIR:-/tmp}/njalla-cli-build.XXXXXX")
trap 'rm -f "$build_dir/njalla-cli"; rmdir "$build_dir"' EXIT HUP INT TERM
cd "$root"
CGO_ENABLED=0 go build -trimpath -o "$build_dir/njalla-cli" .
mkdir -p "$bin_dir"
install -m 0755 "$build_dir/njalla-cli" "$bin_dir/njalla-cli"
printf 'Installed: %s/njalla-cli\n' "$bin_dir"
