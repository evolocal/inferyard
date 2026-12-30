"""Unit tests for tools/daily_ops_preflight.py."""

from __future__ import annotations

import io
import json
import subprocess
import sys
import tempfile
import unittest
from contextlib import redirect_stdout
from datetime import UTC, datetime, timedelta, timezone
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
        fresh_ts = (datetime.now(UTC) - timedelta(hours=1)).strftime("%Y-%m-%dT%H:%M:%SZ")

        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["gh", "run", "list"]:
                wf = cmd[cmd.index("--workflow") + 1]
                run_id = {
                    "hardware-train.yml": 101,
                    "engine-radar.yml": 102,
                    "ingest-and-deploy.yml": 202,
                    "ci.yml": 303,
                    "deploy-static.yml": 404,
                }[wf]
                return _cp(json.dumps([{
                    "databaseId": run_id, "status": "completed", "conclusion": "success",
                    "url": f"https://example.test/{run_id}", "createdAt": fresh_ts,
                }]))
            if cmd[:2] == ["gh", "api"] and "202/jobs" in cmd[2]:
                return _cp(json.dumps({
                    "jobs": [{
                        "name": "ingest", "conclusion": "success",
                        "steps": [{"name": "Surface AI triage failure warning", "conclusion": "skipped"}],
                    }]
                }))
            if cmd[:2] == ["gh", "api"] and ("101/jobs" in cmd[2] or "102/jobs" in cmd[2]):
                return _cp(json.dumps({"jobs": []}))
            if cmd[:3] == ["gh", "run", "download"]:
                return _cp("", "no valid artifacts", 1)
            if cmd[:3] == ["gh", "issue", "list"]:
                return _cp(json.dumps([
                    {"number": 9, "title": "unrelated bug", "labels": [], "url": "https://example.test/i/9"},
                    {"number": 746, "title": "[engine-gate] strata v0.2.39 blocked (fix_env_fixture)", "labels": [], "url": "https://example.test/i/746"},
                ]))
            raise AssertionError(f"unexpected cmd: {cmd}")

        report = preflight.run_preflight(now=datetime.now(UTC), runner=fake_runner)
        self.assertFalse(report.needs_attention)
        self.assertEqual(report.attention_reasons, ())
        self.assertEqual(len(report.blocked_engine_gate_issues), 1)
        self.assertEqual(report.blocked_engine_gate_issues[0].number, 746)
        self.assertEqual(report.feedback.status, "skipped")
        md_lines = preflight.render_markdown(report).splitlines()
        self.assertEqual(len(md_lines), 5)
        self.assertIn("needs_attention: **NO**", md_lines[0])
        self.assertIn("hardware-train.yml=success", md_lines[1])
        self.assertIn("engine-radar.yml=success", md_lines[1])
        self.assertIn("ENGINE_GATE blocked=1", md_lines[1])

        buf = io.StringIO()
        with redirect_stdout(buf):
            rc = preflight.main(["--json", "--fail-on-attention"], runner=fake_runner)
        self.assertEqual(rc, 0)
        parsed = json.loads(buf.getvalue())
        self.assertFalse(parsed["needs_attention"])
        self.assertEqual(parsed["inferyard_hardware_train"]["conclusion"], "success")
        self.assertEqual(parsed["inferyard_engine_radar"]["conclusion"], "success")
        self.assertEqual(len(parsed["blocked_engine_gate_issues"]), 1)

    def test_detects_failed_jobs_auto_heal_triage_warning_and_feedback(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            fb_script = Path(td) / "check_fb.py"
            fb_script.write_text("print('{\"open_count\": 2}')\n", encoding="utf-8")

            def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
                if cmd[:3] == ["gh", "run", "list"]:
                    wf = cmd[cmd.index("--workflow") + 1]
                    if wf == "hardware-train.yml":
                        return _cp(json.dumps([{"databaseId": 11, "status": "completed", "conclusion": "failure", "url": "u1", "createdAt": "t1"}]))
                    if wf == "engine-radar.yml":
                        return _cp(json.dumps([{"databaseId": 12, "status": "completed", "conclusion": "success", "url": "u1b", "createdAt": "t1"}]))
                    if wf == "ingest-and-deploy.yml":
                        return _cp(json.dumps([{"databaseId": 22, "status": "completed", "conclusion": "success", "url": "u2", "createdAt": "t2"}]))
                    return _cp(json.dumps([{"databaseId": 33, "status": "completed", "conclusion": "success", "url": "u3", "createdAt": "t3"}]))
                if cmd[:2] == ["gh", "api"] and "11/jobs" in cmd[2]:
                    return _cp(json.dumps({"jobs": [
                        {"name": "linux-full", "conclusion": "success"},
                        {"name": "macos-hardware", "conclusion": "failure"},
                    ]}))
                if cmd[:2] == ["gh", "api"] and "12/jobs" in cmd[2]:
                    return _cp(json.dumps({"jobs": []}))
                if cmd[:2] == ["gh", "api"] and "22/jobs" in cmd[2]:
                    return _cp(json.dumps({"jobs": [{
                        "name": "triage", "conclusion": "success",
                        "steps": [{"name": "Surface AI triage failure warning", "conclusion": "success"}],
                    }]}))
                if cmd[:3] == ["gh", "run", "download"]:
                    return _cp("", "no valid artifacts", 1)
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
            self.assertIn("macos-hardware", out)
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
                    if wf == "hardware-train.yml":
                        return _cp("", "could not find any workflows named hardware-train.yml", 1)
                    if wf == "engine-radar.yml":
                        return _cp("", "could not find any workflows named engine-radar.yml", 1)
                    return _cp("[]")
                if cmd[:3] == ["gh", "issue", "list"]:
                    return _cp("[]")
                if str(broken_fb) in cmd:
                    return _cp("", "missing SUPABASE_SERVICE_ROLE_KEY", 1)
                raise AssertionError(f"unexpected cmd: {cmd}")

            report = preflight.run_preflight(feedback_script=broken_fb, runner=fake_runner)
            self.assertEqual(report.inferyard_hardware_train.status, "not_found")
            self.assertEqual(report.inferyard_engine_radar.status, "not_found")
            self.assertEqual(report.feedback.status, "skipped")
            self.assertIn("missing SUPABASE_SERVICE_ROLE_KEY", report.feedback.detail)
            self.assertTrue(report.needs_attention)
            self.assertTrue(any("hardware-train.yml missing (not_found)" in r for r in report.attention_reasons))
            self.assertTrue(any("engine-radar.yml missing (not_found)" in r for r in report.attention_reasons))

    def test_flags_missing_in_progress_stale_daily_and_deploy_static_failure(self) -> None:
        now = datetime(2026, 12, 23, 4, 45, 0, tzinfo=timezone(timedelta(hours=8)))
        for target_wf in ("hardware-train.yml", "engine-radar.yml"):
            for state in ("none", "queued", "in_progress", "not_found", "stale"):
                def _runner(cmd: list[str], st: str = state, twf: str = target_wf) -> subprocess.CompletedProcess[str]:
                    if cmd[:2] == ["gh", "api"]:
                        return _cp(json.dumps({"jobs": []}))
                    if cmd[:3] == ["gh", "run", "download"]:
                        return _cp("", "no valid artifacts", 1)
                    if cmd[:3] == ["gh", "issue", "list"]:
                        return _cp("[]")
                    wf = cmd[cmd.index("--workflow") + 1]
                    if wf == twf and st == "not_found":
                        return _cp("", "HTTP 404", 1)
                    if wf == twf and st == "none":
                        return _cp("[]")
                    status = st if wf == twf and st in ("queued", "in_progress") else "completed"
                    created = "2026-12-21T17:35:00Z" if wf == twf and st == "stale" else "2026-12-22T19:35:00Z"
                    return _cp(json.dumps([{
                        "databaseId": 123, "status": status,
                        "conclusion": "success" if status == "completed" else "",
                        "createdAt": created, "url": "",
                    }]))

                rep = preflight.run_preflight(now=now, runner=_runner)
                self.assertTrue(rep.needs_attention, f"expected attention for {target_wf} state={state}")
                self.assertNotIn("all green", preflight.render_markdown(rep).lower())

        def _deploy_fail_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:2] == ["gh", "api"]:
                return _cp(json.dumps({"jobs": [{"name": "deploy", "conclusion": "failure"}]} if "404/jobs" in cmd[2] else {"jobs": []}))
            if cmd[:3] == ["gh", "run", "download"]:
                return _cp("", "no valid artifacts", 1)
            if cmd[:3] == ["gh", "issue", "list"]:
                return _cp("[]")
            wf = cmd[cmd.index("--workflow") + 1]
            if wf == "deploy-static.yml":
                return _cp(json.dumps([{"databaseId": 404, "status": "completed", "conclusion": "failure", "createdAt": "2026-12-22T19:00:00Z", "url": "u"}]))
            return _cp(json.dumps([{"databaseId": 100, "status": "completed", "conclusion": "success", "createdAt": "2026-12-22T19:35:00Z", "url": "u"}]))

        dep_rep = preflight.run_preflight(now=now, runner=_deploy_fail_runner)
        self.assertTrue(dep_rep.needs_attention)
        self.assertTrue(any("deploy-static.yml" in r for r in dep_rep.attention_reasons))

        for wf_name, max_h in (("hardware-train.yml", 20), ("engine-radar.yml", 20), ("ingest-and-deploy.yml", 28)):
            for extra_s, expect_stale in ((0, False), (10, True)):
                target_ts = (now.astimezone(UTC) - timedelta(hours=max_h, seconds=extra_s)).strftime("%Y-%m-%dT%H:%M:%SZ")
                fresh_ts = (now.astimezone(UTC) - timedelta(hours=1)).strftime("%Y-%m-%dT%H:%M:%SZ")

                def _bound_runner(cmd: list[str], wf_t: str = wf_name, ts_t: str = target_ts, ts_f: str = fresh_ts) -> subprocess.CompletedProcess[str]:
                    if cmd[:2] == ["gh", "api"]:
                        return _cp(json.dumps({"jobs": []}))
                    if cmd[:3] == ["gh", "run", "download"]:
                        return _cp("", "no valid artifacts", 1)
                    if cmd[:3] == ["gh", "issue", "list"]:
                        return _cp("[]")
                    wf = cmd[cmd.index("--workflow") + 1]
                    return _cp(json.dumps([{"databaseId": 500, "status": "completed", "conclusion": "success", "createdAt": ts_t if wf == wf_t else ts_f, "url": "u"}]))

                bound_rep = preflight.run_preflight(now=now, runner=_bound_runner)
                self.assertEqual(bound_rep.needs_attention, expect_stale, f"{wf_name} +{extra_s}s")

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

    def test_flags_engine_gate_awaiting_runner_tracks_on_green_daily(self) -> None:
        fresh_ts = (datetime.now(UTC) - timedelta(hours=1)).strftime("%Y-%m-%dT%H:%M:%SZ")
        heal_plan = {
            "schema_version": 1,
            "counts": {"promote": 0, "auto_heal": 0, "block_and_report": 0, "fix_env_fixture": 0, "awaiting_runner": 2},
            "awaiting_runner": [
                {
                    "track": "llama-cpp-upstream", "old_version": "b13759", "candidate_version": "b13805",
                    "action": "AWAIT_RUNNER", "reasons": ["darwin/arm64: missing attestation"],
                },
                {
                    "track": "strata", "old_version": "v0.2.41", "candidate_version": "v0.2.45",
                    "action": "AWAIT_RUNNER", "reasons": ["darwin/arm64: missing attestation"],
                },
            ],
        }

        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["gh", "run", "list"]:
                wf = cmd[cmd.index("--workflow") + 1]
                run_id = {
                    "hardware-train.yml": 52593275920, "engine-radar.yml": 52593275928,
                    "ingest-and-deploy.yml": 202, "ci.yml": 303, "deploy-static.yml": 404,
                }[wf]
                return _cp(json.dumps([{
                    "databaseId": run_id, "status": "completed", "conclusion": "success",
                    "url": f"https://example.test/{run_id}", "createdAt": fresh_ts,
                }]))
            if cmd[:2] == ["gh", "api"] and "/jobs" in cmd[2]:
                return _cp(json.dumps({"jobs": []}))
            if cmd[:3] == ["gh", "run", "download"]:
                out_dir = Path(cmd[cmd.index("-D") + 1])
                out_dir.mkdir(parents=True, exist_ok=True)
                (out_dir / "heal-plan.json").write_text(json.dumps(heal_plan), encoding="utf-8")
                return _cp("")
            if cmd[:3] == ["gh", "issue", "list"]:
                return _cp(json.dumps([{
                    "number": 813, "title": "[engine-gate] strata v0.2.44 blocked (block_and_report)",
                    "labels": [], "url": "https://example.test/i/813",
                }]))
            raise AssertionError(f"unexpected cmd: {cmd}")

        buf = io.StringIO()
        with redirect_stdout(buf):
            rc = preflight.main(["--json", "--fail-on-attention"], runner=fake_runner)
        self.assertEqual(rc, 1)
        parsed = json.loads(buf.getvalue())
        self.assertTrue(parsed["needs_attention"])
        self.assertTrue(any("strata@v0.2.45" in r for r in parsed["attention_reasons"]))
        self.assertTrue(any("llama-cpp-upstream@b13805" in r for r in parsed["attention_reasons"]))
        self.assertEqual(len(parsed["awaiting_engine_gate_tracks"]), 2)

    def test_flags_daily_awaiting_runner_warning_step_without_artifact(self) -> None:
        fresh_ts = (datetime.now(UTC) - timedelta(hours=1)).strftime("%Y-%m-%dT%H:%M:%SZ")

        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["gh", "run", "list"]:
                wf = cmd[cmd.index("--workflow") + 1]
                run_id = {
                    "hardware-train.yml": 9000, "engine-radar.yml": 9001,
                    "ingest-and-deploy.yml": 202, "ci.yml": 303, "deploy-static.yml": 404,
                }[wf]
                return _cp(json.dumps([{
                    "databaseId": run_id, "status": "completed", "conclusion": "success",
                    "url": f"https://example.test/{run_id}", "createdAt": fresh_ts,
                }]))
            if cmd[:2] == ["gh", "api"] and "9001/jobs" in cmd[2]:
                return _cp(json.dumps({"jobs": [{
                    "name": "Promote verified engines, triage failures, and R2 sync/GC",
                    "conclusion": "success",
                    "steps": [{"name": "Surface engine gate awaiting-runner warning", "conclusion": "success"}],
                }]}))
            if cmd[:2] == ["gh", "api"] and "/jobs" in cmd[2]:
                return _cp(json.dumps({"jobs": []}))
            if cmd[:3] == ["gh", "run", "download"]:
                return _cp("", "no valid artifacts found to download", 1)
            if cmd[:3] == ["gh", "issue", "list"]:
                return _cp("[]")
            raise AssertionError(f"unexpected cmd: {cmd}")

        report = preflight.run_preflight(now=datetime.now(UTC), runner=fake_runner)
        self.assertTrue(report.needs_attention)
        self.assertFalse(report.inferyard_engine_radar.triage_warning_triggered)
        self.assertTrue(report.inferyard_engine_radar.awaiting_runner_warning_triggered)
        self.assertTrue(any("awaiting" in r.lower() for r in report.attention_reasons))
        md = preflight.render_markdown(report)
        self.assertIn("awaiting_runner_warning=true", md)
        self.assertNotIn("ai_triage_warning=true", md)
        self.assertFalse(report.to_dict()["inferyard_engine_radar"]["triage_warning_triggered"])
        self.assertTrue(report.to_dict()["inferyard_engine_radar"]["awaiting_runner_warning_triggered"])

    def test_flags_expected_finalize_artifact_download_failure_without_false_positive_on_skip(self) -> None:
        fresh_ts = (datetime.now(UTC) - timedelta(hours=1)).strftime("%Y-%m-%dT%H:%M:%SZ")
        for upload_conclusion, expect_attention in (("success", True), ("skipped", False)):
            with self.subTest(upload_conclusion=upload_conclusion):
                def fake_runner(cmd: list[str], concl: str = upload_conclusion) -> subprocess.CompletedProcess[str]:
                    if cmd[:3] == ["gh", "run", "list"]:
                        wf = cmd[cmd.index("--workflow") + 1]
                        run_id = {
                            "hardware-train.yml": 9000, "engine-radar.yml": 9002,
                            "ingest-and-deploy.yml": 202, "ci.yml": 303, "deploy-static.yml": 404,
                        }[wf]
                        return _cp(json.dumps([{
                            "databaseId": run_id, "status": "completed", "conclusion": "success",
                            "url": f"https://example.test/{run_id}", "createdAt": fresh_ts,
                        }]))
                    if cmd[:2] == ["gh", "api"] and "9002/jobs" in cmd[2]:
                        return _cp(json.dumps({"jobs": [{
                            "name": "Promote verified engines, triage failures, and R2 sync/GC",
                            "conclusion": "success",
                            "steps": [{"name": "Upload finalize summary and heal plan", "conclusion": concl}],
                        }]}))
                    if cmd[:2] == ["gh", "api"] and "/jobs" in cmd[2]:
                        return _cp(json.dumps({"jobs": []}))
                    if cmd[:3] == ["gh", "run", "download"]:
                        return _cp("", "HTTP 502 Bad Gateway", 1)
                    if cmd[:3] == ["gh", "issue", "list"]:
                        return _cp("[]")
                    raise AssertionError(f"unexpected cmd: {cmd}")

                report = preflight.run_preflight(now=datetime.now(UTC), runner=fake_runner)
                self.assertEqual(report.needs_attention, expect_attention)
                if expect_attention:
                    self.assertTrue(any("HTTP 502" in r for r in report.attention_reasons))


if __name__ == "__main__":
    unittest.main()
