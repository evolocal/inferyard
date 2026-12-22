#!/usr/bin/env bash
set -euo pipefail

# Download cached model e2e assets (when missing), run ci_model_e2e.py, and collect outputs.
# Expects MODEL_URL, ENGINE_BASE, ENGINE_NAME, and RUNNER_TEMP in env.
: "${MODEL_URL:?MODEL_URL is required}"
: "${ENGINE_BASE:?ENGINE_BASE is required}"
: "${ENGINE_NAME:?ENGINE_NAME is required}"
: "${RUNNER_TEMP:?RUNNER_TEMP is required}"

download_atomic() {
  local dest="$1" url="$2"
  rm -f "${dest}.part"
  curl -sSL --fail -o "${dest}.part" "$url"
  mv -f "${dest}.part" "$dest"
}

mkdir -p e2e-assets
if [ ! -f "e2e-assets/model.gguf" ]; then
  download_atomic "e2e-assets/model.gguf" "$MODEL_URL"
fi
if [ ! -f "e2e-assets/engine.tar.gz" ]; then
  download_atomic "e2e-assets/engine.tar.gz" "$ENGINE_BASE/$ENGINE_NAME"
fi

collect_output() {
  rm -rf e2e-output
  mkdir -p e2e-output
  if [ -d "$RUNNER_TEMP/inferyard-e2e/bench-work/report" ]; then
    cp -r "$RUNNER_TEMP/inferyard-e2e/bench-work/report" e2e-output/report
  fi
  if [ -f "$RUNNER_TEMP/inferyard-e2e/server.log" ]; then
    cp "$RUNNER_TEMP/inferyard-e2e/server.log" e2e-output/
  fi
}
trap collect_output EXIT

cli_bin="$RUNNER_TEMP/inferyard-e2e-bin/inferyard"
rm -rf "$RUNNER_TEMP/inferyard-e2e"
mkdir -p "$(dirname "$cli_bin")"
if [ -n "${PREBUILT_CLI_BIN:-}" ] && [ -x "$PREBUILT_CLI_BIN" ]; then
  echo "Reusing prebuilt CLI binary: $PREBUILT_CLI_BIN"
  cp "$PREBUILT_CLI_BIN" "$cli_bin"
  chmod +x "$cli_bin"
else
  mise exec -- go build -o "$cli_bin" ./cmd/inferyard
fi
echo "Repro: mise exec -- python tools/model_e2e/ci_model_e2e.py --cli $cli_bin --model e2e-assets/model.gguf --engine-archive e2e-assets/engine.tar.gz --smoke-cases 6 --out /tmp/inferyard-e2e"
mise exec -- python tools/model_e2e/ci_model_e2e.py \
  --cli "$cli_bin" \
  --model e2e-assets/model.gguf \
  --engine-archive "e2e-assets/engine.tar.gz" \
  --smoke-cases 6 \
  --out "$RUNNER_TEMP/inferyard-e2e"
