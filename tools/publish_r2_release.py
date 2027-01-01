#!/usr/bin/env python3
"""Unified Cloudflare R2 release publisher, recovery backfill, and async stale-release pruner."""

from __future__ import annotations

import argparse, hashlib, json, os, re, subprocess, sys, tempfile
from collections.abc import Callable, Sequence
from dataclasses import dataclass
from datetime import datetime, timezone
from pathlib import Path
from urllib.parse import urlsplit

_TOOLS_DIR = str(Path(__file__).resolve().parent)
if _TOOLS_DIR not in sys.path:
    sys.path.insert(0, _TOOLS_DIR)
import r2_account_budget as budget

_SAFE_TAG_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]*$")
_SEMVER_TAG_RE = re.compile(r"^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$")
_MD5_HEX_RE = re.compile(r"^[0-9a-f]{32}$")
_SHA256_LINE_RE = re.compile(r"^([0-9a-fA-F]{64})\s+\*?(.+)$")
_NOT_FOUND_MARKERS = ("404", "nosuchkey", "not found", "does not exist")
_DEFAULT_SOFT_LIMIT_GB, _DEFAULT_HARD_LIMIT_GB = 7.5, 9.0
_DEFAULT_KEEP_RELEASES, _DEFAULT_SAFETY_WINDOW_SECONDS = 1, 600
_LOOPBACK_HOSTS = frozenset({"127.0.0.1", "localhost", "::1"})

IMMUTABLE_CACHE_CONTROL = "public, max-age=31536000, immutable"
MUTABLE_CACHE_CONTROL = "public, max-age=300"
JSON_CONTENT_TYPE, TEXT_CONTENT_TYPE = "application/json; charset=utf-8", "text/plain; charset=utf-8"
GZIP_CONTENT_TYPE, BINARY_CONTENT_TYPE = "application/gzip", "application/octet-stream"

type JsonData = str | int | float | bool | None | list[JsonData] | dict[str, JsonData]
type Runner = Callable[[list[str]], subprocess.CompletedProcess[str]]


@dataclass(frozen=True)
class UploadSpec:
    source: Path
    key: str
    content_type: str
    cache_control: str


def _default_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
    return subprocess.run(cmd, capture_output=True, text=True, check=False)

def parse_semver_tag(tag: str) -> tuple[int, int, int] | None:
    m = _SEMVER_TAG_RE.fullmatch(tag.strip())
    return (int(m.group(1)), int(m.group(2)), int(m.group(3))) if m else None

def content_type_for_asset(name: str) -> str:
    return TEXT_CONTENT_TYPE if name == "SHA256SUMS" else (GZIP_CONTENT_TYPE if name.lower().endswith(".tar.gz") else BINARY_CONTENT_TYPE)

def _validate_bucket_and_endpoint(bucket: str, endpoint_url: str) -> tuple[str, str]:
    clean_bucket = bucket.strip().strip("/")
    if not clean_bucket or "/" in clean_bucket:
        raise ValueError(f"invalid R2 bucket: {bucket!r}")
    clean_endpoint = endpoint_url.strip()
    if not clean_endpoint or any(ch.isspace() or ord(ch) < 32 or ord(ch) == 127 for ch in clean_endpoint):
        raise ValueError(f"invalid endpoint_url: {endpoint_url!r}")
    parsed = urlsplit(clean_endpoint)
    host = (parsed.hostname or "").lower()
    if not host or (parsed.scheme != "https" and not (parsed.scheme == "http" and host in _LOOPBACK_HOSTS)):
        raise ValueError(f"endpoint_url must use https:// (got {endpoint_url!r})")
    return clean_bucket, clean_endpoint

def collect_release_assets(assets_dir: Path, *, ignore_names: frozenset[str] = frozenset()) -> list[Path]:
    if not assets_dir.is_dir():
        raise ValueError(f"release assets directory does not exist: {assets_dir}")
    files = sorted((p for p in assets_dir.iterdir() if p.is_file() and p.name not in ignore_names), key=lambda p: p.name)
    if not files:
        raise ValueError(f"no release assets found in {assets_dir}")
    checksums = next((p for p in files if p.name == "SHA256SUMS"), None)
    if checksums is None:
        raise ValueError(f"SHA256SUMS missing from {assets_dir}")
    return [*(p for p in files if p.name != "SHA256SUMS"), checksums]

