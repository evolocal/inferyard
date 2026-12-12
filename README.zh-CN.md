<p align="left">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/logo-mark-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="assets/logo-mark-light.svg">
    <img src="assets/logo-mark-light.svg" alt="InferYard logo" width="64" height="64">
  </picture>
</p>

# InferYard

[![Listed on Awesome MyGo](https://awesomemygo.dev/badge.svg)](https://awesomemygo.dev/apps/inferyard-studio)

[English](README.md) | 中文

**在自己的硬件上测本地大模型：结果可复现、资源曲线实时可见、每份原始证据都留得住。**

> [!WARNING]
> 本项目目前还在高速迭代中，每个版本都可能有破坏性更新。

公开榜单只能反映模型在别人集群上的表现，说明不了某款量化模型在你手头的电脑和推理引擎上到底答得准不准、跑得快不快、占用多少内存。InferYard 全栈交付 **100% 纯 Go（`CGO_ENABLED=0`）** 原生二进制——涵盖 **InferYard Studio** 原生桌面应用、`inferyard` 独立 CLI 与 `inferyardd` 远端代理服务，控制面与测评执行零 Python / `uv` 依赖（仅按需安装 `mlx-lm`、`oMLX`、`vLLM` 等受管 Python 引擎时才会使用 `uv`）。用人工审核并冻结的中文测评题集和长上下文速度测试跑本地服务，实时记录 CPU、内存和可用温度曲线，把每道题的答案、耗时和硬件口径完整留在本地磁盘，生成清晰直观的原生报告——默认保存在本机，不用模型当裁判，也不用单一总分掩盖真实取舍。

## 项目核心能力

- **结果可复现，不靠模型当裁判。** 用冻结且经过人工审核的测评题集测试本地模型，按各题适用的固定规则评分，避免裁判模型波动带来的不确定性。
- **不做虚假“总分”，直面真实取舍。** 质量、请求耗时、输出吞吐以及 CPU、内存和可用温度采集分维度独立呈现；无法测量的指标保持为 `null` 并标明原因，绝不补 `0`。
- **完整保留原始证据。** 逐题答案、执行元数据与资源采样均落盘封存，服务关闭后依然可以离线复核，并投影出供 Studio 展示的 `studio.json` 报告。
- **原生桌面工作台。** [InferYard Studio](studio/README.md) 基于纯 Go 与 MyGo 构建原生桌面界面，涵盖以下能力：
  - **多语言界面与桌面体验：** 内置英文与简体中文（支持跟随系统与免重启即时切换）、浅色 / 深色 / 跟随系统主题、5 套强调色与 5 档字号、带状态提示的系统托盘（支持快捷管理与最小化到托盘）、可配置的默认模型下载源（ModelScope / Hugging Face）与 HTTP(S) 下载代理，以及自动检查 GitHub Releases 更新与 SHA-256 校验自更新。
  - **硬件感知下载与资产管理：** 按硬件条件提供首装推荐（覆盖 Apple Silicon、NVIDIA CUDA、AMD ROCm、纯 CPU 及 CPU 与 GPU 混合运行，展示推荐参数，有开启思考的实测记录时显示 `zh-core` 得分与速度，支持 `mlx-lm`、`oMLX`、`vllm-metal`、`llama.cpp`、`NInfer` 与 `PolyStrata`）、一键引擎安装升级、统一区分「受管」与「已关联」并支持安全卸载、Hugging Face / ModelScope 镜像、自定义 URL 解析（`model resolve`）、多分片 GGUF / `.ninfer` 容器 / `PolyStrata 模型包` / 目录模型与多根目录管理。
  - **测评编排与实时监控：** 进程内直接运行纯 Go 测评核心（启动 Studio 与执行测评零 Python / `uv` 依赖），支持常规测评题集、「长上下文速度」（64K / 128K / 256K）与「最佳配置」（「选组合」与「调参数」，开启思考后按速度下限和答题质量推荐配置，支持开跑前兼容性与内存过滤、中断继续、「硬件已变化」标记、「优选批次」直达与一键存为预设）、实时「资源曲线」、应用内与系统通知以及可检索报告浏览。
  - **多机远端管理、双工作区与本地映射端口：** 通过局域网免 IP 配对（`inferyardd node join <配对码>`，内置 Ed25519 mTLS 1.3 Hub）或单行初始化命令接入 Windows / Linux / macOS 远端机器，支持在线延迟探测、离线快照、用户态自启与远端代理服务（`inferyardd`）一键升级。本机与远端共享「推理」（总览 / 对话 / 服务 / 模型 / 引擎，支持按机设置下载目录与 `127.0.0.1:1800x/v1` 本地映射端口）⇄「测评」（测评 / 报告，支持 v3 `studio.json` 自动同步、跨机对比与 2× Retina PNG 测评图导出）双工作区。
  - **内置本地 MCP 服务与 stdio 桥接：** 本机 `127.0.0.1` Streamable HTTP MCP 服务（附 `0600` `mcp-endpoint.json` 与单次启动随机 Bearer 凭据）及 `inferyard-studio mcp` stdio 桥接，共享运行中的 `core.Service` 实例，破坏性操作须显式 `confirm: true`；详见 [Studio 本地 MCP 服务说明](studio/README.md#local-mcp-server)。
- **独立纯 Go CLI（`inferyard`）与远端代理服务（`inferyardd`）。** 面向 5 个目标平台（`darwin-arm64`、`darwin-amd64`、`linux-amd64`、`linux-arm64`、`windows-amd64.exe`）提供静态编译单文件二进制与 `SHA256SUMS` 校验，零 Python / `uv` 依赖，在终端直接完成设备检查、主机测评锁、冻结执行、原始证据封存、离线核验、矩阵测评与 `studio.json` 报告生成。

## 开始使用

### 桌面测评（InferYard Studio）

打开「模型 → 推荐」，查看当前机器的推荐组合、预计内存占用和下一步操作。在「已安装」中，点击「比较引擎」查看本机测速或切换引擎，再确认启动。在「引擎」页面，点击引擎组或具体版本旁的「支持的模型」，即可查看该引擎的推荐模型并搜索兼容的下载项。

InferYard 会先检查各个模型版本和引擎能否在当前内存预算内启动。**推荐只采用明确开启思考的实测成绩。** 没有对应成绩时，模型标为「待测」，仍可按硬件条件推荐。默认优先选答对至少一半题目、速度达到 20 tok/s 的组合。与达标组合中的最高分相差两题以内时，先比较相同条件下的速度，速度相同时选内存占用更小的组合。详见[推荐规则](studio/README.md#match-models-and-engines)。

从 [Releases](https://github.com/sunny0826/inferyard/releases/latest) 下载对应平台的 Studio 安装包（macOS `.dmg`、Windows `.exe` 安装器或 Linux `.tar.gz`）。在 macOS 上打开 `.dmg` 并将 `InferYard Studio.app` 拖入 `Applications` 后，由于当前安装包未签名，首次启动前需在终端执行以下命令清除隔离属性：

```sh
xattr -dr com.apple.quarantine /Applications/InferYard\ Studio.app
```

启动 Studio 后，顶部非阻塞状态条会自动初始化工作区目录并执行设备检查，支持随时取消、重试或就地调整目录、下载源与代理——启动与常规测评零 Python / `uv` 依赖（仅按需安装 `mlx-lm`、`oMLX`、`vLLM` 等受管 Python 引擎时才会使用 `uv`）。详见 [Studio 首次使用说明](studio/README.md#pages-and-first-launch)。

### 终端测评（`inferyard` 独立 CLI）

安装纯 Go 独立 `inferyard` 二进制（零 Python / `uv` 依赖）：

- **一键安装脚本**（自动下载对应平台二进制并执行 `SHA256SUMS` 校验）：

  ```sh
  # macOS (arm64 / amd64) 与 Linux (amd64 / arm64)
  curl -fsSL https://raw.githubusercontent.com/sunny0826/inferyard/main/scripts/install.sh | sh

  # 指定版本或自定义安装目录：
  curl -fsSL https://raw.githubusercontent.com/sunny0826/inferyard/main/scripts/install.sh | sh -s -- --version 0.0.49 --dir "$HOME/.local/bin"
  ```

  ```powershell
  # Windows x64 (PowerShell 5.1+ / pwsh)
  irm https://raw.githubusercontent.com/sunny0826/inferyard/main/scripts/install.ps1 | iex
  ```

- **GitHub Releases 直接下载并校验哈希：** 从 [GitHub Releases](https://github.com/sunny0826/inferyard/releases/latest) 下载 5 个目标平台之一的 `inferyard-v<版本>-<系统>-<架构>`（Windows 为 `.exe`）及 `SHA256SUMS`，用 `sha256sum -c` / `shasum -a 256 -c`（或 PowerShell `Get-FileHash -Algorithm SHA256`）校验后赋予可执行权限并加入 `PATH`。
- **从源码编译**（需要 Go `1.27+`）：

  ```sh
  git clone https://github.com/sunny0826/inferyard.git && cd inferyard
  CGO_ENABLED=0 go build -o inferyard ./cmd/inferyard   # 或：CGO_ENABLED=0 go install ./cmd/inferyard
  ```

- **包管理器分发渠道：** Homebrew、Scoop 与 WinGet 渠道复用同一套 GitHub Releases 校验产物（当前可直接使用上方安装脚本或 Releases 二进制）。

安装完成后可快速检查：

```sh
inferyard --version
inferyard init --out ./ws
inferyard --help
```

## 现有测评题集

| 测评题集 | 内容 |
| --- | --- |
| `zh-core` | 120 道中文题：指令遵循、信息提取、知识问答、数学计算、文本分类与结构化输出，各 20 道 |
| `zh-svg-pelican` | 1 道动画 SVG 绘图题，原始证据保留生成内容，Studio 报告页直接展示动图预览，不评质量分 |
| `zh-smoke` | 24 道题（覆盖全部 6 类质量题，每类 4 道），用于快速检查 |
| `zh-context-speed` | 3 段固定提示词，分别对应 64K / 128K / 256K 上下文长度，测量长上下文预填充速度与解码速度，不评质量分 |

常规测评默认运行 `zh-core`（`zh-svg-pelican` 为可选视觉题，可手动勾选或单独运行）。每个测评题集发布前都经过人工审核，详见[测评题集说明](benchmarks/README.md)。

## 支持平台

| 平台 | Studio 界面后端 | 测评与采集范围 |
| --- | --- | --- |
| macOS（Apple Silicon，12+） | Metal | 单次与批量运行、PolyStrata / Strata（Metal）与 `llama.cpp` / `mlx-lm` / `oMLX` / `vllm-metal`、CPU/进程内存/换页及 AppleSMC 温度采集 |
| Windows x64（10/11） | Direct3D 11（支持 WARP 回退） | PolyStrata / Strata（CUDA/HIP）、`llama.cpp` 与 `NInfer` 串行文本运行、原生进程身份与内存采集 |
| Linux x64 | GTK 3 与 OpenGL（支持 CPU 渲染回退） | 单次与批量运行、PolyStrata / Strata（CUDA/HIP）与 `llama.cpp` / `vLLM`、CPU/内存采集 |

表中列出实现范围。自动化原生桌面 UI 验收目前运行在 macOS（Apple Silicon）上，Windows 与 Linux 的原生窗口交互暂未纳入自动化 UI 测试覆盖。

## 设计原则与边界

- **本地优先，按需分享。** 模型、运行记录与报告默认均保存在本机磁盘。在报告中选择[导出测评图](studio/README.md#export-a-benchmark-image)，可放大预览、隐藏硬件信息，复制图片或将 PNG 保存到本机。使用 GitHub 登录后，在测评完成页、**运行历史**详情或报告详情点击**推送到社区**，即可分享一条已封存的测评摘要到社区榜单。默认署名，可在推送前切换为匿名。批量报告只推送当前选中的运行。CLI 也可使用 `inferyard auth login` 和 `inferyard submit --run <run-dir>`。
- **受控的服务所有权。** Studio 仅启动并停止自己启动的本机模型服务（从不自动重启），也支持在 PID 与启动时间核验后连接你手动启动的本机服务。
- **明确的边界。** InferYard 不用模型当裁判，不把质量、速度和内存合成单一排名，不做云端集群编排，也不测试图像或音频模型。

## 文档

| 主题 | 链接 |
| --- | --- |
| 下载 Studio 与 CLI 二进制 | [GitHub Releases](https://github.com/sunny0826/inferyard/releases/latest) |
| Studio 各页面说明、多语言与构建方式 | [Studio 说明](studio/README.md) |
| CLI 安装脚本（macOS/Linux 与 Windows） | [install.sh](scripts/install.sh) / [install.ps1](scripts/install.ps1) |
| 冻结测评题集说明 | [测评题集说明](benchmarks/README.md) |
| 全仓中英对照术语表 | [术语表](report/glossary.md) |
| 本地源码开发与调试命令 | [本地开发命令](tools/README.md) |
| 参与贡献 | [CONTRIBUTING.md](CONTRIBUTING.md) |
| 版本变更记录 | [变更记录](CHANGELOG.md) |

## 致谢

感谢以下项目：

- [PolyStrata](https://github.com/simplexai-labs/PolyStrata)
- [Strata](https://github.com/Niko1221/Strata)
- [llama.cpp](https://github.com/ggml-org/llama.cpp) / [PrismML-Eng/llama.cpp](https://github.com/PrismML-Eng/llama.cpp)
- [mlx-lm](https://github.com/ml-explore/mlx-lm)
- [oMLX](https://github.com/jundot/omlx)
- [vLLM](https://github.com/vllm-project/vllm) / [vllm-metal](https://github.com/vllm-project/vllm-metal)
- [KVMem / NInfer](https://github.com/kvmem/kvmem)
- [MyGo](https://github.com/egoist/mygo) / [onevra](https://github.com/oneo-me/onevra)
- [Dots Engine](https://dotsengine.dev)

## 许可证

[MIT](LICENSE) — 其中 `studio/internal/dots` 移植自 [Dots Engine](https://dotsengine.dev/license)，适用 [MIT + Commons Clause](studio/internal/dots/LICENSE) 条款。
