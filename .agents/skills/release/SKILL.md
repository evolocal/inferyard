---
name: release
description: "Prepare, preview, or dispatch an InferYard release PR and workflow on explicit release or version bump requests. Do not trigger for ordinary PRs or changelog edits."
---

# Release

## 发布流程

1. **更新版本与变更记录**：从干净且与远端同步的 `main` 执行[版本工具](../../../tools/release.py)（`mise run release patch|minor|major|X.Y.Z`），统一更新 [Studio 版本](../../../studio/VERSION) 与英文 `CHANGELOG.md` 并开版本 PR。预览加 `--dry-run`，仅本地提交加 `--prepare-only`，维护者可直接加 `--auto-merge --dispatch` 自动入队合并并触发发布。
2. **一键自动构建与发布**：版本 PR 合入 `main` 后，在 `main` 调度[发布工作流](../../../.github/workflows/release.yml)（传入 `version` 及可选 `source_commit`，默认取 `main` HEAD）：
   - 三端并行构建 Studio/CLI/`inferyardd`、校验 `-buildvcs=true`、macOS 并发双公证并验证 DMG、Windows 验证 Inno 安装/卸载，按平台快速上传原件；
   - 自动生成 `SHA256SUMS` 与 `latest.json` → 单次 R2 容量/防降级预检（必要时自动清理超过 10 分钟的旧版本目录）→ 发布 GitHub Release 并幂等同步至 Cloudflare R2 → `post-release-verify` 校验公网 `latest.json`、CORS 响应头、`SHA256SUMS` 摘要及全量资产 `HEAD`。
   - 需要发前试包时传 `draft=true`（发为 GitHub Draft Release 并跳过 R2）；三端真机原生 UI 验收完全由 `hardware-train.yml` 独立承担，`release.yml` 不绑定任何自托管真机验收节点，避免离线节点阻塞发版。
   - `draft=true` 试包确认后，正式发布传 `-f promote_from_run_id=<run_id>` 直接晋升同批构建原件，无需重新编译。发版前可运行 `mise run audit:release-readiness` 做左移就绪审计。

```sh
gh workflow run release.yml --ref main -f version="$VERSION" -f source_commit="$SOURCE_COMMIT"
```

## 已公开版本 R2 恢复

GitHub Release 已公开但 R2 上传或公网校验失败时，禁止删除或强移远端 tag；直接在 `main` 调度[恢复工作流](../../../.github/workflows/recover-release-r2.yml)（传入 `tag`，先用默认 `apply=false` 预演，确认后设 `apply=true`）。该入口兼容所有历史与新版本，验证 GitHub Release 资产 `SHA256SUMS` 后幂等补传缺失文件，并复用 `post-release-verify` 验真。
