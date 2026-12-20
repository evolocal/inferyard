"""Property-based tests for tools/macos_sign.py and tools/publish_r2_release.py."""

from __future__ import annotations

import contextlib
import io
import json
import os
import random
import re
import stat
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from urllib.parse import urlsplit

_TOOLS_DIR = Path(__file__).resolve().parent
if str(_TOOLS_DIR) not in sys.path:
    sys.path.insert(0, str(_TOOLS_DIR))

import macos_sign
import publish_r2_release

_SEED_SIGN = 69611
_SEED_R2 = 69612
_TRIALS = 120
_SAFE_TAG_ORACLE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]*$")
_LOOPBACK_HOSTS = frozenset({"127.0.0.1", "localhost", "::1"})


def _ok_proc(stdout: str = "", stderr: str = "") -> subprocess.CompletedProcess[str]:
    return subprocess.CompletedProcess(args=[], returncode=0, stdout=stdout, stderr=stderr)


def _fail_proc(rc: int = 1, stderr: str = "upload failed") -> subprocess.CompletedProcess[str]:
    return subprocess.CompletedProcess(args=[], returncode=rc, stdout="", stderr=stderr)


def _make_sign_runner(
    calls: list[list[str]],
) -> macos_sign.Runner:
    def runner(
        cmd: list[str], *, capture_output: bool = False, text: bool = False
    ) -> subprocess.CompletedProcess[str]:
        calls.append(cmd)
        if cmd[:3] == ["xcrun", "notarytool", "submit"]:
            return _ok_proc(stdout=json.dumps({"id": "sub-1", "status": "Accepted"}))
        if cmd[0] == "ditto":
            Path(cmd[-1]).write_bytes(b"zip")
        return _ok_proc()

    return runner


def _make_r2_runner(
    calls: list[list[str]],
    fail_idx: int | None = None,
) -> publish_r2_release.Runner:
    def runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
        idx_now = len(calls)
        calls.append(cmd)
        if fail_idx is not None and idx_now == fail_idx:
            return _fail_proc(1, stderr=f"fail at {idx_now}")
        return _ok_proc()

    return runner


def _rand_team_id(rng: random.Random) -> str:
    chars = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
    return "".join(rng.choice(chars) for _ in range(10))


def _rand_ident(rng: random.Random, min_len: int = 1, max_len: int = 10) -> str:
    chars = "abcdefghijklmnopqrstuvwxyz0123456789._-"
    length = rng.randint(min_len, max_len)
    return "".join(rng.choice(chars) for _ in range(length))


