"""Comprehensive offline unit tests for tools/engine_gate/."""

from __future__ import annotations

import copy
import hashlib
import json
import stat
import subprocess
import sys
import tempfile
import textwrap
import threading
import unittest
from dataclasses import replace
from datetime import UTC, datetime, timedelta
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
from types import ModuleType

_FCNTL: ModuleType | None
try:
    import fcntl as _fcntl_mod
except ImportError:
    _FCNTL = None
else:
    _FCNTL = _fcntl_mod

sys.path.insert(0, str(Path(__file__).resolve().parent))
from engine_gate._util import DEFAULT_MANIFEST_PATH, port_is_open, tiny_png_data_uri
from engine_gate.contract import ContractOptions, run_engine_contract
from engine_gate.contract_stages import _prepare_vlm_launch, _verify_vlm_apc
from engine_gate.discover import discover_candidates
from engine_gate.discover import main as discover_main
from engine_gate.engines import (
    LaunchSpec,
    build_launch_spec,
    build_prepare_command,
    plan_track_runs,
)
from engine_gate.manifest import (
    ManifestError,
    check_host_lock,
    load_catalog,
    parse_catalog,
    parse_rtx_series,
    probe_nvidia_gpu,
)
from engine_gate.models import (
    EXIT_FAIL,
    EXIT_PASS,
    EXIT_SKIPPED_UNSUPPORTED,
    REQUIRED_STAGES,
    STATUS_FAIL,
    STATUS_PASS,
    STATUS_SKIPPED_UNSUPPORTED,
    Attestation,
    HostCapabilities,
    JsonData,
    ReleaseSpec,
    VerificationSpec,
    VerifiedCatalog,
)
from engine_gate.promote import (
    evaluate_promotion,
    render_pr_body,
    verify_manifest_upgrade,
)
from engine_gate.promote import main as promote_main
from engine_gate.runner import main as runner_main

_SHA_A, _SHA_B, _SHA_C = "a" * 64, "b" * 64, "c" * 64
_SHA_D, _SHA_E, _SHA_F = "d" * 64, "e" * 64, "f" * 64


def _host(
    os_name: str, arch: str, *, metal: bool = False, cuda: bool = False, gpu: str = "", vram: int = 0, rtx: str = ""
) -> HostCapabilities:
    return HostCapabilities(os_name, arch, f"{os_name}/{arch}", metal, cuda, gpu, vram, rtx, None, "test-runner")


def _pass_attestation(
    rel: ReleaseSpec, target: str, sha: str, tested_at: str, *, stages: dict[str, str] | None = None
) -> Attestation:
    return Attestation(
        target=target, status=STATUS_PASS, tested_at=tested_at, runner="ci-test",
        stages=stages if stages is not None else {s: STATUS_PASS for s in REQUIRED_STAGES},
        track=rel.track, family=rel.family, version=rel.version, os="linux", arch="amd64",
        gpu="CPU", model="smollm2-135m", artifact_sha256=sha, tok_per_sec=42.5, elapsed_s=12.3,
    )


def _write_exec_script(path: Path, body: str) -> Path:
    path.write_text(f"#!{sys.executable}\n{textwrap.dedent(body)}", encoding="utf-8")
    path.chmod(path.stat().st_mode | stat.S_IXUSR)
    if sys.platform == "win32":
        cmd = path.with_suffix(".cmd")
        cmd.write_text(f'@echo off\r\n"{sys.executable}" "{path}" %*\r\n', encoding="utf-8")
        return cmd
    return path


_FAKE_SERVER_BODY = """
import http.server, json, os, sys
port = int(sys.argv[sys.argv.index("--port") + 1])
fail_chat = os.environ.get("FAKE_FAIL_CHAT") == "1"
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
        if self.path == "/health": self._send(200, {"status": "ok"})
        elif self.path == "/v1/models": self._send(200, {"data": [{"id": "smollm2-gate"}]})
        else: self._send(404, {"error": "not found"})
    def do_POST(self):
        raw = self.rfile.read(int(self.headers.get("Content-Length", "0")))
        req_doc = json.loads(raw.decode("utf-8"))
        if req_doc.get("stream") is not False:
            self._send(400, {"error": "invalid_request"})
            return
        if fail_chat:
            self._send(500, {"error": "injected failure"})
            return
        self._send(200, {"choices": [{"message": {"role": "assistant", "content": "OK"}}], "usage": {"completion_tokens": 4}, "timings": {"predicted_per_second": 55.25}})
http.server.ThreadingHTTPServer(("127.0.0.1", port), Handler).serve_forever()
"""

