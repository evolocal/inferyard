"""Stage helper implementations for InferYard's 5-stage engine integration contract."""

from __future__ import annotations

import json
import math
import os
import platform
import shutil
import subprocess
import time
import tomllib
import urllib.error
import urllib.request
from pathlib import Path

from ._util import (
    append_candidate_startup_args,
    patch_linux_env_admission,
    pick_free_port,
    resolve_splash_draft_model,
    terminate_process_tree,
    tiny_png_data_uri,
)
from .engines import (
    DEFAULT_SERVED_MODEL,
    VLM_MODEL_FALLBACK_SOURCE,
    VLM_MODEL_SOURCE,
    EnginePlan,
    LaunchSpec,
    expected_mlx_versions,
)
from .manifest import get_driver_manifest
from .models import STATUS_FAIL, STATUS_PASS, JsonData, StageOutcome

_VALID_AUTO_TUNE_OUTCOMES: frozenset[str] = frozenset({"tuned", "no_gain"})

_MLX_JOINT_CHECK_PY = """
import importlib.metadata as md, json
import mlx, mlx_lm, mlx_vlm, tiktoken
def ver(pkg, mod):
    try:
        return md.version(pkg)
    except md.PackageNotFoundError:
        return str(getattr(mod, "__version__", ""))
print(json.dumps({"mlx": ver("mlx", mlx), "mlx-lm": ver("mlx-lm", mlx_lm), "mlx-vlm": ver("mlx-vlm", mlx_vlm), "tiktoken": ver("tiktoken", tiktoken)}))
""".strip()


def parse_json_stdout(raw: str) -> dict[str, JsonData]:
    text = raw.strip()
    if not text:
        return {}
    try:
        parsed = json.loads(text)
        return parsed if isinstance(parsed, dict) else {}
    except ValueError:
        for line in reversed(text.splitlines()):
            line = line.strip()
            if not line.startswith("{"):
                continue
            try:
                parsed = json.loads(line)
                if isinstance(parsed, dict):
                    return parsed
            except ValueError:
                continue
    return {}


def _summarize_cli_cmd(cmd: list[str]) -> str:
    if not cmd:
        return "cli"
    prog = Path(cmd[0].replace("\\", "/")).name or "cli"
    subcommands: list[str] = []
    for tok in cmd[1:]:
        if tok.startswith("-") or "/" in tok or "\\" in tok or ":" in tok:
            break
        subcommands.append(tok)
        if len(subcommands) >= 3:
            break
    return " ".join([prog, *subcommands])


def run_cli(
    cmd: list[str], *, env: dict[str, str], timeout_s: float, cwd: Path | None = None
) -> tuple[int, dict[str, JsonData], str]:
    try:
        res = subprocess.run(cmd, cwd=cwd, env=env, capture_output=True, text=True, timeout=timeout_s, check=False)
    except subprocess.TimeoutExpired as exc:
        raise TimeoutError(f"CLI command '{_summarize_cli_cmd(cmd)}' timed out after {timeout_s:.1f}s") from exc
    return res.returncode, parse_json_stdout(res.stdout), (res.stderr or res.stdout).strip()


def extract_details(payload: dict[str, JsonData]) -> dict[str, JsonData]:
    raw = payload.get("details")
    return raw if isinstance(raw, dict) else payload


def discover_executable(
    plan: EnginePlan, details: dict[str, JsonData], engine_dir: Path
) -> tuple[Path, Path | None, Path | None]:
    inst_raw = details.get("installation_path")
    inst_path = Path(inst_raw) if isinstance(inst_raw, str) and inst_raw.strip() else None
    if inst_path is None and (engine_dir / "installation.json").is_file():
        inst_path = engine_dir / "installation.json"
    receipt_raw = details.get("runtime_receipt")
    receipt_path = Path(receipt_raw) if isinstance(receipt_raw, str) and receipt_raw.strip() else None

    exe_path: Path | None = None
    if isinstance(details.get("engine"), str) and str(details["engine"]).strip():
        exe_path = Path(str(details["engine"]))
    elif inst_path is not None and inst_path.is_file():
        inst_doc = parse_json_stdout(inst_path.read_text(encoding="utf-8"))
        nested = inst_doc.get("installation")
        source_doc = nested if isinstance(nested, dict) else inst_doc
        raw_exe = source_doc.get("executable")
        if isinstance(raw_exe, str) and raw_exe.strip():
            exe_path = Path(raw_exe)

    if exe_path is None and (prep_json := engine_dir / "engine-prepare.json").is_file():
        prep_doc = parse_json_stdout(prep_json.read_text(encoding="utf-8"))
        raw_eng = prep_doc.get("engine")
        if isinstance(raw_eng, str) and raw_eng.strip():
            cand_eng = Path(raw_eng)
            if cand_eng.is_file():
                exe_path = cand_eng

    if exe_path is None:
        driver = plan.driver or get_driver_manifest().get(plan.family)
        if driver is not None and driver.update_strategy == "managed_venv":
            for rel in ("venv/bin/python3", "venv/bin/python", "venv/Scripts/python.exe"):
                if (cand := engine_dir / rel).is_file():
                    exe_path = cand
                    break
        elif driver is not None and driver.serve_binary_names:
            is_splash_layout = (engine_dir / "install" / "launcher.py").is_file()
            for name in driver.serve_binary_names:
                if (direct := engine_dir / name).is_file():
                    exe_path = direct
                    break
                if is_splash_layout:
                    continue
                matches = sorted(
                    (c for c in engine_dir.rglob(name) if c.is_file()),
                    key=lambda c: (len(c.relative_to(engine_dir).parts), c.as_posix()),
                )
                if matches:
                    exe_path = matches[0]
                    break
    if exe_path is None or not exe_path.is_file():
        raise RuntimeError(f"could not locate prepared executable for {plan.track} under {engine_dir}")
    return exe_path, inst_path, receipt_path


