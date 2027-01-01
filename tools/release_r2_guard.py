#!/usr/bin/env python3
"""Operational Cloudflare R2 guards: cache safety-window wait and budget-guarded source staging."""

from __future__ import annotations

import argparse
import json
import re
import sys
import time
from collections.abc import Callable, Sequence
from datetime import datetime, timezone
from pathlib import Path
from urllib import error as url_error, parse as url_parse, request as url_request

_TOOLS_DIR = str(Path(__file__).resolve().parent)
if _TOOLS_DIR not in sys.path:
    sys.path.insert(0, _TOOLS_DIR)

import r2_account_budget as budget
import release_r2_smoke as smoke

_TAG_RE = re.compile(r"^v(?:0|[1-9][0-9]*)(?:\.(?:0|[1-9][0-9]*)){2}$")
_STAGING_KEY_RE = re.compile(r"^engines/staging/([0-9a-f]{64})/([^/\\\x00]+)$")
_LOCAL_HOSTS = frozenset({"127.0.0.1", "localhost", "::1"})
_USER_AGENT = "inferyard-r2-guard/1.0"
_STATUS_PASS = "PASS"

type SleepFn = Callable[[float], None]
type NowFn = Callable[[], datetime]


def _default_now() -> datetime:
    return datetime.now(timezone.utc)


def _parse_semver(tag: str | None) -> tuple[int, int, int]:
    if not tag or _TAG_RE.fullmatch(tag) is None:
        raise ValueError(f"Expected a stable release tag vX.Y.Z (got {tag!r})")
    major, minor, patch = (int(part) for part in tag[1:].split("."))
    return major, minor, patch


def _http_get_bytes(url: str, *, timeout: float, opener: smoke.UrlOpener | None) -> tuple[int | None, bytes, str]:
    req = url_request.Request(url, method="GET", headers={"User-Agent": _USER_AGENT})
    try:
        host = (url_parse.urlsplit(req.full_url).hostname or "").lower()
        stream = opener(req, timeout=timeout) if opener is not None else (
            url_request.build_opener(url_request.ProxyHandler({})).open(req, timeout=timeout)
            if host in _LOCAL_HOSTS else url_request.urlopen(req, timeout=timeout)
        )
        with stream as resp:
            return int(resp.status), resp.read(), ""
    except url_error.HTTPError as exc:
        code = int(exc.code)
        exc.close()
        return code, b"", f"HTTP {code}"
    except (url_error.URLError, TimeoutError, OSError) as exc:
        detail = str(exc.reason) if isinstance(exc, url_error.URLError) else str(exc)
        return None, b"", f"network error: {detail}"


def wait_cache_safety_window(
    *,
    tag: str,
    manifest_url: str = smoke.DEFAULT_MANIFEST_URL,
    safety_window_seconds: int = budget.DEFAULT_CACHE_SAFETY_WINDOW_SECONDS,
    timeout: float = 15.0,
    opener: smoke.UrlOpener | None = None,
    sleep_fn: SleepFn = time.sleep,
    now_fn: NowFn = _default_now,
) -> dict[str, budget.JsonData]:
    """Wait outside the R2 write lock until public latest.json ages past the cache safety window."""
    clean_tag = tag.strip()
    target_ver = _parse_semver(clean_tag)
    if safety_window_seconds < 0 or timeout <= 0 or not smoke.is_safe_url(manifest_url):
        raise ValueError(f"invalid wait_cache_safety_window input: safety={safety_window_seconds}, url={manifest_url!r}")
    status, body, err = _http_get_bytes(manifest_url, timeout=timeout, opener=opener)
    if status != 200 or not body:
        raise budget.AccountBudgetError(f"failed to read public latest.json ({manifest_url}): {err or f'HTTP {status}'}")
    doc, j_err = smoke._decode_json(body, "public latest.json")
    if j_err or not isinstance(doc, dict):
        raise budget.AccountBudgetError(j_err or "public latest.json root must be a JSON object")
    raw_pub = doc.get("tag_name")
    pub_tag = raw_pub.strip() if isinstance(raw_pub, str) and raw_pub.strip() else None
    if _parse_semver(pub_tag) < target_ver:
        raise budget.AccountBudgetError(f"public latest.json ({pub_tag}) has not converged to {clean_tag}")
    remaining = budget.cache_safety_window_remaining_seconds(
        doc, safety_window_seconds=safety_window_seconds, now=now_fn()
    )
    if remaining > 0:
        sleep_fn(remaining)
    return {
        "status": _STATUS_PASS,
        "tag": clean_tag,
        "public_tag": pub_tag,
        "safety_window_seconds": safety_window_seconds,
        "waited_seconds": round(remaining, 3),
    }


