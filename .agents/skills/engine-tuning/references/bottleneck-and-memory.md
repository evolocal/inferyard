# 瓶颈诊断分层、显存/内存预算公式与跨平台对照

> 与 [SKILL.md](../SKILL.md) 配套。调优前先定位瓶颈所属层级与负载类型，再用拆项公式算清容量账，再选对应平台杠杆。术语遵循 [report/glossary.md](../../../../report/glossary.md)（实测容量用 `GiB`，硬件标称用 `GB`）。

---

## 1. L1 → L2 → L3 调优优先级

按投入产出比与风险由低到高逐层排查；**L1 明显配置失误未清空前，不急于引入 L2/L3 复杂度**：

| 层级 | 范围 | 典型调优杠杆 | 进入条件 |
|---|---|---|---|
| **L1：配置 / 配方层** | 引擎选型、权重格式与基础启动参数 | 切换引擎家族（`mlx-lm` / `oMLX` / `llama-cpp` / `vLLM` / `NInfer`）、`-ngl` 全层上卡、`-fa on`、`-b`/`-ub`、`-t`、`-lzm auto`、`vLLM --gpu-memory-utilization`、`--no-mmap` | 每轮寻优默认起点；先做低风险无损扫参 |
| **L2：调度 / 运行时层** | 并发度、批调度、推测解码与前缀复用 | `-np` / `--max-num-seqs` / `--max-concurrent-requests`、chunked prefill 尺寸、推测解码（`MTP` / 草稿模型，见 [speculative-and-cache.md](speculative-and-cache.md)）、前缀缓存探索轨 | L1 已打满基础算力/带宽，但单流解码慢、并发吞吐低或重复前缀 TTFT 过长 |
| **L3：内存 / KV 分层层** | 容量压缩与跨介质分级存放 | KV 缓存量化（`q8_0`/`q4_0`/`--kv-bits`，显式 `lossy`）、CPU+GPU 混合运行（切分 `-ngl`）、KV 缓存分层（`KVMem` / `NInfer`）、专家热缓存或 SSD 按需加载（`PolyStrata`） | 预算账单显示整卡显存或统一内存即将撞线（触发 OOM、共享显存或 Swap 悬崖） |

---

## 2. 分负载诊断表

| 负载类型 | 核心受限因子 | 典型症状（InferYard 指标） | 首选排查与杠杆 |
|---|---|---|---|
| **单流解码（`np=1`）** | 显存/内存带宽（搬运激活权重 + KV 缓存） | `decode_tokens_per_second` 远低于理论带宽上界（`有效带宽 / 单步读取字节`） | 1. 核查是否溢出到共享显存或 Swap、是否热降频<br>2. 确认全显存运行（`-ngl`）与 `-fa on`<br>3. 对比更优引擎家族<br>4. 评估推测解码（先套盈亏公式） |
| **并发解码（多路并发）** | 带宽逐步转向算力 + KV 缓存总容量线性膨胀 | 总吞吐随并发上升停滞、单路 `p95` 飙升或新请求排队/OOM | 1. 按并发数 `conc` 重算 KV 缓存预算<br>2. 调整 `-np` / `--max-num-seqs` 找吞吐与 `p95` 甜点<br>3. 关注批变宽后推测解码校验效率 `TE` 下降，必要时关闭 |
| **预填充 & TTFT（长提示词）** | 矩阵计算算力（compute-bound）与注意力二次复杂度 | `zh-context-speed` 中 **预填充速度** 低、**输入耗时** 与 `TTFT` 长 | 1. 确认 `-fa on`<br>2. 扫 `-b` / `-ub` 或 prefill chunk（平衡算力利用率与 workspace 峰值）<br>3. 核查 KV 缓存量化反量化是否拖慢长文预填充<br>4. 多轮重复前缀走探索轨测前缀缓存 |
| **内存墙容量悬崖** | 物理专用显存上限（独显）或可用统一内存 / Wired 上限（Mac） | 启动 OOM、长文半途崩溃、或速度突发断崖暴跌（掉入共享显存 / macOS Swap） | 1. 立即填 [templates.md](templates.md) 显存/内存预算账单<br>2. 先回收隐形浪费（如 `llama.cpp` 禁用 `-lzm off`、缩 `-b`/`chunk` 降 workspace）<br>3. 再按需启用 KV 缓存量化（`lossy`）或 L3 分层 |

