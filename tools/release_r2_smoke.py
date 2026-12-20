#!/usr/bin/env python3
"""End-to-end smoke verifier for published InferYard R2 release artifacts."""

from __future__ import annotations

import argparse
import json
import os
import re
import sys
import time
from collections.abc import Sequence
from dataclasses import dataclass
from pathlib import Path
from types import TracebackType
from typing import Protocol, TypedDict
from urllib import error as url_error, parse as url_parse, request as url_request

DEFAULT_MANIFEST_URL = "https://updates.evolocal.ai/latest.json"
DEFAULT_FALLBACK_URL = "https://api.github.com/repos/evolocal/inferyard/releases/latest"
MANIFEST_URL_ENV = "INFERYARD_RELEASE_MANIFEST_URL"
EXIT_PASS, EXIT_FAIL, EXIT_SKIPPED_OFFLINE = 0, 1, 76
STATUS_PASS, STATUS_FAIL, STATUS_SKIPPED_OFFLINE = "PASS", "FAIL", "SKIPPED_OFFLINE"
_TAG_RE = re.compile(r"^v(\d+\.\d+\.\d+)$")
_SHA256_LINE_RE = re.compile(r"^([0-9a-fA-F]{64})[ \t]+\*?(.+)$")
_UNSAFE_URL_RE = re.compile(r"[\s\x00-\x1f\x7f]")
_LOCAL_HOSTS = frozenset({"127.0.0.1", "localhost", "::1"})
_USER_AGENT = "inferyard-release-r2-smoke"

type JsonData = str | int | float | bool | None | list[JsonData] | dict[str, JsonData]
type AssetUrls = tuple[str, str | None]


class _Headers(Protocol):
    def get(self, name: str, failobj: str | None = None) -> str | None: ...


class _HttpResponse(Protocol):
    status: int
    headers: _Headers
    def read(self, amt: int | None = None) -> bytes: ...
    def __enter__(self) -> _HttpResponse: ...
    def __exit__(self, exc_type: type[BaseException] | None, exc: BaseException | None, tb: TracebackType | None) -> bool | None: ...


class UrlOpener(Protocol):
    def __call__(self, req: url_request.Request, *, timeout: float = ...) -> _HttpResponse: ...


class _OfflineSkip(Exception): ...

@dataclass(frozen=True)
class _HttpResult:
    status: int | None
    body: bytes
    content_length: int | None
    error: str

class SmokeSummary(TypedDict):
    status: str
    version: str
    checked_assets: list[str]
    missing_assets: list[str]
    unreachable_assets: list[str]
    fallback_checked: bool
    elapsed_seconds: float
    errors: list[str]


def is_safe_url(raw: str) -> bool:
    if not raw or _UNSAFE_URL_RE.search(raw):
        return False
    p = url_parse.urlsplit(raw)
    if not p.hostname or p.username is not None or p.password is not None:
        return False
    return p.scheme.lower() == "https" or (p.scheme.lower() == "http" and p.hostname.lower() in _LOCAL_HOSTS)


def required_binary_assets(version: str) -> tuple[str, ...]:
    targets = ("darwin-arm64", "darwin-amd64", "linux-amd64", "linux-arm64", "windows-amd64.exe")
    studio = (f"inferyard-studio-v{version}-darwin-arm64.dmg", f"inferyard-studio-v{version}-windows-amd64.exe", f"inferyard-studio-v{version}-linux-amd64.tar.gz")
    return (*studio, *(f"inferyard-v{version}-{t}" for t in targets), *(f"inferyardd-v{version}-{t}" for t in targets))


def derive_update_base(manifest_url: str) -> str:
    p = url_parse.urlsplit(manifest_url)
    parent = p.path.rsplit("/", 1)[0] if "/" in p.path else ""
    return url_parse.urlunsplit((p.scheme, p.netloc, parent, "", "")).rstrip("/")


