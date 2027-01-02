# Checkout development tools

Run from the repository root with [mise.toml](../mise.toml):

```sh
mise run dev
mise run dev:rebuild
mise run dev:stop
```

## What it does

- **`mise run dev`**: builds pure-Go Studio (`go build`) into `.inferyard-dev/bin/`, initializes a branch-scoped workspace via `go run ./cmd/inferyard init` if needed, stops any previously recorded dev Studio, and launches Studio bound to `.inferyard-dev/`.
  - Settings, window state, and workspaces live under `.inferyard-dev/profiles/<branch>/` so user release settings are never touched.
  - Downloaded models and engines live under `.inferyard-dev/assets/` and are shared across branches and rebuilds.
- **`mise run dev:rebuild`**: creates a fresh profile directory for the current branch while preserving previous profile history and shared `.inferyard-dev/assets/`.
- **`mise run dev:stop`**: sends a graceful shutdown signal to the recorded dev Studio process (which drains active work and stops its owned engine).
- **`mise run dev -- --prepare-only`**: builds Studio, verifies `--help`, and initializes the workspace without opening a window.

Development flags (`--dev-profile`, `--dev-assets`, `--dev-ro-models`, `--dev-ro-engines`, `--dev-label`, `--dev-status`) are excluded from `-tags release` builds.

## Shared dev assets

Writable downloaded models and engines are resolved in this order:

1. `mise run dev -- --assets <dir>` or a non-empty `INFERYARD_DEV_ASSETS=<dir>`, with the flag winning.
2. When running from a linked `git worktree`, the main checkout's `.inferyard-dev/assets`
   is reused automatically if it already exists as a real directory.
3. Otherwise this worktree's own `.inferyard-dev/assets`.

By default, `mise run dev` also mounts existing production Studio models (`models/` and configured `extra_models_roots`) and `engines/` **read-only** via `--dev-ro-models` and `--dev-ro-engines` (reading production `settings.json`, falling back to `~/.inferyard/workspace`). Dev Studio can load and run those models and engines immediately without re-downloading, while new downloads write to `.inferyard-dev/assets/` and deletion or in-place venv upgrades against read-only production directories are blocked. Pass `mise run dev -- --isolated` (or set `INFERYARD_DEV_ISOLATED=1`) to start without production assets.

Symlinked assets roots, or symlinked `models` / `engines` subdirectories, are rejected.
Profiles, `launcher.lock`, and `session.json` always stay inside the current worktree's
`.inferyard-dev/`, so parallel worktrees keep isolated state. `--assets` and `--isolated` cannot be
combined with `stop`.

## Release workflow

The [release helper](release.py) bumps `studio/VERSION` + `CHANGELOG.md`, opens a release PR against `main`, and optionally enables `--auto-merge` and `--dispatch`es [release.yml](../.github/workflows/release.yml) once merged.

