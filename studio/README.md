<p align="left">
  <img src="resources/icon.png" alt="InferYard Studio icon" width="76" height="76">
</p>

# InferYard Studio

InferYard Studio is a pure-Go (`1.27.4`, `CGO_ENABLED=0`) native desktop app built on MyGo `v1.0.0-beta.20` with Studio's built-in `studio/internal/design` UI primitives, bundled **Geist** typography, and **Kubai Icons** (Line style) icons (see [DESIGN.md](../DESIGN.md)). Pages call `core.Service` and the shared pure-Go core (`internal/`) directly in-process for benchmark execution, evidence sealing, and `studio.json` report generation—requiring zero Python or `uv` on launch (optional managed Python engines such as `mlx-lm`, `oMLX`, and `vLLM` provision `uv` only on demand).

## Pages and first launch

1. On launch, Studio automatically prepares the local workspace in a non-blocking top strip (creating `~/.inferyard/workspace/{results,models,engines,reports}`, initializing the workspace, and scanning local hardware)—no Python or `uv` is required to launch Studio or run benchmarks (optional managed Python engines like `mlx-lm`, `oMLX`, and `vLLM` install `uv` only when you select them). You can cancel, retry, or adjust the workspace path, download source (`ModelScope` / `Hugging Face`), and proxy inline without leaving the current page—and paired remote machines stay usable while local setup runs.
2. In **Overview** or **Models → Recommended**, review the suggested model, engine, benchmark results and memory estimate. Download the model, install the engine if needed, then review the launch settings. Studio estimates memory from the download size until the scan supplies the model’s resident size or file size. The launch preview accounts for context length and memory already in use. Hybrid and managed downloads can use a catalog estimate until scanned.
3. On **Services**, manage parallel local and remote model services with live memory telemetry, Web UI links, OpenAI API endpoints, **Usage Examples** (`curl`/`Python`/`Environment` + live probe), and saved presets. Whenever you want to benchmark or tune performance, switch the sidebar top workspace toggle from **Inference** to **Benchmark** (background services stay running untouched; clicking **Tune** on a ready model card or **Run with Config** on a Tune winner / report seamlessly bridges the two workspaces).
4. Live service, benchmark queue, download, hardware readiness, local port-mapping status, notifications, and **Settings** stay docked in the sidebar footer across both workspaces, while subpage back navigation sits in the left sidebar header:

