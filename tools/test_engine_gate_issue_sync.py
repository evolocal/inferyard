"""Offline unit tests for single-active engine-gate issue sync and fail-closed auto-close."""

from __future__ import annotations

import json
import subprocess
import sys
import unittest
from dataclasses import replace
from datetime import UTC, datetime
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

from engine_gate._util import DEFAULT_MANIFEST_PATH
from engine_gate.diagnose import ACTION_FIX_ENV_FIXTURE, CLASS_MISSING_FIXTURE, FailureDiagnosis
from engine_gate.healer import HealTask, report_blocked_issues
from engine_gate.issue_sync import ResolvedTrack, collect_verified_tracks, resolve_healed_issues
from engine_gate.manifest import load_catalog
from engine_gate.models import REQUIRED_STAGES, STATUS_PASS, Attestation, ReleaseSpec, VerificationSpec
from engine_gate.promote import evaluate_promotion

_SHA_A = "a" * 64


def _cp(stdout: str = "", stderr: str = "", returncode: int = 0) -> subprocess.CompletedProcess[str]:
    return subprocess.CompletedProcess(["gh"], returncode, stdout, stderr)


def _pass_att(rel: ReleaseSpec, target: str, sha: str, tested_at: str) -> Attestation:
    return Attestation(
        target=target, status=STATUS_PASS, tested_at=tested_at, runner="test-host",
        stages={s: STATUS_PASS for s in REQUIRED_STAGES}, track=rel.track, family=rel.family,
        version=rel.version, os="darwin", arch="arm64", gpu="Metal", model="fixture",
        artifact_sha256=sha, tok_per_sec=100.0, elapsed_s=3.0,
    )


def _strata_task(version: str = "v0.2.39", fp: str = "fp39aaaaaaaa") -> HealTask:
    diag = FailureDiagnosis(
        track="strata", family="strata", version=version, target="linux/amd64:cuda",
        failed_stage="prepare", failure_class=CLASS_MISSING_FIXTURE, recommended_action=ACTION_FIX_ENV_FIXTURE,
        reason="prepare: strata requires a model fixture", captured_at="2026-12-23T02:00:00Z",
        suspect_files=(),
    )
    return HealTask(
        track="strata", family="strata", old_version="v0.2.26", candidate_version=version,
        action=ACTION_FIX_ENV_FIXTURE, reasons=("linux/amd64:cuda: required stage 'prepare' is 'FAIL'",),
        diagnoses=(diag,), suspect_files=(), repro_commands=(), fingerprint=fp,
    )


