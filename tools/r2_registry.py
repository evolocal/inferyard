#!/usr/bin/env python3
"""Shared Cloudflare R2 immutable snapshot upload, rollback copy, and retention helpers."""

from __future__ import annotations

import hashlib
import json
import re
import tempfile
import time
from collections.abc import Callable, Sequence
from datetime import datetime, timezone
from pathlib import Path
from urllib import parse as url_parse

import r2_account_budget as budget

IMMUTABLE_CACHE_CONTROL = "public, max-age=31536000, immutable"
MUTABLE_CACHE_CONTROL = "public, max-age=300"
JSON_CONTENT_TYPE = "application/json; charset=utf-8"
TEXT_CONTENT_TYPE = "text/plain; charset=utf-8"
SHA256_RE = re.compile(r"^[0-9a-f]{64}$")
_CHUNK_SIZE = 1024 * 1024
_TRANSIENT_UPLOAD_ERRORS = (
    "invalidpart",
    "slowdown",
    "internalerror",
    "serviceunavailable",
    "requesttimeout",
    "connection reset",
    "broken pipe",
    "timed out",
)


def validate_sha256(raw: str, label: str = "sha256") -> str:
    clean = raw.strip().lower()
    if SHA256_RE.fullmatch(clean) is None:
        raise ValueError(f"invalid {label}: {raw!r}")
    return clean


def sha256_file(path: Path) -> tuple[str, int]:
    hasher, total = hashlib.sha256(), 0
    with path.open("rb") as stream:
        while chunk := stream.read(_CHUNK_SIZE):
            hasher.update(chunk)
            total += len(chunk)
    return hasher.hexdigest(), total


def upload_file_with_retry(
    src: Path,
    *,
    bucket: str,
    key: str,
    endpoint_url: str,
    content_type: str,
    cache_control: str,
    runner: budget.Runner,
    error_cls: type[RuntimeError] = RuntimeError,
    max_attempts: int = 3,
    sleep_fn: Callable[[float], None] = time.sleep,
) -> None:
    target = f"s3://{bucket}/{key}"
    cmd = [
        "aws",
        "s3",
        "cp",
        str(src),
        target,
        "--endpoint-url",
        endpoint_url,
        "--content-type",
        content_type,
        "--cache-control",
        cache_control,
        "--no-progress",
    ]
    for attempt in range(1, max(1, max_attempts) + 1):
        res = runner(cmd)
        if res.returncode == 0:
            return
        err_text = (res.stderr or res.stdout or "").strip()
        if attempt < max_attempts and any(tok in err_text.lower() for tok in _TRANSIENT_UPLOAD_ERRORS):
            sleep_fn(2.0 * attempt)
            continue
        raise error_cls(f"failed to upload {src.name} to {target}: {err_text}")


def copy_s3_object(
    src_key: str,
    dst_key: str,
    *,
    bucket: str,
    endpoint_url: str,
    content_type: str,
    cache_control: str,
    runner: budget.Runner,
    error_cls: type[RuntimeError] = RuntimeError,
) -> None:
    clean_bucket = budget.validate_bucket(bucket)
    clean_ep = budget.validate_endpoint_url(endpoint_url)
    clean_src = src_key.strip().lstrip("/")
    clean_dst = dst_key.strip().lstrip("/")
    if not clean_src or not clean_dst or ".." in clean_src.split("/") or ".." in clean_dst.split("/"):
        raise ValueError(f"unsafe S3 copy keys: {src_key!r} -> {dst_key!r}")
    copy_source = f"{clean_bucket}/{url_parse.quote(clean_src, safe='/')}"
    cmd = [
        "aws",
        "s3api",
        "copy-object",
        "--bucket",
        clean_bucket,
        "--copy-source",
        copy_source,
        "--key",
        clean_dst,
        "--metadata-directive",
        "REPLACE",
        "--content-type",
        content_type,
        "--cache-control",
        cache_control,
        "--endpoint-url",
        clean_ep,
    ]
    res = runner(cmd)
    if res.returncode != 0:
        err_text = (res.stderr or res.stdout or "").strip()
        raise error_cls(f"failed to copy s3://{clean_bucket}/{clean_src} to {clean_dst}: {err_text}")


