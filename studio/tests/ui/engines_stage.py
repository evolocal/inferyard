"""Cache, stage, and verify multi-engine assets in an isolated workspace for real UI E2E."""

from __future__ import annotations

import hashlib
import http.client
import os
import shutil
import subprocess
import time
import urllib.error
import urllib.request
from collections.abc import Sequence
from dataclasses import dataclass
from pathlib import Path

from polystrata_stage import StagedPolystrata, resolve_local_installation, stage_local_polystrata
from ui_runner_common import (
    bootstrap_cli_workspace, clone_tree_cow, load_json_dict, snapshot_host_inferyard,
    verify_dir_unchanged, verify_host_inferyard_unchanged, write_json, write_studio_settings,
)

ALL_UPGRADABLE_ENGINES: tuple[str, ...] = ("llama-cpp", "mlx-lm", "vllm", "polystrata")
LIGHTWEIGHT_ENGINES: tuple[str, ...] = ("llama-cpp", "mlx-lm", "vllm")
LLAMA_BASE_URL = "https://github.com/PrismML-Eng/llama.cpp/releases/download/prism-b10743-adfffbe/llama-prism-b10743-adfffbe-bin-macos-arm64.tar.gz"
LLAMA_BASE_SHA256 = "596d257973080ca5011a4be50477c5f93ed1d231fcccfc2afb44bb573bb9629a"
GGUF_MODEL_FILE = "inferyard-tiny-gemma4-vl-q8_0.gguf"
GGUF_MODEL_DIR = "tiny-gemma4-vl-gguf"
GGUF_MODEL_URL = f"https://modelscope.cn/EvoLocal/inferyard-tiny-gemma4-vl-GGUF/blob/833ebdea08a74d3ee78eeed5d3e0783df2150f85/{GGUF_MODEL_FILE}"
GGUF_MODEL_FALLBACK_URL = f"https://huggingface.co/evolocal/inferyard-tiny-gemma4-vl-GGUF/blob/5a63a6467e93dbd9779cb64b0c161d8b52c399f7/{GGUF_MODEL_FILE}"
GGUF_MMPROJ_FILE = "mmproj-BF16.gguf"
GGUF_MMPROJ_URL = f"https://modelscope.cn/models/EvoLocal/inferyard-tiny-gemma4-vl-GGUF/resolve/833ebdea08a74d3ee78eeed5d3e0783df2150f85/{GGUF_MMPROJ_FILE}"
GGUF_MMPROJ_FALLBACK_URL = f"https://huggingface.co/evolocal/inferyard-tiny-gemma4-vl-GGUF/resolve/5a63a6467e93dbd9779cb64b0c161d8b52c399f7/{GGUF_MMPROJ_FILE}"
GGUF_MMPROJ_SHA256 = "47430b499aeca2d38611c7714552614815b11135ab507d8e0de68a87989a8510"
MLX_BASE_VERSION = "0.31.1"
MLX_MODEL_URL = "https://modelscope.cn/EvoLocal/inferyard-tiny-gemma4-vl-MLX-4bit/tree/baa98a2522ea69e3b271e7ef7fa9077a45cc3305"
MLX_MODEL_FALLBACK_URL = "https://huggingface.co/evolocal/inferyard-tiny-gemma4-vl-MLX-4bit/tree/65410de2bee6039a9b4b44aabe1d8f449dcd5197"
MLX_MODEL_NAME = "tiny-gemma4-vl-mlx"
VLLM_BASE_VERSION = "0.30.0"
VLLM_BASE_WHEELS: tuple[str, ...] = (
    f"https://github.com/vllm-project/vllm/releases/download/v{VLLM_BASE_VERSION}/vllm-{VLLM_BASE_VERSION}%2Bcpu-cp312-cp312-macosx_11_0_arm64.whl",
    f"https://github.com/vllm-project/vllm-metal/releases/download/v{VLLM_BASE_VERSION}/vllm_metal-{VLLM_BASE_VERSION}-cp312-cp312-macosx_15_0_arm64.whl",
)
HF_MODEL_BASE = "https://modelscope.cn/models/EvoLocal/inferyard-tiny-gemma4-vl/resolve/a917e354ec60a8af14315df958b61e0ff9916dad"
HF_MODEL_FALLBACK_BASE = "https://huggingface.co/evolocal/inferyard-tiny-gemma4-vl/resolve/290afa9bdad7fe6db71e10fe8ff23c3ec3ccb5b1"
HF_MODEL_WEIGHTS_SHA256 = "914eeb7fa3bc803ba7bfe64c7bf917afab962817a7bb96fbb0a3086d3146a264"
HF_MODEL_NAME = "tiny-gemma4-vl-hf"
HF_MODEL_FILES = (
    "chat_template.jinja", "config.json", "generation_config.json",
    "model.safetensors", "processor_config.json", "tokenizer.json",
    "tokenizer_config.json",
)
POLYSTRATA_DOWNGRADED_VERSION = "v0.2.20-poly.4"


