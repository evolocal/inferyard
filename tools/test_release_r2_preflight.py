"""Fault-injection and boundary tests for tools/release_r2_preflight.py."""

from __future__ import annotations

import hashlib
import io
import json
import os
import subprocess
import sys
import tempfile
import unittest
import urllib.error
import urllib.request
from email.message import Message
from pathlib import Path
from types import TracebackType
from unittest import mock

TOOLS_DIR = Path(__file__).resolve().parent
if str(TOOLS_DIR) not in sys.path:
    sys.path.insert(0, str(TOOLS_DIR))

import r2_account_budget as budget
import release_r2_preflight as preflight
import release_r2_smoke as smoke

GB = budget.BYTES_PER_GB
_EP = "https://acct1.r2.cloudflarestorage.com"
_BUCKET = "evolocal-updates"
_MANIFEST_URL = "https://updates.evolocal.ai/latest.json"
_ENGINES_URL = "https://updates.evolocal.ai/engines/manifest.json"
_SHA_HEX = "a" * 64
_GO_TARGETS = ("darwin-arm64", "darwin-amd64", "linux-amd64", "linux-arm64", "windows-amd64.exe")


def _cp(rc: int, stdout: str = "", stderr: str = "") -> subprocess.CompletedProcess[str]:
    return subprocess.CompletedProcess(args=[], returncode=rc, stdout=stdout, stderr=stderr)


class _FakeHttpResp:
    def __init__(self, status: int, body: bytes = b"", headers: dict[str, str] | None = None) -> None:
        self.status = status
        self._body = body
        self.headers = dict(headers or {})

    def read(self, amt: int | None = None) -> bytes:
        return self._body if amt is None else self._body[:amt]

    def __enter__(self) -> _FakeHttpResp:
        return self

    def __exit__(self, *_: type[BaseException] | BaseException | TracebackType | None) -> None:
        return None


def _http_error(url: str, code: int) -> urllib.error.HTTPError:
    return urllib.error.HTTPError(url, code, f"HTTP {code}", Message(), io.BytesIO(b""))


def _manifest_doc(tag: str, *, asset_size: int = 100, published_at: str = "2027-01-01T00:00:00Z", names: tuple[str, ...] | None = None) -> dict[str, budget.JsonData]:
    ver = tag.lstrip("v")
    asset_names = names or (
        f"inferyard-studio-v{ver}-darwin-arm64.dmg", f"inferyard-studio-v{ver}-linux-amd64.tar.gz", f"inferyard-studio-v{ver}-windows-amd64.exe",
        *(f"{kind}-v{ver}-{t}" for kind in ("inferyard", "inferyardd") for t in _GO_TARGETS), "SHA256SUMS",
    )
    return {
        "tag_name": tag, "name": tag, "body": f"Release {tag}\n",
        "html_url": f"https://github.com/evolocal/inferyard/releases/tag/{tag}",
        "draft": False, "prerelease": False, "published_at": published_at,
        "assets": [
            {
                "name": name, "size": asset_size,
                "browser_download_url": f"https://updates.evolocal.ai/releases/{tag}/{name}",
                "fallback_download_url": f"https://github.com/evolocal/inferyard/releases/download/{tag}/{name}",
            }
            for name in asset_names
        ],
    }


def _ok_cors_probe(method: str, url: str, headers: dict[str, str]) -> tuple[int, dict[str, str]]:
    _ = (url, headers)
    if method == "OPTIONS":
        return 204, {"Access-Control-Allow-Origin": "*", "Access-Control-Allow-Methods": "GET, HEAD", "Access-Control-Allow-Headers": "Accept, Cache-Control, If-None-Match"}
    return 200, {"Access-Control-Allow-Origin": "*", "Access-Control-Expose-Headers": "ETag, Last-Modified, Content-Length"}


