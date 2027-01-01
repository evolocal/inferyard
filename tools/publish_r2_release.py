#!/usr/bin/env python3
"""Upload versioned release assets, latest.json, and install scripts to Cloudflare R2."""

from __future__ import annotations

import argparse
import re
import subprocess
import sys
from collections.abc import Callable
from dataclasses import dataclass
from pathlib import Path
from typing import TYPE_CHECKING
from urllib.parse import urlsplit

if TYPE_CHECKING:
    import r2_account_budget

_SAFE_TAG_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]*$")
_DEFAULT_SOFT_LIMIT_GB = 7.5
_DEFAULT_HARD_LIMIT_GB = 9.0
_DEFAULT_KEEP_RELEASES = 1
_LOOPBACK_HOSTS = frozenset({"127.0.0.1", "localhost", "::1"})

IMMUTABLE_CACHE_CONTROL = "public, max-age=31536000, immutable"
MUTABLE_CACHE_CONTROL = "public, max-age=300"

JSON_CONTENT_TYPE = "application/json; charset=utf-8"
TEXT_CONTENT_TYPE = "text/plain; charset=utf-8"
GZIP_CONTENT_TYPE = "application/gzip"
BINARY_CONTENT_TYPE = "application/octet-stream"

type Runner = Callable[[list[str]], subprocess.CompletedProcess[str]]


@dataclass(frozen=True)
class UploadSpec:
    source: Path
    key: str
    content_type: str
    cache_control: str


def _default_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
    return subprocess.run(cmd, capture_output=True, text=True, check=False)


def content_type_for_asset(name: str) -> str:
    """Return the HTTP Content-Type header value for a release asset filename."""
    if name == "SHA256SUMS":
        return TEXT_CONTENT_TYPE
    if name.lower().endswith(".tar.gz"):
        return GZIP_CONTENT_TYPE
    return BINARY_CONTENT_TYPE


def collect_release_assets(assets_dir: Path, *, ignore_names: frozenset[str] = frozenset()) -> list[Path]:
    """Return all release asset files sorted with SHA256SUMS last."""
    if not assets_dir.is_dir():
        raise ValueError(f"release assets directory does not exist: {assets_dir}")

    files = sorted(
        (p for p in assets_dir.iterdir() if p.is_file() and p.name not in ignore_names),
        key=lambda p: p.name,
    )
    if not files:
        raise ValueError(f"no release assets found in {assets_dir}")

    checksums: Path | None = None
    artifacts: list[Path] = []
    for path in files:
        if path.name == "SHA256SUMS":
            checksums = path
        else:
            artifacts.append(path)

    if checksums is None:
        raise ValueError(f"SHA256SUMS missing from {assets_dir}")

    return [*artifacts, checksums]


def build_upload_plan(
    *,
    tag: str,
    assets_dir: Path,
    manifest_path: Path,
    install_sh: Path,
    install_ps1: Path,
    ignore_asset_names: frozenset[str] = frozenset(),
) -> list[UploadSpec]:
    """Build the ordered R2 upload plan: assets, install scripts, then latest.json last."""
    if not tag or tag != tag.strip() or _SAFE_TAG_RE.fullmatch(tag) is None or ".." in tag:
        raise ValueError(f"invalid release tag: {tag!r}")
    clean_tag = tag

    assets = collect_release_assets(assets_dir, ignore_names=ignore_asset_names)
    for label, path in (
        ("manifest", manifest_path),
        ("install.sh", install_sh),
        ("install.ps1", install_ps1),
    ):
        if not path.is_file():
            raise ValueError(f"{label} file not found: {path}")

    plan: list[UploadSpec] = [
        UploadSpec(
            source=path,
            key=f"releases/{clean_tag}/{path.name}",
            content_type=content_type_for_asset(path.name),
            cache_control=IMMUTABLE_CACHE_CONTROL,
        )
        for path in assets
    ]
    plan.extend(
        [
            UploadSpec(
                source=install_sh,
                key="install.sh",
                content_type=TEXT_CONTENT_TYPE,
                cache_control=MUTABLE_CACHE_CONTROL,
            ),
            UploadSpec(
                source=install_ps1,
                key="install.ps1",
                content_type=TEXT_CONTENT_TYPE,
                cache_control=MUTABLE_CACHE_CONTROL,
            ),
            UploadSpec(
                source=manifest_path,
                key="latest.json",
                content_type=JSON_CONTENT_TYPE,
                cache_control=MUTABLE_CACHE_CONTROL,
            ),
        ]
    )
    return plan