@dataclass(frozen=True)
class StagedEnginesEnv:
    home: Path
    workspace: Path
    host_lock_dir: Path
    engines: tuple[str, ...]
    polystrata: StagedPolystrata | None
    host_inferyard: Path | None
    host_inferyard_snapshot: dict[str, str] | None


def parse_engines_arg(raw: str, *, lightweight: bool = False) -> tuple[str, ...]:
    if lightweight or (cleaned := raw.strip().lower()) == "lightweight":
        return LIGHTWEIGHT_ENGINES
    if not cleaned or cleaned == "all":
        return ALL_UPGRADABLE_ENGINES
    picked: list[str] = []
    for part in cleaned.split(","):
        if not (tok := part.strip()):
            continue
        if tok not in ALL_UPGRADABLE_ENGINES:
            raise ValueError(f"unsupported engine {tok!r}; expected one of: {', '.join((*ALL_UPGRADABLE_ENGINES, 'all', 'lightweight'))}")
        if tok not in picked:
            picked.append(tok)
    if not picked:
        raise ValueError("at least one engine must be selected")
    return tuple(picked)


def _download_file(url: str, dst: Path, *, fallback_urls: Sequence[str] = (), expected_sha256: str = "") -> None:
    dst.parent.mkdir(parents=True, exist_ok=True)
    tmp = dst.with_name(f".{dst.name}.tmp")
    want_sha = expected_sha256.strip().lower()
    candidates = tuple(dict.fromkeys(u for u in (url, *fallback_urls) if u))
    last_exc: Exception | None = None
    for idx, candidate in enumerate(candidates):
        attempts = 3 if idx < len(candidates) - 1 else 5
        for attempt in range(attempts):
            try:
                digest = hashlib.sha256()
                with urllib.request.urlopen(urllib.request.Request(candidate, headers={"User-Agent": "inferyard-ui-e2e/1.0"}), timeout=180) as resp, tmp.open("wb") as out:
                    hdrs = getattr(resp, "headers", None)
                    enc = (hdrs.get("Content-Encoding") or "").strip().lower() if hdrs is not None else ""
                    cl = (hdrs.get("Content-Length") or "").strip() if hdrs is not None and enc in ("", "identity") else ""
                    want_len = int(cl) if cl.isdigit() else None
                    written = 0
                    while chunk := resp.read(1 << 20):
                        out.write(chunk)
                        written += len(chunk)
                        if want_sha:
                            digest.update(chunk)
                if want_len is not None and written != want_len:
                    raise http.client.IncompleteRead(b"", want_len - written if written < want_len else None)
                if want_sha and digest.hexdigest() != want_sha:
                    tmp.unlink(missing_ok=True)
                    raise ValueError(f"SHA256 mismatch for {dst.name}: expected {want_sha}, got {digest.hexdigest()}")
                tmp.replace(dst)
                return
            except (urllib.error.URLError, http.client.HTTPException, TimeoutError, OSError) as exc:
                tmp.unlink(missing_ok=True)
                last_exc = exc
                if attempt + 1 < attempts:
                    time.sleep(min(2**attempt, 8))
    if last_exc is not None:
        raise last_exc


