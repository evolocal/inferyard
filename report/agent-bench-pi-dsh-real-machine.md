# Agent 交互测评 pi / dsh 真机测试支持审计

审计日期：2027-01-01
范围：`inferyard-2` agent 交互测评（`agent-bench`）驱动 pi / dsh 的逻辑，验证是否支持真机（真实二进制 + 真实/本地化端点）测试；附带 website 侧展示集成核对。
结论先行：**能力上支持真机测试，驱动链路可跑通真实 pi / dsh 二进制；但开箱可用性有 6 处缺口，本次已修 5 处（G1–G5），剩余 1 处（G6 发行分发）需产品决策。**

## 1. 现状逻辑

- 内置驱动只有 `dima`、`codex`（`internal/agentbench/drivers.go` 的 `builtinDrivers`）。pi / dsh 是外部 Agent 扩展，位于 `internal/extensions/examples/agents/{pi_py,dsh_py}`，通过 `extensions.Reload` → `agentbench.SetExternalDrivers` 注册。
- 扩展协议：NDJSON JSON-RPC 2.0 子进程（python 标准库实现），方法 `manifest / detect / run`。
- pi 驱动（`pi_agent.py`）：临时 `PI_CODING_AGENT_DIR` 写入指向观测代理的 `models.json`（openai-completions、`maxTokensField: max_tokens`），执行 `pi --print --mode json --agent-dir … --no-session --offline --no-extensions --no-mcp --no-skills --no-prompt-templates --no-themes --no-context-files --no-approve --thinking off --model inferyard/<model>`，初始 prompt 走 stdin，输出 JSONL 事件。
- dsh 驱动（`dsh_agent.py`）：临时 `DSH_HOME` 写入 home patch（`cordis.patch.yml`，provider `@deepseek-ai/dsh-llm-pi-ai/provider` → 代理，`apiKeyEnv: INFERYARD_PROXY_TOKEN`）+ `--patch headless-model.patch.yml`（`agent-default-model` → inferyard/model），执行 `dsh --profile headless --patch … --json --permission-mode workspace-write --approval-policy never -`，prompt 走 stdin，输出 JSONL 事件。
- 两端均通过观测代理（native_chat）发出请求，会话 ID / 事件 / stderr 落地到 run 目录并封存进 manifest。

### 真机实测（macOS arm64，pi 1.11.0 / dsh 0.3.0-rc.4）

挂载 `INFERYARD_EXT_DIR=internal/extensions/examples`、PATH 前置 Python 3.15.2 后运行 `inferyard agent-bench run --agent pi|dsh`，上游为本地 mock OpenAI 端点：

| 驱动 | detect | 完整工具链路运行（mock 返回修复型 tool call） | 纯文本单轮冒烟 |
| --- | --- | --- | --- |
| pi | available，版本/SHA256 正确 | exit 0，2 主轮次、1 次 bash 工具调用，工作区验证 5/5，`completed` | exit 0，1 轮，session 采集，封存完整 |
| dsh | available，版本/SHA256 正确 | exit 0，2 主轮次、1 次 bash 工具调用，验证 5/5，`completed` | exit 0，1 轮，session 采集，封存完整 |

- 代理层面记录 native_chat 请求（pi 4 工具 / dsh 23 工具），`turns.jsonl`、`workspace.diff`、`verification.json`、`manifest.json` 全部生成。
- 现有 `TestLiveClientsAgainstLocalGateway/{pi,dsh}`（clientconnect 连接器，非测评驱动）通过。
- 仓库内 agent-bench 的 live 测试仅有 dima/codex（`internal/agentbench/e2e_test.go`），pi/dsh 此前无真机测试。

## 2. 已验证的路径矩阵

| 入口 | pi/dsh 支持情况 | 备注 |
| --- | --- | --- |
| CLI `agent-bench run` | 支持 | 需扩展目录 + python3 ≥ 3.12 + pi/dsh 在 PATH；已实测 |
| Studio 本地 Agent Bench | 条件支持 | 扩展目录 = `<configDir>/extensions`（macOS `~/Library/Application Support/InferYard Studio/extensions`）；GUI 进程 PATH 过窄时二进制不可见 |
| Studio MCP `agent_bench_drivers/start` | 条件支持 | 描述文案已含 pi/dsh；实际取决于扩展注册 |
| 远端节点（inferyardd） | 条件支持 | 每次 RPC 前 `reloadExtensions()`，目录 = `<stateDir>/extensions`；节点需自备二进制与 python3 |
| `matrix run`（agent-interaction 套件） | 条件支持 | `matrix.CheckPlan` 与 trial 均 `agentbench.LookupDriver(agent_id)`；CLI 会先加载扩展，但远端节点需自带 |
| website 展示 | 支持 | `KNOWN_AGENTS` 含 pi/dsh，合约 `AGENT_ID_RE` 通用，图标已存在 |

