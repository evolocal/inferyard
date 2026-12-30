"""Property-based tests for tools/test_changed.py and tools/daily_ops_preflight.py (P-01, P-02, P-05, P-17c, P-19)."""

from __future__ import annotations

import json
import random
import string
import subprocess
import sys
import tempfile
import unittest
from collections import deque
from datetime import UTC, datetime, timedelta, timezone
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import daily_ops_preflight as preflight
import test_changed

type _JsonVal = str | int | float | bool | None | list[_JsonVal] | dict[str, _JsonVal]

_IDENT_CHARS = string.ascii_lowercase + string.digits
_PROTECTED_DOC_PREFIXES = (
    "internal/", "cmd/", "schemas/", "engines/", "studio/internal/", "studio/tests/",
)
_SAFE_DOC_DIRS = ("docs/", "notes/", "report/", "benchmarks/", "models/", "tools/", "")


def _cp(stdout: str = "", stderr: str = "", returncode: int = 0) -> subprocess.CompletedProcess[str]:
    return subprocess.CompletedProcess(["cmd"], returncode, stdout, stderr)


def _rand_token(rng: random.Random, min_len: int = 3, max_len: int = 10) -> str:
    return "".join(rng.choice(_IDENT_CHARS) for _ in range(rng.randint(min_len, max_len)))


def _git(repo: Path, *args: str) -> str:
    cmd = ["git", "-c", "commit.gpgsign=false", "-c", "core.fsync=none", *args]
    proc = subprocess.run(cmd, cwd=repo, capture_output=True, text=True, check=False)
    if proc.returncode != 0:
        raise AssertionError(f"git {' '.join(args)} failed: {proc.stderr or proc.stdout}")
    return proc.stdout.strip()


def _oracle_affected(
    nodes: list[test_changed.GoPackageNode], seeds: set[str]
) -> tuple[list[str], list[str]]:
    by_imp = {n.import_path: n for n in nodes}
    rev: dict[str, set[str]] = {imp: set() for imp in by_imp}
    for imp, node in by_imp.items():
        for dep in node.imports:
            if dep in rev and dep != imp:
                rev[dep].add(imp)
    seen = {s for s in seeds if s in by_imp}
    q: deque[str] = deque(seen)
    while q:
        cur = q.popleft()
        for nxt in rev[cur]:
            if nxt not in seen:
                seen.add(nxt)
                q.append(nxt)
    core = sorted({by_imp[i].rel_pkg for i in seen if by_imp[i].scope == "core" and by_imp[i].rel_pkg != "."})
    studio = sorted({by_imp[i].rel_pkg for i in seen if by_imp[i].scope == "studio"})
    return core, studio