_FAKE_CLI_BODY = """
import json, pathlib, shutil, sys
args = sys.argv[1:]
def flag(n): return args[args.index(n) + 1] if n in args else ""
def emit(d): print(json.dumps(d))
if args[:2] == ["engine", "prepare"]:
    out = pathlib.Path(flag("--out")); out.mkdir(parents=True, exist_ok=True)
    srv = out / "llama-server"; shutil.copy2(pathlib.Path(__file__).with_name("fake_server.py"), srv); srv.chmod(0o755)
    emit({"status": "prepared", "details": {"engine": str(srv)}})
elif args[:2] == ["engine", "check"]: emit({"status": "checked", "details": {"eligible": True}})
elif args[:2] == ["engine", "init-installation"]:
    out = pathlib.Path(flag("--out")); out.write_text(json.dumps({"family": flag("--family"), "executable": flag("--executable")}), encoding="utf-8")
    emit({"status": "prepared", "details": {"installation_path": str(out)}})
elif args[:1] == ["init"]:
    b = pathlib.Path(flag("--out")) / "bundles"; b.mkdir(parents=True, exist_ok=True); (b / "zh-svg-pelican.json").write_text("{}", encoding="utf-8")
    emit({"status": "prepared"})
elif args[:2] == ["config", "create"]:
    out = pathlib.Path(flag("--out")); out.mkdir(parents=True, exist_ok=True)
    inst_p = flag("--installation"); port_v = flag("--port") or "18080"
    toml_txt = f'[conditions]\\n[engine]\\ninstallation_path = {json.dumps(inst_p)}\\nserved_model = "smollm2-gate"\\nstartup_args = ["--port", {json.dumps(port_v)}]\\n'
    (out / "candidate.toml").write_text(toml_txt, encoding="utf-8")
    emit({"status": "prepared"})
elif args[:2] == ["config", "bind"]:
    out = pathlib.Path(flag("--out")); out.mkdir(parents=True, exist_ok=True); (out / "config.toml").write_text("bound = true\\n", encoding="utf-8")
    emit({"status": "prepared"})
elif args[:1] == ["run"]:
    ev = pathlib.Path(flag("--config")).parent / "evidence"; ev.mkdir(parents=True, exist_ok=True)
    emit({"status": "finished", "completeness": "complete", "evidence_dir": str(ev)})
elif args[:1] == ["verify"]: emit({"status": "verified", "completeness": "complete"})
else: sys.exit(2)
"""


def _gh_asset(name: str, url: str, size: int, sha: str) -> dict[str, JsonData]:
    return {"name": name, "browser_download_url": url, "size": size, "digest": f"sha256:{sha}"}


class TestManifestAndHost(unittest.TestCase):
    def test_load_real_verified_catalog(self) -> None:
        cat = load_catalog(DEFAULT_MANIFEST_PATH)
        self.assertEqual(cat.schema_version, 1)
        self.assertEqual(set(cat.engines.keys()), {"llama-cpp", "mlx-lm", "omlx", "vllm", "polystrata", "strata", "ninfer"})
        self.assertEqual(len(cat.all_releases()), 9)
        self.assertEqual(len(cat.shared_runtimes), 3)

    def test_rejects_invalid_sha256_unknown_runtime_ref_and_schema_version(self) -> None:
        raw: dict[str, JsonData] = json.loads(DEFAULT_MANIFEST_PATH.read_text(encoding="utf-8"))
        bad_sha = copy.deepcopy(raw)
        runtimes = bad_sha["shared_runtimes"]
        assert isinstance(runtimes, dict)
        first_rt = next(iter(runtimes.values()))
        assert isinstance(first_rt, dict)
        first_rt["sha256"] = "NOT_A_VALID_SHA"
        with self.assertRaisesRegex(ManifestError, "sha256"):
            parse_catalog(bad_sha)

        bad_ref = copy.deepcopy(raw)
        engines = bad_ref["engines"]
        assert isinstance(engines, dict) and isinstance(engines["llama-cpp"], dict)
        releases = engines["llama-cpp"]["releases"]
        assert isinstance(releases, list) and isinstance(releases[0], dict)
        builds = releases[0]["builds"]
        assert isinstance(builds, list) and isinstance(builds[0], dict)
        builds[0]["runtime_refs"] = ["nonexistent-runtime-ref"]
        with self.assertRaisesRegex(ManifestError, "unknown shared_runtime"):
            parse_catalog(bad_ref)

        bad_ver = copy.deepcopy(raw)
        bad_ver["schema_version"] = 2
        with self.assertRaisesRegex(ManifestError, "schema_version"):
            parse_catalog(bad_ver)

    def test_rtx_series_and_host_lock_detection(self) -> None:
        self.assertEqual(parse_rtx_series("NVIDIA GeForce RTX 4090"), "40")
        self.assertEqual(parse_rtx_series("NVIDIA GeForce RTX 5080"), "50")
        self.assertEqual(parse_rtx_series("Tesla T4"), "")

        def fake_smi(_cmd: list[str]) -> subprocess.CompletedProcess[str]:
            return subprocess.CompletedProcess([], 0, "NVIDIA GeForce RTX 4070 Ti, 12288\n", "")

        self.assertEqual(probe_nvidia_gpu(fake_smi), ("NVIDIA GeForce RTX 4070 Ti", 12288, "40"))

        with tempfile.TemporaryDirectory() as tmp:
            lock_dir = Path(tmp)
            lock_file = lock_dir / "inferyard-host.lock"
            lock_file.write_text("", encoding="utf-8")
            self.assertIsNone(check_host_lock(lock_dir))
            if _FCNTL is not None:
                with lock_file.open("r+b") as fh:
                    _FCNTL.flock(fh.fileno(), _FCNTL.LOCK_EX | _FCNTL.LOCK_NB)
                    try:
                        busy = check_host_lock(lock_dir)
                        self.assertIsNotNone(busy)
                        self.assertIn("host lock held", str(busy))
                    finally:
                        _FCNTL.flock(fh.fileno(), _FCNTL.LOCK_UN)


