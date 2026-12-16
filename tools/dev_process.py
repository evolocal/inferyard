"""Cross-platform process identity checks and graceful stop/launch handoff."""

from __future__ import annotations

import ctypes
import errno
import json
import os
import secrets
import signal
import subprocess
import sys
import tempfile
import time
from collections.abc import Callable, Mapping
from datetime import UTC, datetime
from pathlib import Path
from typing import TypedDict

type JsonData = str | int | float | bool | None | list[JsonData] | dict[str, JsonData]


class SessionRecord(TypedDict, total=False):
    state: str
    binary: str
    profile: str
    assets: str
    ro_models: list[str]
    ro_engines: list[str]
    status_file: str
    log: str
    pid: int
    start_id: str


class StatusPayload(TypedDict, total=False):
    pid: int
    state: str
    error: str


class DevError(RuntimeError):
    pass


def is_link(path: Path) -> bool:
    return path.is_symlink() or (hasattr(path, "is_junction") and path.is_junction())


def atomic_write_json(path: Path, value: SessionRecord | Mapping[str, JsonData]) -> None:
    if is_link(path):
        raise DevError(f"Refusing to write through symlink: {path}")
    path.parent.mkdir(parents=True, exist_ok=True)
    fd, tmp_name = tempfile.mkstemp(prefix=f".{path.name}-", dir=path.parent)
    tmp_path = Path(tmp_name)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as stream:
            json.dump(value, stream, ensure_ascii=False, indent=2)
            stream.write("\n")
            stream.flush()
            os.fsync(stream.fileno())
        os.replace(tmp_path, path)
    finally:
        tmp_path.unlink(missing_ok=True)


def normalize_exe_path(path_text: str) -> str:
    return os.path.normcase(str(Path(path_text).resolve()))


def process_identity(pid: int) -> tuple[str, str] | None:
    """Return (canonical_executable_path, numeric_start_id) for pid, or None if exited."""
    if pid <= 0:
        return None
    if os.name == "nt":
        return _process_identity_windows(pid)
    if sys.platform == "darwin":
        return _process_identity_macos(pid)
    return _process_identity_linux(pid)


class _DarwinProcBSDInfo(ctypes.Structure):
    _fields_ = [
        ("flags", ctypes.c_uint32), ("status", ctypes.c_uint32),
        ("xstatus", ctypes.c_uint32), ("pid", ctypes.c_uint32),
        ("ppid", ctypes.c_uint32), ("uid", ctypes.c_uint32),
        ("gid", ctypes.c_uint32), ("ruid", ctypes.c_uint32),
        ("rgid", ctypes.c_uint32), ("svuid", ctypes.c_uint32),
        ("svgid", ctypes.c_uint32), ("reserved", ctypes.c_uint32),
        ("comm", ctypes.c_char * 16), ("name", ctypes.c_char * 32),
        ("nfiles", ctypes.c_uint32), ("pgid", ctypes.c_uint32),
        ("pjobc", ctypes.c_uint32), ("e_tdev", ctypes.c_uint32),
        ("e_tpgid", ctypes.c_uint32), ("nice", ctypes.c_int32),
        ("start_tvsec", ctypes.c_uint64), ("start_tvusec", ctypes.c_uint64),
    ]


def _process_identity_macos(pid: int) -> tuple[str, str] | None:
    try:
        os.kill(pid, 0)
    except (ProcessLookupError, PermissionError):
        return None
    lib = ctypes.CDLL("/usr/lib/libproc.dylib", use_errno=True)
    info = _DarwinProcBSDInfo()
    info_size = ctypes.sizeof(info)
    got = lib.proc_pidinfo(
        ctypes.c_int(pid), ctypes.c_int(3), ctypes.c_uint64(0),
        ctypes.byref(info), ctypes.c_int(info_size),
    )
    if got != info_size:
        err = ctypes.get_errno()
        if err in (errno.ESRCH, errno.EPERM, errno.EACCES):
            return None
        try:
            os.kill(pid, 0)
        except (ProcessLookupError, PermissionError):
            return None
        raise DevError(f"Cannot query kernel process info for PID {pid} (errno {err})")
    if info.status == 5:
        return None
    buf = ctypes.create_string_buffer(4096)
    size = lib.proc_pidpath(ctypes.c_int(pid), buf, ctypes.c_uint32(len(buf)))
    if size <= 0:
        err = ctypes.get_errno()
        if err in (errno.ESRCH, errno.EPERM, errno.EACCES):
            return None
        raise DevError(f"Cannot resolve executable path for PID {pid} (errno {err})")
    exe = normalize_exe_path(buf.value.decode("utf-8", errors="strict"))
    start_us = int(info.start_tvsec) * 1_000_000 + int(info.start_tvusec)
    return exe, str(start_us)


