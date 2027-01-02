"""Unit tests for tools/release_promote.py."""

from __future__ import annotations

import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import release_promote as rp


class ReleasePromoteTests(unittest.TestCase):
    def test_validate_promote_inputs_rejects_invalid_and_conflicting_flags(self) -> None:
        self.assertEqual(rp.validate_promote_inputs(promote_from_run_id="", draft=True), "")
        self.assertEqual(rp.validate_promote_inputs(promote_from_run_id="53255438708", draft=False), "53255438708")
        for bad, draft, regex in (
            ("abc", False, "invalid promote_from_run_id"),
            ("0", False, "invalid promote_from_run_id"),
            ("12345", True, "draft=true"),
        ):
            with self.subTest(bad=bad, draft=draft), self.assertRaisesRegex(SystemExit, regex):
                rp.validate_promote_inputs(promote_from_run_id=bad, draft=draft)

    def test_verify_promoted_run_checks_metadata_workflow_and_jobs(self) -> None:
        sha = "199cd8048eeb0e52f9cbb8d5b8cfac6d0b318813"
        good_jobs = [
            {"name": "Studio (darwin-arm64)", "conclusion": "success"},
            {"name": "Studio (linux-amd64)", "conclusion": "success"},
            {"name": "Studio (windows-amd64)", "conclusion": "success"},
            {"name": "Native device acceptance (darwin-arm64)", "conclusion": "success"},
        ]

        def make_runner(run_doc: dict[str, str], jobs: list[dict[str, str]]) -> rp.RunnerFn:
            def _run(
                cmd: list[str],
                *,
                capture_output: bool = True,
                text: bool = True,
                check: bool = False,
            ) -> subprocess.CompletedProcess[str]:
                self.assertTrue(capture_output and text and not check)
                endpoint = cmd[-1]
                if endpoint.endswith("/jobs?per_page=100"):
                    return subprocess.CompletedProcess(cmd, 0, json.dumps({"jobs": jobs}), "")
                return subprocess.CompletedProcess(cmd, 0, json.dumps(run_doc), "")
            return _run

        with tempfile.TemporaryDirectory() as td:
            src = Path(td) / "release-source.json"
            src.write_text(json.dumps({"version": "0.0.82", "source_commit": sha}), encoding="utf-8")

            ok = rp.verify_promoted_run(
                repo="evolocal/inferyard",
                run_id="53255438708",
                source_json=src,
                expected_version="0.0.82",
                expected_source_commit=sha,
                runner=make_runner({"path": ".github/workflows/release.yml", "status": "completed", "conclusion": "success"}, good_jobs),
            )
            self.assertEqual(ok["run_id"], "53255438708")

            for bad_conclusion in ("failure", "cancelled"):
                with self.subTest(conclusion=bad_conclusion), self.assertRaisesRegex(SystemExit, "did not succeed"):
                    rp.verify_promoted_run(
                        repo="evolocal/inferyard", run_id="53255438708", source_json=src,
                        expected_version="0.0.82", expected_source_commit=sha,
                        runner=make_runner({"path": ".github/workflows/release.yml", "status": "completed", "conclusion": bad_conclusion}, good_jobs),
                    )

            with self.assertRaisesRegex(SystemExit, "version mismatch"):
                rp.verify_promoted_run(
                    repo="evolocal/inferyard", run_id="53255438708", source_json=src,
                    expected_version="0.0.83", expected_source_commit=sha,
                    runner=make_runner({"path": ".github/workflows/release.yml", "status": "completed", "conclusion": "success"}, good_jobs),
                )

            with self.assertRaisesRegex(SystemExit, "expected '.github/workflows/release.yml'"):
                rp.verify_promoted_run(
                    repo="evolocal/inferyard", run_id="53255438708", source_json=src,
                    expected_version="0.0.82", expected_source_commit=sha,
                    runner=make_runner({"path": ".github/workflows/other.yml", "status": "completed", "conclusion": "success"}, good_jobs),
                )

            failed_acc = [*good_jobs[:-1], {"name": "Native device acceptance (darwin-arm64)", "conclusion": "failure"}]
            with self.assertRaisesRegex(SystemExit, "acceptance job"):
                rp.verify_promoted_run(
                    repo="evolocal/inferyard", run_id="53255438708", source_json=src,
                    expected_version="0.0.82", expected_source_commit=sha,
                    runner=make_runner({"path": ".github/workflows/release.yml", "status": "completed", "conclusion": "success"}, failed_acc),
                )

    def test_cleanup_stale_draft_deletes_only_drafts_and_protects_published(self) -> None:
        calls: list[list[str]] = []

        def fake_run(
            cmd: list[str],
            *,
            capture_output: bool = True,
            text: bool = True,
            check: bool = False,
        ) -> subprocess.CompletedProcess[str]:
            self.assertTrue(capture_output and text and not check)
            calls.append(list(cmd))
            if "-X" in cmd:
                return subprocess.CompletedProcess(cmd, 0, "", "")
            if cmd[-1].endswith("/releases/101"):
                return subprocess.CompletedProcess(cmd, 0, json.dumps({"id": 101, "tag_name": "v0.0.82", "draft": True}), "")
            return subprocess.CompletedProcess(
                cmd,
                0,
                json.dumps([
                    {"id": 101, "tag_name": "v0.0.82", "draft": True},
                    {"id": 102, "tag_name": "v0.0.81", "draft": False},
                ]),
                "",
            )

        deleted = rp.cleanup_stale_draft(repo="evolocal/inferyard", tag="v0.0.82", runner=fake_run)
        self.assertEqual(deleted, [101])
        self.assertTrue(any("-X" in c and c[-1] == "repos/evolocal/inferyard/releases/101" for c in calls))

        with self.assertRaisesRegex(SystemExit, "already-published"):
            rp.cleanup_stale_draft(repo="evolocal/inferyard", tag="v0.0.81", runner=fake_run)

        race_calls: list[list[str]] = []

        def racing_publish_run(
            cmd: list[str],
            *,
            capture_output: bool = True,
            text: bool = True,
            check: bool = False,
        ) -> subprocess.CompletedProcess[str]:
            self.assertTrue(capture_output and text and not check)
            race_calls.append(list(cmd))
            if cmd[-1].endswith("/releases/101"):
                return subprocess.CompletedProcess(cmd, 0, json.dumps({"id": 101, "tag_name": "v0.0.82", "draft": False}), "")
            return subprocess.CompletedProcess(cmd, 0, json.dumps([{"id": 101, "tag_name": "v0.0.82", "draft": True}]), "")

        with self.assertRaisesRegex(SystemExit, "became published"):
            rp.cleanup_stale_draft(repo="evolocal/inferyard", tag="v0.0.82", runner=racing_publish_run)
        self.assertFalse(any("-X" in c and "DELETE" in c for c in race_calls))


if __name__ == "__main__":
    unittest.main()
