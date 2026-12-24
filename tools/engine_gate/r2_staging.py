"""Ephemeral Cloudflare R2 staging for fast, zero-proxy self-hosted runner downloads."""

from __future__ import annotations

import argparse
import json
import os
import platform
import re
import subprocess
import sys
import tempfile
import time
import urllib.parse
from collections.abc import Callable, Sequence
from concurrent.futures import ThreadPoolExecutor
from datetime import UTC, datetime, timedelta
from pathlib import Path

if __package__ in (None, ""):
    sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
    from engine_gate._util import DEFAULT_MANIFEST_PATH
    from engine_gate.cache import (
        DEFAULT_PREFETCH_MAX_BYTES,
        ArtifactDownloader,
        _default_download,
        collect_platform_prefetch_specs,
        default_cache_dir,
        ensure_cached_artifact,
    )
    from engine_gate.manifest import load_catalog
    from engine_gate.models import ArtifactSpec, JsonData, VerifiedCatalog, utc_now_iso
else:
    from ._util import DEFAULT_MANIFEST_PATH
    from .cache import (
        DEFAULT_PREFETCH_MAX_BYTES,
        ArtifactDownloader,
        _default_download,
        collect_platform_prefetch_specs,
        default_cache_dir,
        ensure_cached_artifact,
    )
    from .manifest import load_catalog
    from .models import ArtifactSpec, JsonData, VerifiedCatalog, utc_now_iso

STAGING_PREFIX = "engines/staging"
DEFAULT_PUBLIC_STAGING_BASE = "https://updates.evolocal.ai/engines/staging"
DEFAULT_STAGING_TOTAL_MAX_BYTES = 512 * 1024 * 1024
DEFAULT_BUDGETED_FILE_MAX_BYTES = 1500 * 1024 * 1024
DEFAULT_BUDGETED_TOTAL_MAX_BYTES = 2400 * 1024 * 1024
_STAGING_KEY_RE = re.compile(r"^engines/staging/([0-9a-f]{64})/([^/\\\x00]+)$")
_SHA256_RE = re.compile(r"^[0-9a-f]{64}$")

type AwsRunner = Callable[[list[str], dict[str, str], float], subprocess.CompletedProcess[str]]
type BudgetMeasurer = Callable[[str, str, str | None, float, float], tuple[int, int]]


def _default_budget_measurer(
    bucket: str, endpoint_url: str, account_id: str | None, soft_limit_gb: float, hard_limit_gb: float
) -> tuple[int, int]:
    tools_dir = str(Path(__file__).resolve().parents[1])
    if tools_dir not in sys.path:
        sys.path.insert(0, tools_dir)
    import r2_account_budget as budget

    usage, verdict = budget.measure_and_evaluate_budget(
        bucket=bucket, endpoint_url=endpoint_url, net_delta_bytes=0,
        account_id=account_id, soft_limit_gb=soft_limit_gb, hard_limit_gb=hard_limit_gb,
    )
    return usage.total_bytes, verdict.soft_limit_bytes


def _resolve_staging_caps(
    *,
    bucket: str,
    endpoint_url: str,
    account_id: str | None,
    soft_limit_gb: float,
    hard_limit_gb: float,
    max_file_bytes: int,
    max_total_bytes: int,
    budget_measurer: BudgetMeasurer | None,
) -> tuple[int, int]:
    if not account_id and budget_measurer is None:
        return min(max_file_bytes, DEFAULT_PREFETCH_MAX_BYTES), min(max_total_bytes, DEFAULT_STAGING_TOTAL_MAX_BYTES)
    measurer = budget_measurer or _default_budget_measurer
    try:
        used_bytes, soft_bytes = measurer(bucket, endpoint_url, account_id, soft_limit_gb, hard_limit_gb)
    except (OSError, RuntimeError, ValueError, subprocess.SubprocessError) as exc:
        print(
            f"[r2-stage] warning: R2 account budget check unavailable ({exc}); "
            "falling back to conservative staging caps",
            file=sys.stderr,
        )
        return min(max_file_bytes, DEFAULT_PREFETCH_MAX_BYTES), min(max_total_bytes, DEFAULT_STAGING_TOTAL_MAX_BYTES)
    headroom = max(0, int(soft_bytes) - int(used_bytes))
    eff_total = min(max_total_bytes, headroom)
    print(
        f"[r2-stage] budget guard: used={used_bytes / 1e9:.3f} GB, soft={soft_bytes / 1e9:.3f} GB, "
        f"headroom={headroom / 1e9:.3f} GB, effective_cap={eff_total / 1e9:.3f} GB",
        file=sys.stderr,
    )
    return max_file_bytes, eff_total


