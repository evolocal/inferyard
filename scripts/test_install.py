"""Unit and local-HTTP integration tests for scripts/install.sh and scripts/install.ps1."""

from __future__ import annotations

import hashlib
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
    sys_name = platform.system().lower()
    if sys_name == "darwin":
        os_name = "darwin"
    elif sys_name == "linux":
        os_name = "linux"
    else:
        raise unittest.SkipTest(f"Unsupported host OS for install.sh test: {sys_name}")

    machine = platform.machine().lower()
    if machine in {"arm64", "aarch64"}:
        arch = "arm64"
    elif machine in {"x86_64", "amd64"}:
        arch = "amd64"
    else:
        raise unittest.SkipTest(f"Unsupported host arch for install.sh test: {machine}")

    return f"inferyard-v{version}-{os_name}-{arch}"


class _FixtureServer:
    """Ephemeral loopback HTTP server serving release assets and SHA256SUMS."""

    def __init__(self, routes: dict[str, bytes]) -> None:
        self.routes = dict(routes)
        self.requests: list[str] = []
        outer = self

        class _Handler(BaseHTTPRequestHandler):
            def do_GET(self) -> None:
                outer.requests.append(self.path)
                body = outer.routes.get(self.path)
                if body is None:
                    self.send_response(404)
                    self.end_headers()
                    return
                self.send_response(200)
                self.send_header("Content-Type", "application/octet-stream")
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def log_message(
                self, format: str, *args: str | int | float | BaseException | None
            ) -> None:
                return

        self._server = ThreadingHTTPServer(("127.0.0.1", 0), _Handler)
        self._thread = threading.Thread(target=self._server.serve_forever, daemon=True)

    @property
    def base_url(self) -> str:
        host, port = self._server.server_address
        return f"http://{host}:{port}"

    def __enter__(self) -> Self:
        self._thread.start()
        return self

    def __exit__(
        self,
        _exc_type: type[BaseException] | None,
        _exc_val: BaseException | None,
        _exc_tb: TracebackType | None,
    ) -> None:
        self._server.shutdown()
        self._server.server_close()
        self._thread.join(timeout=5)


def _write_exec(path: Path, payload: bytes) -> Path:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(payload)
    path.chmod(0o755)
    return path


def _run_install_sh(
    args: list[str],
    *,
    env_overrides: dict[str, str] | None = None,
    cwd: Path | str | None = None,
) -> subprocess.CompletedProcess[str]:
    env = {
        "PATH": os.environ.get("PATH", "/usr/bin:/bin"),
        "HOME": os.environ.get("HOME", "/tmp"),
        "INFERYARD_IGNORE_SYSTEM_STUDIO": "1",
    }
    if env_overrides:
        env.update(env_overrides)
    return subprocess.run(
        ["sh", str(INSTALL_SH), *args],
        cwd=str(cwd) if cwd is not None else None,
        env=env,
        text=True,
        capture_output=True,
        timeout=30,
        check=False,
    )


