# 调优记录表单与发布门禁模板

> 与 [SKILL.md](../SKILL.md) 配套。直接复制以下 4 份精简模板记录基线、单轮 A/B 试验、容量预算与固化前门禁审查。所有数值须显式标注证据等级（`实测` / `推算` / `模拟` / `设计`），缺测保留 `—` / `null` 不补 `0`，单位遵循 [report/glossary.md](../../../../report/glossary.md)。

---

## 模板 1：冻结基线记录表

```markdown
### 冻结基线记录（`baseline`）

- **证据等级**：`实测`
- **基线 Run ID / 路径**：`<run_id>` · `<out_dir/matrix-summary.json>`
- **工具版本**：`inferyard <x.y.z>`（仅作复现审计记录，不写入对外测评报告的测试基准口径）
- **测评口径**：题集 `<zh-core vX.Y.Z>` · 评分器 `<phase2.v3>` · `reasoning_mode=<on|off>` · `context_sizes=[<32768>]`

| 资产 / 参数项 | 冻结值 | 校验哈希 / 实证状态 |
|---|---|---|
| 模型（`artifact_id` / 路径） | `<artifact_id>` · `<model_path>` | `sha256:<...>` |
| 引擎（`family` / 版本 / 路径） | `<family>` · `<version>` · `<engine_path>` | `sha256:<...>` |
| 默认启动参数 | `args: []`（正式默认注入见 `engine-knobs.md`） | `startup_parameters`: `verified=<n> observed=<n> mismatch=0 unverified=<n>` |

| 目标硬件与背景噪声 | 实测记录 |
|---|---|
| 平台与芯片 / 显卡 | `<Darwin|Windows|Linux>` · `<CPU / GPU>` · `<物理内存/显存 GB>` |
| `preflight` 阈值与测前状态 | `min_available_ram_gib=<x>` · `min_free_vram_gib=<y>` · 冲突进程：`无` |
| 电源 / 温态与环境状态 | `<插电高性能 / 冷启预热后>` · 传感器/抢占状态：`CLEAN` |
| 同配置噪声底（A vs A / `repeat-summary`） | 速度波动 `±<x>%` · `p10` 漂移 `<y>%` |

| 基线核心指标（已剔冷启首样本） | 基线值 | 口径说明 |
|---|---|---|
| 质量得分（`passed/total`） | `<passed>/<total>` (`<pct>%`) | 六类分项：`指令/提取/问答/数学/分类/结构化 = a/b/c/d/e/f` |
| 解码速度 / 输出吞吐 | `decode: <x / null> tok/s` · `output: <y> tok/s` | 主口径 `speed_metric=<...>` |
| 请求耗时（wall time）与输出长度 | `p10 / p50 / p90 = <a / b / c> s`（`p95=<d> s`） | 中位输出 `<N> token` |
| **双口径内存/显存峰值** | **服务/进程**：`peak_rss=<x> GiB` · `service_vram=<y / —> GiB`<br>**整卡/全系统**：`whole_gpu_vram=<z / —> GiB` · `Swap 增量=<w / 0> GiB` | 独显必填整卡+服务双口径；Mac 必填进程+系统压力/Swap |
```

---

## 模板 2：单轮 A/B 实验与止损日志

```markdown
### 单轮实验日志 — Round `<N>`（`<run_id>`）

- **目标瓶颈与层级**：`<L1 配置 | L2 调度 | L3 内存/KV>` · `<单流解码 | 并发解码 | 预填充/TTFT | 内存墙>`
- **单变量变更（相对基线）**：`args: [<diff>]`（轨道：`lossless` / `lossy`；证据等级：`实测`）
- **防漂移排序**：`<同会话 baseline 锚点 | ABBA 反序 | 6-block engine-comparison>`
- **`startup_parameters` 核验**：目标参数 `<key=val>` 状态 `<verified | observed | mismatch | unverified>`；总计 `mismatch=<0>`

| 指标（同口径对比，缺测留 `null`） | `baseline` | 候选 `<variant>` | 相对变化 | 判稳检查 |
|---|---|---|---|---|
| 速度（`<speed_metric>`） | `<x> tok/s` | `<y> tok/s` | `<+z%>` | 区间非重叠：`p10 > base_p90` `<是/否>` |
| 请求耗时 wall time (`p10 / p50 / p90`) | `<a/b/c> s` | `<d/e/f> s` | `<p50 -z%>` | `p90 < base_p10` `<是/否>` · 符号率 `<0.xx>` |
| 中位输出 `token` 数 | `<N1>` | `<N2>` | `<±k%>` | 假加速排查（非答案变短虚高）：`<通过/否决>` |
| 质量得分（`passed/total`） | `<p1>/<t>` | `<p2>/<t>` | `<±m 题>` | 逐题翻转：`+<a 新对> / -<b 新错>`（题号/类别：`<...>`） |
| 双口径资源峰值 | 进程 `<x>` / 整卡或系统 `<y>` GiB | 进程 `<x'>` / 整卡或系统 `<y'>` GiB | `<Δ GiB>` | 撞墙/共享显存/Swap：`<无/触发>` |

- **噪声与稳态门**：`p10` 漂移 `<x%>` · 背景抢占/降频 `<y%>` → 状态 **`<CLEAN | NOISY (>10%) | PAUSE (>20%)>`** · 噪声容差带 `±<ε>%`
- **一票否决核查**：`<无触发 | 触发第 # 条：...>`
- **本轮结论**（单选）：
  - [ ] **晋级为新基线**（清晰超噪声底 + 过质量/翻转门 + 参数 `verified`）→ 下一轮单变量方向：`<...>`
  - [ ] **未证明差异**（落入噪声容差带，不采信）→ 累计无显著收益轮次：`<1/2>`
  - [ ] **止损停手**（连续 2 轮无收益 / `A <= 1/TE + d` / 触碰一票否决）→ 放弃原因与转向：`<...>`
  - [ ] **暂停重测**（`NOISY` / `PAUSE` 环境失真）→ 排障动作：`<...>`
