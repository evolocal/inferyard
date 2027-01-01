#!/usr/bin/env python3
"""Incremental, idempotent Cloudflare R2 release backfill with zero-write equal-version re-verification."""

from __future__ import annotations

import argparse
import json
import os
import re
import subprocess
import sys
import tempfile
from collections.abc import Sequence
from datetime import datetime
from pathlib import Path

_TOOLS_DIR = str(Path(__file__).resolve().parent)
if _TOOLS_DIR not in sys.path:
    sys.path.insert(0, _TOOLS_DIR)

import publish_r2_release as publisher
import r2_account_budget as budget
import r2_registry as registry

_INSTALLER_KEYS = frozenset({"install.sh", "install.ps1"})


def _version(tag: str | None) -> tuple[int, int, int]:
    if not tag or not re.fullmatch(r"v(?:0|[1-9][0-9]*)(?:\.(?:0|[1-9][0-9]*)){2}", tag):
        raise ValueError("Expected an existing stable release version")
    major, minor, patch = (int(part) for part in tag[1:].split("."))
    return major, minor, patch


def _write_github_output(values: dict[str, str], output_path: Path | None = None) -> None:
    target = output_path or (Path(raw) if (raw := os.environ.get("GITHUB_OUTPUT", "").strip()) else None)
    if target is None:
        return
    with target.open("a", encoding="utf-8") as handle:
        for key, val in values.items():
            handle.write(f"{key}={val}\n")


def _normalize_manifest_assets(doc: dict[str, budget.JsonData], label: str) -> dict[str, tuple[str, str, int]]:
    raw_assets = doc.get("assets")
    if not isinstance(raw_assets, list) or not raw_assets:
        raise ValueError(f"{label} missing assets list")
    normalized: dict[str, tuple[str, str, int]] = {}
    for item in raw_assets:
        if not isinstance(item, dict):
            raise ValueError(f"{label} contains non-object asset entry")
        name = item.get("name")
        primary = item.get("browser_download_url")
        fallback = item.get("fallback_download_url", "")
        size = item.get("size")
        if (
            not isinstance(name, str) or not name
            or not isinstance(primary, str) or not primary
            or not isinstance(fallback, str)
            or type(size) is not int or size <= 0
            or name in normalized
        ):
            raise ValueError(f"{label} has invalid or duplicate asset metadata: {name!r}")
        normalized[name] = (primary, fallback, size)
    return normalized


def _validate_same_version_manifest(
    remote: dict[str, budget.JsonData],
    expected: dict[str, budget.JsonData],
    tag: str,
) -> None:
    if remote.get("tag_name") != tag:
        raise ValueError(f"Existing R2 latest.json tag_name mismatch: {remote.get('tag_name')!r}")
    if remote.get("draft") is not False or remote.get("prerelease") is not False:
        raise ValueError(f"Existing R2 latest.json for {tag} must be non-draft and non-prerelease")
    if remote.get("html_url") != expected.get("html_url"):
        raise ValueError(f"Existing R2 latest.json html_url conflicts for {tag}")
    body = remote.get("body")
    if not isinstance(body, str) or not body.strip():
        raise ValueError(f"Existing R2 latest.json for {tag} has empty release body")
    published_at = remote.get("published_at")
    if not isinstance(published_at, str) or datetime.fromisoformat(published_at).tzinfo is None:
        raise ValueError(f"Existing R2 latest.json for {tag} has invalid published_at")
    if _normalize_manifest_assets(remote, "existing R2 latest.json") != _normalize_manifest_assets(
        expected, "verified recovery latest.json"
    ):
        raise ValueError(f"Existing R2 latest.json assets conflict with verified release {tag}")


def remote_digest(bucket: str, endpoint_url: str, key: str) -> str:
    with tempfile.TemporaryDirectory() as tmp:
        target = Path(tmp) / "existing"
        subprocess.run(
            ["aws", "s3", "cp", f"s3://{bucket}/{key}", str(target), "--endpoint-url", endpoint_url, "--no-progress"],
            check=True,
        )
        return registry.sha256_file(target)[0]


