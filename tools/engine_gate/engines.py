"""Integration test specifications and launch builders for all InferYard engine families."""

from __future__ import annotations

import json
import os
import platform
import shutil
import subprocess
import threading
from dataclasses import dataclass
from pathlib import Path

from ._util import REPO_ROOT, ensure_cached_file
from .manifest import (
    get_driver_manifest,
    load_driver_manifest,
    resolve_builds_for_host,
    unsupported_reason,
)
from .models import (
    EXIT_SKIPPED_UNSUPPORTED,
    STATUS_SKIPPED_UNSUPPORTED,
    BuildSpec,
    DriverManifest,
    EngineRunResult,
    HostCapabilities,
    ReleaseSpec,
    VerifiedCatalog,
)

GGUF_MODEL_ID = "unsloth/SmolLM2-135M-Instruct-GGUF"
GGUF_MODEL_FILENAME = "SmolLM2-135M-Instruct-Q4_K_M.gguf"
GGUF_MODEL_URL = (
    "https://huggingface.co/unsloth/SmolLM2-135M-Instruct-GGUF/resolve/"
    "9e6855bc4be717fca1ef21360a1db4b29d5c559a/SmolLM2-135M-Instruct-Q4_K_M.gguf"
)
MLX_MODEL_ID = "mlx-community/SmolLM2-135M-Instruct-8bit"
MLX_MODEL_SOURCE = (
    "https://huggingface.co/mlx-community/SmolLM2-135M-Instruct-8bit/tree/"
    "0f0d9b8218915bc34d401e1a340b8c049d300d5e"
)
VLM_MODEL_ID = "mlx-community/SmolVLM-256M-Instruct-bf16"
VLM_MODEL_SOURCE = "https://huggingface.co/mlx-community/SmolVLM-256M-Instruct-bf16"
HF_MODEL_ID = "HuggingFaceTB/SmolLM2-135M-Instruct"
HF_MODEL_BASE = (
    "https://huggingface.co/HuggingFaceTB/SmolLM2-135M-Instruct/resolve/"
    "12fd25f77366fa6b3b4b768ec3050bf629380bac"
)
HF_MODEL_FILES: tuple[str, ...] = (
    "config.json", "generation_config.json", "model.safetensors",
    "special_tokens_map.json", "tokenizer.json", "tokenizer_config.json",
)
DEFAULT_SERVED_MODEL = "smollm2-gate"
_MODEL_LOCKS_GUARD = threading.Lock()
_MODEL_LOCKS: dict[str, threading.Lock] = {}


def _model_cache_lock(key: str) -> threading.Lock:
    with _MODEL_LOCKS_GUARD:
        lock = _MODEL_LOCKS.get(key)
        if lock is None:
            lock = threading.Lock()
            _MODEL_LOCKS[key] = lock
        return lock
_HEALTH_PATHS: tuple[str, ...] = ("/health", "/v1/models")
_SPLASH_HEALTH_PATHS: tuple[str, ...] = ("/ready", "/health", "/v1/models")


def _resolve_model_spec(family: str, driver: DriverManifest) -> tuple[str, str, str, bool, bool]:
    """Derive test fixture model_id, model_kind, env_var, cleanup_large, supports_vlm from DriverManifest."""
    if family == "splash":
        return "local-splash-fixture", "splash", "INFERYARD_GATE_SPLASH_MODEL", False, False

    primary = driver.primary_format
    has_mlx_vlm = "mlx-vlm" in driver.companion_packages
    env_slug = "GGUF" if primary == "gguf" else ("MLX" if has_mlx_vlm else family.upper().replace("-", "_"))
    env_var = f"INFERYARD_GATE_{env_slug}_MODEL"

    if primary == "gguf":
        return GGUF_MODEL_ID, "gguf", env_var, False, False
    if primary == "directory":
        if driver.apple_silicon_only:
            return MLX_MODEL_ID, "mlx_dir", env_var, False, has_mlx_vlm
        return HF_MODEL_ID, "hf_dir", env_var, False, False
    if primary == "strata_pack" or driver.requires_runtime_config:
        return f"local-{family}-fixture", "strata_pack", env_var, False, False
    if primary == "ninfer":
        return f"local-{family}-fixture", "ninfer", env_var, True, False
    raise ValueError(f"unsupported primary_format {primary!r} for engine family {family!r}")