class TestMacOSSignProperties(unittest.TestCase):
    """Randomized property tests for INF-696-tools-01."""

    # INF-696-tools-01: macos_sign_authority_nofollow_and_unique_cli_basenames
    def test_prop_assert_codesign_metadata_authority_team_timestamp_runtime(self) -> None:
        rng = random.Random(_SEED_SIGN)
        for trial in range(_TRIALS):
            team_id = _rand_team_id(rng)
            other_team = _rand_team_id(rng)
            while other_team == team_id:
                other_team = _rand_team_id(rng)

            auth_kind = rng.choice(["dev_id_app", "apple_dev", "dev_id_installer", "missing"])
            team_kind = rng.choice(["match", "mismatch", "missing"])
            has_timestamp = rng.choice([True, False])
            flags_kind = rng.choice(["runtime_only", "runtime_multi", "no_runtime", "missing"])
            require_runtime = rng.choice([True, False])

            lines: list[str] = ["Executable=/tmp/InferYard Studio.app/Contents/MacOS/inferyard"]
            if auth_kind == "dev_id_app":
                lines.append(f"Authority=Developer ID Application: Example Org ({team_id})")
            elif auth_kind == "apple_dev":
                lines.append(f"Authority=Apple Development: Dev ({team_id})")
            elif auth_kind == "dev_id_installer":
                lines.append(f"Authority=Developer ID Installer: Example Org ({team_id})")

            if team_kind == "match":
                lines.append(f"TeamIdentifier={team_id}")
            elif team_kind == "mismatch":
                lines.append(f"TeamIdentifier={other_team}")

            if has_timestamp:
                lines.append("Timestamp=Dec 20, 2026 at 12:00:00")

            if flags_kind == "runtime_only":
                lines.append("CodeDirectory v=20500 size=123 flags=0x10000(runtime) hashes=1+2")
            elif flags_kind == "runtime_multi":
                lines.append("CodeDirectory v=20500 size=123 flags=0x10000(restrict,runtime,kill)")
            elif flags_kind == "no_runtime":
                lines.append("CodeDirectory v=20500 size=123 flags=0x2(adhoc)")

            rng.shuffle(lines)
            output = "\n".join(lines) + "\n"

            want_ok = (
                auth_kind == "dev_id_app"
                and team_kind == "match"
                and has_timestamp
                and (not require_runtime or flags_kind in {"runtime_only", "runtime_multi"})
            )
            ctx = (
                f"seed={_SEED_SIGN} trial={trial} auth={auth_kind} team={team_kind} "
                f"ts={has_timestamp} flags={flags_kind} req_rt={require_runtime}"
            )
            if want_ok:
                macos_sign.assert_codesign_metadata(
                    output,
                    artifact_label="artifact",
                    team_id=team_id,
                    require_runtime=require_runtime,
                )
            else:
                with self.assertRaises(SystemExit, msg=f"expected rejection ({ctx})"):
                    macos_sign.assert_codesign_metadata(
                        output,
                        artifact_label="artifact",
                        team_id=team_id,
                        require_runtime=require_runtime,
                    )

    # INF-696-tools-01: sign_and_notarize duplicate CLI basename rejection & _write_private_file O_NOFOLLOW
    def test_prop_sign_and_notarize_unique_cli_basenames_and_private_file_nofollow(self) -> None:
        rng = random.Random(_SEED_SIGN + 1)
        sha1 = "0123456789ABCDEF0123456789ABCDEF01234567"
        name_pool = ["inferyard", "inferyard-arm64", "inferyard-amd64", "inferyardd"]

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for trial in range(_TRIALS):
                tdir = root / f"t{trial}"
                state_dir = tdir / "state"
                state_dir.mkdir(parents=True)
                dmg = tdir / "studio.dmg"
                dmg.write_bytes(b"dmg")
                p8 = state_dir / "AuthKey.p8"
                p8.write_bytes(b"key")

                # (a) _write_private_file refuses symlinks (POSIX O_NOFOLLOW) and writes 0600 regular files.
                payload = rng.randbytes(rng.randint(1, 64))
                if os.name == "posix" and hasattr(os, "O_NOFOLLOW"):
                    victim = tdir / "victim.txt"
                    orig = rng.randbytes(16)
                    victim.write_bytes(orig)
                    link = tdir / "secret.p8"
                    link.symlink_to(victim)
                    with self.assertRaises(
                        OSError, msg=f"seed={_SEED_SIGN + 1} trial={trial} symlink allowed"
                    ):
                        macos_sign._write_private_file(link, payload)
                    self.assertEqual(victim.read_bytes(), orig)

                reg = tdir / "private.p8"
                macos_sign._write_private_file(reg, payload)
                self.assertEqual(reg.read_bytes(), payload)
                if os.name == "posix":
                    self.assertEqual(stat.S_IMODE(reg.stat().st_mode), 0o600)

                # (b) sign_and_notarize rejects duplicate CLI basenames across subdirectories.
                n_clis = rng.randint(0, 5)
                cli_paths: list[Path] = []
                for idx in range(n_clis):
                    sub = tdir / f"sub_{idx}"
                    sub.mkdir()
                    fname = rng.choice(name_pool)
                    cli = sub / fname
                    cli.write_bytes(b"macho")
                    cli_paths.append(cli)

                has_dup = len({p.name for p in cli_paths}) < len(cli_paths)
                calls: list[list[str]] = []
                fake_runner = _make_sign_runner(calls)

                ctx = f"seed={_SEED_SIGN + 1} trial={trial} names={[p.name for p in cli_paths]!r}"
                if has_dup:
                    with self.assertRaisesRegex(
                        SystemExit, "duplicate CLI binary basename", msg=ctx
                    ):
                        macos_sign.sign_and_notarize(
                            dmg_path=dmg,
                            cli_paths=cli_paths,
                            identity=sha1,
                            keychain=state_dir / "kc",
                            p8_path=p8,
                            key_id="KEYID12345",
                            issuer_id="11111111-2222-3333-4444-555555555555",
                            state_dir=state_dir,
                            runner=fake_runner,
                        )
                    self.assertEqual(calls, [], msg=f"runner invoked on duplicate basenames ({ctx})")
                else:
                    with contextlib.redirect_stdout(io.StringIO()):
                        macos_sign.sign_and_notarize(
                            dmg_path=dmg,
                            cli_paths=cli_paths,
                            identity=sha1,
                            keychain=state_dir / "kc",
                            p8_path=p8,
                            key_id="KEYID12345",
                            issuer_id="11111111-2222-3333-4444-555555555555",
                            state_dir=state_dir,
                            runner=fake_runner,
                        )
                    codesigns = [c for c in calls if c[0] == "codesign"]
                    self.assertEqual(len(codesigns), len(cli_paths), msg=ctx)


