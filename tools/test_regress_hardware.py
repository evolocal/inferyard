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
    def test_platform_selection_across_profiles(self) -> None:
        cases: list[tuple[str, str, list[str], list[str]]] = [
            (
                "darwin",
                "fast",
                ["lan-e2e", "ui-engines-ci", "ui-full-surface", "ui-remote-node"],
                ["ui-smoke-windows", "ui-smoke-linux"],
            ),
            (
                "linux",
                "fast",
                ["lan-e2e", "ui-smoke-linux"],
                ["ui-engines-ci", "ui-full-surface", "ui-remote-node", "ui-smoke-windows"],
            ),
            (
                "windows",
                "fast",
                ["lan-e2e", "ui-smoke-windows"],
                ["ui-engines-ci", "ui-full-surface", "ui-remote-node", "ui-smoke-linux"],
            ),
            (
                "darwin",
                "cross-os",
                ["lan-e2e", "remote-linux-real", "remote-windows-real"],
                [],
            ),
            (
                "linux",
                "cross-os",
                ["lan-e2e", "remote-linux-real"],
                ["remote-windows-real"],
            ),
            (
                "windows",
                "cross-os",
                ["lan-e2e", "remote-windows-real"],
                ["remote-linux-real"],
            ),
            (
                "darwin",
                "release-gate",
                ["lan-e2e", "ui-engines-ci", "ui-full-surface", "ui-remote-node", "release-r2-smoke"],
                ["ui-smoke-windows", "ui-smoke-linux"],
            ),
            (
                "linux",
                "release-gate",
                ["lan-e2e", "ui-smoke-linux", "release-r2-smoke"],
                ["ui-engines-ci", "ui-full-surface", "ui-remote-node", "ui-smoke-windows"],
            ),
            (
                "windows",
                "release-gate",
                ["lan-e2e", "ui-smoke-windows", "release-r2-smoke"],
                ["ui-engines-ci", "ui-full-surface", "ui-remote-node", "ui-smoke-linux"],
            ),
        ]
        for plat, profile, expected_run, expected_skip in cases:
            selected, skipped = rh.select_suites(profile, None, plat)
            self.assertEqual([s.name for s in selected], expected_run, f"{plat}/{profile} selected")
            self.assertEqual([s.name for s in skipped], expected_skip, f"{plat}/{profile} skipped")

        for plat in ("darwin", "linux", "windows"):
            selected_all, skipped_all = rh.select_suites("all", None, plat)
            self.assertEqual(len(selected_all) + len(skipped_all), len(rh.SUITES))
            self.assertTrue(all(plat in s.platforms for s in selected_all))
            self.assertTrue(all(plat not in s.platforms for s in skipped_all))

    def test_new_l4_suite_contracts_and_invariants(self) -> None:
        expected: dict[str, tuple[str, tuple[str, ...], tuple[str, ...]]] = {
            "remote-linux-real": ("test:studio:e2e:linux-real", ("darwin", "linux"), ("INV-NODE-03", "INV-ENG-03")),
            "remote-windows-real": ("test:studio:e2e:windows-real", ("darwin", "windows"), ("INV-NODE-04", "INV-ENG-04")),
            "ui-smoke-windows": ("test:studio-ui:smoke:windows", ("windows",), ("INV-UI-02",)),
            "ui-smoke-linux": ("test:studio-ui:smoke:linux", ("linux",), ("INV-UI-03",)),
            "release-r2-smoke": ("test:release:r2-smoke", ("darwin", "linux", "windows"), ("INV-REL-01",)),
        }
        for name, (task, platforms, invariants) in expected.items():
            suite = rh.SUITE_BY_NAME[name]
            self.assertEqual(suite.task, task)
            self.assertEqual(suite.platforms, platforms)
            self.assertEqual(suite.invariants, invariants)

    def test_four_state_graceful_and_strict_skips_with_summary_json(self) -> None:
        exit_map = {
            "test:studio:e2e:lan": 0,
            "test:studio-ui:smoke:linux": 75,
            "test:release:r2-smoke": 76,
        }
        calls: list[str] = []

        def fake_runner(task: str) -> int:
            calls.append(task)
            return exit_map[task]

        with tempfile.TemporaryDirectory() as tmp:
            graceful_path = Path(tmp) / "summary" / "graceful.json"
            buf = io.StringIO()
            with contextlib.redirect_stdout(buf):
                rc_graceful = rh.main(
                    ["--profile", "release-gate", "--platform", "linux", "--summary-json", str(graceful_path)],
                    runner=fake_runner,
                )
            self.assertEqual(rc_graceful, 0)
            self.assertEqual(
                calls,
                ["test:studio:e2e:lan", "test:studio-ui:smoke:linux", "test:release:r2-smoke"],
            )
            self.assertIn("L4 hardware regression summary:", buf.getvalue())
            self.assertNotIn("L2 hardware", buf.getvalue())

            doc = json.loads(graceful_path.read_text(encoding="utf-8"))
            self.assertEqual(doc["schema_version"], 1)
            self.assertEqual(doc["host"]["platform"], "linux")
            self.assertTrue(doc["host"]["arch"])
            self.assertTrue(doc["host"]["hostname"])
            self.assertTrue(doc["host"]["timestamp"].endswith("Z"))
            self.assertEqual(doc["profile"], "release-gate")
            self.assertEqual(doc["only"], [])
            self.assertFalse(doc["strict_skips"])
            self.assertEqual(
                doc["counts"],
                {
                    "pass": 1,
                    "fail": 0,
                    "skipped_busy": 1,
                    "skipped_offline": 1,
                    "skipped_os": 4,
                },
            )
            by_name = {entry["name"]: entry for entry in doc["suites"]}
            self.assertEqual(by_name["lan-e2e"]["status"], "PASS")
            self.assertEqual(by_name["lan-e2e"]["exit_code"], 0)
            self.assertEqual(by_name["ui-smoke-linux"]["status"], "SKIPPED_BUSY")
            self.assertEqual(by_name["ui-smoke-linux"]["exit_code"], 75)
            self.assertEqual(by_name["release-r2-smoke"]["status"], "SKIPPED_OFFLINE")
            self.assertEqual(by_name["release-r2-smoke"]["exit_code"], 76)
            self.assertEqual(by_name["ui-smoke-windows"]["status"], "SKIPPED_OS")
            self.assertIsNone(by_name["ui-smoke-windows"]["exit_code"])
            self.assertEqual(by_name["ui-smoke-windows"]["elapsed_seconds"], 0.0)

            strict_path = Path(tmp) / "strict.json"
            with contextlib.redirect_stdout(io.StringIO()):
                rc_strict = rh.main(
                    [
                        "--profile",
                        "release-gate",
                        "--platform",
                        "linux",
                        "--strict-skips",
                        "--summary-json",
                        str(strict_path),
                    ],
                    runner=fake_runner,
                )
            self.assertEqual(rc_strict, 1)
            strict_doc = json.loads(strict_path.read_text(encoding="utf-8"))
            self.assertTrue(strict_doc["strict_skips"])
            self.assertEqual(strict_doc["counts"]["skipped_busy"], 1)
            self.assertEqual(strict_doc["counts"]["skipped_offline"], 1)

    def test_fail_fast_vs_keep_going(self) -> None:
        exit_map = {
            "test:studio:e2e:lan": 1,
            "test:studio:e2e:linux-real": 0,
            "test:studio:e2e:windows-real": 76,
        }
        fast_calls: list[str] = []

        def fast_runner(task: str) -> int:
            fast_calls.append(task)
            return exit_map[task]

        with contextlib.redirect_stdout(io.StringIO()):
            rc_fail_fast = rh.main(
                ["--profile", "cross-os", "--platform", "darwin"],
                runner=fast_runner,
            )
        self.assertEqual(rc_fail_fast, 1)
        self.assertEqual(fast_calls, ["test:studio:e2e:lan"])

        keep_calls: list[str] = []

        def keep_runner(task: str) -> int:
            keep_calls.append(task)
            return exit_map[task]

        with tempfile.TemporaryDirectory() as tmp:
            summary_path = Path(tmp) / "keep_going.json"
            with contextlib.redirect_stdout(io.StringIO()):
                rc_keep = rh.main(
                    [
                        "--profile",
                        "cross-os",
                        "--platform",
                        "darwin",
                        "--keep-going",
                        "--summary-json",
                        str(summary_path),
                    ],
                    runner=keep_runner,
                )
            self.assertEqual(rc_keep, 1)
            self.assertEqual(
                keep_calls,
                ["test:studio:e2e:lan", "test:studio:e2e:linux-real", "test:studio:e2e:windows-real"],
            )
            doc = json.loads(summary_path.read_text(encoding="utf-8"))
            self.assertEqual(
                doc["counts"],
                {"pass": 1, "fail": 1, "skipped_busy": 0, "skipped_offline": 1, "skipped_os": 0},
            )

    def test_list_and_dry_run_with_platform_override(self) -> None:
        list_buf = io.StringIO()
        with contextlib.redirect_stdout(list_buf):
            rc_list = rh.main(["--list", "--platform", "windows"])
        self.assertEqual(rc_list, 0)
        list_out = list_buf.getvalue()
        self.assertIn("L4 hardware suites (host platform: windows):", list_out)
        self.assertNotIn("L2 hardware", list_out)
        self.assertIn("ui-smoke-windows", list_out)
        self.assertIn("release-r2-smoke", list_out)

        invoked: list[str] = []

        def never_run(task: str) -> int:
            invoked.append(task)
            return 0

        dry_buf = io.StringIO()
        with contextlib.redirect_stdout(dry_buf):
            rc_dry = rh.main(
                ["--profile", "release-gate", "--platform", "windows", "--dry-run"],
                runner=never_run,
            )
        self.assertEqual(rc_dry, 0)
        self.assertEqual(invoked, [])
        dry_out = dry_buf.getvalue()
        self.assertIn("[dry-run] lan-e2e: mise run test:studio:e2e:lan", dry_out)
        self.assertIn("[dry-run] ui-smoke-windows: mise run test:studio-ui:smoke:windows", dry_out)
        self.assertIn("[dry-run] release-r2-smoke: mise run test:release:r2-smoke", dry_out)

    def test_all_skipped_os_writes_summary_and_returns_zero(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            summary_path = Path(tmp) / "all_skipped.json"
            with contextlib.redirect_stdout(io.StringIO()):
                rc = rh.main(
                    ["--profile", "macos-ui", "--platform", "linux", "--summary-json", str(summary_path)],
                    runner=lambda _task: 1,
                )
            self.assertEqual(rc, 0)
            doc = json.loads(summary_path.read_text(encoding="utf-8"))
            self.assertEqual(doc["counts"]["pass"], 0)
            self.assertEqual(doc["counts"]["fail"], 0)
            self.assertEqual(doc["counts"]["skipped_os"], 4)
            self.assertEqual(len(doc["suites"]), 4)
            self.assertTrue(all(s["status"] == "SKIPPED_OS" for s in doc["suites"]))

    def test_only_rejects_unsupported_platform_and_unknown_suite(self) -> None:
        with contextlib.redirect_stderr(io.StringIO()):
            self.assertEqual(rh.main(["--only", "ui-smoke-windows", "--platform", "linux"]), 2)
            self.assertEqual(rh.main(["--only", "nonexistent-suite", "--platform", "darwin"]), 2)


if __name__ == "__main__":
    unittest.main()
