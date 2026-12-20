#!/usr/bin/env bash
set -euo pipefail

# Build a minimal release InferYard Studio.app bundle and run ReleaseUITests.
# Must run with cwd=studio and RUNNER_TEMP set.
: "${RUNNER_TEMP:?RUNNER_TEMP is required}"

echo "Repro: cd studio && mise exec -- python tests/ui/run_release.py --app <InferYard Studio.app> --e2e-root <e2e>"
release_app="$RUNNER_TEMP/release-app/InferYard Studio.app"
rm -rf "$RUNNER_TEMP/release-app"
mkdir -p "$release_app/Contents/MacOS"
if [ -n "${PREBUILT_STUDIO_BIN:-}" ] && [ -x "$PREBUILT_STUDIO_BIN" ]; then
  echo "Reusing prebuilt Studio release binary: $PREBUILT_STUDIO_BIN"
  cp "$PREBUILT_STUDIO_BIN" "$release_app/Contents/MacOS/InferYard Studio"
  chmod +x "$release_app/Contents/MacOS/InferYard Studio"
else
  mise exec -- go build -tags release,mygo_noinspector -o "$release_app/Contents/MacOS/InferYard Studio" .
fi

set +e
"$release_app/Contents/MacOS/InferYard Studio" --debug-ui > /dev/null 2>&1
status=$?
set -e
if [ "$status" -ne 2 ]; then
  echo "Expected release --debug-ui exit 2, got $status" >&2
  exit 1
fi

cat > "$release_app/Contents/Info.plist" <<'PLIST'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleDevelopmentRegion</key><string>en</string>
  <key>CFBundleDisplayName</key><string>InferYard Studio</string>
  <key>CFBundleExecutable</key><string>InferYard Studio</string>
  <key>CFBundleIdentifier</key><string>local.inferyard.studio-release-ui</string>
  <key>CFBundleInfoDictionaryVersion</key><string>6.0</string>
  <key>CFBundleLocalizations</key><array><string>en</string><string>zh-Hans</string></array>
  <key>CFBundleName</key><string>InferYard Studio</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>CFBundleShortVersionString</key><string>0.0.0-nightly</string>
  <key>CFBundleVersion</key><string>1</string>
  <key>LSMinimumSystemVersion</key><string>14.0</string>
  <key>NSHighResolutionCapable</key><true/>
  <key>NSPrincipalClass</key><string>NSApplication</string>
</dict>
</plist>
PLIST

mise exec -- python tests/ui/run_release.py \
  --app "$release_app" \
  --e2e-root "$RUNNER_TEMP/release-e2e" \
  --test-without-building