class TestEnginePlanning(unittest.TestCase):
    def setUp(self) -> None:
        self.catalog = load_catalog(DEFAULT_MANIFEST_PATH)

    def test_macos_linux_windows_matrix_and_hardware_gating(self) -> None:
        mac_plans, mac_skipped = plan_track_runs(self.catalog, _host("darwin", "arm64", metal=True))
        self.assertEqual({p.track for p in mac_plans}, {"llama-cpp-upstream", "llama-cpp-prism", "mlx-lm", "omlx", "vllm", "polystrata", "strata"})
        self.assertEqual({s.track for s in mac_skipped}, {"llama-cpp-prism-win", "ninfer"})
        self.assertTrue(all(s.exit_code == EXIT_SKIPPED_UNSUPPORTED for s in mac_skipped))

        cpu_plans, cpu_skipped = plan_track_runs(self.catalog, _host("linux", "amd64"))
        self.assertEqual([(p.track, p.target) for p in cpu_plans], [("llama-cpp-upstream", "linux/amd64:cpu"), ("llama-cpp-prism", "linux/amd64:cpu")])
        self.assertTrue({"mlx-lm", "omlx", "vllm", "ninfer"}.issubset({s.track for s in cpu_skipped}))

        cuda_plans, _ = plan_track_runs(self.catalog, _host("linux", "amd64", cuda=True, gpu="NVIDIA GeForce RTX 4090", vram=24576, rtx="40"))
        cuda_pairs = {(p.track, p.target) for p in cuda_plans}
        self.assertTrue({("llama-cpp-upstream", "linux/amd64:cuda"), ("vllm", "linux/amd64:cuda"), ("strata", "linux/amd64:cuda"), ("polystrata", "linux/amd64:cuda")}.issubset(cuda_pairs))
        self.assertNotIn(("ninfer", "windows/amd64:cuda"), cuda_pairs)

        win_plans, _ = plan_track_runs(self.catalog, _host("windows", "amd64", cuda=True, gpu="NVIDIA GeForce RTX 4090", vram=24576, rtx="40"), engines=("ninfer", "llama-cpp"))
        ninfer_plan = next(p for p in win_plans if p.track == "ninfer")
        self.assertEqual(ninfer_plan.build.gpu_series, "40")
        self.assertTrue(ninfer_plan.cleanup_large_extract)

        low_plans, low_skipped = plan_track_runs(self.catalog, _host("windows", "amd64", cuda=True, gpu="NVIDIA GeForce RTX 3060", vram=6144, rtx="30"), tracks=("ninfer",))
        self.assertEqual(low_plans, [])
        self.assertEqual(low_skipped[0].status, STATUS_SKIPPED_UNSUPPORTED)

    def test_prepare_and_launch_commands_across_all_families(self) -> None:
        cli_bin, eng_dir, data_dir = Path("/bin/inferyard"), Path("/tmp/eng"), Path("/tmp/data")
        mac_plans, _ = plan_track_runs(self.catalog, _host("darwin", "arm64", metal=True))
        by_track = {p.track: p for p in mac_plans}

        mlx_cmd = build_prepare_command(self.catalog, by_track["mlx-lm"], inferyard_bin=cli_bin, engine_dir=eng_dir, data_dir=data_dir)
        self.assertEqual(mlx_cmd[1:4], ["engine", "prepare-venv", "--family"])
        self.assertEqual(mlx_cmd.count("--wheel-url"), 3)
        self.assertIn("tiktoken", mlx_cmd)

        self.assertIn("--feed", build_prepare_command(self.catalog, by_track["strata"], inferyard_bin=cli_bin, engine_dir=eng_dir, data_dir=data_dir))
        poly_cmd = build_prepare_command(self.catalog, by_track["polystrata"], inferyard_bin=cli_bin, engine_dir=eng_dir, data_dir=data_dir)
        self.assertTrue({"prepare-polystrata", "--engine-only", "--prebuilt-source"}.issubset(set(poly_cmd)))

        cuda_plans, _ = plan_track_runs(self.catalog, _host("linux", "amd64", cuda=True, gpu="NVIDIA GeForce RTX 4090", vram=24576, rtx="40"), tracks=("llama-cpp-upstream", "vllm"))
        llama_cuda = next(p for p in cuda_plans if p.target == "linux/amd64:cuda" and p.track == "llama-cpp-upstream")
        cuda_cmd = build_prepare_command(self.catalog, llama_cuda, inferyard_bin=cli_bin, engine_dir=eng_dir, data_dir=data_dir)
        self.assertEqual(cuda_cmd.count("--runtime-source"), 2)
        self.assertEqual(cuda_cmd.count("--runtime-expected-sha256"), 2)
        self.assertIn("vllm==0.31.0", build_prepare_command(self.catalog, next(p for p in cuda_plans if p.track == "vllm"), inferyard_bin=cli_bin, engine_dir=eng_dir, data_dir=data_dir))

        win_plans, _ = plan_track_runs(self.catalog, _host("windows", "amd64", cuda=True, gpu="NVIDIA GeForce RTX 4090", vram=24576, rtx="40"), tracks=("llama-cpp-prism-win",))
        win_cmd = build_prepare_command(self.catalog, next(p for p in win_plans if p.target == "windows/amd64:cuda"), inferyard_bin=cli_bin, engine_dir=eng_dir, data_dir=data_dir)
        self.assertTrue({"--profile", "--runtime-source"}.issubset(set(win_cmd)))

        launch = build_launch_spec(by_track["llama-cpp-upstream"], executable=Path("/tmp/llama-server"), engine_dir=eng_dir, model_path=Path("/tmp/m.gguf"), port=19001, work_dir=Path("/tmp"))
        self.assertEqual(launch.argv[launch.argv.index("-ngl") + 1], "999")
        self.assertTrue(tiny_png_data_uri().startswith("data:image/png;base64,"))