def pending_uploads(
    bucket: str,
    endpoint_url: str,
    tag: str,
    plan: list[publisher.UploadSpec],
) -> list[publisher.UploadSpec]:
    prefix = f"releases/{tag}/"
    existing = {o.key: o.size for o in budget.list_bucket_objects(bucket, endpoint_url, prefix=prefix)}
    pending: list[publisher.UploadSpec] = []
    for spec in plan:
        if spec.key not in existing:
            pending.append(spec)
            continue
        sha, size = registry.sha256_file(spec.source)
        if size != existing.pop(spec.key) or sha != remote_digest(bucket, endpoint_url, spec.key):
            raise ValueError(f"Existing immutable asset differs: {spec.key}")
    if existing:
        raise ValueError("Unexpected objects under the release prefix")
    return pending


def plan_backfill(
    *,
    bucket: str,
    endpoint_url: str,
    tag: str,
    root: Path,
) -> tuple[list[publisher.UploadSpec], bool]:
    target_ver = _version(tag)
    remote_manifest = budget.read_s3_json_object(bucket, endpoint_url, "latest.json")
    raw_remote_tag = remote_manifest.get("tag_name") if isinstance(remote_manifest, dict) else None
    remote_tag = raw_remote_tag.strip() if isinstance(raw_remote_tag, str) and raw_remote_tag.strip() else None
    remote_ver = _version(remote_tag)
    if remote_ver > target_ver:
        raise ValueError(f"Refusing to downgrade R2 release from {remote_tag} to {tag}")

    full_plan = publisher.build_upload_plan(
        tag=tag,
        assets_dir=root / "assets",
        manifest_path=root / "latest.json",
        install_sh=root / "install.sh",
        install_ps1=root / "install.ps1",
    )
    pending = pending_uploads(bucket, endpoint_url, tag, full_plan)
    if remote_ver < target_ver:
        return pending, False

    if not isinstance(remote_manifest, dict):
        raise ValueError("Expected an existing stable release version")
    expected_raw: budget.JsonData = json.loads((root / "latest.json").read_text(encoding="utf-8"))
    if not isinstance(expected_raw, dict):
        raise ValueError("Verified recovery latest.json must be a JSON object")
    _validate_same_version_manifest(remote_manifest, expected_raw, tag)

    existing_installers = {
        o.key: o.size
        for o in budget.list_bucket_objects(bucket, endpoint_url, prefix="install.")
        if o.key in _INSTALLER_KEYS
    }
    prefix = f"releases/{tag}/"
    filtered: list[publisher.UploadSpec] = []
    for spec in pending:
        if spec.key.startswith(prefix):
            filtered.append(spec)
        elif spec.key in _INSTALLER_KEYS and existing_installers.get(spec.key, 0) <= 0:
            filtered.append(spec)
    return filtered, not filtered


def main(argv: Sequence[str] | None = None) -> int:
    parser = argparse.ArgumentParser(allow_abbrev=False)
    parser.add_argument("--tag", required=True)
    parser.add_argument("--out", required=True, type=Path)
    parser.add_argument("--apply", action="store_true")
    parser.add_argument("--github-output", type=Path, default=None)
    args = parser.parse_args(list(argv) if argv is not None else None)
    account = os.environ.get("R2_ACCOUNT_ID", "").strip()
    bucket = os.environ.get("R2_BUCKET", "").strip()
    if not account or not bucket:
        raise ValueError("Missing required R2_ACCOUNT_ID or R2_BUCKET")
    endpoint = f"https://{account}.r2.cloudflarestorage.com"
    plan, already_complete = plan_backfill(
        bucket=bucket,
        endpoint_url=endpoint,
        tag=str(args.tag),
        root=args.out,
    )
    _write_github_output(
        {
            "already_complete": str(already_complete).lower(),
            "pending_uploads": str(len(plan)),
        },
        args.github_output,
    )
    if already_complete:
        print(f"R2 release {args.tag} is already complete and verified (0 uploads needed); skipping writes.")
        return 0
    return publisher.publish_upload_plan(
        plan,
        tag=str(args.tag),
        bucket=bucket,
        endpoint_url=endpoint,
        account_id=account,
        dry_run=not args.apply,
        enforce_account_budget=True,
        keep_releases=0,
        resume=True,
    )


if __name__ == "__main__":
    raise SystemExit(main())
