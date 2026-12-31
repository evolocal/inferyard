#!/usr/bin/env python3
"""Cross-platform read-only probe for InferYard's host lock and state files."""

from __future__ import annotations

import ctypes
import errno
import json
import os
import stat
import sys
from collections.abc import Callable
from dataclasses import dataclass
from pathlib import Path
from types import ModuleType

_FCNTL: ModuleType | None
try:
    import fcntl as _fcntl_mod

    _FCNTL = _fcntl_mod
except ImportError:
    _FCNTL = None

HOST_LOCK_UNAVAILABLE_EXIT_CODE = 75
_DEFAULT_UNIX_HOST_LOCK_DIR = Path("/var/tmp")
_DARWIN_SHARED_HOST_LOCK_DIR = Path("/Users/Shared/inferyard-host-lock")
_HOST_LOCK_FILENAME = "inferyard-host.lock"
_HOST_STATE_FILENAME = "inferyard-host.state.json"

_CSIDL_COMMON_APPDATA = 0x0023
_WIN_MAX_PATH = 260
_WIN_GENERIC_READ = 0x80000000
_WIN_FILE_SHARE_ALL = 0x00000001 | 0x00000002 | 0x00000004
_WIN_OPEN_EXISTING = 3
_WIN_FILE_FLAG_OPEN_REPARSE_POINT = 0x00200000
_WIN_FILE_FLAG_BACKUP_SEMANTICS = 0x02000000
_WIN_NO_FOLLOW_FLAGS = _WIN_FILE_FLAG_OPEN_REPARSE_POINT | _WIN_FILE_FLAG_BACKUP_SEMANTICS
_WIN_FILE_ATTRIBUTE_DIRECTORY = 0x00000010
_WIN_FILE_ATTRIBUTE_REPARSE_POINT = 0x00000400
_WIN_INVALID_FILE_ATTRIBUTES = 0xFFFFFFFF
_WIN_FILE_TYPE_DISK = 0x0001
_WIN_LOCKFILE_FAIL_IMMEDIATELY = 0x00000001
_WIN_ERROR_FILE_NOT_FOUND = 2
_WIN_ERROR_PATH_NOT_FOUND = 3
_WIN_ERROR_ACCESS_DENIED = 5
_WIN_ERROR_SHARING_VIOLATION = 32
_WIN_ERROR_LOCK_VIOLATION = 33
_WIN_INVALID_HANDLE = ctypes.c_void_p(-1).value


class _WinFileTime(ctypes.Structure):
    _fields_ = [
        ("dwLowDateTime", ctypes.c_uint32),
        ("dwHighDateTime", ctypes.c_uint32),
    ]


class _WinByHandleFileInfo(ctypes.Structure):
    _fields_ = [
        ("dwFileAttributes", ctypes.c_uint32),
        ("ftCreationTime", _WinFileTime),
        ("ftLastAccessTime", _WinFileTime),
        ("ftLastWriteTime", _WinFileTime),
        ("dwVolumeSerialNumber", ctypes.c_uint32),
        ("nFileSizeHigh", ctypes.c_uint32),
        ("nFileSizeLow", ctypes.c_uint32),
        ("nNumberOfLinks", ctypes.c_uint32),
        ("nFileIndexHigh", ctypes.c_uint32),
        ("nFileIndexLow", ctypes.c_uint32),
    ]


class _WinOverlapped(ctypes.Structure):
    _fields_ = [
        ("Internal", ctypes.c_void_p),
        ("InternalHigh", ctypes.c_void_p),
        ("Offset", ctypes.c_uint32),
        ("OffsetHigh", ctypes.c_uint32),
        ("hEvent", ctypes.c_void_p),
    ]


@dataclass(frozen=True)
class WindowsLockProbe:
    state: str
    detail: str = ""


def _windows_long_path(path: Path) -> str:
    raw = str(path)
    if raw.startswith("\\\\?\\"):
        return raw
    if os.name == "nt":
        raw = os.path.abspath(raw)
    if raw.startswith("\\\\?\\"):
        return raw
    if raw.startswith("\\\\"):
        return "\\\\?\\UNC\\" + raw[2:]
    return "\\\\?\\" + raw


