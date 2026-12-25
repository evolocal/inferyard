"""Minimal native Linux GTK4/AT-SPI Studio release smoke runner."""

from __future__ import annotations

import importlib
import os
import signal
import subprocess
import sys
import time
from collections import deque
from collections.abc import Callable, Mapping, Sequence
from dataclasses import dataclass
from pathlib import Path
from typing import Protocol

from smoke_common import (
    DEFAULT_WINDOW_TITLE, EXIT_PASS, EXIT_SKIPPED_BUSY, EXIT_SKIPPED_OFFLINE,
    build_isolated_env, build_smoke_arg_parser, capture_host_inferyard_snapshot,
    dedupe_nonempty_texts, finalize_tree_report, prepare_binary_or_dry_run,
    wait_for_graceful_exit, write_skip_report,
)

SUITE_NAME, DEFAULT_OUT_DIR = "linux-atspi-smoke", Path("build/linux-atspi-smoke")
MAX_ATSPI_NODES, MAX_ATSPI_DEPTH = 512, 24
WINDOW_ROLES = frozenset({"frame", "window", "dialog", "application"})


class AtspiNode(Protocol):
    def get_name(self) -> str | None: ...
    def get_description(self) -> str | None: ...
    def get_child_count(self) -> int: ...
    def get_child_at_index(self, index: int) -> AtspiNode | None: ...
    def get_process_id(self) -> int: ...
    def get_role_name(self) -> str | None: ...


@dataclass(frozen=True)
class LinuxDesktopCheck:
    has_display: bool
    display_backend: str
    atspi_available: bool
    reason: str = ""


@dataclass(frozen=True)
class AtspiTreeSnapshot:
    found: bool
    window_title: str
    texts: tuple[str, ...]
    node_count: int


def detect_display_backend(env: Mapping[str, str] | None = None) -> tuple[str, str]:
    source = os.environ if env is None else env
    if source.get("WAYLAND_DISPLAY", "").strip():
        return "wayland", ""
    if source.get("DISPLAY", "").strip():
        return "x11", ""
    return "", (
        "No Linux display server found (neither WAYLAND_DISPLAY nor DISPLAY is set). "
        "Run inside an active Wayland/X11 session or under 'xvfb-run -a'."
    )


def load_atspi_desktop() -> tuple[AtspiNode | None, str]:
    try:
        importlib.import_module("gi").require_version("Atspi", "2.0")
        desktop: AtspiNode | None = importlib.import_module("gi.repository.Atspi").get_desktop(0)
    except (ImportError, ValueError, RuntimeError, OSError, AttributeError) as exc:
        return None, f"AT-SPI Python bindings (gi.repository.Atspi / gir1.2-atspi-2.0) unavailable: {exc}"
    return (desktop, "") if desktop is not None else (None, "Atspi.get_desktop(0) returned None")


def check_linux_desktop(
    env: Mapping[str, str] | None = None,
    *, desktop_loader: Callable[[], tuple[AtspiNode | None, str]] = load_atspi_desktop,
) -> LinuxDesktopCheck:
    backend, disp_err = detect_display_backend(env)
    if not backend:
        return LinuxDesktopCheck(False, "", False, disp_err)
    desktop, atspi_err = desktop_loader()
    return LinuxDesktopCheck(True, backend, desktop is not None, "" if desktop is not None else atspi_err)


def _safe_str(fn: Callable[[], str | None]) -> str:
    try:
        return val.strip() if isinstance(val := fn(), str) else ""
    except (RuntimeError, OSError, ValueError):
        return ""


def _safe_int(fn: Callable[[], int], default: int = -1) -> int:
    try:
        return int(fn())
    except (RuntimeError, OSError, ValueError):
        return default


def _find_matching_app(desktop: AtspiNode, target_pid: int, expected_title: str) -> AtspiNode | None:
    fallback, needle = None, expected_title.lower()
    for idx in range(max(_safe_int(desktop.get_child_count, 0), 0)):
        if (app := desktop.get_child_at_index(idx)) is None:
            continue
        if (pid := _safe_int(app.get_process_id, -1)) == target_pid:
            return app
        if fallback is None and pid <= 0:
            names = [_safe_str(app.get_name)] + [
                _safe_str(w.get_name) for i in range(max(_safe_int(app.get_child_count, 0), 0))
                if (w := app.get_child_at_index(i)) is not None
            ]
            if any(needle in name.lower() for name in names):
                fallback = app
    return fallback