---

## 3. 精确显存 / 内存预算拆项公式

开工调优或扩上下文前，先用 `推算` 账单确认安全余量，避免盲跑撞墙：

```text
总峰值占用 = 常驻权重 + KV 缓存 + workspace + 运行时开销 + 桌面/系统余量
```

### 3.1 各分项拆解

1. **常驻权重**：约等于模型文件体积（全显存运行时全量驻卡；若挂载独立草稿模型或 `MTP` 辅助头如 `mtp-*.gguf`，须一并计入；`Qwen4` 开启 `-lzm auto` 时 PLE 词表按需懒加载，切勿误设 `-lzm off` 徒增数 GiB）。
2. **KV 缓存精确公式**：

```text
KV_bytes = 2 × L_attn × n_kv_heads × head_dim × bytes_per_elem × (1 + scale_overhead) × ctx × conc
```

| 符号 | 含义与取值说明 |
|---|---|
| `2` | Key 与 Value 两份缓存 |
| `L_attn` | 实际使用标准注意力的层数：**传统注意力模型**等于总层数；**混合注意力模型**（如 `Qwen3.5/3.6/3.8`）仅计标准注意力层（线性注意力/状态空间层状态按固定常数项另计，不随 `ctx` 线性膨胀） |
| `n_kv_heads` | GQA/MQA 的 KV 头数（注意不是 Q 头数） |
| `head_dim` | 单头维度（通常 `64` / `128` / `256`） |
| `bytes_per_elem` | 元素字节数：`f16`/`bf16` = `2`，`q8_0`/`fp8`/`INT8` = `1`，`q4_0` = `0.5` |
| `scale_overhead` | 量化块缩放/零点元数据比例：`f16` 为 `0`；`q8_0` 约 `0.06–0.13`；`q4_0` 约 `0.13–0.25`（随 block/group size 变化，越小分组开销越高） |
| `ctx` | 上下文长度（`context_sizes`，单位 `token`） |
| `conc` | 并发序列/槽位数（`-np` / `--max-num-seqs`） |

3. **`workspace`（临时计算缓冲）**：随 prefill `chunk` / `-b` / `-ub`、隐藏维度与长上下文注意力中间激活增长。长文（`64K+`）或超大 batch 下，瞬时 `workspace` 可达 `1–4+ GiB`，往往是“静态看着装得下、一跑预填充就 OOM”的元凶。
4. **运行时开销**：CUDA/Metal 上下文、算子图与内核池、推理进程宿主开销（通常预留 `0.8–2.0 GiB`）。
5. **桌面 / 系统余量**：图形桌面合成器、浏览器/终端与 OS 缓冲。独显带显示器通常留 `0.8–1.5 GiB`（无头计算卡可降至 `0.3–0.5 GiB`）；Apple Silicon 统一内存必须为 macOS 内核与界面留足安全边界，绝不逼近压缩与 Swap 阈值。

### 3.2 双口径峰值区分（严禁混用）

| 观测口径 | InferYard / 系统来源 | 包含范围 | 用途 |
|---|---|---|---|
| **整卡显存峰值**（Whole-GPU VRAM） | `nvidia-smi --query-gpu=memory.used` | 服务进程 + 桌面合成器 + 驱动保留 + 其他 CUDA 进程 | **容量安全红线**：判断是否会撞卡触发共享显存借用或 OOM |
| **服务 / 进程显存峰值**（Service VRAM） | `studio.json` 的 `sampled_peak_gpu_memory_bytes`（源自 `nvidia-smi:query-compute-apps:used_memory`） | 仅目标推理服务进程 | **净增减归因**：精确比较参数变更给服务进程省了/涨了多少 `GiB` |
| **进程内存峰值**（Process RSS） | `matrix-summary.json` 的 `peak_rss_bytes` / `studio.json` 的 `sampled_peak_rss_bytes` | 推理服务进程常驻物理内存（不含 macOS 部分内核态 Metal 缓冲） | CPU/混合运行与横向对照；在 macOS 上**必须并看系统可用内存、内存压力与 Swap**，不可只看 RSS 判安全 |

