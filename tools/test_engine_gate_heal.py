"""Offline unit tests for engine_gate failure diagnosis, transient retries, and self-healing."""

from __future__ import annotations

import json
import subprocess
import sys
import tempfile
import unittest
from dataclasses import replace
from datetime import UTC, datetime
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

from engine_gate._util import DEFAULT_MANIFEST_PATH
from engine_gate.contract import ContractOptions, run_engine_contract
from engine_gate.diagnose import (
    ACTION_AUTO_HEAL,
    ACTION_BLOCK_AND_REPORT,
    ACTION_FIX_ENV_FIXTURE,
    ACTION_RETRY_TRANSIENT,
    CLASS_API_CONTRACT,
    CLASS_CLI_OR_STARTUP,
    CLASS_DEPENDENCY_CONFLICT,
    CLASS_DOWNLOAD_OR_CHECKSUM,
    CLASS_INFRA_TRANSIENT,
    CLASS_MISSING_FIXTURE,
    CLASS_MODEL_INCOMPATIBLE,
    CLASS_UPSTREAM_CRASH,
    FailureDiagnosis,
    classify_failure,
    redact_text,
    suspect_files_for,
)
from engine_gate.engines import LaunchSpec, plan_track_runs
from engine_gate.healer import build_heal_plan, render_heal_markdown, report_blocked_issues
from engine_gate.manifest import load_catalog
from engine_gate.models import (
    REQUIRED_STAGES,
    STATUS_FAIL,
    STATUS_PASS,
    Attestation,
    HostCapabilities,
    ReleaseSpec,
    VerificationSpec,
    VerifiedCatalog,
)
from engine_gate.promote import evaluate_promotion, render_pr_body

_SHA_A = "a" * 64
_SHA_B = "b" * 64
_SHA_C = "c" * 64

_FLAKY_SERVER_BODY = """
import http.server, json, os, pathlib, sys
port = int(sys.argv[sys.argv.index("--port") + 1])
counter_file = pathlib.Path(os.environ["FLAKY_COUNTER_FILE"])
mode = os.environ.get("FLAKY_MODE", "transient_once")
class Handler(http.server.BaseHTTPRequestHandler):
    def log_message(self, fmt, *args): return
    def _send(self, code, payload):
        raw = json.dumps(payload).encode("utf-8")
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)
    def do_GET(self):
        if self.path in ("/health", "/v1/models"):
            self._send(200, {"data": [{"id": "smollm2-gate"}]})
        else:
            self._send(404, {})
    def do_POST(self):
        _ = self.rfile.read(int(self.headers.get("Content-Length", "0")))
        n = int(counter_file.read_text(encoding="utf-8")) if counter_file.exists() else 0
        counter_file.write_text(str(n + 1), encoding="utf-8")
        if mode == "transient_once" and n == 0:
            self._send(503, {"error": "HTTP 503 upstream timeout"})
            return
        if mode == "bad_contract":
            print("error: unrecognized field for /Users/alice/secret token=ghp_1234567890abcdef", flush=True)
            self._send(400, {"error": "invalid_request"})
            return
        self._send(200, {"choices": [{"message": {"role": "assistant", "content": "OK"}}], "usage": {"completion_tokens": 3}})
http.server.ThreadingHTTPServer(("127.0.0.1", port), Handler).serve_forever()
"""

_MINI_CLI_BODY = """
import json, pathlib, shutil, sys
args = sys.argv[1:]
def flag(n): return args[args.index(n) + 1] if n in args else ""
def emit(d): print(json.dumps(d))
if args[:2] == ["engine", "prepare"]:
    out = pathlib.Path(flag("--out")); out.mkdir(parents=True, exist_ok=True)
    srv = out / "llama-server"; shutil.copy2(pathlib.Path(__file__).with_name("flaky_server.py"), srv); srv.chmod(0o755)
    emit({"status": "prepared", "details": {"engine": str(srv)}})
elif args[:2] == ["engine", "init-installation"]:
    out = pathlib.Path(flag("--out")); out.write_text(json.dumps({"family": flag("--family"), "executable": flag("--executable")}), encoding="utf-8")
    emit({"status": "prepared", "details": {"installation_path": str(out)}})
elif args[:2] == ["engine", "check"]:
    emit({"status": "checked", "details": {"eligible": True}})
else:
    sys.exit(2)
"""