def verify_mlx_joint_imports(executable: Path, plan: EnginePlan, env: dict[str, str]) -> dict[str, str]:
    res = subprocess.run([str(executable), "-c", _MLX_JOINT_CHECK_PY], env=env, capture_output=True, text=True, timeout=60, check=False)
    if res.returncode != 0:
        raise RuntimeError(f"mlx joint import check failed: {(res.stderr or res.stdout).strip()}")
    installed = {k: str(v) for k, v in parse_json_stdout(res.stdout).items() if isinstance(v, str)}
    mismatches = [
        f"{pkg}: expected {want}, got {installed.get(pkg, '')}"
        for pkg, want in expected_mlx_versions(plan.build).items()
        if installed.get(pkg) != want
    ]
    if mismatches:
        raise RuntimeError("mlx joint version mismatch: " + "; ".join(mismatches))
    return installed


def http_get_json(url: str, timeout_s: float = 5.0) -> tuple[int, JsonData]:
    req = urllib.request.Request(url, method="GET", headers={"User-Agent": "inferyard-engine-gate/1.0"})
    try:
        with urllib.request.urlopen(req, timeout=timeout_s) as resp:
            body = resp.read().decode("utf-8", errors="replace")
            parsed: JsonData = json.loads(body) if body.strip() else None
            return int(resp.status), parsed
    except urllib.error.HTTPError as exc:
        code = int(exc.code)
        exc.close()
        return code, None


def http_post_json(url: str, payload: dict[str, JsonData], timeout_s: float) -> tuple[int, dict[str, JsonData]]:
    data = json.dumps(payload).encode("utf-8")
    req = urllib.request.Request(
        url, data=data, method="POST",
        headers={"Content-Type": "application/json", "User-Agent": "inferyard-engine-gate/1.0"},
    )
    try:
        with urllib.request.urlopen(req, timeout=timeout_s) as resp:
            body = resp.read().decode("utf-8", errors="replace")
            parsed = json.loads(body) if body.strip() else {}
            return int(resp.status), parsed if isinstance(parsed, dict) else {}
    except urllib.error.HTTPError as exc:
        body = exc.read().decode("utf-8", errors="replace")
        code = int(exc.code)
        exc.close()
        raise RuntimeError(f"POST {url} returned HTTP {code}: {body[:300]}") from exc


def _tail_log(path: Path, lines: int = 20) -> str:
    return "\n".join(path.read_text(encoding="utf-8", errors="replace").splitlines()[-lines:]) if path.is_file() else ""


def _http_get_probe(url: str, timeout_s: float = 3.0) -> tuple[int, JsonData]:
    req = urllib.request.Request(url, method="GET", headers={"User-Agent": "inferyard-engine-gate/1.0"})
    try:
        with urllib.request.urlopen(req, timeout=timeout_s) as resp:
            body = resp.read().decode("utf-8", errors="replace").strip()
            if not body:
                return int(resp.status), None
            try:
                parsed: JsonData = json.loads(body)
            except ValueError:
                parsed = None
            return int(resp.status), parsed
    except urllib.error.HTTPError as exc:
        code = int(exc.code)
        exc.close()
        return code, None


def poll_server_ready(
    base_url: str,
    proc: subprocess.Popen[str],
    log_path: Path,
    timeout_s: float,
    default_model: str,
    *,
    health_paths: tuple[str, ...] = ("/health", "/v1/models"),
) -> str:
    probe_paths = tuple(p for p in health_paths if p != "/v1/models") or ("/health",)
    deadline = time.monotonic() + timeout_s
    while time.monotonic() < deadline:
        if proc.poll() is not None:
            raise RuntimeError(f"server exited early (code {proc.returncode}):\n{_tail_log(log_path)}")
        health_ok = True
        for path in probe_paths:
            try:
                h_status, h_doc = _http_get_probe(f"{base_url}{path}", timeout_s=3.0)
                if h_status == 404:
                    continue
                if h_status != 200:
                    health_ok = False
                    break
                if isinstance(h_doc, dict):
                    failures = h_doc.get("preload_failures")
                    if isinstance(failures, dict) and failures:
                        raise RuntimeError(f"server preload failed: {failures!r}")
                    if (
                        h_doc.get("model_ready") is False
                        or h_doc.get("preload_in_progress") is True
                        or h_doc.get("ready") is False
                    ):
                        health_ok = False
                break
            except (OSError, ValueError):
                health_ok = False
                break
        if health_ok:
            try:
                m_status, m_doc = http_get_json(f"{base_url}/v1/models", timeout_s=3.0)
                if m_status == 200 and isinstance(m_doc, dict):
                    raw_data = m_doc.get("data")
                    if isinstance(raw_data, list) and raw_data and isinstance(raw_data[0], dict):
                        mid = raw_data[0].get("id")
                        if isinstance(mid, str) and mid.strip():
                            return mid.strip()
                    return default_model
            except (OSError, ValueError):
                pass
        time.sleep(0.1)
    raise TimeoutError(f"server at {base_url} did not become ready within {timeout_s:.1f}s")


