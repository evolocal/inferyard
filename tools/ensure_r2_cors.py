"""Idempotently ensure Cloudflare R2 bucket CORS allows public GET/HEAD catalog reads."""

from __future__ import annotations

import argparse
import json
import subprocess
import sys
from collections.abc import Callable
from typing import TypedDict


class CorsRule(TypedDict, total=False):
    ID: str
    AllowedOrigins: list[str]
    AllowedMethods: list[str]
    AllowedHeaders: list[str]
    ExposeHeaders: list[str]
    MaxAgeSeconds: int


PUBLIC_CATALOG_CORS_RULE: CorsRule = {
    "AllowedOrigins": ["*"],
    "AllowedMethods": ["GET", "HEAD"],
    "AllowedHeaders": ["Accept", "Cache-Control", "If-None-Match"],
    "ExposeHeaders": ["ETag", "Last-Modified", "Content-Length"],
    "MaxAgeSeconds": 3600,
}

type Runner = Callable[[list[str]], subprocess.CompletedProcess[str]]


def _default_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
    return subprocess.run(cmd, capture_output=True, text=True, check=False)


def _is_access_denied(stderr: str) -> bool:
    lowered = stderr.lower()
    return "accessdenied" in lowered or "access denied" in lowered or "(403)" in lowered


def _rule_covers_public_read(rule: CorsRule, origin: str) -> bool:
    origins = rule.get("AllowedOrigins")
    methods = rule.get("AllowedMethods")
    if not isinstance(origins, list) or not isinstance(methods, list):
        return False
    origin_ok = "*" in origins or origin in origins
    upper_methods = {str(m).upper() for m in methods}
    return origin_ok and {"GET", "HEAD"}.issubset(upper_methods)


def merge_public_read_cors(
    existing_rules: list[CorsRule],
    *,
    origin: str = "*",
) -> tuple[list[CorsRule], bool]:
    if any(_rule_covers_public_read(rule, origin) for rule in existing_rules):
        return list(existing_rules), False
    rule: CorsRule = {**PUBLIC_CATALOG_CORS_RULE, "AllowedOrigins": [origin]}
    return [*existing_rules, rule], True


def _error_manual_cors(reason: str, origin: str) -> None:
    policy = [{**PUBLIC_CATALOG_CORS_RULE, "AllowedOrigins": [origin]}]
    print(
        f"::error::R2 CORS check/update failed ({reason}). "
        f"Grant bucket CORS permissions or configure bucket CORS in Cloudflare Dashboard with: {json.dumps(policy)}",
        file=sys.stderr,
    )


def _warn_manual_cors(reason: str, origin: str) -> None:
    policy = [{**PUBLIC_CATALOG_CORS_RULE, "AllowedOrigins": [origin]}]
    print(f"::warning::{reason}. Configure bucket CORS manually with: {json.dumps(policy)}", file=sys.stderr)


def ensure_r2_cors(
    bucket: str,
    endpoint_url: str,
    *,
    origin: str = "*",
    dry_run: bool = False,
    allow_access_denied: bool = False,
    runner: Runner = _default_runner,
) -> int:
    get_cmd = [
        "aws", "s3api", "get-bucket-cors",
        "--bucket", bucket, "--endpoint-url", endpoint_url,
    ]
    res = runner(get_cmd)
    if res.returncode == 0:
        payload = json.loads(res.stdout or "{}")
        raw_rules = payload.get("CORSRules", [])
        existing = [r for r in raw_rules if isinstance(r, dict)]
    elif "NoSuchCORSConfiguration" in res.stderr:
        existing = []
    elif _is_access_denied(res.stderr):
        if allow_access_denied:
            _warn_manual_cors("R2 credentials lack GetBucketCors permission", origin)
            return 0
        _error_manual_cors("R2 credentials lack GetBucketCors permission", origin)
        return res.returncode or 1
    else:
        print(f"Failed to read R2 bucket CORS: {res.stderr.strip()}", file=sys.stderr)
        return res.returncode or 1

    merged, changed = merge_public_read_cors(existing, origin=origin)
    if not changed:
        print("R2 bucket CORS already allows public GET/HEAD catalog reads; no change needed.")
        return 0

    cors_doc = json.dumps({"CORSRules": merged})
    if dry_run:
        print(f"Would apply R2 bucket CORS: {cors_doc}")
        return 0

    put_cmd = [
        "aws", "s3api", "put-bucket-cors",
        "--bucket", bucket, "--endpoint-url", endpoint_url,
        "--cors-configuration", cors_doc,
    ]
    put_res = runner(put_cmd)
    if put_res.returncode == 0:
        print("Updated R2 bucket CORS to allow public GET/HEAD catalog reads.")
        return 0
    if _is_access_denied(put_res.stderr):
        if allow_access_denied:
            _warn_manual_cors("R2 credentials lack PutBucketCors permission", origin)
            return 0
        _error_manual_cors("R2 credentials lack PutBucketCors permission", origin)
        return put_res.returncode or 1
    print(f"Failed to update R2 bucket CORS: {put_res.stderr.strip()}", file=sys.stderr)
    return put_res.returncode or 1


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--bucket", required=True)
    parser.add_argument("--endpoint-url", required=True)
    parser.add_argument("--origin", default="*")
    parser.add_argument("--dry-run", action="store_true")
    parser.add_argument("--allow-access-denied", action="store_true")
    args = parser.parse_args(argv)
    return ensure_r2_cors(
        args.bucket,
        args.endpoint_url,
        origin=args.origin,
        dry_run=args.dry_run,
        allow_access_denied=args.allow_access_denied,
    )


if __name__ == "__main__":
    raise SystemExit(main())
