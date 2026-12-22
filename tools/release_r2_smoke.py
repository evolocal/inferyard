#!/usr/bin/env python3
"""End-to-end smoke verifier for published InferYard R2 release and engine mirror artifacts."""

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
from typing import Protocol
from urllib import error as url_error, parse as url_parse, request as url_request

DEFAULT_MANIFEST_URL = "https://updates.evolocal.ai/latest.json"
DEFAULT_FALLBACK_URL = "https://api.github.com/repos/evolocal/inferyard/releases/latest"
DEFAULT_ENGINES_MANIFEST_URL = "https://updates.evolocal.ai/engines/manifest.json"
DEFAULT_VERIFIED_ENGINES_URL = "https://updates.evolocal.ai/engines/verified.json"
MANIFEST_URL_ENV = "INFERYARD_RELEASE_MANIFEST_URL"
ENGINES_MANIFEST_URL_ENV = "INFERYARD_ENGINE_MANIFEST_URL"
EXIT_PASS, EXIT_FAIL, EXIT_SKIPPED_OFFLINE = 0, 1, 76
STATUS_PASS, STATUS_FAIL, STATUS_SKIPPED_OFFLINE = "PASS", "FAIL", "SKIPPED_OFFLINE"
_TAG_RE, _SHA256_HEX_RE = re.compile(r"^v(\d+\.\d+\.\d+)$"), re.compile(r"^[0-9a-f]{64}$")
_SHA256_LINE_RE = re.compile(r"^([0-9a-fA-F]{64})[ \t]+\*?(.+)$")
_CONTENT_RANGE_TOTAL_RE = re.compile(r"^bytes[ \t]+\d+-\d+/(\d+)$", re.IGNORECASE)
_UNSAFE_URL_RE = re.compile(r"[\s\x00-\x1f\x7f]")
_LOCAL_HOSTS = frozenset({"127.0.0.1", "localhost", "::1"})
_USER_AGENT = "inferyard-release-r2-smoke"

type JsonData = str | int | float | bool | None | list[JsonData] | dict[str, JsonData]


class _HttpHeaders(Protocol):
    def get(self, name: str, failobj: str | None = None) -> str | None: ...


class _HttpResponse(Protocol):
    status: int
    @property
    def headers(self) -> _HttpHeaders: ...
    def read(self, amt: int | None = None) -> bytes: ...
    def __enter__(self) -> _HttpResponse: ...
    def __exit__(self, exc_type: type[BaseException] | None, exc_val: BaseException | None, exc_tb: BaseException | None) -> bool | None: ...


class UrlOpener(Protocol):
    def __call__(self, req: url_request.Request, *, timeout: float = ...) -> _HttpResponse: ...


class _OfflineSkip(Exception):
    pass


@dataclass(frozen=True)
class _HttpResult:
    status: int | None
    body: bytes
    content_length: int | None
    content_range_total: int | None
    error: str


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