def _default_aws_runner(cmd: list[str], env: dict[str, str], timeout_s: float) -> subprocess.CompletedProcess[str]:
    return subprocess.run(cmd, env=env, capture_output=True, text=True, timeout=timeout_s, check=False)


def _aws_env(base_env: dict[str, str] | None = None) -> dict[str, str]:
    env = dict(os.environ if base_env is None else base_env)
    env["AWS_DEFAULT_REGION"] = "auto"
    env["AWS_REQUEST_CHECKSUM_CALCULATION"] = "when_required"
    env["AWS_RESPONSE_CHECKSUM_VALIDATION"] = "when_required"
    return env


def is_valid_staging_key(key: str) -> bool:
    """Return True only for immutable content-addressed keys strictly under engines/staging/."""
    match = _STAGING_KEY_RE.fullmatch(key.strip())
    if not match:
        return False
    filename = match.group(2)
    return filename not in {".", ".."} and not filename.startswith(".")


def _validated_staging_base(raw_base: str, allowed_mirror_base: str) -> str:
    cleaned = raw_base.strip().rstrip("/")
    parsed = urllib.parse.urlparse(cleaned)
    allowed_host = (urllib.parse.urlparse(allowed_mirror_base.strip()).hostname or "updates.evolocal.ai").lower()
    if (
        parsed.scheme != "https"
        or parsed.username is not None
        or parsed.password is not None
        or not parsed.hostname
        or parsed.hostname.lower() != allowed_host
        or not parsed.path.startswith(f"/{STAGING_PREFIX}")
    ):
        raise ValueError(f"rejected untrusted staging base URL: {raw_base!r}")
    return cleaned


def _allowed_artifacts_for_os(catalog: VerifiedCatalog, host_os: str) -> dict[tuple[str, str], ArtifactSpec]:
    prefix = f"{host_os.strip().lower()}/"
    allowed: dict[tuple[str, str], ArtifactSpec] = {}

    def _record(art: ArtifactSpec) -> None:
        sha = art.sha256.strip().lower()
        name = Path(art.filename.strip()).name
        if _SHA256_RE.fullmatch(sha) and name and name not in {".", ".."}:
            allowed[(sha, name)] = art

    for rel in catalog.all_releases():
        matched = [b for b in rel.builds if b.platform.lower().startswith(prefix)]
        if not matched:
            continue
        if rel.source is not None:
            _record(rel.source)
        for build in matched:
            for art in build.artifacts:
                _record(art)
            for ref in build.runtime_refs:
                if (rt := catalog.shared_runtimes.get(ref)) is not None:
                    _record(rt)
    return allowed


def _s3_head_matches(
    *, bucket: str, key: str, expected_bytes: int, endpoint_url: str, env: dict[str, str],
    timeout_s: float, aws_runner: AwsRunner,
) -> bool:
    cmd = [
        "aws", "s3api", "head-object", "--bucket", bucket, "--key", key,
        "--endpoint-url", endpoint_url, "--output", "json",
    ]
    try:
        res = aws_runner(cmd, env, min(timeout_s, 20.0))
        if res.returncode != 0 or not res.stdout.strip():
            return False
        info = json.loads(res.stdout)
        return isinstance(info, dict) and int(info.get("ContentLength") or -1) == expected_bytes
    except (OSError, ValueError, subprocess.SubprocessError):
        return False


