# Windows 8GB 独立显卡笔记本本地推理测评报告

- **测试硬件**：Intel Core i9-12900HX · NVIDIA GeForce RTX 4060 Laptop（8 GB 专用显存）· 16 GB DDR5 系统内存
- **测试基准**：`zh-core` `v3.1.0`（120 题）、`zh-svg-pelican` `v1.0.0`（1 题）与 `zh-os-ops` `v1.0.0`（30 题）· 评分器 `phase2.v3`（2026-12-19 开启思考模式 `reasoning_mode=on` 实测 `Loyal-6GB` 为上下文长度 `16K`；2026-12-13 `Qwen4` 思考模式受阻组为上下文长度 `4K`；2026-12-08 历史 3 组为关闭思考模式 `reasoning_mode=off`）
- **术语标准**：参见 [InferYard 中英对照术语表](glossary.md)

> [!NOTE]
> 模型和引擎推荐只采用明确开启思考的测评。当前 Windows CUDA 仅完成 1 组非目录变体（需补丁编译的 `Loyal-6GB`）的开启思考全量实测；2026-12-08 关闭思考的 3 组历史数据仅作存档，其余在册模型组合仍待补测。

---

## 一、思考模式开启（`reasoning_mode=on`）实测结果（2026-12-19）

固定开启思考模式（`reasoning_mode=on`）、上下文长度 `16K`，基于自编补丁版 `llama.cpp 1f1e6cb26` CUDA（`sm_89`，应用 `LoyalAI/loyal-6gb` 仓内置 `runtime/llama-cpp-explicit-post.patch`，启动参数 `-ngl 99 -fa on -ctk q8_0 -ctv q8_0 --load-mode none --cache-ram 0 -np 1 --reasoning-format deepseek --temp 1.0 --top-p 0.95 --top-k 20 --min-p 0 --presence-penalty 1.5`，全部验证 `backend=cuda`）：

### 1. `zh-core` `v3.1.0`（120 题）

| 模型 | 推理引擎与参数 | 上下文长度 | `zh-core` 得分 | 六类分项得分 *(指令/提取/问答/数学/分类/结构化)* | 解码速度 (`tok/s`) | 输出吞吐 (`tok/s`) | 中位请求耗时 | 进程内存 |
| :--- | :--- | :---: | :---: | :---: | :---: | :---: | :---: | :---: |
| **`Loyal-6GB`** *(`27B Ternary TQ1_0`，`LoyalAI`)* | 定制 `llama.cpp 1f1e6cb26` *(CUDA `-ngl 99`，`q8_0` KV 缓存)* | `16K` | **109/120** (90.8%) | `16/`**`20`**`/19/15/19/`**`20`** | `21.05` | `19.94` | `14066 ms` | `1.48 GiB` |

### 2. 跨平台系统操作测评（`zh-os-ops` `v1.0.0`，30 题）

| 模型 | 推理引擎与参数 | 上下文长度 | `zh-os-ops` 得分 | 三端分项 *(macOS/Linux/Windows)* | 解码速度 (`tok/s`) | 输出吞吐 (`tok/s`) | 中位请求耗时 | 进程内存 |
| :--- | :--- | :---: | :---: | :---: | :---: | :---: | :---: | :---: |
| **`Loyal-6GB`** *(`27B Ternary TQ1_0`，`LoyalAI`)* | 定制 `llama.cpp 1f1e6cb26` *(CUDA `-ngl 99`，`q8_0` KV 缓存)* | `16K` | **20/30** (66.7%) | `6/8/6` | `20.73` | `19.26` | `195090 ms` | `4.95 GiB` |

### 3. 实测说明与边界记录

- **仅记报告、暂不入目录**：`LoyalAI/loyal-6gb`（`loyal-6gb.gguf`，27B 三值 `TQ1_0`、`5.74 GiB`）以旋转基存储三值权重，需基于 `llama.cpp` `1f1e6cb26` 应用模型仓内置 `runtime/llama-cpp-explicit-post.patch` 补丁编译方可加载，标准托管 `llama.cpp` 暂无法直接运行。
- **全显存运行边界与内存安全调优**：RTX 4060 8 GB 专用显存全显存运行（66/66 层）并启用 `q8_0` KV 缓存与 Flash Attention 时，实测最大稳定上下文长度为 `16K`（加载后显存占用约 `7.4–7.6 GiB`；`20K` 虽可加载但生成退化至 `0.48 tok/s` 并超时）。在 16 GB 系统内存环境下须显式附加 `--load-mode none --cache-ram 0 -np 1` 关闭默认文件内存映射与提示词缓存并固定单并发槽位，否则默认 `mmap` 与提示词缓存会在第 2 题令系统可用内存跌破 `1.0 GiB` 安全门槛（`memory_safety_budget_reached`）；调整后三套全程系统可用内存保持在 `2.68–6.69 GiB`。
- **思考输出截断与 `zh-svg-pelican`**：`zh-core` 未通过的 11 题中有 7 题（`instruction-17/18/19/20`、`qa-20`、`math-18/20`）因思考篇幅触及 `4096` `token` 输出上限返回空正文；同期加测的 `zh-svg-pelican` `v1.0.0` 完成执行（耗时 `804.6 s`、解码速度 `20.08 tok/s`、输出吞吐 `20.04 tok/s`、进程内存 `1.47 GiB`），但深度思考耗尽 `16K` 上下文长度返回空响应，未产出有效 SVG。
- **跨端对照**：相比同模型在 macOS 64 GB 统一内存上因缺少 Metal `TQ1_0` 算子被迫纯 CPU 12 线程运行（`zh-core` `103/120`、`13.65 tok/s`，`zh-os-ops` 第 5 题超时中断），Windows RTX 4060 8 GB 依托补丁内置的 CUDA `TQ1_0` 算子全显存完成 `zh-core` 与 `zh-os-ops` 全部题目，解码速度提升约 `54%`。