def extract_chat_metrics(resp: dict[str, JsonData], elapsed_s: float) -> tuple[str, float | None]:
    choices = resp.get("choices")
    if not isinstance(choices, list) or not choices:
        raise RuntimeError("chat/completions response missing non-empty choices")
    first = choices[0]
    if not isinstance(first, dict):
        raise TypeError("chat/completions choices[0] must be a JSON object")
    msg = first.get("message")
    if not isinstance(msg, dict):
        raise TypeError("chat/completions choices[0].message must be a JSON object")
    content = msg.get("content")
    text = content.strip() if isinstance(content, str) else ""
    if not text:
        reasoning = msg.get("reasoning_content")
        text = reasoning.strip() if isinstance(reasoning, str) else ""
    if not text:
        raise RuntimeError("chat/completions returned empty assistant content")

    timings = resp.get("timings")
    if isinstance(timings, dict):
        pps = timings.get("predicted_per_second")
        if isinstance(pps, (int, float)) and not isinstance(pps, bool) and pps > 0:
            return text, float(pps)
    usage = resp.get("usage")
    if isinstance(usage, dict):
        ct = usage.get("completion_tokens")
        if isinstance(ct, (int, float)) and not isinstance(ct, bool) and ct > 0:
            return text, float(ct) / max(elapsed_s, 0.001)
    return text, None


_VLM_APC_SYSTEM_PROMPT = "You are a concise assistant. " + ("Always answer briefly and accurately. " * 12)


def _prepare_vlm_launch(
    executable: Path, vlm_model: Path, vlm_port: int, work_dir: Path, *,
    inferyard_bin: Path, inst_path: Path | None, iso_env: dict[str, str],
) -> tuple[list[str], dict[str, str], Path]:
    base_env = {**iso_env, "HF_HUB_OFFLINE": "1", "TRANSFORMERS_OFFLINE": "1"}
    if inst_path is not None and inst_path.is_file():
        serve_dir = work_dir / "mlx-vlm-serve"
        rc, _, err = run_cli(
            [
                str(inferyard_bin), "serve", "prepare",
                "--model", str(vlm_model),
                "--installation", str(inst_path),
                "--context-size", "2048",
                "--port", str(vlm_port),
                "--out", str(serve_dir),
            ],
            env=iso_env, timeout_s=60.0,
        )
        if rc != 0:
            raise RuntimeError(f"inferyard serve prepare for VLM failed (exit {rc}): {err}")
        plan_path = serve_dir / "serve-plan.json"
        plan_doc = parse_json_stdout(plan_path.read_text(encoding="utf-8"))
        raw_argv = plan_doc.get("argv")
        argv = [str(tok) for tok in raw_argv] if isinstance(raw_argv, list) and raw_argv else []
        if "mlx_vlm.server" in argv:
            raw_env = plan_doc.get("environment")
            plan_env = {str(k): str(v) for k, v in raw_env.items()} if isinstance(raw_env, dict) else {}
            cwd_raw = plan_doc.get("working_directory")
            cwd = Path(cwd_raw) if isinstance(cwd_raw, str) and cwd_raw.strip() else work_dir
            return argv, {**base_env, **plan_env}, cwd
        if "mlx_lm.server" not in argv:
            raise RuntimeError(f"expected mlx_vlm.server or mlx_lm.server in VLM serve plan, got {argv!r}")
    return (
        [str(executable), "-m", "mlx_vlm.server", "--model", str(vlm_model), "--host", "127.0.0.1", "--port", str(vlm_port)],
        {**base_env, "APC_ENABLED": "1", "APC_DISK_ENABLED": "0"},
        work_dir,
    )


def run_multimodal_probe(base_url: str, served_model: str, timeout_s: float) -> str:
    """Send a single image+text OpenAI chat/completions probe and require a non-empty reply."""
    payload: dict[str, JsonData] = {
        "model": served_model,
        "messages": [{"role": "user", "content": [
            {"type": "text", "text": "Describe the color of this image in one word."},
            {"type": "image_url", "image_url": {"url": tiny_png_data_uri()}},
        ]}],
        "max_tokens": 24, "temperature": 0, "stream": False,
    }
    status, body = http_post_json(f"{base_url}/v1/chat/completions", payload, timeout_s)
    if status != 200:
        raise RuntimeError(f"multimodal chat/completions returned HTTP {status}")
    reply_text, _ = extract_chat_metrics(body, 0.1)
    return reply_text


def launch_has_polystrata_vision(launch: LaunchSpec) -> bool:
    """Return True if a PolyStrata launch config JSON declares a vision encoder block."""
    if "--config" not in launch.argv:
        return False
    idx = launch.argv.index("--config")
    if idx + 1 >= len(launch.argv):
        return False
    cfg_path = Path(launch.argv[idx + 1])
    if not cfg_path.is_file():
        return False
    doc = parse_json_stdout(cfg_path.read_text(encoding="utf-8"))
    return isinstance(doc.get("vision"), dict) and bool(doc["vision"])


