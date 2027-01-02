<div align="center">
  <img src="assets/logo-icon.svg" alt="InferYard" width="112" height="112" />
  <h1>InferYard</h1>
  <p>
    <strong>看清本地大模型在你自己硬件上的真实表现。</strong><br/>
    运行模型、实测速度与题集通过率，找出最适合当前设备的组合。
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

- **知道你的电脑适合跑什么：** 按本机硬件自动推荐合适的模型与引擎，通过 Cloudflare R2 镜像一键安装或升级引擎（自动回退上游），并从 Hugging Face（默认走 `hf-mirror`，失败自动回退官方）或 ModelScope 下载模型。
- **结果可信且可复现：** 基于人工审核的冻结测评题集按固定规则评分，不靠模型当裁判；题集通过率、速度与实时资源曲线分维度呈现，原始答案完整留存本地可核验。
- **自动找出本机最佳组合：** 支持确定性题集测评（以 `zh-core` 作为中文指令可靠性代理指标）、**长上下文速度**（`64K`–`256K`）与 **调优** 对比，帮你快速选出当前硬件下又快又稳的配置。
- **本地运行与对话体验：** 并行运行本地 OpenAI 兼容模型服务，提供统一本地网关（`127.0.0.1:11435/v1`）、内置于 **服务 → 客户端** 标签页的一键接入中心与 `inferyard launch` CLI，支持选模型一键接入并直接启动以及无损断开恢复（覆盖 Magpie、Dima、Codex、Pi、DSH 及自定义客户端扩展），实时查看资源占用，并在内置 **对话** 中直接体验（支持 **思考模式**）。
- **轻量原生，开箱即用：** 原生桌面应用（[InferYard Studio](studio/README.md)）内置同版本 `inferyard` CLI，另提供面向服务器与 CI 的独立无头 CLI，无需先配 Python 环境即可上手。
- **多机统一管理与跨机对比：** 在同一工作台接入多台 macOS / Windows / Linux 远端机器，直接本地调用远端模型服务，并同屏对比不同硬件的实测表现。
- **一键分享与 MCP 自动化：** 一键导出[测评图](studio/README.md#export-a-benchmark-image)，在应用内浏览社区榜单与 Pelican 展厅，按需将实测结果[推送到社区](studio/README.md#share-results-with-the-community)，支持通过内置反馈（`inferyard feedback`）提交脱敏诊断，并通过内置[本地 MCP 服务](studio/README.md#local-mcp-server)让 AI 客户端直接调度。

## 快速开始

### 桌面端（InferYard Studio，内置同版本 CLI）

从 [evolocal.ai](https://evolocal.ai/zh#inferyard)（经 Cloudflare R2 分发并自动回退）或 [GitHub Releases](https://github.com/evolocal/inferyard/releases/latest) 下载 macOS、Windows 或 Linux 安装包。Studio 安装包已内置同版本 `inferyard` CLI，并随 Studio 自更新自动同步，避免同机双版本：

- **Windows：** 安装器将 `inferyard.exe` 安装至 `{app}\bin`，并自动将 `{app}\bin` 目录加入用户 `PATH`。
- **macOS 与 Linux：** 打开 **设置 → 桌面与后台 → 命令行工具（`inferyard`）** 一键链接至 `~/.local/bin/inferyard` 并自动配置 shell `PATH`（支持自动检测与接管已有独立版）。

打开 **模型 → 推荐** 即可快速启动模型，或切换到 **测评** 运行测评题集。

### 无头服务器 / CI（独立 `inferyard` CLI）

适用于未安装 Studio 的无头服务器、CI 或纯终端环境（安装脚本与 `inferyard update` 优先从 `updates.evolocal.ai` 的 Cloudflare R2 拉取，失败自动回退 GitHub Releases）：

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
inferyard device-check      # 检查本机硬件与推荐推理引擎
inferyard eval <hf-or-modelscope-url> --suite zh-smoke --dry-run
inferyard eval <hf-or-modelscope-url> --suite zh-smoke
inferyard launch --list     # 查看可一键接入本地服务的客户端列表
inferyard update            # 独立版自动更新（Studio 托管版由 Studio 统一更新）
inferyard --help
```

如需手动初始化工作区、清理产物或运行多候选批量矩阵测评：

```sh
inferyard init --out ./ws
inferyard clean --workspace ./ws --dry-run
inferyard clean --workspace ./ws --scope all --yes
inferyard clean --matrix-dir ./mx-out --scope all --yes
inferyard matrix run --plan ./matrix-plan.json --out ./mx-out --prune-raw
```

`inferyard clean` 默认执行 `--scope intermediates`（仅清理临时配置、中间任务目录与已停止引擎日志，保留结果、测评报告、模型与引擎）；使用 `--scope all --yes` 可全量清理已初始化工作区的测评产物，或清理已完成矩阵测评目录下的 `smoke/`、`trials/` 与 `.node-state/`（完整保留 `matrix-summary.json` 与 `report/studio.json`）。`inferyard matrix run --prune-raw` 在矩阵测评全部完成并写出 `report/studio.json` 与 `matrix-summary.json` 后自动清理上述原始目录；未完成或受阻时保留原始目录以便续测。

也可从 [GitHub Releases](https://github.com/evolocal/inferyard/releases/latest) 直接下载独立预编译二进制（覆盖 5 个目标：macOS Apple Silicon / Intel、Linux x64 / ARM64、Windows x64；参数见 [install.sh](scripts/install.sh) / [install.ps1](scripts/install.ps1)），或使用 Go `1.27.4+` 从源码编译（`go build -o inferyard ./cmd/inferyard`）。

### 远端节点守护进程（`inferyardd`）

使用独立 `inferyardd` 守护进程将远端 macOS、Linux 或 Windows 机器接入 InferYard Studio（可从 [GitHub Releases](https://github.com/evolocal/inferyard/releases/latest) 下载，或通过 Studio 内 **添加远端机器** 一键脚本安装）：

```sh
inferyardd node join <6位配对码>                      # 局域网自动发现 Studio Hub 并配置开机自启
inferyardd node join <6位配对码> --tsnet --hub <tailscale-ip:port> --ca-sha256 <hex>
inferyardd node connect                              # 前台运行远端节点连接
inferyardd node autostart install                    # 安装当前用户后台自启动
inferyardd node autostart uninstall                  # 卸载当前用户后台自启动
```

### 独立 MCP 服务（`inferyard mcp`）

在未安装 Studio 的无头或纯终端环境下，可通过 `inferyard mcp` 直接以 stdio 模式启动独立 Model Context Protocol（MCP）服务，并在 MCP 客户端中配置：

```json
{
  "mcpServers": {
    "inferyard": {
      "command": "inferyard",
      "args": ["mcp"]
    }
  }
}
```

如使用桌面端 InferYard Studio，建议连接 Studio 内置的实时工作区 MCP 桥接（`inferyard-studio mcp`），详见 [studio/README.md#local-mcp-server](studio/README.md#local-mcp-server)。

### 卸载

- **macOS 与 Linux：**
  1. 如已启用 `inferyardd` 自启动，先执行 `inferyardd node autostart uninstall`。
  2. 删除 CLI / 守护进程二进制（`rm -f ~/.local/bin/inferyard ~/.local/bin/inferyardd`，或自定义 `--dir` 中的文件）；如安装了 Studio，将 `InferYard Studio.app` 移至废纸篓（macOS）或卸载对应 Linux 安装包。
  3. *（可选）* 删除本地工作区与配置（`rm -rf ~/.inferyard`，以及 macOS 上的 `~/Library/Application Support/InferYard Studio` 或 Linux 上的 `~/.config/InferYard Studio`），并从 `~/.zshrc`、`~/.bashrc` 或 `fish` 中移除对应的 `PATH` 配置。
- **Windows：**
  1. 如已启用 `inferyardd` 自启动，先执行 `inferyardd node autostart uninstall`。
  2. 通过 **设置 → 应用 → 安装的应用** 卸载 InferYard Studio；独立 CLI 版可直接删除 `%LOCALAPPDATA%\inferyard\bin\inferyard.exe` 并从用户 `PATH` 中移除 `%LOCALAPPDATA%\inferyard\bin`。
  3. *（可选）* 删除 `%USERPROFILE%\.inferyard` 与 `%APPDATA%\InferYard Studio`。

## 内置测评题集

每个题集都对应明确的工作负载预测边界，而非笼统的“模型质量”。任何新增内置、独立或扩展题集都必须通过 `predicts_workload` 说明它预测哪个真实工作负载。

| 测评题集 | 定位与覆盖 | 预测真实工作负载 |
| --- | --- | --- |
| `zh-core` *(默认)* | **中文指令可靠性的代理指标**（非笼统模型质量）：120 道可规则核验中文题，覆盖指令遵循、信息提取、知识问答、数学计算、文本分类与结构化输出 6 类 | 日常中文指令执行、结构化信息抽取、文档受限问答与 Schema 约束 JSON 流水线 |
| `agent-interaction` | 在 `128K`、`200K`、`256K` 档位驱动真实本地编码 Agent（`dima`、`codex` 及外部 Agent 扩展）完成多轮工具调用、冷启动预填充、热轮次 TTFT、KV 缓存命中率、解码曲线与任务验证 | 真实本地编码 Agent 在 `128K`–`256K` 长上下文仓库中的多轮工具排障与缓存复用 |
| `zh-smoke` | 24 道轻量快筛题（覆盖 `zh-core` 全部 6 类） | 部署与调优前的服务、模板与评分器链路快筛（不能外推为生产能力） |
| `zh-svg-pelican` | 动画 SVG 绘图题，支持在 Studio 内实时预览（不计分） | 一次性 SVG 矢量图形与动画代码直出的定性视觉预览（非定量预测指标） |
| `zh-os-ops` | 30 道跨平台（Windows / Linux / macOS）虚拟系统多轮 Tool Calling 操作与安全防御题 | 本地 DevOps / 运维 Agent 在三系统终端执行多轮排障、配置修复与防误删红线防御 |
| `zh-vision` | 30 道中文多模态视觉理解题（34 张图），覆盖文档识图、图表解析、结构理解、空间推理与开发/多图对比 5 类 | 本地多模态助手处理中文文档 OCR、图表读数、版面结构解析、空间定位与开发截图多图对比 |

详见 [benchmarks/README.md](benchmarks/README.md)（含 `predicts_workload` 契约与自定义测评题集说明）。

## 支持平台

| 平台 | 分发形态 | 支持引擎 |
| --- | --- | --- |
| macOS（Apple Silicon） | Studio + CLI / `inferyardd` | [`llama.cpp`](https://github.com/ggml-org/llama.cpp)、[`mlx-lm`](https://github.com/ml-explore/mlx-lm) *（含 `mlx-vlm`）*、[`oMLX`](https://github.com/jundot/omlx)、[`Splash`](https://github.com/incoai/splash) *（Apple M3+，macOS 26.4+）*、[`vllm-metal`](https://github.com/vllm-project/vllm-metal)、[`PolyStrata`](https://github.com/simplexai-labs/PolyStrata)、[`Strata`](https://github.com/Niko1221/Strata) |
| Windows（x64） | Studio + CLI / `inferyardd` | [`llama.cpp`](https://github.com/ggml-org/llama.cpp)、[`PolyStrata`](https://github.com/simplexai-labs/PolyStrata)、[`Strata`](https://github.com/Niko1221/Strata)、[`NInfer`](https://github.com/kvmem/kvmem) |
| Linux（x64） | Studio + CLI / `inferyardd` | [`llama.cpp`](https://github.com/ggml-org/llama.cpp)、[`vLLM`](https://github.com/vllm-project/vllm)、[`PolyStrata`](https://github.com/simplexai-labs/PolyStrata)、[`Strata`](https://github.com/Niko1221/Strata) |
| macOS（Intel）/ Linux（ARM64） | 独立 CLI / `inferyardd` | [`llama.cpp`](https://github.com/ggml-org/llama.cpp) *（CPU 构建）* |

## 文档

| 主题 | 链接 |
| --- | --- |
| Studio 与 CLI 下载 | [evolocal.ai](https://evolocal.ai/zh#inferyard) / [GitHub Releases](https://github.com/evolocal/inferyard/releases/latest) |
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
- [Splash](https://github.com/incoai/splash) *（Apache-2.0）*
- [vLLM](https://github.com/vllm-project/vllm) / [vllm-metal](https://github.com/vllm-project/vllm-metal)
- [KVMem / NInfer](https://github.com/kvmem/kvmem)
- [MyGo](https://github.com/egoist/mygo)
- [Dots Engine](https://dotsengine.dev)

## 许可证

[MIT](LICENSE) — 其中 `studio/internal/dots` 移植自 [Dots Engine](https://dotsengine.dev/license)，适用 [MIT + Commons Clause](studio/internal/dots/LICENSE) 条款。
