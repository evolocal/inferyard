#!/usr/bin/env python3
"""End-to-end smoke verifier for published InferYard R2 release and engine mirror artifacts.

Release checks verify latest.json, SHA256SUMS format/required-entry coverage, install
scripts, GitHub fallback parity, and HEAD/ranged-GET reachability without downloading and
re-hashing full ~550 MB binary payloads (clients verify byte-level SHA-256 on download).
Opt-in --check-engines/--engines-only checks verify R2 engines/manifest.json schema,
optional --expected-engines-json 1:1 parity, and exact Content-Length without full downloads.
"""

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
DEFAULT_ENGINES_MANIFEST_URL = "https://updates.evolocal.ai/engines/manifest.json"
MANIFEST_URL_ENV = "INFERYARD_RELEASE_MANIFEST_URL"
ENGINES_MANIFEST_URL_ENV = "INFERYARD_ENGINE_MANIFEST_URL"
EXIT_PASS, EXIT_FAIL, EXIT_SKIPPED_OFFLINE = 0, 1, 76
STATUS_PASS, STATUS_FAIL, STATUS_SKIPPED_OFFLINE = "PASS", "FAIL", "SKIPPED_OFFLINE"
_TAG_RE = re.compile(r"^v(\d+\.\d+\.\d+)$")
_SHA256_HEX_RE = re.compile(r"^[0-9a-f]{64}$")
_SHA256_LINE_RE = re.compile(r"^([0-9a-fA-F]{64})[ \t]+\*?(.+)$")
_CONTENT_RANGE_TOTAL_RE = re.compile(r"^bytes[ \t]+\d+-\d+/(\d+)$", re.IGNORECASE)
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
    content_range_total: int | None
    error: str

@dataclass(frozen=True)
class EngineAsset:
    asset_id: str
    r2_key: str
    r2_url: str
    sha256: str
    size_bytes: int

class SmokeSummary(TypedDict):
    status: str
    version: str
    checked_assets: list[str]
    missing_assets: list[str]
    unreachable_assets: list[str]
    fallback_checked: bool
    engines_checked: bool
    checked_engine_assets: list[str]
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
            raw_cr = resp.headers.get("Content-Range")
            cr_match = _CONTENT_RANGE_TOTAL_RE.fullmatch(raw_cr.strip()) if raw_cr else None
            total = int(cr_match.group(1)) if cr_match else None
            return _HttpResult(int(resp.status), b"" if method == "HEAD" else resp.read(read_limit), clen, total, "")
    except url_error.HTTPError as exc:
        code = int(exc.code)
        exc.close()
        return _HttpResult(code, b"", None, None, f"HTTP {code}")
    except (url_error.URLError, TimeoutError, OSError) as exc:
        detail = str(exc.reason) if isinstance(exc, url_error.URLError) else str(exc)
        if allow_offline:
            raise _OfflineSkip(f"{label or url} unreachable (network error: {detail})") from exc
        return _HttpResult(None, b"", None, None, f"network error: {detail}")


def _probe_asset(
    url: str, timeout: float, allow_offline: bool, label: str, opener: UrlOpener | None
) -> tuple[bool, str, int | None]:
    hdrs = {"User-Agent": _USER_AGENT}
    head = _http_request(url, "HEAD", timeout, hdrs, allow_offline=allow_offline, label=label, opener=opener)
    if head.status in (200, 206) and head.content_length is not None:
        return (True, "", head.content_length) if head.content_length > 0 else (False, "zero Content-Length", head.content_length)
    if head.status not in (200, 206, 405, 501):
        return False, head.error or f"HTTP {head.status}", None
    ranged = _http_request(url, "GET", timeout, {**hdrs, "Range": "bytes=0-0"}, read_limit=1, allow_offline=allow_offline, label=label, opener=opener)
    if ranged.status not in (200, 206):
        return False, ranged.error or f"HTTP {ranged.status}", None
    if not ranged.body:
        return False, "empty asset response", None
    total = ranged.content_range_total if ranged.status == 206 else ranged.content_length
    return True, "", total


def _record_unique(items: list[str], value: str) -> None:
    if value not in items:
        items.append(value)


def _non_neg_int(value: JsonData) -> bool:
    return isinstance(value, int) and not isinstance(value, bool) and value >= 0


def _strip_str(value: JsonData) -> str:
    return value.strip() if isinstance(value, str) else ""