def build_upload_plan(
    *, tag: str, assets_dir: Path, manifest_path: Path, install_sh: Path | None, install_ps1: Path | None,
    ignore_asset_names: frozenset[str] = frozenset(), include_manifest: bool = True,
) -> list[UploadSpec]:
    if not tag or tag != tag.strip() or _SAFE_TAG_RE.fullmatch(tag) is None or ".." in tag:
        raise ValueError(f"invalid release tag: {tag!r}")
    assets = collect_release_assets(assets_dir, ignore_names=ignore_asset_names)
    if include_manifest and not manifest_path.is_file():
        raise ValueError(f"manifest file not found: {manifest_path}")
    for label, path in (("install.sh", install_sh), ("install.ps1", install_ps1)):
        if path is not None and not path.is_file():
            raise ValueError(f"{label} file not found: {path}")
    plan = [UploadSpec(p, f"releases/{tag}/{p.name}", content_type_for_asset(p.name), IMMUTABLE_CACHE_CONTROL) for p in assets]
    for key, path in (("install.sh", install_sh), ("install.ps1", install_ps1)):
        if path is not None:
            plan.append(UploadSpec(path, key, TEXT_CONTENT_TYPE, MUTABLE_CACHE_CONTROL))
    if include_manifest:
        plan.append(UploadSpec(manifest_path, "latest.json", JSON_CONTENT_TYPE, MUTABLE_CACHE_CONTROL))
    return plan

def build_s3_cp_command(spec: UploadSpec, *, bucket: str, endpoint_url: str) -> list[str]:
    return ["aws", "s3", "cp", str(spec.source), f"s3://{bucket}/{spec.key}", "--endpoint-url", endpoint_url, "--content-type", spec.content_type, "--cache-control", spec.cache_control, "--no-progress"]

def _head_s3_object(bucket: str, endpoint_url: str, key: str, *, runner: Runner) -> dict[str, JsonData] | None:
    res = runner(["aws", "s3api", "head-object", "--bucket", bucket, "--key", key, "--endpoint-url", endpoint_url, "--output", "json"])
    if res.returncode != 0:
        detail = f"{res.stderr or ''}\n{res.stdout or ''}".strip()
        if any(m in detail.lower() for m in _NOT_FOUND_MARKERS):
            return None
        raise RuntimeError(f"head-object failed for s3://{bucket}/{key}: {detail}")
    if not (res.stdout or "").strip():
        return None
    try:
        doc: JsonData = json.loads(res.stdout)
    except json.JSONDecodeError as exc:
        raise RuntimeError(f"invalid head-object JSON for s3://{bucket}/{key}: {exc}") from exc
    return doc if isinstance(doc, dict) else None

def _list_prefix_metadata(bucket: str, endpoint_url: str, prefix: str, *, runner: Runner) -> dict[str, tuple[int, str]]:
    out: dict[str, tuple[int, str]] = {}
    token, seen_tokens = None, set[str]()
    while True:
        cmd = ["aws", "s3api", "list-objects-v2", "--bucket", bucket, "--prefix", prefix, "--endpoint-url", endpoint_url, "--output", "json", *(["--continuation-token", token] if token else [])]
        res = runner(cmd)
        if res.returncode != 0:
            raise RuntimeError(f"failed to list s3://{bucket}/{prefix}: {(res.stderr or res.stdout or '').strip()}")
        doc: JsonData = json.loads(res.stdout or "{}")
        if not isinstance(doc, dict):
            break
        for item in doc.get("Contents") if isinstance(doc.get("Contents"), list) else ():
            if isinstance(item, dict) and isinstance(item.get("Key"), str):
                sz = item.get("Size")
                out[item["Key"]] = (sz if isinstance(sz, int) and not isinstance(sz, bool) else 0, str(item.get("ETag") or "").strip().strip('"').lower())
        if not doc.get("IsTruncated"):
            break
        next_tok = str(doc.get("NextContinuationToken") or "").strip()
        if not next_tok or next_tok in seen_tokens:
            raise RuntimeError(f"invalid S3 pagination token for s3://{bucket}/{prefix}")
        seen_tokens.add(next_tok)
        token = next_tok
    return out