def _process_identity_linux(pid: int) -> tuple[str, str] | None:
    proc = Path(f"/proc/{pid}")
    try:
        exe = normalize_exe_path(os.readlink(proc / "exe"))
        stat = (proc / "stat").read_text(encoding="utf-8")
    except (FileNotFoundError, ProcessLookupError, PermissionError):
        return None
    except OSError as exc:
        raise DevError(f"Cannot inspect process {pid}: {exc}") from exc
    end_comm = stat.rfind(")")
    if end_comm < 0:
        raise DevError(f"Unreadable /proc/{pid}/stat")
    fields = stat[end_comm + 2 :].split()
    if len(fields) < 20:
        raise DevError(f"Incomplete /proc/{pid}/stat")
    if fields[0] == "Z":
        return None
    return exe, fields[19]


def _process_identity_windows(pid: int) -> tuple[str, str] | None:
    process_query_limited = 0x1000
    error_access_denied = 5
    error_invalid_parameter = 87
    still_active = 259
    kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
    handle = kernel32.OpenProcess(process_query_limited, False, pid)
    if not handle:
        err = ctypes.get_last_error()
        if err in (error_invalid_parameter, error_access_denied):
            return None
        raise DevError(f"Cannot open process {pid} (winerr {err})")
    try:
        exit_code = ctypes.c_uint32(0)
        if (
            kernel32.GetExitCodeProcess(handle, ctypes.byref(exit_code))
            and exit_code.value != still_active
        ):
            return None
        buf = ctypes.create_unicode_buffer(4096)
        size = ctypes.c_uint32(len(buf))
        if not kernel32.QueryFullProcessImageNameW(handle, 0, buf, ctypes.byref(size)):
            raise DevError(f"Cannot query executable path for PID {pid}")

        class FILETIME(ctypes.Structure):
            _fields_ = [("dwLowDateTime", ctypes.c_uint32), ("dwHighDateTime", ctypes.c_uint32)]

        creation, exit_t, kernel_t, user_t = FILETIME(), FILETIME(), FILETIME(), FILETIME()
        if not kernel32.GetProcessTimes(
            handle, ctypes.byref(creation), ctypes.byref(exit_t),
            ctypes.byref(kernel_t), ctypes.byref(user_t),
        ):
            raise DevError(f"Cannot query start time for PID {pid}")
        start_ticks = (creation.dwHighDateTime << 32) | creation.dwLowDateTime
        return normalize_exe_path(buf.value), str(start_ticks)
    finally:
        kernel32.CloseHandle(handle)


def identity_matches(pid: int, expected_binary: str, expected_start_id: str) -> bool:
    if not expected_binary or not expected_start_id:
        raise DevError("Recorded development session is missing executable or start identity")
    actual = process_identity(pid)
    if actual is None:
        return False
    exe, start_id = actual
    return exe == normalize_exe_path(expected_binary) and start_id == expected_start_id


def verify_clean_shutdown(data: SessionRecord) -> None:
    pid = int(data["pid"])
    status_path_raw = data.get("status_file")
    if isinstance(status_path_raw, str) and status_path_raw:
        status_path = Path(status_path_raw)
        if status_path.is_symlink():
            raise DevError(f"Refusing to read symlink shutdown status: {status_path}")
        if not status_path.is_file():
            if data.get("state") != "starting":
                raise DevError(
                    f"Missing Studio shutdown confirmation at {status_path}; inspect {data.get('log', '')}"
                )
        else:
            try:
                status = json.loads(status_path.read_text(encoding="utf-8"))
            except (OSError, ValueError) as exc:
                raise DevError(f"Unreadable Studio shutdown status: {status_path}") from exc
            if not isinstance(status, dict) or status.get("pid") != pid:
                raise DevError(f"Shutdown status PID mismatch at {status_path}")
            state = status.get("state")
            if state != "stopped":
                detail = status.get("error") or f"state={state!r}"
                raise DevError(
                    f"Previous development Studio did not shut down cleanly ({detail}); inspect {data.get('log', '')}"
                )
    profile_raw = data.get("profile")
    if isinstance(profile_raw, str) and profile_raw:
        owner_file = Path(profile_raw) / "workspace" / "logs" / "engine-owner.json"
        if owner_file.exists() or owner_file.is_symlink():
            raise DevError(
                f"Engine ownership record still exists at {owner_file}; stop or clear the orphaned engine before switching"
            )