def parse_manifest(doc: JsonData) -> tuple[str, str, dict[str, AssetUrls], list[str]]:
    if not isinstance(doc, dict):
        return "", "", {}, ["manifest root must be a JSON object"]
    errors: list[str] = []
    if doc.get("draft") is not False:
        errors.append("manifest must be non-draft (draft=false)")
    if doc.get("prerelease") is not False:
        errors.append("manifest must be non-prerelease (prerelease=false)")
    tag = _strip_str(raw_tag := doc.get("tag_name"))
    version = m.group(1) if (m := _TAG_RE.fullmatch(tag)) else ""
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
        name, url = _strip_str(raw_name := item.get("name")), _strip_str(item.get("browser_download_url"))
        if not name or not is_safe_url(url):
            errors.append(f"invalid asset entry at assets[{idx}]: name={raw_name!r}")
            continue
        fb = _strip_str(raw_fb := item.get("fallback_download_url")) or None
        if fb is not None and not is_safe_url(fb):
            errors.append(f"invalid fallback_download_url for {name}: {raw_fb!r}")
        if (raw_size := item.get("size")) is not None and not _non_neg_int(raw_size):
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


def parse_engine_manifest(
    doc: JsonData, label: str = "engine manifest"
) -> tuple[dict[str, EngineAsset], list[str]]:
    if not isinstance(doc, dict):
        return {}, [f"{label} root must be a JSON object"]
    errors: list[str] = []
    if isinstance(sv := doc.get("schema_version"), bool) or sv != 1:
        errors.append(f"{label} invalid schema_version (expected 1): {sv!r}")
    if (mb := doc.get("mirror_base")) is not None and (not isinstance(mb, str) or not is_safe_url(mb)):
        errors.append(f"{label} invalid mirror_base: {mb!r}")
    if (tb := doc.get("total_bytes")) is not None and not _non_neg_int(tb):
        errors.append(f"{label} invalid total_bytes: {tb!r}")
    assets: dict[str, EngineAsset] = {}
    if not isinstance(raw_assets := doc.get("assets"), list):
        return assets, [*errors, f"{label} assets must be a JSON list"]
    if not raw_assets:
        errors.append(f"{label} assets list is empty")
    for idx, item in enumerate(raw_assets):
        if not isinstance(item, dict):
            errors.append(f"{label} assets[{idx}] is not an object")
            continue
        asset_id = _strip_str(item.get("id"))
        if not asset_id or asset_id in assets:
            errors.append(f"{label} {'duplicate asset id: ' + asset_id if asset_id else f'assets[{idx}] missing id'}")
            continue
        r2_key, r2_url, sha256 = _strip_str(item.get("r2_key")), _strip_str(item.get("r2_url")), _strip_str(item.get("sha256"))
        size_bytes = raw_bytes if (_non_neg_int(raw_bytes := item.get("bytes")) and isinstance(raw_bytes, int)) else -1
        errors.extend(
            f"{label} {msg}" for bad, msg in (
                (not r2_key, f"invalid r2_key for {asset_id}: {item.get('r2_key')!r}"),
                (not is_safe_url(r2_url), f"unsafe r2_url for {asset_id}: {item.get('r2_url')!r}"),
                (not _SHA256_HEX_RE.fullmatch(sha256), f"invalid sha256 for {asset_id}: {item.get('sha256')!r}"),
                (size_bytes <= 0, f"invalid bytes for {asset_id}: {raw_bytes!r}"),
            ) if bad
        )
        assets[asset_id] = EngineAsset(asset_id, r2_key, r2_url, sha256, size_bytes)
    return assets, errors


def _decode_json(body: bytes, label: str) -> tuple[JsonData, str]:
    try:
        parsed: JsonData = json.loads(body.decode("utf-8"))
        return parsed, ""
    except (UnicodeDecodeError, ValueError) as exc:
        return None, f"{label} invalid JSON: {exc}"