def _write_exec(path: Path, body: str) -> Path:
    path.write_text("#!/usr/bin/env python3\n" + body.lstrip(), encoding="utf-8")
    path.chmod(0o755)
    if sys.platform == "win32":
        cmd = path.with_suffix(".cmd")
        cmd.write_text(f'@echo off\r\n"{sys.executable}" "{path}" %*\r\n', encoding="utf-8")
        return cmd
    return path


def _pass_att(rel: ReleaseSpec, target: str, sha: str, tested_at: str) -> Attestation:
    return Attestation(
        target=target, status=STATUS_PASS, tested_at=tested_at, runner="test-host",
        stages={s: STATUS_PASS for s in REQUIRED_STAGES}, track=rel.track, family=rel.family,
        version=rel.version, os="darwin", arch="arm64", gpu="Metal", model="SmolLM2",
        artifact_sha256=sha, tok_per_sec=100.0, elapsed_s=4.0,
    )


class TestDiagnoseAndRedaction(unittest.TestCase):
    def test_classify_failure_matrix_and_redaction(self) -> None:
        self.assertEqual(
            classify_failure("inference", "POST failed: HTTP 503 service unavailable"),
            (CLASS_INFRA_TRANSIENT, ACTION_RETRY_TRANSIENT),
        )
        self.assertEqual(
            classify_failure("start_health", "exited early: unrecognized arguments --foo"),
            (CLASS_CLI_OR_STARTUP, ACTION_AUTO_HEAL),
        )
        self.assertEqual(
            classify_failure("prepare", "mlx joint version mismatch: mlx-vlm expected 0.8.6"),
            (CLASS_DEPENDENCY_CONFLICT, ACTION_AUTO_HEAL),
        )
        self.assertEqual(
            classify_failure("prepare", "Strata preparation failed: strata_feed_check_failed"),
            (CLASS_INFRA_TRANSIENT, ACTION_RETRY_TRANSIENT),
        )
        self.assertEqual(
            classify_failure("prepare", "Strata preparation failed: strata_feed_signature_invalid"),
            (CLASS_DEPENDENCY_CONFLICT, ACTION_AUTO_HEAL),
        )
        self.assertEqual(
            classify_failure("inference", "POST returned HTTP 400: invalid_request"),
            (CLASS_API_CONTRACT, ACTION_AUTO_HEAL),
        )
        self.assertEqual(
            classify_failure("start_health", "server exited early (code -11)", "Segmentation fault"),
            (CLASS_UPSTREAM_CRASH, ACTION_BLOCK_AND_REPORT),
        )
        self.assertEqual(
            classify_failure(
                "start_health",
                "start_health: server exited early (code 1): ERROR startup failed | initializing frontend",
                "2026-12-25 07:38:45.023  ERROR text/layers/0: GDN control: unsupported A/B geometry",
            ),
            (CLASS_MODEL_INCOMPATIBLE, ACTION_BLOCK_AND_REPORT),
        )
        self.assertEqual(
            classify_failure("start_health", "server exited early (code 1)", "error: unknown model architecture: custom_moe"),
            (CLASS_MODEL_INCOMPATIBLE, ACTION_BLOCK_AND_REPORT),
        )
        self.assertEqual(
            classify_failure("prepare", "ninfer requires a .ninfer model fixture"),
            (CLASS_MISSING_FIXTURE, ACTION_FIX_ENV_FIXTURE),
        )
        self.assertEqual(
            classify_failure("start_health", "inferyard config create failed: preparation failed: polystrata_gguf_architecture_unsupported"),
            (CLASS_MISSING_FIXTURE, ACTION_FIX_ENV_FIXTURE),
        )
        self.assertEqual(
            classify_failure("prepare", "Strata preparation failed: unsafe_archive_entry"),
            (CLASS_DOWNLOAD_OR_CHECKSUM, ACTION_BLOCK_AND_REPORT),
        )

        raw = "token ghp_abcdef1234567890 hf_xyz1234567890 Authorization: Bearer secret123 /Users/alice/repo C:\\Users\\bob\\bin"
        redacted = redact_text(raw)
        for leaked in ("ghp_abcdef1234567890", "hf_xyz1234567890", "secret123", "alice", "bob"):
            self.assertNotIn(leaked, redacted)

        mlx_files = suspect_files_for("mlx-lm", "inference")
        self.assertIn("internal/engine/driver_mlxlm.go", mlx_files)
        self.assertIn("internal/embedded/data/engine_fit/mlx_server.py", mlx_files)
        self.assertIn("internal/engines/mlx_vlm.go", mlx_files)
        self.assertIn("internal/engine/driver_ninfer.go", suspect_files_for("ninfer", "start_health"))
        self.assertIn("internal/engine/driver_vllm.go", suspect_files_for("vllm", "start_health"))
        from engine_gate import diagnose as diag_mod

        repo_root = Path(__file__).resolve().parents[1]
        for mapping in (diag_mod._SUSPECT_FILES_BY_FAMILY, diag_mod._STAGE_EXTRA_FILES):
            for paths in mapping.values():
                for rel in paths:
                    self.assertTrue((repo_root / rel).exists(), f"missing suspect path: {rel}")