def plan_snapshot_prune(
    objects: Sequence[budget.S3Object],
    *,
    key_re: re.Pattern[str],
    keep_snapshots: int,
    protected_shas: Sequence[str] = (),
) -> tuple[tuple[str, ...], tuple[str, ...], tuple[budget.S3Object, ...]]:
    if keep_snapshots < 1:
        raise ValueError(f"keep_snapshots must be >= 1 (got {keep_snapshots})")
    by_sha: dict[str, list[budget.S3Object]] = {}
    for obj in objects:
        if (m := key_re.fullmatch(obj.key)) is not None:
            by_sha.setdefault(m.group(1).lower(), []).append(obj)
    ordered = sorted(
        by_sha,
        key=lambda sha: (max((o.last_modified for o in by_sha[sha]), default=""), sha),
        reverse=True,
    )
    protected = set(ordered[:keep_snapshots]) | {s.strip().lower() for s in protected_shas if s.strip()}
    kept = tuple(s for s in ordered if s in protected)
    pruned = tuple(s for s in ordered if s not in protected)
    to_del = tuple(sorted((o for s in pruned for o in by_sha[s]), key=lambda o: o.key))
    return kept, pruned, to_del


def rollback_json_snapshot(
    *,
    bucket: str,
    endpoint_url: str,
    snapshot_prefix: str,
    live_key: str,
    filename: str,
    rollback_sha256: str,
    validate_doc: Callable[[dict[str, budget.JsonData], str], None],
    dry_run: bool = False,
    runner: budget.Runner = budget._default_runner,
    error_cls: type[RuntimeError] = RuntimeError,
) -> tuple[str, str]:
    clean_bucket = budget.validate_bucket(bucket)
    clean_ep = budget.validate_endpoint_url(endpoint_url)
    target_sha = validate_sha256(rollback_sha256, "rollback_sha256")
    src_key = f"{snapshot_prefix.rstrip('/')}/{target_sha}/{filename}"
    doc = budget.read_s3_json_object(clean_bucket, clean_ep, src_key, runner=runner)
    if doc is None:
        raise error_cls(f"immutable snapshot not found: {src_key}")
    validate_doc(doc, target_sha)
    if dry_run:
        print(f"[dry-run] Would copy s3://{clean_bucket}/{src_key} -> s3://{clean_bucket}/{live_key}")
    else:
        copy_s3_object(
            src_key,
            live_key,
            bucket=clean_bucket,
            endpoint_url=clean_ep,
            content_type=JSON_CONTENT_TYPE,
            cache_control=MUTABLE_CACHE_CONTROL,
            runner=runner,
            error_cls=error_cls,
        )
        print(f"Restored {live_key} from {src_key}")
    return target_sha, src_key


