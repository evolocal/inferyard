"""CLI runner for InferYard's engine integration gate."""

from __future__ import annotations

import argparse
import json
import math
import shutil
import sys
import tempfile
import threading
from collections.abc import Sequence
from concurrent.futures import ThreadPoolExecutor
from dataclasses import replace
from pathlib import Path

if __package__ in (None, ""):
    sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
    from engine_gate._util import DEFAULT_MANIFEST_PATH, REPO_ROOT, format_target_slug
    from engine_gate.cache import default_cache_dir, resolve_cached_binary
    from engine_gate.contract import ContractOptions, run_engine_contract
    from engine_gate.diagnose import redact_text
    from engine_gate.engines import EnginePlan, build_prepare_command, plan_track_runs
    from engine_gate.manifest import (
        detect_host_capabilities,
        load_catalog,
        load_driver_manifest,
        resolve_builds_for_host,
    )
    from engine_gate.models import (
        EXIT_FAIL,
        EXIT_PASS,
        EXIT_SKIPPED_BUSY,
        EXIT_SKIPPED_UNSUPPORTED,
        STATUS_FAIL,
        STATUS_PASS,
        STATUS_SKIPPED_BUSY,
        STATUS_SKIPPED_UNCHANGED,
        STATUS_SKIPPED_UNSUPPORTED,
        VALID_VERIFICATION_STATUSES,
        EngineRunResult,
        HostCapabilities,
        JsonData,
        VerifiedCatalog,
        utc_now_iso,
    )
    from engine_gate.promote import track_changed
else:
    from ._util import DEFAULT_MANIFEST_PATH, REPO_ROOT, format_target_slug
    from .cache import default_cache_dir, resolve_cached_binary
    from .contract import ContractOptions, run_engine_contract
    from .diagnose import redact_text
    from .engines import EnginePlan, build_prepare_command, plan_track_runs
    from .manifest import (
        detect_host_capabilities,
        load_catalog,
        load_driver_manifest,
        resolve_builds_for_host,
    )
    from .models import (
        EXIT_FAIL,
        EXIT_PASS,
        EXIT_SKIPPED_BUSY,
        EXIT_SKIPPED_UNSUPPORTED,
        STATUS_FAIL,
        STATUS_PASS,
        STATUS_SKIPPED_BUSY,
        STATUS_SKIPPED_UNCHANGED,
        STATUS_SKIPPED_UNSUPPORTED,
        VALID_VERIFICATION_STATUSES,
        EngineRunResult,
        HostCapabilities,
        JsonData,
        VerifiedCatalog,
        utc_now_iso,
    )
    from .promote import track_changed


def _split_csv(values: Sequence[str]) -> tuple[str, ...]:
    items: list[str] = []
    for raw in values:
        for part in raw.split(","):
            if cleaned := part.strip():
                items.append(cleaned)
    return tuple(dict.fromkeys(items))


def format_track_table(catalog: VerifiedCatalog, host: HostCapabilities) -> str:
    """Format a readable table of all tracks, required/optional targets, and host support."""
    header = (
        f"InferYard Engine Integration Gate (host: {host.platform_key}, "
        f"gpu: {host.gpu_summary()}, tracks: {len(catalog.all_releases())})"
    )
    lines = [header, f"  {'TRACK':<22} {'FAMILY':<12} {'VERSION':<22} {'HOST':<14} REQUIRED TARGETS"]
    for rel in catalog.all_releases():
        matched = resolve_builds_for_host(rel, host)
        host_status = ",".join(t for t, _ in matched) if matched else "unsupported"
        req_str = ", ".join(rel.verification.required_targets)
        if rel.verification.optional_targets:
            req_str += f" (opt: {', '.join(rel.verification.optional_targets)})"
        lines.append(f"  {rel.track:<22} {rel.family:<12} {rel.version:<22} {host_status:<14} {req_str}")
    return "\n".join(lines)


def filter_unchanged_plans(
    base_catalog: VerifiedCatalog, candidate_catalog: VerifiedCatalog, plans: Sequence[EnginePlan]
) -> tuple[list[EnginePlan], list[EngineRunResult]]:
    """Split planned runs into changed tracks vs unchanged verified/baseline tracks."""
    runnable: list[EnginePlan] = []
    unchanged: list[EngineRunResult] = []
    for plan in plans:
        base_rel = base_catalog.find_track(plan.track)
        if (
            base_rel is not None
            and base_rel.verification.status in VALID_VERIFICATION_STATUSES
            and not track_changed(base_catalog, base_rel, candidate_catalog, plan.release)
        ):
            unchanged.append(
                EngineRunResult(
                    track=plan.track, family=plan.family, version=plan.version, target=plan.target,
                    status=STATUS_SKIPPED_UNCHANGED, exit_code=EXIT_PASS,
                    reason=f"unchanged vs base ({base_rel.verification.status})",
                )
            )
            continue
        runnable.append(plan)
    return runnable, unchanged