---

## 4. Windows / Linux 独显小卡跑大 MoE 杠杆

当混合专家模型（`MoE`）总权重超出独显专用显存（例如 16–24 GB 独显跑 `35B-A3B` 或更大 MoE）时，核心矛盾是**尽量少走主机内存与 PCIe、尽量多保显存给热权重与 KV**：

1. **先缩 `chunk` / `-b`（与 `-ub`）释放 `workspace`**：
   - 把过大的 prefill batch/chunk 适当收紧（例如从 `2048/4096` 试探回收到 `512/1024`），直接削减瞬时 `workspace` 峰值 `1–3 GiB`；
   - 将释放出的宝贵专用显存回拨给更多 GPU 层（提高 `-ngl`）或热点专家缓存（如 `NInfer` 分层策略），通常带来的解码收益远大于 prefill 批略小的一点耗时损失。
2. **CPU+GPU 混合运行的线程数（`-t`）甜蜜点**：
   - CPU 负责计算落在系统内存的专家层时，瓶颈迅速落到**主机内存通道带宽**，而非线程越多越快；
   - 线程甜蜜点通常在**物理性能核数（P-cores）附近或略低**；拉满超线程/能效核或跨 NUMA 节点会导致内存控制器争抢、L3 缓存抖动与功耗墙降频，实测解码速度反降。调 `-t` 必须按物理核梯度单变量扫描（如 `P/2 → 0.75P → P`）。
3. **算清 PCIe / 主机分层带宽账**：
   - 典型量级对照：中高端独显专用显存 `500–1,800 GB/s` ≫ 双通道 DDR5 主机内存 `60–90 GB/s` ≈ PCIe 4.0/5.0 x16 单向 `25–55 GB/s`。
   - **放置优先级**：① 共享注意力层 + KV 缓存 + 共享专家（每 token 必用）优先锁进专用显存；② 高频热专家尽量常驻显存；③ 仅将低频冷专家留在主机内存按需计算或回传。
   - **低内存 Windows 主机治理**：物理内存紧迫时按需开启 `llama-cpp --no-mmap`，避免操作系统内存映射引发页面文件剧烈换页。

---

## 5. Apple Silicon 统一内存专项对照

Apple Silicon 架构下 CPU 与 GPU 直连同一物理内存池，不存在独立显存与 PCIe 边界，切勿照搬独显调优直觉：

| 维度 | 独显（Windows / Linux） | Apple Silicon（macOS 统一内存） |
|---|---|---|
| **第一容量风险** | 撞满专用显存 → 触发驱动借用共享显存或直接 OOM | 撞上可用统一内存 / GPU Wired 上限 → 触发 **macOS 内存压缩与 SSD Swap 悬崖**，解码速瞬间暴跌 |
| **工作区留白** | 紧盯 `workspace` 与桌面 `0.8–1.5 GiB` 余量 | 必须为 **Metal 临时计算缓冲区 + macOS 内核/窗口合成** 留足余量；`vllm-metal` 默认 `--gpu-memory-utilization 0.40` 偏保守可逐步上调，但不可贴顶；仅超大模型必要时临时调 `sudo sysctl iogpu.wired_limit_mb=<MB>`，且**测后必归 `0`** |
| **热稳定与漂移** | 独显风扇稳态较快，但小机箱仍需防功耗/温度墙 | **持续满载热降频**风险高（尤其长文或连跑多轮 `zh-core`）；必须用同会话 ABBA 交错 + `p10` 漂移判稳 |
| **冷专家分层策略** | CPU+GPU 混合运行可把冷专家留在主机内存，换取装下大模型 | **反模式，禁止照搬**：同一物理内存池上让 CPU 算冷专家不省总内存，反失 GPU 带宽与算力；内存不足时应优先换更低权重精度、清掉多余常驻项（如保持 `-lzm auto`）或在 `lossy` 轨道评估 KV 缓存量化 |
| **内存观测要点** | 同看整卡显存峰值 + `sampled_peak_gpu_memory_bytes` | `peak_rss_bytes` 未必涵盖全部内核态 Metal 分配，必须并看系统可用内存与 Swap 增量 |