class TestPropScopePlanner(unittest.TestCase):
    def test_prop_p01_docs_only_fast_path_and_protected_prefixes(self) -> None:
        seed = 20260925
        rng = random.Random(seed)
        gov_docs = sorted(test_changed.GOVERNANCE_DOCS)
        with tempfile.TemporaryDirectory() as td:
            repo = Path(td)
            (repo / "go.mod").write_text("module example.com/test\n\ngo 1.24\n", encoding="utf-8")

            for trial in range(80):
                files = [f"{rng.choice(_SAFE_DOC_DIRS)}{_rand_token(rng)}.md" for _ in range(rng.randint(1, 4))]
                if rng.random() < 0.5:
                    files.append(rng.choice(gov_docs))
                rng.shuffle(files)
                plan = test_changed.compute_scope_plan(repo, files, scope_only=True)
                ctx = f"seed={seed} safe_trial={trial} files={files!r}"
                self.assertEqual(plan.fast_path, "docs_only", msg=ctx)
                self.assertFalse(plan.full_ci or plan.run_studio or plan.run_python, msg=ctx)
                self.assertTrue(plan.run_governance, msg=ctx)
                if set(files) & test_changed.GOVERNANCE_DOCS:
                    self.assertTrue(plan.run_core, msg=ctx)
                    self.assertEqual(plan.core_pkgs, ("./internal/governance",), msg=ctx)
                else:
                    self.assertFalse(plan.run_core, msg=ctx)
                    self.assertEqual(plan.core_pkgs, (), msg=ctx)

            for trial in range(80):
                prefix = _PROTECTED_DOC_PREFIXES[trial % len(_PROTECTED_DOC_PREFIXES)]
                protected = f"{prefix}{_rand_token(rng)}/{_rand_token(rng)}.md"
                files = [protected] + [f"{rng.choice(_SAFE_DOC_DIRS)}{_rand_token(rng)}.md" for _ in range(rng.randint(0, 3))]
                rng.shuffle(files)
                plan = test_changed.compute_scope_plan(repo, files, scope_only=True)
                ctx = f"seed={seed} protected_trial={trial} files={files!r}"
                self.assertEqual(plan.fast_path, "none", msg=ctx)

    def test_prop_p01_detect_changed_files_disables_rename_hiding(self) -> None:
        seed = 202609251
        rng = random.Random(seed)
        with tempfile.TemporaryDirectory() as td:
            repo = Path(td)
            _git(repo, "init")
            _git(repo, "config", "user.email", "prop@example.test")
            _git(repo, "config", "user.name", "Prop Test")
            (repo / "go.mod").write_text("module example.com/renames\n\ngo 1.24\n", encoding="utf-8")

            pairs: list[tuple[str, str]] = []
            for trial in range(60):
                prefix = _PROTECTED_DOC_PREFIXES[trial % len(_PROTECTED_DOC_PREFIXES)]
                ext = rng.choice([".go", ".json", ".md"])
                src_rel = f"{prefix}pkg_{trial}/item_{_rand_token(rng)}{ext}"
                dst_rel = f"docs/moved_{trial}_{_rand_token(rng)}.md"
                src_path = repo / src_rel
                src_path.parent.mkdir(parents=True, exist_ok=True)
                body = "\n".join(f"line-{trial}-{k}-{_rand_token(rng, 8, 16)}" for k in range(12)) + "\n"
                src_path.write_text(body, encoding="utf-8")
                pairs.append((src_rel, dst_rel))
            _git(repo, "add", ".")
            _git(repo, "commit", "-m", "seed protected files")
            base_sha = _git(repo, "rev-parse", "HEAD")

            committed_pairs = pairs[:30]
            worktree_pairs = pairs[30:]
            for src_rel, dst_rel in committed_pairs:
                (repo / dst_rel).parent.mkdir(parents=True, exist_ok=True)
                _git(repo, "mv", src_rel, dst_rel)
            _git(repo, "commit", "-m", "rename batch")
            changed_committed = test_changed.detect_changed_files(repo, base_sha)
            for src_rel, dst_rel in committed_pairs:
                ctx = f"seed={seed} mode=committed src={src_rel} dst={dst_rel}"
                self.assertIn(src_rel, changed_committed, msg=ctx)
                self.assertIn(dst_rel, changed_committed, msg=ctx)
            self.assertNotEqual(
                test_changed.compute_scope_plan(repo, changed_committed, scope_only=True).fast_path,
                "docs_only",
            )

            for src_rel, dst_rel in worktree_pairs:
                (repo / dst_rel).parent.mkdir(parents=True, exist_ok=True)
                _git(repo, "mv", src_rel, dst_rel)
            changed_wt = test_changed.detect_changed_files(repo, None)
            for src_rel, dst_rel in worktree_pairs:
                ctx = f"seed={seed} mode=worktree src={src_rel} dst={dst_rel}"
                self.assertIn(src_rel, changed_wt, msg=ctx)
                self.assertIn(dst_rel, changed_wt, msg=ctx)
            self.assertNotEqual(
                test_changed.compute_scope_plan(repo, changed_wt, scope_only=True).fast_path,
                "docs_only",
            )

    def test_prop_p02_reverse_dep_closure_and_full_ci_fail_closed(self) -> None:
        seed = 20260915
        rng = random.Random(seed)
        mod = "example.com/mod"
        for trial in range(80):
            specs: list[tuple[str, str, str, str]] = [(mod, "core", ".", ".")]
            for i in range(rng.randint(2, 9)):
                specs.append((f"{mod}/internal/p{i}", "core", f"./internal/p{i}", f"internal/p{i}"))
            specs.append((f"{mod}/studio", "studio", ".", "studio"))
            for j in range(rng.randint(2, 7)):
                specs.append((f"{mod}/studio/internal/s{j}", "studio", f"./internal/s{j}", f"studio/internal/s{j}"))

            all_imps = [s[0] for s in specs]
            nodes: list[test_changed.GoPackageNode] = []
            for imp, scope, rel_pkg, rel_dir in specs:
                deps = {d for d in all_imps if rng.random() < 0.22}
                if rng.random() < 0.25:
                    deps.add(imp)
                if rng.random() < 0.35:
                    deps.add(f"external.invalid/{_rand_token(rng)}")
                nodes.append(
                    test_changed.GoPackageNode(imp, scope, rel_pkg, rel_dir, tuple(sorted(deps)), (), ())
                )

            graph = test_changed._build_graph_from_nodes(nodes)
            for imp, rev_deps in graph.reverse_deps.items():
                self.assertNotIn(imp, rev_deps, msg=f"seed={seed} trial={trial} self-edge on {imp}")
                self.assertEqual(list(rev_deps), sorted(set(rev_deps)))

            seeds = set(rng.sample(all_imps, k=rng.randint(1, min(4, len(all_imps)))))
            if rng.random() < 0.5:
                seeds.add("unknown.invalid/pkg")
            self.assertEqual(
                test_changed.resolve_affected_packages(graph, seeds),
                _oracle_affected(nodes, seeds),
                msg=f"seed={seed} trial={trial} seeds={seeds!r}",
            )

        full_files = sorted(test_changed.FULL_CI_FILES)
        with tempfile.TemporaryDirectory() as td:
            repo = Path(td)
            for trial in range(60):
                trigger = (
                    full_files[trial % len(full_files)]
                    if trial % 3 != 0
                    else f".pluvy/{_rand_token(rng)}.toml"
                )
                changed = [trigger] + [f"docs/{_rand_token(rng)}.md" for _ in range(rng.randint(0, 3))]
                rng.shuffle(changed)
                plan = test_changed.compute_scope_plan(repo, changed, scope_only=True)
                ctx = f"seed={seed} full_trial={trial} changed={changed!r}"
                self.assertTrue(plan.full_ci, msg=ctx)
                self.assertEqual(plan.fast_path, "none", msg=ctx)
                self.assertTrue(
                    plan.run_core and plan.run_studio and plan.run_python and plan.run_race and plan.run_windows and plan.run_cross,
                    msg=ctx,
                )
            self.assertTrue(test_changed.compute_scope_plan(repo, None, scope_only=True).full_ci)
            self.assertTrue(test_changed.compute_scope_plan(repo, ["docs/a.md"], force_full=True, scope_only=True).full_ci)


