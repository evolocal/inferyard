<p align="left">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/logo-mark-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="assets/logo-mark-light.svg">
    <img src="assets/logo-mark-light.svg" alt="InferYard logo" width="64" height="64">
  </picture>
</p>

# InferYard

[![Listed on Awesome MyGo](https://awesomemygo.dev/badge.svg)](https://awesomemygo.dev/apps/inferyard-studio)

English | [中文](README.zh-CN.md)

**Benchmark local LLMs on your own hardware—with reproducible scores, real
resource curves, and every piece of raw evidence preserved.**

> [!WARNING]
> This project is currently under rapid iteration, and every release may introduce breaking changes.

Public leaderboards tell you how a model scored on someone else's cluster, not
how it runs on your desk. InferYard ships **100% pure-Go (`CGO_ENABLED=0`)**
native binaries across **InferYard Studio** (desktop workbench), the standalone
**`inferyard` CLI**, and the **`inferyardd` remote agent**—requiring zero Python
or `uv` for the control plane (optional managed Python inference engines such as
`mlx-lm`, `oMLX`, and `vLLM` still use `uv` on demand). Test locally served
models against frozen Chinese task sets and long-context speed workloads, watch
CPU, memory, and temperature telemetry in real time, and inspect recorded
answers in the raw runs and timing summaries in Studio. Results stay on your
machine by default. Frozen rules score the quality tasks.

## What InferYard does

- **Reproducible, rule-based evaluation.** Run frozen, human-reviewed task sets
  on your local models and grade outputs with fixed deterministic rules instead
  of another model's opinion.
- **No magic composite score.** Quality, request latency, output throughput, and CPU/memory/thermal
  telemetry stay separate so you can see real speed-vs-accuracy trade-offs.
  Anything that cannot be measured stays `null` with an explicit reason, never `0`.
- **Evidence you can verify later.** Every answer, timing sample, and system
  reading is saved and sealed on disk for offline verification, then projected
  into clean `studio.json` reports.
- **Native desktop workbench.** [InferYard Studio](studio/README.md) is a pure-Go / MyGo native desktop app featuring:
  - **Multi-language UI & desktop UX:** English and Simplified Chinese (`Follow System` / `English` / `简体中文`, live switching without restart), Light / Dark / Follow System themes with 5 accent colors and 5 font size presets, system tray quick controls (with optional close-to-tray), configurable default download source (`ModelScope` / `Hugging Face`), scoped HTTP(S) proxy, and automatic GitHub Releases update checks with SHA-256 verified self-update.
  - **Hardware-aware downloads & assets:** Starter recommendations for Apple Silicon, NVIDIA CUDA, AMD ROCm, CPU and hybrid machines (showing launch flags and, when available, `zh-core` scores and speeds measured with thinking on across `mlx-lm`, `oMLX`, `vllm-metal`, `llama.cpp`, `NInfer`, and `PolyStrata`), one-click engine installs and upgrades, unified **Managed** vs. **Linked** lifecycle tracking with safe uninstall, Hugging Face & ModelScope mirrors, custom URL resolution (`model resolve`), multi-shard GGUF, `.ninfer` containers, `PolyStrata Pack` models, directory models, and multi-root model directories.
  - **Benchmarks & live monitoring:** In-process pure-Go benchmark core (zero Python or `uv` needed to launch Studio or run benchmarks), standard task sets, **Long-Context Speed** (`zh-context-speed`: 64K / 128K / 256K), and **Best Config** (**Pick Combo** & **Tune Parameters** with quality-first ranking above a speed floor when thinking is on, pre-run compatibility/memory pruning, interrupt recovery, **Hardware Changed** staleness badges, **Config Batch** history links, and one-click preset saving), live **Resource Curves**, in-app & OS notifications, and searchable reports.
  - **Multi-machine remote management, dual workspaces & port mapping:** Pair additional Windows, Linux, or macOS machines to Studio's embedded Ed25519 mTLS 1.3 Hub via zero-IP LAN discovery (`inferyardd node join <code>`) or single-line setup commands (with online/latency probing, offline hardware snapshots, autostart, and one-click `inferyardd` upgrades). Operate local and remote machines with unified **Inference** (**Overview / Chat / Services / Models / Engines**, including per-machine download dirs and `127.0.0.1:1800x/v1` mTLS local port mappings) ⇄ **Benchmark** (**Benchmarks / Reports**, including automatic v3 `studio.json` sync, cross-machine comparison, and 2× Retina PNG benchmark image export) workspaces.
  - **Embedded local MCP server & stdio bridge:** Loopback-only (`127.0.0.1`) Streamable HTTP MCP server with per-launch Bearer token (`0600` `mcp-endpoint.json`) plus `inferyard-studio mcp` stdio bridge sharing the live `core.Service` instance with explicit `confirm: true` guards on destructive operations; see [Studio local MCP server](studio/README.md#local-mcp-server).
- **Standalone pure-Go CLI (`inferyard`) & remote agent (`inferyardd`).** Single static `CGO_ENABLED=0` binaries across 5 targets (`darwin-arm64`, `darwin-amd64`, `linux-amd64`, `linux-arm64`, `windows-amd64.exe`) with `SHA256SUMS` verification—handling device checks, host locking, frozen execution, evidence sealing, offline verification, matrix runs, and `studio.json` report projection straight from your terminal.

## Getting started

### Desktop (InferYard Studio)

Start in **Models → Recommended** to see a model and engine for the selected machine, the estimated memory use and the next step. In **Installed**, use **Compare engines** to review local speeds or change the engine before starting. In **Engines**, select **Supported Models** on a family or version to see a recommendation and search compatible downloads.

InferYard checks which model versions and engines fit the available memory before ranking them. **Only benchmarks recorded with thinking on count toward recommendations.** Models without a matching result stay pending and can still be suggested based on hardware fit. By default, InferYard favors combinations that answer at least half the questions correctly and reach 20 tok/s. When scores are within two questions of the best qualifying result, comparable speed and then lower memory use break the tie. See [how recommendations work](studio/README.md#match-models-and-engines).

Download Studio for your platform (macOS `.dmg`, Windows `.exe` installer, or Linux `.tar.gz`) from [Releases](https://github.com/sunny0826/inferyard/releases/latest). On macOS, open the `.dmg`, drag `InferYard Studio.app` into `Applications`, and launch it directly (the macOS release is Developer ID signed and notarized).

Open Studio (**Overview**): the local workspace directories and hardware check prepare automatically in a non-blocking strip at the top (with inline workspace/source/proxy controls and cancel/retry)—no Python or `uv` is required on launch (only optional managed Python inference engines like `mlx-lm`, `oMLX`, and `vLLM` use `uv` on demand). Browse recommendations, switch to paired remote machines, or jump straight to the **Benchmark** workspace once ready. See the [first-launch guide](studio/README.md#pages-and-first-launch).

### Terminal (`inferyard` CLI)

Install the standalone pure-Go `inferyard` binary (zero Python or `uv` required):

- **One-line install script** (downloads the matching release binary and verifies `SHA256SUMS` automatically):

  ```sh
  # macOS (arm64 / amd64) & Linux (amd64 / arm64)
  curl -fsSL https://raw.githubusercontent.com/sunny0826/inferyard/main/scripts/install.sh | sh

  # Pin a specific version or custom directory:
  curl -fsSL https://raw.githubusercontent.com/sunny0826/inferyard/main/scripts/install.sh | sh -s -- --version 0.0.49 --dir "$HOME/.local/bin"
  ```

  ```powershell
  # Windows x64 (PowerShell 5.1+ / pwsh)
  irm https://raw.githubusercontent.com/sunny0826/inferyard/main/scripts/install.ps1 | iex
  ```

- **Direct GitHub Releases download + checksum verification:** Download `inferyard-v<ver>-<os>-<arch>` (or `.exe` on Windows) and `SHA256SUMS` from [GitHub Releases](https://github.com/sunny0826/inferyard/releases/latest) across all 5 targets (`darwin-arm64`, `darwin-amd64`, `linux-amd64`, `linux-arm64`, `windows-amd64.exe`), verify with `sha256sum -c` / `shasum -a 256 -c` (or `Get-FileHash -Algorithm SHA256`), `chmod +x`, and place on your `PATH`.
- **Build from source** (requires Go `1.27+`):

  ```sh
  git clone https://github.com/sunny0826/inferyard.git && cd inferyard
  CGO_ENABLED=0 go build -o inferyard ./cmd/inferyard   # or: CGO_ENABLED=0 go install ./cmd/inferyard
  ```

- **Package managers:** Homebrew, Scoop, and WinGet distribution channels consume the same checksum-verified GitHub Release binaries (use the install scripts or direct Release downloads above in the meantime).

Quick check once installed:

```sh
inferyard --version
inferyard init --out ./ws
inferyard --help
```

## Available task sets

| Task set | What it contains |
| --- | --- |
| `zh-core` | 120 Chinese tasks: instruction following, information extraction, grounded Q&A, math & logic, text classification, and structured output (20 each) |
| `zh-svg-pelican` | 1 animated SVG drawing task. Raw evidence retains the generated output and Studio renders an animated preview without a quality score |
| `zh-smoke` | 24 tasks across all 6 quality categories (4 each) for a quick check |
| `zh-context-speed` | 3 fixed prompts for 64K / 128K / 256K context lengths that measure prefill speed and decode speed without a quality score |

A standard benchmark runs `zh-core` by default (`zh-svg-pelican` is optional and can be selected separately). Every task
set is reviewed by a person before release; see [task sets](benchmarks/README.md).

## Supported platforms

| Platform | Studio UI backend | Benchmark & telemetry scope |
| --- | --- | --- |
| macOS (Apple Silicon, 12+) | Metal | Single and batch runs, PolyStrata / Strata (Metal) & `llama.cpp` / `mlx-lm` / `oMLX` / `vllm-metal`, CPU/process memory/paging and AppleSMC temperature sampling |
| Windows x64 (10/11) | Direct3D 11 (WARP fallback) | PolyStrata / Strata (CUDA/HIP), `llama.cpp`, & `NInfer` serial text runs, native process identity and memory sampling |
| Linux x64 | GTK 3 and OpenGL (CPU fallback) | Single and batch runs, PolyStrata / Strata (CUDA/HIP) & `llama.cpp` / `vLLM`, CPU/memory sampling |

The table describes implementation scope. Automated native desktop UI verification currently runs on macOS (Apple Silicon); native Windows and Linux window interactions are not yet covered by automated UI tests.

## Design principles and boundaries

- **Local first, opt-in sharing.** Models, runs, and reports stay on your
  machine by default. In a report, [export a benchmark image](studio/README.md#export-a-benchmark-image)
  to preview, hide hardware details, and copy or save a PNG locally.
  Sign in with GitHub and click **Share Results** on a
  completed benchmark, in **Run History**, or in a report to submit one sealed
  run to the community leaderboard. Choose **Named** (default) or **Anonymous**
  before sharing. Batch reports share only the selected run. The CLI also
  supports `inferyard auth login`, `inferyard submit --run <run-dir>`, and
  `inferyard feedback` (also available in Studio error banners, sidebar footer,
  and **Settings → About** with previewable redacted diagnostics).
- **Controlled service ownership.** Studio starts and stops only the local
  model services it launches (without auto-restarting them) and can bind a
  local service you started yourself after PID and start-time checks.
- **Explicit non-goals.** InferYard does not use a model as a judge, produce a
  single cross-dimension ranking, run a cloud cluster scheduler, or test
  image/audio models.

## Documentation

| Topic | Link |
| --- | --- |
| Download Studio & CLI binaries | [GitHub Releases](https://github.com/sunny0826/inferyard/releases/latest) |
| Studio pages, i18n, and builds | [Studio guide](studio/README.md) |
| CLI install scripts (macOS/Linux & Windows) | [install.sh](scripts/install.sh) / [install.ps1](scripts/install.ps1) |
| Frozen task sets | [Task sets](benchmarks/README.md) |
| Bilingual terminology glossary | [Glossary](report/glossary.md) |
| Local development commands | [Development commands](tools/README.md) |
| Contributing | [CONTRIBUTING.md](CONTRIBUTING.md) |
| Release history | [Changelog](CHANGELOG.md) |

## Acknowledgments

Thanks to the following projects:

- [PolyStrata](https://github.com/simplexai-labs/PolyStrata)
- [Strata](https://github.com/Niko1221/Strata)
- [llama.cpp](https://github.com/ggml-org/llama.cpp) / [PrismML-Eng/llama.cpp](https://github.com/PrismML-Eng/llama.cpp)
- [mlx-lm](https://github.com/ml-explore/mlx-lm)
- [oMLX](https://github.com/jundot/omlx)
- [vLLM](https://github.com/vllm-project/vllm) / [vllm-metal](https://github.com/vllm-project/vllm-metal)
- [KVMem / NInfer](https://github.com/kvmem/kvmem)
- [MyGo](https://github.com/egoist/mygo) / [onevra](https://github.com/oneo-me/onevra)
- [Dots Engine](https://dotsengine.dev)

## License

[MIT](LICENSE) — except `studio/internal/dots`, which is ported from [Dots Engine](https://dotsengine.dev/license) under [MIT with the Commons Clause](studio/internal/dots/LICENSE).