def derive_verified_engines_url(
    *, verified_engines_url: str | None, update_base: str | None, engines_manifest_url: str, manifest_url: str, engines_only: bool
) -> str:
    if verified_engines_url and verified_engines_url.strip():
        return verified_engines_url.strip()
    if update_base and update_base.strip():
        return f"{update_base.strip().rstrip('/')}/engines/verified.json"
    if engines_only or engines_manifest_url != DEFAULT_ENGINES_MANIFEST_URL:
        p = url_parse.urlsplit(engines_manifest_url)
        if p.path.endswith("/engines/manifest.json"):
            prefix = p.path[: -len("/engines/manifest.json")]
            return url_parse.urlunsplit((p.scheme, p.netloc, f"{prefix}/engines/verified.json", "", ""))
        return f"{derive_update_base(engines_manifest_url)}/verified.json"
    return f"{derive_update_base(manifest_url)}/engines/verified.json"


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
            hdrs = resp.headers
            get_hdr = getattr(hdrs, "get")
            raw_len, raw_cr = get_hdr("Content-Length"), get_hdr("Content-Range")
            clen = int(raw_len.strip()) if isinstance(raw_len, str) and raw_len.strip().isdigit() else None
            cr_m = _CONTENT_RANGE_TOTAL_RE.fullmatch(raw_cr.strip()) if isinstance(raw_cr, str) else None
            return _HttpResult(int(resp.status), b"" if method == "HEAD" else resp.read(read_limit), clen, int(cr_m.group(1)) if cr_m else None, "")
    except url_error.HTTPError as exc:
        code = int(exc.code)
        exc.close()
        return _HttpResult(code, b"", None, None, f"HTTP {code}")
    except (url_error.URLError, TimeoutError, OSError) as exc:
        detail = str(exc.reason) if isinstance(exc, url_error.URLError) else str(exc)
        if allow_offline:
            raise _OfflineSkip(f"{label or url} unreachable (network error: {detail})") from exc
        return _HttpResult(None, b"", None, None, f"network error: {detail}")


def _probe_asset(url: str, timeout: float, allow_offline: bool, label: str, opener: UrlOpener | None) -> tuple[bool, str, int | None]:
    hdrs = {"User-Agent": _USER_AGENT}
    head = _http_request(url, "HEAD", timeout, hdrs, allow_offline=allow_offline, label=label, opener=opener)
    if head.status in (200, 206) and head.content_length is not None:
        return (True, "", head.content_length) if head.content_length > 0 else (False, "zero Content-Length", head.content_length)
    if head.status not in (200, 206, 405, 501):
        return False, head.error or f"HTTP {head.status}", None
    ranged = _http_request(url, "GET", timeout, {**hdrs, "Range": "bytes=0-0"}, read_limit=1, allow_offline=allow_offline, label=label, opener=opener)
    if ranged.status not in (200, 206) or not ranged.body:
        return False, ranged.error or (f"HTTP {ranged.status}" if ranged.status not in (200, 206) else "empty asset response"), None
    return True, "", ranged.content_range_total if ranged.status == 206 else ranged.content_length


def _non_neg_int(v: JsonData) -> bool:
    return isinstance(v, int) and not isinstance(v, bool) and v >= 0


def _s(v: JsonData) -> str:
    return v.strip() if isinstance(v, str) else ""


def _decode_json(body: bytes, label: str) -> tuple[JsonData, str]:
    try:
        parsed: JsonData = json.loads(body.decode("utf-8"))
        return parsed, ""
    except (UnicodeDecodeError, ValueError) as exc:
        return None, f"{label} invalid JSON: {exc}"


def parse_manifest(doc: JsonData) -> tuple[str, str, dict[str, tuple[str, str | None]], list[str]]:
    if not isinstance(doc, dict):
        return "", "", {}, ["manifest root must be a JSON object"]
    errors: list[str] = []
    for k in ("draft", "prerelease"):
        if doc.get(k) is not False:
            errors.append(f"manifest must be non-{k} ({k}=false)")
    tag = _s(raw_tag := doc.get("tag_name"))
    ver = m.group(1) if (m := _TAG_RE.fullmatch(tag)) else ""
    if not m:
        errors.append(f"invalid tag_name (expected vX.Y.Z): {raw_tag!r}")
    if (html := doc.get("html_url")) is not None and (not isinstance(html, str) or not is_safe_url(html)):
        errors.append(f"invalid manifest html_url: {html!r}")
    if not isinstance(raw_assets := doc.get("assets"), list):
        return tag, ver, {}, [*errors, "manifest assets must be a JSON list"]
    assets: dict[str, tuple[str, str | None]] = {}
    for idx, item in enumerate(raw_assets):
        if not isinstance(item, dict):
            errors.append(f"manifest assets[{idx}] is not an object")
            continue
        name, url = _s(item.get("name")), _s(item.get("browser_download_url"))
        if not name or not is_safe_url(url):
            errors.append(f"invalid asset entry at assets[{idx}]: name={item.get('name')!r}")
            continue
        if (fb := _s(item.get("fallback_download_url")) or None) and not is_safe_url(fb):
            errors.append(f"invalid fallback_download_url for {name}: {fb!r}")
        if (sz := item.get("size")) is not None and not _non_neg_int(sz):
            errors.append(f"invalid size for {name}: {sz!r}")
        if name in assets:
            errors.append(f"duplicate manifest asset: {name}")
        else:
            assets[name] = (url, fb)
    return tag, ver, assets, errors


