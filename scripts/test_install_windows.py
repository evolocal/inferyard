"""Windows PowerShell execution tests for scripts/install.ps1."""

from __future__ import annotations

import hashlib
import os
import shutil
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path

_SCRIPTS_DIR = Path(__file__).resolve().parent
if str(_SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(_SCRIPTS_DIR))

from test_install import INSTALL_PS1, _FixtureServer


def _available_powershells() -> list[str]:
    shells: list[str] = []
    seen: set[str] = set()
    for name in ("pwsh", "powershell"):
        found = shutil.which(name)
        if found:
            norm = os.path.normcase(os.path.realpath(found))
            if norm not in seen:
                seen.add(norm)
                shells.append(found)
    if not shells:
        raise unittest.SkipTest("Neither pwsh nor powershell.exe is available")
    return shells


def _powershell_exe() -> str:
    return _available_powershells()[0]


def _clean_ps_env(env_overrides: dict[str, str] | None = None) -> dict[str, str]:
    env = dict(os.environ)
    for key in (
        "INFERYARD_VERSION",
        "INFERYARD_INSTALL_DIR",
        "INFERYARD_REPO",
        "INFERYARD_DOWNLOAD_BASE",
        "INFERYARD_STUDIO_CLI",
        "INFERYARD_IGNORE_SYSTEM_STUDIO",
        "INFERYARD_SKIP_USER_PATH_MUTATION",
        "HTTP_PROXY",
        "HTTPS_PROXY",
    ):
        env.pop(key, None)
    env["INFERYARD_IGNORE_SYSTEM_STUDIO"] = "1"
    if env_overrides:
        env.update(env_overrides)
    return env


def _run_install_ps1(
    args: list[str],
    *,
    env_overrides: dict[str, str] | None = None,
    shell_exe: str | None = None,
) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        [shell_exe or _powershell_exe(), "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", str(INSTALL_PS1), *args],
        env=_clean_ps_env(env_overrides),
        text=True,
        capture_output=True,
        timeout=60,
        check=False,
    )


class TestInstallPs1Contract(unittest.TestCase):
    def test_studio_conflict_options_and_detection_paths_present(self) -> None:
        text = INSTALL_PS1.read_text(encoding="utf-8")
        for token in (
            "[switch]$LinkStudio",
            "[switch]$ForceStandalone",
            "[string]$StudioCli",
            "INFERYARD_STUDIO_CLI",
            "INFERYARD_IGNORE_SYSTEM_STUDIO",
            "InferYard Studio",
            r"bin\inferyard.exe",
            "GetEnvironmentVariable('Path', 'User')",
            "SetEnvironmentVariable('Path'",
        ):
            self.assertIn(token, text, msg=f"install.ps1 missing expected token: {token}")


