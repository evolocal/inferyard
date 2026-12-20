"""Pure-Python unit tests for cross-OS native Studio release smoke runners (no GUI needed)."""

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
from typing import BinaryIO, TypedDict
from unittest.mock import patch

import smoke_common
import smoke_linux_atspi
import smoke_windows_uia


class _UiaPayload(TypedDict):
    found: bool
    window_title: str
    nodes: list[str]
    control_count: int
    closed: bool
    error: str


@dataclass
class _FakeAtspiNode:
    name: str | None = ""
    description: str | None = ""
    role_name: str | None = "panel"
    pid: int = 0
    children: list[_FakeAtspiNode] = field(default_factory=list)

    def get_name(self) -> str | None: return self.name
    def get_description(self) -> str | None: return self.description
    def get_child_count(self) -> int: return len(self.children)
    def get_child_at_index(self, index: int) -> _FakeAtspiNode | None:
        return self.children[index] if 0 <= index < len(self.children) else None
    def get_process_id(self) -> int: return self.pid
    def get_role_name(self) -> str | None: return self.role_name


class _FakePopen:
    def __init__(
        self, command: Sequence[str], *, env: Mapping[str, str] | None = None,
        pid: int = 4242, exit_code: int = 0, on_launch: Callable[[], None] | None = None,
    ) -> None:
        self.command, self.env, self.pid = list(command), dict(env or {}), pid
        self.returncode: int | None = None
        self._final_rc, self.signals, self.killed = exit_code, [], False
        if on_launch is not None:
            on_launch()

    def poll(self) -> int | None: return self.returncode

    def send_signal(self, sig: int) -> None:
        self.signals.append(sig)
        self.returncode = self._final_rc

    def terminate(self) -> None: self.returncode = self._final_rc

    def kill(self) -> None:
        self.killed, self.returncode = True, -9

    def wait(self, timeout: float | None = None) -> int:
        del timeout
        if self.returncode is None:
            self.returncode = self._final_rc
        return self.returncode


def _make_fake_binary(root: Path, name: str = "inferyard-studio") -> Path:
    binary = root / name
    binary.write_bytes(b"fake-release-binary")
    return binary


def _release_runner(
    *, help_rc: int = 0, help_out: str = "Usage: inferyard-studio\n", debug_rc: int = 2
) -> smoke_common.SubprocessRunner:
    def _run(
        command: Sequence[str], /, *, capture_output: bool = False, text: bool = False,
        timeout: float | None = None, env: Mapping[str, str] | None = None,
        cwd: Path | None = None, check: bool = False,
    ) -> subprocess.CompletedProcess[str]:
        del capture_output, text, timeout, env, cwd, check
        if "--help" in command:
            return subprocess.CompletedProcess(list(command), help_rc, stdout=help_out, stderr="")
        if "--debug-ui" in command:
            return subprocess.CompletedProcess(list(command), debug_rc, stdout="", stderr="unknown flag")
        return subprocess.CompletedProcess(list(command), 1, stdout="", stderr="unexpected")

    return _run