def _md5_file(path: Path) -> str:
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "md5").hexdigest()

def filter_pending_uploads(
    bucket: str, endpoint_url: str, tag: str, plan: list[UploadSpec], *, runner: Runner = _default_runner
) -> list[UploadSpec]:
    prefix = f"releases/{tag}/"
    existing = _list_prefix_metadata(bucket, endpoint_url, prefix, runner=runner)
    pending: list[UploadSpec] = []
    for spec in plan:
        remote = existing.get(spec.key) if spec.key.startswith(prefix) else None
        if remote is None:
            pending.append(spec)
            continue
        remote_size, remote_etag = remote
        local_size = spec.source.stat().st_size
        if remote_size != local_size or (_MD5_HEX_RE.fullmatch(remote_etag) and _md5_file(spec.source) != remote_etag):
            pending.append(spec)
            continue
        print(f"Skipping unchanged immutable asset on R2: {spec.key} ({local_size} B)")
    return pending

def check_no_downgrade(bucket: str, endpoint_url: str, target_tag: str, *, runner: Runner = _default_runner) -> dict[str, JsonData] | None:
    doc = budget.read_s3_json_object(bucket, endpoint_url, "latest.json", runner=runner)
    raw_tag = doc.get("tag_name") if isinstance(doc, dict) else None
    remote_tag = raw_tag.strip() if isinstance(raw_tag, str) and raw_tag.strip() else None
    if remote_tag:
        remote_ver, target_ver = parse_semver_tag(remote_tag), parse_semver_tag(target_tag)
        if remote_ver is None:
            raise ValueError(f"refusing R2 publish: remote latest.json has non-semver tag {remote_tag!r}")
        if target_ver is not None and remote_ver > target_ver:
            raise ValueError(f"refusing R2 downgrade: remote latest.json is {remote_tag}, target is {target_tag}")
    return doc

def prune_stale_releases(
    bucket: str, endpoint_url: str, *, keep_releases: int = _DEFAULT_KEEP_RELEASES, keep_tags: Sequence[str] = (),
    safety_window_seconds: int = _DEFAULT_SAFETY_WINDOW_SECONDS, dry_run: bool = False,
    now: datetime | None = None, runner: Runner = _default_runner,
) -> tuple[budget.ReleasePrunePlan, int]:
    clean_bucket, clean_ep = _validate_bucket_and_endpoint(bucket, endpoint_url)
    current_time = (now or datetime.now(timezone.utc)).astimezone(timezone.utc)
    latest_doc = budget.read_s3_json_object(clean_bucket, clean_ep, "latest.json", runner=runner)
    raw_tag = latest_doc.get("tag_name") if isinstance(latest_doc, dict) else None
    latest_tag = raw_tag.strip() if isinstance(raw_tag, str) and raw_tag.strip() else None
    latest_ts: datetime | None = None
    if safety_window_seconds > 0 and latest_tag:
        head = _head_s3_object(clean_bucket, clean_ep, "latest.json", runner=runner)
        if head and isinstance(head.get("LastModified"), str):
            latest_ts = budget.parse_utc_timestamp(head["LastModified"])

    effective_keep = max(1, keep_releases)
    if safety_window_seconds > 0 and latest_tag and (latest_ts is None or (current_time - latest_ts).total_seconds() < safety_window_seconds):
        effective_keep = max(effective_keep, 2)
        print(f"Deferring prune of previous release: latest.json ({latest_tag}) has not aged {safety_window_seconds}s yet.")

    protected = [*keep_tags, *([latest_tag] if latest_tag and latest_tag not in keep_tags else [])]
    objs = budget.list_bucket_objects(clean_bucket, clean_ep, prefix="releases/", runner=runner)
    plan = budget.plan_release_prune(bucket=clean_bucket, objects=objs, keep_releases=effective_keep, keep_tags=protected)
    return plan, budget.delete_s3_keys(clean_bucket, clean_ep, plan.objects_to_delete, dry_run=dry_run, runner=runner)