def build_engine_mirror_manifest_doc(
    verified_doc: dict[str, budget.JsonData],
    *,
    public_base: str = "https://updates.evolocal.ai",
    error_cls: type[RuntimeError] = RuntimeError,
) -> dict[str, budget.JsonData]:
    if isinstance(ver := verified_doc.get("schema_version"), bool) or ver != 1:
        raise error_cls(f"unsupported verified catalog schema_version: {ver!r}")
    engines = verified_doc.get("engines")
    if not isinstance(engines, dict) or not engines:
        raise error_cls("verified catalog snapshot missing non-empty 'engines'")
    raw_base = verified_doc.get("mirror_base")
    base = (raw_base.strip().rstrip("/") if isinstance(raw_base, str) and raw_base.strip() else public_base.rstrip("/"))
    base = budget.validate_endpoint_url(base).rstrip("/")
    assets: list[budget.JsonData] = []
    seen_keys: set[str] = set()
    total_bytes = 0

    def _add_artifact(art: budget.JsonData, ctx: str) -> None:
        nonlocal total_bytes
        if not isinstance(art, dict) or art.get("tier2_mirror") is not True:
            return
        fields: dict[str, str] = {}
        for f in ("id", "family", "release_id", "platform", "role", "filename", "url", "sha256"):
            val = art.get(f)
            if not isinstance(val, str) or not val.strip():
                raise error_cls(f"{ctx} missing non-empty string {f!r}")
            fields[f] = val.strip()
        sha = validate_sha256(fields["sha256"], f"{ctx}.sha256")
        size = art.get("bytes")
        if isinstance(size, bool) or not isinstance(size, int) or size <= 0:
            raise error_cls(f"{ctx} requires positive integer 'bytes'")
        r2_key = f"engines/blobs/{sha}/{fields['filename']}"
        if r2_key in seen_keys:
            return
        seen_keys.add(r2_key)
        total_bytes += size
        assets.append({
            "id": fields["id"],
            "family": fields["family"],
            "release_id": fields["release_id"],
            "platform": fields["platform"],
            "role": fields["role"],
            "filename": fields["filename"],
            "upstream_url": budget.validate_endpoint_url(fields["url"]),
            "r2_key": r2_key,
            "r2_url": f"{base}/{r2_key}",
            "sha256": sha,
            "bytes": size,
        })

    for fam_key, fam_obj in engines.items():
        if not isinstance(fam_obj, dict) or not isinstance(rels := fam_obj.get("releases"), list):
            raise error_cls(f"engines[{fam_key}].releases must be a list")
        for r_idx, rel in enumerate(rels):
            if not isinstance(rel, dict):
                raise error_cls(f"engines[{fam_key}].releases[{r_idx}] must be an object")
            if rel.get("source") is not None:
                _add_artifact(rel.get("source"), f"engines[{fam_key}].releases[{r_idx}].source")
            builds = rel.get("builds")
            if not isinstance(builds, list):
                raise error_cls(f"engines[{fam_key}].releases[{r_idx}].builds must be a list")
            for b_idx, build in enumerate(builds):
                if isinstance(build, dict) and isinstance(arts := build.get("artifacts"), list):
                    for a_idx, art in enumerate(arts):
                        _add_artifact(art, f"engines[{fam_key}].releases[{r_idx}].builds[{b_idx}].artifacts[{a_idx}]")
    shared_runtimes = verified_doc.get("shared_runtimes")
    if isinstance(shared_runtimes, dict):
        for rt_key, rt_art in shared_runtimes.items():
            _add_artifact(rt_art, f"shared_runtimes[{rt_key}]")
    return {
        "schema_version": 1,
        "tier": "tier2",
        "mirror_base": base,
        "total_bytes": total_bytes,
        "assets": assets,
        "retired": [],
    }