def _s3_upload_file(
    local_path: Path, *, bucket: str, key: str, endpoint_url: str, env: dict[str, str],
    deadline: float, aws_runner: AwsRunner,
) -> bool:
    size = local_path.stat().st_size
    rem = deadline - time.monotonic()
    if rem <= 2.0:
        return False
    if _s3_head_matches(bucket=bucket, key=key, expected_bytes=size, endpoint_url=endpoint_url, env=env, timeout_s=rem, aws_runner=aws_runner):
        return True
    cmd = [
        "aws", "s3", "cp", str(local_path), f"s3://{bucket}/{key}",
        "--endpoint-url", endpoint_url, "--no-progress",
        "--cache-control", "public, max-age=86400",
    ]
    for attempt in range(1, 4):
        rem = deadline - time.monotonic()
        if rem <= 2.0:
            return False
        try:
            res = aws_runner(cmd, env, min(180.0, rem))
            if res.returncode == 0:
                return True
            err = (res.stderr or res.stdout).strip()[:200]
            print(f"[r2-stage] upload attempt {attempt} failed for {key}: {err}", file=sys.stderr)
        except (OSError, subprocess.SubprocessError) as exc:
            print(f"[r2-stage] upload attempt {attempt} error for {key}: {exc}", file=sys.stderr)
        backoff = float(min(2 ** (attempt - 1), 4))
        if attempt < 3 and (deadline - time.monotonic()) > backoff:
            time.sleep(backoff)
    return False


def select_staging_platforms(dispatch: dict[str, JsonData]) -> tuple[str, ...]:
    """Select self-hosted OS prefixes that benefit from Cloudflare R2 staging."""
    prefixes: list[str] = []
    if bool(dispatch.get("run_windows")):
        prefixes.append("windows/")
    if bool(dispatch.get("run_linux")) and dispatch.get("linux_runner") != "ubuntu-24.04":
        prefixes.append("linux/")
    return tuple(prefixes)


def stage_candidates_to_r2(
    base_catalog: VerifiedCatalog,
    candidate_catalog: VerifiedCatalog,
    *,
    platform_prefixes: Sequence[str],
    changed_tracks: Sequence[str],
    out_manifest: Path,
    bucket: str,
    endpoint_url: str,
    public_staging_base: str = DEFAULT_PUBLIC_STAGING_BASE,
    tracks: Sequence[str] = (),
    force_all: bool = False,
    max_file_bytes: int = DEFAULT_PREFETCH_MAX_BYTES,
    max_total_bytes: int = DEFAULT_STAGING_TOTAL_MAX_BYTES,
    account_id: str | None = None,
    soft_limit_gb: float = 7.5,
    hard_limit_gb: float = 9.0,
    download_timeout_s: float = 300.0,
    upload_timeout_s: float = 300.0,
    workers: int = 4,
    downloader: ArtifactDownloader = _default_download,
    aws_runner: AwsRunner = _default_aws_runner,
    budget_measurer: BudgetMeasurer | None = None,
) -> list[dict[str, JsonData]]:
    """Fetch bounded candidate artifacts on GitHub-hosted runner and upload to ephemeral R2 staging."""
    staging_base = _validated_staging_base(public_staging_base, candidate_catalog.mirror_base)
    env = _aws_env()
    eff_file_cap, eff_total_cap = _resolve_staging_caps(
        bucket=bucket, endpoint_url=endpoint_url, account_id=account_id,
        soft_limit_gb=soft_limit_gb, hard_limit_gb=hard_limit_gb,
        max_file_bytes=max_file_bytes, max_total_bytes=max_total_bytes,
        budget_measurer=budget_measurer,
    )
    staged_items: list[dict[str, JsonData]] = []
    candidates: dict[str, tuple[int, ArtifactSpec]] = {}
    key_oses: dict[str, list[str]] = {}

    for prefix_idx, prefix in enumerate(platform_prefixes):
        host_os = prefix.rstrip("/").lower()
        specs = collect_platform_prefetch_specs(
            base_catalog, candidate_catalog,
            platform_prefix=prefix, tracks=tracks, changed_tracks=changed_tracks,
            force_all=force_all, max_bytes=eff_file_cap,
        )
        for art in specs:
            sha = art.sha256.strip().lower()
            fname = Path(art.filename.strip()).name
            key = f"{STAGING_PREFIX}/{sha}/{fname}"
            if not is_valid_staging_key(key):
                continue
            key_oses.setdefault(key, [])
            if host_os not in key_oses[key]:
                key_oses[key].append(host_os)
            candidates.setdefault(key, (prefix_idx, art))

    planned_specs: list[tuple[str, ArtifactSpec]] = []
    planned_bytes = 0
    ordered_candidates = sorted(
        candidates.items(), key=lambda pair: (pair[1][0], max(0, int(pair[1][1].bytes)), pair[0])
    )
    for key, (_prefix_idx, art) in ordered_candidates:
        est_size = max(0, int(art.bytes))
        if est_size > eff_file_cap or (planned_bytes + est_size) > eff_total_cap:
            print(f"[r2-stage] skipping {Path(art.filename).name} ({est_size} B): exceeds total staging cap ({eff_total_cap} B)", file=sys.stderr)
            continue
        planned_bytes += est_size
        planned_specs.append((key, art))

    dl_budget = max(1.0, float(download_timeout_s))
    dl_deadline = time.monotonic() + dl_budget
    ul_deadline = dl_deadline + max(1.0, float(upload_timeout_s))
    total_uploaded_bytes = 0

    if planned_specs:
        with tempfile.TemporaryDirectory(prefix="inferyard-r2-stage-") as tmp:
            tmp_root = Path(tmp)
            pool_size = max(1, min(int(workers), len(planned_specs)))
            per_dl_timeout = min(180.0, dl_budget)

            def _fetch_one(pair: tuple[str, ArtifactSpec]) -> tuple[str, Path] | None:
                key, art = pair
                try:
                    path = ensure_cached_artifact(
                        art.url, sha256=art.sha256, filename=art.filename, cache_dir=tmp_root,
                        mirror_base=candidate_catalog.mirror_base, tier2_mirror=art.tier2_mirror,
                        timeout_s=per_dl_timeout, deadline=dl_deadline, downloader=downloader,
                    )
                    return key, path
                except (OSError, RuntimeError, ValueError) as exc:
                    print(f"[r2-stage] warning: skipped {art.filename}: {exc}", file=sys.stderr)
                    return None

            with ThreadPoolExecutor(max_workers=pool_size) as pool:
                fetched = [item for item in pool.map(_fetch_one, planned_specs) if item is not None]

            for key, local_path in fetched:
                size = local_path.stat().st_size
                if size > eff_file_cap or (total_uploaded_bytes + size) > eff_total_cap:
                    print(f"[r2-stage] skipping {local_path.name} ({size} B): actual size exceeds cap", file=sys.stderr)
                    local_path.unlink(missing_ok=True)
                    continue
                if not _s3_upload_file(
                    local_path, bucket=bucket, key=key, endpoint_url=endpoint_url,
                    env=env, deadline=ul_deadline, aws_runner=aws_runner,
                ):
                    local_path.unlink(missing_ok=True)
                    continue
                local_path.unlink(missing_ok=True)
                total_uploaded_bytes += size
                sha, fname = local_path.parent.name.lower(), local_path.name
                for host_os in key_oses[key]:
                    staged_items.append({
                        "sha256": sha, "filename": fname, "os": host_os,
                        "key": key, "bytes": size,
                    })

    out_manifest.parent.mkdir(parents=True, exist_ok=True)
    out_manifest.write_text(
        json.dumps(
            {"schema_version": 1, "generated_at": utc_now_iso(), "staging_base": staging_base, "items": staged_items},
            indent=2, ensure_ascii=False,
        ) + "\n",
        encoding="utf-8",
    )
    return staged_items