class TestSmokeCommon(unittest.TestCase):
    def test_verify_release_binary_accepts_release_and_rejects_dev_or_missing(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            missing = smoke_common.verify_release_binary(root / "absent")
            self.assertFalse(missing.ok)
            self.assertIn("not found", missing.error)

            binary = _make_fake_binary(root)
            ok = smoke_common.verify_release_binary(binary, runner=_release_runner())
            self.assertTrue(ok.ok)
            self.assertEqual((ok.help_returncode, ok.debug_ui_returncode), (0, 2))

            dev_bin = smoke_common.verify_release_binary(binary, runner=_release_runner(debug_rc=0))
            self.assertFalse(dev_bin.ok)
            self.assertEqual(dev_bin.debug_ui_returncode, 0)
            self.assertIn("release,mygo_noinspector", dev_bin.error)

            bad_help = smoke_common.verify_release_binary(
                binary, runner=_release_runner(help_out="Usage: --debug-ui")
            )
            self.assertFalse(bad_help.ok)
            self.assertIn("--debug-ui", bad_help.error)

    def test_build_isolated_env_sets_platform_isolation_vars_and_settings(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            win = smoke_common.build_isolated_env(
                root / "win-run", locale="en", target_platform="win32", base_env={}
            )
            self.assertEqual(win.env["INFERYARD_SUPABASE_URL"], "off")
            self.assertEqual(win.env["INFERYARD_CATALOG_URL"], "off")
            self.assertEqual(win.env["INFERYARD_APP_UPDATE_URL"], smoke_common.DISABLE_UPDATE_URL)
            self.assertEqual(win.env["MYGO_LOCALE"], "en")
            for key in (
                "HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA",
                "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME",
                "INFERYARD_HOST_LOCK_DIR", "INFERYARD_NODE_STATE_DIR",
            ):
                val = Path(win.env[key])
                self.assertTrue(val.is_dir(), key)
                self.assertTrue(val.is_relative_to((root / "win-run").resolve()), key)
            self.assertEqual(
                win.settings_path, win.home / "AppData/Roaming/InferYard Studio/settings.json"
            )
            win_cfg = json.loads(win.settings_path.read_text(encoding="utf-8"))
            self.assertEqual(win_cfg["workspace_root"], str(win.workspace))
            self.assertFalse(win_cfg["keep_services_on_quit"])

            lin = smoke_common.build_isolated_env(
                root / "linux-run", target_platform="linux", base_env={},
                extra_env={"GTK_A11Y": "atspi", "NO_AT_BRIDGE": "0"},
            )
            self.assertEqual(lin.env["MYGO_LOCALE"], "zh-Hans")
            self.assertEqual((lin.env["GTK_A11Y"], lin.env["NO_AT_BRIDGE"]), ("atspi", "0"))
            self.assertEqual(lin.settings_path, lin.home / ".config/InferYard Studio/settings.json")

    def test_leaked_i18n_detector_catches_real_keys_and_ignores_benign_strings(self) -> None:
        benign = [
            "InferYard Studio", "总览", "测评", "v0.0.67", "127.0.0.1:11434", "llama.cpp",
            "studio.json", "settings.json", "models.json", "/tmp/run/settings.json",
            r"C:\Users\demo\models.json", "https://app.inferyard.com/nav.benchmarks",
            "SmolLM2-135M-Instruct-Q4_K_M.gguf",
        ]
        self.assertEqual(smoke_common.find_leaked_i18n_keys(benign), ())
        leaked = smoke_common.find_leaked_i18n_keys([
            "Sidebar: nav.benchmarks", "Status (common.state.done)",
            "app.title.dev", "services.card.action.log", "settings.language.en",
        ])
        self.assertEqual(
            leaked,
            ("nav.benchmarks", "common.state.done", "app.title.dev", "services.card.action.log", "settings.language.en"),
        )

    def test_host_inferyard_snapshot_detects_creation_and_mutation_and_writes_run_json(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            home = root / "host-home"
            home.mkdir()
            snap_absent = smoke_common.capture_host_inferyard_snapshot(home)
            self.assertTrue(smoke_common.verify_host_inferyard_unchanged(snap_absent)[0])
            (home / ".inferyard").mkdir()
            ok_created, msg_created = smoke_common.verify_host_inferyard_unchanged(snap_absent)
            self.assertFalse(ok_created)
            self.assertIn("created", msg_created)

            sentinel = home / ".inferyard/state.json"
            sentinel.write_text('{"ok": true}\n', encoding="utf-8")
            snap_present = smoke_common.capture_host_inferyard_snapshot(home)
            self.assertTrue(smoke_common.verify_host_inferyard_unchanged(snap_present)[0])
            sentinel.write_text('{"ok": false, "mutated": 1}\n', encoding="utf-8")
            ok_mut, msg_mut = smoke_common.verify_host_inferyard_unchanged(snap_present)
            self.assertFalse(ok_mut)
            self.assertIn("mutated", msg_mut)

            report_path = smoke_common.write_run_report(
                root / "out",
                smoke_common.SmokeRunReport(
                    suite="unit-smoke", platform="linux", status="passed",
                    exit_code=smoke_common.EXIT_PASS, binary="/bin/studio", locale="zh-Hans",
                    elapsed_seconds=1.2345, window_title="InferYard Studio",
                    accessible_node_count=12, sample_nodes=("InferYard Studio", "总览"),
                ),
            )
            doc = json.loads(report_path.read_text(encoding="utf-8"))
            self.assertEqual(doc["suite"], "unit-smoke")
            self.assertEqual(doc["elapsed_seconds"], 1.234)
            self.assertEqual(doc["sample_nodes"], ["InferYard Studio", "总览"])
            self.assertTrue(doc["host_inferyard_unchanged"])


class TestWindowsUiaSmoke(unittest.TestCase):
    def test_platform_guard_and_desktop_check_parsers(self) -> None:
        stderr = io.StringIO()
        with contextlib.redirect_stderr(stderr):
            rc = smoke_windows_uia.main(["--check-desktop"], platform_name="darwin")
        self.assertEqual(rc, smoke_common.EXIT_SKIPPED_OFFLINE)
        self.assertIn("win32", stderr.getvalue())

        locked_json = json.dumps({
            "interactive": True, "desktop_unlocked": False, "uia_available": False,
            "reason": "Windows desktop is locked",
        })
        locked = smoke_windows_uia.parse_desktop_check_output(locked_json, "", 0)
        self.assertFalse(locked.available)
        self.assertIn("locked", locked.reason)

        with (
            patch.object(smoke_windows_uia, "resolve_powershell", return_value="powershell.exe"),
            patch.object(smoke_windows_uia, "check_windows_desktop", return_value=locked),
            contextlib.redirect_stderr(io.StringIO()),
        ):
            self.assertEqual(
                smoke_windows_uia.main(["--check-desktop"], platform_name="win32"),
                smoke_common.EXIT_SKIPPED_BUSY,
            )

        ready = smoke_windows_uia.parse_desktop_check_output(
            json.dumps({"interactive": True, "desktop_unlocked": True, "uia_available": True, "reason": ""}),
            "", 0,
        )
        self.assertTrue(ready.available)
        self.assertEqual(smoke_windows_uia.parse_leftover_pids('{"pids": 777}'), (777,))
        self.assertEqual(smoke_windows_uia.parse_leftover_pids('{"pids": [9, 3, 9]}'), (3, 9))

    def _run_windows_case(
        self, payload: _UiaPayload, *, mutate_host: bool, want_rc: int,
        want_status: str, want_leaked: list[str],
    ) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            binary = _make_fake_binary(root, "inferyard-studio.exe")
            out_dir, host_home = root / "out", root / "host-home"
            (host_home / ".inferyard").mkdir(parents=True)
            sentinel = host_home / ".inferyard/config.json"
            sentinel.write_text("{}\n", encoding="utf-8")
            launched: list[_FakePopen] = []

            def mutate_sentinel() -> None:
                sentinel.write_text('{"dirty":1}\n', encoding="utf-8")

            def fake_popen(
                command: Sequence[str], *, env: Mapping[str, str] | None = None,
                stdout: BinaryIO | int | None = None, stderr: int | None = None,
            ) -> _FakePopen:
                del stdout, stderr
                proc = _FakePopen(command, env=env, pid=5150, on_launch=mutate_sentinel if mutate_host else None)
                launched.append(proc)
                return proc

            def fake_run(
                command: Sequence[str], *, capture_output: bool = False, text: bool = False,
                encoding: str | None = None, timeout: float | None = None, check: bool = False,
            ) -> subprocess.CompletedProcess[str]:
                del capture_output, text, encoding, timeout, check
                if "Win32_Process" in " ".join(str(p) for p in command):
                    return subprocess.CompletedProcess(list(command), 0, stdout='{"pids": []}', stderr="")
                return subprocess.CompletedProcess(list(command), 0, stdout=json.dumps(payload), stderr="")

            with (
                patch.object(smoke_windows_uia, "resolve_powershell", return_value="powershell.exe"),
                patch.object(smoke_windows_uia, "check_windows_desktop", return_value=smoke_windows_uia.WindowsDesktopCheck(True)),
                patch.object(smoke_common, "verify_release_binary", return_value=smoke_common.ReleaseBinaryCheck(True, 0, 2)),
                patch.object(smoke_windows_uia.subprocess, "Popen", side_effect=fake_popen),
                patch.object(smoke_windows_uia.subprocess, "run", side_effect=fake_run),
                contextlib.redirect_stdout(io.StringIO()),
                contextlib.redirect_stderr(io.StringIO()),
            ):
                rc = smoke_windows_uia.main(
                    ["--binary", str(binary), "--out-dir", str(out_dir), "--timeout", "10"],
                    platform_name="win32", host_home=host_home,
                )
            self.assertEqual(rc, want_rc)
            self.assertEqual(len(launched), 1)
            self.assertNotIn("--debug-ui", launched[0].command)
            self.assertEqual(launched[0].env["INFERYARD_SUPABASE_URL"], "off")
            doc = json.loads((out_dir / "run.json").read_text(encoding="utf-8"))
            self.assertEqual(doc["suite"], smoke_windows_uia.SUITE_NAME)
            self.assertEqual(doc["status"], want_status)
            self.assertEqual(doc["leaked_i18n_keys"], want_leaked)
            self.assertEqual(doc["host_inferyard_unchanged"], not mutate_host)

    def test_windows_smoke_pass_empty_window_leaked_i18n_and_host_mutation(self) -> None:
        cases: tuple[tuple[str, _UiaPayload, bool, int, str, list[str]], ...] = (
            ("pass", {"found": True, "window_title": "InferYard Studio", "nodes": ["InferYard Studio", "总览", "测评"], "control_count": 8, "closed": True, "error": ""}, False, smoke_common.EXIT_PASS, "passed", []),
            ("empty", {"found": True, "window_title": "InferYard Studio", "nodes": [], "control_count": 0, "closed": True, "error": ""}, False, smoke_common.EXIT_FAIL, "failed", []),
            ("leaked", {"found": True, "window_title": "InferYard Studio", "nodes": ["InferYard Studio", "nav.benchmarks"], "control_count": 4, "closed": True, "error": ""}, False, smoke_common.EXIT_FAIL, "failed", ["nav.benchmarks"]),
            ("mutated", {"found": True, "window_title": "InferYard Studio", "nodes": ["InferYard Studio", "总览"], "control_count": 4, "closed": True, "error": ""}, True, smoke_common.EXIT_FAIL, "failed", []),
        )
        for label, payload, mutate_host, want_rc, want_status, want_leaked in cases:
            with self.subTest(case=label):
                self._run_windows_case(
                    payload, mutate_host=mutate_host, want_rc=want_rc,
                    want_status=want_status, want_leaked=want_leaked,
                )


class TestLinuxAtspiSmoke(unittest.TestCase):
    def _sample_desktop(self, pid: int, items: Sequence[str]) -> _FakeAtspiNode:
        controls = [_FakeAtspiNode(name=item, role_name="push button") for item in items]
        window = _FakeAtspiNode(name="InferYard Studio", description="Main Studio Window", role_name="frame", children=controls)
        other = _FakeAtspiNode(name="Terminal", role_name="application", pid=9999)
        app = _FakeAtspiNode(name="inferyard-studio", role_name="application", pid=pid, children=[window])
        return _FakeAtspiNode(name="desktop", role_name="desktop frame", children=[other, app])

    def test_platform_display_and_atspi_extraction_and_leftovers(self) -> None:
        with contextlib.redirect_stderr(io.StringIO()):
            self.assertEqual(
                smoke_linux_atspi.main(["--check-desktop"], platform_name="darwin"),
                smoke_common.EXIT_SKIPPED_OFFLINE,
            )

        stderr = io.StringIO()
        with contextlib.redirect_stderr(stderr):
            rc = smoke_linux_atspi.main(["--check-desktop"], platform_name="linux", env_override={})
        self.assertEqual(rc, smoke_common.EXIT_SKIPPED_BUSY)
        self.assertIn("xvfb-run", stderr.getvalue())

        desktop = self._sample_desktop(31337, ["总览", "测评", "服务"])
        tree = smoke_linux_atspi.extract_atspi_tree(desktop, 31337)
        self.assertTrue(tree.found)
        self.assertEqual(tree.window_title, "InferYard Studio")
        self.assertIn("Main Studio Window", tree.texts)
        self.assertIn("测评", tree.texts)
        self.assertGreaterEqual(tree.node_count, 5)

        with tempfile.TemporaryDirectory() as tmp:
            run_dir = Path(tmp).resolve()
            ps_out = f"  100 /usr/bin/init\n 31337 /opt/inferyard-studio\n 31338 {run_dir}/isolated/bin/inferyardd\n"
            leftovers = smoke_linux_atspi.parse_ps_leftovers(ps_out, 31337, run_dir, self_pid=100)
            self.assertEqual(leftovers, (31337, 31338))

    def _run_linux_case(
        self, items: Sequence[str], *, has_atspi: bool, want_rc: int,
        want_status: str, want_mode: str, want_leaked: list[str],
    ) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            binary = _make_fake_binary(root, "inferyard-studio")
            out_dir, host_home = root / "out", root / "host-home"
            host_home.mkdir()
            launched: list[_FakePopen] = []

            def fake_popen(
                command: Sequence[str], *, env: Mapping[str, str] | None = None,
                stdout: BinaryIO | int | None = None, stderr: int | None = None,
            ) -> _FakePopen:
                del stdout, stderr
                proc = _FakePopen(command, env=env, pid=6262)
                launched.append(proc)
                return proc

            desktop = self._sample_desktop(6262, items) if has_atspi else None

            def load_desktop() -> tuple[smoke_linux_atspi.AtspiNode | None, str]:
                return (desktop, "") if has_atspi else (None, "No module named 'gi'")

            with (
                patch.object(smoke_common, "verify_release_binary", return_value=smoke_common.ReleaseBinaryCheck(True, 0, 2)),
                patch.object(smoke_linux_atspi.subprocess, "Popen", side_effect=fake_popen),
                patch.object(smoke_linux_atspi, "_query_leftovers", return_value=()),
                contextlib.redirect_stdout(io.StringIO()),
                contextlib.redirect_stderr(io.StringIO()),
            ):
                rc = smoke_linux_atspi.main(
                    ["--binary", str(binary), "--out-dir", str(out_dir), "--timeout", "0.6"],
                    platform_name="linux", host_home=host_home,
                    env_override={"WAYLAND_DISPLAY": "wayland-0"}, desktop_loader=load_desktop,
                )
            self.assertEqual(rc, want_rc)
            self.assertEqual(len(launched), 1)
            self.assertEqual((launched[0].env["GTK_A11Y"], launched[0].env["NO_AT_BRIDGE"]), ("atspi", "0"))
            self.assertIn(signal.SIGTERM, launched[0].signals)
            doc = json.loads((out_dir / "run.json").read_text(encoding="utf-8"))
            self.assertEqual(doc["suite"], smoke_linux_atspi.SUITE_NAME)
            self.assertEqual(doc["status"], want_status)
            self.assertEqual(doc["accessibility_mode"], want_mode)
            self.assertEqual(doc["leaked_i18n_keys"], want_leaked)
            self.assertTrue(doc["host_inferyard_unchanged"])

    def test_linux_smoke_pass_leaked_i18n_and_degraded_no_atspi(self) -> None:
        scenarios: tuple[tuple[str, Sequence[str], bool, int, str, str, list[str]], ...] = (
            ("pass", ["总览", "测评"], True, smoke_common.EXIT_PASS, "passed", "atspi", []),
            ("leaked", ["总览", "common.state.done"], True, smoke_common.EXIT_FAIL, "failed", "atspi", ["common.state.done"]),
            ("no_atspi", [], False, smoke_common.EXIT_SKIPPED_OFFLINE, "skipped_offline", "degraded_no_atspi", []),
        )
        for label, items, has_atspi, want_rc, want_status, want_mode, want_leaked in scenarios:
            with self.subTest(case=label):
                self._run_linux_case(
                    items, has_atspi=has_atspi, want_rc=want_rc,
                    want_status=want_status, want_mode=want_mode, want_leaked=want_leaked,
                )


if __name__ == "__main__":
    unittest.main()
