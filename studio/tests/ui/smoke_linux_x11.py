"""Zero-dependency Linux X11/XTEST click and Hyprland display helpers for AT-SPI smoke."""

from __future__ import annotations

import ctypes
import json
import os
import shutil
import subprocess
import sys
import time
from collections import deque
from collections.abc import Callable, Mapping, Sequence
from dataclasses import dataclass
from typing import Protocol


class AtspiComponentNode(Protocol):
    def get_name(self) -> str | None: ...
    def get_role_name(self) -> str | None: ...

_X11_IS_VIEWABLE_MIN_DIM = 200
_MAX_X11_WINDOWS = 4096
_XA_CARDINAL = 6


@dataclass(frozen=True)
class Rect:
    x: int
    y: int
    width: int
    height: int

    @property
    def valid(self) -> bool:
        return self.width > 0 and self.height > 0

    @property
    def center(self) -> tuple[int, int]:
        return self.x + self.width // 2, self.y + self.height // 2


def _run_cmd(cmd: Sequence[str], *, timeout: float = 3.0) -> subprocess.CompletedProcess[str]:
    return subprocess.run(list(cmd), capture_output=True, text=True, timeout=timeout, check=False)


def check_hyprland_monitors_awake(
    env: Mapping[str, str] | None = None,
    *,
    runner: Callable[[Sequence[str]], subprocess.CompletedProcess[str]] | None = None,
    which: Callable[[str], str | None] = shutil.which,
) -> tuple[bool, str]:
    source = os.environ if env is None else env
    if not source.get("HYPRLAND_INSTANCE_SIGNATURE", "").strip() or which("hyprctl") is None:
        return True, ""
    try:
        proc = _run_cmd(["hyprctl", "monitors", "-j"]) if runner is None else runner(["hyprctl", "monitors", "-j"])
    except (OSError, subprocess.SubprocessError):
        return True, ""
    if proc.returncode != 0 or not proc.stdout.strip():
        return True, ""
    try:
        monitors = json.loads(proc.stdout)
    except json.JSONDecodeError:
        return True, ""
    if not isinstance(monitors, list) or not monitors:
        return True, ""
    statuses = [m.get("dpmsStatus") for m in monitors if isinstance(m, dict) and "dpmsStatus" in m]
    if statuses and all(status is False for status in statuses):
        return False, "All Hyprland displays are asleep (DPMS off); wake a display to run native Linux UI smoke"
    return True, ""


def _find_hyprland_window_origin(
    pid: int,
    env: Mapping[str, str],
    *,
    frame_width: int | None = None,
    runner: Callable[[Sequence[str]], subprocess.CompletedProcess[str]] | None = None,
    which: Callable[[str], str | None] = shutil.which,
) -> tuple[int, int] | None:
    if not env.get("HYPRLAND_INSTANCE_SIGNATURE", "").strip() or which("hyprctl") is None:
        return None
    try:
        proc = _run_cmd(["hyprctl", "clients", "-j"]) if runner is None else runner(["hyprctl", "clients", "-j"])
    except (OSError, subprocess.SubprocessError):
        return None
    if proc.returncode != 0 or not proc.stdout.strip():
        return None
    try:
        clients = json.loads(proc.stdout)
    except json.JSONDecodeError:
        return None
    if not isinstance(clients, list):
        return None
    for client in clients:
        if not isinstance(client, dict) or client.get("pid") != pid:
            continue
        if client.get("mapped") is False:
            continue
        at = client.get("at")
        if isinstance(at, list) and len(at) == 2 and all(isinstance(v, (int, float)) for v in at):
            scale = 1.0
            size = client.get("size")
            if (
                frame_width and frame_width > 0
                and isinstance(size, list) and len(size) == 2
                and isinstance(size[0], (int, float)) and size[0] > 0
            ):
                ratio = frame_width / float(size[0])
                if 1.05 <= ratio <= 4.0:
                    scale = ratio
            return int(round(at[0] * scale)), int(round(at[1] * scale))
    return None


def atspi_error_types() -> tuple[type[BaseException], ...]:
    base: list[type[BaseException]] = [RuntimeError, OSError, ValueError, TypeError, AttributeError]
    glib = sys.modules.get("gi.repository.GLib")
    gerror = getattr(glib, "GError", None)
    if isinstance(gerror, type) and issubclass(gerror, BaseException):
        base.append(gerror)
    return tuple(base)


