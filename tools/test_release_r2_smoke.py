"""Local HTTP integration and unit tests for tools/release_r2_smoke.py."""

from __future__ import annotations

import contextlib
import hashlib
import http.server
import io
import json
import socket
import sys
import tempfile
import threading
import unittest
from pathlib import Path
from types import TracebackType
from urllib import error as url_error, request as url_request

sys.path.insert(0, str(Path(__file__).resolve().parent))
import release_r2_smoke as smoke


class _FixtureServer:
    def __init__(
        self,
        routes: dict[str, bytes],
        *,
        reject_head_paths: set[str] | None = None,
    ) -> None:
        self.routes = dict(routes)
        self.reject_head_paths = set(reject_head_paths or set())
        self.head_requests: list[str] = []
        self.ranged_get_requests: list[str] = []
        self._server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), self._make_handler())
        self.port = int(self._server.server_address[1])
        self.base_url = f"http://127.0.0.1:{self.port}"
        self._thread = threading.Thread(target=self._server.serve_forever, daemon=True)

    def _make_handler(self) -> type[http.server.BaseHTTPRequestHandler]:
        fixture = self

        class _Handler(http.server.BaseHTTPRequestHandler):
            def do_HEAD(self) -> None:
                fixture.head_requests.append(self.path)
                if self.path in fixture.reject_head_paths:
                    self.send_response(405)
                    self.end_headers()
                    return
                body = fixture.routes.get(self.path)
                if body is None:
                    self.send_response(404)
                    self.end_headers()
                    return
                self.send_response(200)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()

            def do_GET(self) -> None:
                body = fixture.routes.get(self.path)
                if body is None:
                    self.send_response(404)
                    self.end_headers()
                    return
                range_hdr = self.headers.get("Range")
                if range_hdr == "bytes=0-0" and body:
                    fixture.ranged_get_requests.append(self.path)
                    chunk = body[:1]
                    self.send_response(206)
                    self.send_header("Content-Range", f"bytes 0-0/{len(body)}")
                    self.send_header("Content-Length", str(len(chunk)))
                    self.end_headers()
                    self.wfile.write(chunk)
                    return
                self.send_response(200)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, fmt: str, *args: str) -> None:
                del fmt, args

        return _Handler

    def __enter__(self) -> _FixtureServer:
        self._thread.start()
        return self

    def __exit__(
        self,
        exc_type: type[BaseException] | None,
        exc: BaseException | None,
        tb: TracebackType | None,
    ) -> None:
        del exc_type, exc, tb
        self._server.shutdown()
        self._server.server_close()
        self._thread.join(timeout=5)


def _build_release_routes(
    base_url: str,
    *,
    version: str = "0.10.0",
    omit_manifest_assets: set[str] | None = None,
    omit_route_assets: set[str] | None = None,
    omit_sha_assets: set[str] | None = None,
    corrupt_sha_asset: str | None = None,
    fallback_tag: str | None = None,
    omit_fallback_route_assets: set[str] | None = None,
) -> dict[str, bytes]:
    tag = f"v{version}"
    omit_manifest = omit_manifest_assets or set()
    omit_routes = omit_route_assets or set()
    omit_sha = omit_sha_assets or set()
    omit_fb_routes = omit_fallback_route_assets or set()

    routes: dict[str, bytes] = {
        "/install.sh": b"#!/bin/sh\necho install\n",
        "/install.ps1": b"Write-Output 'install'\n",
    }
    sha_lines: list[str] = []
    manifest_assets: list[dict[str, str | int]] = []

    for name in smoke.required_binary_assets(version):
        payload = f"binary-payload:{name}".encode("utf-8")
        digest = hashlib.sha256(payload).hexdigest()
        if name == corrupt_sha_asset:
            sha_lines.append(f"not-a-valid-sha256  {name}\n")
        elif name not in omit_sha:
            sha_lines.append(f"{digest}  {name}\n")
        if name not in omit_routes:
            routes[f"/releases/{tag}/{name}"] = payload
        if name not in omit_fb_routes:
            routes[f"/github/{tag}/{name}"] = payload
        if name not in omit_manifest:
            manifest_assets.append(
                {
                    "name": name,
                    "browser_download_url": f"{base_url}/releases/{tag}/{name}",
                    "fallback_download_url": f"{base_url}/github/{tag}/{name}",
                    "size": len(payload),
                }
            )

    sha_bytes = "".join(sha_lines).encode("utf-8")
    if "SHA256SUMS" not in omit_routes:
        routes[f"/releases/{tag}/SHA256SUMS"] = sha_bytes
    if "SHA256SUMS" not in omit_fb_routes:
        routes[f"/github/{tag}/SHA256SUMS"] = sha_bytes
    if "SHA256SUMS" not in omit_manifest:
        manifest_assets.append(
            {
                "name": "SHA256SUMS",
                "browser_download_url": f"{base_url}/releases/{tag}/SHA256SUMS",
                "fallback_download_url": f"{base_url}/github/{tag}/SHA256SUMS",
                "size": len(sha_bytes),
            }
        )

    manifest = {
        "tag_name": tag,
        "name": tag,
        "body": "Release notes",
        "html_url": f"https://github.com/evolocal/inferyard/releases/tag/{tag}",
        "draft": False,
        "prerelease": False,
        "published_at": "2026-12-20T00:00:00Z",
        "assets": manifest_assets,
    }
    routes["/latest.json"] = json.dumps(manifest).encode("utf-8")

    gh_release = {
        "tag_name": fallback_tag if fallback_tag is not None else tag,
        "draft": False,
        "prerelease": False,
        "html_url": f"https://github.com/evolocal/inferyard/releases/tag/{tag}",
    }
    routes["/github/latest"] = json.dumps(gh_release).encode("utf-8")
    return routes