def warm_host_from_r2_staging(
    candidate_catalog: VerifiedCatalog,
    staged_manifest: Path,
    cache_dir: Path,
    *,
    host_os: str | None = None,
    timeout_s: float = 480.0,
    downloader: ArtifactDownloader = _default_download,
) -> int:
    """Download SHA256-verified candidate artifacts for this OS from R2 staging into persistent cache."""
    if not staged_manifest.is_file():
        return 0
    raw = json.loads(staged_manifest.read_text(encoding="utf-8"))
    if not isinstance(raw, dict) or not isinstance(raw.get("items"), list):
        return 0
    staging_base = _validated_staging_base(
        str(raw.get("staging_base") or DEFAULT_PUBLIC_STAGING_BASE),
        candidate_catalog.mirror_base,
    )
    target_os = (host_os or platform.system()).strip().lower()
    allowed = _allowed_artifacts_for_os(candidate_catalog, target_os)
    if not allowed:
        return 0

    budget = max(1.0, float(timeout_s))
    deadline = time.monotonic() + budget
    warmed = 0
    for item in raw["items"]:
        if not isinstance(item, dict):
            continue
        if str(item.get("os") or "").strip().lower() != target_os:
            continue
        sha = str(item.get("sha256") or "").strip().lower()
        fname = Path(str(item.get("filename") or "").strip()).name
        if (sha, fname) not in allowed:
            continue
        rem = deadline - time.monotonic()
        if rem <= 0.05:
            print(f"[r2-warm] timeout budget exhausted after warming {warmed} artifact(s)", file=sys.stderr)
            break
        url = f"{staging_base}/{sha}/{fname}"
        try:
            ensure_cached_artifact(
                url, sha256=sha, filename=fname, cache_dir=cache_dir,
                tier2_mirror=False, timeout_s=min(240.0, rem), deadline=deadline,
                downloader=downloader,
            )
            warmed += 1
        except (OSError, RuntimeError, ValueError) as exc:
            print(f"[r2-warm] warning: skipped {fname} from R2 staging: {exc}", file=sys.stderr)
    return warmed


