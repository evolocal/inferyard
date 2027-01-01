---
name: release
description: "Prepare, preview or resume an InferYard version PR and its pinned candidate on explicit release or version bump requests. Do not trigger for ordinary PRs or changelog edits."
---

# Release

## 发布边界

[构建工作流](../../../.github/workflows/release.yml)只封存候选。验收、晋级和恢复各自独立。禁止推送正式标签、补建草稿、调度历史 ref 或重跑旧发布任务来绕过校验。

## 固定版本和来源

- 从干净且与远端同步的 main 执行[版本工具](../../../tools/release.py)。默认 patch，也可指定 minor、major 或 X.Y.Z，统一更新 [Studio 版本](../../../studio/VERSION) 和英文变更记录。预览用 --dry-run，只做本地提交用 --prepare-only。
- 新版本执行 `mise run release <target> --build-candidate`，等待所有者按规则将版本 PR 送入 Merge Queue 并合入。登录状态不授予合并或发布权限。
- 超时或出队时按提示核查原 PR，使用 `mise run release X.Y.Z --resume PR --pr-head HEAD_SHA` 解析实际合入来源。不得重复升版。若未发布产品需要修复，先合入同版本修复 PR，再附加 `--fix-pr FIX_PR`。新产品 SHA 使旧验收和批准失效。
- 恢复默认只解析来源。若候选仍有效，保留原 run、attempt 和 artifact。需要新构建时才加 `--build-candidate`。调度结果不明先查本次运行，禁止按最新运行猜测身份。部分 job 重跑不能复用旧 attempt 的回执。

## 外部手动全检迁移

Lody `inferyard-pre-release-ci-full-v1` 及同类调用方须迁移。旧 `candidate_only=true`、草稿和任意分支调度无法证明固定来源。先核实 `--resume` 返回 `state=candidate`，再用其确切版本、版本 PR 和完整产品 SHA 调度。修复版还需传入 `-f fix_pr="$FIX_PR"`。以下调度与 `--build-candidate` 二选一。

```sh
gh workflow run release.yml --ref main -f version="$VERSION" -f version_pr="$VERSION_PR" -f source_commit="$SOURCE_COMMIT"
mise run release:candidate -- fetch-ci --out "$EMPTY_DIR" --run-id "$RUN_ID" --run-attempt "$ATTEMPT" --expect-commit "$SOURCE_COMMIT"
```

下载命令供本地检查。正式验收须从对应运行读取 `candidate-ref-<attempt>` 中的 `candidate-ref.json`，按其中的 artifact ID 下载原始 ZIP。用[候选校验器](../../../tools/release_identity.py)核对当前运行、对应 attempt 的 job、上传记录、外部摘要、包内程序和完整文件集合。报告工作流 SHA、产品 SHA、版本 PR、可选修复 PR、运行链接和两级摘要。候选封存成功不能代替验收或发布。

## 真机验收与晋级

仅在[部署条件](../../../tools/README.md#owner-setup-before-enabling-promotion)已满足后继续。候选工作流成功后，用摘要中的候选引用 artifact ID 在受保护的 main 调度[三端验收](../../../.github/workflows/release-acceptance.yml)。核对三台设备、Windows LAN、两条 tsnet 路径和汇总 job 均成功。缺项、跳过或过期均不得放行。

仅在收到明确的公开发布授权后，由获准的维护者核对版本、产品 SHA 和验收摘要，用汇总给出的验收 artifact ID 及完整晋级请求调度[原件晋级](../../../.github/workflows/promote-release.yml)。不得重跑晋级尝试。中断后先检查原运行、标签、草稿和公开状态。未发布且无冲突才可重新批准。出现孤立标签、草稿或不匹配的原件时停下交由所有者核查。

## 已公开版本恢复

`state=public` 时停止构建。GitHub 已公开但 R2 或公网验收失败时，只用[恢复工作流](../../../.github/workflows/recover-release-r2.yml)。在受保护的 main 提供原晋级 run ID、已公开标签、完整产品提交和独立核验的 SHA256SUMS 摘要，先用默认 `apply=false` 检查计划。仅在已有恢复写入授权且容量检查通过时执行 `apply=true`。只补缺失资产，遇摘要冲突或版本倒退即停止。完整同版本直接复验。确认 `post-release-verify` 和 `verify-gate` 均通过后再报告恢复成功。保留共享写锁、缓存保护期和清理前版本复核，不删除或移动已有标签。缺少原晋级授权记录的历史版本须交由所有者核查。
