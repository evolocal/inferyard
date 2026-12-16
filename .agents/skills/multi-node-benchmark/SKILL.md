---
name: multi-node-benchmark
description: "Orchestrate deterministic multi-node batch benchmarks across macOS, Windows, and Linux machines using `inferyard matrix run`. Formal track: each node executes a frozen `matrix_plan` and returns `matrix-summary.json`; exploration track: free-form node sessions. Use when the user asks for 多端/三端批量测评 or cross-platform batch benchmark orchestration."
---

# Multi-Node Batch Benchmark

多端批量测评采用「**协调端规划汇总 + 执行节点确定性运行**」模式：协调端负责生成/校验计划、分发任务并汇总结果；各执行节点通过 `inferyard matrix run` 固定执行，节点执行器不做主观改计划。跨机传输与远程调度不绑定特定工具（可使用 SSH、CI runner、InferYard 远端节点或任意代理编排通道）。

## 两条轨道

| 轨道 | 何时用 | 执行节点的自由度 |
| --- | --- | --- |
| **正式（默认）** | 版本回归、跨平台横向对比、需要可复现的结果 | 只执行 `inferyard matrix run`，不得改计划、放宽门槛、加测或停下来问人 |
| 探索 | 临时加测新模型/新引擎、调研、找可跑版本 | 自由发挥；结果不混入正式汇总 |

用户没说明时走正式轨道。探索结果要进正式榜单，必须写进下一轮 `matrix_plan` 重新跑。

## 角色划分

| 角色 | 职责 | 说明 |
| --- | --- | --- |
| 协调端 | 生成冻结计划、静态校验、派发与汇总 | 负责统一 `run_id` 与 `expected_version`，不篡改节点原始证据 |
| 执行节点（`<node>`） | macOS / Windows / Linux 目标测试机 | 各自独立运行 `inferyard matrix run` 并回传 `matrix-summary.json`，不再嵌套派发 |

## 正式轨道流程

### 0. 准备计划（协调端）

1. 按 `references/node-matrices.md` 的硬件分档原则为每个目标节点编写一份 `matrix_plan` JSON，模板见 `references/matrix.example.json`；契约用 `inferyard --schema matrix_plan` 查看。
2. 同一轮多端测试共用一个 `run_id` 前缀和同一个 `expected_version`（等于协调端与各节点对齐后的 `inferyard --version`）。
3. 首次使用某节点时，引擎/模型的绝对路径可能未知：先执行一次资产盘点 `inferyard assets scan --engine-root <engines_dir> --models-root <models_dir> --include-engine-meta` 获取真实路径，再写入计划并冻结。若需补装引擎，**必须使用 CLI 正式受管命令**安装到工作区 `engines/` 目录：`inferyard engine prepare` / `inferyard engine prepare-venv`（自动写入 `.inferyard-managed-engine.json`）或 `inferyard engine prepare-polystrata`（自动写入 `.inferyard-runtime.json` 与 `installation.json`），确保被 Studio 与 `assets scan` 统一纳管。
4. 派发前先校验：用 `inferyard mcp` 的 `matrix_validate` 工具（或执行 `matrix run` 前的同等静态校验）确认计划合法、`trial_count` 符合预期、版本一致。
5. 计划统一存放于 `<run_root>/<run_id>/plans/<node>.matrix.json`，并维护 `ledger.json` 记录各节点执行状态。

### 1. 分发与执行（多端并行）

按 `references/node-payloads.md` 的正式模板向各节点分发冻结的 `matrix_plan` JSON，并在节点侧托管运行：

```bash
inferyard matrix run --plan <PLAN_PATH> --out <OUT_DIR>
```

- 单机交互式 Agent 驱动测评优先走 **Studio MCP Server**（若当前会话未挂载，先搜索 `mcp-endpoint.json` 发现并接入，或无头使用 `inferyardd mcp`）。
- 跨机无头正式批测以各节点独立执行 `inferyard matrix run` 为准；CLI 完成后会自动将 `<out>/report/studio.json` 镜像发布到 Studio 共享 `reports/` 目录（模型与引擎统一放在 `<workspace>/{models,engines}`，未配置 `workspace_root` 时默认 `~/.inferyard/workspace/`）。

### 2. 等待与读取

- 节点完成后回传 `matrix-summary.json`（及按需附带的 `report/studio.json`）。
- 退出码含义：`0` 全部完成；`3` 有 trial 失败或被冒烟拦截（照常汇总）；`2` 被预检拦截或计划/版本不符（查看 `blocked_reason`）。
- 退出码为 `2` 时由协调端决定：修复环境后用 **同一计划、同一 `--out`** 续跑，已完成的 trial 不会重跑，节点不得自行改计划。stdout JSON 的 `limitations` 含 `matrix_already_running` 表示同一 `--out` 上一次任务仍在运行，等待其结束即可，不要重复触发。

### 3. 多轮晋级（如 Promote K=2）

`matrix run` 只跑固定矩阵。第 2 轮由协调端根据第 1 轮 summary 按固定规则生成新计划：

1. 只取 `status=done` 且 `below_speed_floor != true` 的 trial。
2. 先按 `passed/total` 排序，再按 `speed_metric` 对应的速度排序，取前 K 个「引擎 × 模型」组合。
3. 用新的 `run_id` 编写第 2 轮计划（扩展上下文长度或 KV 变体），重新分发执行。

### 4. 汇总（协调端）

- 将各节点 summary 合并为 `<run_root>/<run_id>/multi-node-report.json`，按需生成汇总报告或可视化看板。
- 排名只在同题集、同 `reasoning_mode` 内比较；速度口径以每个 trial 的 `speed_metric` 为准，缺速度或缺通过数标为 `Unranked`。缺测保持 `null`，不补 `0`。
- 需要合并 Studio 报告时，显式收集各节点产物 `report/studio.json`，不要假设跨机共享文件系统。

### 5. 收尾

- `matrix run` 每个 trial 结束都会停掉自己拉起的服务；协调端确认所有 summary 收齐即可。
- macOS 节点若在大模型测前临时调整过 `iogpu.wired_limit_mb`，节点侧必须执行 `sudo sysctl iogpu.wired_limit_mb=0` 恢复（该操作在 `matrix run` 之外）。
- 汇报内容：各节点 summary 路径、各状态计数、`blocked_reason` 与未验证项。

## 边界

- 不自动重启模型服务，不越过 HostLock 或身份校验；预检失败即停。
- 禁止在 `engines/` 目录下手搓 `uv venv` + 裸 `engine init-installation`、手动解压归档，或放入指向外部二进制（如 Homebrew）的 `installation.json`；外部系统二进制若需测试，清单放进独立目录（如 `engine-installations/` 或探索目录）。
- 节点离线或远端通道异常时重试派发需保证幂等（同一 `--out` 有目录锁，不会干扰仍在运行的上一次任务）；仍失败则标记阻塞，不阻断其他节点。
- 多机并行时各节点使用独立工作区，不跨机共用 Studio Hub 端口或锁文件。

## 参考

- `references/matrix.example.json`：通用计划模板
- `references/node-payloads.md`：正式 / 探索任务模板
- `references/node-matrices.md`：按硬件分档的矩阵规划参考
- `inferyard --schema matrix_plan` / `inferyard matrix run --help`：命令说明与计划字段