def cleanup_r2_staging(
    staged_manifest: Path | None,
    *,
    bucket: str,
    endpoint_url: str,
    extra_keys: Sequence[str] = (),
    max_age_hours: int = 24,
    now: datetime | None = None,
    aws_runner: AwsRunner = _default_aws_runner,
) -> int:
    """Delete staged objects from this run plus orphaned staging objects older than max_age_hours."""
    env = _aws_env()
    keys_to_delete: set[str] = {k.strip() for k in extra_keys if is_valid_staging_key(k)}
    if staged_manifest is not None and staged_manifest.is_file():
        raw = json.loads(staged_manifest.read_text(encoding="utf-8"))
        items = raw.get("items") if isinstance(raw, dict) else []
        if isinstance(items, list):
            for item in items:
                key = str(item.get("key") or "").strip() if isinstance(item, dict) else ""
                if is_valid_staging_key(key):
                    keys_to_delete.add(key)

    cutoff = (now.astimezone(UTC) if now is not None else datetime.now(UTC)) - timedelta(hours=max(1, int(max_age_hours)))
    list_cmd = [
        "aws", "s3api", "list-objects-v2", "--bucket", bucket,
        "--prefix", f"{STAGING_PREFIX}/", "--endpoint-url", endpoint_url, "--output", "json",
    ]
    try:
        res = aws_runner(list_cmd, env, 30.0)
        if res.returncode == 0 and res.stdout.strip():
            payload = json.loads(res.stdout)
            for obj in payload.get("Contents") or []:
                if not isinstance(obj, dict):
                    continue
                key = str(obj.get("Key") or "").strip()
                mod_raw = str(obj.get("LastModified") or "").strip()
                if not is_valid_staging_key(key) or not mod_raw:
                    continue
                try:
                    mod_dt = datetime.fromisoformat(mod_raw.replace("Z", "+00:00"))
                    if mod_dt <= cutoff:
                        keys_to_delete.add(key)
                except ValueError:
                    continue
    except (OSError, ValueError, subprocess.SubprocessError) as exc:
        print(f"[r2-cleanup] warning: failed to list stale staging objects: {exc}", file=sys.stderr)

    deleted = 0
    for key in sorted(keys_to_delete):
        if not is_valid_staging_key(key):
            continue
        del_cmd = [
            "aws", "s3api", "delete-object", "--bucket", bucket, "--key", key,
            "--endpoint-url", endpoint_url,
        ]
        try:
            res = aws_runner(del_cmd, env, 30.0)
            if res.returncode == 0:
                deleted += 1
            else:
                print(f"[r2-cleanup] warning: failed to delete {key}: {(res.stderr or res.stdout).strip()[:160]}", file=sys.stderr)
        except (OSError, subprocess.SubprocessError) as exc:
            print(f"[r2-cleanup] warning: delete error for {key}: {exc}", file=sys.stderr)
    return deleted


