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
    EnginePlan,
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
    StageOutcome,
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
    os_name: str,
    arch: str,
    *,
    metal: bool = False,
    cuda: bool = False,
    gpu: str = "",
    vram: int = 0,
    rtx: str = "",
    macos_version: str = "",
    apple_silicon_gen: int = 0,
) -> HostCapabilities:
    return HostCapabilities(
        os_name, arch, f"{os_name}/{arch}", metal, cuda, gpu, vram, rtx, None, "test-runner",
        macos_version, apple_silicon_gen,
    )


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
        self.assertEqual(
            set(cat.engines.keys()),
            {"llama-cpp", "mlx-lm", "omlx", "vllm", "splash", "polystrata", "strata", "ninfer"},
        )
        self.assertEqual(len(cat.all_releases()), 10)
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

    def test_fallback_ninfer_driver_declares_formal_and_live_queue_contract(self) -> None:
        from engine_gate.manifest import get_driver_manifest

        dm = get_driver_manifest()["ninfer"]
        self.assertTrue(dm.supports_formal_benchmark)
        self.assertTrue(dm.supports_live_queue)
        self.assertEqual(dm.version_path, "/health")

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
        mac_plans, mac_skipped = plan_track_runs(
            self.catalog,
            _host("darwin", "arm64", metal=True, macos_version="26.4", apple_silicon_gen=3),
        )
        self.assertEqual(
            {p.track for p in mac_plans},
            {"llama-cpp-upstream", "llama-cpp-prism", "mlx-lm", "omlx", "vllm", "splash", "polystrata", "strata"},
        )
        self.assertEqual({s.track for s in mac_skipped}, {"llama-cpp-prism-win", "ninfer"})
        self.assertTrue(all(s.exit_code == EXIT_SKIPPED_UNSUPPORTED for s in mac_skipped))

        m2_plans, m2_skipped = plan_track_runs(
            self.catalog,
            _host("darwin", "arm64", metal=True, macos_version="26.4", apple_silicon_gen=2),
            tracks=("splash",),
        )
        self.assertEqual(m2_plans, [])
        self.assertEqual(m2_skipped[0].status, STATUS_SKIPPED_UNSUPPORTED)
        self.assertIn("Apple M3+", m2_skipped[0].reason)
        self.assertIn("macOS 26.4+", m2_skipped[0].reason)

        cpu_plans, cpu_skipped = plan_track_runs(self.catalog, _host("linux", "amd64"))
        self.assertEqual([(p.track, p.target) for p in cpu_plans], [("llama-cpp-upstream", "linux/amd64:cpu"), ("llama-cpp-prism", "linux/amd64:cpu")])
        self.assertTrue({"mlx-lm", "omlx", "vllm", "splash", "ninfer"}.issubset({s.track for s in cpu_skipped}))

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

    def test_isolated_env_filters_mise_shims_and_preserves_mise_dirs(self) -> None:
        import os
        from unittest.mock import patch
        from engine_gate import _util
        from engine_gate._util import isolated_env

        calls: list[list[str]] = []

        class _Completed:
            returncode = 0

            def __init__(self, stdout: str) -> None:
                self.stdout = stdout

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp).resolve()
            uv_dir, py_dir, go_dir = root / "uv" / "bin", root / "py" / "bin", root / "go" / "bin"
            for directory in (uv_dir, py_dir, go_dir):
                directory.mkdir(parents=True)
            mapping = {
                "uv": str(uv_dir / "uv"),
                "python3": str(py_dir / "python3"),
                "python": str(py_dir / "python"),
                "go": str(go_dir / "go"),
            }

            def _fake_run(cmd: list[str], *, capture_output: bool = False, text: bool = False, check: bool = False) -> _Completed:
                del capture_output, text, check
                calls.append(cmd)
                return _Completed(mapping.get(cmd[-1], ""))

            with patch.object(_util.shutil, "which", side_effect=lambda n: "mise" if n == "mise" else None):
                with patch.object(_util.subprocess, "run", side_effect=_fake_run):
                    dirs = _util._resolve_real_tool_dirs()
            self.assertEqual(calls, [["mise", "which", t] for t in ("uv", "python3", "python", "go")])
            self.assertEqual(dirs, [str(uv_dir.resolve()), str(py_dir.resolve()), str(go_dir.resolve())])

            entries = [
                "/opt/mise/shims",
                "/opt/tools/mise-data/shims",
                "/opt/custom/mise-data/shims",
                "/opt/real/bin",
                "/usr/bin",
                "/opt/mise/shims-extra",
            ]
            raw_path = os.pathsep.join(entries)
            self.assertTrue(_util._is_mise_shims_entry(_util._normalize_path_entry(r"D:\inferyard\.tools\mise-data\shims"), set()))
            with patch.dict(
                "os.environ",
                {
                    "MISE_DATA_DIR": "/opt/custom/mise-data",
                    "MISE_CACHE_DIR": "/opt/custom/mise-cache",
                    "MISE_CONFIG_DIR": "/opt/custom/mise-config",
                    "MISE_TRUSTED_CONFIG_PATHS": "/opt/repo/mise.toml",
                    "UV_DEFAULT_INDEX": "https://mirror.example/uv-default",
                    "UV_INDEX_URL": "https://mirror.example/uv-index",
                    "UV_EXTRA_INDEX_URL": "https://mirror.example/uv-extra",
                    "PIP_INDEX_URL": "https://mirror.example/pip-index",
                    "PIP_EXTRA_INDEX_URL": "https://mirror.example/pip-extra",
                },
                clear=False,
            ):
                with patch.object(_util, "_resolve_real_tool_dirs", return_value=["/opt/real/bin"]):
                    cleaned = _util._sanitize_isolated_path(raw_path)
                    env = isolated_env(root / "work", cache_dir=root / "cache")
        self.assertEqual(cleaned.split(os.pathsep), ["/opt/real/bin", "/usr/bin", "/opt/mise/shims-extra"])
        preserved = (
            "MISE_DATA_DIR",
            "MISE_CACHE_DIR",
            "MISE_CONFIG_DIR",
            "MISE_TRUSTED_CONFIG_PATHS",
            "UV_DEFAULT_INDEX",
            "UV_INDEX_URL",
            "UV_EXTRA_INDEX_URL",
            "PIP_INDEX_URL",
            "PIP_EXTRA_INDEX_URL",
        )
        for key in preserved:
            self.assertIn(key, _util._PRESERVED_ENV_KEYS)
        self.assertEqual(env.get("MISE_DATA_DIR"), "/opt/custom/mise-data")
        self.assertEqual(env.get("MISE_TRUSTED_CONFIG_PATHS"), "/opt/repo/mise.toml")
        self.assertEqual(env.get("UV_DEFAULT_INDEX"), "https://mirror.example/uv-default")
        self.assertEqual(env.get("UV_INDEX_URL"), "https://mirror.example/uv-index")
        self.assertEqual(env.get("UV_EXTRA_INDEX_URL"), "https://mirror.example/uv-extra")
        self.assertEqual(env.get("PIP_INDEX_URL"), "https://mirror.example/pip-index")
        self.assertEqual(env.get("PIP_EXTRA_INDEX_URL"), "https://mirror.example/pip-extra")

    def test_isolated_env_fallback_shims_and_posix_case_dedup(self) -> None:
        import os
        from unittest.mock import patch
        from engine_gate import _util
        from engine_gate._util import isolated_env

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp).resolve()
            shims, tools = root / "mise-data" / "shims", root / "tools"
            cuda_upper, cuda_lower = root / "CUDA", root / "cuda"
            for directory in (shims, tools, cuda_upper, cuda_lower):
                directory.mkdir(parents=True, exist_ok=True)
            for executable in (shims / "python", tools / "python", tools / "go"):
                executable.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
                executable.chmod(0o755)
            paths = [shims, tools, cuda_upper, cuda_lower]
            with patch.dict(
                os.environ,
                {"HOME": str(root / "original-home"), "PATH": os.pathsep.join(map(str, paths)), "MISE_DATA_DIR": str(shims.parent)},
                clear=True,
            ):
                env = isolated_env(root / "work")
            result = env["PATH"].split(os.pathsep)
            self.assertEqual(env["HOME"], str(root / "work" / "home"))
            self.assertNotIn(str(shims), result)
            self.assertIn(str(tools), result)
            self.assertLess(result.index(str(tools)), result.index(str(cuda_upper)))
            if os.name == "nt":
                self.assertEqual(len(result), len({entry.lower() for entry in result}))
            else:
                self.assertIn(str(cuda_upper), result)
                self.assertIn(str(cuda_lower), result)
        with patch.object(_util.os, "name", "nt"):
            self.assertEqual(_util._normalize_path_entry(r"C:\CUDA"), _util._normalize_path_entry(r"c:\cuda"))

    def test_ninfer_default_health_timeout_headroom(self) -> None:
        from engine_gate.contract import (
            DEFAULT_HEALTH_TIMEOUT_S,
            NINFER_HEALTH_TIMEOUT_S,
            ContractOptions,
            effective_health_timeout_s,
        )
        from engine_gate.runner import build_parser

        win_host = _host("windows", "amd64", cuda=True, gpu="NVIDIA GeForce RTX 4060 Laptop GPU", vram=8188, rtx="40")
        plans, skipped = plan_track_runs(self.catalog, win_host, tracks=("ninfer",))
        self.assertEqual(skipped, [])
        plan = next(p for p in plans if p.target == "windows/amd64:cuda")
        opts = ContractOptions(inferyard_bin=Path("/bin/true"), cache_dir=Path("/tmp/cache"))
        self.assertEqual(opts.health_timeout_s, DEFAULT_HEALTH_TIMEOUT_S)
        self.assertEqual(effective_health_timeout_s(plan, opts), NINFER_HEALTH_TIMEOUT_S)
        self.assertEqual(NINFER_HEALTH_TIMEOUT_S, 600.0)
        self.assertEqual(effective_health_timeout_s(plan, replace(opts, health_timeout_s=240.0)), 240.0)
        self.assertEqual(effective_health_timeout_s(plan, replace(opts, health_timeout_s=5.0)), 5.0)
        self.assertEqual(effective_health_timeout_s(plan, replace(opts, health_timeout_s=420.0)), 420.0)
        llama_plan = plan_track_runs(self.catalog, _host("linux", "amd64"), tracks=("llama-cpp-upstream",))[0][0]
        self.assertEqual(effective_health_timeout_s(llama_plan, opts), DEFAULT_HEALTH_TIMEOUT_S)
        self.assertEqual(build_parser().parse_args([]).health_timeout, DEFAULT_HEALTH_TIMEOUT_S)
        self.assertEqual(build_parser().parse_args(["--health-timeout", "240"]).health_timeout, 240.0)
        launch = build_launch_spec(
            plan, executable=Path("C:/eng/ninfer-serve.exe"), engine_dir=Path("C:/eng"),
            model_path=Path("C:/models/qwen3.ninfer"), port=19001, work_dir=Path("C:/tmp"),
        )
        argv = list(launch.argv)
        self.assertEqual(argv[argv.index("--host-cache-mib") + 1], "1024")
        from engine_gate._util import isolated_env
        from engine_gate.discover_sources import _asset_pattern
        with tempfile.TemporaryDirectory() as tmp:
            cache = Path(tmp) / "cache"
            env = isolated_env(Path(tmp) / "work", cache_dir=cache)
            self.assertEqual(env.get("NINFER_DEVICE_PROFILES"), str(cache / "ninfer" / "device-profiles.json"))
        by_series = {b.gpu_series: _asset_pattern("ninfer", b) for b in self.catalog.get_track("ninfer").builds}
        self.assertIn("cuda12.9-sm", by_series["40"])
        self.assertIn("cuda13.4-sm", by_series["50"])

    def test_prepare_and_launch_commands_across_all_families(self) -> None:
        cli_bin, eng_dir, data_dir = Path("/bin/inferyard"), Path("/tmp/eng"), Path("/tmp/data")
        mac_plans, _ = plan_track_runs(
            self.catalog,
            _host("darwin", "arm64", metal=True, macos_version="26.4", apple_silicon_gen=4),
        )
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

            seen_work_dirs: list[Path] = []
            def _capture_launch(_p: EnginePlan, exe: Path, _ed: Path, mdl: Path, port: int, wd: Path) -> LaunchSpec:
                seen_work_dirs.append(wd)
                return LaunchSpec((sys.executable, str(exe), "--port", str(port)), wd, {}, "smollm2-gate", mdl)

            res = run_engine_contract(
                catalog, plan, host, opts,
                model_resolver=lambda _p, _c, _b, _e: fake_model,
                launch_builder=_capture_launch,
            )
            self.assertEqual(res.status, STATUS_PASS, res.reason)
            self.assertEqual(res.exit_code, EXIT_PASS)
            self.assertEqual(len(seen_work_dirs), 1)
            self.assertTrue(seen_work_dirs[0].is_relative_to(root / "cache" / "w"))
            self.assertFalse(seen_work_dirs[0].exists())
            self.assertEqual(list((root / "cache" / "w").iterdir()), [])

            # vLLM on POSIX gets a short exclusive VLLM_RPC_BASE_PATH (safe for AF_UNIX sun_path) that cleans up.
            if sys.platform != "win32":
                import os

                vllm_host = _host("linux", "amd64", cuda=True, gpu="NVIDIA GeForce RTX 4090", vram=24576, rtx="40")
                vllm_plan = plan_track_runs(catalog, vllm_host, tracks=("vllm",))[0][0]
                rpc_record = root / "vllm_rpc_path.txt"
                vllm_srv_body = (
                    "import os, pathlib, socket, tempfile, uuid\n"
                    "base = os.getenv('VLLM_RPC_BASE_PATH', tempfile.gettempdir())\n"
                    f"pathlib.Path({str(rpc_record)!r}).write_text(base, encoding='utf-8')\n"
                    "sock_path = f'{base}/{uuid.uuid4()}'\n"
                    "with socket.socket(socket.AF_UNIX) as sock:\n"
                    "    sock.bind(sock_path)\n"
                    "os.unlink(sock_path)\n"
                ) + _FAKE_SERVER_BODY
                vllm_dir = root / "vllm-case"
                vllm_dir.mkdir()
                _write_exec_script(vllm_dir / "fake_server.py", vllm_srv_body)
                vllm_cli = _write_exec_script(
                    vllm_dir / "fake_vllm_cli.py",
                    _FAKE_CLI_BODY.replace('["engine", "prepare"]', '["engine", "prepare-venv"]'),
                )
                vllm_model = vllm_dir / "hf"
                vllm_model.mkdir()
                vllm_res = run_engine_contract(
                    catalog,
                    vllm_plan,
                    vllm_host,
                    ContractOptions(
                        inferyard_bin=vllm_cli,
                        cache_dir=root / "cache",
                        stage_artifacts=False,
                        health_timeout_s=15.0,
                        inference_timeout_s=15.0,
                    ),
                    model_resolver=lambda _p, _c, _b, _e: vllm_model,
                )
                self.assertEqual(vllm_res.status, STATUS_PASS, vllm_res.reason)
                recorded_rpc = Path(rpc_record.read_text(encoding="utf-8").strip())
                self.assertLessEqual(len(os.fsencode(str(recorded_rpc))), 64)
                self.assertFalse(recorded_rpc.exists())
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
        from engine_gate import contract_stages, engines
        from engine_gate._util import isolated_env
        from engine_gate.engines import (
            GGUF_MODEL_FILENAME,
            POLYSTRATA_MODEL_FILENAME,
            resolve_model_fixture,
        )
        with tempfile.TemporaryDirectory() as tmp:
            root, cache = Path(tmp), Path(tmp) / "cache"
            with patch.dict(
                "os.environ",
                {
                    "LODY_GIT_CRED_CONTEXT_FILE": "/tmp/ctx",
                    "PROGRAMFILES": "C:\\Program Files",
                    "PROGRAMDATA": "C:\\ProgramData",
                    "SYSTEMDRIVE": "C:",
                    "UNRELATED_SECRET": "drop",
                },
                clear=False,
            ):
                env = isolated_env(root / "work", cache_dir=cache)
            self.assertEqual((env.get("LODY_GIT_CRED_CONTEXT_FILE"), "UNRELATED_SECRET" in env, env["HOME"]), ("/tmp/ctx", False, str(root / "work" / "home")))
            self.assertEqual((env.get("PROGRAMFILES"), env.get("PROGRAMDATA"), env.get("SYSTEMDRIVE")), ("C:\\Program Files", "C:\\ProgramData", "C:"))
            expected_tmp = str(root / "work" / "tmp")
            self.assertEqual((env.get("TMPDIR"), env.get("TEMP"), env.get("TMP")), (expected_tmp, expected_tmp, expected_tmp))
            self.assertTrue((root / "work" / "tmp").is_dir())
            (cache / "gguf").mkdir(parents=True, exist_ok=True)
            (cache / "gguf" / GGUF_MODEL_FILENAME).write_bytes(b"GGUF")
            mac_plans, _ = plan_track_runs(self.base_catalog, _host("darwin", "arm64", metal=True), tracks=("strata", "polystrata", "omlx"))
            by_t = {p.track: p for p in mac_plans}
            with self.assertRaises(FileNotFoundError):
                resolve_model_fixture(by_t["strata"], cache_dir=cache, inferyard_bin=Path("/bin/true"), env=env)
            poly_urls: list[str] = []

            def _fake_ensure(
                url: str,
                dest: Path,
                *,
                timeout_s: float = 300.0,
                expected_sha256: str = "",
                fallback_urls: tuple[str, ...] = (),
            ) -> Path:
                del timeout_s, expected_sha256, fallback_urls
                poly_urls.append(url)
                dest.parent.mkdir(parents=True, exist_ok=True)
                dest.write_bytes(b"FAKE")
                return dest

            with patch.object(engines, "ensure_cached_file", side_effect=_fake_ensure):
                poly_got = resolve_model_fixture(by_t["polystrata"], cache_dir=cache, inferyard_bin=Path("/bin/true"), env=env)
            self.assertEqual(poly_got.name, POLYSTRATA_MODEL_FILENAME)
            self.assertNotEqual(poly_got.parent, cache / "gguf")
            self.assertTrue(any(u.endswith(POLYSTRATA_MODEL_FILENAME) for u in poly_urls))
            with self.assertRaises(FileNotFoundError):
                resolve_model_fixture(by_t["strata"], cache_dir=cache, inferyard_bin=Path("/bin/true"), env=env)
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