def peak_upload_bytes(plan: list[UploadSpec], bucket: str, endpoint_url: str, *, runner: Runner = _default_runner) -> int:
    roots = {"latest.json", "install.sh", "install.ps1"}
    sizes: dict[str, int] = {}
    for key in {spec.key for spec in plan if spec.key in roots}:
        head = _head_s3_object(bucket, endpoint_url, key, runner=runner)
        if head and isinstance(head.get("ContentLength"), int) and not isinstance(head.get("ContentLength"), bool) and head["ContentLength"] > 0:
            sizes[key] = head["ContentLength"]
    delta = peak = 0
    for spec in plan:
        delta += spec.source.stat().st_size
        peak = max(peak, delta)
        delta -= sizes.pop(spec.key, 0)
    return peak

def _check_account_budget(
    *, tag: str, bucket: str, endpoint_url: str, upload_bytes: int, account_id: str | None,
    soft_limit_gb: float, hard_limit_gb: float, keep_releases: int, dry_run: bool, check_only: bool,
    runner: Runner, api_token: str | None, api_fetcher: budget.ApiFetcher | None,
    prune_stale: bool = False, safety_window_seconds: int = _DEFAULT_SAFETY_WINDOW_SECONDS,
) -> bool:
    fetcher = api_fetcher if api_fetcher is not None else budget._default_cf_api_fetcher
    def _eval() -> budget.BudgetVerdict:
        return budget.measure_and_evaluate_budget(bucket=bucket, endpoint_url=endpoint_url, net_delta_bytes=upload_bytes, account_id=account_id, api_token=api_token, soft_limit_gb=soft_limit_gb, hard_limit_gb=hard_limit_gb, runner=runner, api_fetcher=fetcher)[1]
    try:
        verdict = _eval()
        if verdict.status == budget.STATUS_BLOCKED and not dry_run and not check_only and (prune_stale or keep_releases > 0):
            plan, freed = (prune_stale_releases(bucket, endpoint_url, keep_releases=max(1, keep_releases), keep_tags=(tag,), safety_window_seconds=safety_window_seconds, dry_run=False, runner=runner) if prune_stale else budget.prune_old_releases(bucket, endpoint_url, keep_releases=keep_releases, keep_tags=(tag,), dry_run=False, runner=runner))
            print(f"Pre-upload release prune ({plan.bucket}): pruned={list(plan.pruned_tags)}, freed={budget.format_gb(freed)}")
            verdict = _eval()
    except (budget.AccountBudgetError, ValueError, RuntimeError) as exc:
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

def publish_upload_plan(
    plan: list[UploadSpec], *, tag: str, bucket: str, endpoint_url: str, dry_run: bool = False,
    check_only: bool = False, resume: bool = False, prune_stale: bool = False,
    safety_window_seconds: int = _DEFAULT_SAFETY_WINDOW_SECONDS, runner: Runner = _default_runner,
    account_id: str | None = None, enforce_account_budget: bool = True,
    soft_limit_gb: float = _DEFAULT_SOFT_LIMIT_GB, hard_limit_gb: float = _DEFAULT_HARD_LIMIT_GB,
    keep_releases: int = 0, api_token: str | None = None, api_fetcher: budget.ApiFetcher | None = None,
) -> int:
    if enforce_account_budget:
        try:
            upload_bytes = peak_upload_bytes(plan, bucket, endpoint_url, runner=runner) if resume else sum(s.source.stat().st_size for s in plan)
        except (OSError, ValueError, RuntimeError) as exc:
            print(f"R2 upload budget preparation failed (fail-closed): {exc}", file=sys.stderr)
            return 1
        if not _check_account_budget(tag=tag, bucket=bucket, endpoint_url=endpoint_url, upload_bytes=upload_bytes, account_id=account_id, soft_limit_gb=soft_limit_gb, hard_limit_gb=hard_limit_gb, keep_releases=keep_releases, dry_run=dry_run, check_only=check_only, runner=runner, api_token=api_token, api_fetcher=api_fetcher, prune_stale=prune_stale, safety_window_seconds=safety_window_seconds):
            return 1
    if check_only:
        print(f"R2 preflight check passed for {tag}: {len(plan)} file(s) ready.")
        return 0
    for spec in plan:
        target = f"s3://{bucket}/{spec.key}"
        if dry_run:
            print(f"[dry-run] {spec.source} -> {target} ({spec.content_type}; {spec.cache_control})")
            continue
        res = runner(build_s3_cp_command(spec, bucket=bucket, endpoint_url=endpoint_url))
        if res.returncode != 0:
            print(f"Failed to upload {spec.source} to {target}: {(res.stderr or res.stdout or '').strip()}", file=sys.stderr)
            return res.returncode or 1
        print(f"Uploaded {spec.source.name} -> {target} ({spec.content_type}; {spec.cache_control})")
    if keep_releases > 0 and not dry_run:
        try:
            prune_plan, freed = budget.prune_old_releases(bucket, endpoint_url, keep_releases=keep_releases, keep_tags=(tag,), dry_run=False, runner=runner)
            print(f"Release prune ({prune_plan.bucket}): kept={list(prune_plan.kept_tags)}, pruned={list(prune_plan.pruned_tags)}, freed={budget.format_gb(freed)}")
        except (budget.AccountBudgetError, ValueError) as exc:
            print(f"Failed to prune old R2 releases: {exc}", file=sys.stderr)
            return 1
    return 0

