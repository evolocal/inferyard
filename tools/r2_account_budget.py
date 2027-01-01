#!/usr/bin/env python3
"""Account-wide Cloudflare R2 storage budget gate and Studio release history pruner."""

from __future__ import annotations

import argparse
from email.utils import parsedate_to_datetime
import hashlib
import json
import os
import re
import subprocess
import sys
from collections.abc import Callable, Sequence
from dataclasses import dataclass
from datetime import datetime, timezone
from pathlib import Path
from urllib import error as url_error, parse as url_parse, request as url_request

BYTES_PER_GB = 1_000_000_000
DEFAULT_SOFT_LIMIT_GB, DEFAULT_HARD_LIMIT_GB, DEFAULT_KEEP_RELEASES = 7.5, 9.0, 1
DEFAULT_RELEASE_RESERVE_GB, DEFAULT_STAGING_RESERVE_GB, DEFAULT_ENGINE_SYNC_RESERVE_GB = 1.2, 0.25, 0.25
MUTABLE_CACHE_MAX_AGE_SECONDS, DEFAULT_CACHE_SAFETY_WINDOW_SECONDS = 300, 360
DEFAULT_PUBLIC_MANIFEST_URL = "https://updates.evolocal.ai/latest.json"
STATUS_OK, STATUS_WARN, STATUS_BLOCKED = "OK", "WARN", "BLOCKED"
SOURCE_CLOUDFLARE_API, SOURCE_S3_LIST_BUCKETS = "cloudflare_api", "s3_list_buckets"
SOURCE_CLOUDFLARE_API_RECONCILED = "cloudflare_api+s3_bucket_reconcile"
CLOUDFLARE_API_BASE, _USER_AGENT = "https://api.cloudflare.com/client/v4", "inferyard-r2-budget"
_LOOPBACK_HOSTS = frozenset({"127.0.0.1", "localhost", "::1"})
_ACCOUNT_ID_RE = re.compile(r"^[A-Za-z0-9_-]+$")
_RELEASE_KEY_RE = re.compile(r"^releases/(v(\d+)\.(\d+)\.(\d+))/.+$")
_SHA256_RE = re.compile(r"^[0-9a-f]{64}$")
_NOT_FOUND_MARKERS = ("404", "nosuchkey", "not found", "does not exist")

type Runner = Callable[[list[str]], subprocess.CompletedProcess[str]]
type JsonData = str | int | float | bool | None | list[JsonData] | dict[str, JsonData]
type ApiFetcher = Callable[[str, str], dict[str, JsonData]]
type PublicJsonFetcher = Callable[[str], dict[str, JsonData]]
type PublicBytesFetcher = Callable[[str], bytes]

class AccountBudgetError(RuntimeError):
    """Raised when account-wide R2 storage auditing or cleanup fails closed."""

@dataclass(frozen=True)
class BucketUsage:
    name: str
    payload_bytes: int
    metadata_bytes: int
    object_count: int
    upload_count: int = 0
    @property
    def total_bytes(self) -> int:
        return self.payload_bytes + self.metadata_bytes

@dataclass(frozen=True)
class AccountUsage:
    buckets: tuple[BucketUsage, ...]
    total_bytes: int
    source: str

@dataclass(frozen=True)
class BudgetVerdict:
    status: str
    buckets: tuple[BucketUsage, ...]
    account_total_bytes: int
    net_delta_bytes: int
    projected_bytes: int
    soft_limit_bytes: int
    hard_limit_bytes: int
    source: str
    reserve_bytes: int = 0

@dataclass(frozen=True)
class S3Object:
    key: str
    size: int
    last_modified: str = ""

@dataclass(frozen=True)
class ReleasePrunePlan:
    bucket: str
    kept_tags: tuple[str, ...]
    pruned_tags: tuple[str, ...]
    objects_to_delete: tuple[S3Object, ...]
    reclaimable_bytes: int

def _default_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
    return subprocess.run(cmd, capture_output=True, text=True, check=False)

def gb_to_bytes(gb: float) -> int:
    if gb <= 0:
        raise ValueError(f"GB limit must be positive (got {gb!r})")
    return int(round(gb * BYTES_PER_GB))