class TestSplashIntegration(unittest.TestCase):
    def setUp(self) -> None:
        self.catalog = load_catalog(DEFAULT_MANIFEST_PATH)
        self.splash_rel = self.catalog.get_track("splash")

    def test_splash_manifest_fallback_sync_and_darwin_hardware_probing(self) -> None:
        from engine_gate.host import detect_host_capabilities, parse_apple_silicon_gen, probe_darwin_hardware
        from engine_gate.manifest import (
            compare_dot_version,
            get_driver_manifest,
            parse_driver_manifest,
            resolve_builds_for_host,
            unsupported_reason,
        )

        # Fallback driver manifest covers every family in engines/verified.json including Splash metadata.
        manifest = get_driver_manifest()
        self.assertTrue(set(self.catalog.engines.keys()).issubset(set(manifest.keys())))
        splash_dm = manifest["splash"]
        self.assertEqual(splash_dm.update_strategy, "direct_binary")
        self.assertEqual(splash_dm.serve_binary_names, ("splash",))
        self.assertTrue(splash_dm.apple_silicon_only)
        self.assertEqual(splash_dm.min_macos_version, "26.4")
        self.assertEqual(splash_dm.min_apple_silicon_gen, 3)
        self.assertEqual(splash_dm.version_path, "/status")

        # parse_driver_manifest parses min_macos_version and min_apple_silicon_gen from CLI JSON.
        parsed = parse_driver_manifest([{
            "id": "splash",
            "display_name": "Splash",
            "primary_format": "gguf",
            "update_strategy": "direct_binary",
            "serve_binary_names": ["splash"],
            "apple_silicon_only": True,
            "min_macos_version": "26.4",
            "min_apple_silicon_gen": 3,
        }])
        self.assertEqual(parsed["splash"].min_macos_version, "26.4")
        self.assertEqual(parsed["splash"].min_apple_silicon_gen, 3)

        # Apple Silicon brand parsing, dot-version comparator, and Darwin hardware probe.
        self.assertEqual(parse_apple_silicon_gen("Apple M5 Pro"), 5)
        self.assertEqual(parse_apple_silicon_gen("Apple M3"), 3)
        self.assertEqual(parse_apple_silicon_gen("Apple M2 Max"), 2)
        self.assertEqual(parse_apple_silicon_gen("Intel(R) Core(TM) i9"), 0)
        self.assertEqual(compare_dot_version("26.4", "26.4"), 0)
        self.assertEqual(compare_dot_version("27.2.1", "26.4"), 1)
        self.assertEqual(compare_dot_version("26.3.9", "26.4"), -1)
        self.assertEqual(compare_dot_version("15.7", "26.4"), -1)
        self.assertIsNone(compare_dot_version("", "26.4"))

        def fake_darwin_cmd(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd == ["sw_vers", "-productVersion"]:
                return subprocess.CompletedProcess(cmd, 0, "27.2.1\n", "")
            if cmd == ["sysctl", "-n", "machdep.cpu.brand_string"]:
                return subprocess.CompletedProcess(cmd, 0, "Apple M5 Pro\n", "")
            return subprocess.CompletedProcess(cmd, 1, "", "unsupported")

        self.assertEqual(probe_darwin_hardware(fake_darwin_cmd), ("27.2.1", 5))
        probed_host = detect_host_capabilities(
            os_override="darwin", arch_override="arm64", check_lock=False,
            darwin_probe=lambda: ("26.4", 3),
        )
        self.assertEqual((probed_host.macos_version, probed_host.apple_silicon_gen), ("26.4", 3))

        # Hardware gating matrix: M3+/26.4+ accepted; M2, macOS <26.4, unknown Darwin, Linux, Windows skipped.
        for ok_host in (
            _host("darwin", "arm64", metal=True, macos_version="26.4", apple_silicon_gen=3),
            _host("darwin", "arm64", metal=True, macos_version="27.2.1", apple_silicon_gen=5),
        ):
            matched = resolve_builds_for_host(self.splash_rel, ok_host)
            self.assertEqual(len(matched), 1)
            self.assertEqual(matched[0][0], "darwin/arm64")
            self.assertEqual(matched[0][1].id, "engine-splash-macos-arm64")

        for bad_host, expected_hint in (
            (_host("darwin", "arm64", metal=True, macos_version="26.4", apple_silicon_gen=2), "Apple M2"),
            (_host("darwin", "arm64", metal=True, macos_version="15.7", apple_silicon_gen=4), "macOS=15.7"),
            (_host("darwin", "arm64", metal=True, macos_version="26.3", apple_silicon_gen=3), "macOS=26.3"),
            (_host("darwin", "arm64", metal=True), "unknown Apple Silicon"),
            (_host("linux", "amd64", cuda=True, gpu="NVIDIA GeForce RTX 4090", vram=24576, rtx="40"), "linux/amd64"),
            (_host("windows", "amd64", cuda=True, gpu="NVIDIA GeForce RTX 4090", vram=24576, rtx="40"), "windows/amd64"),
        ):
            self.assertEqual(resolve_builds_for_host(self.splash_rel, bad_host), [])
            reason = unsupported_reason(self.splash_rel, bad_host)
            self.assertIn("Apple M3+", reason)
            self.assertIn("macOS 26.4+", reason)
            self.assertIn(expected_hint, reason)

    def test_splash_asset_pattern_and_github_release_discovery(self) -> None:
        from engine_gate.discover_sources import _asset_pattern, _matches_asset_pattern, discover_github_release

        build = self.splash_rel.builds[0]
        pattern = _asset_pattern("splash", build)
        self.assertEqual(pattern, "splash-*-arm64-macos*.tar.gz")
        self.assertTrue(_matches_asset_pattern("splash-1.9.1-arm64-macos26.tar.gz", pattern))
        self.assertTrue(_matches_asset_pattern("splash-1.10.0-arm64-macos27.tar.gz", pattern))
        for rejected in (
            "splash-1.9.1-arm64-macos26.tar.gz.sha256",
            "splash-1.9.1.arm64_tahoe.bottle.tar.gz",
            "splash-1.9.1-arm64-macos26.bottle.tar.gz",
            "Splash-1.9.1.dmg",
        ):
            self.assertFalse(_matches_asset_pattern(rejected, pattern), f"must reject {rejected}")

        def fake_fetch(url: str, _headers: dict[str, str]) -> JsonData:
            self.assertIn("incoai/splash/releases", url)
            return [{
                "tag_name": "1.10.0",
                "draft": False,
                "prerelease": False,
                "assets": [
                    _gh_asset("Splash-1.10.0.dmg", "https://example.com/Splash-1.10.0.dmg", 900, _SHA_B),
                    _gh_asset("splash-1.10.0.arm64_tahoe.bottle.tar.gz", "https://example.com/bottle.tar.gz", 910, _SHA_C),
                    _gh_asset("splash-1.10.0-arm64-macos26.bottle.tar.gz", "https://example.com/bottle2.tar.gz", 915, _SHA_D),
                    _gh_asset("splash-1.10.0-arm64-macos26.tar.gz.sha256", "https://example.com/tar.sha256", 96, _SHA_E),
                    _gh_asset("splash-1.10.0-arm64-macos26.tar.gz", "https://example.com/splash-1.10.0-arm64-macos26.tar.gz", 128000000, _SHA_A),
                ],
            }]

        updated, diff = discover_github_release(
            self.splash_rel, fetch_json=fake_fetch, hash_downloader=lambda _u, _h: (_SHA_F, 1), no_download_hash=False,
        )
        self.assertTrue(diff.changed)
        self.assertEqual((updated.id, updated.version, updated.revision), ("splash-1.10.0", "1.10.0", "1.10.0"))
        self.assertEqual(updated.verification.status, "pending")
        self.assertEqual(updated.builds[0].title, "Splash · 1.10.0")
        self.assertEqual(updated.builds[0].artifacts[0].filename, "splash-1.10.0-arm64-macos26.tar.gz")
        self.assertEqual(updated.builds[0].artifacts[0].sha256, _SHA_A)

    def test_splash_plan_prepare_fixture_launch_and_wrapper_discovery(self) -> None:
        from unittest.mock import patch
        from engine_gate.contract_stages import discover_executable, poll_server_ready
        from engine_gate.diagnose import ACTION_FIX_ENV_FIXTURE, CLASS_MISSING_FIXTURE, classify_failure
        from engine_gate.engines import DEFAULT_SERVED_MODEL, GGUF_MODEL_FILENAME, resolve_model_fixture

        m5_host = _host("darwin", "arm64", metal=True, macos_version="27.2.1", apple_silicon_gen=5)
        plans, skipped = plan_track_runs(self.catalog, m5_host, tracks=("splash",))
        self.assertEqual(skipped, [])
        self.assertEqual(len(plans), 1)
        plan = plans[0]
        self.assertEqual(plan.model_id, "local-splash-fixture")
        self.assertEqual(plan.model_kind, "splash")
        self.assertEqual(plan.model_env_var, "INFERYARD_GATE_SPLASH_MODEL")
        self.assertEqual(plan.health_paths, ("/ready", "/health", "/v1/models"))

        prep_cmd = build_prepare_command(
            self.catalog, plan, inferyard_bin=Path("/bin/inferyard"),
            engine_dir=Path("/tmp/eng"), data_dir=Path("/tmp/data"),
        )
        self.assertEqual(prep_cmd[:4], [str(Path("/bin/inferyard")), "engine", "prepare", "--source"])
        self.assertIn(plan.build.artifacts[0].sha256, prep_cmd)

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            cache = root / "cache"
            # SmolLM2 GGUF in cache/gguf must NEVER be used as fallback for Splash.
            (cache / "gguf").mkdir(parents=True)
            (cache / "gguf" / GGUF_MODEL_FILENAME).write_bytes(b"GGUF")
            with patch.dict("os.environ", {"INFERYARD_GATE_SPLASH_MODEL": "", "INFERYARD_GATE_SPLASH_DRAFT_MODEL": ""}, clear=False):
                with self.assertRaises(FileNotFoundError) as missing_ctx:
                    resolve_model_fixture(plan, cache_dir=cache, inferyard_bin=Path("/bin/true"), env={})
                self.assertIn("INFERYARD_GATE_SPLASH_MODEL", str(missing_ctx.exception))
                self.assertIn("INFERYARD_GATE_SPLASH_DRAFT_MODEL", str(missing_ctx.exception))
                self.assertEqual(
                    classify_failure("prepare", str(missing_ctx.exception)),
                    (CLASS_MISSING_FIXTURE, ACTION_FIX_ENV_FIXTURE),
                )

                # Cache MLX directory under cache/splash/
                mlx_dir = cache / "splash" / "qwen3.8-mlx"
                mlx_dir.mkdir(parents=True)
                (mlx_dir / "config.json").write_text("{}", encoding="utf-8")
                self.assertEqual(
                    resolve_model_fixture(plan, cache_dir=cache, inferyard_bin=Path("/bin/true"), env={}),
                    mlx_dir,
                )

                # Cache GGUF under cache/splash/ takes precedence over MLX dir.
                gguf_file = cache / "splash" / "qwen3.8.gguf"
                gguf_file.write_bytes(b"GGUF")
                self.assertEqual(
                    resolve_model_fixture(plan, cache_dir=cache, inferyard_bin=Path("/bin/true"), env={}),
                    gguf_file,
                )

            # Explicit INFERYARD_GATE_SPLASH_MODEL env override works for both GGUF and MLX dir.
            ext_mlx = root / "custom-mlx"
            ext_mlx.mkdir()
            (ext_mlx / "config.json").write_text("{}", encoding="utf-8")
            with patch.dict("os.environ", {"INFERYARD_GATE_SPLASH_MODEL": str(ext_mlx)}, clear=False):
                self.assertEqual(
                    resolve_model_fixture(plan, cache_dir=cache, inferyard_bin=Path("/bin/true"), env={}),
                    ext_mlx.resolve(),
                )

            # build_launch_spec without and with INFERYARD_GATE_SPLASH_DRAFT_MODEL.
            wrapper = root / "splash-eng" / "splash"
            with patch.dict("os.environ", {"INFERYARD_GATE_SPLASH_DRAFT_MODEL": ""}, clear=False):
                launch_no_draft = build_launch_spec(
                    plan, executable=wrapper, engine_dir=wrapper.parent,
                    model_path=gguf_file, port=19123, work_dir=root,
                )
            self.assertEqual(
                launch_no_draft.argv,
                (
                    str(wrapper), "serve", "--model", "local/splash-gate", "--model-dir", str(gguf_file),
                    "--served-model-name", DEFAULT_SERVED_MODEL, "--announce-served-name",
                    "--max-context", "2048", "--max-concurrent-requests", "1", "--no-webui",
                    "--host", "127.0.0.1", "--port", "19123",
                ),
            )
            self.assertEqual(launch_no_draft.env.get("HF_HUB_OFFLINE"), "1")
            self.assertNotIn("--draft-model", launch_no_draft.argv)

            draft_path = str(root / "dflash2-draft.gguf")
            with patch.dict("os.environ", {"INFERYARD_GATE_SPLASH_DRAFT_MODEL": draft_path}, clear=False):
                launch_draft = build_launch_spec(
                    plan, executable=wrapper, engine_dir=wrapper.parent,
                    model_path=gguf_file, port=19124, work_dir=root,
                )
            self.assertIn("--draft-model", launch_draft.argv)
            self.assertEqual(launch_draft.argv[launch_draft.argv.index("--draft-model") + 1], draft_path)

            # discover_executable picks root splash wrapper, NEVER internal engine/splash.
            eng_dir = root / "splash-pkg"
            (eng_dir / "install").mkdir(parents=True)
            (eng_dir / "engine").mkdir(parents=True)
            (eng_dir / "install" / "launcher.py").write_text("# launcher\n", encoding="utf-8")
            (eng_dir / "engine" / "splash").write_bytes(b"macho")
            with self.assertRaises(RuntimeError):
                discover_executable(plan, {}, eng_dir)
            root_wrapper = eng_dir / "splash"
            root_wrapper.write_text("#!/bin/sh\n", encoding="utf-8")
            exe, _, _ = discover_executable(plan, {}, eng_dir)
            self.assertEqual(exe, root_wrapper)

            # poll_server_ready honors Splash's /ready probe (waits on 503 even when /health is 404).
            ready_calls = [0]

            class SplashHandler(BaseHTTPRequestHandler):
                def log_message(self, _fmt: str, *_args: str | int) -> None:
                    return

                def do_GET(self) -> None:
                    if self.path == "/ready":
                        ready_calls[0] += 1
                        code = 503 if ready_calls[0] == 1 else 200
                        body = json.dumps({"ready": code == 200}).encode("utf-8")
                        self.send_response(code)
                        self.send_header("Content-Type", "application/json")
                        self.end_headers()
                        self.wfile.write(body)
                    elif self.path == "/v1/models":
                        body = json.dumps({"data": [{"id": "smollm2-gate"}]}).encode("utf-8")
                        self.send_response(200)
                        self.send_header("Content-Type", "application/json")
                        self.end_headers()
                        self.wfile.write(body)
                    else:
                        self.send_response(404)
                        self.end_headers()

            srv = HTTPServer(("127.0.0.1", 0), SplashHandler)
            thread = threading.Thread(target=srv.serve_forever, daemon=True)
            thread.start()
            try:
                fake_proc = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(30)"])
                try:
                    served_id = poll_server_ready(
                        f"http://127.0.0.1:{srv.server_port}", fake_proc, root / "s.log", 5.0, "fallback",
                        health_paths=plan.health_paths,
                    )
                    self.assertEqual(served_id, "smollm2-gate")
                    self.assertGreaterEqual(ready_calls[0], 2)
                finally:
                    fake_proc.terminate()
                    fake_proc.wait(timeout=5.0)
            finally:
                srv.shutdown()
                srv.server_close()
                thread.join(timeout=2.0)

    def test_splash_promote_verify_manifest_and_fail_closed_upgrade(self) -> None:
        self.assertEqual(promote_main(["--verify-manifest", str(DEFAULT_MANIFEST_PATH)]), 0)
        now = datetime(2026, 12, 23, 12, 0, 0, tzinfo=UTC)
        now_iso = "2026-12-23T12:00:00Z"
        splash_cand = replace(
            self.splash_rel, id="splash-1.10.0", version="1.10.0", revision="1.10.0",
            verification=VerificationSpec("pending", now_iso, ("darwin/arm64",), (), ()),
            builds=(replace(self.splash_rel.builds[0], artifacts=(replace(self.splash_rel.builds[0].artifacts[0], version="1.10.0", sha256=_SHA_A),)),),
        )
        cand_cat = replace(
            self.catalog,
            engines={**self.catalog.engines, "splash": replace(self.catalog.engines["splash"], releases=(splash_cand,))},
        )
        self.assertEqual(evaluate_promotion(self.catalog, cand_cat, [], now=now).promoted, ())
        att = _pass_attestation(splash_cand, "darwin/arm64", _SHA_A, now_iso)
        report = evaluate_promotion(self.catalog, cand_cat, [att], now=now)
        self.assertEqual([p.track for p in report.promoted], ["splash"])
        self.assertEqual(verify_manifest_upgrade(self.catalog, report.merged_catalog, now=now), [])


_FAKE_TUNE_CLI_BODY = """
import json, pathlib, shutil, socket, sys

args = sys.argv[1:]
here = pathlib.Path(__file__).parent
ctrl_path = here / "tune_control.json"
ctrl = json.loads(ctrl_path.read_text(encoding="utf-8")) if ctrl_path.is_file() else {}
events_path = here / "tune_events.jsonl"

def flag(n):
    return args[args.index(n) + 1] if n in args else ""

def emit(d):
    print(json.dumps(d))

def log_event(ev):
    with events_path.open("a", encoding="utf-8") as fh:
        fh.write(json.dumps(ev) + "\\n")

if args[:2] == ["engine", "prepare"]:
    out = pathlib.Path(flag("--out"))
    out.mkdir(parents=True, exist_ok=True)
    if sys.platform == "win32":
        py_srv = out / "llama-server.py"
        shutil.copy2(here / "fake_server.py", py_srv)
        srv = out / "llama-server.cmd"
        srv.write_text(f'@echo off\\r\\n"{sys.executable}" "{py_srv}" %*\\r\\n', encoding="utf-8")
    else:
        srv = out / "llama-server"
        shutil.copy2(here / "fake_server.py", srv)
        srv.chmod(0o755)
    emit({"status": "prepared", "details": {"engine": str(srv)}})
elif args[:2] == ["engine", "prepare-venv"]:
    out = pathlib.Path(flag("--out"))
    py_dir = out / "venv" / "bin"
    py_dir.mkdir(parents=True, exist_ok=True)
    srv = py_dir / "python3"
    shutil.copy2(here / "fake_server.py", srv)
    srv.chmod(0o755)
    inst = out / "installation.json"
    inst.write_text(json.dumps({"family": flag("--family"), "executable": str(srv), "working_directory": str(out)}), encoding="utf-8")
    emit({"status": "prepared", "details": {"engine": str(srv), "installation_path": str(inst)}})
elif args[:2] == ["engine", "check"]:
    emit({"status": "checked", "details": {"eligible": True}})
elif args[:2] == ["engine", "init-installation"]:
    out = pathlib.Path(flag("--out"))
    out.write_text(json.dumps({"family": flag("--family"), "executable": flag("--executable")}), encoding="utf-8")
    emit({"status": "prepared", "details": {"installation_path": str(out)}})
elif args[:1] == ["init"]:
    b = pathlib.Path(flag("--out")) / "bundles"
    b.mkdir(parents=True, exist_ok=True)
    (b / "zh-svg-pelican.json").write_text("{}", encoding="utf-8")
    emit({"status": "prepared"})
elif args[:2] == ["config", "create"]:
    out = pathlib.Path(flag("--out"))
    out.mkdir(parents=True, exist_ok=True)
    inst_p = flag("--installation")
    port_v = flag("--port") or "18080"
    (here / "stage2_port.txt").write_text(port_v, encoding="utf-8")
    toml_txt = (
        f'[conditions]\\n[engine]\\ninstallation_path = {json.dumps(inst_p)}\\n'
        f'served_model = "smollm2-gate"\\nstartup_args = ["--port", {json.dumps(port_v)}]\\n'
    )
    (out / "candidate.toml").write_text(toml_txt, encoding="utf-8")
    emit({"status": "prepared"})
elif args[:2] == ["config", "bind"]:
    out = pathlib.Path(flag("--out"))
    out.mkdir(parents=True, exist_ok=True)
    (out / "config.toml").write_text("bound = true\\n", encoding="utf-8")
    emit({"status": "prepared"})
elif args[:1] == ["run"]:
    ev = pathlib.Path(flag("--config")).parent / "evidence"
    ev.mkdir(parents=True, exist_ok=True)
    emit({"status": "finished", "completeness": "complete", "evidence_dir": str(ev)})
elif args[:1] == ["verify"]:
    emit({"status": "verified", "completeness": "complete"})
elif args[:1] == ["tune"]:
    fam = args[1] if len(args) > 1 else ""
    is_plan = "--plan" in args
    port_open_at_tune = None
    port_file = here / "stage2_port.txt"
    if port_file.is_file():
        stage2_port = int(port_file.read_text(encoding="utf-8").strip())
        try:
            with socket.create_connection(("127.0.0.1", stage2_port), timeout=0.2):
                port_open_at_tune = True
        except OSError:
            port_open_at_tune = False
    log_event({"phase": "plan" if is_plan else "run", "family": fam, "args": args, "stage2_port_open": port_open_at_tune})
    mode = ctrl.get("mode", "tuned")
    source_id = ctrl.get("source", f"{fam.replace('-', '_')}_auto")

    if is_plan:
        if mode == "plan_exit_error":
            print("plan exploded", file=sys.stderr)
            sys.exit(4)
        if mode == "plan_bad_json":
            print("not-json-output")
            sys.exit(0)
        if mode == "plan_unsupported":
            emit({
                "command": f"tune {fam}",
                "status": "unsupported",
                "completeness": "complete",
                "details": {
                    "engine": fam,
                    "plan": {"supported": False, "unsupported_reason": "model needs no tuning on this host"},
                },
            })
            sys.exit(0)
        emit({
            "command": f"tune {fam}",
            "status": "planned",
            "completeness": "complete",
            "details": {
                "engine": fam,
                "plan": {"supported": True, "mode": "quick", "goal": "speed", "use": "chat", "try": [{"name": "flash_attn_on"}]},
            },
        })
        sys.exit(0)

    if mode == "run_exit_error":
        print("all arms failed: /Users/alice/secret token=ghp_1234567890abcdef", file=sys.stderr)
        sys.exit(4)

    out_file = pathlib.Path(flag("--out")) if "--out" in args else None
    outcome = "no_gain" if mode == "no_gain" else "tuned"
    if out_file is not None:
        if mode == "missing_artifact":
            pass
        elif mode == "corrupt_artifact":
            out_file.write_text("{corrupt json", encoding="utf-8")
        elif mode == "bad_source":
            out_file.write_text(json.dumps({
                "schema_version": 1,
                "engine": fam,
                "source": "manual",
                "outcome": outcome,
                "model_path": "/Users/alice/private/model.gguf",
            }), encoding="utf-8")
        elif fam == "strata":
            prov = {"source": source_id, "mode": "quick", "goal": "speed", "use": "chat"}
            doc = {"model_name": "Qwen4-35B", "args": ["--kv-grow"]}
            if mode != "missing_strata_prov":
                doc["inferyard_tuning"] = prov
            out_file.write_text(json.dumps(doc), encoding="utf-8")
        else:
            out_file.write_text(json.dumps({
                "schema_version": 1,
                "engine": fam,
                "source": source_id,
                "outcome": outcome,
                "cli_args": ["-fa", "on"] if outcome == "tuned" else [],
                "overlay": {"source": source_id},
                "result": {"outcome": outcome, "supported": True},
            }), encoding="utf-8")

    emit({
        "command": f"tune {fam}",
        "status": outcome,
        "completeness": "complete",
        "details": {
            "engine": fam,
            "result": {"outcome": outcome, "supported": True, "gain_pct": 12.5 if outcome == "tuned" else 0.0},
            "overlay": {"source": source_id},
        },
    })
else:
    sys.exit(2)
"""


class TestAutoTuneStage(unittest.TestCase):
    def setUp(self) -> None:
        self.catalog = load_catalog(DEFAULT_MANIFEST_PATH)

    def test_driver_manifest_supports_native_auto_tune_fallback_and_cli_parsing(self) -> None:
        from engine_gate.manifest import get_driver_manifest, load_driver_manifest

        self.assertEqual(
            REQUIRED_STAGES,
            ("prepare", "start_health", "inference", "mini_benchmark", "teardown"),
        )
        manifest = get_driver_manifest()
        for fam in ("strata", "splash", "llama-cpp", "mlx-lm", "vllm"):
            self.assertTrue(manifest[fam].supports_native_auto_tune, f"{fam} must support native auto-tune")
        for fam in ("omlx", "polystrata", "ninfer"):
            self.assertFalse(manifest[fam].supports_native_auto_tune, f"{fam} must not support native auto-tune")

        with tempfile.TemporaryDirectory() as tmp:
            fake_list_cli = _write_exec_script(
                Path(tmp) / "fake_list_cli.py",
                """
                import json, sys
                if sys.argv[1:4] == ["engine", "list", "--json"]:
                    print(json.dumps([
                        {"id": "llama-cpp", "display_name": "llama.cpp", "supports_native_auto_tune": True},
                        {"id": "omlx", "display_name": "oMLX"},
                    ]))
                    sys.exit(0)
                sys.exit(2)
                """,
            )
            loaded = load_driver_manifest(fake_list_cli, strict=True, activate=False)
            self.assertTrue(loaded["llama-cpp"].supports_native_auto_tune)
            self.assertFalse(loaded["omlx"].supports_native_auto_tune)

    def test_auto_tune_command_construction_for_all_five_families(self) -> None:
        from unittest.mock import patch
        from engine_gate.contract_stages import build_auto_tune_commands, expected_auto_tune_source

        mac_host = _host("darwin", "arm64", metal=True, macos_version="26.4", apple_silicon_gen=4)
        mac_plans, _ = plan_track_runs(self.catalog, mac_host)
        by_family = {p.family: p for p in mac_plans}

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            cli_bin = root / "inferyard"
            work_dir = root / "work"
            work_dir.mkdir()
            eng_dir = root / "engine"
            eng_dir.mkdir()
            inst_canonical = eng_dir / "installation.json"
            inst_canonical.write_text("{}", encoding="utf-8")
            inst_gate = work_dir / "gate-installation.json"
            inst_gate.write_text("{}", encoding="utf-8")

            # 1) llama-cpp with non-canonical gate-installation.json -> uses --engine <llama-server>
            llama_bin = eng_dir / "llama-server"
            llama_plan_cmd, llama_run_cmd, llama_out = build_auto_tune_commands(
                by_family["llama-cpp"], inferyard_bin=cli_bin, executable=llama_bin,
                inst_path=inst_gate, engine_dir=eng_dir, model_path=root / "m.gguf",
                work_dir=work_dir, tune_minutes=1.5, boot_timeout_s=120.0,
            )
            self.assertEqual(llama_out, work_dir / "auto-tune.json")
            self.assertEqual(llama_plan_cmd[:5], [str(cli_bin), "tune", "llama-cpp", "--engine", str(llama_bin)])
            self.assertNotIn("--installation", llama_plan_cmd)
            self.assertEqual(llama_plan_cmd[-2:], ["--plan", "--json"])
            self.assertIn("--minutes", llama_run_cmd)
            self.assertEqual(llama_run_cmd[llama_run_cmd.index("--minutes") + 1], "1.5")
            self.assertEqual(llama_run_cmd[llama_run_cmd.index("--boot-timeout") + 1], "120")
            self.assertEqual(llama_run_cmd[llama_run_cmd.index("--out") + 1], str(llama_out))
            self.assertEqual(expected_auto_tune_source("llama-cpp"), "llama_cpp_auto")

            # 2) splash with canonical installation.json + optional INFERYARD_GATE_SPLASH_DRAFT_MODEL
            draft_path = str(root / "draft.gguf")
            with patch.dict("os.environ", {"INFERYARD_GATE_SPLASH_DRAFT_MODEL": draft_path}, clear=False):
                sp_plan, sp_run, _ = build_auto_tune_commands(
                    by_family["splash"], inferyard_bin=cli_bin, executable=eng_dir / "splash",
                    inst_path=inst_canonical, engine_dir=eng_dir, model_path=root / "qwen.gguf",
                    work_dir=work_dir, tune_minutes=2.0,
                )
            self.assertEqual(sp_plan[:5], [str(cli_bin), "tune", "splash", "--installation", str(inst_canonical)])
            self.assertEqual(sp_plan[sp_plan.index("--draft-model") + 1], draft_path)
            self.assertEqual(sp_run[sp_run.index("--draft-model") + 1], draft_path)
            self.assertEqual(expected_auto_tune_source("splash"), "splash_auto")

            # 3) mlx-lm & vllm with canonical installation.json -> --installation
            for fam, want_src in (("mlx-lm", "mlx_lm_auto"), ("vllm", "vllm_auto")):
                p_cmd, r_cmd, _ = build_auto_tune_commands(
                    by_family[fam], inferyard_bin=cli_bin, executable=eng_dir / "venv" / "bin" / "python3",
                    inst_path=inst_canonical, engine_dir=eng_dir, model_path=root / "hf-dir",
                    work_dir=work_dir, tune_minutes=2.0,
                )
                self.assertEqual(p_cmd[:5], [str(cli_bin), "tune", fam, "--installation", str(inst_canonical)])
                self.assertIn("--boot-timeout", r_cmd)
                self.assertEqual(expected_auto_tune_source(fam), want_src)

            # 4) strata uses --engine-dir (never --installation/--engine/--boot-timeout) and --no-quiet-check on run
            st_plan, st_run, _ = build_auto_tune_commands(
                by_family["strata"], inferyard_bin=cli_bin, executable=eng_dir / ".venv" / "bin" / "python",
                inst_path=inst_canonical, engine_dir=eng_dir, model_path=root / "strata-qwen.json",
                work_dir=work_dir, tune_minutes=2.0,
            )
            self.assertEqual(st_plan[:5], [str(cli_bin), "tune", "strata", "--engine-dir", str(inst_canonical)])
            for forbidden in ("--installation", "--engine", "--boot-timeout"):
                self.assertNotIn(forbidden, st_plan)
                self.assertNotIn(forbidden, st_run)
            self.assertNotIn("--no-quiet-check", st_plan)
            self.assertIn("--no-quiet-check", st_run)
            self.assertEqual(st_run[st_run.index("--out") + 1], str(work_dir / "auto-tune.json"))
            self.assertEqual(expected_auto_tune_source("strata"), "strata_auto")

            # Strata falls back to engine_dir when inst_path is not canonical installation.json
            st_plan_fb, _, _ = build_auto_tune_commands(
                by_family["strata"], inferyard_bin=cli_bin, executable=eng_dir / ".venv" / "bin" / "python",
                inst_path=inst_gate, engine_dir=eng_dir, model_path=root / "strata-qwen.json",
                work_dir=work_dir, tune_minutes=2.0,
            )
            self.assertEqual(st_plan_fb[:5], [str(cli_bin), "tune", "strata", "--engine-dir", str(eng_dir)])

    def test_auto_tune_contract_pass_fail_skip_ordering_and_lock_hygiene(self) -> None:
        from unittest.mock import patch
        from engine_gate import contract as contract_mod
        from engine_gate.diagnose import CLASS_AUTO_TUNE, CLASS_INFRA_TRANSIENT
        from engine_gate.models import EngineRunResult

        host = _host("linux", "amd64")
        plan = plan_track_runs(self.catalog, host, tracks=("llama-cpp-upstream",))[0][0]

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            _write_exec_script(root / "fake_server.py", _FAKE_SERVER_BODY)
            fake_cli = _write_exec_script(root / "fake_inferyard.py", _FAKE_TUNE_CLI_BODY)
            fake_model = root / "tiny.gguf"
            fake_model.write_bytes(b"GGUF")
            ctrl_path = root / "tune_control.json"
            events_path = root / "tune_events.jsonl"
            diag_dir = root / "diagnostics"

            def _run_case(mode: str, *, gpu_lock: threading.Lock | None = None) -> tuple[EngineRunResult, list[dict[str, JsonData]]]:
                ctrl_path.write_text(json.dumps({"mode": mode}), encoding="utf-8")
                events_path.unlink(missing_ok=True)
                (root / "stage2_port.txt").unlink(missing_ok=True)
                opts = ContractOptions(
                    inferyard_bin=fake_cli,
                    cache_dir=root / "cache",
                    with_tune=True,
                    tune_minutes=0.5,
                    gpu_lock=gpu_lock,
                    diagnostics_dir=diag_dir,
                    health_timeout_s=15.0,
                    inference_timeout_s=15.0,
                    stage_artifacts=False,
                )
                res = run_engine_contract(
                    self.catalog, plan, host, opts,
                    model_resolver=lambda _p, _c, _b, _e: fake_model,
                )
                evs = (
                    [json.loads(line) for line in events_path.read_text(encoding="utf-8").splitlines() if line.strip()]
                    if events_path.is_file()
                    else []
                )
                return res, evs

            # 1) PASS on `tuned` + proof Stage 2 server stopped BEFORE tune ran + gpu_lock held + teardown ONCE
            lock = threading.Lock()
            lock_held_during_tune: list[bool] = []
            orig_run_auto_tune = contract_mod.run_auto_tune

            def _spy_run_auto_tune(
                plan_arg: EnginePlan,
                *,
                inferyard_bin: Path,
                executable: Path,
                inst_path: Path | None,
                engine_dir: Path,
                model_path: Path,
                work_dir: Path,
                iso_env: dict[str, str],
                tune_minutes: float = 2.0,
                boot_timeout_s: float = 180.0,
                context_size: int = 2048,
            ) -> StageOutcome:
                lock_held_during_tune.append(lock.locked())
                return orig_run_auto_tune(
                    plan_arg,
                    inferyard_bin=inferyard_bin,
                    executable=executable,
                    inst_path=inst_path,
                    engine_dir=engine_dir,
                    model_path=model_path,
                    work_dir=work_dir,
                    iso_env=iso_env,
                    tune_minutes=tune_minutes,
                    boot_timeout_s=boot_timeout_s,
                    context_size=context_size,
                )

            with patch.object(contract_mod, "run_auto_tune", side_effect=_spy_run_auto_tune):
                res_tuned, evs_tuned = _run_case("tuned", gpu_lock=lock)
            self.assertEqual(lock_held_during_tune, [True])
            self.assertFalse(lock.locked())
            self.assertEqual(res_tuned.status, STATUS_PASS, res_tuned.reason)
            assert res_tuned.attestation is not None
            self.assertEqual(res_tuned.attestation.stages["auto_tune"], STATUS_PASS)
            stage_names = [s.stage for s in res_tuned.stages]
            self.assertEqual(stage_names.count("teardown"), 1)
            self.assertLess(stage_names.index("teardown"), stage_names.index("auto_tune"))
            self.assertEqual([e["phase"] for e in evs_tuned], ["plan", "run"])
            self.assertTrue(all(e["stage2_port_open"] is False for e in evs_tuned))

            # 2) PASS on `no_gain`
            res_nogain, _ = _run_case("no_gain")
            self.assertEqual(res_nogain.status, STATUS_PASS, res_nogain.reason)
            assert res_nogain.attestation is not None
            self.assertEqual(res_nogain.attestation.stages["auto_tune"], STATUS_PASS)
            self.assertEqual([s.stage for s in res_nogain.stages].count("teardown"), 1)

            # 3) SKIPPED when --plan --json reports supported: false (run never called, track still passes)
            res_unsup, evs_unsup = _run_case("plan_unsupported")
            self.assertEqual(res_unsup.status, STATUS_PASS, res_unsup.reason)
            assert res_unsup.attestation is not None
            self.assertEqual(res_unsup.attestation.stages["auto_tune"], "SKIPPED")
            self.assertEqual([e["phase"] for e in evs_unsup], ["plan"])
            self.assertEqual([s.stage for s in res_unsup.stages].count("teardown"), 1)

            # 4) FAIL cases: non-zero exit, missing artifact, corrupt artifact, mismatched provenance source
            for bad_mode, expected_substr in (
                ("plan_exit_error", "tune plan failed"),
                ("plan_bad_json", "malformed JSON"),
                ("run_exit_error", "tune run failed"),
                ("missing_artifact", "artifact missing"),
                ("corrupt_artifact", "invalid JSON"),
                ("bad_source", "provenance source mismatch"),
            ):
                res_bad, _ = _run_case(bad_mode, gpu_lock=lock)
                self.assertFalse(lock.locked())
                self.assertEqual(res_bad.status, STATUS_FAIL, f"expected FAIL for {bad_mode}")
                self.assertEqual(res_bad.exit_code, EXIT_FAIL)
                assert res_bad.attestation is not None
                self.assertEqual(res_bad.attestation.stages["auto_tune"], STATUS_FAIL)
                self.assertEqual(res_bad.attestation.stages["teardown"], STATUS_PASS)
                self.assertEqual([s.stage for s in res_bad.stages].count("teardown"), 1)
                self.assertIn(expected_substr, res_bad.reason)
                assert res_bad.diagnosis is not None
                self.assertEqual(res_bad.diagnosis["failed_stage"], "auto_tune")
                self.assertEqual(res_bad.diagnosis["failure_class"], CLASS_AUTO_TUNE)
                self.assertIn("--with-tune", str(res_bad.diagnosis["repro_command"]))

            # On bad_source (last case above), diagnostics captured redacted auto-tune.json!
            saved_tune = diag_dir / "llama-cpp-upstream__linux_amd64_cpu" / "auto-tune.json"
            self.assertTrue(saved_tune.is_file())
            saved_tune_text = saved_tune.read_text(encoding="utf-8")
            self.assertIn('"source": "manual"', saved_tune_text)
            self.assertNotIn("alice", saved_tune_text)

            # 5) Exception raised by run_auto_tune -> still records teardown ONCE and releases gpu_lock
            with patch.object(contract_mod, "run_auto_tune", side_effect=TimeoutError("CLI command 'inferyard tune llama-cpp' timed out after 300.0s")):
                res_exc, _ = _run_case("tuned", gpu_lock=lock)
            self.assertFalse(lock.locked())
            self.assertEqual(res_exc.status, STATUS_FAIL)
            assert res_exc.attestation is not None
            self.assertEqual(res_exc.attestation.stages["auto_tune"], STATUS_FAIL)
            self.assertEqual([s.stage for s in res_exc.stages].count("teardown"), 1)
            assert res_exc.diagnosis is not None
            self.assertEqual(res_exc.diagnosis["failure_class"], CLASS_INFRA_TRANSIENT)

            # 6) Stage 3 failure with with_tune=True -> auto_tune MUST NOT run, teardown recorded ONCE
            events_path.unlink(missing_ok=True)
            res_inf_fail = run_engine_contract(
                self.catalog, plan, host,
                ContractOptions(inferyard_bin=fake_cli, cache_dir=root / "cache", with_tune=True, gpu_lock=lock, health_timeout_s=15.0, inference_timeout_s=15.0, stage_artifacts=False),
                model_resolver=lambda _p, _c, _b, _e: fake_model,
                launch_builder=lambda _p, exe, _ed, mdl, port, wd: LaunchSpec((str(exe), "--port", str(port)), wd, {"FAKE_FAIL_CHAT": "1"}, "smollm2-gate", mdl),
            )
            self.assertFalse(lock.locked())
            self.assertEqual(res_inf_fail.status, STATUS_FAIL)
            assert res_inf_fail.attestation is not None
            self.assertEqual(res_inf_fail.attestation.stages["start_health"], STATUS_PASS)
            self.assertEqual(res_inf_fail.attestation.stages["inference"], STATUS_FAIL)
            self.assertEqual(res_inf_fail.attestation.stages["teardown"], STATUS_PASS)
            self.assertNotIn("auto_tune", res_inf_fail.attestation.stages)
            self.assertEqual([s.stage for s in res_inf_fail.stages].count("teardown"), 1)
            self.assertFalse(events_path.exists())

    def test_auto_tune_skipped_for_unsupported_driver_and_strata_overlay_validation(self) -> None:
        from engine_gate.contract_stages import run_auto_tune

        mac_host = _host("darwin", "arm64", metal=True, macos_version="26.4", apple_silicon_gen=4)
        omlx_plan = plan_track_runs(self.catalog, mac_host, tracks=("omlx",))[0][0]
        strata_plan = plan_track_runs(self.catalog, mac_host, tracks=("strata",))[0][0]

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            _write_exec_script(root / "fake_server.py", _FAKE_SERVER_BODY)
            fake_cli = _write_exec_script(root / "fake_inferyard.py", _FAKE_TUNE_CLI_BODY)
            model_dir = root / "mlx-model"
            model_dir.mkdir()
            events_path = root / "tune_events.jsonl"
            ctrl_path = root / "tune_control.json"

            # omlx has supports_native_auto_tune=False -> SKIPPED without ever calling `inferyard tune`
            opts = ContractOptions(
                inferyard_bin=fake_cli, cache_dir=root / "cache",
                skip_benchmark=True, with_tune=True, health_timeout_s=15.0, inference_timeout_s=15.0,
                stage_artifacts=False,
            )
            res_omlx = run_engine_contract(
                self.catalog, omlx_plan, mac_host, opts,
                model_resolver=lambda _p, _c, _b, _e: model_dir,
                launch_builder=lambda _p, exe, _ed, mdl, port, wd: LaunchSpec(
                    (sys.executable, str(exe), "--port", str(port)), wd, {}, "smollm2-gate", mdl,
                ),
            )
            self.assertEqual(res_omlx.status, STATUS_PASS, res_omlx.reason)
            assert res_omlx.attestation is not None
            self.assertEqual(res_omlx.attestation.stages["auto_tune"], "SKIPPED")
            self.assertEqual([s.stage for s in res_omlx.stages].count("teardown"), 1)
            self.assertFalse(events_path.exists())

            # Strata overlay config artifact validation: inferyard_tuning.source == "strata_auto"
            eng_dir = root / "strata-eng"
            eng_dir.mkdir()
            inst_file = eng_dir / "installation.json"
            inst_file.write_text("{}", encoding="utf-8")
            work_dir = root / "strata-work"
            work_dir.mkdir()
            cfg_file = root / "strata-qwen.json"
            cfg_file.write_text("{}", encoding="utf-8")

            ctrl_path.write_text(json.dumps({"mode": "tuned", "source": "strata_auto"}), encoding="utf-8")
            ok_out = run_auto_tune(
                strata_plan, inferyard_bin=fake_cli, executable=eng_dir / "python",
                inst_path=inst_file, engine_dir=eng_dir, model_path=cfg_file,
                work_dir=work_dir, iso_env={"PATH": "/usr/bin"}, tune_minutes=1.0,
            )
            self.assertEqual(ok_out.status, STATUS_PASS, ok_out.detail)
            self.assertEqual(ok_out.metrics.get("source"), "strata_auto")

            ctrl_path.write_text(json.dumps({"mode": "tuned", "source": "wrong_auto"}), encoding="utf-8")
            bad_src_out = run_auto_tune(
                strata_plan, inferyard_bin=fake_cli, executable=eng_dir / "python",
                inst_path=inst_file, engine_dir=eng_dir, model_path=cfg_file,
                work_dir=work_dir, iso_env={"PATH": "/usr/bin"}, tune_minutes=1.0,
            )
            self.assertEqual(bad_src_out.status, STATUS_FAIL)
            self.assertIn("provenance source mismatch", bad_src_out.detail)

            ctrl_path.write_text(json.dumps({"mode": "missing_strata_prov"}), encoding="utf-8")
            missing_prov_out = run_auto_tune(
                strata_plan, inferyard_bin=fake_cli, executable=eng_dir / "python",
                inst_path=inst_file, engine_dir=eng_dir, model_path=cfg_file,
                work_dir=work_dir, iso_env={"PATH": "/usr/bin"}, tune_minutes=1.0,
            )
            self.assertEqual(missing_prov_out.status, STATUS_FAIL)
            self.assertIn("inferyard_tuning", missing_prov_out.detail)

    def test_runner_cli_flags_pipelined_forwarding_diagnose_and_promote_compat(self) -> None:
        import contextlib
        import io
        from unittest.mock import patch
        from engine_gate import runner
        from engine_gate.diagnose import (
            ACTION_AUTO_HEAL,
            ACTION_FIX_ENV_FIXTURE,
            ACTION_RETRY_TRANSIENT,
            CLASS_AUTO_TUNE,
            CLASS_CLI_OR_STARTUP,
            CLASS_DEPENDENCY_CONFLICT,
            CLASS_INFRA_TRANSIENT,
            CLASS_MISSING_FIXTURE,
            classify_failure,
            suspect_files_for,
        )
        from engine_gate.models import EngineRunResult

        # 1) runner CLI flag parsing + non-positive --tune-minutes rejection
        parser = runner.build_parser()
        parsed = parser.parse_args(["--with-tune", "--tune-minutes", "1.5"])
        self.assertTrue(parsed.with_tune)
        self.assertAlmostEqual(parsed.tune_minutes, 1.5)
        for bad_val in ("0", "-1", "-0.25", "nan", "inf"):
            with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
                parser.parse_args(["--tune-minutes", bad_val])

        # 2) execute_plans_pipelined forwards with_tune and tune_minutes across parallel workers
        host = _host("linux", "amd64")
        plans, _ = plan_track_runs(self.catalog, host, tracks=("llama-cpp-upstream", "llama-cpp-prism"))
        seen_opts: list[tuple[bool, float]] = []

        def fake_contract(_cat: VerifiedCatalog, plan: EnginePlan, _host: HostCapabilities, opts: ContractOptions) -> EngineRunResult:
            seen_opts.append((opts.with_tune, opts.tune_minutes))
            return EngineRunResult(
                track=plan.track,
                family=plan.family,
                version=plan.version,
                target=plan.target,
                status=STATUS_PASS,
                exit_code=EXIT_PASS,
            )

        with tempfile.TemporaryDirectory() as tmp, patch.object(runner, "run_engine_contract", side_effect=fake_contract):
            opts = ContractOptions(
                inferyard_bin=Path("/bin/true"),
                cache_dir=Path(tmp),
                with_tune=True,
                tune_minutes=1.25,
            )
            runner.execute_plans_pipelined(self.catalog, plans, host, opts, prepare_workers=2, keep_going=True)
        self.assertEqual(seen_opts, [(True, 1.25), (True, 1.25)])

        # 3) diagnose classification and suspect files for auto_tune
        self.assertEqual(
            classify_failure("auto_tune", "auto_tune: tune run failed (exit 4)"),
            (CLASS_AUTO_TUNE, ACTION_AUTO_HEAL),
        )
        self.assertEqual(
            classify_failure("auto_tune", "auto_tune: unrecognized arguments --bogus"),
            (CLASS_CLI_OR_STARTUP, ACTION_AUTO_HEAL),
        )
        self.assertEqual(
            classify_failure("auto_tune", "auto_tune: CLI command 'inferyard tune llama-cpp' timed out after 300.0s"),
            (CLASS_INFRA_TRANSIENT, ACTION_RETRY_TRANSIENT),
        )
        self.assertEqual(
            classify_failure("prepare", "prepare: PolyStrata preparation failed: polystrata_nvidia_driver_too_old"),
            (CLASS_MISSING_FIXTURE, ACTION_FIX_ENV_FIXTURE),
        )
        self.assertEqual(
            classify_failure("prepare", "prepare: PolyStrata preparation failed: polystrata_nvidia_gpu_missing"),
            (CLASS_DEPENDENCY_CONFLICT, ACTION_AUTO_HEAL),
        )
        suspects = suspect_files_for("llama-cpp", "auto_tune")
        self.assertIn("internal/tuning/", suspects)
        self.assertIn("cmd/inferyard/tune_cli.go", suspects)
        self.assertIn("tools/engine_gate/contract_stages.py", suspects)

        # 4) promote.py accepts attestations containing extra_stages["auto_tune"] = "PASS"
        now = datetime(2026, 12, 23, 12, 0, 0, tzinfo=UTC)
        now_iso = "2026-12-23T12:00:00Z"
        omlx_base = self.catalog.get_track("omlx")
        omlx_cand = replace(
            omlx_base, id="omlx-0.9.1", version="0.9.1", revision="0.9.1",
            verification=VerificationSpec("pending", now_iso, ("darwin/arm64",), (), ()),
            builds=(replace(omlx_base.builds[0], artifacts=(replace(omlx_base.builds[0].artifacts[0], version="0.9.1", sha256=_SHA_A),)),),
        )
        cand_cat = replace(
            self.catalog,
            engines={**self.catalog.engines, "omlx": replace(self.catalog.engines["omlx"], releases=(omlx_cand,))},
        )
        tune_stages = {s: STATUS_PASS for s in REQUIRED_STAGES} | {"auto_tune": STATUS_PASS}
        att = _pass_attestation(omlx_cand, "darwin/arm64", _SHA_A, now_iso, stages=tune_stages)
        report = evaluate_promotion(self.catalog, cand_cat, [att], now=now)
        self.assertEqual([p.track for p in report.promoted], ["omlx"])
        promoted_rel = report.merged_catalog.get_track("omlx")
        self.assertEqual(promoted_rel.verification.attestations[0].stages["auto_tune"], STATUS_PASS)
        self.assertEqual(verify_manifest_upgrade(self.catalog, report.merged_catalog, now=now), [])

    def test_runner_refreshes_plan_driver_from_live_cli_manifest(self) -> None:
        import os
        from unittest.mock import patch
        from engine_gate import manifest as manifest_mod
        from engine_gate import runner

        drivers = [dict(row) for row in manifest_mod._FALLBACK_DRIVER_MANIFEST_RAW]
        for row in drivers:
            if row["id"] == "llama-cpp":
                row.pop("supports_native_auto_tune", None)
                break
        prefix = (
            "import sys\n"
            "if sys.argv[1:] == ['engine', 'list', '--json']:\n"
            f"    print({json.dumps(drivers)!r})\n"
            "    sys.exit(0)\n"
            "if sys.argv[1:2] == ['tune']:\n"
            "    sys.exit('unknown command tune')\n"
        )
        prev_active = manifest_mod._ACTIVE_DRIVER_MANIFEST
        try:
            with tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                cli = _write_exec_script(root / "inferyard", prefix + _FAKE_TUNE_CLI_BODY)
                _write_exec_script(root / "fake_server.py", _FAKE_SERVER_BODY)
                model = root / "tiny.gguf"
                model.write_bytes(b"GGUF")
                summary = root / "summary.json"
                with (
                    patch.object(runner, "detect_host_capabilities", return_value=_host("linux", "amd64")),
                    patch.dict(os.environ, {"INFERYARD_GATE_GGUF_MODEL": str(model)}),
                ):
                    rc = runner.main([
                        "--inferyard-bin", str(cli),
                        "--track", "llama-cpp-upstream",
                        "--with-tune",
                        "--cache-dir", str(root / "cache"),
                        "--no-artifact-cache",
                        "--summary-json", str(summary),
                    ])
                self.assertEqual(rc, EXIT_PASS)
                doc = json.loads(summary.read_text(encoding="utf-8"))
                self.assertEqual(doc["results"][0]["attestation"]["stages"]["auto_tune"], "SKIPPED")
        finally:
            manifest_mod._ACTIVE_DRIVER_MANIFEST = prev_active


if __name__ == "__main__":
    unittest.main()
