"""Low-level stdlib utilities for isolation, networking, TOML patching, and process cleanup."""

from __future__ import annotations

import base64
import hashlib
import http.client
import json
import os
import platform
import re
import shutil
import signal
import socket
import struct
import subprocess
import threading
import time
import tomllib
import urllib.error
import urllib.request
import zlib
from collections.abc import Sequence
from pathlib import Path
from typing import Protocol

from .models import JsonData

REPO_ROOT = Path(__file__).resolve().parents[2]
DEFAULT_MANIFEST_PATH = REPO_ROOT / "engines" / "verified.json"
_BARE_TOML_KEY_RE = re.compile(r"^[A-Za-z0-9_-]+$")
_PRESERVED_ENV_KEYS: tuple[str, ...] = (
    "PATH", "SYSTEMROOT", "SYSTEMDRIVE", "COMSPEC", "WINDIR", "PATHEXT",
    "PROGRAMFILES", "PROGRAMFILES(X86)", "PROGRAMDATA", "COMMONPROGRAMFILES", "ALLUSERSPROFILE",
    "OS", "PROCESSOR_ARCHITECTURE", "NUMBER_OF_PROCESSORS", "TEMP", "TMP", "TMPDIR",
    "USER", "USERNAME", "LANG", "LC_ALL", "TERM",
    "CUDA_PATH", "CUDA_HOME", "CUDA_VISIBLE_DEVICES", "LD_LIBRARY_PATH", "DYLD_LIBRARY_PATH",
    "HF_TOKEN", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy",
    "UV_CACHE_DIR", "UV_PYTHON_INSTALL_DIR",
    "GOTOOLCHAIN", "GOPATH", "GOMODCACHE", "GOCACHE", "GOPROXY",
    "UV_DEFAULT_INDEX", "UV_INDEX_URL", "UV_EXTRA_INDEX_URL", "PIP_INDEX_URL", "PIP_EXTRA_INDEX_URL",
    "MISE_DATA_DIR", "MISE_CACHE_DIR", "MISE_CONFIG_DIR", "MISE_TRUSTED_CONFIG_PATHS",
)


def pick_free_port(host: str = "127.0.0.1") -> int:
    """Allocate an ephemeral free TCP port on the loopback interface."""
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as sock:
        sock.bind((host, 0))
        return int(sock.getsockname()[1])


def port_is_open(host: str, port: int, timeout_s: float = 0.25) -> bool:
    """Return True if a TCP connection succeeds on (host, port)."""
    try:
        with socket.create_connection((host, port), timeout=timeout_s):
            return True
    except OSError:
        return False


def format_target_slug(target: str) -> str:
    """Convert target key like 'linux/amd64:cuda' to a safe filename slug."""
    return target.replace("/", "_").replace(":", "_")


def _resolve_real_tool_dirs() -> list[str]:
    """Resolve real binary directories for uv/python/go so isolated HOME never hits mise shims."""
    dirs: list[str] = []
    seen: set[str] = set()
    data_shims = _mise_shims_dirs()
    for tool in ("uv", "python3", "python", "go"):
        resolved = ""
        if shutil.which("mise"):
            proc = subprocess.run(["mise", "which", tool], capture_output=True, text=True, check=False)
            if proc.returncode == 0 and proc.stdout.strip():
                resolved = proc.stdout.strip()
        if not resolved:
            resolved = shutil.which(tool) or ""
        if resolved:
            parent = str(Path(resolved).resolve().parent)
            if _is_mise_shims_entry(parent, data_shims):
                continue
            key = _normalize_path_entry(parent)
            if key not in seen:
                seen.add(key)
                dirs.append(parent)
    return dirs


def _shim_lookup_key(raw: str) -> str:
    return raw.replace("\\", "/").rstrip("/").lower() or "/"


def _normalize_path_entry(raw: str) -> str:
    """Normalize a PATH entry for dedupe; only Windows paths are case-insensitive."""
    norm = raw.replace("\\", "/").rstrip("/") or "/"
    return norm.lower() if os.name == "nt" else norm