def stage_source_archive(
    *,
    source_path: Path,
    bucket: str,
    key: str,
    endpoint_url: str,
    account_id: str | None = None,
    api_token: str | None = None,
    soft_limit_gb: float = budget.DEFAULT_SOFT_LIMIT_GB,
    hard_limit_gb: float = budget.DEFAULT_HARD_LIMIT_GB,
    release_reserve_gb: float = budget.DEFAULT_RELEASE_RESERVE_GB,
    runner: budget.Runner = budget._default_runner,
    api_fetcher: budget.ApiFetcher = budget._default_cf_api_fetcher,
) -> dict[str, budget.JsonData]:
    """Upload an ephemeral source archive under engines/staging/ only when budget and release reserve allow."""
    clean_bucket = budget.validate_bucket(bucket)
    clean_ep = budget.validate_endpoint_url(endpoint_url)
    clean_key = key.strip()
    m = _STAGING_KEY_RE.fullmatch(clean_key)
    if m is None or m.group(2) in {".", ".."} or m.group(2).startswith("."):
        raise ValueError(f"unsafe staging key: {key!r}")
    if not source_path.is_file():
        raise ValueError(f"source archive not found: {source_path}")
    size = source_path.stat().st_size
    head = runner([
        "aws", "s3api", "head-object", "--bucket", clean_bucket, "--key", clean_key,
        "--endpoint-url", clean_ep, "--output", "json",
    ])
    if head.returncode == 0 and (head.stdout or "").strip():
        try:
            info = json.loads(head.stdout)
            if isinstance(info, dict) and int(info.get("ContentLength") or -1) == size:
                return {"status": _STATUS_PASS, "action": "reused", "key": clean_key, "bytes": size}
        except (ValueError, TypeError):
            pass

    reserve_b = budget.nonneg_gb_to_bytes(release_reserve_gb, "release_reserve_gb")
    usage, verdict = budget.measure_and_evaluate_budget(
        bucket=clean_bucket, endpoint_url=clean_ep, net_delta_bytes=size, reserve_bytes=reserve_b,
        account_id=account_id, api_token=api_token, soft_limit_gb=soft_limit_gb, hard_limit_gb=hard_limit_gb,
        runner=runner, api_fetcher=api_fetcher,
    )
    soft_b = budget.gb_to_bytes(soft_limit_gb)
    if verdict.status == budget.STATUS_BLOCKED or (usage.total_bytes + size) > soft_b:
        raise budget.AccountBudgetError(
            f"staging blocked by budget/release-reserve guard: account={budget.format_gb(usage.total_bytes)}, "
            f"file={budget.format_gb(size)}, reserve={budget.format_gb(reserve_b)}, "
            f"soft={budget.format_gb(soft_b)}, hard={budget.format_gb(verdict.hard_limit_bytes)}"
        )
    up = runner([
        "aws", "s3", "cp", str(source_path), f"s3://{clean_bucket}/{clean_key}",
        "--endpoint-url", clean_ep, "--no-progress", "--cache-control", "public, max-age=86400",
    ])
    if up.returncode != 0:
        raise budget.AccountBudgetError(f"failed to upload staging archive {clean_key}: {(up.stderr or up.stdout or '').strip()}")
    return {"status": _STATUS_PASS, "action": "uploaded", "key": clean_key, "bytes": size, "budget": budget.verdict_to_dict(verdict)}


def _build_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(description=__doc__, allow_abbrev=False)
    sub = p.add_subparsers(dest="cmd", required=True)
    w = sub.add_parser("wait-cache-window")
    w.add_argument("--tag", required=True)
    w.add_argument("--manifest-url", default=smoke.DEFAULT_MANIFEST_URL)
    w.add_argument("--safety-window-seconds", type=int, default=budget.DEFAULT_CACHE_SAFETY_WINDOW_SECONDS)
    w.add_argument("--timeout", type=float, default=15.0)
    s = sub.add_parser("stage-source")
    s.add_argument("--file", dest="source_path", type=Path, required=True)
    for req in ("--bucket", "--key", "--endpoint-url"):
        s.add_argument(req, required=True)
    s.add_argument("--account-id", default=None)
    s.add_argument("--soft-gb", type=float, default=budget.DEFAULT_SOFT_LIMIT_GB)
    s.add_argument("--hard-gb", type=float, default=budget.DEFAULT_HARD_LIMIT_GB)
    s.add_argument("--release-reserve-gb", type=float, default=budget.DEFAULT_RELEASE_RESERVE_GB)
    return p


def main(
    argv: Sequence[str] | None = None,
    *,
    runner: budget.Runner = budget._default_runner,
    api_fetcher: budget.ApiFetcher = budget._default_cf_api_fetcher,
    opener: smoke.UrlOpener | None = None,
    sleep_fn: SleepFn = time.sleep,
) -> int:
    args = _build_parser().parse_args(list(argv) if argv is not None else None)
    try:
        if args.cmd == "wait-cache-window":
            res = wait_cache_safety_window(
                tag=str(args.tag), manifest_url=str(args.manifest_url),
                safety_window_seconds=int(args.safety_window_seconds), timeout=float(args.timeout),
                opener=opener, sleep_fn=sleep_fn,
            )
            print(f"PASS: cache safety window satisfied for {res['tag']} (public={res['public_tag']}, waited={res['waited_seconds']}s)")
            return 0
        res = stage_source_archive(
            source_path=args.source_path, bucket=str(args.bucket), key=str(args.key),
            endpoint_url=str(args.endpoint_url), account_id=args.account_id,
            soft_limit_gb=float(args.soft_gb), hard_limit_gb=float(args.hard_gb),
            release_reserve_gb=float(args.release_reserve_gb), runner=runner, api_fetcher=api_fetcher,
        )
        print(f"PASS: staging archive {res['action']} ({res['key']}, {res['bytes']} B)")
        return 0
    except (budget.AccountBudgetError, ValueError) as exc:
        print(f"FAIL: R2 guard error: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