class ReleaseR2SmokeTest(unittest.TestCase):
    def test_happy_path_writes_valid_summary_json(self) -> None:
        with _FixtureServer({}) as srv:
            srv.routes.update(_build_release_routes(srv.base_url, version="0.12.3"))
            with tempfile.TemporaryDirectory() as tmp:
                summary_path = Path(tmp) / "reports" / "r2_smoke.json"
                out_buf = io.StringIO()
                with contextlib.redirect_stdout(out_buf):
                    rc = smoke.main(
                        [
                            "--manifest-url",
                            f"{srv.base_url}/latest.json",
                            "--fallback-url",
                            f"{srv.base_url}/github/latest",
                            "--check-fallback-urls",
                            "--summary-json",
                            str(summary_path),
                        ]
                    )
                self.assertEqual(rc, smoke.EXIT_PASS)
                self.assertIn("PASS: R2 release smoke v0.12.3", out_buf.getvalue())
                report = json.loads(summary_path.read_text(encoding="utf-8"))
                self.assertEqual(report["status"], "PASS")
                self.assertEqual(report["version"], "0.12.3")
                self.assertTrue(report["fallback_checked"])
                self.assertEqual(report["missing_assets"], [])
                self.assertEqual(report["unreachable_assets"], [])
                self.assertEqual(report["errors"], [])
                # 3 studio + 5 cli + 5 inferyardd + SHA256SUMS + install.sh + install.ps1 = 16
                self.assertEqual(len(report["checked_assets"]), 16)
                self.assertIn("inferyard-studio-v0.12.3-darwin-arm64.dmg", report["checked_assets"])
                self.assertIn("inferyard-studio-v0.12.3-windows-amd64.exe", report["checked_assets"])
                self.assertIn("inferyard-studio-v0.12.3-linux-amd64.tar.gz", report["checked_assets"])
                self.assertIn("install.sh", report["checked_assets"])
                self.assertIn("install.ps1", report["checked_assets"])
                self.assertGreaterEqual(report["elapsed_seconds"], 0.0)

    def test_missing_windows_studio_exe_fails_with_missing_assets(self) -> None:
        win_asset = "inferyard-studio-v0.12.3-windows-amd64.exe"
        with _FixtureServer({}) as srv:
            srv.routes.update(
                _build_release_routes(srv.base_url, version="0.12.3", omit_manifest_assets={win_asset})
            )
            summary = smoke.run_smoke(
                manifest_url=f"{srv.base_url}/latest.json",
                fallback_url=f"{srv.base_url}/github/latest",
            )
            self.assertEqual(summary["status"], "FAIL")
            self.assertEqual(summary["missing_assets"], [win_asset])
            self.assertTrue(any(win_asset in err for err in summary["errors"]))

    def test_sha256sums_missing_entry_and_invalid_digest_fail(self) -> None:
        cli_asset = "inferyard-v0.12.3-linux-arm64"
        with _FixtureServer({}) as srv:
            srv.routes.update(
                _build_release_routes(srv.base_url, version="0.12.3", omit_sha_assets={cli_asset})
            )
            missing_summary = smoke.run_smoke(
                manifest_url=f"{srv.base_url}/latest.json",
                skip_fallback=True,
            )
            self.assertEqual(missing_summary["status"], "FAIL")
            self.assertTrue(any("SHA256SUMS missing entries" in err and cli_asset in err for err in missing_summary["errors"]))

        with _FixtureServer({}) as srv:
            srv.routes.update(
                _build_release_routes(srv.base_url, version="0.12.3", corrupt_sha_asset=cli_asset)
            )
            corrupt_summary = smoke.run_smoke(
                manifest_url=f"{srv.base_url}/latest.json",
                skip_fallback=True,
            )
            self.assertEqual(corrupt_summary["status"], "FAIL")
            self.assertTrue(any("invalid SHA256SUMS line" in err for err in corrupt_summary["errors"]))

    def test_unreachable_asset_404_fails_with_unreachable_assets(self) -> None:
        daemon_asset = "inferyardd-v0.12.3-darwin-arm64"
        with _FixtureServer({}) as srv:
            srv.routes.update(
                _build_release_routes(srv.base_url, version="0.12.3", omit_route_assets={daemon_asset})
            )
            with tempfile.TemporaryDirectory() as tmp:
                summary_path = Path(tmp) / "fail.json"
                err_buf = io.StringIO()
                with contextlib.redirect_stderr(err_buf):
                    rc = smoke.main(
                        [
                            "--manifest-url",
                            f"{srv.base_url}/latest.json",
                            "--skip-fallback",
                            "--summary-json",
                            str(summary_path),
                        ]
                    )
                self.assertEqual(rc, smoke.EXIT_FAIL)
                self.assertIn(daemon_asset, err_buf.getvalue())
                report = json.loads(summary_path.read_text(encoding="utf-8"))
                self.assertEqual(report["status"], "FAIL")
                self.assertEqual(report["unreachable_assets"], [daemon_asset])

    def test_github_fallback_tag_mismatch_fails(self) -> None:
        with _FixtureServer({}) as srv:
            srv.routes.update(
                _build_release_routes(srv.base_url, version="0.12.3", fallback_tag="v0.12.2")
            )
            summary = smoke.run_smoke(
                manifest_url=f"{srv.base_url}/latest.json",
                fallback_url=f"{srv.base_url}/github/latest",
            )
            self.assertEqual(summary["status"], "FAIL")
            self.assertTrue(summary["fallback_checked"])
            self.assertTrue(any("fallback tag mismatch" in err for err in summary["errors"]))

    def test_head_405_falls_back_to_ranged_get(self) -> None:
        dmg = "inferyard-studio-v0.12.3-darwin-arm64.dmg"
        dmg_path = f"/releases/v0.12.3/{dmg}"
        with _FixtureServer({}, reject_head_paths={dmg_path}) as srv:
            srv.routes.update(_build_release_routes(srv.base_url, version="0.12.3"))
            summary = smoke.run_smoke(
                manifest_url=f"{srv.base_url}/latest.json",
                skip_fallback=True,
            )
            self.assertEqual(summary["status"], "PASS")
            self.assertIn(dmg_path, srv.head_requests)
            self.assertIn(dmg_path, srv.ranged_get_requests)

    def test_allow_offline_returns_exit_76_on_network_error(self) -> None:
        def offline_opener(req: url_request.Request, *, timeout: float = 15.0) -> smoke._HttpResponse:
            del req, timeout
            raise url_error.URLError(socket.gaierror("DNS lookup failed"))

        with tempfile.TemporaryDirectory() as tmp:
            summary_path = Path(tmp) / "offline.json"
            err_buf = io.StringIO()
            with contextlib.redirect_stderr(err_buf):
                rc = smoke.main(
                    [
                        "--manifest-url",
                        "https://updates.evolocal.ai/latest.json",
                        "--allow-offline",
                        "--summary-json",
                        str(summary_path),
                    ],
                    opener=offline_opener,
                )
            self.assertEqual(rc, smoke.EXIT_SKIPPED_OFFLINE)
            self.assertIn("SKIPPED_OFFLINE", err_buf.getvalue())
            report = json.loads(summary_path.read_text(encoding="utf-8"))
            self.assertEqual(report["status"], "SKIPPED_OFFLINE")
            self.assertTrue(any("DNS lookup failed" in err for err in report["errors"]))

    def test_is_safe_url_enforces_https_and_local_only_http(self) -> None:
        self.assertTrue(smoke.is_safe_url("https://updates.evolocal.ai/latest.json"))
        self.assertTrue(smoke.is_safe_url("http://127.0.0.1:8080/latest.json"))
        self.assertTrue(smoke.is_safe_url("http://localhost:8080/latest.json"))
        self.assertFalse(smoke.is_safe_url("http://example.com/latest.json"))
        self.assertFalse(smoke.is_safe_url("http://127.0.0.1.example.com/latest.json"))
        self.assertFalse(smoke.is_safe_url("http://localhost.example.com/latest.json"))
        self.assertFalse(smoke.is_safe_url("https://user:pass@updates.evolocal.ai/latest.json"))
        self.assertFalse(smoke.is_safe_url("https://updates.evolocal.ai/latest.json\n"))


if __name__ == "__main__":
    unittest.main()