def _http_request(
    url: str, method: str, timeout: float, headers: dict[str, str],
    *, read_limit: int | None = None, allow_offline: bool = False, label: str = "", opener: UrlOpener | None = None,
) -> _HttpResult:
    req = url_request.Request(url, method=method, headers=headers)
    try:
        host = (url_parse.urlsplit(req.full_url).hostname or "").lower()
        stream = opener(req, timeout=timeout) if opener is not None else (
            url_request.build_opener(url_request.ProxyHandler({})).open(req, timeout=timeout)
            if host in _LOCAL_HOSTS else url_request.urlopen(req, timeout=timeout)
        )
        with stream as resp:
            raw_len = resp.headers.get("Content-Length")
            clen = int(raw_len.strip()) if raw_len and raw_len.strip().isdigit() else None
            return _HttpResult(int(resp.status), b"" if method == "HEAD" else resp.read(read_limit), clen, "")
    except url_error.HTTPError as exc:
        code = int(exc.code)
        exc.close()
        return _HttpResult(code, b"", None, f"HTTP {code}")
    except (url_error.URLError, TimeoutError, OSError) as exc:
        detail = str(exc.reason) if isinstance(exc, url_error.URLError) else str(exc)
        if allow_offline:
            raise _OfflineSkip(f"{label or url} unreachable (network error: {detail})") from exc
        return _HttpResult(None, b"", None, f"network error: {detail}")


def _probe_asset(
    url: str, timeout: float, allow_offline: bool, label: str, opener: UrlOpener | None
) -> tuple[bool, str]:
    hdrs = {"User-Agent": _USER_AGENT}
    head = _http_request(url, "HEAD", timeout, hdrs, allow_offline=allow_offline, label=label, opener=opener)
    if head.status in (200, 206) and head.content_length is not None:
        return (True, "") if head.content_length > 0 else (False, "zero Content-Length")
    if head.status not in (200, 206, 405, 501):
        return False, head.error or f"HTTP {head.status}"
    ranged = _http_request(url, "GET", timeout, {**hdrs, "Range": "bytes=0-0"}, read_limit=1, allow_offline=allow_offline, label=label, opener=opener)
    if ranged.status not in (200, 206):
        return False, ranged.error or f"HTTP {ranged.status}"
    return (True, "") if ranged.body else (False, "empty asset response")


def parse_manifest(doc: JsonData) -> tuple[str, str, dict[str, AssetUrls], list[str]]:
    if not isinstance(doc, dict):
        return "", "", {}, ["manifest root must be a JSON object"]
    errors: list[str] = []
    if doc.get("draft") is not False:
        errors.append("manifest must be non-draft (draft=false)")
    if doc.get("prerelease") is not False:
        errors.append("manifest must be non-prerelease (prerelease=false)")
    raw_tag = doc.get("tag_name")
    tag = raw_tag.strip() if isinstance(raw_tag, str) else ""
    m = _TAG_RE.fullmatch(tag)
    version = m.group(1) if m else ""
    if not m:
        errors.append(f"invalid tag_name (expected vX.Y.Z): {raw_tag!r}")
    if (html := doc.get("html_url")) is not None and (not isinstance(html, str) or not is_safe_url(html)):
        errors.append(f"invalid manifest html_url: {html!r}")
    assets: dict[str, AssetUrls] = {}
    if not isinstance(raw_assets := doc.get("assets"), list):
        return tag, version, assets, [*errors, "manifest assets must be a JSON list"]
    for idx, item in enumerate(raw_assets):
        if not isinstance(item, dict):
            errors.append(f"manifest assets[{idx}] is not an object")
            continue
        raw_name, raw_url = item.get("name"), item.get("browser_download_url")
        name = raw_name.strip() if isinstance(raw_name, str) else ""
        url = raw_url.strip() if isinstance(raw_url, str) else ""
        if not name or not is_safe_url(url):
            errors.append(f"invalid asset entry at assets[{idx}]: name={raw_name!r}")
            continue
        raw_fb, raw_size = item.get("fallback_download_url"), item.get("size")
        fb = raw_fb.strip() if isinstance(raw_fb, str) and raw_fb.strip() else None
        if fb is not None and not is_safe_url(fb):
            errors.append(f"invalid fallback_download_url for {name}: {raw_fb!r}")
        if raw_size is not None and (isinstance(raw_size, bool) or not isinstance(raw_size, int) or raw_size < 0):
            errors.append(f"invalid size for {name}: {raw_size!r}")
        if name in assets:
            errors.append(f"duplicate manifest asset: {name}")
        else:
            assets[name] = (url, fb)
    return tag, version, assets, errors


