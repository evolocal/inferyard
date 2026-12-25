"""Pure-Python unit tests for cross-OS native Studio release smoke runners."""

from __future__ import annotations

import contextlib
import io
import json
import signal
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
import smoke_windows_uia


@dataclass
class _AtspiNode:
    name: str | None = ""
    description: str | None = ""
    role_name: str | None = "panel"
    pid: int = 0
    children: list[_AtspiNode] = field(default_factory=list)

    def get_name(self) -> str | None: return self.name
    def get_description(self) -> str | None: return self.description
    def get_child_count(self) -> int: return len(self.children)
    def get_child_at_index(self, i: int) -> _AtspiNode | None: return self.children[i] if 0 <= i < len(self.children) else None
    def get_process_id(self) -> int: return self.pid
    def get_role_name(self) -> str | None: return self.role_name


class _FakePopen:
    def __init__(self, cmd: Sequence[str], *, env: Mapping[str, str] | None = None, pid: int = 4242, on_launch: Callable[[], None] | None = None) -> None:
        self.command, self.env, self.pid, self.returncode, self.signals = list(cmd), dict(env or {}), pid, None, list[int]()
        if on_launch:
            on_launch()

    def poll(self) -> int | None: return self.returncode
    def send_signal(self, sig: int) -> None: self.signals.append(sig); self.returncode = 0
    def terminate(self) -> None: self.returncode = 0
    def kill(self) -> None: self.returncode = -9
    def wait(self, timeout: float | None = None) -> int: del timeout; self.returncode = 0 if self.returncode is None else self.returncode; return self.returncode


