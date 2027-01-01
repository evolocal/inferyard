"""Unit and contract tests for tools/release_post_verify.py and unified post-release workflows."""

from __future__ import annotations

import hashlib
import io
import json
import subprocess
import sys
import tempfile
import unittest
import urllib.error
import urllib.request
from email.message import Message
from pathlib import Path
from types import TracebackType

TOOLS_DIR = Path(__file__).resolve().parent
REPO_ROOT = TOOLS_DIR.parent
sys.path.insert(0, str(TOOLS_DIR))

import release_post_verify
import release_r2_smoke

_TAG = "v0.0.81"
_VER = "0.0.81"
_BASE = "https://updates.evolocal.ai"
_MANIFEST_URL = f"{_BASE}/latest.json"
_FALLBACK_URL = "https://api.github.com/repos/evolocal/inferyard/releases/latest"
_ENGINES_URL = f"{_BASE}/engines/manifest.json"
_GOOD_CORS_HEADERS: dict[str, str] = {
    "Access-Control-Allow-Origin": "*",
    "Access-Control-Allow-Methods": "GET, HEAD",
    "Access-Control-Allow-Headers": "Accept, Cache-Control, If-None-Match",
    "Access-Control-Expose-Headers": "ETag, Last-Modified, Content-Length",
}


class _FakeHttpResponse:
    def __init__(self, status: int, body: bytes, headers: dict[str, str] | None = None) -> None:
        self.status = status
        self._body = io.BytesIO(body)
        self._hdrs = headers or {}
        if "Content-Length" not in self._hdrs:
            self._hdrs["Content-Length"] = str(len(body))

    @property
    def headers(self) -> dict[str, str]:
        return self._hdrs

    def read(self, amt: int | None = None) -> bytes:
        return self._body.read(amt)

    def __enter__(self) -> _FakeHttpResponse:
        return self

    def __exit__(
        self,
        exc_type: type[BaseException] | None,
        exc_val: BaseException | None,
        exc_tb: TracebackType | None,
    ) -> None:
        _ = (exc_type, exc_val, exc_tb)


def _build_release_fixture(version: str) -> tuple[dict[str, bytes], str]:
    tag = f"v{version}"
    bins = release_r2_smoke.required_binary_assets(version)
    files: dict[str, bytes] = {name: f"bin-{version}-{name}".encode("utf-8") for name in bins}
    sha_text = "".join(f"{hashlib.sha256(data).hexdigest()}  {name}\n" for name, data in files.items())
    files["SHA256SUMS"] = sha_text.encode("utf-8")
    assets = [
        {
            "name": name,
            "browser_download_url": f"{_BASE}/releases/{tag}/{name}",
            "fallback_download_url": f"https://github.com/evolocal/inferyard/releases/download/{tag}/{name}",
            "size": len(data),
        }
        for name, data in files.items()
    ]
    manifest = json.dumps(
        {
            "tag_name": tag,
            "name": tag,
            "body": "Release notes",
            "html_url": f"https://github.com/evolocal/inferyard/releases/tag/{tag}",
            "draft": False,
            "prerelease": False,
            "published_at": "2027-01-01T00:00:00Z",
            "assets": assets,
        }
    ).encode("utf-8")
    gh_latest = json.dumps({"tag_name": tag, "draft": False, "prerelease": False}).encode("utf-8")
    engine_blob = b"engine-archive-payload"
    engine_manifest = json.dumps(
        {
            "schema_version": 1,
            "mirror_base": _BASE,
            "total_bytes": len(engine_blob),
            "assets": [
                {
                    "id": "llama-cpp-darwin-arm64",
                    "r2_key": "engines/blobs/llama.tar.gz",
                    "r2_url": f"{_BASE}/engines/blobs/llama.tar.gz",
                    "sha256": hashlib.sha256(engine_blob).hexdigest(),
                    "bytes": len(engine_blob),
                }
            ],
        }
    ).encode("utf-8")
    routes: dict[str, bytes] = {
        _MANIFEST_URL: manifest,
        _FALLBACK_URL: gh_latest,
        f"{_BASE}/install.sh": b"#!/bin/sh\necho ok\n",
        f"{_BASE}/install.ps1": b"Write-Host ok\r\n",
        _ENGINES_URL: engine_manifest,
        f"{_BASE}/engines/blobs/llama.tar.gz": engine_blob,
    }
    for name, data in files.items():
        routes[f"{_BASE}/releases/{tag}/{name}"] = data
        routes[f"https://github.com/evolocal/inferyard/releases/download/{tag}/{name}"] = data
    return routes, hashlib.sha256(files["SHA256SUMS"]).hexdigest()


