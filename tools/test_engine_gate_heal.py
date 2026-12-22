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
    CLASS_INFRA_TRANSIENT,
    CLASS_MISSING_FIXTURE,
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
elif args[:2] == ["engine", "check"]:
    emit({"status": "checked", "details": {"eligible": True}})
else:
    sys.exit(2)
"""


def _write_exec(path: Path, body: str) -> Path:
    path.write_text("#!/usr/bin/env python3\n" + body.lstrip(), encoding="utf-8")
    path.chmod(0o755)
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
            classify_failure("inference", "POST returned HTTP 400: invalid_request"),
            (CLASS_API_CONTRACT, ACTION_AUTO_HEAL),
        )
        self.assertEqual(
            classify_failure("start_health", "server exited early (code -11)", "Segmentation fault"),
            (CLASS_UPSTREAM_CRASH, ACTION_BLOCK_AND_REPORT),
        )
        self.assertEqual(
            classify_failure("prepare", "ninfer requires a .ninfer model fixture"),
            (CLASS_MISSING_FIXTURE, ACTION_FIX_ENV_FIXTURE),
        )

        raw = "token ghp_abcdef1234567890 hf_xyz1234567890 Authorization: Bearer secret123 /Users/alice/repo C:\\Users\\bob\\bin"
        redacted = redact_text(raw)
        for leaked in ("ghp_abcdef1234567890", "hf_xyz1234567890", "secret123", "alice", "bob"):
            self.assertNotIn(leaked, redacted)

        mlx_files = suspect_files_for("mlx-lm", "inference")
        self.assertIn("internal/embedded/data/engine_fit/mlx_server.py", mlx_files)
        self.assertIn("internal/engines/mlx_vlm.go", mlx_files)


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
        cand_engines = dict(base_cat.engines)
        cand_engines["omlx"] = replace(cand_engines["omlx"], releases=(omlx_cand,))
        cand_engines["vllm"] = replace(cand_engines["vllm"], releases=(vllm_cand,))
        cand_engines["strata"] = replace(cand_engines["strata"], releases=(strata_cand,))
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
                failed_stage="start_health", failure_class=CLASS_UPSTREAM_CRASH, recommended_action=ACTION_BLOCK_AND_REPORT,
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

            md = render_heal_markdown(plan)
            self.assertIn("Auto-Heal Tasks", md)
            self.assertIn("baseline regression", md)
            self.assertIn("internal/engine/drivers_python_ninfer.go", md)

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


if __name__ == "__main__":
    unittest.main()