class TestContractExecution(unittest.TestCase):
    def test_full_five_stage_contract_pass_skip_and_failure_cleanup(self) -> None:
        catalog = load_catalog(DEFAULT_MANIFEST_PATH)
        host = _host("linux", "amd64")
        plan = plan_track_runs(catalog, host, tracks=("llama-cpp-upstream",))[0][0]

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            _write_exec_script(root / "fake_server.py", _FAKE_SERVER_BODY)
            fake_cli = _write_exec_script(root / "fake_inferyard.py", _FAKE_CLI_BODY)
            fake_model = root / "tiny.gguf"
            fake_model.write_bytes(b"GGUF")
            opts = ContractOptions(inferyard_bin=fake_cli, cache_dir=root / "cache", health_timeout_s=15.0, inference_timeout_s=15.0)

            res = run_engine_contract(
                catalog, plan, host, opts,
                model_resolver=lambda _p, _c, _b, _e: fake_model,
                launch_builder=lambda _p, exe, _ed, mdl, port, wd: LaunchSpec((sys.executable, str(exe), "--port", str(port)), wd, {}, "smollm2-gate", mdl),
            )
            self.assertEqual(res.status, STATUS_PASS, res.reason)
            self.assertEqual(res.exit_code, EXIT_PASS)
            assert res.attestation is not None
            for stage in REQUIRED_STAGES:
                self.assertEqual(res.attestation.stages.get(stage), STATUS_PASS)
            self.assertAlmostEqual(res.attestation.tok_per_sec or 0.0, 55.25, places=2)
            self.assertEqual(res.attestation.artifact_sha256, plan.build.primary_sha256())
            used_port = int(str(next(s for s in res.stages if s.stage == "start_health").metrics["port"]))
            self.assertFalse(port_is_open("127.0.0.1", used_port))

            # Injected HTTP 500 failure -> finally still terminates server and releases port
            fail_res = run_engine_contract(
                catalog, plan, host, opts,
                model_resolver=lambda _p, _c, _b, _e: fake_model,
                launch_builder=lambda _p, exe, _ed, mdl, port, wd: LaunchSpec((sys.executable, str(exe), "--port", str(port)), wd, {"FAKE_FAIL_CHAT": "1"}, "smollm2-gate", mdl),
            )
            self.assertEqual(fail_res.status, STATUS_FAIL)
            self.assertEqual(fail_res.exit_code, EXIT_FAIL)
            assert fail_res.attestation is not None
            self.assertEqual(fail_res.attestation.stages["inference"], STATUS_FAIL)
            self.assertEqual(fail_res.attestation.stages["teardown"], STATUS_PASS)
            fail_port = int(str(next(s for s in fail_res.stages if s.stage == "start_health").metrics["port"]))
            self.assertFalse(port_is_open("127.0.0.1", fail_port))

            # --skip-benchmark marks mini_benchmark SKIPPED (rejected later by promote.py)
            skip_res = run_engine_contract(
                catalog, plan, host, replace(opts, skip_benchmark=True),
                model_resolver=lambda _p, _c, _b, _e: fake_model,
                launch_builder=lambda _p, exe, _ed, mdl, port, wd: LaunchSpec((sys.executable, str(exe), "--port", str(port)), wd, {}, "smollm2-gate", mdl),
            )
            assert skip_res.attestation is not None
            self.assertEqual(skip_res.attestation.stages["mini_benchmark"], "SKIPPED")
            self.assertEqual(skip_res.attestation.stages["teardown"], STATUS_PASS)

    def test_runner_cli_list_and_unsupported_exit_76(self) -> None:
        self.assertEqual(runner_main(["--list", "--os", "linux", "--arch", "amd64"]), EXIT_PASS)
        self.assertEqual(runner_main(["--track", "mlx-lm", "--os", "linux", "--arch", "amd64"]), EXIT_SKIPPED_UNSUPPORTED)


