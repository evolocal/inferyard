# InferYard Extension Examples / 扩展参考示例

Zero-SDK, zero-third-party-dependency reference extensions built with plain JSON and Python stdlib (`sys`, `json`, `urllib.request`, `subprocess`).
零专用 SDK、零第三方依赖的参考标杆扩展（纯 JSON + Python 标准库）。

> **Python requirement:** the example extension scripts use Python 3.12+ type-alias syntax (`type X = ...`, PEP 695).
> The manifest declares `"command": "python3"`, so `python3` must resolve to Python 3.12 or newer on `PATH` for these examples to run.
> macOS ships 3.9 at `/usr/bin/python3`; install a newer Python (e.g. via mise, Homebrew, or python.org) and ensure it comes first on `PATH`.
> **Python 版本要求：** 示例脚本使用 Python 3.12+ 类型别名语法（`type X = ...`，PEP 695）。
> manifest 声明 `"command": "python3"`，因此 `PATH` 上的 `python3` 必须为 Python 3.12 或更高版本才能运行这些示例。
> macOS 自带 `/usr/bin/python3` 是 3.9；请安装新版 Python（mise / Homebrew / python.org）并确保它在 `PATH` 最前。

## Directory Layout / 扩展目录结构

The loader honors `INFERYARD_EXT_DIR` first, then falls back to a defaults directory that differs per surface:
加载器优先读取 `INFERYARD_EXT_DIR`，否则回退到各端默认目录（不一致）：

```text
$INFERYARD_EXT_DIR          # env override, honored by CLI, Studio, and remote node alike
~/Library/Application Support/inferyard/extensions          # CLI default (macOS)
~/Library/Application Support/InferYard Studio/extensions  # Studio default (macOS)
<stateDir>/extensions                                      # remote node (inferyardd) default
```

Layout inside the extensions directory:

```text
<extDir>/
├── engines/
│   └── sglang.engine.json          # Declarative EngineSpec (schema_version: 1)
├── evals/
│   └── eval_echo_py/
│       ├── extension.json          # Eval manifest (id must start with "ext:")
│       └── eval_echo.py            # NDJSON JSON-RPC 2.0 eval subprocess
├── tuners/
│   └── tuner_py/
│       ├── extension.json          # Tuner manifest (source_id, engines, adaptive)
│       └── tuner.py                # NDJSON JSON-RPC 2.0 adaptive tuner subprocess
├── agents/
│   ├── pi_py/
│   │   ├── extension.json          # Agent Bench driver manifest (id: "pi")
│   │   └── pi_agent.py             # NDJSON JSON-RPC 2.0 agent driver subprocess
│   └── dsh_py/
│       ├── extension.json          # Agent Bench driver manifest (id: "dsh")
│       └── dsh_agent.py            # NDJSON JSON-RPC 2.0 agent driver subprocess
└── clients/
    ├── custom-cli.client.json      # Declarative ClientSpec (schema_version: 1)
    └── <name>/extension.json       # Optional NDJSON JSON-RPC 2.0 client connector
```

For the CLI, copy the examples into the directory reported by `inferyard ext list` (or pass `INFERYARD_EXT_DIR`) so `agent-bench drivers` detects `pi` and `dsh`. The CLI default is `<UserConfigDir>/inferyard/extensions` (macOS: `~/Library/Application Support/inferyard/extensions`; Linux: `~/.config/inferyard/extensions`):

```bash
EXT_DIR="${INFERYARD_EXT_DIR:-$(inferyard ext list | python3 -c "import json,sys; print(json.load(sys.stdin)['details']['dir'])")}"
```

When `pi` or `dsh` is installed outside `PATH`, point the run at its binary explicitly: `inferyard agent-bench run --agent pi --agent-binary /path/to/pi ...`.

## Quick Start / 快速拷贝试用

```bash
EXT_DIR="${INFERYARD_EXT_DIR:-$(inferyard ext list | python3 -c "import json,sys; print(json.load(sys.stdin)['details']['dir'])")}"
mkdir -p "$EXT_DIR/engines" "$EXT_DIR/evals" "$EXT_DIR/tuners" "$EXT_DIR/agents" "$EXT_DIR/clients"

cp internal/extensions/examples/sglang.engine.json "$EXT_DIR/engines/"
cp -R internal/extensions/examples/eval_echo_py "$EXT_DIR/evals/"
cp -R internal/extensions/examples/tuner_py "$EXT_DIR/tuners/"
cp -R internal/extensions/examples/agents/pi_py "$EXT_DIR/agents/"
cp -R internal/extensions/examples/agents/dsh_py "$EXT_DIR/agents/"
cp internal/extensions/examples/clients/custom-cli.client.json "$EXT_DIR/clients/"
```

For a one-shot trial without touching the default directory, point `INFERYARD_EXT_DIR` at this directory directly:

```bash
INFERYARD_EXT_DIR="$(pwd)/internal/extensions/examples" inferyard agent-bench drivers
INFERYARD_EXT_DIR="$(pwd)/internal/extensions/examples" inferyard ext check
```

## Included Examples / 示例清单

