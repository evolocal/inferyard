---
name: release
description: "Run InferYard's fast PR-compliant release workflow (`mise run release`) when the user explicitly asks to release, bump version, or preview a release of InferYard CLI and Studio. Do not trigger for routine commits, PR merges, or changelog edits outside a release request."
---

# Release

使用 `mise run release`（[tools/release.py](../../../tools/release.py)）执行 InferYard CLI 与 Studio 的统一发版流程。

## 适用与边界

- **触发范围**：仅在用户明确要求发版、预演发版或提升版本时启用；普通提交、合并 PR 或单独修改文档不得触发。
- **版本约束**：Studio、独立 `inferyard` CLI 与 `inferyardd` 必须保持同一严格数字版本 `X.Y.Z`（唯一版本真相源为 [studio/VERSION](../../../studio/VERSION)；Windows Inno Setup 要求，不支持 `v` 前缀或 `-rc` 后缀）。
- **不可逆边界**：推送 `vX.Y.Z` tag 后，`.github/workflows/release.yml` 会直接发布正式 GitHub Release（含 Studio 安装包、5 目标 `inferyard` CLI 与 `inferyardd` 二进制及 `SHA256SUMS`）并更新 Cloudflare R2 `latest.json`。

## 标准执行步骤（直接执行发版）

### 1. 启动本地 macOS ARM64 Runner（按需启停，离线自动回退 `macos-15`）

`.github/workflows/release.yml` 的 `Studio (darwin-arm64)` job 优先使用带 `self-hosted, macOS, ARM64` 标签的本地 self-hosted runner，若未在线则自动回退到默认 `macos-15`。

- **发版前启动**（`--dry-run` / `--prepare-only` 无需启动）：
  - 在目标 Apple Silicon 构建机上（若非本机，先通过 `lody_catalog` 查询在线 macOS 机器并经 Lody 启动）进入 `~/actions-runner` 执行 `./run.sh`（不要使用 `svc.sh install` 装为常驻服务）；
  - 启动前先检查是否已有 `~/actions-runner/bin/Runner.Listener` 运行，避免重复启动；
  - 用 `gh api repos/evolocal/inferyard/actions/runners -q '.runners[] | select(([.labels[].name] | contains(["self-hosted","macOS","ARM64"]))) | .status'` 确认其状态变为 `online` 后，执行 `gh variable set MACOS_SELF_HOSTED_RUNNER --body true` 启用本地 runner 路由（若仓库已配置只读 `RUNNER_STATUS_TOKEN` secret，`release.yml` 会优先实时探测在线状态）；
  - 若本地构建机离线或无法启动 `run.sh`，确保 `MACOS_SELF_HOSTED_RUNNER` 未设为 `true`（或删除该变量），直接继续执行发版即可自动走默认 `macos-15`。
- **发布结束后必须关闭**：
  - 无论 `release.yml` 成功、用户取消还是失败不再重跑，收尾时必须删除 `MACOS_SELF_HOSTED_RUNNER` 变量（`gh variable delete MACOS_SELF_HOSTED_RUNNER`）并优雅停止本次启动的 `run.sh` / `Runner.Listener`（发送 `SIGINT` 或 `SIGTERM` 并等待退出，勿留后台常驻进程），最后复核对应 runner 回到 `offline`。

### 2. 确定目标版本并直接执行

默认目标为 `patch`，也可由用户指定 `minor`、`major` 或 `X.Y.Z`（若用户输入带 `v` 前缀如 `v0.0.11`，传参时去掉 `v`）。

收到用户明确发版请求后，**无需先展示 `--dry-run` 预览或二次确认**。先按步骤 1 启动本地 macOS ARM64 runner；若当前位于干净的 `main` 分支且仅纯快进落后于 `origin/main`（无本地独有提交或分叉），直接执行 `git pull --ff-only` 同步，再在仓库根目录执行：

```sh
mise run release <target>
```

可选参数（按用户需求选用）：
- `--notes "..."`：覆盖自动收集的提交列表（可重复传入；`CHANGELOG.md` 必须使用英文）
- `--dry-run`：仅在用户明确要求预演/预览发版内容时使用
- `--prepare-only`：仅在本地 `chore/release-vX.Y.Z` 分支完成改版、快检与提交，不 push、不调用 `gh`
- `--wait-pr-checks`：开 PR 后等待 PR 检查通过再执行 squash 合并
- `--no-watch`：推送 tag 后立即返回，不阻塞等待 `release.yml`

该命令使用本地仓库所有者 `gh` 账号自动完成：切出 `chore/release-vX.Y.Z` → 同步 `studio/VERSION` 与 `CHANGELOG.md` → 运行本地快检（`go vet`、`go run ./cmd/export-schemas --check`、`scripts/` / `studio/scripts` / `tools` 单测）→ 提交并开 PR → `--squash --delete-branch` 合并回 `main` → 核对 `HEAD == mergeCommit.oid` → 推送 `vX.Y.Z` tag 并监听 `.github/workflows/release.yml`。

### 3. 前置阻塞项处理

若前置检查命中以下任一情况，立即停止并报告阻塞项，**不得擅自 `git reset`、`git stash`、丢弃未提交改动或强推**：
- 当前不在 `main` 分支
- 工作区存在未提交改动
- 本地 `main` 与 `origin/main` 存在分叉或本地独有提交（无法通过 `git pull --ff-only` 纯快进同步）
- 目标 tag `vX.Y.Z` 或分支 `chore/release-vX.Y.Z` 已存在
- 本地 `gh` 未登录仓库所有者账号

## 异常恢复与结果汇报

- **尚未发布前的 `release.yml` 失败（自愈并复用 Tag）**：若 `vX.Y.Z` tag 已推但 `release.yml` 因构建/测试问题失败，且 **GitHub Release 与 Cloudflare R2 `latest.json` 均未发布（skipped / 未执行）**，直接自主完成恢复与重发，无需停下二次确认：
  1. 定位首个真实失败步骤并新建分支修复问题，跑完相关本地验证；
  2. 提交修复 PR，等待 PR CI 通过后 `--squash --delete-branch` 合入 `main`；
  3. 切回并同步 `main`，删除本地与远端同名 `vX.Y.Z` tag（`git tag -d vX.Y.Z && git push origin :refs/tags/vX.Y.Z`），在最新 `main` 上重新打 `vX.Y.Z` annotated tag 并推送，持续监听新的 `release.yml` 直到发布成功。
  4. 若仅为 CI 偶发抖动而非代码/测试问题，直接执行 `gh run rerun <run_id> --failed` 重跑并监听至成功。
- **已发布边界与其他阶段失败**：一旦 GitHub Release **已经发布**，严禁覆盖已发布的 Release 或删除/强推重写已发布 tag；若在本地分支或发版 PR 阶段失败，按 `tools/release.py` 输出的 `Recovery:` 指引定位修复后继续完成发版。
- **发布成功**：简明汇报版本号、合并 PR 链接（含任何自愈修复 PR）、tag、GitHub Release 链接、Cloudflare R2 `latest.json` 更新状态及 `release.yml` 运行结果。