| View | What it provides |
| --- | --- |
| **Machine Switcher & Workspace Toggle** *(sidebar top)* | Switch **This Machine** and paired remote machines (online/latency probe, **View Machine Specs**, one-click `inferyardd` remote agent upgrade, `+` **Add Remote Machine** via zero-IP `inferyardd node join <code>` or bootstrap commands), and toggle between **Inference** and **Benchmark** workspaces without interrupting running workloads |
| **Overview** *(Inference · default)* | Hardware & readiness summary, live service action cards (endpoint copy, metrics, **Web UI**, **Usage Examples**, logs, **Benchmark**, remote port mappings, confirmed **Stop**), a recommended model and engine with download, installation and launch controls, and **Recently Launched** presets |
| **Chat** *(Inference · auto-shown when services run)* | Pure-Go multi-turn chat over local managed, external OpenAI-compatible, and remote services (with one-click **Open Local Port Mapping**), streaming SSE replies, engine-aware **Thinking Mode** toggle & trace, GFM tables, syntax-highlighted code, live `TTFT` / `Decode` telemetry, and persistent `chat-sessions.json` history |
| **Services** *(Inference)* | **Model Services** and **Apps** tabs: parallel local & remote service management with KPI strip, engine-first **Start Model Service** drawer (compatible model filter, named presets, tuning profiles, weights + KV cache budget estimate, opt-in `0.0.0.0` LAN access, launch command preview), service cards with **Usage Examples** live probe, built-in unified local OpenAI gateway (`127.0.0.1:11435/v1`, virtual `current` model + one-click **Set as current**), remote `127.0.0.1:1800x/v1` port mapping, tray integration, and local service discovery; plus the integrated **Apps** hub (Magpie, Dima, Codex, Pi, DSH, and custom `extensions/clients/*` connectors) with top model selector and gateway status bar, installed/available grouping, one-click auto-configure and direct terminal/app launch, docked detail drawer with `inferyard launch` shortcut, configure-only and clean disconnect/restore actions, and folded **Advanced** config inspection |
| **Models** *(Inference)* | **Recommended** *(default)*, **Installed**, and **Downloadable** tabs with inline download progress: hardware-matched picks with source toggle (`ModelScope` / `Hugging Face`), multi-root storage & paginated **Model Cards** (serve, benchmark, folder reveal, safe uninstall), curated **Verified (L2)** / **Pending (L1)** catalog with 5-tier fit badges, and custom URL resolution (`model resolve`) |
| **Engines** *(Inference)* | Inline active engine download/install progress, family-grouped **Managed** vs. **Linked** engine cards with per-track default selection, batch old-version cleanup, backend badges, update detection and one-click upgrades, local engine registration wizard, and platform-filtered **Downloadable Engines** (`mlx-lm`, `oMLX`, `Splash` *(Apple M3+, macOS 26.4+)*, `vllm-metal`, `llama.cpp`, `NInfer`, `PolyStrata`, official `Strata`) |
| **Benchmarks** (`+`) *(Benchmark)* | **Active & Recent** and **Run History** tabs plus unified **New Benchmark** launcher for standard task sets (`zh-core`, optional `zh-svg-pelican`, `zh-os-ops`, `zh-vision`), **Long-Context Speed** (`64K / 128K / 256K`), and **Tune** (**Pick Combo** & **Tune Parameters** with **Save as Preset** & **Run with Config**), **Thinking Mode** (`Off` / `On`), live progress, and **Resource Curves** |
| **Tune** *(Benchmark)* | Dedicated one-click entry for **Strata Auto-Tune** and parameter/combo sweeps with automatic engine/model preselection, live progress, formal benchmarking, and one-click community leaderboard sharing |
| **Reports** *(Benchmark)* | **Benchmark Reports**, **Long-Context Speed**, and **Tune** tabs: local & auto-synced remote v3 `studio.json` reports, **Batch Overview**, **Cross-Machine Report Comparison**, 2× Retina PNG **Export Benchmark Image**, sandboxed animated SVG showcase, searchable **Per-Case Results**, and **Run with Config** bridge |
| **Leaderboard** *(Benchmark)* | Built-in **Official Baselines**, **Community Aggregates**, **Community Runs**, and **Pelican Gallery** tabs with multi-dimensional filtering, grouping, sorting, sandboxed SVG lightbox inspection, and in-app `@handle` public profiles |
| **My Space** *(sidebar account bar)* | Cross-workspace account space for editing display name/bio, managing shared benchmark submissions (attribution, note, withdraw, delete), and tracking feedback tickets with team replies |
| **Settings** *(sidebar footer)* | **General** (**Appearance**, 5 accent themes, 5 font size presets, **Language**, **Thinking Mode**, community account), **Downloads & Network** (**Default Download Source**, **Hugging Face Mirror**, **Download Proxy**, built-in Tailscale **Cross-Network**), **Desktop & Background** (**System Tray**, keep services running on quit, **Notifications**, **Command-Line Tool (`inferyard`)** PATH linking & conflict takeover, **Software Update**), **Workspace** (**Workspace Directory** & artifact/cache cleanup), and **About** (app/core version, build info, feedback & diagnostics copy) |

### Match models and engines

Studio and `inferyard catalog recommend` check each model version and engine before choosing a family’s best match. Studio updates the launch budget for the selected machine as services start or stop. If one version no longer fits, a smaller version of that model can still win. Hybrid models must fit in host memory and meet the selected GPU’s minimum VRAM requirement. InferYard checks free VRAM when the device reports it.

Only runs explicitly recorded with thinking on (`reasoning_mode=on`) contribute scores, speeds or verified status to model and engine recommendations. The model drawer applies the same rule to community results. Runs with thinking off or an unknown mode remain in benchmark history. Importing one preserves existing thinking-on results.

In **Tune**, turn on thinking to get a recommended configuration. **Pick Combo** also uses these scores to select combinations for the second round. With thinking off, Studio runs the selected tests and saves their results for manual comparison. It skips automatic selection and the second round.

The default and **Balanced** favor combinations that answer at least half the questions correctly and reach 20 tok/s. Within two questions of the highest qualifying score, the faster comparable result wins. Equal speeds favor lower memory use. When no combination qualifies, accuracy comes first. InferYard compares speeds for the same task set, scoring version, reasoning mode, hardware, backend, context length and metric. A speed from a different device is shown as a reference.

| Goal in **Downloadable** | How matching models are ordered |
| --- | --- |
| **Highest Pass Rate** | Highest task-set pass rate (using `zh-core` as a proxy for Chinese instruction reliability) across all compatible models |
| **Fast** | Fastest comparable result across all compatible models with at least half the questions correct |
| **Coding** | Coding score when available, otherwise overall pass rate among models tagged for coding |
| **Agent Interaction** | Model support and memory for 128K–256K long-context coding-agent sessions (`dima`, `codex`, plus external agent extensions). |

