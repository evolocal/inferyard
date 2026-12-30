"""Multimodal image+text and VLM server probes for engine_gate Stage 3."""

from __future__ import annotations

import os
import platform
import shutil
import subprocess
from pathlib import Path

from ._util import pick_free_port, terminate_process_tree, tiny_png_data_uri
from .contract_stages import (
    _prepare_vlm_launch,
    _verify_vlm_apc,
    extract_chat_metrics,
    http_post_json,
    parse_json_stdout,
    poll_server_ready,
    run_cli,
)
from .engines import DEFAULT_SERVED_MODEL, VLM_MODEL_FALLBACK_SOURCE, VLM_MODEL_SOURCE
from .models import STATUS_PASS, JsonData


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


def run_vlm_check(
    executable: Path, work_dir: Path, *, inferyard_bin: Path, cache_dir: Path,
    with_vlm: bool, inference_timeout_s: float, iso_env: dict[str, str],
    inst_path: Path | None = None,
) -> str:
    """Verify mlx-vlm import or live mlx_vlm.server APC + multimodal inference."""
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
            run_multimodal_probe(base, vlm_served, inference_timeout_s)
            return STATUS_PASS
        except BaseException as exc:
            vlm_err = exc
            raise
        finally:
            if not terminate_process_tree(vlm_proc, timeout_s=10.0) and vlm_err is None:
                raise RuntimeError("failed to terminate mlx_vlm server process tree")
