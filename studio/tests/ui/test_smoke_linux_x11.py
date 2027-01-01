"""Unit tests for Linux X11/XTEST fallback, Hyprland DPMS checks, and narrow sidebar drawer."""

from __future__ import annotations

import contextlib
import io
import json
import subprocess
import tempfile
import unittest
from collections.abc import Callable, Mapping, Sequence
from dataclasses import dataclass, field
from pathlib import Path
from typing import BinaryIO
from unittest.mock import patch

import smoke_common
import smoke_linux_atspi
import smoke_linux_x11


@dataclass
class _RectObj:
    x: int
    y: int
    width: int
    height: int


@dataclass
class _ComponentOnlyNode:
    name: str | None = ""
    description: str | None = ""
    role_name: str | None = "panel"
    pid: int = 0
    rect: _RectObj | None = None
    children: list[_ComponentOnlyNode] = field(default_factory=list)

    def get_name(self) -> str | None: return self.name
    def get_description(self) -> str | None: return self.description
    def get_child_count(self) -> int: return len(self.children)
    def get_child_at_index(self, i: int) -> _ComponentOnlyNode | None: return self.children[i] if 0 <= i < len(self.children) else None
    def get_process_id(self) -> int: return self.pid
    def get_role_name(self) -> str | None: return self.role_name
    def get_n_actions(self) -> int: return 0
    def get_extents(self, _: int) -> _RectObj | None: return self.rect


class _NarrowComponentDesktop:
    """Mock MyGo GTK4 AT-SPI desktop without Action/Selection in narrow drawer mode."""

    def __init__(self, pid: int, locale: str = "zh-Hans", *, origin: tuple[int, int] = (12, 38)) -> None:
        self.pid = pid
        self.origin = origin
        self.plan = smoke_common.smoke_navigation_plan(locale)
        self.toggle_label = smoke_linux_atspi.SIDEBAR_TOGGLE_LABELS[self.plan.locale]
        self.current_page = self.plan.landing_page_id
        self.drawer_open = False
        self.click_hits: list[tuple[int, int]] = []
        self._click_targets: list[tuple[smoke_linux_x11.Rect, Callable[[], None]]] = []
        self._page_markers: dict[str, tuple[str, ...]] = {
            self.plan.landing_page_id: self.plan.required_landing_controls,
            **{step.page_id: step.expected_markers for step in self.plan.steps},
        }
        self._settings_tabs = [step for step in self.plan.steps if step.is_tab]

    def click_screen(self, x: int, y: int) -> bool:
        self.click_hits.append((x, y))
        lx, ly = x - self.origin[0], y - self.origin[1]
        for rect, handler in self._click_targets:
            if rect.x <= lx <= rect.x + rect.width and rect.y <= ly <= rect.y + rect.height:
                handler()
                return True
        return False

    def _toggle_drawer(self) -> None:
        self.drawer_open = not self.drawer_open

    def _select_nav(self, page_id: str) -> None:
        self.current_page = page_id
        self.drawer_open = False

    def _select_tab(self, page_id: str) -> None:
        self.current_page = page_id

    def _build_window(self) -> _ComponentOnlyNode:
        self._click_targets = []
        toggle_rect = _RectObj(16, 16, 28, 28)
        self._click_targets.append((smoke_linux_x11.Rect(16, 16, 28, 28), self._toggle_drawer))
        children: list[_ComponentOnlyNode] = [
            _ComponentOnlyNode(self.toggle_label, "", "push button", rect=toggle_rect),
            _ComponentOnlyNode(self.plan.required_landing_controls[0], "", "label", rect=_RectObj(60, 18, 60, 20)),
        ]
        if self.drawer_open:
            step_by_trigger = {s.trigger_label: s.page_id for s in self.plan.steps if not s.is_tab}
            nav_nodes: list[_ComponentOnlyNode] = []
            for idx, label in enumerate(self.plan.required_landing_controls):
                target = step_by_trigger.get(label, self.plan.landing_page_id)
                y = 80 + idx * 44
                nav_nodes.append(_ComponentOnlyNode(label, "", "push button", rect=_RectObj(16, y, 208, 36)))
                self._click_targets.append((
                    smoke_linux_x11.Rect(16, y, 208, 36),
                    lambda p=target: self._select_nav(p),
                ))
            children.append(_ComponentOnlyNode("Sidebar", "", "panel", children=nav_nodes))

        body_nodes: list[_ComponentOnlyNode] = []
        if self.current_page == "settings" or self.current_page.startswith("settings:"):
            tab_nodes: list[_ComponentOnlyNode] = []
            for idx, tab in enumerate(self._settings_tabs):
                x = 40 + idx * 120
                tab_nodes.append(_ComponentOnlyNode(tab.trigger_label, "", "page tab", rect=_RectObj(x, 120, 100, 30)))
                self._click_targets.append((
                    smoke_linux_x11.Rect(x, 120, 100, 30),
                    lambda p=tab.page_id: self._select_tab(p),
                ))
            body_nodes.append(_ComponentOnlyNode("Settings Tabs", "", "page tab list", children=tab_nodes))
            active_tab = "settings:general" if self.current_page == "settings" else self.current_page
            for marker in self._page_markers.get(active_tab, ()):
                body_nodes.append(_ComponentOnlyNode(marker, "", "label"))
        elif self.current_page != self.plan.landing_page_id:
            for marker in self._page_markers.get(self.current_page, ()):
                body_nodes.append(_ComponentOnlyNode(marker, "", "label"))
        children.append(_ComponentOnlyNode("Content", "", "panel", children=body_nodes))
        return _ComponentOnlyNode("InferYard Studio", "Main", "frame", rect=_RectObj(0, 0, 749, 814), children=children)

    def get_name(self) -> str | None: return "desktop"
    def get_description(self) -> str | None: return ""
    def get_child_count(self) -> int: return 1
    def get_child_at_index(self, i: int) -> _ComponentOnlyNode | None:
        return _ComponentOnlyNode("inferyard-studio", "", "application", pid=self.pid, children=[self._build_window()]) if i == 0 else None
    def get_process_id(self) -> int: return 0
    def get_role_name(self) -> str | None: return "desktop frame"


