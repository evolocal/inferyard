"""Unit tests for model E2E port allocation, health checking, and Linux template wiring."""

from __future__ import annotations

import http.server
import io
import json
import socket
import subprocess
import sys
import tempfile
import threading
import tomllib
import unittest
from contextlib import redirect_stdout
from pathlib import Path
from unittest import mock

TOOLS_DIR = Path(__file__).resolve().parent
MODEL_E2E_DIR = TOOLS_DIR / "model_e2e"
REPO_ROOT = TOOLS_DIR.parent
sys.path.insert(0, str(MODEL_E2E_DIR))

import ci_model_e2e
import fetch_assets
import linux_candidate
import workspace_layout


class _HealthHandler(http.server.BaseHTTPRequestHandler):
    def do_GET(self) -> None:
        if self.path == "/health":
            payload = json.dumps({"status": "ok"}).encode("utf-8")
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(payload)))
            self.end_headers()
            self.wfile.write(payload)
            return
        self.send_response(404)
        self.end_headers()

    def log_message(self, *_: str) -> None:
        pass


class _CLIRecorder:
    def __init__(self) -> None:
        self.calls: list[list[str]] = []

    def __call__(
        self, args: list[str], **_: bool
    ) -> tuple[int, ci_model_e2e.JsonData]:
        self.calls.append(list(args))
        return 0, None