def rollback_verified_engine_snapshot(
    *,
    bucket: str,
    endpoint_url: str,
    rollback_sha256: str,
    account_id: str | None = None,
    api_token: str | None = None,
    public_base: str = "https://updates.evolocal.ai",
    soft_limit_gb: float = budget.DEFAULT_SOFT_LIMIT_GB,
    hard_limit_gb: float = budget.DEFAULT_HARD_LIMIT_GB,
    dry_run: bool = False,
    runner: budget.Runner = budget._default_runner,
    api_fetcher: budget.ApiFetcher = budget._default_cf_api_fetcher,
    error_cls: type[RuntimeError] = RuntimeError,
) -> tuple[str, str]:
    clean_bucket = budget.validate_bucket(bucket)
    clean_ep = budget.validate_endpoint_url(endpoint_url)
    target_sha = validate_sha256(rollback_sha256, "rollback_sha256")
    src_key = f"engines/snapshots/{target_sha}/verified.json"
    doc = budget.read_s3_json_object(clean_bucket, clean_ep, src_key, runner=runner)
    if doc is None:
        raise error_cls(f"immutable verified.json snapshot not found: {src_key}")

    manifest_doc = build_engine_mirror_manifest_doc(doc, public_base=public_base, error_cls=error_cls)
    existing_blobs = budget.list_bucket_objects(clean_bucket, clean_ep, prefix="engines/blobs/", runner=runner)
    blobs_by_key = {o.key: o for o in existing_blobs}
    raw_assets = manifest_doc.get("assets")
    if not isinstance(raw_assets, list):
        raise error_cls("mirror manifest missing assets list")
    desired_keys: set[str] = set()
    missing: list[str] = []
    for item in raw_assets:
        if not isinstance(item, dict):
            raise error_cls("mirror manifest contains non-object asset")
        r2_key = str(item["r2_key"])
        raw_bytes = item.get("bytes")
        want_size = raw_bytes if isinstance(raw_bytes, int) and not isinstance(raw_bytes, bool) else -1
        desired_keys.add(r2_key)
        existing = blobs_by_key.get(r2_key)
        if existing is None or existing.size != want_size:
            missing.append(r2_key)
    if missing:
        raise error_cls(
            f"cannot rollback engines/verified.json to {target_sha}: "
            f"{len(missing)} required tier2 blob(s) missing from R2 ({', '.join(missing[:3])})"
        )

    now_iso = datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    prev_manifest = budget.read_s3_json_object(clean_bucket, clean_ep, "engines/manifest.json", runner=runner)
    prev_retired_ts: dict[str, str] = {}
    if prev_manifest and isinstance(prev_ret := prev_manifest.get("retired"), list):
        for entry in prev_ret:
            if isinstance(entry, dict) and isinstance(entry.get("r2_key"), str) and isinstance(entry.get("retired_at"), str):
                prev_retired_ts[entry["r2_key"]] = entry["retired_at"]
    retired_entries: list[budget.JsonData] = []
    for obj in sorted(existing_blobs, key=lambda o: o.key):
        if obj.key in desired_keys:
            continue
        parts = obj.key.split("/")
        blob_sha = parts[2] if len(parts) >= 4 and SHA256_RE.fullmatch(parts[2]) else ""
        retired_entries.append({
            "r2_key": obj.key,
            "sha256": blob_sha,
            "bytes": obj.size,
            "retired_at": prev_retired_ts.get(obj.key, now_iso),
        })
    manifest_doc["retired"] = retired_entries
    manifest_bytes = (json.dumps(manifest_doc, indent=2) + "\n").encode("utf-8")

    existing_eng = budget.list_bucket_objects(clean_bucket, clean_ep, prefix="engines/", runner=runner)
    eng_sizes = {o.key: o.size for o in existing_eng}
    snap_size = eng_sizes.get(src_key, len(json.dumps(doc).encode("utf-8")))
    net_delta = max(0, len(manifest_bytes) - eng_sizes.get("engines/manifest.json", 0)) + max(
        0, snap_size - eng_sizes.get("engines/verified.json", 0)
    )
    _, verdict = budget.measure_and_evaluate_budget(
        bucket=clean_bucket,
        endpoint_url=clean_ep,
        net_delta_bytes=net_delta,
        account_id=account_id,
        api_token=api_token,
        soft_limit_gb=soft_limit_gb,
        hard_limit_gb=hard_limit_gb,
        runner=runner,
        api_fetcher=api_fetcher,
    )
    if verdict.status == budget.STATUS_BLOCKED:
        raise error_cls(budget.format_budget_report(verdict))

    if dry_run:
        print(f"[dry-run] Would upload s3://{clean_bucket}/engines/manifest.json and copy s3://{clean_bucket}/{src_key} -> s3://{clean_bucket}/engines/verified.json")
        return target_sha, src_key

    with tempfile.TemporaryDirectory(prefix="inferyard-r2-rollback-") as tmp:
        manifest_path = Path(tmp) / "manifest.json"
        manifest_path.write_bytes(manifest_bytes)
        upload_file_with_retry(
            manifest_path,
            bucket=clean_bucket,
            key="engines/manifest.json",
            endpoint_url=clean_ep,
            content_type=JSON_CONTENT_TYPE,
            cache_control=MUTABLE_CACHE_CONTROL,
            runner=runner,
            error_cls=error_cls,
        )
        try:
            copy_s3_object(
                src_key,
                "engines/verified.json",
                bucket=clean_bucket,
                endpoint_url=clean_ep,
                content_type=JSON_CONTENT_TYPE,
                cache_control=MUTABLE_CACHE_CONTROL,
                runner=runner,
                error_cls=error_cls,
            )
        except Exception as copy_exc:
            live_after = budget.read_s3_json_object(clean_bucket, clean_ep, "engines/verified.json", runner=runner)
            if live_after != doc and prev_manifest is not None:
                prev_path = Path(tmp) / "prev-manifest.json"
                prev_path.write_text(json.dumps(prev_manifest, indent=2) + "\n", encoding="utf-8")
                try:
                    upload_file_with_retry(
                        prev_path,
                        bucket=clean_bucket,
                        key="engines/manifest.json",
                        endpoint_url=clean_ep,
                        content_type=JSON_CONTENT_TYPE,
                        cache_control=MUTABLE_CACHE_CONTROL,
                        runner=runner,
                        error_cls=error_cls,
                    )
                except Exception as restore_exc:
                    raise error_cls(
                        f"{copy_exc}; failed to restore previous engines/manifest.json: {restore_exc}"
                    ) from copy_exc
            raise
    print(f"Restored engines/manifest.json and engines/verified.json from {src_key}")
    return target_sha, src_key