def _make_public_opener(
    manifest_doc: dict[str, budget.JsonData] | None, *, manifest_status: int = 200, installer_status: int = 200, engines_status: int = 200,
) -> smoke.UrlOpener:
    eng_doc = {
        "schema_version": 1, "mirror_base": "https://updates.evolocal.ai", "total_bytes": 128,
        "assets": [{
            "id": "eng-1", "r2_key": f"engines/blobs/{_SHA_HEX}/eng.tar.gz",
            "r2_url": f"https://updates.evolocal.ai/engines/blobs/{_SHA_HEX}/eng.tar.gz",
            "sha256": _SHA_HEX, "bytes": 128,
        }],
    }

    def opener(req: urllib.request.Request, *, timeout: float = 15.0) -> _FakeHttpResp:
        _ = timeout
        url = req.full_url
        if url == _MANIFEST_URL:
            if manifest_status != 200:
                raise _http_error(url, manifest_status)
            return _FakeHttpResp(200, json.dumps(manifest_doc).encode("utf-8"))
        if url.endswith(("/install.sh", "/install.ps1")):
            if installer_status != 200:
                raise _http_error(url, installer_status)
            return _FakeHttpResp(200, b"echo ok\n")
        if url == _ENGINES_URL:
            if engines_status != 200:
                raise _http_error(url, engines_status)
            return _FakeHttpResp(200, json.dumps(eng_doc).encode("utf-8"))
        if f"/engines/blobs/{_SHA_HEX}/eng.tar.gz" in url:
            if engines_status != 200:
                raise _http_error(url, engines_status)
            return _FakeHttpResp(200, b"", {"Content-Length": "128"})
        raise _http_error(url, 404)

    return opener


