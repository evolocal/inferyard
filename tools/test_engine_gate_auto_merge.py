"""Unit tests for fail-closed promotion PR publishing and auto-merge."""

from __future__ import annotations

import json
import subprocess
import sys
import tempfile
import unittest
from collections.abc import Callable
from pathlib import Path
from unittest import mock

TOOLS_DIR = Path(__file__).resolve().parent
if str(TOOLS_DIR) not in sys.path:
    sys.path.insert(0, str(TOOLS_DIR))

from engine_gate import pipeline, pr_publish
from engine_gate._util import DEFAULT_MANIFEST_PATH
from engine_gate.manifest import load_catalog
from engine_gate.models import EXIT_FAIL, EXIT_PASS


def _ok(cmd: list[str], out: str = "") -> subprocess.CompletedProcess[str]:
    return subprocess.CompletedProcess(cmd, 0, out, "")


def _pr_view(sha: str, *, state: str = "OPEN", files: list[str] | None = None) -> str:
    return json.dumps({
        "state": state, "headRefOid": sha, "baseRefName": "main",
        "files": [{"path": p} for p in (files if files is not None else ["engines/verified.json"])],
    })


def _gql_pr(
    sha: str, *, state: str = "OPEN", merge_oid: str | None = None,
    mq: dict[str, str] | None = None, auto_req: dict[str, str] | None = None,
) -> str:
    return json.dumps({
        "data": {"repository": {"pullRequest": {
            "state": state, "headRefOid": sha,
            "mergeCommit": {"oid": merge_oid} if merge_oid else None,
            "mergeQueueEntry": mq, "autoMergeRequest": auto_req,
        }}}
    })


def _api_checks(
    cmd: list[str],
    *,
    wf_runs: list[dict[str, str | int | bool | None]] | None = None,
    check_runs: list[dict[str, str | int | bool | None]] | None = None,
    statuses: list[dict[str, str | int | bool | None]] | None = None,
) -> subprocess.CompletedProcess[str] | None:
    if cmd[:2] != ["gh", "api"]:
        return None
    if "/actions/runs?" in cmd[2]:
        return _ok(cmd, json.dumps({"workflow_runs": wf_runs or []}))
    if cmd[2].endswith("/check-runs"):
        return _ok(cmd, json.dumps({"check_runs": check_runs or []}))
    if cmd[2].endswith("/status"):
        return _ok(cmd, json.dumps({"statuses": statuses or []}))
    return None


