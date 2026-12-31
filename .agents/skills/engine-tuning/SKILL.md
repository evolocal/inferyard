---
name: engine-tuning
description: "Systematic inference parameter tuning for local LLM engines (Apple Silicon macOS, Windows, and Linux) driven by InferYard CLI/MCP (`matrix_plan` variants and `zh-core` / `zh-context-speed` gates). Use when the user asks to tune model/engine speed, reduce memory pressure on macOS/Windows/Linux, compare KV quantization or speculative decoding variants, or find the best runtime arguments for a model."
---

# Engine Tuning (InferYard-Driven)

面向 InferYard 的推理参数寻优闭环：以冻结基线、单变量推进、双门验收（速度 + 质量）与封存证据核验为核心，适用于本机直跑或由协调端生成/校验计划并派发到远端机器执行。术语与单位遵循 [report/glossary.md](../../../report/glossary.md)（实测内存用 `GiB`，速率用 `tok/s`，正文单数 `token`）。

> 跨机多端派发、节点托管与主机锁规则复用 [multi-node-benchmark](../multi-node-benchmark/SKILL.md)；本 Skill 聚焦「怎么选参数、怎么判胜负、何时停手」。

## 核心纪律（不得放宽）

1. **先冻基线，再调参数**：基线必须记录引擎路径/版本、模型路径/量化、`context_sizes`、`reasoning_mode`、可用内存与默认 `args: []`。
2. **单变量推进**：每轮只改一个维度（如只扫 KV 缓存精度，或只扫 batch/chunk），禁止同轮改动多项参数导致无法归因。
3. **双门验收（速度 + 质量）**：
   - 速度与质量先在 `inferyard matrix` 中用 `zh-smoke`（快速检查，24 题）快筛，留存候选过 `zh-core`（120 题）或目标测评题集，以 `matrix-summary.json` 的 `decode_tokens_per_second` / `output_tokens_per_second`、`passed/total`、`peak_rss_bytes` 与调优门禁/翻转字段（`verdict`、`verdict_reasons`、`lossy`、`startup_params_status`/`startup_params_mismatch_count`、`noise_status`、`paired_flips`）判胜负，并复核端到端请求耗时（wall time）；跨轮结果统一追加至 `tuning-ledger.jsonl`（`tuning-ledger.v1`）；
   - 涉及 `64K / 128K / 256K` 长上下文或 KV 缓存量化需核验 **预填充速度 + 解码速度 + 输入耗时** 代价时，可直接在 `matrix_plan` 中使用 `suite: "zh-context-speed"`（自动冻结 5 次重复 batch，限定 `llama-cpp`、思考模式 `reasoning_mode: "off"`（缺省自动为 `off`）、`context_sizes` 仅限 `65536 / 131072 / 262144` 且 `variants[].args` 经白名单校验；在 `matrix-summary.json` 输出 `decode_tokens_per_second`、`prefill_tokens_per_second`、`prefill_time_seconds`、`prompt_tokens`、`valid_samples`，并在 `<out>/report/context-speed/<trial_id>/` 落盘 `context-speed-result.json` 与 `summary.md`）；独立单次测速仍可走 `inferyard plan --preset context-speed --config <config> --out <plan_dir>` + `inferyard run --plan <plan_dir> --output-root <results_dir>`。
4. **只认封存证据中的真实生效项**：传了 `extra_args` 不等于引擎生效；成功 trial 结束前会清理临时服务目录与原始 `engine.log`，但已脱敏封存结构化 `startup_parameters`（`startup-parameters.v1`）到 `observations.jsonl`。每轮收尾必须核对 `verified` / `observed` / `mismatch` / `unverified`，未实证项只保留 `unverified`，不得按已生效归因。
5. **噪声带内不宣称胜出**：差异落在本机噪声容差带内只写「未证明差异」；连续两轮无显著提升立即止损换向。
6. **有损显式分轨**：KV 缓存量化（如 `q8_0` / `q4_0`）与有损推测解码必须显式标注 `lossy` 并完成逐题配对翻转审查，不得与无损默认档混榜。

## 证据分级与一票否决摘要

所有调优记录与汇报结论必须标注证据等级，严禁降级冒充：
- `实测`：目标实体机冻结资产全链路跑通、过门禁且有封存证据的结果；
- `推算`：由内存/带宽公式、Amdahl 折算或跨档插值推导的预算与上界；
- `模拟`：非目标硬件、受限配额或合成负载下的预演观测，不得冒充实体机结论；
- `设计`：未实跑的参数假设或方案草案，仅用于规划实验。