class ModelE2ETests(unittest.TestCase):
    def test_pick_free_port_avoids_bound_socket(self) -> None:
        with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as occupied:
            occupied.bind(("127.0.0.1", 0))
            occupied.listen(1)
            occupied_port = int(occupied.getsockname()[1])
            chosen = ci_model_e2e.pick_free_port()
            self.assertGreater(chosen, 0)
            self.assertLessEqual(chosen, 65535)
            self.assertNotEqual(chosen, occupied_port)

    def test_wait_health_fails_fast_when_owned_process_exited(self) -> None:
        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), _HealthHandler)
        port = int(server.server_address[1])
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            exited = subprocess.Popen([sys.executable, "-c", "import sys; sys.exit(1)"])
            exited.wait(timeout=10)
            with self.assertRaises(SystemExit) as ctx:
                ci_model_e2e.wait_health(
                    f"http://127.0.0.1:{port}", timeout_seconds=5.0, process=exited
                )
            self.assertIn("exited before becoming healthy", str(ctx.exception))
        finally:
            server.shutdown()
            server.server_close()

    def test_prepare_candidate_forwards_explicit_port_on_darwin_and_windows(self) -> None:
        for system_name in ("Darwin", "Windows"):
            recorder = _CLIRecorder()
            with tempfile.TemporaryDirectory() as td:
                root = Path(td)
                bench_ops = root / "bench-ops"
                with (
                    mock.patch.object(ci_model_e2e.platform, "system", return_value=system_name),
                    mock.patch.object(ci_model_e2e, "cli", side_effect=recorder),
                ):
                    ci_model_e2e.prepare_candidate(
                        root,
                        bench_ops,
                        "zh-smoke",
                        preflight=root / "preflight.json",
                        model=root / "model.gguf",
                        engine_binary=root / "llama-server",
                        model_source=None,
                        port=51234,
                    )
            self.assertEqual(len(recorder.calls), 1)
            cmd = recorder.calls[0]
            port_idx = cmd.index("--port")
            self.assertEqual(cmd[port_idx + 1], "51234")

    def test_fill_linux_template_replaces_port_in_startup_args_and_endpoint(self) -> None:
        template = (
            REPO_ROOT
            / "internal"
            / "embedded"
            / "data"
            / "community"
            / "configs"
            / "linux.example.toml"
        )
        with tempfile.TemporaryDirectory() as td:
            out_dir = Path(td)
            (out_dir / "bundles").mkdir(parents=True)
            (out_dir / "bundles" / "zh-smoke.json").write_text(
                json.dumps({"version": "1.0.0"}), encoding="utf-8"
            )
            assets = out_dir / "assets" / "local-model"
            assets.mkdir(parents=True)
            details: dict[str, linux_candidate.CliPayload] = {
                "model": {"path": "/tmp/model.gguf"},
                "template": {"sha256": "a" * 64},
                "engine": {"path": "/tmp/llama-server", "sha256": "b" * 64},
            }
            fake_env = {
                "profile": "performance",
                "governor": "performance",
                "epp": "performance",
                "ac_online": True,
            }
            with mock.patch.object(
                linux_candidate, "_linux_environment_snapshot", return_value=fake_env
            ):
                candidate = linux_candidate.fill_linux_template(
                    template,
                    out_dir,
                    bundle="zh-smoke",
                    assets=assets,
                    details=details,
                    results=out_dir / "results",
                    port=54321,
                    engine_release="prism-b12232-f702476",
                )
            doc = tomllib.loads(candidate.read_text(encoding="utf-8"))
            self.assertEqual(doc["endpoint"]["url"], "http://127.0.0.1:54321")
            self.assertEqual(doc["engine"]["release"], "prism-b12232-f702476")
            self.assertEqual(doc["model"]["display_name"], "InferYard Tiny Gemma4 VL")
            self.assertEqual(doc["generation"]["reasoning_mode"], "off")
            self.assertEqual(doc["output"]["min_available_memory_bytes"], 268435456)
            startup_args = doc["engine"]["startup_args"]
            self.assertEqual(startup_args[startup_args.index("--port") + 1], "54321")

    def test_detect_prism_release_parses_llama_server_version(self) -> None:
        cases = [
            ("version: 0.7.0-dev (build 12232, commit f702476)\n", "prism-b12232-f702476"),
            ("version: 12232 (f702476a1)\nbuilt with gcc\n", "prism-b12232-f702476a1"),
            ("prism-b12232-f702476\n", "prism-b12232-f702476"),
        ]
        with tempfile.TemporaryDirectory() as td:
            fake_bin = Path(td) / "llama-server"
            fake_bin.write_text("", encoding="utf-8")
            for stderr_text, expected in cases:
                completed = mock.Mock(stdout="", stderr=stderr_text)
                with mock.patch.object(linux_candidate.subprocess, "run", return_value=completed):
                    self.assertEqual(linux_candidate._detect_prism_release(fake_bin), expected)

    def test_prepare_linux_candidate_vm_forwards_explicit_port(self) -> None:
        recorded: list[list[str]] = []

        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            bench_ops = root / "bench-ops"

            def fake_cli(args: list[str]) -> tuple[int, linux_candidate.CliPayload]:
                recorded.append(list(args))
                if args[:2] == ["engine", "init-installation"]:
                    out_path = Path(args[args.index("--out") + 1])
                    out_path.parent.mkdir(parents=True, exist_ok=True)
                    out_path.write_text("{}", encoding="utf-8")
                elif args[:2] == ["config", "create"]:
                    out_dir = Path(args[args.index("--out") + 1])
                    out_dir.mkdir(parents=True, exist_ok=True)
                    (out_dir / "candidate.toml").write_text(
                        "[conditions]\ncontext_size = 4096\n", encoding="utf-8"
                    )
                return 0, None

            fake_env = {"profile": None, "governor": None, "epp": None, "ac_online": None}
            with mock.patch.object(
                linux_candidate, "_linux_environment_snapshot", return_value=fake_env
            ):
                linux_candidate.prepare_linux_candidate(
                    fake_cli,
                    root,
                    bench_ops,
                    "zh-smoke",
                    model=root / "model.gguf",
                    engine_binary=root / "llama-server",
                    source_args=[],
                    port=52345,
                )
        create_cmds = [cmd for cmd in recorded if cmd[:2] == ["config", "create"]]
        self.assertEqual(len(create_cmds), 1)
        cmd = create_cmds[0]
        self.assertEqual(cmd[cmd.index("--port") + 1], "52345")

    def test_fetch_tiny_gguf_uses_modelscope_primary_and_hf_fallback_with_sha256(self) -> None:
        calls: list[tuple[str, Path, str, tuple[str, ...]]] = []

        def fake_fetch(
            url: str, dest: Path, *, expected_sha256: str = "", fallback_urls: tuple[str, ...] = (), **_: float
        ) -> Path:
            calls.append((url, dest, expected_sha256, tuple(fallback_urls)))
            return dest

        with tempfile.TemporaryDirectory() as td:
            out = fetch_assets.fetch_tiny_gguf(Path(td), fetcher=fake_fetch)
            self.assertEqual(out, Path(td) / fetch_assets.GGUF_MODEL_FILENAME)
        self.assertEqual(len(calls), 3)
        url, _dest, sha, fallbacks = calls[0]
        self.assertIn("modelscope.cn/models/EvoLocal/inferyard-tiny-gemma4-vl-GGUF", url)
        self.assertEqual(sha, fetch_assets.GGUF_MODEL_SHA256)
        self.assertEqual(fallbacks, (fetch_assets.GGUF_MODEL_FALLBACK_URL,))
        mm_url, mm_dest, mm_sha, mm_fb = calls[1]
        self.assertEqual(mm_dest.name, fetch_assets.GGUF_MMPROJ_FILENAME)
        self.assertIn("modelscope.cn/models/EvoLocal/inferyard-tiny-gemma4-vl-GGUF", mm_url)
        self.assertEqual(mm_sha, fetch_assets.GGUF_MMPROJ_SHA256)
        self.assertEqual(mm_fb, (fetch_assets.GGUF_MMPROJ_FALLBACK_URL,))
        self.assertEqual(calls[2][1].name, "source.json")

    def test_fetch_verified_engine_resolves_windows_cuda_and_mirror_priority(self) -> None:
        manifest = REPO_ROOT / "engines" / "verified.json"

        def _make_fake_fetch(
            sink: list[tuple[str, str, str, tuple[str, ...]]],
        ) -> fetch_assets.FileFetcher:
            def _fetch(
                url: str,
                dest: Path,
                *,
                expected_sha256: str = "",
                fallback_urls: tuple[str, ...] = (),
                **_: float,
            ) -> Path:
                sink.append((url, dest.name, expected_sha256, tuple(fallback_urls)))
                return dest

            return _fetch

        for prefer_mirror in (True, False):
            recorded: list[tuple[str, str, str, tuple[str, ...]]] = []
            with tempfile.TemporaryDirectory() as td:
                res = fetch_assets.fetch_verified_engine(
                    manifest,
                    track="llama-cpp-prism-win",
                    platform="windows/amd64",
                    backend="cuda",
                    dest_dir=Path(td),
                    prefer_mirror=prefer_mirror,
                    fetcher=_make_fake_fetch(recorded),
                )
            self.assertEqual(res["track"], "llama-cpp-prism-win")
            self.assertEqual(len(recorded), 2)
            self.assertEqual(len(res["runtime_archives"]), 1)
            eng_url, eng_name, eng_sha, eng_fb = recorded[0]
            rt_url, rt_name, rt_sha, rt_fb = recorded[1]
            self.assertIn("win-cuda", eng_name)
            self.assertIn("cudart", rt_name)
            self.assertEqual(len(eng_sha), 64)
            self.assertEqual(len(rt_sha), 64)
            if prefer_mirror:
                self.assertTrue(eng_url.startswith("https://updates.evolocal.ai/engines/blobs/"))
                self.assertTrue(rt_url.startswith("https://updates.evolocal.ai/engines/blobs/"))
                self.assertTrue(eng_fb[0].startswith("https://github.com/"))
            else:
                self.assertTrue(eng_url.startswith("https://github.com/"))
                self.assertTrue(eng_fb[0].startswith("https://updates.evolocal.ai/engines/blobs/"))

    def test_fetch_verified_engine_resolves_linux_and_darwin_prism(self) -> None:
        manifest = REPO_ROOT / "engines" / "verified.json"
        for plat, backend in (("linux/amd64", "cpu"), ("darwin/arm64", "metal")):
            with tempfile.TemporaryDirectory() as td:
                res = fetch_assets.fetch_verified_engine(
                    manifest,
                    track="llama-cpp-prism",
                    platform=plat,
                    backend=backend,
                    dest_dir=Path(td),
                    fetcher=lambda *args, **_: args[1],
                )
            self.assertEqual(res["track"], "llama-cpp-prism")
            self.assertTrue(str(res["engine_archive"]).endswith(".tar.gz"))
            self.assertEqual(res["runtime_archives"], [])

    def test_select_model_e2e_tracks_defaults_fallbacks_multi_and_non_llamacpp(self) -> None:
        manifest = REPO_ROOT / "engines" / "verified.json"
        self.assertEqual(
            fetch_assets.select_model_e2e_tracks(manifest, platform="linux/amd64", backend="cpu", default_track="llama-cpp-prism", requested_tracks=""),
            [{"track": "llama-cpp-prism", "backend": "cpu"}],
        )
        self.assertEqual(
            fetch_assets.select_model_e2e_tracks(manifest, platform="linux/amd64", backend="cpu", default_track="llama-cpp-prism", requested_tracks="llama-cpp-upstream"),
            [{"track": "llama-cpp-upstream", "backend": "cpu"}],
        )
        self.assertEqual(
            fetch_assets.select_model_e2e_tracks(manifest, platform="windows/amd64", backend="cuda", default_track="llama-cpp-prism-win", requested_tracks="llama-cpp-upstream"),
            [],
        )
        self.assertEqual(
            fetch_assets.select_model_e2e_tracks(manifest, platform="windows/amd64", backend="cpu", default_track="llama-cpp-prism-win", requested_tracks="llama-cpp-upstream"),
            [],
        )
        self.assertEqual(
            fetch_assets.select_model_e2e_tracks(manifest, platform="windows/amd64", backend="cuda", default_track="llama-cpp-prism-win", requested_tracks="llama-cpp-prism-win"),
            [{"track": "llama-cpp-prism-win", "backend": "cuda"}],
        )
        self.assertEqual(
            fetch_assets.select_model_e2e_tracks(manifest, platform="windows/amd64", backend="cpu", default_track="llama-cpp-prism-win", requested_tracks="llama-cpp-prism-win"),
            [{"track": "llama-cpp-prism-win", "backend": "cpu"}],
        )
        self.assertEqual(
            fetch_assets.select_model_e2e_tracks(manifest, platform="linux/amd64", backend="cpu", default_track="llama-cpp-prism", requested_tracks="llama-cpp-prism, llama-cpp-upstream, llama-cpp-prism"),
            [{"track": "llama-cpp-prism", "backend": "cpu"}, {"track": "llama-cpp-upstream", "backend": "cpu"}],
        )
        self.assertEqual(
            fetch_assets.select_model_e2e_tracks(manifest, platform="linux/amd64", backend="cpu", default_track="llama-cpp-prism", requested_tracks="mlx-lm,splash,ninfer"),
            [],
        )
        buf = io.StringIO()
        with redirect_stdout(buf):
            rc = fetch_assets.main([
                "select-tracks", "--manifest", str(manifest),
                "--platform", "windows/amd64", "--backend", "cuda",
                "--default-track", "llama-cpp-prism-win", "--tracks", "llama-cpp-upstream,llama-cpp-prism-win,ninfer",
            ])
        self.assertEqual(rc, 0)
        self.assertEqual(json.loads(buf.getvalue()), [{"track": "llama-cpp-prism-win", "backend": "cuda"}])

    def test_slice_smoke_bundle_populates_predicts_workload_metadata(self) -> None:
        src = REPO_ROOT / "benchmarks" / "bundles" / "zh-smoke.json"
        catalog = json.loads((REPO_ROOT / "benchmarks" / "catalog.json").read_text(encoding="utf-8"))
        want_pw = next(b["predicts_workload"] for b in catalog["bundles"] if b["name"] == "zh-smoke")
        with tempfile.TemporaryDirectory() as td:
            copied = Path(td) / "zh-smoke.json"
            copied.write_text(src.read_text(encoding="utf-8"), encoding="utf-8")
            kept = workspace_layout.slice_smoke_bundle(copied, 6)
            self.assertEqual(kept, 6)
            sliced = json.loads(copied.read_text(encoding="utf-8"))
            self.assertEqual(len(sliced["cases"]), 6)
            self.assertEqual(sliced["review_records"], [])
            self.assertEqual(sliced["metadata"]["predicts_workload"], want_pw)

            custom = Path(td) / "custom-smoke.json"
            custom_doc = json.loads(src.read_text(encoding="utf-8"))
            custom_doc["metadata"] = {"predicts_workload": {"en": "Custom smoke", "zh-Hans": "自定义快筛"}}
            custom.write_text(json.dumps(custom_doc, ensure_ascii=False), encoding="utf-8")
            self.assertEqual(workspace_layout.slice_smoke_bundle(custom, 4), 4)
            self.assertEqual(
                json.loads(custom.read_text(encoding="utf-8"))["metadata"]["predicts_workload"],
                {"en": "Custom smoke", "zh-Hans": "自定义快筛"},
            )


if __name__ == "__main__":
    unittest.main()
