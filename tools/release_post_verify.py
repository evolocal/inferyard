#!/usr/bin/env python3
"""Fast post-release public verification for updates.evolocal.ai and GitHub fallback URLs."""

from __future__ import annotations

import argparse
from collections.abc import Callable
from concurrent.futures import ThreadPoolExecutor
import hashlib
import http.client
import json
import re
import sys
import time
from pathlib import Path
from types import TracebackType
from typing import IO, Protocol
from urllib import error as url_error, parse as url_parse, request as url_request

DEFAULT_MANIFEST_URL = "https://updates.evolocal.ai/latest.json"
DEFAULT_INSTALL_SH_URL = "https://updates.evolocal.ai/install.sh"
DEFAULT_INSTALL_PS1_URL = "https://updates.evolocal.ai/install.ps1"
DEFAULT_ORIGIN = "https://evolocal.ai"
_USER_AGENT = "inferyard-post-verify/2.0"
_LOCAL_HOSTS = frozenset({"127.0.0.1", "localhost", "::1"})
_TAG_RE = re.compile(r"^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$")
_SHA256_RE = re.compile(r"^[0-9a-f]{64}$")
_CHECKSUM_LINE_RE = re.compile(r"^([0-9a-fA-F]{64})\s+\*?(.+)$")
_CONTENT_RANGE_TOTAL_RE = re.compile(r"^bytes\s+\d+-\d+/(\d+)$", re.IGNORECASE)

type JsonData = str | int | float | bool | None | list[JsonData] | dict[str, JsonData]


class _Headers(Protocol):
    def items(self) -> list[tuple[str, str]]: ...


class _Response(Protocol):
    status: int
    headers: _Headers
    def read(self) -> bytes: ...
    def __enter__(self) -> _Response: ...
    def __exit__(
        self,
        exc_type: type[BaseException] | None,
        exc: BaseException | None,
        tb: TracebackType | None,
    ) -> bool | None: ...


class UrlOpener(Protocol):
    def __call__(self, req: url_request.Request, *, timeout: float = ...) -> _Response: ...


type SleepFn = Callable[[float], None]


class _HeadRedirectHandler(url_request.HTTPRedirectHandler):
    """Preserve HEAD across 3xx redirects on Python 3.12 (fixed in 3.13+)."""

    def redirect_request(
        self,
        req: url_request.Request,
        fp: IO[bytes],
        code: int,
        msg: str,
        headers: _Headers,
        newurl: str,
    ) -> url_request.Request | None:
        redirected = super().redirect_request(req, fp, code, msg, headers, newurl)
        if redirected is not None and req.get_method() == "HEAD":
            redirected.method = "HEAD"
        return redirected


def _collect_headers(raw_headers: _Headers | None) -> dict[str, list[str]]:
    out: dict[str, list[str]] = {}
    if raw_headers is None:
        return out
    for key, val in raw_headers.items():
        out.setdefault(key.lower(), []).append(val)
    return out


def _open(req: url_request.Request, *, timeout: float, opener: UrlOpener | None) -> _Response:
    if opener is not None:
        return opener(req, timeout=timeout)
    host = (url_parse.urlsplit(req.full_url).hostname or "").lower()
    handlers: list[url_request.BaseHandler] = [_HeadRedirectHandler()]
    if host in _LOCAL_HOSTS:
        handlers.append(url_request.ProxyHandler({}))
    return url_request.build_opener(*handlers).open(req, timeout=timeout)


def _request(
    url: str, *, method: str = "GET", headers: dict[str, str] | None = None,
    timeout: float = 15.0, opener: UrlOpener | None = None,
) -> tuple[int | None, dict[str, list[str]], bytes, str]:
    req_headers = {"User-Agent": _USER_AGENT, **(headers or {})}
    req = url_request.Request(url, method=method, headers=req_headers)
    try:
        with _open(req, timeout=timeout, opener=opener) as resp:
            hdrs = _collect_headers(resp.headers)
            body = b"" if method == "HEAD" else resp.read()
            return int(resp.status), hdrs, body, ""
    except url_error.HTTPError as exc:
        code = int(exc.code)
        hdrs = _collect_headers(exc.headers)
        exc.close()
        return code, hdrs, b"", f"HTTP {code}"
    except (url_error.URLError, http.client.HTTPException, TimeoutError, OSError) as exc:
        detail = str(exc.reason) if isinstance(exc, url_error.URLError) else str(exc)
        return None, {}, b"", f"network error: {detail}"