触发以下 **6 条一票否决** 任一条件，候选直接淘汰，不得晋级或固化（细则见 [measurement-and-anti-patterns.md](references/measurement-and-anti-patterns.md)）：
1. **参数冲突或未实证**：`startup_parameters` 出现 `mismatch`，或把 `unverified` 参数宣称为提速主因；
2. **质量回归或隐瞒翻转**：通过率跌破容差、无损项异常掉分，或有损项只看总分未查 `+新对 / -新错` 配对翻转；
3. **假加速**：仅靠答案变短抬高 `tok/s`，但端到端请求耗时（wall time）未降反升；
4. **口径混比或跨态直减**：混比 `decode`/`output` 速度、整卡/进程显存，或跨天/跨温度单跑直接相减；
5. **环境失真强判**：抢占/热降频达 `>10%`（`NOISY`）或 `>20%`（`PAUSE`）、撞上 Swap 悬崖或存在冲突进程仍裁决胜负；
6. **越界或无回滚上线**：突破容量安全线、有损充无损、模拟当实测，或无基线回滚路径直接固化配置。

## 瓶颈 → 杠杆速查

按 **L1 配置/配方 → L2 调度/运行时 → L3 内存/KV 分层** 顺序推进（完整诊断与公式见 [bottleneck-and-memory.md](references/bottleneck-and-memory.md)）：

| 场景 / 瓶颈 | Apple Silicon（macOS 统一内存） | Windows / Linux（独显 / CPU） |
|---|---|---|
| **内存撞墙 / 触发 Swap 或 OOM** | 1. 先算统一内存账，绝不撞上内存压缩与 Swap 悬崖<br>2. `llama-cpp` 启 `-fa on` + `-ctk/-ctv q8_0`/`q4_0`（`lossy`）<br>3. `vllm` 按可用内存上调 `--gpu-memory-utilization`（默认 `0.40`）<br>4. 大模型仅必要时临时调 `iogpu.wired_limit_mb`（测后必归 `0`） | 1. 算整卡显存账（权重 + KV + workspace + 桌面余量）<br>2. `llama-cpp` 调 `-fa on`、`-ctk/-ctv`、`-ngl`；低内存主机按需 `--no-mmap`<br>3. 小卡大 MoE 先缩 chunk/`-b` 释放 workspace 给权重/热专家，再调 `ninfer` 分层 |
| **单流解码慢** | 1. 排除 Swap、持续满载热降频与后台抢占<br>2. 先对比引擎家族（`mlx-lm` / `oMLX` / `llama-cpp` / `vllm`）<br>3. 依公式评估推测解码（长思考/开放写码常负收益） | 1. 核验全显存运行（`-ngl`）与 FA 开启<br>2. 对比引擎（`llama-cpp` / `vllm` / `ninfer`）<br>3. 按负载扫推测解码（`MTP` / 草稿模型）与草稿长度 `K` |
| **长上下文预填充 / TTFT 慢** | 1. `llama-cpp` 扫 `-b` / `-ub` 与 `-fa on`<br>2. 多轮重复前缀走探索轨评估磁盘前缀缓存（如 `oMLX`） | 1. 扫 batch/chunk 大小（紧盯 workspace 显存增长）<br>2. 排查 KV 缓存量化反量化是否拖慢预填充 |

> **macOS 反模式提醒**：切勿将独显的「PCIe 显存↔内存分层 / CPU 跑冷专家」照搬到 Apple Silicon 统一内存；Mac 真正的隐形杀手是 **Swap 悬崖** 与 **持续满载热降频**。

## 执行工作流

### 0. 确认目标环境与资产
- 明确目标机平台、硬件规格与后台状态；路径未知时先执行 `inferyard assets scan --engine-root <engines_dir> --models-root <models_dir> --include-engine-meta`。
- 在计划中配置 `preflight`（`min_available_ram_gib`、独显补充 `min_free_vram_gib` 与 `forbid_processes`）。
- **跨引擎家族**防漂移对比走 `inferyard compare-plan` + `inferyard compare-engines`（6-block 交错 `engine-comparison.v1`）；**同引擎家族**参数变体防漂移交错对比统一走 `inferyard compare-plan --mode tuning --schedule abba`（仅保留 4-block ABBA 夹层 `A→B→B→A` 的 `tuning-comparison-plan.v1`）+ `inferyard compare-engines --plan <plan_dir> --batch <batch_dir> --out <out_dir> [--ledger <tuning-ledger.jsonl>]`（自动识别输出 `tuning-comparison.v1` + `report.md` 并可选追加 `tuning-ledger.v1`）；自动调优（`quick` 与 `thorough`）同样必跑 ABBA 夹层复核，一旦基线漂移超限立即降级为 `leaning`，禁止确认候选胜出；快筛阶段可在同一次 `matrix` 会话内置 `baseline` 锚点，禁止跨天单跑直减。

