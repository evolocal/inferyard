# Hardware-Tier Matrix Guide

本参考用于按目标节点的硬件档位设计 `matrix_plan` 的预检阈值、分组策略与常见参数组合，具体数值需按实际测试机的可用内存/显存填写。

## 预检门禁建议

| 硬件档位 | 平台示例 | 建议 `preflight` 配置 |
| --- | --- | --- |
| 独显节点 | Windows / Linux (CUDA / ROCm) | 配置 `min_free_vram_gib`（留出桌面/驱动余量）与 `min_available_ram_gib`；确保 HostLock `dirty=false` |
| Apple Silicon 统一内存节点 | macOS | 按分组设置 `min_available_ram_gib`（常规组与超大模型组可分设不同阈值）；确保 HostLock `dirty=false` |
| 大内存 / CPU 节点 | Linux / Windows / macOS | 按最大模型峰值估算配置 `min_available_ram_gib`；确保 HostLock `dirty=false` |

## 典型分轨规划

| 场景分轨 | 适用硬件 | 常用引擎组合 | 典型参数与上下文 | 速度下限参考 |
| --- | --- | --- | --- | --- |
| 全显存常规档 | 独显节点（权重 + KV 可全入显存） | `llama-cpp`（CUDA / ROCm）/ `vllm` / `polystrata` | 8K 起步，可对比 baseline 与 `-fa on -ctk q8_0 -ctv q8_0`；R2 按需扩展 16K/32K | 按场景设 `min_speed_tps`（如 20+ tok/s） |
| 显存+内存混合档 | 独显节点（大模型部分卸载） | `llama-cpp`（`-ngl auto`） | 4K 起步；低内存宿主机加 `--no-mmap` 避免抖动 | 如 10+ tok/s |
| 统一内存常规档 | Apple Silicon macOS | `mlx-lm` / `vllm-metal` / `llama-cpp`（Metal） | 8K 起步，第 1 轮 Promote K=2；R2 扩展 16K/32K/64K 与 KV 变体 | 如 6+ tok/s |
| 统一内存超大模型档 | 大内存 Apple Silicon macOS | `mlx-lm` / `llama-cpp`（Metal） / `polystrata` | 若触及默认 wired 内存上限，测前按需调高 `iogpu.wired_limit_mb`，测后必须归 `0` | 按模型量级设定或留空 |
| 纯 CPU / 混合卸载档 | Linux / Windows 节点 | `llama-cpp`（CPU 或 `-ngl auto`） | 4K/8K 起步，Promote K=2 后再做长上下文或 KV 对比 | 按硬件吞吐设定 |

## 统一口径

- 题集：`zh-smoke`（24 题）作为计划里的 `smoke` 门禁，`zh-core`（120 题）作为主 `suite`；默认 `reasoning_mode=on`。
- 门禁写进计划的 `preflight`（全局值，组内可覆盖），不同内存需求可分为多个 group 分别配置阈值。
- 「速度下限」对应组内的 `min_speed_tps`，仅标记 `below_speed_floor`，不中断批测。
- 「Promote K=2 / Round 2」由协调端按第 1 轮 summary 生成新计划，规则见 `SKILL.md`。
- `-ngl auto`、`--no-mmap`、FA、KV 参数统一写进 `variants[].args`。
- verify 和 `studio.json` 由 `matrix run` 自动完成；速度口径以每个 trial 的 `speed_metric` 为准。

## 平台注意事项

- 通用：新装引擎统一走 `inferyard engine prepare`（二进制，写 `.inferyard-managed-engine.json`）、`inferyard engine prepare-venv`（`mlx-lm` / `vllm`，写 `.inferyard-managed-engine.json`）或 `inferyard engine prepare-polystrata`（写 `.inferyard-runtime.json` 与 `installation.json`）；装完用 `inferyard assets scan --engine-root ... --include-engine-meta` 核验纳管状态。
- Windows：覆盖安装二进制前先停止相关 `inferyard.exe` / `llama-server.exe`（避免文件锁）；低内存宿主机优先评估 `--no-mmap`。
- macOS：若临时调整过 `iogpu.wired_limit_mb`，测后必须恢复 `0`。
- 模型下载：有已核验镜像时优先使用镜像源并固定 commit，支持 `--resume` 断点续传；备货完成后运行 `inferyard assets scan` 确认路径。
