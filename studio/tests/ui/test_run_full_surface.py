"""Unit tests for FullSurfaceUITests stubs, staging, and runner CLI without launching Xcode."""

from __future__ import annotations

import contextlib
import hashlib
import io
import json
import os
import socket
import sqlite3
import stat
import struct
import subprocess
import tempfile
import time
import unittest
import urllib.error
import urllib.request
from collections.abc import Mapping
from pathlib import Path
from typing import TextIO
from unittest.mock import Mock, patch

import fake_llama_stage
import full_surface_stage
import full_surface_stub
import run_full_surface
import ui_runner_common
from ui_runner_common import JsonData


def _http(url: str, *, method: str = "GET", payload: Mapping[str, JsonData] | None = None) -> tuple[int, bytes]:
    data = json.dumps(payload).encode("utf-8") if payload is not None else None
    req = urllib.request.Request(url, data=data, headers={"Content-Type": "application/json"} if data else {}, method=method)
    try:
        with urllib.request.urlopen(req, timeout=5) as resp:
            return int(resp.status), resp.read()
    except urllib.error.HTTPError as exc:
        try:
            return int(exc.code), exc.read()
        finally:
            exc.close()


class TestFullSurfaceUI(unittest.TestCase):
    def test_stubs_endpoints_and_receipts(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            rf = Path(tmp) / "receipts.json"
            with full_surface_stub.FullSurfaceStubs(receipts_path=rf) as stubs:
                b = stubs.supabase_url
                self.assertEqual(_http(f"{b}/v1/models")[0], 404)
                st, raw = _http(f"{b}/auth/v1/user")
                self.assertEqual((st, json.loads(raw)["id"]), (200, full_surface_stub.SEED_USER_ID))
                for p in ("/rest/v1/public_community_aggregates?suite=neq.zh-svg-pelican", "/rest/v1/public_benchmark_submissions", "/rest/v1/public_benchmark_svgs", "/rest/v1/public_user_profiles?github_login=eq.uitester"):
                    st, body = _http(f"{b}{p}")
                    self.assertEqual(st, 200, p)
                    self.assertEqual(len(json.loads(body)), 1, p)

                st, body = _http(f"{b}/rest/v1/benchmark_submissions")
                self.assertEqual(st, 200)
                seeded_subs = json.loads(body)
                self.assertEqual([r["id"] for r in seeded_subs], [302, 301])

                st, body = _http(f"{b}/functions/v1/inferyard-submit", method="POST", payload={"suite": "zh-core", "visibility": "public"})
                self.assertEqual(st, 201)
                sid = json.loads(body)["submission_id"]
                self.assertEqual(_http(f"{b}/rest/v1/benchmark_submissions?id=eq.{sid}", method="PATCH", payload={"note": "u"})[0], 200)
                self.assertEqual(_http(f"{b}/rest/v1/rpc/withdraw_submission", method="POST", payload={"p_id": sid})[0], 200)
                st, body = _http(f"{b}/rest/v1/rpc/delete_withdrawn_submission", method="POST", payload={"p_id": sid})
                self.assertEqual((st, json.loads(body)), (200, True))
                st, body = _http(f"{b}/rest/v1/benchmark_submissions")
                self.assertEqual([r["id"] for r in json.loads(body)], [302, 301])

                self.assertEqual(_http(f"{b}/rest/v1/rpc/ensure_my_profile", method="POST", payload={})[0], 200)
                st, body = _http(f"{b}/rest/v1/user_profiles?user_id=eq.uid-uitester-1", method="PATCH", payload={"display_name": "Updated"})
                self.assertEqual((st, json.loads(body)[0]["display_name"]), (200, "Updated"))

                st, body = _http(f"{b}/rest/v1/feedback_tickets")
                self.assertEqual(st, 200)
                self.assertEqual([r["id"] for r in json.loads(body)], [402, 401])

                st, body = _http(f"{b}/functions/v1/inferyard-feedback", method="POST", payload={"title": "Bug", "description": "d", "category": "bug"})
                tid = json.loads(body)["ticket_id"]
                self.assertEqual((st, tid), (201, 403))
                self.assertEqual(_http(f"{b}/rest/v1/rpc/close_my_feedback_ticket", method="POST", payload={"p_id": tid})[0], 200)
                st, body = _http(f"{b}/rest/v1/feedback_tickets?id=eq.{tid}")
                self.assertEqual((st, json.loads(body)[0]["status"]), (200, "closed"))
                self.assertEqual(_http(f"{b}/functions/v1/inferyard-feedback?id={tid}", method="DELETE")[0], 200)
                st, body = _http(f"{b}/rest/v1/feedback_tickets")
                self.assertEqual([r["id"] for r in json.loads(body)], [402, 401])
                st, png = _http(f"{b}/storage/v1/object/authenticated/feedback-attachments/uid-uitester-1/401/sample.png")
                self.assertTrue(st == 200 and png.startswith(b"\x89PNG\r\n\x1a\n"))

                st, body = _http(stubs.update_url)
                assets = {a["name"]: a["browser_download_url"] for a in json.loads(body)["assets"]}
                _, dmg = _http(assets[full_surface_stub.UPDATE_DMG_NAME])
                _, sums = _http(assets["SHA256SUMS"])
                self.assertEqual(hashlib.sha256(dmg).hexdigest(), sums.decode().split()[0])

                st, body = _http(f"{stubs.external_url}/v1/chat/completions", method="POST", payload={"model": full_surface_stub.EXTERNAL_MODEL_ID, "messages": [{"role": "user", "content": "hi"}]})
                self.assertEqual(st, 200)
                self.assertIn("External stub reply", json.loads(body)["choices"][0]["message"]["content"])
                self.assertEqual(_http(f"{stubs.external_url}/v1/models")[0], 200)
            saved = json.loads(rf.read_text(encoding="utf-8"))
            for k in ("submit", "submission_withdraw", "submission_delete", "profile_patch", "feedback_post", "feedback_close", "feedback_delete", "update_check", "external_models", "external_chat"):
                self.assertGreaterEqual(saved[k], 1, k)

    def test_stage_artifacts_gguf_and_fake_llama_server(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            sb = "http://127.0.0.1:43210"
            staged = full_surface_stage.stage_full_surface_environment(Path(tmp), supabase_url=sb, build_engine=True)
            self.assertTrue((staged.engine_path.parent / "libggml-metal.dylib").is_file())
            ver = subprocess.run([str(staged.engine_path), "--version"], capture_output=True, text=True, check=True)
            self.assertIn(full_surface_stage.FAKE_ENGINE_VERSION, ver.stdout)
            for gp in (staged.small_model_path, staged.longctx_model_path):
                raw = gp.read_bytes()
                self.assertEqual((raw[:4], struct.unpack("<IQQ", raw[4:24])), (b"GGUF", (3, 1, 5)))
            self.assertTrue((staged.dir_model_path / "config.json").is_file())
            self.assertTrue((staged.dir_model_path / "tokenizer_config.json").is_file())
            self.assertTrue((staged.dir_model_path / "model.safetensors").is_file())
            self.assertTrue(staged.fake_codex_path.is_file())
            codex_ver = subprocess.run([str(staged.fake_codex_path), "--version"], capture_output=True, text=True, check=True)
            self.assertIn("codex-cli", codex_ver.stdout)
            for rp in (staged.report_alpha_path, staged.report_beta_path):
                run = json.loads(rp.read_text(encoding="utf-8"))["runs"][0]
                cats, q = run["dashboard"]["categories"], run["dashboard"]["quality"]
                self.assertEqual(q["numerator"], sum(c["rate"]["numerator"] for c in cats))
                self.assertEqual(q["denominator"], sum(c["rate"]["denominator"] for c in cats))
            manifest = json.loads((staged.history_run_dir / "manifest.json").read_text(encoding="utf-8"))
            self.assertTrue(manifest["sealed"])
            for rel, meta in manifest["files"].items():
                raw = (staged.history_run_dir / rel).read_bytes()
                self.assertEqual((meta["bytes"], meta["sha256"]), (len(raw), hashlib.sha256(raw).hexdigest()))
            if os.name == "posix":
                self.assertEqual(stat.S_IMODE(staged.auth_path.stat().st_mode), 0o600)
                self.assertEqual(stat.S_IMODE(staged.presets_path.stat().st_mode), 0o600)
            self.assertEqual(staged.presets_path.name, "studio.db")
            with contextlib.closing(sqlite3.connect(staged.presets_path)) as conn:
                row = conn.execute(
                    "SELECT scope_key, node_id, model, engine, preset_name, context_size FROM service_presets"
                ).fetchone()
                self.assertEqual(row, (str(staged.workspace.resolve()), "", full_surface_stage.SMALL_MODEL_NAME, full_surface_stage.FAKE_ENGINE_NAME, "Demo Preset", 8192))

            with socket.socket() as sock:
                sock.bind(("127.0.0.1", 0))
                port = sock.getsockname()[1]
            proc = subprocess.Popen([str(staged.engine_path), "-m", str(staged.small_model_path), "--alias", "inferyard-local-model", "--host", "127.0.0.1", "--port", str(port), "-c", "8192"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            try:
                base = f"http://127.0.0.1:{port}"
                for _ in range(100):
                    try:
                        if _http(f"{base}/health")[0] == 200:
                            break
                    except OSError:
                        time.sleep(0.05)
                self.assertEqual(json.loads(_http(f"{base}/v1/models")[1])["data"][0]["id"], "inferyard-local-model")
                self.assertIn("llamacpp:requests_processing 0", _http(f"{base}/metrics")[1].decode())
                chat = json.loads(_http(f"{base}/v1/chat/completions", method="POST", payload={"model": "inferyard-local-model", "messages": [{"role": "user", "content": "pelican SVG"}]})[1])
                self.assertEqual((chat["model"], chat["timings"]["cache_n"]), ("inferyard-local-model", 0))
                self.assertIn("<svg", chat["choices"][0]["message"]["content"])
            finally:
                proc.terminate(); proc.wait(timeout=5)
        with patch.object(full_surface_stage.os, "name", "nt"):
            self.assertEqual(full_surface_stage._fake_llama_binary_name(), "llama-server.exe")

    def test_cli_build_only_run_receipts_and_failure_codes(self) -> None:
        def invoke(
            argv: list[str], *, log_text: str = run_full_surface.PASS_MARKER, hit_stubs: bool = True, skip_keys: set[str] | None = None
        ) -> tuple[int, Mock]:
            skipped = skip_keys or set()

            def fake_run(cmd: list[str], *, stdout: TextIO | None = None, env: Mapping[str, str] | None = None, **_: int | bool | dict[str, str] | Path | None) -> subprocess.CompletedProcess[str]:
                if cmd and cmd[0] == "go" and "-o" in cmd:
                    out_path = Path(cmd[cmd.index("-o") + 1])
                    out_path.parent.mkdir(parents=True, exist_ok=True)
                    out_path.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
                    return subprocess.CompletedProcess(cmd, 0)
                if hit_stubs and env and "TEST_RUNNER_INFERYARD_SUPABASE_URL" in env:
                    sb = env["TEST_RUNNER_INFERYARD_SUPABASE_URL"]
                    ext = env["TEST_RUNNER_INFERYARD_FULL_UI_EXTERNAL_URL"]
                    calls: tuple[tuple[str, str, str, Mapping[str, JsonData] | None], ...] = (
                        ("external_health", f"{ext}/health", "GET", None),
                        ("external_models", f"{ext}/v1/models", "GET", None),
                        ("submit", f"{sb}/functions/v1/inferyard-submit", "POST", {}),
                        ("aggregates", f"{sb}/rest/v1/public_community_aggregates", "GET", None),
                        ("public_submissions", f"{sb}/rest/v1/public_benchmark_submissions", "GET", None),
                        ("public_svgs", f"{sb}/rest/v1/public_benchmark_svgs", "GET", None),
                        ("public_profiles", f"{sb}/rest/v1/public_user_profiles?github_login=eq.uitester", "GET", None),
                        ("profile_ensure", f"{sb}/rest/v1/rpc/ensure_my_profile", "POST", {}),
                        ("my_submissions", f"{sb}/rest/v1/benchmark_submissions", "GET", None),
                        ("submission_withdraw", f"{sb}/rest/v1/rpc/withdraw_submission", "POST", {"p_id": 302}),
                        ("submission_delete", f"{sb}/rest/v1/rpc/delete_withdrawn_submission", "POST", {"p_id": 302}),
                        ("profile_patch", f"{sb}/rest/v1/user_profiles?user_id=eq.uid-uitester-1", "PATCH", {"display_name": "Updated"}),
                        ("feedback_list", f"{sb}/rest/v1/feedback_tickets", "GET", None),
                        ("storage", f"{sb}/storage/v1/object/authenticated/feedback-attachments/uid-uitester-1/401/sample.png", "GET", None),
                        ("feedback_post", f"{sb}/functions/v1/inferyard-feedback", "POST", {"title": "t"}),
                        ("feedback_close", f"{sb}/rest/v1/rpc/close_my_feedback_ticket", "POST", {"p_id": 402}),
                        ("feedback_delete", f"{sb}/functions/v1/inferyard-feedback?id=402", "DELETE", None),
                        ("update_check", env["TEST_RUNNER_INFERYARD_APP_UPDATE_URL"], "GET", None),
                        ("update_dmg", f"{sb}/update/{full_surface_stub.UPDATE_DMG_NAME}", "GET", None),
                        ("update_checksums", f"{sb}/update/SHA256SUMS", "GET", None),
                    )
                    for key, url, method, payload in calls:
                        if key not in skipped:
                            _http(url, method=method, payload=payload)
                if stdout is not None:
                    stdout.write(log_text)
                return subprocess.CompletedProcess(cmd, 0)

            with (
                patch.object(run_full_surface.sys, "platform", "darwin"),
                patch.object(run_full_surface, "require_unlocked_desktop"),
                patch.object(ui_runner_common, "_load_darwin_tis", return_value=None),
                patch.object(run_full_surface, "_snapshot_host_inferyard", return_value=None),
                patch.object(run_full_surface, "stage_full_surface_environment", side_effect=lambda o, *, supabase_url: full_surface_stage.stage_full_surface_environment(o, supabase_url=supabase_url, build_engine=False)),
                patch.object(run_full_surface, "terminate_workspace_processes"),
                patch.object(run_full_surface.subprocess, "run", side_effect=fake_run) as launch,
                contextlib.redirect_stdout(io.StringIO()),
            ):
                return run_full_surface.main(argv), launch

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            app = root / "InferYard Studio.app"
            app.mkdir()
            rc_b, launch_b = invoke(["--build-only", "--out-dir", str(root / "ob")], hit_stubs=False)
            self.assertEqual((rc_b, launch_b.call_args.args[0][:2]), (0, ["xcodebuild", "build-for-testing"]))

            out = root / "out"
            rc, launch = invoke(["--app", str(app), "--out-dir", str(out), "--test-without-building", "--timeout", "420"])
            self.assertEqual((rc, launch.call_args.args[0][:2]), (0, ["xcodebuild", "test-without-building"]))
            env = launch.call_args.kwargs["env"]
            self.assertEqual(env["TEST_RUNNER_INFERYARD_NO_SYSTEM_PROXY"], "1")
            self.assertTrue(env["TEST_RUNNER_INFERYARD_FULL_UI_EXTERNAL_URL"].startswith("http://127.0.0.1:"))
            run_dir = next(p for p in out.iterdir() if p.name.startswith("run-"))
            manifest = json.loads((run_dir / "run.json").read_text(encoding="utf-8"))
            self.assertEqual(manifest["missing_receipts"], [])
            for key in run_full_surface.REQUIRED_RECEIPTS:
                self.assertGreaterEqual(manifest["stub_receipts"][key], 1, key)

            rc_loc, launch_loc = invoke(["--out-dir", str(root / "oloc")])
            self.assertEqual(rc_loc, 0)
            go_cmds = [c.args[0] for c in launch_loc.call_args_list if c.args and c.args[0] and c.args[0][0] == "go"]
            self.assertEqual(len(go_cmds), 1)
            self.assertEqual(go_cmds[0][:4], ["go", "build", "-tags", "release,mygo_noinspector"])

            self.assertEqual(invoke(["--app", str(app), "--out-dir", str(root / "o1")], log_text="")[0], 65)
            self.assertEqual(invoke(["--app", str(app), "--out-dir", str(root / "o2")], hit_stubs=False)[0], 67)
            o_part = root / "o3"
            self.assertEqual(invoke(["--app", str(app), "--out-dir", str(o_part)], skip_keys={"external_models", "feedback_close", "submission_withdraw"})[0], 67)
            part_dir = next(p for p in o_part.iterdir() if p.name.startswith("run-"))
            self.assertEqual(json.loads((part_dir / "run.json").read_text(encoding="utf-8"))["missing_receipts"], ["external_models", "submission_withdraw", "feedback_close"])

    def test_fake_llama_server_autotune_flash_attn_speedup(self) -> None:
        def probe_server(engine_bin: Path, model_path: Path, extra_args: list[str]) -> tuple[dict[str, JsonData], dict[str, JsonData]]:
            with socket.socket() as sock:
                sock.bind(("127.0.0.1", 0))
                port = sock.getsockname()[1]
            cmd = [
                str(engine_bin), "-m", str(model_path), "--alias", "demo-model",
                "--host", "127.0.0.1", "--port", str(port), "-c", "2048", *extra_args,
            ]
            proc = subprocess.Popen(cmd, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            try:
                base = f"http://127.0.0.1:{port}"
                ready = False
                for _ in range(100):
                    try:
                        if _http(f"{base}/health")[0] == 200:
                            ready = True
                            break
                    except OSError:
                        time.sleep(0.05)
                self.assertTrue(ready, f"fake llama-server did not become ready for {extra_args}")
                self.assertEqual(_http(f"{base}/v1/models")[0], 200)
                self.assertEqual(_http(f"{base}/props")[0], 200)
                self.assertEqual(_http(f"{base}/metrics")[0], 200)

                st, raw = _http(
                    f"{base}/v1/chat/completions", method="POST",
                    payload={"model": "demo-model", "messages": [{"role": "user", "content": "hi"}], "stream": False},
                )
                self.assertEqual(st, 200)
                non_stream = json.loads(raw)

                st_sse, raw_sse = _http(
                    f"{base}/v1/chat/completions", method="POST",
                    payload={"model": "demo-model", "messages": [{"role": "user", "content": "hi"}], "stream": True},
                )
                self.assertEqual(st_sse, 200)
                sse_lines = [line for line in raw_sse.decode("utf-8").splitlines() if line.startswith("data: ")]
                self.assertEqual(sse_lines[-1], "data: [DONE]")
                sse_final = json.loads(sse_lines[-2].removeprefix("data: "))
                return non_stream["timings"], sse_final["timings"]
            finally:
                proc.terminate()
                proc.wait(timeout=5)

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            eng = fake_llama_stage.build_fake_llama_server(root / "engine")
            mod = fake_llama_stage.write_synthetic_gguf(root / "Demo-Small-Q4_K_M.gguf", name="Demo Small", context_length=8192)

            base_json, base_sse = probe_server(eng, mod, [])
            fa_json, fa_sse = probe_server(eng, mod, ["-fa", "on"])
            fa_off_json, _ = probe_server(eng, mod, ["-fa", "off"])

            self.assertEqual(base_json["predicted_per_second"], base_sse["predicted_per_second"])
            self.assertEqual(fa_json["predicted_per_second"], fa_sse["predicted_per_second"])
            self.assertEqual(fa_off_json["predicted_per_second"], base_json["predicted_per_second"])

            base_tps = float(base_json["predicted_per_second"])
            fa_tps = float(fa_json["predicted_per_second"])
            gain_pct = (fa_tps / base_tps - 1.0) * 100.0
            self.assertGreater(gain_pct, 15.0)
            self.assertGreater(float(fa_json["prompt_per_second"]), float(base_json["prompt_per_second"]))


if __name__ == "__main__":
    unittest.main()