### 1. 构造并静态校验 `matrix_plan`（单变量变体）
- 对照 [engine-knobs.md](references/engine-knobs.md) 核实目标引擎 flags 与默认注入项；每轮必含 `label: "baseline"`（`args: []`）。
- **硬约束**：`variants[].args` ≤ 32 个 token；禁止传 `--port` / `-p` / `-c` / `--ctx-size` / `--context-length` / `--max-model-len`（上下文长度放 `groups[].context_sizes`）、凭据 flag 或非 `127.0.0.1` 的 `--host`；`suite: "zh-context-speed"` 额外限定 `llama-cpp`、`reasoning_mode: "off"`、`64K / 128K / 256K`、白名单启动参数（禁止 `--alias` / `--reasoning` / `-np` / 重复项），且禁止将 `zh-context-speed` 用作 `smoke.suite`（可配 `smoke.suite: "zh-smoke"` 在关闭思考模式下做快速检查）。
- 执行前用 `matrix_validate` 做静态校验，确认 `trial_count` 与 Schema 合法。

### 2. 执行冻结计划
- 运行 `inferyard matrix run --plan <plan.json> --out <out_dir>`（跨机托管遵循 [multi-node-benchmark](../multi-node-benchmark/SKILL.md)）。
- 退出码 `2` 表示预检或计划拦截（查 `blocked_reason`，修复后复用同一 `--out` 续测）；退出码 `3` 表示部分 trial 失败或快速检查拦截，先查日志再决定后续。

### 3. 核验与决策（晋级或止损）
读取 `matrix-summary.json`（含 `verdict`、`lossy`、`startup_params_status`/`startup_params_mismatch_count`、`noise_status`、`paired_flips`，以及 `zh-context-speed` 的 `prefill_tokens_per_second`、`prefill_time_seconds`、`prompt_tokens`、`valid_samples`）、`tuning-comparison.json` / `report.md`（同引擎 ABBA 交错对比）及 `tuning-ledger.jsonl`（`param_status`/`param_mismatch_count`），并核对各 trial 封存的 `startup_parameters`（位于证据目录 `observations.jsonl`），按 [templates.md](references/templates.md) 记录并依次判定：
1. **生效核验**：确认 `startup_params_mismatch_count == 0`（台账内为 `param_mismatch_count == 0`）且无静默回退；`unverified` 如实标注。
2. **双门与翻转**：核对 `status == "done"`、`noise_status`、`passed/total`、`peak_rss_bytes`（及独显双口径显存）；有损项（`lossy == true`）必查 `paired_flips` 或 `inferyard compare` 逐题 `+新对 / -新错` 翻转。
3. **统计与收益**：同 `speed_metric` 对比 `baseline`（或看 ABBA `drift_p10` / `robust_win` / `paired_sign_rate`）并复核请求耗时与输出长度；缺测保持 `null`，不补 `0`。
4. **晋级或止损**：`verdict == "passed"` 且过门禁 → 升为新基线进入下一单变量轮次（KV 缓存量化须加跑 `context-speed` 复核）；`verdict == "blocked"` 先清障，连续两轮 `leaning` 或质量/容量不达标 → 停手输出边界与推荐。

### 4. 收尾与固化
- macOS 临时改过 `iogpu.wired_limit_mb` 时，测后立即执行 `sudo sysctl iogpu.wired_limit_mb=0` 恢复。
- 写入 `models/catalog.json` / `models/evidence/` 或对外报告前，逐条过完 [templates.md](references/templates.md) 中的 **7 项发布门禁清单**。

## 参考

按需渐进加载以下 5 份参考文档与 Schema：
- [references/engine-knobs.md](references/engine-knobs.md)：各引擎默认注入参数、白名单可调项、版本暗坑、`Qwen4-35B-A3B` 实测要点与 `matrix_plan` 模板
- [references/measurement-and-anti-patterns.md](references/measurement-and-anti-patterns.md)：ABBA 交错测量、分位与符号率判稳、噪声/降频暂停阈值、逐题翻转、6 条一票否决、反模式与证据分级标准
- [references/bottleneck-and-memory.md](references/bottleneck-and-memory.md)：L1→L2→L3 优先级、分负载诊断表、显存/统一内存拆项预算公式、独显小卡大 MoE 杠杆与 Apple Silicon 专项对照
- [references/speculative-and-cache.md](references/speculative-and-cache.md)：推测解码盈亏公式与停手线、采纳率口径、单流/并发策略、草稿器选型、KV 缓存量化双轨矩阵与 `oMLX` 前缀缓存探索轨 SOP
- [references/templates.md](references/templates.md)：冻结基线记录表、单轮 A/B 与止损日志、显存/内存预算账单、固化入库前 7 项发布门禁清单
- `inferyard --schema matrix_plan` / `inferyard --schema matrix_summary` / `inferyard --schema context_speed_result`：权威 JSON Schema
- [multi-node-benchmark](../multi-node-benchmark/SKILL.md)：跨机多端矩阵编排、托管与主机锁规范