def _load_x11_libs() -> tuple[ctypes.CDLL, ctypes.CDLL] | None:
    try:
        x11 = ctypes.CDLL("libX11.so.6")
        xtst = ctypes.CDLL("libXtst.so.6")
    except OSError:
        return None
    x11.XOpenDisplay.argtypes = [ctypes.c_char_p]
    x11.XOpenDisplay.restype = ctypes.c_void_p
    x11.XCloseDisplay.argtypes = [ctypes.c_void_p]
    x11.XCloseDisplay.restype = ctypes.c_int
    x11.XDefaultRootWindow.argtypes = [ctypes.c_void_p]
    x11.XDefaultRootWindow.restype = ctypes.c_ulong
    x11.XInternAtom.argtypes = [ctypes.c_void_p, ctypes.c_char_p, ctypes.c_int]
    x11.XInternAtom.restype = ctypes.c_ulong
    x11.XQueryTree.argtypes = [
        ctypes.c_void_p, ctypes.c_ulong, ctypes.POINTER(ctypes.c_ulong),
        ctypes.POINTER(ctypes.c_ulong), ctypes.POINTER(ctypes.POINTER(ctypes.c_ulong)),
        ctypes.POINTER(ctypes.c_uint),
    ]
    x11.XQueryTree.restype = ctypes.c_int
    x11.XGetWindowProperty.argtypes = [
        ctypes.c_void_p, ctypes.c_ulong, ctypes.c_ulong, ctypes.c_long, ctypes.c_long,
        ctypes.c_int, ctypes.c_ulong, ctypes.POINTER(ctypes.c_ulong), ctypes.POINTER(ctypes.c_int),
        ctypes.POINTER(ctypes.c_ulong), ctypes.POINTER(ctypes.c_ulong),
        ctypes.POINTER(ctypes.c_void_p),
    ]
    x11.XGetWindowProperty.restype = ctypes.c_int
    x11.XGetGeometry.argtypes = [
        ctypes.c_void_p, ctypes.c_ulong, ctypes.POINTER(ctypes.c_ulong),
        ctypes.POINTER(ctypes.c_int), ctypes.POINTER(ctypes.c_int),
        ctypes.POINTER(ctypes.c_uint), ctypes.POINTER(ctypes.c_uint),
        ctypes.POINTER(ctypes.c_uint), ctypes.POINTER(ctypes.c_uint),
    ]
    x11.XGetGeometry.restype = ctypes.c_int
    x11.XTranslateCoordinates.argtypes = [
        ctypes.c_void_p, ctypes.c_ulong, ctypes.c_ulong, ctypes.c_int, ctypes.c_int,
        ctypes.POINTER(ctypes.c_int), ctypes.POINTER(ctypes.c_int), ctypes.POINTER(ctypes.c_ulong),
    ]
    x11.XTranslateCoordinates.restype = ctypes.c_int
    x11.XFree.argtypes = [ctypes.c_void_p]
    x11.XFree.restype = ctypes.c_int
    x11.XFlush.argtypes = [ctypes.c_void_p]
    x11.XFlush.restype = ctypes.c_int
    x11.XSync.argtypes = [ctypes.c_void_p, ctypes.c_int]
    x11.XSync.restype = ctypes.c_int
    xtst.XTestFakeMotionEvent.argtypes = [ctypes.c_void_p, ctypes.c_int, ctypes.c_int, ctypes.c_int, ctypes.c_ulong]
    xtst.XTestFakeMotionEvent.restype = ctypes.c_int
    xtst.XTestFakeButtonEvent.argtypes = [ctypes.c_void_p, ctypes.c_uint, ctypes.c_int, ctypes.c_ulong]
    xtst.XTestFakeButtonEvent.restype = ctypes.c_int
    return x11, xtst


def _read_x11_window_pid(x11: ctypes.CDLL, dpy: ctypes.c_void_p, win: int, pid_atom: int) -> int | None:
    actual_type, actual_fmt = ctypes.c_ulong(), ctypes.c_int()
    nitems, bytes_after, prop = ctypes.c_ulong(), ctypes.c_ulong(), ctypes.c_void_p()
    rc = x11.XGetWindowProperty(
        dpy, win, pid_atom, 0, 1, 0, _XA_CARDINAL,
        ctypes.byref(actual_type), ctypes.byref(actual_fmt),
        ctypes.byref(nitems), ctypes.byref(bytes_after), ctypes.byref(prop),
    )
    if rc != 0 or not prop.value:
        return None
    try:
        if nitems.value >= 1 and actual_fmt.value == 32:
            return int(ctypes.cast(prop, ctypes.POINTER(ctypes.c_ulong)).contents.value)
        return None
    finally:
        x11.XFree(prop)