def _base_url(manifest_url: str) -> str:
    parsed = url_parse.urlsplit(manifest_url)
    parent = parsed.path.rsplit("/", 1)[0] if "/" in parsed.path else ""
    return url_parse.urlunsplit((parsed.scheme, parsed.netloc, parent, "", "")).rstrip("/")


def _is_safe_url(url: str) -> bool:
    parsed = url_parse.urlsplit(url)
    host = (parsed.hostname or "").lower()
    return bool(host) and (parsed.scheme == "https" or (parsed.scheme == "http" and host in _LOCAL_HOSTS))


def _cors_origin_value(headers: dict[str, list[str]], origin: str) -> str | None:
    values = [v.strip() for v in headers.get("access-control-allow-origin", []) if v.strip()]
    if len(values) != 1:
        return None
    return values[0] if values[0] in ("*", origin) else None


def _parse_checksums(text: str) -> dict[str, str]:
    entries: dict[str, str] = {}
    for line in text.splitlines():
        stripped = line.strip()
        if not stripped:
            continue
        match = _CHECKSUM_LINE_RE.fullmatch(stripped)
        if match is None:
            raise ValueError(f"malformed SHA256SUMS line: {line!r}")
        name = match.group(2).strip()
        if name in entries:
            raise ValueError(f"duplicate SHA256SUMS entry: {name!r}")
        entries[name] = match.group(1).lower()
    if not entries:
        raise ValueError("SHA256SUMS contains no entries")
    return entries


def _is_retryable(status: int | None) -> bool:
    return status is None or status == 429 or status >= 500


def _check_head(
    url: str, *, expected_size: int | None, timeout: float, opener: UrlOpener | None,
    sleep_fn: SleepFn = time.sleep, retries: int = 3,
) -> str | None:
    if not _is_safe_url(url):
        return f"unsafe asset URL: {url!r}"
    last_err = ""
    for attempt in range(1, retries + 1):
        status, hdrs, _, err = _request(url, method="HEAD", timeout=timeout, opener=opener)
        if status in (405, 501):
            r_status, r_hdrs, _, r_err = _request(
                url, method="GET", headers={"Range": "bytes=0-0"}, timeout=timeout, opener=opener
            )
            if r_status == 206:
                cr = (r_hdrs.get("content-range") or [""])[-1].strip()
                m = _CONTENT_RANGE_TOTAL_RE.fullmatch(cr)
                if m is None:
                    return f"GET Range {url} missing Content-Range total ({cr!r})"
                actual_size = int(m.group(1))
                if expected_size is not None and actual_size != expected_size:
                    return f"GET Range {url} size {actual_size} != expected {expected_size}"
                return None if actual_size > 0 else f"GET Range {url} returned empty asset"
            status, hdrs, err = r_status, r_hdrs, r_err
        if status == 200:
            raw_len = (hdrs.get("content-length") or [""])[-1].strip()
            if not raw_len.isdigit():
                if expected_size is not None:
                    return f"HEAD {url} missing valid Content-Length (expected {expected_size})"
                return None
            actual_size = int(raw_len)
            if expected_size is not None and actual_size != expected_size:
                return f"HEAD {url} Content-Length {actual_size} != expected {expected_size}"
            if expected_size is None and actual_size <= 0:
                return f"HEAD {url} returned empty Content-Length"
            return None
        last_err = f"HEAD {url} failed ({err or f'HTTP {status}'})"
        if attempt < retries and _is_retryable(status):
            sleep_fn(min(2.0 * attempt, 5.0))
            continue
        break
    return last_err