class TestEngineGateIssueSync(unittest.TestCase):
    def test_report_blocked_issues_updates_single_active_issue_and_closes_duplicates(self) -> None:
        calls: list[list[str]] = []
        existing = [
            {
                "number": 727, "title": "[engine-gate] strata v0.2.37 blocked (block_and_report)",
                "body": "<!-- engine-gate-fp:old37 -->\nold", "updatedAt": "2026-12-22T07:09:09Z",
            },
            {
                "number": 744, "title": "[engine-gate] strata v0.2.38 blocked (auto_heal)",
                "body": "<!-- engine-gate-fp:old38 -->\nold", "updatedAt": "2026-12-23T00:45:20Z",
            },
            {
                "number": 746, "title": "[engine-gate] strata v0.2.38 blocked (fix_env_fixture)",
                "body": "<!-- engine-gate-fp:old38b -->\nold", "updatedAt": "2026-12-23T01:32:38Z",
            },
            {
                "number": 750, "title": "[engine-gate] polystrata v0.2.20 blocked (fix_env_fixture)",
                "body": "<!-- engine-gate-fp:poly -->\nother track", "updatedAt": "2026-12-23T01:32:38Z",
            },
            {
                "number": 751, "title": "strata manual investigation",
                "body": "human issue without marker", "updatedAt": "2026-12-23T01:32:38Z",
            },
        ]

        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            calls.append(cmd)
            if cmd[:3] == ["gh", "issue", "list"]:
                return _cp(json.dumps(existing))
            return _cp("")

        actions = report_blocked_issues([_strata_task("v0.2.39", "fp39aaaaaaaa")], repo="evolocal/inferyard", dry_run=False, runner=fake_runner)
        self.assertTrue(any("closed duplicate #727 -> #746" in a for a in actions))
        self.assertTrue(any("closed duplicate #744 -> #746" in a for a in actions))
        self.assertTrue(any("commented #746" in a for a in actions))
        closed_nums = [c[3] for c in calls if c[:3] == ["gh", "issue", "close"]]
        self.assertEqual(closed_nums, ["727", "744"])
        edit_cmds = [c for c in calls if c[:3] == ["gh", "issue", "edit"]]
        self.assertEqual(len(edit_cmds), 1)
        self.assertEqual(edit_cmds[0][3], "746")
        self.assertIn("<!-- engine-gate-track:strata -->", edit_cmds[0][edit_cmds[0].index("--body") + 1])

        # Second run with identical version/action/fingerprint skips redundant edits and comments.
        calls.clear()
        unchanged_issue = [{
            "number": 746,
            "title": "[engine-gate] strata v0.2.39 blocked (fix_env_fixture)",
            "body": "<!-- engine-gate-track:strata -->\n<!-- engine-gate-fp:fp39aaaaaaaa -->\n<!-- engine-gate-version:v0.2.39 -->\n",
            "updatedAt": "2026-12-23T02:00:00Z",
        }]
        actions2 = report_blocked_issues(
            [_strata_task("v0.2.39", "fp39aaaaaaaa")],
            repo="evolocal/inferyard", dry_run=False,
            runner=lambda cmd: (calls.append(cmd), _cp(json.dumps(unchanged_issue)))[1],
        )
        self.assertEqual(actions2, ["unchanged #746 (engine-gate-fp:fp39aaaaaaaa)"])
        self.assertEqual([c[:3] for c in calls], [["gh", "issue", "list"]])

    def test_collect_verified_tracks_requires_pr_merged_for_promotions_and_full_targets_for_baseline(self) -> None:
        base_cat = load_catalog(DEFAULT_MANIFEST_PATH)
        now = datetime(2026, 12, 23, 3, 0, 0, tzinfo=UTC)
        now_iso = "2026-12-23T03:00:00Z"

        omlx_base = base_cat.get_track("omlx")
        omlx_cand = replace(
            omlx_base, id="omlx-0.9.9", version="0.9.9", revision="0.9.9",
            verification=VerificationSpec("pending", now_iso, ("darwin/arm64",), (), ()),
            builds=(replace(omlx_base.builds[0], artifacts=(replace(omlx_base.builds[0].artifacts[0], version="0.9.9", sha256=_SHA_A),)),),
        )
        cand_cat = replace(base_cat, engines={**base_cat.engines, "omlx": replace(base_cat.engines["omlx"], releases=(omlx_cand,))})
        mlx_base = base_cat.get_track("mlx-lm")
        mlx_digest = base_cat.build_verification_digest(mlx_base, mlx_base.builds[0])
        atts = [
            _pass_att(omlx_cand, "darwin/arm64", _SHA_A, now_iso),
            _pass_att(mlx_base, "darwin/arm64", mlx_digest, now_iso),
        ]
        promo = evaluate_promotion(base_cat, cand_cat, atts, now=now)

        # When pr_merged=False (e.g. auto-merge timed out), promoted track omlx must NOT be resolved.
        unmerged = collect_verified_tracks(
            base_cat, promo, atts, blocked_tracks=set(), awaiting_tracks=set(), pr_merged=False, now=now,
        )
        self.assertEqual([(r.track, r.kind) for r in unmerged], [("mlx-lm", "baseline")])

        # When pr_merged=True, promoted track omlx IS resolved while awaiting/blocked tracks are excluded.
        merged = collect_verified_tracks(
            base_cat, promo, atts, blocked_tracks={"strata"}, awaiting_tracks={"mlx-lm"}, pr_merged=True, now=now,
        )
        self.assertEqual([(r.track, r.kind, r.version) for r in merged], [("omlx", "promoted", "0.9.9")])

        # Stale attestation tested 2h earlier must use tested_at (not now) so a 1h-old issue is NOT closed.
        older_iso = "2026-12-23T01:00:00Z"
        stale_atts = [
            _pass_att(omlx_cand, "darwin/arm64", _SHA_A, older_iso),
            _pass_att(mlx_base, "darwin/arm64", mlx_digest, older_iso),
        ]
        stale_promo = evaluate_promotion(base_cat, cand_cat, stale_atts, now=now)
        stale_resolved = collect_verified_tracks(
            base_cat, stale_promo, stale_atts, blocked_tracks=set(), awaiting_tracks=set(), pr_merged=True, now=now,
        )
        self.assertEqual({r.track: r.verified_at for r in stale_resolved}, {"omlx": older_iso, "mlx-lm": older_iso})
        newer_issues = {
            "omlx": [{
                "number": 810, "title": "[engine-gate] omlx 0.9.10 blocked (auto_heal)",
                "body": "<!-- engine-gate-track:omlx -->\n<!-- engine-gate-fp:fp10 -->\n<!-- engine-gate-version:0.9.10 -->",
                "updatedAt": "2026-12-23T02:00:00Z",
            }],
            "mlx-lm": [{
                "number": 811, "title": f"[engine-gate] mlx-lm {mlx_base.version} blocked (auto_heal)",
                "body": f"<!-- engine-gate-track:mlx-lm -->\n<!-- engine-gate-fp:fpmlx -->\n<!-- engine-gate-version:{mlx_base.version} -->",
                "updatedAt": "2026-12-23T02:00:00Z",
            }],
        }
        stale_calls: list[list[str]] = []

        def _stale_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            stale_calls.append(cmd)
            if cmd[:3] == ["gh", "issue", "list"]:
                q = cmd[cmd.index("--search") + 1]
                return _cp(json.dumps(newer_issues["omlx"] if "omlx" in q else newer_issues["mlx-lm"]))
            return _cp("")

        resolve_healed_issues(stale_resolved, repo="evolocal/inferyard", dry_run=False, runner=_stale_runner)
        self.assertEqual([c for c in stale_calls if c[:3] == ["gh", "issue", "close"]], [])

    def test_strata_cuda_min_vram_skips_low_vram_hosts_while_allowing_metal_and_high_vram_cuda(self) -> None:
        from engine_gate.engines import plan_track_runs
        from engine_gate.models import HostCapabilities, STATUS_SKIPPED_UNSUPPORTED

        cat = load_catalog(DEFAULT_MANIFEST_PATH)
        strata_rel = cat.get_track("strata")
        self.assertEqual(strata_rel.verification.required_targets, ("darwin/arm64",))
        self.assertIn("linux/amd64:cuda", strata_rel.verification.optional_targets)

        mac_host = HostCapabilities("darwin", "arm64", "darwin/arm64", True, False, "", 0, "", None, "local-darwin-arm64")
        mac_plans, mac_skipped = plan_track_runs(cat, mac_host, tracks=("strata",))
        self.assertEqual([(p.track, p.target) for p in mac_plans], [("strata", "darwin/arm64")])
        self.assertEqual(mac_skipped, [])

        mx550 = HostCapabilities("linux", "amd64", "linux/amd64", False, True, "NVIDIA GeForce MX550", 2048, "", None, "local-linux-amd64")
        mx_plans, mx_skipped = plan_track_runs(cat, mx550, tracks=("strata",))
        self.assertEqual(mx_plans, [])
        self.assertEqual(len(mx_skipped), 1)
        self.assertEqual(mx_skipped[0].status, STATUS_SKIPPED_UNSUPPORTED)
        self.assertIn("12288 MiB VRAM", mx_skipped[0].reason)

        rtx4060 = HostCapabilities("windows", "amd64", "windows/amd64", False, True, "NVIDIA GeForce RTX 4060", 8188, "40", None, "local-windows-amd64")
        w_plans, w_skipped = plan_track_runs(cat, rtx4060, tracks=("strata",))
        self.assertEqual(w_plans, [])
        self.assertEqual(len(w_skipped), 1)

        rtx4080 = HostCapabilities("linux", "amd64", "linux/amd64", False, True, "NVIDIA GeForce RTX 4080", 16384, "40", None, "local-linux-amd64")
        hi_plans, hi_skipped = plan_track_runs(cat, rtx4080, tracks=("strata",))
        self.assertEqual([(p.track, p.target) for p in hi_plans], [("strata", "linux/amd64:cuda")])
        self.assertEqual(hi_skipped, [])

    def test_resolve_healed_issues_refuses_stale_rerun_version_mismatch_and_unmanaged_issues(self) -> None:
        calls: list[list[str]] = []
        open_issues = [
            {
                "number": 746, "title": "[engine-gate] strata v0.2.39 blocked (fix_env_fixture)",
                "body": "<!-- engine-gate-track:strata -->\n<!-- engine-gate-fp:fp39 -->\n<!-- engine-gate-version:v0.2.39 -->",
                "updatedAt": "2026-12-23T04:00:00Z",
            },
            {
                "number": 740, "title": "[engine-gate] strata v0.2.26 blocked (auto_heal)",
                "body": "<!-- engine-gate-track:strata -->\n<!-- engine-gate-fp:fp26 -->\n<!-- engine-gate-version:v0.2.26 -->",
                "updatedAt": "2026-12-23T02:00:00Z",
            },
            {
                "number": 741, "title": "User report about strata crash",
                "body": "no managed marker", "updatedAt": "2026-12-23T01:00:00Z",
            },
        ]

        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            calls.append(cmd)
            if cmd[:3] == ["gh", "issue", "list"]:
                return _cp(json.dumps(open_issues))
            return _cp("")

        # 1) Baseline pass on v0.2.26 closes #740 (v0.2.26) ONLY; refuses #746 (v0.2.39) and unmanaged #741.
        baseline_actions = resolve_healed_issues(
            [ResolvedTrack("strata", "baseline", "v0.2.26", "v0.2.26", "2026-12-23T03:00:00Z")],
            repo="evolocal/inferyard", dry_run=False, runner=fake_runner,
        )
        self.assertEqual([c[3] for c in calls if c[:3] == ["gh", "issue", "close"]], ["740"])
        self.assertTrue(any("skipped #746" in a for a in baseline_actions))

        # 2) Stale promotion rerun (v0.2.38 verified at 03:00Z) refuses newer v0.2.39 issue updated at 04:00Z.
        calls.clear()
        stale_actions = resolve_healed_issues(
            [ResolvedTrack("strata", "promoted", "v0.2.38", "v0.2.26", "2026-12-23T03:00:00Z")],
            repo="evolocal/inferyard", dry_run=False, runner=fake_runner,
        )
        self.assertEqual([c[3] for c in calls if c[:3] == ["gh", "issue", "close"]], ["740"])
        self.assertTrue(any("skipped #746" in a for a in stale_actions))

        # 3) Fresh promotion of v0.2.39 (05:00Z) closes #746 cleanly while still ignoring unmanaged #741.
        calls.clear()
        fresh_actions = resolve_healed_issues(
            [ResolvedTrack("strata", "promoted", "v0.2.39", "v0.2.26", "2026-12-23T05:00:00Z")],
            repo="evolocal/inferyard", dry_run=False, runner=fake_runner,
        )
        self.assertEqual([c[3] for c in calls if c[:3] == ["gh", "issue", "close"]], ["740", "746"])
        self.assertTrue(any("closed #746" in a for a in fresh_actions))


if __name__ == "__main__":
    unittest.main()