def nonneg_gb_to_bytes(gb: float, label: str = "reserve_gb") -> int:
    if gb < 0:
        raise ValueError(f"{label} must be >= 0 (got {gb!r})")
    return 0 if gb == 0 else int(round(gb * BYTES_PER_GB))

def effective_account_reserve_bytes(*, existing_staging_bytes: int = 0, staging_reserve_bytes: int = 0, engine_reserve_bytes: int = 0) -> int:
    if existing_staging_bytes < 0 or staging_reserve_bytes < 0 or engine_reserve_bytes < 0:
        raise ValueError("reserve and staging byte counts must be non-negative")
    return max(0, staging_reserve_bytes - existing_staging_bytes) + engine_reserve_bytes

def _default_public_bytes_fetcher(url: str) -> bytes:
    clean = validate_endpoint_url(url)
    try:
        with url_request.urlopen(url_request.Request(clean, method="GET", headers={"User-Agent": _USER_AGENT}), timeout=15) as resp:
            return resp.read()
    except url_error.HTTPError as exc:
        code = int(exc.code)
        exc.close()
        raise AccountBudgetError(f"public artifact HTTP {code} for {clean}") from exc
    except (url_error.URLError, TimeoutError, OSError) as exc:
        raise AccountBudgetError(f"public artifact request failed for {clean}: {exc}") from exc

def _default_public_json_fetcher(url: str) -> dict[str, JsonData]:
    return _load_json_dict(_default_public_bytes_fetcher(url).decode("utf-8"), f"public manifest ({url})")

def parse_utc_timestamp(raw: JsonData | datetime) -> datetime | None:
    if isinstance(raw, datetime):
        return raw.astimezone(timezone.utc) if raw.tzinfo is not None else None
    if not isinstance(raw, str) or not (text := raw.strip()):
        return None
    try:
        dt = datetime.fromisoformat(text[:-1] + "+00:00" if text.endswith("Z") else text)
    except ValueError:
        try:
            dt = parsedate_to_datetime(text)
        except (TypeError, ValueError):
            return None
    return dt.astimezone(timezone.utc) if dt.tzinfo is not None else None

def cache_safety_window_remaining_seconds(verified_at: datetime | str | None, *, safety_window_seconds: int, now: datetime | None = None) -> float:
    if safety_window_seconds <= 0:
        return 0.0
    if (verified_dt := parse_utc_timestamp(verified_at)) is None:
        return float(safety_window_seconds)
    elapsed = ((now or datetime.now(timezone.utc)).astimezone(timezone.utc) - verified_dt).total_seconds()
    return float(safety_window_seconds) if elapsed < 0 else max(0.0, float(safety_window_seconds) - elapsed)

def format_gb(byte_count: int) -> str:
    return f"{byte_count / BYTES_PER_GB:.3f} GB"

def validate_bucket(bucket: str) -> str:
    clean = bucket.strip().strip("/")
    if not clean or "/" in clean or any(ch.isspace() for ch in clean):
        raise ValueError(f"invalid R2 bucket: {bucket!r}")
    return clean

def validate_endpoint_url(endpoint_url: str) -> str:
    clean = endpoint_url.strip()
    p = url_parse.urlsplit(clean)
    host = (p.hostname or "").lower()
    if not clean or not host or p.username is not None or p.password is not None or any(ch.isspace() or ord(ch) < 32 or ord(ch) == 127 for ch in clean):
        raise ValueError(f"invalid endpoint_url: {endpoint_url!r}")
    if p.scheme != "https" and not (p.scheme == "http" and host in _LOOPBACK_HOSTS):
        raise ValueError(f"endpoint_url must use https:// (got {endpoint_url!r})")
    return clean

def _parse_nonneg_int(raw: JsonData, field: str) -> int:
    val = -1 if isinstance(raw, bool) else (raw if isinstance(raw, int) else (int(raw.strip()) if isinstance(raw, str) and raw.strip().isdigit() else -1))
    if val < 0:
        raise AccountBudgetError(f"invalid non-negative integer for {field}: {raw!r}")
    return val

