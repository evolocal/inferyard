"""Wave 2 contract and execution tests for scripts/install.ps1 (P0-4)."""

from __future__ import annotations

import hashlib
import os
import sys
import tempfile
import unittest
from pathlib import Path

_SCRIPTS_DIR = Path(__file__).resolve().parent
if str(_SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(_SCRIPTS_DIR))

from test_install import INSTALL_PS1, _FixtureServer
from test_install_windows import _run_ps1


def _sha256(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


class TestInstallPs1Wave2Contract(unittest.TestCase):
    def test_env_vars_for_link_studio_and_force_standalone_supported_and_documented(self) -> None:
        text = INSTALL_PS1.read_text(encoding="utf-8")
        for token in (
            "INFERYARD_LINK_STUDIO",
            "INFERYARD_FORCE_STANDALONE",
            "$env:INFERYARD_LINK_STUDIO",
            "$env:INFERYARD_FORCE_STANDALONE",
        ):
            self.assertIn(token, text, msg=f"install.ps1 missing env var support: {token}")

        help_start = text.index("if ($Help)")
        help_end = text.index("return", help_start)
        help_block = text[help_start:help_end]
        self.assertIn("INFERYARD_LINK_STUDIO", help_block)
        self.assertIn("INFERYARD_FORCE_STANDALONE", help_block)

    def test_studio_conflict_message_provides_copyable_irm_commands(self) -> None:
        text = INSTALL_PS1.read_text(encoding="utf-8")
        conflict_start = text.index("if ($DetectedStudioCli)")
        conflict_end = text.index("function Open-SafeHttpResponse", conflict_start)
        conflict_block = text[conflict_start:conflict_end]

        for token in (
            "& ([scriptblock]::Create((irm https://updates.evolocal.ai/install.ps1))) -LinkStudio",
            "& ([scriptblock]::Create((irm https://updates.evolocal.ai/install.ps1))) -ForceStandalone",
            "INFERYARD_LINK_STUDIO",
            "INFERYARD_FORCE_STANDALONE",
            "Settings -> Desktop & Background -> Command-Line Tool",
        ):
            self.assertIn(token, conflict_block, msg=f"conflict hint missing copyable command: {token}")

    def test_standalone_install_persists_user_path_with_guards(self) -> None:
        text = INSTALL_PS1.read_text(encoding="utf-8")
        marker = "Installed inferyard v$Ver to $TargetBin"
        standalone_tail = text[text.index(marker) :]

        for token in (
            "[System.Environment]::GetEnvironmentVariable('Path', 'User')",
            "[System.StringComparison]::OrdinalIgnoreCase",
            "$env:INFERYARD_SKIP_USER_PATH_MUTATION -eq '1'",
            "[System.Environment]::SetEnvironmentVariable('Path',",
            "try {",
            "catch {",
            "$env:PATH",
        ):
            self.assertIn(token, standalone_tail, msg=f"standalone User PATH block missing: {token}")


@unittest.skipUnless(sys.platform == "win32", "Windows PowerShell installer tests run on Windows")
class TestInstallPs1Wave2WindowsExecution(unittest.TestCase):
    def test_env_var_activation_and_mutual_exclusion(self) -> None:
        ver, asset, payload = "0.0.81", "inferyard-v0.0.81-windows-amd64.exe", b"MZ-env-standalone"
        sums = f"{_sha256(payload)}  {asset}\n".encode()
        with _FixtureServer({f"/{asset}": payload, "/SHA256SUMS": sums}) as srv, tempfile.TemporaryDirectory() as tmp:
            root, lad = Path(tmp), Path(tmp) / "lad"
            studio_bin = root / "Studio/bin"
            studio_bin.mkdir(parents=True)
            studio_cli = studio_bin / "inferyard.exe"
            studio_cli.write_bytes(b"MZ-studio")

            r_both = _run_ps1(
                ["-InstallDir", str(root / "b0")],
                env_overrides={
                    "INFERYARD_LINK_STUDIO": "1",
                    "INFERYARD_FORCE_STANDALONE": "true",
                    "INFERYARD_STUDIO_CLI": str(studio_cli),
                },
                local_app_data=lad,
            )
            self.assertNotEqual(r_both.returncode, 0)

            r_link = _run_ps1(
                ["-InstallDir", str(root / "b1")],
                env_overrides={
                    "INFERYARD_LINK_STUDIO": "1",
                    "INFERYARD_STUDIO_CLI": str(studio_cli),
                    "INFERYARD_SKIP_USER_PATH_MUTATION": "1",
                },
                local_app_data=lad,
            )
            self.assertEqual(r_link.returncode, 0, msg=r_link.stderr)
            self.assertIn("Linked InferYard Studio CLI", r_link.stdout)

            out_dir = root / "b2"
            r_force = _run_ps1(
                ["-Version", ver, "-InstallDir", str(out_dir), "-DownloadBase", srv.base_url],
                env_overrides={
                    "INFERYARD_FORCE_STANDALONE": "true",
                    "INFERYARD_STUDIO_CLI": str(studio_cli),
                    "INFERYARD_SKIP_USER_PATH_MUTATION": "1",
                },
                local_app_data=lad,
            )
            self.assertEqual(r_force.returncode, 0, msg=r_force.stderr)
            self.assertEqual((out_dir / "inferyard.exe").read_bytes(), payload)
            self.assertIn("SetEnvironmentVariable('Path'", r_force.stdout)


if __name__ == "__main__":
    unittest.main()
