---
name: engine-tuning
description: "Systematic inference parameter tuning for local LLM engines (macOS Apple Silicon first, plus Windows/Linux) driven by InferYard CLI/MCP (`matrix_plan` variants and `zh-core` / `zh-context-speed` gates). Use when the user asks to tune model/engine speed, reduce memory pressure on macOS/Windows/Linux, compare KV quantization or speculative decoding variants, or find the best runtime arguments for a model."
---

# Engine Tuning (InferYard-Driven)

面向 InferYard 的推理参数寻优闭环：**本机只做方案设计、静态校验与结果决策，严禁在本机跑模型**；所有模型运行与测评统一经 **Lody 派发到远端算力节点**（默认 64 GiB macOS 节点，按需扩展到 Windows / Linux 节点）。

> 跨机派发、节点托管与主机锁规则直接复用 `.agents/skills/multi-node-benchmark/SKILL.md`；本 Skill 聚焦「怎么选参数、怎么判胜负、何时停手」。

## 核心纪律（不得放宽）

1. **先冻基线，再调参数**：基线必须记录引擎路径/版本、模型路径/量化、`context_sizes`、`reasoning_mode`、可用内存与默认 `args: []`。
2. **单变量推进**：每轮只改一个维度（如只扫 KV 精度，或只扫 batch/chunk），不要一轮同时改 3–4 个参数导致无法归因。
3. **双门验收（速度 + 质量）**：
   - 速度与质量对比先在 `inferyard matrix` 中用 `zh-smoke`（24 题）快筛，留存候选过 `zh-core`（120 题）或目标题集（如 `zh-os-ops`），以 `matrix-summary.json` 的 `decode_tokens_per_second` / `output_tokens_per_second`、`passed/total` 与 `peak_rss_bytes` 判胜负；
   - 涉及 64K+ 长上下文或 KV 量化需核验 **prefill + decode** 代价时，改走专用长上下文流程（`inferyard plan --preset context-speed --config <config> --out <plan_dir>` + `inferyard run --plan <plan_dir> --output-root <results_dir>`，遵守该 profile 的正式引擎、服务绑定与生成配方约束），**不要**直接把 `suite: "zh-context-speed"` 塞进 `matrix_plan`（`ExecuteSingleRun` 会以 `context_speed_requires_new_plan_and_batch` 拒绝，且 `matrix-summary.json` 不含 prefill 指标）。
4. **只认封存证据中的真实生效项**：传了 `extra_args` 不等于引擎生效；成功 trial 结束前会清理临时服务目录及原始 `engine.log`，但已在停服前完成脱敏并把结构化 `startup_parameters`（`startup-parameters.v1`）封存进 `observations.jsonl`。每轮收尾读取各 trial 封存的 `startup_parameters`（核对 `verified` / `observed` / `mismatch` / `unverified`），无法证明生效的参数如实保留 `unverified`，不得宣称已生效。
5. **噪声带内不宣称胜出**：差异在系统抖动/热降频噪声内只写「未证明差异」；连续两轮无显著提升立即停止当前方向，换下一个瓶颈。
6. **有损显式分轨**：KV 量化（如 `q8_0` / `q4_0`）与有损投机必须显式标注 `lossy`，不得与默认无损档混榜或默认覆盖推荐。

## 瓶颈 → 杠杆速查

先看基线报告判断瓶颈，再按顺序选杠杆（低风险优先）：

| 场景 / 瓶颈 | Apple Silicon（macOS 统一内存） | Windows / Linux（独显 / CPU） |
|---|---|---|
| **内存撞墙 / 触发 Swap 或 OOM** | 1. 算统一内存账（权重 + KV + Metal 工作区 + 系统留白），绝不撞上 macOS 内存压缩/Swap<br>2. `llama-cpp` 启 `-fa on` + `-ctk/-ctv q8_0`（或 `q4_0`）<br>3. `vllm` 调 `--gpu-memory-utilization`（默认仅 `0.40`）<br>4. 大模型仅在必要时临时调 `iogpu.wired_limit_mb`（测后必归 `0`） | 1. 算显存账（权重 + KV + workspace + 桌面余量）<br>2. `llama-cpp` 调 `-fa on`、`-ctk/-ctv`、`-ngl`、16 GB RAM 用 `--no-mmap`<br>3. `ninfer` 按显存预算分层（KV / 专家缓存 / 缩 chunk） |
| **单流 decode 慢** | 1. 确认未发生 Swap / 热降频 / 后台抢占<br>2. 先对比引擎家族（`mlx-lm` / `omlx` / `llama-cpp` / `vllm`）<br>3. 代码/结构化负载评估投机解码（先算接受率，长思考通常关闭） | 1. 确认全层上 GPU（`-ngl`）与 FA 开启<br>2. 对比引擎（`llama-cpp` / `vllm` / `ninfer`）<br>3. 按负载测投机解码（MTP / draft 模型）与草稿长度 K |
| **长上下文 prefill / TTFT 慢** | 1. `llama-cpp` 扫 `-b` / `-ub` 与 `-fa on`<br>2. 多轮长会话冷启慢时，改用支持磁盘前缀缓存的引擎（如 `omlx` 探索轨） | 1. 扫 batch/chunk 大小（注意 workspace 显存增长）<br>2. 检查是否被 KV 量化反量化拖慢 prefill |

