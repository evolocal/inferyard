# Changelog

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

## 0.0.39

- feat(studio): distinguish side-by-side engine versions and add homepage links (#405)
- perf(studio): parallelize Studio boundary E2E (42.5s -> 14.3s) (#406)
- test(regression): unify L0/L1/L2 entrypoints, INV-* manifest, and macOS exclusivity probe (#404)
- feat(cli,studio): make Strata a managed engine like PolyStrata (#403)
- test(studio): Wave 3 native macOS UI workflows (#11-#17), preview clock scale & auto CLI upgrade tests (#402)
- test: Wave 2 core orchestration & real-boundary E2E regressions (#401)
- perf(test,ci): accelerate Studio tests 9x and close Windows/Linux Nightly CI gaps (Wave 1) (#400)

## Unreleased

- feat(cli,studio): make Strata a managed engine like PolyStrata (`engine prepare-strata` installs the Terminal and, through the Terminal's own installer, the q4_lite engine component for this GPU; managed install/upgrade/uninstall, release-version tracking)

## 0.0.38

- feat(cli,studio,report): split Strata engine family, add official Strata catalog/updates, and publish Qwen4-35B-A3B macOS benchmarks (#397)
- fix(studio): display shared system memory without unknown prefix for Apple GPUs (#398)
- fix(cli,studio): fix zh-svg-pelican budgets, wire limit, and XML comment sanitization (#396)
- chore(copy,docs,lint): align terminology with glossary and add copy lint gate (#395)
- fix(cli,studio): resolve macos-15 nightly regressions in IOKit GPU, warm daemon, and rich selects (#394)
- fix(evidence,platforms,studio): wave 3 evidence integrity, Windows/dual-stack, and UI state fixes (#393)
- fix(remote,core,cli): wave 2 concurrency, deadlock, race, and lifecycle fixes (#392)
- fix(remote,core,pages): wave 1 P0 security hardening and blocker fixes (#391)

## 0.0.37

- perf(cli/studio): accelerate benchmark task startup over 100x (#387)
- feat(studio): add benchmark image export with 4 publication chart styles (#386)
- docs(release): auto fast-forward clean main before releasing (#385)

## 0.0.36

- feat(cli,studio): add llama.cpp b12973 and onboard Qwen4-35B-A3B catalog models (#383)
- fix(studio): redesign node switcher popover rows and align action columns (#382)
- fix(studio): drop cross-generation refresh batches and refine CLI status display
- fix(studio): strip uv color env, close CLI upgrade sync races, and display CLI version

## 0.0.35

- docs(changelog): archive 0.0.5-0.0.19 entries (#379)
- fix(studio): unify llama.cpp engine display names (#375)
- feat(studio): add brand logo icons across hardware, node, and model/engine selectors (#378)
- feat(studio): expand Dots Engine indicators across active workflows (#376)
- fix(studio): prevent installed label from breaking starter card layout
- fix(studio,ci): resolve nightly preview timeout and macOS UI E2E regressions (#374)
- feat(studio): port Dots Engine and integrate dot-matrix indicators (#373)
- style(studio): polish best config result page layout, recommendation card, and tables (#372)
- fix(studio): refine reports list layout, hover, metadata, and inline expand toggle (#371)

## 0.0.34

- feat(studio): redesign tactile buttons and card layouts across Studio (#368)
- style(studio): refine content header typography and toolbar button grammar (#367)
- feat(cli): unify managed engine receipts, prepare-venv command, and assets scan discovery (#366)
- feat(studio): decouple PolyStrata engine install/upgrade from model downloads (#365)
- feat(cli): decouple PolyStrata engine-only setup and Strata Pack model acquisition (#364)
- fix(studio): eliminate layout shifts across shared primitives and screens (#363)
- fix(cli,studio): restore PolyStrata upgrade imports and surface CLI/output conflict diagnostics (#361)
- feat(studio): redesign services recent launches list with compact layout and preset management (#362)
- feat(studio): support both Hugging Face and ModelScope links on model cards (#360)
- fix(studio): expose LAN endpoint label in AX and restore PolyStrata dropdown option
- test(studio): align native XCUITest selectors with starter and AX button contracts
- fix(cli,studio): preserve non-Darwin installation auto offload and Metal mlx-lm UI run
- fix(cli,studio): address review findings on installation serve plan and card-scoped checks
- fix(cli,studio): fall back to CPU on no-Metal macOS VMs and align UI model card checks

## 0.0.33

- feat(studio,cli): polish multi-run batch report UI and complete preview E2E coverage (#356)
- feat(studio): polish best config launcher and result page layout (#357)
- feat(studio): polish reports page styling and add direct Best Config batch actions (#355)
- fix(errors): unify CLI-Studio error contracts, bilingual catalogs, and recovery UI (#354)
- feat: integrate cross-platform benchmark data and NInfer into starter recommendations (#353)

## 0.0.32

- feat(studio): redesign model library as cards with homepage links and Remix Icons (#351)
- docs(report): add Linux 2GB VRAM + 39GB RAM benchmark report
- chore(i18n,docs,report): unify bilingual terminology glossary across repo
- docs(report): add unified glossary and standardize report terminology
- docs(report): replace colloquial jargon and insider abbreviations with plain language
- docs(report): add NInfer MTP4 and 32K/64K long-context results to Windows report
- docs(report): add macOS M5 Pro 64GB unified memory benchmark report
- docs(report): add KVMem tiered KV cache and 64K long-context benchmarks
- feat(cli): add unattended matrix run and inferyard mcp for multi-node benchmarks (#350)
- fix(studio,cli): clarify user-facing copy, distribution labels, and add Windows benchmark report (#348)

## 0.0.31

- feat(studio): rank Config Sweep by decode speed when every run reports it (#346)
- feat(cli,studio): record llama.cpp decode speed for local runs and report it to Studio (#344)
- test(studio): install mock beforeCall once before service start to avoid data race
- test(studio): harden deterministic gates for reconnect, list fetch, and shutdown
- fix(studio): coordinate reconnect sync with download completion gating
- fix(studio): require applied asset scan seq and batch reconnect done sync
- fix(studio): gate done state across cancel RPC and download list syncs
- fix(studio): refresh remote node assets before marking download done
- fix(cli): resolve Windows PolyStrata tokenizer, CUDA DLLs, and service reuse CWD (#343)
- test(mlx): verify cross-thread GenerationQueue execution and legacy stream fallback (#342)
- fix(cli,studio): stop one crashed sweep item from failing the rest of the batch (#341)
- fix(studio): polish benchmarks list sweep folding, remote titles, and live state (#340)
- feat(studio): refine entrance motion across overlays, layers, and layout changes (#339)

## 0.0.30

- fix(cli,studio): use the GPU for remote llama.cpp services and budget sweeps against host RAM (#337)
- fix(cli): support standalone chat_template.jinja and multimodal processor configs in directory models (#336)
- fix(studio): pin ModelScope catalog mirror URLs to commit revisions (#335)
- fix(cli,studio): harden directory model resume and bundle Linux CUDA 12.8 runtime (#334)

## 0.0.29

- fix(cli,studio): hide uncollected resource panels and clean up missing-metric noise (#332)
- feat(cli,studio): configurable per-node download directory for remote engines and models (#331)
- feat: add explicit CPU and GPU compute badges across engines, benchmarks, reports, and CLI (#330)
- feat(cli): continue llama.cpp runs after interrupted drain without service restart (#329)
- feat(cli,studio): add per-process NVIDIA GPU memory to resource curves (#328)
- feat(studio): unify remote node upgrade button as icon button (#327)
- fix(studio): fix missing l10n keys for remote benchmark and add key check (#326)

## 0.0.28

- feat(cli,studio): report launch command and run exclusivity from remote nodes (#324)
- feat(studio): run Best Config on paired remote nodes (Config Sweep slice 3) (#322)
- feat(download): accelerate asset transfers with parallel HTTP Range and Windows system proxy fallback (#323)
- style(studio): move page titles and action buttons into shell header (#321)
- ci(nightly): consolidate macos-15 suites onto single runner to prevent queue starvation (#320)
- feat(studio): add Best Config pick-combo round and recommendation (Config Sweep slice 2) (#319)
- feat(studio): add local Best Config (Config Sweep) parameter grid benchmarking (#318)
- fix(cli,studio): prefer CUDA engine builds on NVIDIA hosts and clarify memory safety stops (#317)
- feat(cli,studio): enable Linux x64 remote engine installs, missing-asset badges, and one-click node CLI upgrade (#316)

## 0.0.27

- feat(studio): engine-first service parameter drawer with tuning profiles and command preview (#314)
- feat(studio): redesign system tray icon and quick-control UX (#313)
- refactor(cli,studio): unify thinking configuration to on/off toggle (#312)
- perf: eliminate model weight hashing and batch benchmark setup into a single CLI call (#311)
- style(studio): polish UI micro-details, focus geometry, and copy (#310)
- style(studio): remove extra top spacing above content and drawer titles (#309)

## 0.0.26

- feat(studio,node): unify local and remote UX across library, services, benchmarks, and reports (#306)
- fix(studio,cli): await node sync on shutdown and isolate local vllm startup (#307)
- docs(skills): add multi-platform real-machine E2E playbook for macOS, Windows, and Linux (#305)
- fix(cli,node): unblock remote Windows llama-cpp E2E flow and TUN-safe LAN discovery (#304)
- feat(studio,node): unify target machine management and remote model library (#303)
- chore(test): prune implementation-only tests and redundant lint steps (#302)
- test(studio,cli): add real-machine LAN broadcast & 5-min pairing expiry E2E tests and fix Windows UDP discovery (#301)
- feat(studio): unify status, notifications, and settings into sidebar footer icon bar (#300)

## 0.0.25

- fix(studio,ci): fix nightly macOS UI E2E regressions and switch nightly to manual dispatch (#298)
- feat(studio,cli): add zero-IP LAN pairing and streamline remote onboarding (#297)
- fix(studio,cli): fix Windows node join scripts, verification fallback, and autostart flags (#296)
- style(studio): polish UI design system, multi-node views, tables, and dialogs (#295)
- fix(studio): sync CLI readiness immediately on upgrade completion (#294)
- feat: add configurable thinking mode and display across benchmark engines (#293)

## 0.0.24

- feat(studio,cli): add multi-node remote benchmarking, one-line join pairing, and mTLS tunnels (#291)
- fix(cli): honor bundle max_tokens hints in community candidate configs (#290)
- feat(studio): merge live run details into running benchmark task page (#289)
- fix(studio): unblock binary engine benchmarks when local engine skips device_check (#288)

## 0.0.23

- feat(cli,studio): upgrade PrismML llama.cpp to b12232 and onboard Bonsai 2.5 27B (#286)
- fix(studio): require engine selection before choosing benchmark model (#285)
- refactor: remove SGLang engine support until macOS upstream matures (#284)
- fix(studio): hide ready task guide banner on library page (#283)
- docs(release): document auto-fix and tag reuse on unpublished release CI failure (#282)

## 0.0.22

- style(studio): standardize page button placement and adopt icon-only tool actions (#279)
- feat(studio): merge local engine settings into library (#278)
- feat(studio): add Geist/Reicon UI design system, font size presets, and unified left-sidebar back nav (#277)
- fix(studio): clean up replaced managed PolyStrata on upgrade and allow deleting old installs (#276)
- fix(studio,ci): resolve Nightly macOS UI E2E regressions and move cron off-peak (#275)
- feat(studio): show expected answer for failed cases in detail modal (#274)
- refactor: decouple benchmark bundles into root benchmarks/ directory (#273)

## 0.0.21

- feat(studio): add multi-engine real UI upgrade & run E2E and fix macOS engine upgrades (#270)
- feat(studio): unify hover-intent timings, toolbar tooltip groups, and overlay motion (#269)
- fix(engine): unify model-engine association, mlx-lm serving, and llama-cpp upgrades (#268)
- feat(studio): add configurable default model download source (#267)
- feat(cli,studio): add Library Recommended tab, mlx-lm recommendations, and polish PolyStrata setup drawer (#266)

## 0.0.20

- feat(cli,studio): add PolyStrata thinking config and fix worker RSS tracking (#264)
- feat(cli,studio): polish run detail and report UI and add case Q&A inspection (#263)
- feat(studio): managed one-click engines, live tray status, and icon buttons (#261)
- feat(studio): unify task steps and live progress with PipelineRail (#262)
- fix(studio): replace wrong engine icons and optimize model brand icons (#260)
- fix(cli,studio): avoid false incompatible artifact banner during active benchmark runs (#258)
- feat(studio): refresh design system palettes, accent picker, optical icon buttons, and tiered notices (#259)
- ci: split fast PR lint/compile gates from heavy Nightly CI (#257)

Earlier releases (`0.0.1` – `0.0.19`) are recorded in git history.