def _load_json_dict(raw: str, context: str) -> dict[str, JsonData]:
    try:
        parsed: JsonData = json.loads(raw) if raw.strip() else {}
    except json.JSONDecodeError as exc:
        raise AccountBudgetError(f"invalid JSON from {context}: {exc}") from exc
    if not isinstance(parsed, dict):
        raise AccountBudgetError(f"expected JSON object from {context}")
    return parsed

def _default_cf_api_fetcher(url: str, api_token: str) -> dict[str, JsonData]:
    hdrs = {"Authorization": f"Bearer {api_token}", "Accept": "application/json", "User-Agent": _USER_AGENT}
    try:
        with url_request.urlopen(url_request.Request(url, method="GET", headers=hdrs), timeout=30) as resp:
            return _load_json_dict(resp.read().decode("utf-8"), f"Cloudflare API ({url})")
    except url_error.HTTPError as exc:
        code = int(exc.code)
        exc.close()
        raise AccountBudgetError(f"Cloudflare API HTTP {code} for {url}") from exc
    except (url_error.URLError, TimeoutError, OSError) as exc:
        raise AccountBudgetError(f"Cloudflare API request failed for {url}: {exc}") from exc

def _cf_fetch_checked(fetcher: ApiFetcher, url: str, token: str, label: str) -> dict[str, JsonData]:
    payload = fetcher(url, token)
    if payload.get("success") is not True:
        errs = payload.get("errors")
        raise AccountBudgetError(f"Cloudflare {label} failed: {json.dumps(errs) if isinstance(errs, list) and errs else 'success=false'}")
    return payload

def measure_via_cloudflare_api(
    account_id: str, api_token: str, *, fetcher: ApiFetcher = _default_cf_api_fetcher, api_base: str = CLOUDFLARE_API_BASE
) -> AccountUsage:
    acct, token, base = account_id.strip(), api_token.strip(), api_base.rstrip("/")
    if not acct or _ACCOUNT_ID_RE.fullmatch(acct) is None or not token:
        raise AccountBudgetError("valid Cloudflare account_id and non-empty CLOUDFLARE_API_TOKEN are required")
    names, seen_cursors, cursor = set[str](), set[str](), ""
    while True:
        suffix = f"?cursor={url_parse.quote(cursor, safe='')}" if cursor else ""
        payload = _cf_fetch_checked(fetcher, f"{base}/accounts/{acct}/r2/buckets{suffix}", token, "list-buckets")
        res = payload.get("result")
        names |= _extract_names(res.get("buckets") if isinstance(res, dict) else res, "name", "Cloudflare list-buckets")
        info = payload.get("result_info")
        nxt = info.get("cursor") if isinstance(info, dict) else None
        if not isinstance(nxt, str) or not nxt.strip():
            break
        if nxt in seen_cursors:
            raise AccountBudgetError("Cloudflare list-buckets returned repeating cursor")
        seen_cursors.add(nxt)
        cursor = nxt
    usages: list[BucketUsage] = []
    for bname in sorted(names):
        ur = _cf_fetch_checked(fetcher, f"{base}/accounts/{acct}/r2/buckets/{url_parse.quote(bname, safe='')}/usage", token, f"usage ({bname})").get("result")
        if not isinstance(ur, dict) or "payloadSize" not in ur:
            raise AccountBudgetError(f"Cloudflare usage missing payloadSize for {bname}")
        usages.append(BucketUsage(bname, _parse_nonneg_int(ur["payloadSize"], "payloadSize"), _parse_nonneg_int(ur.get("metadataSize", 0), "metadataSize"), _parse_nonneg_int(ur.get("objectCount", 0), "objectCount"), _parse_nonneg_int(ur.get("uploadCount", 0), "uploadCount")))
    return AccountUsage(tuple(usages), sum(u.total_bytes for u in usages), SOURCE_CLOUDFLARE_API)

