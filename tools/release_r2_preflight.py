#!/usr/bin/env python3
"""Read-only Cloudflare R2 capacity, access-condition, and public CDN preflight for releases."""

from __future__ import annotations

import argparse
import json
import os
import re
import sys
import tempfile
from collections.abc import Sequence
from datetime import datetime, timezone
from pathlib import Path
from urllib import error as url_error, parse as url_parse, request as url_request

_TOOLS_DIR = str(Path(__file__).resolve().parent)
if _TOOLS_DIR not in sys.path:
    sys.path.insert(0, _TOOLS_DIR)

import ensure_r2_cors as cors
import publish_r2_release as publisher
import r2_account_budget as budget
import release_backfill as backfill
import release_r2_smoke as smoke

DEFAULT_ESTIMATED_RELEASE_BYTES = 1_000_000_000
DEFAULT_METADATA_OVERHEAD_BYTES = 65_536
_STAGING_PREFIX = "engines/staging/"
_ACCOUNT_ID_RE = re.compile(r"^[A-Za-z0-9_-]+$")
_LOCAL_HOSTS = frozenset({"127.0.0.1", "localhost", "::1"})
_CANDIDATE_IGNORED_ASSETS = frozenset({"candidate-manifest.json"})
_USER_AGENT = "inferyard-r2-preflight/1.0"
_VALID_MODES = frozenset({"estimate", "candidate", "release"})
_STATUS_PASS, _STATUS_FAIL = "PASS", "FAIL"


def _default_now() -> datetime:
    return datetime.now(timezone.utc)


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


def _manifest_assets_total_bytes(doc: dict[str, budget.JsonData] | None) -> int | None:
    if not isinstance(doc, dict) or not isinstance(raw_assets := doc.get("assets"), list) or not raw_assets:
        return None
    total = 0
    for item in raw_assets:
        if not isinstance(item, dict) or isinstance(sz := item.get("size"), bool) or not isinstance(sz, int) or sz <= 0:
            return None
        total += sz
    return total


def _build_plan_for_mode(
    *, mode: str, tag: str, assets_dir: Path, manifest_path: Path | None,
    install_sh: Path, install_ps1: Path, tmp_dir: Path,
) -> list[publisher.UploadSpec]:
    ignored = _CANDIDATE_IGNORED_ASSETS if mode == "candidate" else frozenset()
    effective_manifest = manifest_path
    if effective_manifest is None:
        if mode == "release":
            raise ValueError("release preflight requires --manifest")
        assets = publisher.collect_release_assets(assets_dir, ignore_names=ignored)
        synthetic = {
            "tag_name": tag, "name": tag, "body": f"Candidate preflight for {tag}\n",
            "html_url": f"https://github.com/evolocal/inferyard/releases/tag/{tag}",
            "draft": False, "prerelease": False,
            "published_at": _default_now().strftime("%Y-%m-%dT%H:%M:%SZ"),
            "assets": [
                {
                    "name": p.name, "size": p.stat().st_size,
                    "browser_download_url": f"https://updates.evolocal.ai/releases/{tag}/{p.name}",
                    "fallback_download_url": f"https://github.com/evolocal/inferyard/releases/download/{tag}/{p.name}",
                }
                for p in assets
            ],
        }
        effective_manifest = tmp_dir / "latest.json"
        effective_manifest.write_text(json.dumps(synthetic, indent=2) + "\n", encoding="utf-8")
    return publisher.build_upload_plan(
        tag=tag, assets_dir=assets_dir, manifest_path=effective_manifest,
        install_sh=install_sh, install_ps1=install_ps1, ignore_asset_names=ignored,
    )


