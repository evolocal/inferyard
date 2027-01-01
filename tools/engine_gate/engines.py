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

from ._util import REPO_ROOT, ensure_cached_file, resolve_splash_draft_model
from .fixtures import (
    DEFAULT_SERVED_MODEL as DEFAULT_SERVED_MODEL, GGUF_MMPROJ_FALLBACK_URL as GGUF_MMPROJ_FALLBACK_URL,
    GGUF_MMPROJ_FILENAME as GGUF_MMPROJ_FILENAME, GGUF_MMPROJ_SHA256 as GGUF_MMPROJ_SHA256,
    GGUF_MMPROJ_URL as GGUF_MMPROJ_URL, GGUF_MODEL_FALLBACK_URL as GGUF_MODEL_FALLBACK_URL,
    GGUF_MODEL_FILENAME as GGUF_MODEL_FILENAME, GGUF_MODEL_ID as GGUF_MODEL_ID,
    GGUF_MODEL_SHA256 as GGUF_MODEL_SHA256, GGUF_MODEL_URL as GGUF_MODEL_URL,
    GGUF_SOURCE_JSON_FALLBACK_URL as GGUF_SOURCE_JSON_FALLBACK_URL, GGUF_SOURCE_JSON_URL as GGUF_SOURCE_JSON_URL,
    HF_MODEL_BASE as HF_MODEL_BASE, HF_MODEL_FALLBACK_BASE as HF_MODEL_FALLBACK_BASE,
    HF_MODEL_FILES as HF_MODEL_FILES, HF_MODEL_ID as HF_MODEL_ID,
    HF_MODEL_WEIGHTS_SHA256 as HF_MODEL_WEIGHTS_SHA256, LEGACY_POLYSTRATA_AUTO_DIRS,
    MLX_MODEL_FALLBACK_SOURCE as MLX_MODEL_FALLBACK_SOURCE, MLX_MODEL_ID as MLX_MODEL_ID,
    MLX_MODEL_SOURCE as MLX_MODEL_SOURCE, NINFER_MODEL_FALLBACK_URL as NINFER_MODEL_FALLBACK_URL,
    NINFER_MODEL_FILENAME as NINFER_MODEL_FILENAME, NINFER_MODEL_ID as NINFER_MODEL_ID,
    NINFER_MODEL_SHA256 as NINFER_MODEL_SHA256, NINFER_MODEL_URL as NINFER_MODEL_URL,
    POLYSTRATA_MODEL_BASE as POLYSTRATA_MODEL_BASE, POLYSTRATA_MODEL_FALLBACK_BASE as POLYSTRATA_MODEL_FALLBACK_BASE,
    POLYSTRATA_MODEL_FILENAME as POLYSTRATA_MODEL_FILENAME, POLYSTRATA_MODEL_ID as POLYSTRATA_MODEL_ID,
    POLYSTRATA_MODEL_SHA256 as POLYSTRATA_MODEL_SHA256, POLYSTRATA_TOKENIZER_FILES as POLYSTRATA_TOKENIZER_FILES,
    SPLASH_DRAFT_CONFIG_SHA256 as SPLASH_DRAFT_CONFIG_SHA256, SPLASH_DRAFT_FILES as SPLASH_DRAFT_FILES,
    SPLASH_DRAFT_WEIGHTS_SHA256 as SPLASH_DRAFT_WEIGHTS_SHA256, SPLASH_MODEL_BASE as SPLASH_MODEL_BASE,
    SPLASH_MODEL_FALLBACK_BASE as SPLASH_MODEL_FALLBACK_BASE, SPLASH_MODEL_FILENAME as SPLASH_MODEL_FILENAME,
    SPLASH_MODEL_ID as SPLASH_MODEL_ID, SPLASH_MODEL_SHA256 as SPLASH_MODEL_SHA256,
    STRATA_MODEL_BASE as STRATA_MODEL_BASE, STRATA_MODEL_FALLBACK_BASE as STRATA_MODEL_FALLBACK_BASE,
    STRATA_MODEL_FILENAME as STRATA_MODEL_FILENAME, STRATA_MODEL_ID as STRATA_MODEL_ID,
    STRATA_MODEL_SHA256 as STRATA_MODEL_SHA256, STRATA_TOKENIZER_FILES as STRATA_TOKENIZER_FILES,
    VLM_MODEL_FALLBACK_SOURCE as VLM_MODEL_FALLBACK_SOURCE, VLM_MODEL_ID as VLM_MODEL_ID,
    VLM_MODEL_SOURCE as VLM_MODEL_SOURCE, download_splash_fixture, download_strata_fixture,
    find_prestaged_fixture, resolve_declared_mmproj,
)
from .manifest import get_driver_manifest, resolve_builds_for_host, unsupported_reason
from .models import (
    EXIT_SKIPPED_UNSUPPORTED, STATUS_SKIPPED_UNSUPPORTED,
    BuildSpec, DriverManifest, EngineRunResult, HostCapabilities, JsonData, ReleaseSpec, VerifiedCatalog,
)

