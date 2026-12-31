"""Contract tests for bundling inferyardd into Studio desktop distributions."""

import os
import stat
import subprocess
import tarfile
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import release_common as common
from package import package, package_target
from test_package import OTHER_SHA, SHA, SingleTargetPackageTests, fake_catalog_bundle_command, fake_run


class DaemonPackageTests(unittest.TestCase):
    def setUp(self) -> None:
        self.helper = SingleTargetPackageTests()

    def test_all_targets_bundle_daemon_receipt_and_installer_entries(self) -> None:
        version = common.studio_version()
        with tempfile.TemporaryDirectory() as directory:
            _, out, receipt = self.helper.make_build(directory, "darwin-arm64")
            name = common.distribution_name(version, "darwin-arm64")
            daemon_rel = f"{name}/InferYard Studio.app/Contents/MacOS/inferyardd"
            daemon_path = out / daemon_rel
            self.assertTrue(daemon_path.is_file())
            if os.name == "posix":
                self.assertEqual(stat.S_IMODE(daemon_path.stat().st_mode), 0o755)
            self.assertEqual(receipt["daemon_binary"]["path"], daemon_rel)
            self.assertEqual(receipt["daemon_binary"]["sha256"], common.sha(daemon_path.read_bytes()))

        with tempfile.TemporaryDirectory(dir=Path.cwd()) as directory:
            root = Path(directory) / "src"
            binary, _ = self.helper.seed_target_binaries(root, "windows-amd64")
            out = Path(directory).relative_to(Path.cwd()) / "out"
            scripts: list[str] = []
            _, receipt = self.helper.run_installer_package("windows-amd64", root, binary, out, scripts)
            name = common.distribution_name(version, "windows-amd64")
            daemon_file = out / name / "bin" / "inferyardd.exe"
            self.assertTrue(daemon_file.is_file())
            self.assertEqual(receipt["daemon_binary"]["path"], f"{name}/bin/inferyardd.exe")
            self.assertEqual(receipt["daemon_binary"]["sha256"], common.sha(daemon_file.read_bytes()))
            daemon_inno = str(daemon_file.resolve()).replace("/", "\\")
            self.assertIn(f'Source: "{daemon_inno}"; DestDir: "{{app}}\\bin"; Flags: ignoreversion', scripts[0])

        with tempfile.TemporaryDirectory() as directory:
            _, out, receipt = self.helper.make_build(directory, "linux-amd64")
            name = common.distribution_name(version, "linux-amd64")
            daemon_path = out / name / "inferyardd"
            self.assertTrue(daemon_path.is_file())
            self.assertEqual(receipt["daemon_binary"]["path"], f"{name}/inferyardd")
            self.assertEqual(receipt["daemon_binary"]["sha256"], common.sha(daemon_path.read_bytes()))
            archive = out / common.archive_name(version, "linux-amd64")
            with tarfile.open(archive, "r:gz") as bundle:
                member = bundle.getmember(f"{name}/inferyardd")
                if os.name == "posix":
                    self.assertEqual(member.mode & 0o777, 0o755)

    def test_daemon_binary_override_validation_and_dev_package(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory) / "src"
            binary, _ = self.helper.seed_target_binaries(root, "linux-amd64", include_daemon=False)
            out = Path(directory) / "out"
            out.mkdir(parents=True)
            standalone_daemon = out / f"inferyardd-v{common.studio_version()}-linux-amd64"
            standalone_daemon.write_bytes(b"standalone-daemon-payload")
            handle_go = self.helper.make_go_version_runner("linux-amd64", binary)

            def run(command: list[str], **_: str | int | bool | Path | dict[str, str]) -> subprocess.CompletedProcess[str]:
                return handle_go(command)

            with patch("package.subprocess.run", side_effect=run):
                receipt = package_target("linux-amd64", SHA, out, root=root, daemon_binary=standalone_daemon)
            self.assertTrue(standalone_daemon.is_file())
            self.assertEqual(receipt["daemon_binary"]["sha256"], common.sha(b"standalone-daemon-payload"))

            with patch("package.subprocess.run", side_effect=run), self.assertRaises(ValueError):
                package_target("linux-amd64", SHA, Path(directory) / "missing-out", root=root)

            for idx, bad_info in enumerate((dict(modified="true"), dict(revision=OTHER_SHA), dict(goos="darwin", goarch="arm64"))):
                with self.subTest(bad_info=bad_info):
                    self._assert_rejected_daemon(directory, idx, bad_info)

        with tempfile.TemporaryDirectory() as directory:
            dev_root = Path(directory) / "dev"
            for target in common.TARGETS:
                self.helper.seed_target_binaries(dev_root, target)
            dev_run = lambda command, **_: fake_catalog_bundle_command(command) or fake_run(tags="release,mygo_noinspector")
            with patch("package.subprocess.run", side_effect=dev_run):
                package(dev_root)
            version = common.studio_version()
            for target in common.TARGETS:
                self.assertTrue((dev_root / "dist" / common.distribution_name(version, target) / common.packaged_daemon_relpath(target)).is_file())

    def _assert_rejected_daemon(self, directory: str, idx: int, bad_info: dict[str, str]) -> None:
        bad_root = Path(directory) / f"bad-{idx}"
        b_studio, _ = self.helper.seed_target_binaries(bad_root, "linux-amd64")
        b_daemon = bad_root / "build" / "linux-amd64" / common.daemon_executable_name("linux-amd64")
        bad_go = self.helper.make_go_version_runner("linux-amd64", b_studio)
        bad_res = fake_run(**({"tags": "", "goos": "linux", "goarch": "amd64"} | bad_info))

        def bad_run(command: list[str], **_: str | int | bool | Path | dict[str, str]) -> subprocess.CompletedProcess[str]:
            if command[0] == "go" and Path(command[-1]) == b_daemon:
                return bad_res
            return bad_go(command)

        bad_out = Path(directory) / f"bad-out-{idx}"
        with patch("package.subprocess.run", side_effect=bad_run), self.assertRaises(ValueError):
            package_target("linux-amd64", SHA, bad_out, root=bad_root)
        self.assertFalse(bad_out.exists())


if __name__ == "__main__":
    unittest.main()