@unittest.skipUnless(sys.platform == "win32", "Windows PowerShell installer tests run on Windows")
class TestInstallPs1WindowsExecution(unittest.TestCase):
    def test_fresh_install_and_atomic_upgrade_with_hyphenated_repo(self) -> None:
        v1, v2 = "0.0.48", "0.0.49"
        asset1 = f"inferyard-v{v1}-windows-amd64.exe"
        asset2 = f"inferyard-v{v2}-windows-amd64.exe"
        payload1 = b"MZ-inferyard-v0.0.48"
        payload2 = b"MZ-inferyard-v0.0.49-upgraded"
        sums1 = f"{hashlib.sha256(payload1).hexdigest()}  {asset1}\r\n".encode()
        sums2 = f"{hashlib.sha256(payload2).hexdigest()}  {asset2}\r\n".encode()

        for shell_exe in _available_powershells():
            with self.subTest(shell=Path(shell_exe).name), tempfile.TemporaryDirectory() as tmp:
                bin_dir = Path(tmp) / "bin"
                with _FixtureServer({f"/{asset1}": payload1, "/SHA256SUMS": sums1}) as srv1:
                    res1 = _run_install_ps1(
                        [
                            "-Version", v1,
                            "-Repo", "example-org/infer-yard",
                            "-InstallDir", str(bin_dir),
                            "-DownloadBase", srv1.base_url,
                        ],
                        shell_exe=shell_exe,
                    )
                    self.assertEqual(res1.returncode, 0, msg=f"stderr={res1.stderr}\nstdout={res1.stdout}")
                    target = bin_dir / "inferyard.exe"
                    self.assertEqual(target.read_bytes(), payload1)
                    self.assertEqual([p.name for p in bin_dir.iterdir()], ["inferyard.exe"])

                with _FixtureServer({f"/{asset2}": payload2, "/SHA256SUMS": sums2}) as srv2:
                    res2 = _run_install_ps1(
                        [
                            "-Version", v2,
                            "-Repo", "example-org/infer-yard",
                            "-InstallDir", str(bin_dir),
                            "-DownloadBase", srv2.base_url,
                        ],
                        shell_exe=shell_exe,
                    )
                    self.assertEqual(res2.returncode, 0, msg=f"stderr={res2.stderr}\nstdout={res2.stdout}")
                    self.assertEqual(target.read_bytes(), payload2)
                    self.assertEqual([p.name for p in bin_dir.iterdir()], ["inferyard.exe"])

    def test_checksum_mismatch_preserves_existing_binary(self) -> None:
        version = "0.0.49"
        asset = f"inferyard-v{version}-windows-amd64.exe"
        sums = f"{'a' * 64}  {asset}\n".encode()
        with (
            _FixtureServer({f"/{asset}": b"corrupted", "/SHA256SUMS": sums}) as srv,
            tempfile.TemporaryDirectory() as tmp,
        ):
            bin_dir = Path(tmp) / "bin"
            bin_dir.mkdir(parents=True)
            target = bin_dir / "inferyard.exe"
            target.write_bytes(b"original-good-exe")
            res = _run_install_ps1(
                ["-Version", version, "-InstallDir", str(bin_dir), "-DownloadBase", srv.base_url]
            )
            self.assertNotEqual(res.returncode, 0)
            self.assertEqual(target.read_bytes(), b"original-good-exe")
            self.assertEqual([p.name for p in bin_dir.iterdir()], ["inferyard.exe"])

    def test_locked_target_fails_cleanly_and_preserves_existing_binary(self) -> None:
        version = "0.0.49"
        asset = f"inferyard-v{version}-windows-amd64.exe"
        payload = b"MZ-new-version-should-not-replace-locked"
        sums = f"{hashlib.sha256(payload).hexdigest()}  {asset}\n".encode()

        with (
            _FixtureServer({f"/{asset}": payload, "/SHA256SUMS": sums}) as srv,
            tempfile.TemporaryDirectory() as tmp,
        ):
            bin_dir = Path(tmp) / "bin"
            bin_dir.mkdir(parents=True)
            target = bin_dir / "inferyard.exe"
            target.write_bytes(b"original-running-exe")
            ready_marker = Path(tmp) / "locked.ready"

            locker_script = (
                f"$s = [System.IO.File]::Open('{str(target).replace(chr(39), chr(39) * 2)}', "
                "[System.IO.FileMode]::Open, [System.IO.FileAccess]::ReadWrite, [System.IO.FileShare]::None); "
                f"Set-Content -LiteralPath '{str(ready_marker).replace(chr(39), chr(39) * 2)}' -Value 'locked'; "
                "Start-Sleep -Seconds 30; $s.Close()"
            )
            locker = subprocess.Popen(
                [_powershell_exe(), "-NoProfile", "-Command", locker_script],
                stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL,
            )
            try:
                deadline = time.monotonic() + 15.0
                while not ready_marker.exists() and time.monotonic() < deadline:
                    time.sleep(0.05)
                self.assertTrue(ready_marker.exists(), msg="locker process did not acquire lock in time")

                res = _run_install_ps1(
                    ["-Version", version, "-InstallDir", str(bin_dir), "-DownloadBase", srv.base_url]
                )
                self.assertNotEqual(res.returncode, 0, msg="expected upgrade of locked target to fail")
                self.assertNotIn("the path is empty", res.stderr.lower())
            finally:
                locker.terminate()
                try:
                    locker.wait(timeout=10)
                except subprocess.TimeoutExpired:
                    locker.kill()

            self.assertEqual(target.read_bytes(), b"original-running-exe")
            self.assertEqual([p.name for p in bin_dir.iterdir()], ["inferyard.exe"])

    def test_existing_directory_at_destination_fails(self) -> None:
        version = "0.0.49"
        asset = f"inferyard-v{version}-windows-amd64.exe"
        payload = b"MZ-valid-exe"
        sums = f"{hashlib.sha256(payload).hexdigest()}  {asset}\n".encode()
        with (
            _FixtureServer({f"/{asset}": payload, "/SHA256SUMS": sums}) as srv,
            tempfile.TemporaryDirectory() as tmp,
        ):
            bin_dir = Path(tmp) / "bin"
            blocking_dir = bin_dir / "inferyard.exe"
            blocking_dir.mkdir(parents=True)
            res = _run_install_ps1(
                ["-Version", version, "-InstallDir", str(bin_dir), "-DownloadBase", srv.base_url]
            )
            self.assertNotEqual(res.returncode, 0)
            self.assertTrue(blocking_dir.is_dir())
            self.assertEqual(list(blocking_dir.iterdir()), [])

    def test_relative_install_dir_after_set_location(self) -> None:
        v1, v2 = "0.0.48", "0.0.49"
        asset1 = f"inferyard-v{v1}-windows-amd64.exe"
        asset2 = f"inferyard-v{v2}-windows-amd64.exe"
        payload1 = b"MZ-rel-v0.0.48"
        payload2 = b"MZ-rel-v0.0.49"
        sums1 = f"{hashlib.sha256(payload1).hexdigest()}  {asset1}\n".encode()
        sums2 = f"{hashlib.sha256(payload2).hexdigest()}  {asset2}\n".encode()

        def _ps_quote(value: str) -> str:
            return "'" + value.replace("'", "''") + "'"

        for shell_exe in _available_powershells():
            with self.subTest(shell=Path(shell_exe).name), tempfile.TemporaryDirectory() as tmp:
                workdir = Path(tmp) / "switched-cwd"
                workdir.mkdir(parents=True)
                with (
                    _FixtureServer({f"/{asset1}": payload1, "/SHA256SUMS": sums1}) as srv1,
                    _FixtureServer({f"/{asset2}": payload2, "/SHA256SUMS": sums2}) as srv2,
                ):
                    cmd_str = (
                        f"$ErrorActionPreference = 'Stop'; "
                        f"Set-Location -LiteralPath {_ps_quote(str(workdir))}; "
                        f"& {_ps_quote(str(INSTALL_PS1))} -Version {v1} -InstallDir '.\\bin' -DownloadBase {_ps_quote(srv1.base_url)}; "
                        f"& {_ps_quote(str(INSTALL_PS1))} -Version {v2} -InstallDir '.\\bin' -DownloadBase {_ps_quote(srv2.base_url)}"
                    )
                    res = subprocess.run(
                        [shell_exe, "-NoProfile", "-ExecutionPolicy", "Bypass", "-Command", cmd_str],
                        env=_clean_ps_env(),
                        text=True,
                        capture_output=True,
                        timeout=60,
                        check=False,
                    )
                    self.assertEqual(res.returncode, 0, msg=f"stderr={res.stderr}\nstdout={res.stdout}")
                    target = workdir / "bin" / "inferyard.exe"
                    self.assertTrue(target.is_file())
                    self.assertEqual(target.read_bytes(), payload2)
                    self.assertEqual([p.name for p in (workdir / "bin").iterdir()], ["inferyard.exe"])

    def test_studio_detected_refuses_duplicate_standalone_without_network(self) -> None:
        with _FixtureServer({}) as srv, tempfile.TemporaryDirectory() as tmp:
            studio_bin = Path(tmp) / "Programs" / "InferYard Studio" / "bin"
            studio_bin.mkdir(parents=True)
            studio_cli = studio_bin / "inferyard.exe"
            studio_cli.write_bytes(b"MZ-studio-cli")

            install_dir = Path(tmp) / "standalone" / "bin"
            res = _run_install_ps1(
                ["-Version", "0.0.60", "-InstallDir", str(install_dir), "-DownloadBase", srv.base_url],
                env_overrides={"INFERYARD_STUDIO_CLI": str(studio_cli)},
            )
            self.assertNotEqual(res.returncode, 0)
            combined = res.stdout + "\n" + res.stderr
            self.assertIn("-LinkStudio", combined)
            self.assertIn("-ForceStandalone", combined)
            self.assertFalse((install_dir / "inferyard.exe").exists())
            self.assertEqual(srv.requests, [])

    def test_link_studio_removes_stale_standalone_without_network(self) -> None:
        with _FixtureServer({}) as srv, tempfile.TemporaryDirectory() as tmp:
            studio_bin = Path(tmp) / "Programs" / "InferYard Studio" / "bin"
            studio_bin.mkdir(parents=True)
            studio_cli = studio_bin / "inferyard.exe"
            studio_cli.write_bytes(b"MZ-studio-cli")

            install_dir = Path(tmp) / "standalone" / "bin"
            install_dir.mkdir(parents=True)
            stale_cli = install_dir / "inferyard.exe"
            stale_cli.write_bytes(b"MZ-stale-standalone")

            res = _run_install_ps1(
                [
                    "-InstallDir", str(install_dir),
                    "-DownloadBase", srv.base_url,
                    "-LinkStudio",
                    "-StudioCli", str(studio_cli),
                ],
                env_overrides={"INFERYARD_SKIP_USER_PATH_MUTATION": "1"},
            )
            self.assertEqual(res.returncode, 0, msg=f"stderr={res.stderr}\nstdout={res.stdout}")
            self.assertFalse(stale_cli.exists())
            self.assertTrue(studio_cli.is_file())
            self.assertEqual(studio_cli.read_bytes(), b"MZ-studio-cli")
            self.assertEqual(srv.requests, [])

    def test_force_standalone_overrides_detected_studio(self) -> None:
        version = "0.0.60"
        asset = f"inferyard-v{version}-windows-amd64.exe"
        payload = b"MZ-forced-standalone"
        sums = f"{hashlib.sha256(payload).hexdigest()}  {asset}\n".encode()

        with (
            _FixtureServer({f"/{asset}": payload, "/SHA256SUMS": sums}) as srv,
            tempfile.TemporaryDirectory() as tmp,
        ):
            studio_cli = Path(tmp) / "Studio" / "bin" / "inferyard.exe"
            studio_cli.parent.mkdir(parents=True)
            studio_cli.write_bytes(b"MZ-studio")
            install_dir = Path(tmp) / "bin"

            res = _run_install_ps1(
                [
                    "-Version", version,
                    "-InstallDir", str(install_dir),
                    "-DownloadBase", srv.base_url,
                    "-ForceStandalone",
                ],
                env_overrides={"INFERYARD_STUDIO_CLI": str(studio_cli)},
            )
            self.assertEqual(res.returncode, 0, msg=f"stderr={res.stderr}\nstdout={res.stdout}")
            self.assertEqual((install_dir / "inferyard.exe").read_bytes(), payload)

    def test_mutually_exclusive_link_and_force_rejected(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            res = _run_install_ps1(["-InstallDir", tmp, "-LinkStudio", "-ForceStandalone"])
            self.assertNotEqual(res.returncode, 0)
            self.assertIn("mutually exclusive", (res.stdout + res.stderr).lower())


if __name__ == "__main__":
    unittest.main()