_MODEL_LOCKS_GUARD = threading.Lock()
_MODEL_LOCKS: dict[str, threading.Lock] = {}


def _model_cache_lock(key: str) -> threading.Lock:
    with _MODEL_LOCKS_GUARD:
        return _MODEL_LOCKS.get(key) or _MODEL_LOCKS.setdefault(key, threading.Lock())
_HEALTH_PATHS: tuple[str, ...] = ("/health", "/v1/models")
_SPLASH_HEALTH_PATHS: tuple[str, ...] = ("/ready", "/health", "/v1/models")


def _resolve_model_spec(family: str, driver: DriverManifest) -> tuple[str, str, str, bool, bool]:
    """Derive test fixture model_id, model_kind, env_var, cleanup_large, supports_vlm from DriverManifest."""
    if family == "splash":
        return SPLASH_MODEL_ID, "splash", "INFERYARD_GATE_SPLASH_MODEL", False, False
    if family == "polystrata":
        return POLYSTRATA_MODEL_ID, "polystrata", "INFERYARD_GATE_POLYSTRATA_MODEL", False, False
    if family == "strata":
        return STRATA_MODEL_ID, "strata", "INFERYARD_GATE_STRATA_MODEL", False, False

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
        return NINFER_MODEL_ID, "ninfer", env_var, True, False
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


def _default_fixture_path(model_kind: str, cache_dir: Path) -> Path | None:
    rel = {
        "gguf": f"gguf/{GGUF_MODEL_FILENAME}",
        "mlx_dir": "mlx/inferyard-tiny-gemma4-vl-mlx-4bit",
        "hf_dir": "hf/inferyard-tiny-gemma4-vl-hd256",
        "polystrata": f"polystrata/inferyard-tiny-gemma4-vl/{POLYSTRATA_MODEL_FILENAME}",
        "strata": f"strata/inferyard-tiny-muse-glimmer/{STRATA_MODEL_FILENAME}",
        "splash": f"splash/inferyard-tiny-splash-flint/{SPLASH_MODEL_FILENAME}",
        "ninfer": f"ninfer/{NINFER_MODEL_FILENAME}",
    }.get(model_kind)
    return cache_dir / rel if rel is not None else None


def is_multimodal_fixture(plan: EnginePlan, model_path: Path | None, cache_dir: Path) -> bool:
    """Return True when the resolved fixture is the auto-managed tiny Gemma 4 VL model."""
    if model_path is None or plan.model_kind not in {"gguf", "mlx_dir", "hf_dir", "polystrata", "ninfer"}:
        return False
    default_path = _default_fixture_path(plan.model_kind, cache_dir)
    return default_path is not None and model_path.resolve() == default_path.resolve()