def run_polystrata_vision_check(
    work_dir: Path,
    *,
    inferyard_bin: Path,
    inst_path: Path,
    model_path: Path,
    inference_timeout_s: float,
    health_timeout_s: float,
    iso_env: dict[str, str],
) -> str:
    """Verify PolyStrata multimodal serving via `inferyard serve prepare` (strata-vision + mmproj)."""
    vis_port = pick_free_port("127.0.0.1")
    serve_dir = work_dir / "polystrata-vision-serve"
    rc, _, err = run_cli(
        [
            str(inferyard_bin), "serve", "prepare",
            "--model", str(model_path),
            "--installation", str(inst_path),
            "--context-size", "2048",
            "--port", str(vis_port),
            "--out", str(serve_dir),
        ],
        env=iso_env, timeout_s=60.0,
    )
    if rc != 0:
        raise RuntimeError(f"inferyard serve prepare for PolyStrata vision failed (exit {rc}): {err}")
    plan_doc = parse_json_stdout((serve_dir / "serve-plan.json").read_text(encoding="utf-8"))
    raw_argv = plan_doc.get("argv")
    argv = [str(tok) for tok in raw_argv] if isinstance(raw_argv, list) and raw_argv else []
    if not argv:
        raise RuntimeError("PolyStrata vision serve-plan.json missing argv")
    raw_env = plan_doc.get("environment")
    plan_env = {str(k): str(v) for k, v in raw_env.items()} if isinstance(raw_env, dict) else {}
    cwd_raw = plan_doc.get("working_directory")
    cwd = Path(cwd_raw) if isinstance(cwd_raw, str) and cwd_raw.strip() else work_dir
    vis_log = work_dir / "polystrata-vision-server.log"
    creationflags = getattr(subprocess, "CREATE_NEW_PROCESS_GROUP", 0) if platform.system() == "Windows" else 0
    with vis_log.open("w", encoding="utf-8") as log_fh:
        vis_proc = subprocess.Popen(
            argv,
            cwd=cwd,
            env={**iso_env, "HF_HUB_OFFLINE": "1", "TRANSFORMERS_OFFLINE": "1", **plan_env},
            stdout=log_fh,
            stderr=subprocess.STDOUT,
            text=True,
            start_new_session=(platform.system() != "Windows"),
            creationflags=creationflags,
        )
        vis_err: BaseException | None = None
        try:
            base = f"http://127.0.0.1:{vis_port}"
            vis_served = poll_server_ready(base, vis_proc, vis_log, min(health_timeout_s, 120.0), DEFAULT_SERVED_MODEL)
            return run_multimodal_probe(base, vis_served, inference_timeout_s)
        except BaseException as exc:
            vis_err = exc
            raise
        finally:
            if not terminate_process_tree(vis_proc, timeout_s=10.0) and vis_err is None:
                raise RuntimeError("failed to terminate PolyStrata vision server process tree")


def _verify_vlm_apc(base: str, vlm_served: str, inference_timeout_s: float) -> None:
    h_status, health = http_get_json(f"{base}/health", timeout_s=5.0)
    if h_status != 200 or not isinstance(health, dict) or health.get("apc_enabled") is not True:
        raise RuntimeError(f"mlx_vlm.server /health expected apc_enabled=true, got status={h_status} body={health!r}")
    # Dense models (block APC) hit on turn 2; hybrid sliding-window models (e.g. Gemma 4,
    # checkpoint APC) record the shared system-prefix boundary on turn 2 and hit on turn 3.
    cached_hit = 0
    for idx, prompt in enumerate(("Reply with OK.", "Reply with YES.", "Reply with NO."), start=1):
        req_payload: dict[str, JsonData] = {
            "model": vlm_served,
            "messages": [
                {"role": "system", "content": _VLM_APC_SYSTEM_PROMPT},
                {"role": "user", "content": prompt},
            ],
            "max_tokens": 16, "temperature": 0, "stream": False,
        }
        status, body = http_post_json(f"{base}/v1/chat/completions", req_payload, inference_timeout_s)
        if status != 200:
            raise RuntimeError(f"VLM APC probe turn {idx} returned HTTP {status}")
        if idx >= 2:
            usage = body.get("usage")
            details = usage.get("prompt_tokens_details") if isinstance(usage, dict) else None
            raw_cached = details.get("cached_tokens") if isinstance(details, dict) else None
            if isinstance(raw_cached, (int, float)) and not isinstance(raw_cached, bool) and int(raw_cached) > 0:
                cached_hit = int(raw_cached)
                break
    if cached_hit <= 0:
        raise RuntimeError(f"mlx_vlm.server APC did not reuse shared prefix (cached_tokens={cached_hit})")


