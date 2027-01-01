"""Behavioral tests for tools/release_post_verify.py using a real loopback HTTP server."""

from __future__ import annotations

import hashlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import sys
import tempfile
import threading
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import release_post_verify as pv


class _ServerState:
    def __init__(self) -> None:
        self.manifest_calls = 0
        self.stale_first = False
        self.get_cors_origins: list[str] = ["*"]
        self.options_cors_origins: list[str] = ["*"]
        self.asset_payload = b"studio-binary-bytes"
        self.fallback_payload = b"studio-binary-bytes"
        self.install_sh = b"#!/bin/sh\necho ok\n"
        self.install_ps1 = b"Write-Host ok\n"
        self.checksums_override: bytes | None = None
        self.include_checksums_asset = True
        self.redirect_fallback = False
        self.head_405_fallback = False
        self.head_405_get200_fallback = False
        self.omit_content_length = False
        self.redirect_target_methods: list[str] = []
        self.base_url = ""

    def checksums_bytes(self) -> bytes:
        if self.checksums_override is not None:
            return self.checksums_override
        h = hashlib.sha256(self.asset_payload).hexdigest()
        return f"{h}  inferyard-studio-v0.0.82-linux-amd64.tar.gz\n".encode("utf-8")

    def manifest_doc(self, tag: str) -> dict[str, str | bool | list[dict[str, str | int]]]:
        cs = self.checksums_bytes()
        assets: list[dict[str, str | int]] = [
            {
                "name": "inferyard-studio-v0.0.82-linux-amd64.tar.gz",
                "size": len(self.asset_payload),
                "browser_download_url": f"{self.base_url}/releases/{tag}/inferyard-studio-v0.0.82-linux-amd64.tar.gz",
                "fallback_download_url": f"{self.base_url}/fallback/{tag}/inferyard-studio-v0.0.82-linux-amd64.tar.gz",
            },
        ]
        if self.include_checksums_asset:
            assets.append({
                "name": "SHA256SUMS",
                "size": len(cs),
                "browser_download_url": f"{self.base_url}/releases/{tag}/SHA256SUMS",
                "fallback_download_url": f"{self.base_url}/fallback/{tag}/SHA256SUMS",
            })
        return {"tag_name": tag, "name": tag, "draft": False, "prerelease": False, "assets": assets}


def _start_server(state: _ServerState) -> ThreadingHTTPServer:
    class Handler(BaseHTTPRequestHandler):
        def log_message(self, format: str, *args: str | int) -> None:
            _ = format % args if args else format

        def _send(self, code: int, body: bytes, *, cors_origins: list[str] | None = None, head: bool = False, extra_headers: dict[str, str] | None = None, include_cl: bool = True) -> None:
            self.send_response(code)
            for origin in cors_origins or ():
                self.send_header("Access-Control-Allow-Origin", origin)
            for k, v in (extra_headers or {}).items():
                self.send_header(k, v)
            if include_cl:
                self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            if not head and body:
                self.wfile.write(body)

        def do_OPTIONS(self) -> None:
            if self.path == "/latest.json":
                self._send(204, b"", cors_origins=state.options_cors_origins)
            else:
                self._send(404, b"")

        def do_GET(self) -> None:
            self._handle(head=False)

        def do_HEAD(self) -> None:
            self._handle(head=True)

        def _handle(self, *, head: bool) -> None:
            if self.path == "/latest.json":
                state.manifest_calls += 1
                tag = "v0.0.81" if (state.stale_first and state.manifest_calls == 1) else "v0.0.82"
                payload = json.dumps(state.manifest_doc(tag)).encode("utf-8")
                self._send(200, payload, cors_origins=state.get_cors_origins, head=head)
            elif self.path in ("/releases/v0.0.82/SHA256SUMS", "/fallback/v0.0.82/SHA256SUMS"):
                self._send(200, state.checksums_bytes(), head=head)
            elif self.path == "/releases/v0.0.82/inferyard-studio-v0.0.82-linux-amd64.tar.gz":
                self._send(200, state.asset_payload, head=head, include_cl=not state.omit_content_length)
            elif self.path == "/fallback/v0.0.82/inferyard-studio-v0.0.82-linux-amd64.tar.gz":
                if state.redirect_fallback:
                    self._send(302, b"", head=head, extra_headers={"Location": f"{state.base_url}/cdn-target/asset"})
                elif state.head_405_fallback and head:
                    self._send(405, b"", head=True)
                elif state.head_405_fallback and self.headers.get("Range") == "bytes=0-0":
                    total = len(state.fallback_payload)
                    self._send(206, state.fallback_payload[:1], head=False, extra_headers={"Content-Range": f"bytes 0-0/{total}"})
                elif state.head_405_get200_fallback and head:
                    self._send(405, b"", head=True)
                else:
                    self._send(200, state.fallback_payload, head=head)
            elif self.path == "/cdn-target/asset":
                state.redirect_target_methods.append("HEAD" if head else "GET")
                self._send(200, state.fallback_payload, head=head)
            elif self.path == "/install.sh":
                self._send(200, state.install_sh, head=head)
            elif self.path == "/install.ps1":
                self._send(200, state.install_ps1, head=head)
            else:
                self._send(404, b"", head=head)

    server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    state.base_url = f"http://127.0.0.1:{server.server_port}"
    threading.Thread(target=server.serve_forever, daemon=True).start()
    return server


