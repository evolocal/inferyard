"""Property-based regression tests for engine_gate PR publishing, issue lifecycle, healer, and prefetch cache."""

from __future__ import annotations

import hashlib
import json
import random
import subprocess
import sys
import tempfile
import unittest
from datetime import UTC, datetime, timedelta
from pathlib import Path
from types import TracebackType
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))

type _JsonVal = str | int | float | bool | None | list[_JsonVal] | dict[str, _JsonVal]

_ALPHA = "abcdefghijklmnopqrstuvwxyz0123456789"


def _rand_token(rng: random.Random, lo: int = 4, hi: int = 10) -> str:
    return "".join(rng.choice(_ALPHA) for _ in range(rng.randint(lo, hi)))


def _rand_case(rng: random.Random, text: str) -> str:
    return "".join(ch.upper() if rng.random() < 0.5 else ch.lower() for ch in text)


def _cp(cmd: list[str], stdout: str = "", stderr: str = "", returncode: int = 0) -> subprocess.CompletedProcess[str]:
    return subprocess.CompletedProcess(cmd, returncode, stdout, stderr)


def _iso(dt: datetime) -> str:
    return dt.astimezone(UTC).strftime("%Y-%m-%dT%H:%M:%SZ")


class _FakeClosedSock:
    def __init__(self, *, closed: bool) -> None:
        self._closed = closed
        self.timeouts: list[float] = []

    def fileno(self) -> int:
        return -1 if self._closed else 7

    def settimeout(self, val: float) -> None:
        if self._closed:
            raise OSError(9, "Bad file descriptor")
        self.timeouts.append(val)


class _FakeStreamResp:
    def __init__(self, chunks: list[bytes], sock: _FakeClosedSock, on_read: list[int] | None = None) -> None:
        self._chunks = list(chunks)
        self._on_read = on_read
        self.fp = type("_FP", (), {"raw": type("_Raw", (), {"_sock": sock})()})()

    def read1(self, _: int = -1) -> bytes:
        if self._on_read is not None:
            self._on_read[0] += 1
        return self._chunks.pop(0) if self._chunks else b""

    read = read1

    def __enter__(self) -> _FakeStreamResp:
        return self

    def __exit__(self, *_: type[BaseException] | BaseException | TracebackType | None) -> None:
        return None


