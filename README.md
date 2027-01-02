<div align="center">
  <img src="assets/logo-icon.svg" alt="InferYard" width="112" height="112" />
  <h1>InferYard</h1>
  <p>
    <strong>Know how local LLMs actually run on your own hardware.</strong><br/>
    Run models, measure real speed and task pass rates, and find the best setup for your machine.
  </p>
  <p>
    <a href="https://github.com/evolocal/inferyard/releases/latest"><strong>Download Studio</strong></a>
    &nbsp;·&nbsp;
    <a href="studio/README.md">Studio Guide</a>
    &nbsp;·&nbsp;
    <a href="benchmarks/README.md">Task Sets</a>
    &nbsp;·&nbsp;
    <a href="README.zh-CN.md">简体中文</a>
  </p>
  <p>
    <a href="https://awesomemygo.dev/apps/inferyard-studio"><img src="https://awesomemygo.dev/badge.svg" alt="Listed on Awesome MyGo" /></a>
  </p>
</div>

> [!WARNING]
> Under active development; releases may introduce breaking changes.

## Why InferYard

- **Know what fits your machine:** Recommends compatible models and engines for your hardware, installs or upgrades engines in one click via the Cloudflare R2 mirror (with upstream fallback), and downloads models from Hugging Face (`hf-mirror` by default, with automatic official fallback) or ModelScope.
- **Trustworthy, reproducible benchmarks:** Evaluates local models on frozen, human-reviewed task sets with deterministic rules—never another model's opinion. Task pass rates, speed, and live resource curves stay separate, and every raw answer stays on disk for verification.
- **Find the best setup automatically:** Runs deterministic task-set benchmarks (such as `zh-core` as a proxy for Chinese instruction reliability), **Long-Context Speed** (`64K`–`256K`), and **Tune** comparisons so you can quickly find the fastest, most reliable combination for your hardware.
- **Run and chat in one workbench:** Runs local OpenAI-compatible model services side by side behind a unified local gateway (`127.0.0.1:11435/v1`) with an integrated **Services → Apps** tab and `inferyard launch` CLI for one-click launch, model selection, and clean config restore across Magpie, Dima, Codex, Pi, DSH, and custom client extensions, live resource monitoring, and a built-in **Chat** supporting **Thinking Mode**.
- **Native and ready out of the box:** Ships as a lightweight native desktop app ([InferYard Studio](studio/README.md)) bundled with the matching `inferyard` CLI, plus a standalone headless CLI for servers and CI—no Python setup needed to get started.
- **Scale across multiple machines:** Pairs remote macOS, Windows, and Linux machines in one workspace, exposes remote model services locally, and compares reports across hardware.
- **Share results and automate:** Exports clean [benchmark images](studio/README.md#export-a-benchmark-image), includes an in-app community leaderboard and Pelican Gallery, lets you opt in to [share verified runs](studio/README.md#share-results-with-the-community) or send redacted feedback (`inferyard feedback`), and connects AI clients through a built-in [local MCP server](studio/README.md#local-mcp-server).

## Quick start

### Desktop (InferYard Studio + built-in CLI)

Download the installer for macOS, Windows, or Linux from [evolocal.ai](https://evolocal.ai/#inferyard) (served via Cloudflare R2 with automatic fallback) or [GitHub Releases](https://github.com/evolocal/inferyard/releases/latest). Every Studio package bundles the matching `inferyard` CLI and keeps it synchronized automatically when Studio updates, avoiding duplicate installs:

- **Windows:** the installer places `inferyard.exe` in `{app}\bin` and adds `{app}\bin` to your user `PATH` automatically.
- **macOS & Linux:** open **Settings → Desktop & Background → Command-Line Tool (`inferyard`)** to link the bundled CLI to `~/.local/bin/inferyard` and configure your shell `PATH` in one click (auto-detecting and taking over existing standalone installs).

Open **Models → Recommended** to get a model running, or switch to **Benchmark** to run a task set.

### Headless / Server (`inferyard` standalone CLI)

For headless servers, CI, or CLI-only machines without Studio (installers and `inferyard update` pull from Cloudflare R2 at `updates.evolocal.ai` with automatic GitHub Releases fallback):

```sh
# macOS & Linux (auto-detects Studio to avoid duplicate installs; supports --link-studio / --force-standalone)
curl -fsSL https://updates.evolocal.ai/install.sh | sh
```

```powershell
# Windows x64 (PowerShell; supports -LinkStudio / -ForceStandalone)
irm https://updates.evolocal.ai/install.ps1 | iex
```

```sh
inferyard --version
inferyard doctor            # Check active CLI, Studio bundle, and PATH conflicts
inferyard device-check      # Inspect local hardware and recommended engines
inferyard eval <hf-or-modelscope-url> --suite zh-smoke --dry-run
inferyard eval <hf-or-modelscope-url> --suite zh-smoke
inferyard launch --list     # List coding-agent clients ready to connect to a running service
inferyard update            # Self-update standalone CLI (Studio-managed CLI updates via Studio)
inferyard --help
```

For manual workspace setup, cleanup, or multi-candidate batch runs:

```sh
inferyard init --out ./ws
inferyard clean --workspace ./ws --dry-run
inferyard clean --workspace ./ws --scope all --yes
inferyard clean --matrix-dir ./mx-out --scope all --yes
inferyard matrix run --plan ./matrix-plan.json --out ./mx-out --prune-raw
```

`inferyard clean` defaults to `--scope intermediates` (removing temporary configs, scratch dirs, and stopped engine logs while keeping results, reports, models, and engines); `--scope all --yes` clears benchmark artifacts from an initialized workspace or removes `smoke/`, `trials/`, and `.node-state/` from a completed matrix directory while keeping `matrix-summary.json` and `report/studio.json`. Passing `--prune-raw` to `inferyard matrix run` prunes those raw directories automatically after a complete run writes `report/studio.json` and `matrix-summary.json` (incomplete runs keep raw files for resume).

Prebuilt standalone binaries (5 targets: macOS Apple Silicon/Intel, Linux x64/ARM64, Windows x64) are also available on [GitHub Releases](https://github.com/evolocal/inferyard/releases/latest) (see [install.sh](scripts/install.sh) / [install.ps1](scripts/install.ps1) for options), or build from source with Go `1.27.4+` (`go build -o inferyard ./cmd/inferyard`).

### Remote node daemon (`inferyardd`)

Pair a remote macOS, Linux, or Windows machine with InferYard Studio using the standalone `inferyardd` daemon (available on [GitHub Releases](https://github.com/evolocal/inferyard/releases/latest) or installed via Studio's **Add Remote Machine** one-liner):

```sh
inferyardd node join <6-digit-code>                  # Auto-discover Studio Hub on LAN and install autostart
inferyardd node join <6-digit-code> --tsnet --hub <tailscale-ip:port> --ca-sha256 <hex>
inferyardd node connect                              # Run agent in the foreground
inferyardd node autostart install                    # Install per-user background autostart
inferyardd node autostart uninstall                  # Remove per-user background autostart
```

### Standalone MCP server (`inferyard mcp`)

For headless or CLI-only setups without Studio, `inferyard mcp` exposes a stdio Model Context Protocol (MCP) server directly from the CLI. Point any MCP client at `inferyard mcp`:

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

When using InferYard Studio, connect to Studio's live workspace MCP bridge (`inferyard-studio mcp`) instead — see [studio/README.md#local-mcp-server](studio/README.md#local-mcp-server).

### Uninstall

- **macOS & Linux:**
  1. If `inferyardd` autostart was installed, run `inferyardd node autostart uninstall`.
  2. Remove the CLI / daemon binaries (`rm -f ~/.local/bin/inferyard ~/.local/bin/inferyardd`, or from your custom `--dir`) and remove InferYard Studio if installed (move `InferYard Studio.app` to Trash on macOS or remove the Linux package).
  3. *(Optional)* Delete local workspace/data (`rm -rf ~/.inferyard` and `~/Library/Application Support/InferYard Studio` on macOS or `~/.config/InferYard Studio` on Linux) and remove the `PATH` line added to `~/.zshrc`, `~/.bashrc`, or `fish`.
- **Windows:**
  1. If `inferyardd` autostart was installed, run `inferyardd node autostart uninstall`.
  2. Uninstall InferYard Studio from **Settings → Apps → Installed apps**, or delete `%LOCALAPPDATA%\inferyard\bin\inferyard.exe` (and remove `%LOCALAPPDATA%\inferyard\bin` from user `PATH`) for standalone installs.
  3. *(Optional)* Delete `%USERPROFILE%\.inferyard` and `%APPDATA%\InferYard Studio`.

## Built-in task sets

Each task set targets a specific real-world workload rather than a vague "model quality" label. Every new built-in, standalone, or external task set must declare `predicts_workload` stating what real workload it predicts.

| Task set | Scope | Predicted real-world workload |
| --- | --- | --- |
| `zh-core` *(default)* | Proxy for Chinese instruction reliability (not overall model quality): 120 deterministic tasks across instruction following, extraction, grounded Q&A, math, classification, and structured output | Everyday Chinese instruction execution, structured field extraction, grounded Q&A, and schema-bound JSON pipelines |
| `agent-interaction` | Real coding-agent sessions (`dima`, `codex`, and external agent extensions) at `128K`, `200K`, and `256K` measuring cold prefill, warm TTFT, KV cache hit rate, decode curve, and task verification | Multi-turn local coding-agent debugging in `128K`–`256K` repositories with sustained KV cache reuse |
| `zh-smoke` | 24-task quick check across all 6 `zh-core` categories | Pre-benchmark serving, chat-template, and scorer plumbing sanity check only (not production capability) |
| `zh-svg-pelican` | Animated SVG drawing preview in Studio (unscored) | Qualitative visual preview of one-shot SVG vector/animation code generation (not a quantitative predictor) |
| `zh-os-ops` | 30 multi-turn tool-calling system operations and safety-defense tasks across simulated Windows, Linux, and macOS | Local DevOps and sysadmin agents performing multi-turn shell troubleshooting, config fixes, and safety defense |
| `zh-vision` | 30 multimodal vision tasks (34 images) across document OCR, chart parsing, structured tables/layouts, spatial reasoning, and developer/multi-frame analysis | Local multimodal assistants handling Chinese document OCR, chart reading, layout parsing, spatial grounding, and dev screenshot comparison |

See [benchmarks/README.md](benchmarks/README.md) for the `predicts_workload` contract and custom task sets.

## Supported platforms

| Platform | Distribution | Supported engines |
| --- | --- | --- |
| macOS (Apple Silicon) | Studio + CLI / `inferyardd` | [`llama.cpp`](https://github.com/ggml-org/llama.cpp), [`mlx-lm`](https://github.com/ml-explore/mlx-lm) *(incl. `mlx-vlm`)*, [`oMLX`](https://github.com/jundot/omlx), [`Splash`](https://github.com/incoai/splash) *(Apple M3+, macOS 26.4+)*, [`vllm-metal`](https://github.com/vllm-project/vllm-metal), [`PolyStrata`](https://github.com/simplexai-labs/PolyStrata), [`Strata`](https://github.com/Niko1221/Strata) |
| Windows (x64) | Studio + CLI / `inferyardd` | [`llama.cpp`](https://github.com/ggml-org/llama.cpp), [`PolyStrata`](https://github.com/simplexai-labs/PolyStrata), [`Strata`](https://github.com/Niko1221/Strata), [`NInfer`](https://github.com/kvmem/kvmem) |
| Linux (x64) | Studio + CLI / `inferyardd` | [`llama.cpp`](https://github.com/ggml-org/llama.cpp), [`vLLM`](https://github.com/vllm-project/vllm), [`PolyStrata`](https://github.com/simplexai-labs/PolyStrata), [`Strata`](https://github.com/Niko1221/Strata) |
| macOS (Intel) / Linux (ARM64) | Standalone CLI / `inferyardd` | [`llama.cpp`](https://github.com/ggml-org/llama.cpp) *(CPU builds)* |

## Documentation

| Topic | Link |
| --- | --- |
| Studio & CLI downloads | [evolocal.ai](https://evolocal.ai/#inferyard) / [GitHub Releases](https://github.com/evolocal/inferyard/releases/latest) |
| Studio guide & recommendations | [studio/README.md](studio/README.md) |
| Built-in & custom task sets | [benchmarks/README.md](benchmarks/README.md) |
| Bilingual glossary | [report/glossary.md](report/glossary.md) |
| Local development | [tools/README.md](tools/README.md) |
| Contributing | [CONTRIBUTING.md](CONTRIBUTING.md) |
| Changelog | [CHANGELOG.md](CHANGELOG.md) |

## Acknowledgments

- [PolyStrata](https://github.com/simplexai-labs/PolyStrata)
- [Strata](https://github.com/Niko1221/Strata)
- [llama.cpp](https://github.com/ggml-org/llama.cpp) / [PrismML-Eng/llama.cpp](https://github.com/PrismML-Eng/llama.cpp)
- [mlx-lm](https://github.com/ml-explore/mlx-lm)
- [oMLX](https://github.com/jundot/omlx)
- [Splash](https://github.com/incoai/splash) *(Apache-2.0)*
- [vLLM](https://github.com/vllm-project/vllm) / [vllm-metal](https://github.com/vllm-project/vllm-metal)
- [KVMem / NInfer](https://github.com/kvmem/kvmem)
- [MyGo](https://github.com/egoist/mygo)
- [Dots Engine](https://dotsengine.dev)

## License

[MIT](LICENSE) — except `studio/internal/dots`, which is ported from [Dots Engine](https://dotsengine.dev/license) under [MIT with the Commons Clause](studio/internal/dots/LICENSE).