def stop_recorded(state_dir: Path, *, timeout: float = 30.0) -> bool:
    session_file = state_dir / "session.json"
    if not session_file.exists() and not session_file.is_symlink():
        return False
    if session_file.is_symlink():
        raise DevError(f"Refusing to read symlink session record: {session_file}")
    try:
        data = json.loads(session_file.read_text(encoding="utf-8"))
        if not isinstance(data, dict):
            raise ValueError("session record is not an object")
        if data.get("state") == "pending" and (not data.get("pid") or not data.get("start_id")):
            raise DevError(
                f"Unfinished development launch recorded at {session_file}; inspect {data.get('log', '')} and confirm no dev Studio is running before clearing it"
            )
        pid = int(data["pid"])
        binary = str(data.get("binary", ""))
        start_id = str(data.get("start_id", ""))
    except DevError:
        raise
    except (OSError, ValueError, KeyError, TypeError) as exc:
        raise DevError(f"Invalid development session record: {session_file}") from exc
    if not identity_matches(pid, binary, start_id):
        verify_clean_shutdown(data)
        session_file.unlink(missing_ok=True)
        return False
    if os.name == "nt":
        subprocess.run(["taskkill", "/PID", str(pid)], capture_output=True, check=False)
    else:
        try:
            os.kill(pid, signal.SIGTERM)
        except ProcessLookupError:
            verify_clean_shutdown(data)
            session_file.unlink(missing_ok=True)
            return True
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if not identity_matches(pid, binary, start_id):
            verify_clean_shutdown(data)
            session_file.unlink(missing_ok=True)
            return True
        time.sleep(0.2)
    log_path = data.get("log", "")
    raise DevError(
        f"Development Studio (PID {pid}) did not exit within {int(timeout)}s; inspect {log_path}"
    )