---

## 二、`zh-core` `v3.1.0` 历史记录（2026-12-08）

固定思考模式关闭（`reasoning_mode=off`），基于官方 `llama.cpp b10743 CUDA`（`-fa on -ctk q8_0 -ctv q8_0 --no-mmap`，全部验证 `backend=cuda`）：

| 模型 | 推理引擎与参数 | 上下文长度 | `zh-core` 得分 | 六类分项得分 *(指令/提取/问答/数学/分类/结构化)* | 解码速度 (`tok/s`) | 输出吞吐 (`tok/s`) | 进程内存 |
| :--- | :--- | :---: | :---: | :---: | :---: | :---: | :---: |
| **`Qwen3-14B-Q4_K_M`** *(CPU+GPU 混合)* | 官方 `llama.cpp` (`-ngl auto`) | `4K` | **74/120** (61.7%) | `12/14/15/3/17/13` | `8.01` | `6.94` | `5.95 GiB` |
| **`Qwen3-8B-Q4_K_M`** *(CUDA `-ngl 99`)* | 官方 `llama.cpp` (`-ngl 99`) | `8K` | **67/120** (55.8%) | `12/14/13/0/17/11` | **`48.96`** | `42.30` | `2.99 GiB` |
| **`LFM2-8B-A1B-UD-Q4_K_XL`** *(`MoE`, CUDA `-ngl 99`)* | 官方 `llama.cpp` (`-ngl 99`) | `8K` | **48/120** (40.0%) | `8/10/11/0/11/8` | **`191.26`** | `137.03` | `0.96 GiB` |

---

## 三、2026-12-13 `Qwen4` 思考模式开启实测与受阻记录

固定开启思考模式（`reasoning_mode=on`）、上下文长度 `4096`、`llama.cpp b12973 CUDA`（`-ngl auto`，保持默认 `mmap` 按需加载第 2 分片词表），测试 `zh-core` `v3.1.0` 与 `zh-svg-pelican` `v1.0.0`。3 组极低比特/剪枝候选均未产生有效得分（缺测保持 `—`，不纳入推荐目录）：

| 模型 | 下载体积 | `zh-core` 得分 | 速度 (`tok/s`) | 中止前观测进程内存 | 阻塞原因 |
| :--- | :---: | :---: | :---: | :---: | :--- |
| `Qwen4-29B-A3B-Pruned-IQ1_M` *(`barozp`，配 `--ple` `engram-Q2_0` + `--lazy-mode on`)* | `8.41 GiB` + `5.37 GiB` *(Engram)* | — | — | `6.96 GiB` *(非完整峰值)* | 仅下主体缺 `per_layer_token_embd.weight`；补齐 `Q2_0` Engram 后 `--ple` 与 CUDA 加载成功，但最低可用内存降至 `0.925 GiB`，触发 `1.0 GiB` 可用内存安全门槛（`memory_safety_budget_reached`）中止 |
| `Qwen4-35B-A3B-UD-IQ1_S` *(`Unsloth`)* | `19.81 GiB` *(2-shard)* | — | — | `6.39 GiB` *(非完整峰值)* | 触发 `1.0 GiB` 可用内存安全门槛（`memory_safety_budget_reached`）中止 |
| `Qwen4-35B-A3B-UD-IQ2_XXS` *(`Unsloth`)* | `21.79 GiB` *(2-shard)* | — | — | `6.92 GiB` *(非完整峰值)* | 触发 `1.0 GiB` 可用内存安全门槛（可用内存降至 `0.739 GiB`）中止 |

**结论**：在 16 GB 系统内存 + 8 GB 独显的 Windows 笔记本上，即便是剪枝 29B 1-bit 搭配最小 `Q2_0` 外置 Engram 并开启 `--ple`、`--lazy-mode on` 与 `mmap`，或 `Qwen4-35B-A3B` 最小的 `UD-IQ1_S`，仍无法在 `1.0 GiB` 内存安全预算内稳定跑通，需等待更小参数规模的 Qwen4 官方开源型号或升级至 ≥ 24–32 GB 系统内存。

---

## 四、历史阻塞与待补测说明

- **内存安全门槛中止**：`Qwen3.5-9B-UD-Q4_K_XL` 与 `Qwen3.5-4B-Q4_K_M` 在 16 GB 系统内存桌面负载下运行途中触发 `1.0 GiB` 可用内存安全门槛（`memory_safety_budget_reached`）中止，需清理桌面后台内存后补测。
- **工具链说明**：
  - `NInfer 0.19.1`（`Qwen3.5-4B-MTP`）在旧版 `matrix` 链路仍触发 `unsupported_platform`；
  - 历史三条通过记录在 `studio.json` 中均正确归属 `backend=cuda`。
- **目录证据同步**：`model-qwen3-14b-q4km`、`model-qwen3-8b-q4km` 与 `model-lfm2-8b-a1b-ud-q4kxl` 的 `zh-core` `v3.1.0` CUDA 实测证据已写入 `models/evidence/*.json`。同期跨端实测参见 [macOS 64GB 统一内存本地推理测评报告](macos-batch-report.md) 与 [Linux 39GB 系统内存纯 CPU 本地推理测评报告](linux-batch-report.md)。
