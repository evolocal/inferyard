#!/usr/bin/env python3
"""Synchronize Tier 2 engine archives to Cloudflare R2 with account-wide <= 9.0 GB gate and dual GC."""

from __future__ import annotations

import argparse
import hashlib
import json
import re
import sys
import tempfile
import time
from collections.abc import Callable
from dataclasses import dataclass
from datetime import datetime, timedelta, timezone
from pathlib import Path
from urllib import error as url_error, request as url_request

_TOOLS_DIR = str(Path(__file__).resolve().parent)
if _TOOLS_DIR not in sys.path:
    sys.path.insert(0, _TOOLS_DIR)

import r2_account_budget as budget
import r2_registry as registry

DEFAULT_PUBLIC_BASE, DEFAULT_GRACE_DAYS, DEFAULT_KEEP_SNAPSHOTS = "https://updates.evolocal.ai", 1, 20
MANIFEST_R2_KEY, VERIFIED_R2_KEY, BLOBS_PREFIX, VERIFIED_SNAPSHOTS_PREFIX = "engines/manifest.json", "engines/verified.json", "engines/blobs/", "engines/snapshots/"
IMMUTABLE_CACHE_CONTROL, MUTABLE_CACHE_CONTROL, JSON_CONTENT_TYPE = registry.IMMUTABLE_CACHE_CONTROL, registry.MUTABLE_CACHE_CONTROL, registry.JSON_CONTENT_TYPE
_USER_AGENT, _CHUNK_SIZE, _SHA256_RE = "inferyard-sync-r2-engines", 1024 * 1024, registry.SHA256_RE
_BLOB_KEY_RE = re.compile(r"^engines/blobs/([0-9a-f]{64})/([^/]+)$")
_VERIFIED_SNAPSHOT_KEY_RE = re.compile(r"^engines/snapshots/([0-9a-f]{64})/verified\.json$")

type Downloader = Callable[[str, Path], tuple[str, int]]

class EngineSyncError(RuntimeError):
    """Raised when Tier 2 engine manifest parsing, download, or R2 sync fails."""

@dataclass(frozen=True)
class EngineAsset:
    id: str
    family: str
    release_id: str
    platform: str
    role: str
    filename: str
    upstream_url: str
    r2_key: str
    r2_url: str
    sha256: str
    bytes: int

@dataclass(frozen=True)
class RetiredBlob:
    r2_key: str
    sha256: str
    bytes: int
    retired_at: str

@dataclass(frozen=True)
class EngineMirrorManifest:
    schema_version: int
    tier: str
    mirror_base: str
    total_bytes: int
    assets: tuple[EngineAsset, ...]
    retired: tuple[RetiredBlob, ...]

def content_type_for_engine_asset(filename: str) -> str:
    lower = filename.lower()
    if lower.endswith((".tar.gz", ".tgz")):
        return "application/gzip"
    if lower.endswith(".zip"):
        return "application/zip"
    if lower.endswith((".tar.zst", ".zst")):
        return "application/zstd"
    return JSON_CONTENT_TYPE if lower.endswith(".json") else "application/octet-stream"

def _parse_utc(raw: str) -> datetime:
    text = raw.strip()
    dt = datetime.fromisoformat(text[:-1] + "+00:00" if text.endswith("Z") else text)
    return (dt.replace(tzinfo=timezone.utc) if dt.tzinfo is None else dt).astimezone(timezone.utc)

