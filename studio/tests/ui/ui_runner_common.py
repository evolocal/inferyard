"""Shared helpers for macOS native UI test runners and isolated asset staging."""

from __future__ import annotations

import argparse
import contextlib
import ctypes
import json
import os
import plistlib
import shutil
import signal
import subprocess
import sys
import tempfile
import threading
import time
from collections.abc import Callable, Iterator, Mapping, Sequence
from pathlib import Path
from typing import Protocol, TextIO, Union

UI_DIR = Path(__file__).resolve().parent
STUDIO_DIR = UI_DIR.parents[1]
REPO_ROOT = UI_DIR.parents[2]
_DESKTOP_ERRORS = (OSError, TypeError, ValueError, plistlib.InvalidFileException, subprocess.SubprocessError)
DESKTOP_UNAVAILABLE_EXIT_CODE = 75

JsonScalar = Union[str, int, float, bool, None]
JsonData = Union[JsonScalar, Sequence["JsonData"], Mapping[str, "JsonData"]]
StageDirSnapshot = tuple[str, Path, dict[str, str]]
StageFileSnapshot = tuple[str, Path, int, int]
StagePayload = dict[str, Union[str, list[str]]]
StageResult = tuple[StagePayload, list[StageDirSnapshot], list[StageFileSnapshot]]


class CommandResult(Protocol):
    returncode: int


class CommandRunner(Protocol):
    def __call__(
        self, command: list[str], /, *, stdout: TextIO, stderr: int, check: bool, env: dict[str, str]
    ) -> CommandResult: ...


def require_unlocked_desktop(current_uid: int | None = None) -> None:
    raw = plistlib.loads(subprocess.run(["ioreg", "-n", "Root", "-d1", "-a"], capture_output=True, check=True).stdout)
    state = raw[0] if isinstance(raw, list) and len(raw) == 1 else raw
    if not isinstance(state, dict) or not isinstance(state.get("IOConsoleUsers"), list):
        raise TypeError("cannot determine the active macOS desktop session")
    users = [s for s in state["IOConsoleUsers"] if isinstance(s, dict)]
    uid = current_uid if current_uid is not None else getattr(os, "getuid", lambda: -1)()
    sessions = [s for s in users if s.get("kCGSSessionUserIDKey") == uid] if any("kCGSSessionUserIDKey" in s for s in users) else [s for s in users if s.get("kCGSSessionOnConsoleKey") is True]
    if len(sessions) != 1 or sessions[0].get("kCGSessionLoginDoneKey") is not True:
        raise ValueError("native UI e2e requires a logged-in desktop session for the current user")
    if sessions[0].get("CGSSessionScreenIsLocked", False) is not False:
        raise ValueError("unlock the macOS desktop and keep it unlocked during native UI e2e")


def require_non_interactive_automation_mode() -> None:
    res = subprocess.run(["/usr/bin/automationmodetool"], capture_output=True, text=True, check=True, timeout=10)
    output = f"{res.stdout}\n{res.stderr}"
    lowered = output.lower()
    if "automation mode is enabled" in lowered or "does not require user authentication" in lowered:
        return
    if "requires user authentication" in lowered:
        raise ValueError(
            "macOS UI Automation Mode requires user authentication; "
            "run 'sudo automationmodetool enable-automationmode-without-authentication' for non-interactive native UI e2e"
        )
    raise ValueError(f"cannot determine macOS UI Automation Mode status: {output.strip() or 'empty output'}")


def require_non_interactive_desktop() -> None:
    require_unlocked_desktop()
    require_non_interactive_automation_mode()


def desktop_preflight_error(check_fn: Callable[[], None] | None = None) -> str | None:
    try:
        (require_unlocked_desktop if check_fn is None else check_fn)()
    except _DESKTOP_ERRORS as exc:
        return str(exc)
    return None


