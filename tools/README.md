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

## Release candidates

The [release helper](release.py) opens a version PR and waits for the owner to merge it through the queue. The resulting product commit stays fixed as `main` advances. Resume an existing PR with its exact version. A merged same-version fix creates a new candidate identity.

The [build workflow](../.github/workflows/release.yml) runs on protected `main`. After the entire candidate run succeeds, pass its candidate **reference** artifact ID to [acceptance](../.github/workflows/release-acceptance.yml). The three native jobs return measurements. The seal job verifies their origin and prints the acceptance artifact ID and a promotion request. Check the product SHA, tag and run links before approving.

Only an authorized maintainer can dispatch [promotion](../.github/workflows/promote-release.yml) with that exact ID and request. A new attempt cannot reuse approval. If the operation stops, inspect the release, tag and draft before dispatching again. For a matching published release, use [recovery](../.github/workflows/recover-release-r2.yml) with the original promotion run ID. A conflicting tag, a draft, or a legacy release without a bound authorization requires owner review. Never move the tag or invent a receipt.

### Owner setup before enabling promotion

- Restrict the `release-acceptance` and `github-release` environments to protected `main`. Keep production keys confined to the latter and restrict changes to workflow files. Set the numeric workflow IDs in `RELEASE_ACCEPTANCE_WORKFLOW_ID`, `RELEASE_PROMOTION_WORKFLOW_ID` and `RELEASE_RECOVERY_WORKFLOW_ID`. Set `RELEASE_APPROVER_IDS` to the approved users' comma-separated numeric GitHub IDs and `RELEASE_APPLE_TEAM_ID` to the expected signing team. Allow the promotion job to create a new version tag and release. Protect existing tags from updates and deletion.
- Reserve isolated self-hosted runners with the `release-offscreen` label. Use the `macos-gui` runner in a secondary Aqua account named by `RELEASE_AQUA_USER`. Provide an interactive isolated Windows session and Linux Xvfb, D-Bus and AT-SPI with a compatible Python interpreter. Install the repository toolchain, GitHub CLI, AWS CLI v2 and Node.js on the runners. The Windows runner and Hub must share a LAN. Set `RELEASE_LAN_PORT` and `RELEASE_TUNNEL_PORT` and provision the acceptance-only Tailscale OAuth client for ephemeral tagged nodes.
- Give acceptance its own **private** relay bucket and scoped credentials. Configure the `RELEASE_PAIRING_*` secrets in the [measurement step](../.github/workflows/release-acceptance.yml), including a base64-encoded random 32-byte key. Enable automatic expiry of abandoned rendezvous objects. Each runner mints its own single-use node key. No shared filesystem is required.
- Use a separate **private** `RELEASE_CLAIMS_BUCKET` on the release account. Keep Bucket Lock enabled for claims, prevent deletion, and exclude claims from expiry. Promotion needs conditional `PutObject` and `HeadObject` on the claims prefix with `RELEASE_CLAIMS_ACCESS_KEY_ID` and `RELEASE_CLAIMS_SECRET_ACCESS_KEY`. Recovery uses separate read-only `RELEASE_CLAIMS_READ_*` credentials. A [bucket lock conflict](https://developers.cloudflare.com/r2/api/s3/conditional-operations/) can precede a failed precondition. Only a successful first write followed by a rejected duplicate and a matching readback can authorize promotion. If readback fails, check publication state before a fresh dispatch. Never grant the public download publisher access to either private bucket. Keep the existing account budget, CDN and CORS configuration. Publication, recovery and deferred cleanup share the same writer lock.

External callers, including Lody `inferyard-pre-release-ci-full-v1`, must replace `candidate_only=true` and branch dispatches with the [pinned dispatch and fetch commands](../.agents/skills/release/SKILL.md). Use the exact run and attempt. Local inspection does not authorize publication.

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
  - `fetch-ci` checks the requested attempt and full product SHA before staging scripts for local inspection. Use the [identity verifier](release_identity.py) on the original ZIP for formal evidence.
  - `mise run release:candidate -- serve --dir <dir> --ttl 1800` exposes a read-only LAN HTTP relay (with auto-shutdown TTL) for no-proxy LAN peers such as Windows test hosts, staging both UI smoke scripts and `scripts/release_gate_peer.py` (cross-platform LAN & `tsnet` peer join/probe/connect runner).
- `tsnet:mint-key` (L4, `tools/mint_tsnet_key.py`) stores Tailscale OAuth Client credentials in macOS Keychain (or a `0600` JSON file) and mints short-lived single-use `ephemeral` + `preauthorized` auth key files (`tag:inferyard-ci`) for cross-network `tsnet` E2E without keeping persistent keys on remote hosts.
- Run `mise run test:release:r2-smoke` to verify R2 `latest.json`, 3-platform Studio/CLI/`inferyardd` assets, `SHA256SUMS`, installers, and GitHub Releases fallback, or `mise run test:engines:r2-smoke` for Tier 2 engine mirror health. Use `mise run check:r2-budget` and `mise run sync:r2-engines` (backed by `mise run export:engine-mirror-manifest`) for account-wide `<= 9.0 GB` R2 governance and Tier 2 engine mirroring. For cross-OS physical multi-node runs (macOS / Linux / Windows), follow `.agents/skills/multi-platform-e2e/SKILL.md`.
- **Hardware Verification Train, Engine Radar & Catalog Security (`.github/workflows/hardware-train.yml`, `.github/workflows/engine-radar.yml`, `.github/workflows/catalog-security.yml`, `tools/engine_gate/pipeline.py`, `tools/daily_ops_preflight.py`)**: three decoupled `workflow_dispatch` pipelines owned by Lody scheduling (`01:35 BJT` daily, Sunday BJT weekly full sweep + R2 GC + Linux/Windows native UI smoke, plus daytime `mode=delta-nonintrusive` Linux/Windows rolling checks) with zero cross-OS barriers. Dedicated macOS self-hosted runner labels prevent cross-host job stealing: `[self-hosted, macOS, ARM64, macos-build]` (`release.yml`), `[self-hosted, macOS, ARM64, macos-gui]` (`hardware-train.yml` + `.github/actions/macos-xcuitest`), and `[self-hosted, macOS, ARM64, macos-metal]` (`engine-radar.yml`), alongside `[self-hosted, Linux, X64]` and `[self-hosted, Windows, X64]` (probed via `secrets.RUNNER_STATUS_TOKEN` or `vars.ENGINE_GATE_*_RUNNER` / `vars.MACOS_SELF_HOSTED_RUNNER`). Offscreen macOS runners managed by `aquarun` isolate per-runner `INFERYARD_HOST_LOCK_DIR` to avoid cross-user `/var/tmp` lock contention while keeping host desktop sessions untouched. In `engine-radar.yml`, `finalize` uses optional GitHub App Token credentials (`ENGINE_RADAR_APP_ID` / `ENGINE_RADAR_APP_PRIVATE_KEY`) to publish promotion PRs and surfaces `AUTO_HEAL` exit `2` via deduplicated GitHub issues and step summary notices without failing the workflow job. Run `mise run ops:preflight` to inspect the latest `hardware-train.yml` and `engine-radar.yml` runs, website CI, `AUTO_HEAL` issues, and `06:30 BJT` curfew status in one shot.
- In unified PR & Merge Queue CI (`studio-check.yml`), `pull_request` runs tiered L0/L1 (`-short`, cached), governance, contracts, Python tooling/Ruff, and affected L2 packages (with `release_version_only`, `engines_verified_only`, and `docs_only` fast paths), while `merge_group`, `workflow_dispatch`, and the `ci:full` PR label run full L2, `-race`, 3-target matrix cross-compilation, and Windows checks; pushes to `main` warm Go and `uv` caches via `main-cache-warm.yml`.
- `mise run review:probe -- [--probes-dir <dir>] [--mount <repo_rel>=<ext>] [--race] -- <go test args>` runs targeted read-only Go review probes (`tools/review_probe.py`), reusing the host `GOCACHE` while isolating `TMPDIR` and `-overlay` probe files outside the checkout and failing with exit code `3` if the repository working tree changes.