A **Verified (L2)** result belongs to the selected model version, engine and backend. Combinations without a matching result remain **Pending (L1)**. When no measurements match, the catalog’s quality preference helps choose a compatible version.

In **Models → Installed**, Studio checks compatibility and keeps the preferred build within each engine family. It looks for complete local benchmarks that match the model, engine path, backend and context when recorded. The latest matching `zh-core` run with thinking on takes priority over other task sets. Studio uses decode speed where available and excludes diagnostic runs. Catalog preferences and model format break remaining ties. Remote machines use their own inventory without local speed results. **Compare engines** shows versions, backends and available measurements. A manual choice stays with that model on that machine for the session while it remains available. **Use recommendation** restores automatic selection. **Install** opens a compatible build for review.

In **Engines**, select **Supported Models** to browse compatible downloads for an engine family or one installed version. The count includes all matching model families. A highlighted result takes the selected machine’s memory budget into account. Switch versions without losing the search text, clear the version chip to search across installations, or select **All Engines** to remove the engine filter.

## Export a benchmark image

In a report, select **Export Benchmark Image**. Choose a layout and appearance, then click the preview to enlarge it. Scroll to inspect a tall image. Press **Esc** to return to the options and **Esc** again to close. Use **Hide hardware details** to omit the device description. **Copy Image** and **Save PNG…** use the same 2× PNG and keep it local.

In a batch, **Selected Run** shows the run you opened. **Metric Comparison** shows up to four runs, starting with the selected one. **Ranking** shows up to eight runs with the chosen metric. When both score and speed are available, switch between them with **Rank by**. The image identifies whether speed means decode speed or output throughput.

If the visible runs share a task set, its name and version appear in the footer. If they use different task sets, each result shows its own task set.

## Share results with the community

On the completion screen, in **Run History** details, or in a report, select **Sign In with GitHub**. Signing in leaves your results on this machine. **Named** is the default. Studio shows the GitHub handle that will appear publicly. Choose **Anonymous** to hide it. Optionally select **Add Note**, then click **Share Results**. In a batch report, select the run you want to share first.

Studio verifies the sealed local evidence and submits model details, hardware information, and benchmark metrics. Eligible SVG runs also include artwork for the public gallery. Notes are visible to you and reviewers. The receipt shows the submission status and navigates directly to **My Space** in Studio (with a subtle **Open in Browser** header icon fallback on community pages). If the result already exists, the receipt shows its original attribution. Temporary failures keep your draft for **Retry**. If Studio cannot read the receipt, check **My Space** before retrying.

## Local MCP server

When InferYard Studio runs, it hosts a local Model Context Protocol (MCP) server bound strictly to `127.0.0.1` on an ephemeral port and writes a `0600` discovery file `mcp-endpoint.json` beside `settings.json` (containing the loopback URL and a random per-launch Bearer token). Requests require the matching `Authorization: Bearer <token>` header, reject non-loopback `Host` headers, and reject any browser `Origin` header.

Two connection modes share the same running `core.Service` instance so changes stay live in the Studio UI, paired remote nodes remain connected, and long-running tasks outlive MCP client sessions:

- **Stdio bridge (recommended for desktop agents):** Run the same Studio binary with the `mcp` subcommand:

  ```sh
  # macOS (installed .app)
  /Applications/InferYard\ Studio.app/Contents/MacOS/inferyard-studio mcp

  # Local build or custom discovery file
  ./build/inferyard-studio mcp --endpoint-file /path/to/mcp-endpoint.json
  ```

  The bridge reads `mcp-endpoint.json` (or `INFERYARD_STUDIO_MCP_ENDPOINT`), reconnects automatically if Studio restarts, and keeps `initialize`/`ping`/`tools/list` responsive with an explicit `studio_not_running` error on tool calls when Studio is closed.

- **Local Streamable HTTP:** Read `url` and `token` from `mcp-endpoint.json` and send JSON-RPC 2.0 `POST` requests to `/mcp` with `Authorization: Bearer <token>`.

Exposed tool groups cover Studio status/settings/events, local and remote assets/engines/downloads, model services/logs/presets, standard/long-context/Tune sweeps, reports and comparisons, and remote node pairing/tunnels. Destructive tools (`asset_delete`, `workspace_cleanup`, `node_remove`, `services_stop_all`) require explicit `confirm: true`, and credentials are referenced only by environment variable name (`token_env`).

## Internationalization (i18n)

Studio ships with full **English** (`en`) and **Simplified Chinese** (`zh-Hans`) catalogs powered by `mygo/i18n` and embedded JSON resources in `studio/internal/l10n`:

