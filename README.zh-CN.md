<div align="center">
  <img src="assets/logo-icon.svg" alt="InferYard" width="112" height="112" />
  <h1>InferYard</h1>
  <p>
    <strong>看清本地大模型在你自己硬件上的真实表现。</strong><br/>
    运行模型、实测速度与质量，找出最适合当前设备的组合。
  </p>
  <p>
    <a href="https://github.com/evolocal/inferyard/releases/latest"><strong>下载 Studio</strong></a>
    &nbsp;·&nbsp;
    <a href="studio/README.md">Studio 说明</a>
    &nbsp;·&nbsp;
    <a href="benchmarks/README.md">测评题集</a>
    &nbsp;·&nbsp;
    <a href="README.md">English</a>
  </p>
  <p>
    <a href="https://awesomemygo.dev/apps/inferyard-studio"><img src="https://awesomemygo.dev/badge.svg" alt="Listed on Awesome MyGo" /></a>
  </p>
</div>

> [!WARNING]
> 项目处于高速迭代中，版本更新可能包含破坏性变更。

## 为什么选择 InferYard

- **知道你的电脑适合跑什么：** 按本机硬件自动推荐合适的模型与引擎，一键安装或升级引擎，直接从 Hugging Face / ModelScope 下载。
- **结果可信且可复现：** 基于人工审核的冻结测评题集按固定规则评分，不靠模型当裁判；质量、速度与实时资源曲线分维度呈现，原始答案完整留存本地可核验。
- **自动找出本机最佳组合：** 支持常规质量测评、**长上下文速度**（`64K`–`256K`）与 **最佳配置** 对比，帮你快速选出当前硬件下又快又准的配置。
- **本地运行与对话体验：** 并行运行本地 OpenAI 兼容模型服务，实时查看资源占用，并在内置对话中直接体验（支持 **思考模式**）。
- **轻量原生，开箱即用：** 原生桌面应用（[InferYard Studio](studio/README.md)）内置同版本 `inferyard` CLI，另提供面向服务器与 CI 的独立无头 CLI，无需先配 Python 环境即可上手。
- **多机统一管理与跨机对比：** 在同一工作台接入多台 macOS / Windows / Linux 机器，直接本地调用远端模型服务，并同屏对比不同硬件的实测表现。
- **一键分享与 MCP 自动化：** 一键导出[测评图](studio/README.md#export-a-benchmark-image)，按需将实测结果[推送到社区](studio/README.md#share-results-with-the-community)榜单，并通过内置 [本地 MCP 服务](studio/README.md#local-mcp-server) 让 AI 客户端直接调度。

## 快速开始

### 桌面端（InferYard Studio，内置同版本 CLI）

从 [GitHub Releases](https://github.com/evolocal/inferyard/releases/latest) 下载 macOS、Windows 或 Linux 安装包。Studio 安装包已内置同版本 `inferyard` CLI，并随 Studio 自更新自动同步，不会产生同机双版本：

- **Windows：** 安装器会自动将 `{app}\bin\inferyard.exe` 加入用户 `PATH`。
- **macOS 与 Linux：** 打开 **设置 → 通用 → 命令行工具（`inferyard`）** 一键接入 `~/.local/bin/inferyard` 并自动配置 shell `PATH`（支持自动检测与接管已有独立版）。

打开 **模型 → 推荐** 即可快速启动模型，或切换到 **测评** 运行测评题集。

### 无头服务器 / CI（独立 `inferyard` CLI）

仅在未安装 Studio 的服务器、CI 或纯终端环境使用：

```sh
# macOS 与 Linux（自动检测本机 Studio 避免双版本；支持 --link-studio / --force-standalone）
curl -fsSL https://updates.evolocal.ai/install.sh | sh
```

```powershell
# Windows x64（PowerShell；支持 -LinkStudio / -ForceStandalone）
irm https://updates.evolocal.ai/install.ps1 | iex
```

```sh
inferyard --version
inferyard doctor            # 检查当前生效 CLI、Studio 内置版与 PATH 多版本冲突
inferyard update            # 独立版自动更新（Studio 托管版由 Studio 统一更新）
inferyard init --out ./ws
inferyard --help

# 预览或清理工作区中间产物 / 已完成的矩阵测评原始产物
inferyard clean --workspace ./ws --dry-run
inferyard clean --workspace ./ws --scope all --yes
inferyard clean --matrix-dir ./mx-out --scope all --yes
inferyard matrix run --plan ./matrix-plan.json --out ./mx-out --prune-raw
```

`inferyard clean` 默认执行 `--scope intermediates`（仅清理临时配置、中间任务目录与已停止引擎日志，保留结果、测评报告、模型与引擎）；使用 `--scope all --yes` 可全量清理已初始化工作区的测评产物，或清理已完成矩阵测评目录下的 `smoke/`、`trials/` 与 `.node-state/`（完整保留 `matrix-summary.json` 与 `report/studio.json`）。`inferyard matrix run --prune-raw` 在矩阵测评全部完成并写出 `report/studio.json` 与 `matrix-summary.json` 后自动清理上述原始目录；未完成或受阻时保留原始目录以便续测。

也可从 [GitHub Releases](https://github.com/evolocal/inferyard/releases/latest) 直接下载预编译二进制（参数见 [install.sh](scripts/install.sh) / [install.ps1](scripts/install.ps1)），或使用 Go `1.27+` 从源码编译（`go build -o inferyard ./cmd/inferyard`）。

## 内置测评题集

| 测评题集 | 重点 |
| --- | --- |
| `zh-core` *(默认)* | 120 道中文综合题，覆盖指令遵循、信息提取、知识问答、数学计算、文本分类与结构化输出 6 个类别 |
| `zh-context-speed` | `64K`、`128K`、`256K` 档位的长上下文预填充速度与解码速度测评 |
| `zh-smoke` | 24 道轻量题（覆盖全部 6 类质量题），用于快速检查 |
| `zh-svg-pelican` | 动画 SVG 绘图题，支持在 Studio 内实时预览（不计质量分） |
| `zh-os-ops` | 30 道跨平台（Windows / Linux / macOS）虚拟系统多轮 Tool Calling 操作与安全防御题 |

详见 [benchmarks/README.md](benchmarks/README.md)。

## 支持平台

| 平台 | 支持引擎 |
| --- | --- |
| macOS（Apple Silicon） | [`llama.cpp`](https://github.com/ggml-org/llama.cpp)、[`mlx-lm`](https://github.com/ml-explore/mlx-lm)、[`oMLX`](https://omlx.ai)、[`vllm-metal`](https://github.com/vllm-project/vllm-metal)、[`PolyStrata`](https://github.com/simplexai-labs/PolyStrata)、[`Strata`](https://github.com/Niko1221/Strata) |
| Windows（x64） | [`llama.cpp`](https://github.com/ggml-org/llama.cpp)、[`PolyStrata`](https://github.com/simplexai-labs/PolyStrata)、[`Strata`](https://github.com/Niko1221/Strata)、[`NInfer`](https://github.com/kvmem/kvmem) |
| Linux（x64） | [`llama.cpp`](https://github.com/ggml-org/llama.cpp)、[`vLLM`](https://vllm.ai)、[`PolyStrata`](https://github.com/simplexai-labs/PolyStrata)、[`Strata`](https://github.com/Niko1221/Strata) |

## 文档

| 主题 | 链接 |
| --- | --- |
| Studio 与 CLI 下载 | [GitHub Releases](https://github.com/evolocal/inferyard/releases/latest) |
| Studio 使用与推荐说明 | [studio/README.md](studio/README.md) |
| 内置与自定义测评题集 | [benchmarks/README.md](benchmarks/README.md) |
| 全仓中英对照术语表 | [report/glossary.md](report/glossary.md) |
| 本地开发命令 | [tools/README.md](tools/README.md) |
| 参与贡献 | [CONTRIBUTING.md](CONTRIBUTING.md) |
| 变更记录 | [CHANGELOG.md](CHANGELOG.md) |

## 致谢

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