class TestPublishR2ReleaseProperties(unittest.TestCase):
    """Randomized property tests for INF-696-tools-02."""

    def _gen_tag(self, rng: random.Random) -> str:
        kind = rng.choice(
            [
                "valid_semver",
                "valid_general",
                "empty",
                "leading_space",
                "trailing_space",
                "inner_space",
                "slash",
                "backslash",
                "dotdot",
                "query",
                "fragment",
                "leading_dot",
                "leading_dash",
            ]
        )
        if kind == "valid_semver":
            return f"v{rng.randint(0, 9)}.{rng.randint(0, 99)}.{rng.randint(0, 99)}"
        if kind == "valid_general":
            return f"r{rng.randint(0, 99)}_{rng.randint(0, 99)}-rc.{rng.randint(1, 9)}"
        if kind == "empty":
            return ""
        if kind == "leading_space":
            return f" v0.{rng.randint(1, 9)}.0"
        if kind == "trailing_space":
            return f"v0.{rng.randint(1, 9)}.0\n"
        if kind == "inner_space":
            return f"v0.{rng.randint(1, 9)}.0 beta"
        if kind == "slash":
            return f"v0.{rng.randint(1, 9)}.0/extra"
        if kind == "backslash":
            return f"v0.{rng.randint(1, 9)}.0\\extra"
        if kind == "dotdot":
            return f"v0..{rng.randint(1, 9)}"
        if kind == "query":
            return f"v0.{rng.randint(1, 9)}.0?x=1"
        if kind == "fragment":
            return f"v0.{rng.randint(1, 9)}.0#frag"
        if kind == "leading_dot":
            return f".v0.{rng.randint(1, 9)}.0"
        return f"-v0.{rng.randint(1, 9)}.0"

    def _gen_endpoint(self, rng: random.Random) -> str:
        kind = rng.choice(
            [
                "https_valid",
                "http_loopback_ip",
                "http_loopback_localhost",
                "http_loopback_ipv6",
                "http_remote",
                "http_spoof_userinfo",
                "http_spoof_subdomain",
                "ftp_scheme",
                "file_scheme",
                "empty",
                "no_host",
                "inner_space",
                "inner_ctrl",
            ]
        )
        if kind == "https_valid":
            return f"https://acct{rng.randint(1, 99)}.r2.cloudflarestorage.com"
        if kind == "http_loopback_ip":
            return f"http://127.0.0.1:{rng.randint(1024, 65000)}"
        if kind == "http_loopback_localhost":
            return f"http://localhost:{rng.randint(1024, 65000)}"
        if kind == "http_loopback_ipv6":
            return f"http://[::1]:{rng.randint(1024, 65000)}"
        if kind == "http_remote":
            return f"http://acct{rng.randint(1, 99)}.r2.cloudflarestorage.com"
        if kind == "http_spoof_userinfo":
            return "http://127.0.0.1@evil.example"
        if kind == "http_spoof_subdomain":
            return "http://localhost.evil.example"
        if kind == "ftp_scheme":
            return "ftp://acct.r2.cloudflarestorage.com"
        if kind == "file_scheme":
            return "file:///tmp/r2"
        if kind == "empty":
            return "   "
        if kind == "no_host":
            return "https:///only-path"
        if kind == "inner_space":
            return "https://acct .r2.cloudflarestorage.com"
        ctrl = rng.choice(["\x00", "\x07", "\x1f", "\x7f", "\n", "\r", "\t"])
        return f"https://acct.r2.cloudflarestorage.com/{ctrl}bad"

    def _endpoint_valid_oracle(self, endpoint_url: str) -> bool:
        clean = endpoint_url.strip()
        if not clean:
            return False
        if any(ch.isspace() or ord(ch) < 32 or ord(ch) == 127 for ch in clean):
            return False
        parsed = urlsplit(clean)
        host = (parsed.hostname or "").lower()
        if not host:
            return False
        return parsed.scheme == "https" or (parsed.scheme == "http" and host in _LOOPBACK_HOSTS)

    # INF-696-tools-02: publish_r2_release_validates_inputs_and_publishes_latest_json_last
    def test_prop_build_upload_plan_and_publish_ordering_and_validation(self) -> None:
        rng = random.Random(_SEED_R2)
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            manifest = root / "latest.json"
            manifest.write_text('{"tag_name":"v0.1.0"}\n', encoding="utf-8")
            install_sh = root / "install.sh"
            install_sh.write_text("#!/bin/sh\n", encoding="utf-8")
            install_ps1 = root / "install.ps1"
            install_ps1.write_text("# pwsh\n", encoding="utf-8")

            for trial in range(_TRIALS):
                assets_dir = root / f"assets_{trial}"
                assets_dir.mkdir()
                n_assets = rng.randint(1, 5)
                asset_names: list[str] = []
                for idx in range(n_assets):
                    ext = rng.choice(["", ".dmg", ".exe", ".tar.gz"])
                    name = f"inferyard-{idx}-{_rand_ident(rng, 2, 6)}{ext}"
                    (assets_dir / name).write_bytes(b"bin")
                    asset_names.append(name)
                (assets_dir / "SHA256SUMS").write_text("0" * 64 + "  a\n", encoding="utf-8")

                tag = self._gen_tag(rng)
                want_valid_tag = (
                    bool(tag)
                    and tag == tag.strip()
                    and _SAFE_TAG_ORACLE.fullmatch(tag) is not None
                    and ".." not in tag
                )
                ctx_tag = f"seed={_SEED_R2} trial={trial} tag={tag!r}"
                if not want_valid_tag:
                    with self.assertRaisesRegex(ValueError, "invalid release tag", msg=ctx_tag):
                        publish_r2_release.build_upload_plan(
                            tag=tag,
                            assets_dir=assets_dir,
                            manifest_path=manifest,
                            install_sh=install_sh,
                            install_ps1=install_ps1,
                        )
                else:
                    plan = publish_r2_release.build_upload_plan(
                        tag=tag,
                        assets_dir=assets_dir,
                        manifest_path=manifest,
                        install_sh=install_sh,
                        install_ps1=install_ps1,
                    )
                    keys = [spec.key for spec in plan]
                    expected_keys = [
                        *(f"releases/{tag}/{n}" for n in sorted(asset_names)),
                        f"releases/{tag}/SHA256SUMS",
                        "install.sh",
                        "install.ps1",
                        "latest.json",
                    ]
                    self.assertEqual(keys, expected_keys, msg=f"upload ordering wrong ({ctx_tag})")

                # Validate endpoint_url enforcement + abort-before-latest.json on injected failure k.
                endpoint = self._gen_endpoint(rng)
                want_valid_ep = self._endpoint_valid_oracle(endpoint)
                valid_tag = f"v0.{trial}.1"
                calls: list[list[str]] = []
                ok_runner = _make_r2_runner(calls)

                ctx_ep = f"seed={_SEED_R2} trial={trial} endpoint={endpoint!r}"
                if not want_valid_ep:
                    with self.assertRaises(ValueError, msg=f"expected endpoint rejection ({ctx_ep})"):
                        publish_r2_release.publish_r2_release(
                            tag=valid_tag,
                            bucket="evolocal-updates",
                            endpoint_url=endpoint,
                            assets_dir=assets_dir,
                            manifest_path=manifest,
                            install_sh=install_sh,
                            install_ps1=install_ps1,
                            runner=ok_runner,
                        )
                    self.assertEqual(calls, [], msg=f"runner called on invalid endpoint ({ctx_ep})")
                else:
                    plan_len = n_assets + 4
                    fail_idx = rng.randint(0, plan_len - 2)
                    fail_calls: list[list[str]] = []
                    failing_runner = _make_r2_runner(fail_calls, fail_idx=fail_idx)

                    with (
                        contextlib.redirect_stdout(io.StringIO()),
                        contextlib.redirect_stderr(io.StringIO()),
                    ):
                        rc = publish_r2_release.publish_r2_release(
                            tag=valid_tag,
                            bucket="evolocal-updates",
                            endpoint_url=endpoint,
                            assets_dir=assets_dir,
                            manifest_path=manifest,
                            install_sh=install_sh,
                            install_ps1=install_ps1,
                            runner=failing_runner,
                        )
                    ctx_fail = f"{ctx_ep} fail_idx={fail_idx} plan_len={plan_len}"
                    self.assertNotEqual(rc, 0, msg=f"expected non-zero rc ({ctx_fail})")
                    targets = [cmd[4] for cmd in fail_calls]
                    self.assertNotIn(
                        "s3://evolocal-updates/latest.json",
                        targets,
                        msg=f"latest.json uploaded despite failure at {fail_idx} ({ctx_fail})",
                    )
                    self.assertEqual(len(fail_calls), fail_idx + 1, msg=ctx_fail)


if __name__ == "__main__":
    unittest.main()