def _find_x11_window_origin(
    pid: int, frame_width: int | None, env: Mapping[str, str]
) -> tuple[int, int] | None:
    display = env.get("DISPLAY", "").strip()
    if not display:
        return None
    libs = _load_x11_libs()
    if libs is None:
        return None
    x11, _ = libs
    dpy = x11.XOpenDisplay(display.encode("utf-8"))
    if not dpy:
        return None
    try:
        root = int(x11.XDefaultRootWindow(dpy))
        pid_atom = int(x11.XInternAtom(dpy, b"_NET_WM_PID", 0))
        if not pid_atom:
            return None
        queue: deque[int] = deque([root])
        visited = 0
        best_area, best_win, best_w = -1, 0, 0
        while queue and visited < _MAX_X11_WINDOWS:
            win = queue.popleft()
            visited += 1
            if win != root and _read_x11_window_pid(x11, dpy, win, pid_atom) == pid:
                r_ret, x_ret, y_ret = ctypes.c_ulong(), ctypes.c_int(), ctypes.c_int()
                w_ret, h_ret, bw_ret, d_ret = ctypes.c_uint(), ctypes.c_uint(), ctypes.c_uint(), ctypes.c_uint()
                if x11.XGetGeometry(
                    dpy, win, ctypes.byref(r_ret), ctypes.byref(x_ret), ctypes.byref(y_ret),
                    ctypes.byref(w_ret), ctypes.byref(h_ret), ctypes.byref(bw_ret), ctypes.byref(d_ret),
                ):
                    area = int(w_ret.value) * int(h_ret.value)
                    bonus = 10_000_000 if (w_ret.value >= _X11_IS_VIEWABLE_MIN_DIM and h_ret.value >= _X11_IS_VIEWABLE_MIN_DIM) else 0
                    if area + bonus > best_area and area > 0:
                        best_area, best_win, best_w = area + bonus, win, int(w_ret.value)
            q_root, q_parent = ctypes.c_ulong(), ctypes.c_ulong()
            children = ctypes.POINTER(ctypes.c_ulong)()
            nchildren = ctypes.c_uint()
            if x11.XQueryTree(
                dpy, win, ctypes.byref(q_root), ctypes.byref(q_parent),
                ctypes.byref(children), ctypes.byref(nchildren),
            ):
                try:
                    for idx in range(int(nchildren.value)):
                        if visited + len(queue) >= _MAX_X11_WINDOWS:
                            break
                        queue.append(int(children[idx]))
                finally:
                    if children:
                        x11.XFree(children)
        if not best_win:
            return None
        rx, ry, child = ctypes.c_int(), ctypes.c_int(), ctypes.c_ulong()
        if not x11.XTranslateCoordinates(
            dpy, best_win, root, 0, 0, ctypes.byref(rx), ctypes.byref(ry), ctypes.byref(child)
        ):
            return None
        return int(rx.value), int(ry.value)
    finally:
        x11.XCloseDisplay(dpy)


def find_window_origin(
    pid: int,
    *,
    frame_width: int | None = None,
    env: Mapping[str, str] | None = None,
    runner: Callable[[Sequence[str]], subprocess.CompletedProcess[str]] | None = None,
    which: Callable[[str], str | None] = shutil.which,
) -> tuple[int, int] | None:
    source = os.environ if env is None else env
    origin = _find_x11_window_origin(pid, frame_width, source)
    if origin is not None:
        return origin
    return _find_hyprland_window_origin(
        pid, source, frame_width=frame_width, runner=runner, which=which
    )