def _read_status(status_file: Path) -> StatusPayload | None:
    if not status_file.is_file() or status_file.is_symlink():
        return None
    try:
        data = json.loads(status_file.read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return None
    return data if isinstance(data, dict) else None


def _cleanup_exited_session(session_file: Path, record: SessionRecord) -> None:
    """Remove session_file only if no shutdown_failed / engine-owner failure remains."""
    try:
        verify_clean_shutdown(record)
    except DevError:
        if not session_file.exists():
            try:
                atomic_write_json(session_file, record)
            except DevError:
                pass
        raise
    session_file.unlink(missing_ok=True)


def _terminate_and_wait(proc: subprocess.Popen[bytes], timeout: float) -> bool:
    if proc.poll() is not None:
        return True
    try:
        if os.name == "nt":
            subprocess.run(["taskkill", "/PID", str(proc.pid)], capture_output=True, check=False)
        else:
            proc.terminate()
    except OSError:
        pass
    try:
        proc.wait(timeout=timeout)
        return True
    except subprocess.TimeoutExpired:
        return proc.poll() is not None


def _reclaim_unready_child(
    proc: subprocess.Popen[bytes],
    session_file: Path,
    record: SessionRecord,
    sync_fn: Callable[[], None],
    *,
    stop_timeout: float,
) -> None:
    if _terminate_and_wait(proc, stop_timeout):
        _cleanup_exited_session(session_file, record)
    else:
        sync_fn()


def launch_studio(
    root: Path,
    state_dir: Path,
    binary: Path,
    profile: Path,
    assets: Path,
    label: str,
    *,
    readonly_assets: tuple[list[Path], list[Path]] = ([], []),
    ready_timeout: float = 15.0,
    stop_timeout: float = 30.0,
) -> SessionRecord:
    logs_dir = state_dir / "logs"
    logs_dir.mkdir(parents=True, exist_ok=True)
    stamp = datetime.now(UTC).strftime("%Y%m%dT%H%M%SZ")
    token = secrets.token_hex(4)
    log_path = logs_dir / f"studio-{stamp}-{token}.log"
    status_file = logs_dir / f"studio-{stamp}-{token}.status.json"
    session_file = state_dir / "session.json"
    ro_models, ro_engines = readonly_assets
    args = [
        str(binary),
        "--dev-profile", str(profile),
        "--dev-assets", str(assets),
        *(flag for d in ro_models for flag in ("--dev-ro-models", str(d))),
        *(flag for d in ro_engines for flag in ("--dev-ro-engines", str(d))),
        "--dev-label", label,
        "--dev-status", str(status_file),
    ]
    kwargs: dict[str, Path | int | bool] = {"cwd": root}
    if os.name == "nt":
        kwargs["creationflags"] = getattr(subprocess, "CREATE_NEW_PROCESS_GROUP", 0)
    else:
        kwargs["start_new_session"] = True
    pending_record: SessionRecord = {
        "state": "pending",
        "binary": normalize_exe_path(str(binary)),
        "profile": str(profile),
        "assets": str(assets),
        "ro_models": [str(d) for d in ro_models],
        "ro_engines": [str(d) for d in ro_engines],
        "status_file": str(status_file),
        "log": str(log_path),
    }
    atomic_write_json(session_file, pending_record)
    proc: subprocess.Popen[bytes] | None = None
    try:
        with log_path.open("ab") as stream:
            proc = subprocess.Popen(args, stdout=stream, stderr=subprocess.STDOUT, **kwargs)
    except OSError:
        if proc is None:
            session_file.unlink(missing_ok=True)
        raise
    except BaseException:
        if proc is not None:
            partial: SessionRecord = {**pending_record, "state": "starting", "pid": proc.pid, "start_id": ""}

            def _sync_partial() -> None:
                ident = process_identity(proc.pid)
                if ident is not None:
                    partial["binary"], partial["start_id"] = ident
                    atomic_write_json(session_file, partial)

            try:
                _reclaim_unready_child(proc, session_file, partial, _sync_partial, stop_timeout=stop_timeout)
            except DevError:
                pass
        raise
    record: SessionRecord = {**pending_record, "state": "starting", "pid": proc.pid, "start_id": ""}
    session_persisted = False

    def _sync_starting_session() -> None:
        nonlocal session_persisted
        ident = process_identity(proc.pid)
        if ident is not None and (
            not session_persisted or ident[0] != record["binary"] or ident[1] != record["start_id"]
        ):
            record["binary"], record["start_id"] = ident
            atomic_write_json(session_file, record)
            session_persisted = True

    deadline = time.monotonic() + ready_timeout
    ready = False
    try:
        _sync_starting_session()
        while time.monotonic() < deadline:
            code = proc.poll()
            if code is not None:
                _cleanup_exited_session(session_file, record)
                raise DevError(f"Development Studio exited early with code {code}; inspect {log_path}")
            _sync_starting_session()
            status = _read_status(status_file)
            if status and status.get("state") == "ready" and status.get("pid") == proc.pid:
                ready = True
                break
            time.sleep(0.1)
    except BaseException:
        if not session_persisted:
            try:
                _reclaim_unready_child(
                    proc, session_file, record, _sync_starting_session, stop_timeout=stop_timeout
                )
            except DevError:
                pass
        elif proc.poll() is None:
            try:
                _sync_starting_session()
            except DevError:
                pass
        raise
    if not ready:
        _reclaim_unready_child(proc, session_file, record, _sync_starting_session, stop_timeout=stop_timeout)
        raise DevError(
            f"Development Studio (PID {proc.pid}) did not become ready within {int(ready_timeout)}s; inspect {log_path}"
        )
    identity = process_identity(proc.pid)
    if identity is None:
        _cleanup_exited_session(session_file, record)
        raise DevError(f"Development Studio (PID {proc.pid}) exited immediately after ready; inspect {log_path}")
    record["state"] = "ready"
    record["binary"], record["start_id"] = identity
    atomic_write_json(session_file, record)
    return record