class TestPromotionAutoMerge(unittest.TestCase):
    def _pr(self, sha: str = "a" * 40) -> pr_publish.PromotionPR:
        return pr_publish.PromotionPR(733, "https://github.com/evolocal/inferyard/pull/733", sha, "updated PR #733")

    def test_auto_merge_waits_for_pending_ci_then_merges_with_match_head_commit(self) -> None:
        pr, clock, check_calls, merged_cmds = self._pr(), [0.0], [0], []

        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["gh", "pr", "view"]:
                return _ok(cmd, _pr_view(pr.head_sha))
            if cmd[:3] == ["gh", "api", "graphql"]:
                return _ok(cmd, _gql_pr(pr.head_sha, state="MERGED", merge_oid="d" * 40))
            if cmd[:2] == ["gh", "api"] and cmd[2].endswith("/check-runs"):
                check_calls[0] += 1
                status, concl = ("in_progress", None) if check_calls[0] == 1 else ("completed", "success")
                return _ok(cmd, json.dumps({"check_runs": [{"name": "Engine Gate", "status": status, "conclusion": concl}]}))
            wf = [{"name": "Engine Integration Gate", "status": "in_progress" if check_calls[0] < 2 else "completed", "conclusion": None if check_calls[0] < 2 else "success"}]
            if (api := _api_checks(cmd, wf_runs=wf)) is not None:
                return api
            if cmd[:3] == ["gh", "pr", "merge"]:
                merged_cmds.append(cmd)
                return _ok(cmd, "Merged")
            raise AssertionError(f"unexpected cmd: {cmd}")

        merged, ci_failed, msg = pr_publish.auto_merge_promotion_pr(
            pr, repo="evolocal/inferyard", wait_timeout_s=120.0, grace_period_s=20.0,
            poll_interval_s=10.0, runner=fake_runner,
            sleep_fn=lambda s: clock.__setitem__(0, clock[0] + s), clock_fn=lambda: clock[0],
        )
        self.assertTrue(merged)
        self.assertFalse(ci_failed)
        self.assertIn("auto-merged PR #733", msg)
        self.assertEqual(len(merged_cmds), 1)
        self.assertIn("--match-head-commit", merged_cmds[0])
        self.assertIn(pr.head_sha, merged_cmds[0])
        self.assertIn("--squash", merged_cmds[0])

    def test_auto_merge_blocks_on_failed_ci_extra_file_or_sha_drift(self) -> None:
        pr = self._pr()

        def fail_ci_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["gh", "pr", "view"]:
                return _ok(cmd, _pr_view(pr.head_sha))
            if (api := _api_checks(cmd, check_runs=[{"name": "Engine Gate", "status": "completed", "conclusion": "failure"}])) is not None:
                return api
            raise AssertionError(f"must not call merge: {cmd}")

        merged, ci_failed, msg = pr_publish.auto_merge_promotion_pr(pr, repo="evolocal/inferyard", runner=fail_ci_runner, sleep_fn=lambda _: None)
        self.assertEqual((merged, ci_failed), (False, True))
        self.assertIn("CI failed", msg)

        def extra_file_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["gh", "pr", "view"]:
                return _ok(cmd, _pr_view(pr.head_sha, files=["engines/verified.json", "cmd/inferyard/main.go"]))
            raise AssertionError(f"must stop at scope check: {cmd}")

        merged2, ci_failed2, msg2 = pr_publish.auto_merge_promotion_pr(pr, repo="evolocal/inferyard", runner=extra_file_runner, sleep_fn=lambda _: None)
        self.assertEqual((merged2, ci_failed2), (False, True))
        self.assertIn("unexpected files", msg2)

        def drift_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["gh", "pr", "view"]:
                return _ok(cmd, _pr_view("b" * 40))
            raise AssertionError(f"must stop at SHA check: {cmd}")

        merged3, ci_failed3, msg3 = pr_publish.auto_merge_promotion_pr(pr, repo="evolocal/inferyard", runner=drift_runner, sleep_fn=lambda _: None)
        self.assertEqual((merged3, ci_failed3), (False, True))
        self.assertIn("SHA drifted", msg3)

    def test_auto_merge_schedule_zero_checks_after_grace_and_pending_timeout_defer(self) -> None:
        pr, clock, merge_count = self._pr(), [0.0], [0]

        def no_check_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["gh", "pr", "view"]:
                return _ok(cmd, _pr_view(pr.head_sha))
            if cmd[:3] == ["gh", "api", "graphql"]:
                return _ok(cmd, _gql_pr(pr.head_sha, state="MERGED", merge_oid="d" * 40))
            if (api := _api_checks(cmd)) is not None:
                return api
            if cmd[:3] == ["gh", "pr", "merge"]:
                merge_count[0] += 1
                return _ok(cmd, "Merged")
            raise AssertionError(cmd)

        merged, ci_failed, _ = pr_publish.auto_merge_promotion_pr(
            pr, repo="evolocal/inferyard", grace_period_s=20.0, poll_interval_s=10.0,
            allow_no_checks_after_local_verify=True, runner=no_check_runner,
            sleep_fn=lambda s: clock.__setitem__(0, clock[0] + s), clock_fn=lambda: clock[0],
        )
        self.assertEqual((merged, ci_failed, merge_count[0]), (True, False, 1))
        self.assertGreaterEqual(clock[0], 20.0)

        clock[0] = 0.0

        def stuck_pending_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["gh", "pr", "view"]:
                return _ok(cmd, _pr_view(pr.head_sha))
            q = [{"name": "Engine Gate", "status": "queued", "conclusion": None}]
            if (api := _api_checks(cmd, wf_runs=q, check_runs=q)) is not None:
                return api
            raise AssertionError(f"must not merge while pending: {cmd}")

        merged_p, ci_failed_p, msg_p = pr_publish.auto_merge_promotion_pr(
            pr, repo="evolocal/inferyard", wait_timeout_s=30.0, poll_interval_s=15.0,
            runner=stuck_pending_runner, sleep_fn=lambda s: clock.__setitem__(0, clock[0] + s),
            clock_fn=lambda: clock[0],
        )
        self.assertEqual((merged_p, ci_failed_p), (False, False))
        self.assertIn("deferred", msg_p)

    def test_finalize_auto_merge_aborts_and_restores_manifest_if_local_go_verify_fails(self) -> None:
        cat = load_catalog(DEFAULT_MANIFEST_PATH)
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            manifest = root / "verified.json"
            orig_text = DEFAULT_MANIFEST_PATH.read_text(encoding="utf-8")
            manifest.write_text(orig_text, encoding="utf-8")
            cand = root / "candidate.json"
            cand.write_text(orig_text, encoding="utf-8")
            gh_out = root / "gh_out.txt"

            fake_report = mock.MagicMock()
            fake_report.promoted = [mock.MagicMock(track="llama-cpp-upstream", new_version="b99999")]
            fake_report.merged_catalog = cat

            with (
                mock.patch.object(pipeline, "evaluate_promotion", return_value=fake_report),
                mock.patch.object(pipeline, "verify_manifest_upgrade", return_value=[]),
                mock.patch.object(pipeline, "publish_promotion_pr") as pub_non_canon,
            ):
                rc_bad = pipeline.main([
                    "finalize", "--base", str(manifest), "--candidate", str(cand),
                    "--out-dir", str(root / "out-bad"), "--write-manifest", str(manifest),
                    "--open-pr", "--auto-merge", "--github-output", str(gh_out),
                ])
            self.assertEqual(rc_bad, EXIT_FAIL)
            pub_non_canon.assert_not_called()

            with (
                mock.patch.object(pipeline, "DEFAULT_MANIFEST_PATH", manifest),
                mock.patch.object(pipeline, "evaluate_promotion", return_value=fake_report),
                mock.patch.object(pipeline, "verify_manifest_upgrade", return_value=[]),
                mock.patch.object(pipeline, "verify_promoted_manifest_local", side_effect=FileNotFoundError("go")),
                mock.patch.object(pipeline, "publish_promotion_pr") as pub_mock,
            ):
                rc = pipeline.main([
                    "finalize", "--base", str(manifest), "--candidate", str(cand),
                    "--out-dir", str(root / "out"), "--write-manifest", str(manifest),
                    "--open-pr", "--auto-merge", "--github-output", str(gh_out),
                ])
            self.assertEqual(rc, EXIT_FAIL)
            pub_mock.assert_not_called()
            self.assertEqual(manifest.read_text(encoding="utf-8"), orig_text)

            def _invoke_rebased(
                manifest_p: Path, _: Path, *, promoted_summary: str, branch: str, repo: str,
                on_rebased: Callable[[Path], None] | None = None,
            ) -> None:
                assert on_rebased is not None and promoted_summary and branch and repo == ""
                on_rebased(manifest_p)

            with (
                mock.patch.object(pipeline, "DEFAULT_MANIFEST_PATH", manifest),
                mock.patch.object(pipeline, "evaluate_promotion", return_value=fake_report),
                mock.patch.object(pipeline, "verify_manifest_upgrade", return_value=[]),
                mock.patch.object(pipeline, "verify_promoted_manifest_local", side_effect=[None, RuntimeError("rebased check failed")]),
                mock.patch.object(pipeline, "publish_promotion_pr", side_effect=_invoke_rebased),
            ):
                rc_rb = pipeline.main([
                    "finalize", "--base", str(manifest), "--candidate", str(cand),
                    "--out-dir", str(root / "out-rb"), "--write-manifest", str(manifest),
                    "--open-pr", "--auto-merge", "--github-output", str(gh_out),
                ])
            self.assertEqual(rc_rb, EXIT_FAIL)
            self.assertEqual(manifest.read_text(encoding="utf-8"), orig_text)

            pr_obj = self._pr()
            gh_out_err = root / "gh_out_err.txt"
            fake_plan = mock.MagicMock(
                auto_heal=(), block_and_report=(mock.MagicMock(),), fix_env_fixture=(), awaiting_runner=(),
            )
            fake_plan.to_dict.return_value = {}
            with (
                mock.patch.object(pipeline, "DEFAULT_MANIFEST_PATH", manifest),
                mock.patch.object(pipeline, "evaluate_promotion", return_value=fake_report),
                mock.patch.object(pipeline, "build_heal_plan", return_value=fake_plan),
                mock.patch.object(pipeline, "render_heal_markdown", return_value="# plan\n"),
                mock.patch.object(pipeline, "verify_manifest_upgrade", return_value=[]),
                mock.patch.object(pipeline, "verify_promoted_manifest_local", return_value=None),
                mock.patch.object(pipeline, "publish_promotion_pr", return_value=pr_obj),
                mock.patch.object(pipeline, "auto_merge_promotion_pr", return_value=(True, False, "auto-merged")),
                mock.patch.object(pipeline, "report_blocked_issues", side_effect=RuntimeError("HTTP 503")),
            ):
                with self.assertRaises(RuntimeError):
                    pipeline.main([
                        "finalize", "--base", str(manifest), "--candidate", str(cand),
                        "--out-dir", str(root / "out-err"), "--write-manifest", str(manifest),
                        "--open-pr", "--auto-merge", "--report-issues", "--github-output", str(gh_out_err),
                    ])
            self.assertIn("pr_merged=true", gh_out_err.read_text(encoding="utf-8"))

            with (
                mock.patch.object(pipeline, "DEFAULT_MANIFEST_PATH", manifest),
                mock.patch.object(pipeline, "evaluate_promotion", return_value=fake_report),
                mock.patch.object(pipeline, "verify_manifest_upgrade", return_value=[]),
                mock.patch.object(pipeline, "verify_promoted_manifest_local", return_value=None),
                mock.patch.object(pipeline, "publish_promotion_pr", return_value=pr_obj),
                mock.patch.object(pipeline, "auto_merge_promotion_pr", return_value=(True, False, "auto-merged")),
            ):
                rc2 = pipeline.main([
                    "finalize", "--base", str(manifest), "--candidate", str(cand),
                    "--out-dir", str(root / "out2"), "--write-manifest", str(manifest),
                    "--open-pr", "--auto-merge", "--github-output", str(gh_out),
                ])
            self.assertEqual(rc2, EXIT_PASS)
            self.assertEqual(gh_out.read_text(encoding="utf-8").count("pr_merged=true"), 1)

    def test_auto_merge_short_timeout_never_truncates_grace_and_mid_poll_drift_fails(self) -> None:
        pr, clock = self._pr(), [0.0]

        def no_checks_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["gh", "pr", "view"]:
                return _ok(cmd, _pr_view(pr.head_sha))
            if (api := _api_checks(cmd)) is not None:
                return api
            raise AssertionError(f"must not merge before full grace window: {cmd}")

        merged, ci_failed, msg = pr_publish.auto_merge_promotion_pr(
            pr, repo="evolocal/inferyard", wait_timeout_s=10.0, grace_period_s=25.0,
            poll_interval_s=5.0, runner=no_checks_runner,
            sleep_fn=lambda s: clock.__setitem__(0, clock[0] + s), clock_fn=lambda: clock[0],
        )
        self.assertEqual((merged, ci_failed), (False, False))
        self.assertIn("deferred", msg)

        view_calls, clock[0] = [0], 0.0

        def mid_drift_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["gh", "pr", "view"]:
                view_calls[0] += 1
                return _ok(cmd, _pr_view(pr.head_sha if view_calls[0] == 1 else "c" * 40))
            if (api := _api_checks(cmd, wf_runs=[{"name": "Engine Gate", "status": "in_progress", "conclusion": None}])) is not None:
                return api
            raise AssertionError(f"unexpected cmd: {cmd}")

        merged_d, ci_failed_d, msg_d = pr_publish.auto_merge_promotion_pr(
            pr, repo="evolocal/inferyard", wait_timeout_s=60.0, grace_period_s=25.0,
            poll_interval_s=15.0, runner=mid_drift_runner,
            sleep_fn=lambda s: clock.__setitem__(0, clock[0] + s), clock_fn=lambda: clock[0],
        )
        self.assertEqual((merged_d, ci_failed_d, clock[0]), (False, True, 15.0))
        self.assertIn("SHA drifted", msg_d)

    def test_auto_merge_allows_bot_anti_recursion_action_required_but_blocks_human_action_required(self) -> None:
        pr, clock, merged_calls = self._pr(), [0.0], [0]

        def bot_ar_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["gh", "pr", "view"]:
                return _ok(cmd, _pr_view(pr.head_sha))
            if cmd[:3] == ["gh", "api", "graphql"]:
                return _ok(cmd, _gql_pr(pr.head_sha, state="MERGED", merge_oid="d" * 40))
            wf = [{"name": "Engine Integration Gate", "status": "completed", "conclusion": "action_required", "triggering_actor": {"login": "github-actions[bot]"}}]
            if (api := _api_checks(cmd, wf_runs=wf)) is not None:
                return api
            if cmd[:3] == ["gh", "pr", "merge"]:
                merged_calls[0] += 1
                return _ok(cmd, "Merged")
            raise AssertionError(cmd)

        merged, ci_failed, _ = pr_publish.auto_merge_promotion_pr(
            pr, repo="evolocal/inferyard", grace_period_s=25.0, poll_interval_s=15.0,
            allow_no_checks_after_local_verify=True, runner=bot_ar_runner,
            sleep_fn=lambda s: clock.__setitem__(0, clock[0] + s), clock_fn=lambda: clock[0],
        )
        self.assertEqual((merged, ci_failed, merged_calls[0]), (True, False, 1))
        self.assertGreaterEqual(clock[0], 25.0)

        def human_ar_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["gh", "pr", "view"]:
                return _ok(cmd, _pr_view(pr.head_sha))
            wf = [{"name": "Engine Integration Gate", "status": "completed", "conclusion": "action_required", "triggering_actor": {"login": "contributor"}}]
            if (api := _api_checks(cmd, wf_runs=wf)) is not None:
                return api
            raise AssertionError(f"must not merge: {cmd}")

        merged2, ci_failed2, msg2 = pr_publish.auto_merge_promotion_pr(pr, repo="evolocal/inferyard", runner=human_ar_runner, sleep_fn=lambda _: None)
        self.assertEqual((merged2, ci_failed2), (False, True))
        self.assertIn("action_required", msg2)

    def _run_mq_scenario(
        self,
        pr: pr_publish.PromotionPR,
        direct_res: subprocess.CompletedProcess[str],
        post_merge_seq: list[str],
        *,
        wait_timeout_s: float = 120.0,
        grace_period_s: float = 10.0,
    ) -> tuple[bool, bool, str, list[list[str]], int]:
        green_chk = [{"name": "ci-gate", "status": "completed", "conclusion": "success"}]
        clock, merge_cmds, post_views = [0.0], [], [0]

        def runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["gh", "pr", "view"]:
                return _ok(cmd, _pr_view(pr.head_sha))
            if cmd[:3] == ["gh", "api", "graphql"]:
                self.assertIn("owner=evolocal", cmd)
                self.assertIn("name=inferyard", cmd)
                self.assertIn(f"number={pr.number}", cmd)
                self.assertTrue(any("mergeQueueEntry" in tok for tok in cmd))
                out = post_merge_seq[min(post_views[0], len(post_merge_seq) - 1)]
                post_views[0] += 1
                return _ok(cmd, out)
            if (api := _api_checks(cmd, wf_runs=green_chk, check_runs=green_chk)) is not None:
                return api
            if cmd[:3] == ["gh", "pr", "merge"]:
                merge_cmds.append(cmd)
                if "--auto" in cmd:
                    return _ok(cmd, "Auto-merge enabled")
                return subprocess.CompletedProcess(cmd, direct_res.returncode, direct_res.stdout, direct_res.stderr)
            raise AssertionError(cmd)

        merged, ci_failed, msg = pr_publish.auto_merge_promotion_pr(
            pr, repo="evolocal/inferyard", wait_timeout_s=wait_timeout_s, grace_period_s=grace_period_s,
            poll_interval_s=5.0, runner=runner,
            sleep_fn=lambda s: clock.__setitem__(0, clock[0] + s), clock_fn=lambda: clock[0],
        )
        return merged, ci_failed, msg, merge_cmds, post_views[0]

    def test_auto_merge_merge_queue_enqueue_and_poll_until_merged(self) -> None:
        pr = self._pr()
        seq = [
            _gql_pr(pr.head_sha, state="OPEN", mq={"state": "QUEUED"}),
            _gql_pr(pr.head_sha, state="OPEN", mq={"state": "AWAITING_CHECKS"}),
            _gql_pr(pr.head_sha, state="MERGED", merge_oid="e" * 40),
        ]
        for mode, direct_res, expect_auto in (
            ("fallback-auto", subprocess.CompletedProcess([], 1, "", "Pull request #733 is not mergeable: the base branch policy prohibits the merge"), True),
            ("direct-enqueued", subprocess.CompletedProcess([], 0, "Pull request #733 will be added to the merge queue", ""), False),
        ):
            with self.subTest(mode=mode):
                merged, ci_failed, msg, merge_cmds, views = self._run_mq_scenario(pr, direct_res, seq)
                self.assertEqual((merged, ci_failed, views), (True, False, 3))
                self.assertIn("auto-merged PR #733", msg)
                if expect_auto:
                    self.assertEqual(len(merge_cmds), 2)
                    self.assertIn("--auto", merge_cmds[1])
                    self.assertNotIn("--match-head-commit", merge_cmds[1])
                else:
                    self.assertEqual(len(merge_cmds), 1)

    def test_auto_merge_merge_queue_ejection_closed_and_timeout(self) -> None:
        pr = self._pr()
        reject = subprocess.CompletedProcess([], 1, "", "Changes must be made through the merge queue")
        cases = (
            ("ejected", [_gql_pr(pr.head_sha, mq={"state": "QUEUED"}), _gql_pr(pr.head_sha)], True, "ejected from merge queue"),
            ("unmergeable", [_gql_pr(pr.head_sha, mq={"state": "UNMERGEABLE"})], True, "UNMERGEABLE"),
            ("closed", [_gql_pr(pr.head_sha, mq={"state": "QUEUED"}), _gql_pr(pr.head_sha, state="CLOSED")], True, "closed without merging"),
            ("timeout", [_gql_pr(pr.head_sha, mq={"state": "QUEUED"})], False, "timed out waiting for merge queue"),
        )
        for mode, seq, expect_failed, needle in cases:
            with self.subTest(mode=mode):
                merged, ci_failed, msg, _, _ = self._run_mq_scenario(
                    pr, reject, seq, wait_timeout_s=30.0, grace_period_s=5.0,
                )
                self.assertEqual((merged, ci_failed), (False, expect_failed))
                self.assertIn(needle, msg)

    def test_publish_promotion_pr_rebases_onto_latest_main_and_rejects_manifest_drift(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp).resolve()
            bare, peer, work = root / "origin.git", root / "peer", root / "work"

            def run_git(cwd: Path, *args: str) -> str:
                return subprocess.run(["git", *args], cwd=cwd, capture_output=True, text=True, check=True).stdout.strip()

            def commit_push(repo_dir: Path, rel: str, content: str, msg: str) -> str:
                p = repo_dir / rel
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_text(content, encoding="utf-8")
                run_git(repo_dir, "add", rel)
                run_git(repo_dir, "commit", "-m", msg)
                run_git(repo_dir, "push", "-u", "origin", "main")
                return run_git(repo_dir, "rev-parse", "HEAD")

            run_git(root, "init", "--bare", "--initial-branch=main", str(bare))
            run_git(root, "clone", str(bare), str(peer))
            run_git(peer, "config", "user.name", "Test Bot")
            run_git(peer, "config", "user.email", "bot@example.com")
            (peer / ".github" / "workflows").mkdir(parents=True)
            (peer / ".github" / "workflows" / "release.yml").write_text("name: release-v1\n", encoding="utf-8")
            run_git(peer, "add", ".github/workflows/release.yml")
            commit_push(peer, "engines/verified.json", '{"version": 1}\n', "initial")
            run_git(root, "clone", str(bare), str(work))
            run_git(work, "config", "user.name", "Test Bot")
            run_git(work, "config", "user.email", "bot@example.com")

            latest_main = commit_push(peer, ".github/workflows/release.yml", "name: release-v2\n", "update workflow")
            manifest, pr_body = work / "engines" / "verified.json", root / "pr.md"
            manifest.write_text('{"version": 2}\n', encoding="utf-8")
            pr_body.write_text("promote strata\n", encoding="utf-8")
            rebased_paths: list[Path] = []

            def hybrid_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
                if cmd[0] == "git":
                    return subprocess.run(cmd, cwd=work, capture_output=True, text=True, check=False)
                if cmd[:3] == ["gh", "pr", "list"]:
                    return _ok(cmd, "[]")
                if cmd[:3] == ["gh", "pr", "create"]:
                    return _ok(cmd, "https://github.com/evolocal/inferyard/pull/901\n")
                raise AssertionError(f"unexpected cmd: {cmd}")

            pr = pr_publish.publish_promotion_pr(
                manifest, pr_body, promoted_summary="strata v0.2.40",
                repo="evolocal/inferyard", runner=hybrid_runner, on_rebased=rebased_paths.append,
            )
            assert pr is not None
            self.assertEqual((pr.number, rebased_paths, run_git(work, "rev-parse", "HEAD^")), (901, [manifest], latest_main))
            changed = run_git(work, "diff", "--name-only", f"{latest_main}..origin/{pr_publish.DEFAULT_PR_BRANCH}")
            self.assertEqual(changed.splitlines(), ["engines/verified.json"])
            self.assertEqual((work / ".github" / "workflows" / "release.yml").read_text(encoding="utf-8"), "name: release-v2\n")

            run_git(work, "checkout", latest_main)
            commit_push(peer, "engines/verified.json", '{"version": 99}\n', "concurrent manifest edit")
            manifest.write_text('{"version": 3}\n', encoding="utf-8")
            prev_remote = run_git(bare, "rev-parse", f"refs/heads/{pr_publish.DEFAULT_PR_BRANCH}")
            with self.assertRaisesRegex(RuntimeError, "changed on origin/main"):
                pr_publish.publish_promotion_pr(manifest, pr_body, promoted_summary="strata v0.2.41", repo="evolocal/inferyard", runner=hybrid_runner)
            self.assertEqual(run_git(bare, "rev-parse", f"refs/heads/{pr_publish.DEFAULT_PR_BRANCH}"), prev_remote)


if __name__ == "__main__":
    unittest.main()