class TestPropEngineGateLifecycle(unittest.TestCase):
    def test_prop_p15_checkout_latest_base_fail_closed_on_drift(self) -> None:
        from engine_gate import pr_publish

        seed = 20260015
        rng = random.Random(seed)
        for trial in range(60):
            base_branch = rng.choice(("main", "release", f"base-{_rand_token(rng, 3, 6)}"))
            branch = f"chore/engine-gate-{_rand_token(rng, 4, 7)}"
            manifest_path = Path(f"engines/verified-{trial}.json")
            base_ref = f"refs/remotes/origin/{base_branch}"
            orig_head = "".join(rng.choice("0123456789abcdef") for _ in range(40))
            base_sha = orig_head if trial % 3 == 0 else "".join(rng.choice("0123456789abcdef") for _ in range(40))
            drift_rc = rng.choice((1, 2, 128))
            calls: list[list[str]] = []

            def drift_runner(
                cmd: list[str],
                _calls: list[list[str]] = calls,
                _orig_head: str = orig_head,
                _base_ref: str = base_ref,
                _base_sha: str = base_sha,
                _manifest_path: Path = manifest_path,
                _drift_rc: int = drift_rc,
            ) -> subprocess.CompletedProcess[str]:
                _calls.append(cmd)
                if cmd == ["git", "rev-parse", "HEAD"]:
                    return _cp(cmd, _orig_head + "\n")
                if cmd == ["git", "rev-parse", _base_ref]:
                    return _cp(cmd, _base_sha + "\n")
                if cmd[:3] == ["git", "diff", "--quiet"] and str(_manifest_path) in cmd:
                    return _cp(cmd, "", "manifest drifted", _drift_rc)
                if cmd[:3] == ["git", "diff", "--cached"]:
                    return _cp(cmd, "", "", 1)
                if cmd[:3] == ["gh", "pr", "list"]:
                    return _cp(cmd, "[]")
                if cmd[:3] == ["gh", "pr", "create"]:
                    return _cp(cmd, "https://github.com/evolocal/inferyard/pull/999\n")
                return _cp(cmd, "")

            ctx = f"seed={seed} trial={trial} base={base_branch} drift_rc={drift_rc}"
            with self.assertRaises(RuntimeError, msg=f"drift must fail closed: {ctx}"):
                pr_publish.publish_promotion_pr(
                    manifest_path, Path(f"/tmp/pr-body-{trial}.md"), promoted_summary="strata v1",
                    branch=branch, base_branch=base_branch, repo="evolocal/inferyard", runner=drift_runner,
                )
            self.assertFalse(any(c[:3] == ["git", "checkout", "-B"] for c in calls), msg=ctx)
            self.assertFalse(any(c[:2] == ["git", "commit"] for c in calls), msg=ctx)
            self.assertFalse(any(c[:2] == ["git", "push"] for c in calls), msg=ctx)

            if hasattr(pr_publish, "_checkout_latest_base_for_manifest"):
                clean_calls: list[list[str]] = []
                rebased: list[Path] = []

                def clean_runner(
                    cmd: list[str],
                    _clean_calls: list[list[str]] = clean_calls,
                    _orig_head: str = orig_head,
                    _base_ref: str = base_ref,
                    _base_sha: str = base_sha,
                ) -> subprocess.CompletedProcess[str]:
                    _clean_calls.append(cmd)
                    if cmd == ["git", "rev-parse", "HEAD"]:
                        return _cp(cmd, _orig_head + "\n")
                    if cmd == ["git", "rev-parse", _base_ref]:
                        return _cp(cmd, _base_sha + "\n")
                    return _cp(cmd, "")

                pr_publish._checkout_latest_base_for_manifest(
                    manifest_path, branch=branch, base_branch=base_branch,
                    runner=clean_runner, on_rebased=rebased.append,
                )
                self.assertIn(["git", "checkout", "-B", branch, base_ref], clean_calls, msg=ctx)
                self.assertEqual(rebased, [manifest_path] if orig_head != base_sha else [], msg=ctx)

    def test_prop_p17b_single_active_blocked_issue_sync(self) -> None:
        from engine_gate import healer
        from engine_gate.diagnose import ACTION_BLOCK_AND_REPORT, CLASS_UPSTREAM_CRASH, FailureDiagnosis

        seed = 20260172
        rng = random.Random(seed)
        tracks = ("strata", "polystrata", "llama-cpp-upstream", "vllm", "ninfer")

        for trial in range(60):
            track = rng.choice(tracks)
            other_track = rng.choice([t for t in tracks if t != track])
            cand_ver = f"v0.{rng.randint(1, 9)}.{rng.randint(10, 99)}"
            fp = "".join(rng.choice("0123456789abcdef") for _ in range(12))
            nums = sorted(rng.sample(range(100, 950), k=rng.randint(2, 5)))
            existing: list[dict[str, _JsonVal]] = []
            for idx, num in enumerate(nums):
                old_ver = f"v0.1.{idx}"
                body = (
                    f"<!-- engine-gate-track:{track} -->\n<!-- engine-gate-fp:old{idx} -->\n<!-- engine-gate-version:{old_ver} -->"
                    if idx % 2 == 0
                    else f"<!-- engine-gate-fp:legacy{idx} -->\nlegacy"
                )
                existing.append({
                    "number": num, "title": f"[engine-gate] {track} {old_ver} blocked (auto_heal)",
                    "body": body, "updatedAt": "2026-12-23T01:00:00Z",
                })
            existing.extend([
                {
                    "number": max(nums) + 10, "title": f"[engine-gate] {other_track} v1.0 blocked (auto_heal)",
                    "body": f"<!-- engine-gate-track:{other_track} -->\n<!-- engine-gate-fp:otherfp -->",
                    "updatedAt": "2026-12-23T01:00:00Z",
                },
                {
                    "number": max(nums) + 20, "title": f"Human discussion about {track}",
                    "body": "no automation markers here", "updatedAt": "2026-12-23T01:00:00Z",
                },
            ])
            rng.shuffle(existing)

            diag = FailureDiagnosis(
                track, track, cand_ver, "linux/amd64:cuda", "prepare", CLASS_UPSTREAM_CRASH,
                ACTION_BLOCK_AND_REPORT, "segfault", "2026-12-23T02:00:00Z", (),
            )
            task = healer.HealTask(
                track, track, "v0.0.1", cand_ver, ACTION_BLOCK_AND_REPORT,
                ("linux/amd64:cuda: prepare FAIL",), (diag,), (), (), fp,
            )
            calls: list[list[str]] = []

            def fake_runner(
                cmd: list[str], _calls: list[list[str]] = calls, _existing: list[dict[str, _JsonVal]] = existing
            ) -> subprocess.CompletedProcess[str]:
                _calls.append(cmd)
                return _cp(cmd, json.dumps(_existing)) if cmd[:3] == ["gh", "issue", "list"] else _cp(cmd, "")

            healer.report_blocked_issues([task], repo="evolocal/inferyard", dry_run=False, runner=fake_runner)
            ctx = f"seed={seed} trial={trial} track={track} nums={nums}"
            closed = [int(c[3]) for c in calls if c[:3] == ["gh", "issue", "close"]]
            edited = [c for c in calls if c[:3] == ["gh", "issue", "edit"]]
            self.assertEqual(closed, nums[:-1], msg=f"must close older duplicates only: {ctx}")
            self.assertEqual([c for c in calls if c[:3] == ["gh", "issue", "create"]], [], msg=ctx)
            self.assertEqual([int(c[3]) for c in edited], [nums[-1]], msg=ctx)
            self.assertEqual([int(c[3]) for c in calls if c[:3] == ["gh", "issue", "comment"]], [nums[-1]], msg=ctx)
            new_body = edited[0][edited[0].index("--body") + 1]
            self.assertIn(f"<!-- engine-gate-track:{track} -->", new_body, msg=ctx)
            self.assertIn(f"<!-- engine-gate-fp:{fp} -->", new_body, msg=ctx)
            self.assertIn(f"<!-- engine-gate-version:{cand_ver} -->", new_body, msg=ctx)

            calls.clear()
            unchanged = [{
                "number": nums[-1], "title": f"[engine-gate] {track} {cand_ver} blocked ({ACTION_BLOCK_AND_REPORT.lower()})",
                "body": new_body, "updatedAt": "2026-12-23T02:05:00Z",
            }]
            actions2 = healer.report_blocked_issues(
                [task], repo="evolocal/inferyard", dry_run=False,
                runner=lambda cmd, _calls=calls, _unchanged=unchanged: (_calls.append(cmd), _cp(cmd, json.dumps(_unchanged)))[1],
            )
            self.assertEqual(actions2, [f"unchanged #{nums[-1]} (engine-gate-fp:{fp})"], msg=ctx)
            self.assertEqual([c[:3] for c in calls], [["gh", "issue", "list"]], msg=ctx)

    def test_prop_p17b_collect_and_resolve_healed_issues_guards(self) -> None:
        from engine_gate import healer
        from engine_gate.models import (
            REQUIRED_STAGES, STATUS_PASS, ArtifactSpec, Attestation, BuildSpec,
            EngineFamilySpec, ReleaseSpec, UpstreamSpec, VerificationSpec, VerifiedCatalog,
        )
        from engine_gate.promote import evaluate_promotion

        self.assertTrue(hasattr(healer, "collect_verified_tracks"), msg="collect_verified_tracks missing")
        self.assertTrue(hasattr(healer, "resolve_healed_issues"), msg="resolve_healed_issues missing")

        seed = 20260173
        rng = random.Random(seed)
        base_now = datetime(2026, 12, 24, 12, 0, 0, tzinfo=UTC)

        for trial in range(60):
            sha_old = hashlib.sha256(f"old-{trial}".encode()).hexdigest()
            sha_new = hashlib.sha256(f"new-{trial}".encode()).hexdigest()
            sha_base = hashlib.sha256(f"base-{trial}".encode()).hexdigest()

            def _mk_rel(track: str, ver: str, sha: str, status: str) -> ReleaseSpec:
                art = ArtifactSpec(f"{track}-a", track, f"{track}-{ver}", "darwin/arm64", "engine", f"{track}.tgz", "https://example.invalid/a.tgz", sha, 100, False)
                bld = BuildSpec(f"{track}-b", "darwin/arm64", "metal", "metal", "direct_download", True, artifacts=(art,))
                return ReleaseSpec(
                    track, track, f"{track}-{ver}", ver, ver, "official", "stable",
                    "https://example.invalid/r", "0.1.0", UpstreamSpec("pinned_manual"),
                    VerificationSpec(status, _iso(base_now), ("darwin/arm64",)), (bld,),
                )

            rel_p_old = _mk_rel("omlx", "0.1.0", sha_old, "verified")
            rel_p_new = _mk_rel("omlx", f"0.2.{trial}", sha_new, "pending")
            rel_b = _mk_rel("mlx-lm", f"1.0.{trial}", sha_base, "verified")
            rt = ArtifactSpec("rt", "rt", "rt-1", "linux/amd64", "runtime", "rt.tgz", "https://example.invalid/rt", sha_old, 10, False)
            base_cat = VerifiedCatalog(
                1, _iso(base_now), "https://mirror.invalid", {"rt": rt},
                {
                    "omlx": EngineFamilySpec("omlx", "oMLX", "directory", "https://example.invalid", "https://example.invalid", (rel_p_old,)),
                    "mlx-lm": EngineFamilySpec("mlx-lm", "MLX", "directory", "https://example.invalid", "https://example.invalid", (rel_b,)),
                },
            )
            cand_cat = VerifiedCatalog(
                1, _iso(base_now), "https://mirror.invalid", {"rt": rt},
                {
                    "omlx": EngineFamilySpec("omlx", "oMLX", "directory", "https://example.invalid", "https://example.invalid", (rel_p_new,)),
                    "mlx-lm": EngineFamilySpec("mlx-lm", "MLX", "directory", "https://example.invalid", "https://example.invalid", (rel_b,)),
                },
            )
            t_verified = base_now - timedelta(minutes=rng.randint(10, 120))
            stages = {s: STATUS_PASS for s in REQUIRED_STAGES}
            atts = [
                Attestation("darwin/arm64", STATUS_PASS, _iso(t_verified), "local-darwin-arm64", stages, "omlx", "omlx", rel_p_new.version, "darwin", "arm64", "Metal", "m", sha_new, 50.0, 2.0),
                Attestation("darwin/arm64", STATUS_PASS, _iso(t_verified), "local-darwin-arm64", stages, "mlx-lm", "mlx-lm", rel_b.version, "darwin", "arm64", "Metal", "m", sha_base, 50.0, 2.0),
            ]
            promo = evaluate_promotion(base_cat, cand_cat, atts, now=base_now)
            pr_merged, block_base = (trial % 2 == 0), (trial % 3 == 0)
            resolved = healer.collect_verified_tracks(
                base_cat, promo, atts,
                blocked_tracks={"mlx-lm"} if block_base else set(), awaiting_tracks=set(),
                pr_merged=pr_merged, now=base_now,
            )
            ctx = f"seed={seed} trial={trial} pr_merged={pr_merged} block_base={block_base}"
            names = {(r.track, r.kind) for r in resolved}
            self.assertEqual(("omlx", "promoted") in names, pr_merged, msg=ctx)
            self.assertEqual(("mlx-lm", "baseline") in names, not block_base, msg=ctx)

            ver_item = healer.ResolvedTrack("strata", rng.choice(("baseline", "promoted")), "v2.0", "v1.0", _iso(t_verified))
            older_ts = _iso(t_verified - timedelta(minutes=rng.randint(1, 60)))
            newer_ts = _iso(t_verified + timedelta(minutes=rng.randint(1, 60)))
            issues = [
                {"number": 101, "title": "[engine-gate] strata v2.0 blocked (auto_heal)", "body": "<!-- engine-gate-track:strata -->\n<!-- engine-gate-fp:a -->\n<!-- engine-gate-version:v2.0 -->", "updatedAt": older_ts},
                {"number": 102, "title": "[engine-gate] strata v2.0 blocked (auto_heal)", "body": "<!-- engine-gate-track:strata -->\n<!-- engine-gate-fp:b -->\n<!-- engine-gate-version:v2.0 -->", "updatedAt": newer_ts},
                {"number": 103, "title": "[engine-gate] strata v9.9 blocked (auto_heal)", "body": "<!-- engine-gate-track:strata -->\n<!-- engine-gate-fp:c -->\n<!-- engine-gate-version:v9.9 -->", "updatedAt": older_ts},
                {"number": 104, "title": "Human strata bug", "body": "not managed", "updatedAt": older_ts},
            ]
            close_nums: list[int] = []

            def resolve_runner(
                cmd: list[str], _issues: list[dict[str, _JsonVal]] = issues, _close_nums: list[int] = close_nums
            ) -> subprocess.CompletedProcess[str]:
                if cmd[:3] == ["gh", "issue", "list"]:
                    return _cp(cmd, json.dumps(_issues))
                if cmd[:3] == ["gh", "issue", "close"]:
                    _close_nums.append(int(cmd[3]))
                return _cp(cmd, "")

            healer.resolve_healed_issues([ver_item], repo="evolocal/inferyard", dry_run=False, runner=resolve_runner)
            self.assertNotIn(102, close_nums, msg=f"stale rerun closed newer issue: {ctx}")
            self.assertNotIn(104, close_nums, msg=f"unmanaged issue closed: {ctx}")
            self.assertEqual(close_nums, [101] if ver_item.kind == "baseline" else [101, 103], msg=ctx)

    def test_prop_p20_evaluate_commit_checks_bot_anti_recursion(self) -> None:
        from engine_gate import pr_publish

        seed = 20260020
        rng = random.Random(seed)
        sha = "a" * 40

        def _eval(wf_runs: list[dict[str, _JsonVal]], check_runs: list[dict[str, _JsonVal]], statuses: list[dict[str, _JsonVal]]) -> tuple[str, str]:
            def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
                ep = cmd[2]
                if "/actions/runs" in ep:
                    return _cp(cmd, json.dumps({"workflow_runs": wf_runs}))
                if "/check-runs" in ep:
                    return _cp(cmd, json.dumps({"check_runs": check_runs}))
                return _cp(cmd, json.dumps({"statuses": statuses}))

            return pr_publish._evaluate_commit_checks("evolocal/inferyard", sha, runner=fake_runner)

        for trial in range(80):
            count = rng.randint(1, 6)
            bot_runs: list[dict[str, _JsonVal]] = [
                {
                    "name": f"wf-{i}", "status": "completed",
                    "conclusion": _rand_case(rng, "action_required"),
                    "triggering_actor": {"login": _rand_case(rng, "github-actions[bot]")},
                }
                for i in range(count)
            ]
            state, _ = _eval(bot_runs, [], [])
            ctx = f"seed={seed} trial={trial} count={count}"
            self.assertEqual(state, "none", msg=f"all-bot action_required with 0 check-runs must be none: {ctx}")

            human_runs = [dict(r) for r in bot_runs if isinstance(r, dict)]
            victim = rng.randrange(count)
            if trial % 2 == 0:
                human_runs[victim]["triggering_actor"] = {"login": f"human-{_rand_token(rng)}"}
            else:
                human_runs[victim].pop("triggering_actor", None)
            self.assertEqual(_eval(list(human_runs), [], [])[0], "failed", msg=f"non-bot must fail: {ctx}")

            mixed = [dict(r) for r in bot_runs if isinstance(r, dict)]
            mixed[rng.randrange(count)]["conclusion"] = rng.choice(("failure", "timed_out", "cancelled"))
            self.assertEqual(_eval(list(mixed), [], [])[0], "failed", msg=f"real failure must fail: {ctx}")

            cr_state, _ = _eval(bot_runs, [{"name": "ci", "status": "completed", "conclusion": "failure"}], [])
            self.assertEqual(cr_state, "failed", msg=f"failing check-run must block: {ctx}")

    def test_prop_p21_prefetch_import_and_streaming_deadline(self) -> None:
        from engine_gate import cache

        seed = 20260021
        rng = random.Random(seed)

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for trial in range(50):
                src_dir = root / f"src-{trial}"
                cache_dir = root / f"dst-{trial}"
                good_payload = rng.randbytes(rng.randint(16, 512))
                good_sha = hashlib.sha256(good_payload).hexdigest()
                good_name = f"eng-{_rand_token(rng, 4, 8)}.tar.gz"
                good_file = src_dir / "artifacts" / good_sha / good_name
                good_file.parent.mkdir(parents=True, exist_ok=True)
                good_file.write_bytes(good_payload)

                bad_sha = hashlib.sha256(f"bad-{trial}".encode()).hexdigest()
                bad_file = src_dir / "artifacts" / bad_sha / "tampered.tar.gz"
                bad_file.parent.mkdir(parents=True, exist_ok=True)
                bad_file.write_bytes(b"WRONG-BYTES")
                (src_dir / "artifacts" / good_sha / ".hidden.tar.gz").write_bytes(good_payload)

                invalid_dir = src_dir / "artifacts" / f"not-a-sha-{trial}"
                invalid_dir.mkdir(parents=True, exist_ok=True)
                (invalid_dir / "x.tar.gz").write_bytes(good_payload)

                sym_sha = hashlib.sha256(f"sym-{trial}".encode()).hexdigest()
                sym_dir = src_dir / "artifacts" / sym_sha
                sym_dir.mkdir(parents=True, exist_ok=True)
                (sym_dir / "link.tar.gz").symlink_to(good_file)

                ctx = f"seed={seed} trial={trial}"
                self.assertEqual(cache.import_prefetched_artifacts(src_dir, cache_dir), 1, msg=ctx)
                self.assertEqual((cache_dir / "artifacts" / good_sha / good_name).read_bytes(), good_payload, msg=ctx)
                self.assertFalse((cache_dir / "artifacts" / bad_sha / "tampered.tar.gz").exists(), msg=ctx)
                self.assertFalse((cache_dir / "artifacts" / sym_sha / "link.tar.gz").exists(), msg=ctx)
                self.assertEqual(cache.import_prefetched_artifacts(src_dir, cache_dir), 1, msg=ctx)

                sym_src = root / f"sym-src-{trial}"
                sym_src.mkdir()
                (sym_src / "artifacts").symlink_to(src_dir / "artifacts")
                self.assertEqual(cache.import_prefetched_artifacts(sym_src, root / f"dst-sym-{trial}"), 0, msg=ctx)

                sym_dst = root / f"sym-dst-{trial}"
                sym_dst.mkdir()
                real_art = root / f"real-art-{trial}"
                real_art.mkdir()
                (sym_dst / "artifacts").symlink_to(real_art)
                self.assertEqual(cache.import_prefetched_artifacts(src_dir, sym_dst), 0, msg=ctx)

            for trial in range(50):
                payload_chunks = [rng.randbytes(rng.randint(8, 64)) for _ in range(rng.randint(2, 5))]
                closed_sock = _FakeClosedSock(closed=True)
                dest_closed = root / f"dl-closed-{trial}.bin"
                with patch.object(cache.urllib.request, "urlopen", return_value=_FakeStreamResp(payload_chunks, closed_sock)):
                    cache._default_download("https://example.invalid/a.bin", dest_closed, {}, 5.0)
                self.assertEqual(dest_closed.read_bytes(), b"".join(payload_chunks), msg=f"closed sock trial={trial}")
                self.assertEqual(closed_sock.timeouts, [], msg=f"must skip settimeout when fileno<0 trial={trial}")

                tick = [0.0]

                def fake_mono(_tick: list[float] = tick) -> float:
                    val = _tick[0]
                    _tick[0] += 0.2
                    return val

                dest_to = root / f"dl-to-{trial}.bin"
                with patch.object(
                    cache.urllib.request, "urlopen", return_value=_FakeStreamResp([b"chunk"] * 10, _FakeClosedSock(closed=False))
                ), patch.object(cache.time, "monotonic", side_effect=fake_mono):
                    with self.assertRaises(TimeoutError, msg=f"streaming deadline must abort trial={trial}"):
                        cache._default_download("https://example.invalid/slow.bin", dest_to, {}, 0.3)

    def test_prop_p22c_healer_private_tmp_repro_dedup(self) -> None:
        from engine_gate import healer
        from engine_gate.diagnose import ACTION_BLOCK_AND_REPORT, CLASS_UPSTREAM_CRASH, FailureDiagnosis

        seed = 20260223
        rng = random.Random(seed)
        for trial in range(80):
            base_paths = [f"/tmp/gate-{_rand_token(rng, 4, 8)}/{_rand_token(rng, 3, 6)}.json" for _ in range(rng.randint(1, 3))]
            cmds: list[str] = []
            for p in base_paths:
                cmds.append(f"mise exec -- python tools/engine_gate/runner.py --manifest /private{p} --track strata")
                cmds.append(f"mise exec -- python tools/engine_gate/runner.py --manifest {p} --track strata")
            rng.shuffle(cmds)

            diags = [
                FailureDiagnosis(
                    "strata", "strata", "v0.2.37", f"target-{i}", "prepare", CLASS_UPSTREAM_CRASH,
                    ACTION_BLOCK_AND_REPORT, f"err-{_rand_token(rng)}", "2026-12-22T15:00:00Z", (), repro_command=cmd,
                )
                for i, cmd in enumerate(cmds)
            ]
            task = healer._build_heal_task(
                track="strata", family="strata", old_version="v0.2.26", candidate_version="v0.2.37",
                reasons=("prepare failed",), diagnoses=diags,
            )
            ctx = f"seed={seed} trial={trial} base_paths={base_paths!r}"
            self.assertEqual(len(task.repro_commands), len(base_paths), msg=ctx)
            self.assertTrue(all("/private/tmp/" not in c for c in task.repro_commands), msg=ctx)

            raw_task = healer.HealTask(
                "strata", "strata", "v0.2.26", "v0.2.37", ACTION_BLOCK_AND_REPORT,
                ("prepare failed",), (diags[0],), (), tuple(cmds), "abcdef123456",
            )
            bodies: list[str] = []

            def fake_runner(cmd: list[str], _bodies: list[str] = bodies) -> subprocess.CompletedProcess[str]:
                if cmd[:3] == ["gh", "issue", "list"]:
                    return _cp(cmd, "[]")
                if "--body" in cmd:
                    _bodies.append(cmd[cmd.index("--body") + 1])
                return _cp(cmd, "https://github.com/evolocal/inferyard/issues/999\n")

            healer.report_blocked_issues([raw_task], dry_run=False, runner=fake_runner)
            self.assertEqual(len(bodies), 1, msg=ctx)
            self.assertIn("### Diagnosis", bodies[0], msg=ctx)
            self.assertNotIn("/private/tmp/", bodies[0], msg=ctx)
            self.assertEqual(bodies[0].count("```bash"), len(base_paths), msg=ctx)


if __name__ == "__main__":
    unittest.main()