def list_bucket_objects(
    bucket: str, endpoint_url: str, *, prefix: str | None = None, runner: Runner = _default_runner
) -> list[S3Object]:
    clean_bucket, clean_ep = validate_bucket(bucket), validate_endpoint_url(endpoint_url)
    objects: list[S3Object] = []
    token: str | None = None
    seen_tokens: set[str] = set()
    while True:
        cmd = ["aws", "s3api", "list-objects-v2", "--bucket", clean_bucket, "--endpoint-url", clean_ep, "--output", "json"]
        cmd.extend(["--prefix", prefix] if prefix else [])
        cmd.extend(["--continuation-token", token] if token is not None else [])
        res = runner(cmd)
        if res.returncode != 0:
            raise AccountBudgetError(f"list-objects-v2 failed for bucket {clean_bucket}: {(res.stderr or res.stdout or '').strip()}")
        payload = _load_json_dict(res.stdout or "", f"list-objects-v2 ({clean_bucket})")
        contents = payload.get("Contents")
        if contents is not None:
            if not isinstance(contents, list):
                raise AccountBudgetError(f"malformed Contents list for {clean_bucket}")
            for e in contents:
                if not isinstance(e, dict) or not isinstance(e.get("Key"), str):
                    raise AccountBudgetError(f"malformed object entry in {clean_bucket}")
                lm = e.get("LastModified")
                objects.append(S3Object(e["Key"], _parse_nonneg_int(e.get("Size", 0), "Size"), lm if isinstance(lm, str) else ""))
        if payload.get("IsTruncated") is not True:
            return objects
        nxt = payload.get("NextContinuationToken")
        if not isinstance(nxt, str) or not nxt or nxt in seen_tokens:
            raise AccountBudgetError(f"list-objects-v2 truncated without valid NextContinuationToken ({clean_bucket})")
        seen_tokens.add(nxt)
        token = nxt

def measure_via_s3(endpoint_url: str, *, runner: Runner = _default_runner) -> AccountUsage:
    clean_ep = validate_endpoint_url(endpoint_url)
    res = runner(["aws", "s3api", "list-buckets", "--endpoint-url", clean_ep, "--output", "json"])
    if res.returncode != 0:
        raise AccountBudgetError(f"S3 list-buckets failed: {(res.stderr or res.stdout or '').strip()}")
    names = _extract_names(_load_json_dict(res.stdout or "", "S3 list-buckets").get("Buckets"), "Name", "S3 list-buckets")
    usages = [BucketUsage(b, sum(o.size for o in objs), 0, len(objs), 0) for b in sorted(names) for objs in (list_bucket_objects(b, clean_ep, runner=runner),)]
    return AccountUsage(tuple(usages), sum(u.total_bytes for u in usages), SOURCE_S3_LIST_BUCKETS)

def measure_account_usage(
    *, account_id: str | None = None, endpoint_url: str | None = None, api_token: str | None = None,
    runner: Runner = _default_runner, api_fetcher: ApiFetcher = _default_cf_api_fetcher,
) -> AccountUsage:
    """Measure account-wide R2 storage across ALL buckets (strict fail-closed)."""
    token = (api_token if api_token is not None else os.environ.get("CLOUDFLARE_API_TOKEN", "")).strip()
    acct = (account_id if account_id is not None else os.environ.get("R2_ACCOUNT_ID", "")).strip()
    ep = (endpoint_url if endpoint_url is not None else os.environ.get("R2_ENDPOINT_URL", "")).strip()
    failures: list[str] = []
    if token and acct:
        try:
            return measure_via_cloudflare_api(acct, token, fetcher=api_fetcher)
        except AccountBudgetError as exc:
            failures.append(f"cloudflare_api: {exc}")
    elif token:
        failures.append("cloudflare_api: account_id / R2_ACCOUNT_ID is required")
    if ep:
        try:
            return measure_via_s3(ep, runner=runner)
        except AccountBudgetError as exc:
            failures.append(f"s3_list_buckets: {exc}")
    else:
        failures.append("s3_list_buckets: endpoint_url / R2_ENDPOINT_URL is required")
    raise AccountBudgetError("Fail-closed account-wide R2 budget audit failed (refusing single-bucket fallback): " + "; ".join(failures))

