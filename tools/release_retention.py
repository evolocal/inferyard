import argparse
import hashlib
import json
import os
import re
import subprocess
import tempfile
from datetime import datetime, timedelta, timezone
from pathlib import Path

import publish_r2_release as publisher
import r2_account_budget as budget
import r2_registry as registry
import sync_r2_engines as engines


def retirement_plan(
    doc: dict[str, budget.JsonData], verified: dict[str, budget.JsonData], objects: list[budget.S3Object],
    now: datetime, digest: str,
) -> list[budget.S3Object]:
    manifest = engines.parse_manifest(doc)
    rows = doc.get("retired")
    if not isinstance(rows, list) or len(manifest.retired) != len(rows):
        raise ValueError("Malformed engine retirement records")
    retired = {r.r2_key: r for r in manifest.retired}
    inventory = {obj.key: obj for obj in objects}
    if len(retired) != len(rows) or len(inventory) != len(objects):
        raise ValueError("Duplicate engine key")
    for asset in manifest.assets:
        if asset.r2_key in retired or asset.r2_key not in inventory or inventory[asset.r2_key].size != asset.bytes:
            raise ValueError("Inconsistent active engine inventory")
    catalog_text = json.dumps(verified)
    with tempfile.TemporaryDirectory() as tmp:
        catalog = Path(tmp) / "verified.json"
        catalog.write_text(catalog_text, encoding="utf-8")
        engines.validate_verified_catalog(catalog, manifest)
    selected = []
    fingerprint = hashlib.sha256()
    for key, row in sorted(retired.items()):
        if datetime.fromisoformat(row.retired_at) > now - timedelta(days=7):
            continue
        if not re.fullmatch(r"engines/blobs/[0-9a-f]{64}/[^/\s]+", key) or key.split("/")[2] != row.sha256:
            raise ValueError("Invalid retired blob key")
        if row.bytes <= 0 or row.sha256 in catalog_text or (key in inventory and inventory[key].size != row.bytes):
            raise ValueError("Retired engine is referenced or changed")
        fingerprint.update(f"{key}\t{row.bytes}\t{row.sha256}\t{row.retired_at}\n".encode())
        selected.append(inventory.get(key, budget.S3Object(key, 0)))
    actual = fingerprint.hexdigest()
    print(f"Eligible retired blobs: {len(selected)}, bytes: {sum(o.size for o in selected)}, plan SHA256: {actual}")
    if not selected or actual != digest:
        raise ValueError("Retirement plan does not match the approved SHA256")
    return selected


def _version(tag: str | None) -> tuple[int, ...]:
    if not tag or not re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+", tag):
        raise ValueError("Expected an existing stable release version")
    return tuple(map(int, tag[1:].split(".")))


