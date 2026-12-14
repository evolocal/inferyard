---
name: model-curation
description: "End-to-end model onboarding, ModelScope mirror-first lookup, multi-node benchmarking, catalog evidence import, recommendation calibration, and report update workflow. Use when the user supplies HuggingFace or ModelScope model links (or requests onboarding/re-benchmarking models) to run benchmarks and update models/catalog.json, models/evidence/, report/*-batch-report.md, and recommendation data."
---

# Model Curation & Recommendation Refresh

端到端完成「**用户给模型链接 → ModelScope 镜像优先查验与双源入册 → 多端准备与正式批测 → 证据入库 → 推荐校准与报告更新 → 门禁验收**」。

本技能负责外层策展闭环；多端批测的计划模板、派发报文与节点门禁细节直接复用 `.agents/skills/multi-node-benchmark/SKILL.md`（唯一真相源，不重复定义）。

## 输入确认

用户给出任务时，先核对以下最小输入（缺省按默认值推进，不反复打断）：

- **模型来源**：HuggingFace URL（最常见）、ModelScope URL，或 `models/catalog.json` 中已有 `artifact_id`
- **目标引擎与节点**：`llama-cpp`（跨三端）、`mlx-lm`（macOS Apple Silicon）、`vllm`（目录引擎 ID 为 `vllm`，Apple Silicon 专用版传 `--engine vllm-metal` 或手动补 `platforms: {"Darwin": ["metal"]}`）、`strata`（PolyStrata）；未指定节点时按硬件适配矩阵自动选择
- **测评口径（默认）**：`zh-smoke` 门禁 + `zh-core` 主测、`reasoning_mode=on`、上下文 `8192`（Windows 8 GiB VRAM 混合模型可按需降为 `4096`）

## Phase 0：切分支与 HF → ModelScope 镜像优先入册（本机）

*重测目录中已存在且源信息完整的 `artifact_id` 时，仅需切分支，可跳过 `catalog add`。*

1. **建分支**：从最新 `main` 切独立分支，不直接提交到 `main`。
2. **解析并自动探测 ModelScope 镜像**：
   对用户提供的 HuggingFace URL 直接运行 `inferyard catalog add`（默认自动探测同名 ModelScope 镜像并做大小核验）：

   ```bash
   inferyard catalog add \
     --source "<hf_url>" \
     --model "<family_id>" \
     --artifact-id "<artifact_id>" \
     --engine "<llama-cpp|mlx-lm|vllm|vllm-metal|strata>" \
     --quantization "<Q4_K_M|4bit|...>" \
     --models-dir models/
   ```

   （若已提前知道跨组织 ModelScope 镜像链接，首次即可附带 `--mirror-source "<ms_url>"`。）

   查看返回 JSON 中的 `mirror_probe` 与 `preferred_source`：
   - **`mirror_probe.status == "matched"` / `"explicit"`**：已自动写入 `sources.hf` + `sources.modelscope`（各自 pin `revision`），且 `preferred_source.platform == "modelscope"`。
   - **`mirror_probe.status == "probe_failed"`**（429 限流或网络/服务端瞬态故障）：先排查或重试探测，不要误判为无镜像。
   - **`mirror_probe.status == "not_found"`**（常见于 ModelScope 挂在不同组织名下，如 `LLM-Research/...`、原厂组织或搬运仓库）：
     1. 主动检索 `modelscope.cn` 查找同模型镜像；
     2. 用 `inferyard model resolve --source "<candidate_ms_url>"` 核对文件/目录运行必需文件与字节数一致性（单文件须两侧字节已知且严格相等；目录须所有运行必需文件相对路径与大小完全一致）；
     3. 确认一致后，直接向 `models/catalog.json` 中刚创建的条目补全 `sources.modelscope`（同一 `artifact_id` 不可重复跑 `catalog add`），重跑 `inferyard catalog verify`，并在 Phase 1 使用该候选镜像解析出的 `pinned_url` 下载。
   - **确实无一致镜像 / `size_mismatch` / `size_unverified` / `assets_mismatch` / `assets_unverified`**：明确向用户汇报「ModelScope 未命中一致镜像，降级走 HuggingFace」，仅保留 `sources.hf`。
