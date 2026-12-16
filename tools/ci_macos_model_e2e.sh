#!/usr/bin/env bash
set -euo pipefail

# Download cached model e2e assets (when missing), run ci_model_e2e.py, and collect outputs.
# Expects MODEL_URL, ENGINE_BASE, ENGINE_NAME, and RUNNER_TEMP in env.
: "${MODEL_URL:?MODEL_URL is required}"
: "${ENGINE_BASE:?ENGINE_BASE is required}"
: "${ENGINE_NAME:?ENGINE_NAME is required}"
: "${RUNNER_TEMP:?RUNNER_TEMP is required}"

mkdir -p e2e-assets
if [ ! -f "e2e-assets/model.gguf" ]; then
  curl -sSL --fail -o e2e-assets/model.gguf "$MODEL_URL"
fi
if [ ! -f "e2e-assets/engine.tar.gz" ]; then
  curl -sSL --fail -o e2e-assets/engine.tar.gz "$ENGINE_BASE/$ENGINE_NAME"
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
mise exec -- go build -o "$cli_bin" ./cmd/inferyard
echo "Repro: mise exec -- python tools/model_e2e/ci_model_e2e.py --cli $cli_bin --model e2e-assets/model.gguf --engine-archive e2e-assets/engine.tar.gz --smoke-cases 6 --out /tmp/inferyard-e2e"
mise exec -- python tools/model_e2e/ci_model_e2e.py \
  --cli "$cli_bin" \
  --model e2e-assets/model.gguf \
  --engine-archive "e2e-assets/engine.tar.gz" \
  --smoke-cases 6 \
  --out "$RUNNER_TEMP/inferyard-e2e"
