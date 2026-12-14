---
name: multi-node-benchmark
description: "Orchestrate a multi-node batch benchmark from the coordinator machine to Windows, macOS, and Linux nodes through Lody. Formal track: each node runs one deterministic `inferyard matrix run` and returns matrix-summary.json; exploration track: free-form node sessions. Use when the user asks for 多端/三端批量测评 or to dispatch batch benchmarks to remote machines."
---

# Multi-Node Batch Benchmark

本机协调端只做 **派发、巡检、汇总**，不跑模型。Lody 负责跨机通道；节点上的执行由 `inferyard matrix run` 固定下来，节点 agent 不做判断。

## 两条轨道

| 轨道 | 何时用 | 节点 agent 的自由度 |
| --- | --- | --- |
| **正式（默认）** | 版本回归、三端横向对比、需要可复现的结果 | 只执行 `inferyard matrix run`，不得改计划、放宽门槛、加测或停下来问人 |
| 探索 | 临时加测新模型/新引擎、调研、找可跑版本 | 自由发挥；结果不混入正式汇总 |

用户没说明时走正式轨道。探索结果要进正式榜单，必须写进下一轮 matrix 计划重新跑。

## 角色与机器

| 角色 | Lody 机器标识 | 平台 |
| --- | --- | --- |
| 协调者 | 本机协调端 | macOS |
| 节点 | `<win-node>` | Windows |
| 节点 | `<mac-node>` | macOS |
| 节点 | `<linux-node>` | Linux |

实际在线机名在派发前通过 `lody_catalog`（`action: "machines"`）查询确认。派发用 Lody Role `worker-fast` + `agentRoleMachineId`。节点上不再嵌套派发。

## 正式轨道流程

### 0. 准备计划（本机）

1. 按 `references/node-matrices.md` 为每端写一份 `matrix_plan` JSON，模板见 `references/matrix.example.json`；契约用 `inferyard --schema matrix_plan` 查看。
2. 三端用同一个 `run_id` 前缀和同一个 `expected_version`（等于本机 `inferyard --version`）。
3. 首次使用某端时，引擎/模型的绝对路径可能未知：先派一个探索会话让节点执行 `inferyard assets scan --engine-root <engines_dir> --models-root <models_dir> --include-engine-meta`、回报路径，再写进计划。路径确定后计划即冻结。若需补装引擎，**必须使用 CLI 正式受管命令**安装到工作区 `engines/` 目录：`inferyard engine prepare` / `inferyard engine prepare-venv`（自动写入 `.inferyard-managed-engine.json`）或 `inferyard engine prepare-polystrata`（自动写入 `.inferyard-runtime.json` 与 `installation.json`），确保被 Studio、节点代理与 `assets scan` 统一纳管。
4. 派发前先校验：`inferyard mcp` 的 `matrix_validate` 工具（或直接运行 `matrix run` 前的同等检查）确认计划合法、`trial_count` 符合预期、版本一致。
5. 计划存到 `<run_root>/<run_id>/plans/<node>.matrix.json`，并写 `ledger.json`（节点 → 会话 ID → 状态）。

### 1. 派发（三端并行）

每端一条 `lody_session_create`，prompt 用 `references/node-payloads.md` 的正式模板，把该端完整计划 JSON 内嵌进去：

```text
lody_session_create:
  agentRoleId: "worker-fast"
  agentRoleMachineId: "<win-node | mac-node | linux-node>"
  useCurrentSessionAsParent: false
  workContext: {kind: "chat"}
  title: "<run_id> / <node> matrix"
  prompt: <正式模板 + 计划 JSON>
  operationId: "<run_id>-<node>-dispatch"
```

节点用 `lody_automation run` 托管 `inferyard matrix run`，进程退出时 Lody 自动唤醒节点会话并附带退出码；不需要协调者定时轮询。本机单机 Agent 驱动测评优先走 **Studio MCP Server**（若当前会话未挂载，先搜索 `mcp-endpoint.json` 发现并接入，或无头使用 `inferyardd mcp`）；远端无头节点正式批测仍以 `lody_automation run` 托管 `inferyard matrix run` 为准，且 CLI 会自动将 `report/studio.json` 同步到 Studio 共享 `reports/` 目录（模型与引擎统一放在 `<workspace>/{models,engines}`，未配置 `workspace_root` 时默认 `~/.inferyard/workspace/`）。

### 2. 等待与读取

- 节点完成时会回传 `matrix-summary.json`。协调者只在需要时用 `lody_session_status_many` 查看状态。
- 退出码含义：`0` 全部完成；`3` 有 trial 失败或被冒烟拦截（照常汇总）；`2` 被预检拦截或计划/版本不符（查看 `blocked_reason`）。
- 退出码为 `2` 时由协调者决定：修复环境后用 **同一计划、同一 `--out`** 让节点重跑，已完成的 trial 不会重跑。节点不得自行改计划。stdout JSON 的 `limitations` 含 `matrix_already_running` 表示同一 `--out` 上一次派发仍在运行，等它结束即可，不要再派。

### 3. 多轮晋级（如 Promote K=2）

`matrix run` 只跑固定矩阵。第 2 轮由协调者根据第 1 轮的 summary 按固定规则生成新计划：

1. 只取 `status=done` 且 `below_speed_floor != true` 的 trial。
2. 先按 `passed/total` 排序，再按 `speed_metric` 对应的速度排序，取前 K 个「引擎 × 模型」组合。
3. 用新的 `run_id` 写第 2 轮计划（扩展上下文和 KV 变体），重新派发。

### 4. 汇总（本机）

- 三端 summary 合并为 `<run_root>/<run_id>/multi-node-report.json`，再生成 HTML 看板（big pictures, few words）。
- 排名只在同题集、同 `reasoning_mode` 内比较；速度口径用每个 trial 的 `speed_metric`，缺速度或缺通过数标为 `Unranked`。缺测保持 `null`，不补 `0`。
- 需要合并 Studio 报告时，让节点回传 `report/studio.json`（`lody_upload`），不要假设跨机共享目录。

### 5. 收尾

- `matrix run` 每个 trial 结束都会停掉自己起的服务；协调者只需确认 summary 已收齐。
- macOS M-B 若改过 `iogpu.wired_limit_mb`，节点必须执行 `sudo sysctl iogpu.wired_limit_mb=0` 恢复（这一步在 matrix 之外）。
- 汇报：三端 summary 路径、各状态计数、`blocked_reason`、未验证项。

## 边界

- 不自动重启模型服务，不越过 HostLock 或身份校验；预检失败即停。
- 禁止在 `engines/` 目录下手搓 `uv venv` + 裸 `engine init-installation`、手动解压归档，或放入指向外部二进制（如 Homebrew）的 `installation.json`；外部系统二进制若需测试，清单放进 `engine-installations/` 或探索目录。
- 节点离线或 Lody 网关 502：用新的 `operationId` 重派一次（同一 `--out` 有目录锁，重派不会干扰仍在运行的上一次），仍失败就标记阻塞，其他端继续。
- 不把本机当测试节点；远端不与本机共用 Studio Hub 端口或锁文件。

## 参考

- `references/matrix.example.json`：计划模板
- `references/node-payloads.md`：正式 / 探索派发模板
- `references/node-matrices.md`：三端矩阵与门槛
- `inferyard --schema matrix_plan` / `inferyard matrix run --help`：命令说明与计划字段