class _DarwinTIS:
    """Thin Carbon HIToolbox wrapper that switches via TISSelectInputSource only."""

    _UTF8_ENCODING = 0x08000100
    _PREFERRED_LAYOUT_IDS = ("com.apple.keylayout.ABC", "com.apple.keylayout.US")

    def __init__(self, carbon: ctypes.CDLL, cf: ctypes.CDLL) -> None:
        self._carbon = carbon
        self._cf = cf
        cf.CFRelease.argtypes = [ctypes.c_void_p]
        cf.CFRetain.argtypes = [ctypes.c_void_p]
        cf.CFRetain.restype = ctypes.c_void_p
        cf.CFEqual.argtypes = [ctypes.c_void_p, ctypes.c_void_p]
        cf.CFEqual.restype = ctypes.c_bool
        cf.CFBooleanGetValue.argtypes = [ctypes.c_void_p]
        cf.CFBooleanGetValue.restype = ctypes.c_bool
        cf.CFStringGetCString.argtypes = [ctypes.c_void_p, ctypes.c_char_p, ctypes.c_long, ctypes.c_uint32]
        cf.CFStringGetCString.restype = ctypes.c_bool
        cf.CFArrayGetCount.argtypes = [ctypes.c_void_p]
        cf.CFArrayGetCount.restype = ctypes.c_long
        cf.CFArrayGetValueAtIndex.argtypes = [ctypes.c_void_p, ctypes.c_long]
        cf.CFArrayGetValueAtIndex.restype = ctypes.c_void_p
        cf.CFRunLoopRunInMode.argtypes = [ctypes.c_void_p, ctypes.c_double, ctypes.c_bool]
        cf.CFRunLoopRunInMode.restype = ctypes.c_int32

        carbon.TISCopyCurrentKeyboardInputSource.restype = ctypes.c_void_p
        carbon.TISCopyCurrentKeyboardLayoutInputSource.restype = ctypes.c_void_p
        carbon.TISCopyCurrentASCIICapableKeyboardLayoutInputSource.restype = ctypes.c_void_p
        carbon.TISCreateInputSourceList.argtypes = [ctypes.c_void_p, ctypes.c_bool]
        carbon.TISCreateInputSourceList.restype = ctypes.c_void_p
        carbon.TISGetInputSourceProperty.argtypes = [ctypes.c_void_p, ctypes.c_void_p]
        carbon.TISGetInputSourceProperty.restype = ctypes.c_void_p
        carbon.TISSelectInputSource.argtypes = [ctypes.c_void_p]
        carbon.TISSelectInputSource.restype = ctypes.c_int32

        self._run_loop_default_mode = ctypes.c_void_p.in_dll(cf, "kCFRunLoopDefaultMode").value
        self._k_id = ctypes.c_void_p.in_dll(carbon, "kTISPropertyInputSourceID").value
        self._k_cat = ctypes.c_void_p.in_dll(carbon, "kTISPropertyInputSourceCategory").value
        self._k_type = ctypes.c_void_p.in_dll(carbon, "kTISPropertyInputSourceType").value
        self._k_ascii = ctypes.c_void_p.in_dll(carbon, "kTISPropertyInputSourceIsASCIICapable").value
        self._k_select = ctypes.c_void_p.in_dll(carbon, "kTISPropertyInputSourceIsSelectCapable").value
        self._k_enabled = ctypes.c_void_p.in_dll(carbon, "kTISPropertyInputSourceIsEnabled").value
        self._k_cat_keyboard = ctypes.c_void_p.in_dll(carbon, "kTISCategoryKeyboardInputSource").value
        self._k_type_layout = ctypes.c_void_p.in_dll(carbon, "kTISTypeKeyboardLayout").value

    def _str_prop(self, src: int, key: int | None) -> str | None:
        raw = self._carbon.TISGetInputSourceProperty(src, key)
        if not raw:
            return None
        buf = ctypes.create_string_buffer(256)
        return buf.value.decode("utf-8") if self._cf.CFStringGetCString(raw, buf, 256, self._UTF8_ENCODING) else None

    def _bool_prop(self, src: int, key: int | None) -> bool:
        raw = self._carbon.TISGetInputSourceProperty(src, key)
        return bool(self._cf.CFBooleanGetValue(raw)) if raw else False

    def _prop_equals(self, src: int, key: int | None, expected: int | None) -> bool:
        raw = self._carbon.TISGetInputSourceProperty(src, key)
        return bool(raw and expected and self._cf.CFEqual(raw, expected))

    def _is_safe_ascii_layout(self, src: int) -> bool:
        return self._prop_equals(src, self._k_type, self._k_type_layout) and self._bool_prop(src, self._k_ascii)

    def _is_selectable_enabled(self, src: int) -> bool:
        return self._bool_prop(src, self._k_enabled) and self._bool_prop(src, self._k_select)

    def _is_current_safe_ascii_layout(self) -> bool:
        current = self._carbon.TISCopyCurrentKeyboardInputSource()
        if not current:
            return False
        layout = self._carbon.TISCopyCurrentKeyboardLayoutInputSource()
        try:
            matches_layout = bool(self._cf.CFEqual(current, layout)) if layout else True
            return self._is_safe_ascii_layout(current) and matches_layout
        finally:
            if layout:
                self._cf.CFRelease(layout)
            self._cf.CFRelease(current)

    def _pick_ascii_layout(self) -> int | None:
        ascii_layout = self._carbon.TISCopyCurrentASCIICapableKeyboardLayoutInputSource()
        if ascii_layout:
            if self._is_safe_ascii_layout(ascii_layout) and self._is_selectable_enabled(ascii_layout):
                return int(ascii_layout)
            self._cf.CFRelease(ascii_layout)
        arr = self._carbon.TISCreateInputSourceList(None, False)
        if not arr:
            return None
        try:
            candidates: list[tuple[str | None, int]] = []
            for idx in range(self._cf.CFArrayGetCount(arr)):
                src = self._cf.CFArrayGetValueAtIndex(arr, idx)
                if not src:
                    continue
                if (
                    self._prop_equals(src, self._k_cat, self._k_cat_keyboard)
                    and self._is_safe_ascii_layout(src)
                    and self._is_selectable_enabled(src)
                ):
                    candidates.append((self._str_prop(src, self._k_id), int(src)))
            chosen: int | None = None
            for preferred in self._PREFERRED_LAYOUT_IDS:
                for sid, src in candidates:
                    if sid == preferred:
                        chosen = src
                        break
                if chosen is not None:
                    break
            if chosen is None and candidates:
                chosen = candidates[0][1]
            return int(self._cf.CFRetain(chosen)) if chosen is not None else None
        finally:
            self._cf.CFRelease(arr)

    def switch_to_ascii_layout(self) -> int | None:
        current = self._carbon.TISCopyCurrentKeyboardInputSource()
        if not current:
            return None
        layout = self._carbon.TISCopyCurrentKeyboardLayoutInputSource()
        try:
            matches_layout = bool(self._cf.CFEqual(current, layout)) if layout else True
            if self._is_safe_ascii_layout(current) and matches_layout:
                self._cf.CFRelease(current)
                return None
        finally:
            if layout:
                self._cf.CFRelease(layout)
        target = self._pick_ascii_layout()
        if not target:
            self._cf.CFRelease(current)
            return None
        try:
            rc = int(self._carbon.TISSelectInputSource(target))
        finally:
            self._cf.CFRelease(target)
        if rc != 0:
            self._cf.CFRelease(current)
            return None
        deadline = time.monotonic() + 0.5
        while time.monotonic() < deadline and not self._is_current_safe_ascii_layout():
            self._cf.CFRunLoopRunInMode(self._run_loop_default_mode, 0.02, False)
        return int(current)

    def restore(self, saved: int) -> None:
        try:
            if self._is_selectable_enabled(saved):
                self._carbon.TISSelectInputSource(saved)
                self._cf.CFRunLoopRunInMode(self._run_loop_default_mode, 0.02, False)
        finally:
            self._cf.CFRelease(saved)