@dataclass(frozen=True)
class EnginePlan:
    track: str
    family: str
    version: str
    target: str
    build: BuildSpec
    release: ReleaseSpec
    model_id: str
    model_kind: str
    model_env_var: str
    health_paths: tuple[str, ...]
    cleanup_large_extract: bool = False
    supports_vlm_check: bool = False
    driver: DriverManifest | None = None


@dataclass(frozen=True)
class LaunchSpec:
    argv: tuple[str, ...]
    cwd: Path
    env: dict[str, str]
    served_model: str
    model_for_benchmark: Path


def plan_track_runs(
    catalog: VerifiedCatalog,
    host: HostCapabilities,
    *,
    engines: tuple[str, ...] = (),
    tracks: tuple[str, ...] = (),
    driver_manifest: dict[str, DriverManifest] | None = None,
) -> tuple[list[EnginePlan], list[EngineRunResult]]:
    """Build runnable EnginePlans and skipped-unsupported records for selected tracks."""
    selected_engines = {e.strip().lower() for e in engines if e.strip() and e.strip().lower() != "all"}
    selected_tracks = {t.strip() for t in tracks if t.strip()}
    if unknown_f := sorted(selected_engines - set(catalog.engines.keys())):
        raise ValueError(f"unknown engine family: {', '.join(unknown_f)}")
    if unknown_t := sorted(selected_tracks - {r.track for r in catalog.all_releases()}):
        raise ValueError(f"unknown track: {', '.join(unknown_t)}")

    manifest = driver_manifest if driver_manifest is not None else get_driver_manifest()
    plans: list[EnginePlan] = []
    skipped: list[EngineRunResult] = []
    for rel in catalog.all_releases():
        if (selected_engines and rel.family not in selected_engines) or (selected_tracks and rel.track not in selected_tracks):
            continue
        matched = resolve_builds_for_host(rel, host, driver_manifest=manifest)
        if not matched:
            skipped.append(
                EngineRunResult(
                    track=rel.track, family=rel.family, version=rel.version, target=host.platform_key,
                    status=STATUS_SKIPPED_UNSUPPORTED, exit_code=EXIT_SKIPPED_UNSUPPORTED,
                    reason=unsupported_reason(rel, host, driver_manifest=manifest),
                )
            )
            continue
        driver = manifest.get(rel.family)
        if driver is None:
            raise ValueError(f"unsupported engine family: {rel.family!r}")
        model_id, model_kind, env_var, cleanup_large, supports_vlm = _resolve_model_spec(rel.family, driver)
        health_paths = _SPLASH_HEALTH_PATHS if rel.family == "splash" else _HEALTH_PATHS
        for target, build in matched:
            plans.append(
                EnginePlan(
                    track=rel.track, family=rel.family, version=rel.version, target=target,
                    build=build, release=rel, model_id=model_id, model_kind=model_kind,
                    model_env_var=env_var, health_paths=health_paths,
                    cleanup_large_extract=cleanup_large, supports_vlm_check=supports_vlm,
                    driver=driver,
                )
            )
    return plans, skipped


