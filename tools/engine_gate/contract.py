"""Unified 5-stage isolated integration contract executor for InferYard engines."""

from __future__ import annotations

import os
import platform
import shutil
import subprocess
import tempfile
import threading
import time
import urllib.error
from collections.abc import Callable
from dataclasses import dataclass, replace
from pathlib import Path

from ._util import (
    REPO_ROOT,
    format_target_slug,
    isolated_env,
    pick_free_port,
    port_is_open,
    terminate_process_tree,
)
from .cache import stage_plan_artifacts
from .contract_stages import (
    discover_executable,
    execute_bound_benchmark,
    extract_chat_metrics,
    extract_details,
    http_post_json,
    launch_has_polystrata_vision,
    poll_server_ready,
    prepare_benchmark_candidate,
    run_auto_tune,
    run_cli,
    run_mini_benchmark,
    verify_mlx_joint_imports,
)
from .vision_probes import run_multimodal_probe, run_polystrata_vision_check, run_vlm_check
from .diagnose import capture_failure_diagnostics, is_retryable_failure, redact_text
from .engines import (
    EnginePlan,
    LaunchSpec,
    attested_model_id,
    build_launch_spec,
    build_prepare_command,
    is_multimodal_fixture,
    resolve_model_fixture,
)
from .manifest import get_driver_manifest
from .models import (
    EXIT_FAIL,
    EXIT_PASS,
    REQUIRED_STAGES,
    STATUS_FAIL,
    STATUS_PASS,
    Attestation,
    EngineRunResult,
    HostCapabilities,
    JsonData,
    StageOutcome,
    VerifiedCatalog,
    utc_now_iso,
)

type ModelResolver = Callable[[EnginePlan, Path, Path, dict[str, str]], Path]
type LaunchBuilder = Callable[[EnginePlan, Path, Path, Path, int, Path], LaunchSpec]
type PrepareBuilder = Callable[[VerifiedCatalog, EnginePlan, Path, Path, Path], list[str]]

_STAGE_ERRORS = (OSError, RuntimeError, TimeoutError, TypeError, ValueError, subprocess.SubprocessError, urllib.error.URLError)


@dataclass(frozen=True)
class ContractOptions:
    inferyard_bin: Path
    cache_dir: Path
    skip_benchmark: bool = False
    with_vlm: bool = False
    with_tune: bool = False
    tune_minutes: float = 2.0
    keep_workdir: bool = False
    stage_artifacts: bool = True
    gpu_lock: threading.Lock | None = None
    diagnostics_dir: Path | None = None
    manifest_hint: str = "engines/verified.json"
    retries: int = 0
    prepare_timeout_s: float = 1800.0
    health_timeout_s: float = 180.0
    inference_timeout_s: float = 120.0
    benchmark_timeout_s: float = 300.0
    repo_root: Path = REPO_ROOT


DEFAULT_HEALTH_TIMEOUT_S = 180.0
NINFER_HEALTH_TIMEOUT_S = 600.0


class _StageFailed(RuntimeError):
    """Sentinel raised to abort remaining stages cleanly and trigger finally teardown."""


def effective_health_timeout_s(plan: EnginePlan, options: ContractOptions) -> float:
    """Return the Stage 2 health timeout, giving ninfer headroom for first-run GPU calibration."""
    timeout = float(options.health_timeout_s)
    if plan.family == "ninfer" and timeout == DEFAULT_HEALTH_TIMEOUT_S:
        return NINFER_HEALTH_TIMEOUT_S
    return timeout


def run_engine_contract(
    catalog: VerifiedCatalog,
    plan: EnginePlan,
    host: HostCapabilities,
    options: ContractOptions,
    *,
    model_resolver: ModelResolver | None = None,
    launch_builder: LaunchBuilder | None = None,
    prepare_cmd_builder: PrepareBuilder | None = None,
) -> EngineRunResult:
    """Execute the 5-stage contract with optional transient-only retries and failure diagnostics."""
    max_attempts = max(1, 1 + max(0, options.retries))
    last_result: EngineRunResult | None = None
    for attempt in range(1, max_attempts + 1):
        res = _run_engine_contract_once(
            catalog, plan, host, options, attempt=attempt,
            model_resolver=model_resolver, launch_builder=launch_builder, prepare_cmd_builder=prepare_cmd_builder,
        )
        last_result = res
        if res.status == STATUS_PASS:
            if attempt > 1 and options.diagnostics_dir is not None:
                slug_dir = options.diagnostics_dir / f"{plan.track}__{format_target_slug(plan.target)}"
                stale_diag = slug_dir / "diagnosis.json"
                if stale_diag.is_file():
                    stale_diag.replace(slug_dir / f"attempt-{attempt - 1}-diagnosis.json")
            return res
        if attempt >= max_attempts:
            return res
        diag = res.diagnosis or {}
        failed_stage = str(diag.get("failed_stage") or "")
        log_tail = str(diag.get("server_log_tail") or "")
        if not is_retryable_failure(failed_stage, res.reason, log_tail):
            return res
    assert last_result is not None
    return last_result


