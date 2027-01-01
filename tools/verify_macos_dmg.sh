#!/usr/bin/env bash
set -euo pipefail

: "${VERSION:?VERSION is required}"
: "${MOUNT_POINT:?MOUNT_POINT is required}"

tools_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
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
bundled_daemon="$MOUNT_POINT/InferYard Studio.app/Contents/MacOS/inferyardd"
test -x "$bundled_daemon"
mise exec -- python "$tools_dir/release_ci.py" verify-dmg-entries
if [ "${MACOS_SIGNED:-false}" = "true" ]; then
  : "${APPLE_TEAM_ID:?APPLE_TEAM_ID is required when MACOS_SIGNED=true}"
  mise exec -- python -I "$tools_dir/macos_sign.py" verify \
    --dmg "dist/studio-darwin-arm64/inferyard-studio-v${VERSION}-darwin-arm64.dmg" \
    --app "$MOUNT_POINT/InferYard Studio.app" \
    --cli "$cli_binary" \
    --cli "$bundled_daemon" \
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

bundled_daemon_ver="$("$bundled_daemon" --version | tr -d '\r')"
case "$bundled_daemon_ver" in
  "inferyardd ${VERSION}"*) ;;
  *)
    echo "Unexpected bundled inferyardd --version output: $bundled_daemon_ver" >&2
    exit 1
    ;;
esac
node_tmp="$(mktemp -d /tmp/iyd-dmg-XXXXXX)"
chmod 700 "$node_tmp"
"$bundled_daemon" node serve --state-dir "$node_tmp" --socket "$node_tmp/node.sock" --idle-timeout 30s > "$node_tmp/ready.json" 2> "$node_tmp/daemon.log" &
daemon_pid=$!
trap 'kill "$daemon_pid" 2>/dev/null || true; rm -rf "$node_tmp"' EXIT
for _ in $(seq 1 40); do
  if [ -S "$node_tmp/node.sock" ]; then break; fi
  sleep 0.1
done
status_json="$("$bundled_daemon" status --state-dir "$node_tmp" --socket "$node_tmp/node.sock")"
printf '%s\n' "$status_json" | grep -q '"protocol_version":1'
printf '%s\n' "$status_json" | grep -q "\"daemon_version\":\"${VERSION}\""
"$bundled_daemon" node shutdown --state-dir "$node_tmp" --socket "$node_tmp/node.sock" > /dev/null
wait "$daemon_pid"
trap - EXIT
rm -rf "$node_tmp"

standalone_daemon="dist/studio-darwin-arm64/inferyardd-v${VERSION}-darwin-arm64"
if [ -x "$standalone_daemon" ]; then
  standalone_ver="$("$standalone_daemon" --version | tr -d '\r')"
  case "$standalone_ver" in
    "inferyardd ${VERSION}"*) ;;
    *)
      echo "Unexpected standalone inferyardd --version output: $standalone_ver" >&2
      exit 1
      ;;
  esac
fi