def parse_sha256sums(text: str) -> tuple[dict[str, str], list[str]]:
    sums, errs = dict[str, str](), list[str]()
    for ln, raw in enumerate(text.splitlines(), 1):
        if not (line := raw.strip()):
            continue
        if not (m := _SHA256_LINE_RE.fullmatch(line)):
            errs.append(f"invalid SHA256SUMS line {ln}: {line!r}")
            continue
        digest, name = m.group(1).lower(), m.group(2).strip()
        if name in sums and sums[name] != digest:
            errs.append(f"conflicting SHA256SUMS entries for {name}")
        else:
            sums[name] = digest
    return sums, errs if (sums or errs) else ["SHA256SUMS is empty"]


def parse_engine_manifest(doc: JsonData, label: str = "engine manifest") -> tuple[dict[str, tuple[str, str, str, int]], list[str]]:
    if not isinstance(doc, dict):
        return {}, [f"{label} root must be a JSON object"]
    errs: list[str] = []
    if isinstance(sv := doc.get("schema_version"), bool) or sv != 1:
        errs.append(f"{label} invalid schema_version (expected 1): {sv!r}")
    if (mb := doc.get("mirror_base")) is not None and (not isinstance(mb, str) or not is_safe_url(mb)):
        errs.append(f"{label} invalid mirror_base: {mb!r}")
    if (tb := doc.get("total_bytes")) is not None and not _non_neg_int(tb):
        errs.append(f"{label} invalid total_bytes: {tb!r}")
    if not isinstance(raw_assets := doc.get("assets"), list):
        return {}, [*errs, f"{label} assets must be a JSON list"]
    if not raw_assets:
        errs.append(f"{label} assets list is empty")
    assets: dict[str, tuple[str, str, str, int]] = {}
    for idx, item in enumerate(raw_assets):
        if not isinstance(item, dict):
            errs.append(f"{label} assets[{idx}] is not an object")
            continue
        aid = _s(item.get("id"))
        if not aid or aid in assets:
            errs.append(f"{label} {'duplicate asset id: ' + aid if aid else f'assets[{idx}] missing id'}")
            continue
        rk, ru, sha = _s(item.get("r2_key")), _s(item.get("r2_url")), _s(item.get("sha256"))
        sz = raw_b if (_non_neg_int(raw_b := item.get("bytes")) and isinstance(raw_b, int)) else -1
        for bad, msg in ((not rk, f"invalid r2_key for {aid}"), (not is_safe_url(ru), f"unsafe r2_url for {aid}"), (not _SHA256_HEX_RE.fullmatch(sha), f"invalid sha256 for {aid}"), (sz <= 0, f"invalid bytes for {aid}")):
            if bad:
                errs.append(f"{label} {msg}")
        assets[aid] = (rk, ru, sha, sz)
    return assets, errs


