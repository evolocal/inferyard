# Native macOS UI E2E

Studio uses a two-layer UI verification strategy:

1. **Headless Go `ui.NewTester` (`mise run test:studio:all`)** covers page logic, state transitions, forms, filters, pagination, error flows, Share Card rendering, and remote/local interactions in default Go tests with zero simulated `--debug-ui` build tags.
2. **Real macOS XCUITest suites (`PreviewUI.xcodeproj`)** drive real production `InferYard Studio.app` windows on an unlocked macOS desktop session with full Xcode to verify native AppKit windowing, focus, Escape dismissal, accessibility bridges, live appearance/locale switching, and real-engine lifecycles.

Runner unit checks (no native window required, from `studio/`):

```sh
mise exec -- python -m unittest discover -s tests/ui -p 'test_*.py'
```

## Production package smoke

[release.yml](../../../.github/workflows/release.yml) mounts the packaged macOS DMG and verifies `InferYard Studio.app` (`--help` exits 0 and `--debug-ui` exits 2). [hardware-train.yml](../../../.github/workflows/hardware-train.yml) is dispatched by Lody daily (`01:35 BJT`; skips heavy suites when `main` had no commits in 26 hours unless `force_all`, `only_jobs`, or the Sunday weekly sweep is active, and skips macOS completely in `mode=delta-nonintrusive`) and executes the shared [macos-xcuitest](../../../.github/actions/macos-xcuitest/action.yml) composite action, including `tests/ui/run_release.py` (`ReleaseUITests`) against a locally built `-tags release,mygo_noinspector` `InferYard Studio.app` reading a `studio.json` produced by `TestChainBindRunReport` in an isolated `HOME` (verifying workspace switching, real report detail, Share Card export readiness, enlarged preview and two-step Escape dismissal, hardware status popover device refresh, idle engine status popover Escape dismissal and navigation to Services, remote pairing modal Escape dismissal, native `Cmd+\` sidebar collapse/expand, native `<768px` window resize mobile drawer open/Escape/desktop restore, 5-tab Settings navigation, dark/light theme switching, About copy, and live `zh-Hans` <-> `en` switching with a full-page English sweep across Settings 5 tabs, Inference workspace pages/tabs, and Benchmark workspace pages scanning all 38 i18n namespaces for zero leaked keys). To avoid recompiling `PreviewUI.xcodeproj` across multiple suites, run `python tests/ui/run_release.py --build-only` once and pass `--test-without-building` to `run_release.py`, `run_engines.py`, `run_full_surface.py`, and `run_remote_node.py` (or run individual suites locally via `mise run test:studio-ui:release`, `test:studio-ui:full-surface`, `test:studio-ui:remote-node`, etc.).

## Local real-machine PolyStrata UI E2E (not in CI)

To drive a real production `InferYard Studio.app` window end-to-end against an existing local PolyStrata runtime and smallest installed model without downloading weights or mutating `~/.inferyard`, run from the repository root on an unlocked macOS desktop:

```sh
mise run test:studio-ui:polystrata
```

`tests/ui/run_polystrata.py` (`PolystrataRealUITests`) auto-discovers `~/.inferyard/engines/polystrata*/installation.json`, Studio `settings.json`, or `~/PolyStrata/installation.json` (override via `--installation` or `INFERYARD_POLYSTRATA_INSTALLATION`), clones local PolyStrata assets via APFS copy-on-write into an isolated temporary workspace and `HOME`, verifies **Models**, **Engines**, **Services** (standalone launch, live `/v1/chat/completions` probe, multi-process memory reporting, clean stop), and **Benchmarks** (**Thinking Mode** toggle and `zh-svg-pelican` through `studio.json` **View Report**), and asserts that the host `~/.inferyard` directory remains untouched. This task is intentionally excluded from CI workflows.

## Local real-machine Bonsai 2.5 27B UI E2E (not in CI)

To drive a real production `InferYard Studio.app` window end-to-end against an existing local `llama.cpp` (PrismML Fork) (`>= b12232`) runtime and local Ternary Bonsai 2.5 27B (`PTQ1_0` / `PQ2_0`) GGUF weights without downloading assets or mutating `~/.inferyard`, run from the repository root on an unlocked macOS desktop:

```sh
mise run test:studio-ui:bonsai
```

`tests/ui/run_bonsai.py` (`BonsaiRealUITests`) auto-discovers `llama.cpp` (PrismML Fork) (`b12232+`) and local Bonsai 2.5 27B GGUF weights under `~/.inferyard` or Studio `settings.json` (override via `--engine` / `--model` or `INFERYARD_BONSAI_ENGINE` / `INFERYARD_BONSAI_MODEL`), stages them via APFS copy-on-write into an isolated temporary workspace and `HOME`, verifies **Models**, **Engines**, **Services** (standalone launch, live `/v1/chat/completions` probe, real multi-GiB memory reporting, clean stop), and **Benchmarks** (`zh-svg-pelican` -> `studio.json` **View Report**), and asserts that host asset directories and `~/.inferyard` remain untouched.

## Real-machine multi-engine one-click upgrade & run UI E2E

To verify that all Studio-managed engine families on Apple Silicon detect upstream updates, complete one-click upgrades (`UpdateEngine`), re-verify (`engine check`), and run real inference in a production `InferYard Studio.app` window, run from the repository root on an unlocked macOS desktop:

```sh
mise run test:studio-ui:engines     # Full local suite: llama-cpp, mlx-lm, vllm, polystrata
mise run test:studio-ui:engines:ci  # Lightweight CI tier: llama-cpp, mlx-lm, vllm (~202 MB total models)
```

`tests/ui/run_engines.py` (`EnginesRealUITests`) caches small baseline engines and models under `studio/build/engines-ui-cache` and stages an isolated CoW workspace and `HOME`:

| Engine Family | Staged Baseline | One-Click Upgrade Path | Smallest Verification Model | UI Execution Path |
| --- | --- | --- | --- | --- |
| `llama-cpp` | `prism-b10743-adfffbe` | Direct archive download + replaced binary cleanup | `EvoLocal/inferyard-tiny-gemma4-vl-GGUF` on ModelScope (HF fallback, `inferyard-tiny-gemma4-vl-q8_0.gguf` + `mmproj-BF16.gguf`, 63.85 MB) | **Services** (`/v1/chat/completions` HTTP 200) + **Benchmarks** fallback on no-Metal VMs (`zh-svg-pelican` -> `studio.json`) |
| `mlx-lm` | `0.31.1` (managed venv) | In-place `uv pip install --upgrade` (`EngineUpdateActionVenv`) | `EvoLocal/inferyard-tiny-gemma4-vl-MLX-4bit` on ModelScope (HF fallback, 43.41 MB) | **Services** (`/v1/chat/completions` HTTP 200) + **Benchmarks** on Metal Macs (`zh-svg-pelican` -> `studio.json`) |
| `vllm` | `0.30.0+cpu` + `vllm-metal 0.30.0` | Paired macOS arm64 GitHub Release wheels (`EngineUpdateActionVenv`) | `EvoLocal/inferyard-tiny-gemma4-vl` on ModelScope (HF fallback, 95.02 MB) | **Services** (`/v1/chat/completions` HTTP 200) |
| `polystrata` | Local install downgraded to `v0.2.20-poly.4` | Managed 4-stage `prepare-polystrata` reusing CoW `polystrata-data` | Smallest existing local PolyStrata Pack (`strata-*.json`) | **Services** (`/v1/chat/completions` HTTP 200) |

Additional catalog entries (`oMLX`) are verified in the **Engines** catalog view. [hardware-train.yml](../../../.github/workflows/hardware-train.yml) runs `--engines llama-cpp` on weekdays and full `test:studio-ui:engines:ci` (`--lightweight`, 3 engines) on the Sunday weekly sweep via [macos-xcuitest](../../../.github/actions/macos-xcuitest/action.yml), preferring the online and idle `macos-gui` self-hosted macOS ARM64 runner when its desktop is unlocked (and falling back blocked `model e2e` or native UI suites to a single `macos-15` VM when the self-hosted host lock is busy or the desktop is locked), while full `test:studio-ui:engines` (`polystrata` included) stays local-only due to unified memory requirements.

## Local real-machine 5-minute idle pairing expiry UI E2E (not in CI)

To verify that a real production `InferYard Studio.app` window ticks the pairing countdown and automatically transitions across the real 5-minute pairing TTL boundary while completely idle (no mouse/keyboard input), then recovers via **Refresh pairing code**, run from the repository root on an unlocked macOS desktop:

```sh
mise run test:studio-ui:pairing-expiry
```

`tests/ui/run_pairing_expiry.py` (`PairingExpiryRealUITests`) builds a local production `InferYard Studio.app` (or accepts `--app`), prepares an isolated `HOME` and workspace, opens **Add Remote Machine**, verifies autonomous countdown ticking, waits passively across the real 5-minute expiry boundary until the expired state appears and **Copy** disables, clicks **Refresh pairing code** to verify a new code and install-mode commands, and saves `run.json`, `xcodebuild.log`, and `Results.xcresult` screenshots under `studio/build/pairing-expiry-ui-e2e/run-*`.

## Full-surface 10-page native UI E2E

To exercise all 10 Studio pages and core native window interactions in a real production `InferYard Studio.app` with zero external downloads, run from the repository root on an unlocked macOS desktop:

```sh
mise run test:studio-ui:full-surface
```

`tests/ui/run_full_surface.py` (`FullSurfaceUITests`) builds a `-tags release,mygo_noinspector` `InferYard Studio.app` (or accepts `--app`), stages an isolated `HOME` (with a fake `codex` CLI), workspace (synthetic GGUF + directory models and seeded runs/reports/sweeps/agent-bench artifacts), host lock dir, and local HTTP stubs for community/profile/feedback/storage, app update download + SHA-256 verification, and external OpenAI discovery. It drives every page and core dialog/overlay flow deterministically (including running-service popover navigation, Clients/Codex detail & Advanced drawer, Chat thinking toggle / params reset / history search / manual send, Models Recommended / Installed search / Compare Engines / delete-cancel, Reports Agent result & Agent Share Card / Sweep detail / case filter counts & case detail / create-report discard confirm, Optimize llama.cpp Auto-Tune, Leaderboard Official & Community Aggregates / Pelican / Public Profile, My Space profile edit & attachment lightbox, Feedback & Notifications inbox popover, and v9.9.9 update download verification), asserts all 16 required stub receipts (`stub-receipts.json`) and an untouched host `~/.inferyard`, and writes `run.json`, `stub-receipts.json`, `xcodebuild.log`, and `Results.xcresult` under `studio/build/full-surface-ui-e2e/run-*`. This suite runs in [hardware-train.yml](../../../.github/workflows/hardware-train.yml) via [macos-xcuitest](../../../.github/actions/macos-xcuitest/action.yml) (reusing the prebuilt Xcode UI bundle via `--test-without-building`) and in `mise run regress:hardware -- --profile macos-ui` (and `--profile fast`).

## Loopback remote-node native UI E2E

To verify the full remote-machine lifecycle (pairing modal, loopback `inferyardd` join/connect over `127.0.0.1`, remote services, Port Tunnel HTTP connectivity and live remote chat, strict remote log output, closing the tunnel from the footer popover, post-pairing rename persistence, and unpair) in a real production `InferYard Studio.app` with zero external downloads, run from the repository root on an unlocked macOS desktop:

```sh
mise run test:studio-ui:remote-node
```

`tests/ui/run_remote_node.py` (`RemoteNodeLoopbackUITests`) builds a `-tags release,mygo_noinspector` `InferYard Studio.app` (or accepts `--app`), local `inferyardd`, and standalone fake `llama-server` plus a synthetic GGUF v3 model inside isolated Studio and agent directories, verifies the host `~/.inferyard` remains untouched, and saves `run.json`, `xcodebuild.log`, and `Results.xcresult` under `studio/build/remote-node-ui-e2e/run-*`. This suite runs in [hardware-train.yml](../../../.github/workflows/hardware-train.yml) via [macos-xcuitest](../../../.github/actions/macos-xcuitest/action.yml) (with `--test-without-building`) and in `mise run regress:hardware -- --profile macos-ui` (and `--profile fast`).

## Cross-OS native window smoke (Windows UIA & Linux GTK4/AT-SPI)

Release-binary native window smoke runners verify real production Studio windows on Windows and Linux without external pip packages or mutating host `~/.inferyard` (`smoke_common.py` verifies `--help` exits `0` and `--debug-ui` exits `2`, stages an isolated home/workspace with `INFERYARD_SUPABASE_URL=off` and `INFERYARD_CATALOG_URL=off`, validates locale-aware landing navigation controls plus multi-page traversal through Services, Models, and all 5 Settings tabs across up to `2048` accessibility nodes per view with zero leaked keys across all 38 i18n namespaces, and writes `run.json`):

- **Windows UIA (`tests/ui/smoke_windows_uia.py`)**: drives release `inferyard-studio.exe` via PowerShell and built-in .NET `System.Windows.Automation` against MyGo's Win32 UIA (`WM_GETOBJECT`) provider, validates landing controls, navigates Services, Models, Settings, and all 5 Settings tabs via `InvokePattern` / `SelectionItemPattern`, checks expected page markers and zero leaked i18n keys on every step, closes cleanly via `WindowPattern.Close()` / `WM_CLOSE`, and verifies zero leftover `inferyard-studio.exe` / isolated `inferyardd.exe` processes.
- **Linux GTK4/AT-SPI (`tests/ui/smoke_linux_atspi.py`)**: requires `WAYLAND_DISPLAY` or `DISPLAY` (the `weekly-linux-ui` job strips inherited desktop display variables and runs under an isolated `xvfb-run` display with a private `dbus-run-session` and `ATSPI_DBUS_IMPLEMENTATION=dbus-daemon` so `at-spi-bus-launcher` does not require the host systemd user bus), forces `GDK_BACKEND=x11` whenever `DISPLAY` is available, launches release `inferyard-studio` with `GTK_A11Y=atspi` and `NO_AT_BRIDGE=0`, inspects and drives MyGo's GTK4 `MyGoAccessible` tree via `gi.repository.Atspi` (`Action` / `Selection` / `Component` window bounds + `libXtst` XTEST click fallback, auto-expanding the narrow sidebar drawer when tiled below the mobile breakpoint) across landing controls, Services, Models, Settings, and all 5 Settings tabs (returning exit `75` if all Hyprland monitors are DPMS-asleep or falling back to exit `76` when AT-SPI bindings are absent), and verifies graceful `SIGTERM` exit and zero leftover processes.

Both runners accept `--binary`, `--out-dir`, `--locale`, `--timeout`, `--dry-run`, and `--check-desktop`, using exit codes `0` (pass), `1` (fail), `75` (desktop locked/headless), and `76` (unsupported OS or missing AT-SPI bindings). Pure-Python unit tests run on any OS via `mise exec -- python -m unittest discover -s tests/ui -p 'test_smoke_cross_os.py' -v` from `studio/`.
