# Windows 8GB 独立显卡笔记本本地推理测评报告

- **测试硬件**：Intel Core i9-12900HX · NVIDIA GeForce RTX 4060 Laptop（8 GB 专用显存）· 16 GB DDR5 系统内存
- **测试基准**：`zh-core` `v3.1.0`（120 题）· 评分器 `phase2.v3`（2026-12-08 批测，思考模式关闭 `reasoning_mode=off`）
- **术语标准**：参见 [InferYard 中英对照术语表](glossary.md)

> [!NOTE]
> 本批 Windows CUDA 测评关闭了思考模式。以下数据仅作历史存档。模型和引擎推荐只采用明确开启思考的测评，当前这些组合仍待补测。

---

## 一、`zh-core` `v3.1.0` 历史记录

固定思考模式关闭（`reasoning_mode=off`），基于官方 `llama.cpp b10743 CUDA`（`-fa on -ctk q8_0 -ctv q8_0 --no-mmap`，全部验证 `backend=cuda`）：

| 模型 | 推理引擎与参数 | 上下文长度 | `zh-core` 得分 | 六类分项得分 *(指令/提取/问答/数学/分类/结构化)* | 解码速度 (`tok/s`) | 输出吞吐 (`tok/s`) | 进程内存 |
| :--- | :--- | :---: | :---: | :---: | :---: | :---: | :---: |
| **`Qwen3-14B-Q4_K_M`** *(CPU+GPU 混合)* | 官方 `llama.cpp` (`-ngl auto`) | `4K` | **74/120** (61.7%) | `12/14/15/3/17/13` | `8.01` | `6.94` | `5.95 GiB` |
| **`Qwen3-8B-Q4_K_M`** *(CUDA `-ngl 99`)* | 官方 `llama.cpp` (`-ngl 99`) | `8K` | **67/120** (55.8%) | `12/14/13/0/17/11` | **`48.96`** | `42.30` | `2.99 GiB` |
| **`LFM2-8B-A1B-UD-Q4_K_XL`** *(`MoE`, CUDA `-ngl 99`)* | 官方 `llama.cpp` (`-ngl 99`) | `8K` | **48/120** (40.0%) | `8/10/11/0/11/8` | **`191.26`** | `137.03` | `0.96 GiB` |

---

## 二、阻塞与待补测说明

- **内存安全门槛中止**：`Qwen3.5-9B-UD-Q4_K_XL` 与 `Qwen3.5-4B-Q4_K_M` 在 16 GB 系统内存桌面负载下运行途中触发 `1.0 GiB` 可用内存安全门槛（`memory_safety_budget_reached`）中止，需清理桌面后台内存后补测。
- **工具链说明**：
  - `NInfer 0.19.1`（`Qwen3.5-4B-MTP`）在 `0.0.44` `matrix` 链路仍触发 `unsupported_platform`；
  - `0.0.44` 已修复此前 `0.0.43` 的 CUDA 后端误记问题，本次三条通过记录在 `studio.json` 中均正确归属 `backend=cuda`。
- **目录证据同步**：`model-qwen3-14b-q4km`、`model-qwen3-8b-q4km` 与 `model-lfm2-8b-a1b-ud-q4kxl` 的 `zh-core` `v3.1.0` CUDA 实测证据已写入 `models/evidence/*.json`。同期跨端实测参见 [macOS 64GB 统一内存本地推理测评报告](macos-batch-report.md) 与 [Linux 39GB 系统内存纯 CPU 本地推理测评报告](linux-batch-report.md)。