def extract_atspi_tree(
    desktop: AtspiNode, target_pid: int, *, expected_title: str = DEFAULT_WINDOW_TITLE,
    max_nodes: int = MAX_ATSPI_NODES, max_depth: int = MAX_ATSPI_DEPTH,
) -> AtspiTreeSnapshot:
    app = _find_matching_app(desktop, target_pid, expected_title)
    if app is None:
        return AtspiTreeSnapshot(False, "", (), 0)
    queue: deque[tuple[AtspiNode, int]] = deque([(app, 0)])
    texts: list[str] = []
    visited, window_title, fallback_title, needle = 0, "", _safe_str(app.get_name), expected_title.lower()
    while queue and visited < max_nodes:
        node, depth = queue.popleft()
        visited += 1
        name, desc, role = _safe_str(node.get_name), _safe_str(node.get_description), _safe_str(node.get_role_name).lower()
        if name:
            texts.append(name)
            if role in WINDOW_ROLES and needle in name.lower():
                window_title = name
            elif not fallback_title and role in ("frame", "window"):
                fallback_title = name
        if desc:
            texts.append(desc)
        if depth < max_depth:
            for idx in range(max(_safe_int(node.get_child_count, 0), 0)):
                if visited + len(queue) >= max_nodes:
                    break
                if (child := node.get_child_at_index(idx)) is not None:
                    queue.append((child, depth + 1))
    return AtspiTreeSnapshot(True, window_title or fallback_title, dedupe_nonempty_texts(texts), visited)


def _ancestor_pids(start_pid: int, ppid_by_pid: Mapping[int, int]) -> set[int]:
    ancestors: set[int] = set()
    cur = start_pid
    while cur > 1 and cur not in ancestors:
        ancestors.add(cur)
        nxt = ppid_by_pid.get(cur)
        if nxt is None or nxt <= 1:
            break
        cur = nxt
    return ancestors


def parse_ps_leftovers(
    stdout: str, target_pid: int, run_dir: Path, *, self_pid: int | None = None
) -> tuple[int, ...]:
    needle, own_pid = str(run_dir.resolve()), os.getpid() if self_pid is None else self_pid
    rows: list[tuple[int, str]] = []
    ppid_by_pid: dict[int, int] = {}
    for line in stdout.splitlines():
        parts = line.strip().split(None, 2)
        if len(parts) == 3 and parts[0].isdigit() and parts[1].isdigit():
            pid, ppid, args = int(parts[0]), int(parts[1]), parts[2]
            ppid_by_pid[pid] = ppid
            rows.append((pid, args))
    excluded = _ancestor_pids(own_pid, ppid_by_pid)
    found = {
        pid for pid, args in rows
        if pid not in excluded and (pid == target_pid or needle in args)
    }
    return tuple(sorted(found))


def _query_leftovers(target_pid: int, run_dir: Path) -> tuple[int, ...]:
    proc = subprocess.run(["ps", "-eo", "pid=,ppid=,args="], capture_output=True, text=True, check=False)
    return parse_ps_leftovers(proc.stdout, target_pid, run_dir) if proc.returncode == 0 else ()


def _poll_atspi_ready(proc: subprocess.Popen[bytes], desktop: AtspiNode, timeout: float) -> tuple[AtspiTreeSnapshot, str]:
    deadline, latest = time.monotonic() + timeout, AtspiTreeSnapshot(False, "", (), 0)
    while time.monotonic() < deadline:
        if proc.poll() is not None:
            return latest, f"Studio process exited early with code {proc.returncode}"
        latest = extract_atspi_tree(desktop, proc.pid)
        if latest.found and latest.texts and DEFAULT_WINDOW_TITLE.lower() in latest.window_title.lower():
            if len(latest.texts) > 1 or latest.node_count > 2:
                return latest, ""
        time.sleep(0.25)
    return latest, "" if latest.found else "Timed out waiting for Studio GTK4 window in AT-SPI desktop tree"