def _build_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(description="Ephemeral Cloudflare R2 staging for engine-gate candidate artifacts.")
    sub = p.add_subparsers(dest="command", required=True)

    s = sub.add_parser("stage", help="Download bounded changed artifacts and upload to R2 engines/staging/.")
    s.add_argument("--base", type=Path, default=DEFAULT_MANIFEST_PATH)
    s.add_argument("--candidate", type=Path, required=True)
    s.add_argument("--diff", type=Path, required=True)
    s.add_argument("--dispatch", type=Path, required=True)
    s.add_argument("--out-manifest", type=Path, required=True)
    s.add_argument("--bucket", required=True)
    s.add_argument("--endpoint-url", required=True)
    s.add_argument("--public-base", default=DEFAULT_PUBLIC_STAGING_BASE)
    s.add_argument("--account-id", default=None)
    s.add_argument("--soft-gb", type=float, default=7.5)
    s.add_argument("--hard-gb", type=float, default=9.0)
    s.add_argument("--max-file-mb", type=int, default=0)
    s.add_argument("--max-total-mb", type=int, default=0)
    s.add_argument("--track", action="append", default=[])
    s.add_argument("--workers", type=int, default=4)

    w = sub.add_parser("warm", help="Warm local SHA256 artifact cache from R2 engines/staging/.")
    w.add_argument("--candidate", type=Path, required=True)
    w.add_argument("--staged-manifest", type=Path, required=True)
    w.add_argument("--cache-dir", type=Path, default=None)
    w.add_argument("--os", dest="os_override", default=None)
    w.add_argument("--timeout", type=float, default=480.0)

    c = sub.add_parser("cleanup", help="Delete staged keys from this run and expired staging orphans.")
    c.add_argument("--staged-manifest", type=Path, default=None)
    c.add_argument("--extra-key", action="append", default=[])
    c.add_argument("--bucket", required=True)
    c.add_argument("--endpoint-url", required=True)
    c.add_argument("--max-age-hours", type=int, default=24)
    return p


def main(argv: Sequence[str] | None = None) -> int:
    args = _build_parser().parse_args(list(argv) if argv is not None else None)
    if args.command == "stage":
        base_cat = load_catalog(args.base.resolve(), allow_candidate_status=False)
        cand_cat = load_catalog(args.candidate.resolve(), allow_candidate_status=True)
        diff_doc = json.loads(args.diff.resolve().read_text(encoding="utf-8"))
        dispatch_doc = json.loads(args.dispatch.resolve().read_text(encoding="utf-8"))
        prefixes = select_staging_platforms(dispatch_doc)
        if not prefixes:
            print("[r2-stage] no self-hosted Windows/Linux targets scheduled; skipping R2 staging")
            return 0
        changed = [str(t) for t in diff_doc.get("changed_tracks", []) if isinstance(t, str)]
        default_file = DEFAULT_BUDGETED_FILE_MAX_BYTES if args.account_id else DEFAULT_PREFETCH_MAX_BYTES
        default_total = DEFAULT_BUDGETED_TOTAL_MAX_BYTES if args.account_id else DEFAULT_STAGING_TOTAL_MAX_BYTES
        max_file_b = int(args.max_file_mb) * 1024 * 1024 if int(args.max_file_mb) > 0 else default_file
        max_total_b = int(args.max_total_mb) * 1024 * 1024 if int(args.max_total_mb) > 0 else default_total
        items = stage_candidates_to_r2(
            base_cat, cand_cat,
            platform_prefixes=prefixes, changed_tracks=changed,
            out_manifest=args.out_manifest.resolve(),
            bucket=args.bucket, endpoint_url=args.endpoint_url, public_staging_base=args.public_base,
            tracks=args.track, force_all=(dispatch_doc.get("run_mode") == "full"),
            max_file_bytes=max_file_b, max_total_bytes=max_total_b,
            account_id=args.account_id, soft_limit_gb=float(args.soft_gb), hard_limit_gb=float(args.hard_gb),
            workers=max(1, int(args.workers)),
        )
        print(f"[r2-stage] staged {len(items)} artifact(s) to {STAGING_PREFIX}/")
        return 0

    if args.command == "warm":
        cand_cat = load_catalog(args.candidate.resolve(), allow_candidate_status=True)
        cache_dir = args.cache_dir.expanduser().resolve() if args.cache_dir is not None else default_cache_dir()
        warmed = warm_host_from_r2_staging(
            cand_cat, args.staged_manifest.resolve(), cache_dir,
            host_os=args.os_override, timeout_s=float(args.timeout),
        )
        print(f"[r2-warm] cached {warmed} verified artifact(s) from R2 staging", flush=True)
        return 0

    if args.command == "cleanup":
        deleted = cleanup_r2_staging(
            args.staged_manifest.resolve() if args.staged_manifest is not None else None,
            bucket=args.bucket, endpoint_url=args.endpoint_url, extra_keys=args.extra_key,
            max_age_hours=int(args.max_age_hours),
        )
        print(f"[r2-cleanup] deleted {deleted} staged object(s) under {STAGING_PREFIX}/")
        return 0

    return 1


if __name__ == "__main__":
    raise SystemExit(main())
