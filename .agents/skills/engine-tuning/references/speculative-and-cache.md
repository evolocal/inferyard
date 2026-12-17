# 推测解码、KV 缓存量化与前缀缓存探索轨 SOP

> 与 [SKILL.md](../SKILL.md) 配套。涵盖推测解码（Speculative Decoding，常称“投机解码”）盈亏判据、KV 缓存量化双轨测评矩阵与 `oMLX` 等前缀缓存探索轨规程。术语遵循 [report/glossary.md](../../../../report/glossary.md)。

---

## 1. 推测解码（Speculative Decoding）

### 1.1 盈亏公式与停手条件

一轮推测解码的理论净加速比 `S`（相对无推测基线，大于 `1` 才盈利）：

```text
S ≈ A / (1/TE + d)
```

| 符号 | 定义 | 物理直觉与实测关注点 |
|---|---|---|
| **`A`** | 单轮验证平均净产出 `token` 数（含目标模型兜底修正的 1 个 token，范围 `[1, K_eff + 1]`，等于 `1 + α · K_eff`） | `α` 为预测采纳率，`K_eff` 为单轮实际送验草稿长度；`A` 随 `K` 增大边际递减 |
| **`TE`** | 目标模型并行校验效率：`T_target(1) / T_target(K_eff + 1)`（理想纯带宽受限时 `TE ≈ 1`，`1/TE` 为校验耗时相对单 token 解码的倍数） | 单流小 `K` 下 `TE` 接近 `1`；一旦 `K` 过大或并发拉高进入计算受限区，`TE` 迅速跌落、`1/TE` 飙升 |
| **`d`** | 单轮草稿生成与调度开销比：`T_draft(K_eff) / T_target(1)` | 随 `K_eff` 近线性增长；包含草稿前向、采样/剪枝与跨模块同步耗时 |

- **硬停手条件**：`A <= 1/TE + d`（即 `S <= 1`）。只要实测无法在扣除本机噪声容差带后清晰超越 `1.0`，或连续两档草稿长度 `K` 出现持平/掉速，**立即停手关闭推测解码**。
- **短 `K` 优先规律**：切勿直接套用较大默认 `K`（如 `k=4`）。在 `engine-knobs.md` 记录的 `Qwen4-35B-A3B`（`llama-cpp b13171` + `mtp-Qwen4-35B-A3B-Q8_0.gguf`、`32K`、`zh-core`）实测中，**`k=2` 达峰值**（`+31.8% ~ +32.3%`），`k=1` 次之（`+26.4%`），而 `k=3/4` 因 `d` 线性叠加且 `A` 边际衰减分别回落至 `+22.0% / +8.2%`。建议从 `k=1, 2` 起扫，见顶即止。

### 1.2 预测采纳率（Acceptance Rate）口径防坑

- **分母必须是实际送验草稿 `token` 数（`drafted_tokens`），严禁拿固定上限 `K` 当分母**：开启自适应草稿长度（如 `NInfer --adaptive-mtp`）或置信度早停时，很多步并未送满 `K` 个草稿；用 `步数 × K` 当分母会系统性低估真实采纳率，误判草稿质量。
- **速度主口径防坑**：部分引擎在 `MTP` 模式下不输出引擎侧 `decode_tokens_per_second`（在 `matrix-summary.json` 中为 `null`）；此时**严禁补 `0` 或跨口径直比**，须双侧统一按 `output_tokens_per_second` 并同看端到端请求耗时（wall time / `p50`）与输出 `token` 数裁决。

### 1.3 单流 `packed` vs 并发 `full-width`

| 运行形态 | 瓶颈特征 | 草稿剪枝阈值（如 `min-p`） | 调优重点 |
|---|---|---|---|
| **单流 `packed`（`np=1`）** | 校验高度受限于显存/内存带宽（`TE ≈ 1`），草稿每多走 1 步都在增加 `d` 且易在首错处断链 | **偏紧**（宁可早停少送低置信度 token，保低 `d` 高有效采纳） | 优先扫短 `K`（`k=1..2`），紧盯额外草稿常驻内存（如 `MTP` 约 `+3.3 GiB`）与单题 wall time |
| **并发 `full-width`（多槽位批处理）** | 批校验同步受限于木桶最慢槽位，且计算迅速转向算力受限（`TE` 随并发下降） | 在未撞算力墙前可**适度放宽**（减少各路早停参差、提高校验批填充率） | 必须实测不同并发档下的 `1/TE` 拐点；高并发一旦打入 compute-bound，`S` 极易跌破 `1`，应及时关闭推测解码 |

