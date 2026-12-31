"""Idempotently ensure Cloudflare R2 bucket CORS allows public GET/HEAD catalog reads."""

from __future__ import annotations

import argparse
import http.client
import json
import subprocess
import sys
import urllib.error
import urllib.parse
import urllib.request
from collections.abc import Callable, Mapping, Sequence
from typing import IO, TypedDict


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

PUBLIC_PROBE_USER_AGENT = "InferYard-CORS-Probe/1.0"

type ProbeHeaders = Mapping[str, str | Sequence[str]]
type Runner = Callable[[list[str]], subprocess.CompletedProcess[str]]
type HttpProbe = Callable[[str, str, dict[str, str]], tuple[int, ProbeHeaders]]


class _NoRedirectHandler(urllib.request.HTTPRedirectHandler):
    def redirect_request(
        self,
        req: urllib.request.Request,
        fp: IO[bytes],
        code: int,
        msg: str,
        headers: http.client.HTTPMessage,
        newurl: str,
    ) -> urllib.request.Request | None:
        _ = (req, fp, code, msg, headers, newurl)
        return None


def _default_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
    return subprocess.run(cmd, capture_output=True, text=True, check=False)


def _collect_header_map(items: Sequence[tuple[str, str]]) -> dict[str, list[str]]:
    grouped: dict[str, list[str]] = {}
    for key, value in items:
        grouped.setdefault(key.lower(), []).append(value)
    return grouped


def _default_http_probe(method: str, url: str, headers: dict[str, str]) -> tuple[int, dict[str, list[str]]]:
    req_headers = {"User-Agent": PUBLIC_PROBE_USER_AGENT, **headers}
    req = urllib.request.Request(url, headers=req_headers, method=method)
    opener = urllib.request.build_opener(_NoRedirectHandler())
    try:
        with opener.open(req, timeout=15) as resp:
            return int(resp.status), _collect_header_map(list(resp.headers.items()))
    except urllib.error.HTTPError as exc:
        code = int(exc.code)
        hdrs = _collect_header_map(list(exc.headers.items()))
        exc.close()
        return code, hdrs


def _header_values(headers: ProbeHeaders, target_key: str) -> list[str]:
    want = target_key.lower()
    values: list[str] = []
    for key, raw in headers.items():
        if key.lower() != want:
            continue
        if isinstance(raw, str):
            values.append(raw)
        else:
            values.extend(str(item) for item in raw)
    return values


def _csv_tokens(values: Sequence[str], *, case: str) -> set[str]:
    tokens: set[str] = set()
    for raw in values:
        for part in raw.split(","):
            stripped = part.strip()
            if stripped:
                tokens.add(stripped.upper() if case == "upper" else stripped.lower())
    return tokens


def _validate_acao(headers: ProbeHeaders, *, origin: str, request_origin: str, stage: str) -> tuple[bool, str]:
    vals = _header_values(headers, "access-control-allow-origin")
    if not vals:
        return False, f"{stage} missing Access-Control-Allow-Origin for {request_origin}"
    if len(vals) > 1 or "," in vals[0]:
        return False, f"{stage} returned duplicate Access-Control-Allow-Origin headers: {vals}"
    cleaned = vals[0].strip()
    if origin == "*":
        if cleaned != "*":
            return False, f"{stage} Access-Control-Allow-Origin is {cleaned!r}, expected '*'"
        return True, ""
    if cleaned not in ("*", request_origin):
        return False, f"{stage} Access-Control-Allow-Origin is {cleaned!r}, expected '*' or {request_origin!r}"
    return True, ""


def _safe_probe_url_label(raw: str) -> str:
    if not raw or any(ch.isspace() or ord(ch) < 32 or ord(ch) == 127 for ch in raw):
        return "<invalid-url>"
    try:
        parsed = urllib.parse.urlsplit(raw)
        hostname = parsed.hostname
    except ValueError:
        return "<invalid-url>"
    if not parsed.scheme or not hostname:
        return "<invalid-url>"
    host_port = parsed.netloc.rsplit("@", 1)[-1]
    return urllib.parse.urlunsplit((parsed.scheme.lower(), host_port, parsed.path, "", ""))