def main(
    argv: Sequence[str] | None = None, *, platform_name: str | None = None,
    host_home: Path | None = None, env_override: Mapping[str, str] | None = None,
    desktop_loader: Callable[[], tuple[AtspiNode | None, str]] = load_atspi_desktop,
) -> int:
    parser = build_smoke_arg_parser(__doc__ or "Linux GTK4/AT-SPI Studio smoke runner.", DEFAULT_OUT_DIR)
    args = parser.parse_args(list(argv) if argv is not None else None)
    plat = sys.platform if platform_name is None else platform_name
    if not plat.startswith("linux"):
        print(f"Linux GTK4/AT-SPI smoke requires linux; current platform is {plat}", file=sys.stderr)
        return EXIT_SKIPPED_OFFLINE
    if args.timeout <= 0:
        parser.error("--timeout must be positive")
    started, desktop_status = time.perf_counter(), check_linux_desktop(env_override, desktop_loader=desktop_loader)
    if args.check_desktop:
        if not desktop_status.has_display or not desktop_status.atspi_available:
            print(desktop_status.reason, file=sys.stderr)
            return EXIT_SKIPPED_BUSY if not desktop_status.has_display else EXIT_SKIPPED_OFFLINE
        print(f"Linux display={desktop_status.display_backend} AT-SPI ready", flush=True)
        return EXIT_PASS
    out_dir = args.out_dir.expanduser().resolve()
    out_dir.mkdir(parents=True, exist_ok=True)
    if not desktop_status.has_display:
        return write_skip_report(
            SUITE_NAME, plat, out_dir, binary=args.binary, locale=args.locale, started=started,
            exit_code=EXIT_SKIPPED_BUSY, accessibility_mode="atspi", reason=desktop_status.reason,
        )
    isolated = build_isolated_env(
        out_dir, locale=args.locale, target_platform="linux", base_env=env_override,
        extra_env={"GTK_A11Y": "atspi", "NO_AT_BRIDGE": "0"},
    )
    binary, early_rc = prepare_binary_or_dry_run(
        SUITE_NAME, plat, args, out_dir, started, target_platform="linux",
        accessibility_mode="atspi" if desktop_status.atspi_available else "degraded_no_atspi",
        dry_run_detail=f"display={desktop_status.display_backend}",
    )
    if early_rc is not None or binary is None:
        return EXIT_PASS if early_rc is None else early_rc

    desktop, atspi_reason = desktop_loader()
    host_snapshot, errors, leftovers = capture_host_inferyard_snapshot(host_home), [], ()
    tree, proc = AtspiTreeSnapshot(False, "", (), 0), None
    try:
        with (out_dir / "studio.log").open("wb") as log_fh:
            proc = subprocess.Popen([str(binary)], env=isolated.env, stdout=log_fh, stderr=subprocess.STDOUT)
            if desktop is not None:
                tree, poll_err = _poll_atspi_ready(proc, desktop, args.timeout)
                if poll_err:
                    errors.append(poll_err)
            else:
                settle = time.monotonic() + max(0.5, min(3.0, args.timeout))
                while time.monotonic() < settle and proc.poll() is None:
                    time.sleep(0.2)
                if proc.poll() is not None:
                    errors.append(f"Studio GTK4 process exited early with code {proc.returncode}")
            if proc.poll() is None:
                proc.send_signal(signal.SIGTERM)
                errors.extend(wait_for_graceful_exit(proc, min(15.0, max(5.0, args.timeout / 2.0)), "SIGTERM"))
        leftovers = _query_leftovers(proc.pid, out_dir)
        if leftovers:
            errors.append(f"Leftover Studio/daemon processes after SIGTERM: {leftovers}")
    finally:
        if proc is not None and proc.poll() is None:
            proc.kill()
            proc.wait(timeout=5.0)
        for pid in leftovers:
            try:
                os.kill(pid, signal.SIGTERM)
            except (ProcessLookupError, PermissionError, OSError):
                continue
    return finalize_tree_report(
        SUITE_NAME, plat, out_dir, binary=binary, locale=args.locale, started=started,
        window_title=tree.window_title, texts=tree.texts, control_count=tree.node_count,
        tree_found=tree.found, host_snapshot=host_snapshot, leftovers=leftovers,
        accessibility_mode="atspi" if desktop is not None else "degraded_no_atspi", errors=errors,
        degraded_reason="" if desktop is not None else f"GTK4 process stayed alive and exited cleanly, but {atspi_reason}",
    )


if __name__ == "__main__":
    raise SystemExit(main())