def _write_json(path: Path, payload: dict[str, JsonData]) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(payload, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")


def _write_attestation(attestation_dir: Path, result: EngineRunResult) -> Path | None:
    if result.attestation is None:
        return None
    out = attestation_dir / f"{result.track}__{format_target_slug(result.target)}.json"
    _write_json(out, result.attestation.to_file_dict())
    return out


def _display_manifest_path(manifest_path: Path) -> str:
    resolved = manifest_path.resolve()
    if resolved.is_relative_to(REPO_ROOT):
        return resolved.relative_to(REPO_ROOT).as_posix()
    return redact_text(str(resolved))


def _build_summary(
    *, host: HostCapabilities, manifest_path: Path, results: Sequence[EngineRunResult],
    exit_code: int, busy_reason: str | None = None,
) -> dict[str, JsonData]:
    counts: dict[str, JsonData] = {
        "pass": sum(r.status == STATUS_PASS for r in results),
        "fail": sum(r.status == STATUS_FAIL for r in results),
        "skipped_busy": sum(r.status == STATUS_SKIPPED_BUSY for r in results) + (1 if busy_reason else 0),
        "skipped_unsupported": sum(r.status == STATUS_SKIPPED_UNSUPPORTED for r in results),
        "skipped_unchanged": sum(r.status == STATUS_SKIPPED_UNCHANGED for r in results),
    }
    return {
        "schema_version": 1, "generated_at": utc_now_iso(), "manifest": _display_manifest_path(manifest_path),
        "exit_code": exit_code,
        "host": {
            "os": host.os, "arch": host.arch, "platform": host.platform_key,
            "gpu": host.gpu_summary(), "runner": host.runner_name,
            "busy_reason": redact_text(busy_reason) if busy_reason else None,
        },
        "counts": counts, "results": [r.to_dict() for r in results],
    }


def execute_plans_pipelined(
    catalog: VerifiedCatalog,
    plans: Sequence[EnginePlan],
    host: HostCapabilities,
    opts: ContractOptions,
    *,
    prepare_workers: int = 4,
    keep_going: bool = False,
    attestation_dir: Path | None = None,
) -> list[EngineRunResult]:
    """Run Stage 1 prepares concurrently while serializing GPU Stages 2-5 via a shared lock."""
    workers = max(1, min(int(prepare_workers), len(plans) or 1))
    if workers == 1:
        results: list[EngineRunResult] = []
        for plan in plans:
            print(f"\n==> [{plan.track}] target={plan.target} version={plan.version}", flush=True)
            res = run_engine_contract(catalog, plan, host, opts)
            results.append(res)
            if attestation_dir is not None:
                _write_attestation(attestation_dir, res)
            elapsed = res.attestation.elapsed_s if res.attestation else 0.0
            print(f"    status={res.status} elapsed={elapsed:.1f}s {res.reason}", flush=True)
            if res.status == STATUS_FAIL and not keep_going:
                break
        return results

    gpu_lock = opts.gpu_lock or threading.Lock()
    print_lock = threading.Lock()
    stop_event = threading.Event()
    pipe_opts = ContractOptions(
        inferyard_bin=opts.inferyard_bin, cache_dir=opts.cache_dir,
        skip_benchmark=opts.skip_benchmark, with_vlm=opts.with_vlm,
        with_tune=opts.with_tune, tune_minutes=opts.tune_minutes,
        keep_workdir=opts.keep_workdir,
        stage_artifacts=opts.stage_artifacts, gpu_lock=gpu_lock, diagnostics_dir=opts.diagnostics_dir,
        manifest_hint=opts.manifest_hint, retries=opts.retries,
        prepare_timeout_s=opts.prepare_timeout_s, health_timeout_s=opts.health_timeout_s,
        inference_timeout_s=opts.inference_timeout_s, benchmark_timeout_s=opts.benchmark_timeout_s,
        repo_root=opts.repo_root,
    )

    def _run_one(plan: EnginePlan) -> EngineRunResult | None:
        if stop_event.is_set():
            return None
        with print_lock:
            print(f"==> [{plan.track}] preparing target={plan.target} version={plan.version}", flush=True)
        res = run_engine_contract(catalog, plan, host, pipe_opts)
        if attestation_dir is not None:
            _write_attestation(attestation_dir, res)
        elapsed = res.attestation.elapsed_s if res.attestation else 0.0
        with print_lock:
            print(f"<== [{plan.track}] target={plan.target} status={res.status} elapsed={elapsed:.1f}s {res.reason}", flush=True)
        if res.status == STATUS_FAIL and not keep_going:
            stop_event.set()
        return res

    with ThreadPoolExecutor(max_workers=workers) as pool:
        futures = [pool.submit(_run_one, plan) for plan in plans]
        return [res for fut in futures if (res := fut.result()) is not None]


def _positive_float(raw: str) -> float:
    try:
        val = float(raw)
    except ValueError as exc:
        raise argparse.ArgumentTypeError(f"invalid float value: {raw!r}") from exc
    if not math.isfinite(val) or val <= 0:
        raise argparse.ArgumentTypeError(f"must be a positive finite number (got {raw!r})")
    return val


def build_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(description="Run InferYard isolated engine integration gate tests.")
    p.add_argument("--list", action="store_true", help="List all tracks and host compatibility then exit")
    p.add_argument("--engine", action="append", default=[], help="Engine family filter (or 'all')")
    p.add_argument("--track", action="append", default=[], help="Track ID filter")
    p.add_argument("--manifest", type=Path, default=DEFAULT_MANIFEST_PATH, help="Catalog JSON path")
    p.add_argument("--base", type=Path, default=DEFAULT_MANIFEST_PATH, help="Base verified.json for --changed-only")
    p.add_argument("--changed-only", action="store_true", help="Skip tracks unchanged vs --base verified catalog")
    p.add_argument("--prepare-workers", type=int, default=4, help="Parallel Stage 1 prepare workers (default 4)")
    p.add_argument("--prepare-timeout", type=float, default=1800.0, help="Stage 1 prepare timeout in seconds (default 1800)")
    p.add_argument(
        "--health-timeout", type=_positive_float, default=180.0,
        help="Stage 2 health timeout in seconds (default 180; ninfer default floor 360)",
    )
    p.add_argument("--no-artifact-cache", action="store_true", help="Disable pre-staging local SHA256 artifact cache")
    p.add_argument("--attestation-dir", type=Path, default=None, help="Directory to write attestation JSONs")
    p.add_argument("--diagnostics-dir", type=Path, default=None, help="Directory to persist redacted failure diagnostic bundles")
    p.add_argument("--retries", type=int, default=0, help="Transient-failure retry count per track (default 0)")
    p.add_argument("--cache-dir", type=Path, default=None, help="Persistent model/uv/artifact cache directory")
    p.add_argument("--summary-json", type=Path, default=None, help="Path to write JSON summary report")
    p.add_argument("--inferyard-bin", type=Path, default=None, help="Prebuilt inferyard CLI binary")
    p.add_argument("--dry-run", action="store_true", help="Print planned commands without executing")
    p.add_argument("--keep-going", action="store_true", help="Continue running remaining plans after a failure")
    p.add_argument("--strict-hardware", action="store_true", help="Fail instead of exit 76 if no track is supported")
    p.add_argument("--keep-workdir", action="store_true", help="Keep the per-track work directory after the run (diagnostics only)")
    p.add_argument("--skip-benchmark", action="store_true", help="Skip mini_benchmark stage (dev fast-test only)")
    p.add_argument("--with-vlm", action="store_true", help="Download tiny VLM model for real mlx-vlm inference")
    p.add_argument("--with-tune", action="store_true", help="Run opt-in auto_tune verification stage after mini_benchmark")
    p.add_argument("--tune-minutes", type=_positive_float, default=2.0, help="Bounded quick-tune budget in minutes for --with-tune (default 2.0)")
    p.add_argument("--os", dest="os_override", default=None, help="Override host OS for planning/--list")
    p.add_argument("--arch", dest="arch_override", default=None, help="Override host arch for planning/--list")
    return p


def main(argv: Sequence[str] | None = None) -> int:
    args = build_parser().parse_args(list(argv) if argv is not None else None)
    manifest_path = args.manifest.resolve()
    catalog = load_catalog(manifest_path, allow_candidate_status=True)
    host = detect_host_capabilities(
        os_override=args.os_override, arch_override=args.arch_override, check_lock=not args.list and not args.dry_run
    )

    if args.list:
        print(format_track_table(catalog, host))
        return EXIT_PASS

    try:
        plans, skipped = plan_track_runs(catalog, host, engines=_split_csv(args.engine), tracks=_split_csv(args.track))
    except ValueError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return EXIT_FAIL

    unchanged: list[EngineRunResult] = []
    if args.changed_only and plans:
        base_catalog = load_catalog(args.base.resolve())
        plans, unchanged = filter_unchanged_plans(base_catalog, catalog, plans)

    if not args.dry_run and host.host_busy_reason:
        print(f"Skipping engine gate: {host.host_busy_reason}", file=sys.stderr)
        if args.summary_json is not None:
            _write_json(
                args.summary_json,
                _build_summary(host=host, manifest_path=manifest_path, results=[*unchanged, *skipped], exit_code=EXIT_SKIPPED_BUSY, busy_reason=host.host_busy_reason),
            )
        return EXIT_SKIPPED_BUSY

    if not plans:
        for item in unchanged:
            print(f"[SKIPPED_UNCHANGED] {item.track} ({item.target}): {item.reason}")
        for item in skipped:
            print(f"[SKIPPED_UNSUPPORTED] {item.track}: {item.reason}")
        exit_code = EXIT_PASS if unchanged else (EXIT_FAIL if args.strict_hardware else EXIT_SKIPPED_UNSUPPORTED)
        if args.summary_json is not None:
            _write_json(args.summary_json, _build_summary(host=host, manifest_path=manifest_path, results=[*unchanged, *skipped], exit_code=exit_code))
        return exit_code

    if args.dry_run:
        fake_bin = args.inferyard_bin or Path("inferyard")
        for plan in plans:
            cmd = build_prepare_command(catalog, plan, inferyard_bin=fake_bin, engine_dir=Path(f"<tmp>/{plan.track}/engine"), data_dir=Path(f"<tmp>/{plan.track}/data"))
            print(f"[dry-run] {plan.track} ({plan.target}): {' '.join(cmd)}")
        for item in unchanged:
            print(f"[dry-run][SKIPPED_UNCHANGED] {item.track} ({item.target}): {item.reason}")
        for item in skipped:
            print(f"[dry-run][SKIPPED_UNSUPPORTED] {item.track}: {item.reason}")
        return EXIT_PASS

    cache_dir = args.cache_dir.expanduser().resolve() if args.cache_dir is not None else default_cache_dir()
    bin_work_dir = Path(tempfile.mkdtemp(prefix="inferyard-gate-cli-"))
    results: list[EngineRunResult] = []
    try:
        inferyard_bin = resolve_cached_binary(args.inferyard_bin, bin_work_dir, cache_dir, repo_root=REPO_ROOT)
        live_drivers = load_driver_manifest(inferyard_bin)
        plans = [replace(plan, driver=live_drivers.get(plan.family, plan.driver)) for plan in plans]
        opts = ContractOptions(
            inferyard_bin=inferyard_bin, cache_dir=cache_dir,
            skip_benchmark=bool(args.skip_benchmark), with_vlm=bool(args.with_vlm),
            with_tune=bool(args.with_tune), tune_minutes=float(args.tune_minutes),
            keep_workdir=bool(args.keep_workdir),
            stage_artifacts=not bool(args.no_artifact_cache),
            diagnostics_dir=args.diagnostics_dir.resolve() if args.diagnostics_dir is not None else None,
            manifest_hint=_display_manifest_path(manifest_path), retries=max(0, int(args.retries)),
            prepare_timeout_s=max(1.0, float(args.prepare_timeout)), health_timeout_s=float(args.health_timeout),
            repo_root=REPO_ROOT,
        )
        results = execute_plans_pipelined(
            catalog, plans, host, opts,
            prepare_workers=max(1, int(args.prepare_workers)),
            keep_going=bool(args.keep_going),
            attestation_dir=args.attestation_dir,
        )
    finally:
        shutil.rmtree(bin_work_dir, ignore_errors=True)

    exit_code = EXIT_FAIL if any(r.status == STATUS_FAIL for r in results) else EXIT_PASS
    if args.summary_json is not None:
        _write_json(
            args.summary_json,
            _build_summary(host=host, manifest_path=manifest_path, results=[*results, *unchanged, *skipped], exit_code=exit_code),
        )
    return exit_code


if __name__ == "__main__":
    raise SystemExit(main())