def _run_engine_contract_once(
    catalog: VerifiedCatalog,
    plan: EnginePlan,
    host: HostCapabilities,
    options: ContractOptions,
    *,
    attempt: int = 1,
    model_resolver: ModelResolver | None = None,
    launch_builder: LaunchBuilder | None = None,
    prepare_cmd_builder: PrepareBuilder | None = None,
) -> EngineRunResult:
    """Execute a single isolated 5-stage contract attempt."""
    total_started = time.perf_counter()
    work_parent = options.cache_dir / "w"
    work_parent.mkdir(parents=True, exist_ok=True)
    work_dir = Path(
        tempfile.mkdtemp(
            prefix=f"inferyard-gate-{plan.track}-{format_target_slug(plan.target)}-",
            dir=work_parent,
        )
    )
    engine_dir, data_dir, log_path = work_dir / "engine", work_dir / "data", work_dir / "server.log"
    vllm_rpc_dir: Path | None = None
    extra_env: dict[str, str] | None = None
    if plan.family == "vllm" and platform.system() != "Windows":
        rpc_parent = "/tmp" if len(os.fsencode(tempfile.gettempdir())) > 32 and Path("/tmp").is_dir() else None
        vllm_rpc_dir = Path(tempfile.mkdtemp(prefix="iy-rpc-", dir=rpc_parent))
        extra_env = {"VLLM_RPC_BASE_PATH": str(vllm_rpc_dir)}
    iso_env = isolated_env(work_dir, extra=extra_env, cache_dir=options.cache_dir)
    health_timeout_s = effective_health_timeout_s(plan, options)
    stages: list[StageOutcome] = []
    extra_stages: dict[str, str] = {}
    server_proc: subprocess.Popen[str] | None = None
    port: int | None = None
    tok_per_sec: float | None = None
    attested_model = plan.model_id
    failure_reason = ""
    failed_stage = ""
    diagnosis_dict: dict[str, JsonData] | None = None
    gpu_locked = False
    teardown_recorded = False

    def _run_teardown_once() -> bool:
        nonlocal server_proc, port, teardown_recorded, failed_stage, failure_reason
        if teardown_recorded:
            return True
        teardown_recorded = True
        td_t0 = time.perf_counter()
        teardown_errors: list[str] = []
        proc_to_stop, port_to_check = server_proc, port
        server_proc, port = None, None
        if proc_to_stop is not None:
            if not terminate_process_tree(proc_to_stop, timeout_s=10.0):
                teardown_errors.append(f"process group pid={proc_to_stop.pid} still alive after force kill")
        if port_to_check is not None:
            deadline = time.monotonic() + 5.0
            while time.monotonic() < deadline and port_is_open("127.0.0.1", port_to_check):
                time.sleep(0.1)
            if port_is_open("127.0.0.1", port_to_check):
                teardown_errors.append(f"port {port_to_check} still open after server teardown")
        if teardown_errors:
            td_msg = "; ".join(teardown_errors)
            stages.append(StageOutcome("teardown", STATUS_FAIL, time.perf_counter() - td_t0, td_msg))
            if not failed_stage:
                failed_stage = "teardown"
            failure_reason = failure_reason or f"teardown: {td_msg}"
            return False
        stages.append(StageOutcome("teardown", STATUS_PASS, time.perf_counter() - td_t0, "clean"))
        return True

    try:
        t0 = time.perf_counter()
        prepare_deadline = time.monotonic() + max(1.0, float(options.prepare_timeout_s))
        try:
            if prepare_cmd_builder is not None:
                prep_cmd = prepare_cmd_builder(catalog, plan, options.inferyard_bin, engine_dir, data_dir)
            else:
                cached_arts = (
                    stage_plan_artifacts(catalog, plan, options.cache_dir, deadline=prepare_deadline)
                    if options.stage_artifacts
                    else None
                )
                prep_cmd = build_prepare_command(
                    catalog, plan, inferyard_bin=options.inferyard_bin,
                    engine_dir=engine_dir, data_dir=data_dir, cached_artifacts=cached_arts,
                )
            remaining = prepare_deadline - time.monotonic()
            if remaining <= 0:
                raise TimeoutError(f"prepare budget ({options.prepare_timeout_s:.0f}s) exhausted before CLI")
            rc, prep_doc, err = run_cli(prep_cmd, env=iso_env, timeout_s=remaining)
            if rc != 0:
                raise RuntimeError(f"prepare command failed (exit {rc}): {err}")
            executable, inst_path, receipt_path = discover_executable(plan, extract_details(prep_doc), engine_dir)

            if inst_path is None and receipt_path is None:
                inst_path = work_dir / "gate-installation.json"
                rc, _, err = run_cli(
                    [
                        str(options.inferyard_bin), "engine", "init-installation",
                        "--family", plan.family, "--executable", str(executable),
                        "--working-directory", str(engine_dir), "--out", str(inst_path),
                    ],
                    env=iso_env, timeout_s=60.0,
                )
                if rc != 0:
                    raise RuntimeError(f"inferyard engine init-installation failed (exit {rc}): {err}")

            check_cmd = [str(options.inferyard_bin), "engine", "check"]
            if inst_path is not None and inst_path.is_file():
                check_cmd.extend(["--installation", str(inst_path)])
            elif receipt_path is not None and receipt_path.is_file():
                check_cmd.extend(["--runtime-receipt", str(receipt_path)])
            else:
                check_cmd.extend(["--engine", str(executable)])
            rc, _, err = run_cli(check_cmd, env=iso_env, timeout_s=60.0)
            if rc != 0:
                raise RuntimeError(f"inferyard engine check failed (exit {rc}): {err}")

            prep_metrics: dict[str, JsonData] = {"executable": redact_text(str(executable))}
            if plan.supports_vlm_check:
                prep_metrics["mlx_packages"] = dict(verify_mlx_joint_imports(executable, plan, iso_env))
            model_path = (
                model_resolver(plan, options.cache_dir, options.inferyard_bin, iso_env)
                if model_resolver is not None
                else resolve_model_fixture(plan, cache_dir=options.cache_dir, inferyard_bin=options.inferyard_bin, env=iso_env)
            )
            if model_resolver is None:
                attested_model = attested_model_id(plan, model_path, options.cache_dir)
            stages.append(StageOutcome("prepare", STATUS_PASS, time.perf_counter() - t0, "prepared", prep_metrics))
        except _STAGE_ERRORS as exc:
            clean_msg = redact_text(str(exc))
            failed_stage, failure_reason = "prepare", f"prepare: {clean_msg}"
            stages.append(StageOutcome("prepare", STATUS_FAIL, time.perf_counter() - t0, clean_msg))
            raise _StageFailed(failure_reason) from exc

        if options.gpu_lock is not None:
            options.gpu_lock.acquire()
            gpu_locked = True

        t0 = time.perf_counter()
        prepared_bench: tuple[Path, Path] | None = None
        try:
            port = pick_free_port("127.0.0.1")
            if launch_builder is not None:
                launch = launch_builder(plan, executable, engine_dir, model_path, port, work_dir)
            elif not options.skip_benchmark:
                bench_ops, cand_toml, launch = prepare_benchmark_candidate(
                    plan, inferyard_bin=options.inferyard_bin, executable=executable, inst_path=inst_path,
                    engine_dir=engine_dir, model_path=model_path, port=port, work_dir=work_dir, iso_env=iso_env,
                    gpu_vram_mib=host.gpu_vram_mib,
                )
                prepared_bench = (bench_ops, cand_toml)
            else:
                launch = build_launch_spec(
                    plan, executable=executable, engine_dir=engine_dir, model_path=model_path,
                    port=port, work_dir=work_dir, repo_root=options.repo_root, gpu_vram_mib=host.gpu_vram_mib,
                )
            creationflags = getattr(subprocess, "CREATE_NEW_PROCESS_GROUP", 0) if platform.system() == "Windows" else 0
            with log_path.open("w", encoding="utf-8") as log_fh:
                server_proc = subprocess.Popen(
                    list(launch.argv), cwd=launch.cwd, env={**iso_env, **launch.env},
                    stdout=log_fh, stderr=subprocess.STDOUT, text=True,
                    start_new_session=(platform.system() != "Windows"), creationflags=creationflags,
                )
            base_url = f"http://127.0.0.1:{port}"
            served_model = poll_server_ready(
                base_url, server_proc, log_path, health_timeout_s, launch.served_model,
                health_paths=plan.health_paths,
            )
            stages.append(StageOutcome("start_health", STATUS_PASS, time.perf_counter() - t0, f"healthy on {base_url}", {"port": port, "served_model": served_model}))
        except _STAGE_ERRORS as exc:
            clean_msg = redact_text(str(exc))
            failed_stage, failure_reason = "start_health", f"start_health: {clean_msg}"
            stages.append(StageOutcome("start_health", STATUS_FAIL, time.perf_counter() - t0, clean_msg))
            raise _StageFailed(failure_reason) from exc

        t0 = time.perf_counter()
        try:
            req_payload: dict[str, JsonData] = {
                "model": served_model,
                "messages": [{"role": "user", "content": "Reply with the single word OK."}],
                "max_tokens": 32, "temperature": 0, "stream": False,
            }
            inf_start = time.perf_counter()
            status_code, resp_doc = http_post_json(f"{base_url}/v1/chat/completions", req_payload, options.inference_timeout_s)
            inf_elapsed = time.perf_counter() - inf_start
            if status_code != 200:
                raise RuntimeError(f"chat/completions returned HTTP {status_code}")
            reply_text, tok_per_sec = extract_chat_metrics(resp_doc, inf_elapsed)
            inf_metrics: dict[str, JsonData] = {"tok_per_sec": round(tok_per_sec, 3) if tok_per_sec is not None else None}
            if model_resolver is None and is_multimodal_fixture(plan, model_path, options.cache_dir):
                if plan.family == "polystrata" and not launch_has_polystrata_vision(launch) and inst_path is not None and inst_path.is_file():
                    vision_reply = run_polystrata_vision_check(
                        work_dir,
                        inferyard_bin=options.inferyard_bin,
                        inst_path=inst_path,
                        model_path=model_path,
                        inference_timeout_s=options.inference_timeout_s,
                        health_timeout_s=health_timeout_s,
                        iso_env=iso_env,
                    )
                else:
                    vision_reply = run_multimodal_probe(base_url, served_model, options.inference_timeout_s)
                inf_metrics["vision_reply"] = vision_reply[:48]
            if plan.supports_vlm_check:
                extra_stages["vlm_check"] = run_vlm_check(
                    executable, work_dir, inferyard_bin=options.inferyard_bin, cache_dir=options.cache_dir,
                    with_vlm=options.with_vlm, inference_timeout_s=options.inference_timeout_s, iso_env=iso_env,
                    inst_path=inst_path,
                )
            stages.append(StageOutcome("inference", STATUS_PASS, time.perf_counter() - t0, f"reply={reply_text[:48]!r}", inf_metrics))
        except _STAGE_ERRORS as exc:
            clean_msg = redact_text(str(exc))
            failed_stage, failure_reason = "inference", f"inference: {clean_msg}"
            if plan.supports_vlm_check and "vlm_check" not in extra_stages:
                extra_stages["vlm_check"] = STATUS_FAIL
            stages.append(StageOutcome("inference", STATUS_FAIL, time.perf_counter() - t0, clean_msg))
            raise _StageFailed(failure_reason) from exc

        t0 = time.perf_counter()
        if options.skip_benchmark:
            stages.append(StageOutcome("mini_benchmark", "SKIPPED", 0.0, "skipped via --skip-benchmark"))
        else:
            try:
                if prepared_bench is not None:
                    bench_metrics = execute_bound_benchmark(
                        prepared_bench[0], prepared_bench[1], inferyard_bin=options.inferyard_bin,
                        server_pid=server_proc.pid, base_url=base_url, iso_env=iso_env,
                        timeout_s=options.benchmark_timeout_s,
                    )
                else:
                    bench_metrics = run_mini_benchmark(
                        plan, inferyard_bin=options.inferyard_bin, executable=executable, inst_path=inst_path,
                        engine_dir=engine_dir, model_path=launch.model_for_benchmark,
                        server_pid=server_proc.pid, base_url=base_url, port=port,
                        work_dir=work_dir, iso_env=iso_env, timeout_s=options.benchmark_timeout_s,
                    )
                stages.append(StageOutcome("mini_benchmark", STATUS_PASS, time.perf_counter() - t0, "verified", bench_metrics))
            except _STAGE_ERRORS as exc:
                clean_msg = redact_text(str(exc))
                failed_stage, failure_reason = "mini_benchmark", f"mini_benchmark: {clean_msg}"
                stages.append(StageOutcome("mini_benchmark", STATUS_FAIL, time.perf_counter() - t0, clean_msg))
                raise _StageFailed(failure_reason) from exc

        if options.with_tune:
            driver = plan.driver or get_driver_manifest().get(plan.family)
            if driver is None or not driver.supports_native_auto_tune:
                skip_outcome = StageOutcome(
                    "auto_tune",
                    "SKIPPED",
                    0.0,
                    f"{plan.family} driver does not support native auto-tune",
                    {"supported": False},
                )
                extra_stages["auto_tune"] = "SKIPPED"
                stages.append(skip_outcome)
            else:
                if not _run_teardown_once():
                    raise _StageFailed(failure_reason)
                t0 = time.perf_counter()
                try:
                    tune_outcome = run_auto_tune(
                        plan,
                        inferyard_bin=options.inferyard_bin,
                        executable=executable,
                        inst_path=inst_path,
                        engine_dir=engine_dir,
                        model_path=model_path,
                        work_dir=work_dir,
                        iso_env=iso_env,
                        tune_minutes=options.tune_minutes,
                        boot_timeout_s=health_timeout_s,
                    )
                    clean_detail = redact_text(tune_outcome.detail)
                    if clean_detail != tune_outcome.detail:
                        tune_outcome = replace(tune_outcome, detail=clean_detail)
                    extra_stages["auto_tune"] = tune_outcome.status
                    stages.append(tune_outcome)
                    if tune_outcome.status == STATUS_FAIL:
                        failed_stage = "auto_tune"
                        failure_reason = f"auto_tune: {tune_outcome.detail}"
                        raise _StageFailed(failure_reason)
                except _StageFailed:
                    raise
                except _STAGE_ERRORS as exc:
                    clean_msg = redact_text(str(exc))
                    failed_stage, failure_reason = "auto_tune", f"auto_tune: {clean_msg}"
                    extra_stages["auto_tune"] = STATUS_FAIL
                    stages.append(StageOutcome("auto_tune", STATUS_FAIL, time.perf_counter() - t0, clean_msg))
                    raise _StageFailed(failure_reason) from exc
    except _StageFailed as exc:
        failure_reason = failure_reason or redact_text(str(exc))
    finally:
        _run_teardown_once()
        if gpu_locked and options.gpu_lock is not None:
            options.gpu_lock.release()
            gpu_locked = False
        if failure_reason:
            diag = capture_failure_diagnostics(
                diagnostics_dir=options.diagnostics_dir,
                track=plan.track, family=plan.family, version=plan.version, target=plan.target,
                failed_stage=failed_stage or "unknown", reason=failure_reason,
                work_dir=work_dir, log_path=log_path, manifest_hint=options.manifest_hint,
            )
            diagnosis_dict = diag.to_dict()
        if plan.cleanup_large_extract and engine_dir.exists():
            shutil.rmtree(engine_dir, ignore_errors=True)
        if not options.keep_workdir:
            shutil.rmtree(work_dir, ignore_errors=True)
            if vllm_rpc_dir is not None:
                shutil.rmtree(vllm_rpc_dir, ignore_errors=True)

    stage_map = {s.stage: s.status for s in stages}
    for req in REQUIRED_STAGES:
        stage_map.setdefault(req, "NOT_RUN")
    stage_map.update(extra_stages)

    passed_all = (
        not failure_reason
        and all(stage_map[s] == STATUS_PASS for s in ("prepare", "start_health", "inference", "teardown"))
        and (stage_map["mini_benchmark"] == STATUS_PASS or (options.skip_benchmark and stage_map["mini_benchmark"] == "SKIPPED"))
        and stage_map.get("auto_tune") != STATUS_FAIL
    )
    overall_status = STATUS_PASS if passed_all else STATUS_FAIL
    attestation = Attestation(
        track=plan.track, family=plan.family, version=plan.version, target=plan.target, status=overall_status,
        os=host.os, arch=host.arch, gpu=host.gpu_summary(), model=attested_model,
        artifact_sha256=catalog.build_verification_digest(plan.release, plan.build), tok_per_sec=tok_per_sec,
        elapsed_s=time.perf_counter() - total_started, tested_at=utc_now_iso(),
        runner=host.runner_name or "local", stages=stage_map,
    )
    return EngineRunResult(
        track=plan.track, family=plan.family, version=plan.version, target=plan.target,
        status=overall_status, exit_code=EXIT_PASS if passed_all else EXIT_FAIL,
        reason=failure_reason, attestation=attestation, stages=tuple(stages),
        diagnosis=diagnosis_dict, attempts=attempt,
    )