1. **`sglang.engine.json`** — Declarative `EngineSpec` (`schema_version: 1`) for SGLang (`linux/cuda`, `local_openai_v1`, `/health`, `/metrics`, `sglang.launch_server`, HTTP/RE2 startup evidence extraction). Validated strictly with `DisallowUnknownFields`.
2. **`eval_echo_py/`** — External eval suite (`ext:echo-demo`, `needs_judge: false`) with 3 deterministic cases (`exact`, `contains`, `json_kv`) and optional loopback `JudgeProxy` invocation via `urllib.request`.
3. **`tuner_py/`** — Adaptive CLI tuner (`ext-tuner-demo` / `ext_tuner_demo`, `engines: ["sglang"]`) supporting static planning, 1-round throughput-guided follow-up arm suggestion, and strict overlay flag sanitization.
4. **`agents/pi_py/`** — External Agent Bench driver (`pi`, `protocol_mode: native_chat`) isolating `PI_CODING_AGENT_DIR` with `models.json` pointing to InferYard's observing proxy.
5. **`agents/dsh_py/`** — External Agent Bench driver (`dsh`, `protocol_mode: native_chat`) isolating `DSH_HOME` with `cordis.patch.yml` and `headless-model.patch.yml` pointing to InferYard's observing proxy.
6. **`clients/custom-cli.client.json`** — Declarative `ClientSpec` (`schema_version: 1`) merging an `inferyard` provider into `~/.custom-cli/config.json` via `json_merge`.

## Zero-SDK Wire Protocol / 线协议 (NDJSON JSON-RPC 2.0)

Subprocesses read one JSON-RPC 2.0 request per line from `stdin` and write one compact JSON response per line to `stdout` (immediately flushed, frame limit 4 MiB; write logs only to `stderr`):

```json
{"jsonrpc":"2.0","id":1,"method":"manifest","params":{}}
{"jsonrpc":"2.0","id":1,"result":{"schema_version":1,"id":"ext:echo-demo"}}
```

### Eval Methods (`eval_echo_py/eval_echo.py`)

| Method | Key `params` | Key `result` |
| --- | --- | --- |
| `manifest` | `{}` | `schema_version`, `id`, `version`, `display_name`, `needs_judge`, `scorer_version` |
| `list_cases` | `{}` | `{"cases": [{"case_id", "category", "prompt", "reference_answer", ...}]}` |
| `score_case` | `case_id`, `prompt`, `answer`, optional `finish_reason`, optional `judge: {base_url, token, model}` | `passed`, `score` (`[0, 1]`), `category`, `reason`, `metrics` |

When `params.judge` is supplied, call `POST <judge.base_url>/chat/completions` with header `Authorization: Bearer <judge.token>` (InferYard's loopback `JudgeProxy` injects upstream credentials without exposing them to the subprocess).

### Tuner Methods (`tuner_py/tuner.py`)

| Method | Key `params` | Key `result` |
| --- | --- | --- |
| `manifest` | `{}` | `schema_version`, `id`, `source_id`, `version`, `display_name`, `engines`, `adaptive` |
| `plan` | `family`, `model_path`, `served_model`, `context_size`, `backend`, `system`, `goal`, `mode`, `use` | `{"plan": AutoTunePlan, "arms": [{"plan": AutoTunePlanArm, "args": {...}}]}` |
| `suggest_next_arm` | same request fields + `history: [{arm_name, args, throughput_tps, peak_mem_bytes, answer_class, error}]` | `{"done": false, "arm": {...}}` or `{"done": true}` |
| `sanitize_overlay` | `{"overlay": AutoTuneOverlay}` | `{"overlay": AutoTuneOverlay}` (rejects forbidden/unknown flags with JSON-RPC error `-32602`) |

### Agent Bench Driver Methods (`agents/*/`)

| Method | Key `params` | Key `result` |
| --- | --- | --- |
| `manifest` | `{}` | `schema_version`, `id`, `version`, `display_name`, `protocol_mode`, `base_overhead_bytes` |
| `detect` | `binary_override` | `id`, `display_name`, `available`, `binary_path`, `version`, `binary_sha256`, `base_overhead_bytes`, `detect_error` |
| `run` | `workspace_dir`, `run_dir`, `proxy_base_url`, `proxy_auth_token`, `served_model`, `context_tier`, `compact_limit`, `driver_options`, `initial_prompt`, `binary_path`, `timeout_ms` | `exit_code`, `timed_out`, `cancelled`, `session_id`, `events_file`, `session_export_file`, `last_message_file`, `stderr_file`, `error_message` |

### RPC Client Connector Methods (`clients/<name>/extension.json`)

| Method | Key `params` | Key `result` |
| --- | --- | --- |
| `manifest` | `{}` | `schema_version`, `id`, `version`, `display_name`, `wire_api` |
| `detect` | `gateway: GatewayInfo` | `ClientStatus` (`client_id`, `display_name`, `installed`, `configured`, `ready`, `phase`, `primary_action`, ...) |
| `apply` | `gateway: GatewayInfo` | `ApplyResult` (`config_path`, `message`) |

## Local Smoke Test / 本地管道验证

```bash
printf '{"jsonrpc":"2.0","id":1,"method":"manifest"}\n{"jsonrpc":"2.0","id":2,"method":"list_cases"}\n' \
  | python3 internal/extensions/examples/eval_echo_py/eval_echo.py

printf '{"jsonrpc":"2.0","id":1,"method":"plan","params":{"family":"sglang","served_model":"demo"}}\n' \
  | python3 internal/extensions/examples/tuner_py/tuner.py

printf '{"jsonrpc":"2.0","id":1,"method":"manifest"}\n{"jsonrpc":"2.0","id":2,"method":"detect","params":{}}\n' \
  | python3 internal/extensions/examples/agents/pi_py/pi_agent.py

printf '{"jsonrpc":"2.0","id":1,"method":"manifest"}\n{"jsonrpc":"2.0","id":2,"method":"detect","params":{}}\n' \
  | python3 internal/extensions/examples/agents/dsh_py/dsh_agent.py
```
