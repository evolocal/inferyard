"""Wave 3 hardening and UX tests for scripts/install.sh."""

from __future__ import annotations

import hashlib
import os
import stat
import sys
import tempfile
import threading
import time
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from types import TracebackType
from typing import Self

_SCRIPTS_DIR = Path(__file__).resolve().parent
if str(_SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(_SCRIPTS_DIR))

from test_install import INSTALL_SH, _FixtureServer, _host_asset_name, _run_install_sh


def _sha256(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


class _HangingServer:
    def __init__(self) -> None:
        self.release = threading.Event()
        self.requests: list[str] = []
        outer = self

        class _H(BaseHTTPRequestHandler):
            def do_GET(self) -> None:
                outer.requests.append(self.path)
                outer.release.wait(timeout=15)
                try:
                    self.send_response(200)
                    self.end_headers()
                except OSError:
                    pass

            def log_message(self, *_: str | int | float | bool | None) -> None:
                pass

        self._server = ThreadingHTTPServer(("127.0.0.1", 0), _H)
        self._thread = threading.Thread(target=self._server.serve_forever, daemon=True)

    @property
    def base_url(self) -> str:
        host, port = self._server.server_address
        return f"http://{host}:{port}"

    def __enter__(self) -> Self:
        self._thread.start()
        return self

    def __exit__(self, *_: type[BaseException] | BaseException | TracebackType | None) -> None:
        self.release.set()
        self._server.shutdown()
        self._server.server_close()
        self._thread.join(timeout=5)


@unittest.skipIf(sys.platform == "win32", "POSIX sh installer tests run on macOS/Linux")
class TestInstallShWave3(unittest.TestCase):
    def test_curl_timeout_flags_and_stalled_download_abort(self) -> None:
        script_text = INSTALL_SH.read_text(encoding="utf-8")
        self.assertIn("--connect-timeout", script_text)
        self.assertIn("--max-time", script_text)
        self.assertIn("15", script_text)
        self.assertIn("300", script_text)

        ver = "0.0.82"
        with _HangingServer() as srv, tempfile.TemporaryDirectory() as tmp:
            started = time.monotonic()
            res = _run_install_sh(
                ["--version", ver, "--dir", tmp],
                env_overrides={
                    "INFERYARD_DOWNLOAD_BASE": srv.base_url,
                    "INFERYARD_CURL_CONNECT_TIMEOUT": "1",
                    "INFERYARD_CURL_MAX_TIME": "2",
                },
            )
            elapsed = time.monotonic() - started
            self.assertNotEqual(res.returncode, 0)
            self.assertLess(elapsed, 10.0, msg=f"curl hung for {elapsed:.1f}s: {res.stderr}")
            self.assertGreaterEqual(len(srv.requests), 1)

    @unittest.skipIf(hasattr(os, "geteuid") and os.geteuid() == 0, "root bypasses POSIX write bits")
    def test_unwritable_dir_fails_before_download_with_actionable_hint(self) -> None:
        ver, payload = "0.0.82", b"#!/bin/sh\necho ok\n"
        asset = _host_asset_name(ver)
        sums = f"{_sha256(payload)}  {asset}\n".encode()
        with _FixtureServer({f"/{asset}": payload, "/SHA256SUMS": sums}) as srv, tempfile.TemporaryDirectory() as tmp:
            ro_dir = Path(tmp) / "readonly-dir"
            ro_dir.mkdir()
            ro_dir.chmod(0o555)
            try:
                for label, target in (("existing_dir", ro_dir), ("nested_under_ro_parent", ro_dir / "sub" / "bin")):
                    with self.subTest(case=label):
                        res = _run_install_sh(
                            ["--version", ver, "--dir", str(target)],
                            env_overrides={"INFERYARD_DOWNLOAD_BASE": srv.base_url},
                        )
                        self.assertNotEqual(res.returncode, 0)
                        err_low = res.stderr.lower()
                        self.assertIn("not writable", err_low)
                        self.assertTrue(
                            "--dir" in res.stderr and ("sudo" in err_low or ".local/bin" in res.stderr),
                            msg=f"expected actionable hint in stderr: {res.stderr}",
                        )
                self.assertEqual(srv.requests, [], msg=f"must not download when target dir is unwritable: {srv.requests}")
            finally:
                ro_dir.chmod(stat.S_IRWXU)

    def test_shell_aware_path_hints_for_zsh_bash_and_fish(self) -> None:
        ver, payload = "0.0.82", b"#!/bin/sh\necho ok\n"
        asset = _host_asset_name(ver)
        sums = f"{_sha256(payload)}  {asset}\n".encode()
        with _FixtureServer({f"/{asset}": payload, "/SHA256SUMS": sums}) as srv, tempfile.TemporaryDirectory() as tmp:
            cases = [
                ("zsh", "/bin/zsh", ("~/.zshrc",)),
                ("bash", "/bin/bash", ("~/.bashrc", "~/.bash_profile")),
                ("fish", "/opt/homebrew/bin/fish", ("fish_add_path",)),
            ]
            for label, shell_path, expected_tokens in cases:
                with self.subTest(shell=label):
                    bin_dir = Path(tmp) / f"bin-{label}"
                    res = _run_install_sh(
                        ["--version", ver, "--dir", str(bin_dir)],
                        env_overrides={"INFERYARD_DOWNLOAD_BASE": srv.base_url, "SHELL": shell_path},
                    )
                    self.assertEqual(res.returncode, 0, msg=res.stderr)
                    for tok in expected_tokens:
                        self.assertIn(tok, res.stdout, msg=f"shell={label} missing {tok!r} in:\n{res.stdout}")
                    if label == "fish":
                        self.assertIn(str(bin_dir), res.stdout)

    def test_help_does_not_reference_stale_0_0_49_example(self) -> None:
        res = _run_install_sh(["--help"])
        self.assertEqual(res.returncode, 0)
        self.assertNotIn("0.0.49", res.stdout)


if __name__ == "__main__":
    unittest.main()
