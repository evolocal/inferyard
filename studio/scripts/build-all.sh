#!/bin/sh
set -eu
version=$(tr -d '\r\n' < VERSION)
build_time=$(date -u +%Y-%m-%dT%H:%M:%SZ)
git_commit=$(git rev-parse HEAD 2>/dev/null || true)
ldflags="-X inferyard/studio/internal/core.BuildTime=$build_time -X inferyard/internal/embedded.VersionOverride=$version"
if [ -n "$git_commit" ]; then
  ldflags="$ldflags -X inferyard/studio/internal/core.GitCommit=$git_commit"
fi
cli_ldflags="-X main.version=$version -X inferyard/internal/embedded.VersionOverride=$version"
for target in darwin/arm64 windows/amd64 linux/amd64; do
  os=${target%/*}
  arch=${target#*/}
  output="build/$os-$arch/inferyard-studio"
  cli_output="build/$os-$arch/inferyard"
  daemon_output="build/$os-$arch/inferyardd"
  if [ "$os" = windows ]; then
    output="$output.exe"
    cli_output="$cli_output.exe"
    daemon_output="$daemon_output.exe"
  fi
  mkdir -p "build/$os-$arch"
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -tags release,mygo_noinspector -ldflags "$ldflags" -o "$output" .
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -ldflags "$cli_ldflags" -o "$cli_output" ../cmd/inferyard
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -ldflags "$cli_ldflags" -o "$daemon_output" ./cmd/inferyardd
  printf '%s: go build exit=0\n' "$target"
done
mise exec -- python scripts/package.py