> **macOS 反模式提醒**：不要把独显的「PCIe 显存↔内存分层 / CPU 跑冷专家」照搬到 Apple Silicon 统一内存；Mac 真正的隐形杀手是 **Swap 悬崖** 与 **持续满载热降频**。

## 执行工作流（本机协调 + Lody 远端 64G 节点）

### 0. 确认远端节点与资产（本机不跑模型）
- 在本机通过 `lody_catalog(action: "machines")` 查询在线远端节点，定位目标 **64 GiB macOS 节点**（或其他算力节点）。
- 若节点上引擎/模型路径未知，先派轻量探索会话在远端执行 `inferyard assets scan --engine-root <engines_dir> --models-root <models_dir> --include-engine-meta` 获取真实路径与版本。
- 按节点内存档位在计划里写死 `preflight`：64 GiB macOS 常规档 `min_available_ram_gib: 48.0`（超大模型档 `56.0`），独显节点配 `min_free_vram_gib`，并用 `forbid_processes` 排除冲突进程。
- 若需做**跨引擎家族**（如 `llama-cpp` vs `mlx-lm`/`omlx` 或 `mlx-lm` vs `omlx`）的严格防漂移对比，复用 InferYard 的 6-block 交错对比（`engine-comparison`）；**同引擎家族**的参数变体不适用 `engine-comparison`（会因 `engine_family_did_not_change` 被拦截），应在同一次 `matrix` 会话内保留 `baseline` 锚点，并在热降频敏感场景追加反序或基线复测，不要拿跨天/不同温度下的两次单跑直接相减。

### 1. 本机构造并静态校验 `matrix_plan`（单变量变体）
- 参考 `references/engine-knobs.md` 确认目标引擎真实支持的 flags，以及 InferYard 正式测评已默认注入的参数。
- **硬约束**：`variants[].args` 最多 32 个 token；禁止传 `--port` / `-p` / `-c` / `--ctx-size` / `--context-length` / `--max-model-len`（上下文必须放 `groups[].context_sizes`）、凭证 flag 或非 `127.0.0.1` 的 `--host`。
- 始终包含一个 `label: "baseline"`（`args: []`）作为同会话锚点。
- 在本机仅做静态校验（`matrix_validate`，不启动任何模型服务），确认 `trial_count` 与 schema 合法。

### 2. 经 Lody 派发到远端节点执行
- 遵循 `multi-node-benchmark/SKILL.md` 通过 `lody_session_create` 将冻结的 `matrix_plan` 派发给远端 64G 节点（角色 `worker-fast` + 目标 `agentRoleMachineId`），节点侧用 `lody_automation run` 托管执行 `inferyard matrix run --plan <plan.json> --out <out_dir>`。
- 协调端不定时轮询，等待远端回传 `matrix-summary.json` 与各 trial 封存的 `startup_parameters` 观测摘要（失败 trial 可附带错误日志摘录）。
- 退出码 `2` 表示预检或计划拦截（看 `blocked_reason`），修复远端环境后复用同一 `--out` 续跑；退出码 `3` 表示部分 trial 失败或被冒烟拦截，先排查远端日志再决定是否加测。

### 3. 协调端核验与决策（是否进入下一轮）
读取远端回传的 `matrix-summary.json` 及各 trial 封存的 `startup_parameters`（位于各 trial 证据目录的 `observations.jsonl`），按序检查：
1. **参数生效核验**：确认本轮变体参数在 `startup_parameters` 中无 `mismatch`、无静默回退；对处于 `unverified` 的项明确标注未实证，不按已生效归因。
2. **安全与质量门**：`status == "done"`，检查 `passed/total` 与 `peak_rss_bytes`；质量掉点超过容差直接淘汰（或单独归入有损评估）。
3. **速度与收益判断**：同 `speed_metric`（`decode_tokens_per_second` / `output_tokens_per_second`）比较相对 `baseline` 提升；缺测保持 `null`，不补 `0`。
4. **晋级或止损**：
   - 有清晰正收益且过质量门 → 更新新基线，在本机构造下一轮单变量 `matrix_plan` 并重新派发；涉及 KV 量化需评估 64K/128K 长文 prefill 与 decode 时，另走 `inferyard plan --preset context-speed --config <config> --out <plan_dir>` 与 `inferyard run --plan <plan_dir> --output-root <results_dir>` 复核；
   - 连续两轮收益在噪声内或质量/内存不达标 → 停止该方向，输出最终推荐参数与边界条件。

### 4. 收尾与沉淀
- 远端 64G macOS 节点若临时修改过 `iogpu.wired_limit_mb`，必须在远端立即执行 `sudo sysctl iogpu.wired_limit_mb=0` 恢复。
- 汇报时明确写出：**目标节点、基线 vs 冠军参数、通过率、速度指标（含 prefill/decode 口径）、峰值内存、是否属有损档、未验证范围**。

## 参考

- `references/engine-knobs.md`：各引擎在 InferYard 中的默认参数、可调项、暗坑与 `matrix_plan` 变体示例
- `inferyard --schema matrix_plan` / `inferyard --schema matrix_summary`：权威 JSON Schema
- `.agents/skills/multi-node-benchmark/SKILL.md`：跨机 Lody 派发与多端矩阵规范