class TestPropDailyOpsPreflight(unittest.TestCase):
    def test_prop_p05_preflight_awaiting_runner_and_finalize(self) -> None:
        seed = 20260909
        rng = random.Random(seed)
        fixed_now = datetime(2026, 12, 30, 5, 0, 0, tzinfo=UTC)
        fresh_ts = (fixed_now - timedelta(hours=1)).strftime("%Y-%m-%dT%H:%M:%SZ")

        for trial in range(80):
            awaiting_state = rng.choice(["absent", "skipped", "empty", "success", "failure"])
            finalize_uploaded = rng.choice([True, False])
            download_mode = rng.choice(["ok_empty", "ok_tracks", "download_fail", "missing_plan", "invalid_json"])
            valid_tracks: list[dict[str, _JsonVal]] = [
                {
                    "track": f"track-{k}-{_rand_token(rng, 2, 5)}",
                    "old_version": f"v1.{k}",
                    "candidate_version": f"v1.{k + 1}",
                    "reasons": [f"reason-{_rand_token(rng, 3, 6)}"],
                }
                for k in range(rng.randint(1, 3))
            ] if download_mode == "ok_tracks" else []

            steps: list[dict[str, str]] = [
                {"name": f"noise-step-{i}", "conclusion": rng.choice(["success", "skipped"])}
                for i in range(rng.randint(0, 3))
            ]
            if awaiting_state != "absent":
                steps.append({
                    "name": "Surface engine gate awaiting-runner warning",
                    "conclusion": "" if awaiting_state == "empty" else awaiting_state,
                })
            if finalize_uploaded:
                steps.append({"name": "Upload finalize summary and heal plan", "conclusion": "success"})
            elif rng.random() < 0.5:
                steps.append({
                    "name": "Upload finalize summary and heal plan",
                    "conclusion": rng.choice(["skipped", "failure", ""]),
                })
            rng.shuffle(steps)
            jobs_payload = {
                "jobs": [
                    {"name": "skipped-platform", "conclusion": "skipped", "steps": []},
                    {"name": "finalize", "conclusion": "success", "steps": steps},
                ]
            }

            def fake_runner(
                cmd: list[str],
                _jobs: dict[str, _JsonVal] = jobs_payload,
                _mode: str = download_mode,
                _tracks: list[dict[str, _JsonVal]] = valid_tracks,
            ) -> subprocess.CompletedProcess[str]:
                if cmd[:3] == ["gh", "run", "list"]:
                    wf = cmd[cmd.index("--workflow") + 1]
                    rid = 102 if wf in ("engine-radar.yml", "daily.yml") else 200
                    return _cp(json.dumps([{
                        "databaseId": rid, "status": "completed", "conclusion": "success",
                        "url": f"https://example.test/{rid}", "createdAt": fresh_ts,
                    }]))
                if cmd[:2] == ["gh", "api"]:
                    return _cp(json.dumps(_jobs if "102/jobs" in cmd[2] else {"jobs": []}))
                if cmd[:3] == ["gh", "run", "download"]:
                    out_dir = Path(cmd[cmd.index("-D") + 1])
                    if _mode == "download_fail":
                        return _cp("", "artifact expired", 1)
                    if _mode == "missing_plan":
                        return _cp("")
                    if _mode == "invalid_json":
                        (out_dir / "heal-plan.json").write_text("{not-json", encoding="utf-8")
                        return _cp("")
                    rows: list[dict[str, _JsonVal]] = [*_tracks, {"track": "", "candidate_version": "v9"}, {"track": "t", "candidate_version": ""}]
                    (out_dir / "heal-plan.json").write_text(json.dumps({"awaiting_runner": rows}), encoding="utf-8")
                    return _cp("")
                if cmd[:3] == ["gh", "issue", "list"]:
                    return _cp("[]")
                raise AssertionError(f"unexpected cmd: {cmd}")

            report = preflight.run_preflight(now=fixed_now, runner=fake_runner)
            step_alert = awaiting_state in ("success", "failure")
            artifact_alert = (
                download_mode in ("ok_tracks", "invalid_json")
                or (download_mode in ("download_fail", "missing_plan") and finalize_uploaded)
            )
            want_attention = step_alert or artifact_alert
            ctx = (
                f"seed={seed} trial={trial} awaiting_state={awaiting_state} "
                f"finalize_uploaded={finalize_uploaded} download_mode={download_mode} reasons={report.attention_reasons!r}"
            )
            self.assertEqual(report.needs_attention, want_attention, msg=ctx)
            if download_mode == "ok_tracks":
                self.assertEqual(len(report.awaiting_engine_gate_tracks), len(valid_tracks), msg=ctx)

    def test_prop_p17c_unrounded_freshness_and_utc_timestamp(self) -> None:
        seed = 20260750
        rng = random.Random(seed)
        fixed_now = datetime(2026, 12, 30, 6, 0, 0, tzinfo=UTC)
        fresh_other = (fixed_now - timedelta(hours=1)).strftime("%Y-%m-%dT%H:%M:%SZ")
        limit_sec = 20 * 3600

        for trial in range(60):
            bucket = trial % 4
            if bucket == 0:
                age_sec = rng.choice([0, limit_sec - 15, limit_sec - 1, rng.randint(60, limit_sec - 1)])
            elif bucket == 1:
                age_sec = limit_sec
            elif bucket == 2:
                age_sec = limit_sec + rng.randint(1, 17)
            else:
                age_sec = limit_sec + rng.randint(60, 48 * 3600)
            created_utc = fixed_now - timedelta(seconds=age_sec)
            offset_h = rng.choice([0, 8, -5, 2])
            created_str = (
                created_utc.strftime("%Y-%m-%dT%H:%M:%SZ")
                if offset_h == 0 and rng.random() < 0.5
                else created_utc.astimezone(timezone(timedelta(hours=offset_h))).isoformat()
            )

            def fake_runner(cmd: list[str], _ts: str = created_str) -> subprocess.CompletedProcess[str]:
                if cmd[:3] == ["gh", "run", "list"]:
                    wf = cmd[cmd.index("--workflow") + 1]
                    ts = _ts if wf in ("engine-radar.yml", "daily.yml") else fresh_other
                    return _cp(json.dumps([{
                        "databaseId": 77, "status": "completed", "conclusion": "success",
                        "url": "https://example.test/77", "createdAt": ts,
                    }]))
                if cmd[:2] == ["gh", "api"]:
                    return _cp(json.dumps({"jobs": []}))
                if cmd[:3] == ["gh", "run", "download"]:
                    return _cp("", "none", 1)
                if cmd[:3] == ["gh", "issue", "list"]:
                    return _cp("[]")
                raise AssertionError(f"unexpected cmd: {cmd}")

            report = preflight.run_preflight(now=fixed_now, runner=fake_runner)
            ctx = f"seed={seed} trial={trial} bucket={bucket} age_sec={age_sec} created={created_str}"
            self.assertEqual(report.needs_attention, age_sec > limit_sec, msg=ctx)

        for trial in range(60):
            base_dt = datetime(
                rng.randint(2024, 2028), rng.randint(1, 12), rng.randint(1, 28),
                rng.randint(0, 23), rng.randint(0, 59), rng.randint(0, 59), tzinfo=UTC,
            )
            mode = trial % 4
            if mode == 0:
                raw = f"  {base_dt.strftime('%Y-%m-%dT%H:%M:%SZ')}  "
            elif mode == 1:
                off = timezone(timedelta(hours=rng.randint(-11, 12), minutes=rng.choice([0, 30])))
                raw = base_dt.astimezone(off).isoformat()
            elif mode == 2:
                raw = base_dt.replace(tzinfo=None).isoformat()
            else:
                raw = rng.choice(["", "   ", "not-a-timestamp", "2026-99-99T00:00:00Z"])
            parsed = preflight._parse_utc_timestamp(raw)
            ctx = f"seed={seed} ts_trial={trial} mode={mode} raw={raw!r}"
            if mode == 3:
                self.assertIsNone(parsed, msg=ctx)
            else:
                self.assertEqual(parsed, base_dt, msg=ctx)
                assert parsed is not None
                self.assertEqual(parsed.tzinfo, UTC, msg=ctx)

        future_ts = (fixed_now + timedelta(hours=3)).strftime("%Y-%m-%dT%H:%M:%SZ")
        wf_future = preflight.inspect_workflow(
            "evolocal/inferyard", "engine-radar.yml", max_age_hours=20.0, now=fixed_now,
            runner=lambda _: _cp(json.dumps([{
                "databaseId": 1, "status": "completed", "conclusion": "success", "url": "u", "createdAt": future_ts,
            }])),
        )
        self.assertEqual(wf_future.age_hours, 0.0)
        self.assertFalse(wf_future.stale)

    def test_prop_p19_feedback_bool_rejection_and_mjs_redaction(self) -> None:
        seed = 20260740
        rng = random.Random(seed)
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            for trial in range(60):
                script = root / f"fb_{trial}{['.mjs', '.js', '.cjs'][trial % 3]}"
                script.write_text("export default 0;\n", encoding="utf-8")
                proj = f"proj_{_rand_token(rng)}"
                mode = trial % 3

                if mode == 0:
                    count_val = rng.randint(0, 40)
                    shapes = [
                        [{"id": i} for i in range(count_val)],
                        {"open_count": count_val},
                        {"count": count_val},
                        {"tickets": [{"id": i} for i in range(count_val)]},
                    ]
                    payload = json.dumps(shapes[trial % 4])
                    use_custom_proj = trial >= 6

                    def ok_runner(
                        cmd: list[str], _p: str = payload, _proj: str = proj, _custom: bool = use_custom_proj, _t: int = trial
                    ) -> subprocess.CompletedProcess[str]:
                        self.assertEqual(cmd[:1], ["node"], msg=f"seed={seed} trial={_t} cmd={cmd!r}")
                        self.assertEqual(cmd[2], "pull", msg=f"seed={seed} trial={_t} cmd={cmd!r}")
                        if _custom:
                            self.assertEqual(cmd[cmd.index("--project-ref") + 1], _proj)
                        (Path(cmd[cmd.index("--out") + 1]) / "index.json").write_text(_p, encoding="utf-8")
                        return _cp("ok")
                    summary = preflight.inspect_feedback(script, project_ref=proj, runner=ok_runner) if use_custom_proj else preflight.inspect_feedback(script, runner=ok_runner)
                    ctx = f"seed={seed} trial={trial} mode=0 count={count_val} summary={summary!r}"
                    self.assertEqual(summary.status, "ok", msg=ctx)
                    self.assertEqual(summary.open_count, count_val, msg=ctx)
                    self.assertIs(type(summary.open_count), int, msg=ctx)
                elif mode == 1:
                    rc = rng.randint(1, 125)
                    secret = f"sb_secret_{_rand_token(rng, 12, 20)}"

                    def fail_runner(_: list[str], _rc: int = rc, _sec: str = secret) -> subprocess.CompletedProcess[str]:
                        return _cp(f"stdout {_sec}", f"stderr auth={_sec}", _rc)

                    summary = preflight.inspect_feedback(script, runner=fail_runner)
                    ctx = f"seed={seed} trial={trial} mode=1 rc={rc} summary={summary!r}"
                    self.assertEqual(summary.status, "skipped", msg=ctx)
                    self.assertIsNone(summary.open_count, msg=ctx)
                    self.assertEqual(summary.detail, f"unavailable (exit {rc})", msg=ctx)
                    self.assertNotIn(secret, summary.detail, msg=ctx)
                else:
                    bool_payload = json.dumps({rng.choice(["open_count", "count"]): rng.choice([True, False])})

                    def bool_runner(cmd: list[str], _p: str = bool_payload, _t: int = trial) -> subprocess.CompletedProcess[str]:
                        self.assertEqual(cmd[:1], ["node"], msg=f"seed={seed} trial={_t} cmd={cmd!r}")
                        (Path(cmd[cmd.index("--out") + 1]) / "index.json").write_text(_p, encoding="utf-8")
                        return _cp("")

                    summary = preflight.inspect_feedback(script, runner=bool_runner)
                    ctx = f"seed={seed} trial={trial} mode=2 payload={bool_payload} summary={summary!r}"
                    self.assertEqual(summary.status, "skipped", msg=ctx)
                    self.assertIsNone(summary.open_count, msg=ctx)

        for trial in range(100):
            kind = trial % 6
            ctx = f"seed={seed} parse_trial={trial} kind={kind}"
            if kind == 0:
                raw = json.dumps({rng.choice(["open_count", "count"]): rng.choice([True, False])})
                self.assertIsNone(preflight._parse_feedback_count(raw), msg=ctx)
            elif kind == 1:
                n = rng.randint(0, 99)
                got = preflight._parse_feedback_count(json.dumps({"open_count": rng.choice([True, False]), "count": n}))
                self.assertEqual(got, n, msg=ctx)
                self.assertIs(type(got), int, msg=ctx)
            elif kind == 2:
                n = rng.randint(0, 25)
                raw = json.dumps({"open_count": True, "count": False, "tickets": list(range(n))})
                self.assertEqual(preflight._parse_feedback_count(raw), n, msg=ctx)
            elif kind == 3:
                n = rng.randint(0, 30)
                self.assertEqual(preflight._parse_feedback_count(json.dumps([{"id": i} for i in range(n)])), n, msg=ctx)
            elif kind == 4:
                raw = rng.choice(["true", "false", "null", "42", '"42"', "3.14", "{}"])
                self.assertIsNone(preflight._parse_feedback_count(raw), msg=ctx)
            else:
                self.assertIsNone(preflight._parse_feedback_count(f"{{broken_{_rand_token(rng)}"), msg=ctx)


if __name__ == "__main__":
    unittest.main()
