"""Unit and local-HTTP integration tests for scripts/install.sh (standalone for sparse checkout)."""

from __future__ import annotations

import hashlib
import json
import os
import platform
import stat
import subprocess
import sys
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from types import TracebackType
from typing import Self

SCRIPTS_DIR = Path(__file__).resolve().parent
INSTALL_SH = SCRIPTS_DIR / "install.sh"
INSTALL_PS1 = SCRIPTS_DIR / "install.ps1"


def _host_asset_name(version: str) -> str:
    sys_name, machine = platform.system().lower(), platform.machine().lower()
    if sys_name not in {"darwin", "linux"}:
        raise unittest.SkipTest(f"Unsupported host OS: {sys_name}")
    arch = "arm64" if machine in {"arm64", "aarch64"} else "amd64" if machine in {"x86_64", "amd64"} else ""
    if not arch:
        raise unittest.SkipTest(f"Unsupported host arch: {machine}")
    return f"inferyard-v{version}-{sys_name}-{arch}"


class _FixtureServer:
    def __init__(
        self, routes: dict[str, bytes], *, redirects: dict[str, str] | None = None, status_codes: dict[str, int] | None = None
    ) -> None:
        self.routes, self.redirects, self.status_codes = dict(routes), dict(redirects or {}), dict(status_codes or {})
        self.requests: list[str] = []
        outer = self

        class _H(BaseHTTPRequestHandler):
            def do_GET(self) -> None:
                outer.requests.append(self.path)
                if (loc := outer.redirects.get(self.path)) is not None:
                    self.send_response(302); self.send_header("Location", loc); self.end_headers(); return
                if (st := outer.status_codes.get(self.path)) is not None:
                    self.send_response(st); self.end_headers(); return
                if (body := outer.routes.get(self.path)) is None:
                    self.send_response(404); self.end_headers(); return
                self.send_response(200); self.send_header("Content-Type", "application/octet-stream")
                self.send_header("Content-Length", str(len(body))); self.end_headers(); self.wfile.write(body)

            def log_message(self, format: str, *args: str | int | float | bool | None) -> None:
                del format, args

        self._server = ThreadingHTTPServer(("127.0.0.1", 0), _H)
        self._thread = threading.Thread(target=self._server.serve_forever, daemon=True)

    @property
    def base_url(self) -> str:
        host, port = self._server.server_address
        return f"http://{host}:{port}"

    def __enter__(self) -> Self:
        self._thread.start(); return self

    def __exit__(self, _t: type[BaseException] | None, _v: BaseException | None, _tb: TracebackType | None) -> None:
        self._server.shutdown(); self._server.server_close(); self._thread.join(timeout=5)


def _write_exec(path: Path, payload: bytes) -> Path:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(payload)
    path.chmod(0o755)
    return path


def _run_install_sh(args: list[str], *, env_overrides: dict[str, str] | None = None, cwd: Path | str | None = None) -> subprocess.CompletedProcess[str]:
    env = {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "HOME": os.environ.get("HOME", "/tmp"), "INFERYARD_IGNORE_SYSTEM_STUDIO": "1"}
    if env_overrides:
        env.update(env_overrides)
    return subprocess.run(["sh", str(INSTALL_SH), *args], cwd=str(cwd) if cwd else None, env=env, text=True, capture_output=True, timeout=30, check=False)