def verify_public_release(
    *,
    tag: str,
    expected_checksums_sha256: str = "",
    manifest_url: str = DEFAULT_MANIFEST_URL,
    install_sh_url: str = DEFAULT_INSTALL_SH_URL,
    install_ps1_url: str = DEFAULT_INSTALL_PS1_URL,
    origin: str = DEFAULT_ORIGIN,
    attempts: int = 24,
    interval_seconds: float = 15.0,
    timeout: float = 15.0,
    check_fallback_urls: bool = True,
    summary_json: Path | None = None,
    opener: UrlOpener | None = None,
    sleep_fn: SleepFn = time.sleep,
) -> dict[str, JsonData]:
    """Wait for latest.json convergence, verify CORS, SHA256SUMS, and concurrent HEAD checks."""
    clean_tag = tag.strip()
    if _TAG_RE.fullmatch(clean_tag) is None:
        raise ValueError(f"expected tag vX.Y.Z (got {tag!r})")
    want_sha = expected_checksums_sha256.strip().lower()
    if want_sha and _SHA256_RE.fullmatch(want_sha) is None:
        raise ValueError(f"invalid expected_checksums_sha256: {expected_checksums_sha256!r}")
    if attempts < 1:
        raise ValueError(f"attempts must be >= 1 (got {attempts})")

    base = _base_url(manifest_url)
    checksums_url = f"{base}/releases/{clean_tag}/SHA256SUMS"
    last_error = ""
    manifest_doc: dict[str, JsonData] | None = None
    checksums_sha = ""
    checksums_entries: dict[str, str] = {}
    cors_acao = ""

    for attempt in range(1, attempts + 1):
        status, hdrs, body, err = _request(
            manifest_url, method="GET", headers={"Origin": origin}, timeout=timeout, opener=opener
        )
        if status != 200:
            last_error = f"GET {manifest_url} failed ({err or f'HTTP {status}'})"
        else:
            try:
                parsed: JsonData = json.loads(body.decode("utf-8"))
            except (UnicodeDecodeError, json.JSONDecodeError) as exc:
                parsed = None
                last_error = f"invalid latest.json JSON: {exc}"
            if isinstance(parsed, dict):
                got_tag = parsed.get("tag_name")
                acao = _cors_origin_value(hdrs, origin)
                if got_tag != clean_tag:
                    last_error = f"latest.json tag_name={got_tag!r}, waiting for {clean_tag!r}"
                elif parsed.get("draft") is not False or parsed.get("prerelease") is not False:
                    last_error = "latest.json must have draft=false and prerelease=false"
                elif acao is None:
                    last_error = f"latest.json missing single CORS Access-Control-Allow-Origin for {origin} (got {hdrs.get('access-control-allow-origin')!r})"
                else:
                    cs_status, _, cs_body, cs_err = _request(checksums_url, method="GET", timeout=timeout, opener=opener)
                    if cs_status != 200:
                        last_error = f"GET {checksums_url} failed ({cs_err or f'HTTP {cs_status}'})"
                    else:
                        actual_sha = hashlib.sha256(cs_body).hexdigest()
                        if want_sha and actual_sha != want_sha:
                            raise RuntimeError(
                                f"SHA256SUMS digest mismatch for {clean_tag}: expected {want_sha}, got {actual_sha}"
                            )
                        try:
                            checksums_entries = _parse_checksums(cs_body.decode("utf-8"))
                        except (UnicodeDecodeError, ValueError) as exc:
                            last_error = f"invalid SHA256SUMS payload: {exc}"
                        else:
                            checksums_sha = actual_sha
                            cors_acao = acao
                            manifest_doc = parsed
                            break

        if attempt < attempts:
            print(f"[attempt {attempt}/{attempts}] {last_error}; retrying in {interval_seconds:.0f}s...", flush=True)
            sleep_fn(interval_seconds)

    if manifest_doc is None:
        raise RuntimeError(f"public release verification timed out after {attempts} attempts: {last_error}")

    opt_ok = False
    opt_detail = ""
    for opt_try in range(1, 4):
        opt_status, opt_hdrs, _, opt_err = _request(
            manifest_url,
            method="OPTIONS",
            headers={"Origin": origin, "Access-Control-Request-Method": "GET"},
            timeout=timeout,
            opener=opener,
        )
        if opt_status in (200, 204) and _cors_origin_value(opt_hdrs, origin) is not None:
            opt_ok = True
            break
        opt_detail = f"status={opt_status} acao={opt_hdrs.get('access-control-allow-origin')!r} {opt_err}"
        if opt_try < 3 and _is_retryable(opt_status):
            sleep_fn(2.0 * opt_try)
            continue
        break
    if not opt_ok:
        raise RuntimeError(f"OPTIONS CORS preflight failed for {manifest_url}: {opt_detail}")

    assets = manifest_doc.get("assets")
    if not isinstance(assets, list) or not assets:
        raise RuntimeError("latest.json contains no assets")
    seen_names: set[str] = set()
    for item in assets:
        if not isinstance(item, dict) or not isinstance(item.get("name"), str) or not item["name"].strip():
            raise RuntimeError("latest.json contains malformed asset entry")
        if item["name"] in seen_names:
            raise RuntimeError(f"duplicate asset in latest.json: {item['name']!r}")
        seen_names.add(item["name"])
    if "SHA256SUMS" not in seen_names:
        raise RuntimeError("latest.json is missing SHA256SUMS asset entry")
    non_sums = seen_names - {"SHA256SUMS"}
    if set(checksums_entries) != non_sums:
        raise RuntimeError(f"SHA256SUMS entries {sorted(checksums_entries)} != latest.json assets {sorted(non_sums)}")

    checks: list[tuple[str, int | None]] = []
    fallback_count = 0
    for item in assets:
        if not isinstance(item, dict):
            continue
        url = str(item.get("browser_download_url") or "").strip()
        raw_sz = item.get("size")
        size = raw_sz if isinstance(raw_sz, int) and not isinstance(raw_sz, bool) and raw_sz > 0 else None
        if not url:
            raise RuntimeError(f"asset {item.get('name')!r} missing browser_download_url")
        checks.append((url, size))
        if check_fallback_urls:
            fb = str(item.get("fallback_download_url") or "").strip()
            if fb and fb != url:
                checks.append((fb, size))
                fallback_count += 1
    checks.append((install_sh_url, None))
    checks.append((install_ps1_url, None))

    errors: list[str] = []
    with ThreadPoolExecutor(max_workers=8) as pool:
        futures = [
            pool.submit(_check_head, url, expected_size=sz, timeout=timeout, opener=opener, sleep_fn=sleep_fn)
            for url, sz in checks
        ]
        for fut in futures:
            if (err := fut.result()) is not None:
                errors.append(err)
    if errors:
        raise RuntimeError("public asset HEAD checks failed:\n- " + "\n- ".join(errors))

    summary: dict[str, JsonData] = {
        "status": "PASS",
        "tag": clean_tag,
        "manifest_url": manifest_url,
        "cors_allow_origin": cors_acao,
        "checksums_sha256": checksums_sha,
        "checked_assets": len(assets),
        "checked_fallbacks": fallback_count,
        "checked_installers": 2,
    }
    if summary_json is not None:
        summary_json.parent.mkdir(parents=True, exist_ok=True)
        summary_json.write_text(json.dumps(summary, indent=2) + "\n", encoding="utf-8")
    print(f"Post-release verification PASSED for {clean_tag}: {len(assets)} R2 assets, {fallback_count} GitHub fallbacks, 2 installers, CORS={cors_acao}")
    return summary


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--tag", required=True, help="Expected release tag, e.g. v0.0.82")
    parser.add_argument("--expected-checksums-sha256", default="", help="Optional 64-hex SHA-256 of SHA256SUMS")
    parser.add_argument("--manifest-url", default=DEFAULT_MANIFEST_URL)
    parser.add_argument("--install-sh-url", default=DEFAULT_INSTALL_SH_URL)
    parser.add_argument("--install-ps1-url", default=DEFAULT_INSTALL_PS1_URL)
    parser.add_argument("--attempts", type=int, default=24)
    parser.add_argument("--interval-seconds", type=float, default=15.0)
    parser.add_argument("--timeout", type=float, default=15.0)
    parser.add_argument("--skip-fallback-urls", action="store_true")
    parser.add_argument("--summary-json", type=Path, default=None)
    args = parser.parse_args(argv)
    try:
        verify_public_release(
            tag=args.tag,
            expected_checksums_sha256=args.expected_checksums_sha256,
            manifest_url=args.manifest_url,
            install_sh_url=args.install_sh_url,
            install_ps1_url=args.install_ps1_url,
            attempts=args.attempts,
            interval_seconds=args.interval_seconds,
            timeout=args.timeout,
            check_fallback_urls=not args.skip_fallback_urls,
            summary_json=args.summary_json,
        )
    except (ValueError, RuntimeError) as exc:
        print(f"ERROR: {exc}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