def _verify_engines(
    engines_manifest_url: str, expected_engines_json: Path | None, timeout: float, allow_offline: bool,
    opener: UrlOpener | None, checked: list[str], missing: list[str], unreachable: list[str], errors: list[str],
) -> None:
    if not is_safe_url(engines_manifest_url):
        errors.append(f"unsafe engine manifest URL: {engines_manifest_url!r}")
        return
    res = _http_request(engines_manifest_url, "GET", timeout, {"User-Agent": _USER_AGENT, "Accept": "application/json"}, allow_offline=allow_offline, label="engine manifest", opener=opener)
    doc, err = _decode_json(res.body, "engine manifest") if res.status == 200 else (None, f"failed to fetch engine manifest: {res.error or res.status}")
    if err:
        errors.append(err)
        return
    r2_assets, m_errs = parse_engine_manifest(doc)
    errors.extend(m_errs)
    if expected_engines_json is not None:
        try:
            exp_doc, exp_err = _decode_json(expected_engines_json.read_bytes(), "expected engine manifest")
        except OSError as exc:
            exp_doc, exp_err = None, f"failed to read expected engine manifest ({expected_engines_json}): {exc}"
        if exp_err:
            errors.append(exp_err)
        else:
            exp_assets, e_errs = parse_engine_manifest(exp_doc, "expected engine manifest")
            errors.extend(e_errs)
            for eid, (erk, _, esha, esz) in exp_assets.items():
                if (got := r2_assets.get(eid)) is None:
                    missing.append(eid)
                    errors.append(f"engine manifest missing expected asset: {eid}")
                    continue
                for fld, w, a in (("sha256", esha, got[2]), ("bytes", esz, got[3]), ("r2_key", erk, got[0])):
                    if a != w:
                        errors.append(f"engine asset {fld} mismatch ({eid}): expected={w!r} actual={a!r}")
            for extra in sorted(k for k in r2_assets if k not in exp_assets):
                errors.append(f"engine manifest has unexpected extra asset: {extra}")
    for aid, (_, r2_url, _, sz) in r2_assets.items():
        checked.append(aid)
        ok, reason, clen = _probe_asset(r2_url, timeout, allow_offline, f"engine {aid}", opener) if is_safe_url(r2_url) else (False, "unsafe URL", None)
        if not ok or (sz > 0 and clen != sz):
            if aid not in unreachable:
                unreachable.append(aid)
            errors.append(f"engine asset unreachable ({aid}): {reason}" if not ok else f"engine asset Content-Length mismatch ({aid}): expected={sz} actual={'missing' if clen is None else clen}")


def parse_verified_catalog(doc: JsonData, label: str = "verified engine catalog") -> tuple[str, dict[str, str], dict[str, str], list[str]]:
    if not isinstance(doc, dict):
        return "", {}, {}, [f"{label} root must be a JSON object"]
    errs, tracks, tier2_shas = list[str](), dict[str, str](), dict[str, str]()
    if isinstance(sv := doc.get("schema_version"), bool) or sv != 1:
        errs.append(f"{label} invalid schema_version (expected 1): {sv!r}")
    if not (gen_at := _s(doc.get("generated_at"))):
        errs.append(f"{label} missing generated_at")

    def _rec(art: JsonData, ctx: str) -> None:
        if not isinstance(art, dict):
            errs.append(f"{label} {ctx} is not an object"); return
        if art.get("tier2_mirror") is not True:
            return
        aid, sha = _s(art.get("id")), _s(art.get("sha256")).lower()
        if not aid or aid in tier2_shas:
            errs.append(f"{label} {'duplicate tier2 asset id: ' + aid if aid else f'{ctx} missing id'}")
        if not _SHA256_HEX_RE.fullmatch(sha):
            errs.append(f"{label} invalid tier2 sha256 for {aid or ctx}")
        if aid:
            tier2_shas[aid] = sha

    if (runtimes := doc.get("shared_runtimes")) is not None:
        if isinstance(runtimes, dict):
            for rk, rart in runtimes.items(): _rec(rart, f"shared_runtimes[{rk}]")
        else:
            errs.append(f"{label} shared_runtimes must be a JSON object")
    if not isinstance(engines := doc.get("engines"), dict) or not engines:
        return gen_at, tracks, tier2_shas, [*errs, f"{label} engines must be a non-empty JSON object"]
    for fk, fam in engines.items():
        if not isinstance(fam, dict) or not isinstance(rels := fam.get("releases"), list) or not rels:
            errs.append(f"{label} engines[{fk}] missing non-empty releases list"); continue
        for r_idx, rel in enumerate(rels):
            r_ctx = f"engines[{fk}].releases[{r_idx}]"
            if not isinstance(rel, dict):
                errs.append(f"{label} {r_ctx} is not an object"); continue
            track, ver = _s(rel.get("track")), _s(rel.get("version"))
            if not track or not ver or track in tracks:
                errs.append(f"{label} {'duplicate track: ' + track if track in tracks else f'{r_ctx} missing track or version'}")
            else:
                tracks[track] = ver
            if (src := rel.get("source")) is not None: _rec(src, f"{r_ctx}.source")
            if not isinstance(builds := rel.get("builds"), list) or not builds:
                errs.append(f"{label} {r_ctx}.builds must be a non-empty list"); continue
            for b_idx, build in enumerate(builds):
                b_ctx = f"{r_ctx}.builds[{b_idx}]"
                if not isinstance(build, dict) or ((arts := build.get("artifacts")) is not None and not isinstance(arts, list)):
                    errs.append(f"{label} invalid build or artifacts at {b_ctx}"); continue
                for a_idx, art in enumerate(arts or []): _rec(art, f"{b_ctx}.artifacts[{a_idx}]")
    return gen_at, tracks, tier2_shas, errs


