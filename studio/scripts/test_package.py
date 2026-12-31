import fnmatch
import json
import os
import plistlib
import stat
import subprocess
import sys
import tarfile
import tempfile
import unittest
from collections.abc import Callable
from pathlib import Path
from unittest.mock import patch

import release_common as common
import windows_installer
from package import package, package_target

SHA = "a" * 40
OTHER_SHA = "b" * 40


def fake_catalog_bundle_command(command: list[str]) -> subprocess.CompletedProcess[str] | None:
    if len(command) >= 5 and command[:5] == ["go", "run", "./cmd/inferyard", "catalog", "build-bundle"]:
        repo_sec = json.loads((Path(__file__).resolve().parents[2] / "models" / "security-policy.json").read_text(encoding="utf-8"))
        Path(command[command.index("--out") + 1]).write_text(json.dumps({"catalog": {"models": []}, "evidence": {}, "security": repo_sec}), encoding="utf-8")
        return subprocess.CompletedProcess(command, 0, stdout="")
    return None


def fake_run(
    tags: str = "release,mygo_noinspector",
    revision: str = SHA,
    modified: str = "false",
    goos: str = "darwin",
    goarch: str = "arm64",
) -> subprocess.CompletedProcess[str]:
    settings = ", ".join(
        f'{{"Key": "{key}", "Value": "{value}"}}'
        for key, value in [
            ("-tags", tags),
            ("GOOS", goos),
            ("GOARCH", goarch),
            ("vcs.revision", revision),
            ("vcs.modified", modified),
            ("vcs.time", "2026-11-16T00:00:00Z"),
        ]
    )
    stdout = f'{{"GoVersion": "go1.27.3", "Settings": [{settings}]}}'
    return subprocess.CompletedProcess([], 0, stdout=stdout)


