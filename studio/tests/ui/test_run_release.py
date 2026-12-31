"""Unit tests for run_release.py and ui_runner_common.py desktop preflight."""

from __future__ import annotations

import contextlib
import io
import json
import plistlib
import subprocess
import sys
import tempfile
import threading
import unittest
from pathlib import Path
from typing import TextIO
from unittest.mock import Mock, patch

import run_release
import ui_runner_common

RELEASE_PASS = run_release.PASS_MARKER


class TestReleaseRunner(unittest.TestCase):
    def _invoke(self, argv: list[str], *, log_text: str = RELEASE_PASS) -> tuple[int, Mock]:
        def fake_run(cmd: list[str], stdout: TextIO, **_: str | int | bool | Path | dict[str, str] | None) -> subprocess.CompletedProcess[str]:
            stdout.write(log_text)
            return subprocess.CompletedProcess(cmd, 0)

        with (
            patch.object(sys, "argv", argv),
            patch.object(run_release.sys, "platform", "darwin"),
            patch.object(run_release, "require_unlocked_desktop"),
            patch.object(ui_runner_common, "_load_darwin_tis", return_value=None),
            patch.object(run_release.subprocess, "run", side_effect=fake_run) as launch,
            contextlib.redirect_stdout(io.StringIO()),
        ):
            return run_release.main(), launch

    def test_release_runner_isolates_home_binds_report_and_requires_pass_marker(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            app = root / "pkg/InferYard Studio.app"
            app.mkdir(parents=True)
            rep = root / "e2e/workspace/reports/report-1/studio.json"
            rep.parent.mkdir(parents=True)
            rep.write_text("{}", encoding="utf-8")
            out = root / "output"

            rc, launch = self._invoke(["run_release.py", "--app", str(app), "--e2e-root", str(root / "e2e"), "--output-root", str(out)])
            self.assertEqual(rc, 0)
            cmd, env = launch.call_args.args[0], launch.call_args.kwargs["env"]
            self.assertIn("-only-testing:PreviewUITests/ReleaseUITests", cmd)
            self.assertNotIn("--debug-ui", cmd)
            home = Path(env["TEST_RUNNER_INFERYARD_RELEASE_HOME"])
            self.assertTrue(home.is_relative_to(out.resolve()))
            host_lock_dir = Path(env["TEST_RUNNER_INFERYARD_RELEASE_HOST_LOCK_DIR"])
            self.assertTrue(host_lock_dir.is_dir())
            self.assertTrue(host_lock_dir.is_relative_to(out.resolve()))
            settings = json.loads((home / "Library/Application Support/InferYard Studio/settings.json").read_text(encoding="utf-8"))
            self.assertEqual(settings, {"workspace_root": str((root / "e2e/workspace").resolve())})
            self.assertEqual(Path(cmd[cmd.index("-derivedDataPath") + 1]), out.resolve().parent / "ui-derived-data")
            run_dir = next(out.iterdir())
            self.assertEqual(json.loads((run_dir / "run.json").read_text(encoding="utf-8"))["suite"], "release")

            rc_miss, _ = self._invoke(["run_release.py", "--app", str(app), "--e2e-root", str(root / "e2e"), "--output-root", str(root / "out2")], log_text="")
            self.assertEqual(rc_miss, 65)

    def test_build_local_studio_app_uses_production_release_build_tags(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            out = Path(tmp) / "run"
            with patch.object(ui_runner_common.subprocess, "run", return_value=subprocess.CompletedProcess(["go"], 0)) as build_m:
                app = ui_runner_common.build_local_studio_app(ui_runner_common.STUDIO_DIR, out, bundle_id="local.inferyard.studio-test")
            cmd = build_m.call_args.args[0]
            self.assertEqual(cmd[:4], ["go", "build", "-tags", "release,mygo_noinspector"])
            self.assertEqual(cmd[4:7], ["-o", str(app / "Contents/MacOS/InferYard Studio"), "."])
            self.assertTrue((app / "Contents/Info.plist").is_file())

    def test_check_desktop_cli_unlocked_locked_and_automation_mode(self) -> None:
        with (
            patch.object(ui_runner_common, "require_unlocked_desktop", return_value=None),
            patch.object(ui_runner_common, "require_non_interactive_automation_mode", return_value=None),
        ):
            self.assertEqual(ui_runner_common.main(["--check-desktop"]), 0)

        err = io.StringIO()
        with patch.object(ui_runner_common, "require_unlocked_desktop", side_effect=ValueError("unlock desktop")), contextlib.redirect_stderr(err):
            self.assertEqual(ui_runner_common.main(["--check-desktop"]), ui_runner_common.DESKTOP_UNAVAILABLE_EXIT_CODE)
        self.assertIn("unlock desktop", err.getvalue())

        with patch.object(ui_runner_common, "require_unlocked_desktop", side_effect=RuntimeError("bug")), self.assertRaises(RuntimeError):
            ui_runner_common.main(["--check-desktop"])

        cmd = ["/usr/bin/automationmodetool"]
        for stdout in ("Automation Mode is disabled.\nThis device does not require user authentication to enable Automation Mode.\n", "Automation Mode is enabled.\n"):
            with patch.object(ui_runner_common, "require_unlocked_desktop"), patch.object(ui_runner_common.subprocess, "run", return_value=subprocess.CompletedProcess(cmd, 0, stdout=stdout, stderr="")):
                self.assertEqual(ui_runner_common.main(["--check-desktop"]), 0)

        for side in (subprocess.CompletedProcess(cmd, 0, stdout="This device requires user authentication", stderr=""), subprocess.CompletedProcess(cmd, 0, stdout="", stderr=""), subprocess.CalledProcessError(1, cmd)):
            kw = {"side_effect": side} if isinstance(side, Exception) else {"return_value": side}
            with patch.object(ui_runner_common, "require_unlocked_desktop"), patch.object(ui_runner_common.subprocess, "run", **kw), contextlib.redirect_stderr(io.StringIO()):
                self.assertEqual(ui_runner_common.main(["--check-desktop"]), ui_runner_common.DESKTOP_UNAVAILABLE_EXIT_CODE)

    def test_require_unlocked_desktop_matches_current_uid_for_offscreen_aqua(self) -> None:
        def fake_ioreg(sessions: list[dict[str, int | bool | str]]) -> subprocess.CompletedProcess[bytes]:
            return subprocess.CompletedProcess(["ioreg"], 0, stdout=plistlib.dumps([{"IOConsoleUsers": sessions}]))

        primary_locked_e2e_unlocked = [
            {"kCGSSessionUserIDKey": 501, "kCGSSessionOnConsoleKey": True, "kCGSessionLoginDoneKey": True, "CGSSessionScreenIsLocked": True},
            {"kCGSSessionUserIDKey": 502, "kCGSSessionOnConsoleKey": False, "kCGSessionLoginDoneKey": True},
        ]
        with patch.object(ui_runner_common.subprocess, "run", return_value=fake_ioreg(primary_locked_e2e_unlocked)):
            ui_runner_common.require_unlocked_desktop(current_uid=502)
            with self.assertRaisesRegex(ValueError, "unlock"):
                ui_runner_common.require_unlocked_desktop(current_uid=501)

        primary_unlocked_e2e_locked = [
            {"kCGSSessionUserIDKey": 501, "kCGSSessionOnConsoleKey": True, "kCGSessionLoginDoneKey": True},
            {"kCGSSessionUserIDKey": 502, "kCGSSessionOnConsoleKey": False, "kCGSessionLoginDoneKey": True, "CGSSessionScreenIsLocked": True},
        ]
        with patch.object(ui_runner_common.subprocess, "run", return_value=fake_ioreg(primary_unlocked_e2e_locked)):
            ui_runner_common.require_unlocked_desktop(current_uid=501)
            with self.assertRaisesRegex(ValueError, "unlock"):
                ui_runner_common.require_unlocked_desktop(current_uid=502)

        only_primary_logged_in = [
            {"kCGSSessionUserIDKey": 501, "kCGSSessionOnConsoleKey": True, "kCGSessionLoginDoneKey": True},
        ]
        with patch.object(ui_runner_common.subprocess, "run", return_value=fake_ioreg(only_primary_logged_in)):
            with self.assertRaisesRegex(ValueError, "logged-in desktop session"):
                ui_runner_common.require_unlocked_desktop(current_uid=502)

        legacy_without_uid = [
            {"kCGSSessionOnConsoleKey": True, "kCGSessionLoginDoneKey": True, "CGSSessionScreenIsLocked": False},
        ]
        with patch.object(ui_runner_common.subprocess, "run", return_value=fake_ioreg(legacy_without_uid)):
            ui_runner_common.require_unlocked_desktop(current_uid=502)

        with patch.object(ui_runner_common.subprocess, "run", return_value=subprocess.CompletedProcess(["ioreg"], 0, stdout=plistlib.dumps({"bad": True}))):
            with self.assertRaises(TypeError):
                ui_runner_common.require_unlocked_desktop(current_uid=502)

    def test_temporary_ascii_keyboard_layout_switches_restores_and_degrades_safely(self) -> None:
        events: list[str] = []

        class FakeTIS:
            def __init__(self, saved: int | None) -> None:
                self._saved = saved

            def switch_to_ascii_layout(self) -> int | None:
                events.append("switch")
                return self._saved

            def restore(self, saved: int) -> None:
                events.append(f"restore:{saved}")

        with patch.object(ui_runner_common, "_load_darwin_tis", return_value=FakeTIS(42)):
            with self.assertRaisesRegex(RuntimeError, "boom"):
                with ui_runner_common.temporary_ascii_keyboard_layout():
                    events.append("run")
                    raise RuntimeError("boom")
        self.assertEqual(events, ["switch", "run", "restore:42"])

        events.clear()
        with patch.object(ui_runner_common, "_load_darwin_tis", return_value=FakeTIS(None)):
            with ui_runner_common.temporary_ascii_keyboard_layout():
                events.append("run")
        self.assertEqual(events, ["switch", "run"])

        with patch.object(ui_runner_common.sys, "platform", "linux"):
            self.assertIsNone(ui_runner_common._load_darwin_tis())
        with patch.object(ui_runner_common.sys, "platform", "darwin"), patch.object(ui_runner_common.ctypes, "CDLL", side_effect=OSError("missing")):
            self.assertIsNone(ui_runner_common._load_darwin_tis())
        worker_res: list[ui_runner_common._DarwinTIS | None] = []
        t = threading.Thread(target=lambda: worker_res.append(ui_runner_common._load_darwin_tis()))
        t.start()
        t.join(timeout=5)
        self.assertEqual(worker_res, [None])

        events.clear()
        with tempfile.TemporaryDirectory() as tmp:
            def fake_runner(cmd: list[str], *, stdout: TextIO, **_: int | bool | dict[str, str] | None) -> subprocess.CompletedProcess[str]:
                events.append("xcodebuild")
                stdout.write(RELEASE_PASS)
                return subprocess.CompletedProcess(cmd, 0)

            with patch.object(ui_runner_common, "_load_darwin_tis", return_value=FakeTIS(99)), contextlib.redirect_stdout(io.StringIO()):
                rc = ui_runner_common.execute_xcode_suite(
                    ["xcodebuild", "test"], {}, Path(tmp), suite="release", label="Release", pass_marker=RELEASE_PASS, runner=fake_runner
                )
        self.assertEqual(rc, 0)
        self.assertEqual(events, ["switch", "xcodebuild", "restore:99"])


if __name__ == "__main__":
    unittest.main()
