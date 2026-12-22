"""Unit tests for the L4 hardware regression orchestrator (tools/regress_hardware.py)."""

from __future__ import annotations

import contextlib
import io
import json
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import regress_hardware as rh


class RegressHardwareTest(unittest.TestCase):
    def test_platform_selection_and_suite_contracts(self) -> None:
        cases = (
            ("darwin", "fast", ["ui-engines-ci", "ui-full-surface", "ui-remote-node"], ["ui-smoke-windows", "ui-smoke-linux"]),
            ("linux", "fast", ["ui-smoke-linux"], ["ui-engines-ci", "ui-full-surface", "ui-remote-node", "ui-smoke-windows"]),
            ("windows", "fast", ["ui-smoke-windows"], ["ui-engines-ci", "ui-full-surface", "ui-remote-node", "ui-smoke-linux"]),
            ("darwin", "cross-os", ["lan-e2e", "remote-linux-real", "remote-windows-real", "remote-tsnet-real"], []),
            ("linux", "cross-os", ["lan-e2e", "remote-linux-real", "remote-tsnet-real"], ["remote-windows-real"]),
            ("windows", "cross-os", ["lan-e2e", "remote-windows-real", "remote-tsnet-real"], ["remote-linux-real"]),
            ("darwin", "release-gate", ["ui-engines-ci", "ui-full-surface", "ui-remote-node", "engines-r2-smoke"], ["ui-smoke-windows", "ui-smoke-linux"]),
            ("linux", "release-gate", ["ui-smoke-linux", "engines-r2-smoke"], ["ui-engines-ci", "ui-full-surface", "ui-remote-node", "ui-smoke-windows"]),
            ("windows", "release-gate", ["ui-smoke-windows", "engines-r2-smoke"], ["ui-engines-ci", "ui-full-surface", "ui-remote-node", "ui-smoke-linux"]),
            ("darwin", "post-release", ["engines-r2-smoke", "release-r2-smoke"], []),
            ("linux", "post-release", ["engines-r2-smoke", "release-r2-smoke"], []),
            ("windows", "post-release", ["engines-r2-smoke", "release-r2-smoke"], []),
            ("darwin", "engine-gate", ["engine-gate"], []),
            ("linux", "engine-gate", ["engine-gate"], []),
            ("windows", "engine-gate", ["engine-gate"], []),
        )
        for plat, prof, want_run, want_skip in cases:
            sel, skp = rh.select_suites(prof, None, plat)
            self.assertEqual(([s.name for s in sel], [s.name for s in skp]), (want_run, want_skip), f"{plat}/{prof}")
        for plat in rh.PLATFORMS:
            sel, skp = rh.select_suites("all", None, plat)
            self.assertEqual(len(sel) + len(skp), len(rh.SUITES))
        self.assertEqual(rh.SUITE_BY_NAME["engines-r2-smoke"].task, "test:engines:r2-smoke")
        self.assertEqual(rh.SUITE_BY_NAME["engine-gate"].task, "test:engine-gate:local")
        self.assertEqual(rh.SUITE_BY_NAME["release-r2-smoke"].task, "test:release:r2-smoke")
        self.assertEqual(rh.SUITE_BY_NAME["remote-linux-real"].invariants, ("INV-NODE-03", "INV-ENG-03"))
        self.assertEqual(rh.SUITE_BY_NAME["remote-tsnet-real"].task, "test:studio:e2e:tsnet")

    def test_four_state_graceful_strict_skips_and_summary_json(self) -> None:
        exit_map = {"test:studio-ui:smoke:linux": 75, "test:engines:r2-smoke": 76}
        calls: list[str] = []

        def fake_runner(task: str) -> int:
            calls.append(task)
            return exit_map[task]

        with tempfile.TemporaryDirectory() as tmp:
            gp, sp = Path(tmp) / "summary/graceful.json", Path(tmp) / "strict.json"
            buf = io.StringIO()
            with contextlib.redirect_stdout(buf):
                rc_g = rh.main(["--profile", "release-gate", "--platform", "linux", "--summary-json", str(gp)], runner=fake_runner)
            self.assertEqual((rc_g, calls), (0, ["test:studio-ui:smoke:linux", "test:engines:r2-smoke"]))
            self.assertIn("L4 hardware regression summary:", buf.getvalue())
            doc = json.loads(gp.read_text(encoding="utf-8"))
            self.assertEqual(doc["counts"], {"pass": 0, "fail": 0, "skipped_busy": 1, "skipped_offline": 1, "skipped_os": 4})
            by_name = {e["name"]: e for e in doc["suites"]}
            self.assertEqual((by_name["ui-smoke-linux"]["status"], by_name["engines-r2-smoke"]["status"], by_name["ui-smoke-windows"]["status"]), ("SKIPPED_BUSY", "SKIPPED_OFFLINE", "SKIPPED_OS"))

            with contextlib.redirect_stdout(io.StringIO()):
                rc_s = rh.main(["--profile", "release-gate", "--platform", "linux", "--strict-skips", "--summary-json", str(sp)], runner=fake_runner)
            self.assertEqual((rc_s, json.loads(sp.read_text(encoding="utf-8"))["strict_skips"]), (1, True))

    def test_fail_fast_keep_going_list_dry_run_all_skipped_and_only_errors(self) -> None:
        exit_map = {"test:studio:e2e:lan": 1, "test:studio:e2e:linux-real": 0, "test:studio:e2e:windows-real": 76, "test:studio:e2e:tsnet": 0}
        fast_calls, keep_calls = list[str](), list[str]()
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(rh.main(["--profile", "cross-os", "--platform", "darwin"], runner=lambda t: (fast_calls.append(t), exit_map[t])[1]), 1)
        self.assertEqual(fast_calls, ["test:studio:e2e:lan"])

        with tempfile.TemporaryDirectory() as tmp:
            kp, skp_p = Path(tmp) / "keep.json", Path(tmp) / "skip.json"
            with contextlib.redirect_stdout(io.StringIO()):
                rc_k = rh.main(["--profile", "cross-os", "--platform", "darwin", "--keep-going", "--summary-json", str(kp)], runner=lambda t: (keep_calls.append(t), exit_map[t])[1])
                rc_skp = rh.main(["--profile", "macos-ui", "--platform", "linux", "--summary-json", str(skp_p)], runner=lambda _t: 1)
            self.assertEqual((rc_k, len(keep_calls)), (1, 4))
            self.assertEqual(json.loads(kp.read_text(encoding="utf-8"))["counts"], {"pass": 2, "fail": 1, "skipped_busy": 0, "skipped_offline": 1, "skipped_os": 0})
            self.assertEqual((rc_skp, json.loads(skp_p.read_text(encoding="utf-8"))["counts"]["skipped_os"]), (0, 4))

        list_buf, dry_buf = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(list_buf):
            self.assertEqual(rh.main(["--list", "--platform", "windows"]), 0)
        self.assertIn("L4 hardware suites (host platform: windows):", list_buf.getvalue())
        invoked: list[str] = []
        with contextlib.redirect_stdout(dry_buf):
            self.assertEqual(rh.main(["--profile", "release-gate", "--platform", "windows", "--dry-run"], runner=lambda t: (invoked.append(t), 0)[1]), 0)
        self.assertEqual(invoked, [])
        self.assertIn("[dry-run] engines-r2-smoke: mise run test:engines:r2-smoke", dry_buf.getvalue())
        self.assertNotIn("release-r2-smoke", dry_buf.getvalue())

        post_buf = io.StringIO()
        with contextlib.redirect_stdout(post_buf):
            self.assertEqual(rh.main(["--profile", "post-release", "--platform", "darwin", "--dry-run"], runner=lambda t: (invoked.append(t), 0)[1]), 0)
        self.assertIn("[dry-run] release-r2-smoke: mise run test:release:r2-smoke", post_buf.getvalue())

        with contextlib.redirect_stderr(io.StringIO()):
            self.assertEqual(rh.main(["--only", "ui-smoke-windows", "--platform", "linux"]), 2)
            self.assertEqual(rh.main(["--only", "nonexistent-suite", "--platform", "darwin"]), 2)


if __name__ == "__main__":
    unittest.main()
