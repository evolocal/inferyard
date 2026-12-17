<div align="center">
  <img src="assets/logo-icon.svg" alt="InferYard" width="112" height="112" />
  <h1>InferYard</h1>
  <p>
    <strong>Know how local LLMs actually run on your own hardware.</strong><br/>
    Run models, measure real speed and accuracy, and find the best setup for your machine.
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

- **Know what fits your machine:** Recommends compatible models and engines for your hardware, installs or upgrades engines in one click, and downloads directly from Hugging Face or ModelScope.
- **Trustworthy, reproducible benchmarks:** Evaluates local models on frozen, human-reviewed task sets with deterministic rules—never another model's opinion. Quality, speed, and live resource curves stay separate, and every raw answer stays on disk for verification.
- **Find the best setup automatically:** Runs standard quality tests, **Long-Context Speed** (`64K`–`256K`), and **Best Config** comparisons so you can quickly find the fastest, most accurate combination for your hardware.
- **Run and chat in one workbench:** Launches local OpenAI-compatible model services side by side with live resource monitoring and a built-in **Chat** supporting **Thinking Mode**.
- **Native and ready out of the box:** Ships as a lightweight native desktop app ([InferYard Studio](studio/README.md)) bundled with the matching `inferyard` CLI, plus a standalone headless CLI for servers and CI—no Python setup needed to get started.
- **Scale across multiple machines:** Pairs remote macOS, Windows, and Linux machines in one workspace, exposes remote model services locally, and compares reports across hardware.
- **Share results and automate:** Exports clean [benchmark images](studio/README.md#export-a-benchmark-image), lets you opt in to [share verified runs](studio/README.md#share-results-with-the-community) to the community leaderboard, and connects AI clients through a built-in [local MCP server](studio/README.md#local-mcp-server).

## Quick start

### Desktop (InferYard Studio + built-in CLI)

Download the installer for macOS, Windows, or Linux from [GitHub Releases](https://github.com/evolocal/inferyard/releases/latest). Every Studio package bundles the matching `inferyard` CLI and keeps it synchronized automatically when Studio updates:

- **Windows:** the installer places `inferyard.exe` in `{app}\bin` and adds it to your user `PATH` automatically.
- **macOS & Linux:** link the bundled CLI to `~/.local/bin/inferyard` and configure your shell `PATH` in one click from **Settings → General → Command-Line Tool (`inferyard`)**.

Open **Models → Recommended** to get a model running, or switch to **Benchmark** to run a task set.

### Headless / Server (`inferyard` standalone CLI)

For headless Linux servers, CI, or CLI-only machines without Studio:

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
inferyard update            # Self-update standalone CLI (Studio-managed CLI updates via Studio)
inferyard init --out ./ws
inferyard --help

# Preview or clean workspace intermediates / completed matrix raw artifacts
inferyard clean --workspace ./ws --dry-run
inferyard clean --workspace ./ws --scope all --yes
inferyard clean --matrix-dir ./mx-out --scope all --yes
inferyard matrix run --plan ./matrix-plan.json --out ./mx-out --prune-raw
```

`inferyard clean` defaults to `--scope intermediates` (removing temporary configs, scratch dirs, and stopped engine logs while keeping results, reports, models, and engines); `--scope all --yes` clears benchmark artifacts from an initialized workspace or removes `smoke/`, `trials/`, and `.node-state/` from a completed matrix directory while keeping `matrix-summary.json` and `report/studio.json`. Passing `--prune-raw` to `inferyard matrix run` prunes those raw directories automatically after a complete run (incomplete runs keep raw files for resume).

Prebuilt binaries are also available on [GitHub Releases](https://github.com/evolocal/inferyard/releases/latest) (see [install.sh](scripts/install.sh) / [install.ps1](scripts/install.ps1) for options), or build from source with Go `1.27+` (`go build -o inferyard ./cmd/inferyard`).

## Built-in task sets

| Task set | Focus |
| --- | --- |
| `zh-core` *(default)* | 120 Chinese tasks across 6 categories: instruction following, information extraction, grounded Q&A, math & logic, text classification, and structured output |
| `zh-context-speed` | Long-context prefill and decode speed at `64K`, `128K`, and `256K` |
| `zh-smoke` | 24-task quick check across all 6 quality categories |
| `zh-svg-pelican` | Animated SVG drawing preview in Studio (unscored) |
| `zh-os-ops` | 30 multi-turn tool-calling system operations tasks across simulated Windows, Linux, and macOS |

See [benchmarks/README.md](benchmarks/README.md) for details and custom task sets.

## Supported platforms

| Platform | Supported engines |
| --- | --- |
| macOS (Apple Silicon) | [`llama.cpp`](https://github.com/ggml-org/llama.cpp), [`mlx-lm`](https://github.com/ml-explore/mlx-lm), [`oMLX`](https://omlx.ai), [`vllm-metal`](https://github.com/vllm-project/vllm-metal), [`PolyStrata`](https://github.com/simplexai-labs/PolyStrata), [`Strata`](https://github.com/Niko1221/Strata) |
| Windows (x64) | [`llama.cpp`](https://github.com/ggml-org/llama.cpp), [`PolyStrata`](https://github.com/simplexai-labs/PolyStrata), [`Strata`](https://github.com/Niko1221/Strata), [`NInfer`](https://github.com/kvmem/kvmem) |
| Linux (x64) | [`llama.cpp`](https://github.com/ggml-org/llama.cpp), [`vLLM`](https://vllm.ai), [`PolyStrata`](https://github.com/simplexai-labs/PolyStrata), [`Strata`](https://github.com/Niko1221/Strata) |

## Documentation

| Topic | Link |
| --- | --- |
| Studio & CLI downloads | [GitHub Releases](https://github.com/evolocal/inferyard/releases/latest) |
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
- [vLLM](https://github.com/vllm-project/vllm) / [vllm-metal](https://github.com/vllm-project/vllm-metal)
- [KVMem / NInfer](https://github.com/kvmem/kvmem)
- [MyGo](https://github.com/egoist/mygo) / [onevra](https://github.com/oneo-me/onevra)
- [Dots Engine](https://dotsengine.dev)

## License

[MIT](LICENSE) — except `studio/internal/dots`, which is ported from [Dots Engine](https://dotsengine.dev/license) under [MIT with the Commons Clause](studio/internal/dots/LICENSE).