class TestSmokeCrossOS(unittest.TestCase):
    def test_smoke_common_binary_env_i18n_and_host_snapshot(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self.assertFalse(smoke_common.verify_release_binary(root / "missing").ok)
            binary = root / "inferyard-studio"
            binary.write_bytes(b"bin")

            def make_runner(help_out: str = "Usage\n", debug_rc: int = 2) -> smoke_common.SubprocessRunner:
                def _run(cmd: Sequence[str], /, **_: str | int | float | bool | None) -> subprocess.CompletedProcess[str]:
                    return subprocess.CompletedProcess(list(cmd), 0 if "--help" in cmd else debug_rc, stdout=help_out if "--help" in cmd else "", stderr="")
                return _run

            self.assertTrue(smoke_common.verify_release_binary(binary, runner=make_runner()).ok)
            self.assertFalse(smoke_common.verify_release_binary(binary, runner=make_runner(debug_rc=0)).ok)
            self.assertFalse(smoke_common.verify_release_binary(binary, runner=make_runner(help_out="--debug-ui")).ok)

            win = smoke_common.build_isolated_env(root / "win", locale="en", target_platform="win32", base_env={})
            self.assertEqual((win.env["INFERYARD_SUPABASE_URL"], win.env["MYGO_LOCALE"]), ("off", "en"))
            self.assertEqual(win.settings_path, win.home / "AppData/Roaming/InferYard Studio/settings.json")
            lin = smoke_common.build_isolated_env(root / "lin", target_platform="linux", base_env={}, extra_env={"GTK_A11Y": "atspi"})
            self.assertEqual((lin.env["MYGO_LOCALE"], lin.env["GTK_A11Y"]), ("zh-Hans", "atspi"))

            self.assertEqual(smoke_common.find_leaked_i18n_keys(["InferYard Studio", "总览", "settings.json", "https://a/nav.benchmarks", "model.gguf"]), ())
            self.assertEqual(
                smoke_common.find_leaked_i18n_keys(["nav.benchmarks", "common.state.done", "app.title.dev", "client.action.launch"]),
                ("nav.benchmarks", "common.state.done", "app.title.dev", "client.action.launch"),
            )
            locale_prefixes = {
                key.split(".", 1)[0]
                for path in (smoke_common.STUDIO_DIR / "internal" / "l10n" / "locales").glob("*/*.json")
                for key in json.loads(path.read_text(encoding="utf-8"))
            }
            self.assertEqual(smoke_common.I18N_KEY_PREFIXES, frozenset(locale_prefixes))

            hh = root / "hh"
            hh.mkdir()
            snap_abs = smoke_common.capture_host_inferyard_snapshot(hh)
            self.assertTrue(smoke_common.verify_host_inferyard_unchanged(snap_abs)[0])
            (hh / ".inferyard").mkdir()
            self.assertFalse(smoke_common.verify_host_inferyard_unchanged(snap_abs)[0])
            sentinel = hh / ".inferyard/s.json"
            sentinel.write_text("1", encoding="utf-8")
            snap_pres = smoke_common.capture_host_inferyard_snapshot(hh)
            sentinel.write_text("22", encoding="utf-8")
            self.assertFalse(smoke_common.verify_host_inferyard_unchanged(snap_pres)[0])
            rp = smoke_common.write_run_report(root / "out", smoke_common.SmokeRunReport(suite="u", platform="linux", status="passed", exit_code=0, binary="/b", locale="zh-Hans", elapsed_seconds=1.2345))
            self.assertEqual(json.loads(rp.read_text(encoding="utf-8"))["elapsed_seconds"], 1.234)

    def test_windows_uia_guards_and_scenarios(self) -> None:
        with contextlib.redirect_stderr(io.StringIO()):
            self.assertEqual(smoke_windows_uia.main(["--check-desktop"], platform_name="darwin"), smoke_common.EXIT_SKIPPED_OFFLINE)
        locked = smoke_windows_uia.parse_desktop_check_output(json.dumps({"interactive": True, "desktop_unlocked": False, "uia_available": False, "reason": "locked"}), "", 0)
        self.assertFalse(locked.available)
        self.assertEqual(smoke_windows_uia.parse_leftover_pids('{"pids": [9, 3, 9]}'), (3, 9))

        for label, payload, mutate, want_rc, want_leaked in (
            ("pass", {"found": True, "window_title": "InferYard Studio", "nodes": ["InferYard Studio", "总览"], "control_count": 4, "closed": True, "error": ""}, False, smoke_common.EXIT_PASS, []),
            ("empty", {"found": True, "window_title": "InferYard Studio", "nodes": [], "control_count": 0, "closed": True, "error": ""}, False, smoke_common.EXIT_FAIL, []),
            ("leaked", {"found": True, "window_title": "InferYard Studio", "nodes": ["nav.benchmarks"], "control_count": 2, "closed": True, "error": ""}, False, smoke_common.EXIT_FAIL, ["nav.benchmarks"]),
            ("mutated", {"found": True, "window_title": "InferYard Studio", "nodes": ["总览"], "control_count": 2, "closed": True, "error": ""}, True, smoke_common.EXIT_FAIL, []),
        ):
            with self.subTest(case=label), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                b, out, hh = root / "s.exe", root / "out", root / "hh"
                b.write_bytes(b"x"); (hh / ".inferyard").mkdir(parents=True)
                sent = hh / ".inferyard/c.json"
                sent.write_text("{}", encoding="utf-8")

                def fpopen(cmd: Sequence[str], *, env: Mapping[str, str] | None = None, stdout: BinaryIO | int | None = None, stderr: int | None = None, m: bool = mutate, s: Path = sent) -> _FakePopen:
                    del stdout, stderr
                    return _FakePopen(cmd, env=env, pid=5150, on_launch=(lambda: s.write_text("{1}", encoding="utf-8")) if m else None)

                def frun(cmd: Sequence[str], *, p: dict[str, str | int | bool | list[str]] = payload, **_: str | int | float | bool | None) -> subprocess.CompletedProcess[str]:
                    return subprocess.CompletedProcess(list(cmd), 0, stdout='{"pids": []}' if "Win32_Process" in " ".join(map(str, cmd)) else json.dumps(p), stderr="")

                with (
                    patch.object(smoke_windows_uia, "resolve_powershell", return_value="powershell.exe"),
                    patch.object(smoke_windows_uia, "check_windows_desktop", return_value=smoke_windows_uia.WindowsDesktopCheck(True)),
                    patch.object(smoke_common, "verify_release_binary", return_value=smoke_common.ReleaseBinaryCheck(True, 0, 2)),
                    patch.object(smoke_windows_uia.subprocess, "Popen", side_effect=fpopen),
                    patch.object(smoke_windows_uia.subprocess, "run", side_effect=frun),
                    contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()),
                ):
                    rc = smoke_windows_uia.main(["--binary", str(b), "--out-dir", str(out), "--timeout", "10"], platform_name="win32", host_home=hh)
                doc = json.loads((out / "run.json").read_text(encoding="utf-8"))
                self.assertEqual((rc, doc["leaked_i18n_keys"], doc["host_inferyard_unchanged"]), (want_rc, want_leaked, not mutate))

    def test_linux_atspi_guards_extraction_and_scenarios(self) -> None:
        with contextlib.redirect_stderr(io.StringIO()):
            self.assertEqual(smoke_linux_atspi.main(["--check-desktop"], platform_name="darwin"), smoke_common.EXIT_SKIPPED_OFFLINE)
            self.assertEqual(smoke_linux_atspi.main(["--check-desktop"], platform_name="linux", env_override={}), smoke_common.EXIT_SKIPPED_BUSY)

        def mk_desktop(pid: int, items: Sequence[str]) -> _AtspiNode:
            win = _AtspiNode("InferYard Studio", "Main", "frame", children=[_AtspiNode(name=i, role_name="push button") for i in items])
            return _AtspiNode("desktop", "", "desktop frame", children=[_AtspiNode("inferyard-studio", "", "application", pid=pid, children=[win])])

        tree = smoke_linux_atspi.extract_atspi_tree(mk_desktop(31337, ["总览", "测评"]), 31337)
        self.assertTrue(tree.found and "测评" in tree.texts)
        with tempfile.TemporaryDirectory() as tmp:
            rd = Path(tmp).resolve()
            ps_out = (
                f"   50     1 bash -c 'python3 smoke_linux_atspi.py --out-dir {rd}'\n"
                f"  100    50 python3 smoke_linux_atspi.py --out-dir {rd}\n"
                f"31337   100 /opt/studio\n"
                f"31338 31337 {rd}/d\n"
            )
            self.assertEqual(
                smoke_linux_atspi.parse_ps_leftovers(ps_out, 31337, rd, self_pid=100),
                (31337, 31338),
            )

        for label, items, has_atspi, want_rc, want_mode, want_leaked in (
            ("pass", ["总览", "测评"], True, smoke_common.EXIT_PASS, "atspi", []),
            ("leaked", ["common.state.done"], True, smoke_common.EXIT_FAIL, "atspi", ["common.state.done"]),
            ("no_atspi", [], False, smoke_common.EXIT_SKIPPED_OFFLINE, "degraded_no_atspi", []),
        ):
            with self.subTest(case=label), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                b, out, hh = root / "inferyard-studio", root / "out", root / "hh"
                b.write_bytes(b"x"); hh.mkdir()
                launched: list[_FakePopen] = []

                def fpopen(cmd: Sequence[str], *, env: Mapping[str, str] | None = None, stdout: BinaryIO | int | None = None, stderr: int | None = None, log: list[_FakePopen] = launched) -> _FakePopen:
                    del stdout, stderr
                    p = _FakePopen(cmd, env=env, pid=6262)
                    log.append(p)
                    return p

                desk = mk_desktop(6262, items) if has_atspi else None
                with (
                    patch.object(smoke_common, "verify_release_binary", return_value=smoke_common.ReleaseBinaryCheck(True, 0, 2)),
                    patch.object(smoke_linux_atspi.subprocess, "Popen", side_effect=fpopen),
                    patch.object(smoke_linux_atspi, "_query_leftovers", return_value=()),
                    contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()),
                ):
                    rc = smoke_linux_atspi.main(["--binary", str(b), "--out-dir", str(out), "--timeout", "0.6"], platform_name="linux", host_home=hh, env_override={"WAYLAND_DISPLAY": "wayland-0"}, desktop_loader=lambda d=desk, ok=has_atspi: (d, "") if ok else (None, "no gi"))
                doc = json.loads((out / "run.json").read_text(encoding="utf-8"))
                self.assertEqual((rc, doc["accessibility_mode"], doc["leaked_i18n_keys"]), (want_rc, want_mode, want_leaked))
                self.assertIn(signal.SIGTERM, launched[0].signals)


if __name__ == "__main__":
    unittest.main()
