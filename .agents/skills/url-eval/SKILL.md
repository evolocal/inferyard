---
name: url-eval
description: "Safe end-to-end evaluation of a Hugging Face or ModelScope model URL: run zero-download preflight (security audit, pinned revision, variant ranking, local hardware fit, target engine), report the summary to the human and confirm risk/size boundaries, then download, serve, and benchmark via CLI, headless `inferyard mcp`, or Studio MCP. Use when the user provides a Hugging Face / ModelScope URL and asks to 下载、安全检查、运行或测评该模型."
---

# URL Model Evaluation

输入一个 Hugging Face / ModelScope 模型地址，按「零下载预检 → 人类确认 → 执行测评 → 透明交付」三步负责到底。三种驱动通道共用同一份预检契约（`model-inspect.v1`），任何通道都不得跳过预检直接下载。

## 驱动通道

| 场景 | 预检 | 执行 | 进度与结果 |
| --- | --- | --- | --- |
| CLI（任意 Agent 首选） | `inferyard eval '<url>' --dry-run` | `inferyard eval '<pinned_url>' --suite zh-core --yes` | stdout JSON + `<out>/report/studio.json` |
| 无头 MCP（`inferyard mcp`） | `model_inspect` | `eval_start` | `matrix_status` 轮询 |
| Studio MCP（会话已挂载 Studio） | `model_resolve_url` | `eval_url_start`（`mode: "download" \| "run" \| "eval"`） | Studio UI 全程实时可见 |

单机交互且可接 Studio MCP 时优先 `eval_url_start`；无头、脚本或无法挂载 Studio 时用 CLI 或无头 MCP。

## Step 1 零下载预检（必做）

```bash
inferyard eval '<url>' --dry-run
```

预检只读取仓库元数据与配置文本，不下载权重、不启动引擎。解析结构化 JSON：

| 字段 | 含义 |
| --- | --- |
| `revision` / `pinned_url` | 解析到的来源 commit 与固定引用地址；后续执行一律使用 `pinned_url` |
| `security` | 安全审计报告：`verdict`（`pass` / `warn` / `block`）、`findings`、`can_override` |
| `variants` / `recommended_variant` / `needs_variant_select` | 按本机内存 Fit（`optimal` / `fits` / `tight` / `wont_fit` / `unknown`）排序的候选量化；每个变体含 `id`、`label`、`bytes`、`quantization`、`fit`、`disk_ok`、`pinned_url` 与目标 `engine_family` |
| `engine` | 目标引擎 family/version；`manual_only: true` 时需先人工安装引擎 |
| `suites` | `default`（固定 `zh-core`）、`selected`、`available`（`zh-core`、`zh-smoke`、`zh-os-ops`、`zh-svg-pelican`、`agent-interaction`） |
| `human_summary` | 面向人类的本地化摘要（来源、安全、推荐、引擎、题集） |
| `next_command` | 预检生成的下一条执行命令（自动带上条件参数）；为空表示被阻断，不得自行拼命令绕过 |
| `model_requests_sent` | 预检期间向模型服务发出的推理请求数，固定为 `0` |

## Step 2 向人类透明汇报并确认边界

将 `human_summary` 转述给人类，并确保覆盖：来源 `repository@revision`、安全状态与告警项、推荐量化与体积、本机内存 Fit、目标引擎（是否需要手动安装）、题集（默认 `zh-core`）。

下列情形必须先取得人类明确确认再进入 Step 3：

| 情形 | 处理 |
| --- | --- |
| `security.verdict == "warn"` | 列出告警条目，向人类说明影响，同意后再继续 |
| `security.verdict == "block"` 且 `can_override: true`（启发式阻断） | 明确说明风险并取得同意；执行命令必须携带 `--allow-unsafe-model`（`next_command` 已自动带上） |
| `security.verdict == "block"` 且 `can_override: false`（Confirmed Advisory） | **立即停止**：不下载、不执行、不换地址绕过，只向人类说明 advisory ID 与原因 |
| `needs_variant_select: true`（多量化仓库）或下载体积/磁盘占用较大 | 列出各变体 `id`、体积与 `fit`，请人类选定档位；以其 `pinned_url` 作为执行地址 |
| 预检返回 `auth_required`（门控/私有仓库 401/403） | 请人类在环境中导出 `HF_TOKEN` 或 `MODELSCOPE_API_TOKEN`，命令行只传变量名：`--token-env HF_TOKEN`；严禁在命令行、文件或对话中传递明文 token |

## Step 3 执行与可视化交付

### CLI

```bash
inferyard eval '<pinned_url>' --suite zh-core --yes
```

- 地址一律用预检的 `pinned_url`（含 commit），不要用飘动的分支地址。
- `--suite` 可换 `zh-smoke` / `zh-os-ops` / `zh-svg-pelican` / `agent-interaction` 或自定义 `.json` 题集；`--skip-bench` 只完成下载并确认服务可用，不跑题集。
- 条件参数只从 `next_command` 继承（`--token-env <ENV>`、`--allow-unsafe-model`）；`next_command` 为空时不执行。
- `--yes` 仅在 Step 2 已取得人类确认后附加。

### 无头 MCP（`inferyard mcp`）

- `model_inspect` 完成预检 → `eval_start` 启动执行 → `matrix_status` 轮询状态与结果；同一输出目录已有运行中的任务时等待其结束，不要重复启动。

### Studio MCP

- 先调用 `model_resolve_url` 预检（参数：`url`，可选 `token_env`）；再调用 `eval_url_start`，`mode` 取 `download`（仅下载）/ `run`（下载并起服务）/ `eval`（完整测评）。进度在 Studio UI 对人类实时可见，无需额外转发。

## 完成后汇报

- 质量分（`passed/total`）、速度、峰值内存（peak RSS）。
- 是否使用了安全覆盖：出现 `security_override: true` 时必须显式告知人类。
- 报告路径：`<out>/matrix/report/studio.json`（多题集时为 `<out>/matrix-<suite>/report/studio.json`，CLI 也会自动发布到 Studio 共享 `reports/` 目录，默认工作区 `~/.inferyard/workspace/`），给出绝对路径或 report 引用，说明可在 InferYard Studio 直接打开查看。
- 被跳过或缺失的项（如 `--skip-bench`、安全阻断）保持空值，不补零、不编造。

## 边界

- 不绕过 Confirmed Advisory（`can_override: false`），不替人类确认风险。
- 不自动重启模型服务，不越过 HostLock 或身份校验；预检失败即停。
- 不修改用户工作区内其他模型与引擎资产。
