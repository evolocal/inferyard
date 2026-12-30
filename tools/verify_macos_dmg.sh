#!/usr/bin/env bash
set -euo pipefail

: "${VERSION:?VERSION is required}"
: "${MOUNT_POINT:?MOUNT_POINT is required}"

mkdir -p "$MOUNT_POINT"
hdiutil attach \
  "dist/studio-darwin-arm64/inferyard-studio-v${VERSION}-darwin-arm64.dmg" \
  -readonly -nobrowse -mountpoint "$MOUNT_POINT"
test -L "$MOUNT_POINT/Applications"
test "$(readlink "$MOUNT_POINT/Applications")" = "/Applications"
test -f "$MOUNT_POINT/InferYard Studio.app/Contents/Resources/AppIcon.icns"
test -f "$MOUNT_POINT/InferYard Studio.app/Contents/Resources/LICENSE"
cli_binary="$MOUNT_POINT/InferYard Studio.app/Contents/MacOS/inferyard"
test -x "$cli_binary"
mise exec -- python ../tools/release_ci.py verify-dmg-entries
if [ "${MACOS_SIGNED:-false}" = "true" ]; then
  : "${APPLE_TEAM_ID:?APPLE_TEAM_ID is required when MACOS_SIGNED=true}"
  mise exec -- python ../tools/macos_sign.py verify \
    --dmg "dist/studio-darwin-arm64/inferyard-studio-v${VERSION}-darwin-arm64.dmg" \
    --app "$MOUNT_POINT/InferYard Studio.app" \
    --cli "$cli_binary" \
    --cli "dist/studio-darwin-arm64/inferyardd-v${VERSION}-darwin-arm64" \
    --cli "dist/studio-darwin-arm64/inferyardd-v${VERSION}-darwin-amd64" \
    --cli "dist/studio-darwin-arm64/inferyard-v${VERSION}-darwin-arm64" \
    --cli "dist/studio-darwin-arm64/inferyard-v${VERSION}-darwin-amd64" \
    --team-id "$APPLE_TEAM_ID"
fi
binary="$MOUNT_POINT/InferYard Studio.app/Contents/MacOS/inferyard-studio"
"$binary" --help > /dev/null
set +e
"$binary" --debug-ui > /dev/null 2>&1
status=$?
set -e
if [ "$status" -ne 2 ]; then
  echo "Expected DMG --debug-ui exit 2, got $status"
  exit 1
fi
cli_version="$("$cli_binary" --version | tr -d '\r')"
case "$cli_version" in
  "inferyard ${VERSION}"*) ;;
  *)
    echo "Unexpected bundled CLI --version output: $cli_version" >&2
    exit 1
    ;;
esac
"$cli_binary" --versions > /dev/null

daemon_binary="dist/studio-darwin-arm64/inferyardd-v${VERSION}-darwin-arm64"
if [ -x "$daemon_binary" ]; then
  daemon_ver="$("$daemon_binary" --version | tr -d '\r')"
  case "$daemon_ver" in
    "inferyardd ${VERSION}"*) ;;
    *)
      echo "Unexpected inferyardd --version output: $daemon_ver" >&2
      exit 1
      ;;
  esac
  node_tmp="$(mktemp -d /tmp/iyd-dmg-XXXXXX)"
  chmod 700 "$node_tmp"
  "$daemon_binary" node serve --state-dir "$node_tmp" --socket "$node_tmp/node.sock" --idle-timeout 30s > "$node_tmp/ready.json" 2> "$node_tmp/daemon.log" &
  daemon_pid=$!
  trap 'kill "$daemon_pid" 2>/dev/null || true; rm -rf "$node_tmp"' EXIT
  for _ in $(seq 1 40); do
    if [ -S "$node_tmp/node.sock" ]; then break; fi
    sleep 0.1
  done
  status_json="$("$daemon_binary" status --state-dir "$node_tmp" --socket "$node_tmp/node.sock")"
  printf '%s\n' "$status_json" | grep -q '"protocol_version":1'
  printf '%s\n' "$status_json" | grep -q "\"daemon_version\":\"${VERSION}\""
  "$daemon_binary" node shutdown --state-dir "$node_tmp" --socket "$node_tmp/node.sock" > /dev/null
  wait "$daemon_pid"
  trap - EXIT
  rm -rf "$node_tmp"
fi
