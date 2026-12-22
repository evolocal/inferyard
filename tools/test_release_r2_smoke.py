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
    def __init__(self, routes: dict[str, bytes], *, reject_head_paths: set[str] | None = None) -> None:
        self.routes, self.reject_head_paths = dict(routes), set(reject_head_paths or set())
        self.head_requests, self.ranged_get_requests = list[str](), list[str]()
        fx = self

        class _H(http.server.BaseHTTPRequestHandler):
            def do_HEAD(self) -> None:
                fx.head_requests.append(self.path)
                if self.path in fx.reject_head_paths:
                    self.send_response(405); self.end_headers(); return
                if (body := fx.routes.get(self.path)) is None:
                    self.send_response(404); self.end_headers(); return
                self.send_response(200); self.send_header("Content-Length", str(len(body))); self.end_headers()

            def do_GET(self) -> None:
                if (body := fx.routes.get(self.path)) is None:
                    self.send_response(404); self.end_headers(); return
                if self.headers.get("Range") == "bytes=0-0" and body:
                    fx.ranged_get_requests.append(self.path)
                    self.send_response(206); self.send_header("Content-Range", f"bytes 0-0/{len(body)}")
                    self.send_header("Content-Length", "1"); self.end_headers(); self.wfile.write(body[:1]); return
                self.send_response(200); self.send_header("Content-Length", str(len(body))); self.end_headers(); self.wfile.write(body)

            def log_message(self, fmt: str, *args: str | int | float | bool | None) -> None:
                del fmt, args

        self._server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), _H)
        self.base_url = f"http://127.0.0.1:{int(self._server.server_address[1])}"
        self._thread = threading.Thread(target=self._server.serve_forever, daemon=True)

    def __enter__(self) -> _FixtureServer:
        self._thread.start(); return self

    def __exit__(self, _exc_type: type[BaseException] | None, _exc_val: BaseException | None, _exc_tb: BaseException | None) -> None:
        self._server.shutdown(); self._server.server_close(); self._thread.join(timeout=5)


def _release_routes(
    base_url: str, *, version: str = "0.12.3", omit_manifest: set[str] | None = None,
    omit_routes: set[str] | None = None, omit_sha: set[str] | None = None,
    corrupt_sha: str | None = None, fallback_tag: str | None = None,
) -> dict[str, bytes]:
    tag = f"v{version}"
    om_m, om_r, om_s = omit_manifest or set(), omit_routes or set(), omit_sha or set()
    routes: dict[str, bytes] = {"/install.sh": b"#!/bin/sh\n", "/install.ps1": b"Write-Output 1\n"}
    sha_lines, assets = list[str](), list[dict[str, str | int]]()
    for name in smoke.required_binary_assets(version):
        payload = f"bin:{name}".encode()
        digest = hashlib.sha256(payload).hexdigest()
        if name == corrupt_sha:
            sha_lines.append(f"bad-sha  {name}\n")
        elif name not in om_s:
            sha_lines.append(f"{digest}  {name}\n")
        if name not in om_r:
            routes[f"/releases/{tag}/{name}"] = payload
        routes[f"/github/{tag}/{name}"] = payload
        if name not in om_m:
            assets.append({"name": name, "browser_download_url": f"{base_url}/releases/{tag}/{name}", "fallback_download_url": f"{base_url}/github/{tag}/{name}", "size": len(payload)})
    sha_bytes = "".join(sha_lines).encode()
    if "SHA256SUMS" not in om_r:
        routes[f"/releases/{tag}/SHA256SUMS"] = sha_bytes
    routes[f"/github/{tag}/SHA256SUMS"] = sha_bytes
    if "SHA256SUMS" not in om_m:
        assets.append({"name": "SHA256SUMS", "browser_download_url": f"{base_url}/releases/{tag}/SHA256SUMS", "fallback_download_url": f"{base_url}/github/{tag}/SHA256SUMS", "size": len(sha_bytes)})
    routes["/latest.json"] = json.dumps({"tag_name": tag, "html_url": f"https://github.com/evolocal/inferyard/releases/tag/{tag}", "draft": False, "prerelease": False, "assets": assets}).encode()
    routes["/github/latest"] = json.dumps({"tag_name": fallback_tag or tag, "draft": False, "prerelease": False}).encode()
    return routes