class TestRetryAndDiagnosticCapture(unittest.TestCase):
    def test_transient_retry_recovers_while_contract_failure_captures_diagnostics_without_retry(self) -> None:
        catalog = load_catalog(DEFAULT_MANIFEST_PATH)
        host = HostCapabilities("linux", "amd64", "linux/amd64", False, False, "", 0, "", None, "ci-box")
        plan = plan_track_runs(catalog, host, tracks=("llama-cpp-upstream",))[0][0]

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            _write_exec(root / "flaky_server.py", _FLAKY_SERVER_BODY)
            fake_cli = _write_exec(root / "fake_inferyard.py", _MINI_CLI_BODY)
            model_file = root / "model.gguf"
            model_file.write_bytes(b"GGUF")
            diag_dir = root / "diagnostics"

            counter_transient = root / "cnt_transient.txt"
            res_ok = run_engine_contract(
                catalog, plan, host,
                ContractOptions(inferyard_bin=fake_cli, cache_dir=root / "cache", skip_benchmark=True, diagnostics_dir=diag_dir, retries=1),
                model_resolver=lambda _p, _c, _b, _e: model_file,
                launch_builder=lambda _p, exe, eng, mdl, port, _w: LaunchSpec(
                    (sys.executable, str(exe), "--port", str(port)), eng,
                    {"FLAKY_COUNTER_FILE": str(counter_transient), "FLAKY_MODE": "transient_once"}, "smollm2-gate", mdl,
                ),
            )
            self.assertEqual((res_ok.status, res_ok.attempts), (STATUS_PASS, 2))
            self.assertIsNone(res_ok.diagnosis)

            counter_bad = root / "cnt_bad.txt"
            res_fail = run_engine_contract(
                catalog, plan, host,
                ContractOptions(inferyard_bin=fake_cli, cache_dir=root / "cache", skip_benchmark=True, diagnostics_dir=diag_dir, retries=2),
                model_resolver=lambda _p, _c, _b, _e: model_file,
                launch_builder=lambda _p, exe, eng, mdl, port, _w: LaunchSpec(
                    (sys.executable, str(exe), "--port", str(port)), eng,
                    {"FLAKY_COUNTER_FILE": str(counter_bad), "FLAKY_MODE": "bad_contract"}, "smollm2-gate", mdl,
                ),
            )
            # Non-transient API contract mismatch must not waste retries and must persist redacted diagnostics.
            self.assertEqual((res_fail.status, res_fail.attempts), (STATUS_FAIL, 1))
            assert res_fail.diagnosis is not None
            self.assertEqual(res_fail.diagnosis["failure_class"], CLASS_API_CONTRACT)
            self.assertEqual(res_fail.diagnosis["recommended_action"], ACTION_AUTO_HEAL)
            saved_diag = diag_dir / "llama-cpp-upstream__linux_amd64_cpu" / "diagnosis.json"
            self.assertTrue(saved_diag.is_file())
            saved_text = saved_diag.read_text(encoding="utf-8")
            self.assertNotIn("ghp_1234567890abcdef", saved_text)
            self.assertNotIn("alice", saved_text)


