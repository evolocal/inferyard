---
name: release
description: "Run InferYard's fast PR-compliant release workflow (`mise run release`) when the user explicitly asks to release, bump version, or preview a release of InferYard CLI and Studio. Do not trigger for routine commits, PR merges, or changelog edits outside a release request."
---

# Release

使用 `mise run release`（[tools/release.py](../../../tools/release.py)）执行 InferYard CLI 与 Studio 的统一发版流程。

## 适用与边界

- **触发范围**：仅在用户明确要求发版、预演发版或提升版本时启用；普通提交、合并 PR 或单独修改文档不得触发。
- **版本约束**：Studio、独立 `inferyard` CLI 与 `inferyardd` 必须保持同一严格数字版本 `X.Y.Z`（唯一版本真相源为 [studio/VERSION](../../../studio/VERSION)；Windows Inno Setup 要求，不支持 `v` 前缀或 `-rc` 后缀）。
- **不可逆边界**：推送 `vX.Y.Z` tag 后，`.github/workflows/release.yml` 会先在共享 R2 写入保护内完成只读容量、同账户预留、访问条件与公网渠道预检（超限、缺权或公网异常时直接阻断，绝不删除现有资源、切换 `latest.json` 或公开 GitHub Release），预检通过后再发布正式 GitHub Release（含 Studio 安装包、5 目标 `inferyard` CLI 与 `inferyardd` 二进制及 `SHA256SUMS`）并增量同步至 Cloudflare R2；旧版本清理延迟到统一公网验收与缓存安全窗口之后执行。

## 标准执行步骤（直接执行发版）

### 1. 了解 macOS 构建 Runner 路由（可选）

`.github/workflows/release.yml` 的 `Studio (darwin-arm64)` job 默认使用 GitHub 托管的 `macos-15`。若仓库启用了带 `self-hosted, macOS, ARM64, macos-build` 标签的自托管 runner（通过仓库变量 `MACOS_SELF_HOSTED_RUNNER=true` 或只读 `RUNNER_STATUS_TOKEN` 实时探测在线状态），工作流会自动优先路由到自托管 runner，离线或繁忙时回退到 `macos-15`。如临时开启过该变量，发布结束后按需清理恢复默认。

### 2. 确定目标版本并直接执行

默认目标为 `patch`，也可由用户指定 `minor`、`major` 或 `X.Y.Z`（若用户输入带 `v` 前缀如 `v0.0.11`，传参时去掉 `v`）。

收到用户明确发版请求后，**无需先展示 `--dry-run` 预览或二次确认**。若当前位于干净的 `main` 分支且仅纯快进落后于 `origin/main`（无本地独有提交或分叉），直接执行 `git pull --ff-only` 同步，再在仓库根目录执行：

```sh
mise run release <target>
```

可选参数（按用户需求选用）：
- `--notes "..."`：覆盖自动收集的提交列表（可重复传入；`CHANGELOG.md` 必须使用英文）
- `--dry-run`：仅在用户明确要求预演/预览发版内容时使用
- `--prepare-only`：仅在本地 `chore/release-vX.Y.Z` 分支完成改版、快检与提交，不 push、不调用 `gh`
- `--wait-pr-checks`：开 PR 后等待 PR 检查通过再执行 squash 合并
- `--no-watch`：推送 tag 后立即返回，不阻塞等待 `release.yml`

该命令使用本地仓库所有者 `gh` 账号自动完成：切出 `chore/release-vX.Y.Z` → 同步 `studio/VERSION` 与 `CHANGELOG.md` → 运行本地快检（`go run ./cmd/export-schemas --check`、`go run ./cmd/inferyard bundles verify`、`go run ./cmd/inferyard catalog verify`、`studio/scripts` / `studio/tests/ui` / `tools` 单测）→ 提交并开 PR → `--squash --delete-branch`（或 Merge Queue `--auto`）合并回 `main` → 核对合并提交版本 → 推送 `vX.Y.Z` tag 并监听 `.github/workflows/release.yml`。

### 3. 前置阻塞项处理

若前置检查命中以下任一情况，立即停止并报告阻塞项，**不得擅自 `git reset`、`git stash`、丢弃未提交改动或强推**：
- 当前不在 `main` 分支
- 工作区存在未提交改动
- 本地 `main` 与 `origin/main` 存在分叉或本地独有提交（无法通过 `git pull --ff-only` 纯快进同步）
- 目标 tag `vX.Y.Z` 或分支 `chore/release-vX.Y.Z` 已存在
- 本地 `gh` 未登录仓库所有者账号

## 异常恢复与结果汇报

- **禁止删除或改写已推送的远端版本 Tag**：任何失败场景下都不得自行删除、移动或强推远端 `vX.Y.Z` tag 来复用版本或掩盖候选提交变化。
- **GitHub Release 尚未公开时的 `release.yml` 失败**：
  1. 若仅为 CI 偶发抖动且源码、版本与固定候选提交未变化，直接执行 `gh run rerun <run_id> --failed` 重跑失败 job 并监听至完成；
  2. 若为真实构建、打包或测试缺陷，先在独立分支修复并通过 PR 合入 `main`，再按新的固定候选提交与明确版本号推进，不删除已有 tag。
- **GitHub Release 已公开但 R2 同步或公网验收失败（唯一恢复入口）**：
  - 严禁重新构建、覆盖已公开的 GitHub Release 或删除/改写已发布 tag；
  - 统一通过 `.github/workflows/recover-release-r2.yml`（须在 `refs/heads/main` 上触发）恢复：提供已公开的 `tag`、目标完整 `commit` SHA 与已核验的 `SHA256SUMS` 摘要，先用默认 `apply=false` 预演核对，确认容量与计划后再以 `apply=true` 执行增量补传（仅补缺失不可变资产、拒绝摘要冲突与版本倒退、恢复期间不清理旧版；若 R2 已为完整同版本则零写入并直接重跑公网验收），并等待统一的 `post-release-verify`（清单、全量资产、校验摘要、GitHub fallback、公网 CORS 与 Tier 2 引擎镜像）全部通过。
- **本地分支或发版 PR 阶段失败**：按 `tools/release.py` 输出的 `Recovery:` 指引定位修复后继续完成发版。
- **发布成功**：简明汇报版本号、合并 PR 链接、tag、GitHub Release 链接、Cloudflare R2 版本资产与 `latest.json` 更新状态，以及统一的 `post-release-verify` 公网验收结果。