def build_s3_cp_command(spec: UploadSpec, *, bucket: str, endpoint_url: str) -> list[str]:
    """Construct the aws s3 cp command for a single UploadSpec."""
    return [
        "aws",
        "s3",
        "cp",
        str(spec.source),
        f"s3://{bucket}/{spec.key}",
        "--endpoint-url",
        endpoint_url,
        "--content-type",
        spec.content_type,
        "--cache-control",
        spec.cache_control,
        "--no-progress",
    ]


def _ensure_tools_path() -> None:
    tools_dir = str(Path(__file__).resolve().parent)
    if tools_dir not in sys.path:
        sys.path.insert(0, tools_dir)


def _check_account_budget(
    *, tag: str, bucket: str, endpoint_url: str, upload_bytes: int, account_id: str | None,
    soft_limit_gb: float, hard_limit_gb: float, keep_releases: int, dry_run: bool,
    runner: Runner, api_token: str | None, api_fetcher: r2_account_budget.ApiFetcher | None,
    reserve_bytes: int = 0,
) -> bool:
    """Enforce account-wide R2 budget before uploading; return whether upload is allowed."""
    _ensure_tools_path()
    import r2_account_budget as budget

    fetcher = api_fetcher if api_fetcher is not None else budget._default_cf_api_fetcher
    try:
        _, verdict = budget.measure_and_evaluate_budget(
            bucket=bucket, endpoint_url=endpoint_url, net_delta_bytes=upload_bytes, reserve_bytes=reserve_bytes,
            account_id=account_id, api_token=api_token, soft_limit_gb=soft_limit_gb, hard_limit_gb=hard_limit_gb,
            runner=runner, api_fetcher=fetcher,
        )
        if verdict.status == budget.STATUS_BLOCKED and keep_releases > 0 and not dry_run:
            plan, freed = budget.prune_old_releases(
                bucket, endpoint_url, keep_releases=keep_releases, keep_tags=(tag,), dry_run=False, runner=runner,
            )
            print(f"Pre-upload release prune ({plan.bucket}): pruned={list(plan.pruned_tags)}, freed={budget.format_gb(freed)}")
            _, verdict = budget.measure_and_evaluate_budget(
                bucket=bucket, endpoint_url=endpoint_url, net_delta_bytes=upload_bytes, reserve_bytes=reserve_bytes,
                account_id=account_id, api_token=api_token, soft_limit_gb=soft_limit_gb, hard_limit_gb=hard_limit_gb,
                runner=runner, api_fetcher=fetcher,
            )
    except (budget.AccountBudgetError, ValueError) as exc:
        print(f"R2 account budget check failed (fail-closed): {exc}", file=sys.stderr)
        return False
    if verdict.status == budget.STATUS_BLOCKED:
        print(budget.format_budget_report(verdict), file=sys.stderr)
        return False
    if verdict.status == budget.STATUS_WARN:
        print(f"WARNING: {budget.format_budget_report(verdict)}", file=sys.stderr)
    else:
        print(f"R2 account budget OK: projected {budget.format_gb(verdict.projected_bytes)} <= {budget.format_gb(verdict.hard_limit_bytes)}")
    return True