class SingleTargetPackageTests(unittest.TestCase):
    def seed_target_binaries(
        self, root: Path, target: str, *, include_cli: bool = True, include_daemon: bool = True
    ) -> tuple[Path, Path]:
        binary = root / "build" / target / common.executable_name(target)
        binary.parent.mkdir(parents=True, exist_ok=True)
        binary.write_bytes(f"release-binary-{target}".encode())
        cli_binary = root / "build" / target / common.cli_executable_name(target)
        if include_cli:
            cli_binary.write_bytes(f"cli-binary-{target}".encode())
        if include_daemon:
            (root / "build" / target / common.daemon_executable_name(target)).write_bytes(f"daemon-binary-{target}".encode())
        return binary, cli_binary

    def fake_packaging_run(
        self, command: list[str], target: str, out: Path
    ) -> subprocess.CompletedProcess[str]:
        if command[0] == "hdiutil":
            staging = Path(command[command.index("-srcfolder") + 1])
            self.assertEqual(
                sorted(p.name for p in staging.iterdir()),
                ["Applications", "InferYard Studio.app"],
            )
            self.assertTrue((staging / "Applications").is_symlink())
            self.assertEqual((staging / "Applications").readlink(), Path("/Applications"))
            for rel in ("inferyard-studio", "inferyard", "inferyardd"):
                self.assertTrue((staging / f"InferYard Studio.app/Contents/MacOS/{rel}").is_file())
            self.assertTrue(
                (staging / "InferYard Studio.app/Contents/Resources/AppIcon.icns").is_file()
            )
            self.assertTrue(
                (staging / "InferYard Studio.app/Contents/Resources/LICENSE").is_file()
            )
            self.assertTrue(
                (staging / "InferYard Studio.app/Contents/Resources/THIRD_PARTY_NOTICES.txt").is_file()
            )
            Path(command[-1]).write_bytes(b"test-dmg")
        elif command[0].endswith("ISCC.exe"):
            archive = out / common.archive_name(common.studio_version(), target)
            archive.write_bytes(b"test-installer")
        goos, goarch = common.GOOS_GOARCH[target]
        return fake_run(goos=goos, goarch=goarch)

    def make_go_version_runner(
        self,
        target: str,
        studio_binary: Path,
        studio_info: dict[str, str] | None = None,
        cli_info: dict[str, str] | None = None,
    ) -> Callable[[list[str]], subprocess.CompletedProcess[str]]:
        goos, goarch = common.GOOS_GOARCH[target]
        studio_run = fake_run(goos=goos, goarch=goarch, **(studio_info or {}))
        cli_defaults = {"tags": "", "goos": goos, "goarch": goarch}
        cli_defaults.update(cli_info or {})
        cli_run = fake_run(**cli_defaults)

        def handle_go(command: list[str]) -> subprocess.CompletedProcess[str]:
            if (cat_res := fake_catalog_bundle_command(command)) is not None:
                return cat_res
            if Path(command[-1]) == studio_binary:
                return studio_run
            return cli_run

        return handle_go

    def make_build(
        self,
        directory: str,
        target: str,
        *,
        studio_info: dict[str, str] | None = None,
        cli_info: dict[str, str] | None = None,
    ) -> tuple[Path, Path, dict[str, common.JsonData]]:
        root = Path(directory) / "src"
        binary, _ = self.seed_target_binaries(root, target)
        out = Path(directory) / "out"
        handle_go = self.make_go_version_runner(target, binary, studio_info, cli_info)

        def run(
            command: list[str], **_: str | int | bool | Path | dict[str, str]
        ) -> subprocess.CompletedProcess[str]:
            if command[0] == "go":
                return handle_go(command)
            return self.fake_packaging_run(command, target, out)

        with patch("package.subprocess.run", side_effect=run):
            return root, out, package_target(target, SHA, out, root=root)

    def assert_rejected_build(
        self,
        *,
        studio_info: dict[str, str] | None = None,
        cli_info: dict[str, str] | None = None,
        include_cli: bool = True,
    ) -> None:
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory) / "src"
            binary, _ = self.seed_target_binaries(root, "linux-amd64", include_cli=include_cli)
            out = Path(directory) / "out"
            handle_go = self.make_go_version_runner("linux-amd64", binary, studio_info, cli_info)

            def run(
                command: list[str], **_: str | int | bool | Path | dict[str, str]
            ) -> subprocess.CompletedProcess[str]:
                return handle_go(command)

            with patch("package.subprocess.run", side_effect=run):
                with self.assertRaises(ValueError):
                    package_target("linux-amd64", SHA, out, root=root)
            self.assertFalse(out.exists())

    def test_darwin_package_receipt_and_archive(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            _, out, receipt = self.make_build(directory, "darwin-arm64")
            version = common.studio_version()
            name = common.distribution_name(version, "darwin-arm64")
            dist = out / name
            self.assertEqual(
                sorted(p.name for p in dist.iterdir()),
                ["InferYard Studio.app"],
            )
            cli_path = dist / "InferYard Studio.app/Contents/MacOS/inferyard"
            self.assertTrue(cli_path.is_file())
            if os.name == "posix":
                self.assertEqual(stat.S_IMODE(cli_path.stat().st_mode), 0o755)
            self.assertTrue(
                (dist / "InferYard Studio.app/Contents/Resources/AppIcon.icns").is_file()
            )
            self.assertTrue(
                (dist / "InferYard Studio.app/Contents/Resources/LICENSE").is_file()
            )
            notices = (
                dist / "InferYard Studio.app/Contents/Resources/THIRD_PARTY_NOTICES.txt"
            ).read_text(encoding="utf-8")
            self.assertIn("Dots Engine", notices)
            self.assertIn("Kubai Icons", notices)
            self.assertIn("Copyright (c) 2026 Kubai087", notices)
            bundle_doc = json.loads(
                (dist / "InferYard Studio.app/Contents/Resources/catalog.bundle.json").read_text(encoding="utf-8")
            )
            repo_security = json.loads(
                (Path(__file__).resolve().parents[2] / "models" / "security-policy.json").read_text(encoding="utf-8")
            )
            self.assertEqual(bundle_doc.get("security"), repo_security)
            self.assertEqual(bundle_doc["security"]["definition"], "model-security-policy.v1")
            plist = plistlib.loads(
                (dist / "InferYard Studio.app/Contents/Info.plist").read_bytes()
            )
            self.assertEqual(plist["NSPrincipalClass"], "NSApplication")
            self.assertEqual(plist["CFBundleIconFile"], "AppIcon")
            archive = out / common.archive_name(version, "darwin-arm64")
            self.assertEqual(archive.name, f"inferyard-studio-v{version}-darwin-arm64.dmg")
            self.assertEqual(receipt["kind"], "studio-package.v1")
            self.assertEqual(receipt["version"], version)
            self.assertEqual(receipt["source_commit"], SHA)
            self.assertIs(receipt["source_dirty"], False)
            self.assertEqual(receipt["target"], "darwin-arm64")
            archive_raw = archive.read_bytes()
            self.assertEqual(receipt["archive"]["path"], archive.name)
            self.assertEqual(receipt["archive"]["bytes"], len(archive_raw))
            self.assertEqual(receipt["archive"]["sha256"], common.sha(archive_raw))
            binary_rel = f"{name}/InferYard Studio.app/Contents/MacOS/inferyard-studio"
            binary_raw = (out / binary_rel).read_bytes()
            self.assertEqual(receipt["binary"]["path"], binary_rel)
            self.assertEqual(receipt["binary"]["bytes"], len(binary_raw))
            self.assertEqual(receipt["binary"]["sha256"], common.sha(binary_raw))
            cli_rel = f"{name}/InferYard Studio.app/Contents/MacOS/inferyard"
            cli_raw = (out / cli_rel).read_bytes()
            self.assertEqual(receipt["cli_binary"]["path"], cli_rel)
            self.assertEqual(receipt["cli_binary"]["bytes"], len(cli_raw))
            self.assertEqual(receipt["cli_binary"]["sha256"], common.sha(cli_raw))
            self.assertEqual(receipt["build_info"]["vcs_revision"], SHA)
            self.assertEqual(receipt["build_info"]["vcs_modified"], False)
            self.assertIn("release", receipt["build_info"]["tags"])
            self.assertIn("mygo_noinspector", receipt["build_info"]["tags"])

    def run_installer_package(
        self, target: str, root: Path, binary: Path, out: Path, scripts: list[str]
    ) -> tuple[list[list[str]], dict[str, common.JsonData]]:
        commands = []
        handle_go = self.make_go_version_runner(target, binary)

        def run(
            command: list[str], **_: str | int | bool | Path | dict[str, str]
        ) -> subprocess.CompletedProcess[str]:
            commands.append(command)
            if command[0] == "go":
                return handle_go(command)
            if command[-1].endswith(".iss"):
                scripts.append(Path(command[-1]).read_text(encoding="utf-8-sig"))
            return self.fake_packaging_run(command, target, out)

        with patch("package.subprocess.run", side_effect=run):
            receipt = package_target(target, SHA, out, root=root)
        return commands, receipt

    def test_windows_uses_inno_setup_with_user_install(self) -> None:
        with tempfile.TemporaryDirectory(dir=Path.cwd()) as directory:
            root = Path(directory) / "src"
            binary, _ = self.seed_target_binaries(root, "windows-amd64")
            out = Path(directory).relative_to(Path.cwd()) / "out"
            scripts: list[str] = []
            commands, receipt = self.run_installer_package("windows-amd64", root, binary, out, scripts)
            self.assertTrue(any(command[0].endswith("ISCC.exe") for command in commands))
            version = common.studio_version()
            name = common.distribution_name(version, "windows-amd64")
            archive = out / common.archive_name(version, "windows-amd64")
            self.assertEqual(archive.suffix, ".exe")
            script = scripts[0]
            self.assertIn(f"AppVersion={version}", script)
            self.assertIn("AppPublisher=EvoLocal Lab", script)
            self.assertIn("VersionInfoCompany=EvoLocal Lab", script)
            self.assertNotIn("Xudong Guo", script)
            self.assertIn("PrivilegesRequired=lowest", script)
            self.assertIn("ChangesEnvironment=yes", script)
            self.assertIn("UninstallDisplayName=", script)
            self.assertIn("{autopf}", script)
            self.assertIn('[Tasks]\nName: "addtopath";', script)
            output_dir = str(out.resolve()).replace("/", "\\")
            distribution = out / name
            cli_file = distribution / "bin" / "inferyard.exe"
            self.assertTrue(cli_file.is_file())
            self.assertEqual(receipt["cli_binary"]["path"], f"{name}/bin/inferyard.exe")
            self.assertEqual(receipt["cli_binary"]["sha256"], common.sha(cli_file.read_bytes()))
            cli_inno_path = str(cli_file.resolve()).replace("/", "\\")
            self.assertIn(f'Source: "{cli_inno_path}"; DestDir: "{{app}}\\bin"; Flags: ignoreversion', script)
            for snippet in (
                "[Code]",
                "CurStepChanged(CurStep: TSetupStep)",
                "ssPostInstall",
                "WizardIsTaskSelected('addtopath')",
                "CurUninstallStepChanged(CurUninstallStep: TUninstallStep)",
                "usPostUninstall",
                "HKEY_CURRENT_USER",
                "RegQueryStringValue",
                "RegWriteExpandStringValue",
            ):
                self.assertIn(snippet, script)
            self.assertTrue((distribution / "icon.ico").is_file())
            win_notices = (distribution / "THIRD_PARTY_NOTICES.txt").read_text(encoding="utf-8")
            self.assertIn("Dots Engine", win_notices)
            self.assertIn("Kubai Icons", win_notices)
            readme = (distribution / "README.txt").read_text(encoding="utf-8")
            self.assertIn("built-in benchmark core", readme)
            self.assertIn("inferyard CLI", readme)
            self.assertIn("Workspace Directory", readme)
            self.assertNotIn("uv, inferyard CLI", readme)
            self.assertNotIn("separately installed inferyard CLI", readme)
            license_path = str((distribution / "LICENSE").resolve()).replace("/", "\\")
            icon_path = str((distribution / "icon.ico").resolve()).replace("/", "\\")
            self.assertIn(f"OutputDir={output_dir}", script)
            self.assertIn(f"LicenseFile={license_path}", script)
            self.assertIn(f"SetupIconFile={icon_path}", script)
            self.assertIn("UninstallDisplayIcon={app}\\icon.ico", script)
            self.assertIn('IconFilename: "{app}\\icon.ico"', script)
            with patch.dict(os.environ, {"INNO_SETUP_COMPILER": r"D:\Tools\ISCC.exe"}, clear=False):
                self.assertEqual(windows_installer.resolve_inno_compiler(), r"D:\Tools\ISCC.exe")
            with (
                patch.dict(os.environ, {"INNO_SETUP_COMPILER": ""}, clear=False),
                patch("windows_installer.shutil.which", return_value=r"C:\Tools\ISCC.exe"),
            ):
                self.assertEqual(windows_installer.resolve_inno_compiler(), r"C:\Tools\ISCC.exe")
            with (
                patch.dict(os.environ, {"INNO_SETUP_COMPILER": ""}, clear=False),
                patch("windows_installer.shutil.which", return_value=None),
            ):
                self.assertEqual(
                    windows_installer.resolve_inno_compiler(),
                    windows_installer.DEFAULT_INNO_COMPILER,
                )

    def test_linux_package_includes_icon_png(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            _, out, receipt = self.make_build(directory, "linux-amd64")
            version = common.studio_version()
            name = common.distribution_name(version, "linux-amd64")
            cli_path = out / name / "inferyard"
            self.assertTrue(cli_path.is_file())
            if os.name == "posix":
                self.assertEqual(stat.S_IMODE(cli_path.stat().st_mode), 0o755)
            self.assertEqual(receipt["cli_binary"]["path"], f"{name}/inferyard")
            self.assertEqual(receipt["cli_binary"]["sha256"], common.sha(cli_path.read_bytes()))
            archive = out / common.archive_name(version, "linux-amd64")
            with tarfile.open(archive, "r:gz") as bundle:
                cli_member = bundle.getmember(f"{name}/inferyard")
                if os.name == "posix":
                    self.assertEqual(cli_member.mode & 0o777, 0o755)
            self.assertTrue((out / name / "icon.png").is_file())
            linux_notices = (out / name / "THIRD_PARTY_NOTICES.txt").read_text(encoding="utf-8")
            self.assertIn("Dots Engine", linux_notices)
            self.assertIn("Kubai Icons", linux_notices)
            readme = (out / name / "README.txt").read_text(encoding="utf-8")
            self.assertIn("built-in benchmark core", readme)
            self.assertIn("inferyard CLI", readme)
            self.assertIn("Workspace Directory", readme)
            self.assertIn("Native UI: GTK 4 (Wayland/X11).", readme)
            self.assertNotIn("GTK 3", readme)
            self.assertNotIn("uv, inferyard CLI", readme)

    def test_rejects_non_release_dirty_or_mismatched_build(self) -> None:
        for info in [dict(tags="ui_debug"), dict(tags="release"), dict(modified="true"), dict(revision=OTHER_SHA)]:
            with self.subTest(kind="studio", info=info):
                self.assert_rejected_build(studio_info=info)
        for info in [
            dict(modified="true"),
            dict(revision=OTHER_SHA),
            dict(goos="darwin", goarch="arm64"),
        ]:
            with self.subTest(kind="cli", info=info):
                self.assert_rejected_build(cli_info=info)
        with self.subTest(kind="cli_missing"):
            self.assert_rejected_build(include_cli=False)

    def test_darwin_package_signs_app_before_dmg_and_signs_dmg(self) -> None:
        commands: list[list[str]] = []
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory) / "src"
            binary, _ = self.seed_target_binaries(root, "darwin-arm64")
            out = Path(directory) / "out"
            handle_go = self.make_go_version_runner("darwin-arm64", binary)

            def run(
                command: list[str], **_: str | int | bool | Path | dict[str, str]
            ) -> subprocess.CompletedProcess[str]:
                commands.append(command)
                if command[0] == "go":
                    return handle_go(command)
                if command[0] == "codesign":
                    return subprocess.CompletedProcess(command, 0)
                return self.fake_packaging_run(command, "darwin-arm64", out)

            with patch("package.subprocess.run", side_effect=run):
                package_target(
                    "darwin-arm64",
                    SHA,
                    out,
                    root=root,
                    sign_identity="0123456789ABCDEF0123456789ABCDEF01234567",
                    sign_keychain="/tmp/signing.keychain-db",
                )

        ordered = [cmd[0] for cmd in commands if cmd[0] in ("codesign", "hdiutil")]
        self.assertEqual(ordered, ["codesign", "codesign", "codesign", "hdiutil", "codesign"])
        codesign_cmds = [cmd for cmd in commands if cmd[0] == "codesign"]
        for cmd, suffix in (
            (codesign_cmds[0], "InferYard Studio.app/Contents/MacOS/inferyard"),
            (codesign_cmds[1], "InferYard Studio.app/Contents/MacOS/inferyardd"),
            (codesign_cmds[2], "InferYard Studio.app"),
        ):
            self.assertIn("--options", cmd)
            self.assertIn("runtime", cmd)
            self.assertIn("--timestamp", cmd)
            self.assertIn("--keychain", cmd)
            self.assertTrue(Path(cmd[-1]).as_posix().endswith(suffix), cmd[-1])
        self.assertNotIn("--options", codesign_cmds[3])
        self.assertIn("--timestamp", codesign_cmds[3])
        self.assertTrue(codesign_cmds[3][-1].endswith(".dmg"))

        with tempfile.TemporaryDirectory() as directory:
            with self.assertRaisesRegex(ValueError, "sign_keychain requires sign_identity"):
                package_target(
                    "darwin-arm64",
                    SHA,
                    Path(directory) / "out",
                    root=Path(directory) / "src",
                    sign_keychain="/tmp/signing.keychain-db",
                )

    def test_cli_binary_override_preserves_existing_out_dir_and_dev_package_bundles_cli(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory) / "src"
            binary, _ = self.seed_target_binaries(root, "linux-amd64", include_cli=False)
            out = Path(directory) / "out"
            out.mkdir(parents=True)
            standalone_cli = out / f"inferyard-v{common.studio_version()}-linux-amd64"
            standalone_cli.write_bytes(b"standalone-cli-payload")
            handle_go = self.make_go_version_runner("linux-amd64", binary)

            def run(
                command: list[str], **_: str | int | bool | Path | dict[str, str]
            ) -> subprocess.CompletedProcess[str]:
                return handle_go(command)

            with patch("package.subprocess.run", side_effect=run):
                receipt = package_target(
                    "linux-amd64", SHA, out, root=root, cli_binary=standalone_cli
                )
            self.assertTrue(standalone_cli.is_file())
            self.assertEqual(standalone_cli.read_bytes(), b"standalone-cli-payload")
            name = common.distribution_name(common.studio_version(), "linux-amd64")
            self.assertEqual((out / name / "inferyard").read_bytes(), b"standalone-cli-payload")
            self.assertEqual(
                receipt["cli_binary"]["sha256"], common.sha(b"standalone-cli-payload")
            )

            out_fail = Path(directory) / "out-fail"
            out_fail.mkdir(parents=True)
            keep_cli = out_fail / "inferyard-standalone"
            keep_cli.write_bytes(b"keep-me")
            with (
                patch("package.subprocess.run", side_effect=run),
                patch("package.make_archive", side_effect=RuntimeError("boom")),
                self.assertRaisesRegex(RuntimeError, "boom"),
            ):
                package_target("linux-amd64", SHA, out_fail, root=root, cli_binary=keep_cli)
            self.assertTrue(keep_cli.is_file())
            self.assertFalse((out_fail / name).exists())

        with tempfile.TemporaryDirectory() as directory:
            dev_root = Path(directory) / "dev"
            for target in common.TARGETS:
                self.seed_target_binaries(dev_root, target)
            dev_run = lambda command, **_: fake_catalog_bundle_command(command) or fake_run(tags="release,mygo_noinspector")
            with patch("package.subprocess.run", side_effect=dev_run):
                package(dev_root)
            version = common.studio_version()
            for target in common.TARGETS:
                self.assertTrue((dev_root / "dist" / common.distribution_name(version, target) / common.packaged_cli_relpath(target)).is_file())


_TEST_METHODS = (
    SingleTargetPackageTests.test_darwin_package_receipt_and_archive,
    SingleTargetPackageTests.test_windows_uses_inno_setup_with_user_install,
    SingleTargetPackageTests.test_linux_package_includes_icon_png,
    SingleTargetPackageTests.test_rejects_non_release_dirty_or_mismatched_build,
    SingleTargetPackageTests.test_darwin_package_signs_app_before_dmg_and_signs_dmg,
    SingleTargetPackageTests.test_cli_binary_override_preserves_existing_out_dir_and_dev_package_bundles_cli,
)


def load_tests(
    loader: unittest.TestLoader,
    tests: unittest.TestSuite,
    pattern: str | None,
) -> unittest.TestSuite:
    for method in _TEST_METHODS:
        if pattern is None or fnmatch.fnmatch(method.__name__, pattern):
            tests.addTest(loader.loadTestsFromName(method.__qualname__, sys.modules[__name__]))
    return tests


if __name__ == "__main__":
    unittest.main()