def _mise_shims_dirs() -> set[str]:
    dirs = {"mise/shims", "mise-data/shims"}
    data_dir = os.environ.get("MISE_DATA_DIR", "").strip()
    if data_dir:
        dirs.add(_shim_lookup_key(f"{data_dir}/shims"))
    return dirs


def _is_mise_shims_entry(raw: str, data_shims: set[str]) -> bool:
    key = _shim_lookup_key(raw)
    if any(key.endswith(f"/{suffix}") or key == suffix for suffix in ("mise/shims", "mise-data/shims")):
        return True
    return key in data_shims


def _sanitize_isolated_path(raw_path: str) -> str:
    prefix = _resolve_real_tool_dirs()
    data_shims = _mise_shims_dirs()
    kept: list[str] = []
    seen: set[str] = set()

    def add(entry: str) -> None:
        if not entry or _is_mise_shims_entry(entry, data_shims):
            return
        norm = _normalize_path_entry(entry)
        if norm in seen:
            return
        seen.add(norm)
        kept.append(entry)

    for entry in prefix:
        add(entry)
    for entry in raw_path.split(os.pathsep):
        add(entry)
    return os.pathsep.join(kept)


def isolated_env(
    work_dir: Path, extra: dict[str, str] | None = None, *, cache_dir: Path | None = None
) -> dict[str, str]:
    """Build an isolated subprocess environment that never touches ~/.inferyard."""
    home_dir = work_dir / "home"
    xdg_data = work_dir / "xdg-data"
    xdg_config = work_dir / "xdg-config"
    xdg_cache = work_dir / "xdg-cache"
    host_lock_dir = work_dir / "host-lock"
    appdata = work_dir / "appdata"
    localappdata = work_dir / "localappdata"
    tmp_dir = work_dir / "tmp"
    for directory in (home_dir, xdg_data, xdg_config, xdg_cache, host_lock_dir, appdata, localappdata, tmp_dir):
        directory.mkdir(parents=True, exist_ok=True)

    env: dict[str, str] = {}
    for key in _PRESERVED_ENV_KEYS:
        if val := os.environ.get(key):
            env[key] = val
    for key, val in os.environ.items():
        if key.startswith("LODY_GIT_") and val:
            env[key] = val
    if "PATH" in env:
        env["PATH"] = _sanitize_isolated_path(env["PATH"])
    if cache_dir is not None:
        uv_cache = cache_dir / "uv-cache"
        uv_py = cache_dir / "uv-python"
        pip_cache = cache_dir / "pip-cache"
        hf_cache = cache_dir / "hf-cache"
        artifacts_cache = cache_dir / "artifacts"
        ninfer_cache = cache_dir / "ninfer"
        for cdir in (uv_cache, uv_py, pip_cache, hf_cache, artifacts_cache, ninfer_cache):
            cdir.mkdir(parents=True, exist_ok=True)
        env.setdefault("UV_CACHE_DIR", str(uv_cache))
        env.setdefault("UV_PYTHON_INSTALL_DIR", str(uv_py))
        env.setdefault("UV_LINK_MODE", "clone" if platform.system() == "Darwin" else "hardlink")
        env.setdefault("PIP_CACHE_DIR", str(pip_cache))
        env.setdefault("HF_HUB_CACHE", str(hf_cache))
        env.setdefault("INFERYARD_ENGINE_ARCHIVE_CACHE_DIR", str(artifacts_cache))
        env.setdefault("NINFER_DEVICE_PROFILES", str(ninfer_cache / "device-profiles.json"))
    env.update(
        {
            "HOME": str(home_dir),
            "USERPROFILE": str(home_dir),
            "XDG_DATA_HOME": str(xdg_data),
            "XDG_CONFIG_HOME": str(xdg_config),
            "XDG_CACHE_HOME": str(xdg_cache),
            "APPDATA": str(appdata),
            "LOCALAPPDATA": str(localappdata),
            "TMPDIR": str(tmp_dir),
            "TEMP": str(tmp_dir),
            "TMP": str(tmp_dir),
            "INFERYARD_HOST_LOCK_DIR": str(host_lock_dir),
        }
    )
    if extra:
        env.update(extra)
    return env