3. **补齐目录元数据**：检查 `models/catalog.json` 新条目的 `intents`、`capabilities`、`platforms`、中英 `summary` 与估算内存；运行 `inferyard catalog verify --models-dir models/` 确认通过。
4. **锁定本轮下载源**：记录最终选定的下载链接（自动/显式命中时取 `preferred_source.pinned_url`，跨组织补录时取候选镜像 `model resolve` 返回的 `pinned_url`）——有已核验 ModelScope 镜像时**一律走 ModelScope**，仅无镜像时走 HF。

## 执行通道与目录共享铁律

1. **Agent 驱动的本机测评优先走 Studio MCP Server**：
   - 本机执行下载、服务拉起、测评与报告生成时，优先使用已挂载的 **InferYard Studio MCP Server** 工具（如 `assets_list`、`download_start`、`service_start`、`benchmark_start`、`reports_list`、`report_create`）。
   - **若当前会话未挂载 Studio MCP，必须先执行搜索**：检查环境变量 `INFERYARD_STUDIO_MCP_ENDPOINT` 与 OS 默认配置目录中的发现文件 `mcp-endpoint.json`（macOS `~/Library/Application Support/InferYard Studio/mcp-endpoint.json`、Linux `~/.config/InferYard Studio/mcp-endpoint.json`、Windows `%AppData%\InferYard Studio\mcp-endpoint.json`）。找到后可直接通过该本地 Streamable HTTP 端点（`POST /mcp` + `Authorization: Bearer <token>`）或桌面桥接 `inferyard-studio mcp` 接入；若桌面端未启动但本机安装了 `inferyardd`，也可按需使用无头直接 stdio 入口 `inferyardd mcp`（该模式不读写 `mcp-endpoint.json`）。
   - 仅在跨机多端无头批测或本机 Studio 未运行 / 版本未包含所需修复时，才回退到 CLI `inferyard matrix run`。
2. **CLI 与 Studio 共享同一套目录**：
   - 无论通过 Studio MCP 还是回退 CLI，均以 Studio `settings.json` 中的 `workspace_root` 为准（未配置时默认 `~/.inferyard/workspace/`）：模型下载写入 `<workspace>/models/<artifact_id>`，受管引擎安装到 `<workspace>/engines/`。
   - CLI `inferyard matrix run` 完成后会自动将 `<out>/report/studio.json` 镜像发布到 `<workspace>/reports/<run_id>/studio.json`（可用 `--reports-root` 显式覆盖；`--out` 位于系统临时目录且未显式指定 `--reports-root` 时默认跳过镜像），确保模型、引擎和报告在 Studio 中直接可见。

## Phase 1：节点备货与资产盘点（Studio MCP / Lody 探索通道）

准备工作与正式批测严格拆分，不把升级、下载、排错混进正式批测会话：

1. 用 `lody_catalog(action="machines")` 核对在线节点（`<mac-node>` / `<win-node>` / `<linux-node>`）；派发优先用 `worker-fast`，若模型路由不可用则切 `worker`。
2. 向参测节点派发探索会话完成备货：
   - 对齐 `inferyard` CLI 版本（三端与本机一致）；
   - 缺引擎时**必须使用受管安装命令**：`inferyard engine prepare` / `prepare-venv` / `prepare-polystrata`（禁止手搓 `uv venv`、手动解压或放外部二进制清单进 `engines/`）；
   - 缺模型时**直接传 Phase 0 锁定的 pinned URL**（远端节点已装 CLI 尚不含本地未发版的新 `artifact_id`）：

     ```bash
     inferyard model acquire --source "<preferred_pinned_url>" --out <models_dir>/<artifact_id> --resume
     ```

     PolyStrata 模型走 `inferyard model acquire-polystrata --model-source modelscope ...`（无 MS 镜像时改用 `huggingface`）；
   - 执行 `inferyard assets scan --engine-root <engines_dir> --models-root <models_dir> --include-engine-meta` 回传真实引擎与模型绝对路径（`--models-root` 指向父目录 `<models_dir>`）。

## Phase 2：生成计划与三端并发正式批测

按 `.agents/skills/multi-node-benchmark/SKILL.md` 与 `references/` 执行正式轨道：