def _resolve_windows_default_dir() -> Path | None:
    win_dll = getattr(ctypes, "WinDLL", None)
    if win_dll is not None:
        shell32 = win_dll("shell32", use_last_error=True)
        sh_get_folder = shell32.SHGetFolderPathW
        sh_get_folder.argtypes = [
            ctypes.c_void_p,
            ctypes.c_int,
            ctypes.c_void_p,
            ctypes.c_uint32,
            ctypes.c_wchar_p,
        ]
        sh_get_folder.restype = ctypes.c_long
        buf = ctypes.create_unicode_buffer(_WIN_MAX_PATH)
        if int(sh_get_folder(None, _CSIDL_COMMON_APPDATA, None, 0, buf)) == 0:
            resolved = buf.value.strip()
            if resolved:
                return Path(resolved)
    prog_data = os.environ.get("PROGRAMDATA", "").strip()
    return Path(prog_data) if prog_data else None


def _is_windows_reparse_point(path: Path) -> bool:
    win_dll = getattr(ctypes, "WinDLL", None)
    if win_dll is None:
        return False
    kernel32 = win_dll("kernel32", use_last_error=True)
    get_attrs = kernel32.GetFileAttributesW
    get_attrs.argtypes = [ctypes.c_wchar_p]
    get_attrs.restype = ctypes.c_uint32
    attrs = int(get_attrs(_windows_long_path(path)))
    return (
        attrs != _WIN_INVALID_FILE_ATTRIBUTES
        and (attrs & _WIN_FILE_ATTRIBUTE_REPARSE_POINT) != 0
    )


def _probe_windows_lock_native(lock_path: Path) -> WindowsLockProbe:
    win_dll = getattr(ctypes, "WinDLL", None)
    if win_dll is None:
        return WindowsLockProbe("error", "ctypes.WinDLL unavailable")
    kernel32 = win_dll("kernel32", use_last_error=True)
    create_file = kernel32.CreateFileW
    create_file.argtypes = [
        ctypes.c_wchar_p,
        ctypes.c_uint32,
        ctypes.c_uint32,
        ctypes.c_void_p,
        ctypes.c_uint32,
        ctypes.c_uint32,
        ctypes.c_void_p,
    ]
    create_file.restype = ctypes.c_void_p
    get_info = kernel32.GetFileInformationByHandle
    get_info.argtypes = [ctypes.c_void_p, ctypes.POINTER(_WinByHandleFileInfo)]
    get_info.restype = ctypes.c_int
    get_type = kernel32.GetFileType
    get_type.argtypes = [ctypes.c_void_p]
    get_type.restype = ctypes.c_uint32
    lock_file_ex = kernel32.LockFileEx
    lock_file_ex.argtypes = [
        ctypes.c_void_p,
        ctypes.c_uint32,
        ctypes.c_uint32,
        ctypes.c_uint32,
        ctypes.c_uint32,
        ctypes.POINTER(_WinOverlapped),
    ]
    lock_file_ex.restype = ctypes.c_int
    unlock_file_ex = kernel32.UnlockFileEx
    unlock_file_ex.argtypes = [
        ctypes.c_void_p,
        ctypes.c_uint32,
        ctypes.c_uint32,
        ctypes.c_uint32,
        ctypes.POINTER(_WinOverlapped),
    ]
    unlock_file_ex.restype = ctypes.c_int
    close_handle = kernel32.CloseHandle
    close_handle.argtypes = [ctypes.c_void_p]
    close_handle.restype = ctypes.c_int

    root_handle = create_file(
        _windows_long_path(lock_path.parent),
        0,
        _WIN_FILE_SHARE_ALL,
        None,
        _WIN_OPEN_EXISTING,
        _WIN_NO_FOLLOW_FLAGS,
        None,
    )
    if root_handle != _WIN_INVALID_HANDLE and root_handle is not None:
        try:
            root_info = _WinByHandleFileInfo()
            if get_info(root_handle, ctypes.byref(root_info)) != 0:
                if (root_info.dwFileAttributes & _WIN_FILE_ATTRIBUTE_REPARSE_POINT) != 0:
                    return WindowsLockProbe("unsafe", "reparse point root")
                if (root_info.dwFileAttributes & _WIN_FILE_ATTRIBUTE_DIRECTORY) == 0:
                    return WindowsLockProbe("unsafe", "non-directory root")
        finally:
            close_handle(root_handle)

    handle = create_file(
        _windows_long_path(lock_path),
        _WIN_GENERIC_READ,
        _WIN_FILE_SHARE_ALL,
        None,
        _WIN_OPEN_EXISTING,
        _WIN_NO_FOLLOW_FLAGS,
        None,
    )
    if handle == _WIN_INVALID_HANDLE or handle is None:
        err = ctypes.get_last_error()
        if err in (_WIN_ERROR_FILE_NOT_FOUND, _WIN_ERROR_PATH_NOT_FOUND):
            return WindowsLockProbe("missing")
        if err in (_WIN_ERROR_ACCESS_DENIED, _WIN_ERROR_SHARING_VIOLATION):
            return WindowsLockProbe("unreadable", f"winerr={err}")
        return WindowsLockProbe("error", f"CreateFileW winerr={err}")

    try:
        info = _WinByHandleFileInfo()
        if get_info(handle, ctypes.byref(info)) == 0:
            return WindowsLockProbe(
                "error", f"GetFileInformationByHandle winerr={ctypes.get_last_error()}"
            )
        if (info.dwFileAttributes & _WIN_FILE_ATTRIBUTE_REPARSE_POINT) != 0:
            return WindowsLockProbe("unsafe", "reparse point")
        if (info.dwFileAttributes & _WIN_FILE_ATTRIBUTE_DIRECTORY) != 0 or info.nNumberOfLinks != 1:
            return WindowsLockProbe("unsafe", "non-regular file")
        if int(get_type(handle)) != _WIN_FILE_TYPE_DISK:
            return WindowsLockProbe("unsafe", "non-disk file")

        overlapped = _WinOverlapped()
        if lock_file_ex(
            handle, _WIN_LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, ctypes.byref(overlapped)
        ) == 0:
            err = ctypes.get_last_error()
            if err == _WIN_ERROR_LOCK_VIOLATION:
                return WindowsLockProbe("held")
            return WindowsLockProbe("error", f"LockFileEx winerr={err}")
        unlock_file_ex(handle, 0, 1, 0, ctypes.byref(overlapped))
        return WindowsLockProbe("idle")
    finally:
        close_handle(handle)