def _verify_verified_catalog(
    verified_url: str, expected_verified_json: Path, timeout: float, allow_offline: bool, opener: UrlOpener | None, errors: list[str],
) -> None:
    if not is_safe_url(verified_url):
        errors.append(f"unsafe verified engines URL: {verified_url!r}"); return
    res = _http_request(verified_url, "GET", timeout, {"User-Agent": _USER_AGENT, "Accept": "application/json"}, allow_offline=allow_offline, label="verified engine catalog", opener=opener)
    r2_doc, err = _decode_json(res.body, "verified engine catalog") if res.status == 200 else (None, f"failed to fetch verified engine catalog: {res.error or res.status}")
    if err:
        errors.append(err); return
    r2_gen, r2_tracks, r2_shas, r2_errs = parse_verified_catalog(r2_doc, "verified engine catalog")
    errors.extend(r2_errs)
    try:
        exp_doc, exp_err = _decode_json(expected_verified_json.read_bytes(), "expected verified engine catalog")
    except OSError as exc:
        exp_doc, exp_err = None, f"failed to read expected verified engine catalog ({expected_verified_json}): {exc}"
    if exp_err:
        errors.append(exp_err); return
    exp_gen, exp_tracks, exp_shas, exp_errs = parse_verified_catalog(exp_doc, "expected verified engine catalog")
    errors.extend(exp_errs)
    if r2_gen != exp_gen: errors.append(f"verified catalog generated_at mismatch: expected={exp_gen!r} actual={r2_gen!r}")
    for kind, fld, exp_map, r2_map in (("track", "version", exp_tracks, r2_tracks), ("tier2 asset", "sha256", exp_shas, r2_shas)):
        for k, want in exp_map.items():
            if (got := r2_map.get(k)) is None: errors.append(f"verified catalog missing expected {kind}: {k}")
            elif got != want: errors.append(f"verified catalog {kind} {fld} mismatch ({k}): expected={want!r} actual={got!r}")
        for extra in sorted(k for k in r2_map if k not in exp_map): errors.append(f"verified catalog has unexpected extra {kind}: {extra}")