class TestHealerAndIssueDeduplication(unittest.TestCase):
    def test_build_heal_plan_routes_promote_auto_heal_block_and_baseline_regression(self) -> None:
        base_cat = load_catalog(DEFAULT_MANIFEST_PATH)
        now = datetime(2026, 12, 22, 12, 0, 0, tzinfo=UTC)
        now_iso = "2026-12-22T12:00:00Z"

        omlx_base = base_cat.get_track("omlx")
        omlx_cand = replace(
            omlx_base, id="omlx-0.9.0", version="0.9.0", revision="0.9.0",
            verification=VerificationSpec("pending", now_iso, ("darwin/arm64",), (), ()),
            builds=(replace(omlx_base.builds[0], artifacts=(replace(omlx_base.builds[0].artifacts[0], version="0.9.0", sha256=_SHA_A),)),),
        )
        vllm_base = base_cat.get_track("vllm")
        vllm_mv = vllm_base.builds[1].managed_venv
        assert vllm_mv is not None
        vllm_cand = replace(
            vllm_base, id="vllm-0.32.0", version="0.32.0", revision="0.32.0",
            verification=VerificationSpec("pending", now_iso, ("darwin/arm64", "linux/amd64:cuda"), (), ()),
            builds=(
                replace(vllm_base.builds[0], artifacts=(replace(vllm_base.builds[0].artifacts[0], version="v0.32.0", sha256=_SHA_B), vllm_base.builds[0].artifacts[1])),
                replace(vllm_base.builds[1], managed_venv=replace(vllm_mv, packages=("vllm==0.32.0",))),
            ),
        )
        strata_base = base_cat.get_track("strata")
        strata_cand = replace(
            strata_base, id="strata-v0.2.99", version="v0.2.99", revision="v0.2.99",
            verification=VerificationSpec("pending", now_iso, ("darwin/arm64",), (), ()),
            builds=(replace(strata_base.builds[0], artifacts=(replace(strata_base.builds[0].artifacts[0], version="v0.2.99", sha256=_SHA_C),)),),
        )
        ninfer_base = base_cat.get_track("ninfer")
        ninfer_cand = replace(
            ninfer_base, id="ninfer-0.20.0", version="0.20.0", revision="v0.20.0",
            verification=VerificationSpec("pending", now_iso, ("windows/amd64:cuda",), (), ()),
            builds=(replace(ninfer_base.builds[0], artifacts=(replace(ninfer_base.builds[0].artifacts[0], version="0.20.0", sha256=_SHA_C),)),),
        )
        cand_engines = dict(base_cat.engines)
        cand_engines["omlx"] = replace(cand_engines["omlx"], releases=(omlx_cand,))
        cand_engines["vllm"] = replace(cand_engines["vllm"], releases=(vllm_cand,))
        cand_engines["strata"] = replace(cand_engines["strata"], releases=(strata_cand,))
        cand_engines["ninfer"] = replace(cand_engines["ninfer"], releases=(ninfer_cand,))
        cand_cat: VerifiedCatalog = replace(base_cat, engines=cand_engines)

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            att_dir, diag_dir = root / "att", root / "diag"
            att_dir.mkdir()
            (att_dir / "omlx.json").write_text(json.dumps(_pass_att(omlx_cand, "darwin/arm64", _SHA_A, now_iso).to_file_dict()), encoding="utf-8")

            def _write_diag(slug: str, d: FailureDiagnosis) -> None:
                p = diag_dir / slug / "diagnosis.json"
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_text(json.dumps(d.to_dict()), encoding="utf-8")

            _write_diag("vllm", FailureDiagnosis(
                track="vllm", family="vllm", version="0.32.0", target="darwin/arm64",
                failed_stage="start_health", failure_class=CLASS_CLI_OR_STARTUP, recommended_action=ACTION_AUTO_HEAL,
                reason="unrecognized arguments --enforce-eager", captured_at=now_iso,
                suspect_files=("internal/engine/drivers_python_ninfer.go",), repro_command="python runner.py --track vllm",
            ))
            _write_diag("strata", FailureDiagnosis(
                track="strata", family="strata", version="v0.2.99", target="darwin/arm64",
                failed_stage="start_health", failure_class=CLASS_CLI_OR_STARTUP, recommended_action=ACTION_AUTO_HEAL,
                reason="Segmentation fault", captured_at=now_iso, suspect_files=("internal/engine/driver_strata.go",),
            ))
            # Unchanged baseline track regression (mlx-lm current pinned release broke externally)
            _write_diag("mlx", FailureDiagnosis(
                track="mlx-lm", family="mlx-lm", version="0.32.2", target="darwin/arm64",
                failed_stage="prepare", failure_class=CLASS_DEPENDENCY_CONFLICT, recommended_action=ACTION_AUTO_HEAL,
                reason="mlx joint import check failed", captured_at=now_iso,
                suspect_files=("internal/engines/mlx_vlm.go",), repro_command="python runner.py --track mlx-lm",
            ))

            plan = build_heal_plan(base_cat, cand_cat, attestation_paths=[att_dir], diagnostic_paths=[diag_dir], now=now)
            self.assertEqual([p.track for p in plan.promote], ["omlx"])
            self.assertEqual({t.track for t in plan.auto_heal}, {"vllm", "mlx-lm"})
            self.assertEqual([t.track for t in plan.block_and_report], ["strata"])
            self.assertEqual([t.track for t in plan.awaiting_runner], ["ninfer"])

            md = render_heal_markdown(plan)
            self.assertIn("Auto-Heal Tasks", md)
            self.assertIn("baseline regression", md)
            self.assertIn("internal/engine/drivers_python_ninfer.go", md)
            self.assertIn("Awaiting Hardware Runner", md)

            # Deduplicated GitHub issue reporting: creates when absent, comments when open issue exists.
            calls: list[list[str]] = []

            def fake_create_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
                calls.append(cmd)
                if cmd[:3] == ["gh", "issue", "list"]:
                    return subprocess.CompletedProcess(cmd, 0, "[]", "")
                return subprocess.CompletedProcess(cmd, 0, "https://github.com/evolocal/inferyard/issues/999\n", "")

            created = report_blocked_issues(plan.block_and_report, dry_run=False, runner=fake_create_runner)
            self.assertEqual(len(created), 1)
            self.assertIn("created", created[0])
            self.assertTrue(any(c[:3] == ["gh", "issue", "create"] for c in calls))

            calls.clear()

            def fake_comment_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
                calls.append(cmd)
                if cmd[:3] == ["gh", "issue", "list"]:
                    return subprocess.CompletedProcess(cmd, 0, '[{"number": 999}]', "")
                return subprocess.CompletedProcess(cmd, 0, "", "")

            commented = report_blocked_issues(plan.block_and_report, dry_run=False, runner=fake_comment_runner)
            self.assertEqual(len(commented), 1)
            self.assertIn("commented #999", commented[0])
            self.assertTrue(any(c[:3] == ["gh", "issue", "comment"] for c in calls))

            promo = evaluate_promotion(base_cat, cand_cat, [_pass_att(omlx_cand, "darwin/arm64", _SHA_A, now_iso)], now=now)
            pr_body = render_pr_body(promo, heal_notes="- Updated vllm startup flags for 0.32.0")
            self.assertIn("## Compatibility Fixes (Auto-Healed)", pr_body)
            self.assertIn("Updated vllm startup flags", pr_body)

            # gh issue list failure must fail closed and never fall through to gh issue create.
            calls.clear()

            def fake_list_fail_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
                calls.append(cmd)
                return subprocess.CompletedProcess(cmd, 1 if cmd[:3] == ["gh", "issue", "list"] else 0, "", "gh unavailable")

            with self.assertRaisesRegex(RuntimeError, "gh issue list failed"):
                report_blocked_issues(plan.block_and_report, dry_run=False, runner=fake_list_fail_runner)
            self.assertEqual([c[:3] for c in calls], [["gh", "issue", "list"]])