def _describe_host_state(
    state_path: Path,
    *,
    is_reparse: Callable[[Path], bool] | None = None,
) -> tuple[bool, str]:
    if is_reparse is not None and is_reparse(state_path):
        return True, f"unsafe host state reparse point at {state_path}"
    if state_path.is_symlink():
        return True, f"unsafe host state symlink at {state_path}"
    try:
        raw = state_path.read_text(encoding="utf-8")
    except FileNotFoundError:
        return False, ""
    except OSError as exc:
        return True, f"state unreadable ({exc})"
    try:
        doc = json.loads(raw)
    except ValueError as exc:
        return True, f"state invalid JSON ({exc})"
    if not isinstance(doc, dict):
        return True, "state is not a JSON object"
    parts: list[str] = []
    if run_id := doc.get("run_id"):
        parts.append(f"run_id={run_id}")
    if server_pid := doc.get("server_pid"):
        parts.append(f"server_pid={server_pid}")
    elif pid := doc.get("pid"):
        parts.append(f"pid={pid}")
    if kind := doc.get("kind"):
        parts.append(f"kind={kind}")
    elif phase := doc.get("phase"):
        parts.append(f"phase={phase}")
    summary = ", ".join(parts)
    if doc.get("dirty") is True:
        return True, f"dirty host state ({summary or 'no metadata'})"
    return False, summary


def _check_windows_host_lock(
    lock_dir: Path | None = None,
    *,
    resolve_default_dir: Callable[[], Path | None] = _resolve_windows_default_dir,
    probe_lock: Callable[[Path], WindowsLockProbe] = _probe_windows_lock_native,
    is_reparse: Callable[[Path], bool] = _is_windows_reparse_point,
) -> str | None:
    env_dir = os.environ.get("INFERYARD_HOST_LOCK_DIR", "").strip()
    if lock_dir is not None:
        target_dir: Path | None = lock_dir
    elif env_dir:
        target_dir = Path(env_dir)
    else:
        target_dir = resolve_default_dir()
    if target_dir is None:
        return "windows host lock directory unavailable"

    lock_path = target_dir / _HOST_LOCK_FILENAME
    state_path = target_dir / _HOST_STATE_FILENAME
    state_dirty, state_summary = _describe_host_state(state_path, is_reparse=is_reparse)
    probe = probe_lock(lock_path)
    if probe.state == "held":
        detail = f" ({state_summary})" if state_summary else ""
        return f"host lock held by active benchmark{detail}"
    if probe.state == "unsafe":
        kind = probe.detail or "file"
        return f"unsafe host lock {kind} at {lock_path}"
    if probe.state == "unreadable":
        return f"host lock unreadable ({probe.detail})"
    if probe.state == "error":
        return f"host lock probe failed ({probe.detail})"
    return state_summary if state_dirty else None