def _sanitize_probe_error(
    exc: BaseException,
    *,
    probe_url: str,
    safe_url: str,
    query: str,
    fragment: str,
) -> str:
    text = str(exc)
    if probe_url and probe_url != safe_url:
        text = text.replace(probe_url, safe_url)
    for sensitive in (query, fragment):
        if sensitive:
            text = text.replace(sensitive, "<redacted>")
    return f"{type(exc).__name__}: {text}" if text else type(exc).__name__


def verify_public_cors(
    probe_url: str,
    *,
    origin: str = "*",
    http_probe: HttpProbe = _default_http_probe,
) -> tuple[bool, str]:
    if any(ch.isspace() or ord(ch) < 32 or ord(ch) == 127 for ch in probe_url):
        return False, "public probe URL contains unsafe whitespace or control characters: <invalid-url>"
    try:
        parsed = urllib.parse.urlsplit(probe_url)
        hostname = parsed.hostname
    except ValueError:
        return False, "public probe URL is malformed: <invalid-url>"
    safe_url = _safe_probe_url_label(probe_url)
    if parsed.scheme.lower() != "https" or not hostname:
        return False, f"public probe URL must use https://: {safe_url}"
    if parsed.username is not None or parsed.password is not None:
        return False, f"public probe URL must not contain embedded credentials: {safe_url}"
    request_origin = "https://evolocal.ai" if origin == "*" else origin
    required_headers = {"accept", "cache-control", "if-none-match"}
    required_expose = {"etag", "last-modified", "content-length"}
    try:
        opt_status, opt_headers = http_probe(
            "OPTIONS",
            probe_url,
            {
                "User-Agent": PUBLIC_PROBE_USER_AGENT,
                "Origin": request_origin,
                "Access-Control-Request-Method": "GET",
                "Access-Control-Request-Headers": "Accept, Cache-Control, If-None-Match",
            },
        )
    except (OSError, http.client.HTTPException) as exc:
        err = _sanitize_probe_error(
            exc, probe_url=probe_url, safe_url=safe_url, query=parsed.query, fragment=parsed.fragment
        )
        return False, f"OPTIONS {safe_url} error: {err}"
    if opt_status not in (200, 204):
        return False, f"OPTIONS {safe_url} returned HTTP {opt_status}"
    opt_ok, opt_err = _validate_acao(opt_headers, origin=origin, request_origin=request_origin, stage="OPTIONS")
    if not opt_ok:
        return False, opt_err
    methods = _csv_tokens(_header_values(opt_headers, "access-control-allow-methods"), case="upper")
    if not {"GET", "HEAD"}.issubset(methods):
        return False, f"OPTIONS Access-Control-Allow-Methods missing GET/HEAD: {sorted(methods)}"
    allow_headers = _csv_tokens(_header_values(opt_headers, "access-control-allow-headers"), case="lower")
    if "*" not in allow_headers and not required_headers.issubset(allow_headers):
        return False, f"OPTIONS Access-Control-Allow-Headers missing required headers: {sorted(allow_headers)}"

    try:
        head_status, head_headers = http_probe(
            "HEAD",
            probe_url,
            {
                "User-Agent": PUBLIC_PROBE_USER_AGENT,
                "Origin": request_origin,
            },
        )
    except (OSError, http.client.HTTPException) as exc:
        err = _sanitize_probe_error(
            exc, probe_url=probe_url, safe_url=safe_url, query=parsed.query, fragment=parsed.fragment
        )
        return False, f"HEAD {safe_url} error: {err}"
    if not (200 <= head_status < 300):
        return False, f"HEAD {safe_url} returned HTTP {head_status}"
    head_ok, head_err = _validate_acao(head_headers, origin=origin, request_origin=request_origin, stage="HEAD")
    if not head_ok:
        return False, head_err
    expose_headers = _csv_tokens(_header_values(head_headers, "access-control-expose-headers"), case="lower")
    if "*" not in expose_headers and not required_expose.issubset(expose_headers):
        return False, f"HEAD Access-Control-Expose-Headers missing required headers: {sorted(expose_headers)}"
    return True, ""