class ReleasePostVerifyTests(unittest.TestCase):
    def test_converges_after_stale_manifest_and_verifies_cors_checksums_and_heads(self) -> None:
        state = _ServerState()
        state.stale_first = True
        server = _start_server(state)
        try:
            want_sha = hashlib.sha256(state.checksums_bytes()).hexdigest()
            sleeps: list[float] = []
            with tempfile.TemporaryDirectory() as td:
                summary_path = Path(td) / "summary.json"
                summary = pv.verify_public_release(
                    tag="v0.0.82",
                    expected_checksums_sha256=want_sha,
                    manifest_url=f"{state.base_url}/latest.json",
                    install_sh_url=f"{state.base_url}/install.sh",
                    install_ps1_url=f"{state.base_url}/install.ps1",
                    attempts=3,
                    interval_seconds=1.0,
                    summary_json=summary_path,
                    sleep_fn=sleeps.append,
                )
                self.assertEqual(summary["status"], "PASS")
                self.assertEqual(summary["cors_allow_origin"], "*")
                self.assertEqual(summary["checked_assets"], 2)
                self.assertEqual(summary["checked_fallbacks"], 2)
                self.assertEqual(sleeps, [1.0])
                self.assertTrue(summary_path.is_file())
        finally:
            server.shutdown()
            server.server_close()

    def test_allows_optional_checksums_digest_and_rejects_mismatch_cors_or_size_drift(self) -> None:
        state = _ServerState()
        server = _start_server(state)
        try:
            res = pv.verify_public_release(
                tag="v0.0.82",
                manifest_url=f"{state.base_url}/latest.json",
                install_sh_url=f"{state.base_url}/install.sh",
                install_ps1_url=f"{state.base_url}/install.ps1",
                attempts=1,
                sleep_fn=lambda _: None,
            )
            self.assertEqual(res["status"], "PASS")

            with self.assertRaisesRegex(RuntimeError, "SHA256SUMS digest mismatch"):
                pv.verify_public_release(
                    tag="v0.0.82",
                    expected_checksums_sha256="0" * 64,
                    manifest_url=f"{state.base_url}/latest.json",
                    install_sh_url=f"{state.base_url}/install.sh",
                    install_ps1_url=f"{state.base_url}/install.ps1",
                    attempts=2,
                    sleep_fn=lambda _: None,
                )

            state.fallback_payload = b"short"
            with self.assertRaisesRegex(RuntimeError, "Content-Length"):
                pv.verify_public_release(
                    tag="v0.0.82",
                    manifest_url=f"{state.base_url}/latest.json",
                    install_sh_url=f"{state.base_url}/install.sh",
                    install_ps1_url=f"{state.base_url}/install.ps1",
                    attempts=1,
                    sleep_fn=lambda _: None,
                )
            state.fallback_payload = state.asset_payload

            state.options_cors_origins = []
            with self.assertRaisesRegex(RuntimeError, "OPTIONS.*CORS|CORS"):
                pv.verify_public_release(
                    tag="v0.0.82",
                    manifest_url=f"{state.base_url}/latest.json",
                    install_sh_url=f"{state.base_url}/install.sh",
                    install_ps1_url=f"{state.base_url}/install.ps1",
                    attempts=1,
                    sleep_fn=lambda _: None,
                )
            state.options_cors_origins = ["*"]

            state.get_cors_origins = ["*", "*"]
            with self.assertRaisesRegex(RuntimeError, "CORS"):
                pv.verify_public_release(
                    tag="v0.0.82",
                    manifest_url=f"{state.base_url}/latest.json",
                    install_sh_url=f"{state.base_url}/install.sh",
                    install_ps1_url=f"{state.base_url}/install.ps1",
                    attempts=1,
                    sleep_fn=lambda _: None,
                )
            state.get_cors_origins = ["*"]

            state.redirect_fallback = True
            res_redir = pv.verify_public_release(
                tag="v0.0.82",
                manifest_url=f"{state.base_url}/latest.json",
                install_sh_url=f"{state.base_url}/install.sh",
                install_ps1_url=f"{state.base_url}/install.ps1",
                attempts=1,
                sleep_fn=lambda _: None,
            )
            self.assertEqual((res_redir["status"], state.redirect_target_methods), ("PASS", ["HEAD"]))
            state.redirect_fallback = False

            state.head_405_fallback = True
            res_405 = pv.verify_public_release(
                tag="v0.0.82",
                manifest_url=f"{state.base_url}/latest.json",
                install_sh_url=f"{state.base_url}/install.sh",
                install_ps1_url=f"{state.base_url}/install.ps1",
                attempts=1,
                sleep_fn=lambda _: None,
            )
            self.assertEqual(res_405["status"], "PASS")
            state.head_405_fallback = False

            state.head_405_get200_fallback = True
            res_200 = pv.verify_public_release(
                tag="v0.0.82",
                manifest_url=f"{state.base_url}/latest.json",
                install_sh_url=f"{state.base_url}/install.sh",
                install_ps1_url=f"{state.base_url}/install.ps1",
                attempts=1,
                sleep_fn=lambda _: None,
            )
            self.assertEqual(res_200["status"], "PASS")
            state.head_405_get200_fallback = False

            state.omit_content_length = True
            with self.assertRaisesRegex(RuntimeError, "Content-Length"):
                pv.verify_public_release(
                    tag="v0.0.82",
                    manifest_url=f"{state.base_url}/latest.json",
                    install_sh_url=f"{state.base_url}/install.sh",
                    install_ps1_url=f"{state.base_url}/install.ps1",
                    attempts=1,
                    sleep_fn=lambda _: None,
                )
            state.omit_content_length = False

            dup_h = hashlib.sha256(state.asset_payload).hexdigest()
            for bad_cs, regex in ((b"\n", "no entries"), (f"{dup_h}  a\n{dup_h}  a\n".encode(), "duplicate")):
                state.checksums_override = bad_cs
                with self.assertRaisesRegex(RuntimeError, regex):
                    pv.verify_public_release(
                        tag="v0.0.82",
                        manifest_url=f"{state.base_url}/latest.json",
                        install_sh_url=f"{state.base_url}/install.sh",
                        install_ps1_url=f"{state.base_url}/install.ps1",
                        attempts=1,
                        sleep_fn=lambda _: None,
                    )
            state.checksums_override = None

            state.include_checksums_asset = False
            with self.assertRaisesRegex(RuntimeError, "missing SHA256SUMS"):
                pv.verify_public_release(
                    tag="v0.0.82",
                    manifest_url=f"{state.base_url}/latest.json",
                    install_sh_url=f"{state.base_url}/install.sh",
                    install_ps1_url=f"{state.base_url}/install.ps1",
                    attempts=1,
                    sleep_fn=lambda _: None,
                )
            state.include_checksums_asset = True

            rc = pv.main([
                "--tag", "v0.0.82", "--manifest-url", f"{state.base_url}/latest.json",
                "--install-sh-url", f"{state.base_url}/install.sh", "--install-ps1-url", f"{state.base_url}/install.ps1",
                "--attempts", "1",
            ])
            self.assertEqual(rc, 0)
        finally:
            server.shutdown()
            server.server_close()


if __name__ == "__main__":
    unittest.main()