def get_atspi_window_extents(node: AtspiComponentNode) -> Rect | None:
    try:
        atspi_mod = sys.modules.get("gi.repository.Atspi")
        coord_type = atspi_mod.CoordType.WINDOW if atspi_mod is not None and hasattr(atspi_mod, "CoordType") else 1
        get_comp = getattr(node, "get_component_iface", None)
        comp = get_comp() if callable(get_comp) else node
        if comp is not None:
            get_ext = getattr(comp, "get_extents", None)
            if callable(get_ext):
                r = get_ext(coord_type)
                if r is not None:
                    rect = Rect(int(r.x), int(r.y), int(r.width), int(r.height))
                    return rect if rect.valid else None
        if atspi_mod is not None:
            comp_cls = getattr(atspi_mod, "Component", None)
            if comp_cls is not None:
                r = comp_cls.get_extents(node, coord_type)
                if r is not None:
                    rect = Rect(int(r.x), int(r.y), int(r.width), int(r.height))
                    return rect if rect.valid else None
    except atspi_error_types():
        return None
    return None


def click_x11_screen_point(x: int, y: int, *, env: Mapping[str, str] | None = None) -> bool:
    source = os.environ if env is None else env
    display = source.get("DISPLAY", "").strip()
    if not display:
        return False
    libs = _load_x11_libs()
    if libs is None:
        return False
    x11, xtst = libs
    dpy = x11.XOpenDisplay(display.encode("utf-8"))
    if not dpy:
        return False
    try:
        ok_move = bool(xtst.XTestFakeMotionEvent(dpy, 0, int(x), int(y), 0))
        x11.XFlush(dpy)
        ok_down = bool(xtst.XTestFakeButtonEvent(dpy, 1, 1, 0))
        x11.XFlush(dpy)
        ok_up = bool(xtst.XTestFakeButtonEvent(dpy, 1, 0, 0))
        x11.XFlush(dpy)
        x11.XSync(dpy, 0)
        return ok_move and ok_down and ok_up
    finally:
        x11.XCloseDisplay(dpy)


def wait_stable_window_rect(node: AtspiComponentNode, timeout: float = 0.6) -> Rect | None:
    deadline = time.monotonic() + timeout
    prev = get_atspi_window_extents(node)
    while prev is not None and time.monotonic() < deadline:
        time.sleep(0.05)
        cur = get_atspi_window_extents(node)
        if cur is None:
            return prev
        if (
            abs(cur.x - prev.x) <= 1 and abs(cur.y - prev.y) <= 1
            and abs(cur.width - prev.width) <= 1 and abs(cur.height - prev.height) <= 1
        ):
            return cur
        prev = cur
    return prev


def try_atspi_action(node: AtspiComponentNode) -> bool:
    try:
        get_action = getattr(node, "get_action_iface", None)
        action_target = get_action() if callable(get_action) else node
        if action_target is not None:
            get_n = getattr(action_target, "get_n_actions", None)
            do_act = getattr(action_target, "do_action", None)
            if callable(do_act):
                if callable(get_n) and int(get_n()) <= 0:
                    return False
                result = do_act(0)
                return bool(result) if isinstance(result, bool) else True
        atspi_mod = sys.modules.get("gi.repository.Atspi")
        if atspi_mod is not None:
            action_cls = getattr(atspi_mod, "Action", None)
            if action_cls is not None and int(action_cls.get_n_actions(node)) > 0:
                return bool(action_cls.do_action(node, 0))
    except atspi_error_types():
        return False
    return False


def try_atspi_selection(parent: AtspiComponentNode | None, child_index: int) -> bool:
    if parent is None or child_index < 0:
        return False
    try:
        get_sel = getattr(parent, "get_selection_iface", None)
        sel_target = get_sel() if callable(get_sel) else parent
        if sel_target is not None:
            select_fn = getattr(sel_target, "select_child", None)
            if callable(select_fn):
                result = select_fn(child_index)
                return bool(result) if isinstance(result, bool) else True
        atspi_mod = sys.modules.get("gi.repository.Atspi")
        if atspi_mod is not None:
            sel_cls = getattr(atspi_mod, "Selection", None)
            if sel_cls is not None:
                return bool(sel_cls.select_child(parent, child_index))
    except atspi_error_types():
        return False
    return False


def click_atspi_component(
    node: AtspiComponentNode,
    *,
    target_pid: int,
    frame_width: int | None = None,
    env: Mapping[str, str] | None = None,
) -> bool:
    if target_pid <= 0:
        return False
    rect = wait_stable_window_rect(node)
    if rect is None or not rect.valid:
        return False
    origin = find_window_origin(target_pid, frame_width=frame_width, env=env)
    if origin is None:
        return False
    cx, cy = rect.center
    return click_x11_screen_point(origin[0] + cx, origin[1] + cy, env=env)