1. **生成计划**：可用 `inferyard catalog plan-matrix` 起草或按 `references/node-matrices.md` 编写各端 `matrix_plan`（`schema_version: 3`）。
   - **关键约束**：计划中 `models[].name` **必须严格等于 `models/catalog.json` 中的 `artifact_id`**，后续 `catalog import-evidence` 才能直接匹配入库。
   - 计划统一落盘 `<run_root>/<run_id>/plans/<node>.matrix.json` 并维护 `ledger.json`。
   - 派发前通过 `matrix_validate` 校验计划合法且版本一致。
2. **并行派发与托管**：用 `references/node-payloads.md` 正式模板派发，各端由 `lody_automation` 托管 `inferyard matrix run --plan <PLAN_PATH> --out <OUT_DIR>`，进程退出自动唤醒。
3. **跨平台注意事项**：
   - macOS 56 GiB+ 大模型组测前执行 `sudo sysctl iogpu.wired_limit_mb=57344`，测后必须恢复 `0`；
   - Windows 16 GB RAM 节点带 `--no-mmap`，在可观测 `nvidia-smi` 的壳环境启动，遇旧 `HostLock` 先核验无残留进程再清理；
   - 退出码 `2`（预检或环境阻塞）修复后用**同一计划、同一 `--out`** 续跑，不要清空目录；
   - 若慢节点（如 Linux CPU 跑大模型）耗时远长于其他端，可在用户同意下**先收割已完成节点提 PR**，慢节点完成后再补交。
4. **回收产物**：各端回传 `matrix-summary.json` 以及伴随的 `report/studio.json`，在本机保持同节点相对布局存放（`<run_root>/<run_id>/<node>/matrix-summary.json` 与 `<run_root>/<run_id>/<node>/report/studio.json`），不修改节点原始证据。

## Phase 3：证据入库、校准推荐与更新报告（本机）

1. **导入实测证据**：
   多端批测结果**一律通过 `matrix-summary.json` 导入**（`import-evidence` 会自动读取同目录下的伴随 `report/studio.json` 补齐后端信息；**禁止跳过 `matrix-summary.json` 直接把伴随 `studio.json` 传给 `import-evidence`**，否则会绕过 `below_speed_floor` 速度门槛）：

   ```bash
   inferyard catalog import-evidence --report <node>/matrix-summary.json --models-dir models/
   ```

   - 按 `engine × backend × suite` 精准 upsert 到 `models/evidence/<artifact_id>.json`；
   - 未完成、低于速度下限或缺关键指标（`Unranked`）的条目会自动拦截，不强行写入。
2. **校准推荐配置**（`models/catalog.json`）：
   - 按实测进程峰值内存校准 `estimated_mem_bytes` / `min_ram_bytes`；
   - 结合新模型实测得分、速度与内存表现调整 `quality_rank`、`featured_rank`、`intents` 及中英推荐摘要；
   - 运行 `inferyard catalog recommend --models-dir models/`（可配合 `--hardware-json` 抽检典型 macOS / Windows / Linux 档位）确认推荐榜单符合预期。
3. **更新平台报告**：
   - 更新对应平台批测报告（`report/macos-batch-report.md`、`report/windows-batch-report.md` 或 Linux 报告）的总榜单、六类分项得分、分场景推荐配置与阻塞说明；
   - **基准口径铁律**：测试基准只写题集版本与评分器版本（如 `zh-core v3.1.0` · `phase2.v3`），**不得把 InferYard 工具版本写进测试基准**；
   - 术语严格遵循 `report/glossary.md`；缺测保留 `—` / `null`，不补 `0`。
4. **同步回归单测**：
   若目录条目或顶层推荐变化影响既有断言，同步更新 `internal/catalog/` 与 `cmd/inferyard/` 下对应的 Go 回归测试。

## Phase 4：门禁验收与交付

合入前在本机执行全套快速与核心验证：

```bash
mise run regress:fast      # Ruff / Pluvy / schemas / catalog verify / Go 核心与 Studio 检查
mise run test:go-core      # Go 核心、CLI 与推荐回归测试
mise run test:studio:all   # Studio 目录解析与单测
```

- 全部通过后保留本地提交，向用户汇报改动内容、已执行检查与未验证/进行中节点；
- 未经用户明确同意不执行 `git push` 或创建 PR；获准开 PR 后使用 `lody_session_manage(action="pr_link")` 将 PR 关联到当前会话。