def _posix_pgid_alive(pgid: int) -> bool:
    try:
        os.killpg(pgid, 0)
        return True
    except ProcessLookupError:
        return False
    except PermissionError:
        return True


class _ManagedProcess(Protocol):
    pid: int
    def poll(self) -> int | None: ...
    def wait(self, timeout: float | None = None) -> int: ...
    def terminate(self) -> None: ...
    def kill(self) -> None: ...


def terminate_process_tree(
    proc: _ManagedProcess,
    timeout_s: float = 10.0,
) -> bool:
    """Terminate a child process and its entire own process group, even if the parent exited early."""
    is_windows = platform.system() == "Windows"
    if is_windows:
        try:
            tk = subprocess.run(
                ["taskkill", "/PID", str(proc.pid), "/T", "/F"],
                capture_output=True,
                check=False,
            )
            tk_ok = tk.returncode == 0
        except OSError:
            tk_ok = False
        if proc.poll() is None:
            try:
                proc.wait(timeout=min(timeout_s, 5.0))
            except subprocess.TimeoutExpired:
                proc.kill()
                try:
                    proc.wait(timeout=5.0)
                except subprocess.TimeoutExpired:
                    pass
                return False
        return tk_ok and proc.poll() is not None

    pgid = proc.pid
    own_pgid = pgid > 0 and pgid != os.getpgrp()
    if own_pgid:
        try:
            os.killpg(pgid, signal.SIGTERM)
        except ProcessLookupError:
            pass
        except OSError:
            if proc.poll() is None:
                proc.terminate()
    elif proc.poll() is None:
        proc.terminate()

    deadline = time.monotonic() + timeout_s
    while time.monotonic() < deadline:
        if proc.poll() is None:
            try:
                proc.wait(timeout=min(0.1, max(0.01, deadline - time.monotonic())))
            except subprocess.TimeoutExpired:
                pass
        if proc.poll() is not None and (not own_pgid or not _posix_pgid_alive(pgid)):
            return True
        time.sleep(0.05)

    if own_pgid:
        try:
            os.killpg(pgid, signal.SIGKILL)
        except ProcessLookupError:
            pass
        except OSError:
            if proc.poll() is None:
                proc.kill()
    elif proc.poll() is None:
        proc.kill()

    kill_deadline = time.monotonic() + 5.0
    while time.monotonic() < kill_deadline:
        if proc.poll() is None:
            try:
                proc.wait(timeout=0.1)
            except subprocess.TimeoutExpired:
                pass
        if proc.poll() is not None and (not own_pgid or not _posix_pgid_alive(pgid)):
            return True
        time.sleep(0.05)
    return proc.poll() is not None and (not own_pgid or not _posix_pgid_alive(pgid))


def tiny_png_data_uri() -> str:
    """Generate a valid 16x16 RGB PNG data URI using only Python stdlib."""
    width, height = 16, 16
    raw_rows = b"".join(b"\x00" + bytes([32, 128, 224]) * width for _ in range(height))

    def _chunk(chunk_type: bytes, data: bytes) -> bytes:
        crc = zlib.crc32(chunk_type + data) & 0xFFFFFFFF
        return struct.pack(">I", len(data)) + chunk_type + data + struct.pack(">I", crc)

    ihdr = struct.pack(">IIBBBBB", width, height, 8, 2, 0, 0, 0)
    png_bytes = (
        b"\x89PNG\r\n\x1a\n"
        + _chunk(b"IHDR", ihdr)
        + _chunk(b"IDAT", zlib.compress(raw_rows, level=9))
        + _chunk(b"IEND", b"")
    )
    encoded = base64.b64encode(png_bytes).decode("ascii")
    return f"data:image/png;base64,{encoded}"


def _toml_key(key: str) -> str:
    return key if _BARE_TOML_KEY_RE.fullmatch(key) else json.dumps(key, ensure_ascii=False)