def build_prepare_command(
    catalog: VerifiedCatalog,
    plan: EnginePlan,
    *,
    inferyard_bin: Path,
    engine_dir: Path,
    data_dir: Path,
    driver_manifest: dict[str, DriverManifest] | None = None,
    cached_artifacts: dict[str, Path] | None = None,
) -> list[str]:
    """Construct the exact `inferyard engine prepare*` command for a given EnginePlan."""
    build, rel, cli = plan.build, plan.release, str(inferyard_bin)
    local_map = cached_artifacts or {}
    manifest = driver_manifest if driver_manifest is not None else get_driver_manifest()
    driver = plan.driver or manifest.get(plan.family)
    strategy = driver.update_strategy if driver is not None else ""
    if not strategy:
        strategy = {"direct_download": "direct_binary"}.get(build.acquire_mode, build.acquire_mode)

    if strategy == "direct_binary":
        if not build.artifacts:
            raise ValueError(f"{plan.track}/{plan.target} missing primary artifact")
        art = build.artifacts[0]
        cmd = [cli, "engine", "prepare", "--source", art.url, "--out", str(engine_dir), "--expected-sha256", art.sha256]
        if build.profile:
            cmd.extend(["--profile", build.profile])
        for ref in build.runtime_refs:
            rt = catalog.shared_runtimes[ref]
            cmd.extend(["--runtime-source", rt.url, "--runtime-expected-sha256", rt.sha256])
        return cmd

    if strategy == "managed_venv":
        mv = build.managed_venv
        cmd = [
            cli, "engine", "prepare-venv", "--family", plan.family, "--out", str(engine_dir),
            "--python", mv.python if mv is not None else "3.12",
            "--version", rel.version, "--release-id", rel.id, "--build-id", build.id,
        ]
        for art in build.artifacts:
            wheel_ref = str(local_map[art.url]) if art.url in local_map else art.url
            cmd.extend(["--wheel-url", wheel_ref])
        if mv is not None:
            for pkg in (*mv.packages, *mv.companion_packages):
                cmd.extend(["--package", pkg])
        return cmd

    if strategy == "managed_setup":
        if rel.source is not None:
            if not build.artifacts:
                raise ValueError(f"{plan.track}/{plan.target} missing prebuilt artifact")
            prebuilt = build.artifacts[0]
            src_ref = str(local_map[rel.source.url]) if rel.source.url in local_map else rel.source.url
            pre_ref = str(local_map[prebuilt.url]) if prebuilt.url in local_map else prebuilt.url
            return [
                cli, "engine", f"prepare-{plan.family}", "--engine-only", "--out", str(engine_dir),
                "--data-dir", str(data_dir), "--backend", build.backend or "metal",
                "--source", src_ref, "--expected-sha256", rel.source.sha256,
                "--prebuilt-source", pre_ref, "--prebuilt-expected-sha256", prebuilt.sha256,
            ]
        if not build.artifacts:
            raise ValueError(f"{plan.track}/{plan.target} missing managed_setup artifact")
        art = build.artifacts[0]
        term_ref = str(local_map[art.url]) if art.url in local_map else art.url
        cmd = [
            cli, "engine", f"prepare-{plan.family}", "--out", str(engine_dir), "--data-dir", str(data_dir),
            "--terminal", term_ref, "--expected-sha256", art.sha256, "--release-version", rel.version,
        ]
        if build.feed_url:
            cmd.extend(["--feed", build.feed_url])
        return cmd

    raise ValueError(f"unsupported engine family for prepare: {plan.family!r} (strategy={strategy!r})")


def expected_mlx_versions(build: BuildSpec) -> dict[str, str]:
    """Extract expected package versions for mlx, mlx-lm, and mlx-vlm from build artifacts."""
    return {
        art.label.strip().lower(): art.version
        for art in build.artifacts
        if art.label.strip().lower() in {"mlx", "mlx-lm", "mlx-vlm"} and art.version
    }