def _effective_reserve_bytes(
    *, bucket: str, endpoint_url: str, staging_reserve_gb: float, engine_reserve_gb: float, runner: Runner
) -> int:
    if staging_reserve_gb == 0 and engine_reserve_gb == 0:
        return 0
    _ensure_tools_path()
    import r2_account_budget as budget

    staging_cap = budget.nonneg_gb_to_bytes(staging_reserve_gb, "staging_reserve_gb")
    engine_cap = budget.nonneg_gb_to_bytes(engine_reserve_gb, "engine_reserve_gb")
    existing_staging = (
        sum(o.size for o in budget.list_bucket_objects(bucket, endpoint_url, prefix="engines/staging/", runner=runner))
        if staging_cap > 0 else 0
    )
    return budget.effective_account_reserve_bytes(
        existing_staging_bytes=existing_staging, staging_reserve_bytes=staging_cap, engine_reserve_bytes=engine_cap,
    )


def publish_r2_release(
    *,
    tag: str,
    bucket: str,
    endpoint_url: str,
    assets_dir: Path,
    manifest_path: Path,
    install_sh: Path,
    install_ps1: Path,
    dry_run: bool = False,
    incremental: bool = False,
    recheck_budget_before_manifest: bool = False,
    staging_reserve_gb: float = 0.0,
    engine_reserve_gb: float = 0.0,
    runner: Runner = _default_runner,
    account_id: str | None = None,
    enforce_account_budget: bool = False,
    soft_limit_gb: float = _DEFAULT_SOFT_LIMIT_GB,
    hard_limit_gb: float = _DEFAULT_HARD_LIMIT_GB,
    keep_releases: int = 0,
    api_token: str | None = None,
    api_fetcher: r2_account_budget.ApiFetcher | None = None,
) -> int:
    """Upload versioned assets and install scripts to R2 before updating latest.json."""
    clean_bucket = bucket.strip().strip("/")
    if not clean_bucket or "/" in clean_bucket:
        raise ValueError(f"invalid R2 bucket: {bucket!r}")
    clean_endpoint = endpoint_url.strip()
    if not clean_endpoint:
        raise ValueError("endpoint_url must not be empty")
    if any(ch.isspace() or ord(ch) < 32 or ord(ch) == 127 for ch in clean_endpoint):
        raise ValueError(f"invalid endpoint_url: {endpoint_url!r}")
    parsed_endpoint = urlsplit(clean_endpoint)
    host = (parsed_endpoint.hostname or "").lower()
    if not host:
        raise ValueError(f"invalid endpoint_url: {endpoint_url!r}")
    if parsed_endpoint.scheme != "https" and not (
        parsed_endpoint.scheme == "http" and host in _LOOPBACK_HOSTS
    ):
        raise ValueError(f"endpoint_url must use https:// (got {endpoint_url!r})")
    if keep_releases < 0:
        raise ValueError(f"keep_releases must be >= 0 (got {keep_releases})")

    plan = build_upload_plan(
        tag=tag,
        assets_dir=assets_dir,
        manifest_path=manifest_path,
        install_sh=install_sh,
        install_ps1=install_ps1,
    )
    if incremental:
        _ensure_tools_path()
        import r2_account_budget as budget
        import release_backfill as backfill

        try:
            plan = backfill.pending_uploads(clean_bucket, clean_endpoint, tag, plan, runner=runner)
        except (budget.AccountBudgetError, ValueError) as exc:
            print(f"Incremental release asset verification failed: {exc}", file=sys.stderr)
            return 1

    return publish_upload_plan(
        plan, tag=tag, bucket=clean_bucket, endpoint_url=clean_endpoint, dry_run=dry_run, resume=incremental,
        recheck_budget_before_manifest=recheck_budget_before_manifest,
        staging_reserve_gb=staging_reserve_gb, engine_reserve_gb=engine_reserve_gb, runner=runner,
        account_id=account_id, enforce_account_budget=enforce_account_budget, keep_releases=keep_releases,
        soft_limit_gb=soft_limit_gb, hard_limit_gb=hard_limit_gb, api_token=api_token, api_fetcher=api_fetcher,
    )


