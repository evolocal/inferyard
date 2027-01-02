# Changelog

## 0.0.82

- No upgrade steps are required. This release contains no database migrations, manifest, or recommendation format changes; existing workspaces and local daemon state are unaffected. The changes focus on the public release delivery pipeline, CI, and small daemon and benchmark-driver fixes.

- Recover and mirror GitHub-published release assets on Cloudflare R2 without republishing: missing assets are backfilled idempotently, already-published releases can be synced read-only, and the public `latest.json`, CORS headers, `SHA256SUMS`, and asset reachability are verified after every publish. (#992, #993, #994, #998)

- Preflight Cloudflare R2 capacity, access, and public CDN health before publishing, refuse to publish an older release over a newer one, and automatically retire superseded Studio release directories and prune outdated engine blobs (engine blob grace period reduced from 14 days to 1). (#991, #995, #1005)

- Streamline the release pipeline into a single `Release` workflow dispatched on `main` from a pinned merged source commit, keeping optional three-platform native UI acceptance (`run_device_acceptance`) for larger releases. (#997, #1001, #1005)

- Fix Windows parity when tracking the local `inferyardd` daemon: extracted daemon home paths are normalized, and orphaned Dima daemon processes are reaped so stale daemons cannot hold locks or block engine updates after previous sessions. (#996, #1003)

- Make `pi` and `dsh` external benchmark drivers usable for real-machine agentbench runs. (#1000)

- Speed up PR and Merge Queue CI, prune stale caches, clean R2 staging before sync, and consolidate repository hygiene checks into a single Python entrypoint. (#999, #1006, #1008)

## 0.0.81

- **Before upgrading**, let active local jobs finish and shut down any running `inferyardd` normally. The new daemon automatically upgrades `node.db` from schema v2 to v4. Back up the daemon state before upgrading if you need to roll back to v0.0.80. Existing workspaces remain on database schema v6. (#947, #958)
- **Linux Studio users upgrading from v0.0.80** should install the full desktop archive to get the matching `inferyardd` binary. The previous built-in updater only replaces Studio and the CLI. (#951, #954)
- Update scripts that consume recommendation JSON. `model-catalog-recommendation.v2` replaces `spotlight` with `frontier.points`, and `starter-recommendation.v2` replaces the single recommended model and `alternatives` with a `frontier` array and recommendation roles. (#957)
- Regenerate existing ABAB tuning plans with the ABBA schedule. Tuning comparisons now require ABBA and can return `leaning` when the evidence does not confirm a win. (#956, #969)
- Add a non-empty `metadata.predicts_workload` to standalone benchmark bundles and `predicts_workload` to external evaluation manifests. Agent scenario catalogs and definitions require both English and Simplified Chinese descriptions. (#955)
- Review custom PolyStrata installations that relied on automatic discovery of `Strata-data`. PolyStrata now looks for its own `PolyStrata-data` or local `data` directory. (#984)
- Bundle `inferyardd` with desktop distributions and enable local daemon supervision by default in Studio. Share engine supervision across Studio, CLI benchmarks, AgentBench, tuning, and parameter sweeps. (#947, #951, #954, #961, #970)
- Track engine worker processes, report unexpected service exits, and show live resident memory usage. Protect services with active CLI leases and coordinate port allocation across clients. (#947, #958, #971)
- Recommend models using hardware-specific speed and memory estimates, task pass rates, and evidence confidence. Compare the fastest, highest-pass-rate, lowest-memory, and balanced options on a Pareto frontier. Set the minimum pass rate with `inferyard catalog recommend --quality-floor`. (#952, #957)
- Add configurable cooldown periods and thermal checks to tuning comparisons. Account for baseline drift, throttling, and clock frequency changes before applying tuned settings. (#956, #969)
- Clarify what each benchmark predicts and present `zh-core` as a proxy for Chinese instruction reliability. Keep task pass rates separate from speed and resource measurements. (#955)
- Let users select a compatible engine in One-Click Run. Prefer an installed engine when available and show engine choices for the selected local or remote node. (#984)
- Distinguish Strata and PolyStrata packs throughout Studio. Align model scanning with launch validation, recognize additional Qwen4 MTP layouts, and prevent downloads or retries for one engine family from blocking the other. (#984)
- Support `strata-glimmer` runtime discovery and model preparation for Muse-Glimmer GGUF models. Recognize compatible Strata installations when selecting an engine. (#980, #984)
- Extend Linux Studio support to GTK 4.6 and later, including Ubuntu 22.04 LTS and Debian 12, with MyGo v1.0.0-beta.20. The existing Linux x86-64 desktop archive covers these distributions. (#983)
- Honor `/NOICONS` during silent Windows Studio installation to suppress Start Menu shortcuts. Combine it with `/TASKS="!addtopath"` to leave the user PATH unchanged. Default installations continue to create a Start Menu shortcut. (#987)
- Add Qwen3.5 4B, 9B, and 35B-A3B Q4_K_M GGUF variants with llama.cpp benchmark results from an Apple M5 Pro with 64 GB of unified memory. (#968)
- Add Dima coding-agent benchmark results for 14 model variants across Qwen4-35B-A3B, Ornith-1.5-35B-A3B, NemoChonk Nano 95B-A7B Preview, and Nemotron Labs Cascade 3. All 14 runs passed all five task assertions at the 200K context tier on an Apple M5 Pro with 64 GB of unified memory. Include oMLX `zh-core` and `zh-os-ops` results for Nemotron Labs Cascade 3 MLX 4bit. (#972, #973, #974, #978, #989)
- Add Codex CLI 0.180.0 benchmark results for 14 model variants across Qwen4-35B-A3B, Ornith-1.5-35B-A3B, NemoChonk Nano 95B-A7B Preview, and Nemotron Labs Cascade 3. All 14 runs passed all five task assertions at the 200K context tier on an Apple M5 Pro with 64 GB of unified memory. Thirteen used Splash 1.9.3 with native Responses support, and one used oMLX 0.8.5 through the Responses-to-Chat bridge. (#981, #982, #985)
- Improve vLLM engine verification on low-memory CUDA GPUs with a dedicated multimodal test fixture and hardware-aware memory allocation. (#986)
- Reduce false external-traffic warnings during local and remote benchmarks. Fix overlapping secret redaction, wildcard port collisions, and cross-user host locking. (#950, #966)

## 0.0.80

- **Before upgrading**, let active local jobs finish and shut down any running v0.0.79 `inferyardd node serve` process normally before starting the new daemon. The previous daemon does not support the new shutdown handshake. If you use a custom socket directory, make sure it is private to your user account. Existing v0.0.79 workspaces remain on database schema v6. (#934)
- Review custom NInfer configurations that specify `metal`. Configuration validation now rejects this unsupported backend. (#933)
- Add protocol and version checks for the local daemon, reconnect clients after daemon restarts, and improve service retention when clients disconnect. Add `inferyardd node shutdown` and an optional `--idle-timeout` for `inferyardd node serve`. Protect active services, leases, and jobs from accidental shutdown. (#934)
- Restrict local daemon files and sockets to the current user on Windows. Verify local peer identities and socket directory permissions on macOS and Linux. (#934)
- Add unified memory and disk preflight checks for local and remote model launches and benchmarks. Studio can suggest smaller variants, switch nodes, or adjust context length when memory is limited. Record explicit memory overrides in reports and community submissions. (#920)
- Improve diagnostics for out-of-memory errors, model preload failures, and startup timeouts. Skip redundant benchmark attempts after a startup failure with the same configuration and an equal or larger context. (#920)
- Support NInfer v4 containers while retaining v2 and v3 compatibility. Add Neutrino-2 with Windows CUDA benchmark results from an RTX 4060 Laptop GPU with 8 GB of VRAM. (#918, #919)
- Add Mistral 5 Nano (NemoChonk 95B-A7B-Preview) in UD-Q2_K_XL, UD-IQ2_XXS, and UD-IQ3_XXS GGUF variants, with zh-core and zh-os-ops results from an Apple M5 Pro with 64 GB of unified memory. (#921, #927)
- Refresh the verified engine catalog independently of application releases with `inferyard engine refresh`. Keep cached and bundled catalog data available for offline use. (#932)
- Align engine feed validation and version compatibility checks across Studio and the CLI. Redact credentials from feed errors and store URL digests in new Studio cache entries. Existing cache entries remain readable. (#945)
- Speed up service discovery, process tracking, GGUF metadata scanning, and engine readiness checks. (#928)
- Preserve partial assertion scores for completed agent benchmarks, correct ABBA tuning decisions for lower-is-better metrics, and account for accuracy when ranking long-context models. (#929)
- Improve Windows benchmark environment assessment, GPU matching, and model recommendations. Strengthen model security checks and limit repeated remote pairing failures by client IP. (#931)
- Fix community leaderboard aggregation for fractional memory medians and context tiers. Improve expired-session handling and validate SVG content before sharing. (#923, #931)
- Fix failed model download cleanup, remote job tracking, and benchmark resume detection. Remove corrupted cached engine archives reliably on Windows. (#933, #940)

## 0.0.79

- **Before upgrading**, back up your workspace if you may need to return to v0.0.78. On first open, InferYard automatically migrates `workspace.db` from schema v5 to v6. The previous release cannot read the upgraded database. (#900)
- Add `zh-vision` with 30 multimodal tasks covering OCR, charts, table layouts, spatial reasoning, and multi-image analysis. Support `mmproj` companions and `mlx-vlm` serving. (#897)
- Support multi-turn tool calls on the local MLX server, exclude auxiliary GGUF files from model discovery, and use the recommended context size for each evaluation suite. (#913)
- Fix vLLM startup on macOS Metal for models that use a single KV cache region by limiting the default GPU memory allocation. (#916)
- Add Ornith-1.5-35B-A3B and Nemotron-Labs-Cascade-3-30B-A3B to the catalog. Include new Apple Silicon tuning and vision benchmark results. (#898, #901, #914)
- Include structured hardware specifications in community submissions and open the selected leaderboard track directly from Studio. (#899)
- Reduce workspace database storage overhead and limit sensor polling frequency on macOS. (#900)
- Allow more time for remote connections over Tailscale relays and detect supported Codex CLI flags during agent benchmarks. (#907, #912)
- Improve vision engine discovery and companion file matching across platforms. (#910)
- Update verified engine versions to ninfer 2026-12-29.4 and strata v0.2.46. (#908, #911)

## 0.0.78

- fix(provisioning,ui): raise runtime version query timeout floor and prioritize invokable Windows UIA targets (#893)
- chore(engines): promote verified upgrades (llama-cpp-upstream b13759, splash 1.9.3, ninfer 2026-12-28.8) (#891)
- test(studio): decouple Splash update evaluation test from verified catalog version (#890)
- fix(studio,ui): stabilize drawer close click, scroll offset retry, and tunnel port test (#889)
- fix(ui-e2e): match current UID session in macOS desktop preflight (#888)
- fix(hostlock,ui): honor INFERYARD_HOST_LOCK_DIR centrally and avoid WebView scroll hit-point traps (#887)
- chore(pluvy): scope policy to production sources, cover extension examples, deepen import boundaries, and prune dead Go helpers (#886)
- chore(pluvy,ci): upgrade to v0.0.8, unify Go/Python policy, and expand gates (#885)
- fix(modelguard): avoid false positives on official XML tool templates and add benign corpus gate (#883)
- feat(eval,studio): add end-to-end URL preflight, security audit, and one-click run/eval (#884)
- fix(studio): right-align chat sidebar nav count and streaming indicator (#882)

## 0.0.77

- test(studio,chat): wait for bus chat.updated seq before waking hidden page (#880)
- chore(engines): promote verified upgrades (llama-cpp-upstream b13735, omlx 0.8.10.dev1) (#878)
- fix(studio,version): parse and compare PEP 440 dev and prerelease engine versions (#877)
- fix(studio): preserve concurrent live memory refresh and Windows fake server chat e2e (#876)
- chore(engines): promote verified upgrades (llama-cpp-upstream b13733, ninfer 2026-12-27.9) (#875)
- fix(studio,ui): refine Agent label copy and installed card micro-badge layout (#874)
- fix(studio): address newcomer UX audit across chat, SVG reports, services, models, and benchmark ETA (#873)
- feat(catalog,studio): add Agent Ready category and Community-Tuned column (#872)
- test(clientconnect,e2e): add Studio gateway E2E and live client contract tests (#871)
- fix(studio,l10n): rename zh-Hans benchmark workspace copy from 跑分测评 to 模型测评 (#870)
- fix(studio,ui): repair macOS UI E2E and Linux AT-SPI XTEST smoke navigation (#869)
- feat(studio,design): streamline Day-0 newcomer UX and enforce zero-capsule visual hierarchy (#868)
- fix(studio): address round-2 UX audit findings across services, chat, models, and reports (#867)
- feat(studio): resolve Wave 1-3 UX bottlenecks across chat, memory, eval, tune, and services (#866)
- fix(studio): optically align macOS traffic lights with back and sidebar toggle buttons (#865)
- feat(studio): compact agent clients dock and add terminal logo selectors (#864)
- fix(studio): suppress outdated venv updates in evaluateEngineUpdates (#863)
- fix(gguf,studio,provisioning): gate inkling2/muse-glimmer llama.cpp compatibility, prefer official llama.cpp, and preserve log tail root cause (#861)
- feat(studio): show Agent clients dock on Overview for running services (#860)
- fix(studio): scope download tasks to engines/models pages and auto-hide completed items (#862)
- fix(studio): align quick-start model badges, action buttons, and metadata (#859)
- chore(deps): update github.com/egoist/mygo to v1.0.0-beta.17 (#858)
- fix(ci,studio,engine-gate): repair daily CI regressions and Splash draft discovery (#857)
- fix(studio): align control heights, empty services headers, and sidebar labels across pages (#854)
- chore(engines): promote verified upgrades (llama-cpp-upstream b13722, ninfer 2026-12-26.9) (#855)
- fix(agents,studio): repair local agent launches, add Agent Ready badges and terminal selector (#852)
- fix(studio): align workbench cards, model picker popups, and cross-page visual layouts (#853)
- feat(security,studio): add ModelGuard anti-poisoning defense, 6 kernel gates, CLI audit, and Studio UX (#850)
- fix: eliminate wave-1 hardcoding bugs, unify credential redaction, and align topology (#851)
- feat(studio): localize auto-tune pending items, skip reasons, and progress details (#849)
- feat(studio): overhaul first-run UX, wide-screen layouts, Agent connect dock, and visual polish (#848)
- feat(governance): adopt century maintenance standard, executable topology, and zero-comment tests (#847)
- fix: eliminate 49 silent-failure vulnerabilities across core, proxy, adapters, community, and studio (#845)
- test(studio): harden Studio E2E UI coverage, headless matrix, and CI gates (#846)

## 0.0.76

- test(studio): align native UI E2E suites and cross-OS smoke with recent Studio updates (#843)
- fix(tools): allow injecting PNG normalizer in org avatar tests without uv/Pillow (#842)
- chore(engines): promote verified upgrades (llama-cpp-upstream b13712, splash 1.9.2) (#841)
- fix(ci,tests): stabilize Windows/Linux test races, unpin Splash version, and adapt XCUITests to 5-tab Settings (#840)
- style(studio): align all pages with DESIGN.md and token design system (#839)
- feat(clients): add Ollama-style Services Apps tab and inferyard launch CLI (#838)
- feat(observability): add structured logging, preserve root causes, and split runtime/remotenode hotspots (#835)
- refactor(deps): replace BurntSushi/toml, go-isatty, and redaction regexp2 with stdlib (#836)
- refactor(studio): refine Dots Engine legibility, semantics, and frame pacing (#837)
- feat(studio): organize Settings page into 5 focused tabs (#834)
- fix(studio): redesign sidebar model engine popover layout and actions (#833)
- fix(studio): remove excess vertical blank space in update dialog (#832)
- style(studio): eliminate scrollbar and tighten sidebar hardware popover layout (#831)
- fix(studio): deduplicate Start Tuning CTA on empty Reports Tune tab (#830)
- feat(extensions,studio): decouple client connectors and agent bench drivers (magpie, dima, codex, pi, dsh) (#829)

## 0.0.75

- fix(studio): ignore agent-bench result sidecars and stabilize L4 UI tests (#827)
- fix(studio): polish Inset UI, restore icon/button motion, and fix docked-pane UI tests (#826)
- feat(extensions): add pure-stdlib external engine, eval, and tuner support (#825)
- feat(studio): rework sidebar to Inset shell with docked second pane and mobile drawer (#823)
- feat(studio): display official Dima/Codex logos and dedicated agent share card (#824)
- feat(agent-bench): upgrade context-speed to 128K-200K agent interaction benchmark for dima and codex (#821)
- feat(studio,tools): sync and render static Hugging Face org avatars (#822)
- feat(catalog,studio): display publishing org logos and derived base model origin (#820)
- refactor(studio): unify catalog and installed model card style and flat scroll (#819)
- chore(deps): upgrade mygo to v1.0.0-beta.16 and fix L4 macOS UI suites (#818)

## 0.0.74

- fix(engine-gate): classify model geometry/architecture errors as upstream block and fix stale driver paths (#816)
- chore(engines): promote verified upgrades (ninfer 2026-12-24.7) (#815)
- fix(engine-gate): always use pinned tiny ninfer fixture unless overridden by env (#814)
- chore(engines): promote verified upgrades (llama-cpp-upstream b13707, llama-cpp-prism prism-b12397-30256a2, polystrata v0.2.20-poly.18) (#812)
- fix(remotenode): preserve primary mirror error and remote version context on node CLI upgrade failure (#810)
- chore(engines): promote verified upgrades (llama-cpp-upstream b13696) (#811)
- fix(studio-ui): match joined spec line in expectInstalledModelCard (#809)
- refactor(studio): unify installed model card height and scroll layout (#807)
- ci(e2e,r2): unify tiny ModelScope E2E models and budget-guarded Windows R2 staging (#806)

## 0.0.73

- feat(catalog): import 64GB native auto-tune zh-core evidence (#804)
- fix(context-speed): dispatch Splash via local_openai_v1 capability (#803)
- feat(catalog): onboard Muse-Glimmer-1.5-30B with macOS splash and llama.cpp core results (#802)
- chore(r2): enforce latest-only Studio release retention across workflows and tools (#801)
- fix(r2): reconcile target bucket via S3 when Cloudflare usage API lags (#800)
- feat(ninfer): upgrade Windows NInfer track to ninfer-all 2026-12-24.4 with pure-Go 7z extraction (#798)
- data(evidence): backfill launch configs and Qwen4 MTP tuning evidence (#799)
- feat(tuning): propagate baseline speed, changed keys, and evidence launch configs (#797)
- feat(e2e): switch engine-gate and Studio UI tests to <100MB EvoLocal tiny models (#796)
- fix(tuning): detect Studio-managed workspace engines for tune splash (#794)
- fix(splash): sanitize --served-model-name alias when GGUF name contains whitespace or URL delimiters (#793)
- data(evidence): import Splash zh-core Qwen4 lossless results (#795)
- refactor(studio): refine installed model card layout (#790)
- data(evidence): import Splash zh-core Qwen4 results and allow splash engine (#786)

## 0.0.72

- fix(catalog): allow splash engine in model evidence schema (#788)
- fix(studio): animate sidebar toggle button smoothly during collapse and expand (#787)
- fix(splash): preflight PLE/draft and detect cached DFlash2 draft (#785)
- fix(studio): stage sweep smoke bundle and wait for memory reclaim (#784)

## 0.0.71

- fix(platforms): stabilize worker tree observation on macOS (#778)
- fix(engine-gate): unblock Windows mise env and ninfer formal path (#777)
- fix(studio-ui): click tabs and segments at their verified frame (#776)
- chore(engines): promote verified upgrades (llama-cpp-upstream b13666, strata v0.2.41) (#774)
- fix(engine-gate): place work_dir under cache_dir and preserve Windows system env (#773)
- fix(ci,engines): fix Windows engine-gate tests and extend cold engine check timeout (#766)
- chore(engines): promote verified upgrades (llama-cpp-upstream b13665, omlx 0.8.9, polystrata v0.2.20-poly.17) (#765)
- test: add auto-tune engine gate stage, Linux CPU CI gate, and Studio Optimize XCUITest (#764)
- feat(tuning,studio): bring native-grade Auto-Tune to llama.cpp, mlx-lm, and vLLM (#763)
- feat(splash,studio): add native-grade Splash auto-tuning, CLI, provenance, and top-level Tune flow (#762)
- feat(splash): integrate Splash inference engine across core, Studio, and engine-gate (#761)
- style(studio): declutter UI chrome, catalog cards, and table selection (#760)
- fix(studio-ui): switch to ASCII keyboard layout before XCUITest keystrokes (#759)
- feat(strata,studio): integrate Strata auto-tuning, tuned community upload, and top-level Tune flow (#758)
- fix(mlx): enable in-memory APC by default for standalone mlx_vlm.server (#756)
- fix(strata): record the selected release for default installs (#757)
- chore(engines): promote verified upgrades (llama-cpp-upstream b13642, strata v0.2.40) (#755)
- fix(engine-gate): base promotion PR branch on latest origin/main (#754)

## 0.0.70

- fix(engine-gate,platforms): gate strata CUDA by 12 GiB VRAM and widen unloaded 16 GiB RAM headroom (#751)
- fix(ci): harden daily preflight, single-active engine-gate issue lifecycle, and redaction (#750)
- fix(studio): keep download task actions right-aligned and unify error banner (LOCA-32) (#749)
- feat(studio): let the Magpie plugin offer the current model (#748)
- fix(e2e): wait for async post-upgrade asset refresh in TestRemoteNodeUnifiedUXLifecycle (#747)
- fix(ci): harden no-proxy Windows checkout, Linux E2E reasoning mode, strata triage, and UI E2E (#745)
- fix(ci): resolve daily CI regressions on Windows tests, Linux E2E, and macOS mise (#743)
- chore(engines): promote verified upgrades (llama-cpp-upstream b13638, llama-cpp-prism prism-b12389-d9963a7) (#741)
- fix(studio): make connecting to Magpie accurate and easy to follow (#739)
- fix(ci): invoke node pull for .mjs feedback scripts in daily_ops_preflight (#740)
- ci: unify daily big CI, speed up PR caching, and add preflight ops helper (#738)
- chore(engines): promote verified upgrades (llama-cpp-upstream b13604) (#733)
- fix(engines): handle bot anti-recursion action_required checks during auto-merge (#737)
- feat(engines): auto-merge verified manifest promotion PRs and sync R2 immediately (#736)
- perf(engines): stage changed Windows/Linux candidate artifacts via ephemeral R2 mirror (#735)
- perf(engines): prefetch bounded Windows candidate artifacts and cap prepare timeout (#734)
- perf(engines): add verified SHA256 archive cache for PrepareEngine and keep runner worktrees clean (#732)
- feat(engines): 10x+ faster pipelined engine gate and zero-agent fixed daily GitHub workflow (#731)
- refactor(engine): decouple engine integrations via unified driver contract and manifest (#730)
- fix(engines): harden Linux Strata extraction, R2 retries, issue diagnostics, and promote polystrata v0.2.20-poly.16 (#729)
- chore(engines): upgrade verified engines and harden integration gate (2026-12-22) (#726)
- fix(catalog,studio): stabilize recommendations and add same-family awareness (LOCA-27) (#725)
- feat(platforms,studio): discover external Ollama/HF/LM Studio models and local engines (LOCA-25) (#724)
- fix(strata): clean up failed install dirs and classify feed check errors (#723)
- feat(engines): add verified engine catalog, 7-engine integration gate, and self-healing upgrade workflow (#722)
- style(studio): unify dropdowns, popovers, and syntax-highlighted code blocks (#721)
- feat(community,studio): share sanitized launch configs and add one-click inferyard:// launch (#720)
- chore(release-gate): harden L4 peer runner, OAuth tsnet key minting, and join error reporting (#719)

## 0.0.69

- fix(test): restore Windows community profile JSON tags and portable TMPDIR assertion (#717)
- fix(studio): preserve CA fingerprint suffix in DefaultHubTSNetHostname for long hostnames (#716)
- fix(studio): resolve release-gate UI blockers, overlay click drops, and pairing switch latency (#715)
- docs(studio): drop macOS dmg installation line from README (#714)
- test(studio,tools): add cross-network tsnet real-machine E2E gate (#712)
- feat(studio): add embedded Tailscale (tsnet) cross-network node support (#710)
- feat(studio): streamline post-download model discovery and launch paths (LOCA-24) (#711)
- feat(release): support pre-release 3-platform candidate gating (#709)

## 0.0.68

- fix(ci): avoid pipefail SIGPIPE false negatives in PR scope detection (#707)
- refactor: cut inferyard codebase by >50% and dismantle transitional abstractions (#706)
- test(windows): fix Windows CLI suite portability and timing flakes (#705)
- test(studio): register engine drivers in studio/tests/e2e (#704)
- docs(readme): refresh English and Chinese READMEs (#703)
- fix(provisioning): correct pinned SHA-256 for Windows Strata archive (#702)
- feat(r2,provisioning): add Tier 2 engine R2 mirror with account-wide 9 GB gate and dual GC (#701)
- test(properties): convert historical bugs into property tests and fix 6 regressions (#700)
- test(l4): add 3-platform real-machine E2E, Win/Linux UI smoke, and R2 release gate (#699)
- refactor(engine): complete per-engine driver decoupling and 7-engine upgrade test matrix (#698)
- refactor(engine,studio): decouple Strata, PolyStrata, and engine drivers (#697)
- fix(core,studio): resolve audited implicit invariant violations (#696)
- ci(test): add L0-L4 test tiering, scoped workflows, and opt-in fixture no-sync (#695)
- feat(tools): add zero-write Go review probe runner with GOCACHE reuse (#694)

## 0.0.67

- feat(release): host release artifacts on Cloudflare R2 with GitHub fallback (#691)
- feat(studio): route install completions and missing-model flows with engine context (#692)
- fix(studio): replace terminal download record on retry (LOCA-22) (#690)

## 0.0.66

- fix(platforms,preparation,schemas): lower min available memory floor from 1 GiB to 256 MiB (#688)
- feat(studio): attach scene context snapshot and sanitized breadcrumbs to feedback diagnostics (#687)
- fix(platforms,studio): account for full_attention_interval in KV estimates and preserve failed context-speed stage (#686)
- fix(provisioning,studio): isolate git env during managed venv uv/pip installs (#685)
- fix(studio): wire feedback diagnostics into download, speed, and general error paths (#684)

## 0.0.65

- fix(studio): eliminate UI rebuild flicker, localize live timers, and add stability guardrails (#682)
- feat(strata,studio): support Qwen4-35B-A3B GGUF on Strata and show installed models on Engines page (#681)
- ci: add PR Windows fast gates, unmask nightly steps, and unify DMG detach (#680)

## 0.0.64

- fix(analysis,studio): preserve macOS frozen-host service CPU and isolate fake Sweep E2E noise (#678)
- fix(store): retry SQLITE_BUSY when configuring SQLite WAL journal mode (#677)
- docs(report): add Windows CUDA benchmark results for LoyalAI/loyal-6gb (#676)
- fix(studio-ui): dismiss stacked macOS local-network prompts in StudioUITestCase (#675)
- fix(analysis): coalesce sub-resolution macOS 100Hz external CPU intervals (#674)
- fix(evidence): share one process-wide monotonic clock across journal and adapters (#672)
- fix(studio-ui): restrict AXValue matching in text() to text/input/picker elements (#671)
- test(preparation): inject DarwinNoMetal in context-speed Darwin platform test (#670)
- fix(studio-ui): wait for popover menu item frame to settle before clicking (#669)
- fix(studio): do not suppress stationary Switch clicks held >= 120ms (#668)
- chore(deps): update github.com/egoist/mygo to v1.0.0-beta.14 (#667)
- fix(studio): measure cached text with active scoped theme font (#666)
- fix(studio): keep ProgressCached stable when workspace.db is created in workspace root (#663)
- fix(ci): isolate macOS nightly DMG smoke mount point per run (#664)
- fix(studio): align buttons and text across engine and model version views (#662)
- test(studio): make full-surface UI staging test portable on Windows (#660)
- ci(macos): retry hdiutil detach with force fallback in nightly DMG smoke cleanup (#661)
- fix(studio): make passive status toasts pointer pass-through while keeping interactive toasts clickable (#658)
- test(studio): include minimal KV architecture metadata in synthetic E2E GGUF fixtures (#657)
- fix(platforms,preparation): use model-aware startup memory estimate in device-check and stub host hardware in community workspace test (#656)
- fix(studio): prevent overlay AX element teardown on background timers and align FullSurfaceUITests with #654 (#655)
- fix(studio): restore reports open AX label, prevent RoleButton subtree pruning, and update llama.cpp subtitle UI check (#654)
- test(studio): close headless and native macOS UI E2E coverage gaps (#653)
- fix(proctree,remotenode): bypass stale cache in Windows ReadParent and close test agents (#652)
- fix(provisioning,studio): honor context cancellation across engine install and download flows (#651)
- fix(studio): align leaderboard toolbar controls and scale table columns (#650)
- perf(embedded,studio): compress split embedded assets and unify engine tracking in services map (#649)
- docs(report): add macOS benchmark results for LoyalAI/loyal-6gb (#648)
- perf(core,studio,store): streamline artifacts, migrate state to low-memory SQLite, optimize hot paths, and unify supervision (#646)
- chore(pluvy,ci): upgrade Pluvy to v0.0.7 and clean unused suppressions (#647)
- feat(downloads): default to hf-mirror with one-shot official fallback (#644)
- bench(report): add Strata v0.2.30 Qwen4 zh-os-ops results and evidence (#645)
- refactor(studio): simplify crowded screens, shared wells, and table alignment (#643)
- fix(studio): prevent feedback dialog re-popup and preserve modal overlays across rebuilds (#642)
- fix(community): parse structured GPU snapshots and preserve hardware identity (#641)

## 0.0.63

- fix(analysis): coalesce sub-resolution external CPU sampling windows (#631)
- data(evidence,report): add macOS zh-os-ops v1.0.0 results for 14 local models (#632)
- test(studio/e2e): serialize local Sweep E2E to avoid parallel external CPU noise (#629)
- fix(studio): preserve bindSignal writes on notify and align async rebuilds to OnFrame (#628)
- fix(scoring): make Context.Identity concurrency-safe via read-only version map (#627)
- fix(studio): prevent zero-model Strata catalog jump and clarify empty state (#626)
- feat(tuning): add Sweep zh-smoke screening, MLX/llama.cpp axes, and matrix context-speed (#623)
- feat(feedback,studio): support screenshot attachments in CLI, Studio dialog, and My Space (#624)
- feat(studio): polish first-run chat entry, shortcuts, thinking default, and page swap (#625)
- feat(tuning): add tuning gates, arch KV memory, startup param verification, and same-engine ABBA (#622)
- feat(catalog,community,studio): propagate and display zh-os-ops three-OS scores (#621)
- feat(studio): remove onevra and upgrade mygo to v1.0.0-beta.13 (#618)
- docs(report,catalog,skills): record Qwen4-35B-A3B llama.cpp MTP tuning results (#620)
- fix(evidence,matrix): isolate llama.cpp target startup logs from draft models and normalize plan resume numbers (#619)
- feat(studio): add thin OS-aware overlay scrollbars, sticky bars, landmarks, and fixes (#617)
- fix(catalog,provisioning,studio): close remaining HF mirror proxy, Xet, remote-source, and guidance gaps (#616)

## 0.0.62

- test(studio/ui): verify task sets remain available after workspace cleanup (#614)
- fix(provisioning,studio): bypass proxies directly for HF mirror and ignore 302 targets in probe (#611)
- feat(studio/cli): probe real Unix shell PATH and auto-configure shell profile (#612)
- fix(studio): prevent stale epoch race from dropping workspace progress after cleanup (#613)

## 0.0.61

- test(studio/e2e): isolate default-port multi-service test from parallel port contention (#606)
- test(studio/scripts): normalize codesign path separators in macOS packaging test (#609)
- fix(tools/model_e2e): allocate free loopback port and fail fast if server exits during health wait (#608)
- test(studio/pages): fix Windows clock/ordering flake and discovery data race in engines perf tests (#607)
- fix(cli): use POSIX path helpers for non-Windows target GOOS in install ownership detection (#605)
- feat(studio/cli): unify Studio and CLI installation under Studio ownership (#604)
- feat(catalog,provisioning,studio): support external --ple companion GGUF files and curate Fable-5 (#603)
- fix(provisioning,studio): detect HF mirror file redirects to origin CDN and disable Xet on mirror env (#602)
- docs(report): add macOS benchmark results for Qwen4-35B-A3B-Fable-5-Coding-Distilled-Q4_K_M (#601)
- perf(studio): accelerate engines page loading by 2x-20x (#600)
- perf(studio): accelerate models page loading and rendering by 2.3x-88x (#599)
- docs(skills): sanitize repository skills and remove environment-specific references (#598)
- perf(studio,platforms): speed up machine info loading by 2.5x-25x (#597)
- feat: add engine-tuning skill, startup parameter verification, and formal MLX tuning args (#595)
- refactor(studio): establish strict 4px Gestalt spacing token system (#596)

## 0.0.60

- ci(nightly): harden runner fallback, packaging smoke, and macOS coverage (#592)
- perf(studio): accelerate benchmarks and reports page loading by 4x-25x (#591)
- chore(pluvy,ci): calibrate architecture boundaries, expand Python/Go gates, and wire test.deletion (#590)
- fix(config,platforms): support metadata-only primary split GGUF shards (#589)
- feat(evidence): compress sealed logs, auto-clean intermediates, and add CLI clean (#588)
- feat(studio): embed community leaderboard, Pelican gallery, and My Space in-app (#587)
- feat(studio): expose zh-os-ops in workspace sync and benchmark picker (#586)

## 0.0.59

- fix(studio): show progress bar and live stages during venv engine upgrades (#583)
- ci(nightly): fall back macOS UI E2E to macos-15 when self-hosted desktop is locked (#584)
- feat(benchmarks): add zh-os-ops cross-OS tool-calling benchmark suite (#580)
- feat(provisioning,studio): probe HF mirror effectiveness and propagate hf_endpoint (#582)
- chore(models): backfill Apple M5 Pro 64GB latency evidence via Studio MCP (#581)

## 0.0.58

- feat(studio): add local OpenAI gateway and keyless Magpie import (#578)
- fix(studio): guard stale benchmark candidate start and preserve incomplete run diagnostics (#577)
- fix(studio): sync persisted minimize-to-tray setting on startup (#576)

## 0.0.57

- feat(studio): add one-click Connect to Magpie integration (#572)
- ci(nightly): prefer self-hosted macOS ARM64 runner with macos-15 fallback (#571)
- chore(models): import Linux 39GB CPU Qwen4 batch benchmark results (#570)
- test(studio): fix Windows standalone plan receipt and macOS sidebar nav matching (#569)
- feat: curate Inkling-2-Mini, fix oMLX matrix & Studio report sharing, show empty response state (#568)
- perf(core,studio,engines): accelerate model start and stop lifecycle (#567)
- feat(studio): pace and animate streamed AI text, wait rose, and live logs (#566)
- refactor(studio): quiet noisy notifications across stack, toast, and OS channels (#565)
- fix(studio): refine scrollbar styling and keep scrollbars clear of UI elements (#563)
- feat(studio): turn header update progress into restart button without popup (#564)

## 0.0.56

- feat(device-check,studio): detect local interfering processes and allow safe closing (#561)
- fix(studio,cli): repair MLX-VLM components, refresh drawer memory, and tighten health probes (#559)
- docs(readme): tighten English and Chinese README copy (#560)

## 0.0.55

- chore(repo): migrate repository references to evolocal/inferyard and host install scripts on R2 (#557)
- chore(domain): migrate community and updates endpoints to evolocal.ai (#556)
- fix(studio): separate quality fail and execution failure badges in live progress (#555)

## 0.0.54

- fix(studio): scope workspace refresh failure to benchmarks and preserve error details (#552)
- test(tools): assert os.chmod private mode across platforms and guard POSIX st_mode check (#551)
- fix(runtime,studio): eliminate Windows ABBA timer jitter and drain venv repair/engine checks on shutdown (#550)
- chore: prune redundant lint gates and implementation-detail tests (#549)
- test(studio): pin host platform in engine group motion fixture (#548)
- test(cli): use host venv python layout in managed mlx-lm fixture (#547)
- fix(studio): eliminate model card drift and layout shifts across Studio UI (#546)
- fix(platforms,studio,mlx): deduplicate split GGUF shards, guard symlink deletes, hide Strata MTP sidecars, and check tiktoken (#545)
- feat(feedback): add Studio and CLI user feedback channel with redacted diagnostics (#544)
- fix(studio): tighten lsof exclusivity matching and persist external connection details (#543)

## 0.0.53

- ci(release): sign and notarize macOS Studio DMG and Darwin CLIs (#540)
- chore(models): add macOS & Windows Qwen4 batch benchmark results (#535)
- fix(mlx-lm): include tiktoken in managed mlx-lm venv dependencies (#539)
- fix(studio): bootstrap uv for PolyStrata setup and allow upstream bench samples on delete (#538)
- feat: confirm-before-auto-install engines on model download and support mlx-vlm (#536)
- fix(mlx,platforms): support local custom tokenizer code and chat templates (#537)
- chore(models): import 2026-12-13 macOS Qwen4 benchmark evidence and update report (#534)

## 0.0.52

- test(studio-ui): raise llama-cpp real benchmark wait to 1200s on VM runners (#532)
- test(cli): avoid trailing-space fixture dir on Windows in TestW4bComparePlan (#531)
- feat(studio): streamline engine install UI and report real install progress (#530)
- feat: unify model and engine recommendations using thinking-on benchmarks (#529)

## 0.0.51

- feat(studio): recommend compatible engines and models for each machine (#527)
- fix(studio): bring benchmark images back in line with Studio themes (#526)
- feat(studio): enlarge benchmark image previews and clarify rankings (#525)
- feat(studio): share sealed benchmark results in one click (#524)
- fix(studio): pass through clicks on transparent notification stack areas (#521)
- fix(windows): align path resolution and engine detection with Windows hosts (#522)
- fix(runtime): honor cancellation before Windows rejection and port runtime fixtures (#523)
- feat(community): attach model title, quantization and publisher to submissions (#519)
- feat(community): attach inspected zh-svg-pelican SVG outputs to community submissions (#518)
- fix(provisioning): ignore PAX global headers when extracting tar archives (#517)

## 0.0.50

- fix(provisioning,remotenode): retry transient Windows staged renames and align fallback context-speed GPU offload (#515)
- feat(community,catalog): upload and publish VRAM, latency, decode/output throughput, and context size metrics (#514)
- fix(ci,go,studio): resolve post-Go-switchover Nightly cross-platform regressions (#506)
- chore(cli): retire Python cli/ package, PyPI publishing, and switch to pure-Go control plane and install channels (W6b) (#513)
- refactor(studio): retire external Python CLI bridge, worker pool, cli_probe, and python_exec (W6a) (#512)
- feat(release): Bridge Release Go-native upgrade, 2-hop recovery, self-exec dispatch, and 5-target packaging (W5) (#511)
- feat(go): implement matrix, CLI MCP, and pure-Go Studio/RemoteNode execution switchover (W4c) (#510)
- feat(go): implement overhead, prepare-length, compare-plan, catalog curation, engine-fit, and extensions (W4b) (#509)
- feat(go): implement redaction, adapters, Layout v2 TrialJournal, samplers, and plan/probe/run/resume runtime (W4a) (#508)
- feat(go): implement serve prepare, config create/bind, and Studio/remotenode preparation switchover (W3b) (#507)
- feat(go): implement workspace init, parallel range downloads, engine/strata/polystrata provisioning, and Studio/remotenode download switchover (W3a) (#505)
- feat(go): implement asset scan, CGO-free service discovery, engine lifecycle, and Studio/remotenode switchover (W2b) (#504)
- feat(go): implement bidirectional hostlock, CGO-free OS probes, device-check, killable memory sampler, and Studio/remotenode switchover (W2a) (#503)
- feat(go): migrate compare, compare-engines, repeat-summary, public, filter-candidates, and full 14-kind verify dispatch (W1b-2b) (#502)
- feat(studio): optimize multi-version engine management, defaults, and cleanup (#501)
- feat(go): migrate config describe, frozen plan, batch history, speed-results, progress, Studio read-only paths, and tools scoring (W1b-2a) (#500)
- ci(catalog): configure R2 CORS and trigger website static deploy on publish (#499)
- feat(go): consolidate evidence v1/v2, core analysis, reporting, and pure-Go Studio report creation (W1b-1) (#498)
- feat(go): consolidate bundles, catalog, catalogue, community, and W1a CLI commands (#497)
- feat(catalog,report): import Batch 2 thinking-on benchmarks for 13 Qwen4 variants (#496)
- feat(go): establish Route B W0 Go foundation, l10n decoupling, and cross-language parity gates (#495)
- fix(catalog): remove SmolLM2 official evidence (#494)

## 0.0.49

- feat(studio): surface native InferYard account bar, GitHub avatar, and polished OAuth callback page (#492)
- feat(community): add GitHub OAuth login, benchmark submission, and Studio community UI (#491)
- feat(cli,studio): support HF_ENDPOINT and add hf-mirror toggle in Settings (#490)
- feat(catalog): decouple catalog updates via R2 publish and pure-Go hot refresh (#489)
- fix(cli,studio): detect macOS proxy, classify open/listing timeouts, and clarify HF-only downloads (#487)
- feat(studio): organize Models page into Recommended, Installed, and Downloadable tabs (#488)
- fix(studio): distinguish legacy agent version from non-uv-tool upgrade error (#486)

## 0.0.48

- feat(cli,studio,catalog,report): default thinking mode on, split MLX reasoning channel, and re-benchmark Batch 1 (#484)
- fix(studio): eliminate layout shifts across shared primitives and screens (#483)
- feat(studio): add dev design-tokens CSS exporter for HTML prototypes (#482)
- fix(tools): format release file paths as POSIX across platforms (#480)
- perf(studio,ci): cache catalog lookups and parallelize CI test suites (#481)
- fix(studio): handle text overflow, truncation, scroll fades, and responsive give-way (#479)
- feat: add oMLX engine support and remove LM Studio (#478)
- refactor(remote,core,remotenode): retire INFERYARD_CONTROL 1 and Stage C migration (#477)
- fix(studio): polish expanded sweep table row detail layout (#476)

## 0.0.47

- refactor(studio): retire --debug-ui preview stubs and converge on headless + release UI tests (Stage D tail) (#473)
- feat(remotenode,remote,cli): move node join and autostart to Go inferyardd (Stage E4) (#471)
- fix(node,remotenode): fix Linux systemd WorkingDirectory quoting and block upgrade during active downloads (#472)
- fix(studio): handle modal and drawer close clicks synchronously (#470)
- fix(cli): auto-sync unmodified built-in workspace bundles on upgrade (#469)
- refactor(node,remotenode): retire legacy Python node daemon and delegate to Go inferyardd (Stage E3) (#468)
- fix(cli,studio): exclude local Magpie processes from service discovery (#467)

## 0.0.46

- feat(remotenode): migrate remaining 8 RPCs to Go and drop persistent rpc_bridge (Stage E2c) (#465)
- feat(remotenode): handle asset cleanup and download RPCs natively without persistent bridge (Stage E2b) (#464)
- feat(remotenode): handle state, logs, and scan RPCs natively without persistent bridge (Stage E2a) (#463)
- feat(studio): evaluate bundled model catalog in pure Go first (Stage E1) (#462)
- fix(studio): resolve Nightly cross-platform daemon, migration, and macOS UI regressions (#460)
- feat(catalog,mlx,report): curate Qwen4-35B-A3B community GGUF/MLX variants and add mlx-vlm fallback (#461)
- feat(studio): converge engines manifest, shared Go catalog fit, Range transfer downloader, standalone inferyardd mcp, and Chat ui_debug retirement (Stage D) (#459)
- feat(studio,cli): add INFERYARD_CONTROL 2 dual-protocol Hub, Go remotenode agent, and two-hop runtime migration (Stage C) (#458)
- feat(studio): add single-owner inferyardd localnode daemon and Studio bridge (Stage B) (#457)
- feat(studio,cli): land Stage A evidence baselines, unified NodeReadAPI, and studio/VERSION (#456)

## 0.0.45

- chore(models,catalog,report): refresh macOS/Windows/Linux zh-core v3.1.0 evidence and key on benchmark versions (#453)
- feat(catalog,skills): add ModelScope mirror probing to catalog add and model-curation skill (#454)
- feat(studio): add built-in model chat with SSE streaming and persistence (#452)

## 0.0.44

- fix(benchmarks,cli): apply declared line policy in scorer v3 and tighten zh-core v3 content checks (#450)
- fix(cli,catalog,report): fix 0.0.43 multi-node toolchain bugs and enforce zh-core-v3 single standard (#449)
- fix(cli): terminate worker before closing pipe stdout to avoid Windows UCRT lock deadlock
- fix(ci,cli,studio): resolve Windows CLI regressions and Nightly Studio E2E/UI drift
- chore(models,report): update catalog evidence and batch reports for zh-core-v3 (#447)
- perf(cli,studio): make zh-svg-pelican opt-in by default and fix runtime guard bottlenecks (#446)
- feat: unify model catalog, overview live cards, and read-only dev prod assets (#445)

## 0.0.43

- fix(studio): allow uv fallback on lagging CN mirror and guard expired Draw elements (#442)

## 0.0.42

- feat(studio): update MyGo to v0.11.1 and add local Kubai Line icon hover motion (#440)
- fix: tighten model-engine compatibility, Strata/PolyStrata routing, and engine discovery (#439)
- style(studio): replace UI icons with Kubai Icons line style (#438)
- fix(cli,ty): narrow JSONRecord types in scoring, quality, and rescore after #435/#436 (#437)
- feat(benchmarks): overhaul zh-core v3, zh-smoke v2, and objective scoring rules (#435)
- refactor(cli,ty): enable five additional ty rules across CLI (#436)
- chore(pluvy,ty,ci): upgrade to v0.0.5, enable default-on ty, and wire incremental gates (#434)
- refactor(cli,studio,ci): harden concurrency, MCP security, UI perf, gates, and package architecture (#433)
- style(studio): unify tactile button sizes to 28px desktop standard (#432)

## 0.0.41

- fix(studio): widen preview benchmark tick windows for 2x UI clock (#430)
- fix(studio-ui): avoid NSPredicate string operators on numeric AXValue (#429)
- fix(ci,studio,node): resolve Nightly CI races and preview clock redraw flood (#428)
- feat(studio): redesign local environment setup with unified state machine and non-blocking top strip (#427)
- refactor: slim CLI, Studio, schemas, and test harnesses (-107.8K LOC) (#426)
- feat(studio): add embedded local MCP server and stdio bridge (#425)
- style(studio): polish error recovery banners and log diagnostics (#424)
- feat(studio): expand overview hardware details inline and align ready badge (#423)
- feat(studio): restyle button variants with five-layer neutral tactile material (#422)
- fix(studio): use official Strata brand mark icons for Strata engine (#421)

## 0.0.40

- feat(studio): redesign Inference/Benchmark workspaces and polish UI stability, controls, and typography (#419)
- fix(studio): add periodic background update checks, auto-download retry, and macOS system proxy detection (#418)
- fix(studio): hold preview run completion during cancel confirmation and retry UI stage downloads (#417)
- fix(studio): serialize sweep file IO and harden macOS UI cancel/paravirt Metal checks (#416)
- chore: remove source comments, obsolete cli/docs & cli/bundles, and scrub private host details (#415)
- test(cli,studio): fix unmasked Windows strata CLI test and macOS UI queue/Pelican timeouts (#414)
- fix(node,studio): Linux fallback admission, asyncio child reaping, sweep load race, engine dedup (#413)
- fix(cli): apply bundle timeouts and correct Windows exited-process detection (#412)
- fix(cli,studio): raise default vLLM GPU memory cap and harden macOS native UI selectors (#411)
- chore(lint,cli): ban translationese '夹具' across code/docs and clean stale docstrings (#410)

Earlier releases (`0.0.1` – `0.0.39`) are recorded in git history.