- **Live switching:** Open **Settings → Language** and choose **Follow System**, **English**, or **简体中文**. Labels, navigation, notifications, and tray items update immediately without restarting Studio.
- **Environment override:** Set `MYGO_LOCALE=en` or `MYGO_LOCALE=zh-Hans` when launching Studio to override the resolved locale.
- **macOS bundle localization:** Packaged `.app` bundles include `en.lproj` and `zh-Hans.lproj` (`CFBundleLocalizations`) so macOS system menus and dialogs follow the selected locale.

## Build and run

For paired checkout development (builds pure-Go Studio into an isolated `.inferyard-dev/` profile), run from the repository root (see [tools/README.md](../tools/README.md)):

```sh
mise run dev
```

To build Studio directly from `studio/`:

```sh
mise exec -- go build -o build/inferyard-studio .
./build/inferyard-studio
```

To cross-build unsigned distributions (`darwin-arm64`, `windows-amd64`, `linux-amd64`) into `dist/`:

```sh
mise exec -- sh scripts/build-all.sh
```

[Release](../.github/workflows/release.yml) builds, signs/notarizes, and publishes Studio installers and standalone `inferyard` / `inferyardd` binaries to GitHub Releases and Cloudflare R2 (with optional `draft=true` pre-release testing and `promote_from_run_id` zero-rebuild promotion; physical-device native UI acceptance is decoupled to `hardware-train.yml`). See the [release and recovery guide](../.agents/skills/release/SKILL.md). App version metadata lives in [VERSION](VERSION). Settings are stored under `InferYard Studio/settings.json` in the OS user configuration directory.

## Verification

Preferred root-level `mise` tasks (run from the repository root):

```sh
mise run check:fast                  # Fast PR gate: Go core/Studio lint, compile, schemas, terminology, 500-line cap
mise run test:go-core                # Go core vet, schema drift check, boundary, and CLI tests
mise run lint:studio                 # Studio Go vet and i18n/release boundary gates
mise run test:studio:all             # Recommended: Studio Go unit + headless ui.NewTester UI tests in one pass
mise run test:studio:race            # Studio Go race-detector unit tests (core/design/pages/mcp/remote/evidence/inferyard/desktop)
mise run test:studio                 # Studio Go unit tests across all packages
mise run test:studio:e2e             # Boundary E2E with pure-Go cmd/inferyard CLI (cross-platform)
mise run test:tools                  # Repo tools, install scripts, studio/scripts, and studio/tests/ui Python unittests
mise run test:studio:e2e:polystrata  # Real-machine PolyStrata lifecycle E2E (opt-in, uses local assets)
mise run test:studio:e2e:bonsai      # Real-machine Bonsai 2.5 27B lifecycle E2E (opt-in, uses local assets)
mise run test:studio-ui:polystrata   # Local-only real-window PolyStrata UI E2E (not run in CI)
mise run test:studio-ui:bonsai       # Local-only real-window Bonsai 2.5 27B UI E2E (not run in CI)
mise run test:studio-ui:engines      # Local real-window 4-engine one-click upgrade & run UI E2E
mise run test:studio-ui:engines:ci   # Lightweight 3-engine real-window UI E2E (run in Nightly CI)
mise run test:studio-ui:pairing-expiry # Local real-window 5-minute idle pairing expiry UI E2E
```

Additional direct checks from `studio/`:

```sh
mise exec -- go test -tags release,mygo_noinspector . -count=1
mise exec -- python -m unittest discover -s scripts -p 'test_*.py'
mise exec -- python -m unittest discover -s tests/ui -p 'test_*.py'
```

- Boundary E2E (`tests/e2e`) runs the pure-Go `cmd/inferyard` CLI against a fake engine; see [tests/e2e/README.md](tests/e2e/README.md).
- macOS native window E2E drives XCUITest against real production `InferYard Studio.app` builds; see [tests/ui/README.md](tests/ui/README.md).
- Brand marks in `internal/pages/brand_icons` identify upstream engines and model families from [`ggml-org/llama-brand`](https://github.com/ggml-org/llama-brand), [`simplexai-labs/PolyStrata`](https://github.com/simplexai-labs/PolyStrata), [`Niko1221/Strata`](https://github.com/Niko1221/Strata), [`ml-explore/mlx`](https://github.com/ml-explore/mlx), [`jundot/omlx`](https://github.com/jundot/omlx), [`incoai/splash`](https://github.com/incoai/splash) *(Apache-2.0)*, and [`lobehub/lobe-icons`](https://github.com/lobehub/lobe-icons); all trademarks belong to their respective owners.