def _is_verified_shared_group_dir(path: Path) -> bool:
    try:
        st = os.lstat(path)
    except OSError:
        return False
    if not stat.S_ISDIR(st.st_mode) or (st.st_mode & 0o7777) != 0o770:
        return False
    getuid = getattr(os, "getuid", None)
    getegid = getattr(os, "getegid", None)
    getgroups = getattr(os, "getgroups", None)
    if getuid is not None and st.st_uid == getuid():
        return True
    if getegid is not None and st.st_gid == getegid():
        return True
    return getgroups is not None and st.st_gid in getgroups()


def _unix_host_lock_dirs(
    lock_dir: Path | None = None,
    *,
    default_dir: Path = _DEFAULT_UNIX_HOST_LOCK_DIR,
    shared_dir: Path | None = None,
) -> list[Path]:
    if lock_dir is not None:
        return [lock_dir]
    candidates: list[Path] = []
    env_dir = os.environ.get("INFERYARD_HOST_LOCK_DIR", "").strip()
    if env_dir:
        candidates.append(Path(env_dir))
    resolved_shared = shared_dir
    if resolved_shared is None and sys.platform == "darwin":
        resolved_shared = _DARWIN_SHARED_HOST_LOCK_DIR
    if resolved_shared is not None and _is_verified_shared_group_dir(resolved_shared):
        candidates.append(resolved_shared)
    candidates.append(default_dir)
    seen: set[str] = set()
    ordered: list[Path] = []
    for cand in candidates:
        key = os.path.normpath(str(cand))
        if key not in seen:
            seen.add(key)
            ordered.append(cand)
    return ordered


def _check_unix_host_lock_dir(target_dir: Path) -> str | None:
    assert _FCNTL is not None
    lock_path = target_dir / _HOST_LOCK_FILENAME
    state_path = target_dir / _HOST_STATE_FILENAME
    state_dirty, state_summary = _describe_host_state(state_path)

    open_flags = os.O_RDWR | getattr(os, "O_NOFOLLOW", 0) | getattr(os, "O_CLOEXEC", 0)
    try:
        fd = os.open(lock_path, open_flags)
    except FileNotFoundError:
        return state_summary if state_dirty else None
    except OSError as exc:
        if exc.errno == errno.ELOOP:
            return f"unsafe host lock symlink at {lock_path}"
        if exc.errno in (errno.EACCES, errno.EPERM):
            return f"host lock unreadable ({exc})"
        raise

    try:
        try:
            _FCNTL.flock(fd, _FCNTL.LOCK_EX | _FCNTL.LOCK_NB)
        except OSError as exc:
            if exc.errno in (errno.EWOULDBLOCK, errno.EAGAIN):
                detail = f" ({state_summary})" if state_summary else ""
                return f"host lock held by active benchmark{detail}"
            raise
        _FCNTL.flock(fd, _FCNTL.LOCK_UN)
    finally:
        os.close(fd)

    return state_summary if state_dirty else None


def _check_unix_host_lock(
    lock_dir: Path | None = None,
    *,
    default_dir: Path = _DEFAULT_UNIX_HOST_LOCK_DIR,
    shared_dir: Path | None = None,
) -> str | None:
    if _FCNTL is None:
        return "unix host lock probe unavailable (fcntl missing)"
    for target_dir in _unix_host_lock_dirs(lock_dir, default_dir=default_dir, shared_dir=shared_dir):
        reason = _check_unix_host_lock_dir(target_dir)
        if reason is not None:
            return reason
    return None


def check_host_lock(lock_dir: Path | None = None) -> str | None:
    """Return a non-empty busy reason when InferYard's host lock is held, dirty, or unsafe."""
    if sys.platform == "win32":
        return _check_windows_host_lock(lock_dir)
    return _check_unix_host_lock(lock_dir)