class TestReviewHardeningRegressions(unittest.TestCase):
    def test_promotion_blocks_untested_companion_wheel_cuda_runtime_and_partial_rtx_change(self) -> None:
        from engine_gate.promote import verify_manifest_upgrade

        base_cat = load_catalog(DEFAULT_MANIFEST_PATH)
        now = datetime(2026, 12, 22, 12, 0, 0, tzinfo=UTC)
        now_iso = "2026-12-22T12:00:00Z"

        # 1) Updating mlx companion wheel invalidates old single-artifact and old bundle digests.
        mlx_base = base_cat.get_track("mlx-lm")
        old_bundle = base_cat.build_verification_digest(mlx_base, mlx_base.builds[0])
        mlx_arts = mlx_base.builds[0].artifacts
        mlx_cand = replace(
            mlx_base,
            builds=(replace(mlx_base.builds[0], artifacts=(mlx_arts[0], replace(mlx_arts[1], sha256=_SHA_A), mlx_arts[2])),),
        )
        cand_mlx_cat = replace(base_cat, engines={**base_cat.engines, "mlx-lm": replace(base_cat.engines["mlx-lm"], releases=(mlx_cand,))})
        old_atts = [
            _pass_att(mlx_cand, "darwin/arm64", mlx_arts[0].sha256, now_iso),
            _pass_att(mlx_cand, "darwin/arm64", old_bundle, now_iso),
        ]
        self.assertEqual(evaluate_promotion(base_cat, cand_mlx_cat, old_atts, now=now).promoted, ())
        new_bundle = cand_mlx_cat.build_verification_digest(mlx_cand, mlx_cand.builds[0])
        self.assertEqual([p.track for p in evaluate_promotion(base_cat, cand_mlx_cat, [_pass_att(mlx_cand, "darwin/arm64", new_bundle, now_iso)], now=now).promoted], ["mlx-lm"])

        # 2) Mutating a shared CUDA runtime without verified attestation fails verify_manifest_upgrade.
        rt_key = "linux-cuda-12.8-cudart"
        mut_rt = replace(base_cat.shared_runtimes[rt_key], sha256=_SHA_B)
        cand_rt_cat = replace(base_cat, shared_runtimes={**base_cat.shared_runtimes, rt_key: mut_rt})
        violations = verify_manifest_upgrade(base_cat, cand_rt_cat, now=now)
        self.assertTrue(any("llama-cpp-upstream" in v for v in violations), violations)
        self.assertTrue(any(f"shared_runtimes.{rt_key}" in v for v in violations), violations)

        # 3) Mutating only NInfer RTX 50 rejects an untouched RTX 40 attestation and accepts RTX 50 digest.
        ninfer_base = base_cat.get_track("ninfer")
        rtx40_build, rtx50_build = ninfer_base.builds[0], ninfer_base.builds[1]
        rtx50_mut = replace(rtx50_build, artifacts=(replace(rtx50_build.artifacts[0], sha256=_SHA_C),))
        ninfer_cand = replace(ninfer_base, builds=(rtx40_build, rtx50_mut, *ninfer_base.builds[2:]))
        cand_nf_cat = replace(base_cat, engines={**base_cat.engines, "ninfer": replace(base_cat.engines["ninfer"], releases=(ninfer_cand,))})
        self.assertEqual(evaluate_promotion(base_cat, cand_nf_cat, [_pass_att(ninfer_cand, "windows/amd64:cuda", rtx40_build.primary_sha256(), now_iso)], now=now).promoted, ())
        self.assertEqual([p.track for p in evaluate_promotion(base_cat, cand_nf_cat, [_pass_att(ninfer_cand, "windows/amd64:cuda", _SHA_C, now_iso)], now=now).promoted], ["ninfer"])

    def test_redacted_summary_orphan_process_group_cleanup_and_null_tok_per_sec(self) -> None:
        import socket
        from engine_gate import contract_stages, runner

        # 1) Missing timings and usage yields tok_per_sec = None (no word-count fabrication).
        txt, tps = contract_stages.extract_chat_metrics({"choices": [{"message": {"content": "hello world"}}]}, 0.5)
        self.assertEqual((txt, tps), ("hello world", None))

        catalog = load_catalog(DEFAULT_MANIFEST_PATH)
        host = HostCapabilities("linux", "amd64", "linux/amd64", False, False, "", 0, "", None, "ci-box")
        plan = plan_track_runs(catalog, host, tracks=("llama-cpp-upstream",))[0][0]

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            # 2) Prepare failure redacts raw user path from both r.reason and runner summary.
            marker = "secret_user_r1"
            res = run_engine_contract(
                catalog, plan, host, ContractOptions(Path(sys.executable), root),
                prepare_cmd_builder=lambda *_a: [sys.executable, "-B", "-c", f'import sys; sys.exit("/Users/{marker}/dir")'],
            )
            self.assertEqual(res.status, STATUS_FAIL)
            self.assertNotIn(marker, res.reason)
            summary = runner._build_summary(host=host, manifest_path=DEFAULT_MANIFEST_PATH, results=[res], exit_code=1)
            self.assertNotIn(marker, json.dumps(summary))

            # 3) POSIX: parent exiting early after spawning child in its process group still reaps orphan.
            # Windows: live parent spawning child has its full process tree reaped on teardown (early-exit
            # parent fail-closed behavior when taskkill returns 128 is verified separately below).
            with socket.socket() as sock:
                sock.bind(("127.0.0.1", 0))
                sock.listen()
                sock.settimeout(3.0)
                child_code = f"import socket; s=socket.create_connection({sock.getsockname()!r}, timeout=10); s.recv(1)"
                if sys.platform == "win32":
                    server_code = f"import subprocess, sys, time\nsubprocess.Popen([sys.executable, '-B', '-c', {child_code!r}])\ntime.sleep(30)\n"
                    teardown_health_timeout = 2.0
                else:
                    server_code = f"import subprocess, sys\nsubprocess.Popen([sys.executable, '-B', '-c', {child_code!r}])\nsys.exit(1)\n"
                    teardown_health_timeout = 4.0
                _write_exec(root / "flaky_server.py", server_code)
                cli = _write_exec(root / "fake_cli.py", _MINI_CLI_BODY)
                model = root / "m.gguf"
                model.write_bytes(b"GGUF")
                res_tree = run_engine_contract(
                    catalog, plan, host, ContractOptions(cli, root / "cache", health_timeout_s=teardown_health_timeout, skip_benchmark=True),
                    model_resolver=lambda *_a: model,
                    launch_builder=lambda _p, exe, eng, mdl, port, _w: LaunchSpec(
                        (sys.executable, str(exe), "--port", str(port)), eng, {}, "smollm2-gate", mdl,
                    ),
                )
                self.assertEqual(res_tree.status, STATUS_FAIL)
                assert res_tree.attestation is not None
                self.assertEqual(res_tree.attestation.stages["teardown"], STATUS_PASS)
                try:
                    conn, _ = sock.accept()
                except TimeoutError:
                    return
                with conn:
                    conn.settimeout(0.5)
                    try:
                        data = conn.recv(1)
                    except ConnectionResetError:
                        data = b""
                    self.assertEqual(data, b"", "orphan child process remained alive after teardown")

    def test_shared_runtime_atomic_promotion_relative_diag_hints_and_windows_teardown(self) -> None:
        from unittest.mock import patch
        from engine_gate import _util, manifest
        from engine_gate.promote import verify_manifest_upgrade

        base_cat = load_catalog(DEFAULT_MANIFEST_PATH)
        now = datetime(2026, 12, 22, 12, 0, 0, tzinfo=UTC)
        now_iso = "2026-12-22T12:00:00Z"

        # 1) Changed CUDA runtime with only upstream attested holds back BOTH upstream and prism,
        # preserves old runtime, produces verify_manifest_upgrade-clean output, and still promotes unrelated omlx.
        rt_key = "linux-cuda-12.8-cudart"
        mut_rt = replace(base_cat.shared_runtimes[rt_key], sha256=_SHA_A)
        omlx_base = base_cat.get_track("omlx")
        omlx_cand = replace(
            omlx_base, id="omlx-0.9.1", version="0.9.1", revision="0.9.1",
            verification=VerificationSpec("pending", now_iso, ("darwin/arm64",), (), ()),
            builds=(replace(omlx_base.builds[0], artifacts=(replace(omlx_base.builds[0].artifacts[0], version="0.9.1", sha256=_SHA_B),)),),
        )
        cand_cat = replace(
            base_cat,
            shared_runtimes={**base_cat.shared_runtimes, rt_key: mut_rt},
            engines={**base_cat.engines, "omlx": replace(base_cat.engines["omlx"], releases=(omlx_cand,))},
        )
        up_rel = cand_cat.get_track("llama-cpp-upstream")
        atts = [
            _pass_att(up_rel, tgt, cand_cat.build_verification_digest(up_rel, manifest.find_builds_for_target(up_rel, tgt)[0]), now_iso)
            for tgt in up_rel.verification.required_targets
        ]
        atts.append(replace(_pass_att(omlx_cand, "darwin/arm64", _SHA_B, now_iso), runner="Private-Mac.local"))
        promo = evaluate_promotion(base_cat, cand_cat, atts, now=now)
        self.assertEqual([p.track for p in promo.promoted], ["omlx"])
        self.assertEqual(promo.promoted[0].attestations[0].runner, "local-darwin-arm64")
        self.assertEqual({b.track for b in promo.blocked}, {"llama-cpp-upstream", "llama-cpp-prism"})
        self.assertEqual(promo.merged_catalog.shared_runtimes[rt_key].sha256, base_cat.shared_runtimes[rt_key].sha256)
        self.assertEqual(verify_manifest_upgrade(base_cat, promo.merged_catalog, now=now), [])

        # 2) Windows terminate_process_tree fails closed when parent already exited and taskkill returns 128.
        class _FakeProc:
            def __init__(self, rc: int | None) -> None:
                self.pid = 4242
                self._rc = rc
            def poll(self) -> int | None: return self._rc
            def wait(self, timeout: float | None = None) -> int:
                self._rc = 0
                return 0
            def terminate(self) -> None: self._rc = 0
            def kill(self) -> None: self._rc = -9

        with patch.object(_util.platform, "system", return_value="Windows"):
            with patch.object(_util.subprocess, "run", return_value=subprocess.CompletedProcess([], 128, "", "not found")):
                self.assertFalse(_util.terminate_process_tree(_FakeProc(1)))
            with patch.object(_util.subprocess, "run", return_value=subprocess.CompletedProcess([], 0, "ok", "")):
                self.assertTrue(_util.terminate_process_tree(_FakeProc(None)))


if __name__ == "__main__":
    unittest.main()
