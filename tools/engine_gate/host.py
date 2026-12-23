"""Host OS, architecture, Metal/CUDA GPU, and host lock detection."""

from __future__ import annotations

import errno
import json
import os
import platform
import re
import subprocess
from collections.abc import Callable
from pathlib import Path
from types import ModuleType

from .models import HostCapabilities

_FCNTL: ModuleType | None
try:
    import fcntl as _fcntl_mod

    _FCNTL = _fcntl_mod
except ImportError:
    _FCNTL = None

_RTX_SERIES_RE = re.compile(r"\bRTX\s*(20|30|40|50)\d{2}\b", re.IGNORECASE)
_APPLE_SILICON_GEN_RE = re.compile(r"\bApple\s+M(\d+)\b", re.IGNORECASE)
_PUBLIC_RUNNER_RE = re.compile(
    r"^(?:[0-9]+|(?:gha|github-actions)-[0-9]+|local-(?:darwin|linux|windows)-(?:arm64|amd64)|local)$"
)
_DEFAULT_HOST_LOCK_DIR = Path("/var/tmp")
_HOST_LOCK_FILENAME = "inferyard-host.lock"
_HOST_STATE_FILENAME = "inferyard-host.state.json"

type CommandRunner = Callable[[list[str]], subprocess.CompletedProcess[str]]


def normalize_os(raw: str | None = None) -> str:
    val = (raw if raw is not None else platform.system()).strip().lower()
    if val.startswith("darwin") or val == "macos":
        return "darwin"
    if val.startswith("linux"):
        return "linux"
    if val.startswith("win"):
        return "windows"
    return val or "unknown"


def normalize_arch(raw: str | None = None) -> str:
    val = (raw if raw is not None else platform.machine()).strip().lower()
    if val in {"arm64", "aarch64"}:
        return "arm64"
    if val in {"x86_64", "amd64", "x64"}:
        return "amd64"
    return val or "unknown"


def parse_rtx_series(gpu_name: str) -> str:
    """Extract NVIDIA GeForce RTX 20/30/40/50 series string from a GPU name."""
    match = _RTX_SERIES_RE.search(gpu_name)
    return match.group(1) if match else ""


def parse_apple_silicon_gen(brand: str) -> int:
    """Extract Apple Silicon M-series generation number (e.g. 'Apple M5 Pro' -> 5), or 0 if unknown."""
    match = _APPLE_SILICON_GEN_RE.search(brand.strip())
    if not match:
        return 0
    gen = int(match.group(1))
    return gen if gen > 0 else 0


def _default_cmd_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
    return subprocess.run(cmd, capture_output=True, text=True, timeout=10, check=False)


def probe_darwin_hardware(runner: CommandRunner = _default_cmd_runner) -> tuple[str, int]:
    """Query macOS product version and Apple Silicon generation on Darwin hosts."""
    macos_version = ""
    try:
        res = runner(["sw_vers", "-productVersion"])
        if res.returncode == 0 and res.stdout.strip():
            macos_version = res.stdout.strip().splitlines()[0].strip()
    except (OSError, subprocess.SubprocessError):
        pass
    if not macos_version and runner is _default_cmd_runner:
        macos_version = platform.mac_ver()[0].strip()

    apple_gen = 0
    try:
        res = runner(["sysctl", "-n", "machdep.cpu.brand_string"])
        if res.returncode == 0 and res.stdout.strip():
            apple_gen = parse_apple_silicon_gen(res.stdout)
    except (OSError, subprocess.SubprocessError):
        pass
    return macos_version, apple_gen


def probe_nvidia_gpu(runner: CommandRunner = _default_cmd_runner) -> tuple[str, int, str]:
    """Query nvidia-smi for GPU name, VRAM in MiB, and RTX series (20/30/40/50)."""
    try:
        res = runner(
            ["nvidia-smi", "--query-gpu=name,memory.total", "--format=csv,noheader,nounits"]
        )
    except (OSError, subprocess.SubprocessError):
        return "", 0, ""
    if res.returncode != 0 or not res.stdout.strip():
        return "", 0, ""
    best_name, best_vram = "", 0
    for line in res.stdout.splitlines():
        parts = [p.strip() for p in line.split(",", 1)]
        if len(parts) != 2 or not parts[0]:
            continue
        try:
            vram = int(float(parts[1]))
        except ValueError:
            vram = 0
        if not best_name or vram > best_vram:
            best_name, best_vram = parts[0], vram
    return best_name, best_vram, parse_rtx_series(best_name)


