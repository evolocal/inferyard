"""Unit tests for tools/macos_sign.py."""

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
SAMPLE_P8_B64 = base64.b64encode(b"-----BEGIN PRIVATE KEY-----\nbody\n-----END PRIVATE KEY-----\n").decode("ascii")


def _full_env() -> dict[str, str]:
    return {
        "APPLE_TEAM_ID": SAMPLE_TEAM, "APPLE_API_KEY_ID": SAMPLE_KEY_ID, "APPLE_API_ISSUER_ID": SAMPLE_ISSUER,
        "MACOS_CERT_P12_BASE64": SAMPLE_P12_B64, "MACOS_CERT_P12_PASSWORD": "super-secret-export-password",
        "APPLE_API_KEY_P8_BASE64": SAMPLE_P8_B64,
    }


def _cp(rc: int = 0, stdout: str = "", stderr: str = "") -> subprocess.CompletedProcess[str]:
    return subprocess.CompletedProcess([], rc, stdout=stdout, stderr=stderr)


class MacOSSignTests(unittest.TestCase):
    def test_inspect_env_and_resolve_identity(self) -> None:
        self.assertFalse(macos_sign.inspect_signing_env({})[0])
        partial = {k: v for k, v in _full_env().items() if k != "MACOS_CERT_P12_PASSWORD"}
        with self.assertRaisesRegex(SystemExit, "missing required secret\\(s\\): MACOS_CERT_P12_PASSWORD"):
            macos_sign.inspect_signing_env(partial)
        enabled, cleaned = macos_sign.inspect_signing_env(_full_env())
        self.assertEqual((enabled, cleaned["APPLE_TEAM_ID"]), (True, SAMPLE_TEAM))

        stdout = (
            f'  1) {SAMPLE_SHA1} "Developer ID Application: Example Corp ({SAMPLE_TEAM})"\n'
            '  2) FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFF "Apple Development: Example (OTHER12345)"\n'
        )
        sha1, label = macos_sign.resolve_developer_id_identity(stdout, SAMPLE_TEAM)
        self.assertEqual(sha1, SAMPLE_SHA1)
        self.assertIn(SAMPLE_TEAM, label)
        with self.assertRaisesRegex(SystemExit, "matched team ZZZZZZZZZZ"):
            macos_sign.resolve_developer_id_identity(stdout, "ZZZZZZZZZZ")
        dup = stdout + f'  3) {"A" * 40} "Developer ID Application: Dup ({SAMPLE_TEAM})"\n'
        with self.assertRaisesRegex(SystemExit, "ambiguous"):
            macos_sign.resolve_developer_id_identity(dup, SAMPLE_TEAM)
        with self.assertRaisesRegex(SystemExit, "no valid Developer ID Application"):
            macos_sign.resolve_developer_id_identity("     0 valid identities found\n", SAMPLE_TEAM)

    def test_setup_keychains_g2_ca_and_import_failure_redaction(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            xcode_dev = Path(td) / "Xcode.app/Contents/Developer"
            g2 = Path(td) / "Xcode.app/Contents/SharedFrameworks/DVTFoundation.framework/Versions/A/Resources/DeveloperIDCA-G2.cer"
            g2.parent.mkdir(parents=True)
            g2.write_bytes(b"fake-g2")
            cmds: list[list[str]] = []

            def make_runner(*, g2_rc: int = 0, g2_err: str = "", p12_fail: bool = False) -> macos_sign.Runner:
                def run(cmd: list[str], **_: bool) -> subprocess.CompletedProcess[str]:
                    cmds.append(cmd)
                    if cmd == ["xcode-select", "-p"]:
                        return _cp(0, stdout=f"{xcode_dev}\n")
                    if cmd[:3] == ["security", "list-keychains", "-d"] and "-s" not in cmd:
                        return _cp(0, stdout='    "/Users/runner/Library/Keychains/login.keychain-db"\n')
                    if cmd[:2] == ["security", "import"] and str(g2) in cmd:
                        return _cp(g2_rc, stderr=g2_err)
                    if p12_fail and cmd[:2] == ["security", "import"]:
                        return _cp(1, stderr="MAC verification failed")
                    if cmd[:3] == ["security", "find-identity", "-v"]:
                        return _cp(0, stdout=f'  1) {SAMPLE_SHA1} "Developer ID Application: Example ({SAMPLE_TEAM})"\n')
                    return _cp(0)
                return run

            with mock.patch("macos_sign.os.chmod", wraps=os.chmod) as chmod_m:
                out = macos_sign.setup_signing_env(_full_env(), Path(td), runner=make_runner())
            self.assertEqual((out["enabled"], out["identity"]), ("true", SAMPLE_SHA1))
            state_dir, p8 = Path(out["state_dir"]), Path(out["p8_path"])
            chmod_m.assert_any_call(state_dir, 0o700)
            chmod_m.assert_any_call(p8, 0o600)
            if os.name == "posix":
                self.assertEqual(stat.S_IMODE(p8.stat().st_mode), 0o600)
            self.assertFalse((state_dir / "cert.p12").exists())
            list_set = [c for c in cmds if c[:3] == ["security", "list-keychains", "-d"] and "-s" in c]
            self.assertEqual(list_set[-1][-2:], [out["keychain"], "/Users/runner/Library/Keychains/login.keychain-db"])

            self.assertEqual(macos_sign.setup_signing_env(_full_env(), Path(td) / "dup", runner=make_runner(g2_rc=1, g2_err="The specified item already exists in the keychain."))["enabled"], "true")
            with self.assertRaisesRegex(SystemExit, "Unknown format"):
                macos_sign.setup_signing_env(_full_env(), Path(td) / "badg2", runner=make_runner(g2_rc=1, g2_err="Unknown format"))
            with self.assertRaises(SystemExit) as ctx:
                macos_sign.setup_signing_env(_full_env(), Path(td) / "p12fail", runner=make_runner(p12_fail=True))
            self.assertNotIn("super-secret-export-password", str(ctx.exception))
            self.assertFalse((Path(td) / "p12fail/inferyard-macos-signing").exists())

    def test_sign_notarize_rejection_and_safety_guards(self) -> None:
        cmds: list[list[str]] = []

        def ok_run(cmd: list[str], **_: bool) -> subprocess.CompletedProcess[str]:
            cmds.append(cmd)
            if cmd[:3] == ["xcrun", "notarytool", "submit"]:
                return _cp(0, stdout=json.dumps({"id": "sub-123", "status": "Accepted"}))
            if cmd[0] == "ditto":
                Path(cmd[-1]).write_bytes(b"zip")
            return _cp(0)

        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            state = root / "state"
            state.mkdir()
            dmg = root / "inferyard-studio-v0.0.52-darwin-arm64.dmg"
            dmg.write_bytes(b"dmg")
            clis = [root / n for n in ("inferyardd-v0.0.52-darwin-arm64", "inferyard-v0.0.52-darwin-arm64")]
            for c in clis:
                c.write_bytes(b"mach-o")
            p8 = state / "AuthKey.p8"
            p8.write_text("key", encoding="utf-8")

            macos_sign.sign_and_notarize(dmg_path=dmg, cli_paths=clis, identity=SAMPLE_SHA1, keychain=state / "kc", p8_path=p8, key_id=SAMPLE_KEY_ID, issuer_id=SAMPLE_ISSUER, state_dir=state, runner=ok_run)
            self.assertEqual(len([c for c in cmds if c[0] == "codesign"]), 2)
            self.assertEqual(len([c for c in cmds if c[:3] == ["xcrun", "notarytool", "submit"]]), 2)
            self.assertTrue(any(c[:3] == ["xcrun", "stapler", "staple"] for c in cmds))
            self.assertFalse((state / "darwin-cli-notary.zip").exists())

            def rej_run(cmd: list[str], **_: bool) -> subprocess.CompletedProcess[str]:
                if cmd[:3] == ["xcrun", "notarytool", "submit"]:
                    return _cp(0, stdout=json.dumps({"id": "bad-sub-9", "status": "Invalid"}))
                if cmd[:3] == ["xcrun", "notarytool", "log"]:
                    return _cp(0, stdout='{"issues": [{"message": "not signed with a valid Developer ID"}]}')
                return _cp(0)

            with self.assertRaisesRegex(SystemExit, r"(?s)bad-sub-9.*not signed with a valid Developer ID"):
                macos_sign.sign_and_notarize(dmg_path=dmg, cli_paths=[], identity=SAMPLE_SHA1, keychain=state / "kc", p8_path=p8, key_id=SAMPLE_KEY_ID, issuer_id=SAMPLE_ISSUER, state_dir=state, runner=rej_run)

            if os.name == "posix" and hasattr(os, "O_NOFOLLOW"):
                victim, link = root / "victim.txt", root / "link.p8"
                victim.write_bytes(b"keep")
                link.symlink_to(victim)
                with self.assertRaises(OSError):
                    macos_sign._write_private_file(link, b"overwrite")
                self.assertEqual(victim.read_bytes(), b"keep")

            da, db = root / "a", root / "b"
            da.mkdir(); db.mkdir()
            ca, cb = da / "inferyard", db / "inferyard"
            ca.write_bytes(b"a"); cb.write_bytes(b"b")
            with self.assertRaisesRegex(SystemExit, "duplicate CLI binary basename"):
                macos_sign.sign_and_notarize(dmg_path=dmg, cli_paths=[ca, cb], identity=SAMPLE_SHA1, keychain=state / "kc", p8_path=p8, key_id=SAMPLE_KEY_ID, issuer_id=SAMPLE_ISSUER, state_dir=state, runner=ok_run)

    def test_sign_and_notarize_submits_dmg_and_cli_zip_concurrently(self) -> None:
        import threading

        barrier = threading.Barrier(2, timeout=2.0)
        seen_submits: list[list[str]] = []

        def concurrent_run(cmd: list[str], **_: bool) -> subprocess.CompletedProcess[str]:
            if cmd[0] == "ditto":
                Path(cmd[-1]).write_bytes(b"zip")
            elif cmd[:3] == ["xcrun", "notarytool", "submit"]:
                seen_submits.append(list(cmd))
                barrier.wait()
                return _cp(0, stdout=json.dumps({"id": "sub-par", "status": "Accepted"}))
            return _cp(0)

        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            state = root / "state"
            state.mkdir()
            dmg = root / "inferyard-studio-v0.0.82-darwin-arm64.dmg"
            dmg.write_bytes(b"dmg")
            cli = root / "inferyard-v0.0.82-darwin-arm64"
            cli.write_bytes(b"mach-o")
            p8 = state / "AuthKey.p8"
            p8.write_text("key", encoding="utf-8")
            macos_sign.sign_and_notarize(
                dmg_path=dmg, cli_paths=[cli], identity=SAMPLE_SHA1, keychain=state / "kc",
                p8_path=p8, key_id=SAMPLE_KEY_ID, issuer_id=SAMPLE_ISSUER, state_dir=state, runner=concurrent_run,
            )
            self.assertEqual(len(seen_submits), 2)
            for cmd in seen_submits:
                self.assertIn("--timeout", cmd)
                self.assertEqual(cmd[cmd.index("--timeout") + 1], "25m")

            def both_fail_run(cmd: list[str], **_: bool) -> subprocess.CompletedProcess[str]:
                if cmd[0] == "ditto":
                    Path(cmd[-1]).write_bytes(b"zip")
                elif cmd[:3] == ["xcrun", "notarytool", "submit"]:
                    tag = "dmg-err" if cmd[3].endswith(".dmg") else "cli-err"
                    return _cp(0, stdout=json.dumps({"id": tag, "status": "Invalid"}))
                elif cmd[:3] == ["xcrun", "notarytool", "log"]:
                    return _cp(0, stdout=f'{{"log": "{cmd[3]}"}}')
                return _cp(0)

            with self.assertRaises(SystemExit) as ctx:
                macos_sign.sign_and_notarize(
                    dmg_path=dmg, cli_paths=[cli], identity=SAMPLE_SHA1, keychain=state / "kc",
                    p8_path=p8, key_id=SAMPLE_KEY_ID, issuer_id=SAMPLE_ISSUER, state_dir=state, runner=both_fail_run,
                )
            msg = str(ctx.exception)
            self.assertIn("dmg-err", msg)
            self.assertIn("cli-err", msg)

    def test_verify_metadata_and_cleanup(self) -> None:
        app_dvv = f"CodeDirectory v=20500 flags=0x10000(runtime)\nAuthority=Developer ID Application: Corp ({SAMPLE_TEAM})\nTeamIdentifier={SAMPLE_TEAM}\nTimestamp=Dec 13, 2026\n"
        dmg_dvv = f"Authority=Developer ID Application: Corp ({SAMPLE_TEAM})\nTeamIdentifier={SAMPLE_TEAM}\nTimestamp=Dec 13, 2026\n"
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            macos_sign.verify_signed_artifacts(
                dmg_path=root / "s.dmg", app_path=root / "s.app", cli_paths=[root / "cli"], team_id=SAMPLE_TEAM,
                runner=lambda cmd, **_: _cp(0, stderr=dmg_dvv if cmd[-1].endswith(".dmg") else app_dvv) if cmd[:2] == ["codesign", "-dvv"] else _cp(0),
            )
            macos_sign.assert_codesign_metadata(dmg_dvv, artifact_label="dmg", team_id=SAMPLE_TEAM, require_runtime=False)
            for bad, team, regex in (
                (dmg_dvv, SAMPLE_TEAM, "Hardened Runtime"),
                (app_dvv, "WRONGTEAM1", "expected TeamIdentifier"),
                (app_dvv.replace("Timestamp=Dec 13, 2026\n", ""), SAMPLE_TEAM, "Timestamp"),
                (app_dvv.replace("Developer ID Application", "Apple Development"), SAMPLE_TEAM, "Developer ID Application Authority"),
            ):
                with self.assertRaisesRegex(SystemExit, regex):
                    macos_sign.assert_codesign_metadata(bad, artifact_label="app", team_id=team, require_runtime=True)

            macos_sign.assert_non_sandboxed_entitlements("", artifact_label="inferyardd")
            macos_sign.assert_non_sandboxed_entitlements("<plist><dict><key>com.apple.security.app-sandbox</key><false/></dict></plist>", artifact_label="inferyardd")
            with self.assertRaisesRegex(SystemExit, "com\\.apple\\.security\\.app-sandbox"):
                macos_sign.assert_non_sandboxed_entitlements("<plist><dict><key>com.apple.security.app-sandbox</key><true/></dict></plist>", artifact_label="inferyardd")
            with self.assertRaisesRegex(SystemExit, "com\\.apple\\.security\\.app-sandbox"):
                macos_sign.verify_signed_artifacts(
                    dmg_path=root / "s.dmg", app_path=root / "s.app", cli_paths=[root / "inferyardd"], team_id=SAMPLE_TEAM,
                    runner=lambda cmd, **_: (
                        _cp(0, stderr=dmg_dvv if cmd[-1].endswith(".dmg") else app_dvv) if cmd[:2] == ["codesign", "-dvv"]
                        else _cp(0, stdout="<plist><dict><key>com.apple.security.app-sandbox</key><true/></dict></plist>") if "--entitlements" in cmd and cmd[-1].endswith("inferyardd")
                        else _cp(0)
                    ),
                )

            state = root / "state"
            state.mkdir()
            (state / "AuthKey.p8").write_text("secret", encoding="utf-8")
            kc = state / "signing.keychain-db"
            cmds: list[list[str]] = []

            def cl_run(cmd: list[str], **_: bool) -> subprocess.CompletedProcess[str]:
                cmds.append(cmd)
                if cmd[:3] == ["security", "list-keychains", "-d"] and "-s" not in cmd:
                    return _cp(0, stdout=f'    "{kc}"\n    "/Users/runner/Library/Keychains/login.keychain-db"\n')
                return _cp(0)

            macos_sign.cleanup_signing_env(keychain=kc, state_dir=state, runner=cl_run)
            self.assertFalse(state.exists())
            restore = [c for c in cmds if c[:3] == ["security", "list-keychains", "-d"] and "-s" in c]
            self.assertEqual(restore[-1][-1], "/Users/runner/Library/Keychains/login.keychain-db")


if __name__ == "__main__":
    unittest.main()