def run_vlm_check(
    executable: Path, work_dir: Path, *, inferyard_bin: Path, cache_dir: Path,
    with_vlm: bool, inference_timeout_s: float, iso_env: dict[str, str],
    inst_path: Path | None = None,
) -> str:
    vlm_override = os.environ.get("INFERYARD_GATE_VLM_MODEL", "").strip()
    vlm_model: Path | None = None
    if vlm_override:
        cand = Path(vlm_override).expanduser().resolve()
        if not cand.exists():
            raise FileNotFoundError(f"INFERYARD_GATE_VLM_MODEL missing: {cand}")
        vlm_model = cand
    elif with_vlm:
        dst = cache_dir / "mlx" / "inferyard-tiny-gemma4-vl-mlx-4bit"
        if not ((dst / "config.json").is_file() and (dst / "model.safetensors").is_file()):
            acquired, last_err = False, ""
            for src in (VLM_MODEL_SOURCE, VLM_MODEL_FALLBACK_SOURCE):
                shutil.rmtree(dst, ignore_errors=True)
                dst.parent.mkdir(parents=True, exist_ok=True)
                rc, _, err = run_cli(
                    [str(inferyard_bin), "model", "acquire", "--kind", "directory", "--source", src, "--out", str(dst)],
                    env=iso_env, timeout_s=600.0,
                )
                if rc == 0:
                    acquired = True
                    break
                last_err = err
            if not acquired:
                raise RuntimeError(f"failed to acquire VLM model: {last_err}")
        vlm_model = dst

    if vlm_model is None:
        res = subprocess.run([str(executable), "-c", "import mlx_vlm, mlx_vlm.server"], env=iso_env, capture_output=True, text=True, timeout=30, check=False)
        if res.returncode != 0:
            raise RuntimeError(f"mlx_vlm import check failed: {(res.stderr or res.stdout).strip()}")
        return "IMPORT_ONLY"

    vlm_port = pick_free_port("127.0.0.1")
    vlm_log = work_dir / "mlx-vlm-server.log"
    vlm_argv, vlm_env, vlm_cwd = _prepare_vlm_launch(
        executable, vlm_model, vlm_port, work_dir,
        inferyard_bin=inferyard_bin, inst_path=inst_path, iso_env=iso_env,
    )
    with vlm_log.open("w", encoding="utf-8") as log_fh:
        vlm_proc = subprocess.Popen(
            vlm_argv,
            cwd=vlm_cwd, env=vlm_env, stdout=log_fh, stderr=subprocess.STDOUT, text=True,
            start_new_session=(platform.system() != "Windows"),
        )
        vlm_err: BaseException | None = None
        try:
            base = f"http://127.0.0.1:{vlm_port}"
            vlm_served = poll_server_ready(base, vlm_proc, vlm_log, 120.0, str(vlm_model))
            _verify_vlm_apc(base, vlm_served, inference_timeout_s)
            payload: dict[str, JsonData] = {
                "model": vlm_served,
                "messages": [{"role": "user", "content": [
                    {"type": "text", "text": "Describe the color of this image in one word."},
                    {"type": "image_url", "image_url": {"url": tiny_png_data_uri()}},
                ]}],
                "max_tokens": 16, "temperature": 0,
            }
            status, body = http_post_json(f"{base}/v1/chat/completions", payload, inference_timeout_s)
            if status != 200:
                raise RuntimeError(f"VLM chat/completions HTTP {status}")
            extract_chat_metrics(body, 0.1)
            return STATUS_PASS
        except BaseException as exc:
            vlm_err = exc
            raise
        finally:
            if not terminate_process_tree(vlm_proc, timeout_s=10.0) and vlm_err is None:
                raise RuntimeError("failed to terminate mlx_vlm server process tree")


def prepare_benchmark_candidate(
    plan: EnginePlan, *, inferyard_bin: Path, executable: Path, inst_path: Path | None,
    engine_dir: Path, model_path: Path, port: int, work_dir: Path, iso_env: dict[str, str],
) -> tuple[Path, Path, LaunchSpec]:
    """Create candidate.toml via InferYard CLI and extract its authoritative LaunchSpec."""
    bench_ops, results_dir = work_dir / "bench-ops", work_dir / "bench-results"
    rc, _, err = run_cli([str(inferyard_bin), "init", "--out", str(bench_ops), "--bundle", "zh-svg-pelican"], env=iso_env, timeout_s=60.0)
    if rc != 0:
        raise RuntimeError(f"inferyard init failed: {err}")

    resolved_inst = inst_path
    if resolved_inst is None or not resolved_inst.is_file():
        resolved_inst = work_dir / "gate-installation.json"
        rc, _, err = run_cli(
            [str(inferyard_bin), "engine", "init-installation", "--family", plan.family, "--executable", str(executable), "--working-directory", str(engine_dir), "--out", str(resolved_inst)],
            env=iso_env, timeout_s=60.0,
        )
        if rc != 0:
            raise RuntimeError(f"inferyard engine init-installation failed: {err}")

    cand_dir, bundle_path = bench_ops / "candidate", bench_ops / "bundles" / "zh-svg-pelican.json"
    create_cmd = [
        str(inferyard_bin), "config", "create", "--installation", str(resolved_inst),
        "--model", str(model_path), "--context-size", "2048", "--max-tokens", "64",
        "--bundle", str(bundle_path), "--results", str(results_dir), "--port", str(port),
        "--out", str(cand_dir),
    ]
    driver = plan.driver or get_driver_manifest().get(plan.family)
    requires_rt_cfg = driver is not None and driver.requires_runtime_config
    uses_model_dir = driver is not None and "--model-dir" in driver.command_preview_prefix
    if not requires_rt_cfg and not uses_model_dir:
        create_cmd.extend(["--served-model", DEFAULT_SERVED_MODEL])
    rc, _, err = run_cli(create_cmd, env=iso_env, timeout_s=60.0)
    if rc != 0:
        raise RuntimeError(f"inferyard config create failed: {err}")

    cand_toml = cand_dir / "candidate.toml"
    if platform.system() == "Linux" and cand_toml.is_file():
        patch_linux_env_admission(cand_toml)
    if plan.family == "splash" and cand_toml.is_file():
        if draft_val := resolve_splash_draft_model(model_path):
            append_candidate_startup_args(cand_toml, ("--draft-model", draft_val))

    parsed = tomllib.loads(cand_toml.read_text(encoding="utf-8"))
    eng = parsed.get("engine")
    if not isinstance(eng, dict):
        raise RuntimeError(f"candidate.toml missing [engine] section: {cand_toml}")
    raw_args = eng.get("startup_args")
    if not isinstance(raw_args, list) or not all(isinstance(x, str) for x in raw_args):
        raise RuntimeError(f"candidate.toml missing valid engine.startup_args: {cand_toml}")
    bin_raw = eng.get("binary_path")
    cwd_raw = eng.get("working_directory")
    if not isinstance(bin_raw, str) or not bin_raw.strip():
        inst_file = Path(str(eng.get("installation_path") or resolved_inst))
        inst_doc = parse_json_stdout(inst_file.read_text(encoding="utf-8"))
        nested = inst_doc.get("installation")
        src_doc = nested if isinstance(nested, dict) else inst_doc
        bin_raw = str(src_doc.get("executable") or executable)
        if not isinstance(cwd_raw, str) or not cwd_raw.strip():
            cwd_raw = str(src_doc.get("working_directory") or engine_dir)
    raw_env = eng.get("environment")
    extra_env = {str(k): str(v) for k, v in raw_env.items()} if isinstance(raw_env, dict) else {}
    served = str(eng.get("served_model") or DEFAULT_SERVED_MODEL)
    cwd_path = Path(str(cwd_raw)).resolve() if isinstance(cwd_raw, str) and cwd_raw.strip() else engine_dir
    launch = LaunchSpec(
        argv=(str(bin_raw), *(str(a) for a in raw_args)),
        cwd=cwd_path, env=extra_env, served_model=served, model_for_benchmark=model_path,
    )
    return bench_ops, cand_toml, launch