def check_host_lock(lock_dir: Path | None = None) -> str | None:
    """Return a non-empty busy reason when /var/tmp/inferyard-host.lock is held or dirty."""
    if _FCNTL is None:
        return None
    env_dir = os.environ.get("INFERYARD_HOST_LOCK_DIR", "").strip()
    target_dir = (
        lock_dir
        if lock_dir is not None
        else (Path(env_dir) if env_dir else _DEFAULT_HOST_LOCK_DIR)
    )
    lock_path = target_dir / _HOST_LOCK_FILENAME
    state_path = target_dir / _HOST_STATE_FILENAME

    dirty_reason: str | None = None
    if state_path.is_file():
        try:
            doc = json.loads(state_path.read_text(encoding="utf-8"))
            if isinstance(doc, dict) and doc.get("dirty") is True:
                dirty_reason = f"dirty host lock state at {state_path}"
        except (OSError, ValueError) as exc:
            dirty_reason = f"unreadable host lock state ({exc})"

    flags = os.O_RDWR | getattr(os, "O_NOFOLLOW", 0) | getattr(os, "O_CLOEXEC", 0)
    try:
        fd = os.open(lock_path, flags)
    except FileNotFoundError:
        return dirty_reason
    except OSError as exc:
        if exc.errno == errno.ELOOP:
            return f"unsafe host lock symlink at {lock_path}"
        return f"cannot inspect host lock ({exc})"

    try:
        try:
            _FCNTL.flock(fd, _FCNTL.LOCK_EX | _FCNTL.LOCK_NB)
        except OSError as exc:
            if exc.errno in (errno.EWOULDBLOCK, errno.EAGAIN):
                return f"host lock held at {lock_path}"
            return f"host lock error ({exc})"
        _FCNTL.flock(fd, _FCNTL.LOCK_UN)
    finally:
        os.close(fd)
    return dirty_reason


def sanitize_public_runner_name(
    raw: str, *, os_name: str = "", arch: str = "", target: str = ""
) -> str:
    """Keep only exact numeric CI run IDs or canonical local-<os>-<arch> labels."""
    clean = raw.strip()
    if clean and _PUBLIC_RUNNER_RE.fullmatch(clean):
        return clean
    norm_os, norm_arch = os_name.strip().lower(), arch.strip().lower()
    if norm_os in {"darwin", "linux", "windows"} and norm_arch in {"arm64", "amd64"}:
        return f"local-{norm_os}-{norm_arch}"
    if target:
        plat = target.split(":", 1)[0].strip().lower()
        if "/" in plat:
            t_os, t_arch = plat.split("/", 1)
            if t_os in {"darwin", "linux", "windows"} and t_arch in {"arm64", "amd64"}:
                return f"local-{t_os}-{t_arch}"
    return "local"


def detect_host_capabilities(
    *,
    os_override: str | None = None,
    arch_override: str | None = None,
    lock_dir: Path | None = None,
    check_lock: bool = True,
    gpu_probe: Callable[[], tuple[str, int, str]] | None = None,
    darwin_probe: Callable[[], tuple[str, int]] | None = None,
) -> HostCapabilities:
    """Detect current host OS, architecture, Metal/CUDA GPU, and host lock status."""
    host_os = normalize_os(os_override)
    host_arch = normalize_arch(arch_override)
    platform_key = f"{host_os}/{host_arch}"
    has_metal = host_os == "darwin" and host_arch == "arm64"
    gpu_name, gpu_vram, rtx_series = ("", 0, "")
    if gpu_probe is not None:
        gpu_name, gpu_vram, rtx_series = gpu_probe()
    elif host_os in {"linux", "windows"} and os_override is None:
        gpu_name, gpu_vram, rtx_series = probe_nvidia_gpu()
    macos_version, apple_silicon_gen = ("", 0)
    if darwin_probe is not None:
        macos_version, apple_silicon_gen = darwin_probe()
    elif host_os == "darwin" and os_override is None and platform.system() == "Darwin":
        macos_version, apple_silicon_gen = probe_darwin_hardware()
    has_cuda = bool(gpu_name and gpu_vram > 0)
    busy = check_host_lock(lock_dir) if check_lock else None
    raw_runner = (
        os.environ.get("INFERYARD_GATE_RUNNER", "").strip()
        or (f"gha-{run_id}" if (run_id := os.environ.get("GITHUB_RUN_ID", "").strip()) else "")
    )
    runner_name = sanitize_public_runner_name(raw_runner, os_name=host_os, arch=host_arch)
    return HostCapabilities(
        os=host_os,
        arch=host_arch,
        platform_key=platform_key,
        has_metal=has_metal,
        has_cuda=has_cuda,
        gpu_name=gpu_name,
        gpu_vram_mib=gpu_vram,
        rtx_series=rtx_series,
        host_busy_reason=busy,
        runner_name=runner_name,
        macos_version=macos_version,
        apple_silicon_gen=apple_silicon_gen,
    )