def _load_darwin_tis() -> _DarwinTIS | None:
    if sys.platform != "darwin" or threading.current_thread() is not threading.main_thread():
        return None
    try:
        carbon = ctypes.CDLL("/System/Library/Frameworks/Carbon.framework/Carbon")
        cf = ctypes.CDLL("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation")
        return _DarwinTIS(carbon, cf)
    except (OSError, AttributeError):
        return None


@contextlib.contextmanager
def temporary_ascii_keyboard_layout() -> Iterator[None]:
    """Switch to an enabled ASCII keyboard layout (e.g. ABC) for the duration of a UI test run.

    Prevents macOS testmanagerd from calling TISEnableInputSource while restoring a third-party
    IME after synthesized keystrokes, which otherwise opens System Settings' consent sheet.
    """
    tis = _load_darwin_tis()
    if tis is None:
        yield
        return
    saved = tis.switch_to_ascii_layout()
    try:
        yield
    finally:
        if saved is not None:
            tis.restore(saved)


def preflight_desktop(parser: argparse.ArgumentParser, check_fn: Callable[[], None] | None = None) -> None:
    if (reason := desktop_preflight_error(check_fn)) is not None:
        parser.error(f"desktop preflight failed: {reason}")


def resolve_derived_data(output_root: Path, override: Path | None) -> Path:
    return override.resolve() if override is not None else output_root.resolve().parent / "ui-derived-data"


