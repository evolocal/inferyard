#!/usr/bin/env python3
"""Publish immutable content-addressed catalog snapshots and live pointers to Cloudflare R2."""

from __future__ import annotations

import argparse
import json
import re
import sys
import tempfile
from pathlib import Path

_TOOLS_DIR = str(Path(__file__).resolve().parent)
if _TOOLS_DIR not in sys.path:
    sys.path.insert(0, _TOOLS_DIR)

import r2_account_budget as budget
import r2_registry as registry

DEFAULT_PUBLIC_BASE = "https://updates.evolocal.ai"
DEFAULT_KEEP_SNAPSHOTS = 20
CATALOG_LIVE_PREFIX = "catalog/v1"
CATALOG_SNAPSHOTS_PREFIX = "catalog/v1/snapshots/"
BUNDLE_FILENAME = "catalog.bundle.json"
SHA256_FILENAME = "catalog.bundle.json.sha256"
META_FILENAME = "catalog-meta.json"
_SNAPSHOT_KEY_RE = re.compile(r"^catalog/v1/snapshots/([0-9a-f]{64})/.+$")


class CatalogPublishError(RuntimeError):
    """Raised when catalog bundle verification, R2 publish, or rollback fails."""


def _validate_catalog_meta(
    raw: dict[str, budget.JsonData],
    *,
    expected_sha: str,
    expected_bytes: int | None = None,
) -> dict[str, budget.JsonData]:
    if raw.get("schema_version") != 1 or raw.get("definition") != "catalog-bundle-meta.v1":
        raise CatalogPublishError(
            f"unexpected catalog-meta header: {raw.get('schema_version')!r} / {raw.get('definition')!r}"
        )
    meta_sha = raw.get("sha256")
    if not isinstance(meta_sha, str) or meta_sha.strip().lower() != expected_sha:
        raise CatalogPublishError(f"catalog-meta sha256 mismatch: expected {expected_sha}, got {meta_sha!r}")
    meta_bytes = raw.get("bytes")
    if isinstance(meta_bytes, bool) or not isinstance(meta_bytes, int) or meta_bytes <= 0:
        raise CatalogPublishError(f"invalid catalog-meta bytes: {meta_bytes!r}")
    if expected_bytes is not None and meta_bytes != expected_bytes:
        raise CatalogPublishError(f"catalog-meta bytes mismatch: expected {expected_bytes}, got {meta_bytes}")
    for count_field in ("family_count", "evidence_artifact_count"):
        val = raw.get(count_field)
        if isinstance(val, bool) or not isinstance(val, int) or val <= 0:
            raise CatalogPublishError(f"catalog-meta {count_field} must be positive (got {val!r})")
    return dict(raw)