def _verify_engines(
    *, engines_manifest_url: str, expected_engines_json: Path | None, timeout: float, allow_offline: bool,
    opener: UrlOpener | None, checked_engine_assets: list[str], missing: list[str], unreachable: list[str], errors: list[str],
) -> None:
    if not is_safe_url(engines_manifest_url):
        errors.append(f"unsafe engine manifest URL: {engines_manifest_url!r}")
        return
    res = _http_request(engines_manifest_url, "GET", timeout, {"User-Agent": _USER_AGENT, "Accept": "application/json"}, allow_offline=allow_offline, label="engine manifest", opener=opener)
    doc, json_err = _decode_json(res.body, "engine manifest") if res.status == 200 else (None, f"failed to fetch engine manifest: {res.error or res.status}")
    if json_err:
        errors.append(json_err)
        return
    r2_assets, manifest_errs = parse_engine_manifest(doc, "engine manifest")
    errors.extend(manifest_errs)
    if expected_engines_json is not None:
        try:
            exp_doc, exp_err = _decode_json(expected_engines_json.read_bytes(), "expected engine manifest")
        except OSError as exc:
            exp_doc, exp_err = None, f"failed to read expected engine manifest ({expected_engines_json}): {exc}"
        if exp_err:
            errors.append(exp_err)
        else:
            exp_assets, exp_errs = parse_engine_manifest(exp_doc, "expected engine manifest")
            errors.extend(exp_errs)
            for exp_id, exp in exp_assets.items():
                if (actual := r2_assets.get(exp_id)) is None:
                    missing.append(exp_id)
                    errors.append(f"engine manifest missing expected asset: {exp_id}")
                    continue
                for field, want, got in (("sha256", exp.sha256, actual.sha256), ("bytes", exp.size_bytes, actual.size_bytes), ("r2_key", exp.r2_key, actual.r2_key)):
                    if got != want:
                        errors.append(f"engine asset {field} mismatch ({exp_id}): expected={want!r} actual={got!r}")
            for extra_id in sorted(asset_id for asset_id in r2_assets if asset_id not in exp_assets):
                errors.append(f"engine manifest has unexpected extra asset: {extra_id}")
    for asset in r2_assets.values():
        checked_engine_assets.append(asset.asset_id)
        if not is_safe_url(asset.r2_url):
            _record_unique(unreachable, asset.asset_id)
            continue
        ok, reason, clen = _probe_asset(asset.r2_url, timeout, allow_offline, f"engine {asset.asset_id}", opener)
        if not ok or (asset.size_bytes > 0 and clen != asset.size_bytes):
            _record_unique(unreachable, asset.asset_id)
            if not ok:
                errors.append(f"engine asset unreachable ({asset.asset_id}): {reason}")
            else:
                got = "missing" if clen is None else str(clen)
                errors.append(f"engine asset Content-Length mismatch ({asset.asset_id}): expected={asset.size_bytes} actual={got}")


def run_smoke(
    *, manifest_url: str = DEFAULT_MANIFEST_URL, fallback_url: str = DEFAULT_FALLBACK_URL,
    skip_fallback: bool = False, check_fallback_urls: bool = False, update_base: str | None = None,
    skip_installers: bool = False, check_engines: bool = False, engines_only: bool = False,
    engines_manifest_url: str = DEFAULT_ENGINES_MANIFEST_URL, expected_engines_json: Path | None = None,
    timeout: float = 15.0, allow_offline: bool = False, opener: UrlOpener | None = None,
) -> SmokeSummary:
    started = time.perf_counter()
    checked, checked_engine_assets, missing, unreachable, errors = list[str](), list[str](), list[str](), list[str](), list[str]()
    fallback_checked, engines_checked, version = False, False, ""
    should_check_engines = check_engines or engines_only or expected_engines_json is not None

    def finish(status: str, override: list[str] | None = None) -> SmokeSummary:
        return {
            "status": status, "version": version, "checked_assets": checked, "missing_assets": missing,
            "unreachable_assets": unreachable, "fallback_checked": fallback_checked,
            "engines_checked": engines_checked, "checked_engine_assets": checked_engine_assets,
            "elapsed_seconds": round(time.perf_counter() - started, 3), "errors": override if override is not None else errors,
        }

    def get(url: str, label: str, accept: str = "") -> _HttpResult:
        return _http_request(url, "GET", timeout, {"User-Agent": _USER_AGENT, **({"Accept": accept} if accept else {})}, allow_offline=allow_offline, label=label, opener=opener)

    if not engines_only and not is_safe_url(manifest_url):
        return finish(STATUS_FAIL, [f"unsafe manifest URL: {manifest_url!r}"])
    try:
        if not engines_only:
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
                    ok, reason, _ = _probe_asset(urls[0], timeout, allow_offline, f"asset {name}", opener)
                    if not ok:
                        _record_unique(unreachable, name)
                        errors.append(f"asset unreachable ({name}): {reason}")
                    if check_fallback_urls and urls[1]:
                        fb_ok, fb_reason, _ = _probe_asset(urls[1], timeout, allow_offline, f"fallback {name}", opener)
                        if not fb_ok:
                            unreachable.append(f"{name} (fallback)")
                            errors.append(f"fallback asset unreachable ({name}): {fb_reason}")
            if not skip_installers:
                base = (update_base if update_base is not None else derive_update_base(manifest_url)).rstrip("/")
                for script in ("install.sh", "install.ps1"):
                    checked.append(script)
                    surl = f"{base}/{script}"
                    sres = get(surl, script) if is_safe_url(surl) else _HttpResult(0, b"", None, None, "unsafe URL")
                    if sres.status != 200 or not sres.body.strip():
                        unreachable.append(script)
                        errors.append(f"installer unreachable or empty ({script}): {sres.error or sres.status}")
            if not skip_fallback:
                fallback_checked = True
                fres = get(fallback_url, "fallback release API", "application/vnd.github+json") if is_safe_url(fallback_url) else _HttpResult(0, b"", None, None, f"unsafe fallback URL: {fallback_url!r}")
                fb_doc, fb_err = _decode_json(fres.body, "fallback release API") if fres.status == 200 else (None, f"failed to fetch fallback release API: {fres.error or fres.status}")
                if fb_err or not isinstance(fb_doc, dict):
                    errors.append(fb_err or "fallback release API root must be a JSON object")
                else:
                    if fb_doc.get("draft") is True or fb_doc.get("prerelease") is True:
                        errors.append("fallback release API returned draft or prerelease")
                    if not isinstance(fb_tag := fb_doc.get("tag_name"), str) or fb_tag.strip() != tag_name:
                        errors.append(f"fallback tag mismatch: manifest={tag_name!r} fallback={fb_tag!r}")
        if should_check_engines:
            engines_checked = True
            _verify_engines(
                engines_manifest_url=engines_manifest_url, expected_engines_json=expected_engines_json,
                timeout=timeout, allow_offline=allow_offline, opener=opener,
                checked_engine_assets=checked_engine_assets, missing=missing, unreachable=unreachable, errors=errors,
            )
    except _OfflineSkip as exc:
        return finish(STATUS_SKIPPED_OFFLINE, [str(exc)])
    return finish(STATUS_PASS if not errors else STATUS_FAIL)