def _ensure_cached_venv(venv_dir: Path, dist_glob: str, packages: tuple[str, ...], *, uv_cache_dir: Path | None = None) -> Path:
    py_bin = venv_dir / "bin/python3"
    if not py_bin.is_file() or not any(venv_dir.glob(f"lib/python*/site-packages/{dist_glob}-*.dist-info/METADATA")):
        shutil.rmtree(venv_dir, ignore_errors=True)
        venv_dir.parent.mkdir(parents=True, exist_ok=True)
        if not (uv := shutil.which("uv")):
            raise FileNotFoundError("uv executable is required on PATH to stage Python engine venvs")
        uv_env = dict(os.environ)
        if uv_cache_dir is not None:
            uv_cache_dir.mkdir(parents=True, exist_ok=True)
            uv_env["UV_CACHE_DIR"] = str(uv_cache_dir)
        subprocess.run([uv, "venv", "--python", "3.12", str(venv_dir)], env=uv_env, check=True)
        subprocess.run([uv, "pip", "install", "--python", str(py_bin), *packages], env=uv_env, check=True)
    return venv_dir


def _ensure_cli_model(model_dir: Path, marker: Path, cli: Path, cli_env: dict[str, str], kind: str, source: str, *, fallback_source: str = "") -> Path:
    if not marker.is_file():
        sources = tuple(s for s in (source, fallback_source) if s)
        for idx, src in enumerate(sources):
            shutil.rmtree(model_dir, ignore_errors=True)
            model_dir.parent.mkdir(parents=True, exist_ok=True)
            res = subprocess.run([str(cli), "model", "acquire", "--kind", kind, "--source", src, "--out", str(model_dir)], env=cli_env, check=False)
            if res.returncode == 0:
                break
            if idx == len(sources) - 1:
                raise subprocess.CalledProcessError(res.returncode, res.args)
    return model_dir


def _init_managed_venv_engine(
    cli: Path, cli_env: dict[str, str], src_venv: Path, dst_dir: Path, *,
    family: str, version: str, release_id: str, build_id: str, source_url: str,
) -> Path:
    dst_venv = dst_dir / "venv"
    clone_tree_cow(src_venv, dst_venv)
    inst_path = dst_dir / "installation.json"
    subprocess.run(
        [str(cli), "engine", "init-installation", "--family", family, "--executable", str(dst_venv / "bin/python3"), "--working-directory", str(dst_dir), "--runtime-root", str(dst_venv), "--out", str(inst_path)],
        env=cli_env, check=True,
    )
    write_json(dst_dir / ".inferyard-managed-engine.json", {
        "definition": "inferyard-managed-engine.v1", "family": family, "version": version,
        "release_id": release_id, "build_id": build_id, "install_mode": "managed_venv",
        "source_url": source_url, "installed_at": "2026-01-01T00:00:00Z",
    }, mode=0o600)
    return inst_path


def downgrade_staged_polystrata_version(work_dir: Path) -> None:
    (work_dir / ".inferyard-runtime.json").unlink(missing_ok=True)
    wrote = False
    for sub in ("terminal/engine-poly", "terminal/engine", "engine/build-metal", "engine-poly", "engine", "build-metal", ""):
        base = work_dir / sub if sub else work_dir
        for name in ("BUILD.json", "BUILD-poly.json", "BUILD-q36.json"):
            if (cand := base / name).is_file() and not cand.is_symlink():
                doc = load_json_dict(cand)
                doc["version"] = POLYSTRATA_DOWNGRADED_VERSION
                doc.setdefault("backend", "metal")
                write_json(cand, doc)
                wrote = True
    if not wrote:
        write_json(work_dir / "engine/build-metal/BUILD-poly.json", {"version": POLYSTRATA_DOWNGRADED_VERSION, "backend": "metal"})