def parse_sha256sums(text: str) -> tuple[dict[str, str], list[str]]:
    checksums: dict[str, str] = {}
    errors: list[str] = []
    for line_no, raw_line in enumerate(text.splitlines(), start=1):
        if not (line := raw_line.strip()):
            continue
        if not (m := _SHA256_LINE_RE.fullmatch(line)):
            errors.append(f"invalid SHA256SUMS line {line_no}: {line!r}")
            continue
        digest, name = m.group(1).lower(), m.group(2).strip()
        if name in checksums and checksums[name] != digest:
            errors.append(f"conflicting SHA256SUMS entries for {name}")
        else:
            checksums[name] = digest
    return checksums, errors if (checksums or errors) else ["SHA256SUMS is empty"]


def _decode_json(body: bytes, label: str) -> tuple[JsonData, str]:
    try:
        parsed: JsonData = json.loads(body.decode("utf-8"))
        return parsed, ""
    except (UnicodeDecodeError, ValueError) as exc:
        return None, f"{label} invalid JSON: {exc}"


def run_smoke(
    *, manifest_url: str = DEFAULT_MANIFEST_URL, fallback_url: str = DEFAULT_FALLBACK_URL,
    skip_fallback: bool = False, check_fallback_urls: bool = False, update_base: str | None = None,
    skip_installers: bool = False, timeout: float = 15.0, allow_offline: bool = False, opener: UrlOpener | None = None,
) -> SmokeSummary:
    started = time.perf_counter()
    checked: list[str] = []
    missing: list[str] = []
    unreachable: list[str] = []
    errors: list[str] = []
    fallback_checked, version = False, ""

    def finish(status: str, override: list[str] | None = None) -> SmokeSummary:
        return {
            "status": status, "version": version, "checked_assets": checked, "missing_assets": missing,
            "unreachable_assets": unreachable, "fallback_checked": fallback_checked,
            "elapsed_seconds": round(time.perf_counter() - started, 3), "errors": override if override is not None else errors,
        }

    def get(url: str, label: str, accept: str = "") -> _HttpResult:
        return _http_request(url, "GET", timeout, {"User-Agent": _USER_AGENT, **({"Accept": accept} if accept else {})}, allow_offline=allow_offline, label=label, opener=opener)

    if not is_safe_url(manifest_url):
        return finish(STATUS_FAIL, [f"unsafe manifest URL: {manifest_url!r}"])
    try:
        res = get(manifest_url, "manifest", "application/json")
        doc, json_err = _decode_json(res.body, "manifest") if res.status == 200 else (None, f"failed to fetch manifest: {res.error or res.status}")
        if json_err:
            return finish(STATUS_FAIL, [json_err])
        tag_name, version, assets, manifest_errors = parse_manifest(doc)
        errors.extend(manifest_errors)
        if version:
            req_bins = required_binary_assets(version)
            req_all = (*req_bins, "SHA256SUMS")
            missing.extend(n for n in req_all if n not in assets)
            if missing:
                errors.append(f"missing required release assets: {', '.join(missing)}")
            if (sha_urls := assets.get("SHA256SUMS")) is not None:
                sha_res = get(sha_urls[0], "SHA256SUMS")
                if sha_res.status != 200 or not sha_res.body:
                    unreachable.append("SHA256SUMS")
                    errors.append(f"failed to fetch SHA256SUMS: {sha_res.error or 'empty body'}")
                else:
                    sums, sha_errs = parse_sha256sums(sha_res.body.decode("utf-8", errors="replace"))
                    errors.extend(sha_errs)
                    if absent := [n for n in req_bins if n not in sums]:
                        errors.append(f"SHA256SUMS missing entries for: {', '.join(absent)}")
            for name in req_all:
                if (urls := assets.get(name)) is None:
                    continue
                checked.append(name)
                ok, reason = _probe_asset(urls[0], timeout, allow_offline, f"asset {name}", opener)
                if not ok:
                    if name not in unreachable:
                        unreachable.append(name)
                    errors.append(f"asset unreachable ({name}): {reason}")
                if check_fallback_urls and urls[1]:
                    fb_ok, fb_reason = _probe_asset(urls[1], timeout, allow_offline, f"fallback {name}", opener)
                    if not fb_ok:
                        unreachable.append(f"{name} (fallback)")
                        errors.append(f"fallback asset unreachable ({name}): {fb_reason}")
        if not skip_installers:
            base = (update_base if update_base is not None else derive_update_base(manifest_url)).rstrip("/")
            for script in ("install.sh", "install.ps1"):
                checked.append(script)
                surl = f"{base}/{script}"
                sres = get(surl, script) if is_safe_url(surl) else _HttpResult(0, b"", None, "unsafe URL")
                if sres.status != 200 or not sres.body.strip():
                    unreachable.append(script)
                    errors.append(f"installer unreachable or empty ({script}): {sres.error or sres.status}")
        if not skip_fallback:
            fallback_checked = True
            fres = get(fallback_url, "fallback release API", "application/vnd.github+json") if is_safe_url(fallback_url) else _HttpResult(0, b"", None, f"unsafe fallback URL: {fallback_url!r}")
            fb_doc, fb_err = _decode_json(fres.body, "fallback release API") if fres.status == 200 else (None, f"failed to fetch fallback release API: {fres.error or fres.status}")
            if fb_err or not isinstance(fb_doc, dict):
                errors.append(fb_err or "fallback release API root must be a JSON object")
            else:
                if fb_doc.get("draft") is True or fb_doc.get("prerelease") is True:
                    errors.append("fallback release API returned draft or prerelease")
                if not isinstance(fb_tag := fb_doc.get("tag_name"), str) or fb_tag.strip() != tag_name:
                    errors.append(f"fallback tag mismatch: manifest={tag_name!r} fallback={fb_tag!r}")
    except _OfflineSkip as exc:
        return finish(STATUS_SKIPPED_OFFLINE, [str(exc)])
    return finish(STATUS_PASS if not errors else STATUS_FAIL)