def attested_model_id(plan: EnginePlan, model_path: Path | None, cache_dir: Path) -> str:
    """Return plan.model_id for auto-managed tiny fixtures, or a redacted local id for overrides."""
    if model_path is None or (default_path := _default_fixture_path(plan.model_kind, cache_dir)) is None:
        return plan.model_id
    return plan.model_id if model_path.resolve() == default_path.resolve() else f"local-{plan.family}-fixture"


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

    default_dst = _default_fixture_path(plan.model_kind, cache_dir)
    if plan.model_kind == "gguf" and default_dst is not None:
        with _model_cache_lock(f"gguf:{default_dst}"):
            gguf_path = ensure_cached_file(GGUF_MODEL_URL, default_dst, expected_sha256=GGUF_MODEL_SHA256, fallback_urls=(GGUF_MODEL_FALLBACK_URL,))
            ensure_cached_file(GGUF_MMPROJ_URL, default_dst.parent / GGUF_MMPROJ_FILENAME, expected_sha256=GGUF_MMPROJ_SHA256, fallback_urls=(GGUF_MMPROJ_FALLBACK_URL,))
            ensure_cached_file(GGUF_SOURCE_JSON_URL, default_dst.parent / "source.json", fallback_urls=(GGUF_SOURCE_JSON_FALLBACK_URL,))
            return gguf_path

    if plan.model_kind == "mlx_dir" and default_dst is not None:
        with _model_cache_lock(f"mlx:{default_dst}"):
            if not ((default_dst / "config.json").is_file() and (default_dst / "model.safetensors").is_file()):
                acquired, last_err = False, ""
                for src in (MLX_MODEL_SOURCE, MLX_MODEL_FALLBACK_SOURCE):
                    shutil.rmtree(default_dst, ignore_errors=True)
                    default_dst.parent.mkdir(parents=True, exist_ok=True)
                    res = subprocess.run(
                        [str(inferyard_bin), "model", "acquire", "--kind", "directory", "--source", src, "--out", str(default_dst)],
                        env=env, capture_output=True, text=True, check=False,
                    )
                    if res.returncode == 0:
                        acquired = True
                        break
                    last_err = (res.stderr or res.stdout).strip()
                if not acquired:
                    raise RuntimeError(f"failed to acquire MLX test model: {last_err}")
        return default_dst

    if plan.model_kind == "hf_dir" and default_dst is not None:
        with _model_cache_lock(f"hf:{default_dst}"):
            for name in HF_MODEL_FILES:
                sha = HF_MODEL_WEIGHTS_SHA256 if name == "model.safetensors" else ""
                ensure_cached_file(f"{HF_MODEL_BASE}/{name}", default_dst / name, expected_sha256=sha, fallback_urls=(f"{HF_MODEL_FALLBACK_BASE}/{name}",))
        return default_dst

    if plan.model_kind == "polystrata" and default_dst is not None:
        fam_cache, auto_dir = cache_dir / "polystrata", default_dst.parent
        ignored_auto_dirs = (auto_dir, *(fam_cache / name for name in LEGACY_POLYSTRATA_AUTO_DIRS))
        if (found := find_prestaged_fixture(fam_cache, ignored_dirs=ignored_auto_dirs, include_configs=True)) is not None:
            return found
        for cfg in sorted(cache_dir.glob("strata-*.json")):
            if cfg.is_file():
                return cfg
        with _model_cache_lock(f"polystrata:{auto_dir}"):
            ensure_cached_file(f"{POLYSTRATA_MODEL_BASE}/{POLYSTRATA_MODEL_FILENAME}", default_dst, expected_sha256=POLYSTRATA_MODEL_SHA256, fallback_urls=(f"{POLYSTRATA_MODEL_FALLBACK_BASE}/{POLYSTRATA_MODEL_FILENAME}",))
            ensure_cached_file(f"{POLYSTRATA_MODEL_BASE}/{GGUF_MMPROJ_FILENAME}", auto_dir / GGUF_MMPROJ_FILENAME, expected_sha256=GGUF_MMPROJ_SHA256, fallback_urls=(f"{POLYSTRATA_MODEL_FALLBACK_BASE}/{GGUF_MMPROJ_FILENAME}",))
            ensure_cached_file(f"{POLYSTRATA_MODEL_BASE}/source.json", auto_dir / "source.json", fallback_urls=(f"{POLYSTRATA_MODEL_FALLBACK_BASE}/source.json",))
            for rel in POLYSTRATA_TOKENIZER_FILES:
                ensure_cached_file(f"{POLYSTRATA_MODEL_BASE}/{rel}", auto_dir / rel, fallback_urls=(f"{POLYSTRATA_MODEL_FALLBACK_BASE}/{rel}",))
        return default_dst

    if plan.model_kind in {"strata_pack", "strata"}:
        fam_cache = cache_dir / plan.family
        ignored = (default_dst.parent,) if default_dst is not None else ()
        if (found := find_prestaged_fixture(fam_cache, ignored_dirs=ignored, include_configs=True)) is not None:
            return found
        for cfg in sorted(cache_dir.glob("strata-*.json")):
            if cfg.is_file():
                return cfg
        if plan.model_kind == "strata" and default_dst is not None:
            with _model_cache_lock(f"strata:{default_dst.parent}"):
                return download_strata_fixture(default_dst, ensure_cached_file)
        raise FileNotFoundError(f"{plan.family} requires a model fixture: set {plan.model_env_var} to a compatible strata-*.json config or supported MoE GGUF (or place it under --cache-dir/{plan.family}/)")

    if plan.model_kind == "splash":
        fam_cache = cache_dir / "splash"
        ignored = (default_dst.parent,) if default_dst is not None else ()
        if (found := find_prestaged_fixture(fam_cache, ignored_dirs=ignored, include_config_dirs=True)) is not None:
            return found
        if default_dst is not None:
            with _model_cache_lock(f"splash:{default_dst.parent}"):
                return download_splash_fixture(default_dst, ensure_cached_file)
        raise FileNotFoundError("splash requires a model fixture: set INFERYARD_GATE_SPLASH_MODEL")

    if plan.model_kind == "ninfer" and default_dst is not None:
        with _model_cache_lock(f"ninfer:{default_dst}"):
            return ensure_cached_file(NINFER_MODEL_URL, default_dst, expected_sha256=NINFER_MODEL_SHA256, fallback_urls=(NINFER_MODEL_FALLBACK_URL,))

    raise ValueError(f"unsupported model_kind: {plan.model_kind!r}")