### 1.4 草稿器选型矩阵

| 草稿器类型 | 典型配置（InferYard 引擎） | 额外内存 | 草稿开销 `d` | 优势负载 | 负收益高发场景（慎用/关闭） |
|---|---|---|---|---|---|
| **原生 `MTP` 预测头** | `llama-cpp` `--spec-type draft-mtp --spec-draft-n-max <k>`；`NInfer` `.ninfer` 内嵌 `--spec mtp` | 中（通常 `1–4 GiB`） | 低（共享主干隐状态） | 通用中文问答、结构化输出、代码补全（短 `k=1..2` 稳健） | 内存极紧接近红线（额外权重诱发 Swap/卸载）、高并发算力受限 |
| **独立草稿模型（Draft Model）** | `llama-cpp -md <draft.gguf>`（须严格同词表、同族小模型） | 中–高（完整小模型权重 + 独立 KV） | 中（独立前向） | 同族大目标 + 强小草稿、单流低并发长输出 | 词表/分布错配、高难推理/发散创作导致 `α` 暴跌、`d` 压过收益 |
| **`n-gram` / 上下文拷贝（Copy / Prompt Lookup）** | 引擎内置上下文片段匹配草稿 | 极低（几乎零显存） | 极低（CPU 检索为主） | 文档改写、代码局部编辑、摘要提取、带大量原文复述的任务 | **从零写码、开放创作、长思考发散推理**：输入中几乎没有可复用片段，命中率趋近于 `0`，检索与额外校验直接造成负收益 |

### 1.5 有损宽松验证边界

- 标准无损推测解码执行严格拒绝采样，理论上保持目标输出分布等价（仅批计算存在极微浮点边界差异，仍须核对 `zh-core` 逐题变化）。
- 任何**有损宽松验证**（放宽接受阈值、近似匹配以强行拉高 `A`）必须严格划入 **`lossy` 轨道**：
  1. **默认关闭**，禁止作为模型目录或预设的默认参数；
  2. 启用前必须跑完 `zh-core`（120 题）质量门，并用 `inferyard compare` 完成逐题配对翻转审查（完整披露 `+新对 / -新错` 题号与六类分项）；
  3. 仅在明确标明 `lossy` 与适用边界后方可作为可选变体记录。

---

## 2. KV 缓存量化专用双轨测评矩阵

KV 缓存量化（`llama-cpp` `-ctk/-ctv q8_0`/`q4_0`、`mlx-lm` `--kv-bits 8`/`4`、`vLLM` `--kv-cache-dtype`）天然属于 **`lossy` 轨道**。短上下文下它常省不下多少内存，反而因反量化拖慢预填充或引入隐蔽错题（如 `Qwen4-35B-A3B` 混合注意力模型在 `32K` 下 `q8_0`/`q4_0` 仅省 `0.41–0.65 GiB`，吞吐反降约 `1.3%` 且 `q4_0` 引入新错题）。

因此所有 KV 缓存量化候选必须通过**双轨测评**才可给出推荐结论：