def stage_engines_environment(
    output: Path, cli: Path, cache_dir: Path, engines: tuple[str, ...], *,
    polystrata_installation: Path | None = None, host_home: Path | None = None,
    uv_cache_dir: Path | None = None,
) -> StagedEnginesEnv:
    user_home = host_home if host_home is not None else Path.home()
    resolved_uv_cache = uv_cache_dir if uv_cache_dir is not None else (cache_dir / "uv-cache")
    host_inf, host_snap = snapshot_host_inferyard(user_home)
    workspace, host_lock_dir = bootstrap_cli_workspace(output, cli)
    cli_env = dict(os.environ, INFERYARD_HOST_LOCK_DIR=str(host_lock_dir))
    installations: list[str] = []
    if "llama-cpp" in engines:
        eng_dir = cache_dir / "engines/llama-prism-b10743"
        if not any(eng_dir.rglob("llama-server")):
            shutil.rmtree(eng_dir, ignore_errors=True); eng_dir.parent.mkdir(parents=True, exist_ok=True)
            subprocess.run([str(cli), "engine", "prepare", "--source", LLAMA_BASE_URL, "--expected-sha256", LLAMA_BASE_SHA256, "--out", str(eng_dir)], env=cli_env, check=True)
        gguf_dir = _ensure_cli_model(cache_dir / f"models/{GGUF_MODEL_DIR}", cache_dir / f"models/{GGUF_MODEL_DIR}/{GGUF_MODEL_FILE}", cli, cli_env, "gguf", GGUF_MODEL_URL, fallback_source=GGUF_MODEL_FALLBACK_URL)
        mmproj_dst = gguf_dir / GGUF_MMPROJ_FILE
        if not mmproj_dst.is_file():
            _download_file(GGUF_MMPROJ_URL, mmproj_dst, fallback_urls=(GGUF_MMPROJ_FALLBACK_URL,), expected_sha256=GGUF_MMPROJ_SHA256)
        src_meta = gguf_dir / "source.json"
        if src_meta.is_file():
            doc = load_json_dict(src_meta)
            comps = doc.get("companions")
            if not (isinstance(comps, list) and any(isinstance(c, dict) and c.get("role") == "mmproj" for c in comps)):
                doc["companions"] = [{"role": "mmproj", "path": GGUF_MMPROJ_FILE, "sha256": GGUF_MMPROJ_SHA256}]
                write_json(src_meta, doc)
        clone_tree_cow(eng_dir, workspace / "engines/llama-prism-b10743")
        clone_tree_cow(gguf_dir, workspace / f"models/{GGUF_MODEL_DIR}")
    if "mlx-lm" in engines:
        mlx_venv = _ensure_cached_venv(cache_dir / "engines/mlx-lm-base", "mlx_lm", (f"mlx-lm=={MLX_BASE_VERSION}",), uv_cache_dir=resolved_uv_cache)
        mlx_mod = _ensure_cli_model(cache_dir / f"models/{MLX_MODEL_NAME}", cache_dir / f"models/{MLX_MODEL_NAME}/config.json", cli, cli_env, "directory", MLX_MODEL_URL, fallback_source=MLX_MODEL_FALLBACK_URL)
        installations.append(str(_init_managed_venv_engine(cli, cli_env, mlx_venv, workspace / "engines/mlx-lm-managed", family="mlx-lm", version=MLX_BASE_VERSION, release_id="mlx-lm-0.31.1", build_id="mlx-lm-darwin-arm64", source_url="https://pypi.org/project/mlx-lm/")))
        clone_tree_cow(mlx_mod, workspace / f"models/{MLX_MODEL_NAME}")
    if "vllm" in engines:
        vllm_venv = _ensure_cached_venv(cache_dir / f"engines/vllm-base-{VLLM_BASE_VERSION}", "vllm_metal", VLLM_BASE_WHEELS, uv_cache_dir=resolved_uv_cache)
        hf_mod = cache_dir / f"models/{HF_MODEL_NAME}"
        if not (hf_mod / "model.safetensors").is_file():
            shutil.rmtree(hf_mod, ignore_errors=True); hf_mod.mkdir(parents=True, exist_ok=True)
            for fn in HF_MODEL_FILES:
                sha = HF_MODEL_WEIGHTS_SHA256 if fn == "model.safetensors" else ""
                _download_file(f"{HF_MODEL_BASE}/{fn}", hf_mod / fn, fallback_urls=(f"{HF_MODEL_FALLBACK_BASE}/{fn}",), expected_sha256=sha)
        installations.append(str(_init_managed_venv_engine(cli, cli_env, vllm_venv, workspace / "engines/vllm-managed", family="vllm", version=f"v{VLLM_BASE_VERSION}", release_id=f"vllm-metal-v{VLLM_BASE_VERSION}", build_id="vllm-darwin-arm64", source_url=VLLM_BASE_WHEELS[0])))
        clone_tree_cow(hf_mod, workspace / f"models/{HF_MODEL_NAME}")
    staged_ps: StagedPolystrata | None = None
    if "polystrata" in engines:
        staged_ps = stage_local_polystrata(resolve_local_installation(polystrata_installation, home=user_home), workspace)
        downgrade_staged_polystrata_version(staged_ps.work_dir)
        installations.append(str(staged_ps.installation_path))
    home = output / "home"
    (home / ".cache/huggingface/hub").mkdir(parents=True, exist_ok=True)
    write_studio_settings(home, workspace, keep_services_on_quit=False, engine_installations=installations)
    return StagedEnginesEnv(home, workspace, host_lock_dir, engines, staged_ps, host_inf if host_snap is not None else None, host_snap)