def reconcile_bucket_usage(usage: AccountUsage, bucket: str, endpoint_url: str, *, runner: Runner = _default_runner) -> AccountUsage:
    """Replace target bucket payload/count with strongly-consistent S3 listing when usage came from Cloudflare API."""
    if usage.source != SOURCE_CLOUDFLARE_API:
        return usage
    clean_bucket, clean_ep = validate_bucket(bucket), validate_endpoint_url(endpoint_url)
    objs = list_bucket_objects(clean_bucket, clean_ep, runner=runner)
    live_payload, live_count, matched = sum(o.size for o in objs), len(objs), False
    updated = [
        BucketUsage(b.name, live_payload, b.metadata_bytes, live_count, b.upload_count) if (b.name == clean_bucket and (matched := True)) else b
        for b in usage.buckets
    ]
    if not matched:
        updated.append(BucketUsage(clean_bucket, live_payload, 0, live_count, 0))
        updated.sort(key=lambda item: item.name)
    return AccountUsage(tuple(updated), sum(b.total_bytes for b in updated), SOURCE_CLOUDFLARE_API_RECONCILED)

def measure_and_evaluate_budget(
    *, bucket: str, endpoint_url: str, net_delta_bytes: int = 0, reserve_bytes: int = 0,
    account_id: str | None = None, api_token: str | None = None,
    soft_limit_gb: float = DEFAULT_SOFT_LIMIT_GB, hard_limit_gb: float = DEFAULT_HARD_LIMIT_GB,
    runner: Runner = _default_runner, api_fetcher: ApiFetcher = _default_cf_api_fetcher,
) -> tuple[AccountUsage, BudgetVerdict]:
    """Measure account usage and reconcile target bucket via S3 when usage came from Cloudflare API."""
    usage = measure_account_usage(account_id=account_id, endpoint_url=endpoint_url, api_token=api_token, runner=runner, api_fetcher=api_fetcher)
    if usage.source == SOURCE_CLOUDFLARE_API:
        usage = reconcile_bucket_usage(usage, bucket, endpoint_url, runner=runner)
    return usage, evaluate_budget(usage, net_delta_bytes=net_delta_bytes, reserve_bytes=reserve_bytes, soft_limit_gb=soft_limit_gb, hard_limit_gb=hard_limit_gb)

def evaluate_budget(
    usage: AccountUsage, *, net_delta_bytes: int = 0, reserve_bytes: int = 0,
    soft_limit_gb: float = DEFAULT_SOFT_LIMIT_GB, hard_limit_gb: float = DEFAULT_HARD_LIMIT_GB,
) -> BudgetVerdict:
    soft_b, hard_b = gb_to_bytes(soft_limit_gb), gb_to_bytes(hard_limit_gb)
    if soft_b > hard_b:
        raise ValueError(f"soft_limit_gb ({soft_limit_gb}) exceeds hard_limit_gb ({hard_limit_gb})")
    if reserve_bytes < 0:
        raise ValueError(f"reserve_bytes must be >= 0 (got {reserve_bytes!r})")
    projected = usage.total_bytes + net_delta_bytes + reserve_bytes
    status = STATUS_BLOCKED if projected > hard_b else (STATUS_WARN if projected > soft_b else STATUS_OK)
    return BudgetVerdict(status, usage.buckets, usage.total_bytes, net_delta_bytes, projected, soft_b, hard_b, usage.source, reserve_bytes)

def verdict_to_dict(verdict: BudgetVerdict) -> dict[str, JsonData]:
    buckets: list[JsonData] = [
        {"name": b.name, "payload_bytes": b.payload_bytes, "metadata_bytes": b.metadata_bytes,
         "total_bytes": b.total_bytes, "object_count": b.object_count, "upload_count": b.upload_count}
        for b in verdict.buckets
    ]
    return {
        "status": verdict.status, "source": verdict.source, "account_total_bytes": verdict.account_total_bytes,
        "net_delta_bytes": verdict.net_delta_bytes, "reserve_bytes": verdict.reserve_bytes, "projected_bytes": verdict.projected_bytes,
        "soft_limit_bytes": verdict.soft_limit_bytes, "hard_limit_bytes": verdict.hard_limit_bytes, "buckets": buckets,
    }