def _write_strata_gguf_config(gguf_path: Path, work_dir: Path, backend: str, engine_dir: Path | None = None, *, family: str = "") -> Path:
    cfg_path = work_dir / "strata-gate-config.json"
    doc: dict[str, JsonData] = {"model": str(gguf_path), "backend": backend or "metal", "context": 2048, "parallel": 1}
    if family == "strata":
        doc.update({"arch": "muse-glimmer", "exe": "component:strata-glimmer", "args": ["--model", str(gguf_path), "--max-context", "2048"]})
        for sub in ("strata-tokenizer", "tokenizer"):
            if (cand := gguf_path.parent / sub).is_dir() and (cand / "vocab.json").is_file():
                doc["tokenizer"] = str(cand)
                break
    mmproj = resolve_declared_mmproj(gguf_path)
    if engine_dir is not None and mmproj is not None:
        vname = "strata-vision.exe" if platform.system() == "Windows" else "strata-vision"
        vexe = next((p for p in sorted(engine_dir.rglob(vname)) if p.is_file()), None)
        if vexe is not None:
            doc["vision"] = {"exe": str(vexe), "mmproj": str(mmproj), "model": str(gguf_path)}
    cfg_path.write_text(json.dumps(doc, indent=2) + "\n", encoding="utf-8")
    return cfg_path


def _find_strata_server_script(engine_dir: Path) -> Path:
    for rel in ("serve/server.py", "terminal/current/serve/server.py", "terminal/serve/server.py"):
        if (cand := engine_dir / rel).is_file():
            return cand
    for match in sorted(engine_dir.rglob("server.py")):
        if match.parent.name == "serve":
            return match
    return engine_dir / "serve" / "server.py"


def vllm_gpu_memory_utilization(plan: EnginePlan, gpu_vram_mib: int = 0) -> str:
    return "0.80" if plan.build.backend == "cuda" and 0 < gpu_vram_mib <= 4096 else "0.40"


def build_launch_spec(
    plan: EnginePlan,
    *,
    executable: Path,
    engine_dir: Path,
    model_path: Path,
    port: int,
    work_dir: Path,
    repo_root: Path = REPO_ROOT,
    gpu_vram_mib: int = 0,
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
        args = [str(executable), "-m", str(model_path), "-ngl", ngl, "-c", "2048", "-np", "1", "--alias", served]
        if (mmproj := resolve_declared_mmproj(model_path)) is not None:
            args.extend(["--mmproj", str(mmproj), "--jinja"])
        args.extend(host_args)
        return LaunchSpec(tuple(args), executable.parent, extra_env, served, model_path)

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
            "--max-model-len", "4096", "--max-num-batched-tokens", "4096", "--max-num-seqs", "1",
            "--gpu-memory-utilization", vllm_gpu_memory_utilization(plan, gpu_vram_mib), "--served-model-name", served,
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
        if plan.family == "strata" and (components_dir := engine_dir / "components").is_dir():
            extra_env["STRATA_COMPONENTS_DIR"] = str(components_dir)
        runtime_cfg = model_path if model_path.suffix.lower() == ".json" else _write_strata_gguf_config(model_path, work_dir, plan.build.backend, engine_dir=engine_dir, family=plan.family)
        argv = (str(executable), str(_find_strata_server_script(engine_dir)), "--engine", "strata", "--config", str(runtime_cfg), *host_args)
        return LaunchSpec(argv, engine_dir, extra_env, served, runtime_cfg)

    if plan.family == "splash":
        extra_env.update({"HF_HUB_OFFLINE": "1", "TRANSFORMERS_OFFLINE": "1"})
        args = [
            str(executable), "serve", "--model", "local/splash-gate", "--model-dir", str(model_path),
            "--served-model-name", served, "--announce-served-name",
            "--max-context", "2048", "--max-concurrent-requests", "1", "--no-webui",
        ]
        if draft_val := resolve_splash_draft_model(model_path):
            args.extend(["--draft-model", draft_val, "--offline"])
        args.extend(host_args)
        return LaunchSpec(tuple(args), engine_dir, extra_env, served, model_path)

    if plan.family == "ninfer":
        args = [str(executable), str(model_path), "--max-context", "2048", "--model-id", served, "--kv-dtype", "int8", "--host-cache-mib", "1024"]
        if model_path.name == NINFER_MODEL_FILENAME:
            args.append("--vision")
        return LaunchSpec((*args, *host_args), executable.parent, extra_env, served, model_path)

    raise ValueError(f"unsupported launch family: {plan.family!r}")
