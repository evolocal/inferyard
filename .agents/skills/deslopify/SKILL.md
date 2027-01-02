---
name: deslopify
description: "Run a read-only simplification survey of a cohesive InferYard slice (Go core, Studio, remotenode, community/schema contracts, tests, or release/gate tooling), or implement findings a maintainer selected from a previous round. Do not auto-run on routine feature PRs."
---

# Deslopify

## Survey（默认模式：只读调研）

收到代码简化、去冗余、结构收口或「再来一轮（look for another round）」请求时，默认只读调研——**不修改工作树、不创建报告文件、不切换当前分支**。优先检查最新上游 `main`（远端可达时先 fetch）或调用方指定目标（单个切片或 PR 从 merge-base 到 head 的 diff），通过 `git` 读取目标树并记录精确 `short SHA`。

开放式调研每轮只锚定**一个高内聚切片**及其真实调用方与测试（可优先瞄准 `internal/governance/file_size_baseline.json` 中的状态或编排热点，避免全仓泛扫）。提出任何建议前，先查近期合入提交、open PR/Issue 与维护者既有裁决，不重复翻炒已否决或有意延后的方案；当证据指向他处时，主动跳出上一轮看过的模块。

跳出逐个 PR 叠出来的局部历史，对照 `MAINTENANCE.md`、`DESIGN.md`、`AGENTS.md` 与 `topology/topology.json` 从全局重读切片。按文件角色判断什么是「更简单」：

- **核心库、代理与远端守护进程**（`internal/*`、`studio/internal/core`、`studio/internal/remotenode`、`studio/internal/remote`）：追求单一状态拥有者、紧状态机不变量、直接控制流与单路径演进（高速迭代期允许清理内部历史兼容壳，不留双轨包袱）。
- **Studio UI 与设计系统**（`studio/internal/pages`、`studio/internal/design`、`studio/internal/l10n`）：追求状态归属清晰、克制层级与双语一致，不留防御性免责文案或无意义包装层。
- **构建、发布与真机门禁工具**（`tools/*`、`studio/scripts/*`）：追求清晰可审计的阶段边界与单次预检，剔除死分支与重复兜底。
- **测试与夹具**（`*_test.go`、`studio/tests/*`、`tools/test_*.py`）：追求**一眼可信的直白性**、确定性同步与可观测契约断言，不为形式 DRY 把测试抽象成晦涩框架。

只按共享领域不变量统一代码，不按表面长得像强行抽取。对每个候选都须追问「删掉或内联该分支/包装会破坏什么具体契约」，沿真实调用链与可观测测试追踪验证，跳过已被 `mise run lint`、`pluvy`、`internal/governance` 自动守住的纯机械问题。如需在只读阶段验证疑似 bug 或分支是否真起作用，使用零写入沙箱 `mise run review:probe`（`tools/review_probe.py`），确保工作树零污染。

### 常用观察透镜（非穷举）

- **状态表示与热点收敛**：在 `file_size_baseline.json` 热点与编排层识别并行布尔标志、惯性缓存的派生字段、过早包装与失活开关；优先通过收敛数据表示与状态机让文件自然瘦身，而非机械拆成更多碎片文件。
- **真实护栏 vs 过度防御（动前必查历史）**：凡涉及跨 OS 进程树与隔离主目录清理（`internal/supervisor/proctree`、`internal/dimahome`、`internal/hostlock`、Windows 路径规范化）、L7 Observability Proxy 采点边界（`internal/proxy`、`internal/agentbench`）、凭据脱敏（`internal/redaction`）与只读证据封存（`internal/evidence`），提出删减前必须先查对应符号的 git/PR 历史，确认其守护的真实故障模式，严禁把安全或跨平台护栏误当冗余样板删掉。
- **内部清理 vs 外部/跨仓契约边界**：果断标出可单路径清除的内部旧兼容壳，同时严格区分外部不可轻破的线缆与持久化契约（`schemas/*.schema.json`、已封存 evidence/bundle、`topology/topology.json`、`internal/community` 与 `website` 榜单/提交 Edge 的双向契约）。不要只信单边 round-trip 测试，须对照跨仓 schema、fixture 与已发布 CLI 行为确认双向一致。
- **测评真实性与诚实证据**：核查 `internal/runtime`、`internal/analysis`、`internal/scoring` 与引擎/代理驱动中是否存在缺测补零、静默吞错、退化为客户端自报指标，或把非目标准备耗时混入测量区间。
- **测试克制与去脆弱化**：审视单元测试、无头 UI 测试与 `tools/test_*.py`，标出锁死私有字段/内部缓存/非契约报错子串的白盒断言、被集成/E2E 重复覆盖的冗余用例及膨胀夹具；若建议删除测试，须明确说明由哪条现存可观测测试兜底并提示 `pluvy` 的 `test.deletion` 门禁影响。

### 报告输出要求

在对话中直接输出调研报告，开头写明检查的精确 `short SHA`、本轮切片范围及约束。按收益排序，明确区分 **（1）直接内部简化 / 低价值测试清理** 与 **（2）跨模块设计 / 契约 / 公共接口重构**；疑似 correctness bug 单独成节，标明「已实跑验证」或「仅静态推演未验证」。每条发现须包含：

1. 当前代码与调用点（精确文件路径、行号范围、符号名，及关联历史 PR/commit）；
2. 结合该文件角色为何更简单；
3. 建议的简化或重构方案；
4. 行为、跨仓契约或 `pluvy` 门禁影响；
5. 区分改动是否正确的可观测测试、不变量或验证路径。

**空列表或简短列表都是完全有效的结果**，不凑条数。输出报告后结束本轮，等待维护者挑选。

## Implement selected findings（落地维护者选定项）

仅在维护者明确勾选题号后实施，完整继承其评审约束；遵守 `AGENTS.md` 分支与人类边界（独立分支开发，未经同意不推远端、不操作 PR/tag）。

- **提交纪律**：默认单 PR 内**每条选定项一个独立、清晰可审的 commit**，把探索试错排除在提交历史外；维护者指定拆 PR 的高风险项单独处理。
- **宪章与门禁同步**：严守 `MAINTENANCE.md` 五项硬约束（零源码注释、零文档代码交集、不加忽略注释、不弱化 `.pluvy/pluvy.json`）；若修改了 `file_size_baseline.json` 中文件且行数下降，同步收紧对应基线；若维护者批准删减低价值测试并触及 `pluvy` 的 `test.deletion`，按维护者指示明确走审并保持默认全仓门禁覆盖完整。
- **按改动面匹配验证**：
  - 常规必跑 `mise run regress:fast`，并按 `pluvy` 技能如实汇报模式、退出码与扫描文件数；
  - 确认的 bug 修复必须先补聚焦回归测试；
  - 涉及并发、代理、锁或远端节点状态机时，加跑 `mise run test:go-core:race` / `mise run test:studio:race`；
  - 涉及 Studio UI 时，按 `AGENTS.md` 与 `.github/PULL_REQUEST_TEMPLATE.md` 附真实截图；
  - 涉及用户入口或可见行为变化时，同步核验 `README.md` / `README.zh-CN.md` 相对链接，并在 PR 中保留完整的 `AI Disclosure`。

交付时汇报改动内容、commit 列表、实跑检查结果与未验证范围。