def resolve_model_fixture(
    plan: EnginePlan,
    *,
    cache_dir: Path,
    inferyard_bin: Path,
    env: dict[str, str],
) -> Path:
    """Locate or download the minimal test model for an EnginePlan without touching ~/.inferyard."""
    override = os.environ.get(plan.model_env_var, "").strip()
    if not override and plan.model_kind == "mlx_dir" and plan.model_env_var != "INFERYARD_GATE_MLX_MODEL":
        override = os.environ.get("INFERYARD_GATE_MLX_MODEL", "").strip()
    if override:
        candidate = Path(override).expanduser().resolve()
        if not candidate.exists():
            raise FileNotFoundError(f"{plan.model_env_var} path does not exist: {candidate}")
        return candidate

    if plan.model_kind == "gguf":
        dst = cache_dir / "gguf" / GGUF_MODEL_FILENAME
        with _model_cache_lock(f"gguf:{dst}"):
            return ensure_cached_file(GGUF_MODEL_URL, dst)

    if plan.model_kind == "mlx_dir":
        dst = cache_dir / "mlx" / "smollm2-135m-8bit"
        with _model_cache_lock(f"mlx:{dst}"):
            if not (dst / "config.json").is_file():
                shutil.rmtree(dst, ignore_errors=True)
                dst.parent.mkdir(parents=True, exist_ok=True)
                res = subprocess.run(
                    [str(inferyard_bin), "model", "acquire", "--kind", "directory", "--source", MLX_MODEL_SOURCE, "--out", str(dst)],
                    env=env, capture_output=True, text=True, check=False,
                )
                if res.returncode != 0:
                    raise RuntimeError(f"failed to acquire MLX test model: {(res.stderr or res.stdout).strip()}")
        return dst

    if plan.model_kind == "hf_dir":
        dst = cache_dir / "hf" / "smollm2-135m-instruct"
        with _model_cache_lock(f"hf:{dst}"):
            for name in HF_MODEL_FILES:
                ensure_cached_file(f"{HF_MODEL_BASE}/{name}", dst / name)
        return dst

    if plan.model_kind in {"strata_pack", "strata", "polystrata"}:
        fam_cache = cache_dir / plan.family
        if fam_cache.is_dir():
            for cfg in sorted(fam_cache.rglob("strata-*.json")):
                if cfg.is_file():
                    return cfg
            for gguf in sorted(fam_cache.rglob("*.gguf")):
                if gguf.is_file():
                    return gguf
        for cfg in sorted(cache_dir.glob("strata-*.json")):
            if cfg.is_file():
                return cfg
        raise FileNotFoundError(
            f"{plan.family} requires a model fixture: set {plan.model_env_var} "
            f"to a compatible strata-*.json config or supported MoE GGUF (or place it under --cache-dir/{plan.family}/)"
        )

    if plan.model_kind == "splash":
        fam_cache = cache_dir / "splash"
        if fam_cache.is_dir():
            for gguf in sorted(fam_cache.rglob("*.gguf")):
                if gguf.is_file():
                    return gguf
            for cfg in sorted(fam_cache.rglob("config.json")):
                if cfg.is_file():
                    return cfg.parent
        raise FileNotFoundError(
            "splash requires a model fixture: set INFERYARD_GATE_SPLASH_MODEL "
            "to a compatible GGUF file or MLX directory (optionally set "
            "INFERYARD_GATE_SPLASH_DRAFT_MODEL for a DFlash2 draft model, "
            "or place a .gguf / MLX directory under --cache-dir/splash/)"
        )

    if plan.model_kind == "ninfer":
        for nf in sorted(cache_dir.rglob("*.ninfer")):
            if nf.is_file():
                return nf
        raise FileNotFoundError(
            "ninfer requires a .ninfer model fixture: set INFERYARD_GATE_NINFER_MODEL "
            "or place a .ninfer file under --cache-dir"
        )

    raise ValueError(f"unsupported model_kind: {plan.model_kind!r}")


def _write_strata_gguf_config(gguf_path: Path, work_dir: Path, backend: str) -> Path:
    cfg_path = work_dir / "strata-gate-config.json"
    cfg_path.write_text(
        json.dumps({"model": str(gguf_path), "backend": backend or "metal", "context": 2048, "parallel": 1}, indent=2) + "\n",
        encoding="utf-8",
    )
    return cfg_path


def _find_strata_server_script(engine_dir: Path) -> Path:
    for rel in ("serve/server.py", "terminal/current/serve/server.py", "terminal/serve/server.py"):
        if (cand := engine_dir / rel).is_file():
            return cand
    for match in sorted(engine_dir.rglob("server.py")):
        if match.parent.name == "serve":
            return match
    return engine_dir / "serve" / "server.py"