def go_build_env() -> dict[str, str]:
    return dict(os.environ, GOTOOLCHAIN=os.environ.get("GOTOOLCHAIN", "go1.27.4"), GOPROXY=os.environ.get("GOPROXY", "https://goproxy.cn,direct"), CGO_ENABLED="0")


def build_local_go_cli(output: Path, *, repo_root: Path = REPO_ROOT) -> Path:
    cli_path = output / "bin" / ("inferyard.exe" if sys.platform == "win32" else "inferyard")
    cli_path.parent.mkdir(parents=True, exist_ok=True)
    subprocess.run(["go", "build", "-o", str(cli_path), "./cmd/inferyard"], cwd=repo_root, env=go_build_env(), check=True)
    return cli_path.resolve()


def build_local_inferyardd(output: Path, *, studio_dir: Path = STUDIO_DIR) -> Path:
    daemon_path = output / "bin" / ("inferyardd.exe" if sys.platform == "win32" else "inferyardd")
    daemon_path.parent.mkdir(parents=True, exist_ok=True)
    subprocess.run(["go", "build", "-o", str(daemon_path), "./cmd/inferyardd"], cwd=studio_dir, env=go_build_env(), check=True)
    return daemon_path.resolve()


def resolve_cli_path(explicit: Path | None, output: Path, *, repo_root: Path = REPO_ROOT) -> Path:
    if explicit is not None:
        cli = explicit.expanduser().resolve()
        if not cli.is_file():
            raise FileNotFoundError(f"CLI executable is missing: {cli}")
        return cli
    return build_local_go_cli(output, repo_root=repo_root)


def studio_settings_path(user_home: Path) -> Path:
    if sys.platform == "darwin":
        return user_home / "Library/Application Support/InferYard Studio/settings.json"
    if sys.platform == "win32":
        base = Path(v) if (v := os.environ.get("APPDATA", "").strip()) else user_home / "AppData/Roaming"
        return base / "InferYard Studio/settings.json"
    base = Path(v) if (v := os.environ.get("XDG_CONFIG_HOME", "").strip()) else user_home / ".config"
    return base / "InferYard Studio/settings.json"


def load_json_dict(path: Path) -> dict[str, JsonData]:
    try:
        doc = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError):
        return {}
    return doc if isinstance(doc, dict) else {}