def _engine_routes(
    base_url: str, *, omit_ids: set[str] | None = None, tamper_sha: str | None = None, truncate_id: str | None = None,
) -> tuple[dict[str, bytes], bytes]:
    specs = (
        ("llama-cpp-darwin-arm64", "llama-cpp", "b1000", "darwin-arm64", "llama-b1000.tar.gz", b"llama-engine-payload-0123456789"),
        ("polystrata-linux-amd64", "polystrata", "v1.0.0", "linux-amd64", "polystrata.tar.gz", b"polystrata-payload-abcdef"),
    )
    routes, exp_assets, r2_assets = dict[str, bytes](), list[dict[str, str | int]](), list[dict[str, str | int]]()
    for aid, fam, rel, plat, fn, payload in specs:
        digest = hashlib.sha256(payload).hexdigest()
        rk = f"engines/blobs/{digest}/{fn}"
        entry: dict[str, str | int] = {"id": aid, "family": fam, "release_id": rel, "platform": plat, "role": "runtime", "filename": fn, "r2_key": rk, "r2_url": f"{base_url}/{rk}", "sha256": digest, "bytes": len(payload)}
        exp_assets.append(entry)
        if aid not in (omit_ids or set()):
            re_e = dict(entry)
            if aid == tamper_sha:
                re_e["sha256"] = ("0" if digest[0] != "0" else "1") + digest[1:]
            r2_assets.append(re_e)
            routes[f"/{rk}"] = payload[:-4] if aid == truncate_id else payload
    routes["/engines/manifest.json"] = json.dumps({"schema_version": 1, "mirror_base": base_url, "total_bytes": sum(int(a["bytes"]) for a in r2_assets), "assets": r2_assets}).encode()
    return routes, json.dumps({"schema_version": 1, "mirror_base": base_url, "total_bytes": sum(int(a["bytes"]) for a in exp_assets), "assets": exp_assets}).encode()


def _verified_catalog_bytes(
    *,
    generated_at: str = "2026-12-22T03:00:00Z",
    llama_version: str = "b12973",
    llama_sha: str | None = None,
    runtime_sha: str | None = None,
    schema_version: int = 1,
    omit_track: bool = False,
) -> bytes:
    eng_sha = llama_sha or hashlib.sha256(b"llama-engine-payload-0123456789").hexdigest()
    rt_sha = runtime_sha or hashlib.sha256(b"cuda-runtime-payload").hexdigest()
    releases: list[dict[str, smoke.JsonData]] = [
        {
            "track": "llama-cpp-upstream",
            "id": f"llama-cpp-upstream-{llama_version}",
            "version": llama_version,
            "revision": llama_version,
            "distribution": "ggml-org",
            "channel": "snapshot",
            "release_url": f"https://github.com/ggml-org/llama.cpp/releases/tag/{llama_version}",
            "min_inferyard_version": "0.0.1",
            "upstream": {"kind": "github_release", "repo": "ggml-org/llama.cpp"},
            "verification": {"status": "baseline_pinned", "verified_at": generated_at, "required_targets": ["darwin/arm64"], "attestations": []},
            "builds": [
                {
                    "id": "llama-cpp-darwin-arm64",
                    "platform": "darwin/arm64",
                    "variant": "Metal / CPU",
                    "acquire_mode": "direct_download",
                    "auto_install": True,
                    "artifacts": [
                        {
                            "id": "llama-cpp-darwin-arm64",
                            "family": "llama-cpp",
                            "release_id": f"llama-cpp-upstream-{llama_version}",
                            "platform": "darwin/arm64",
                            "role": "engine",
                            "filename": "llama-b1000.tar.gz",
                            "url": "https://github.com/ggml-org/llama.cpp/releases/download/b1000/llama-b1000.tar.gz",
                            "sha256": eng_sha,
                            "bytes": 31,
                            "tier2_mirror": True,
                        }
                    ],
                }
            ],
        }
    ]
    engines: dict[str, smoke.JsonData] = {"llama-cpp": {"id": "llama-cpp", "name": "llama.cpp", "model_format": "gguf", "homepage_url": "https://github.com/ggml-org/llama.cpp", "releases_url": "https://github.com/ggml-org/llama.cpp/releases", "releases": releases}}
    if not omit_track:
        engines["mlx-lm"] = {
            "id": "mlx-lm", "name": "mlx-lm", "model_format": "directory",
            "homepage_url": "https://github.com/ml-explore/mlx-lm", "releases_url": "https://pypi.org/project/mlx-lm/#history",
            "releases": [
                {
                    "track": "mlx-lm", "id": "mlx-lm-0.32.2", "version": "0.32.2", "revision": "0.32.2",
                    "distribution": "PyPI", "channel": "stable", "release_url": "https://pypi.org/project/mlx-lm/0.32.2/",
                    "min_inferyard_version": "0.0.1", "upstream": {"kind": "pypi_package", "package": "mlx-lm"},
                    "verification": {"status": "baseline_pinned", "verified_at": generated_at, "required_targets": ["darwin/arm64"], "attestations": []},
                    "builds": [{"id": "engine-mlx-lm-macos-arm64", "platform": "darwin/arm64", "variant": "Python venv", "acquire_mode": "managed_venv", "auto_install": True, "artifacts": []}],
                }
            ],
        }
    doc: dict[str, smoke.JsonData] = {
        "schema_version": schema_version,
        "generated_at": generated_at,
        "mirror_base": "https://updates.evolocal.ai",
        "shared_runtimes": {
            "linux-cuda-12.8-cudart": {
                "id": "runtime-linux-cuda-cudart", "family": "llama-cpp", "release_id": "cuda-12.8",
                "platform": "linux/amd64", "role": "runtime", "filename": "cudart.whl",
                "url": "https://files.pythonhosted.org/packages/cudart.whl", "sha256": rt_sha, "bytes": 20, "tier2_mirror": True,
            }
        },
        "engines": engines,
    }
    return json.dumps(doc).encode()


