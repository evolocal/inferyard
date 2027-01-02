"""Unit tests for tools/release_acceptance_platform.py and acceptance/recovery workflow contracts."""

from __future__ import annotations

import os
import plistlib
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import release_acceptance_platform as rap


class ReleaseAcceptancePlatformTests(unittest.TestCase):
    def test_standalone_names_and_cli_plan(self) -> None:
        mac_names = rap.standalone_names("0.0.82", "darwin-arm64")
        self.assertEqual(
            mac_names,
            (
                "inferyard-v0.0.82-darwin-arm64",
                "inferyardd-v0.0.82-darwin-arm64",
                "inferyard-v0.0.82-darwin-amd64",
                "inferyardd-v0.0.82-darwin-amd64",
            ),
        )
        self.assertEqual(
            rap.standalone_names("0.0.82", "windows-amd64"),
            ("inferyard-v0.0.82-windows-amd64.exe", "inferyardd-v0.0.82-windows-amd64.exe"),
        )
        plan = rap.cli_plan()
        self.assertEqual(plan["debug"][1], 2)
        self.assertEqual(plan["join"][1], 2)
        self.assertIn("version", plan)

    def test_detach_macos_dmg_retries_and_escalates_to_force(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            mount = Path(td) / "mounted"
            mount.mkdir()
            calls: list[list[str]] = []

            def fake_run(cmd: list[str], **_: bool) -> subprocess.CompletedProcess[str]:
                calls.append(list(cmd))
                if "-force" in cmd:
                    mount.rmdir()
                    return subprocess.CompletedProcess(cmd, 0, "", "")
                return subprocess.CompletedProcess(cmd, 1, "", "Resource busy")

            with mock.patch("release_acceptance_platform.subprocess.run", side_effect=fake_run), mock.patch("release_acceptance_platform.time.sleep"):
                rap._detach_macos_dmg(mount)
            self.assertEqual(len(calls), 6)
            self.assertIn("-force", calls[-1])

    def test_macos_open_package_requires_all_standalone_binaries_when_team_id_set(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            assets, work = root / "assets", root / "work"
            assets.mkdir(); work.mkdir()
            dmg = assets / "inferyard-studio-v0.0.82-darwin-arm64.dmg"
            dmg.write_bytes(b"dmg")
            (assets / "inferyard-v0.0.82-darwin-arm64").write_bytes(b"cli")

            def fake_run(cmd: list[str], **_: bool) -> subprocess.CompletedProcess[str]:
                if cmd[:2] == ["hdiutil", "attach"]:
                    mnt = Path(cmd[cmd.index("-mountpoint") + 1])
                    plist_path = mnt / "InferYard Studio.app/Contents/Info.plist"
                    plist_path.parent.mkdir(parents=True, exist_ok=True)
                    with plist_path.open("wb") as fh:
                        plistlib.dump({"CFBundleExecutable": "inferyard-studio", "CFBundleShortVersionString": "0.0.82"}, fh)
                    return subprocess.CompletedProcess(cmd, 0, "", "")
                return subprocess.CompletedProcess(cmd, 0, "", "")

            with mock.patch("release_acceptance_platform.subprocess.run", side_effect=fake_run), mock.patch("release_acceptance_platform._detach_macos_dmg") as m_detach:
                with self.assertRaisesRegex(RuntimeError, "missing standalone binary"):
                    with rap.open_package(assets, work, version="0.0.82", target="darwin-arm64", apple_team_id="TEAM123456"):
                        pass
            m_detach.assert_called_once()

    def test_host_snapshot_handles_empty_xdg_and_host_lock_reason_propagates(self) -> None:
        with mock.patch.object(sys, "platform", "linux"), mock.patch.dict(os.environ, {"XDG_CONFIG_HOME": ""}, clear=False):
            snap = rap.host_snapshot()
        self.assertIn(str(Path.home() / ".config/systemd/user"), snap)

        with tempfile.TemporaryDirectory() as td:
            with mock.patch("release_acceptance_platform.native_target", return_value="darwin-arm64"), mock.patch("release_acceptance_platform.check_host_lock", return_value="locked by nightly"):
                with self.assertRaisesRegex(RuntimeError, "locked by nightly"):
                    rap.run_platform_acceptance(version="0.0.82", assets_dir=Path(td))

    def test_release_and_recovery_workflow_contracts(self) -> None:
        root = Path(__file__).resolve().parents[1]
        release_yml = (root / ".github/workflows/release.yml").read_text(encoding="utf-8")
        self.assertNotIn("\n  device-acceptance:\n", release_yml)
        self.assertNotIn("run_device_acceptance", release_yml)
        self.assertNotIn("macos-gui", release_yml)

        recover_yml = (root / ".github/workflows/recover-release-r2.yml").read_text(encoding="utf-8")
        for token in (
            "already_complete: ${{ steps.backfill.outputs.already_complete }}",
            "inputs.apply == true || needs.recover.outputs.already_complete == 'true'",
            "tools/publish_r2_release.py recover",
            "tools/release_post_verify.py",
        ):
            self.assertIn(token, recover_yml)

    def test_run_platform_acceptance_preserves_diagnostics_on_failure(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            assets = root / "assets"
            assets.mkdir()
            diag = root / "diagnostics"
            fake_app = root / "InferYard Studio.app"
            fake_studio = fake_app / "Contents/MacOS/inferyard-studio"
            fake_cli = root / "inferyard"
            fake_daemon = root / "inferyardd"
            fake_studio.parent.mkdir(parents=True)
            for p in (fake_studio, fake_cli, fake_daemon):
                p.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")

            from collections.abc import Iterator
            from contextlib import contextmanager

            @contextmanager
            def fake_open(assets_arg: Path, work_arg: Path, **_: str) -> Iterator[rap.Programs]:
                self.assertEqual(assets_arg, assets.resolve())
                self.assertTrue(work_arg.is_dir())
                yield rap.Programs(fake_studio, fake_cli, fake_daemon)

            def fake_run(cmd: list[str], **_: Path | bool) -> subprocess.CompletedProcess[str]:
                out_idx = cmd.index("--output-root") + 1
                run_dir = Path(cmd[out_idx]) / "run-failed-1"
                (run_dir / "Results.xcresult").mkdir(parents=True, exist_ok=True)
                (run_dir / "Results.xcresult" / "Info.plist").write_text("plist", encoding="utf-8")
                (run_dir / "xcodebuild.log").write_text("Engine mlx-lm timed out\n", encoding="utf-8")
                (run_dir / "run.json").write_text('{"exit_code": 65}', encoding="utf-8")
                raise subprocess.CalledProcessError(65, cmd)

            with (
                mock.patch.object(rap, "native_target", return_value="darwin-arm64"),
                mock.patch.object(rap, "check_host_lock", return_value=None),
                mock.patch.object(rap, "host_snapshot", return_value={}),
                mock.patch.object(rap, "open_package", side_effect=fake_open),
                mock.patch.object(rap, "_run_cli_checks"),
                mock.patch.object(rap, "run_build_only", return_value=0),
                mock.patch.object(rap.subprocess, "run", side_effect=fake_run),
            ):
                with self.assertRaises(subprocess.CalledProcessError):
                    rap.run_platform_acceptance(
                        version="0.0.82",
                        assets_dir=assets,
                        derived_data=root / "derived",
                        engine_cache_dir=root / "cache",
                        diagnostics_dir=diag,
                    )

            saved_log = diag / "engines-real-lightweight/run-failed-1/xcodebuild.log"
            saved_xcresult = diag / "engines-real-lightweight/run-failed-1/Results.xcresult/Info.plist"
            self.assertTrue(saved_log.is_file(), f"missing preserved log under {diag}")
            self.assertIn("mlx-lm timed out", saved_log.read_text(encoding="utf-8"))
            self.assertTrue(saved_xcresult.is_file(), f"missing preserved xcresult under {diag}")


if __name__ == "__main__":
    unittest.main()