def execute_bound_benchmark(
    bench_ops: Path, cand_toml: Path, *, inferyard_bin: Path, server_pid: int,
    base_url: str, iso_env: dict[str, str], timeout_s: float,
) -> dict[str, JsonData]:
    """Bind the live engine PID to candidate.toml, run zh-svg-pelican, and verify sealed evidence."""
    bound_dir = bench_ops / "bound" / "gate-run"
    rc, bound_doc, err = run_cli(
        [str(inferyard_bin), "config", "bind", "--candidate", str(cand_toml), "--pid", str(server_pid), "--endpoint", base_url, "--out", str(bound_dir)],
        env=iso_env, timeout_s=60.0,
    )
    if rc != 0 or bound_doc.get("status") != "prepared":
        raise RuntimeError(f"inferyard config bind failed (rc={rc}): {bound_doc or err}")

    rc, run_doc, err = run_cli([str(inferyard_bin), "run", "--config", str(bound_dir / "config.toml")], env=iso_env, timeout_s=timeout_s)
    if rc != 0 or run_doc.get("status") != "finished" or run_doc.get("completeness") != "complete":
        raise RuntimeError(f"inferyard run failed (rc={rc}): {run_doc or err}")
    evidence_dir = str(run_doc.get("evidence_dir") or "")
    if not evidence_dir:
        raise RuntimeError("inferyard run response missing evidence_dir")

    rc, verify_doc, err = run_cli([str(inferyard_bin), "verify", "--path", evidence_dir], env=iso_env, timeout_s=60.0)
    if rc != 0 or verify_doc.get("status") != "verified" or verify_doc.get("completeness") != "complete":
        raise RuntimeError(f"inferyard verify failed (rc={rc}): {verify_doc or err}")
    return {"evidence_dir": evidence_dir, "verify_status": str(verify_doc.get("status") or "")}


def run_mini_benchmark(
    plan: EnginePlan, *, inferyard_bin: Path, executable: Path, inst_path: Path | None,
    engine_dir: Path, model_path: Path, server_pid: int,
    base_url: str, port: int, work_dir: Path, iso_env: dict[str, str], timeout_s: float,
) -> dict[str, JsonData]:
    bench_ops, cand_toml, _ = prepare_benchmark_candidate(
        plan, inferyard_bin=inferyard_bin, executable=executable, inst_path=inst_path,
        engine_dir=engine_dir, model_path=model_path, port=port, work_dir=work_dir, iso_env=iso_env,
    )
    return execute_bound_benchmark(
        bench_ops, cand_toml, inferyard_bin=inferyard_bin, server_pid=server_pid,
        base_url=base_url, iso_env=iso_env, timeout_s=timeout_s,
    )


def expected_auto_tune_source(family: str) -> str:
    """Return canonical auto-tune provenance source ID (e.g. 'llama-cpp' -> 'llama_cpp_auto')."""
    return f"{family.strip().lower().replace('-', '_')}_auto"


def _format_minutes_arg(minutes: float) -> str:
    if not math.isfinite(minutes) or minutes <= 0:
        raise ValueError(f"tune_minutes must be a positive finite number (got {minutes!r})")
    formatted = f"{minutes:.6f}".rstrip("0").rstrip(".")
    return formatted or "2"