class ReleaseR2SmokeTest(unittest.TestCase):
    def test_release_happy_path_head_405_fallback_and_combined_engines(self) -> None:
        dmg_path = "/releases/v0.12.3/inferyard-studio-v0.12.3-darwin-arm64.dmg"
        with _FixtureServer({}, reject_head_paths={dmg_path}) as srv:
            srv.routes.update(_release_routes(srv.base_url))
            eng_routes, exp_bytes = _engine_routes(srv.base_url)
            srv.routes.update(eng_routes)
            with tempfile.TemporaryDirectory() as tmp:
                exp_p, sum_p = Path(tmp) / "exp.json", Path(tmp) / "summary.json"
                exp_p.write_bytes(exp_bytes)
                out = io.StringIO()
                with contextlib.redirect_stdout(out):
                    rc = smoke.main([
                        "--manifest-url", f"{srv.base_url}/latest.json", "--fallback-url", f"{srv.base_url}/github/latest",
                        "--check-fallback-urls", "--check-engines", "--engines-manifest-url", f"{srv.base_url}/engines/manifest.json",
                        "--expected-engines-json", str(exp_p), "--summary-json", str(sum_p),
                    ])
                self.assertEqual(rc, smoke.EXIT_PASS)
                self.assertIn("PASS: R2 release smoke v0.12.3", out.getvalue())
                self.assertIn("engines=2", out.getvalue())
                rep = json.loads(sum_p.read_text(encoding="utf-8"))
                self.assertEqual((rep["status"], rep["version"], rep["fallback_checked"], rep["engines_checked"]), ("PASS", "0.12.3", True, True))
                self.assertEqual((len(rep["checked_assets"]), len(rep["checked_engine_assets"]), rep["errors"]), (16, 2, []))
                self.assertIn(dmg_path, srv.ranged_get_requests)

    def test_release_failure_modes(self) -> None:
        win = "inferyard-studio-v0.12.3-windows-amd64.exe"
        cli = "inferyard-v0.12.3-linux-arm64"
        daemon = "inferyardd-v0.12.3-darwin-arm64"
        cases = (
            ("missing_manifest_asset", {"omit_manifest": {win}}, False, "missing_assets", win, win),
            ("missing_sha_entry", {"omit_sha": {cli}}, True, "errors", "SHA256SUMS missing entries", cli),
            ("corrupt_sha", {"corrupt_sha": cli}, True, "errors", "invalid SHA256SUMS line", ""),
            ("unreachable_404", {"omit_routes": {daemon}}, True, "unreachable_assets", daemon, daemon),
            ("fallback_mismatch", {"fallback_tag": "v0.12.2"}, False, "errors", "fallback tag mismatch", ""),
        )
        for label, kw, skip_fb, field, needle, needle2 in cases:
            with self.subTest(case=label), _FixtureServer({}) as srv:
                srv.routes.update(_release_routes(srv.base_url, **kw))
                s = smoke.run_smoke(manifest_url=f"{srv.base_url}/latest.json", fallback_url=f"{srv.base_url}/github/latest", skip_fallback=skip_fb)
                self.assertEqual(s["status"], "FAIL")
                val = s[field]
                assert isinstance(val, list)
                self.assertTrue(any(needle in str(x) and needle2 in str(x) for x in val))

    def test_allow_offline_and_is_safe_url(self) -> None:
        def offline_opener(_req: url_request.Request, *, timeout: float = 15.0) -> smoke._HttpResponse:
            raise url_error.URLError(socket.gaierror("DNS lookup failed"))

        with tempfile.TemporaryDirectory() as tmp:
            sp = Path(tmp) / "off.json"
            err = io.StringIO()
            with contextlib.redirect_stderr(err):
                rc = smoke.main(["--manifest-url", "https://updates.evolocal.ai/latest.json", "--allow-offline", "--summary-json", str(sp)], opener=offline_opener)
            self.assertEqual(rc, smoke.EXIT_SKIPPED_OFFLINE)
            self.assertEqual(json.loads(sp.read_text(encoding="utf-8"))["status"], "SKIPPED_OFFLINE")

        for u in ("https://updates.evolocal.ai/latest.json", "http://127.0.0.1:8080/a", "http://localhost:8080/a"):
            self.assertTrue(smoke.is_safe_url(u))
        for u in ("http://example.com/a", "http://127.0.0.1.example.com/a", "https://u:p@updates.evolocal.ai/a", "https://updates.evolocal.ai/a\n"):
            self.assertFalse(smoke.is_safe_url(u))

    def test_engines_only_parity_and_failures(self) -> None:
        def run_eng(
            *, omit_ids: set[str] | None = None, tamper_sha: str | None = None,
            truncate_id: str | None = None, add_extra: bool = False, reject_head: str | None = None,
        ) -> tuple[int, dict[str, smoke.JsonData], list[str]]:
            with _FixtureServer({}) as srv:
                routes, exp = _engine_routes(srv.base_url, omit_ids=omit_ids, tamper_sha=tamper_sha, truncate_id=truncate_id)
                if add_extra:
                    m = json.loads(routes["/engines/manifest.json"])
                    ex = {**m["assets"][0], "id": "unexpected-extra", "r2_key": f"engines/blobs/{m['assets'][0]['sha256']}/ex.tar.gz", "bytes": 5}
                    ex["r2_url"] = f"{srv.base_url}/{ex['r2_key']}"
                    m["assets"].append(ex)
                    routes["/engines/manifest.json"] = json.dumps(m).encode()
                    routes[f"/{ex['r2_key']}"] = b"12345"
                srv.routes.update(routes)
                if reject_head:
                    srv.reject_head_paths.add(next(p for p in routes if p.endswith(reject_head)))
                with tempfile.TemporaryDirectory() as tmp:
                    ep, sp = Path(tmp) / "e.json", Path(tmp) / "s.json"
                    ep.write_bytes(exp)
                    with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                        rc = smoke.main(["--engines-only", "--engines-manifest-url", f"{srv.base_url}/engines/manifest.json", "--expected-engines-json", str(ep), "--summary-json", str(sp)])
                    return rc, json.loads(sp.read_text(encoding="utf-8")), list(srv.ranged_get_requests)

        rc, rep, ranged = run_eng(reject_head="/polystrata.tar.gz")
        self.assertEqual((rc, rep["status"], rep["checked_engine_assets"]), (smoke.EXIT_PASS, "PASS", ["llama-cpp-darwin-arm64", "polystrata-linux-amd64"]))
        self.assertTrue(any(p.endswith("/polystrata.tar.gz") for p in ranged))

        for label, rc_rep, needle in (
            ("sha", run_eng(tamper_sha="llama-cpp-darwin-arm64"), "sha256 mismatch"),
            ("missing", run_eng(omit_ids={"polystrata-linux-amd64"}), "missing expected asset"),
            ("extra", run_eng(add_extra=True), "unexpected extra asset: unexpected-extra"),
            ("truncated", run_eng(truncate_id="llama-cpp-darwin-arm64"), "Content-Length mismatch"),
        ):
            with self.subTest(case=label):
                rc, rep, _ = rc_rep
                self.assertEqual((rc, rep["status"]), (smoke.EXIT_FAIL, "FAIL"))
                errs = rep["errors"]
                assert isinstance(errs, list)
                self.assertTrue(any(needle in str(e) for e in errs))

    def test_verified_engines_parity_and_mismatch_failures(self) -> None:
        exp_verified = _verified_catalog_bytes()

        def run_verified(remote_verified: bytes, *, explicit_url: bool = False) -> tuple[int, dict[str, smoke.JsonData]]:
            with _FixtureServer({}) as srv:
                routes, exp_eng = _engine_routes(srv.base_url)
                routes["/engines/verified.json"] = remote_verified
                routes["/custom/verified.json"] = remote_verified
                srv.routes.update(routes)
                with tempfile.TemporaryDirectory() as tmp:
                    ep, vp, sp = Path(tmp) / "eng.json", Path(tmp) / "verified.json", Path(tmp) / "summary.json"
                    ep.write_bytes(exp_eng)
                    vp.write_bytes(exp_verified)
                    argv = [
                        "--engines-only",
                        "--engines-manifest-url", f"{srv.base_url}/engines/manifest.json",
                        "--expected-engines-json", str(ep),
                        "--expected-verified-json", str(vp),
                        "--summary-json", str(sp),
                    ]
                    if explicit_url:
                        argv.extend(["--verified-engines-url", f"{srv.base_url}/custom/verified.json"])
                    with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                        rc = smoke.main(argv)
                    return rc, json.loads(sp.read_text(encoding="utf-8"))

        # Default derived <base>/engines/verified.json and explicit --verified-engines-url both pass.
        for explicit in (False, True):
            rc, rep = run_verified(exp_verified, explicit_url=explicit)
            self.assertEqual((rc, rep["status"], rep["verified_engines_checked"], rep["errors"]), (smoke.EXIT_PASS, "PASS", True, []))

        bad_sha = "a" * 64
        for label, payload, needle in (
            ("generated_at", _verified_catalog_bytes(generated_at="2026-12-23T00:00:00Z"), "generated_at mismatch"),
            ("track_version", _verified_catalog_bytes(llama_version="b13500"), "track version mismatch (llama-cpp-upstream)"),
            ("missing_track", _verified_catalog_bytes(omit_track=True), "missing expected track: mlx-lm"),
            ("engine_sha", _verified_catalog_bytes(llama_sha=bad_sha), "tier2 asset sha256 mismatch (llama-cpp-darwin-arm64)"),
            ("runtime_sha", _verified_catalog_bytes(runtime_sha=bad_sha), "tier2 asset sha256 mismatch (runtime-linux-cuda-cudart)"),
            ("schema_version", _verified_catalog_bytes(schema_version=2), "invalid schema_version"),
        ):
            with self.subTest(case=label):
                rc, rep = run_verified(payload)
                self.assertEqual((rc, rep["status"]), (smoke.EXIT_FAIL, "FAIL"))
                errs = rep["errors"]
                assert isinstance(errs, list)
                self.assertTrue(any(needle in str(e) for e in errs), f"{label}: {errs}")


if __name__ == "__main__":
    unittest.main()