class _FakePopen:
    def __init__(self, cmd: Sequence[str], *, env: Mapping[str, str] | None = None, pid: int = 7373) -> None:
        self.command, self.env, self.pid, self.returncode = list(cmd), dict(env or {}), pid, None

    def poll(self) -> int | None: return self.returncode
    def send_signal(self, _: int) -> None: self.returncode = 0
    def terminate(self) -> None: self.returncode = 0
    def kill(self) -> None: self.returncode = -9
    def wait(self, **_: float | None) -> int: self.returncode = 0 if self.returncode is None else self.returncode; return self.returncode


class TestSmokeLinuxX11(unittest.TestCase):
    def test_hyprland_dpms_sleep_and_origin_normalization(self) -> None:
        def dpms_off(_: Sequence[str]) -> subprocess.CompletedProcess[str]:
            return subprocess.CompletedProcess(["hyprctl"], 0, stdout=json.dumps([{"name": "eDP-1", "dpmsStatus": False}]), stderr="")

        def dpms_on(_: Sequence[str]) -> subprocess.CompletedProcess[str]:
            return subprocess.CompletedProcess(["hyprctl"], 0, stdout=json.dumps([{"name": "eDP-1", "dpmsStatus": True}]), stderr="")

        env = {"HYPRLAND_INSTANCE_SIGNATURE": "sig-1", "WAYLAND_DISPLAY": "wayland-1"}
        awake, reason = smoke_linux_x11.check_hyprland_monitors_awake(env, runner=dpms_off, which=lambda _: "/usr/bin/hyprctl")
        self.assertFalse(awake)
        self.assertIn("DPMS off", reason)
        self.assertEqual(
            smoke_linux_x11.check_hyprland_monitors_awake(env, runner=dpms_on, which=lambda _: "/usr/bin/hyprctl"),
            (True, ""),
        )
        with patch.object(smoke_linux_atspi, "check_hyprland_monitors_awake", return_value=(False, "DPMS off")), contextlib.redirect_stderr(io.StringIO()):
            self.assertEqual(
                smoke_linux_atspi.main(["--check-desktop"], platform_name="linux", env_override=env),
                smoke_common.EXIT_SKIPPED_BUSY,
            )

        def clients_runner(_: Sequence[str]) -> subprocess.CompletedProcess[str]:
            payload = [{"pid": 999, "mapped": True, "at": [775, 38], "size": [749, 814]}]
            return subprocess.CompletedProcess(["hyprctl"], 0, stdout=json.dumps(payload), stderr="")

        with patch.object(smoke_linux_x11, "_find_x11_window_origin", return_value=(969, 47)):
            self.assertEqual(
                smoke_linux_x11.find_window_origin(999, frame_width=936, env=env, runner=clients_runner, which=lambda _: "/usr/bin/hyprctl"),
                (969, 47),
            )
        with patch.object(smoke_linux_x11, "_find_x11_window_origin", return_value=None):
            self.assertEqual(
                smoke_linux_x11.find_window_origin(999, frame_width=936, env=env, runner=clients_runner, which=lambda _: "/usr/bin/hyprctl"),
                (968, 47),
            )
            self.assertEqual(
                smoke_linux_x11.find_window_origin(999, frame_width=749, env=env, runner=clients_runner, which=lambda _: "/usr/bin/hyprctl"),
                (775, 38),
            )

    def test_component_only_narrow_drawer_navigation_and_gdk_backend(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            binary, out, hh = root / "inferyard-studio", root / "out", root / "hh"
            binary.write_bytes(b"bin")
            hh.mkdir()
            desk = _NarrowComponentDesktop(7373, "zh-Hans", origin=(12, 38))
            launched: list[_FakePopen] = []

            def fpopen(cmd: Sequence[str], *, env: Mapping[str, str] | None = None, **_: BinaryIO | int | None) -> _FakePopen:
                proc = _FakePopen(cmd, env=env, pid=7373)
                launched.append(proc)
                return proc

            with (
                patch.object(smoke_common, "verify_release_binary", return_value=smoke_common.ReleaseBinaryCheck(True, 0, 2)),
                patch.object(smoke_linux_atspi.subprocess, "Popen", side_effect=fpopen),
                patch.object(smoke_linux_atspi, "_query_leftovers", return_value=()),
                patch.object(smoke_linux_atspi, "check_hyprland_monitors_awake", return_value=(True, "")),
                patch.object(smoke_linux_x11, "find_window_origin", return_value=(12, 38)),
                patch.object(smoke_linux_x11, "click_x11_screen_point", side_effect=lambda x, y, **_: desk.click_screen(x, y)),
                contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()),
            ):
                rc = smoke_linux_atspi.main(
                    ["--binary", str(binary), "--out-dir", str(out), "--locale", "zh-Hans", "--timeout", "3.0"],
                    platform_name="linux", host_home=hh,
                    env_override={"WAYLAND_DISPLAY": "wayland-1", "DISPLAY": ":0", "GDK_BACKEND": "wayland,x11,*", "ATSPI_DBUS_IMPLEMENTATION": "dbus-broker"},
                    desktop_loader=lambda: (desk, ""),
                )
            doc = json.loads((out / "run.json").read_text(encoding="utf-8"))
            self.assertEqual(rc, smoke_common.EXIT_PASS, doc.get("reason", ""))
            self.assertEqual(len(doc["pages_visited"]), 9)
            self.assertEqual(launched[0].env.get("GDK_BACKEND"), "x11")
            self.assertEqual(launched[0].env.get("ATSPI_DBUS_IMPLEMENTATION"), "dbus-daemon")
            self.assertGreaterEqual(len(desk.click_hits), 10)


if __name__ == "__main__":
    unittest.main()
