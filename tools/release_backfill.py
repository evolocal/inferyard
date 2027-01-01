import argparse
import os
import re
import subprocess
import tempfile
from pathlib import Path

import publish_r2_release as publisher
import r2_account_budget as budget
import r2_registry as registry


def _version(tag: str | None) -> tuple[int, ...]:
    if not tag or not re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+", tag):
        raise ValueError("Expected an existing stable release version")
    return tuple(map(int, tag[1:].split(".")))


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
    parser.add_argument("--apply", action="store_true")
    args = parser.parse_args()
    root = args.out
    account = os.environ["R2_ACCOUNT_ID"]
    bucket = os.environ["R2_BUCKET"]
    endpoint = f"https://{account}.r2.cloudflarestorage.com"
    files = dict(tag=args.tag, assets_dir=root / "assets", manifest_path=root / "latest.json",
                 install_sh=root / "install.sh", install_ps1=root / "install.ps1")
    plan = pending_uploads(bucket, endpoint, args.tag, publisher.build_upload_plan(**files))
    if _version(budget.fetch_latest_release_tag(bucket, endpoint)) >= _version(args.tag):
        raise ValueError("Refusing to replace an equal or newer R2 release")
    return publisher.publish_upload_plan(
        plan, tag=args.tag, bucket=bucket, endpoint_url=endpoint, account_id=account, dry_run=not args.apply,
        enforce_account_budget=True, keep_releases=0, resume=True,
    )


if __name__ == "__main__":
    raise SystemExit(main())
