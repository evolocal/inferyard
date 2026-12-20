"""Windows PowerShell execution and contract tests for scripts/install.ps1."""

from __future__ import annotations

import hashlib
import json
import os
import shutil
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path
from unittest import mock

_SCRIPTS_DIR = Path(__file__).resolve().parent
if str(_SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(_SCRIPTS_DIR))

from test_install import INSTALL_PS1, _FixtureServer


def _available_powershells() -> list[str]:
    shells, seen = list[str](), set[str]()
    for name in ("pwsh", "powershell"):
        if found := shutil.which(name):
            norm = os.path.normcase(os.path.realpath(found))
            if norm not in seen:
                seen.add(norm); shells.append(found)
    if not shells:
        raise unittest.SkipTest("Neither pwsh nor powershell.exe is available")
    return shells


def _clean_ps_env(local_app_data: Path | str, env_overrides: dict[str, str] | None = None) -> dict[str, str]:
    env = dict(os.environ)
    for k in (
        "INFERYARD_VERSION", "INFERYARD_INSTALL_DIR", "INFERYARD_REPO", "INFERYARD_DOWNLOAD_BASE",
        "INFERYARD_UPDATE_BASE", "INFERYARD_GITHUB_BASE", "INFERYARD_STUDIO_CLI",
        "INFERYARD_IGNORE_SYSTEM_STUDIO", "INFERYARD_SKIP_USER_PATH_MUTATION", "HTTP_PROXY", "HTTPS_PROXY",
    ):
        env.pop(k, None)
    for k in [k for k in env if k.upper() == "LOCALAPPDATA"]:
        env.pop(k, None)
    env["LOCALAPPDATA"] = str(local_app_data)
    env["INFERYARD_IGNORE_SYSTEM_STUDIO"] = "1"
    if env_overrides:
        env.update(env_overrides)
    return env


def _run_ps1(
    args: list[str], *, env_overrides: dict[str, str] | None = None,
    shell_exe: str | None = None, local_app_data: Path | str | None = None,
) -> subprocess.CompletedProcess[str]:
    cmd = [shell_exe or _available_powershells()[0], "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", str(INSTALL_PS1), *args]
    if local_app_data is not None:
        Path(local_app_data).mkdir(parents=True, exist_ok=True)
        return subprocess.run(cmd, env=_clean_ps_env(local_app_data, env_overrides), text=True, capture_output=True, timeout=60, check=False)
    with tempfile.TemporaryDirectory(prefix="inferyard-ps-") as iso:
        return subprocess.run(cmd, env=_clean_ps_env(iso, env_overrides), text=True, capture_output=True, timeout=60, check=False)