def main(argv: Sequence[str] | None = None, *, opener: UrlOpener | None = None) -> int:
    p = argparse.ArgumentParser(description="Verify published InferYard R2 release manifest and assets.")
    p.add_argument("--manifest-url", default=os.environ.get(MANIFEST_URL_ENV) or DEFAULT_MANIFEST_URL)
    p.add_argument("--fallback-url", default=DEFAULT_FALLBACK_URL)
    p.add_argument("--update-base", default=None)
    p.add_argument("--timeout", type=float, default=15.0)
    p.add_argument("--summary-json", type=Path, default=None)
    for flag in ("--skip-fallback", "--check-fallback-urls", "--skip-installers", "--allow-offline"):
        p.add_argument(flag, action="store_true")
    args = p.parse_args(list(argv) if argv is not None else None)
    summary = run_smoke(
        manifest_url=str(args.manifest_url), fallback_url=str(args.fallback_url), skip_fallback=bool(args.skip_fallback),
        check_fallback_urls=bool(args.check_fallback_urls), update_base=args.update_base,
        skip_installers=bool(args.skip_installers), timeout=float(args.timeout), allow_offline=bool(args.allow_offline), opener=opener,
    )
    if args.summary_json is not None:
        args.summary_json.parent.mkdir(parents=True, exist_ok=True)
        args.summary_json.write_text(json.dumps(summary, indent=2) + "\n", encoding="utf-8")
    if summary["status"] == STATUS_PASS:
        fb = "ok" if summary["fallback_checked"] else "skipped"
        print(f"PASS: R2 release smoke v{summary['version']} ({len(summary['checked_assets'])} checked, fallback={fb}, {summary['elapsed_seconds']:.2f}s)")
        return EXIT_PASS
    if summary["status"] == STATUS_SKIPPED_OFFLINE:
        print(f"SKIPPED_OFFLINE: {'; '.join(summary['errors'])}", file=sys.stderr)
        return EXIT_SKIPPED_OFFLINE
    print(f"FAIL: R2 release smoke ({len(summary['errors'])} error(s)):\n" + "\n".join(f"  - {e}" for e in summary["errors"]), file=sys.stderr)
    return EXIT_FAIL


if __name__ == "__main__":
    raise SystemExit(main())
