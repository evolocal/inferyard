"""Unit tests for FullSurfaceUITests stubs, staging, and runner CLI without launching Xcode."""

from __future__ import annotations

import contextlib
import hashlib
import io
import json
import os
import socket
import stat
import struct
import subprocess
import sys
import tempfile
import time
import unittest
import urllib.error
import urllib.request
from collections.abc import Mapping
from pathlib import Path
from typing import TextIO
from unittest.mock import Mock, patch

import full_surface_stage
import full_surface_stub
import run_full_surface
from ui_runner_common import JsonData


def _http_request(
    url: str, *, method: str = "GET", payload: Mapping[str, JsonData] | None = None
) -> tuple[int, bytes]:
    data = json.dumps(payload).encode("utf-8") if payload is not None else None
    headers = {"Content-Type": "application/json"} if data is not None else {}
    req = urllib.request.Request(url, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(req, timeout=5) as resp:
            return int(resp.status), resp.read()
    except urllib.error.HTTPError as exc:
        try:
            return int(exc.code), exc.read()
        finally:
            exc.close()


class TestFullSurfaceStub(unittest.TestCase):
    def test_community_update_and_external_endpoints_and_receipts(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            receipts_file = Path(tmp) / "receipts.json"
            with full_surface_stub.FullSurfaceStubs(receipts_path=receipts_file) as stubs:
                base = stubs.supabase_url

                # Community server must not masquerade as an OpenAI server.
                status, _ = _http_request(f"{base}/v1/models")
                self.assertEqual(status, 404)

                # Auth + public leaderboard endpoints.
                status, raw = _http_request(f"{base}/auth/v1/user")
                self.assertEqual(status, 200)
                self.assertEqual(json.loads(raw)["id"], full_surface_stub.SEED_USER_ID)
                for path in (
                    "/rest/v1/public_community_aggregates",
                    "/rest/v1/public_benchmark_submissions",
                    "/rest/v1/public_benchmark_svgs",
                    "/rest/v1/public_user_profiles?github_login=eq.uitester",
                ):
                    st, body = _http_request(f"{base}{path}")
                    self.assertEqual(st, 200, path)
                    self.assertGreaterEqual(len(json.loads(body)), 1, path)

                # Submission + withdraw + delete lifecycle.
                st, body = _http_request(
                    f"{base}/functions/v1/inferyard-submit",
                    method="POST",
                    payload={"suite": "zh-core", "visibility": "public"},
                )
                self.assertEqual(st, 201)
                sub_id = json.loads(body)["submission_id"]
                st, _ = _http_request(
                    f"{base}/rest/v1/benchmark_submissions?id=eq.{sub_id}",
                    method="PATCH",
                    payload={"note": "updated"},
                )
                self.assertEqual(st, 200)
                st, _ = _http_request(
                    f"{base}/rest/v1/rpc/withdraw_submission",
                    method="POST",
                    payload={"p_submission_id": sub_id},
                )
                self.assertEqual(st, 200)
                st, body = _http_request(
                    f"{base}/rest/v1/rpc/delete_withdrawn_submission",
                    method="POST",
                    payload={"p_submission_id": sub_id},
                )
                self.assertEqual(st, 200)
                self.assertTrue(json.loads(body))

                # Profile ensure + PATCH mutation.
                st, body = _http_request(f"{base}/rest/v1/rpc/ensure_my_profile", method="POST", payload={})
                self.assertEqual(st, 200)
                self.assertEqual(json.loads(body)["github_login"], "uitester")
                st, body = _http_request(
                    f"{base}/rest/v1/user_profiles?user_id=eq.uid-uitester-1",
                    method="PATCH",
                    payload={"display_name": "Updated Name", "bio": "New bio"},
                )
                self.assertEqual(st, 200)
                self.assertEqual(json.loads(body)[0]["display_name"], "Updated Name")

                # Feedback POST + list + close + delete + storage PNG.
                st, body = _http_request(
                    f"{base}/functions/v1/inferyard-feedback",
                    method="POST",
                    payload={"title": "Test bug", "description": "Details", "category": "bug"},
                )
                self.assertEqual(st, 201)
                tid = json.loads(body)["ticket_id"]
                st, body = _http_request(f"{base}/rest/v1/feedback_tickets")
                self.assertEqual(st, 200)
                self.assertGreaterEqual(len(json.loads(body)), 2)
                st, _ = _http_request(
                    f"{base}/rest/v1/rpc/close_my_feedback_ticket",
                    method="POST",
                    payload={"p_ticket_id": tid},
                )
                self.assertEqual(st, 200)
                st, _ = _http_request(
                    f"{base}/functions/v1/inferyard-feedback",
                    method="DELETE",
                    payload={"ticket_id": tid},
                )
                self.assertEqual(st, 200)
                st, png = _http_request(
                    f"{base}/storage/v1/object/authenticated/feedback-attachments/uid-uitester-1/401/sample.png"
                )
                self.assertEqual(st, 200)
                self.assertTrue(png.startswith(b"\x89PNG\r\n\x1a\n"))

                # App update manifest + DMG + SHA256SUMS integrity.
                st, body = _http_request(stubs.update_url)
                self.assertEqual(st, 200)
                manifest = json.loads(body)
                self.assertEqual(manifest["tag_name"], "v9.9.9")
                self.assertEqual(manifest["html_url"], full_surface_stub.UPDATE_RELEASE_URL)
                assets = {a["name"]: a["browser_download_url"] for a in manifest["assets"]}
                st, dmg_bytes = _http_request(assets[full_surface_stub.UPDATE_DMG_NAME])
                self.assertEqual(st, 200)
                st, sums_raw = _http_request(assets["SHA256SUMS"])
                self.assertEqual(st, 200)
                expected_hex = sums_raw.decode("utf-8").split()[0]
                self.assertEqual(hashlib.sha256(dmg_bytes).hexdigest(), expected_hex)

                # External discovered OpenAI stub server.
                st, body = _http_request(f"{stubs.external_url}/health")
                self.assertEqual(st, 200)
                self.assertEqual(json.loads(body)["status"], "ok")
                st, body = _http_request(f"{stubs.external_url}/v1/models")
                self.assertEqual(st, 200)
                self.assertEqual(json.loads(body)["data"][0]["id"], full_surface_stub.EXTERNAL_MODEL_ID)
                st, body = _http_request(
                    f"{stubs.external_url}/v1/chat/completions",
                    method="POST",
                    payload={"model": full_surface_stub.EXTERNAL_MODEL_ID, "messages": [{"role": "user", "content": "hi"}]},
                )
                self.assertEqual(st, 200)
                self.assertIn("External stub reply", json.loads(body)["choices"][0]["message"]["content"])

            saved = json.loads(receipts_file.read_text(encoding="utf-8"))
            for key in ("submit", "profile_patch", "feedback_post", "update_check", "external_models", "external_chat"):
                self.assertGreaterEqual(saved[key], 1, key)


class TestFullSurfaceStage(unittest.TestCase):
    def test_stage_workspace_artifacts_gguf_and_fake_llama_server(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            supabase_url = "http://127.0.0.1:43210"
            staged = full_surface_stage.stage_full_surface_environment(
                Path(tmp), supabase_url=supabase_url, build_engine=True
            )

            # Fake llama-server binary + Metal placeholder dylib.
            self.assertTrue((staged.engine_path.parent / "libggml-metal.dylib").is_file())
            ver = subprocess.run(
                [str(staged.engine_path), "--version"], capture_output=True, text=True, check=True
            )
            self.assertIn(full_surface_stage.FAKE_ENGINE_VERSION, ver.stdout)

            # Synthetic GGUF headers.
            for gguf_path in (staged.small_model_path, staged.longctx_model_path):
                raw = gguf_path.read_bytes()
                self.assertEqual(raw[:4], b"GGUF")
                version, tensors, kv_count = struct.unpack("<IQQ", raw[4:24])
                self.assertEqual((version, tensors, kv_count), (3, 1, 5))
            self.assertIn(struct.pack("<II", 4, 262144), staged.longctx_model_path.read_bytes())

            # Studio v3 reports & category sum invariants.
            for rep_path in (staged.report_alpha_path, staged.report_beta_path):
                doc = json.loads(rep_path.read_text(encoding="utf-8"))
                self.assertEqual(doc["schema_version"], 3)
                self.assertEqual(doc["kind"], "studio-report.v1")
                run = doc["runs"][0]
                cats = run["dashboard"]["categories"]
                q = run["dashboard"]["quality"]
                self.assertEqual(q["numerator"], sum(c["rate"]["numerator"] for c in cats))
                self.assertEqual(q["denominator"], sum(c["rate"]["denominator"] for c in cats))
                self.assertEqual(q["excluded"], sum(c["rate"]["excluded"] for c in cats))
                svg_item = run["svg_outputs"][0]
                self.assertEqual(svg_item["bytes"], len(svg_item["svg"].encode("utf-8")))

            # Preparation manifest and staged workspace bundles.
            prep = json.loads((staged.workspace / "preparation.json").read_text(encoding="utf-8"))
            self.assertEqual([b["bundle"] for b in prep["bundles"]], ["zh-core", "zh-svg-pelican", "zh-os-ops"])
            self.assertEqual(prep["default_bundles"], ["zh-core"])
            for entry in prep["bundles"]:
                raw = Path(entry["bundle_path"]).read_bytes()
                self.assertEqual(entry["bundle_sha256"], hashlib.sha256(raw).hexdigest())

            # Sealed history run manifest & v2 evidence layout integrity.
            inputs = json.loads((staged.history_run_dir / "inputs.json").read_text(encoding="utf-8"))
            self.assertEqual((inputs["evidence_layout_version"], inputs["run_id"]), (2, "hist-run-1"))
            events = [json.loads(line) for line in (staged.history_run_dir / "events.jsonl").read_text(encoding="utf-8").splitlines() if line.strip()]
            self.assertTrue(all("utc" in ev and ev.get("phase") == "formal" for ev in events))
            manifest = json.loads((staged.history_run_dir / "manifest.json").read_text(encoding="utf-8"))
            self.assertEqual((manifest["schema_version"], manifest["evidence_layout_version"], manifest["run_id"]), (3, 2, "hist-run-1"))
            self.assertTrue(manifest["sealed"])
            for rel, meta in manifest["files"].items():
                raw = (staged.history_run_dir / rel).read_bytes()
                self.assertEqual(meta["bytes"], len(raw))
                self.assertEqual(meta["sha256"], hashlib.sha256(raw).hexdigest())

            # Sweep, context-speed, presets, chat sessions, settings, auth.
            sweep = json.loads(staged.sweep_path.read_text(encoding="utf-8"))
            self.assertEqual((sweep["schema_version"], sweep["state"]), (1, "completed"))
            speed_task = json.loads(staged.speed_task_path.read_text(encoding="utf-8"))
            speed_res = json.loads(staged.speed_result_path.read_text(encoding="utf-8"))
            self.assertEqual(
                speed_task["task"]["context_speed"]["plan"]["sha256"],
                speed_res["source"]["plan_sha256"],
            )
            self.assertEqual(len(speed_res["samples"]), 5)

            presets = json.loads(staged.presets_path.read_text(encoding="utf-8"))
            self.assertEqual(presets["presets"][0]["engine"], full_surface_stage.FAKE_ENGINE_NAME)
            chats = json.loads(staged.chat_sessions_path.read_text(encoding="utf-8"))
            self.assertEqual(chats["sessions"][0]["title"], "Seeded UI Chat")

            auth = json.loads(staged.auth_path.read_text(encoding="utf-8"))
            self.assertEqual(auth["supabase_url"], supabase_url)
            if os.name == "posix":
                self.assertEqual(stat.S_IMODE(staged.auth_path.stat().st_mode), 0o600)
            settings = json.loads(staged.settings_path.read_text(encoding="utf-8"))
            self.assertEqual(settings["workspace_root"], str(staged.workspace))

            # Fake llama-server must honor --alias, expose queue metrics, and emit cache_n timings.
            with socket.socket() as sock:
                sock.bind(("127.0.0.1", 0))
                port = sock.getsockname()[1]
            proc = subprocess.Popen(
                [
                    str(staged.engine_path),
                    "-m", str(staged.small_model_path),
                    "--alias", "inferyard-local-model",
                    "--host", "127.0.0.1",
                    "--port", str(port),
                    "-c", "8192",
                ],
                stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL,
            )
            try:
                base = f"http://127.0.0.1:{port}"
                deadline = time.monotonic() + 5.0
                while time.monotonic() < deadline:
                    try:
                        st, _ = _http_request(f"{base}/health")
                        if st == 200:
                            break
                    except OSError:
                        time.sleep(0.05)
                st, models_raw = _http_request(f"{base}/v1/models")
                self.assertEqual(st, 200)
                self.assertEqual(json.loads(models_raw)["data"][0]["id"], "inferyard-local-model")
                st, props_raw = _http_request(f"{base}/props")
                self.assertEqual(st, 200)
                self.assertEqual(json.loads(props_raw)["default_generation_settings"]["model"], "inferyard-local-model")
                st, metrics_raw = _http_request(f"{base}/metrics")
                self.assertEqual(st, 200)
                metrics_text = metrics_raw.decode("utf-8")
                self.assertIn("llamacpp:requests_processing 0", metrics_text)
                self.assertIn("llamacpp:requests_deferred 0", metrics_text)
                st, chat_raw = _http_request(
                    f"{base}/v1/chat/completions",
                    method="POST",
                    payload={"model": "inferyard-local-model", "messages": [{"role": "user", "content": "pelican SVG"}]},
                )
                self.assertEqual(st, 200)
                chat_doc = json.loads(chat_raw)
                self.assertEqual(chat_doc["model"], "inferyard-local-model")
                self.assertEqual(chat_doc["timings"]["cache_n"], 0)
                self.assertIn("<svg", chat_doc["choices"][0]["message"]["content"])
            finally:
                proc.terminate()
                proc.wait(timeout=5)

    def test_fake_llama_binary_name_uses_exe_suffix_on_windows(self) -> None:
        with patch.object(full_surface_stage.os, "name", "nt"):
            self.assertEqual(full_surface_stage._fake_llama_binary_name(), "llama-server.exe")
        with patch.object(full_surface_stage.os, "name", "posix"):
            self.assertEqual(full_surface_stage._fake_llama_binary_name(), "llama-server")


class TestRunFullSurfaceCLI(unittest.TestCase):
    def _make_fake_app(self, root: Path) -> Path:
        app = root / "InferYard Studio.app"
        app.mkdir(parents=True)
        return app

    def _invoke(
        self,
        argv: list[str],
        *,
        exit_code: int = 0,
        log_text: str = run_full_surface.PASS_MARKER,
        hit_stubs: bool = True,
    ) -> tuple[int, Mock]:
        def fake_run(
            command: list[str],
            *,
            stdout: TextIO | None = None,
            stderr: int | None = None,
            check: bool = False,
            env: Mapping[str, str] | None = None,
        ) -> subprocess.CompletedProcess[str]:
            del stderr, check
            if hit_stubs and env and "TEST_RUNNER_INFERYARD_SUPABASE_URL" in env:
                sb = env["TEST_RUNNER_INFERYARD_SUPABASE_URL"]
                _http_request(f"{sb}/functions/v1/inferyard-submit", method="POST", payload={})
                _http_request(f"{sb}/functions/v1/inferyard-feedback", method="POST", payload={"title": "t"})
                _http_request(env["TEST_RUNNER_INFERYARD_APP_UPDATE_URL"])
            if stdout is not None:
                stdout.write(log_text)
            return subprocess.CompletedProcess(command, exit_code)

        def fast_stage(output_dir: Path, *, supabase_url: str) -> full_surface_stage.StagedFullSurfaceEnv:
            return full_surface_stage.stage_full_surface_environment(
                output_dir, supabase_url=supabase_url, build_engine=False
            )

        with (
            patch.object(run_full_surface.sys, "platform", "darwin"),
            patch.object(run_full_surface, "require_unlocked_desktop"),
            patch.object(run_full_surface, "_snapshot_host_inferyard", return_value=None),
            patch.object(run_full_surface, "stage_full_surface_environment", side_effect=fast_stage),
            patch.object(run_full_surface, "terminate_workspace_processes"),
            patch.object(run_full_surface.subprocess, "run", side_effect=fake_run) as launch,
            contextlib.redirect_stdout(io.StringIO()),
        ):
            rc = run_full_surface.main(argv)
        return rc, launch

    def test_build_only_invokes_build_for_testing(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            out_dir = Path(tmp) / "out"
            rc, launch = self._invoke(["--build-only", "--out-dir", str(out_dir)], hit_stubs=False)
            self.assertEqual(rc, 0)
            cmd = launch.call_args.args[0]
            self.assertEqual(cmd[:2], ["xcodebuild", "build-for-testing"])
            self.assertNotIn("-only-testing:PreviewUITests/FullSurfaceUITests", cmd)

    def test_test_without_building_propagates_env_and_verifies_receipts(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            app = self._make_fake_app(root)
            out_dir = root / "out"
            rc, launch = self._invoke([
                "--app", str(app),
                "--out-dir", str(out_dir),
                "--test-without-building",
                "--timeout", "420",
            ])
            self.assertEqual(rc, 0)
            cmd = launch.call_args.args[0]
            self.assertEqual(cmd[:2], ["xcodebuild", "test-without-building"])
            self.assertIn("-only-testing:PreviewUITests/FullSurfaceUITests", cmd)
            self.assertEqual(cmd[cmd.index("-default-test-execution-time-allowance") + 1], "420")
            env = launch.call_args.kwargs["env"]
            for key in (
                "TEST_RUNNER_INFERYARD_FULL_UI_APP",
                "TEST_RUNNER_INFERYARD_FULL_UI_HOME",
                "TEST_RUNNER_INFERYARD_FULL_UI_WORKSPACE",
                "TEST_RUNNER_INFERYARD_HOST_LOCK_DIR",
                "TEST_RUNNER_INFERYARD_SUPABASE_URL",
                "TEST_RUNNER_INFERYARD_SUPABASE_PUBLISHABLE_KEY",
                "TEST_RUNNER_INFERYARD_AUTH_PATH",
                "TEST_RUNNER_INFERYARD_APP_UPDATE_URL",
                "TEST_RUNNER_INFERYARD_NO_SYSTEM_PROXY",
            ):
                self.assertTrue(env.get(key), f"Missing {key}")
            self.assertEqual(env["TEST_RUNNER_INFERYARD_NO_SYSTEM_PROXY"], "1")
            run_dirs = [p for p in out_dir.iterdir() if p.name.startswith("run-")]
            self.assertEqual(len(run_dirs), 1)
            manifest = json.loads((run_dirs[0] / "run.json").read_text(encoding="utf-8"))
            self.assertEqual(manifest["suite"], "full-surface")
            self.assertEqual(manifest["missing_receipts"], [])

    def test_missing_pass_marker_and_missing_receipts_fail(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            app = self._make_fake_app(root)
            rc_marker, _ = self._invoke([
                "--app", str(app), "--out-dir", str(root / "out1"),
            ], log_text="")
            self.assertEqual(rc_marker, 65)

            rc_receipts, _ = self._invoke([
                "--app", str(app), "--out-dir", str(root / "out2"),
            ], hit_stubs=False)
            self.assertEqual(rc_receipts, 67)


if __name__ == "__main__":
    unittest.main()