def _format_utc(dt: datetime) -> str:
    return dt.astimezone(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")

def _req_str(obj: dict[str, budget.JsonData], field: str, ctx: str) -> str:
    val = obj.get(field)
    if not isinstance(val, str) or not val.strip():
        raise EngineSyncError(f"{ctx} missing non-empty string {field!r}")
    return val.strip()

def _req_pos_int(obj: dict[str, budget.JsonData], field: str, ctx: str) -> int:
    val = obj.get(field)
    if isinstance(val, bool) or not isinstance(val, int) or val <= 0:
        raise EngineSyncError(f"{ctx} requires positive integer {field!r} (got {val!r})")
    return val

def _parse_retired(raw: budget.JsonData) -> tuple[RetiredBlob, ...]:
    if not isinstance(raw, list):
        return ()
    entries: list[RetiredBlob] = []
    for item in raw:
        if not isinstance(item, dict):
            continue
        key, ts, size, sha = item.get("r2_key"), item.get("retired_at"), item.get("bytes"), item.get("sha256")
        if not (isinstance(key, str) and key.startswith(BLOBS_PREFIX) and isinstance(ts, str)
                and not isinstance(size, bool) and isinstance(size, int) and size >= 0):
            continue
        try:
            entries.append(RetiredBlob(key, sha if isinstance(sha, str) else "", size, _format_utc(_parse_utc(ts))))
        except ValueError:
            continue
    return tuple(entries)

def parse_manifest(doc: dict[str, budget.JsonData], *, public_base: str | None = None) -> EngineMirrorManifest:
    """Validate and parse an engine-mirror-manifest.v1 JSON document."""
    ver = doc.get("schema_version")
    if isinstance(ver, bool) or ver != 1:
        raise EngineSyncError(f"unsupported engine mirror manifest schema_version: {ver!r}")
    tier = doc.get("tier")
    clean_tier = tier.strip() if isinstance(tier, str) and tier.strip() else "tier2"
    raw_base = doc.get("mirror_base")
    manifest_base = raw_base.strip().rstrip("/") if isinstance(raw_base, str) and raw_base.strip() else DEFAULT_PUBLIC_BASE
    override = public_base.strip().rstrip("/") if public_base and public_base.strip() else ""
    effective_base = budget.validate_endpoint_url(override or manifest_base).rstrip("/")
    rewrite = bool(override and override != manifest_base)

    raw_assets = doc.get("assets")
    if not isinstance(raw_assets, list) or not raw_assets:
        raise EngineSyncError("engine mirror manifest must contain a non-empty 'assets' list")
    assets: list[EngineAsset] = []
    seen_keys: set[str] = set()
    for idx, entry in enumerate(raw_assets):
        ctx = f"assets[{idx}]"
        if not isinstance(entry, dict):
            raise EngineSyncError(f"{ctx} must be a JSON object")
        sha256 = _req_str(entry, "sha256", ctx)
        if _SHA256_RE.fullmatch(sha256) is None:
            raise EngineSyncError(f"{ctx} has invalid sha256: {sha256!r}")
        r2_key = _req_str(entry, "r2_key", ctx)
        key_match = _BLOB_KEY_RE.fullmatch(r2_key)
        if key_match is None or key_match.group(1) != sha256 or ".." in r2_key.split("/"):
            raise EngineSyncError(f"{ctx} has invalid or mismatched r2_key: {r2_key!r}")
        if r2_key in seen_keys:
            raise EngineSyncError(f"duplicate r2_key in manifest: {r2_key!r}")
        seen_keys.add(r2_key)
        upstream = budget.validate_endpoint_url(_req_str(entry, "upstream_url", ctx))
        raw_url = entry.get("r2_url")
        r2_url = f"{effective_base}/{r2_key}" if (rewrite or not isinstance(raw_url, str) or not raw_url.strip()) else raw_url.strip()
        assets.append(EngineAsset(
            _req_str(entry, "id", ctx), _req_str(entry, "family", ctx), _req_str(entry, "release_id", ctx),
            _req_str(entry, "platform", ctx), _req_str(entry, "role", ctx), _req_str(entry, "filename", ctx),
            upstream, r2_key, r2_url, sha256, _req_pos_int(entry, "bytes", ctx),
        ))
    return EngineMirrorManifest(1, clean_tier, effective_base, sum(a.bytes for a in assets), tuple(assets), _parse_retired(doc.get("retired")))

def validate_verified_catalog(verified_json: Path, manifest: EngineMirrorManifest) -> None:
    """Validate verified.json structure and verify every tier2_mirror asset is present in manifest."""
    if not verified_json.is_file():
        raise EngineSyncError(f"verified catalog file not found: {verified_json}")
    try:
        parsed: budget.JsonData = json.loads(verified_json.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        raise EngineSyncError(f"invalid verified catalog JSON ({verified_json}): {exc}") from exc
    if not isinstance(parsed, dict):
        raise EngineSyncError(f"verified catalog root must be a JSON object: {verified_json}")
    if isinstance(ver := parsed.get("schema_version"), bool) or ver != 1:
        raise EngineSyncError(f"unsupported verified catalog schema_version: {ver!r}")
    if not isinstance(engines := parsed.get("engines"), dict) or not engines:
        raise EngineSyncError("verified catalog must contain a non-empty 'engines' object")
    manifest_pairs = {(a.sha256.lower(), a.filename) for a in manifest.assets}

    def _check_artifact(art: budget.JsonData, ctx: str) -> None:
        if not isinstance(art, dict):
            raise EngineSyncError(f"{ctx} must be a JSON object")
        if art.get("tier2_mirror") is not True:
            return
        sha, filename = _req_str(art, "sha256", ctx).lower(), _req_str(art, "filename", ctx)
        if _SHA256_RE.fullmatch(sha) is None:
            raise EngineSyncError(f"{ctx} has invalid sha256: {sha!r}")
        if (sha, filename) not in manifest_pairs:
            raise EngineSyncError(f"verified catalog tier2_mirror asset {ctx} ({filename}, sha256={sha}) is missing from mirror manifest")

    if (shared_runtimes := parsed.get("shared_runtimes")) is not None:
        if not isinstance(shared_runtimes, dict):
            raise EngineSyncError("verified catalog 'shared_runtimes' must be a JSON object")
        for rt_key, rt_art in shared_runtimes.items():
            _check_artifact(rt_art, f"shared_runtimes[{rt_key}]")
    for fam_key, fam_obj in engines.items():
        if not isinstance(fam_obj, dict) or not isinstance(releases := fam_obj.get("releases"), list) or not releases:
            raise EngineSyncError(f"engines[{fam_key}].releases must be a non-empty list")
        for r_idx, rel in enumerate(releases):
            r_ctx = f"engines[{fam_key}].releases[{r_idx}]"
            if not isinstance(rel, dict) or not isinstance(builds := rel.get("builds"), list) or not builds:
                raise EngineSyncError(f"{r_ctx}.builds must be a non-empty list")
            if (src := rel.get("source")) is not None:
                _check_artifact(src, f"{r_ctx}.source")
            for b_idx, build in enumerate(builds):
                b_ctx = f"{r_ctx}.builds[{b_idx}]"
                if not isinstance(build, dict):
                    raise EngineSyncError(f"{b_ctx} must be a JSON object")
                if (arts := build.get("artifacts")) is None:
                    continue
                if not isinstance(arts, list):
                    raise EngineSyncError(f"{b_ctx}.artifacts must be a list")
                for a_idx, art in enumerate(arts):
                    _check_artifact(art, f"{b_ctx}.artifacts[{a_idx}]")


def load_desired_manifest(
    *, manifest_json: Path | None, public_base: str | None = None, runner: budget.Runner = budget._default_runner
) -> EngineMirrorManifest:
    """Load desired Tier 2 manifest from file or `go run ./cmd/inferyard engine mirror-manifest`."""
    if manifest_json is not None:
        if not manifest_json.is_file():
            raise EngineSyncError(f"manifest file not found: {manifest_json}")
        raw_text, source = manifest_json.read_text(encoding="utf-8"), str(manifest_json)
    else:
        res = runner(["go", "run", "./cmd/inferyard", "engine", "mirror-manifest"])
        if res.returncode != 0:
            raise EngineSyncError(f"go engine mirror-manifest failed: {(res.stderr or res.stdout or '').strip()}")
        raw_text, source = res.stdout or "", "go run ./cmd/inferyard engine mirror-manifest"
    try:
        parsed: budget.JsonData = json.loads(raw_text)
    except json.JSONDecodeError as exc:
        raise EngineSyncError(f"invalid JSON from {source}: {exc}") from exc
    if not isinstance(parsed, dict):
        raise EngineSyncError(f"expected JSON object from {source}")
    return parse_manifest(parsed, public_base=public_base)

def serialize_manifest(manifest: EngineMirrorManifest, retired: tuple[RetiredBlob, ...]) -> dict[str, budget.JsonData]:
    assets_data: list[budget.JsonData] = [
        {"id": a.id, "family": a.family, "release_id": a.release_id, "platform": a.platform,
         "role": a.role, "filename": a.filename, "upstream_url": a.upstream_url,
         "r2_key": a.r2_key, "r2_url": a.r2_url, "sha256": a.sha256, "bytes": a.bytes}
        for a in manifest.assets
    ]
    retired_data: list[budget.JsonData] = [
        {"r2_key": r.r2_key, "sha256": r.sha256, "bytes": r.bytes, "retired_at": r.retired_at}
        for r in retired
    ]
    return {
        "schema_version": manifest.schema_version, "tier": manifest.tier, "mirror_base": manifest.mirror_base,
        "total_bytes": sum(a.bytes for a in manifest.assets), "assets": assets_data, "retired": retired_data,
    }

def _default_downloader(url: str, dest: Path) -> tuple[str, int]:
    clean_url = budget.validate_endpoint_url(url)
    req = url_request.Request(clean_url, method="GET", headers={"User-Agent": _USER_AGENT})
    hasher, total = hashlib.sha256(), 0
    try:
        with url_request.urlopen(req, timeout=120) as resp, dest.open("wb") as out:
            while chunk := resp.read(_CHUNK_SIZE):
                out.write(chunk)
                hasher.update(chunk)
                total += len(chunk)
    except (url_error.HTTPError, url_error.URLError, TimeoutError, OSError) as exc:
        raise EngineSyncError(f"failed to download {clean_url}: {exc}") from exc
    return hasher.hexdigest(), total

def _upload_file(src: Path, *, bucket: str, key: str, endpoint_url: str, content_type: str, cache_control: str, runner: budget.Runner, max_attempts: int = 3, sleep_fn: Callable[[float], None] = time.sleep) -> None:
    registry.upload_file_with_retry(src, bucket=bucket, key=key, endpoint_url=endpoint_url, content_type=content_type, cache_control=cache_control, runner=runner, error_cls=EngineSyncError, max_attempts=max_attempts, sleep_fn=sleep_fn)

def rollback_verified_catalog(*, bucket: str, endpoint_url: str, rollback_sha256: str, account_id: str | None = None, api_token: str | None = None, public_base: str = DEFAULT_PUBLIC_BASE, soft_limit_gb: float = budget.DEFAULT_SOFT_LIMIT_GB, hard_limit_gb: float = budget.DEFAULT_HARD_LIMIT_GB, dry_run: bool = False, summary_json: Path | None = None, runner: budget.Runner = budget._default_runner, api_fetcher: budget.ApiFetcher = budget._default_cf_api_fetcher) -> int:
    """Restore live engines/manifest.json and engines/verified.json consistently from an immutable snapshot."""
    target_sha, src_key = registry.rollback_verified_engine_snapshot(bucket=bucket, endpoint_url=endpoint_url, rollback_sha256=rollback_sha256, account_id=account_id, api_token=api_token, public_base=public_base, soft_limit_gb=soft_limit_gb, hard_limit_gb=hard_limit_gb, dry_run=dry_run, runner=runner, api_fetcher=api_fetcher, error_cls=EngineSyncError)
    if summary_json is not None:
        summary_json.parent.mkdir(parents=True, exist_ok=True)
        summary_json.write_text(json.dumps({"mode": "rollback", "status": "OK", "dry_run": dry_run, "verified_sha256": target_sha, "snapshot_key": src_key}, indent=2) + "\n", encoding="utf-8")
    return 0

def _classify_orphans(
    existing_blobs: list[budget.S3Object], desired_keys: set[str],
    prev_retired: dict[str, RetiredBlob], now: datetime, grace_days: int,
) -> tuple[list[RetiredBlob], list[budget.S3Object], list[RetiredBlob]]:
    now_iso, grace = _format_utc(now), timedelta(days=grace_days)
    all_retired: list[RetiredBlob] = []
    expired_objs: list[budget.S3Object] = []
    active_retired: list[RetiredBlob] = []
    for obj in sorted(existing_blobs, key=lambda o: o.key):
        if obj.key in desired_keys:
            continue
        prev, match = prev_retired.get(obj.key), _BLOB_KEY_RE.fullmatch(obj.key)
        sha = prev.sha256 if (prev and prev.sha256) else (match.group(1) if match else "")
        retired_at = prev.retired_at if prev is not None else now_iso
        entry = RetiredBlob(obj.key, sha, obj.size, retired_at)
        all_retired.append(entry)
        if now - _parse_utc(retired_at) >= grace:
            expired_objs.append(obj)
        else:
            active_retired.append(entry)
    return all_retired, expired_objs, active_retired

def _execute_prune(
    bucket: str, endpoint_url: str, expired_objs: list[budget.S3Object],
    old_release_objs: tuple[budget.S3Object, ...], *, dry_run: bool, runner: budget.Runner,
) -> tuple[list[str], list[str], int]:
    freed = budget.delete_s3_keys(bucket, endpoint_url, expired_objs, dry_run=dry_run, runner=runner)
    freed += budget.delete_s3_keys(bucket, endpoint_url, old_release_objs, dry_run=dry_run, runner=runner)
    if dry_run:
        return [], [], 0
    return [o.key for o in expired_objs], [o.key for o in old_release_objs], freed

def sync_r2_engines(
    *, bucket: str, endpoint_url: str, manifest_json: Path | None = None, verified_json: Path | None = None,
    account_id: str | None = None, api_token: str | None = None, public_base: str = DEFAULT_PUBLIC_BASE,
    soft_limit_gb: float = budget.DEFAULT_SOFT_LIMIT_GB, hard_limit_gb: float = budget.DEFAULT_HARD_LIMIT_GB,
    release_reserve_gb: float = 0.0, safety_window_seconds: int = 0, grace_days: int = DEFAULT_GRACE_DAYS,
    keep_releases: int = budget.DEFAULT_KEEP_RELEASES, keep_snapshots: int = DEFAULT_KEEP_SNAPSHOTS,
    prune: bool = False, dry_run: bool = False, summary_json: Path | None = None, now: datetime | None = None,
    runner: budget.Runner = budget._default_runner, api_fetcher: budget.ApiFetcher = budget._default_cf_api_fetcher,
    downloader: Downloader = _default_downloader,
) -> int:
    """Sync Tier 2 engine archives to R2 under account-wide <= 9.0 GB hard gate and dual GC."""
    if grace_days < 0 or keep_releases < 0 or keep_snapshots < 1 or safety_window_seconds < 0:
        raise ValueError(f"grace_days ({grace_days}), keep_releases ({keep_releases}), keep_snapshots ({keep_snapshots}), or safety_window_seconds ({safety_window_seconds}) invalid")
    reserve_bytes = budget.nonneg_gb_to_bytes(release_reserve_gb, "release_reserve_gb")
    clean_bucket, clean_ep = budget.validate_bucket(bucket), budget.validate_endpoint_url(endpoint_url)
    current_time = (now or datetime.now(timezone.utc)).astimezone(timezone.utc)

    manifest = load_desired_manifest(manifest_json=manifest_json, public_base=public_base, runner=runner)
    verified_sha, verified_snap_key = "", ""
    if verified_json is not None:
        validate_verified_catalog(verified_json, manifest)
        verified_sha, _ = registry.sha256_file(verified_json)
        verified_snap_key = f"{VERIFIED_SNAPSHOTS_PREFIX}{verified_sha}/verified.json"
    existing_blobs = budget.list_bucket_objects(clean_bucket, clean_ep, prefix=BLOBS_PREFIX, runner=runner)
    prev_doc = budget.read_s3_json_object(clean_bucket, clean_ep, MANIFEST_R2_KEY, runner=runner)
    prev_retired = {r.r2_key: r for r in _parse_retired(prev_doc.get("retired") if prev_doc else None)}

    existing_by_key = {o.key: o for o in existing_blobs}
    missing = [a for a in manifest.assets if a.r2_key not in existing_by_key or existing_by_key[a.r2_key].size != a.bytes]
    skipped = [a for a in manifest.assets if a.r2_key in existing_by_key and existing_by_key[a.r2_key].size == a.bytes]
    all_retired, expired_objs, active_retired = _classify_orphans(
        existing_blobs, {a.r2_key for a in manifest.assets}, prev_retired, current_time, grace_days
    )

    old_release_objs: tuple[budget.S3Object, ...] = ()
    if prune and keep_releases > 0:
        latest_doc = budget.read_s3_json_object(clean_bucket, clean_ep, "latest.json", runner=runner)
        raw_latest = latest_doc.get("tag_name") if isinstance(latest_doc, dict) else None
        latest_tag = raw_latest.strip() if isinstance(raw_latest, str) and raw_latest.strip() else None
        eff_keep = max(keep_releases, 2) if (
            safety_window_seconds > 0 and budget.cache_safety_window_remaining_seconds(latest_doc, safety_window_seconds=safety_window_seconds, now=current_time) > 0
        ) else keep_releases
        rel_objs = budget.list_bucket_objects(clean_bucket, clean_ep, prefix="releases/", runner=runner)
        old_release_objs = budget.plan_release_prune(
            bucket=clean_bucket, objects=rel_objs, keep_releases=eff_keep, keep_tags=(latest_tag,) if latest_tag else ()
        ).objects_to_delete

    upload_bytes = sum(a.bytes for a in missing)
    usage, verdict = budget.measure_and_evaluate_budget(
        bucket=clean_bucket, endpoint_url=clean_ep, net_delta_bytes=upload_bytes, reserve_bytes=reserve_bytes,
        account_id=account_id, api_token=api_token, soft_limit_gb=soft_limit_gb, hard_limit_gb=hard_limit_gb,
        runner=runner, api_fetcher=api_fetcher,
    )

    pruned_pre_upload, freed_bytes = False, 0
    deleted_orphans: list[str] = []
    deleted_releases: list[str] = []
    if verdict.status == budget.STATUS_BLOCKED and prune and not dry_run and (expired_objs or old_release_objs):
        deleted_orphans, deleted_releases, freed_bytes = _execute_prune(
            clean_bucket, clean_ep, expired_objs, old_release_objs, dry_run=False, runner=runner
        )
        pruned_pre_upload = True
        usage, verdict = budget.measure_and_evaluate_budget(
            bucket=clean_bucket, endpoint_url=clean_ep, net_delta_bytes=upload_bytes, reserve_bytes=reserve_bytes,
            account_id=account_id, api_token=api_token, soft_limit_gb=soft_limit_gb, hard_limit_gb=hard_limit_gb,
            runner=runner, api_fetcher=api_fetcher,
        )

    published_retired = tuple(active_retired if (prune and not dry_run) else all_retired)
    verified_uploaded = False

    def _write_summary(final_status: str, uploaded_keys: list[str], final_bytes: int) -> None:
        if summary_json is None:
            return
        summary_json.parent.mkdir(parents=True, exist_ok=True)
        uploaded_list: list[budget.JsonData] = list(uploaded_keys)
        skipped_list: list[budget.JsonData] = [a.r2_key for a in skipped]
        retired_list: list[budget.JsonData] = [r.r2_key for r in published_retired]
        del_orphans: list[budget.JsonData] = list(deleted_orphans)
        del_releases: list[budget.JsonData] = list(deleted_releases)
        summary_doc: dict[str, budget.JsonData] = {
            "status": final_status, "dry_run": dry_run, "verified_uploaded": verified_uploaded,
            "verified_sha256": verified_sha, "verified_snapshot_key": verified_snap_key,
            "uploaded_keys": uploaded_list, "skipped_keys": skipped_list, "retired_keys": retired_list,
            "deleted_orphan_keys": del_orphans, "deleted_release_keys": del_releases,
            "uploaded_bytes": upload_bytes if (not dry_run and final_status != budget.STATUS_BLOCKED) else 0,
            "freed_bytes": freed_bytes, "final_account_bytes": final_bytes, "budget": budget.verdict_to_dict(verdict),
        }
        summary_json.write_text(json.dumps(summary_doc, indent=2) + "\n", encoding="utf-8")

    if verdict.status == budget.STATUS_BLOCKED:
        print(budget.format_budget_report(verdict), file=sys.stderr)
        _write_summary(budget.STATUS_BLOCKED, [], usage.total_bytes)
        return 1
    if verdict.status == budget.STATUS_WARN:
        print(f"WARNING: {budget.format_budget_report(verdict)}", file=sys.stderr)

    uploaded_keys: list[str] = []
    if dry_run:
        for asset in missing:
            print(f"[dry-run] Would upload s3://{clean_bucket}/{asset.r2_key} ({asset.bytes} B)")
        print(f"[dry-run] Would upload s3://{clean_bucket}/{MANIFEST_R2_KEY} (assets={len(manifest.assets)}, retired={len(published_retired)})")
        if verified_json is not None:
            print(f"[dry-run] Would upload s3://{clean_bucket}/{verified_snap_key}")
            print(f"[dry-run] Would upload s3://{clean_bucket}/{VERIFIED_R2_KEY}")
    else:
        with tempfile.TemporaryDirectory(prefix="inferyard-r2-sync-") as tmp:
            tmp_dir = Path(tmp)
            for idx, asset in enumerate(missing):
                dest = tmp_dir / f"{idx}-{Path(asset.filename).name}"
                actual_sha, actual_bytes = downloader(asset.upstream_url, dest)
                if actual_sha.lower() != asset.sha256 or actual_bytes != asset.bytes:
                    raise EngineSyncError(
                        f"checksum/size mismatch for {asset.id} ({asset.filename}): "
                        f"expected sha256={asset.sha256} bytes={asset.bytes}, got sha256={actual_sha} bytes={actual_bytes}"
                    )
                _upload_file(
                    dest, bucket=clean_bucket, key=asset.r2_key, endpoint_url=clean_ep,
                    content_type=content_type_for_engine_asset(asset.filename),
                    cache_control=IMMUTABLE_CACHE_CONTROL, runner=runner,
                )
                dest.unlink(missing_ok=True)
                uploaded_keys.append(asset.r2_key)
                print(f"Uploaded {asset.r2_key} ({asset.bytes} B)")
            manifest_file = tmp_dir / "manifest.json"
            manifest_file.write_text(json.dumps(serialize_manifest(manifest, published_retired), indent=2) + "\n", encoding="utf-8")
            _upload_file(manifest_file, bucket=clean_bucket, key=MANIFEST_R2_KEY, endpoint_url=clean_ep, content_type=JSON_CONTENT_TYPE, cache_control=MUTABLE_CACHE_CONTROL, runner=runner)
            print(f"Uploaded {MANIFEST_R2_KEY} (assets={len(manifest.assets)}, retired={len(published_retired)})")
            if verified_json is not None:
                _upload_file(verified_json, bucket=clean_bucket, key=verified_snap_key, endpoint_url=clean_ep, content_type=JSON_CONTENT_TYPE, cache_control=IMMUTABLE_CACHE_CONTROL, runner=runner)
                print(f"Uploaded {verified_snap_key}")
                _upload_file(verified_json, bucket=clean_bucket, key=VERIFIED_R2_KEY, endpoint_url=clean_ep, content_type=JSON_CONTENT_TYPE, cache_control=MUTABLE_CACHE_CONTROL, runner=runner)
                verified_uploaded = True
                print(f"Uploaded {VERIFIED_R2_KEY}")

    post_freed = 0
    if prune and not pruned_pre_upload:
        deleted_orphans, deleted_releases, post_freed = _execute_prune(clean_bucket, clean_ep, expired_objs, old_release_objs, dry_run=dry_run, runner=runner)
        freed_bytes += post_freed
    if prune and verified_json is not None:
        snap_objs = budget.list_bucket_objects(clean_bucket, clean_ep, prefix=VERIFIED_SNAPSHOTS_PREFIX, runner=runner)
        _, _, old_snaps = registry.plan_snapshot_prune(snap_objs, key_re=_VERIFIED_SNAPSHOT_KEY_RE, keep_snapshots=keep_snapshots, protected_shas=(verified_sha,))
        if old_snaps:
            snap_freed = budget.delete_s3_keys(clean_bucket, clean_ep, old_snaps, dry_run=dry_run, runner=runner)
            freed_bytes += snap_freed
            post_freed += snap_freed

    final_bytes = max(0, usage.total_bytes + (0 if dry_run else upload_bytes) - post_freed)
    print(
        f"Sync complete [{verdict.status}]: uploaded={len(uploaded_keys)}, skipped={len(skipped)}, "
        f"pruned_orphans={len(deleted_orphans)}, pruned_releases={len(deleted_releases)}, "
        f"final_account={budget.format_gb(final_bytes)}"
    )
    _write_summary(verdict.status, uploaded_keys, final_bytes)
    return 0

def main(argv: list[str] | None = None) -> int:
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--manifest-json", type=Path, default=None)
    p.add_argument("--verified-json", type=Path, default=None)
    p.add_argument("--rollback-sha256", default=None)
    p.add_argument("--bucket", required=True)
    p.add_argument("--account-id", default=None)
    p.add_argument("--endpoint-url", required=True)
    p.add_argument("--public-base", default=DEFAULT_PUBLIC_BASE)
    p.add_argument("--soft-gb", type=float, default=budget.DEFAULT_SOFT_LIMIT_GB)
    p.add_argument("--hard-gb", type=float, default=budget.DEFAULT_HARD_LIMIT_GB)
    p.add_argument("--release-reserve-gb", type=float, default=0.0)
    p.add_argument("--safety-window-seconds", type=int, default=0)
    p.add_argument("--grace-days", type=int, default=DEFAULT_GRACE_DAYS)
    p.add_argument("--keep-releases", type=int, default=budget.DEFAULT_KEEP_RELEASES)
    p.add_argument("--keep-snapshots", type=int, default=DEFAULT_KEEP_SNAPSHOTS)
    p.add_argument("--prune", action="store_true")
    p.add_argument("--dry-run", action="store_true")
    p.add_argument("--summary-json", type=Path, default=None)
    args = p.parse_args(argv)
    try:
        if args.rollback_sha256:
            return rollback_verified_catalog(bucket=args.bucket, endpoint_url=args.endpoint_url, rollback_sha256=args.rollback_sha256, account_id=args.account_id, public_base=args.public_base, soft_limit_gb=args.soft_gb, hard_limit_gb=args.hard_gb, dry_run=args.dry_run, summary_json=args.summary_json)
        return sync_r2_engines(bucket=args.bucket, endpoint_url=args.endpoint_url, manifest_json=args.manifest_json, verified_json=args.verified_json, account_id=args.account_id, public_base=args.public_base, soft_limit_gb=args.soft_gb, hard_limit_gb=args.hard_gb, release_reserve_gb=args.release_reserve_gb, safety_window_seconds=args.safety_window_seconds, grace_days=args.grace_days, keep_releases=args.keep_releases, keep_snapshots=args.keep_snapshots, prune=args.prune, dry_run=args.dry_run, summary_json=args.summary_json)
    except (EngineSyncError, budget.AccountBudgetError, ValueError) as exc:
        print(f"ERROR: {exc}", file=sys.stderr)
        return 1

if __name__ == "__main__":
    raise SystemExit(main())