def _toml_value(value: JsonData) -> str:
    if isinstance(value, bool):
        return "true" if value else "false"
    if isinstance(value, (int, float)):
        return repr(value)
    if isinstance(value, str):
        return json.dumps(value, ensure_ascii=False)
    if isinstance(value, list):
        return "[" + ", ".join(_toml_value(item) for item in value) + "]"
    if isinstance(value, dict):
        pairs = ", ".join(f"{_toml_key(str(k))} = {_toml_value(v)}" for k, v in value.items())
        return "{" + pairs + "}"
    raise TypeError(f"unsupported TOML value: {type(value).__name__}")


def _render_toml_table(doc: dict[str, JsonData], prefix: list[str], lines: list[str]) -> None:
    scalars = [(k, v) for k, v in doc.items() if not isinstance(v, dict)]
    tables = [(k, v) for k, v in doc.items() if isinstance(v, dict)]
    if prefix and (scalars or not tables):
        if lines:
            lines.append("")
        lines.append("[" + ".".join(_toml_key(p) for p in prefix) + "]")
    for k, v in scalars:
        lines.append(f"{_toml_key(k)} = {_toml_value(v)}")
    for k, v in tables:
        _render_toml_table(v, [*prefix, k], lines)


def patch_linux_env_admission(candidate_toml: Path) -> None:
    """Relax sysfs environment_admission fields so VM runners can execute mini benchmarks."""
    parsed = tomllib.loads(candidate_toml.read_text(encoding="utf-8"))
    raw_cond = parsed.get("conditions")
    if isinstance(raw_cond, dict):
        raw_cond["environment_admission"] = {
            "definition": "environment-admission.v2",
            "required_fields": [],
        }
    lines: list[str] = []
    _render_toml_table(parsed, [], lines)
    candidate_toml.write_text("\n".join(lines) + "\n", encoding="utf-8")


def append_candidate_startup_args(candidate_toml: Path, extra_args: Sequence[str]) -> None:
    """Append extra startup flags into [engine].startup_args of an unsealed candidate.toml."""
    if not extra_args:
        return
    parsed = tomllib.loads(candidate_toml.read_text(encoding="utf-8"))
    eng = parsed.get("engine")
    if isinstance(eng, dict) and isinstance(eng.get("startup_args"), list):
        eng["startup_args"] = [*eng["startup_args"], *extra_args]
        lines: list[str] = []
        _render_toml_table(parsed, [], lines)
        candidate_toml.write_text("\n".join(lines) + "\n", encoding="utf-8")


def resolve_inferyard_binary(
    explicit: Path | None,
    work_root: Path,
    *,
    repo_root: Path = REPO_ROOT,
) -> Path:
    """Resolve the Go inferyard CLI binary from flag, env var, or fresh go build."""
    if explicit is not None:
        resolved = explicit.expanduser().resolve()
        if not resolved.is_file():
            raise FileNotFoundError(f"--inferyard-bin not found: {resolved}")
        return resolved
    if env_cli := os.environ.get("INFERYARD_CLI", "").strip():
        resolved = Path(env_cli).expanduser().resolve()
        if not resolved.is_file():
            raise FileNotFoundError(f"INFERYARD_CLI not found: {resolved}")
        return resolved
    ext = ".exe" if platform.system() == "Windows" else ""
    built = work_root / "bin" / f"inferyard{ext}"
    built.parent.mkdir(parents=True, exist_ok=True)
    go_bin = shutil.which("go") or "go"
    res = subprocess.run(
        [go_bin, "build", "-o", str(built), "./cmd/inferyard"],
        cwd=repo_root,
        env={**os.environ, "CGO_ENABLED": "0"},
        capture_output=True,
        text=True,
        check=False,
    )
    if res.returncode != 0:
        raise RuntimeError(
            f"failed to build cmd/inferyard (exit {res.returncode}): "
            f"{(res.stderr or res.stdout).strip()}"
        )
    return built.resolve()