def verify_host_assets_unchanged(staged: StagedEnginesEnv) -> None:
    if staged.polystrata is not None:
        verify_dir_unchanged("host PolyStrata working_directory", staged.polystrata.src_work_dir, staged.polystrata.work_snapshot)
        verify_dir_unchanged("host PolyStrata data_dir", staged.polystrata.src_data_dir, staged.polystrata.data_snapshot)
    verify_host_inferyard_unchanged(staged.host_inferyard, staged.host_inferyard_snapshot)


def _read_dist_info_version(venv_dir: Path, dist_prefix: str) -> str:
    for meta in sorted(venv_dir.glob(f"lib/python*/site-packages/{dist_prefix}-*.dist-info/METADATA")):
        for line in meta.read_text(encoding="utf-8", errors="replace").splitlines():
            if line.startswith("Version:"):
                return line.partition(":")[2].strip()
    return ""


def _semver_tuple(raw: str) -> tuple[int, ...]:
    return tuple(int(seg) for seg in raw.strip().lstrip("vV").split("+", 1)[0].split("-", 1)[0].split(".") if seg.isdigit())


def verify_post_upgrade_disk_state(workspace: Path, engines: tuple[str, ...]) -> tuple[dict[str, str], list[str]]:
    versions, errors, eng_root = dict[str, str](), list[str](), workspace / "engines"
    if "llama-cpp" in engines:
        upgraded = next((ver for c in sorted(eng_root.glob("llama-cpp*")) if (r := c / ".inferyard-managed-engine.json").is_file() and any(c.rglob("llama-server")) and (doc := load_json_dict(r)).get("install_mode") == "binary" and (ver := str(doc.get("version") or "").strip()) and "b10743" not in ver), "")
        if upgraded:
            versions["llama-cpp"] = upgraded
            if (eng_root / "llama-prism-b10743").exists():
                errors.append("replaced llama-prism-b10743 directory was not cleaned up")
        else:
            errors.append("llama-cpp one-click upgrade did not create a verified managed binary")
    if "mlx-lm" in engines:
        ver = _read_dist_info_version(eng_root / "mlx-lm-managed/venv", "mlx_lm")
        if ver and _semver_tuple(ver) > _semver_tuple(MLX_BASE_VERSION):
            versions["mlx-lm"] = ver
        else:
            errors.append(f"mlx-lm venv was not upgraded past {MLX_BASE_VERSION} (found {ver!r})")
    if "vllm" in engines:
        vv = eng_root / "vllm-managed/venv"
        v1, v2 = _read_dist_info_version(vv, "vllm"), _read_dist_info_version(vv, "vllm_metal")
        if v1 and v2 and _semver_tuple(v1) > _semver_tuple(VLLM_BASE_VERSION) and _semver_tuple(v2) > _semver_tuple(VLLM_BASE_VERSION):
            versions["vllm"] = f"{v1} (vllm-metal {v2})"
        else:
            errors.append(f"vllm venv was not upgraded past {VLLM_BASE_VERSION} (vllm={v1!r}, vllm-metal={v2!r})")
    if "polystrata" in engines:
        ps = next((ver for c in sorted(eng_root.glob("polystrata-*")) if (c / "installation.json").is_file() and (c / ".inferyard-runtime.json").is_file() and (ver := c.name.removeprefix("polystrata-")) and ver != POLYSTRATA_DOWNGRADED_VERSION), "")
        if ps:
            versions["polystrata"] = ps
        else:
            errors.append("polystrata one-click upgrade did not produce a new polystrata-* directory")
    return versions, errors