def _good_cors_probe(method: str, url: str, headers: dict[str, str]) -> tuple[int, dict[str, str]]:
    _ = (method, url, headers)
    return 200, _GOOD_CORS_HEADERS


def _noop_sleep(seconds: float) -> None:
    _ = seconds


def _unexpected_opener(req: urllib.request.Request, *, timeout: float = 15.0) -> _FakeHttpResponse:
    raise AssertionError(f"unexpected network request {req.full_url} (timeout={timeout})")


def _unexpected_cors(method: str, url: str, headers: dict[str, str]) -> tuple[int, dict[str, str]]:
    raise AssertionError(f"unexpected CORS probe {method} {url} ({headers})")


class ReleasePostVerifyTests(unittest.TestCase):
    def _make_opener(
        self,
        routes: dict[str, bytes],
        *,
        stale_manifest_polls: int = 0,
        stale_manifest_body: bytes = b"",
    ) -> release_r2_smoke.UrlOpener:
        manifest_calls = 0

        def opener(req: urllib.request.Request, *, timeout: float = 15.0) -> _FakeHttpResponse:
            _ = timeout
            nonlocal manifest_calls
            url = req.full_url
            if url == _MANIFEST_URL:
                manifest_calls += 1
                if manifest_calls <= stale_manifest_polls:
                    return _FakeHttpResponse(200, stale_manifest_body)
            data = routes.get(url)
            if data is None:
                raise urllib.error.HTTPError(url, 404, "Not Found", Message(), io.BytesIO(b""))
            return _FakeHttpResponse(200, data)

        return opener

    def test_converges_after_stale_cdn_and_verifies_checksums_cors_fallback_and_engines(self) -> None:
        routes, checksums_sha = _build_release_fixture(_VER)
        old_routes, _ = _build_release_fixture("0.0.80")
        sleeps: list[float] = []
        cors_seen: list[tuple[str, str]] = []

        def fake_cors(method: str, url: str, headers: dict[str, str]) -> tuple[int, dict[str, str]]:
            _ = headers
            cors_seen.append((method, url))
            return 200, _GOOD_CORS_HEADERS

        with tempfile.TemporaryDirectory() as tmp:
            summary_path = Path(tmp) / "summary.json"
            rc = release_post_verify.main(
                [
                    "--tag", _TAG,
                    "--expected-checksums-sha256", checksums_sha,
                    "--attempts", "3",
                    "--interval", "12.5",
                    "--summary-json", str(summary_path),
                ],
                opener=self._make_opener(
                    routes,
                    stale_manifest_polls=1,
                    stale_manifest_body=old_routes[_MANIFEST_URL],
                ),
                http_probe=fake_cors,
                sleep_fn=sleeps.append,
            )
            self.assertEqual(rc, 0)
            self.assertEqual(sleeps, [12.5])
            summary = json.loads(summary_path.read_text(encoding="utf-8"))
            self.assertEqual(summary["status"], "PASS")
            self.assertEqual(summary["attempts"], 2)
            self.assertTrue(summary["converged"])
            self.assertTrue(summary["checksums_sha256_verified"])
            self.assertEqual(summary["checksums_sha256_actual"], checksums_sha)
            self.assertTrue(summary["release_smoke"]["fallback_checked"])
            self.assertTrue(summary["engines_smoke"]["engines_checked"])
            probed_urls = {url for _, url in cors_seen}
            self.assertEqual(probed_urls, {_MANIFEST_URL, f"{_BASE}/releases/{_TAG}/SHA256SUMS"})

    def test_same_length_corruption_must_fail_on_each_public_channel(self) -> None:
        name = f"inferyard-v{_VER}-linux-amd64"
        for base in (f"{_BASE}/releases", "https://github.com/evolocal/inferyard/releases/download"):
            with self.subTest(channel=base):
                routes, sha = _build_release_fixture(_VER)
                url = f"{base}/{_TAG}/{name}"
                original = routes[url]
                routes[url] = bytes([original[0] ^ 1]) + original[1:]
                result = release_post_verify.verify_post_release(
                    tag=_TAG, expected_checksums_sha256=sha, opener=self._make_opener(routes),
                    http_probe=_good_cors_probe, sleep_fn=_noop_sleep,
                )
                self.assertEqual(result["status"], "FAIL")
                self.assertIn(name, str(result["errors"]))
                self.assertIn("digest mismatch", str(result["errors"]))

    def test_content_verification_runs_once_per_binary_only_after_convergence(self) -> None:
        routes, sha = _build_release_fixture(_VER)
        stale, _ = _build_release_fixture("0.0.80")
        get = self._make_opener(routes, stale_manifest_polls=1, stale_manifest_body=stale[_MANIFEST_URL])
        downloads: list[str] = []
        names = release_r2_smoke.required_binary_assets(_VER)

        def record(req: urllib.request.Request, *, timeout: float) -> _FakeHttpResponse:
            if req.get_method() == "GET" and req.full_url.split("/")[-1] in names:
                self.assertIsNone(req.get_header("Range"))
                downloads.append(req.full_url)
            return get(req, timeout=timeout)

        result = release_post_verify.verify_post_release(tag=_TAG, expected_checksums_sha256=sha, attempts=2,
                                                         interval=0, opener=record, http_probe=_good_cors_probe)
        self.assertEqual(result["status"], "PASS", result["errors"])
        self.assertEqual(result["attempts"], 2)
        self.assertCountEqual(downloads, [url for url in routes if url.split("/")[-1] in names])
        self.assertEqual(len(downloads), 2 * len(names))
        for channel in ("r2", "github"):
            digests = result["verified_downloads"][channel]
            self.assertEqual(set(digests), {*names, "SHA256SUMS"})
            self.assertEqual(digests["SHA256SUMS"], sha)
            for name in names:
                self.assertEqual(digests[name], hashlib.sha256(routes[f"{_BASE}/releases/{_TAG}/{name}"]).hexdigest())
        downloads.clear()
        release_r2_smoke.run_smoke(check_fallback_urls=True, opener=record)
        self.assertEqual(downloads, [])

    def test_content_fails_on_truncation_swapped_channel_or_fallback_checksum(self) -> None:
        routes, sha = _build_release_fixture(_VER)
        gh_base = f"https://github.com/evolocal/inferyard/releases/download/{_TAG}"
        name = release_r2_smoke.required_binary_assets(_VER)[0]
        for case in ("short", "partial", "swapped", "github-checksums"):
            with self.subTest(case=case):
                data = routes.copy()
                if case == "swapped":
                    manifest = json.loads(data[_MANIFEST_URL])
                    item = manifest["assets"][0]
                    item["fallback_download_url"] = item["browser_download_url"]
                    data[_MANIFEST_URL] = json.dumps(manifest).encode()
                if case == "github-checksums":
                    data[f"{gh_base}/SHA256SUMS"] += b"\n"
                get = self._make_opener(data)

                def broken(req: urllib.request.Request, *, timeout: float, failure: str = case,
                           source: release_r2_smoke.UrlOpener = get) -> _FakeHttpResponse:
                    if req.get_method() == "GET" and req.full_url == f"{gh_base}/{name}" and failure in ("short", "partial"):
                        return _FakeHttpResponse(206 if failure == "partial" else 200, routes[req.full_url][:-1])
                    return source(req, timeout=timeout)

                summary = release_post_verify.verify_post_release(tag=_TAG, expected_checksums_sha256=sha, attempts=1,
                                                                  opener=broken, http_probe=_good_cors_probe)
                self.assertEqual(summary["status"], "FAIL")
                self.assertTrue(summary["errors"])

    def test_aborts_immediately_on_public_checksums_digest_conflict(self) -> None:
        routes, checksums_sha = _build_release_fixture(_VER)
        routes[f"{_BASE}/releases/{_TAG}/SHA256SUMS"] = b"tampered-checksums\n"
        sleeps: list[float] = []
        cors_calls: list[str] = []

        def fake_cors(method: str, url: str, headers: dict[str, str]) -> tuple[int, dict[str, str]]:
            _ = (method, headers)
            cors_calls.append(url)
            return 200, _GOOD_CORS_HEADERS

        summary = release_post_verify.verify_post_release(
            tag=_TAG,
            expected_checksums_sha256=checksums_sha,
            attempts=5,
            interval=30.0,
            opener=self._make_opener(routes),
            http_probe=fake_cors,
            sleep_fn=sleeps.append,
        )
        self.assertEqual(summary["status"], "FAIL")
        self.assertEqual(summary["attempts"], 1)
        self.assertFalse(summary["converged"])
        self.assertFalse(summary["checksums_sha256_verified"])
        self.assertEqual(sleeps, [])
        self.assertEqual(cors_calls, [])
        self.assertTrue(any("digest mismatch" in str(e) for e in summary["errors"]))

    def test_fails_when_cdn_never_converges_or_cors_or_fallback_or_engines_fail(self) -> None:
        routes, checksums_sha = _build_release_fixture(_VER)
        old_routes, _ = _build_release_fixture("0.0.80")

        with self.subTest(case="non_convergence"):
            sleeps: list[float] = []
            summary = release_post_verify.verify_post_release(
                tag=_TAG,
                expected_checksums_sha256=checksums_sha,
                attempts=2,
                interval=5.0,
                opener=self._make_opener(
                    routes,
                    stale_manifest_polls=5,
                    stale_manifest_body=old_routes[_MANIFEST_URL],
                ),
                http_probe=_good_cors_probe,
                sleep_fn=sleeps.append,
            )
            self.assertEqual(summary["status"], "FAIL")
            self.assertEqual(summary["attempts"], 2)
            self.assertEqual(sleeps, [5.0])
            self.assertTrue(any("tag mismatch" in str(e) for e in summary["errors"]))

        with self.subTest(case="cors_failure"):
            def bad_cors(method: str, url: str, headers: dict[str, str]) -> tuple[int, dict[str, str]]:
                _ = (method, headers)
                if url.endswith("SHA256SUMS"):
                    return 200, {}
                return 200, _GOOD_CORS_HEADERS

            summary = release_post_verify.verify_post_release(
                tag=_TAG,
                expected_checksums_sha256=checksums_sha,
                attempts=1,
                interval=0.0,
                opener=self._make_opener(routes),
                http_probe=bad_cors,
                sleep_fn=_noop_sleep,
            )
            self.assertEqual(summary["status"], "FAIL")
            self.assertTrue(any("public CORS check failed" in str(e) for e in summary["errors"]))

        with self.subTest(case="fallback_asset_missing"):
            broken_fb = dict(routes)
            del broken_fb[
                f"https://github.com/evolocal/inferyard/releases/download/{_TAG}/inferyard-v{_VER}-linux-amd64"
            ]
            summary = release_post_verify.verify_post_release(
                tag=_TAG,
                expected_checksums_sha256=checksums_sha,
                attempts=1,
                interval=0.0,
                opener=self._make_opener(broken_fb),
                http_probe=_good_cors_probe,
                sleep_fn=_noop_sleep,
            )
            self.assertEqual(summary["status"], "FAIL")
            self.assertTrue(any("fallback asset unreachable" in str(e) for e in summary["errors"]))

        with self.subTest(case="engine_mirror_failure"):
            broken_eng = dict(routes)
            del broken_eng[f"{_BASE}/engines/blobs/llama.tar.gz"]
            summary = release_post_verify.verify_post_release(
                tag=_TAG,
                expected_checksums_sha256=checksums_sha,
                attempts=1,
                interval=0.0,
                opener=self._make_opener(broken_eng),
                http_probe=_good_cors_probe,
                sleep_fn=_noop_sleep,
            )
            self.assertEqual(summary["status"], "FAIL")
            self.assertTrue(any("engine asset unreachable" in str(e) for e in summary["errors"]))

    def test_rejects_missing_reference_digest_on_cli_and_api(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            summary_path = Path(tmp) / "summary.json"
            with self.assertRaises(SystemExit) as cli_exit:
                release_post_verify.main(
                    ["--tag", _TAG, "--summary-json", str(summary_path)],
                    opener=_unexpected_opener,
                    http_probe=_unexpected_cors,
                )
            self.assertNotEqual(cli_exit.exception.code, 0)
            self.assertFalse(summary_path.exists())

            proc = subprocess.run(
                [sys.executable, str(TOOLS_DIR / "release_post_verify.py"), "--tag", _TAG, "--summary-json", str(summary_path)],
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertNotEqual(proc.returncode, 0)
            self.assertIn("--expected-checksums-sha256", proc.stderr)
            self.assertFalse(summary_path.exists())

        for omitted in (None, "", "   "):
            with self.subTest(expected_checksums_sha256=omitted):
                with self.assertRaisesRegex(ValueError, "expected_checksums_sha256"):
                    release_post_verify.verify_post_release(
                        tag=_TAG,
                        expected_checksums_sha256=omitted,
                        opener=_unexpected_opener,
                        http_probe=_unexpected_cors,
                        sleep_fn=_noop_sleep,
                    )

    def test_rejects_invalid_inputs_fail_closed(self) -> None:
        valid_sha = "a" * 64
        for bad_args in (
            ["--tag", "0.0.81", "--expected-checksums-sha256", valid_sha],
            ["--tag", _TAG, "--expected-checksums-sha256", ""],
            ["--tag", _TAG, "--expected-checksums-sha256", "Z" * 64],
            ["--tag", _TAG, "--expected-checksums-sha256", valid_sha, "--manifest-url", "http://updates.evolocal.ai/latest.json"],
            ["--tag", _TAG, "--expected-checksums-sha256", valid_sha, "--attempts", "0"],
        ):
            with self.subTest(args=bad_args):
                rc = release_post_verify.main(
                    bad_args,
                    opener=_unexpected_opener,
                    http_probe=_unexpected_cors,
                )
                self.assertEqual(rc, 1)

    def test_workflows_unify_recovery_and_guard_post_release_verify_against_upstream_skips(self) -> None:
        release_yml = (REPO_ROOT / ".github/workflows/release.yml").read_text(encoding="utf-8")
        recover_yml = (REPO_ROOT / ".github/workflows/recover-release-r2.yml").read_text(encoding="utf-8")
        skill_md = (REPO_ROOT / ".agents/skills/release/SKILL.md").read_text(encoding="utf-8")

        for retired in ("r2_sync_tag", "r2_sync_only", "existing_release"):
            self.assertNotIn(retired, release_yml, msg=f"release.yml still contains retired {retired!r}")

        promotion = (REPO_ROOT / ".github/workflows/promote-release.yml").read_text(encoding="utf-8")
        release_verify, release_gate = promotion.split("\n  post-release-verify:\n", 1)[1].split(
            "\n  verify-gate:\n", 1
        )
        for token in (
            "!failure()",
            "!cancelled()",
            "needs.metadata.result == 'success'",
            "needs.github-release.result == 'success'",
            "tools/release_post_verify.py",
            "--expected-checksums-sha256",
        ):
            self.assertIn(token, release_verify, msg=f"release.yml post-release-verify missing {token!r}")
        for token in (
            "!cancelled()",
            "tools/release_verify_gate.py --mode promotion",
            "VERIFY_RESULT: ${{ needs.post-release-verify.result }}",
        ):
            self.assertIn(token, release_gate, msg=f"release.yml verify-gate missing {token!r}")

        self.assertIn("validate:", recover_yml)
        self.assertIn('if [ "$REF" != "refs/heads/main" ]; then', recover_yml)
        self.assertIn("default: false", recover_yml)
        self.assertIn("contents: read", recover_yml)
        self.assertNotIn("contents: write", recover_yml)
        self.assertIn("group: r2-updates-publish", recover_yml)

        recover_verify, recover_gate = recover_yml.split("\n  post-release-verify:\n", 1)[1].split(
            "\n  verify-gate:\n", 1
        )
        for token in (
            "!failure()",
            "!cancelled()",
            "needs.validate.result == 'success'",
            "needs.recover.result == 'success'",
            "inputs.apply == true || needs.recover.outputs.already_complete == 'true'",
            "tools/release_post_verify.py",
            "--expected-checksums-sha256",
        ):
            self.assertIn(token, recover_verify, msg=f"recover-release-r2.yml post-release-verify missing {token!r}")
        for token in (
            "!cancelled()",
            "tools/release_verify_gate.py --mode recover",
            "VERIFY_RESULT: ${{ needs.post-release-verify.result }}",
        ):
            self.assertIn(token, recover_gate, msg=f"recover-release-r2.yml verify-gate missing {token!r}")

        self.assertNotIn("git tag -d", skill_md)
        self.assertNotIn("push origin :refs/tags/", skill_md)
        self.assertIn(".github/workflows/recover-release-r2.yml", skill_md)


if __name__ == "__main__":
    unittest.main()