def _sha256(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


class TestInstallPs1Contract(unittest.TestCase):
    def test_ps1_security_and_r2_contract_tokens(self) -> None:
        text = INSTALL_PS1.read_text(encoding="utf-8")
        for token in (
            "[switch]$LinkStudio", "[switch]$ForceStandalone", "[string]$StudioCli",
            "INFERYARD_STUDIO_CLI", "INFERYARD_IGNORE_SYSTEM_STUDIO", "'https://updates.evolocal.ai'",
            "$UpdateBase/latest.json", "ConvertFrom-Json", "$UpdateBase/releases/v$Ver",
            "$GitHubBase/$Repo/releases/download/v$Ver", "AllowAutoRedirect = $false",
            "Open-SafeHttpResponse", "Test-ValidInstallerUrl", "Refusing insecure redirect from HTTPS to",
            "Conflicting SHA-256 entries for $AssetName in SHA256SUMS",
        ):
            self.assertIn(token, text, msg=f"install.ps1 missing token: {token}")
        self.assertNotIn(" ?? ", text)  # Keep Windows PowerShell 5.1 compatibility.
        link_block = text[text.index("if ($LinkStudio)") : text.index("if ($DetectedStudioCli)")]
        self.assertIn("Join-Path $InstallDir 'inferyard.exe'", link_block)
        self.assertNotIn("$env:LOCALAPPDATA", link_block)

    def test_clean_ps_env_isolates_localappdata(self) -> None:
        with tempfile.TemporaryDirectory() as tmp, mock.patch.dict(os.environ, {"LOCALAPPDATA": "/real", "INFERYARD_UPDATE_BASE": "https://x"}, clear=False):
            env = _clean_ps_env(Path(tmp) / "iso")
            self.assertEqual((env["LOCALAPPDATA"], env["INFERYARD_IGNORE_SYSTEM_STUDIO"]), (str(Path(tmp) / "iso"), "1"))
            self.assertNotIn("INFERYARD_UPDATE_BASE", env)


@unittest.skipUnless(sys.platform == "win32", "Windows PowerShell installer tests run on Windows")
class TestInstallPs1WindowsExecution(unittest.TestCase):
    def test_install_upgrade_relative_dir_and_failure_guards(self) -> None:
        v1, v2 = "0.0.48", "0.0.49"
        a1, a2 = f"inferyard-v{v1}-windows-amd64.exe", f"inferyard-v{v2}-windows-amd64.exe"
        p1, p2 = b"MZ-v0.0.48", b"MZ-v0.0.49"
        s1, s2 = f"{_sha256(p1)}  {a1}\r\n".encode(), f"{_sha256(p2)}  {a2}\r\n".encode()

        for shell in _available_powershells():
            with self.subTest(shell=Path(shell).name), tempfile.TemporaryDirectory() as tmp:
                bin_dir, lad = Path(tmp) / "bin", Path(tmp) / "lad"
                with _FixtureServer({f"/{a1}": p1, "/SHA256SUMS": s1}) as srv1:
                    r1 = _run_ps1(["-Version", v1, "-Repo", "example-org/infer-yard", "-InstallDir", str(bin_dir), "-DownloadBase", srv1.base_url], shell_exe=shell, local_app_data=lad)
                    self.assertEqual((r1.returncode, (bin_dir / "inferyard.exe").read_bytes()), (0, p1), msg=r1.stderr)
                with _FixtureServer({f"/{a2}": p2, "/SHA256SUMS": s2}) as srv2:
                    r2 = _run_ps1(["-Version", v2, "-Repo", "example-org/infer-yard", "-InstallDir", str(bin_dir), "-DownloadBase", srv2.base_url], shell_exe=shell, local_app_data=lad)
                    self.assertEqual((r2.returncode, (bin_dir / "inferyard.exe").read_bytes()), (0, p2), msg=r2.stderr)

                # Relative -InstallDir after Set-Location.
                wd = Path(tmp) / "rel-wd"
                wd.mkdir()
                q = lambda s: "'" + s.replace("'", "''") + "'"
                with _FixtureServer({f"/{a1}": p1, "/SHA256SUMS": s1}) as srv1, _FixtureServer({f"/{a2}": p2, "/SHA256SUMS": s2}) as srv2:
                    cmd = f"$ErrorActionPreference='Stop'; Set-Location -LiteralPath {q(str(wd))}; & {q(str(INSTALL_PS1))} -Version {v1} -InstallDir '.\\bin' -DownloadBase {q(srv1.base_url)}; & {q(str(INSTALL_PS1))} -Version {v2} -InstallDir '.\\bin' -DownloadBase {q(srv2.base_url)}"
                    r_rel = subprocess.run([shell, "-NoProfile", "-ExecutionPolicy", "Bypass", "-Command", cmd], env=_clean_ps_env(lad), text=True, capture_output=True, timeout=60, check=False)
                    self.assertEqual((r_rel.returncode, (wd / "bin/inferyard.exe").read_bytes()), (0, p2), msg=r_rel.stderr)

        # Checksum mismatch, conflicting sums, existing dir, and non-loopback HTTP rejection.
        with _FixtureServer({f"/{a2}": b"bad", "/SHA256SUMS": f"{'a'*64}  {a2}\n".encode()}) as srv, tempfile.TemporaryDirectory() as tmp:
            bdir = Path(tmp) / "bin"
            bdir.mkdir()
            (bdir / "inferyard.exe").write_bytes(b"orig")
            r = _run_ps1(["-Version", v2, "-InstallDir", str(bdir), "-DownloadBase", srv.base_url], local_app_data=Path(tmp) / "lad")
            self.assertNotEqual(r.returncode, 0)
            self.assertEqual((bdir / "inferyard.exe").read_bytes(), b"orig")
            blk = Path(tmp) / "blk/inferyard.exe"
            blk.mkdir(parents=True)
            self.assertNotEqual(_run_ps1(["-Version", v2, "-InstallDir", str(blk.parent), "-DownloadBase", srv.base_url]).returncode, 0)
            self.assertNotEqual(_run_ps1(["-Version", v2, "-InstallDir", tmp, "-DownloadBase", "http://example.com/r"]).returncode, 0)

        with _FixtureServer({f"/{a2}": p2, "/SHA256SUMS": f"{_sha256(p2)}  {a2}\r\n{'f'*64}  {a2}\r\n".encode()}) as srv, tempfile.TemporaryDirectory() as tmp:
            r_conf = _run_ps1(["-Version", v2, "-InstallDir", str(Path(tmp) / "b"), "-DownloadBase", srv.base_url])
            self.assertNotEqual(r_conf.returncode, 0)
            self.assertIn("conflicting sha-256", (r_conf.stdout + r_conf.stderr).lower())

    def test_locked_target_preserves_existing_binary(self) -> None:
        ver, asset, payload = "0.0.49", "inferyard-v0.0.49-windows-amd64.exe", b"MZ-new"
        sums = f"{_sha256(payload)}  {asset}\n".encode()
        with _FixtureServer({f"/{asset}": payload, "/SHA256SUMS": sums}) as srv, tempfile.TemporaryDirectory() as tmp:
            bdir = Path(tmp) / "bin"
            bdir.mkdir()
            target, marker = bdir / "inferyard.exe", Path(tmp) / "locked.ready"
            target.write_bytes(b"original-running")
            q = lambda p: str(p).replace("'", "''")
            locker = subprocess.Popen(
                [_available_powershells()[0], "-NoProfile", "-Command", f"$s=[IO.File]::Open('{q(target)}','Open','ReadWrite','None'); Set-Content -LiteralPath '{q(marker)}' -Value '1'; Start-Sleep 30; $s.Close()"],
                stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
            )
            try:
                deadline = time.monotonic() + 15.0
                while not marker.exists() and time.monotonic() < deadline:
                    time.sleep(0.05)
                self.assertTrue(marker.exists())
                res = _run_ps1(["-Version", ver, "-InstallDir", str(bdir), "-DownloadBase", srv.base_url], local_app_data=Path(tmp) / "lad")
                self.assertNotEqual(res.returncode, 0)
            finally:
                locker.terminate(); locker.wait(timeout=10)
            self.assertEqual(target.read_bytes(), b"original-running")

    def test_studio_conflict_link_and_force_standalone(self) -> None:
        ver, asset, payload = "0.0.60", "inferyard-v0.0.60-windows-amd64.exe", b"MZ-forced"
        sums = f"{_sha256(payload)}  {asset}\n".encode()
        with _FixtureServer({f"/{asset}": payload, "/SHA256SUMS": sums}) as srv, tempfile.TemporaryDirectory() as tmp:
            root, lad = Path(tmp), Path(tmp) / "lad"
            studio_bin = root / "Studio/bin"
            studio_bin.mkdir(parents=True)
            studio_cli = studio_bin / "inferyard.exe"
            studio_cli.write_bytes(b"MZ-studio")
            inst_dir = root / "standalone/bin"
            inst_dir.mkdir(parents=True)
            (inst_dir / "inferyard.exe").write_bytes(b"MZ-stale")

            self.assertNotEqual(_run_ps1(["-InstallDir", str(inst_dir), "-LinkStudio", "-ForceStandalone"], local_app_data=lad).returncode, 0)
            r_ref = _run_ps1(["-Version", ver, "-InstallDir", str(root / "newbin"), "-DownloadBase", srv.base_url], env_overrides={"INFERYARD_STUDIO_CLI": str(studio_cli)}, local_app_data=lad)
            self.assertNotEqual(r_ref.returncode, 0)
            self.assertIn("-LinkStudio", r_ref.stdout + r_ref.stderr)

            r_lnk = _run_ps1(["-InstallDir", str(inst_dir), "-DownloadBase", srv.base_url, "-LinkStudio", "-StudioCli", str(studio_cli)], env_overrides={"INFERYARD_SKIP_USER_PATH_MUTATION": "1"}, local_app_data=lad)
            self.assertEqual((r_lnk.returncode, (inst_dir / "inferyard.exe").exists(), studio_cli.is_file()), (0, False, True))
            r_same = _run_ps1(["-InstallDir", str(studio_bin), "-DownloadBase", srv.base_url, "-LinkStudio", "-StudioCli", str(studio_cli)], env_overrides={"INFERYARD_SKIP_USER_PATH_MUTATION": "1"}, local_app_data=lad)
            self.assertEqual((r_same.returncode, studio_cli.read_bytes(), srv.requests), (0, b"MZ-studio", []))

            r_frc = _run_ps1(["-Version", ver, "-InstallDir", str(root / "forced"), "-DownloadBase", srv.base_url, "-ForceStandalone"], env_overrides={"INFERYARD_STUDIO_CLI": str(studio_cli)}, local_app_data=lad)
            self.assertEqual((r_frc.returncode, (root / "forced/inferyard.exe").read_bytes()), (0, payload))

    def test_r2_primary_fallbacks_and_bypasses(self) -> None:
        ver, asset, payload = "0.0.71", "inferyard-v0.0.71-windows-amd64.exe", b"MZ-r2"
        sums = f"{_sha256(payload)}  {asset}\r\n".encode()
        manifest = json.dumps({"tag_name": f"v{ver}", "draft": False, "prerelease": False, "assets": []}).encode()
        gh_routes = {f"/evolocal/inferyard/releases/tag/v{ver}": b"ok", f"/evolocal/inferyard/releases/download/v{ver}/SHA256SUMS": sums, f"/evolocal/inferyard/releases/download/v{ver}/{asset}": payload}

        with _FixtureServer({"/latest.json": manifest, f"/releases/v{ver}/SHA256SUMS": sums, f"/releases/v{ver}/{asset}": payload}) as r2, _FixtureServer({}) as gh, tempfile.TemporaryDirectory() as tmp:
            r = _run_ps1(["-InstallDir", str(Path(tmp) / "b")], env_overrides={"INFERYARD_UPDATE_BASE": r2.base_url, "INFERYARD_GITHUB_BASE": gh.base_url}, local_app_data=Path(tmp) / "lad")
            self.assertEqual((r.returncode, (Path(tmp) / "b/inferyard.exe").read_bytes(), gh.requests), (0, payload, []))

        for label, r2_r, r2_st in (("bad_manifest", {"/latest.json": json.dumps({"tag_name": f"v{ver}", "draft": True}).encode()}, {}), ("r2_corrupt", {f"/releases/v{ver}/SHA256SUMS": sums, f"/releases/v{ver}/{asset}": b"corrupt"}, {}), ("r2_500", {f"/releases/v{ver}/SHA256SUMS": sums}, {f"/releases/v{ver}/{asset}": 500})):
            with self.subTest(case=label), _FixtureServer(r2_r, status_codes=r2_st) as r2, _FixtureServer(gh_routes, redirects={"/evolocal/inferyard/releases/latest": f"/evolocal/inferyard/releases/tag/v{ver}"}) as gh, tempfile.TemporaryDirectory() as tmp:
                args = ["-InstallDir", str(Path(tmp) / "b")] if label == "bad_manifest" else ["-Version", ver, "-InstallDir", str(Path(tmp) / "b")]
                r = _run_ps1(args, env_overrides={"INFERYARD_UPDATE_BASE": r2.base_url, "INFERYARD_GITHUB_BASE": gh.base_url}, local_app_data=Path(tmp) / "lad")
                self.assertEqual((r.returncode, (Path(tmp) / "b/inferyard.exe").read_bytes()), (0, payload), msg=r.stderr)

        with _FixtureServer({}) as fail_ov, _FixtureServer({f"/releases/v{ver}/SHA256SUMS": sums, f"/releases/v{ver}/{asset}": payload}) as r2, _FixtureServer({f"/other/fork/releases/tag/v{ver}": b"ok", f"/other/fork/releases/download/v{ver}/SHA256SUMS": sums, f"/other/fork/releases/download/v{ver}/{asset}": payload}, redirects={"/other/fork/releases/latest": f"/other/fork/releases/tag/v{ver}"}) as gh, tempfile.TemporaryDirectory() as tmp:
            r_ov = _run_ps1(["-Version", ver, "-InstallDir", str(Path(tmp) / "b1"), "-DownloadBase", fail_ov.base_url], env_overrides={"INFERYARD_UPDATE_BASE": r2.base_url, "INFERYARD_GITHUB_BASE": gh.base_url})
            self.assertNotEqual(r_ov.returncode, 0)
            self.assertEqual((r2.requests, gh.requests), ([], []))
            r_fk = _run_ps1(["-Repo", "other/fork", "-InstallDir", str(Path(tmp) / "b2")], env_overrides={"INFERYARD_UPDATE_BASE": r2.base_url, "INFERYARD_GITHUB_BASE": gh.base_url})
            self.assertEqual((r_fk.returncode, r2.requests, (Path(tmp) / "b2/inferyard.exe").read_bytes()), (0, [], payload))


if __name__ == "__main__":
    unittest.main()