def publish_r2_release(
    *, tag: str, bucket: str, endpoint_url: str, assets_dir: Path, manifest_path: Path,
    install_sh: Path | None, install_ps1: Path | None, dry_run: bool = False, check_only: bool = False,
    incremental: bool = False, check_downgrade: bool = False, prune_stale: bool = False,
    safety_window_seconds: int = _DEFAULT_SAFETY_WINDOW_SECONDS, runner: Runner = _default_runner,
    account_id: str | None = None, enforce_account_budget: bool = False,
    soft_limit_gb: float = _DEFAULT_SOFT_LIMIT_GB, hard_limit_gb: float = _DEFAULT_HARD_LIMIT_GB,
    keep_releases: int = 0, api_token: str | None = None, api_fetcher: budget.ApiFetcher | None = None,
    include_manifest: bool = True,
) -> int:
    clean_bucket, clean_endpoint = _validate_bucket_and_endpoint(bucket, endpoint_url)
    if keep_releases < 0:
        raise ValueError(f"keep_releases must be >= 0 (got {keep_releases})")
    if check_downgrade:
        try:
            check_no_downgrade(clean_bucket, clean_endpoint, tag, runner=runner)
        except (ValueError, RuntimeError, budget.AccountBudgetError) as exc:
            print(f"R2 version check failed: {exc}", file=sys.stderr)
            return 1
    plan = build_upload_plan(tag=tag, assets_dir=assets_dir, manifest_path=manifest_path, install_sh=install_sh, install_ps1=install_ps1, include_manifest=include_manifest)
    if incremental:
        try:
            plan = filter_pending_uploads(clean_bucket, clean_endpoint, tag, plan, runner=runner)
        except (RuntimeError, ValueError, OSError) as exc:
            print(f"Incremental R2 check failed: {exc}", file=sys.stderr)
            return 1
    return publish_upload_plan(plan, tag=tag, bucket=clean_bucket, endpoint_url=clean_endpoint, dry_run=dry_run, check_only=check_only, resume=incremental, prune_stale=prune_stale, safety_window_seconds=safety_window_seconds, runner=runner, account_id=account_id, enforce_account_budget=enforce_account_budget, keep_releases=keep_releases, soft_limit_gb=soft_limit_gb, hard_limit_gb=hard_limit_gb, api_token=api_token, api_fetcher=api_fetcher)

def _read_s3_raw_bytes(bucket: str, endpoint_url: str, key: str) -> bytes | None:
    proc = subprocess.run(["aws", "s3", "cp", f"s3://{bucket}/{key}", "-", "--endpoint-url", endpoint_url, "--no-progress"], capture_output=True, check=False)
    if proc.returncode != 0:
        detail = proc.stderr.decode("utf-8", errors="replace").lower()
        if any(m in detail for m in _NOT_FOUND_MARKERS):
            return None
        raise RuntimeError(f"failed to read s3://{bucket}/{key}: {detail.strip()}")
    return proc.stdout