@unittest.skipIf(sys.platform == "win32", "POSIX sh installer tests run on macOS/Linux")
class TestInstallSh(unittest.TestCase):
    def test_bash_and_sh_syntax_check(self) -> None:
        for shell in ("bash", "sh"):
            res = subprocess.run(
                [shell, "-n", str(INSTALL_SH)],
                text=True,
                capture_output=True,
                timeout=10,
                check=False,
            )
            self.assertEqual(res.returncode, 0, msg=f"{shell} -n failed: {res.stderr}")

    def test_default_repo_and_hosted_install_urls(self) -> None:
        res = _run_install_sh(["--help"])
        self.assertEqual(res.returncode, 0, msg=res.stderr)
        self.assertIn("https://updates.evolocal.ai/install.sh", res.stdout)
        self.assertIn("default: evolocal/inferyard", res.stdout)
        self.assertNotIn("sunny0826", res.stdout)

        ps1_text = INSTALL_PS1.read_text(encoding="utf-8")
        self.assertIn("https://updates.evolocal.ai/install.ps1", ps1_text)
        self.assertIn("'evolocal/inferyard'", ps1_text)
        self.assertNotIn("sunny0826", ps1_text)

    def test_successful_install_verifies_checksum_and_permissions(self) -> None:
        version = "0.0.49"
        asset = _host_asset_name(version)
        payload = b"#!/bin/sh\necho 'inferyard 0.0.49'\n"
        digest = hashlib.sha256(payload).hexdigest()
        sums = (
            f"{'0' * 64}  inferyard-v{version}-other-arch\n"
            f"{digest.upper()}  *{asset}\r\n"
        ).encode()

        with (
            _FixtureServer({f"/{asset}": payload, "/SHA256SUMS": sums}) as srv,
            tempfile.TemporaryDirectory() as tmp,
        ):
            bin_dir = Path(tmp) / "my bin"
            res = _run_install_sh(
                ["--version", f"v{version}", "--dir", str(bin_dir)],
                env_overrides={"INFERYARD_DOWNLOAD_BASE": srv.base_url},
            )
            self.assertEqual(res.returncode, 0, msg=f"stderr={res.stderr}\nstdout={res.stdout}")
            installed = bin_dir / "inferyard"
            self.assertTrue(installed.is_file())
            self.assertEqual(installed.read_bytes(), payload)
            mode = stat.S_IMODE(installed.stat().st_mode)
            self.assertEqual(mode, 0o755)
            self.assertEqual([p.name for p in bin_dir.iterdir()], ["inferyard"])
            self.assertIn(f'export PATH="{bin_dir}:$PATH"', res.stdout)

            # Re-running with bin_dir already on PATH suppresses the PATH hint.
            res2 = _run_install_sh(
                ["--version", version, "--dir", str(bin_dir)],
                env_overrides={
                    "INFERYARD_DOWNLOAD_BASE": srv.base_url,
                    "PATH": f"{bin_dir}:{os.environ.get('PATH', '/usr/bin:/bin')}",
                },
            )
            self.assertEqual(res2.returncode, 0, msg=res2.stderr)
            self.assertNotIn("Add ", res2.stdout)

    def test_checksum_mismatch_refuses_install_and_preserves_existing_binary(self) -> None:
        version = "0.0.49"
        asset = _host_asset_name(version)
        payload = b"corrupted-binary-payload"
        wrong_digest = "a" * 64
        sums = f"{wrong_digest}  {asset}\n".encode()

        with (
            _FixtureServer({f"/{asset}": payload, "/SHA256SUMS": sums}) as srv,
            tempfile.TemporaryDirectory() as tmp,
        ):
            bin_dir = Path(tmp) / "bin"
            bin_dir.mkdir(parents=True)
            existing = bin_dir / "inferyard"
            existing.write_bytes(b"original-good-binary")

            res = _run_install_sh(
                ["--version", version, "--dir", str(bin_dir)],
                env_overrides={"INFERYARD_DOWNLOAD_BASE": srv.base_url},
            )
            self.assertNotEqual(res.returncode, 0)
            self.assertIn("checksum mismatch", res.stderr.lower())
            self.assertEqual(existing.read_bytes(), b"original-good-binary")
            self.assertEqual([p.name for p in bin_dir.iterdir()], ["inferyard"])

    def test_missing_checksum_entry_refuses_install(self) -> None:
        version = "0.0.49"
        asset = _host_asset_name(version)
        payload = b"fake-binary"
        sums = f"{'b' * 64}  unrelated-asset\n".encode()

        with (
            _FixtureServer({f"/{asset}": payload, "/SHA256SUMS": sums}) as srv,
            tempfile.TemporaryDirectory() as tmp,
        ):
            bin_dir = Path(tmp) / "bin"
            res = _run_install_sh(
                ["--version", version, "--dir", str(bin_dir)],
                env_overrides={"INFERYARD_DOWNLOAD_BASE": srv.base_url},
            )
            self.assertNotEqual(res.returncode, 0)
            self.assertIn("missing sha-256 entry", res.stderr.lower())
            self.assertFalse((bin_dir / "inferyard").exists())

    def test_invalid_version_injection_is_rejected_before_network(self) -> None:
        bad_versions = [
            "0.0.49; echo pwned",
            "../0.0.49",
            "0.0.49-rc1",
            "0.0.49\n0.0.50",
            "1.2",
            "1.2.3.4",
            "vv0.0.49",
        ]
        with _FixtureServer({}) as srv:
            with tempfile.TemporaryDirectory() as tmp:
                for bad in bad_versions:
                    with self.subTest(version=bad):
                        res = _run_install_sh(
                            ["--version", bad, "--dir", tmp],
                            env_overrides={"INFERYARD_DOWNLOAD_BASE": srv.base_url},
                        )
                        self.assertNotEqual(res.returncode, 0)
                        self.assertIn("invalid version", res.stderr.lower())
            self.assertEqual(srv.requests, [])

    def test_invalid_repo_is_rejected(self) -> None:
        for bad_repo in ("../evil", "owner/repo?x=1", "just-one-part", "a/b/c"):
            with self.subTest(repo=bad_repo):
                res = _run_install_sh(["--version", "0.0.49", "--repo", bad_repo])
                self.assertNotEqual(res.returncode, 0)
                self.assertIn("invalid repository", res.stderr.lower())

    def test_existing_directory_at_destination_fails(self) -> None:
        version = "0.0.49"
        asset = _host_asset_name(version)
        payload = b"#!/bin/sh\necho 'ok'\n"
        digest = hashlib.sha256(payload).hexdigest()
        sums = f"{digest}  {asset}\n".encode()

        with (
            _FixtureServer({f"/{asset}": payload, "/SHA256SUMS": sums}) as srv,
            tempfile.TemporaryDirectory() as tmp,
        ):
            bin_dir = Path(tmp) / "bin"
            blocking_dir = bin_dir / "inferyard"
            blocking_dir.mkdir(parents=True)
            res = _run_install_sh(
                ["--version", version, "--dir", str(bin_dir)],
                env_overrides={"INFERYARD_DOWNLOAD_BASE": srv.base_url},
            )
            self.assertNotEqual(res.returncode, 0)
            self.assertIn("existing directory", res.stderr.lower())
            self.assertTrue(blocking_dir.is_dir())
            self.assertEqual(list(blocking_dir.iterdir()), [])

    def test_studio_detected_refuses_duplicate_standalone_without_network(self) -> None:
        with _FixtureServer({}) as srv, tempfile.TemporaryDirectory() as tmp:
            studio_dir = Path(tmp) / "InferYard Studio.app" / "Contents" / "MacOS"
            studio_dir.mkdir(parents=True)
            studio_cli = studio_dir / "inferyard"
            studio_cli.write_bytes(b"#!/bin/sh\necho studio\n")
            studio_cli.chmod(0o755)
            (studio_dir / "inferyard-studio").write_bytes(b"stub")

            bin_dir = Path(tmp) / "bin"
            res = _run_install_sh(
                ["--version", "0.0.60", "--dir", str(bin_dir)],
                env_overrides={
                    "INFERYARD_DOWNLOAD_BASE": srv.base_url,
                    "INFERYARD_STUDIO_CLI": str(studio_cli),
                },
            )
            self.assertNotEqual(res.returncode, 0)
            self.assertIn(str(studio_cli.resolve()), res.stderr)
            self.assertIn("--link-studio", res.stderr)
            self.assertIn("--force-standalone", res.stderr)
            self.assertFalse((bin_dir / "inferyard").exists())
            self.assertEqual(srv.requests, [])

            # Also detect existing live symlink pointing to a Studio binary (Linux/macOS layout).
            bin_dir.mkdir(parents=True)
            existing_link = bin_dir / "inferyard"
            existing_link.symlink_to(studio_cli)
            res2 = _run_install_sh(
                ["--version", "0.0.60", "--dir", str(bin_dir)],
                env_overrides={"INFERYARD_DOWNLOAD_BASE": srv.base_url},
            )
            self.assertNotEqual(res2.returncode, 0)
            self.assertIn("--link-studio", res2.stderr)
            self.assertEqual(srv.requests, [])

    def test_link_studio_creates_atomic_symlink_without_network(self) -> None:
        with _FixtureServer({}) as srv, tempfile.TemporaryDirectory() as tmp:
            studio_dir = Path(tmp) / "Studio Dir"
            studio_dir.mkdir(parents=True)
            studio_cli = studio_dir / "inferyard"
            studio_cli.write_bytes(b"#!/bin/sh\necho studio\n")
            studio_cli.chmod(0o755)

            bin_dir = Path(tmp) / "local bin"
            bin_dir.mkdir(parents=True)
            # Pre-seed a stale standalone binary that --link-studio replaces atomically.
            target = bin_dir / "inferyard"
            target.write_bytes(b"old-standalone")

            res = _run_install_sh(
                ["--dir", str(bin_dir), "--link-studio", "--studio-cli", str(studio_cli)],
                env_overrides={"INFERYARD_DOWNLOAD_BASE": srv.base_url},
            )
            self.assertEqual(res.returncode, 0, msg=f"stderr={res.stderr}\nstdout={res.stdout}")
            self.assertTrue(target.is_symlink())
            self.assertEqual(os.readlink(target), str(studio_cli.resolve()))
            self.assertEqual([p.name for p in bin_dir.iterdir()], ["inferyard"])
            self.assertIn(f'export PATH="{bin_dir}:$PATH"', res.stdout)
            self.assertEqual(srv.requests, [])

    def test_link_studio_canonicalizes_relative_studio_cli_path(self) -> None:
        with _FixtureServer({}) as srv, tempfile.TemporaryDirectory() as tmp:
            studio_cli = _write_exec(
                Path(tmp) / "probe" / "studio" / "inferyard", b"#!/bin/sh\necho studio-rel\n"
            )
            other_dir = Path(tmp) / "other bin"
            res = _run_install_sh(
                ["--dir", str(other_dir), "--link-studio", "--studio-cli", "./probe/studio/inferyard"],
                env_overrides={"INFERYARD_DOWNLOAD_BASE": srv.base_url},
                cwd=tmp,
            )
            self.assertEqual(res.returncode, 0, msg=f"stderr={res.stderr}\nstdout={res.stdout}")
            target = other_dir / "inferyard"
            self.assertTrue(target.is_symlink())
            link_target = os.readlink(target)
            self.assertTrue(os.path.isabs(link_target), msg=f"expected absolute link: {link_target}")
            self.assertEqual(link_target, str(studio_cli.resolve()))
            self.assertTrue(os.access(target, os.X_OK))
            run = subprocess.run([str(target)], cwd=str(other_dir), text=True, capture_output=True, check=False)
            self.assertEqual((run.returncode, run.stdout.strip()), (0, "studio-rel"), msg=run.stderr)

            env_dir = Path(tmp) / "env-bin"
            res2 = _run_install_sh(
                ["--dir", str(env_dir), "--link-studio"],
                env_overrides={
                    "INFERYARD_DOWNLOAD_BASE": srv.base_url,
                    "INFERYARD_STUDIO_CLI": "./probe/studio/inferyard",
                },
                cwd=tmp,
            )
            self.assertEqual(res2.returncode, 0, msg=f"stderr={res2.stderr}\nstdout={res2.stdout}")
            self.assertEqual(os.readlink(env_dir / "inferyard"), str(studio_cli.resolve()))
            self.assertEqual(srv.requests, [])

    def test_link_studio_preserves_colocated_binary_without_self_symlink(self) -> None:
        payload = b"#!/bin/sh\necho colocated-studio\n"
        with _FixtureServer({}) as srv, tempfile.TemporaryDirectory() as tmp:
            bin_dir = Path(tmp) / "colocated"
            target = _write_exec(bin_dir / "inferyard", payload)
            _write_exec(bin_dir / "inferyard-studio", b"#!/bin/sh\necho gui\n")
            cases = [
                ("explicit-relative", ["--dir", str(bin_dir), "--link-studio", "--studio-cli", "./colocated/inferyard"]),
                ("auto-detected", ["--dir", str(bin_dir), "--link-studio"]),
            ]
            for label, args in cases:
                with self.subTest(mode=label):
                    res = _run_install_sh(args, env_overrides={"INFERYARD_DOWNLOAD_BASE": srv.base_url}, cwd=tmp)
                    self.assertEqual(res.returncode, 0, msg=f"stderr={res.stderr}\nstdout={res.stdout}")
                    self.assertIn("already installed", res.stdout.lower())
                    self.assertTrue(target.is_file() and not target.is_symlink())
                    self.assertEqual(target.read_bytes(), payload)
                    run = subprocess.run([str(target)], text=True, capture_output=True, check=False)
                    self.assertEqual((run.returncode, run.stdout.strip()), (0, "colocated-studio"), msg=run.stderr)
            self.assertEqual(srv.requests, [])

    def test_colocated_studio_binary_refuses_overwrite_without_force(self) -> None:
        payload = b"#!/bin/sh\necho studio-colocated\n"
        with _FixtureServer({}) as srv, tempfile.TemporaryDirectory() as tmp:
            bin_dir = Path(tmp) / "local-bin"
            target = _write_exec(bin_dir / "inferyard", payload)
            _write_exec(bin_dir / "inferyard-studio", b"#!/bin/sh\necho studio-gui\n")
            res = _run_install_sh(
                ["--version", "0.0.60", "--dir", str(bin_dir)],
                env_overrides={"INFERYARD_DOWNLOAD_BASE": srv.base_url},
            )
            self.assertNotEqual(res.returncode, 0)
            self.assertIn("--force-standalone", res.stderr)
            self.assertFalse(target.is_symlink())
            self.assertEqual(target.read_bytes(), payload)
            self.assertEqual(srv.requests, [])

    def test_force_standalone_overrides_detected_studio(self) -> None:
        version = "0.0.60"
        asset = _host_asset_name(version)
        payload = b"#!/bin/sh\necho standalone\n"
        sums = f"{hashlib.sha256(payload).hexdigest()}  {asset}\n".encode()

        with (
            _FixtureServer({f"/{asset}": payload, "/SHA256SUMS": sums}) as srv,
            tempfile.TemporaryDirectory() as tmp,
        ):
            studio_cli = Path(tmp) / "studio" / "inferyard"
            studio_cli.parent.mkdir(parents=True)
            studio_cli.write_bytes(b"#!/bin/sh\necho studio\n")
            studio_cli.chmod(0o755)

            bin_dir = Path(tmp) / "bin"
            res = _run_install_sh(
                ["--version", version, "--dir", str(bin_dir), "--force-standalone"],
                env_overrides={
                    "INFERYARD_DOWNLOAD_BASE": srv.base_url,
                    "INFERYARD_STUDIO_CLI": str(studio_cli),
                },
            )
            self.assertEqual(res.returncode, 0, msg=f"stderr={res.stderr}\nstdout={res.stdout}")
            installed = bin_dir / "inferyard"
            self.assertTrue(installed.is_file() and not installed.is_symlink())
            self.assertEqual(installed.read_bytes(), payload)

    def test_dangling_symlink_recovery_replaces_stale_link(self) -> None:
        version = "0.0.60"
        asset = _host_asset_name(version)
        payload = b"#!/bin/sh\necho recovered\n"
        sums = f"{hashlib.sha256(payload).hexdigest()}  {asset}\n".encode()

        with (
            _FixtureServer({f"/{asset}": payload, "/SHA256SUMS": sums}) as srv,
            tempfile.TemporaryDirectory() as tmp,
        ):
            bin_dir = Path(tmp) / "bin"
            bin_dir.mkdir(parents=True)
            dangling = bin_dir / "inferyard"
            dangling.symlink_to(Path(tmp) / "Uninstalled Studio.app" / "Contents" / "MacOS" / "inferyard")
            self.assertTrue(dangling.is_symlink())
            self.assertFalse(dangling.exists())

            res = _run_install_sh(
                ["--version", version, "--dir", str(bin_dir)],
                env_overrides={"INFERYARD_DOWNLOAD_BASE": srv.base_url},
            )
            self.assertEqual(res.returncode, 0, msg=f"stderr={res.stderr}\nstdout={res.stdout}")
            self.assertFalse(dangling.is_symlink())
            self.assertTrue(dangling.is_file())
            self.assertEqual(dangling.read_bytes(), payload)
            self.assertEqual(stat.S_IMODE(dangling.stat().st_mode), 0o755)

    def test_mutually_exclusive_studio_flags_rejected_before_network(self) -> None:
        with _FixtureServer({}) as srv, tempfile.TemporaryDirectory() as tmp:
            res = _run_install_sh(
                ["--dir", tmp, "--link-studio", "--force-standalone"],
                env_overrides={"INFERYARD_DOWNLOAD_BASE": srv.base_url},
            )
            self.assertNotEqual(res.returncode, 0)
            self.assertIn("mutually exclusive", res.stderr.lower())
            self.assertEqual(srv.requests, [])


if __name__ == "__main__":
    unittest.main()
