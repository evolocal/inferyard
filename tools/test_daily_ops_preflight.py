"""Unit tests for tools/daily_ops_preflight.py."""

from __future__ import annotations

import io
import json
import subprocess
import sys
import tempfile
import unittest
from contextlib import redirect_stdout
from datetime import datetime, timedelta, timezone
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import daily_ops_preflight as preflight


def _cp(stdout: str = "", stderr: str = "", returncode: int = 0) -> subprocess.CompletedProcess[str]:
    return subprocess.CompletedProcess(["gh"], returncode, stdout, stderr)


class DailyOpsPreflightTests(unittest.TestCase):
    def test_compute_curfew_before_and_after_0630_bjt(self) -> None:
        bjt = timezone(timedelta(hours=8))
        before = preflight.compute_curfew(datetime(2026, 12, 22, 4, 45, 0, tzinfo=bjt))
        self.assertFalse(before.curfew_reached)
        self.assertEqual(before.minutes_until_curfew, 105)
        self.assertEqual(before.curfew_bjt, "06:30")

        exact = preflight.compute_curfew(datetime(2026, 12, 22, 6, 30, 0, tzinfo=bjt))
        self.assertTrue(exact.curfew_reached)
        self.assertEqual(exact.minutes_until_curfew, 0)

        after = preflight.compute_curfew(datetime(2026, 12, 22, 14, 15, 0, tzinfo=bjt))
        self.assertTrue(after.curfew_reached)
        self.assertEqual(after.minutes_until_curfew, 0)

    def test_all_green_preflight_outputs_5_line_markdown_and_json(self) -> None:
        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["gh", "run", "list"]:
                wf = cmd[cmd.index("--workflow") + 1]
                run_id = {"daily.yml": 101, "ingest-and-deploy.yml": 202, "ci.yml": 303}[wf]
                return _cp(json.dumps([{
                    "databaseId": run_id, "status": "completed", "conclusion": "success",
                    "url": f"https://example.test/{run_id}", "createdAt": "2026-12-21T18:00:00Z",
                }]))
            if cmd[:2] == ["gh", "api"] and "202/jobs" in cmd[2]:
                return _cp(json.dumps({
                    "jobs": [{
                        "name": "ingest", "conclusion": "success",
                        "steps": [{"name": "Surface AI triage failure warning", "conclusion": "skipped"}],
                    }]
                }))
            if cmd[:3] == ["gh", "issue", "list"]:
                return _cp(json.dumps([{"number": 9, "title": "unrelated bug", "labels": [], "url": "https://example.test/i/9"}]))
            raise AssertionError(f"unexpected cmd: {cmd}")

        bjt = timezone(timedelta(hours=8))
        report = preflight.run_preflight(now=datetime(2026, 12, 22, 5, 0, 0, tzinfo=bjt), runner=fake_runner)
        self.assertFalse(report.needs_attention)
        self.assertEqual(report.attention_reasons, ())
        self.assertEqual(report.feedback.status, "skipped")
        md_lines = preflight.render_markdown(report).splitlines()
        self.assertEqual(len(md_lines), 5)
        self.assertIn("needs_attention: **NO**", md_lines[0])

        buf = io.StringIO()
        with redirect_stdout(buf):
            rc = preflight.main(["--json", "--fail-on-attention"], runner=fake_runner)
        self.assertEqual(rc, 0)
        parsed = json.loads(buf.getvalue())
        self.assertFalse(parsed["needs_attention"])
        self.assertEqual(parsed["inferyard_daily"]["conclusion"], "success")

    def test_detects_failed_jobs_auto_heal_triage_warning_and_feedback(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            fb_script = Path(td) / "check_fb.py"
            fb_script.write_text("print('{\"open_count\": 2}')\n", encoding="utf-8")

            def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
                if cmd[:3] == ["gh", "run", "list"]:
                    wf = cmd[cmd.index("--workflow") + 1]
                    if wf == "daily.yml":
                        return _cp(json.dumps([{"databaseId": 11, "status": "completed", "conclusion": "failure", "url": "u1", "createdAt": "t1"}]))
                    if wf == "ingest-and-deploy.yml":
                        return _cp(json.dumps([{"databaseId": 22, "status": "completed", "conclusion": "success", "url": "u2", "createdAt": "t2"}]))
                    return _cp(json.dumps([{"databaseId": 33, "status": "completed", "conclusion": "success", "url": "u3", "createdAt": "t3"}]))
                if cmd[:2] == ["gh", "api"] and "11/jobs" in cmd[2]:
                    return _cp(json.dumps({"jobs": [
                        {"name": "linux-full", "conclusion": "success"},
                        {"name": "macos-suite", "conclusion": "failure"},
                    ]}))
                if cmd[:2] == ["gh", "api"] and "22/jobs" in cmd[2]:
                    return _cp(json.dumps({"jobs": [{
                        "name": "triage", "conclusion": "success",
                        "steps": [{"name": "Surface AI triage failure warning", "conclusion": "success"}],
                    }]}))
                if cmd[:3] == ["gh", "issue", "list"]:
                    return _cp(json.dumps([{
                        "number": 42, "title": "[engine-gate] llama-cpp blocked (auto_heal)",
                        "labels": [{"name": "engine-gate"}], "url": "https://example.test/i/42",
                    }]))
                if str(fb_script) in cmd:
                    return _cp('{"open_count": 2}\n')
                raise AssertionError(f"unexpected cmd: {cmd}")

            buf = io.StringIO()
            with redirect_stdout(buf):
                rc = preflight.main(["--feedback-script", str(fb_script), "--fail-on-attention"], runner=fake_runner)
            self.assertEqual(rc, 1)
            out = buf.getvalue()
            self.assertIn("macos-suite", out)
            self.assertIn("ai_triage_warning=true", out)
            self.assertIn("AUTO_HEAL open=1", out)
            self.assertIn("2 open ticket(s)", out)

    def test_gracefully_handles_missing_workflow_and_unavailable_feedback_script(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            broken_fb = Path(td) / "fb.py"
            broken_fb.write_text("", encoding="utf-8")

            def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
                if cmd[:3] == ["gh", "run", "list"]:
                    wf = cmd[cmd.index("--workflow") + 1]
                    if wf == "daily.yml":
                        return _cp("", "could not find any workflows named daily.yml", 1)
                    return _cp("[]")
                if cmd[:3] == ["gh", "issue", "list"]:
                    return _cp("[]")
                if str(broken_fb) in cmd:
                    return _cp("", "missing SUPABASE_SERVICE_ROLE_KEY", 1)
                raise AssertionError(f"unexpected cmd: {cmd}")

            report = preflight.run_preflight(feedback_script=broken_fb, runner=fake_runner)
            self.assertEqual(report.inferyard_daily.status, "not_found")
            self.assertEqual(report.feedback.status, "skipped")
            self.assertIn("missing SUPABASE_SERVICE_ROLE_KEY", report.feedback.detail)
            self.assertFalse(report.needs_attention)

    def test_inspect_feedback_invokes_node_pull_for_mjs_script_and_cleans_tempdir(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            mjs_script = Path(td) / "feedback-triage.mjs"
            mjs_script.write_text("// stub\n", encoding="utf-8")
            seen_out: list[Path] = []

            def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
                self.assertEqual(cmd[:3], ["node", str(mjs_script), "pull"])
                self.assertIn("--project-ref", cmd)
                out_dir = Path(cmd[cmd.index("--out") + 1])
                seen_out.append(out_dir)
                (out_dir / "index.json").write_text(json.dumps({"count": 3, "tickets": [{"id": 1}]}), encoding="utf-8")
                return _cp("pulled 3 tickets")

            fb = preflight.inspect_feedback(mjs_script, project_ref="proj123", runner=fake_runner)
            self.assertEqual((fb.status, fb.open_count), ("ok", 3))
            self.assertEqual(len(seen_out), 1)
            self.assertFalse(seen_out[0].exists())

            secret = "UNTRUSTED_DIAG_SECRET_TOKEN"
            def fail_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
                if cmd[:2] == ["node", str(mjs_script)]:
                    return _cp(f"out {secret}", f"err {secret}", 2)
                return _cp("[]")

            rep = preflight.run_preflight(feedback_script=mjs_script, runner=fail_runner)
            self.assertEqual((rep.feedback.status, rep.feedback.open_count), ("skipped", None))
            self.assertEqual(rep.feedback.detail, "unavailable (exit 2)")
            self.assertNotIn(secret, preflight.render_markdown(rep))
            self.assertNotIn(secret, json.dumps(rep.to_dict()))


if __name__ == "__main__":
    unittest.main()
