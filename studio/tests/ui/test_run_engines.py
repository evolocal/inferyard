"""Unit tests for studio/tests/ui/run_engines.py UV cache & host PATH forwarding."""

from __future__ import annotations

import argparse
import os
import sys
import tempfile
import unittest
from collections.abc import Callable
from pathlib import Path
from unittest import mock

UI_DIR = Path(__file__).resolve().parent
if str(UI_DIR) not in sys.path:
    sys.path.insert(0, str(UI_DIR))

import engines_stage
import run_engines


class RunEnginesRunnerTests(unittest.TestCase):
    def test_run_engines_forwards_persistent_uv_cache_and_host_path(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            cli = root / "inferyard"
            cli.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
            app = root / "InferYard Studio.app"
            app.mkdir()
            output = root / "out"
            output.mkdir()
            cache_dir = root / "cache"
            derived = root / "derived"
            staged = engines_stage.StagedEnginesEnv(
                home=output / "home",
                workspace=output / "workspace",
                host_lock_dir=output / "locks",
                engines=("mlx-lm",),
                polystrata=None,
                host_inferyard=None,
                host_inferyard_snapshot=None,
            )
            staged.home.mkdir(parents=True, exist_ok=True)
            staged.workspace.mkdir(parents=True, exist_ok=True)

            captured_cmd: list[str] = []
            captured_env: dict[str, str] = {}

            def fake_exec(
                cmd: list[str],
                env: dict[str, str],
                out_dir: Path,
                **_: str | Path | dict[str, str | list[str]] | Callable[[int, str], tuple[int, dict[str, dict[str, str] | list[str]]]] | Callable[[str], None] | None,
            ) -> int:
                self.assertEqual(out_dir, output)
                captured_cmd.extend(cmd)
                captured_env.update(env)
                return 0

            argv = [
                "run_engines.py",
                "--engines",
                "mlx-lm",
                "--cli",
                str(cli),
                "--app",
                str(app),
                "--output-root",
                str(output),
                "--derived-data",
                str(derived),
                "--cache-dir",
                str(cache_dir),
                "--test-without-building",
            ]
            clean_env = {k: v for k, v in os.environ.items() if k != "UV_CACHE_DIR"}
            clean_env["PATH"] = f"/custom/mise/shims{os.pathsep}{os.environ.get('PATH', '')}"

            with (
                mock.patch.object(sys, "argv", argv),
                mock.patch.dict(os.environ, clean_env, clear=True),
                mock.patch.object(run_engines, "prepare_real_ui_session", return_value=(cli, output, derived, app)) as m_prep,
                mock.patch.object(run_engines, "stage_engines_environment", return_value=staged) as m_stage,
                mock.patch.object(run_engines, "execute_xcode_suite", side_effect=fake_exec),
                mock.patch.object(run_engines, "terminate_workspace_processes"),
                mock.patch.object(run_engines, "verify_host_assets_unchanged"),
            ):
                def _invoke_precheck(
                    *_: argparse.ArgumentParser | argparse.Namespace,
                    **kw: str | Callable[[], None] | None,
                ) -> tuple[Path, Path, Path, Path]:
                    cb = kw.get("precheck")
                    if callable(cb):
                        cb()
                    return (cli, output, derived, app)

                m_prep.side_effect = _invoke_precheck
                rc = run_engines.main()

            self.assertEqual(rc, 0)
            self.assertTrue(captured_cmd)
            self.assertTrue(m_stage.called)
            uv_cache = captured_env.get("TEST_RUNNER_UV_CACHE_DIR", "")
            self.assertTrue(uv_cache, "run_engines.py must set TEST_RUNNER_UV_CACHE_DIR for isolated HOME runs")
            uv_cache_path = Path(uv_cache).resolve()
            self.assertEqual(uv_cache_path, (cache_dir / "uv-cache").resolve())
            self.assertNotIn(str(staged.home.resolve()), str(uv_cache_path))

            forwarded_path = captured_env.get("TEST_RUNNER_INFERYARD_ENGINES_UI_PATH", "")
            self.assertIn("/custom/mise/shims", forwarded_path)

    def test_swift_ui_release_readiness_invariants(self) -> None:
        repo_root = UI_DIR.parents[2]
        tools_dir = str(repo_root / "tools")
        if tools_dir not in sys.path:
            sys.path.insert(0, tools_dir)
        import release_readiness_audit as audit

        findings = [
            *audit.check_engines_upgrade_timeout_budget(repo_root),
            *audit.check_engines_uv_cache_and_path_forwarding(repo_root),
            *audit.check_full_surface_scroll_and_poll_budget(repo_root),
        ]
        self.assertEqual(findings, [], msg="\n".join(f"[{f.check}] {f.message}" for f in findings))


if __name__ == "__main__":
    unittest.main()