def peak_upload_bytes(
    plan: list[UploadSpec], bucket: str, endpoint_url: str, *, runner: Runner = _default_runner,
) -> int:
    _ensure_tools_path()
    import r2_account_budget as budget

    roots = {"latest.json", "install.sh", "install.ps1"}
    sizes = {o.key: o.size for o in budget.list_bucket_objects(bucket, endpoint_url, runner=runner) if o.key in roots}
    delta = peak = 0
    for spec in plan:
        delta += spec.source.stat().st_size
        peak = max(peak, delta)
        delta -= sizes.pop(spec.key, 0)
    return peak


def publish_upload_plan(
    plan: list[UploadSpec], *, tag: str, bucket: str, endpoint_url: str, dry_run: bool = False, resume: bool = False,
    recheck_budget_before_manifest: bool = False, staging_reserve_gb: float = 0.0, engine_reserve_gb: float = 0.0,
    runner: Runner = _default_runner, account_id: str | None = None, enforce_account_budget: bool = True,
    soft_limit_gb: float = _DEFAULT_SOFT_LIMIT_GB, hard_limit_gb: float = _DEFAULT_HARD_LIMIT_GB,
    keep_releases: int = 0, api_token: str | None = None, api_fetcher: r2_account_budget.ApiFetcher | None = None,
) -> int:
    clean_bucket, clean_endpoint = bucket, endpoint_url
    if enforce_account_budget:
        _ensure_tools_path()
        import r2_account_budget as budget

        try:
            reserve_b = _effective_reserve_bytes(
                bucket=clean_bucket, endpoint_url=clean_endpoint,
                staging_reserve_gb=staging_reserve_gb, engine_reserve_gb=engine_reserve_gb, runner=runner,
            )
            upload_bytes = (
                peak_upload_bytes(plan, bucket, endpoint_url, runner=runner)
                if resume else sum(spec.source.stat().st_size for spec in plan)
            )
        except (budget.AccountBudgetError, OSError, ValueError) as exc:
            print(f"R2 upload budget preparation failed (fail-closed): {exc}", file=sys.stderr)
            return 1
        if not _check_account_budget(
            tag=tag, bucket=clean_bucket, endpoint_url=clean_endpoint, upload_bytes=upload_bytes,
            reserve_bytes=reserve_b, account_id=account_id, soft_limit_gb=soft_limit_gb, hard_limit_gb=hard_limit_gb,
            keep_releases=keep_releases, dry_run=dry_run, runner=runner,
            api_token=api_token, api_fetcher=api_fetcher,
        ):
            return 1

    uploaded_non_manifest = False
    for spec in plan:
        if (
            spec.key == "latest.json"
            and recheck_budget_before_manifest
            and enforce_account_budget
            and not dry_run
            and uploaded_non_manifest
        ):
            _ensure_tools_path()
            import r2_account_budget as budget

            try:
                final_reserve = _effective_reserve_bytes(
                    bucket=clean_bucket, endpoint_url=clean_endpoint,
                    staging_reserve_gb=staging_reserve_gb, engine_reserve_gb=engine_reserve_gb, runner=runner,
                )
                manifest_delta = peak_upload_bytes([spec], clean_bucket, clean_endpoint, runner=runner)
            except (budget.AccountBudgetError, OSError, ValueError) as exc:
                print(f"R2 pre-manifest budget recheck failed (fail-closed): {exc}", file=sys.stderr)
                return 1
            if not _check_account_budget(
                tag=tag, bucket=clean_bucket, endpoint_url=clean_endpoint, upload_bytes=manifest_delta,
                reserve_bytes=final_reserve, account_id=account_id, soft_limit_gb=soft_limit_gb, hard_limit_gb=hard_limit_gb,
                keep_releases=0, dry_run=False, runner=runner, api_token=api_token, api_fetcher=api_fetcher,
            ):
                print("Aborting before switching latest.json due to R2 budget change during upload.", file=sys.stderr)
                return 1
        target = f"s3://{clean_bucket}/{spec.key}"
        if dry_run:
            print(f"[dry-run] {spec.source} -> {target} ({spec.content_type}; {spec.cache_control})")
            continue
        cmd = build_s3_cp_command(spec, bucket=clean_bucket, endpoint_url=clean_endpoint)
        res = runner(cmd)
        if res.returncode != 0:
            detail = (res.stderr or res.stdout or "").strip()
            print(f"Failed to upload {spec.source} to {target}: {detail}", file=sys.stderr)
            return res.returncode or 1
        if spec.key != "latest.json":
            uploaded_non_manifest = True
        print(f"Uploaded {spec.source.name} -> {target} ({spec.content_type}; {spec.cache_control})")

    if keep_releases > 0 and not dry_run:
        _ensure_tools_path()
        import r2_account_budget as budget

        try:
            prune_plan, freed = budget.prune_old_releases(
                clean_bucket, clean_endpoint, keep_releases=keep_releases, keep_tags=(tag,), dry_run=False, runner=runner,
            )
            print(f"Release prune ({prune_plan.bucket}): kept={list(prune_plan.kept_tags)}, pruned={list(prune_plan.pruned_tags)}, freed={budget.format_gb(freed)}")
        except (budget.AccountBudgetError, ValueError) as exc:
            print(f"Failed to prune old R2 releases: {exc}", file=sys.stderr)
            return 1
    return 0


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--tag", required=True, help="Release tag, e.g. v0.10.0")
    parser.add_argument("--bucket", required=True, help="Cloudflare R2 bucket name")
    parser.add_argument("--endpoint-url", required=True, help="Cloudflare R2 S3 API endpoint URL")
    parser.add_argument("--assets-dir", type=Path, required=True, help="Directory containing release assets and SHA256SUMS")
    parser.add_argument("--manifest", type=Path, required=True, help="Path to generated latest.json")
    parser.add_argument("--install-sh", type=Path, required=True, help="Path to scripts/install.sh")
    parser.add_argument("--install-ps1", type=Path, required=True, help="Path to scripts/install.ps1")
    parser.add_argument("--dry-run", action="store_true", help="Print upload plan without running aws")
    parser.add_argument("--incremental", action="store_true", help="Verify and skip already uploaded immutable release assets")
    parser.add_argument("--recheck-budget-before-manifest", action="store_true", help="Re-check account budget before switching latest.json")
    parser.add_argument("--staging-reserve-gb", type=float, default=0.0, help="Concurrent staging reserve ceiling in GB")
    parser.add_argument("--engine-reserve-gb", type=float, default=0.0, help="Concurrent engine sync reserve in GB")
    parser.add_argument("--account-id", default=None, help="Cloudflare R2 account ID")
    parser.add_argument("--enforce-account-budget", action="store_true", help="Enforce account-wide R2 budget before upload")
    parser.add_argument("--soft-gb", type=float, default=_DEFAULT_SOFT_LIMIT_GB)
    parser.add_argument("--hard-gb", type=float, default=_DEFAULT_HARD_LIMIT_GB)
    parser.add_argument("--keep-releases", type=int, default=_DEFAULT_KEEP_RELEASES, help="Keep newest N releases/v* tags (default 1 = latest only; 0 disables pruning)")
    args = parser.parse_args(argv)
    return publish_r2_release(
        tag=args.tag, bucket=args.bucket, endpoint_url=args.endpoint_url,
        assets_dir=args.assets_dir, manifest_path=args.manifest,
        install_sh=args.install_sh, install_ps1=args.install_ps1, dry_run=args.dry_run,
        incremental=args.incremental, recheck_budget_before_manifest=args.recheck_budget_before_manifest,
        staging_reserve_gb=args.staging_reserve_gb, engine_reserve_gb=args.engine_reserve_gb,
        account_id=args.account_id, enforce_account_budget=args.enforce_account_budget,
        soft_limit_gb=args.soft_gb, hard_limit_gb=args.hard_gb, keep_releases=args.keep_releases,
    )


if __name__ == "__main__":
    raise SystemExit(main())