class TestDiscoverAndPromote(unittest.TestCase):
    def setUp(self) -> None:
        self.base_catalog = load_catalog(DEFAULT_MANIFEST_PATH)

    def test_discover_all_upstream_kinds_never_modifies_base(self) -> None:
        def fake_fetch(url: str, _headers: dict[str, str]) -> JsonData:
            if "ggml-org/llama.cpp/releases" in url:
                return [{"tag_name": "b13001", "draft": False, "prerelease": False, "assets": [
                    _gh_asset("llama-b13001-bin-macos-arm64.tar.gz", "https://example.com/a.tar.gz", 100, _SHA_A),
                    _gh_asset("llama-b13001-bin-macos-x64.tar.gz", "https://example.com/b.tar.gz", 101, _SHA_B),
                    _gh_asset("llama-b13001-bin-ubuntu-x64.tar.gz", "https://example.com/c.tar.gz", 102, _SHA_C),
                    _gh_asset("llama-b13001-bin-ubuntu-cuda-12.8-x64.tar.gz", "https://example.com/d.tar.gz", 103, _SHA_D),
                    _gh_asset("llama-b13001-bin-ubuntu-arm64.tar.gz", "https://example.com/e.tar.gz", 104, _SHA_E),
                    _gh_asset("llama-b13001-bin-win-cpu-x64.zip", "https://example.com/f.zip", 105, _SHA_F),
                ]}]
            if "pypi.org/pypi/mlx-lm/json" in url:
                return {"info": {"version": "0.33.0"}, "urls": [{"filename": "mlx_lm-0.33.0-py3-none-any.whl", "url": "https://files.pythonhosted.org/mlx_lm.whl", "size": 500, "digests": {"sha256": _SHA_A}}]}
            if "pypi.org/pypi/mlx/json" in url:
                return {"info": {"version": "0.33.1"}, "urls": [{"filename": "mlx-0.33.1-cp312-cp312-macosx_15_0_arm64.whl", "url": "https://files.pythonhosted.org/mlx.whl", "size": 600, "digests": {"sha256": _SHA_B}}]}
            if "pypi.org/pypi/mlx-vlm/json" in url:
                return {"info": {"version": "0.9.0"}, "urls": [{"filename": "mlx_vlm-0.9.0-py3-none-any.whl", "url": "https://files.pythonhosted.org/mlx_vlm.whl", "size": 700, "digests": {"sha256": _SHA_C}}]}
            if "vllm-project/vllm/releases" in url:
                return [{"tag_name": "v0.32.0", "draft": False, "prerelease": False, "assets": [_gh_asset("vllm-0.32.0+cpu-cp312-cp312-macosx_11_0_arm64.whl", "https://example.com/vllm.whl", 800, _SHA_D)]}]
            if "vllm-project/vllm-metal/releases" in url:
                return [{"tag_name": "0.32.0", "draft": False, "prerelease": False, "assets": [_gh_asset("vllm_metal-0.32.0-cp312-cp312-macosx_15_0_arm64.whl", "https://example.com/vllm_metal.whl", 900, _SHA_E)]}]
            if "jundot/omlx/releases" in url:
                return [{"tag_name": "v0.9.0", "draft": False, "prerelease": False, "assets": [_gh_asset("omlx-0.9.0-cp312-cp312-macosx_15_0_universal2.whl", "https://example.com/omlx.whl", 950, _SHA_F)]}]
            return []

        before_hash = hashlib.sha256(DEFAULT_MANIFEST_PATH.read_bytes()).hexdigest()
        cand, diffs = discover_candidates(
            self.base_catalog, tracks=("llama-cpp-upstream", "llama-cpp-prism-win", "mlx-lm", "vllm", "omlx"),
            fetch_json=fake_fetch, hash_downloader=lambda _u, _h: (_SHA_A, 123),
        )
        by_track = {d.track: d for d in diffs}
        self.assertTrue(by_track["llama-cpp-upstream"].changed)
        self.assertEqual(cand.get_track("llama-cpp-upstream").version, "b13001")
        self.assertEqual(cand.get_track("llama-cpp-upstream").verification.status, "pending")
        self.assertEqual((by_track["llama-cpp-prism-win"].changed, by_track["llama-cpp-prism-win"].reason), (False, "pinned_manual"))
        mlx_mv = cand.get_track("mlx-lm").builds[0].managed_venv
        assert mlx_mv is not None
        self.assertEqual(mlx_mv.min_mlx_vlm_version, "0.9.0")
        self.assertEqual(cand.get_track("vllm").builds[1].package_pin(), "vllm==0.32.0")
        self.assertEqual(cand.get_track("omlx").version, "0.9.0")
        self.assertEqual(hashlib.sha256(DEFAULT_MANIFEST_PATH.read_bytes()).hexdigest(), before_hash)
        self.assertEqual(discover_main(["--base", str(DEFAULT_MANIFEST_PATH), "--out-candidate", str(DEFAULT_MANIFEST_PATH)]), 1)

    def test_promote_fail_closed_and_partial_promotion(self) -> None:
        now = datetime(2026, 12, 22, 12, 0, 0, tzinfo=UTC)
        now_iso, stale_iso = "2026-12-22T12:00:00Z", (now - timedelta(days=9)).strftime("%Y-%m-%dT%H:%M:%SZ")
        future_iso = (now + timedelta(minutes=25)).strftime("%Y-%m-%dT%H:%M:%SZ")

        omlx_base = self.base_catalog.get_track("omlx")
        omlx_cand = replace(
            omlx_base, id="omlx-0.9.0", version="0.9.0", revision="0.9.0",
            verification=VerificationSpec("pending", now_iso, ("darwin/arm64",), (), ()),
            builds=(replace(omlx_base.builds[0], artifacts=(replace(omlx_base.builds[0].artifacts[0], version="0.9.0", sha256=_SHA_A),)),),
        )
        vllm_base = self.base_catalog.get_track("vllm")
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
        cand_engines = dict(self.base_catalog.engines)
        cand_engines["omlx"] = replace(cand_engines["omlx"], releases=(omlx_cand,))
        cand_engines["vllm"] = replace(cand_engines["vllm"], releases=(vllm_cand,))
        cand_catalog: VerifiedCatalog = replace(self.base_catalog, engines=cand_engines)

        # 1) Wrong sha256, skipped mini_benchmark, expired & future timestamps -> all blocked
        self.assertEqual(evaluate_promotion(self.base_catalog, cand_catalog, [_pass_attestation(omlx_cand, "darwin/arm64", _SHA_F, now_iso)], now=now).promoted, ())
        skip_stages = {s: STATUS_PASS for s in REQUIRED_STAGES} | {"mini_benchmark": "SKIPPED"}
        self.assertEqual(evaluate_promotion(self.base_catalog, cand_catalog, [_pass_attestation(omlx_cand, "darwin/arm64", _SHA_A, now_iso, stages=skip_stages)], now=now).promoted, ())
        self.assertEqual(evaluate_promotion(self.base_catalog, cand_catalog, [_pass_attestation(omlx_cand, "darwin/arm64", _SHA_A, stale_iso)], now=now).promoted, ())
        self.assertEqual(evaluate_promotion(self.base_catalog, cand_catalog, [_pass_attestation(omlx_cand, "darwin/arm64", _SHA_A, future_iso)], now=now).promoted, ())

        # 2) Partial promotion: omlx passes, vllm missing linux/amd64:cuda -> omlx promoted, vllm stays base
        vllm_mac_digest = cand_catalog.build_verification_digest(vllm_cand, vllm_cand.builds[0])
        partial = evaluate_promotion(
            self.base_catalog, cand_catalog,
            [_pass_attestation(omlx_cand, "darwin/arm64", _SHA_A, now_iso), _pass_attestation(vllm_cand, "darwin/arm64", vllm_mac_digest, now_iso)],
            now=now,
        )
        self.assertEqual([p.track for p in partial.promoted], ["omlx"])
        self.assertEqual([b.track for b in partial.blocked], ["vllm"])
        self.assertEqual(partial.merged_catalog.get_track("omlx").verification.status, "verified")
        self.assertEqual(partial.merged_catalog.get_track("vllm").version, vllm_base.version)
        pr_body = render_pr_body(partial)
        self.assertIn("omlx", pr_body)
        self.assertIn("Blocked Candidates", pr_body)
        reparsed = parse_catalog(partial.merged_catalog.to_dict(), allow_candidate_status=False)
        self.assertEqual(verify_manifest_upgrade(self.base_catalog, reparsed, now=now), [])

        # 3) Full vllm promotion with bundle digest + pip pin attestation succeeds
        full = evaluate_promotion(
            self.base_catalog, cand_catalog,
            [
                _pass_attestation(omlx_cand, "darwin/arm64", _SHA_A, now_iso),
                _pass_attestation(vllm_cand, "darwin/arm64", vllm_mac_digest, now_iso),
                _pass_attestation(vllm_cand, "linux/amd64:cuda", "pip:vllm==0.32.0", now_iso),
            ],
            now=now,
        )
        self.assertEqual({p.track for p in full.promoted}, {"omlx", "vllm"})
        self.assertEqual(full.blocked, ())

        # 4) PR --verify-manifest rejects unverified version bump
        bad_pr_engines = dict(self.base_catalog.engines)
        bad_pr_engines["omlx"] = replace(bad_pr_engines["omlx"], releases=(replace(omlx_cand, verification=VerificationSpec("baseline_pinned", now_iso, ("darwin/arm64",), (), ())),))
        with tempfile.TemporaryDirectory() as tmp:
            bad_path = Path(tmp) / "verified.json"
            bad_path.write_text(json.dumps(replace(self.base_catalog, engines=bad_pr_engines).to_dict(), indent=2), encoding="utf-8")
            self.assertEqual(promote_main(["--base", str(DEFAULT_MANIFEST_PATH), "--verify-manifest", str(bad_path)]), 1)

    def test_discover_prefers_lowest_macos_sdk_and_exact_cuda_version(self) -> None:
        from engine_gate.discover_sources import _asset_pattern, _select_pypi_wheel

        mlx_wheels: list[dict[str, JsonData]] = [
            {"filename": "mlx-0.33.0-cp312-cp312-macosx_27_0_arm64.whl"},
            {"filename": "mlx-0.33.0-cp312-cp312-macosx_15_0_arm64.whl"},
            {"filename": "mlx-0.33.0-cp312-cp312-macosx_26_0_arm64.whl"},
        ]
        chosen = _select_pypi_wheel(mlx_wheels, "mlx")
        assert chosen is not None
        self.assertEqual(chosen["filename"], "mlx-0.33.0-cp312-cp312-macosx_15_0_arm64.whl")

        up_rel = self.base_catalog.get_track("llama-cpp-upstream")
        cuda_build = next(b for b in up_rel.builds if b.backend == "cuda")
        self.assertEqual(_asset_pattern("llama-cpp-upstream", cuda_build), "llama-*-bin-ubuntu-cuda-12.8-x64.tar.gz")

    def test_isolated_env_preserves_lody_git_and_strata_rejects_smollm_fallback(self) -> None:
        from unittest.mock import patch
        from engine_gate import contract_stages
        from engine_gate._util import isolated_env
        from engine_gate.engines import GGUF_MODEL_FILENAME, resolve_model_fixture
        with tempfile.TemporaryDirectory() as tmp:
            root, cache = Path(tmp), Path(tmp) / "cache"
            with patch.dict("os.environ", {"LODY_GIT_CRED_CONTEXT_FILE": "/tmp/ctx", "UNRELATED_SECRET": "drop"}, clear=False):
                env = isolated_env(root / "work", cache_dir=cache)
            self.assertEqual((env.get("LODY_GIT_CRED_CONTEXT_FILE"), "UNRELATED_SECRET" in env, env["HOME"]), ("/tmp/ctx", False, str(root / "work" / "home")))
            (cache / "gguf").mkdir(parents=True, exist_ok=True)
            (cache / "gguf" / GGUF_MODEL_FILENAME).write_bytes(b"GGUF")
            mac_plans, _ = plan_track_runs(self.base_catalog, _host("darwin", "arm64", metal=True), tracks=("strata", "polystrata", "omlx"))
            by_t = {p.track: p for p in mac_plans}
            for t in ("strata", "polystrata"):
                with self.assertRaises(FileNotFoundError):
                    resolve_model_fixture(by_t[t], cache_dir=cache, inferyard_bin=Path("/bin/true"), env=env)
            cfg = cache / "strata-qwen4.json"
            cfg.write_text("{}", encoding="utf-8")
            self.assertEqual(resolve_model_fixture(by_t["strata"], cache_dir=cache, inferyard_bin=Path("/bin/true"), env=env), cfg)
            seen_cmds: list[list[str]] = []
            def _fake_cli(cmd: list[str], *, env: dict[str, str], timeout_s: float, cwd: Path | None = None) -> tuple[int, dict[str, JsonData], str]:
                del env, timeout_s, cwd
                seen_cmds.append(cmd)
                if cmd[1:3] == ["config", "create"]:
                    cand = Path(cmd[cmd.index("--out") + 1]) / "candidate.toml"
                    cand.parent.mkdir(parents=True, exist_ok=True)
                    cand.write_text('[engine]\nbinary_path = "/bin/py"\nserved_model = "m"\nstartup_args = []\n', encoding="utf-8")
                return 0, {}, ""
            with patch.object(contract_stages, "run_cli", side_effect=_fake_cli):
                contract_stages.prepare_benchmark_candidate(by_t["omlx"], inferyard_bin=Path("/bin/iy"), executable=Path("/bin/py"), inst_path=cfg, engine_dir=root, model_path=root / "m", port=18080, work_dir=root / "o", iso_env={})
            self.assertNotIn("--served-model", next(c for c in seen_cmds if c[1:3] == ["config", "create"]))

    def test_driver_manifest_loading_and_custom_engine_decoupling(self) -> None:
        from engine_gate.contract_stages import discover_executable
        from engine_gate.manifest import (
            driver_manifest_override,
            load_driver_manifest,
            resolve_builds_for_host,
        )
        from engine_gate.models import DriverManifest, EngineFamilySpec

        # 1) load_driver_manifest parses live `engine list --json` output and falls back on non-zero exit
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            fake_cli = _write_exec_script(
                root / "fake_list_cli.py",
                """
                import json, sys
                if sys.argv[1:4] == ["engine", "list", "--json"]:
                    print(json.dumps([{
                        "id": "custom-bin",
                        "display_name": "CustomBin",
                        "primary_format": "gguf",
                        "update_strategy": "direct_binary",
                        "serve_binary_names": ["custom-server"],
                        "version_tag_prefix": "v",
                        "min_vram_mib": 12000,
                        "supported_gpu_series": ["rtx40", "rtx50"]
                    }]))
                    sys.exit(0)
                sys.exit(2)
                """,
            )
            loaded = load_driver_manifest(fake_cli, strict=True, activate=False)
            self.assertIn("custom-bin", loaded)
            dm = loaded["custom-bin"]
            self.assertEqual(dm.update_strategy, "direct_binary")
            self.assertEqual(dm.serve_binary_names, ("custom-server",))
            self.assertEqual(dm.rtx_series_set(), frozenset({"40", "50"}))
            self.assertEqual(dm.min_vram_mib, 12000)

            failing_cli = _write_exec_script(root / "fail_cli.py", "import sys\nsys.exit(2)\n")
            fallback = load_driver_manifest(failing_cli, strict=False, activate=False)
            self.assertIn("llama-cpp", fallback)

            # 2) A brand-new engine family works through planning, prepare, hardware gating,
            # and executable discovery purely via DriverManifest without hardcoded family checks.
            custom_dm = DriverManifest(
                id="custom-bin",
                display_name="CustomBin",
                primary_format="gguf",
                update_strategy="direct_binary",
                serve_binary_names=("custom-server",),
                min_vram_mib=12000,
                supported_gpu_series=("rtx40", "rtx50"),
            )
            base_rel = self.base_catalog.get_track("llama-cpp-upstream")
            cuda_build = next(b for b in base_rel.builds if b.backend == "cuda")
            custom_build = replace(cuda_build, id="custom-bin-cuda-40", gpu_series="40")
            custom_rel = replace(
                base_rel,
                family="custom-bin",
                track="custom-bin",
                id="custom-bin-1.0",
                verification=VerificationSpec("pending", "2026-12-22T00:00:00Z", ("linux/amd64:cuda",), (), ()),
                builds=(custom_build,),
            )
            custom_cat = replace(
                self.base_catalog,
                engines={
                    "custom-bin": EngineFamilySpec("custom-bin", "CustomBin", "gguf", "https://example.com", "https://example.com/r", (custom_rel,)),
                },
            )
            with driver_manifest_override({"custom-bin": custom_dm}):
                low_vram_host = _host("linux", "amd64", cuda=True, gpu="NVIDIA GeForce RTX 4060", vram=8192, rtx="40")
                self.assertEqual(resolve_builds_for_host(custom_rel, low_vram_host), [])

                good_host = _host("linux", "amd64", cuda=True, gpu="NVIDIA GeForce RTX 4090", vram=24576, rtx="40")
                plans, skipped = plan_track_runs(custom_cat, good_host)
                self.assertEqual(skipped, [])
                self.assertEqual(len(plans), 1)
                plan = plans[0]
                cmd = build_prepare_command(custom_cat, plan, inferyard_bin=Path("/bin/iy"), engine_dir=root / "eng", data_dir=root / "data")
                self.assertEqual(cmd[1:3], ["engine", "prepare"])

                eng_dir = root / "eng"
                eng_dir.mkdir()
                srv = eng_dir / "custom-server"
                srv.write_text("#!/bin/sh\n", encoding="utf-8")
                exe, _, _ = discover_executable(plan, {}, eng_dir)
                self.assertEqual(exe, srv)

    def test_vlm_apc_launch_and_verification(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            fake_cli = _write_exec_script(
                root / "fake_inferyard.py",
                """
                import json, pathlib, sys
                if "--context-size" not in sys.argv:
                    sys.exit("missing --context-size")
                out = pathlib.Path(sys.argv[sys.argv.index("--out") + 1])
                out.mkdir(parents=True, exist_ok=True)
                (out / "serve-plan.json").write_text(json.dumps({
                    "argv": ["/venv/bin/python3", "-m", "mlx_vlm.server", "--model", "/m", "--host", "127.0.0.1", "--port", "49123"],
                    "environment": {"APC_ENABLED": "1", "APC_DISK_ENABLED": "0"},
                    "working_directory": str(out),
                }), encoding="utf-8")
                """,
            )
            inst_path = root / "installation.json"
            inst_path.write_text("{}", encoding="utf-8")
            argv, env, cwd = _prepare_vlm_launch(
                Path("/venv/bin/python3"), root / "model", 49123, root,
                inferyard_bin=fake_cli, inst_path=inst_path, iso_env={"PATH": "/usr/bin"},
            )
            self.assertIn("mlx_vlm.server", argv)
            self.assertEqual(env["APC_ENABLED"], "1")
            self.assertEqual(env["APC_DISK_ENABLED"], "0")
            self.assertEqual(cwd, root / "mlx-vlm-serve")

        def run_fake_server(apc_enabled: bool, cached_turn2: int) -> None:
            turns = [0]

            class Handler(BaseHTTPRequestHandler):
                def log_message(self, _fmt: str, *_args: str | int) -> None:
                    return

                def do_GET(self) -> None:
                    body = json.dumps({"status": "healthy", "apc_enabled": apc_enabled}).encode()
                    self.send_response(200)
                    self.send_header("Content-Type", "application/json")
                    self.end_headers()
                    self.wfile.write(body)

                def do_POST(self) -> None:
                    length = int(self.headers.get("Content-Length", "0"))
                    self.rfile.read(length)
                    turns[0] += 1
                    cached = cached_turn2 if turns[0] >= 2 else 0
                    resp = {
                        "choices": [{"message": {"role": "assistant", "content": "OK"}}],
                        "usage": {"prompt_tokens": 100, "completion_tokens": 2, "prompt_tokens_details": {"cached_tokens": cached}},
                    }
                    body = json.dumps(resp).encode()
                    self.send_response(200)
                    self.send_header("Content-Type", "application/json")
                    self.end_headers()
                    self.wfile.write(body)

            srv = HTTPServer(("127.0.0.1", 0), Handler)
            thread = threading.Thread(target=srv.serve_forever, daemon=True)
            thread.start()
            try:
                _verify_vlm_apc(f"http://127.0.0.1:{srv.server_port}", "/m", 5.0)
            finally:
                srv.shutdown()
                srv.server_close()
                thread.join(timeout=2.0)

        run_fake_server(apc_enabled=True, cached_turn2=80)
        with self.assertRaisesRegex(RuntimeError, "apc_enabled=true"):
            run_fake_server(apc_enabled=False, cached_turn2=80)
        with self.assertRaisesRegex(RuntimeError, "did not reuse shared prefix"):
            run_fake_server(apc_enabled=True, cached_turn2=0)


if __name__ == "__main__":
    unittest.main()