def _should_upload_recovered_installer(
    *, bucket: str, endpoint_url: str, key: str, staged_bytes: bytes, main_bytes: bytes | None, force_installers: bool,
) -> bool:
    if force_installers or not (remote := _read_s3_raw_bytes(bucket, endpoint_url, key)):
        return True
    norm_remote = remote.replace(b"\r\n", b"\n")
    if norm_remote == staged_bytes.replace(b"\r\n", b"\n"):
        print(f"Skipping unchanged {key} on R2.")
        return False
    if main_bytes is not None and norm_remote == main_bytes.replace(b"\r\n", b"\n"):
        print(f"Preserving newer origin/main {key} on R2; skipping overwrite.")
        return False
    print(f"Remote {key} differs from both release tag and origin/main; repairing from release tag.")
    return True

def _parse_checksums_text(text: str) -> dict[str, str]:
    entries: dict[str, str] = {}
    for line in text.splitlines():
        if not (stripped := line.strip()):
            continue
        match = _SHA256_LINE_RE.fullmatch(stripped)
        if match is None:
            raise ValueError(f"malformed SHA256SUMS line: {line!r}")
        digest, name = match.group(1).lower(), match.group(2).strip()
        if "/" in name or "\\" in name or ".." in Path(name).parts or name in (".", ""):
            raise ValueError(f"unsafe filename in SHA256SUMS: {name!r}")
        if name in entries:
            raise ValueError(f"duplicate SHA256SUMS entry: {name!r}")
        entries[name] = digest
    if not entries:
        raise ValueError("SHA256SUMS contains no entries")
    return entries

def _asset_sig(items: list[JsonData]) -> list[tuple[str, int, str]]:
    return sorted(
        (str(a.get("name")), a["size"] if isinstance(a.get("size"), int) and not isinstance(a.get("size"), bool) else -1, str(a.get("browser_download_url")))
        for a in items if isinstance(a, dict)
    )

def _remote_manifest_matches(remote_doc: dict[str, JsonData] | None, desired: dict[str, JsonData]) -> bool:
    if not isinstance(remote_doc, dict) or remote_doc.get("tag_name") != desired.get("tag_name") or remote_doc.get("draft") is not False or remote_doc.get("prerelease") is not False or remote_doc.get("body") != desired.get("body"):
        return False
    r_assets, d_assets = remote_doc.get("assets"), desired.get("assets")
    return isinstance(r_assets, list) and isinstance(d_assets, list) and len(r_assets) == len(d_assets) and _asset_sig(r_assets) == _asset_sig(d_assets)