def _run_cli_process_group(
    cmd: list[str], *, env: dict[str, str], timeout_s: float, cwd: Path | None = None
) -> tuple[int, dict[str, JsonData], str]:
    """Run a CLI command in an isolated process group so timeouts terminate child engine trees cleanly."""
    creationflags = getattr(subprocess, "CREATE_NEW_PROCESS_GROUP", 0) if platform.system() == "Windows" else 0
    proc = subprocess.Popen(
        cmd, cwd=cwd, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
        start_new_session=(platform.system() != "Windows"), creationflags=creationflags,
    )
    try:
        stdout, stderr = proc.communicate(timeout=timeout_s)
    except subprocess.TimeoutExpired as exc:
        terminate_process_tree(proc, timeout_s=10.0)
        try:
            proc.communicate(timeout=2.0)
        except (OSError, subprocess.SubprocessError):
            pass
        raise TimeoutError(f"CLI command '{_summarize_cli_cmd(cmd)}' timed out after {timeout_s:.1f}s") from exc
    except BaseException:
        terminate_process_tree(proc, timeout_s=10.0)
        raise
    rc = 0 if proc.returncode is None else int(proc.returncode)
    return rc, parse_json_stdout(stdout or ""), (stderr or stdout or "").strip()


def build_auto_tune_commands(
    plan: EnginePlan,
    *,
    inferyard_bin: Path,
    executable: Path,
    inst_path: Path | None,
    engine_dir: Path,
    model_path: Path,
    work_dir: Path,
    tune_minutes: float = 2.0,
    boot_timeout_s: float = 180.0,
    context_size: int = 2048,
) -> tuple[list[str], list[str], Path]:
    """Construct verified `inferyard tune <family>` plan and run commands plus output artifact path."""
    minutes_str = _format_minutes_arg(tune_minutes)
    driver = plan.driver or get_driver_manifest().get(plan.family)
    uses_overlay_config = driver is not None and driver.requires_runtime_config
    has_canonical_inst = (
        inst_path is not None and inst_path.is_file() and inst_path.name.lower() == "installation.json"
    )
    out_path = work_dir / "auto-tune.json"

    base: list[str] = [str(inferyard_bin), "tune", plan.family]
    if uses_overlay_config:
        engine_ref = inst_path if has_canonical_inst else engine_dir
        base.extend(["--engine-dir", str(engine_ref)])
    elif has_canonical_inst:
        base.extend(["--installation", str(inst_path)])
    else:
        base.extend(["--engine", str(executable)])

    base.extend(["--model", str(model_path)])
    if not uses_overlay_config and plan.family == "splash":
        if draft_val := resolve_splash_draft_model(model_path):
            base.extend(["--draft-model", draft_val])

    base.extend([
        "--context", str(max(1, int(context_size))),
        "--mode", "quick",
        "--goal", "speed",
        "--use", "chat",
        "--minutes", minutes_str,
    ])
    plan_cmd = [*base, "--plan", "--json"]
    run_cmd = list(base)
    if uses_overlay_config:
        run_cmd.append("--no-quiet-check")
    else:
        boot_sec = max(30, min(600, int(round(boot_timeout_s))))
        run_cmd.extend(["--boot-timeout", str(boot_sec)])
    run_cmd.extend(["--out", str(out_path), "--json"])
    return plan_cmd, run_cmd, out_path