def run_smoke(
    *, manifest_url: str = DEFAULT_MANIFEST_URL, fallback_url: str = DEFAULT_FALLBACK_URL, skip_fallback: bool = False,
    check_fallback_urls: bool = False, update_base: str | None = None, skip_installers: bool = False,
    check_engines: bool = False, engines_only: bool = False, engines_manifest_url: str = DEFAULT_ENGINES_MANIFEST_URL,
    expected_engines_json: Path | None = None, verified_engines_url: str | None = None,
    expected_verified_json: Path | None = None, timeout: float = 15.0, allow_offline: bool = False, opener: UrlOpener | None = None,
) -> dict[str, JsonData]:
    started = time.perf_counter()
    checked, checked_eng, missing, unreachable, errors = list[str](), list[str](), list[str](), list[str](), list[str]()
    fallback_checked, engines_checked, verified_checked, version = False, False, False, ""

    def finish(status: str, override: list[str] | None = None) -> dict[str, JsonData]:
        return {
            "status": status, "version": version, "checked_assets": checked, "missing_assets": missing,
            "unreachable_assets": unreachable, "fallback_checked": fallback_checked,
            "engines_checked": engines_checked, "verified_engines_checked": verified_checked,
            "checked_engine_assets": checked_eng,
            "elapsed_seconds": round(time.perf_counter() - started, 3), "errors": list(override if override is not None else errors),
        }

    def get(url: str, label: str, accept: str = "") -> _HttpResult:
        return _http_request(url, "GET", timeout, {"User-Agent": _USER_AGENT, **({"Accept": accept} if accept else {})}, allow_offline=allow_offline, label=label, opener=opener)

    if not engines_only and not is_safe_url(manifest_url):
        return finish(STATUS_FAIL, [f"unsafe manifest URL: {manifest_url!r}"])
    try:
        if not engines_only:
            res = get(manifest_url, "manifest", "application/json")
            doc, j_err = _decode_json(res.body, "manifest") if res.status == 200 else (None, f"failed to fetch manifest: {res.error or res.status}")
            if j_err:
                return finish(STATUS_FAIL, [j_err])
            tag_name, version, assets, m_errs = parse_manifest(doc)
            errors.extend(m_errs)
            if version:
                req_bins = required_binary_assets(version)
                req_all = (*req_bins, "SHA256SUMS")
                missing.extend(n for n in req_all if n not in assets)
                if missing:
                    errors.append(f"missing required release assets: {', '.join(missing)}")
                if (sha_urls := assets.get("SHA256SUMS")) is not None:
                    sres = get(sha_urls[0], "SHA256SUMS")
                    if sres.status != 200 or not sres.body:
                        unreachable.append("SHA256SUMS")
                        errors.append(f"failed to fetch SHA256SUMS: {sres.error or 'empty body'}")
                    else:
                        sums, sha_errs = parse_sha256sums(sres.body.decode("utf-8", errors="replace"))
                        errors.extend(sha_errs)
                        if absent := [n for n in req_bins if n not in sums]:
                            errors.append(f"SHA256SUMS missing entries for: {', '.join(absent)}")
                for name in req_all:
                    if (urls := assets.get(name)) is None:
                        continue
                    checked.append(name)
                    ok, reason, _ = _probe_asset(urls[0], timeout, allow_offline, f"asset {name}", opener)
                    if not ok:
                        if name not in unreachable:
                            unreachable.append(name)
                        errors.append(f"asset unreachable ({name}): {reason}")
                    if check_fallback_urls and urls[1]:
                        fb_ok, fb_r, _ = _probe_asset(urls[1], timeout, allow_offline, f"fallback {name}", opener)
                        if not fb_ok:
                            unreachable.append(f"{name} (fallback)")
                            errors.append(f"fallback asset unreachable ({name}): {fb_r}")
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
        if check_engines or engines_only or expected_engines_json is not None:
            engines_checked = True
            _verify_engines(engines_manifest_url, expected_engines_json, timeout, allow_offline, opener, checked_eng, missing, unreachable, errors)
        if expected_verified_json is not None:
            verified_checked = True
            v_url = derive_verified_engines_url(
                verified_engines_url=verified_engines_url, update_base=update_base,
                engines_manifest_url=engines_manifest_url, manifest_url=manifest_url, engines_only=engines_only,
            )
            _verify_verified_catalog(v_url, expected_verified_json, timeout, allow_offline, opener, errors)
    except _OfflineSkip as exc:
        return finish(STATUS_SKIPPED_OFFLINE, [str(exc)])
    return finish(STATUS_PASS if not errors else STATUS_FAIL)