def format_budget_report(verdict: BudgetVerdict) -> str:
    reserve_part = f" | Reserve: {format_gb(verdict.reserve_bytes)}" if verdict.reserve_bytes else ""
    lines = [
        f"R2 Account Budget [{verdict.status}] (source={verdict.source})",
        f"  Account total: {format_gb(verdict.account_total_bytes)} | Delta: {verdict.net_delta_bytes:+d} B{reserve_part} | Projected: {format_gb(verdict.projected_bytes)}",
        f"  Limits: soft={format_gb(verdict.soft_limit_bytes)}, hard={format_gb(verdict.hard_limit_bytes)}",
        *(f"  - {b.name}: {format_gb(b.total_bytes)} (payload={b.payload_bytes} B, metadata={b.metadata_bytes} B, objects={b.object_count})" for b in verdict.buckets),
    ]
    if verdict.status == STATUS_BLOCKED:
        shortfall = verdict.projected_bytes - verdict.hard_limit_bytes
        lines.append(f"  BLOCKED: exceeds hard limit by {format_gb(shortfall)} ({shortfall} B)")
    return "\n".join(lines)

def read_s3_json_object(
    bucket: str, endpoint_url: str, key: str, *, runner: Runner = _default_runner
) -> dict[str, JsonData] | None:
    clean_bucket, clean_ep, clean_key = validate_bucket(bucket), validate_endpoint_url(endpoint_url), key.strip().lstrip("/")
    if not clean_key:
        raise ValueError("S3 key must not be empty")
    res = runner(["aws", "s3", "cp", f"s3://{clean_bucket}/{clean_key}", "-", "--endpoint-url", clean_ep, "--no-progress"])
    if res.returncode != 0:
        detail = f"{res.stderr or ''}\n{res.stdout or ''}".strip()
        if any(m in detail.lower() for m in _NOT_FOUND_MARKERS):
            return None
        raise AccountBudgetError(f"failed to read s3://{clean_bucket}/{clean_key}: {detail}")
    return _load_json_dict(res.stdout or "", f"s3://{clean_bucket}/{clean_key}")

def fetch_latest_release_tag(bucket: str, endpoint_url: str, *, runner: Runner = _default_runner) -> str | None:
    doc = read_s3_json_object(bucket, endpoint_url, "latest.json", runner=runner)
    raw = doc.get("tag_name") if doc is not None else None
    return raw.strip() if isinstance(raw, str) and raw.strip() else None

def plan_release_prune(
    *, bucket: str, objects: Sequence[S3Object], keep_releases: int = DEFAULT_KEEP_RELEASES, keep_tags: Sequence[str] = ()
) -> ReleasePrunePlan:
    clean_bucket = validate_bucket(bucket)
    if keep_releases < 1:
        raise ValueError(f"keep_releases must be >= 1 (got {keep_releases})")
    by_tag: dict[str, list[S3Object]] = {}
    semver: dict[str, tuple[int, int, int]] = {}
    for obj in objects:
        if (m := _RELEASE_KEY_RE.fullmatch(obj.key)) is not None:
            tag = m.group(1)
            semver[tag] = (int(m.group(2)), int(m.group(3)), int(m.group(4)))
            by_tag.setdefault(tag, []).append(obj)
    ordered = sorted(by_tag, key=lambda t: semver[t], reverse=True)
    protected = set(ordered[:keep_releases]) | {t.strip() for t in keep_tags if t.strip()}
    kept, pruned = tuple(t for t in ordered if t in protected), tuple(t for t in ordered if t not in protected)
    to_del = tuple(sorted((o for t in pruned for o in by_tag[t]), key=lambda o: o.key))
    return ReleasePrunePlan(clean_bucket, kept, pruned, to_del, sum(o.size for o in to_del))

def _extract_names(items: JsonData, field: str, label: str) -> set[str]:
    if not isinstance(items, list):
        raise AccountBudgetError(f"{label} response missing bucket list")
    names: set[str] = set()
    for item in items:
        if not isinstance(item, dict) or not isinstance(item.get(field), str):
            raise AccountBudgetError(f"{label} returned malformed bucket entry")
        if (val := item[field].strip()):
            names.add(val)
    return names