def _file_sha256(path: Path) -> str:
    digest = hashlib.sha256()
    with path.open("rb") as fh:
        for chunk in iter(lambda: fh.read(1 << 20), b""):
            digest.update(chunk)
    return digest.hexdigest()


def ensure_cached_file(
    url: str,
    dest: Path,
    *,
    timeout_s: float = 300.0,
    expected_sha256: str = "",
    fallback_urls: Sequence[str] = (),
) -> Path:
    """Download a file atomically into dest if missing, retrying transient failures and fallbacks."""
    want_sha = expected_sha256.strip().lower()
    if dest.is_file() and dest.stat().st_size > 0:
        if not want_sha or _file_sha256(dest) == want_sha:
            return dest
        dest.unlink(missing_ok=True)
    dest.parent.mkdir(parents=True, exist_ok=True)
    tmp = dest.with_name(f".{dest.name}.{os.getpid()}.{threading.get_ident()}.part")
    candidates = tuple(dict.fromkeys(u for u in (url, *fallback_urls) if u))
    last_exc: Exception | None = None
    for idx, candidate_url in enumerate(candidates):
        req = urllib.request.Request(candidate_url, headers={"User-Agent": "inferyard-engine-gate/1.0"})
        attempts = 3 if idx < len(candidates) - 1 else 4
        for attempt in range(attempts):
            try:
                digest = hashlib.sha256()
                with urllib.request.urlopen(req, timeout=timeout_s) as resp, tmp.open("wb") as out:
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
                if want_sha:
                    actual = digest.hexdigest()
                    if actual != want_sha:
                        tmp.unlink(missing_ok=True)
                        raise ValueError(
                            f"SHA256 mismatch for {dest.name}: expected {want_sha}, got {actual}"
                        )
                tmp.replace(dest)
                return dest
            except (urllib.error.URLError, http.client.HTTPException, TimeoutError, OSError) as exc:
                tmp.unlink(missing_ok=True)
                last_exc = exc
                if attempt + 1 < attempts:
                    time.sleep(min(2**attempt, 8))
    if last_exc is not None:
        raise last_exc
    raise ValueError(f"no download URL provided for {dest.name}")


_SPLASH_QWEN4_DRAFT_REPOS: tuple[str, ...] = ("incoai/Qwen4-35B-A3B-DFlash2", "RadixArk/Qwen4-35B-A3B-Dflash2")


def resolve_splash_draft_model(model_path: Path | None = None) -> str:
    if draft_raw := os.environ.get("INFERYARD_GATE_SPLASH_DRAFT_MODEL", "").strip():
        return str(Path(draft_raw).expanduser()) if draft_raw.startswith("~") else draft_raw
    if model_path is not None and "qwen4" not in str(model_path).lower():
        return ""
    roots: list[Path] = [Path(v).expanduser() for k in ("HF_HUB_CACHE", "HUGGINGFACE_HUB_CACHE") if (v := os.environ.get(k, "").strip())]
    if raw := os.environ.get("HF_HOME", "").strip():
        roots.append(Path(raw).expanduser() / "hub")
    if raw := os.environ.get("XDG_CACHE_HOME", "").strip():
        roots.append(Path(raw).expanduser() / "huggingface" / "hub")
    roots.append(Path.home() / ".cache" / "huggingface" / "hub")
    for root in dict.fromkeys(roots):
        for repo in _SPLASH_QWEN4_DRAFT_REPOS:
            base = root / f"models--{repo.replace('/', '--')}"
            ref_file = base / "refs" / "main"
            if not ref_file.is_file():
                continue
            commit = ref_file.read_text(encoding="utf-8", errors="ignore").strip().lower()
            snap = base / "snapshots" / commit
            cfg = snap / "config.json"
            if len(commit) == 40 and all(c in "0123456789abcdef" for c in commit) and cfg.is_file() and cfg.stat().st_size > 0 and any(p.is_file() and p.stat().st_size > 0 for p in snap.glob("*.safetensors")):
                return str(snap)
    return ""