def prepare_capacity(
    *, bucket: str, endpoint_url: str, account_id: str, tag: str, upload_bytes: int,
    digest: str, now: datetime, apply: bool,
) -> None:
    previous = budget.fetch_latest_release_tag(bucket, endpoint_url)
    if _version(previous) >= _version(tag):
        raise ValueError("Refusing to replace an equal or newer R2 release")
    usage, verdict = budget.measure_and_evaluate_budget(
        bucket=bucket, endpoint_url=endpoint_url, account_id=account_id, net_delta_bytes=upload_bytes,
    )
    print(f"Projected account usage: {verdict.projected_bytes} bytes")
    blocked = verdict.status == budget.STATUS_BLOCKED
    if not blocked and not digest:
        return
    doc = budget.read_s3_json_object(bucket, endpoint_url, engines.MANIFEST_R2_KEY)
    verified = budget.read_s3_json_object(bucket, endpoint_url, engines.VERIFIED_R2_KEY)
    if not doc or not verified:
        raise ValueError("Live engine metadata unavailable")
    objects = budget.list_bucket_objects(bucket, endpoint_url, prefix=engines.BLOBS_PREFIX)
    if not blocked:
        present = {obj.key for obj in objects}
        if all(row.r2_key in present for row in engines.parse_manifest(doc).retired):
            return
    selected = retirement_plan(doc, verified, objects, now, digest)
    if not blocked:
        selected = [obj for obj in selected if not obj.size]
    freed = sum(obj.size for obj in selected)
    if budget.evaluate_budget(usage, net_delta_bytes=upload_bytes - freed).status == budget.STATUS_BLOCKED:
        raise ValueError("Approved plan is insufficient for the release budget")
    pending = [obj for obj in selected if obj.size]
    for obj in pending:
        print(f"Planned retirement: {obj.key} ({obj.size} B)")
    if not apply:
        return
    for key, original in ((engines.MANIFEST_R2_KEY, doc), (engines.VERIFIED_R2_KEY, verified)):
        if budget.read_s3_json_object(bucket, endpoint_url, key) != original:
            raise ValueError("Engine metadata changed before retirement")
    keys = {o.key for o in selected}
    remaining = [row for row in doc["retired"] if row["r2_key"] not in keys]
    with tempfile.TemporaryDirectory() as tmp:
        output = Path(tmp) / "manifest.json"
        output.write_text(json.dumps(dict(doc, retired=remaining), indent=2) + "\n", encoding="utf-8")
        if pending:
            budget.delete_s3_keys(bucket, endpoint_url, pending)
        registry.upload_file_with_retry(
            output, bucket=bucket, endpoint_url=endpoint_url, key=engines.MANIFEST_R2_KEY,
            content_type=registry.JSON_CONTENT_TYPE, cache_control=registry.MUTABLE_CACHE_CONTROL, runner=budget._default_runner,
        )


def remote_digest(bucket: str, endpoint_url: str, key: str) -> str:
    with tempfile.TemporaryDirectory() as tmp:
        target = Path(tmp) / "existing"
        subprocess.run(["aws", "s3", "cp", f"s3://{bucket}/{key}", str(target), "--endpoint-url", endpoint_url, "--no-progress"], check=True)
        return registry.sha256_file(target)[0]


def pending_uploads(bucket: str, endpoint_url: str, tag: str, plan: list[publisher.UploadSpec]) -> list[publisher.UploadSpec]:
    prefix = f"releases/{tag}/"
    existing = {o.key: o.size for o in budget.list_bucket_objects(bucket, endpoint_url, prefix=prefix)}
    pending = []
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


def main() -> int:
    parser = argparse.ArgumentParser(allow_abbrev=False)
    parser.add_argument("--tag", required=True)
    parser.add_argument("--out", required=True, type=Path)
    parser.add_argument("--retirement-sha256", default="")
    parser.add_argument("--apply", action="store_true")
    args = parser.parse_args()
    root = args.out
    account = os.environ["R2_ACCOUNT_ID"]
    bucket = os.environ["R2_BUCKET"]
    endpoint = f"https://{account}.r2.cloudflarestorage.com"
    files = dict(tag=args.tag, assets_dir=root / "assets", manifest_path=root / "latest.json",
                 install_sh=root / "install.sh", install_ps1=root / "install.ps1")
    plan = pending_uploads(bucket, endpoint, args.tag, publisher.build_upload_plan(**files))
    size = publisher.peak_upload_bytes(plan, bucket, endpoint)
    prepare_capacity(bucket=bucket, endpoint_url=endpoint, account_id=account, tag=args.tag, upload_bytes=size,
                     digest=args.retirement_sha256, now=datetime.now(timezone.utc), apply=args.apply)
    if not args.apply:
        print("Preview only. No writes performed.")
        return 0
    return publisher.publish_upload_plan(plan, tag=args.tag, bucket=bucket, endpoint_url=endpoint, account_id=account,
                                         enforce_account_budget=True, keep_releases=0, resume=True)


if __name__ == "__main__":
    raise SystemExit(main())