def _check_bucket_cors_read_only(
    bucket: str, endpoint_url: str, *, origin: str = "*", runner: budget.Runner = budget._default_runner,
) -> tuple[str, str]:
    res = runner(["aws", "s3api", "get-bucket-cors", "--bucket", bucket, "--endpoint-url", endpoint_url])
    if res.returncode == 0:
        try:
            payload: budget.JsonData = json.loads(res.stdout or "{}")
        except json.JSONDecodeError as exc:
            return "error", f"invalid GetBucketCors JSON: {exc}"
        raw_rules = payload.get("CORSRules", []) if isinstance(payload, dict) else []
        _, needs_change = cors.merge_public_read_cors([r for r in raw_rules if isinstance(r, dict)], origin=origin)
        return ("configured", "") if not needs_change else ("missing_rule", "R2 bucket CORS lacks public GET/HEAD rule")
    detail = f"{res.stderr or ''}\n{res.stdout or ''}".strip()
    if "NoSuchCORSConfiguration" in detail:
        return "missing_config", "R2 bucket has NoSuchCORSConfiguration"
    if cors._is_access_denied(detail):
        return "access_denied_fallback", "R2 credentials lack GetBucketCors; relying on #949 public CORS probe fallback"
    return "error", f"GetBucketCors failed: {detail}"


def _check_public_channel(
    *, manifest_url: str, engines_manifest_url: str, r2_tag: str | None,
    allow_bootstrap: bool, check_engines: bool, timeout: float,
    opener: smoke.UrlOpener | None, http_probe: cors.HttpProbe,
) -> tuple[dict[str, budget.JsonData], list[str]]:
    errors: list[str] = []
    cors_results: dict[str, budget.JsonData] = {}
    installers_ok: dict[str, budget.JsonData] = {}
    public_tag: str | None = None
    public_doc: dict[str, budget.JsonData] | None = None
    update_base = smoke.derive_update_base(manifest_url)

    status, body, err = _http_get_bytes(manifest_url, timeout=timeout, opener=opener)
    if status == 404 and r2_tag is None and allow_bootstrap:
        return {"bootstrap": True, "public_tag": None, "public_manifest_assets_bytes": None, "cors": {}, "installers": {}, "engines_smoke": {}}, []
    if status != 200 or not body:
        errors.append(f"public latest.json unreachable ({manifest_url}): {err or f'HTTP {status}'}")
    else:
        parsed_doc, j_err = smoke._decode_json(body, "public latest.json")
        if j_err or not isinstance(parsed_doc, dict):
            errors.append(j_err or "public latest.json root must be a JSON object")
        else:
            public_doc = parsed_doc
            parsed_tag, _, _, m_errs = smoke.parse_manifest(parsed_doc)
            errors.extend(f"public latest.json: {msg}" for msg in m_errs)
            public_tag = parsed_tag or None
            if r2_tag is not None and public_tag != r2_tag:
                errors.append(f"public CDN latest.json drift: r2={r2_tag!r} public={public_tag!r}")

    probe_urls = [manifest_url]
    if public_tag:
        probe_urls.append(f"{update_base}/releases/{public_tag}/SHA256SUMS")
    if check_engines:
        probe_urls.append(smoke.derive_verified_engines_url(
            verified_engines_url=None, update_base=update_base,
            engines_manifest_url=engines_manifest_url, manifest_url=manifest_url, engines_only=False,
        ))
    for url in probe_urls:
        ok, detail = cors.verify_public_cors(url, http_probe=http_probe)
        cors_results[url] = {"ok": ok, "error": detail}
        if not ok:
            errors.append(f"public CORS preflight failed ({url}): {detail}")

    for script_name in ("install.sh", "install.ps1"):
        surl = f"{update_base}/{script_name}"
        s_status, s_body, s_err = _http_get_bytes(surl, timeout=timeout, opener=opener)
        ok = s_status == 200 and bool(s_body.strip())
        installers_ok[script_name] = {"ok": ok, "status": s_status, "bytes": len(s_body)}
        if not ok:
            errors.append(f"public installer unreachable or empty ({surl}): {s_err or f'HTTP {s_status}'}")

    engines_smoke: dict[str, budget.JsonData] = {}
    if check_engines:
        engines_smoke = smoke.run_smoke(engines_only=True, engines_manifest_url=engines_manifest_url, timeout=timeout, opener=opener)
        if engines_smoke.get("status") != smoke.STATUS_PASS:
            raw_errs = engines_smoke.get("errors")
            errors.extend(f"public engine mirror: {item}" for item in raw_errs) if isinstance(raw_errs, list) else errors.append("public engine mirror preflight failed")

    return {
        "bootstrap": False, "public_tag": public_tag,
        "public_manifest_assets_bytes": _manifest_assets_total_bytes(public_doc),
        "cors": cors_results, "installers": installers_ok, "engines_smoke": engines_smoke,
    }, errors