def validate_catalog_artifacts(
    bundle_path: Path, sha256_path: Path, meta_path: Path
) -> tuple[str, int, dict[str, budget.JsonData]]:
    """Verify bundle, sha256 checksum file, and catalog-meta.json parity before publishing."""
    for label, p in (("bundle", bundle_path), ("sha256", sha256_path), ("meta", meta_path)):
        if not p.is_file():
            raise CatalogPublishError(f"missing {label} file: {p}")
    actual_sha, bundle_bytes = registry.sha256_file(bundle_path)
    sha_token = (sha256_path.read_text(encoding="utf-8").strip().split() or [""])[0].lower()
    if sha_token != actual_sha:
        raise CatalogPublishError(
            f"sha256 file mismatch for {bundle_path.name}: expected {actual_sha}, got {sha_token!r}"
        )
    try:
        parsed_meta: budget.JsonData = json.loads(meta_path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        raise CatalogPublishError(f"invalid catalog-meta JSON ({meta_path}): {exc}") from exc
    if not isinstance(parsed_meta, dict):
        raise CatalogPublishError(f"catalog-meta root must be a JSON object: {meta_path}")
    meta_doc = _validate_catalog_meta(parsed_meta, expected_sha=actual_sha, expected_bytes=bundle_bytes)
    return actual_sha, bundle_bytes, meta_doc


def publish_r2_catalog(
    *,
    bundle_path: Path,
    sha256_path: Path,
    meta_path: Path,
    bucket: str,
    endpoint_url: str,
    account_id: str | None = None,
    api_token: str | None = None,
    public_base: str = DEFAULT_PUBLIC_BASE,
    soft_limit_gb: float = budget.DEFAULT_SOFT_LIMIT_GB,
    hard_limit_gb: float = budget.DEFAULT_HARD_LIMIT_GB,
    keep_snapshots: int = DEFAULT_KEEP_SNAPSHOTS,
    prune: bool = False,
    dry_run: bool = False,
    summary_json: Path | None = None,
    runner: budget.Runner = budget._default_runner,
    api_fetcher: budget.ApiFetcher = budget._default_cf_api_fetcher,
) -> int:
    """Publish immutable catalog/v1/snapshots/<sha256>/ artifacts before updating live pointers."""
    if keep_snapshots < 1:
        raise ValueError(f"keep_snapshots must be >= 1 (got {keep_snapshots})")
    clean_bucket = budget.validate_bucket(bucket)
    clean_ep = budget.validate_endpoint_url(endpoint_url)
    clean_base = budget.validate_endpoint_url(public_base).rstrip("/")

    sha, bundle_bytes, meta_doc = validate_catalog_artifacts(bundle_path, sha256_path, meta_path)
    snap_prefix = f"{CATALOG_SNAPSHOTS_PREFIX}{sha}"
    meta_doc["snapshot_key"] = f"{snap_prefix}/{BUNDLE_FILENAME}"
    meta_doc["snapshot_url"] = f"{clean_base}/{snap_prefix}/{BUNDLE_FILENAME}"
    meta_bytes = (json.dumps(meta_doc, indent=2, ensure_ascii=False) + "\n").encode("utf-8")
    sha_bytes_len = sha256_path.stat().st_size

    existing_all = budget.list_bucket_objects(
        clean_bucket, clean_ep, prefix=f"{CATALOG_LIVE_PREFIX}/", runner=runner
    )
    existing_by_key = {o.key: o for o in existing_all}
    existing_snaps = [o for o in existing_all if o.key.startswith(CATALOG_SNAPSHOTS_PREFIX)]
    live_meta_key = f"{CATALOG_LIVE_PREFIX}/{META_FILENAME}"
    live_sha = ""
    if live_meta_key in existing_by_key:
        prev_live_meta = budget.read_s3_json_object(clean_bucket, clean_ep, live_meta_key, runner=runner)
        raw_live_sha = prev_live_meta.get("sha256") if prev_live_meta else None
        if isinstance(raw_live_sha, str) and registry.SHA256_RE.fullmatch(raw_live_sha.strip().lower()):
            live_sha = raw_live_sha.strip().lower()

    snap_bundle_key = f"{snap_prefix}/{BUNDLE_FILENAME}"
    snap_sha_key = f"{snap_prefix}/{SHA256_FILENAME}"
    snap_meta_key = f"{snap_prefix}/{META_FILENAME}"
    live_bundle_key = f"{CATALOG_LIVE_PREFIX}/{BUNDLE_FILENAME}"
    live_sha_key = f"{CATALOG_LIVE_PREFIX}/{SHA256_FILENAME}"
    snapshot_complete = (
        snap_bundle_key in existing_by_key
        and existing_by_key[snap_bundle_key].size == bundle_bytes
        and snap_sha_key in existing_by_key
        and snap_meta_key in existing_by_key
    )
    target_sizes: dict[str, int] = {
        live_bundle_key: bundle_bytes,
        live_sha_key: sha_bytes_len,
        live_meta_key: len(meta_bytes),
    }
    if not snapshot_complete:
        target_sizes[snap_bundle_key] = bundle_bytes
        target_sizes[snap_sha_key] = sha_bytes_len
        target_sizes[snap_meta_key] = len(meta_bytes)
    delta_bytes = sum(
        max(0, new_size - (existing_by_key[k].size if k in existing_by_key else 0))
        for k, new_size in target_sizes.items()
    )

    pre_protected = tuple(s for s in (sha, live_sha) if s)
    _, pre_pruned_shas, pre_prune_objs = registry.plan_snapshot_prune(
        existing_snaps, key_re=_SNAPSHOT_KEY_RE, keep_snapshots=keep_snapshots, protected_shas=pre_protected
    )
    usage, verdict = budget.measure_and_evaluate_budget(
        bucket=clean_bucket,
        endpoint_url=clean_ep,
        net_delta_bytes=delta_bytes,
        account_id=account_id,
        api_token=api_token,
        soft_limit_gb=soft_limit_gb,
        hard_limit_gb=hard_limit_gb,
        runner=runner,
        api_fetcher=api_fetcher,
    )

    freed_bytes = 0
    deleted_keys: list[str] = []
    pruned_shas_done: list[str] = []
    if verdict.status == budget.STATUS_BLOCKED and prune and not dry_run and pre_prune_objs:
        freed_bytes = budget.delete_s3_keys(clean_bucket, clean_ep, pre_prune_objs, dry_run=False, runner=runner)
        deleted_keys = [o.key for o in pre_prune_objs]
        pruned_shas_done = list(pre_pruned_shas)
        deleted_set = set(deleted_keys)
        existing_snaps = [o for o in existing_snaps if o.key not in deleted_set]
        usage, verdict = budget.measure_and_evaluate_budget(
            bucket=clean_bucket,
            endpoint_url=clean_ep,
            net_delta_bytes=delta_bytes,
            account_id=account_id,
            api_token=api_token,
            soft_limit_gb=soft_limit_gb,
            hard_limit_gb=hard_limit_gb,
            runner=runner,
            api_fetcher=api_fetcher,
        )

    def _write_summary(final_status: str, uploaded: list[str]) -> None:
        if summary_json is None:
            return
        summary_json.parent.mkdir(parents=True, exist_ok=True)
        uploaded_list: list[budget.JsonData] = list(uploaded)
        deleted_list: list[budget.JsonData] = list(deleted_keys)
        pruned_list: list[budget.JsonData] = list(pruned_shas_done)
        doc: dict[str, budget.JsonData] = {
            "mode": "publish",
            "status": final_status,
            "dry_run": dry_run,
            "sha256": sha,
            "snapshot_key": snap_bundle_key,
            "snapshot_url": str(meta_doc["snapshot_url"]),
            "uploaded_keys": uploaded_list,
            "deleted_snapshot_keys": deleted_list,
            "pruned_snapshot_shas": pruned_list,
            "freed_bytes": freed_bytes,
            "budget": budget.verdict_to_dict(verdict),
        }
        summary_json.write_text(json.dumps(doc, indent=2) + "\n", encoding="utf-8")

    if verdict.status == budget.STATUS_BLOCKED:
        print(budget.format_budget_report(verdict), file=sys.stderr)
        _write_summary(budget.STATUS_BLOCKED, [])
        return 1
    if verdict.status == budget.STATUS_WARN:
        print(f"WARNING: {budget.format_budget_report(verdict)}", file=sys.stderr)

    uploaded_keys: list[str] = []
    with tempfile.TemporaryDirectory(prefix="inferyard-r2-catalog-") as tmp:
        staged_meta = Path(tmp) / META_FILENAME
        staged_meta.write_bytes(meta_bytes)
        snapshot_uploads = [
            (bundle_path, snap_bundle_key, registry.JSON_CONTENT_TYPE, registry.IMMUTABLE_CACHE_CONTROL),
            (sha256_path, snap_sha_key, registry.TEXT_CONTENT_TYPE, registry.IMMUTABLE_CACHE_CONTROL),
            (staged_meta, snap_meta_key, registry.JSON_CONTENT_TYPE, registry.IMMUTABLE_CACHE_CONTROL),
        ]
        live_uploads = [
            (bundle_path, live_bundle_key, registry.JSON_CONTENT_TYPE, registry.MUTABLE_CACHE_CONTROL),
            (sha256_path, live_sha_key, registry.TEXT_CONTENT_TYPE, registry.MUTABLE_CACHE_CONTROL),
            (staged_meta, live_meta_key, registry.JSON_CONTENT_TYPE, registry.MUTABLE_CACHE_CONTROL),
        ]
        plan = ([] if snapshot_complete else snapshot_uploads) + live_uploads
        if dry_run:
            for _, key, _, cc in plan:
                print(f"[dry-run] Would upload s3://{clean_bucket}/{key} ({cc})")
        else:
            for src, key, ct, cc in plan:
                registry.upload_file_with_retry(
                    src,
                    bucket=clean_bucket,
                    key=key,
                    endpoint_url=clean_ep,
                    content_type=ct,
                    cache_control=cc,
                    runner=runner,
                    error_cls=CatalogPublishError,
                )
                uploaded_keys.append(key)
                print(f"Uploaded {key}")

    if prune:
        _, post_pruned_shas, post_prune_objs = registry.plan_snapshot_prune(
            existing_snaps, key_re=_SNAPSHOT_KEY_RE, keep_snapshots=keep_snapshots, protected_shas=(sha,)
        )
        if post_prune_objs:
            freed_bytes += budget.delete_s3_keys(
                clean_bucket, clean_ep, post_prune_objs, dry_run=dry_run, runner=runner
            )
            if not dry_run:
                deleted_keys.extend(o.key for o in post_prune_objs)
                pruned_shas_done.extend(post_pruned_shas)

    _write_summary(verdict.status, uploaded_keys)
    return 0


def rollback_r2_catalog(
    *,
    bucket: str,
    endpoint_url: str,
    rollback_sha256: str,
    account_id: str | None = None,
    api_token: str | None = None,
    soft_limit_gb: float = budget.DEFAULT_SOFT_LIMIT_GB,
    hard_limit_gb: float = budget.DEFAULT_HARD_LIMIT_GB,
    dry_run: bool = False,
    summary_json: Path | None = None,
    runner: budget.Runner = budget._default_runner,
    api_fetcher: budget.ApiFetcher = budget._default_cf_api_fetcher,
) -> int:
    """Restore live catalog/v1/* pointers from an immutable catalog/v1/snapshots/<sha256>/ snapshot."""
    clean_bucket = budget.validate_bucket(bucket)
    clean_ep = budget.validate_endpoint_url(endpoint_url)
    target_sha = registry.validate_sha256(rollback_sha256, "rollback_sha256")
    snap_prefix = f"{CATALOG_SNAPSHOTS_PREFIX}{target_sha}"
    meta_doc = budget.read_s3_json_object(
        clean_bucket, clean_ep, f"{snap_prefix}/{META_FILENAME}", runner=runner
    )
    if meta_doc is None:
        raise CatalogPublishError(f"immutable catalog snapshot not found: {snap_prefix}/{META_FILENAME}")
    _validate_catalog_meta(meta_doc, expected_sha=target_sha)

    existing_cat = budget.list_bucket_objects(clean_bucket, clean_ep, prefix=f"{CATALOG_LIVE_PREFIX}/", runner=runner)
    size_by_key = {o.key: o.size for o in existing_cat}
    copies = [
        (f"{snap_prefix}/{BUNDLE_FILENAME}", f"{CATALOG_LIVE_PREFIX}/{BUNDLE_FILENAME}", registry.JSON_CONTENT_TYPE),
        (f"{snap_prefix}/{SHA256_FILENAME}", f"{CATALOG_LIVE_PREFIX}/{SHA256_FILENAME}", registry.TEXT_CONTENT_TYPE),
        (f"{snap_prefix}/{META_FILENAME}", f"{CATALOG_LIVE_PREFIX}/{META_FILENAME}", registry.JSON_CONTENT_TYPE),
    ]
    missing_snaps = [src for src, _, _ in copies if src not in size_by_key]
    if missing_snaps:
        raise CatalogPublishError(f"immutable catalog snapshot incomplete: missing {', '.join(missing_snaps)}")
    net_delta = sum(max(0, size_by_key[src] - size_by_key.get(dst, 0)) for src, dst, _ in copies)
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
        print(budget.format_budget_report(verdict), file=sys.stderr)
        return 1
    restored_keys: list[str] = []
    for src_key, dst_key, ct in copies:
        if dry_run:
            print(f"[dry-run] Would copy s3://{clean_bucket}/{src_key} -> s3://{clean_bucket}/{dst_key}")
            continue
        registry.copy_s3_object(
            src_key,
            dst_key,
            bucket=clean_bucket,
            endpoint_url=clean_ep,
            content_type=ct,
            cache_control=registry.MUTABLE_CACHE_CONTROL,
            runner=runner,
            error_cls=CatalogPublishError,
        )
        restored_keys.append(dst_key)
        print(f"Restored {dst_key} from {src_key}")

    if summary_json is not None:
        summary_json.parent.mkdir(parents=True, exist_ok=True)
        restored_list: list[budget.JsonData] = list(restored_keys)
        summary_json.write_text(
            json.dumps(
                {
                    "mode": "rollback",
                    "status": "OK",
                    "dry_run": dry_run,
                    "sha256": target_sha,
                    "restored_keys": restored_list,
                },
                indent=2,
            )
            + "\n",
            encoding="utf-8",
        )
    return 0


def main(argv: list[str] | None = None) -> int:
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--bundle", type=Path, default=None)
    p.add_argument("--sha256-file", type=Path, default=None)
    p.add_argument("--meta", type=Path, default=None)
    p.add_argument("--rollback-sha256", default=None)
    p.add_argument("--bucket", required=True)
    p.add_argument("--account-id", default=None)
    p.add_argument("--endpoint-url", required=True)
    p.add_argument("--public-base", default=DEFAULT_PUBLIC_BASE)
    p.add_argument("--soft-gb", type=float, default=budget.DEFAULT_SOFT_LIMIT_GB)
    p.add_argument("--hard-gb", type=float, default=budget.DEFAULT_HARD_LIMIT_GB)
    p.add_argument("--keep-snapshots", type=int, default=DEFAULT_KEEP_SNAPSHOTS)
    p.add_argument("--prune", action="store_true")
    p.add_argument("--dry-run", action="store_true")
    p.add_argument("--summary-json", type=Path, default=None)
    args = p.parse_args(argv)
    try:
        if args.rollback_sha256:
            return rollback_r2_catalog(
                bucket=args.bucket,
                endpoint_url=args.endpoint_url,
                rollback_sha256=args.rollback_sha256,
                account_id=args.account_id,
                soft_limit_gb=args.soft_gb,
                hard_limit_gb=args.hard_gb,
                dry_run=args.dry_run,
                summary_json=args.summary_json,
            )
        if args.bundle is None or args.sha256_file is None or args.meta is None:
            raise ValueError("--bundle, --sha256-file, and --meta are required unless --rollback-sha256 is set")
        return publish_r2_catalog(
            bundle_path=args.bundle,
            sha256_path=args.sha256_file,
            meta_path=args.meta,
            bucket=args.bucket,
            endpoint_url=args.endpoint_url,
            account_id=args.account_id,
            public_base=args.public_base,
            soft_limit_gb=args.soft_gb,
            hard_limit_gb=args.hard_gb,
            keep_snapshots=args.keep_snapshots,
            prune=args.prune,
            dry_run=args.dry_run,
            summary_json=args.summary_json,
        )
    except (CatalogPublishError, budget.AccountBudgetError, ValueError) as exc:
        print(f"ERROR: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
