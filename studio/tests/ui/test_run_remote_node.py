"""Unit tests for remote-node loopback UI E2E staging and runner CLI."""

from __future__ import annotations

import contextlib
import io
import json
import re
import sqlite3
import struct
import subprocess
import tempfile
import unittest
from pathlib import Path
from typing import TextIO
from unittest.mock import Mock, patch

import run_remote_node
import ui_runner_common

LLAMA_VERSION_RE = re.compile(r"(?:\b10743\b.*\badfffbe(?:41)?\b|\bprism-b\d+-[0-9a-f]{7,40}\b|\bversion:\s*\d+\s*\([0-9a-f]{7,40}\))")


class TestRemoteNodeRunner(unittest.TestCase):
    def _inputs(self, root: Path) -> tuple[Path, Path]:
        app = root / "prebuilt/InferYard Studio.app"
        app.mkdir(parents=True)
        daemon = root / "prebuilt/inferyardd"
        daemon.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
        daemon.chmod(0o755)
        return app, daemon

    def _invoke(self, argv: list[str], *, host_home: Path, log_text: str = run_remote_node.PASS_MARKER, hook: Mock | None = None) -> tuple[int, Mock, Mock]:
        def fake_run(cmd: list[str], stdout: TextIO | None = None, **_: str | int | bool | Path | dict[str, str] | None) -> subprocess.CompletedProcess[str]:
            if cmd and cmd[0] == "go" and "-o" in cmd:
                out_path = Path(cmd[cmd.index("-o") + 1])
                out_path.parent.mkdir(parents=True, exist_ok=True)
                out_path.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
                return subprocess.CompletedProcess(cmd, 0)
            if hook is not None:
                hook(cmd)
            if stdout is not None:
                stdout.write(log_text)
            return subprocess.CompletedProcess(cmd, 0)

        def fake_stage_llama(aws: Path, _scratch: Path | None = None) -> Path:
            ed = (aws / "engines" / run_remote_node.FAKE_ENGINE_DIR_NAME).resolve()
            ed.mkdir(parents=True, exist_ok=True)
            bp = ed / "llama-server"
            bp.write_text("#!/bin/sh\necho prism-b10743-adfffbe\n", encoding="utf-8")
            bp.chmod(0o755)
            (ed / "libggml-metal.dylib").write_bytes(b"p\n")
            return bp

        with (
            patch.object(run_remote_node.sys, "platform", "darwin"),
            patch.object(run_remote_node, "require_unlocked_desktop"),
            patch.object(ui_runner_common, "_load_darwin_tis", return_value=None),
            patch.object(run_remote_node, "stage_fake_llama_server", side_effect=fake_stage_llama),
            patch.object(run_remote_node, "terminate_run_processes") as cleanup_m,
            patch.object(run_remote_node.subprocess, "run", side_effect=fake_run) as run_m,
            contextlib.redirect_stdout(io.StringIO()),
        ):
            return run_remote_node.main(argv, host_home=host_home), run_m, cleanup_m

    def test_stage_remote_agent_assets_gguf_metal_and_version(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            out, hh = root / "run", root / "hh"
            out.mkdir(); hh.mkdir()
            staged = run_remote_node.stage_remote_agent_environment(out, host_home=hh)
            raw = staged.synthetic_model_path.read_bytes()
            self.assertEqual((raw[:4], struct.unpack_from("<IQQ", raw, 4)), (b"GGUF", (3, 1, 5)))
            self.assertTrue((staged.fake_engine_binary.parent / "libggml-metal.dylib").is_file())
            with contextlib.closing(sqlite3.connect(staged.agent_state_dir / "remote-agent.db")) as conn:
                ws_raw = conn.execute("SELECT value_json FROM agent_config_kv WHERE key = 'workspace'").fetchone()
                self.assertIsNotNone(ws_raw)
                assert ws_raw is not None
                self.assertEqual(json.loads(ws_raw[0])["path"], str(staged.agent_workspace))
            ver = subprocess.run([str(staged.fake_engine_binary), "--version"], capture_output=True, text=True, check=True, timeout=15)
            self.assertRegex(ver.stdout, LLAMA_VERSION_RE)

    def test_build_only_full_run_local_build_cleanup_and_host_guard(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            app, daemon = self._inputs(root)
            hh = root / "hh"
            sentinel = hh / ".inferyard/keep.txt"
            sentinel.parent.mkdir(parents=True)
            sentinel.write_text("ok\n", encoding="utf-8")

            # build-only must not require desktop preflight.
            with patch.object(run_remote_node.sys, "platform", "darwin"), patch.object(run_remote_node, "require_unlocked_desktop", side_effect=AssertionError("no desktop")), patch.object(run_remote_node.subprocess, "run", return_value=subprocess.CompletedProcess(["xcodebuild"], 0)) as rm, contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(run_remote_node.main(["--build-only", "--out-dir", str(root / "ob"), "--derived-data", str(root / "dd")], host_home=hh), 0)
            self.assertEqual(rm.call_args.args[0][:2], ["xcodebuild", "build-for-testing"])

            # Full run with prebuilt app & daemon.
            out = root / "out"
            rc, rm, cm = self._invoke(["--app", str(app), "--inferyardd", str(daemon), "--test-without-building", "--out-dir", str(out), "--timeout", "360", "--keep-workspace"], host_home=hh)
            self.assertEqual((rc, cm.call_count), (0, 1))
            cmd, env = rm.call_args.args[0], rm.call_args.kwargs["env"]
            self.assertIn(f"-only-testing:{run_remote_node.ONLY_TESTING}", cmd)
            self.assertEqual(cmd[cmd.index("-default-test-execution-time-allowance") + 1], "360")
            self.assertEqual((env["TEST_RUNNER_INFERYARD_REMOTE_UI_APP"], env["TEST_RUNNER_INFERYARD_REMOTE_UI_DAEMON"]), (str(app.resolve()), str(daemon.resolve())))
            run_dir = next(out.iterdir())
            self.assertEqual(json.loads((run_dir / "run.json").read_text("utf-8"))["suite"], run_remote_node.SUITE_NAME)

            # Omitted app/daemon builds locally with production release build tags.
            rc_loc, rm_loc, _ = self._invoke(["--out-dir", str(root / "oloc")], host_home=hh)
            self.assertEqual(rc_loc, 0)
            go_cmds = [c.args[0] for c in rm_loc.call_args_list if c.args and c.args[0] and c.args[0][0] == "go"]
            studio_builds = [c for c in go_cmds if c[-1] == "."]
            daemon_builds = [c for c in go_cmds if c[-1] == "./cmd/inferyardd"]
            self.assertEqual((len(studio_builds), len(daemon_builds)), (1, 1))
            self.assertEqual(studio_builds[0][:4], ["go", "build", "-tags", "release,mygo_noinspector"])

            # Missing pass marker returns 65 and cleans up workspace.
            o65 = root / "o65"
            rc65, _, _ = self._invoke(["--app", str(app), "--inferyardd", str(daemon), "--out-dir", str(o65)], host_home=hh, log_text="none\n")
            self.assertEqual(rc65, 65)
            self.assertFalse((next(o65.iterdir()) / "workspace").exists())

            # Host ~/.inferyard mutation raises RuntimeError.
            with self.assertRaisesRegex(RuntimeError, r"host ~/.inferyard"):
                self._invoke(["--app", str(app), "--inferyardd", str(daemon), "--out-dir", str(root / "omut")], host_home=hh, hook=Mock(side_effect=lambda _c: sentinel.write_text("bad\n", encoding="utf-8")))


if __name__ == "__main__":
    unittest.main()