def main(argv: Sequence[str] | None = None, *, opener: UrlOpener | None = None) -> int:
    p = argparse.ArgumentParser(
        description=(
            "Verify published InferYard R2 release manifest/assets and optional Tier 2 engine mirror health. "
            "Release checks verify SHA256SUMS format/required-entry coverage plus HEAD/ranged-GET reachability "
            "without downloading and re-hashing full ~550 MB binary payloads (clients verify byte-level SHA-256 on download)."
        )
    )
    p.add_argument("--manifest-url", default=os.environ.get(MANIFEST_URL_ENV) or DEFAULT_MANIFEST_URL)
    p.add_argument("--fallback-url", default=DEFAULT_FALLBACK_URL)
    p.add_argument("--update-base", default=None)
    p.add_argument("--engines-manifest-url", default=os.environ.get(ENGINES_MANIFEST_URL_ENV) or DEFAULT_ENGINES_MANIFEST_URL)
    p.add_argument("--expected-engines-json", type=Path, default=None, help="Local expected Tier 2 engine manifest JSON for 1:1 parity.")
    p.add_argument("--timeout", type=float, default=15.0)
    p.add_argument("--summary-json", type=Path, default=None)
    for flag in ("--skip-fallback", "--check-fallback-urls", "--skip-installers", "--allow-offline", "--check-engines", "--engines-only"):
        p.add_argument(flag, action="store_true")
    args = p.parse_args(list(argv) if argv is not None else None)
    summary = run_smoke(
        manifest_url=str(args.manifest_url), fallback_url=str(args.fallback_url), skip_fallback=bool(args.skip_fallback),
        check_fallback_urls=bool(args.check_fallback_urls), update_base=args.update_base, skip_installers=bool(args.skip_installers),
        check_engines=bool(args.check_engines), engines_only=bool(args.engines_only), engines_manifest_url=str(args.engines_manifest_url),
        expected_engines_json=args.expected_engines_json, timeout=float(args.timeout), allow_offline=bool(args.allow_offline), opener=opener,
    )
    if args.summary_json is not None:
        args.summary_json.parent.mkdir(parents=True, exist_ok=True)
        args.summary_json.write_text(json.dumps(summary, indent=2) + "\n", encoding="utf-8")
    engines_only_run = bool(args.engines_only)
    if summary["status"] == STATUS_PASS:
        fb = "ok" if summary["fallback_checked"] else "skipped"
        eng = f", engines={len(summary['checked_engine_assets'])}" if summary["engines_checked"] else ""
        print(
            f"PASS: R2 engine mirror smoke ({len(summary['checked_engine_assets'])} checked, {summary['elapsed_seconds']:.2f}s)"
            if engines_only_run else
            f"PASS: R2 release smoke v{summary['version']} ({len(summary['checked_assets'])} checked, fallback={fb}{eng}, {summary['elapsed_seconds']:.2f}s)"
        )
        return EXIT_PASS
    if summary["status"] == STATUS_SKIPPED_OFFLINE:
        print(f"SKIPPED_OFFLINE: {'; '.join(summary['errors'])}", file=sys.stderr)
        return EXIT_SKIPPED_OFFLINE
    label = "R2 engine mirror smoke" if engines_only_run else "R2 release smoke"
    print(f"FAIL: {label} ({len(summary['errors'])} error(s)):\n" + "\n".join(f"  - {e}" for e in summary["errors"]), file=sys.stderr)
    return EXIT_FAIL


if __name__ == "__main__":
    raise SystemExit(main())
