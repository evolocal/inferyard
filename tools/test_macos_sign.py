"""Unit tests for tools/macos_sign.py and release workflow macOS signing wiring."""

from __future__ import annotations

import base64
import json
import os
import stat
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import macos_sign

SAMPLE_TEAM = "AB12CD34EF"
SAMPLE_KEY_ID = "V2CJN37XG6"
SAMPLE_ISSUER = "11111111-2222-3333-4444-555555555555"
SAMPLE_SHA1 = "0123456789ABCDEF0123456789ABCDEF01234567"
SAMPLE_P12_B64 = base64.b64encode(b"fake-pkcs12-payload").decode("ascii")
SAMPLE_P8_B64 = base64.b64encode(
    b"-----BEGIN PRIVATE KEY-----\nfake-key-body\n-----END PRIVATE KEY-----\n"
).decode("ascii")


def _full_env() -> dict[str, str]:
    return {
        "APPLE_TEAM_ID": SAMPLE_TEAM,
        "APPLE_API_KEY_ID": SAMPLE_KEY_ID,
        "APPLE_API_ISSUER_ID": SAMPLE_ISSUER,
        "MACOS_CERT_P12_BASE64": SAMPLE_P12_B64,
        "MACOS_CERT_P12_PASSWORD": "super-secret-export-password",
        "APPLE_API_KEY_P8_BASE64": SAMPLE_P8_B64,
    }


def _ok(stdout: str = "", stderr: str = "") -> subprocess.CompletedProcess[str]:
    return subprocess.CompletedProcess([], 0, stdout=stdout, stderr=stderr)


def _fail(returncode: int = 1, stdout: str = "", stderr: str = "") -> subprocess.CompletedProcess[str]:
    return subprocess.CompletedProcess([], returncode, stdout=stdout, stderr=stderr)