[release.yml](../.github/workflows/release.yml) runs on `main` via `workflow_dispatch`:
1. Validates `version`, `CHANGELOG.md`, `source_commit` ancestry on `main`, and unused tag.
2. Builds all three Studio targets plus 5-target standalone CLI/`inferyardd` binaries in parallel (`-buildvcs=true`), runs concurrent macOS DMG + CLI Apple notarization (`macos_sign.py`), verifies macOS DMG and Windows Inno Setup install/uninstall, and uploads per-platform artifacts (`compression-level: 1`). Physical-device native UI acceptance is owned solely by `hardware-train.yml` (local ad-hoc package inspection remains available via [release_acceptance_platform.py](release_acceptance_platform.py)) so offline self-hosted nodes never stall releases.
3. Generates `SHA256SUMS` + `latest.json` (`release_manifest.py`), prunes aged superseded R2 release directories (`publish_r2_release.py prune-old`), runs a read-only R2 budget + anti-downgrade check (`publish_r2_release.py publish --check-only`), cleans up any stale same-tag draft (`release_promote.py cleanup-stale-draft`), publishes GitHub Release (or Draft when `draft=true`; pass `promote_from_run_id` to promote a verified draft run's exact originals without rebuilding), idempotently syncs to Cloudflare R2, and verifies `latest.json` convergence, CORS headers, `SHA256SUMS`, and concurrent `HEAD` checks via [release_post_verify.py](release_post_verify.py).

For an already-published GitHub Release whose R2 sync failed, run [recover-release-r2.yml](../.github/workflows/recover-release-r2.yml) (`tag`, default `apply=false` dry-run), which uses `publish_r2_release.py recover` + `release_post_verify.py`. Stale superseded R2 release directories are pruned asynchronously once `latest.json` has aged past the 600s CDN safety window (during next release preflight or `sync-r2-engines.yml`).

## Fast PR gate & unified regression entrypoints

```sh
mise run test:changed
mise run test:unit
mise run check:fast
mise run regress:fast
mise run test:integration
mise run test:e2e
mise run regress:local
mise run regress:hardware -- --list
mise run lint:arch
```

- `mise run lint:arch` runs Pluvy (`v0.0.8`) against `.pluvy/pluvy.json` (unified Go + Python policy covering business-domain responsibility owners, module placement rules, Go import boundaries, Python flow handling/annotations/signatures/wildcard imports/assertions, plus shared boundary, guarded projection, unused-parameter hygiene, suppression guard, and test integrity; `architecture.object_model` stays without `paths` because Go packages and Python tooling are function-oriented); CI also runs `--base` for `test.deletion`.
- `test:changed` (L0, `tools/test_changed.py`) runs cached `-short` checks only for files/packages changed locally (or against `--base <ref>`).
- Local Go test batches share a temporary build cache until the batch exits. This keeps artifacts from old revisions and disposable source trees out of the developer's regular cache. Use the batch entry in [mise.toml](../mise.toml) for custom regression scripts.
- `test:unit` (L1) runs `-short` pure Go unit tests across core and Studio. `regress:fast` (L1) adds `check:fast` (`lint`, `lint:arch`, `schemas`, `check:benchmarks`, `check:models`, `check:engines`, `check:governance`, `lint:studio`, `test:go-core:short`, `test:studio:short`) plus `test:tools`.
- `test:integration` (L2) runs full non-`-short` Go unit and integration tests.
- `test:e2e` (L3) runs Studio real-CLI boundary E2E (`test:studio:e2e`) plus Go `-race` suites (`test:go-core:race`, `test:studio:race`). `regress:local` combines `regress:fast`, `test:integration`, and `test:studio:e2e`.
- `regress:hardware` (L4, `regress_hardware.py`) orchestrates opt-in local real-hardware, cross-OS remote-node, native UI smoke, and published R2 release checks (`--list`, `--dry-run`, `--profile fast|macos-ui|cross-os|release-gate|post-release|heavy|all`, `--only <suite>`, `--platform darwin|linux|windows`, `--summary-json <path>`, `--strict-skips`). Suites follow four-state exit codes (`0` PASS, `75` SKIPPED_BUSY, `76` SKIPPED_OFFLINE, other FAIL). `release-gate` covers pre-release candidate checks (local hardware suites + Tier 2 `engines-r2-smoke`) without touching published `latest.json`; `post-release` runs `test:release:r2-smoke` and `test:engines:r2-smoke` for an already public release.
- `release:candidate` (L4, `tools/release_candidate.py`) prepares and distributes unreleased 3-platform candidate builds pinned to one exact `source_commit`:
  - `mise run release:candidate -- build --out <dir> --targets darwin-arm64,windows-amd64,linux-amd64` cross-compiles `-tags release,mygo_noinspector` Studio, CLI, and `inferyardd` binaries locally with `SHA256SUMS` and `candidate-manifest.json`.
  - `fetch-ci` downloads a `release.yml` run's platform artifacts (`--run-id`, flattening `studio-dist-*` directories) or a Draft Release (`--tag`), writes local `SHA256SUMS` and `candidate-manifest.json`, and stages UI smoke scripts for local inspection.
  - `mise run release:candidate -- serve --dir <dir> --ttl 1800` exposes a read-only LAN HTTP relay (with auto-shutdown TTL) for no-proxy LAN peers such as Windows test hosts, staging both UI smoke scripts and `scripts/release_gate_peer.py` (cross-platform LAN & `tsnet` peer join/probe/connect runner).
- `tsnet:mint-key` (L4, `tools/mint_tsnet_key.py`) stores Tailscale OAuth Client credentials in macOS Keychain (or a `0600` JSON file) and mints short-lived single-use `ephemeral` + `preauthorized` auth key files (`tag:inferyard-ci`) for cross-network `tsnet` E2E without keeping persistent keys on remote hosts.
- Run `mise run test:release:r2-smoke` to verify R2 `latest.json`, 3-platform Studio/CLI/`inferyardd` assets, `SHA256SUMS`, installers, and GitHub Releases fallback, or `mise run test:engines:r2-smoke` for Tier 2 engine mirror health. Use `mise run check:r2-budget` and `mise run sync:r2-engines` (backed by `mise run export:engine-mirror-manifest`) for account-wide `<= 9.0 GB` R2 governance and Tier 2 engine mirroring. For cross-OS physical multi-node runs (macOS / Linux / Windows), follow `.agents/skills/multi-platform-e2e/SKILL.md`.
- **Hardware Verification Train, Engine Radar & Catalog Security (`.github/workflows/hardware-train.yml`, `.github/workflows/engine-radar.yml`, `.github/workflows/catalog-security.yml`, `tools/engine_gate/pipeline.py`, `tools/daily_ops_preflight.py`)**: three decoupled `workflow_dispatch` pipelines owned by Lody scheduling (`01:35 BJT` daily, Sunday BJT weekly full sweep + R2 GC + Linux/Windows native UI smoke, plus daytime `mode=delta-nonintrusive` Linux/Windows rolling checks) with zero cross-OS barriers. Dedicated macOS self-hosted runner labels prevent cross-host job stealing: `[self-hosted, macOS, ARM64, macos-build]` (`release.yml`, with `macos-15` hosted fallback), `[self-hosted, macOS, ARM64, macos-gui]` (`hardware-train.yml` and `.github/actions/macos-xcuitest`), and `[self-hosted, macOS, ARM64, macos-metal]` (`engine-radar.yml`), alongside `[self-hosted, Linux, X64]` and `[self-hosted, Windows, X64]` (probed via `secrets.RUNNER_STATUS_TOKEN` or `vars.ENGINE_GATE_*_RUNNER` / `vars.MACOS_SELF_HOSTED_RUNNER`). Offscreen macOS runners managed by `aquarun` isolate per-runner `INFERYARD_HOST_LOCK_DIR` to avoid cross-user `/var/tmp` lock contention while keeping host desktop sessions untouched. In `engine-radar.yml`, `finalize` uses optional GitHub App Token credentials (`ENGINE_RADAR_APP_ID` / `ENGINE_RADAR_APP_PRIVATE_KEY`) to publish promotion PRs and surfaces `AUTO_HEAL` exit `2` via deduplicated GitHub issues and step summary notices without failing the workflow job. Run `mise run ops:preflight` to inspect the latest `hardware-train.yml` and `engine-radar.yml` runs, website CI, `AUTO_HEAL` issues, and `06:30 BJT` curfew status in one shot.
- In unified PR & Merge Queue CI (`studio-check.yml`), `pull_request` runs tiered L0/L1 (`-short`, cached), governance, contracts, Python tooling/Ruff, and affected L2 packages (with `release_version_only`, `engines_verified_only`, and `docs_only` fast paths), while `merge_group`, `workflow_dispatch`, and the `ci:full` PR label run full L2, `-race`, 3-target matrix cross-compilation, and Windows checks; pushes to `main` warm Go and `uv` caches via `main-cache-warm.yml`.
- `mise run review:probe -- [--probes-dir <dir>] [--mount <repo_rel>=<ext>] [--race] -- <go test args>` runs targeted read-only Go review probes (`tools/review_probe.py`), reusing the host `GOCACHE` while isolating `TMPDIR` and `-overlay` probe files outside the checkout and failing with exit code `3` if the repository working tree changes.