class ReleaseR2PreflightTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)

    def _seed_release(self, tag: str = "v0.0.81", payload_size: int = 100) -> tuple[Path, Path, Path, Path]:
        ver = tag.lstrip("v")
        assets = self.root / f"assets-{ver}"
        assets.mkdir(parents=True, exist_ok=True)
        names = [
            f"inferyard-studio-v{ver}-darwin-arm64.dmg",
            f"inferyard-studio-v{ver}-linux-amd64.tar.gz",
            f"inferyard-studio-v{ver}-windows-amd64.exe",
            *(f"{kind}-v{ver}-{t}" for kind in ("inferyard", "inferyardd") for t in _GO_TARGETS),
        ]
        sha_lines: list[str] = []
        for idx, name in enumerate(sorted(names)):
            data = bytes([(idx + 1) % 251]) * payload_size
            (assets / name).write_bytes(data)
            sha_lines.append(f"{hashlib.sha256(data).hexdigest()}  {name}\n")
        (assets / "SHA256SUMS").write_text("".join(sha_lines), encoding="utf-8")
        manifest = self.root / f"latest-{ver}.json"
        doc = _manifest_doc(tag, names=tuple(sorted(names) + ["SHA256SUMS"]))
        for entry in doc["assets"]:
            assert isinstance(entry, dict)
            entry["size"] = (assets / str(entry["name"])).stat().st_size
        manifest.write_text(json.dumps(doc, indent=2) + "\n", encoding="utf-8")
        sh = self.root / "install.sh"
        ps1 = self.root / "install.ps1"
        sh.write_text("#!/bin/sh\necho hi\n", encoding="utf-8")
        ps1.write_text("Write-Host hi\n", encoding="utf-8")
        return assets, manifest, sh, ps1

    def _make_r2_runner(
        self,
        *,
        r2_latest: dict[str, budget.JsonData] | None,
        bucket_objects: dict[str, bytes | int],
        other_bucket_bytes: int = 0,
        cors_rc: int = 0,
        cors_stdout: str = "",
        cors_stderr: str = "",
        deny_list_buckets: bool = False,
        deny_list_objects: bool = False,
        deny_latest_get: bool = False,
    ) -> tuple[budget.Runner, list[list[str]]]:
        calls: list[list[str]] = []
        default_cors = json.dumps({
            "CORSRules": [{"AllowedOrigins": ["*"], "AllowedMethods": ["GET", "HEAD"]}]
        })

        def runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            calls.append(cmd)
            if cmd[:3] == ["aws", "s3", "rm"] or cmd[:3] == ["aws", "s3api", "delete-object"] or cmd[:3] == ["aws", "s3api", "put-bucket-cors"]:
                raise AssertionError(f"read-only preflight must never mutate R2: {cmd}")
            if cmd[:3] == ["aws", "s3", "cp"] and cmd[4].startswith("s3://"):
                raise AssertionError(f"read-only preflight must never upload to R2: {cmd}")
            if cmd[:3] == ["aws", "s3", "cp"] and cmd[3].startswith(f"s3://{_BUCKET}/"):
                key = cmd[3].removeprefix(f"s3://{_BUCKET}/")
                if key == "latest.json" and cmd[4] == "-":
                    if deny_latest_get:
                        return _cp(1, stderr="An error occurred (403) when calling GetObject: AccessDenied")
                    if r2_latest is None:
                        return _cp(1, stderr="An error occurred (404) when calling HeadObject: Not Found")
                    return _cp(0, json.dumps(r2_latest))
                raw = bucket_objects.get(key)
                if raw is None:
                    return _cp(1, stderr="NoSuchKey")
                Path(cmd[4]).write_bytes(raw if isinstance(raw, bytes) else (b"x" * raw))
                return _cp(0)
            if cmd[:3] == ["aws", "s3api", "get-bucket-cors"]:
                if cors_rc == 0:
                    return _cp(0, cors_stdout or default_cors)
                return _cp(cors_rc, cors_stdout, cors_stderr)
            if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                if deny_list_buckets:
                    return _cp(254, stderr="AccessDenied")
                buckets = [{"Name": _BUCKET}] + ([{"Name": "other-bucket"}] if other_bucket_bytes > 0 else [])
                return _cp(0, json.dumps({"Buckets": buckets}))
            if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                if deny_list_objects:
                    return _cp(254, stderr="AccessDenied")
                bname = cmd[cmd.index("--bucket") + 1]
                if bname == "other-bucket":
                    return _cp(0, json.dumps({"Contents": [{"Key": "other.bin", "Size": other_bucket_bytes}], "IsTruncated": False}))
                pfx = cmd[cmd.index("--prefix") + 1] if "--prefix" in cmd else ""
                contents = [
                    {"Key": k, "Size": len(v) if isinstance(v, bytes) else v}
                    for k, v in sorted(bucket_objects.items())
                    if k.startswith(pfx)
                ]
                return _cp(0, json.dumps({"Contents": contents, "IsTruncated": False}))
            raise AssertionError(f"unexpected aws cmd: {cmd}")

        return runner, calls

    def test_v0081_real_overflow_and_exact_1_byte_hard_limit_boundary(self) -> None:
        v80 = _manifest_doc("v0.0.80", asset_size=62_857_143)
        runner, calls = self._make_r2_runner(
            r2_latest=v80,
            bucket_objects={"releases/v0.0.80/prev.dmg": int(8.253 * GB)},
        )
        with mock.patch.dict(os.environ, {"CLOUDFLARE_API_TOKEN": ""}, clear=False):
            est = preflight.run_preflight(
                mode="estimate", tag="v0.0.81", bucket=_BUCKET, endpoint_url=_EP, account_id="acct1",
                staging_reserve_gb=0.0, engine_reserve_gb=0.0,
                runner=runner, opener=_make_public_opener(v80), http_probe=_ok_cors_probe,
            )
        self.assertEqual(est["status"], "FAIL")
        self.assertEqual(est["budget"]["status"], budget.STATUS_BLOCKED)
        self.assertGreater(int(est["budget"]["projected_bytes"]), int(9.1 * GB))
        self.assertFalse(est["permission_boundary"]["write_permission_verified"])
        self.assertTrue(calls)

        assets, manifest, sh, ps1 = self._seed_release("v0.0.81", payload_size=100)
        plan_bytes = sum(p.stat().st_size for p in assets.iterdir()) + sh.stat().st_size + ps1.stat().st_size + manifest.stat().st_size
        exact_ok_existing = int(9.0 * GB) - plan_bytes
        for label, existing_size, want_status, want_budget in (
            ("exact_9gb_allowed", exact_ok_existing, "PASS", budget.STATUS_WARN),
            ("over_by_1_byte_blocked", exact_ok_existing + 1, "FAIL", budget.STATUS_BLOCKED),
            ("exact_7_5gb_ok", int(7.5 * GB) - plan_bytes, "PASS", budget.STATUS_OK),
            ("over_7_5gb_by_1_byte_warn", int(7.5 * GB) - plan_bytes + 1, "PASS", budget.STATUS_WARN),
        ):
            with self.subTest(case=label), mock.patch.dict(os.environ, {"CLOUDFLARE_API_TOKEN": ""}, clear=False):
                r_fn, _ = self._make_r2_runner(
                    r2_latest=_manifest_doc("v0.0.80"),
                    bucket_objects={"releases/v0.0.80/prev.dmg": existing_size},
                )
                res = preflight.run_preflight(
                    mode="release", tag="v0.0.81", bucket=_BUCKET, endpoint_url=_EP, account_id="acct1",
                    assets_dir=assets, manifest_path=manifest, install_sh=sh, install_ps1=ps1,
                    staging_reserve_gb=0.0, engine_reserve_gb=0.0,
                    runner=r_fn, opener=_make_public_opener(_manifest_doc("v0.0.80")), http_probe=_ok_cors_probe,
                )
                self.assertEqual(res["status"], want_status, msg=res["errors"])
                self.assertEqual(res["budget"]["status"], want_budget)
                if want_status == "FAIL":
                    self.assertIn("by 1 B", " ".join(str(e) for e in res["errors"]))

    def test_same_account_reserves_deduplicate_existing_staging_and_block_on_1_byte_over(self) -> None:
        assets, manifest, sh, ps1 = self._seed_release("v0.0.81", payload_size=100)
        plan_bytes = sum(p.stat().st_size for p in assets.iterdir()) + sh.stat().st_size + ps1.stat().st_size + manifest.stat().st_size
        staging_key = f"engines/staging/{_SHA_HEX}/repo-source.tar.gz"

        for label, staging_sz, want_reserve in (
            ("no_staging", 0, 500_000_000),
            ("partial_staging_no_double_charge", 150_000_000, 350_000_000),
            ("staging_above_ceiling_zero_extra", 300_000_000, 250_000_000),
        ):
            with self.subTest(case=label), mock.patch.dict(os.environ, {"CLOUDFLARE_API_TOKEN": ""}, clear=False):
                objs: dict[str, bytes | int] = {"releases/v0.0.80/prev.dmg": int(5.0 * GB)}
                if staging_sz > 0:
                    objs[staging_key] = staging_sz
                r_fn, _ = self._make_r2_runner(r2_latest=_manifest_doc("v0.0.80"), bucket_objects=objs)
                res = preflight.run_preflight(
                    mode="release", tag="v0.0.81", bucket=_BUCKET, endpoint_url=_EP, account_id="acct1",
                    assets_dir=assets, manifest_path=manifest, install_sh=sh, install_ps1=ps1,
                    staging_reserve_gb=0.25, engine_reserve_gb=0.25,
                    runner=r_fn, opener=_make_public_opener(_manifest_doc("v0.0.80")), http_probe=_ok_cors_probe,
                )
                self.assertEqual(res["status"], "PASS", msg=res["errors"])
                self.assertEqual(res["existing_staging_bytes"], staging_sz)
                self.assertEqual(res["effective_reserve_bytes"], want_reserve)

        base_fit = int(9.0 * GB) - plan_bytes - 500_000_000
        with mock.patch.dict(os.environ, {"CLOUDFLARE_API_TOKEN": ""}, clear=False):
            r_fit, _ = self._make_r2_runner(r2_latest=_manifest_doc("v0.0.80"), bucket_objects={"releases/v0.0.80/prev.dmg": base_fit})
            ok_res = preflight.run_preflight(
                mode="release", tag="v0.0.81", bucket=_BUCKET, endpoint_url=_EP, account_id="acct1",
                assets_dir=assets, manifest_path=manifest, install_sh=sh, install_ps1=ps1,
                staging_reserve_gb=0.25, engine_reserve_gb=0.25,
                runner=r_fit, opener=_make_public_opener(_manifest_doc("v0.0.80")), http_probe=_ok_cors_probe,
            )
            self.assertEqual(ok_res["status"], "PASS")
            r_over, _ = self._make_r2_runner(r2_latest=_manifest_doc("v0.0.80"), bucket_objects={"releases/v0.0.80/prev.dmg": base_fit + 1})
            bad_res = preflight.run_preflight(
                mode="release", tag="v0.0.81", bucket=_BUCKET, endpoint_url=_EP, account_id="acct1",
                assets_dir=assets, manifest_path=manifest, install_sh=sh, install_ps1=ps1,
                staging_reserve_gb=0.25, engine_reserve_gb=0.25,
                runner=r_over, opener=_make_public_opener(_manifest_doc("v0.0.80")), http_probe=_ok_cors_probe,
            )
            self.assertEqual(bad_res["status"], "FAIL")
            self.assertEqual(bad_res["budget"]["status"], budget.STATUS_BLOCKED)

    def test_existing_immutable_assets_avoid_double_charging_and_detect_conflicts(self) -> None:
        assets, manifest, sh, ps1 = self._seed_release("v0.0.81", payload_size=50_000)
        dmg_name = "inferyard-studio-v0.0.81-darwin-arm64.dmg"
        dmg_bytes = (assets / dmg_name).read_bytes()
        (assets / "candidate-manifest.json").write_text('{"schema_version":1}\n', encoding="utf-8")

        with mock.patch.dict(os.environ, {"CLOUDFLARE_API_TOKEN": ""}, clear=False):
            r_cand, _ = self._make_r2_runner(
                r2_latest=_manifest_doc("v0.0.80"),
                bucket_objects={
                    "releases/v0.0.80/prev.dmg": int(5.0 * GB),
                    f"releases/v0.0.81/{dmg_name}": dmg_bytes,
                },
            )
            cand_res = preflight.run_preflight(
                mode="candidate", tag="v0.0.81", bucket=_BUCKET, endpoint_url=_EP, account_id="acct1",
                assets_dir=assets, install_sh=sh, install_ps1=ps1,
                staging_reserve_gb=0.0, engine_reserve_gb=0.0,
                runner=r_cand, opener=_make_public_opener(_manifest_doc("v0.0.80")), http_probe=_ok_cors_probe,
            )
            self.assertEqual(cand_res["status"], "PASS", msg=cand_res["errors"])
            self.assertEqual(cand_res["upload_plan"]["reused_immutable_count"], 1)
            self.assertEqual(cand_res["upload_plan"]["reused_immutable_keys"], [f"releases/v0.0.81/{dmg_name}"])

            r_bad_sha, _ = self._make_r2_runner(
                r2_latest=_manifest_doc("v0.0.80"),
                bucket_objects={f"releases/v0.0.81/{dmg_name}": b"Z" * len(dmg_bytes)},
            )
            conflict_res = preflight.run_preflight(
                mode="candidate", tag="v0.0.81", bucket=_BUCKET, endpoint_url=_EP, account_id="acct1",
                assets_dir=assets, install_sh=sh, install_ps1=ps1,
                runner=r_bad_sha, opener=_make_public_opener(_manifest_doc("v0.0.80")), http_probe=_ok_cors_probe,
            )
            self.assertEqual(conflict_res["status"], "FAIL")
            self.assertIn("Existing immutable asset differs", " ".join(str(e) for e in conflict_res["errors"]))

            (assets / "candidate-manifest.json").unlink()
            existing_all = {f"releases/v0.0.81/{p.name}": p.read_bytes() for p in assets.iterdir()}
            existing_all["install.sh"] = sh.read_bytes()
            existing_all["install.ps1"] = ps1.read_bytes()
            same_doc = json.loads(manifest.read_text(encoding="utf-8"))
            r_same, _ = self._make_r2_runner(r2_latest=same_doc, bucket_objects=existing_all)
            same_res = preflight.run_preflight(
                mode="release", tag="v0.0.81", bucket=_BUCKET, endpoint_url=_EP, account_id="acct1",
                assets_dir=assets, manifest_path=manifest, install_sh=sh, install_ps1=ps1,
                staging_reserve_gb=0.0, engine_reserve_gb=0.0,
                runner=r_same, opener=_make_public_opener(same_doc), http_probe=_ok_cors_probe,
            )
            self.assertEqual(same_res["status"], "PASS", msg=same_res["errors"])
            self.assertEqual(same_res["upload_plan"]["peak_upload_bytes"], 0)
            self.assertTrue(same_res["upload_plan"]["already_complete"])

    def test_permission_boundaries_missing_perms_and_949_public_cors_fallback(self) -> None:
        assets, manifest, sh, ps1 = self._seed_release("v0.0.81", payload_size=64)
        v80 = _manifest_doc("v0.0.80")

        with self.assertRaisesRegex(ValueError, "release mode forbids public_only"):
            preflight.run_preflight(mode="release", tag="v0.0.81", public_only=True)

        with mock.patch.dict(os.environ, {"AWS_ACCESS_KEY_ID": "", "AWS_SECRET_ACCESS_KEY": "", "CLOUDFLARE_API_TOKEN": ""}, clear=False):
            r_ok, _ = self._make_r2_runner(r2_latest=v80, bucket_objects={"releases/v0.0.80/a.dmg": 100})
            miss_env = preflight.run_preflight(
                mode="release", tag="v0.0.81", bucket=_BUCKET, endpoint_url=_EP, account_id="acct1",
                assets_dir=assets, manifest_path=manifest, install_sh=sh, install_ps1=ps1,
                require_env_secrets=True, runner=r_ok, opener=_make_public_opener(v80), http_probe=_ok_cors_probe,
            )
            self.assertEqual(miss_env["status"], "FAIL")
            self.assertIn("AWS_ACCESS_KEY_ID", " ".join(str(e) for e in miss_env["errors"]))

        with mock.patch.dict(os.environ, {"CLOUDFLARE_API_TOKEN": ""}, clear=False):
            r_949, _ = self._make_r2_runner(
                r2_latest=v80, bucket_objects={"releases/v0.0.80/a.dmg": 100},
                cors_rc=254, cors_stderr="An error occurred (AccessDenied) when calling GetBucketCors",
            )
            ok_949 = preflight.run_preflight(
                mode="release", tag="v0.0.81", bucket=_BUCKET, endpoint_url=_EP, account_id="acct1",
                assets_dir=assets, manifest_path=manifest, install_sh=sh, install_ps1=ps1,
                runner=r_949, opener=_make_public_opener(v80), http_probe=_ok_cors_probe,
            )
            self.assertEqual(ok_949["status"], "PASS", msg=ok_949["errors"])
            self.assertEqual(ok_949["cors_config_state"], "access_denied_fallback")
            self.assertIn("cors_public_probe_fallback_949", ok_949["permission_boundary"]["read_only_verified"])
            self.assertFalse(ok_949["permission_boundary"]["write_permission_verified"])
            self.assertIn("s3_put_object", ok_949["permission_boundary"]["not_verifiable_read_only"])

            def bad_cors_probe(method: str, url: str, headers: dict[str, str]) -> tuple[int, dict[str, str]]:
                _ = (method, url, headers)
                return 200, {}

            fail_949 = preflight.run_preflight(
                mode="release", tag="v0.0.81", bucket=_BUCKET, endpoint_url=_EP, account_id="acct1",
                assets_dir=assets, manifest_path=manifest, install_sh=sh, install_ps1=ps1,
                runner=r_949, opener=_make_public_opener(v80), http_probe=bad_cors_probe,
            )
            self.assertEqual(fail_949["status"], "FAIL")

            r_cfg_ok, _ = self._make_r2_runner(r2_latest=v80, bucket_objects={"releases/v0.0.80/a.dmg": 100})
            fail_edge_cors = preflight.run_preflight(
                mode="release", tag="v0.0.81", bucket=_BUCKET, endpoint_url=_EP, account_id="acct1",
                assets_dir=assets, manifest_path=manifest, install_sh=sh, install_ps1=ps1,
                runner=r_cfg_ok, opener=_make_public_opener(v80), http_probe=bad_cors_probe,
            )
            self.assertEqual(fail_edge_cors["status"], "FAIL")

            r_boot_949, _ = self._make_r2_runner(
                r2_latest=None, bucket_objects={},
                cors_rc=254, cors_stderr="AccessDenied",
            )
            fail_boot_949 = preflight.run_preflight(
                mode="estimate", tag="v0.0.81", bucket=_BUCKET, endpoint_url=_EP, account_id="acct1",
                allow_bootstrap=True, runner=r_boot_949,
                opener=_make_public_opener(None, manifest_status=404), http_probe=_ok_cors_probe,
            )
            self.assertEqual(fail_boot_949["status"], "FAIL")

            for label, kwargs in (
                ("deny_list_buckets", {"deny_list_buckets": True}),
                ("deny_list_objects", {"deny_list_objects": True}),
                ("deny_latest_get", {"deny_latest_get": True}),
            ):
                with self.subTest(perm_case=label):
                    r_denied, _ = self._make_r2_runner(r2_latest=v80, bucket_objects={"releases/v0.0.80/a.dmg": 100}, **kwargs)
                    res = preflight.run_preflight(
                        mode="release", tag="v0.0.81", bucket=_BUCKET, endpoint_url=_EP, account_id="acct1",
                        assets_dir=assets, manifest_path=manifest, install_sh=sh, install_ps1=ps1,
                        runner=r_denied, opener=_make_public_opener(v80), http_probe=_ok_cors_probe,
                    )
                    self.assertEqual(res["status"], "FAIL")

    def test_downgrade_refusal_cdn_drift_outages_and_public_only_honesty(self) -> None:
        v80, v82 = _manifest_doc("v0.0.80"), _manifest_doc("v0.0.82")
        with mock.patch.dict(os.environ, {"CLOUDFLARE_API_TOKEN": ""}, clear=False):
            r_down, _ = self._make_r2_runner(r2_latest=v82, bucket_objects={"releases/v0.0.82/a.dmg": 100})
            down_res = preflight.run_preflight(
                mode="estimate", tag="v0.0.81", bucket=_BUCKET, endpoint_url=_EP, account_id="acct1",
                runner=r_down, opener=_make_public_opener(v82), http_probe=_ok_cors_probe,
            )
            self.assertEqual(down_res["status"], "FAIL")
            self.assertIn("refusing to downgrade", " ".join(str(e) for e in down_res["errors"]))

            r_drift, _ = self._make_r2_runner(r2_latest=_manifest_doc("v0.0.81"), bucket_objects={"releases/v0.0.81/a.dmg": 100})
            drift_res = preflight.run_preflight(
                mode="estimate", tag="v0.0.82", bucket=_BUCKET, endpoint_url=_EP, account_id="acct1",
                runner=r_drift, opener=_make_public_opener(v80), http_probe=_ok_cors_probe,
            )
            self.assertEqual(drift_res["status"], "FAIL")
            self.assertIn("CDN latest.json drift", " ".join(str(e) for e in drift_res["errors"]))

            r_ok, _ = self._make_r2_runner(r2_latest=v80, bucket_objects={"releases/v0.0.80/a.dmg": 100})
            for label, opener in (
                ("manifest_503", _make_public_opener(v80, manifest_status=503)),
                ("installer_404", _make_public_opener(v80, installer_status=404)),
                ("engines_502", _make_public_opener(v80, engines_status=502)),
            ):
                with self.subTest(cdn_fault=label):
                    res = preflight.run_preflight(
                        mode="estimate", tag="v0.0.81", bucket=_BUCKET, endpoint_url=_EP, account_id="acct1",
                        runner=r_ok, opener=opener, http_probe=_ok_cors_probe,
                    )
                    self.assertEqual(res["status"], "FAIL")

        pub_only = preflight.run_preflight(
            mode="estimate", tag="v0.0.81", public_only=True,
            opener=_make_public_opener(v80), http_probe=_ok_cors_probe,
        )
        self.assertEqual(pub_only["status"], "PASS", msg=pub_only["errors"])
        self.assertEqual(pub_only["upload_plan"]["r2_account_audit"], "skipped_public_only")
        self.assertFalse(pub_only["permission_boundary"]["write_permission_verified"])

        assets, _, sh, ps1 = self._seed_release("v0.0.81")
        (assets / "candidate-manifest.json").write_text('{"tag":"v0.0.81"}\n', encoding="utf-8")
        expected_bundle = sum(p.stat().st_size for p in assets.iterdir() if p.name != "candidate-manifest.json") + sh.stat().st_size + ps1.stat().st_size
        cand_pub = preflight.run_preflight(
            mode="candidate", tag="v0.0.81", public_only=True, assets_dir=assets, install_sh=sh, install_ps1=ps1,
            opener=_make_public_opener(v80), http_probe=_ok_cors_probe,
        )
        self.assertEqual(cand_pub["status"], "PASS", msg=cand_pub["errors"])
        self.assertEqual(cand_pub["upload_plan"]["r2_account_audit"], "skipped_public_only")
        self.assertEqual(cand_pub["upload_plan"]["coverage_scope"], "public_channel_and_candidate_bundle_only")
        self.assertEqual(cand_pub["upload_plan"]["candidate_bundle_bytes"], expected_bundle)


if __name__ == "__main__":
    unittest.main()