def _sha256(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


@unittest.skipIf(sys.platform == "win32", "POSIX sh installer tests run on macOS/Linux")
class TestInstallSh(unittest.TestCase):
    def test_syntax_and_hosted_urls(self) -> None:
        for shell in ("bash", "sh"):
            res = subprocess.run([shell, "-n", str(INSTALL_SH)], text=True, capture_output=True, timeout=10, check=False)
            self.assertEqual(res.returncode, 0, msg=res.stderr)
        help_res = _run_install_sh(["--help"])
        self.assertEqual(help_res.returncode, 0)
        self.assertIn("https://updates.evolocal.ai/install.sh", help_res.stdout)
        self.assertIn("default: evolocal/inferyard", help_res.stdout)
        ps1 = INSTALL_PS1.read_text(encoding="utf-8")
        self.assertIn("https://updates.evolocal.ai/install.ps1", ps1)
        self.assertIn("'evolocal/inferyard'", ps1)

    def test_install_checksum_permissions_path_hint_dash_dir_and_duplicate_sums(self) -> None:
        ver, payload = "0.0.49", b"#!/bin/sh\necho 'inferyard 0.0.49'\n"
        asset, digest = _host_asset_name(ver), _sha256(payload)
        sums = f"{'0' * 64}  other\n{digest.upper()}  *{asset}\r\n{digest}  ./{asset}\n".encode()
        with _FixtureServer({f"/{asset}": payload, "/SHA256SUMS": sums}) as srv, tempfile.TemporaryDirectory() as tmp:
            bin_dir = Path(tmp) / "my bin"
            r1 = _run_install_sh(["--version", f"v{ver}", "--dir", str(bin_dir)], env_overrides={"INFERYARD_DOWNLOAD_BASE": srv.base_url})
            self.assertEqual(r1.returncode, 0, msg=r1.stderr)
            inst = bin_dir / "inferyard"
            self.assertEqual((inst.read_bytes(), stat.S_IMODE(inst.stat().st_mode)), (payload, 0o755))
            self.assertEqual([p.name for p in bin_dir.iterdir()], ["inferyard"])
            self.assertIn(f'export PATH="{bin_dir}:$PATH"', r1.stdout)

            r2 = _run_install_sh(["--version", ver, "--dir", str(bin_dir)], env_overrides={"INFERYARD_DOWNLOAD_BASE": srv.base_url, "PATH": f"{bin_dir}:{os.environ.get('PATH', '/usr/bin:/bin')}"})
            self.assertEqual(r2.returncode, 0)
            self.assertNotIn("Add ", r2.stdout)

            # Dash-prefixed --dir handled safely via `--`.
            r3 = _run_install_sh(["--version", ver, "--dir", "-dashbin"], env_overrides={"INFERYARD_DOWNLOAD_BASE": srv.base_url}, cwd=tmp)
            self.assertEqual(r3.returncode, 0, msg=r3.stderr)
            self.assertEqual((Path(tmp) / "-dashbin/inferyard").read_bytes(), payload)

            # Existing directory at target fails cleanly.
            block = Path(tmp) / "blk/inferyard"
            block.mkdir(parents=True)
            r4 = _run_install_sh(["--version", ver, "--dir", str(block.parent)], env_overrides={"INFERYARD_DOWNLOAD_BASE": srv.base_url})
            self.assertNotEqual(r4.returncode, 0)
            self.assertIn("existing directory", r4.stderr.lower())

    def test_checksum_and_input_rejections(self) -> None:
        ver, asset = "0.0.49", _host_asset_name("0.0.49")
        payload = b"#!/bin/sh\necho ok\n"
        good = _sha256(payload)
        for label, sums_bytes, needle in (
            ("mismatch", f"{'a' * 64}  {asset}\n".encode(), "checksum mismatch"),
            ("missing", f"{'b' * 64}  unrelated\n".encode(), "missing sha-256 entry"),
            ("conflict", f"{good}  *{asset}\r\n{'f' * 64}  ./{asset}\n".encode(), "conflicting sha-256"),
        ):
            with self.subTest(case=label), _FixtureServer({f"/{asset}": payload, "/SHA256SUMS": sums_bytes}) as srv, tempfile.TemporaryDirectory() as tmp:
                bin_dir = Path(tmp) / "bin"
                bin_dir.mkdir()
                existing = bin_dir / "inferyard"
                existing.write_bytes(b"original")
                res = _run_install_sh(["--version", ver, "--dir", str(bin_dir)], env_overrides={"INFERYARD_DOWNLOAD_BASE": srv.base_url})
                self.assertNotEqual(res.returncode, 0)
                self.assertIn(needle, res.stderr.lower())
                self.assertEqual(existing.read_bytes(), b"original")

        with _FixtureServer({}) as srv, tempfile.TemporaryDirectory() as tmp:
            for bad_ver in ("0.0.49; echo x", "../0.0.49", "0.0.49-rc1", "0.0.49\n0.0.50", "1.2", "1.2.3.4", "vv0.0.49"):
                res = _run_install_sh(["--version", bad_ver, "--dir", tmp], env_overrides={"INFERYARD_DOWNLOAD_BASE": srv.base_url})
                self.assertNotEqual(res.returncode, 0)
                self.assertIn("invalid version", res.stderr.lower())
            for bad_repo in ("../evil", "owner/repo?x=1", "one-part", "a/b/c"):
                res = _run_install_sh(["--version", ver, "--repo", bad_repo])
                self.assertNotEqual(res.returncode, 0)
                self.assertIn("invalid repository", res.stderr.lower())
            for bad_url in ("http://example.com/r", "http://127.0.0.1@example.com/r", "http://localhost.evil.com/r", "ftp://updates.evolocal.ai/r", "https://updates.evolocal.ai/a\nb"):
                res = _run_install_sh(["--version", ver, "--download-base", bad_url])
                self.assertNotEqual(res.returncode, 0)
                self.assertIn("invalid download base url", res.stderr.lower())
            self.assertEqual(srv.requests, [])

    def test_studio_detection_link_studio_force_standalone_and_dangling_symlink(self) -> None:
        ver, asset = "0.0.60", _host_asset_name("0.0.60")
        payload = b"#!/bin/sh\necho standalone\n"
        sums = f"{_sha256(payload)}  {asset}\n".encode()
        with _FixtureServer({f"/{asset}": payload, "/SHA256SUMS": sums}) as srv, tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            studio_cli = _write_exec(root / "InferYard Studio.app/Contents/MacOS/inferyard", b"#!/bin/sh\necho studio\n")
            _write_exec(studio_cli.parent / "inferyard-studio", b"gui")
            bin_dir = root / "local bin"

            # Mutually exclusive flags rejected before network.
            r_mx = _run_install_sh(["--dir", str(bin_dir), "--link-studio", "--force-standalone"], env_overrides={"INFERYARD_DOWNLOAD_BASE": srv.base_url})
            self.assertNotEqual(r_mx.returncode, 0)
            self.assertIn("mutually exclusive", r_mx.stderr.lower())

            # Studio detected refuses standalone install.
            r_ref = _run_install_sh(["--version", ver, "--dir", str(bin_dir)], env_overrides={"INFERYARD_DOWNLOAD_BASE": srv.base_url, "INFERYARD_STUDIO_CLI": str(studio_cli)})
            self.assertNotEqual(r_ref.returncode, 0)
            self.assertIn("--link-studio", r_ref.stderr)

            # --link-studio canonicalizes relative path and replaces stale standalone atomically.
            bin_dir.mkdir()
            (bin_dir / "inferyard").write_bytes(b"old")
            r_lnk = _run_install_sh(["--dir", str(bin_dir), "--link-studio", "--studio-cli", "./InferYard Studio.app/Contents/MacOS/inferyard"], env_overrides={"INFERYARD_DOWNLOAD_BASE": srv.base_url}, cwd=root)
            self.assertEqual(r_lnk.returncode, 0, msg=r_lnk.stderr)
            self.assertEqual(os.readlink(bin_dir / "inferyard"), str(studio_cli.resolve()))

            # Existing live symlink to Studio is also detected without env override.
            r_live = _run_install_sh(["--version", ver, "--dir", str(bin_dir)], env_overrides={"INFERYARD_DOWNLOAD_BASE": srv.base_url})
            self.assertNotEqual(r_live.returncode, 0)

            # Co-located binary beside inferyard-studio is preserved without self-symlink & refuses overwrite.
            coloc = root / "colocated"
            coloc_cli = _write_exec(coloc / "inferyard", b"#!/bin/sh\necho coloc\n")
            _write_exec(coloc / "inferyard-studio", b"gui")
            r_col_ref = _run_install_sh(["--version", ver, "--dir", str(coloc)], env_overrides={"INFERYARD_DOWNLOAD_BASE": srv.base_url})
            self.assertNotEqual(r_col_ref.returncode, 0)
            r_col_lnk = _run_install_sh(["--dir", str(coloc), "--link-studio"], env_overrides={"INFERYARD_DOWNLOAD_BASE": srv.base_url})
            self.assertEqual(r_col_lnk.returncode, 0, msg=r_col_lnk.stderr)
            self.assertTrue(coloc_cli.is_file() and not coloc_cli.is_symlink())
            self.assertEqual(srv.requests, [])

            # --force-standalone overrides detected Studio.
            r_force = _run_install_sh(["--version", ver, "--dir", str(root / "forced"), "--force-standalone"], env_overrides={"INFERYARD_DOWNLOAD_BASE": srv.base_url, "INFERYARD_STUDIO_CLI": str(studio_cli)})
            self.assertEqual(r_force.returncode, 0, msg=r_force.stderr)
            self.assertEqual((root / "forced/inferyard").read_bytes(), payload)

            # Dangling symlink recovered cleanly.
            dang_dir = root / "dangling"
            dang_dir.mkdir()
            (dang_dir / "inferyard").symlink_to(root / "missing/inferyard")
            r_rec = _run_install_sh(["--version", ver, "--dir", str(dang_dir)], env_overrides={"INFERYARD_DOWNLOAD_BASE": srv.base_url})
            self.assertEqual(r_rec.returncode, 0, msg=r_rec.stderr)
            self.assertFalse((dang_dir / "inferyard").is_symlink())
            self.assertEqual((dang_dir / "inferyard").read_bytes(), payload)

    def test_r2_manifest_primary_awk_fallback_and_github_fallbacks(self) -> None:
        ver, asset = "0.0.71", _host_asset_name("0.0.71")
        payload = b"#!/bin/sh\necho r2\n"
        sums = f"{_sha256(payload)}  {asset}\n".encode()
        pretty = json.dumps({"assets": [{"name": "x", "tag_name": "v9.9.9"}], "body": 'Mentions "tag_name": "v8.8.8", "draft": true, C:\\tmp\\', "tag_name": f"v{ver}", "draft": False, "prerelease": False}, indent=2).encode()
        compact = json.dumps({"tag_name": f"v{ver}", "draft": False, "prerelease": False}, separators=(",", ":")).encode()

        # Verify both pretty/compact manifests AND awk-only fallback when jq/python3 are absent from PATH.
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            awk_bin = root / "awk-only-bin"
            awk_bin.mkdir()
            for tool in ("sh", "awk", "curl", "mktemp", "rm", "mkdir", "cp", "chmod", "mv", "uname", "dirname", "basename", "readlink", "sha256sum", "shasum"):
                for pdir in ("/usr/bin", "/bin"):
                    cand = Path(pdir) / tool
                    if cand.exists() and not (awk_bin / tool).exists():
                        (awk_bin / tool).symlink_to(cand)

            for label, mbytes, custom_path in (("pretty", pretty, None), ("compact", compact, None), ("awk_fallback", pretty, str(awk_bin))):
                with self.subTest(fmt=label), _FixtureServer({"/latest.json": mbytes, f"/releases/v{ver}/SHA256SUMS": sums, f"/releases/v{ver}/{asset}": payload}) as r2, _FixtureServer({}) as gh:
                    bdir = root / f"bin-{label}"
                    env = {"INFERYARD_UPDATE_BASE": r2.base_url, "INFERYARD_GITHUB_BASE": gh.base_url}
                    if custom_path:
                        env["PATH"] = custom_path
                    res = _run_install_sh(["--dir", str(bdir)], env_overrides=env)
                    self.assertEqual(res.returncode, 0, msg=res.stderr)
                    self.assertEqual((bdir / "inferyard").read_bytes(), payload)
                    self.assertEqual(gh.requests, [])

        # Bad/draft/prerelease manifests fall back to GitHub redirect.
        bad_manifests: list[tuple[str, dict[str, bytes]]] = [
            ("404", {}), ("html", {"/latest.json": b"<html>502</html>"}),
            ("no_v", {"/latest.json": json.dumps({"tag_name": ver}).encode()}),
            ("rc", {"/latest.json": json.dumps({"tag_name": f"v{ver}-rc1"}).encode()}),
            ("draft", {"/latest.json": json.dumps({"tag_name": f"v{ver}", "draft": True}).encode()}),
            ("pre", {"/latest.json": json.dumps({"tag_name": f"v{ver}", "prerelease": True}).encode()}),
        ]
        gh_routes = {f"/evolocal/inferyard/releases/tag/v{ver}": b"ok", f"/evolocal/inferyard/releases/download/v{ver}/SHA256SUMS": sums, f"/evolocal/inferyard/releases/download/v{ver}/{asset}": payload}
        for label, r2_routes in bad_manifests:
            with self.subTest(bad_manifest=label), _FixtureServer(r2_routes) as r2, _FixtureServer(gh_routes, redirects={"/evolocal/inferyard/releases/latest": f"/evolocal/inferyard/releases/tag/v{ver}"}) as gh, tempfile.TemporaryDirectory() as tmp:
                res = _run_install_sh(["--dir", tmp], env_overrides={"INFERYARD_UPDATE_BASE": r2.base_url, "INFERYARD_GITHUB_BASE": gh.base_url})
                self.assertEqual(res.returncode, 0, msg=res.stderr)
                self.assertEqual((Path(tmp) / "inferyard").read_bytes(), payload)
                self.assertIn("/evolocal/inferyard/releases/latest", gh.requests)

        # R2 download/checksum failures fall back to GitHub Releases.
        dl_cases = (
            ("r2_404", {}, {}, "Primary download mirror unavailable"),
            ("r2_500", {f"/releases/v{ver}/SHA256SUMS": sums}, {f"/releases/v{ver}/{asset}": 500}, "Primary download mirror unavailable"),
            ("r2_corrupt", {f"/releases/v{ver}/SHA256SUMS": sums, f"/releases/v{ver}/{asset}": b"corrupt"}, {}, "SHA-256 checksum mismatch"),
            ("r2_bad_sums", {f"/releases/v{ver}/SHA256SUMS": f"{'a'*64}  {asset}\n".encode(), f"/releases/v{ver}/{asset}": payload}, {}, "SHA-256 checksum mismatch"),
        )
        for label, r2_r, r2_st, warn in dl_cases:
            with self.subTest(dl_fallback=label), _FixtureServer(r2_r, status_codes=r2_st) as r2, _FixtureServer(gh_routes) as gh, tempfile.TemporaryDirectory() as tmp:
                res = _run_install_sh(["--version", ver, "--dir", tmp], env_overrides={"INFERYARD_UPDATE_BASE": r2.base_url, "INFERYARD_GITHUB_BASE": gh.base_url})
                self.assertEqual(res.returncode, 0, msg=res.stderr)
                self.assertIn(warn, res.stderr)
                self.assertEqual((Path(tmp) / "inferyard").read_bytes(), payload)

        # Explicit --download-base and custom --repo bypass R2/fallback.
        with _FixtureServer({}) as fail_ov, _FixtureServer({f"/releases/v{ver}/SHA256SUMS": sums, f"/releases/v{ver}/{asset}": payload}) as r2, _FixtureServer({f"/other/fork/releases/tag/v{ver}": b"ok", f"/other/fork/releases/download/v{ver}/SHA256SUMS": sums, f"/other/fork/releases/download/v{ver}/{asset}": payload}, redirects={"/other/fork/releases/latest": f"/other/fork/releases/tag/v{ver}"}) as gh, tempfile.TemporaryDirectory() as tmp:
            r_ov = _run_install_sh(["--version", ver, "--dir", tmp, "--download-base", fail_ov.base_url], env_overrides={"INFERYARD_UPDATE_BASE": r2.base_url, "INFERYARD_GITHUB_BASE": gh.base_url})
            self.assertNotEqual(r_ov.returncode, 0)
            self.assertEqual((r2.requests, gh.requests), ([], []))
            r_fk = _run_install_sh(["--repo", "other/fork", "--dir", tmp], env_overrides={"INFERYARD_UPDATE_BASE": r2.base_url, "INFERYARD_GITHUB_BASE": gh.base_url})
            self.assertEqual((r_fk.returncode, r2.requests), (0, []))
            self.assertEqual((Path(tmp) / "inferyard").read_bytes(), payload)


if __name__ == "__main__":
    unittest.main()