## 3. 缺口与处置

| # | 缺口 | 影响 | 处置 |
| --- | --- | --- | --- |
| G1 | 示例脚本使用 Python 3.12+ 语法（`type X = …`，PEP 695），manifest 硬编码 `python3` 且 README 未声明最低版本；macOS 系统 `/usr/bin/python3`(3.9) 直接 SyntaxError，报错只见 `rpc read "detect": EOF` | 真机开箱失败且无法诊断 | 已修：RPC 错误并入子进程 stderr；README 声明 Python ≥ 3.12 |
| G2 | 三端默认扩展目录不一致（CLI `<UserConfigDir>/inferyard/extensions`、Studio `<configDir>/extensions`、远端 `<stateDir>/extensions`），examples README 写 `~/.inferyard/extensions` 与实际不符 | 照文档复制后各端均不加载 | 已修：README 更新三端位置并推荐 `INFERYARD_EXT_DIR`；代码保留各端默认（统一需要产品决策） |
| G3 | agentbench `resolveBinary` 只用 `exec.LookPath`；Studio GUI 进程 PATH 仅 `/usr/bin:/bin:/usr/sbin:/sbin`，mise/npm 安装的二进制不可见（clientconnect 有 fallback 目录，agentbench 没有） | Studio GUI 无法发现任何外部/内置 agent 二进制 | 已修：agentbench 增加与 clientconnect 对齐的常见安装目录 fallback，并补单测 |
| G4 | pi/dsh agent-bench 无真机 live 测试（只有 fake 脚本测试） | 回归不可见 | 已修：新增 `internal/extensions` 真机冒烟测试（有 pi/dsh 且 python ≥ 3.12 时真跑，否则 skip） |
| G5 | CLI/Studio 无 `--agent-binary` / binary 覆盖入口（`RunOptions.AgentBinary` 存在但 CLI 不传） | 非 PATH 安装无法指定二进制 | 已修：CLI `agent-bench run --agent-binary` 透传，并补单测 |
| G6 | 示例扩展不随发行包分发、无自动安装 | 最终用户拿不到 pi/dsh 驱动 | 未修：属发布/产品决策，建议发布件携带 examples 或提供 `ext install` 引导 |

## 4. 修复明细

- `internal/extensions/rpc_client.go`：`rpcAbortErr` 与 `Call` 失败路径拼入 `Stderr()`（截断到 4 KiB），诊断不再只见 EOF；`AgentExtension.Detect/Check` 继承该错误。
- `internal/agentbench/drivers.go`：`resolveBinary` 在 `LookPath` 失败后按常见安装目录（Homebrew、`~/.local/bin`、mise shims / node 版本目录、nvm、npm-global、Volta、bun、pnpm、cargo 等，与 clientconnect 对齐）做可执行文件回退。
- `cmd/inferyard/agent_bench.go`：`agent-bench run` 新增 `--agent-binary`，透传 `RunOptions.AgentBinary`。
- `internal/extensions/examples/README.md`：更新目录语义（CLI/Studio/远端节点 + `INFERYARD_EXT_DIR`），声明 Python ≥ 3.12。
- 新增测试：
  - `internal/agentbench/drivers_test.go`：fallback 目录解析（按版本目录取最新、跳过不可执行文件）。
  - `internal/extensions/rpc_client_test.go`：子进程 stderr 并入错误。
  - `internal/extensions/agentbench_live_test.go`：pi/dsh 真机冒烟（真实二进制 + 本地 mock 上游 + 完整 Run，缺二进制或 python 版本不足时 skip，-short 跳过）。
  - Agent bench CLI `--agent-binary` 单测。
- 未改动：扩展目录默认语义、发行打包、Studio AgentBench 请求字段（需产品决策）。

## 5. 未验证项

- 未经真实本地大模型端点跑通（本次验证端点为本机 mock OpenAI 服务；代理/场景/验证链路与真实引擎共用同一代码路径）。
- Windows / Linux 真机未实测；扩展脚本为跨平台 Python，但 `python3` 命令在 Windows 默认不存在，需安装并加入 PATH。
- `dsh` 在 Linux 沙箱（bubblewrap）下的 headless 运行未实测；macOS 下 `workspace-write` 已验证可写工作区。

## 6. 建议

1. 发行件携带 `internal/extensions/examples/agents/{pi_py,dsh_py}` 或提供一键安装入口（G6）。
2. 统一扩展目录语义（建议 CLI/Studio/远端节点都以 `INFERYARD_EXT_DIR` 覆盖、默认对齐一处），并在 `ext list` 输出每端实际目录。
3. Studio Agent Bench 请求体增加 `agent_binary` 透传，UI 允许自定义二进制路径（G5 的 Studio 侧）。
4. 将 pi/dsh 真机冒烟测试接入有 pi/dsh 的硬件 CI 节点（当前为 skip 语义）。