def delete_s3_keys(
    bucket: str, endpoint_url: str, objects: Sequence[S3Object], *, dry_run: bool = False, runner: Runner = _default_runner
) -> int:
    clean_bucket, clean_ep, freed = validate_bucket(bucket), validate_endpoint_url(endpoint_url), 0
    for obj in objects:
        if not obj.key or obj.key.startswith("/") or ".." in obj.key.split("/"):
            raise ValueError(f"refusing unsafe S3 key deletion: {obj.key!r}")
        target = f"s3://{clean_bucket}/{obj.key}"
        if dry_run:
            print(f"[dry-run] Would delete {target} ({obj.size} B)")
            continue
        res = runner(["aws", "s3", "rm", target, "--endpoint-url", clean_ep])
        if res.returncode != 0:
            raise AccountBudgetError(f"failed to delete {target}: {(res.stderr or res.stdout or '').strip()}")
        freed += obj.size
    return freed

def prune_old_releases(
    bucket: str, endpoint_url: str, *, keep_releases: int = DEFAULT_KEEP_RELEASES, keep_tags: Sequence[str] = (),
    dry_run: bool = False, runner: Runner = _default_runner, safety_window_seconds: int = 0,
    expected_tag: str | None = None, verified_at: datetime | str | None = None,
    expected_checksums_sha256: str | None = None, require_public_latest: bool = False,
    public_manifest_url: str = DEFAULT_PUBLIC_MANIFEST_URL, now: datetime | None = None,
    public_fetcher: PublicJsonFetcher = _default_public_json_fetcher, checksums_fetcher: PublicBytesFetcher = _default_public_bytes_fetcher,
) -> tuple[ReleasePrunePlan, int]:
    if safety_window_seconds < 0:
        raise ValueError(f"safety_window_seconds must be >= 0 (got {safety_window_seconds})")
    want_tag = expected_tag.strip() if isinstance(expected_tag, str) and expected_tag.strip() else None
    want_sha = expected_checksums_sha256.strip().lower() if isinstance(expected_checksums_sha256, str) and expected_checksums_sha256.strip() else None
    if want_sha is not None and _SHA256_RE.fullmatch(want_sha) is None:
        raise ValueError(f"invalid expected_checksums_sha256: {expected_checksums_sha256!r}")
    clean_bucket, clean_ep = validate_bucket(bucket), validate_endpoint_url(endpoint_url)
    latest_doc = read_s3_json_object(clean_bucket, clean_ep, "latest.json", runner=runner)
    raw_latest = latest_doc.get("tag_name") if isinstance(latest_doc, dict) else None
    latest = raw_latest.strip() if isinstance(raw_latest, str) and raw_latest.strip() else None
    if want_tag is not None and latest != want_tag:
        raise AccountBudgetError(f"refusing release prune: R2 latest.json ({latest!r}) does not match verified target {want_tag!r}")
    if require_public_latest:
        raw_pub = public_fetcher(public_manifest_url).get("tag_name")
        pub_tag = raw_pub.strip() if isinstance(raw_pub, str) and raw_pub.strip() else None
        if not latest or pub_tag != latest or (want_tag is not None and pub_tag != want_tag):
            raise AccountBudgetError(f"refusing release prune before public CDN converges: target={want_tag!r} r2={latest!r} public={pub_tag!r}")
    if want_sha is not None:
        if not (target := want_tag or latest):
            raise AccountBudgetError("refusing release prune: cannot verify SHA256SUMS without active release tag")
        p = url_parse.urlsplit(public_manifest_url)
        base = url_parse.urlunsplit((p.scheme, p.netloc, p.path.rsplit("/", 1)[0] if "/" in p.path else "", "", "")).rstrip("/")
        if (actual_sha := hashlib.sha256(checksums_fetcher(f"{base}/releases/{target}/SHA256SUMS")).hexdigest()) != want_sha:
            raise AccountBudgetError(f"refusing release prune: public SHA256SUMS digest mismatch for {target} (expected={want_sha}, actual={actual_sha})")
    rem = cache_safety_window_remaining_seconds(verified_at, safety_window_seconds=safety_window_seconds, now=now) if safety_window_seconds > 0 else 0.0
    if rem > 0 and want_tag is not None:
        raise AccountBudgetError(f"refusing release prune: cache safety window for {want_tag} still has {rem:.1f}s remaining")
    active = [*keep_tags, latest] if latest and latest not in keep_tags else list(keep_tags)
    objs = list_bucket_objects(clean_bucket, clean_ep, prefix="releases/", runner=runner)
    plan = plan_release_prune(bucket=clean_bucket, objects=objs, keep_releases=max(keep_releases, 2) if rem > 0 else keep_releases, keep_tags=active)
    return plan, delete_s3_keys(clean_bucket, clean_ep, plan.objects_to_delete, dry_run=dry_run, runner=runner)

