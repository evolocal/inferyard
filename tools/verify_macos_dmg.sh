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
