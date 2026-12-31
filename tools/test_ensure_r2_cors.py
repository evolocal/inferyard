"""Unit tests for tools/ensure_r2_cors.py."""

from __future__ import annotations

import contextlib
import http.client
import io
import json
import subprocess
import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from ensure_r2_cors import (
    PUBLIC_PROBE_USER_AGENT,
    ensure_r2_cors,
    main as ensure_r2_cors_main,
    merge_public_read_cors,
    verify_public_cors,
)


def _cp(rc: int, stdout: str = "", stderr: str = "") -> subprocess.CompletedProcess[str]:
    return subprocess.CompletedProcess(args=[], returncode=rc, stdout=stdout, stderr=stderr)


class EnsureR2CorsTests(unittest.TestCase):
    def test_merge_preserves_existing_custom_rules(self) -> None:
        existing = [{"AllowedOrigins": ["https://upload.example.com"], "AllowedMethods": ["PUT"]}]
        merged, changed = merge_public_read_cors(existing)
        self.assertTrue(changed)
        self.assertEqual(len(merged), 2)
        self.assertEqual(merged[0], existing[0])
        self.assertEqual(merged[1]["AllowedOrigins"], ["*"])
        self.assertEqual(merged[1]["AllowedMethods"], ["GET", "HEAD"])

    def test_merge_skips_when_public_read_already_present(self) -> None:
        existing = [{"AllowedOrigins": ["*"], "AllowedMethods": ["GET", "HEAD"]}]
        merged, changed = merge_public_read_cors(existing)
        self.assertFalse(changed)
        self.assertEqual(merged, existing)

    def test_creates_cors_when_none_exists(self) -> None:
        calls: list[list[str]] = []

        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            calls.append(cmd)
            if "get-bucket-cors" in cmd:
                return _cp(254, stderr="An error occurred (NoSuchCORSConfiguration)")
            return _cp(0)

        rc = ensure_r2_cors("demo-bucket", "https://acct.r2.cloudflarestorage.com", runner=fake_runner)
        self.assertEqual(rc, 0)
        self.assertEqual(len(calls), 2)
        put_cfg = json.loads(calls[1][calls[1].index("--cors-configuration") + 1])
        self.assertEqual(put_cfg["CORSRules"][0]["AllowedOrigins"], ["*"])
        self.assertEqual(put_cfg["CORSRules"][0]["AllowedMethods"], ["GET", "HEAD"])

    def test_skips_put_when_rule_already_exists(self) -> None:
        calls: list[list[str]] = []
        existing = {"CORSRules": [{"AllowedOrigins": ["*"], "AllowedMethods": ["GET", "HEAD"]}]}

        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            calls.append(cmd)
            return _cp(0, stdout=json.dumps(existing))

        rc = ensure_r2_cors("demo-bucket", "https://acct.r2.cloudflarestorage.com", runner=fake_runner)
        self.assertEqual(rc, 0)
        self.assertEqual(len(calls), 1)

    def test_access_denied_is_non_fatal_warning(self) -> None:
        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if "get-bucket-cors" in cmd:
                return _cp(254, stderr="An error occurred (NoSuchCORSConfiguration)")
            return _cp(254, stderr="An error occurred (AccessDenied) when calling PutBucketCors")

        warn_buf = io.StringIO()
        with contextlib.redirect_stderr(warn_buf):
            rc = ensure_r2_cors(
                "demo-bucket",
                "https://acct.r2.cloudflarestorage.com",
                allow_access_denied=True,
                runner=fake_runner,
            )
        self.assertEqual(rc, 0)
        self.assertIn("::warning::", warn_buf.getvalue())

    def test_access_denied_fails_non_zero(self) -> None:
        def deny_put(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if "get-bucket-cors" in cmd:
                return _cp(254, stderr="An error occurred (NoSuchCORSConfiguration)")
            return _cp(254, stderr="An error occurred (AccessDenied) when calling PutBucketCors")

        err_buf = io.StringIO()
        with contextlib.redirect_stderr(err_buf):
            rc = ensure_r2_cors("demo-bucket", "https://acct.r2.cloudflarestorage.com", runner=deny_put)
        self.assertEqual(rc, 254)
        self.assertIn("::error::", err_buf.getvalue())

        def deny_get(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            self.assertIn("get-bucket-cors", cmd)
            return _cp(254, stderr="An error occurred (AccessDenied) when calling GetBucketCors")

        err_buf2 = io.StringIO()
        with contextlib.redirect_stderr(err_buf2):
            rc2 = ensure_r2_cors("demo-bucket", "https://acct.r2.cloudflarestorage.com", runner=deny_get)
        self.assertEqual(rc2, 254)
        self.assertIn("::error::", err_buf2.getvalue())

    def test_access_denied_succeeds_when_live_public_cors_probe_matches(self) -> None:
        seen: list[tuple[str, str, str]] = []

        def deny_get(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            self.assertIn("get-bucket-cors", cmd)
            return _cp(254, stderr="An error occurred (AccessDenied) when calling GetBucketCors")

        def ok_probe(method: str, url: str, headers: dict[str, str]) -> tuple[int, dict[str, str]]:
            self.assertEqual(headers["User-Agent"], PUBLIC_PROBE_USER_AGENT)
            seen.append((method, url, headers["Origin"]))
            if method == "OPTIONS":
                return 204, {
                    "access-control-allow-origin": "*",
                    "access-control-allow-methods": "GET, HEAD",
                    "access-control-allow-headers": "Accept, Cache-Control, If-None-Match",
                }
            return 200, {
                "access-control-allow-origin": "*",
                "access-control-expose-headers": "ETag, Last-Modified, Content-Length",
            }

        out_buf = io.StringIO()
        with contextlib.redirect_stdout(out_buf):
            rc = ensure_r2_cors(
                "demo-bucket",
                "https://acct.r2.cloudflarestorage.com",
                public_probe_url="https://updates.evolocal.ai/engines/verified.json",
                runner=deny_get,
                http_probe=ok_probe,
            )
        self.assertEqual(rc, 0)
        self.assertEqual(
            seen,
            [
                ("OPTIONS", "https://updates.evolocal.ai/engines/verified.json", "https://evolocal.ai"),
                ("HEAD", "https://updates.evolocal.ai/engines/verified.json", "https://evolocal.ai"),
            ],
        )
        self.assertIn("live public CORS is verified", out_buf.getvalue())

    def test_access_denied_fails_when_live_public_cors_probe_is_missing_headers(self) -> None:
        def deny_get(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            self.assertIn("get-bucket-cors", cmd)
            return _cp(254, stderr="An error occurred (AccessDenied) when calling GetBucketCors")

        def bad_probe(method: str, url: str, headers: dict[str, str]) -> tuple[int, dict[str, str]]:
            self.assertTrue(url.startswith("https://"))
            self.assertEqual(headers["Origin"], "https://evolocal.ai")
            if method == "OPTIONS":
                return 204, {
                    "access-control-allow-origin": "*",
                    "access-control-allow-methods": "GET, HEAD",
                    "access-control-allow-headers": "Accept, Cache-Control, If-None-Match",
                }
            return 200, {"access-control-allow-origin": "*"}

        err_buf = io.StringIO()
        with contextlib.redirect_stderr(err_buf):
            rc = ensure_r2_cors(
                "demo-bucket",
                "https://acct.r2.cloudflarestorage.com",
                public_probe_url="https://updates.evolocal.ai/engines/verified.json",
                runner=deny_get,
                http_probe=bad_probe,
            )
        self.assertEqual(rc, 254)
        self.assertIn("::error::", err_buf.getvalue())
        self.assertIn("public CORS probe failed", err_buf.getvalue())

    def test_verify_public_cors_rejects_duplicate_acao_narrow_origin_http_and_redirects(self) -> None:
        ok_http, err_http = verify_public_cors("http://updates.evolocal.ai/engines/verified.json")
        self.assertFalse(ok_http)
        self.assertIn("https://", err_http)

        def dup_acao_probe(method: str, url: str, headers: dict[str, str]) -> tuple[int, dict[str, list[str]]]:
            self.assertTrue(url.startswith("https://"))
            self.assertEqual(headers["User-Agent"], PUBLIC_PROBE_USER_AGENT)
            if method == "OPTIONS":
                return 204, {
                    "access-control-allow-origin": ["https://evolocal.ai", "*"],
                    "access-control-allow-methods": ["GET, HEAD"],
                    "access-control-allow-headers": ["Accept, Cache-Control, If-None-Match"],
                }
            return 200, {
                "access-control-allow-origin": ["*"],
                "access-control-expose-headers": ["ETag, Last-Modified, Content-Length"],
            }

        ok_dup, err_dup = verify_public_cors("https://updates.evolocal.ai/engines/verified.json", http_probe=dup_acao_probe)
        self.assertFalse(ok_dup)
        self.assertIn("duplicate", err_dup)

        def site_only_probe(method: str, url: str, headers: dict[str, str]) -> tuple[int, dict[str, list[str]]]:
            self.assertTrue(url.startswith("https://"))
            self.assertEqual(headers["Origin"], "https://evolocal.ai")
            if method == "OPTIONS":
                return 204, {
                    "access-control-allow-origin": ["https://evolocal.ai"],
                    "access-control-allow-methods": ["GET, HEAD"],
                    "access-control-allow-headers": ["Accept, Cache-Control, If-None-Match"],
                }
            return 200, {
                "access-control-allow-origin": ["https://evolocal.ai"],
                "access-control-expose-headers": ["ETag, Last-Modified, Content-Length"],
            }

        ok_wild, err_wild = verify_public_cors("https://updates.evolocal.ai/engines/verified.json", origin="*", http_probe=site_only_probe)
        self.assertFalse(ok_wild)
        self.assertIn("expected '*'", err_wild)
        ok_specific, err_specific = verify_public_cors(
            "https://updates.evolocal.ai/engines/verified.json",
            origin="https://evolocal.ai",
            http_probe=site_only_probe,
        )
        self.assertTrue(ok_specific, err_specific)

        def redirect_probe(method: str, url: str, headers: dict[str, str]) -> tuple[int, dict[str, list[str]]]:
            self.assertTrue(url.startswith("https://"))
            self.assertEqual(headers["User-Agent"], PUBLIC_PROBE_USER_AGENT)
            if method == "OPTIONS":
                return 204, {
                    "access-control-allow-origin": ["*"],
                    "access-control-allow-methods": ["GET, HEAD"],
                    "access-control-allow-headers": ["Accept, Cache-Control, If-None-Match"],
                }
            return 302, {"location": ["https://other.example/object"]}

        ok_redir, err_redir = verify_public_cors("https://updates.evolocal.ai/engines/verified.json", http_probe=redirect_probe)
        self.assertFalse(ok_redir)
        self.assertIn("HTTP 302", err_redir)

    def test_access_denied_multi_probe_verifies_every_url_and_fails_closed_on_partial_failure(self) -> None:
        probe_urls = [
            "https://updates.evolocal.ai/latest.json",
            "https://updates.evolocal.ai/releases/v0.0.80/SHA256SUMS",
        ]
        seen: list[tuple[str, str, str]] = []

        def deny_get(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            self.assertIn("get-bucket-cors", cmd)
            return _cp(254, stderr="An error occurred (AccessDenied) when calling GetBucketCors")

        def ok_probe(method: str, url: str, headers: dict[str, str]) -> tuple[int, dict[str, str]]:
            self.assertEqual(headers["User-Agent"], PUBLIC_PROBE_USER_AGENT)
            seen.append((method, url, headers["Origin"]))
            if method == "OPTIONS":
                return 204, {
                    "access-control-allow-origin": "*",
                    "access-control-allow-methods": "GET, HEAD",
                    "access-control-allow-headers": "Accept, Cache-Control, If-None-Match",
                }
            return 200, {
                "access-control-allow-origin": "*",
                "access-control-expose-headers": "ETag, Last-Modified, Content-Length",
            }

        out_buf = io.StringIO()
        with contextlib.redirect_stdout(out_buf):
            rc = ensure_r2_cors(
                "demo-bucket",
                "https://acct.r2.cloudflarestorage.com",
                public_probe_url=probe_urls,
                runner=deny_get,
                http_probe=ok_probe,
            )
        self.assertEqual(rc, 0)
        self.assertEqual(
            seen,
            [
                ("OPTIONS", probe_urls[0], "https://evolocal.ai"),
                ("HEAD", probe_urls[0], "https://evolocal.ai"),
                ("OPTIONS", probe_urls[1], "https://evolocal.ai"),
                ("HEAD", probe_urls[1], "https://evolocal.ai"),
            ],
        )
        self.assertIn(probe_urls[0], out_buf.getvalue())
        self.assertIn(probe_urls[1], out_buf.getvalue())

        def partial_fail_probe(method: str, url: str, headers: dict[str, str]) -> tuple[int, dict[str, str]]:
            self.assertEqual(headers["Origin"], "https://evolocal.ai")
            if url == probe_urls[1] and method == "HEAD":
                return 404, {}
            if method == "OPTIONS":
                return 204, {
                    "access-control-allow-origin": "*",
                    "access-control-allow-methods": "GET, HEAD",
                    "access-control-allow-headers": "Accept, Cache-Control, If-None-Match",
                }
            return 200, {
                "access-control-allow-origin": "*",
                "access-control-expose-headers": "ETag, Last-Modified, Content-Length",
            }

        err_buf = io.StringIO()
        with contextlib.redirect_stderr(err_buf):
            rc_partial = ensure_r2_cors(
                "demo-bucket",
                "https://acct.r2.cloudflarestorage.com",
                public_probe_url=probe_urls,
                runner=deny_get,
                http_probe=partial_fail_probe,
            )
        self.assertEqual(rc_partial, 254)
        self.assertIn("::error::", err_buf.getvalue())
        self.assertIn("public CORS probe failed", err_buf.getvalue())
        self.assertIn("SHA256SUMS", err_buf.getvalue())

    def test_cli_main_supports_repeated_public_probe_url_and_fails_closed_on_blank_or_put_denied(self) -> None:
        probed_urls: list[str] = []

        def deny_get(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            self.assertIn("get-bucket-cors", cmd)
            return _cp(254, stderr="An error occurred (AccessDenied) when calling GetBucketCors")

        def ok_probe(method: str, url: str, headers: dict[str, str]) -> tuple[int, dict[str, str]]:
            self.assertEqual(headers["User-Agent"], PUBLIC_PROBE_USER_AGENT)
            probed_urls.append(f"{method} {url}")
            if method == "OPTIONS":
                return 204, {
                    "access-control-allow-origin": "*",
                    "access-control-allow-methods": "GET, HEAD",
                    "access-control-allow-headers": "Accept, Cache-Control, If-None-Match",
                }
            return 200, {
                "access-control-allow-origin": "*",
                "access-control-expose-headers": "ETag, Last-Modified, Content-Length",
            }

        out_buf = io.StringIO()
        with contextlib.redirect_stdout(out_buf):
            rc = ensure_r2_cors_main(
                [
                    "--bucket", "demo-bucket",
                    "--endpoint-url", "https://acct.r2.cloudflarestorage.com",
                    "--public-probe-url", "https://updates.evolocal.ai/latest.json",
                    "--public-probe-url", "https://updates.evolocal.ai/releases/v0.0.80/SHA256SUMS",
                ],
                runner=deny_get,
                http_probe=ok_probe,
            )
        self.assertEqual(rc, 0)
        self.assertEqual(
            probed_urls,
            [
                "OPTIONS https://updates.evolocal.ai/latest.json",
                "HEAD https://updates.evolocal.ai/latest.json",
                "OPTIONS https://updates.evolocal.ai/releases/v0.0.80/SHA256SUMS",
                "HEAD https://updates.evolocal.ai/releases/v0.0.80/SHA256SUMS",
            ],
        )

        blank_err = io.StringIO()
        with contextlib.redirect_stderr(blank_err):
            rc_blank = ensure_r2_cors_main(
                [
                    "--bucket", "demo-bucket",
                    "--endpoint-url", "https://acct.r2.cloudflarestorage.com",
                    "--public-probe-url", "",
                ],
                runner=deny_get,
                http_probe=ok_probe,
            )
        self.assertEqual(rc_blank, 254)
        self.assertIn("::error::", blank_err.getvalue())

        def deny_put(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if "get-bucket-cors" in cmd:
                return _cp(254, stderr="An error occurred (NoSuchCORSConfiguration)")
            return _cp(254, stderr="An error occurred (AccessDenied) when calling PutBucketCors")

        def missing_cors_probe(method: str, url: str, headers: dict[str, str]) -> tuple[int, dict[str, str]]:
            self.assertTrue(url.startswith("https://"))
            self.assertEqual(headers["Origin"], "https://evolocal.ai")
            return (204 if method == "OPTIONS" else 200), {}

        put_err = io.StringIO()
        with contextlib.redirect_stderr(put_err):
            rc_put = ensure_r2_cors_main(
                [
                    "--bucket", "demo-bucket",
                    "--endpoint-url", "https://acct.r2.cloudflarestorage.com",
                    "--public-probe-url", "https://updates.evolocal.ai/latest.json",
                ],
                runner=deny_put,
                http_probe=missing_cors_probe,
            )
        self.assertEqual(rc_put, 254)
        self.assertIn("PutBucketCors", put_err.getvalue())
        self.assertIn("public CORS probe failed", put_err.getvalue())

    def test_verify_public_cors_rejects_credentials_whitespace_and_http_exception(self) -> None:
        cred_url = "https://probeuser:secretpass@updates.evolocal.ai/latest.json"
        ok_cred, err_cred = verify_public_cors(cred_url)
        self.assertFalse(ok_cred)
        self.assertIn("credentials", err_cred)
        self.assertNotIn("probeuser", err_cred)
        self.assertNotIn("secretpass", err_cred)

        def deny_get(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            self.assertIn("get-bucket-cors", cmd)
            return _cp(254, stderr="An error occurred (AccessDenied) when calling GetBucketCors")

        for bad_cred_url in (
            cred_url,
            f" {cred_url}",
            f"\u00a0{cred_url}",
            cred_url.replace("://", ": //"),
        ):
            cred_err = io.StringIO()
            with contextlib.redirect_stderr(cred_err):
                rc_cred = ensure_r2_cors(
                    "demo-bucket",
                    "https://acct.r2.cloudflarestorage.com",
                    public_probe_url=[bad_cred_url],
                    runner=deny_get,
                )
            self.assertEqual(rc_cred, 254)
            self.assertNotIn("probeuser", cred_err.getvalue())
            self.assertNotIn("secretpass", cred_err.getvalue())

        signed_url = "https://updates.evolocal.ai/latest.json?X-Amz-Signature=sigsecretvalue#fragsecret"
        ok_headers = {
            "access-control-allow-origin": "*",
            "access-control-allow-methods": "GET, HEAD",
            "access-control-allow-headers": "*",
            "access-control-expose-headers": "*",
        }

        def signed_ok_probe(method: str, url: str, headers: dict[str, str]) -> tuple[int, dict[str, str]]:
            self.assertEqual(url, signed_url)
            self.assertEqual(headers["User-Agent"], PUBLIC_PROBE_USER_AGENT)
            return (204 if method == "OPTIONS" else 200), ok_headers

        ok_buf = io.StringIO()
        with contextlib.redirect_stdout(ok_buf):
            rc_sig_ok = ensure_r2_cors(
                "demo-bucket",
                "https://acct.r2.cloudflarestorage.com",
                public_probe_url=[signed_url, signed_url],
                runner=deny_get,
                http_probe=signed_ok_probe,
            )
        self.assertEqual(rc_sig_ok, 0)
        self.assertNotIn("sigsecretvalue", ok_buf.getvalue())
        self.assertNotIn("fragsecret", ok_buf.getvalue())

        def signed_exc_probe(method: str, url: str, headers: dict[str, str]) -> tuple[int, dict[str, str]]:
            self.assertEqual(headers["User-Agent"], PUBLIC_PROBE_USER_AGENT)
            if method == "HEAD":
                raise http.client.BadStatusLine(url)
            return 204, ok_headers

        err_sig_buf = io.StringIO()
        with contextlib.redirect_stderr(err_sig_buf):
            rc_sig_err = ensure_r2_cors(
                "demo-bucket",
                "https://acct.r2.cloudflarestorage.com",
                public_probe_url=[signed_url],
                runner=deny_get,
                http_probe=signed_exc_probe,
            )
        self.assertEqual(rc_sig_err, 254)
        self.assertNotIn("sigsecretvalue", err_sig_buf.getvalue())
        self.assertNotIn("fragsecret", err_sig_buf.getvalue())

        ok_ws, err_ws = verify_public_cors("https://updates.evolocal.ai/latest.json\n")
        self.assertFalse(ok_ws)
        self.assertIn("whitespace", err_ws)

        def broken_http_probe(method: str, url: str, headers: dict[str, str]) -> tuple[int, dict[str, list[str]]]:
            self.assertEqual(method, "OPTIONS")
            self.assertTrue(url.startswith("https://"))
            self.assertEqual(headers["User-Agent"], PUBLIC_PROBE_USER_AGENT)
            raise http.client.BadStatusLine("corrupted-status")

        ok_exc, err_exc = verify_public_cors(
            "https://updates.evolocal.ai/latest.json",
            http_probe=broken_http_probe,
        )
        self.assertFalse(ok_exc)
        self.assertIn("OPTIONS", err_exc)
        self.assertIn("corrupted-status", err_exc)


if __name__ == "__main__":
    unittest.main()