def run_auto_tune(
    plan: EnginePlan,
    *,
    inferyard_bin: Path,
    executable: Path,
    inst_path: Path | None,
    engine_dir: Path,
    model_path: Path,
    work_dir: Path,
    iso_env: dict[str, str],
    tune_minutes: float = 2.0,
    boot_timeout_s: float = 180.0,
    context_size: int = 2048,
) -> StageOutcome:
    """Execute opt-in `auto_tune` verification stage (--plan --json followed by bounded quick run)."""
    driver = plan.driver or get_driver_manifest().get(plan.family)
    if driver is None or not driver.supports_native_auto_tune:
        return StageOutcome(
            "auto_tune",
            "SKIPPED",
            0.0,
            f"{plan.family} driver does not support native auto-tune",
            {"supported": False},
        )

    t0 = time.perf_counter()
    uses_overlay_config = driver.requires_runtime_config
    plan_cmd, run_cmd, out_path = build_auto_tune_commands(
        plan,
        inferyard_bin=inferyard_bin,
        executable=executable,
        inst_path=inst_path,
        engine_dir=engine_dir,
        model_path=model_path,
        work_dir=work_dir,
        tune_minutes=tune_minutes,
        boot_timeout_s=boot_timeout_s,
        context_size=context_size,
    )
    tune_env = dict(iso_env)
    if platform.system() == "Linux" and driver.update_strategy == "direct_binary":
        bin_dir = str(executable.parent)
        existing_ld = tune_env.get("LD_LIBRARY_PATH", "")
        parts = [p for p in existing_ld.split(":") if p]
        if bin_dir not in parts:
            tune_env["LD_LIBRARY_PATH"] = f"{bin_dir}:{existing_ld}" if existing_ld else bin_dir

    rc, plan_doc, err = _run_cli_process_group(plan_cmd, env=tune_env, timeout_s=60.0)
    if rc != 0:
        return StageOutcome("auto_tune", STATUS_FAIL, time.perf_counter() - t0, f"tune plan failed (exit {rc}): {err}")
    if not plan_doc:
        return StageOutcome("auto_tune", STATUS_FAIL, time.perf_counter() - t0, f"tune plan returned malformed JSON: {err}")

    plan_status = str(plan_doc.get("status") or "").strip().lower()
    plan_details = extract_details(plan_doc)
    raw_plan = plan_details.get("plan")
    plan_obj = raw_plan if isinstance(raw_plan, dict) else {}

    if plan_status == "unsupported" or plan_obj.get("supported") is False:
        reason = (
            str(plan_obj.get("unsupported_reason") or "").strip()
            or str(plan_obj.get("error_code") or "").strip()
            or str(plan_details.get("reason") or "").strip()
            or "auto-tune unsupported on this host/model"
        )
        return StageOutcome(
            "auto_tune",
            "SKIPPED",
            time.perf_counter() - t0,
            reason,
            {"supported": False, "plan_status": plan_status or "unsupported"},
        )

    if plan_status != "planned" or plan_obj.get("supported") is not True:
        return StageOutcome(
            "auto_tune",
            STATUS_FAIL,
            time.perf_counter() - t0,
            f"unexpected tune plan response (status={plan_status!r}, supported={plan_obj.get('supported')!r})",
        )

    run_timeout_s = float(max(180, int(math.ceil(tune_minutes * 60.0)) + 180))
    rc, run_doc, err = _run_cli_process_group(run_cmd, env=tune_env, timeout_s=run_timeout_s)
    if rc != 0:
        return StageOutcome("auto_tune", STATUS_FAIL, time.perf_counter() - t0, f"tune run failed (exit {rc}): {err}")
    if not run_doc:
        return StageOutcome("auto_tune", STATUS_FAIL, time.perf_counter() - t0, f"tune run returned malformed JSON: {err}")

    run_status = str(run_doc.get("status") or "").strip().lower()
    if run_status not in _VALID_AUTO_TUNE_OUTCOMES:
        return StageOutcome(
            "auto_tune",
            STATUS_FAIL,
            time.perf_counter() - t0,
            f"tune run returned invalid status {run_status!r} (expected one of {sorted(_VALID_AUTO_TUNE_OUTCOMES)})",
        )

    run_details = extract_details(run_doc)
    raw_result = run_details.get("result")
    result_obj = raw_result if isinstance(raw_result, dict) else {}
    if "outcome" in result_obj:
        stdout_outcome = str(result_obj.get("outcome") or "").strip().lower()
        if stdout_outcome != run_status:
            return StageOutcome(
                "auto_tune",
                STATUS_FAIL,
                time.perf_counter() - t0,
                f"tune stdout result.outcome {stdout_outcome!r} mismatches status {run_status!r}",
            )

    if not out_path.is_file():
        return StageOutcome(
            "auto_tune",
            STATUS_FAIL,
            time.perf_counter() - t0,
            f"auto-tune artifact missing: {out_path.name}",
        )
    try:
        artifact = json.loads(out_path.read_text(encoding="utf-8"))
    except (OSError, ValueError) as exc:
        return StageOutcome(
            "auto_tune",
            STATUS_FAIL,
            time.perf_counter() - t0,
            f"auto-tune artifact invalid JSON: {exc}",
        )
    if not isinstance(artifact, dict):
        return StageOutcome(
            "auto_tune",
            STATUS_FAIL,
            time.perf_counter() - t0,
            "auto-tune artifact must contain a JSON object",
        )

    expected_source = expected_auto_tune_source(plan.family)
    if uses_overlay_config:
        prov = artifact.get("inferyard_tuning")
        if not isinstance(prov, dict):
            return StageOutcome(
                "auto_tune",
                STATUS_FAIL,
                time.perf_counter() - t0,
                "auto-tune artifact missing inferyard_tuning provenance object",
            )
        actual_source = str(prov.get("source") or "").strip()
        if actual_source != expected_source:
            return StageOutcome(
                "auto_tune",
                STATUS_FAIL,
                time.perf_counter() - t0,
                f"auto-tune provenance source mismatch: got {actual_source!r}, expected {expected_source!r}",
            )
    else:
        art_outcome = str(artifact.get("outcome") or "").strip().lower()
        if art_outcome not in _VALID_AUTO_TUNE_OUTCOMES or art_outcome != run_status:
            return StageOutcome(
                "auto_tune",
                STATUS_FAIL,
                time.perf_counter() - t0,
                f"auto-tune artifact outcome {art_outcome!r} invalid or mismatches stdout status {run_status!r}",
            )
        art_engine = str(artifact.get("engine") or "").strip().lower()
        if art_engine != plan.family:
            return StageOutcome(
                "auto_tune",
                STATUS_FAIL,
                time.perf_counter() - t0,
                f"auto-tune artifact engine mismatch: got {art_engine!r}, expected {plan.family!r}",
            )
        actual_source = str(artifact.get("source") or "").strip()
        if actual_source != expected_source:
            return StageOutcome(
                "auto_tune",
                STATUS_FAIL,
                time.perf_counter() - t0,
                f"auto-tune provenance source mismatch: got {actual_source!r}, expected {expected_source!r}",
            )

    metrics: dict[str, JsonData] = {
        "outcome": run_status,
        "source": expected_source,
        "artifact": out_path.name,
    }
    gain_pct = result_obj.get("gain_pct")
    if isinstance(gain_pct, (int, float)) and not isinstance(gain_pct, bool):
        metrics["gain_pct"] = round(float(gain_pct), 2)
    detail = f"outcome={run_status} source={expected_source}"
    if "gain_pct" in metrics:
        detail += f" gain_pct={metrics['gain_pct']:+.2f}%"
    return StageOutcome("auto_tune", STATUS_PASS, time.perf_counter() - t0, detail, metrics)