class MacOSSignTests(unittest.TestCase):
    def test_inspect_signing_env_disabled_partial_and_valid(self) -> None:
        enabled, _ = macos_sign.inspect_signing_env({})
        self.assertFalse(enabled)

        partial = _full_env()
        del partial["MACOS_CERT_P12_PASSWORD"]
        with self.assertRaisesRegex(SystemExit, "missing required secret\\(s\\): MACOS_CERT_P12_PASSWORD"):
            macos_sign.inspect_signing_env(partial)

        enabled, cleaned = macos_sign.inspect_signing_env(_full_env())
        self.assertTrue(enabled)
        self.assertEqual(cleaned["APPLE_TEAM_ID"], SAMPLE_TEAM)

    def test_resolve_developer_id_identity(self) -> None:
        stdout = (
            f'  1) {SAMPLE_SHA1} "Developer ID Application: Example Corp ({SAMPLE_TEAM})"\n'
            '  2) FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFF "Apple Development: Example (OTHER12345)"\n'
            "     2 valid identities found\n"
        )
        sha1, label = macos_sign.resolve_developer_id_identity(stdout, SAMPLE_TEAM)
        self.assertEqual(sha1, SAMPLE_SHA1)
        self.assertIn(SAMPLE_TEAM, label)

        with self.assertRaisesRegex(SystemExit, "matched team ZZZZZZZZZZ"):
            macos_sign.resolve_developer_id_identity(stdout, "ZZZZZZZZZZ")

        dup = stdout + f'  3) AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA "Developer ID Application: Dup ({SAMPLE_TEAM})"\n'
        with self.assertRaisesRegex(SystemExit, "ambiguous"):
            macos_sign.resolve_developer_id_identity(dup, SAMPLE_TEAM)

        with self.assertRaisesRegex(SystemExit, "no valid Developer ID Application"):
            macos_sign.resolve_developer_id_identity("     0 valid identities found\n", SAMPLE_TEAM)

    def test_setup_preserves_existing_keychains_and_deletes_temp_p12(self) -> None:
        commands: list[list[str]] = []

        with tempfile.TemporaryDirectory() as td:
            xcode_dev = Path(td) / "Xcode.app/Contents/Developer"
            g2_cer = (
                Path(td)
                / "Xcode.app/Contents/SharedFrameworks/DVTFoundation.framework/Versions/A/Resources/DeveloperIDCA-G2.cer"
            )
            g2_cer.parent.mkdir(parents=True)
            g2_cer.write_bytes(b"fake-g2-der")

            def fake_runner(
                cmd: list[str], *, capture_output: bool = False, text: bool = False
            ) -> subprocess.CompletedProcess[str]:
                commands.append(cmd)
                if cmd == ["xcode-select", "-p"]:
                    return _ok(stdout=f"{xcode_dev}\n")
                if cmd[:3] == ["security", "list-keychains", "-d"] and "-s" not in cmd:
                    return _ok(stdout='    "/Users/runner/Library/Keychains/login.keychain-db"\n')
                if cmd[:3] == ["security", "find-identity", "-v"]:
                    return _ok(
                        stdout=f'  1) {SAMPLE_SHA1} "Developer ID Application: Example Developer ({SAMPLE_TEAM})"\n'
                    )
                return _ok()

            with mock.patch("macos_sign.os.chmod", wraps=os.chmod) as chmod_mock:
                out = macos_sign.setup_signing_env(_full_env(), Path(td), runner=fake_runner)
            self.assertEqual(out["enabled"], "true")
            self.assertEqual(out["identity"], SAMPLE_SHA1)
            state_dir = Path(out["state_dir"])
            p8_path = Path(out["p8_path"])
            self.assertTrue(p8_path.is_file())
            chmod_mock.assert_any_call(state_dir, 0o700)
            chmod_mock.assert_any_call(p8_path, 0o600)
            if os.name == "posix":
                self.assertEqual(stat.S_IMODE(p8_path.stat().st_mode), 0o600)
            self.assertFalse((state_dir / "cert.p12").exists())

            g2_imports = [c for c in commands if c[:2] == ["security", "import"] and str(g2_cer) in c]
            self.assertEqual(len(g2_imports), 1)
            self.assertIn("x509", g2_imports[0])
            list_set = [c for c in commands if c[:3] == ["security", "list-keychains", "-d"] and "-s" in c]
            self.assertEqual(len(list_set), 1)
            self.assertEqual(
                list_set[0][-2:],
                [out["keychain"], "/Users/runner/Library/Keychains/login.keychain-db"],
            )
            self.assertTrue(any(c[:2] == ["security", "set-key-partition-list"] for c in commands))

    def test_setup_ignores_duplicate_g2_ca_and_fails_on_other_g2_errors(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            xcode_dev = Path(td) / "Xcode.app/Contents/Developer"
            g2_cer = (
                Path(td)
                / "Xcode.app/Contents/SharedFrameworks/DVTFoundation.framework/Versions/A/Resources/DeveloperIDCA-G2.cer"
            )
            g2_cer.parent.mkdir(parents=True)
            g2_cer.write_bytes(b"fake-g2-der")

            def duplicate_runner(
                cmd: list[str], *, capture_output: bool = False, text: bool = False
            ) -> subprocess.CompletedProcess[str]:
                if cmd == ["xcode-select", "-p"]:
                    return _ok(stdout=f"{xcode_dev}\n")
                if cmd[:3] == ["security", "list-keychains", "-d"] and "-s" not in cmd:
                    return _ok(stdout='    "/Users/runner/Library/Keychains/login.keychain-db"\n')
                if cmd[:2] == ["security", "import"] and str(g2_cer) in cmd:
                    return _fail(
                        1,
                        stderr="security: SecKeychainItemImport: The specified item already exists in the keychain.",
                    )
                if cmd[:3] == ["security", "find-identity", "-v"]:
                    return _ok(
                        stdout=f'  1) {SAMPLE_SHA1} "Developer ID Application: Example Developer ({SAMPLE_TEAM})"\n'
                    )
                return _ok()

            out = macos_sign.setup_signing_env(_full_env(), Path(td), runner=duplicate_runner)
            self.assertEqual(out["enabled"], "true")
            self.assertEqual(out["identity"], SAMPLE_SHA1)

            def error_runner(
                cmd: list[str], *, capture_output: bool = False, text: bool = False
            ) -> subprocess.CompletedProcess[str]:
                if cmd == ["xcode-select", "-p"]:
                    return _ok(stdout=f"{xcode_dev}\n")
                if cmd[:3] == ["security", "list-keychains", "-d"] and "-s" not in cmd:
                    return _ok(stdout='    "/Users/runner/Library/Keychains/login.keychain-db"\n')
                if cmd[:2] == ["security", "import"] and str(g2_cer) in cmd:
                    return _fail(1, stderr="security: SecKeychainItemImport: Unknown format in import.")
                return _ok()

            with self.assertRaisesRegex(SystemExit, "Unknown format in import"):
                macos_sign.setup_signing_env(_full_env(), Path(td), runner=error_runner)

    def test_setup_cleans_up_and_redacts_password_on_import_failure(self) -> None:
        commands: list[list[str]] = []

        def fake_runner(
            cmd: list[str], *, capture_output: bool = False, text: bool = False
        ) -> subprocess.CompletedProcess[str]:
            commands.append(cmd)
            if cmd[:3] == ["security", "list-keychains", "-d"] and "-s" not in cmd:
                return _ok(stdout='    "/Users/runner/Library/Keychains/login.keychain-db"\n')
            if cmd[:2] == ["security", "import"]:
                return _fail(1, stderr="MAC verification failed during PKCS12 import")
            return _ok()

        with tempfile.TemporaryDirectory() as td:
            with self.assertRaises(SystemExit) as ctx:
                macos_sign.setup_signing_env(_full_env(), Path(td), runner=fake_runner)
            msg = str(ctx.exception)
            self.assertIn("security import .p12 failed", msg)
            self.assertNotIn("super-secret-export-password", msg)
            self.assertFalse((Path(td) / "inferyard-macos-signing").exists())
            self.assertTrue(any(c[:2] == ["security", "delete-keychain"] for c in commands))

    def test_sign_and_notarize_dmg_and_cli_binaries(self) -> None:
        commands: list[list[str]] = []

        def fake_runner(
            cmd: list[str], *, capture_output: bool = False, text: bool = False
        ) -> subprocess.CompletedProcess[str]:
            commands.append(cmd)
            if cmd[:3] == ["xcrun", "notarytool", "submit"]:
                return _ok(stdout=json.dumps({"id": "sub-123", "status": "Accepted"}))
            if cmd[0] == "ditto":
                Path(cmd[-1]).write_bytes(b"zip-bytes")
            return _ok()

        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            state_dir = root / "state"
            state_dir.mkdir()
            dmg = root / "inferyard-studio-v0.0.52-darwin-arm64.dmg"
            dmg.write_bytes(b"dmg")
            clis = [
                root / "inferyardd-v0.0.52-darwin-arm64",
                root / "inferyardd-v0.0.52-darwin-amd64",
                root / "inferyard-v0.0.52-darwin-arm64",
                root / "inferyard-v0.0.52-darwin-amd64",
            ]
            for cli in clis:
                cli.write_bytes(b"mach-o")
            p8 = state_dir / "AuthKey.p8"
            p8.write_text("key", encoding="utf-8")

            macos_sign.sign_and_notarize(
                dmg_path=dmg,
                cli_paths=clis,
                identity=SAMPLE_SHA1,
                keychain=state_dir / "signing.keychain-db",
                p8_path=p8,
                key_id=SAMPLE_KEY_ID,
                issuer_id=SAMPLE_ISSUER,
                state_dir=state_dir,
                runner=fake_runner,
            )

            codesigns = [c for c in commands if c[0] == "codesign"]
            self.assertEqual(len(codesigns), 4)
            for cmd in codesigns:
                self.assertIn("--options", cmd)
                self.assertIn("runtime", cmd)
                self.assertIn("--timestamp", cmd)
                self.assertIn(SAMPLE_SHA1, cmd)
            submits = [c for c in commands if c[:3] == ["xcrun", "notarytool", "submit"]]
            self.assertEqual(len(submits), 2)
            self.assertEqual(submits[0][3], str(dmg))
            self.assertEqual(submits[1][3], str(state_dir / "darwin-cli-notary.zip"))
            self.assertTrue(any(c[:3] == ["xcrun", "stapler", "staple"] for c in commands))
            self.assertFalse((state_dir / "darwin-cli-notary.zip").exists())
            self.assertFalse((state_dir / "cli-notary-stage").exists())

    def test_notarize_fetches_apple_log_on_rejection(self) -> None:
        def fake_runner(
            cmd: list[str], *, capture_output: bool = False, text: bool = False
        ) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["xcrun", "notarytool", "submit"]:
                return _ok(stdout=json.dumps({"id": "bad-sub-9", "status": "Invalid"}))
            if cmd[:3] == ["xcrun", "notarytool", "log"]:
                return _ok(stdout='{"issues": [{"message": "The binary is not signed with a valid Developer ID."}]}')
            return _ok()

        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            dmg = root / "studio.dmg"
            dmg.write_bytes(b"dmg")
            with self.assertRaisesRegex(SystemExit, r"(?s)bad-sub-9.*not signed with a valid Developer ID"):
                macos_sign.sign_and_notarize(
                    dmg_path=dmg,
                    cli_paths=[],
                    identity=SAMPLE_SHA1,
                    keychain=root / "kc",
                    p8_path=root / "key.p8",
                    key_id=SAMPLE_KEY_ID,
                    issuer_id=SAMPLE_ISSUER,
                    state_dir=root,
                    runner=fake_runner,
                )

    def test_verify_signed_artifacts_and_metadata_checks(self) -> None:
        valid_app_dvv = (
            "Executable=/Volumes/InferYard Studio/InferYard Studio.app/Contents/MacOS/inferyard-studio\n"
            "CodeDirectory v=20500 size=123 flags=0x10000(runtime) hashes=1+2\n"
            f"Authority=Developer ID Application: Example Corp ({SAMPLE_TEAM})\n"
            f"TeamIdentifier={SAMPLE_TEAM}\n"
            "Timestamp=Dec 13, 2026 at 19:30:00\n"
        )
        valid_dmg_dvv = (
            f"Authority=Developer ID Application: Example Corp ({SAMPLE_TEAM})\n"
            f"TeamIdentifier={SAMPLE_TEAM}\n"
            "Timestamp=Dec 13, 2026 at 19:30:00\n"
        )

        def fake_runner(
            cmd: list[str], *, capture_output: bool = False, text: bool = False
        ) -> subprocess.CompletedProcess[str]:
            if cmd[:2] == ["codesign", "-dvv"]:
                return _ok(stderr=valid_dmg_dvv if cmd[-1].endswith(".dmg") else valid_app_dvv)
            return _ok()

        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            macos_sign.verify_signed_artifacts(
                dmg_path=root / "studio.dmg",
                app_path=root / "InferYard Studio.app",
                cli_paths=[root / "inferyard-v0.0.52-darwin-arm64"],
                team_id=SAMPLE_TEAM,
                runner=fake_runner,
            )

        with self.assertRaisesRegex(SystemExit, "Hardened Runtime"):
            macos_sign.assert_codesign_metadata(
                valid_dmg_dvv, artifact_label="app", team_id=SAMPLE_TEAM, require_runtime=True
            )
        with self.assertRaisesRegex(SystemExit, "expected TeamIdentifier"):
            macos_sign.assert_codesign_metadata(
                valid_app_dvv, artifact_label="app", team_id="WRONGTEAM1", require_runtime=True
            )
        with self.assertRaisesRegex(SystemExit, "Timestamp"):
            macos_sign.assert_codesign_metadata(
                f"Authority=Developer ID Application: Example Corp ({SAMPLE_TEAM})\n"
                f"CodeDirectory v=20500 flags=0x10000(runtime)\nTeamIdentifier={SAMPLE_TEAM}\n",
                artifact_label="app",
                team_id=SAMPLE_TEAM,
                require_runtime=True,
            )
        with self.assertRaisesRegex(SystemExit, "Developer ID Application Authority"):
            macos_sign.assert_codesign_metadata(
                f"Authority=Apple Development: Dev ({SAMPLE_TEAM})\n"
                f"CodeDirectory v=20500 flags=0x10000(runtime)\nTeamIdentifier={SAMPLE_TEAM}\n"
                "Timestamp=Dec 13, 2026 at 19:30:00\n",
                artifact_label="app",
                team_id=SAMPLE_TEAM,
                require_runtime=True,
            )

    def test_write_private_file_rejects_symlink_and_notarize_rejects_duplicate_cli_basenames(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            if os.name == "posix" and hasattr(os, "O_NOFOLLOW"):
                target = root / "victim.txt"
                target.write_bytes(b"keep")
                link = root / "link.p8"
                link.symlink_to(target)
                with self.assertRaises(OSError):
                    macos_sign._write_private_file(link, b"overwrite")
                self.assertEqual(target.read_bytes(), b"keep")

            dmg = root / "studio.dmg"
            dmg.write_bytes(b"dmg")
            dir_a, dir_b = root / "a", root / "b"
            dir_a.mkdir()
            dir_b.mkdir()
            cli_a, cli_b = dir_a / "inferyard", dir_b / "inferyard"
            cli_a.write_bytes(b"a")
            cli_b.write_bytes(b"b")
            with self.assertRaisesRegex(SystemExit, "duplicate CLI binary basename"):
                macos_sign.sign_and_notarize(
                    dmg_path=dmg,
                    cli_paths=[cli_a, cli_b],
                    identity=SAMPLE_SHA1,
                    keychain=root / "kc",
                    p8_path=root / "key.p8",
                    key_id=SAMPLE_KEY_ID,
                    issuer_id=SAMPLE_ISSUER,
                    state_dir=root,
                    runner=lambda cmd, *, capture_output=False, text=False: _ok(),
                )

    def test_cleanup_removes_temp_keychain_and_preserves_other_keychains(self) -> None:
        commands: list[list[str]] = []

        with tempfile.TemporaryDirectory() as td:
            state_dir = Path(td) / "state"
            state_dir.mkdir()
            (state_dir / "AuthKey.p8").write_text("secret", encoding="utf-8")
            kc = state_dir / "signing.keychain-db"

            def fake_runner(
                cmd: list[str], *, capture_output: bool = False, text: bool = False
            ) -> subprocess.CompletedProcess[str]:
                commands.append(cmd)
                if cmd[:3] == ["security", "list-keychains", "-d"] and "-s" not in cmd:
                    return _ok(stdout=f'    "{kc}"\n    "/Users/runner/Library/Keychains/login.keychain-db"\n')
                return _ok()

            macos_sign.cleanup_signing_env(keychain=kc, state_dir=state_dir, runner=fake_runner)
            self.assertFalse(state_dir.exists())
            restore = [c for c in commands if c[:3] == ["security", "list-keychains", "-d"] and "-s" in c]
            self.assertEqual(len(restore), 1)
            self.assertEqual(restore[0][-1], "/Users/runner/Library/Keychains/login.keychain-db")
            self.assertNotIn(str(kc), restore[0])

    def test_release_workflow_and_verify_script_wire_macos_signing(self) -> None:
        repo = Path(__file__).resolve().parents[1]
        workflow = (repo / ".github/workflows/release.yml").read_text(encoding="utf-8")
        verify_script = (repo / "tools/verify_macos_dmg.sh").read_text(encoding="utf-8")
        for secret_name in macos_sign.REQUIRED_SECRET_ENVS:
            self.assertIn(f"secrets.{secret_name}", workflow)
        for snippet in (
            "../tools/macos_sign.py setup",
            "--sign-identity",
            "--sign-keychain",
            "../tools/macos_sign.py notarize",
            "../tools/macos_sign.py cleanup",
            "MACOS_SIGNED:",
        ):
            self.assertIn(snippet, workflow)
        self.assertIn("../tools/macos_sign.py verify", verify_script)
        self.assertIn("APPLE_TEAM_ID", verify_script)


if __name__ == "__main__":
    unittest.main()
