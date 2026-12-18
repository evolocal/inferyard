"""Unit tests for remote-node loopback UI E2E staging and runner CLI."""

from __future__ import annotations

import contextlib
import fnmatch
import io
import json
import re
import struct
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from typing import TextIO
from unittest.mock import Mock, patch

import run_remote_node

# Matches internal/engines/check_profiles.go:llamaServerVersionRe.
LLAMA_VERSION_RE = re.compile(
    r"(?:\b10743\b.*\badfffbe(?:41)?\b"
    r"|\bprism-b\d+-[0-9a-f]{7,40}\b"
    r"|\bversion:\s*\d+\s*\([0-9a-f]{7,40}\)"
    r"|\(\s*build\s+\d+\s*,\s*commit\s+[0-9a-f]{7,40}\s*\)"
    r"|\bb\d+-[0-9a-f]{7,40}\b)"
)


class TestRemoteNodeRunner(unittest.TestCase):
    def _make_prebuilt_inputs(self, root: Path) -> tuple[Path, Path]:
        app = root / "prebuilt/InferYard Studio.app"
        app.mkdir(parents=True)
        daemon = root / "prebuilt/inferyardd"
        daemon.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
        daemon.chmod(0o755)
        return app, daemon

    def _invoke(
        self,
        argv: list[str],
        *,
        host_home: Path,
        exit_code: int = 0,
        log_text: str = run_remote_node.PASS_MARKER,
        side_effect_hook: Mock | None = None,
    ) -> tuple[int, Mock, Mock]:
        def fake_run(
            command: list[str],
            stdout: TextIO | None = None,
            **_: str | int | bool | Path | dict[str, str],
        ) -> subprocess.CompletedProcess[str]:
            if side_effect_hook is not None:
                side_effect_hook(command)
            if stdout is not None:
                stdout.write(log_text)
            return subprocess.CompletedProcess(command, exit_code)

        def fake_stage_llama(agent_workspace: Path, _scratch: Path) -> Path:
            eng_dir = (agent_workspace / "engines" / run_remote_node.FAKE_ENGINE_DIR_NAME).resolve()
            eng_dir.mkdir(parents=True, exist_ok=True)
            bin_path = eng_dir / "llama-server"
            bin_path.write_text("#!/bin/sh\necho prism-b10743-adfffbe\n", encoding="utf-8")
            bin_path.chmod(0o755)
            (eng_dir / "libggml-metal.dylib").write_bytes(b"placeholder\n")
            return bin_path

        with (
            patch.object(run_remote_node.sys, "platform", "darwin"),
            patch.object(run_remote_node, "require_unlocked_desktop"),
            patch.object(run_remote_node, "stage_fake_llama_server", side_effect=fake_stage_llama),
            patch.object(run_remote_node, "terminate_run_processes") as cleanup_mock,
            patch.object(run_remote_node.subprocess, "run", side_effect=fake_run) as run_mock,
            contextlib.redirect_stdout(io.StringIO()),
        ):
            rc = run_remote_node.main(argv, host_home=host_home)
        return rc, run_mock, cleanup_mock

    def test_stage_remote_agent_assets_writes_gguf_metal_and_versioned_llama_server(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            output, host_home = root / "run-stage", root / "host-home"
            output.mkdir()
            host_home.mkdir()
            staged = run_remote_node.stage_remote_agent_environment(output, host_home=host_home)

            gguf = staged.synthetic_model_path
            self.assertEqual(gguf.name, run_remote_node.SYNTHETIC_GGUF_FILENAME)
            raw = gguf.read_bytes()
            self.assertEqual(raw[:4], b"GGUF")
            self.assertEqual(struct.unpack_from("<IQQ", raw, 4), (3, 1, 5))
            self.assertIn(b"Remote-Demo-Q4_K_M.gguf", raw)

            engine_dir = staged.fake_engine_binary.parent
            self.assertTrue(staged.fake_engine_binary.is_file())
            self.assertTrue((engine_dir / "libggml-metal.dylib").is_file())
            prepare = json.loads((engine_dir / "engine-prepare.json").read_text("utf-8"))
            self.assertEqual(prepare["family"], "llama-cpp")
            self.assertEqual(prepare["engine"], str(staged.fake_engine_binary))

            ws_cfg = json.loads((staged.agent_state_dir / "workspace.json").read_text("utf-8"))
            self.assertEqual(ws_cfg["path"], str(staged.agent_workspace))
            self.assertTrue(staged.agent_lock_dir.is_dir())
            self.assertTrue(staged.agent_home.is_dir())

            ver = subprocess.run(
                [str(staged.fake_engine_binary), "--version"],
                capture_output=True, text=True, check=True, timeout=15,
            )
            self.assertRegex(ver.stdout, LLAMA_VERSION_RE)

    def test_build_only_invokes_xcodebuild_build_for_testing(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            out_dir, derived = root / "out", root / "derived"
            with (
                patch.object(run_remote_node.sys, "platform", "darwin"),
                patch.object(
                    run_remote_node, "require_unlocked_desktop",
                    side_effect=AssertionError("build-only must not require desktop"),
                ),
                patch.object(
                    run_remote_node.subprocess, "run",
                    return_value=subprocess.CompletedProcess(["xcodebuild"], 0),
                ) as run_mock,
                contextlib.redirect_stdout(io.StringIO()),
            ):
                rc = run_remote_node.main(
                    ["--build-only", "--out-dir", str(out_dir), "--derived-data", str(derived)],
                    host_home=root / "host-home",
                )
            self.assertEqual(rc, 0)
            cmd = run_mock.call_args.args[0]
            self.assertEqual(cmd[:2], ["xcodebuild", "build-for-testing"])
            self.assertEqual(cmd[cmd.index("-derivedDataPath") + 1], str(derived.resolve()))

    def test_full_run_propagates_env_and_writes_run_json(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            app, daemon = self._make_prebuilt_inputs(root)
            out_dir, derived, host_home = root / "out", root / "derived", root / "host-home"
            (host_home / ".inferyard").mkdir(parents=True)
            (host_home / ".inferyard/keep.txt").write_text("untouched\n", encoding="utf-8")

            rc, run_mock, cleanup_mock = self._invoke(
                [
                    "--app", str(app), "--inferyardd", str(daemon), "--test-without-building",
                    "--out-dir", str(out_dir), "--derived-data", str(derived),
                    "--timeout", "360", "--keep-workspace",
                ],
                host_home=host_home,
            )
            self.assertEqual(rc, 0)
            cleanup_mock.assert_called_once()
            cmd = run_mock.call_args.args[0]
            self.assertEqual(cmd[:2], ["xcodebuild", "test-without-building"])
            self.assertIn(f"-only-testing:{run_remote_node.ONLY_TESTING}", cmd)
            self.assertEqual(cmd[cmd.index("-derivedDataPath") + 1], str(derived.resolve()))
            self.assertEqual(cmd[cmd.index("-default-test-execution-time-allowance") + 1], "360")
            self.assertEqual(cmd[cmd.index("-maximum-test-execution-time-allowance") + 1], "360")

            run_dir = next(out_dir.iterdir()).resolve()
            env = run_mock.call_args.kwargs["env"]
            expected_env = {
                "TEST_RUNNER_INFERYARD_REMOTE_UI_APP": str(app.resolve()),
                "TEST_RUNNER_INFERYARD_REMOTE_UI_DAEMON": str(daemon.resolve()),
                "TEST_RUNNER_INFERYARD_REMOTE_UI_HOME": str(run_dir / "home"),
                "TEST_RUNNER_INFERYARD_REMOTE_UI_WORKSPACE": str(run_dir / "workspace"),
                "TEST_RUNNER_INFERYARD_HOST_LOCK_DIR": str(run_dir / "host-lock"),
                "TEST_RUNNER_INFERYARD_REMOTE_UI_AGENT_DIR": str(run_dir / "agent-state"),
                "TEST_RUNNER_INFERYARD_REMOTE_UI_AGENT_WORKSPACE": str(run_dir / "agent-workspace"),
                "TEST_RUNNER_INFERYARD_REMOTE_UI_AGENT_LOCK_DIR": str(run_dir / "agent-host-lock"),
            }
            for key, val in expected_env.items():
                self.assertEqual(env[key], val)

            settings = json.loads(
                (run_dir / "home/Library/Application Support/InferYard Studio/settings.json")
                .read_text("utf-8")
            )
            self.assertEqual(settings["workspace_root"], str(run_dir / "workspace"))
            self.assertFalse(settings["keep_services_on_quit"])
            manifest = json.loads((run_dir / "run.json").read_text("utf-8"))
            self.assertEqual(manifest["suite"], run_remote_node.SUITE_NAME)
            self.assertEqual(manifest["exit_code"], 0)

    def test_omitted_app_and_daemon_build_locally_with_default_timeout(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            out_dir, host_home = root / "out", root / "host-home"
            host_home.mkdir()

            def fake_build_app(_studio: Path, output: Path, *, bundle_id: str) -> Path:
                self.assertIn("studio-remote-ui", bundle_id)
                built = output / "app/InferYard Studio.app"
                built.mkdir(parents=True)
                return built

            def fake_build_daemon(output: Path) -> Path:
                built = output / "bin/inferyardd"
                built.parent.mkdir(parents=True, exist_ok=True)
                built.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
                return built.resolve()

            with (
                patch.object(run_remote_node, "build_local_studio_app", side_effect=fake_build_app) as app_b,
                patch.object(run_remote_node, "build_local_inferyardd", side_effect=fake_build_daemon) as d_b,
            ):
                rc, run_mock, _ = self._invoke(["--out-dir", str(out_dir)], host_home=host_home)
            self.assertEqual(rc, 0)
            app_b.assert_called_once()
            d_b.assert_called_once()
            cmd = run_mock.call_args.args[0]
            self.assertEqual(cmd[:2], ["xcodebuild", "test"])
            self.assertEqual(
                cmd[cmd.index("-default-test-execution-time-allowance") + 1],
                str(run_remote_node.DEFAULT_TIMEOUT_SECONDS),
            )

    def test_missing_pass_marker_returns_65_and_cleans_workspace(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            app, daemon = self._make_prebuilt_inputs(root)
            out_dir, host_home = root / "out", root / "host-home"
            host_home.mkdir()
            rc, _, cleanup_mock = self._invoke(
                ["--app", str(app), "--inferyardd", str(daemon), "--out-dir", str(out_dir)],
                host_home=host_home, exit_code=0, log_text="finished without running target\n",
            )
            self.assertEqual(rc, 65)
            cleanup_mock.assert_called_once()
            run_dir = next(out_dir.iterdir())
            self.assertEqual(json.loads((run_dir / "run.json").read_text("utf-8"))["exit_code"], 65)
            for path in (run_dir / "workspace", run_dir / "agent-workspace", run_dir / "agent-state"):
                self.assertFalse(path.exists())

    def test_host_inferyard_mutation_raises_runtime_error(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            app, daemon = self._make_prebuilt_inputs(root)
            out_dir, host_home = root / "out", root / "host-home"
            sentinel = host_home / ".inferyard/sentinel.txt"
            sentinel.parent.mkdir(parents=True)
            sentinel.write_text("before\n", encoding="utf-8")
            mutate = Mock(side_effect=lambda _cmd: sentinel.write_text("mutated!\n", encoding="utf-8"))
            with self.assertRaisesRegex(RuntimeError, r"host ~/.inferyard"):
                self._invoke(
                    ["--app", str(app), "--inferyardd", str(daemon), "--out-dir", str(out_dir)],
                    host_home=host_home, side_effect_hook=mutate,
                )


_TEST_METHODS = (
    TestRemoteNodeRunner.test_stage_remote_agent_assets_writes_gguf_metal_and_versioned_llama_server,
    TestRemoteNodeRunner.test_build_only_invokes_xcodebuild_build_for_testing,
    TestRemoteNodeRunner.test_full_run_propagates_env_and_writes_run_json,
    TestRemoteNodeRunner.test_omitted_app_and_daemon_build_locally_with_default_timeout,
    TestRemoteNodeRunner.test_missing_pass_marker_returns_65_and_cleans_workspace,
    TestRemoteNodeRunner.test_host_inferyard_mutation_raises_runtime_error,
)


def load_tests(
    loader: unittest.TestLoader, tests: unittest.TestSuite, pattern: str | None
) -> unittest.TestSuite:
    for method in _TEST_METHODS:
        if pattern is None or fnmatch.fnmatch(method.__name__, pattern):
            tests.addTest(loader.loadTestsFromName(method.__qualname__, sys.modules[__name__]))
    return tests


if __name__ == "__main__":
    unittest.main()