def main(argv: list[str] | None = None) -> int:
    p = argparse.ArgumentParser(description=__doc__)
    for flag in ("--account-id", "--endpoint-url", "--prune-releases-bucket", "--expected-tag", "--verified-at", "--expected-checksums-sha256"):
        p.add_argument(flag, default=None)
    for flag, default in (("--soft-gb", DEFAULT_SOFT_LIMIT_GB), ("--hard-gb", DEFAULT_HARD_LIMIT_GB), ("--reserve-gb", 0.0)):
        p.add_argument(flag, type=float, default=default)
    for flag, default in (("--delta-bytes", 0), ("--keep-releases", DEFAULT_KEEP_RELEASES), ("--safety-window-seconds", 0)):
        p.add_argument(flag, type=int, default=default)
    p.add_argument("--summary-json", type=Path, default=None)
    p.add_argument("--keep-tag", action="append", default=[])
    p.add_argument("--public-manifest-url", default=DEFAULT_PUBLIC_MANIFEST_URL)
    for flag in ("--require-public-latest", "--dry-run"):
        p.add_argument(flag, action="store_true")
    args = p.parse_args(argv)
    try:
        ep, reserve_b = (args.endpoint_url or os.environ.get("R2_ENDPOINT_URL", "")).strip(), nonneg_gb_to_bytes(args.reserve_gb, "reserve_gb")
        if args.prune_releases_bucket:
            plan, freed = prune_old_releases(
                args.prune_releases_bucket, ep, keep_releases=args.keep_releases, keep_tags=args.keep_tag, dry_run=args.dry_run,
                safety_window_seconds=args.safety_window_seconds, expected_tag=args.expected_tag, verified_at=args.verified_at,
                expected_checksums_sha256=args.expected_checksums_sha256, require_public_latest=args.require_public_latest, public_manifest_url=args.public_manifest_url,
            )
            print(f"Release prune ({plan.bucket}): kept={list(plan.kept_tags)}, pruned={list(plan.pruned_tags)}, freed={format_gb(freed)}")
            _, verdict = measure_and_evaluate_budget(bucket=args.prune_releases_bucket, endpoint_url=ep, net_delta_bytes=args.delta_bytes, reserve_bytes=reserve_b, account_id=args.account_id, soft_limit_gb=args.soft_gb, hard_limit_gb=args.hard_gb)
        else:
            verdict = evaluate_budget(measure_account_usage(account_id=args.account_id, endpoint_url=args.endpoint_url), net_delta_bytes=args.delta_bytes, reserve_bytes=reserve_b, soft_limit_gb=args.soft_gb, hard_limit_gb=args.hard_gb)
    except (AccountBudgetError, ValueError) as exc:
        print(f"ERROR: {exc}", file=sys.stderr)
        return 1
    print(format_budget_report(verdict), file=sys.stderr if verdict.status == STATUS_BLOCKED else sys.stdout)
    if args.summary_json is not None:
        args.summary_json.parent.mkdir(parents=True, exist_ok=True)
        args.summary_json.write_text(json.dumps(verdict_to_dict(verdict), indent=2) + "\n", encoding="utf-8")
    return 1 if verdict.status == STATUS_BLOCKED else 0

if __name__ == "__main__":
    raise SystemExit(main())