def build_launch_spec(
    plan: EnginePlan,
    *,
    executable: Path,
    engine_dir: Path,
    model_path: Path,
    port: int,
    work_dir: Path,
    repo_root: Path = REPO_ROOT,
) -> LaunchSpec:
    """Build exact server command line, cwd, and env for launching an engine on localhost."""
    extra_env: dict[str, str] = {}
    served = DEFAULT_SERVED_MODEL
    host_args = ("--host", "127.0.0.1", "--port", str(port))

    if plan.family == "llama-cpp":
        ngl = "999" if plan.build.backend in {"metal", "cuda"} else "0"
        extra_env["LLAMA_ARG_FIT"] = "off"
        if platform.system() == "Linux":
            existing_ld = os.environ.get("LD_LIBRARY_PATH", "")
            bin_dir = str(executable.parent)
            extra_env["LD_LIBRARY_PATH"] = f"{bin_dir}:{existing_ld}" if existing_ld else bin_dir
        argv = (str(executable), "-m", str(model_path), "-ngl", ngl, "-c", "2048", "-np", "1", "--alias", served, *host_args)
        return LaunchSpec(argv, executable.parent, extra_env, served, model_path)

    if plan.family == "mlx-lm":
        extra_env.update({"HF_HUB_OFFLINE": "1", "TRANSFORMERS_OFFLINE": "1"})
        mlx_server = repo_root / "internal" / "embedded" / "data" / "local_engine" / "mlx_server.py"
        if mlx_server.is_file():
            argv = (str(executable), str(mlx_server), "--model", str(model_path), "--max-model-len", "2048", "--served-model-name", served, *host_args)
        else:
            argv = (str(executable), "-m", "mlx_lm.server", "--model", str(model_path), *host_args)
        return LaunchSpec(argv, engine_dir, extra_env, served, model_path)

    if plan.family == "vllm":
        extra_env.update({"VLLM_NO_USAGE_STATS": "1", "HF_HUB_OFFLINE": "1", "TRANSFORMERS_OFFLINE": "1"})
        args = [
            str(executable), "-m", "vllm.entrypoints.openai.api_server", "--model", str(model_path),
            "--max-model-len", "2048", "--max-num-seqs", "1", "--gpu-memory-utilization", "0.40",
            "--served-model-name", served,
        ]
        if plan.build.platform.startswith("darwin/") or plan.build.backend == "cpu":
            args.append("--enforce-eager")
        args.extend(host_args)
        return LaunchSpec(tuple(args), engine_dir, extra_env, served, model_path)

    if plan.family == "omlx":
        extra_env.update({"HF_HUB_OFFLINE": "1", "TRANSFORMERS_OFFLINE": "1"})
        models_root = work_dir / "omlx-models"
        models_root.mkdir(parents=True, exist_ok=True)
        if not (link := models_root / served).exists():
            os.symlink(model_path, link)
        argv = (
            str(executable), "-m", "omlx.cli", "serve", "--model-dir", str(models_root),
            "--no-hf-cache", "--headless", "--max-concurrent-requests", "1", "--no-cache", *host_args,
        )
        return LaunchSpec(argv, engine_dir, extra_env, served, model_path)

    driver = plan.driver or get_driver_manifest().get(plan.family)
    if driver is not None and driver.requires_runtime_config:
        extra_env.update({"HF_HUB_OFFLINE": "1", "TRANSFORMERS_OFFLINE": "1"})
        runtime_cfg = model_path if model_path.suffix.lower() == ".json" else _write_strata_gguf_config(model_path, work_dir, plan.build.backend)
        argv = (str(executable), str(_find_strata_server_script(engine_dir)), "--engine", "strata", "--config", str(runtime_cfg), *host_args)
        return LaunchSpec(argv, engine_dir, extra_env, served, runtime_cfg)

    if plan.family == "splash":
        extra_env.update({"HF_HUB_OFFLINE": "1", "TRANSFORMERS_OFFLINE": "1"})
        args = [
            str(executable), "serve", "--model", "local/splash-gate", "--model-dir", str(model_path),
            "--served-model-name", served, "--announce-served-name",
            "--max-context", "2048", "--max-concurrent-requests", "1", "--no-webui",
        ]
        if draft_raw := os.environ.get("INFERYARD_GATE_SPLASH_DRAFT_MODEL", "").strip():
            draft_val = str(Path(draft_raw).expanduser()) if draft_raw.startswith("~") else draft_raw
            args.extend(["--draft-model", draft_val])
        args.extend(host_args)
        return LaunchSpec(tuple(args), engine_dir, extra_env, served, model_path)

    if plan.family == "ninfer":
        argv = (
            str(executable), str(model_path), "--max-context", "2048", "--model-id", served,
            "--kv-dtype", "int8", "--host-cache-mib", "1024", *host_args,
        )
        return LaunchSpec(argv, executable.parent, extra_env, served, model_path)

    raise ValueError(f"unsupported launch family: {plan.family!r}")