def main(argv: Sequence[str] | None = None, *, opener: UrlOpener | None = None) -> int:
    p = argparse.ArgumentParser(description="Verify published InferYard R2 release manifest/assets and Tier 2 engine mirror health.")
    p.add_argument("--manifest-url", default=os.environ.get(MANIFEST_URL_ENV) or DEFAULT_MANIFEST_URL)
    p.add_argument("--fallback-url", default=DEFAULT_FALLBACK_URL)
    p.add_argument("--update-base", default=None)
    p.add_argument("--engines-manifest-url", default=os.environ.get(ENGINES_MANIFEST_URL_ENV) or DEFAULT_ENGINES_MANIFEST_URL)
    p.add_argument("--expected-engines-json", type=Path, default=None)
    p.add_argument("--verified-engines-url", default=None)
    p.add_argument("--expected-verified-json", type=Path, default=None)
    p.add_argument("--timeout", type=float, default=15.0)
    p.add_argument("--summary-json", type=Path, default=None)
    for flag in ("--skip-fallback", "--check-fallback-urls", "--skip-installers", "--allow-offline", "--check-engines", "--engines-only"):
        p.add_argument(flag, action="store_true")
    args = p.parse_args(list(argv) if argv is not None else None)
    s = run_smoke(
        manifest_url=str(args.manifest_url), fallback_url=str(args.fallback_url), skip_fallback=bool(args.skip_fallback),
        check_fallback_urls=bool(args.check_fallback_urls), update_base=args.update_base, skip_installers=bool(args.skip_installers),
        check_engines=bool(args.check_engines), engines_only=bool(args.engines_only), engines_manifest_url=str(args.engines_manifest_url),
        expected_engines_json=args.expected_engines_json, verified_engines_url=args.verified_engines_url,
        expected_verified_json=args.expected_verified_json, timeout=float(args.timeout), allow_offline=bool(args.allow_offline), opener=opener,
    )
    if args.summary_json is not None:
        args.summary_json.parent.mkdir(parents=True, exist_ok=True)
        args.summary_json.write_text(json.dumps(s, indent=2) + "\n", encoding="utf-8")
    errs = s["errors"]
    assert isinstance(errs, list)
    checked_assets, checked_eng = s["checked_assets"], s["checked_engine_assets"]
    assert isinstance(checked_assets, list) and isinstance(checked_eng, list)
    if s["status"] == STATUS_PASS:
        fb = "ok" if s["fallback_checked"] else "skipped"
        eng = f", engines={len(checked_eng)}" if s["engines_checked"] else ""
        print(
            f"PASS: R2 engine mirror smoke ({len(checked_eng)} checked, {float(s['elapsed_seconds'] or 0):.2f}s)"
            if args.engines_only else
            f"PASS: R2 release smoke v{s['version']} ({len(checked_assets)} checked, fallback={fb}{eng}, {float(s['elapsed_seconds'] or 0):.2f}s)"
        )
        return EXIT_PASS
    if s["status"] == STATUS_SKIPPED_OFFLINE:
        print(f"SKIPPED_OFFLINE: {'; '.join(str(e) for e in errs)}", file=sys.stderr)
        return EXIT_SKIPPED_OFFLINE
    lbl = "R2 engine mirror smoke" if args.engines_only else "R2 release smoke"
    print(f"FAIL: {lbl} ({len(errs)} error(s)):\n" + "\n".join(f"  - {e}" for e in errs), file=sys.stderr)
    return EXIT_FAIL


if __name__ == "__main__":
    raise SystemExit(main())