def _normalize_probe_urls(public_probe_url: str | Sequence[str]) -> list[str]:
    if isinstance(public_probe_url, str):
        return [public_probe_url] if public_probe_url else []
    urls: list[str] = []
    for item in public_probe_url:
        if item not in urls:
            urls.append(item)
    return urls


def _verify_public_probe_urls(
    probe_urls: Sequence[str],
    *,
    origin: str,
    http_probe: HttpProbe,
) -> tuple[bool, list[str]]:
    failures: list[str] = []
    for url in probe_urls:
        ok, detail = verify_public_cors(url, origin=origin, http_probe=http_probe)
        if not ok:
            safe_url = _safe_probe_url_label(url)
            failures.append(detail if safe_url in detail else f"{safe_url}: {detail}")
    return not failures, failures


def _handle_access_denied(
    operation: str,
    returncode: int,
    *,
    origin: str,
    allow_access_denied: bool,
    public_probe_url: str | Sequence[str],
    http_probe: HttpProbe,
) -> int:
    probe_urls = _normalize_probe_urls(public_probe_url)
    if probe_urls:
        ok, failures = _verify_public_probe_urls(probe_urls, origin=origin, http_probe=http_probe)
        if ok:
            safe_labels = [_safe_probe_url_label(url) for url in probe_urls]
            print(
                f"R2 credentials lack {operation} permission, but live public CORS is verified at {', '.join(safe_labels)}."
            )
            return 0
        _error_manual_cors(
            f"R2 credentials lack {operation} permission and public CORS probe failed ({'; '.join(failures)})",
            origin,
        )
        return returncode or 1
    if allow_access_denied:
        _warn_manual_cors(f"R2 credentials lack {operation} permission", origin)
        return 0
    _error_manual_cors(f"R2 credentials lack {operation} permission", origin)
    return returncode or 1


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
    public_probe_url: str | Sequence[str] = "",
    runner: Runner = _default_runner,
    http_probe: HttpProbe = _default_http_probe,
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
        return _handle_access_denied(
            "GetBucketCors",
            res.returncode,
            origin=origin,
            allow_access_denied=allow_access_denied,
            public_probe_url=public_probe_url,
            http_probe=http_probe,
        )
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
        return _handle_access_denied(
            "PutBucketCors",
            put_res.returncode,
            origin=origin,
            allow_access_denied=allow_access_denied,
            public_probe_url=public_probe_url,
            http_probe=http_probe,
        )
    print(f"Failed to update R2 bucket CORS: {put_res.stderr.strip()}", file=sys.stderr)
    return put_res.returncode or 1


def main(
    argv: list[str] | None = None,
    *,
    runner: Runner | None = None,
    http_probe: HttpProbe | None = None,
) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--bucket", required=True)
    parser.add_argument("--endpoint-url", required=True)
    parser.add_argument("--origin", default="*")
    parser.add_argument("--dry-run", action="store_true")
    parser.add_argument("--allow-access-denied", action="store_true")
    parser.add_argument("--public-probe-url", action="append", default=[])
    args = parser.parse_args(argv)
    return ensure_r2_cors(
        args.bucket,
        args.endpoint_url,
        origin=args.origin,
        dry_run=args.dry_run,
        allow_access_denied=args.allow_access_denied,
        public_probe_url=args.public_probe_url,
        runner=runner if runner is not None else _default_runner,
        http_probe=http_probe if http_probe is not None else _default_http_probe,
    )


if __name__ == "__main__":
    raise SystemExit(main())