def write_json(path: Path, payload: JsonData, *, mode: int | None = None) -> Path:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(payload, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    if mode is not None:
        path.chmod(mode)
    return path


STUDIO_RELEASE_BUILD_TAGS = "release,mygo_noinspector"


def build_local_studio_app(studio_dir: Path, output: Path, *, bundle_id: str = "local.inferyard.studio-polystrata-ui") -> Path:
    app = output / "app/InferYard Studio.app"
    macos_dir = app / "Contents/MacOS"
    macos_dir.mkdir(parents=True, exist_ok=True)
    subprocess.run(
        ["go", "build", "-tags", STUDIO_RELEASE_BUILD_TAGS, "-o", str(macos_dir / "InferYard Studio"), "."],
        cwd=studio_dir, env=go_build_env(), check=True,
    )
    (app / "Contents/Info.plist").write_bytes(plistlib.dumps({
        "CFBundleDevelopmentRegion": "en", "CFBundleDisplayName": "InferYard Studio", "CFBundleExecutable": "InferYard Studio",
        "CFBundleIdentifier": bundle_id, "CFBundleInfoDictionaryVersion": "6.0", "CFBundleLocalizations": ["en", "zh-Hans"],
        "CFBundleName": "InferYard Studio", "CFBundlePackageType": "APPL", "CFBundleShortVersionString": "0.0.0-local",
        "CFBundleVersion": "1", "LSMinimumSystemVersion": "14.0", "NSHighResolutionCapable": True, "NSPrincipalClass": "NSApplication",
    }))
    return app


def bootstrap_cli_workspace(output: Path, cli: Path) -> tuple[Path, Path]:
    host_dir = (output / "host").resolve()
    host_dir.mkdir(parents=True, exist_ok=True)
    workspace = output / "workspace"
    subprocess.run([str(cli), "init", "--out", str(workspace)], env=dict(os.environ, INFERYARD_HOST_LOCK_DIR=str(host_dir)), check=True)
    return workspace, host_dir


def write_studio_settings(
    home: Path, workspace: Path, *, keep_services_on_quit: bool | None = None, engine_installations: list[str] | None = None
) -> Path:
    settings_dir = home / "Library/Application Support/InferYard Studio"
    settings_dir.mkdir(parents=True, exist_ok=True)
    settings_dir.chmod(0o700)
    settings: dict[str, JsonData] = {"workspace_root": str(workspace)}
    if keep_services_on_quit is not None:
        settings["keep_services_on_quit"] = keep_services_on_quit
    if engine_installations is not None:
        settings["engine_installations"] = list(engine_installations)
    return write_json(settings_dir / "settings.json", settings, mode=0o600)


def _matching_pids(needle: str) -> list[int]:
    proc = subprocess.run(["ps", "-ax", "-o", "pid=,ppid=,command="], capture_output=True, text=True, check=False)
    rows: list[tuple[int, str]] = []
    ppid_by_pid: dict[int, int] = {}
    for line in proc.stdout.splitlines():
        parts = line.strip().split(None, 2)
        if len(parts) == 3 and parts[0].isdigit() and parts[1].isdigit():
            pid, ppid = int(parts[0]), int(parts[1])
            ppid_by_pid[pid] = ppid
            rows.append((pid, parts[2]))
    excluded: set[int] = set()
    cur = os.getpid()
    while cur > 1 and cur not in excluded:
        excluded.add(cur)
        nxt = ppid_by_pid.get(cur)
        if nxt is None or nxt <= 1:
            break
        cur = nxt
    return [pid for pid, cmd in rows if pid not in excluded and needle in cmd]


def terminate_workspace_processes(workspace: Path, *, force_after: float = 0.0) -> None:
    needle = str(workspace)
    for pid in _matching_pids(needle):
        try:
            os.kill(pid, signal.SIGTERM)
        except (ProcessLookupError, PermissionError):
            pass
    if force_after > 0:
        deadline = time.monotonic() + force_after
        while time.monotonic() < deadline and _matching_pids(needle):
            time.sleep(0.1)
        for pid in _matching_pids(needle):
            try:
                os.kill(pid, signal.SIGKILL)
            except (ProcessLookupError, PermissionError):
                pass


def dump_log_tails(paths: Sequence[Path], *, max_lines: int = 80) -> None:
    for log_path in paths:
        if log_path.is_file():
            tail = log_path.read_text(encoding="utf-8", errors="replace").splitlines()[-max_lines:]
            print(f"=== {log_path.name} (tail) ===\n" + "\n".join(tail), flush=True)


def add_real_ui_args(
    parser: argparse.ArgumentParser, default_output_root: Path, *,
    allow_test_without_building: bool = False, allow_build_only: bool = False,
    out_dir_alias: bool = False, default_timeout: int | None = None, include_cli: bool = True,
) -> None:
    parser.add_argument("--app", type=Path, default=None, help="prebuilt InferYard Studio.app")
    if include_cli:
        parser.add_argument("--cli", type=Path, default=None, help="inferyard CLI executable")
    if out_dir_alias:
        parser.add_argument("--out-dir", "--output-root", dest="out_dir", type=Path, default=default_output_root)
    else:
        parser.add_argument("--output-root", type=Path, default=default_output_root)
    parser.add_argument("--derived-data", type=Path, default=None)
    if default_timeout is not None:
        parser.add_argument("--timeout", type=int, default=default_timeout)
    if allow_build_only:
        mode = parser.add_mutually_exclusive_group()
        mode.add_argument("--build-only", action="store_true", help="run xcodebuild build-for-testing")
        mode.add_argument("--test-without-building", action="store_true", help="skip xcodebuild build step")
    elif allow_test_without_building:
        parser.add_argument("--test-without-building", action="store_true", help="skip xcodebuild build step")
    parser.add_argument("--keep-workspace", action="store_true")


class _CheckRunner(Protocol):
    def __call__(self, cmd: list[str], *, check: bool = False) -> CommandResult: ...


def run_build_only(derived_data: Path, *, label: str = "UI e2e", runner: _CheckRunner = subprocess.run) -> int:
    print(f"{label} build-for-testing derived data: {derived_data}", flush=True)
    started = time.perf_counter()
    rc = int(runner(xcode_command(derived_data, action="build-for-testing"), check=False).returncode)
    print(f"{label} build-for-testing {'passed' if rc == 0 else 'failed'}: {time.perf_counter() - started:.1f}s", flush=True)
    return rc


def prepare_real_ui_session(
    parser: argparse.ArgumentParser, args: argparse.Namespace, *, darwin_error: str,
    bundle_id_prefix: str | None = None, precheck: Callable[[], None] | None = None,
) -> tuple[Path, Path, Path, Path]:
    if sys.platform != "darwin":
        parser.error(darwin_error)
    explicit_cli = args.cli.expanduser().resolve() if args.cli is not None else None
    if explicit_cli is not None and not explicit_cli.is_file():
        parser.error(f"CLI executable is missing: {explicit_cli}")
    if precheck is not None:
        precheck()
    preflight_desktop(parser)
    args.output_root.mkdir(parents=True, exist_ok=True)
    output = Path(tempfile.mkdtemp(prefix="run-", dir=args.output_root.resolve()))
    derived_data = resolve_derived_data(args.output_root, args.derived_data)
    derived_data.mkdir(parents=True, exist_ok=True)
    cli = resolve_cli_path(explicit_cli, output)
    bid = f"{bundle_id_prefix}.{output.name}" if bundle_id_prefix else "local.inferyard.studio-polystrata-ui"
    app = args.app.expanduser().resolve() if args.app else build_local_studio_app(STUDIO_DIR, output, bundle_id=bid)
    if not app.is_dir():
        parser.error(f"Studio .app bundle is missing: {app}")
    return cli, output, derived_data, app


def xcode_command(
    derived_data: Path, *, action: str = "test", output: Path | None = None, only_testing: str | None = None, timeout: int = 600
) -> list[str]:
    cmd = ["xcodebuild", action, "-project", str(UI_DIR / "PreviewUI.xcodeproj"), "-scheme", "PreviewUI", "-destination", "platform=macOS", "-derivedDataPath", str(derived_data)]
    if action != "build-for-testing":
        assert output is not None
        cmd.extend(["-resultBundlePath", str(output / "Results.xcresult"), "-parallel-testing-enabled", "NO"])
        if only_testing:
            cmd.append(f"-only-testing:{only_testing}")
        cmd.extend(["-test-timeouts-enabled", "YES", "-default-test-execution-time-allowance", str(timeout), "-maximum-test-execution-time-allowance", str(timeout)])
    return cmd


def execute_xcode_suite(
    command: list[str], env: dict[str, str], output: Path, *, suite: str, label: str,
    pass_marker: str | None = None, test_name: str = "", tail_lines: int = 200,
    extra_manifest: Mapping[str, JsonData] | None = None, runner: CommandRunner = subprocess.run,
    workspace_for_report: Path | None = None, post_check: Callable[[int, str], tuple[int, Mapping[str, JsonData]]] | None = None,
    on_failure: Callable[[str], None] | None = None, elapsed_label: str = "build and test",
) -> int:
    log = output / "xcodebuild.log"
    with temporary_ascii_keyboard_layout(), log.open("w", encoding="utf-8") as stream:
        started = time.perf_counter()
        result = runner(command, stdout=stream, stderr=subprocess.STDOUT, check=False, env=env)
        elapsed = time.perf_counter() - started
    log_text = log.read_text(encoding="utf-8", errors="replace")
    exit_code = int(result.returncode)
    if pass_marker and exit_code == 0 and pass_marker not in log_text:
        exit_code = 65
        print(f"{test_name or suite} did not report a passing result", flush=True)
    manifest: dict[str, JsonData] = {"suite": suite, "elapsed_seconds": elapsed, **(extra_manifest or {})}
    if post_check is not None:
        exit_code, extra = post_check(exit_code, log_text)
        manifest.update(extra)
    if workspace_for_report is not None:
        copied = ""
        if exit_code == 0:
            reports = sorted(workspace_for_report.glob("reports/*/studio.json"))
            if not reports or load_json_dict(reports[-1]).get("schema_version") != 3:
                exit_code = 66
                print(f"{test_name or suite} missing valid schema_version=3 studio.json report", flush=True)
            else:
                shutil.copyfile(reports[-1], output / "studio.json")
                copied = str(output / "studio.json")
        manifest["report"] = copied
    manifest["exit_code"] = exit_code
    write_json(output / "run.json", manifest)
    print(f"{label} {'passed' if exit_code == 0 else 'failed'}; {elapsed_label}: {elapsed:.1f}s", flush=True)
    if exit_code:
        if on_failure is not None:
            on_failure(log_text)
        lines = log_text.splitlines()
        print("\n".join([*(ln for ln in lines[:-tail_lines] if ": error:" in ln), *lines[-tail_lines:]]))
    return exit_code


def snapshot_dir_state(root: Path) -> dict[str, str]:
    snap: dict[str, str] = {}
    for dirpath, dirnames, filenames in os.walk(root, followlinks=False):
        cur, rel_dir = Path(dirpath), Path(dirpath).relative_to(root)
        kept: list[str] = []
        for name in sorted(dirnames):
            child, rel = cur / name, str(rel_dir / name) if rel_dir != Path(".") else name
            if child.is_symlink():
                snap[rel] = f"sym:{os.readlink(child)}"
            elif name == ".venv":
                snap[rel] = "dir:.venv"
            else:
                snap[rel] = "dir"; kept.append(name)
        dirnames[:] = kept
        for name in sorted(filenames):
            child, rel = cur / name, str(rel_dir / name) if rel_dir != Path(".") else name
            snap[rel] = f"sym:{os.readlink(child)}" if child.is_symlink() else f"file:{(st := child.lstat()).st_size}:{st.st_mtime_ns}"
    return snap


def verify_dir_unchanged(label: str, root: Path, expected: dict[str, str]) -> None:
    if snapshot_dir_state(root) != expected:
        raise RuntimeError(f"{label} was mutated during E2E: {root}")


def snapshot_host_inferyard(host_home: Path | None = None) -> tuple[Path, dict[str, str] | None]:
    host_dir = ((host_home if host_home is not None else Path.home()).resolve()) / ".inferyard"
    return host_dir, (snapshot_dir_state(host_dir) if host_dir.is_dir() else None)


def verify_host_inferyard_unchanged(host_dir: Path | None, snapshot: dict[str, str] | None, *, forbid_creation: bool = False) -> None:
    if host_dir is None:
        return
    if snapshot is not None:
        verify_dir_unchanged("host ~/.inferyard", host_dir, snapshot)
    elif forbid_creation and host_dir.exists():
        raise RuntimeError(f"host ~/.inferyard was created during E2E: {host_dir}")


def clone_tree_cow(src: Path, dst: Path) -> None:
    dst.parent.mkdir(parents=True, exist_ok=True)
    if sys.platform == "darwin" and subprocess.run(["/bin/cp", "-cR", str(src), str(dst)], capture_output=True, check=False).returncode == 0:
        return
    if sys.platform != "win32" and shutil.which("cp"):
        subprocess.run(["cp", "-R", str(src), str(dst)], check=True)
        return
    shutil.copytree(src, dst, symlinks=True) if src.is_dir() else shutil.copy2(src, dst)


def rewrite_prefixes(path: Path, replacements: list[tuple[str, str]]) -> None:
    raw = updated = path.read_text(encoding="utf-8")
    for old, new in replacements:
        if old and old != new:
            updated = updated.replace(old, new)
    if updated != raw:
        path.write_text(updated, encoding="utf-8")


def run_stage_cli(description: str, stage_fn: Callable[[Path, Path | None], StageResult]) -> int:
    p = argparse.ArgumentParser(description=description)
    for flag in ("--verify", "--workspace", "--home", "--snapshot-out"):
        p.add_argument(flag, type=Path, default=None)
    args = p.parse_args()
    if args.verify is not None:
        doc = json.loads(args.verify.read_text(encoding="utf-8"))
        for e in doc.get("dirs", []):
            verify_dir_unchanged(e["label"], Path(e["path"]), e["state"])
        for e in doc.get("files", []):
            fp = Path(e["path"])
            if not fp.is_file() or (st := fp.stat()).st_size != e["size"] or st.st_mtime_ns != e["mtime_ns"]:
                raise AssertionError(f"{e['label']} mutated or missing at {fp}")
        return 0
    assert args.workspace is not None
    payload, dirs, files = stage_fn(args.workspace, args.home)
    if args.snapshot_out is not None:
        write_json(args.snapshot_out, {
            "dirs": [{"label": lbl, "path": str(pt), "state": sn} for lbl, pt, sn in dirs],
            "files": [{"label": lbl, "path": str(pt), "size": sz, "mtime_ns": mt} for lbl, pt, sz, mt in files],
        })
    print(json.dumps(payload))
    return 0


def main(argv: list[str] | None = None) -> int:
    p = argparse.ArgumentParser(description="Shared macOS native UI runner helpers.")
    p.add_argument("--check-desktop", action="store_true")
    args = p.parse_args(argv)
    if not args.check_desktop:
        p.error("specify --check-desktop")
    if (reason := desktop_preflight_error(require_non_interactive_desktop)) is not None:
        print(reason, file=sys.stderr)
        return DESKTOP_UNAVAILABLE_EXIT_CODE
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
