# AGENTS.md

默认简洁中文交流（代码标识符原样）；README、CHANGELOG.md、Git 提交信息与 PR 用英文。

> 高速迭代中，允许破坏性更新；演进架构、Schema 或命令接口时优先清理到位，不留无用历史兼容包袱。

## 仓库结构

| 目录 | 职责 |
| --- | --- |
| `benchmarks/` | 测评题集唯一真相源（`catalog.json` + `bundles/*.json`），经 [assets_embed.go](assets_embed.go) 编译期嵌入 Go 二进制 |
| `models/` | 模型目录与实测证据唯一真相源（`catalog.json` + `evidence/*.json`），编译期嵌入 Go 二进制 |
| `schemas/` | 10 份对外 JSON Schema 契约唯一真相源（`*.schema.json`），编译期嵌入 Go 二进制，由 `go run ./cmd/export-schemas --check` 校验文件集合、格式与 Draft 2020-12 编译 |
| `cmd/` + `internal/` | 共享纯 Go 核心与独立 CLI（`cmd/inferyard`、`cmd/export-schemas`、`internal/` 及 `internal/embedded/data/`），负责测评执行、原始证据封存、离线核验与 `studio.json`（`schema_version = 3`） |
| `studio/` | MyGo 原生桌面应用与远端代理服务（`studio/cmd/inferyardd`、`studio/VERSION`），消费 `core.Service`、`internal/` 与 `studio.json`，无前端构建 |
| `scripts/` | 跨平台 CLI 一键安装脚本（`install.sh`、`install.ps1`）及本地校验单测（`test_install.py`） |
| `tools/` | 本地开发启动、发版自动化、签名公证与模型 E2E 工具脚本 |

全仓共享根 Go module `inferyard`（默认 `CGO_ENABLED=0`）：`cmd/` 与 `internal/` 不得依赖 `studio/`；帮助、版本与 schema 查询不得加载实时引擎或网络后端；编译期内嵌资产经 `internal/embedded` 读取。

## 环境与验证

工具版本由 [mise.toml](mise.toml) 固定（根级 `mise` tasks 已内置目录切换）：

```bash
mise run test:changed                # L0：仅跑本地改动命中的缓存 -short 检查
mise run test:unit                   # L1：全仓缓存纯单测（Go core + Studio -short）
mise run regress:fast                # L1：PR 等价快门禁（check:fast + test:tools）
mise run test:integration            # L2：全量非 -short Go 集成单测（缓存）
mise run test:e2e                    # L3：Studio 真 CLI E2E + Go -race
mise run regress:local               # L2+L3：本地跨栈全量回归
mise run regress:hardware -- --list  # L4：按需本机真机与 macOS 原生 UI（test:studio-ui:*）
```

修改 `schemas/*.schema.json` 中的对外契约（`agent_interaction_result`、`bundle`、`config_input`、`engine_check`、`manifest`、`matrix_plan`、`matrix_summary`、`model_catalog`、`serve_plan`、`studio_report`）后，在仓库根目录运行 `mise run schemas`（即 `go run ./cmd/export-schemas --check`）校验文件集合、JSON 格式、Draft 2020-12 编译与内嵌一致性。

## 工程原则

- **代码即真相源**：不补写独立设计文档、ADR 或镜像契约；仅在用户入口（README）受影响时同步更新。
- **全仓术语统一**：Studio 双语词条（`en` / `zh-Hans`）、CLI 输出、README 与 `report/` 遵循 [report/glossary.md](report/glossary.md)。
- **严谨留在后端，不泄漏为 UI 免责文案**：缺测保持 `null`（不补 `0`），不覆盖原始证据，保留安全停止与进程所有权检查；UI 不平铺免责声明，测试测行为与语义，不锁死整句文案。
- **Studio 规范与双层验证**：页面布局、字阶、配色、图标与导航遵循 [DESIGN.md](DESIGN.md)；页面交互与状态流转在默认构建内由 Go 无头 `ui.NewTester` 覆盖，macOS 原生窗口生命周期/焦点/AX 桥由真机发布态 `ReleaseUITests` 与真引擎 UI E2E 验证，正式与默认构建均拒绝 `--debug-ui`。
- **安全与克制**：凭据仅通过 `endpoint.api_key_env` 引用且落盘脱敏，不提交模型权重、引擎二进制、真实设备配置、缓存、本机路径或私有机名；不自动重启模型服务，不越过主机锁或身份校验；不为极低概率假设堆砌复杂度。

<!-- pluvy skill pointer -->
When adopting, configuring, or running pluvy, or triaging its findings,
first read `.agents/skills/pluvy/SKILL.md` and follow it.

<!-- multi-platform-e2e skill pointer -->
执行跨平台真机多端联调或新增多端 E2E 测试时，先读取并遵循 `.agents/skills/multi-platform-e2e/SKILL.md`。

<!-- multi-node-benchmark skill pointer -->
执行跨平台多端批量测评时，先读取并遵循 `.agents/skills/multi-node-benchmark/SKILL.md`。

<!-- model-curation skill pointer -->
执行模型收录（HF 链接优先探测 ModelScope 镜像）、多端测评、证据入库与报告/推荐更新时，先读取并遵循 `.agents/skills/model-curation/SKILL.md`。

<!-- engine-tuning skill pointer -->
执行本地推理引擎参数调优（macOS 统一内存或 Windows/Linux 独显单变量寻优、KV 量化与投机解码对比）时，先读取并遵循 `.agents/skills/engine-tuning/SKILL.md`。

## 发布流程

发版或预演先读取并遵循 `.agents/skills/release/SKILL.md`：在干净且已同步 `origin/main` 的 `main` 分支运行 `mise run release <target>`（`patch` / `minor` / `major` / `X.Y.Z`，支持 `--notes`、`--prepare-only`、`--dry-run`）。收到明确发版指令直接执行，无需先 `--dry-run`（仅在存在阻塞或要求预演时停下）。流程通过仓库所有者 `gh` 账号自动同步 `studio/VERSION` 与 `CHANGELOG.md`、合并发布 PR 并推送 tag，触发 `.github/workflows/release.yml` 发布 GitHub Release（Studio 安装包、5 目标 `inferyard` 与 `inferyardd` 独立二进制及 `SHA256SUMS`），并将全量版本资产与 `latest.json` 同步发布至 Cloudflare R2。

## 交付规则

- 改动须先建分支，不直接提交到 `main`，通过检查后保留本地提交；除明确发版流程外，未经同意不 `git push`、不操作 PR 或 tag；PR 合并须用仓库所有者账号（禁止 bot 提交）。
- 涉及 Studio 可见文本须同步 `studio/internal/l10n/locales/<domain>/{en,zh-Hans}.json`（禁止硬编码），并跑 `mise run test:studio:all`。
- 影响用户入口、页面规范或发版流程时同步更新对应 README / [DESIGN.md](DESIGN.md) 并核验相对链接（遵循 [CONTRIBUTING.md](CONTRIBUTING.md) 与 [.github/PULL_REQUEST_TEMPLATE.md](.github/PULL_REQUEST_TEMPLATE.md)）。
- 汇报时简要说明改动内容、已执行检查与未验证范围。