def _all_public_cors_verified(public_report: dict[str, budget.JsonData]) -> bool:
    raw_map = public_report.get("cors")
    return isinstance(raw_map, dict) and bool(raw_map) and all(
        isinstance(entry, dict) and entry.get("ok") is True for entry in raw_map.values()
    )


def _compute_peak_and_plan(
    *, mode: str, clean_tag: str, clean_bucket: str, clean_endpoint: str,
    r2_manifest: dict[str, budget.JsonData] | None, r2_tag: str | None,
    existing_rel_objs: list[budget.S3Object], public_report: dict[str, budget.JsonData],
    assets_dir: Path | None, manifest_path: Path | None, install_sh: Path | None, install_ps1: Path | None,
    estimated_release_bytes: int | None, runner: budget.Runner,
) -> tuple[int, dict[str, budget.JsonData]]:
    if mode == "estimate":
        pub_raw = public_report.get("public_manifest_assets_bytes")
        base_b = estimated_release_bytes or _manifest_assets_total_bytes(r2_manifest) or (pub_raw if isinstance(pub_raw, int) else None) or DEFAULT_ESTIMATED_RELEASE_BYTES
        overhead = (
            (install_sh.stat().st_size if install_sh and install_sh.is_file() else DEFAULT_METADATA_OVERHEAD_BYTES // 2)
            + (install_ps1.stat().st_size if install_ps1 and install_ps1.is_file() else DEFAULT_METADATA_OVERHEAD_BYTES // 2)
        )
        pfx = f"releases/{clean_tag}/"
        existing_b = sum(o.size for o in existing_rel_objs if o.key.startswith(pfx))
        peak_b = max(0, base_b + overhead - existing_b)
        return peak_b, {
            "kind": "estimate", "estimated_full_release_bytes": base_b + overhead,
            "existing_target_release_bytes": existing_b, "peak_upload_bytes": peak_b,
            "reused_immutable_count": sum(1 for o in existing_rel_objs if o.key.startswith(pfx)), "pending_upload_count": None,
        }
    if assets_dir is None or install_sh is None or install_ps1 is None:
        raise ValueError(f"{mode} preflight requires --assets-dir, --install-sh, and --install-ps1")
    with tempfile.TemporaryDirectory(prefix="inferyard-r2-preflight-") as tmp:
        full_plan = _build_plan_for_mode(
            mode=mode, tag=clean_tag, assets_dir=assets_dir, manifest_path=manifest_path,
            install_sh=install_sh, install_ps1=install_ps1, tmp_dir=Path(tmp),
        )
        if r2_manifest is not None and r2_tag == clean_tag and manifest_path is not None:
            exp_doc: budget.JsonData = json.loads(manifest_path.read_text(encoding="utf-8"))
            if not isinstance(exp_doc, dict):
                raise ValueError("manifest must be a JSON object")
            backfill._validate_same_version_manifest(r2_manifest, exp_doc, clean_tag)
        pending = backfill.pending_uploads(clean_bucket, clean_endpoint, clean_tag, full_plan, runner=runner)
        if r2_tag == clean_tag:
            inst = {o.key: o.size for o in budget.list_bucket_objects(clean_bucket, clean_endpoint, prefix="install.", runner=runner) if o.key in ("install.sh", "install.ps1")}
            pfx = f"releases/{clean_tag}/"
            pending = [s for s in pending if s.key.startswith(pfx) or (s.key in ("install.sh", "install.ps1") and inst.get(s.key, 0) <= 0)]
        peak_b = publisher.peak_upload_bytes(pending, clean_bucket, clean_endpoint, runner=runner) if pending else 0
        reused = [s.key for s in full_plan if s not in pending and s.key.startswith(f"releases/{clean_tag}/")]
        return peak_b, {
            "kind": "exact", "full_plan_count": len(full_plan), "pending_upload_count": len(pending),
            "pending_upload_keys": [s.key for s in pending], "reused_immutable_count": len(reused),
            "reused_immutable_keys": reused, "peak_upload_bytes": peak_b, "already_complete": not pending and r2_tag == clean_tag,
        }


def run_preflight(
    *, mode: str, tag: str, bucket: str = "", endpoint_url: str = "", account_id: str | None = None,
    api_token: str | None = None, assets_dir: Path | None = None, manifest_path: Path | None = None,
    install_sh: Path | None = None, install_ps1: Path | None = None,
    public_manifest_url: str = smoke.DEFAULT_MANIFEST_URL, engines_manifest_url: str = smoke.DEFAULT_ENGINES_MANIFEST_URL,
    soft_limit_gb: float = budget.DEFAULT_SOFT_LIMIT_GB, hard_limit_gb: float = budget.DEFAULT_HARD_LIMIT_GB,
    staging_reserve_gb: float = budget.DEFAULT_STAGING_RESERVE_GB, engine_reserve_gb: float = budget.DEFAULT_ENGINE_SYNC_RESERVE_GB,
    estimated_release_bytes: int | None = None, public_only: bool = False, allow_bootstrap: bool = False,
    check_engines: bool = True, require_env_secrets: bool = False, timeout: float = 15.0,
    runner: budget.Runner = budget._default_runner, api_fetcher: budget.ApiFetcher = budget._default_cf_api_fetcher,
    opener: smoke.UrlOpener | None = None, http_probe: cors.HttpProbe = cors._default_http_probe,
) -> dict[str, budget.JsonData]:
    """Run strictly read-only R2 capacity, access-condition, version-safety, and public CDN preflight."""
    if mode not in _VALID_MODES:
        raise ValueError(f"invalid preflight mode: {mode!r}")
    if public_only and mode == "release":
        raise ValueError("release mode forbids public_only; full account audit and R2 access checks are mandatory")
    clean_tag = tag.strip()
    target_ver = backfill._version(clean_tag)
    if timeout <= 0:
        raise ValueError(f"timeout must be > 0 (got {timeout!r})")
    for label, url in (("public_manifest_url", public_manifest_url), ("engines_manifest_url", engines_manifest_url)):
        if not smoke.is_safe_url(url):
            raise ValueError(f"unsafe {label}: {url!r}")
    staging_cap = budget.nonneg_gb_to_bytes(staging_reserve_gb, "staging_reserve_gb")
    engine_cap = budget.nonneg_gb_to_bytes(engine_reserve_gb, "engine_reserve_gb")
    if estimated_release_bytes is not None and estimated_release_bytes <= 0:
        raise ValueError(f"estimated_release_bytes must be positive (got {estimated_release_bytes!r})")

    errors, warnings, verified_read_checks = list[str](), list[str](), list[str]()
    r2_tag: str | None = None
    r2_manifest: dict[str, budget.JsonData] | None = None
    verdict_doc: dict[str, budget.JsonData] = {}
    upload_plan_summary: dict[str, budget.JsonData] = {}
    cors_state = "skipped_public_only" if public_only else "unchecked"
    reclaimable_old_bytes = existing_staging_bytes = effective_reserve_bytes = 0
    clean_bucket = clean_endpoint = ""
    clean_account = (account_id or "").strip()
    r2_ready = False

    if not public_only:
        missing = [
            name for name, ok in (
                ("R2_BUCKET", bool(bucket.strip())),
                ("R2_ENDPOINT_URL", bool(endpoint_url.strip())),
                ("R2_ACCOUNT_ID", bool(clean_account) and _ACCOUNT_ID_RE.fullmatch(clean_account) is not None),
                *((e, bool(os.environ.get(e, "").strip())) for e in (("AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY") if require_env_secrets else ())),
            ) if not ok
        ]
        if missing:
            errors.append(f"missing or invalid required R2 configuration: {', '.join(missing)}")
        else:
            clean_bucket, clean_endpoint = budget.validate_bucket(bucket), budget.validate_endpoint_url(endpoint_url)
            verified_read_checks.append("r2_secrets_present")
            try:
                r2_manifest = budget.read_s3_json_object(clean_bucket, clean_endpoint, "latest.json", runner=runner)
                verified_read_checks.append("target_bucket_get_latest_manifest")
                r2_ready = True
            except (budget.AccountBudgetError, ValueError) as exc:
                errors.append(f"R2 latest.json read failed (fail-closed): {exc}")
            if r2_manifest is not None:
                raw_remote = r2_manifest.get("tag_name")
                r2_tag = raw_remote.strip() if isinstance(raw_remote, str) and raw_remote.strip() else None
                try:
                    r2_ver = backfill._version(r2_tag)
                except ValueError as exc:
                    errors.append(f"invalid existing R2 latest.json tag_name ({r2_tag!r}): {exc}")
                    r2_ready = False
                else:
                    if r2_ver > target_ver:
                        errors.append(f"refusing to downgrade R2 release from {r2_tag} to {clean_tag}")
                        r2_ready = False
            elif r2_ready and not allow_bootstrap:
                errors.append("existing R2 latest.json missing (pass --allow-bootstrap only for first-time initialization)")

    public_report, public_errors = _check_public_channel(
        manifest_url=public_manifest_url, engines_manifest_url=engines_manifest_url, r2_tag=r2_tag,
        allow_bootstrap=allow_bootstrap, check_engines=check_engines, timeout=timeout, opener=opener, http_probe=http_probe,
    )
    if not public_errors:
        verified_read_checks.append("public_cdn_channel_and_cors")
    errors.extend(public_errors)

    if r2_ready:
        cors_state, cors_detail = _check_bucket_cors_read_only(clean_bucket, clean_endpoint, runner=runner)
        pub_cors_ok = _all_public_cors_verified(public_report)
        if cors_state == "configured":
            verified_read_checks.append("bucket_cors_config_read")
        elif cors_state == "access_denied_fallback":
            if pub_cors_ok:
                verified_read_checks.append("cors_public_probe_fallback_949")
                warnings.append(cors_detail)
            else:
                errors.append(f"{cors_detail}, and live public CORS probes were not verified")
        elif cors_state in ("missing_config", "missing_rule") and pub_cors_ok:
            warnings.append(f"{cors_detail}; live public CORS probes passed")
        else:
            errors.append(cors_detail)

        try:
            staging_objs = budget.list_bucket_objects(clean_bucket, clean_endpoint, prefix=_STAGING_PREFIX, runner=runner)
            existing_staging_bytes = sum(o.size for o in staging_objs)
            verified_read_checks.append("target_bucket_list_objects")
            effective_reserve_bytes = budget.effective_account_reserve_bytes(
                existing_staging_bytes=existing_staging_bytes, staging_reserve_bytes=staging_cap, engine_reserve_bytes=engine_cap,
            )
            rel_objs = budget.list_bucket_objects(clean_bucket, clean_endpoint, prefix="releases/", runner=runner)
            reclaimable_old_bytes = budget.plan_release_prune(
                bucket=clean_bucket, objects=rel_objs, keep_releases=1, keep_tags=(clean_tag, *(t for t in (r2_tag,) if t)),
            ).reclaimable_bytes
            peak_bytes, upload_plan_summary = _compute_peak_and_plan(
                mode=mode, clean_tag=clean_tag, clean_bucket=clean_bucket, clean_endpoint=clean_endpoint,
                r2_manifest=r2_manifest, r2_tag=r2_tag, existing_rel_objs=rel_objs, public_report=public_report,
                assets_dir=assets_dir, manifest_path=manifest_path, install_sh=install_sh, install_ps1=install_ps1,
                estimated_release_bytes=estimated_release_bytes, runner=runner,
            )
            _, verdict = budget.measure_and_evaluate_budget(
                bucket=clean_bucket, endpoint_url=clean_endpoint, net_delta_bytes=peak_bytes,
                reserve_bytes=effective_reserve_bytes, account_id=clean_account, api_token=api_token,
                soft_limit_gb=soft_limit_gb, hard_limit_gb=hard_limit_gb, runner=runner, api_fetcher=api_fetcher,
            )
            verified_read_checks.append("account_budget_audit")
            verdict_doc = budget.verdict_to_dict(verdict)
            if verdict.status == budget.STATUS_BLOCKED:
                shortfall = verdict.projected_bytes - verdict.hard_limit_bytes
                errors.append(
                    f"R2 account budget BLOCKED: projected={budget.format_gb(verdict.projected_bytes)} "
                    f"(account={budget.format_gb(verdict.account_total_bytes)} + peak_upload={budget.format_gb(peak_bytes)} "
                    f"+ reserve={budget.format_gb(effective_reserve_bytes)}) exceeds hard limit "
                    f"{budget.format_gb(verdict.hard_limit_bytes)} by {shortfall} B"
                )
            elif verdict.status == budget.STATUS_WARN:
                warnings.append(f"R2 account budget WARN: projected={budget.format_gb(verdict.projected_bytes)} exceeds soft limit {budget.format_gb(verdict.soft_limit_bytes)}")
        except (budget.AccountBudgetError, OSError, ValueError, json.JSONDecodeError) as exc:
            errors.append(f"R2 capacity and plan preflight failed (fail-closed): {exc}")
    elif public_only:
        if mode == "candidate" and assets_dir is not None and install_sh is not None and install_ps1 is not None:
            try:
                cand_assets = publisher.collect_release_assets(assets_dir, ignore_names=_CANDIDATE_IGNORED_ASSETS)
                cand_bytes = sum(p.stat().st_size for p in cand_assets) + install_sh.stat().st_size + install_ps1.stat().st_size
                upload_plan_summary = {
                    "kind": "public_candidate_bundle_only", "candidate_asset_count": len(cand_assets),
                    "candidate_bundle_bytes": cand_bytes, "r2_account_audit": "skipped_public_only",
                    "coverage_scope": "public_channel_and_candidate_bundle_only",
                }
            except (OSError, ValueError) as exc:
                errors.append(f"candidate bundle validation failed: {exc}")
        else:
            pub_raw = public_report.get("public_manifest_assets_bytes")
            est_b = estimated_release_bytes or (pub_raw if isinstance(pub_raw, int) else None) or DEFAULT_ESTIMATED_RELEASE_BYTES
            upload_plan_summary = {
                "kind": "public_estimate_only", "estimated_full_release_bytes": est_b + DEFAULT_METADATA_OVERHEAD_BYTES,
                "r2_account_audit": "skipped_public_only", "coverage_scope": "public_channel_only",
            }
        warnings.append("Running in --public-only mode without R2 write credentials: account-wide R2 capacity audit was NOT executed and remains enforced in trusted formal-release preflight.")

    return {
        "status": _STATUS_PASS if not errors else _STATUS_FAIL, "mode": mode, "tag": clean_tag, "public_only": public_only,
        "r2_latest_tag": r2_tag, "cors_config_state": cors_state, "existing_staging_bytes": existing_staging_bytes,
        "effective_reserve_bytes": effective_reserve_bytes, "reclaimable_old_release_bytes": reclaimable_old_bytes,
        "upload_plan": upload_plan_summary, "budget": verdict_doc, "public_channel": public_report,
        "permission_boundary": {
            "read_only_verified": list(verified_read_checks),
            "not_verifiable_read_only": ["s3_put_object", "s3_delete_object", "s3_put_bucket_cors", "github_release_write"],
            "write_permission_verified": False,
            "note": "Read-only preflight performs zero uploads or deletions; read success does not prove write permission.",
        },
        "warnings": warnings, "errors": errors,
    }


def _build_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(description=__doc__, allow_abbrev=False)
    p.add_argument("--mode", choices=sorted(_VALID_MODES), required=True)
    p.add_argument("--tag", required=True)
    for opt in ("--bucket", "--endpoint-url"):
        p.add_argument(opt, default="")
    p.add_argument("--account-id", default=None)
    for path_opt in ("--assets-dir", "--manifest", "--install-sh", "--install-ps1", "--summary-json"):
        p.add_argument(path_opt, type=Path, default=None)
    p.add_argument("--public-manifest-url", default=smoke.DEFAULT_MANIFEST_URL)
    p.add_argument("--engines-manifest-url", default=smoke.DEFAULT_ENGINES_MANIFEST_URL)
    p.add_argument("--soft-gb", type=float, default=budget.DEFAULT_SOFT_LIMIT_GB)
    p.add_argument("--hard-gb", type=float, default=budget.DEFAULT_HARD_LIMIT_GB)
    p.add_argument("--staging-reserve-gb", type=float, default=budget.DEFAULT_STAGING_RESERVE_GB)
    p.add_argument("--engine-reserve-gb", type=float, default=budget.DEFAULT_ENGINE_SYNC_RESERVE_GB)
    p.add_argument("--estimated-release-bytes", type=int, default=None)
    for flag in ("--public-only", "--allow-bootstrap", "--skip-engines"):
        p.add_argument(flag, action="store_true")
    p.add_argument("--timeout", type=float, default=15.0)
    return p


def main(
    argv: Sequence[str] | None = None, *, runner: budget.Runner = budget._default_runner,
    api_fetcher: budget.ApiFetcher = budget._default_cf_api_fetcher, opener: smoke.UrlOpener | None = None,
    http_probe: cors.HttpProbe = cors._default_http_probe,
) -> int:
    args = _build_parser().parse_args(list(argv) if argv is not None else None)
    try:
        summary = run_preflight(
            mode=str(args.mode), tag=str(args.tag), bucket=str(args.bucket), endpoint_url=str(args.endpoint_url),
            account_id=args.account_id, assets_dir=args.assets_dir, manifest_path=args.manifest,
            install_sh=args.install_sh, install_ps1=args.install_ps1,
            public_manifest_url=str(args.public_manifest_url), engines_manifest_url=str(args.engines_manifest_url),
            soft_limit_gb=float(args.soft_gb), hard_limit_gb=float(args.hard_gb),
            staging_reserve_gb=float(args.staging_reserve_gb), engine_reserve_gb=float(args.engine_reserve_gb),
            estimated_release_bytes=args.estimated_release_bytes, public_only=bool(args.public_only),
            allow_bootstrap=bool(args.allow_bootstrap), check_engines=not bool(args.skip_engines),
            require_env_secrets=not bool(args.public_only), timeout=float(args.timeout),
            runner=runner, api_fetcher=api_fetcher, opener=opener, http_probe=http_probe,
        )
    except (budget.AccountBudgetError, ValueError) as exc:
        print(f"FAIL: R2 preflight error: {exc}", file=sys.stderr)
        return 1
    if args.summary_json is not None:
        args.summary_json.parent.mkdir(parents=True, exist_ok=True)
        args.summary_json.write_text(json.dumps(summary, indent=2) + "\n", encoding="utf-8")
    for warn in summary["warnings"] if isinstance(summary["warnings"], list) else []:
        print(f"WARNING: {warn}", file=sys.stderr)
    if summary["status"] == _STATUS_PASS:
        print(f"PASS: R2 preflight [{summary['mode']}] {summary['tag']} (cors={summary['cors_config_state']}, write_permission_verified=false)")
        return 0
    errs = summary["errors"] if isinstance(summary["errors"], list) else []
    print(f"FAIL: R2 preflight [{summary['mode']}] {summary['tag']} ({len(errs)} error(s)):\n" + "\n".join(f"  - {e}" for e in errs), file=sys.stderr)
    return 1


if __name__ == "__main__":
    raise SystemExit(main())