def recover_r2_release(
    *, tag: str, repo: str, bucket: str, endpoint_url: str, account_id: str | None = None,
    commit: str = "", apply: bool = False, force_installers: bool = False,
    soft_limit_gb: float = _DEFAULT_SOFT_LIMIT_GB, hard_limit_gb: float = _DEFAULT_HARD_LIMIT_GB,
    github_output: Path | None = None,
) -> int:
    import release_ci
    from release_manifest import build_release_manifest, sha256_file
    clean_tag = tag.strip()
    if parse_semver_tag(clean_tag) is None:
        raise ValueError(f"expected tag vX.Y.Z (got {tag!r})")
    clean_bucket, clean_endpoint = _validate_bucket_and_endpoint(bucket, endpoint_url)
    remote_manifest = check_no_downgrade(clean_bucket, clean_endpoint, clean_tag)
    rel_proc = subprocess.run(["gh", "api", f"repos/{repo}/releases/tags/{clean_tag}"], capture_output=True, text=True, check=False)
    if rel_proc.returncode != 0:
        raise RuntimeError(f"GitHub release {clean_tag} not found in {repo}: {rel_proc.stderr.strip()}")
    release: JsonData = json.loads(rel_proc.stdout)
    if not isinstance(release, dict) or release.get("draft") is not False or release.get("prerelease") is not False:
        raise ValueError(f"GitHub release {clean_tag} must be a published stable release")
    assets_meta = release.get("assets")
    by_name = {a["name"]: a for a in assets_meta if isinstance(a, dict) and isinstance(a.get("name"), str)} if isinstance(assets_meta, list) else {}
    if "SHA256SUMS" not in by_name:
        raise ValueError(f"GitHub release {clean_tag} is missing SHA256SUMS")
    git_ref = commit.strip()
    if not git_ref:
        tag_rev = subprocess.run(["git", "rev-parse", "--verify", f"refs/tags/{clean_tag}^{{commit}}"], capture_output=True, text=True, check=False)
        git_ref = tag_rev.stdout.strip() if tag_rev.returncode == 0 else str(release.get("target_commitish") or "HEAD")
    with tempfile.TemporaryDirectory(prefix="inferyard-r2-recover-") as td:
        stage, assets_dir = Path(td), Path(td) / "assets"
        assets_dir.mkdir()
        def _download_asset(name: str) -> Path:
            item, dest = by_name[name], assets_dir / name
            with dest.open("wb") as out:
                subprocess.run(["gh", "api", f"repos/{repo}/releases/assets/{item['id']}", "-H", "Accept: application/octet-stream"], check=True, stdout=out)
            if isinstance(item.get("size"), int) and dest.stat().st_size != item["size"]:
                raise ValueError(f"size mismatch downloading {name}")
            gh_digest = item.get("digest")
            if isinstance(gh_digest, str) and gh_digest.startswith("sha256:") and sha256_file(dest) != gh_digest.removeprefix("sha256:").lower():
                raise ValueError(f"GitHub digest mismatch for {name}")
            return dest
        sums_path = _download_asset("SHA256SUMS")
        checksums_sha256 = sha256_file(sums_path)
        for name in _parse_checksums_text(sums_path.read_text(encoding="utf-8")):
            if name not in by_name:
                raise ValueError(f"SHA256SUMS references missing GitHub asset: {name}")
            _download_asset(name)
        release_ci.verify_sha256sums(assets_dir, expected_version=clean_tag)
        installer_paths: dict[str, Path | None] = {}
        for name in ("install.sh", "install.ps1"):
            show = subprocess.run(["git", "show", f"{git_ref}:scripts/{name}"], capture_output=True, check=False)
            if show.returncode != 0 or not show.stdout.strip():
                show = subprocess.run(["git", "show", f"HEAD:scripts/{name}"], capture_output=True, check=True)
            content = show.stdout.replace(b"\r\n", b"\n").replace(b"\n", b"\r\n") if name == "install.ps1" else show.stdout
            staged = stage / name
            staged.write_bytes(content)
            main_show = subprocess.run(["git", "show", f"origin/main:scripts/{name}"], capture_output=True, check=False)
            main_bytes = main_show.stdout if main_show.returncode == 0 and main_show.stdout.strip() else None
            need = _should_upload_recovered_installer(bucket=clean_bucket, endpoint_url=clean_endpoint, key=name, staged_bytes=content, main_bytes=main_bytes, force_installers=force_installers)
            installer_paths[name] = staged if need else None
        manifest = build_release_manifest(tag=clean_tag, repo=repo, notes=str(release.get("body") or ""), published_at=str(release.get("published_at") or ""), assets_dir=assets_dir)
        manifest_path = stage / "latest.json"
        manifest_path.write_text(json.dumps(manifest, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
        manifest_matches = _remote_manifest_matches(remote_manifest, json.loads(manifest_path.read_text(encoding="utf-8")))
        base_plan = build_upload_plan(tag=clean_tag, assets_dir=assets_dir, manifest_path=manifest_path, install_sh=installer_paths["install.sh"], install_ps1=installer_paths["install.ps1"], include_manifest=not manifest_matches)
        pending = filter_pending_uploads(clean_bucket, clean_endpoint, clean_tag, base_plan)
        already_complete = len(pending) == 0
        gh_out = github_output or (Path(os.environ["GITHUB_OUTPUT"]) if os.environ.get("GITHUB_OUTPUT") else None)
        if gh_out is not None:
            with gh_out.open("a", encoding="utf-8") as stream:
                stream.write(f"checksums_sha256={checksums_sha256}\nalready_complete={str(already_complete).lower()}\n")
        if already_complete:
            print(f"R2 release {clean_tag} is already complete; zero uploads needed.")
            return 0
        return publish_upload_plan(pending, tag=clean_tag, bucket=clean_bucket, endpoint_url=clean_endpoint, dry_run=not apply, resume=True, prune_stale=True, account_id=account_id, enforce_account_budget=True, soft_limit_gb=soft_limit_gb, hard_limit_gb=hard_limit_gb, keep_releases=0)

def main(argv: list[str] | None = None) -> int:
    raw = list(sys.argv[1:] if argv is None else argv)
    sub_cmd, rest = (raw[0], raw[1:]) if raw and raw[0] in ("recover", "prune-old", "publish") else ("publish", raw)
    p = argparse.ArgumentParser(description=__doc__)
    for flag in ("--bucket", "--endpoint-url"):
        p.add_argument(flag, required=True)
    if sub_cmd == "publish":
        p.add_argument("--tag", required=True)
        for flag in ("--assets-dir", "--manifest", "--install-sh", "--install-ps1"):
            p.add_argument(flag, type=Path, required=True)
        for flag in ("--dry-run", "--check-only", "--incremental", "--check-downgrade", "--prune-stale", "--enforce-account-budget"):
            p.add_argument(flag, action="store_true")
        for flag, typ, default in (("--safety-window-seconds", int, _DEFAULT_SAFETY_WINDOW_SECONDS), ("--keep-releases", int, _DEFAULT_KEEP_RELEASES), ("--soft-gb", float, _DEFAULT_SOFT_LIMIT_GB), ("--hard-gb", float, _DEFAULT_HARD_LIMIT_GB)):
            p.add_argument(flag, type=typ, default=default)
        p.add_argument("--account-id", default=None)
        a = p.parse_args(rest)
        return publish_r2_release(tag=a.tag, bucket=a.bucket, endpoint_url=a.endpoint_url, assets_dir=a.assets_dir, manifest_path=a.manifest, install_sh=a.install_sh, install_ps1=a.install_ps1, dry_run=a.dry_run, check_only=a.check_only, incremental=a.incremental, check_downgrade=a.check_downgrade, prune_stale=a.prune_stale, safety_window_seconds=a.safety_window_seconds, account_id=a.account_id, enforce_account_budget=a.enforce_account_budget, soft_limit_gb=a.soft_gb, hard_limit_gb=a.hard_gb, keep_releases=a.keep_releases)
    if sub_cmd == "recover":
        p.add_argument("--tag", required=True)
        p.add_argument("--repo", default=os.environ.get("GITHUB_REPOSITORY", "evolocal/inferyard"))
        p.add_argument("--account-id", default=None)
        p.add_argument("--commit", default="")
        p.add_argument("--github-output", type=Path, default=None)
        for flag in ("--apply", "--force-installers"):
            p.add_argument(flag, action="store_true")
        for flag, default in (("--soft-gb", _DEFAULT_SOFT_LIMIT_GB), ("--hard-gb", _DEFAULT_HARD_LIMIT_GB)):
            p.add_argument(flag, type=float, default=default)
        a = p.parse_args(rest)
        try:
            return recover_r2_release(tag=a.tag, repo=a.repo, bucket=a.bucket, endpoint_url=a.endpoint_url, account_id=a.account_id, commit=a.commit, apply=a.apply, force_installers=a.force_installers, soft_limit_gb=a.soft_gb, hard_limit_gb=a.hard_gb, github_output=a.github_output)
        except (ValueError, RuntimeError, SystemExit, subprocess.CalledProcessError) as exc:
            print(f"ERROR: {exc}", file=sys.stderr)
            return 1
    for flag, default in (("--keep-releases", _DEFAULT_KEEP_RELEASES), ("--safety-window-seconds", _DEFAULT_SAFETY_WINDOW_SECONDS)):
        p.add_argument(flag, type=int, default=default)
    p.add_argument("--dry-run", action="store_true")
    a = p.parse_args(rest)
    try:
        plan, freed = prune_stale_releases(a.bucket, a.endpoint_url, keep_releases=a.keep_releases, safety_window_seconds=a.safety_window_seconds, dry_run=a.dry_run)
        print(f"Stale release prune ({plan.bucket}): kept={list(plan.kept_tags)}, pruned={list(plan.pruned_tags)}, freed={budget.format_gb(freed)}")
        return 0
    except (ValueError, RuntimeError, budget.AccountBudgetError) as exc:
        print(f"ERROR: {exc}", file=sys.stderr)
        return 1

if __name__ == "__main__":
    raise SystemExit(main())
