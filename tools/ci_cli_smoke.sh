#!/usr/bin/env bash
set -euo pipefail

# Build and smoke-test standalone Go inferyard CLI (including zh-os-ops init) and inferyardd.
# Expects RUNNER_TEMP and optional RUNNER_OS in env.
: "${RUNNER_TEMP:?RUNNER_TEMP is required}"

ext=""
if [ "${RUNNER_OS:-}" = "Windows" ]; then
  ext=".exe"
fi

version="$(tr -d '\r\n' < studio/VERSION)"
bin="$RUNNER_TEMP/inferyard${ext}"
daemon_bin="$RUNNER_TEMP/inferyardd${ext}"
os_ops_dir="$RUNNER_TEMP/os-ops-init-smoke"

mise exec -- go build -o "$bin" ./cmd/inferyard
"$bin" --help > /dev/null
"$bin" --versions > /dev/null
"$bin" --schema studio_report > /dev/null
"$bin" bundles verify > /dev/null
"$bin" catalog verify > /dev/null

rm -rf "$os_ops_dir"
"$bin" init --out "$os_ops_dir" --bundle zh-os-ops > /dev/null
"$bin" bundles verify "$os_ops_dir/bundles/zh-os-ops.json" > /dev/null
rm -rf "$os_ops_dir"

mise exec -- go build -C studio \
  -ldflags "-X main.version=${version} -X inferyard/internal/embedded.VersionOverride=${version}" \
  -o "$daemon_bin" ./cmd/inferyardd
daemon_ver="$("$daemon_bin" --version | tr -d '\r')"
if [ "$daemon_ver" != "inferyardd ${version}" ]; then
  echo "Expected inferyardd --version 'inferyardd ${version}', got '${daemon_ver}'" >&2
  exit 1
fi