```

---

## 模板 3：显存 / 内存预算账单

```markdown
### 显存 / 内存预算账单

- **目标平台**：`<Windows/Linux 独显 XX GB | macOS Apple Silicon 统一内存 XX GB>`
- **模型与配置**：`<artifact_id>`（`<全参数 | 混合专家 MoE>` · `<传统注意力 | 混合注意力>`）· `ctx=<32768>` · `conc=<1>` · `prefill chunk/-b=<2048>`
- **KV 参数**：`L_attn=<n>` · `n_kv_heads=<h>` · `head_dim=<d>` · 精度 `<f16|q8_0|q4_0>`（`bytes=<2|1|0.5>`，`scale_overhead=<0|0.10|0.20>`）

| 预算分项 | 估算值（`GiB`） | 证据等级 | 计算依据 / 备注 |
|---|---:|---|---|
| 1. 常驻权重（含 `MTP`/草稿模型） | `<w>` | `推算` | 模型文件 `<...>` GiB + 辅助头 `<...>` GiB（`-lzm auto`） |
| 2. KV 缓存（标准注意力层） | `<kv>` | `推算` | `2 × L_attn × n_kv_heads × head_dim × bytes × (1 + scale) × ctx × conc / 2^30` |
| 3. 线性注意力 / SSM 状态缓冲（如有） | `<ssm>` | `推算` | 混合注意力模型常数项，不随 `ctx` 线性膨胀 |
| 4. `workspace`（prefill / 激活临时缓冲） | `<ws>` | `推算` | 随 `-b` / `chunk` 与 `ctx` 增长（小卡跑大 MoE 可缩 `-b` 压低此项） |
| 5. 运行时开销（CUDA/Metal/宿主进程） | `<rt>` | `推算` | 通常预留 `0.8–2.0 GiB` |
| 6. 桌面 / 系统余量 | `<sys>` | `推算` | 独显接屏留 `0.8–1.5 GiB`；Mac 留足避免压缩与 Swap 悬崖 |
| **预计整卡 / 全系统总峰值** | **`<total>`** | **`推算`** | **物理安全红线：`<limit> GiB` · 预计余量：`<limit - total> GiB`** |

**实测回填对照（跑完后更新为 `实测`）**：
- 实测服务显存 / 进程内存峰值（`sampled_peak_gpu_memory_bytes` / `peak_rss_bytes`）：`<x> GiB`（`实测`）
- 实测整卡显存峰值（`nvidia-smi`）或 macOS 内存压力 / Swap 增量：`<y> GiB` / `<Swap>`（`实测`）
- 偏差复盘与调参动作（如缩 `-b`、改 `-ngl`、开 `lossy` KV 量化）：`<...>`
```

---

## 模板 4：调优结论固化前 7 项发布门禁清单

写入 `models/catalog.json`、`models/evidence/` 或对外测评报告前，必须逐项勾选确认；**缺任一项不得合入或发布**：

- [ ] **1. 证据等级与封存完整**：全部待发布数字均为目标实体机 **`实测`**（无 `推算` / `模拟` 冒充）；保留完整 `matrix-summary.json` / 原始证据；关键调优参数在 `startup_parameters` 中无 `mismatch`（`unverified` 项未作生效宣称）；缺测保持 `null` / `—`，未补 `0`。
- [ ] **2. 统计稳健与环境洁净**：采用同会话 `baseline` 锚点（或 ABBA 交错 / 6-block `engine-comparison`）、已剔冷启首样本；整程处于 `CLEAN`（无 `NOISY >10%` / `PAUSE >20%` 抢占与热降频）；速度收益超出本机噪声底，且经端到端 wall time 与输出长度复核非假加速。
- [ ] **3. 质量门与有损分轨审查**：无损项通过 `zh-core` 无异常掉点；有损项（KV 缓存量化 / 有损推测解码）已显式标注 `lossy`、未混入无损默认推荐，且已完成 `zh-core` 逐题配对翻转（`+新对 / -新错`）与 `zh-context-speed` 长上下文预填充+解码双轨复核。
- [ ] **4. 容量安全与环境复原**：已核验整卡显存峰值（独显）或全系统内存压力/Swap（macOS）均在安全余量内，无 OOM、共享显存借用或 Swap 悬崖；macOS 节点临时修改过的 `iogpu.wired_limit_mb` 已执行 `sudo sysctl iogpu.wired_limit_mb=0` 复原。
- [ ] **5. 可回滚与目录校验闭环**：已保留冻结 `baseline` 记录与一键回滚参数；证据入库严格经 `inferyard catalog import-evidence --report <node>/matrix-summary.json --models-dir models/`（不跳过 `matrix-summary.json` 直传 `studio.json`），并已通过 `inferyard catalog verify --models-dir models/` 与 `inferyard catalog recommend --models-dir models/` 校验。
- [ ] **6. 术语、单位与基准口径合规**：全文术语与单位严格对齐 [report/glossary.md](../../../../report/glossary.md)（`K` / `token` / `tok/s` / `GiB` vs `GB` / `测评` / `推测解码` / `预测采纳率`）；对外报告测试基准仅写题集版本与评分器版本，未将 InferYard 工具版本混入测试基准。
- [ ] **7. 边界条件与未验证范围透明**：明确写清适用平台/硬件档位、上下文长度、并发数、`reasoning_mode`、是否 `lossy`，以及尚未覆盖的平台、上下文档位或模型变体。
