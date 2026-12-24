#!/usr/bin/env bash
set -euo pipefail

# Download SHA-256 verified model E2E assets via fetch_assets.py, run ci_model_e2e.py, and collect outputs.
# Expects RUNNER_TEMP in env; optionally honors IS_SELF_HOSTED and PREBUILT_CLI_BIN.
: "${RUNNER_TEMP:?RUNNER_TEMP is required}"

mkdir -p e2e-assets
model_file="$(mise exec -- python tools/model_e2e/fetch_assets.py fetch-model --dest-dir e2e-assets)"
engine_args=(
  tools/model_e2e/fetch_assets.py fetch-engine
  --manifest engines/verified.json
  --track llama-cpp-prism
  --platform darwin/arm64
  --backend metal
  --dest-dir e2e-assets
)
if [ "${IS_SELF_HOSTED:-false}" = "true" ]; then
  engine_args+=(--prefer-mirror)
fi
engine_json="$(mise exec -- python "${engine_args[@]}")"
engine_archive="$(ENGINE_JSON="$engine_json" mise exec -- python -c 'import json, os; print(json.loads(os.environ["ENGINE_JSON"])["engine_archive"])')"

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
echo "Repro: mise exec -- python tools/model_e2e/ci_model_e2e.py --cli $cli_bin --model $model_file --engine-archive $engine_archive --smoke-cases 6 --out /tmp/inferyard-e2e"
mise exec -- python tools/model_e2e/ci_model_e2e.py \
  --cli "$cli_bin" \
  --model "$model_file" \
  --engine-archive "$engine_archive" \
  --smoke-cases 6 \
  --out "$RUNNER_TEMP/inferyard-e2e"