| 轨道 | InferYard 执行路径 | 必查核心指标与门禁 | 常见误区 |
|---|---|---|---|
| **轨 A：质量与逐题翻转（必测）** | `inferyard matrix run`（`zh-smoke` 快筛 → `zh-core` 120 题，`baseline` 同会话对照） + `inferyard compare --left <base> --right <cand> --out <cmp>` | 1. `startup_parameters` 确认 KV 类型为 `verified`（`llama-cpp` 需实证时可追加 `-lv 4`）<br>2. 总分与六类分项（重点盯 `extraction` / `math` / `structured`）<br>3. 逐题翻转 **`+新对 / -新错`**（禁止只看总分持平）<br>4. 端到端 wall time 与输出 `token` 数防假加速 | 只跑 `zh-smoke` 24 题放行，或只看总分不查 `-新错` |
| **轨 B：长上下文预填充 + 解码代价（必测）** | `inferyard matrix run` 原生支持 `suite: "zh-context-speed"`（自动冻结 5 次重复 batch，限定 `llama-cpp`、思考模式 `reasoning_mode: "off"`、`64K / 128K / 256K`，在 `matrix-summary.json` 输出 `prefill_tokens_per_second`、`prefill_time_seconds`、`prompt_tokens`、`valid_samples`）；独立单次测速仍可走 `inferyard plan --preset context-speed --config <config> --out <plan_dir>` + `inferyard run --plan <plan_dir> --output-root <results_dir>` | 1. **预填充速度**（`prefill_tokens_per_second`）与 **输入耗时**（`prefill_time_seconds`）（核查反量化是否严重拖慢预填充）<br>2. **解码速度**（`decode_tokens_per_second`，是否因 KV 缓存搬运量减半在长文段真正转正）<br>3. 实际输入 `token` 数（`prompt_tokens`）、有效样本数（`valid_samples`）与实测进程内存/显存净省量（`GiB`）是否真正避开 OOM / Swap 悬崖 | 误传 `reasoning_mode: "on"`、非 `llama-cpp` 引擎、非 `64K / 128K / 256K` 上下文档位、把 `zh-context-speed` 放进 `smoke.suite`，或在 `variants[].args` 传入 `--alias` 等白名单外参数（会在 `matrix_validate` 阶段直接拦截） |

**裁决原则**：短上下文（如 `8K–32K`）或混合注意力模型 KV 本身占比极小时，若省内存有限且掉速/增错题，直接淘汰；仅在长上下文容量墙确实需要 KV 压缩、且轨 A 翻转可接受 + 轨 B 预填充/解码代价明确可控时，作为显式 `lossy` 档单独收录。

---

## 3. 前缀缓存 / 会话水合探索轨测评 SOP（适配 `oMLX` 等）

InferYard 正式测评为保证冷启公平，会向 `oMLX` 默认注入 `--no-cache`（`NInfer` 逐题测评同样隔离跨请求前缀复用）。评估提示词缓存、内存热缓存（`--hot-cache-max-size`）或 SSD 分页前缀缓存（`--paged-ssd-cache-max-size` / `--paged-ssd-cache-dir`）时，必须遵守以下 **探索轨 SOP**：

1. **严格隔离轨道**：前缀缓存结果标记为**探索轨**，严禁与正式冷启测评混榜或覆盖正式 `models/evidence/` 成绩。
2. **冷读 vs OS Page Cache 热读隔离**：
   - 操作系统会自动把刚落盘的 SSD 缓存文件留在内存页缓存（OS page cache）里；若紧接着重读，测出的其实是内存读速而非真实 NVMe SSD 冷读速。
   - **隔离做法**：将 **内存热缓存命中**、**OS Page Cache 热读** 与 **真实 SSD 冷读水合** 拆成三条独立观测行汇报；测真实 SSD 冷读前须清空页缓存或使用总大小远超空闲系统内存的冷会话样本轮换读取，并同步观测磁盘实际读 I/O，证明数据确实来自 SSD。
3. **首段水合预热不作稳态**：
   - 首次写入前缀快照（含预填充计算与落盘）以及缓存建立后的首轮预热请求，必须单列为「冷启/建缓存耗时」，不得混入稳态缓存命中 `TTFT` 分位统计。
4. **算清「整序列水合」vs「逐 token 磁盘换页」带宽账**：
   - **整序列前缀水合（一次性读入历史 KV）**：
     - 仅加速 **重复前缀的 `TTFT` / 输入耗时**，盈亏条件为 `T_hydrate = KV_bytes / BW_ssd_read + 调度开销 < T_prefill = N_prefix / Prefill_tok_s`；
     - 水合完成后，后续生成阶段 KV 已驻留内存/显存，**稳态每 token 解码速度不会因此提高**（不可误标为 decode 提速）。
   - **逐 token 磁盘换页（每生成 1 个 token 需跨 SSD 读历史 KV 或冷权重）**：
     - 消费级 NVMe SSD 持续读带宽通常仅 `3–7 GB/s`（随机读更低），远低于统一内存/独显显存的 `100–1,800 GB/s`；
     - 一旦每 token 解码落入 SSD 换页，单步延迟即被磁盘带宽锁死在个位数 `tok/s`，只能用于极限容量兜底，绝不可与整序列前缀水合混为一谈。
