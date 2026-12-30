#!/usr/bin/env python3
"""Shared Cloudflare R2 immutable snapshot upload, rollback copy, and retention helpers."""

from __future__ import annotations

import hashlib
import re
import time
from collections.abc import Callable, Sequence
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

