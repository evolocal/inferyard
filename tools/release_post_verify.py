#!/usr/bin/env python3
"""Unified post-release R2 CDN convergence, checksum, CORS, fallback, and engine verifier."""

from __future__ import annotations

import argparse
import hashlib
import json
import re
import sys
import time
from collections.abc import Callable, Sequence
from pathlib import Path
from urllib import error as url_error, parse as url_parse, request as url_request

_TOOLS_DIR = str(Path(__file__).resolve().parent)
if _TOOLS_DIR not in sys.path:
    sys.path.insert(0, _TOOLS_DIR)

from ensure_r2_cors import HttpProbe, _default_http_probe, verify_public_cors
from release_r2_smoke import (
    DEFAULT_ENGINES_MANIFEST_URL,
    DEFAULT_FALLBACK_URL,
    DEFAULT_MANIFEST_URL,
    JsonData,
    STATUS_PASS,
    UrlOpener,
    derive_update_base,
    is_safe_url,
    run_smoke,
)

_TAG_RE = re.compile(r"^v(?:0|[1-9][0-9]*)(?:\.(?:0|[1-9][0-9]*)){2}$")
_SHA256_RE = re.compile(r"^[0-9a-f]{64}$")
_LOCAL_HOSTS = frozenset({"127.0.0.1", "localhost", "::1"})
_USER_AGENT = "inferyard-post-release-verify/1.0"

type SleepFn = Callable[[float], None]


def _fetch_bytes(
    url: str,
    *,
    timeout: float,
    opener: UrlOpener | None,
) -> tuple[int | None, bytes, str]:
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


def _verify_checksums_digest(
    checksums_url: str,
    expected_sha256: str,
    *,
    timeout: float,
    opener: UrlOpener | None,
) -> tuple[bool, bool, str, str]:
    status, body, err = _fetch_bytes(checksums_url, timeout=timeout, opener=opener)
    if status != 200 or not body:
        detail = err or (f"HTTP {status}" if status is not None else "empty body")
        return False, False, "", f"failed to fetch public SHA256SUMS ({checksums_url}): {detail}"
    actual = hashlib.sha256(body).hexdigest()
    if actual != expected_sha256:
        return (
            False,
            True,
            actual,
            f"public SHA256SUMS digest mismatch ({checksums_url}): expected={expected_sha256} actual={actual}",
        )
    return True, False, actual, ""


def verify_post_release(
    *,
    tag: str,
    manifest_url: str = DEFAULT_MANIFEST_URL,
    fallback_url: str = DEFAULT_FALLBACK_URL,
    engines_manifest_url: str = DEFAULT_ENGINES_MANIFEST_URL,
    expected_checksums_sha256: str | None = None,
    attempts: int = 12,
    interval: float = 30.0,
    timeout: float = 15.0,
    opener: UrlOpener | None = None,
    http_probe: HttpProbe = _default_http_probe,
    sleep_fn: SleepFn = time.sleep,
) -> dict[str, JsonData]:
    clean_tag = tag.strip()
    if _TAG_RE.fullmatch(clean_tag) is None:
        raise ValueError(f"invalid release tag (expected vX.Y.Z): {tag!r}")
    want_checksum: str | None = None
    if expected_checksums_sha256 is not None:
        cleaned_sha = expected_checksums_sha256.strip()
        if _SHA256_RE.fullmatch(cleaned_sha) is None:
            raise ValueError(
                f"invalid expected_checksums_sha256 (expected 64 lowercase hex chars): {expected_checksums_sha256!r}"
            )
        want_checksum = cleaned_sha
    if attempts < 1:
        raise ValueError(f"attempts must be >= 1 (got {attempts})")
    if interval < 0:
        raise ValueError(f"interval must be >= 0 (got {interval})")
    if timeout <= 0:
        raise ValueError(f"timeout must be > 0 (got {timeout})")
    for label, url in (
        ("manifest_url", manifest_url),
        ("fallback_url", fallback_url),
        ("engines_manifest_url", engines_manifest_url),
    ):
        if not is_safe_url(url):
            raise ValueError(f"unsafe {label}: {url!r}")

    update_base = derive_update_base(manifest_url)
    checksums_url = f"{update_base}/releases/{clean_tag}/SHA256SUMS"
    cors_targets = (manifest_url, checksums_url)

    errors: list[str] = []
    release_smoke: dict[str, JsonData] = {}
    engines_smoke: dict[str, JsonData] = {}
    cors_results: dict[str, JsonData] = {}
    checksums_verified = want_checksum is None
    actual_checksum = ""
    attempts_used = 0
    converged = False

    for attempt in range(1, attempts + 1):
        attempts_used = attempt
        attempt_errors: list[str] = []
        if want_checksum is not None:
            ok_sha, hard_fail, actual_checksum, sha_err = _verify_checksums_digest(
                checksums_url, want_checksum, timeout=timeout, opener=opener
            )
            checksums_verified = ok_sha
            if hard_fail:
                errors.append(sha_err)
                break
            if not ok_sha:
                attempt_errors.append(sha_err)

        release_smoke = run_smoke(
            manifest_url=manifest_url,
            fallback_url=fallback_url,
            check_fallback_urls=True,
            check_engines=False,
            timeout=timeout,
            opener=opener,
        )
        observed_ver = str(release_smoke.get("version") or "")
        observed_tag = f"v{observed_ver}" if observed_ver else ""
        if observed_tag != clean_tag:
            attempt_errors.append(
                f"R2 latest.json tag mismatch: expected={clean_tag!r} actual={observed_tag!r}"
            )
        if release_smoke.get("status") != STATUS_PASS:
            raw_errs = release_smoke.get("errors")
            if isinstance(raw_errs, list):
                attempt_errors.extend(str(item) for item in raw_errs)
            else:
                attempt_errors.append("R2 release smoke failed")

        if not attempt_errors:
            converged = True
            break
        if attempt < attempts:
            print(
                f"[attempt {attempt}/{attempts}] waiting for R2/CDN convergence for {clean_tag}: "
                + "; ".join(attempt_errors),
                flush=True,
            )
            if interval > 0:
                sleep_fn(interval)
        else:
            errors.extend(attempt_errors)

    if converged:
        for url in cors_targets:
            ok, err = verify_public_cors(url, http_probe=http_probe)
            cors_results[url] = {"ok": ok, "error": err}
            if not ok:
                errors.append(f"public CORS check failed ({url}): {err}")

        engines_smoke = run_smoke(
            engines_only=True,
            engines_manifest_url=engines_manifest_url,
            timeout=timeout,
            opener=opener,
        )
        if engines_smoke.get("status") != STATUS_PASS:
            raw_eng_errs = engines_smoke.get("errors")
            if isinstance(raw_eng_errs, list):
                errors.extend(str(item) for item in raw_eng_errs)
            else:
                errors.append("R2 engine mirror smoke failed")

    return {
        "status": STATUS_PASS if not errors else "FAIL",
        "tag": clean_tag,
        "attempts": attempts_used,
        "converged": converged,
        "checksums_sha256_expected": want_checksum or "",
        "checksums_sha256_actual": actual_checksum,
        "checksums_sha256_verified": checksums_verified,
        "cors": cors_results,
        "release_smoke": release_smoke,
        "engines_smoke": engines_smoke,
        "errors": errors,
    }


def main(
    argv: Sequence[str] | None = None,
    *,
    opener: UrlOpener | None = None,
    http_probe: HttpProbe = _default_http_probe,
    sleep_fn: SleepFn = time.sleep,
) -> int:
    parser = argparse.ArgumentParser(description=__doc__, allow_abbrev=False)
    parser.add_argument("--tag", required=True)
    parser.add_argument("--manifest-url", default=DEFAULT_MANIFEST_URL)
    parser.add_argument("--fallback-url", default=DEFAULT_FALLBACK_URL)
    parser.add_argument("--engines-manifest-url", default=DEFAULT_ENGINES_MANIFEST_URL)
    parser.add_argument("--expected-checksums-sha256", default=None)
    parser.add_argument("--attempts", type=int, default=12)
    parser.add_argument("--interval", type=float, default=30.0)
    parser.add_argument("--timeout", type=float, default=15.0)
    parser.add_argument("--summary-json", type=Path, default=None)
    args = parser.parse_args(list(argv) if argv is not None else None)
    try:
        summary = verify_post_release(
            tag=str(args.tag),
            manifest_url=str(args.manifest_url),
            fallback_url=str(args.fallback_url),
            engines_manifest_url=str(args.engines_manifest_url),
            expected_checksums_sha256=args.expected_checksums_sha256,
            attempts=int(args.attempts),
            interval=float(args.interval),
            timeout=float(args.timeout),
            opener=opener,
            http_probe=http_probe,
            sleep_fn=sleep_fn,
        )
    except ValueError as exc:
        print(f"FAIL: post-release verification invalid input: {exc}", file=sys.stderr)
        return 1

    if args.summary_json is not None:
        args.summary_json.parent.mkdir(parents=True, exist_ok=True)
        args.summary_json.write_text(json.dumps(summary, indent=2) + "\n", encoding="utf-8")

    if summary["status"] == STATUS_PASS:
        print(
            f"PASS: post-release verification {summary['tag']} "
            f"(attempts={summary['attempts']}, checksums_verified={summary['checksums_sha256_verified']})"
        )
        return 0

    raw_errors = summary["errors"]
    err_lines = [f"  - {item}" for item in raw_errors] if isinstance(raw_errors, list) else []
    print(
        f"FAIL: post-release verification {summary['tag']} ({len(err_lines)} error(s)):\n"
        + "\n".join(err_lines),
        file=sys.stderr,
    )
    return 1


if __name__ == "__main__":
    raise SystemExit(main())
