"""Unit tests for tools/sync_r2_engines.py."""

from __future__ import annotations

import contextlib
import hashlib
import io
import json
import os
import subprocess
import sys
import tempfile
import unittest
from datetime import datetime, timezone
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import r2_account_budget as budget
import sync_r2_engines as sync_mod

GB = budget.BYTES_PER_GB
ENDPOINT = "https://acct.r2.cloudflarestorage.com"
BUCKET = "evolocal-updates"


def _cp(rc: int, stdout: str = "", stderr: str = "") -> subprocess.CompletedProcess[str]:
    return subprocess.CompletedProcess(args=[], returncode=rc, stdout=stdout, stderr=stderr)


def _flag_value(cmd: list[str], flag: str) -> str:
    return cmd[cmd.index(flag) + 1]


def _sha(payload: bytes) -> str:
    return hashlib.sha256(payload).hexdigest()


def _make_asset(
    asset_id: str, filename: str, payload: bytes, *, bytes_override: int | None = None
) -> dict[str, budget.JsonData]:
    digest = _sha(payload)
    r2_key = f"engines/blobs/{digest}/{filename}"
    return {
        "id": asset_id,
        "family": "llama.cpp",
        "release_id": "b5000",
        "platform": "darwin-arm64",
        "role": "runtime",
        "filename": filename,
        "upstream_url": f"https://github.com/ggml-org/llama.cpp/releases/download/b5000/{filename}",
        "r2_key": r2_key,
        "r2_url": f"https://updates.evolocal.ai/{r2_key}",
        "sha256": digest,
        "bytes": bytes_override if bytes_override is not None else len(payload),
    }


def _manifest_doc(assets: list[dict[str, budget.JsonData]]) -> dict[str, budget.JsonData]:
    assets_list: list[budget.JsonData] = list(assets)
    total = sum(int(a["bytes"]) for a in assets if isinstance(a["bytes"], int))
    return {
        "schema_version": 1,
        "tier": "tier2",
        "mirror_base": "https://updates.evolocal.ai",
        "total_bytes": total,
        "assets": assets_list,
        "retired": [],
    }


def _verified_doc(
    *,
    tier2_asset: dict[str, budget.JsonData],
    runtime_asset: dict[str, budget.JsonData] | None = None,
    include_non_tier2: bool = True,
) -> dict[str, budget.JsonData]:
    shared: dict[str, budget.JsonData] = {}
    if runtime_asset is not None:
        shared["rt-cuda"] = {
            "id": str(runtime_asset["id"]),
            "family": "llama-cpp",
            "release_id": "cuda-12.8",
            "platform": "linux/amd64",
            "role": "runtime",
            "filename": str(runtime_asset["filename"]),
            "url": str(runtime_asset["upstream_url"]),
            "sha256": str(runtime_asset["sha256"]),
            "bytes": int(runtime_asset["bytes"]) if isinstance(runtime_asset["bytes"], int) else 1,
            "tier2_mirror": True,
        }
    builds: list[budget.JsonData] = [
        {
            "id": str(tier2_asset["id"]),
            "platform": "darwin/arm64",
            "variant": "Metal / CPU",
            "acquire_mode": "direct_download",
            "auto_install": True,
            "artifacts": [
                {
                    "id": str(tier2_asset["id"]),
                    "family": "llama-cpp",
                    "release_id": "llama-cpp-b5000",
                    "platform": "darwin/arm64",
                    "role": "engine",
                    "filename": str(tier2_asset["filename"]),
                    "url": str(tier2_asset["upstream_url"]),
                    "sha256": str(tier2_asset["sha256"]),
                    "bytes": int(tier2_asset["bytes"]) if isinstance(tier2_asset["bytes"], int) else 1,
                    "tier2_mirror": True,
                }
            ],
        }
    ]
    engines: dict[str, budget.JsonData] = {
        "llama-cpp": {
            "id": "llama-cpp",
            "name": "llama.cpp",
            "model_format": "gguf",
            "homepage_url": "https://github.com/ggml-org/llama.cpp",
            "releases_url": "https://github.com/ggml-org/llama.cpp/releases",
            "releases": [
                {
                    "track": "llama-cpp-upstream",
                    "id": "llama-cpp-b5000",
                    "version": "b5000",
                    "revision": "b5000",
                    "distribution": "ggml-org",
                    "channel": "snapshot",
                    "release_url": "https://github.com/ggml-org/llama.cpp/releases/tag/b5000",
                    "min_inferyard_version": "0.0.1",
                    "upstream": {"kind": "github_release", "repo": "ggml-org/llama.cpp"},
                    "verification": {"status": "baseline_pinned", "verified_at": "2026-12-22T03:00:00Z", "required_targets": ["darwin/arm64"], "attestations": []},
                    "builds": builds,
                }
            ],
        }
    }
    if include_non_tier2:
        engines["ninfer"] = {
            "id": "ninfer",
            "name": "NInfer",
            "model_format": "ninfer",
            "homepage_url": "https://github.com/kvmem/kvmem",
            "releases_url": "https://github.com/kvmem/kvmem/releases",
            "releases": [
                {
                    "track": "ninfer",
                    "id": "ninfer-0.19.ninfer1",
                    "version": "0.19.ninfer1",
                    "revision": "v0.19.1",
                    "distribution": "KVMem",
                    "channel": "stable",
                    "release_url": "https://github.com/kvmem/kvmem/releases/tag/v0.19.1",
                    "min_inferyard_version": "0.0.1",
                    "upstream": {"kind": "github_release", "repo": "kvmem/kvmem"},
                    "verification": {"status": "baseline_pinned", "verified_at": "2026-12-22T03:00:00Z", "required_targets": ["windows/amd64:cuda"], "attestations": []},
                    "builds": [
                        {
                            "id": "ninfer-rtx40",
                            "platform": "windows/amd64",
                            "variant": "RTX 40",
                            "acquire_mode": "direct_download",
                            "auto_install": True,
                            "artifacts": [
                                {
                                    "id": "ninfer-rtx40",
                                    "family": "ninfer",
                                    "release_id": "ninfer-0.19.ninfer1",
                                    "platform": "windows/amd64",
                                    "role": "engine",
                                    "filename": "kvmem-rtx40.zip",
                                    "url": "https://github.com/kvmem/kvmem/releases/download/v0.19.1/kvmem-rtx40.zip",
                                    "sha256": "f" * 64,
                                    "bytes": 999999,
                                    "tier2_mirror": False,
                                }
                            ],
                        }
                    ],
                }
            ],
        }
    return {
        "schema_version": 1,
        "generated_at": "2026-12-22T03:00:00Z",
        "mirror_base": "https://updates.evolocal.ai",
        "shared_runtimes": shared,
        "engines": engines,
    }


class SyncR2EnginesTests(unittest.TestCase):
    def test_parse_manifest_validates_schema_sha256_keys_and_urls(self) -> None:
        good = _make_asset("a1", "llama.tar.gz", b"hello-engine")
        parsed = sync_mod.parse_manifest(_manifest_doc([good]))
        self.assertEqual(parsed.schema_version, 1)
        self.assertEqual(len(parsed.assets), 1)
        self.assertEqual(parsed.total_bytes, len(b"hello-engine"))

        bad_cases: list[dict[str, budget.JsonData]] = [
            {**_manifest_doc([good]), "schema_version": 2},
            {**_manifest_doc([good]), "assets": []},
            _manifest_doc([{**good, "sha256": "not-hex"}]),
            _manifest_doc([{**good, "r2_key": "engines/blobs/" + "0" * 64 + "/llama.tar.gz"}]),
            _manifest_doc([{**good, "bytes": 0}]),
            _manifest_doc([{**good, "upstream_url": "http://example.com/llama.tar.gz"}]),
            _manifest_doc([good, good]),
        ]
        for idx, bad_doc in enumerate(bad_cases):
            with self.subTest(case=idx), self.assertRaises((sync_mod.EngineSyncError, ValueError)):
                sync_mod.parse_manifest(bad_doc)

    def test_idempotent_skip_and_manifest_uploaded_last(self) -> None:
        payload_existing = b"existing-blob-bytes"
        payload_new = b"brand-new-engine-zip"
        payload_corrupt_size = b"updated-engine-tar-gz"
        a_exist = _make_asset("a-exist", "existing.tar.gz", payload_existing)
        a_new = _make_asset("a-new", "new-engine.zip", payload_new)
        a_resize = _make_asset("a-resize", "resize.tar.gz", payload_corrupt_size)

        existing_r2 = [
            {"Key": str(a_exist["r2_key"]), "Size": len(payload_existing)},
            {"Key": str(a_resize["r2_key"]), "Size": len(payload_corrupt_size) - 5},
        ]
        uploads: list[tuple[str, str, str]] = []
        uploaded_manifest: list[dict[str, budget.JsonData]] = []
        downloads: list[str] = []

        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:4] == ["go", "run", "./cmd/inferyard", "engine"]:
                return _cp(0, json.dumps(_manifest_doc([a_exist, a_new, a_resize])))
            if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                return _cp(0, json.dumps({"Buckets": [{"Name": BUCKET}]}))
            if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                return _cp(0, json.dumps({"Contents": existing_r2, "IsTruncated": False}))
            if cmd[:3] == ["aws", "s3", "cp"] and cmd[4] == "-":
                return _cp(1, stderr="404 Not Found")
            if cmd[:3] == ["aws", "s3", "cp"]:
                target = cmd[4]
                uploads.append((target, _flag_value(cmd, "--content-type"), _flag_value(cmd, "--cache-control")))
                if target.endswith("/engines/manifest.json"):
                    uploaded_manifest.append(json.loads(Path(cmd[3]).read_text(encoding="utf-8")))
                return _cp(0)
            raise AssertionError(f"unexpected cmd: {cmd}")

        payload_by_url = {
            str(a_new["upstream_url"]): payload_new,
            str(a_resize["upstream_url"]): payload_corrupt_size,
        }

        def fake_downloader(url: str, dest: Path) -> tuple[str, int]:
            downloads.append(url)
            data = payload_by_url[url]
            dest.write_bytes(data)
            return _sha(data), len(data)

        with mock.patch.dict(os.environ, {"CLOUDFLARE_API_TOKEN": ""}, clear=False):
            rc = sync_mod.sync_r2_engines(
                bucket=BUCKET, endpoint_url=ENDPOINT,
                runner=fake_runner, downloader=fake_downloader,
            )
        self.assertEqual(rc, 0)
        self.assertEqual(downloads, [str(a_new["upstream_url"]), str(a_resize["upstream_url"])])
        self.assertEqual(len(uploads), 3)
        self.assertEqual(uploads[0], (f"s3://{BUCKET}/{a_new['r2_key']}", "application/zip", sync_mod.IMMUTABLE_CACHE_CONTROL))
        self.assertEqual(uploads[1], (f"s3://{BUCKET}/{a_resize['r2_key']}", "application/gzip", sync_mod.IMMUTABLE_CACHE_CONTROL))
        self.assertEqual(uploads[2], (f"s3://{BUCKET}/engines/manifest.json", sync_mod.JSON_CONTENT_TYPE, sync_mod.MUTABLE_CACHE_CONTROL))
        self.assertEqual(len(uploaded_manifest), 1)
        assets_out = uploaded_manifest[0]["assets"]
        self.assertIsInstance(assets_out, list)
        assert isinstance(assets_out, list)
        self.assertEqual(len(assets_out), 3)

    def test_checksum_mismatch_aborts_before_any_upload_or_manifest(self) -> None:
        payload = b"legit-payload"
        asset = _make_asset("a1", "llama.tar.gz", payload)
        uploads: list[list[str]] = []

        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                return _cp(0, json.dumps({"Buckets": [{"Name": BUCKET}]}))
            if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                return _cp(0, json.dumps({"Contents": [], "IsTruncated": False}))
            if cmd[:3] == ["aws", "s3", "cp"] and cmd[4] == "-":
                return _cp(1, stderr="NoSuchKey")
            if cmd[:3] == ["aws", "s3", "cp"]:
                uploads.append(cmd)
                return _cp(0)
            raise AssertionError(f"unexpected cmd: {cmd}")

        def corrupt_downloader(_: str, dest: Path) -> tuple[str, int]:
            tampered = b"tampered-data"
            dest.write_bytes(tampered)
            return _sha(tampered), len(tampered)

        with tempfile.TemporaryDirectory() as tmp:
            mpath = Path(tmp) / "manifest.json"
            mpath.write_text(json.dumps(_manifest_doc([asset])), encoding="utf-8")
            with mock.patch.dict(os.environ, {"CLOUDFLARE_API_TOKEN": ""}, clear=False):
                with self.assertRaisesRegex(sync_mod.EngineSyncError, "checksum/size mismatch"):
                    sync_mod.sync_r2_engines(
                        bucket=BUCKET, endpoint_url=ENDPOINT, manifest_json=mpath,
                        runner=fake_runner, downloader=corrupt_downloader,
                    )
        self.assertEqual(uploads, [])

    def test_multi_bucket_over_9gb_hard_blocks_and_uploads_nothing(self) -> None:
        asset = _make_asset("big", "big.tar.gz", b"x", bytes_override=int(2.0 * GB))
        downloads: list[str] = []
        uploads: list[list[str]] = []

        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                return _cp(0, json.dumps({"Buckets": [{"Name": BUCKET}, {"Name": "other-bucket"}]}))
            if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                bname = _flag_value(cmd, "--bucket")
                if "--prefix" in cmd:
                    return _cp(0, json.dumps({"Contents": [], "IsTruncated": False}))
                if bname == BUCKET:
                    return _cp(0, json.dumps({"Contents": [{"Key": "releases/v0.1.0/a", "Size": int(3.5 * GB)}], "IsTruncated": False}))
                return _cp(0, json.dumps({"Contents": [{"Key": "backup.tar", "Size": int(4.0 * GB)}], "IsTruncated": False}))
            if cmd[:3] == ["aws", "s3", "cp"] and cmd[4] == "-":
                return _cp(1, stderr="404 Not Found")
            if cmd[:3] == ["aws", "s3", "cp"]:
                uploads.append(cmd)
                return _cp(0)
            raise AssertionError(f"unexpected cmd: {cmd}")

        with tempfile.TemporaryDirectory() as tmp:
            mpath = Path(tmp) / "manifest.json"
            summary_path = Path(tmp) / "summary.json"
            mpath.write_text(json.dumps(_manifest_doc([asset])), encoding="utf-8")
            with mock.patch.dict(os.environ, {"CLOUDFLARE_API_TOKEN": ""}, clear=False):
                rc = sync_mod.sync_r2_engines(
                    bucket=BUCKET, endpoint_url=ENDPOINT, manifest_json=mpath,
                    summary_json=summary_path, runner=fake_runner,
                    downloader=lambda u, _: (downloads.append(u), ("0" * 64, 0))[1],
                )
            self.assertEqual(rc, 1)
            self.assertEqual(downloads, [])
            self.assertEqual(uploads, [])
            summary = json.loads(summary_path.read_text(encoding="utf-8"))
            self.assertEqual(summary["status"], budget.STATUS_BLOCKED)

    def test_pre_upload_prune_brings_account_under_9gb_then_uploads_manifest_last(self) -> None:
        now = datetime(2026, 12, 20, 12, 0, 0, tzinfo=timezone.utc)
        new_payload = b"new-tier2-engine"
        new_asset = _make_asset("new", "new.tar.gz", new_payload, bytes_override=int(1.5 * GB))
        expired_key = f"engines/blobs/{'a' * 64}/expired.tar.gz"
        old_rel_key = "releases/v0.0.1/old.dmg"
        cur_rel_key = "releases/v0.0.2/cur.dmg"

        bucket_state: dict[str, dict[str, int]] = {
            BUCKET: {
                expired_key: int(1.2 * GB),
                old_rel_key: int(0.5 * GB),
                cur_rel_key: int(0.1 * GB),
            },
            "other-bucket": {"archive.bin": int(6.4 * GB)},
        }
        prev_manifest = {
            "schema_version": 1, "tier": "tier2", "mirror_base": "https://updates.evolocal.ai",
            "total_bytes": 0, "assets": [],
            "retired": [{"r2_key": expired_key, "sha256": "a" * 64, "bytes": int(1.2 * GB), "retired_at": "2026-12-01T00:00:00Z"}],
        }
        events: list[str] = []

        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                return _cp(0, json.dumps({"Buckets": [{"Name": k} for k in bucket_state]}))
            if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                bname = _flag_value(cmd, "--bucket")
                prefix = _flag_value(cmd, "--prefix") if "--prefix" in cmd else ""
                items = [{"Key": k, "Size": s} for k, s in bucket_state[bname].items() if k.startswith(prefix)]
                return _cp(0, json.dumps({"Contents": items, "IsTruncated": False}))
            if cmd[:3] == ["aws", "s3", "cp"] and cmd[4] == "-":
                if cmd[3].endswith("/engines/manifest.json"):
                    return _cp(0, json.dumps(prev_manifest))
                if cmd[3].endswith("/latest.json"):
                    return _cp(0, json.dumps({"tag_name": "v0.0.2"}))
                return _cp(1, stderr="404 Not Found")
            if cmd[:3] == ["aws", "s3", "rm"]:
                key = cmd[3].removeprefix(f"s3://{BUCKET}/")
                events.append(f"rm:{key}")
                bucket_state[BUCKET].pop(key, None)
                return _cp(0)
            if cmd[:3] == ["aws", "s3", "cp"]:
                key = cmd[4].removeprefix(f"s3://{BUCKET}/")
                events.append(f"cp:{key}")
                return _cp(0)
            raise AssertionError(f"unexpected cmd: {cmd}")

        def fake_downloader(_: str, dest: Path) -> tuple[str, int]:
            dest.write_bytes(new_payload)
            return _sha(new_payload), int(1.5 * GB)

        with tempfile.TemporaryDirectory() as tmp:
            mpath = Path(tmp) / "manifest.json"
            summary_path = Path(tmp) / "summary.json"
            mpath.write_text(json.dumps(_manifest_doc([new_asset])), encoding="utf-8")
            with mock.patch.dict(os.environ, {"CLOUDFLARE_API_TOKEN": ""}, clear=False):
                rc = sync_mod.sync_r2_engines(
                    bucket=BUCKET, endpoint_url=ENDPOINT, manifest_json=mpath,
                    prune=True, keep_releases=1, grace_days=14, now=now,
                    summary_json=summary_path, runner=fake_runner, downloader=fake_downloader,
                )
            self.assertEqual(rc, 0)
            self.assertEqual(
                events,
                [f"rm:{expired_key}", f"rm:{old_rel_key}", f"cp:{new_asset['r2_key']}", "cp:engines/manifest.json"],
            )
            summary = json.loads(summary_path.read_text(encoding="utf-8"))
            self.assertEqual(summary["status"], budget.STATUS_WARN)
            self.assertEqual(summary["freed_bytes"], int(1.7 * GB))
            self.assertEqual(summary["final_account_bytes"], int(8.0 * GB))

    def test_14_day_grace_period_protects_fresh_retired_and_prunes_expired_orphans(self) -> None:
        now = datetime(2026, 12, 20, 12, 0, 0, tzinfo=timezone.utc)
        active_payload = b"active-engine"
        active_asset = _make_asset("active", "active.tar.gz", active_payload)
        brand_new_orphan = f"engines/blobs/{'1' * 64}/just-retired.tar.gz"
        recent_orphan = f"engines/blobs/{'2' * 64}/five-days-old.tar.gz"
        expired_orphan = f"engines/blobs/{'3' * 64}/fifteen-days-old.tar.gz"

        existing_blobs = [
            {"Key": str(active_asset["r2_key"]), "Size": len(active_payload)},
            {"Key": brand_new_orphan, "Size": 100},
            {"Key": recent_orphan, "Size": 200},
            {"Key": expired_orphan, "Size": 300},
        ]
        prev_manifest = {
            "schema_version": 1, "tier": "tier2", "mirror_base": "https://updates.evolocal.ai",
            "total_bytes": 0, "assets": [],
            "retired": [
                {"r2_key": recent_orphan, "sha256": "2" * 64, "bytes": 200, "retired_at": "2026-12-15T12:00:00Z"},
                {"r2_key": expired_orphan, "sha256": "3" * 64, "bytes": 300, "retired_at": "2026-12-05T11:59:59Z"},
            ],
        }
        deleted: list[str] = []
        published_manifests: list[dict[str, budget.JsonData]] = []

        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                return _cp(0, json.dumps({"Buckets": [{"Name": BUCKET}]}))
            if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                prefix = _flag_value(cmd, "--prefix") if "--prefix" in cmd else ""
                items = existing_blobs if prefix in ("", "engines/blobs/") else []
                return _cp(0, json.dumps({"Contents": items, "IsTruncated": False}))
            if cmd[:3] == ["aws", "s3", "cp"] and cmd[4] == "-":
                if cmd[3].endswith("/engines/manifest.json"):
                    return _cp(0, json.dumps(prev_manifest))
                return _cp(1, stderr="404 Not Found")
            if cmd[:3] == ["aws", "s3", "cp"]:
                if cmd[4].endswith("/engines/manifest.json"):
                    published_manifests.append(json.loads(Path(cmd[3]).read_text(encoding="utf-8")))
                return _cp(0)
            if cmd[:3] == ["aws", "s3", "rm"]:
                deleted.append(cmd[3].removeprefix(f"s3://{BUCKET}/"))
                return _cp(0)
            raise AssertionError(f"unexpected cmd: {cmd}")

        with tempfile.TemporaryDirectory() as tmp:
            mpath = Path(tmp) / "manifest.json"
            mpath.write_text(json.dumps(_manifest_doc([active_asset])), encoding="utf-8")
            with mock.patch.dict(os.environ, {"CLOUDFLARE_API_TOKEN": ""}, clear=False):
                rc_no_prune = sync_mod.sync_r2_engines(
                    bucket=BUCKET, endpoint_url=ENDPOINT, manifest_json=mpath,
                    prune=False, grace_days=14, now=now, runner=fake_runner,
                )
                self.assertEqual(rc_no_prune, 0)
                self.assertEqual(deleted, [])
                retired_no_prune = published_manifests[-1]["retired"]
                self.assertIsInstance(retired_no_prune, list)
                assert isinstance(retired_no_prune, list)
                by_key_no_prune = {
                    str(r["r2_key"]): str(r["retired_at"])
                    for r in retired_no_prune if isinstance(r, dict)
                }
                self.assertEqual(
                    by_key_no_prune,
                    {
                        brand_new_orphan: "2026-12-20T12:00:00Z",
                        recent_orphan: "2026-12-15T12:00:00Z",
                        expired_orphan: "2026-12-05T11:59:59Z",
                    },
                )

                rc_prune = sync_mod.sync_r2_engines(
                    bucket=BUCKET, endpoint_url=ENDPOINT, manifest_json=mpath,
                    prune=True, keep_releases=5, grace_days=14, now=now, runner=fake_runner,
                )
                self.assertEqual(rc_prune, 0)
                self.assertEqual(deleted, [expired_orphan])
                retired_pruned = published_manifests[-1]["retired"]
                assert isinstance(retired_pruned, list)
                kept_keys = [str(r["r2_key"]) for r in retired_pruned if isinstance(r, dict)]
                self.assertEqual(kept_keys, [brand_new_orphan, recent_orphan])

    def test_fail_closed_when_account_audit_denied_uploads_nothing(self) -> None:
        asset = _make_asset("a1", "llama.tar.gz", b"payload")
        uploads: list[list[str]] = []

        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                return _cp(254, stderr="AccessDenied")
            if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                return _cp(0, json.dumps({"Contents": [], "IsTruncated": False}))
            if cmd[:3] == ["aws", "s3", "cp"] and cmd[4] == "-":
                return _cp(1, stderr="404 Not Found")
            if cmd[:3] == ["aws", "s3", "cp"]:
                uploads.append(cmd)
                return _cp(0)
            raise AssertionError(f"unexpected cmd: {cmd}")

        with tempfile.TemporaryDirectory() as tmp:
            mpath = Path(tmp) / "manifest.json"
            mpath.write_text(json.dumps(_manifest_doc([asset])), encoding="utf-8")
            with mock.patch.dict(os.environ, {"CLOUDFLARE_API_TOKEN": ""}, clear=False):
                with self.assertRaisesRegex(budget.AccountBudgetError, "Fail-closed"):
                    sync_mod.sync_r2_engines(
                        bucket=BUCKET, endpoint_url=ENDPOINT, manifest_json=mpath,
                        runner=fake_runner,
                    )
        self.assertEqual(uploads, [])

    def test_verified_json_uploaded_strictly_after_blobs_and_manifest(self) -> None:
        payload_eng = b"verified-llama-tar"
        payload_rt = b"verified-cuda-rt-whl"
        a_eng = _make_asset("a-eng", "llama.tar.gz", payload_eng)
        a_rt = _make_asset("a-rt", "cudart.whl", payload_rt)
        uploads: list[tuple[str, str, str]] = []

        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                return _cp(0, json.dumps({"Buckets": [{"Name": BUCKET}]}))
            if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                return _cp(0, json.dumps({"Contents": [], "IsTruncated": False}))
            if cmd[:3] == ["aws", "s3", "cp"] and cmd[4] == "-":
                return _cp(1, stderr="404 Not Found")
            if cmd[:3] == ["aws", "s3", "cp"]:
                uploads.append((cmd[4], _flag_value(cmd, "--content-type"), _flag_value(cmd, "--cache-control")))
                return _cp(0)
            raise AssertionError(f"unexpected cmd: {cmd}")

        by_url = {str(a_eng["upstream_url"]): payload_eng, str(a_rt["upstream_url"]): payload_rt}

        def fake_downloader(url: str, dest: Path) -> tuple[str, int]:
            data = by_url[url]
            dest.write_bytes(data)
            return _sha(data), len(data)

        with tempfile.TemporaryDirectory() as tmp:
            mpath = Path(tmp) / "manifest.json"
            vpath = Path(tmp) / "verified.json"
            spath = Path(tmp) / "summary.json"
            mpath.write_text(json.dumps(_manifest_doc([a_eng, a_rt])), encoding="utf-8")
            vpath.write_text(json.dumps(_verified_doc(tier2_asset=a_eng, runtime_asset=a_rt)), encoding="utf-8")
            with mock.patch.dict(os.environ, {"CLOUDFLARE_API_TOKEN": ""}, clear=False):
                rc = sync_mod.sync_r2_engines(
                    bucket=BUCKET, endpoint_url=ENDPOINT, manifest_json=mpath,
                    verified_json=vpath, summary_json=spath,
                    runner=fake_runner, downloader=fake_downloader,
                )
            self.assertEqual(rc, 0)
            self.assertEqual(uploads, [
                (f"s3://{BUCKET}/{a_eng['r2_key']}", "application/gzip", sync_mod.IMMUTABLE_CACHE_CONTROL),
                (f"s3://{BUCKET}/{a_rt['r2_key']}", "application/octet-stream", sync_mod.IMMUTABLE_CACHE_CONTROL),
                (f"s3://{BUCKET}/engines/manifest.json", sync_mod.JSON_CONTENT_TYPE, sync_mod.MUTABLE_CACHE_CONTROL),
                (f"s3://{BUCKET}/engines/snapshots/{_sha(vpath.read_bytes())}/verified.json", sync_mod.JSON_CONTENT_TYPE, sync_mod.IMMUTABLE_CACHE_CONTROL),
                (f"s3://{BUCKET}/engines/verified.json", sync_mod.JSON_CONTENT_TYPE, sync_mod.MUTABLE_CACHE_CONTROL),
            ])
            summary = json.loads(spath.read_text(encoding="utf-8"))
            self.assertIs(summary["verified_uploaded"], True)

    def test_verified_json_rejects_broken_tier2_link_before_any_upload(self) -> None:
        a_manifest = _make_asset("a-eng", "llama.tar.gz", b"in-manifest")
        a_missing_rt = _make_asset("a-rt", "missing-rt.whl", b"not-in-manifest")
        uploads: list[list[str]] = []

        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            uploads.append(cmd)
            return _cp(0)

        with tempfile.TemporaryDirectory() as tmp:
            mpath = Path(tmp) / "manifest.json"
            vpath = Path(tmp) / "verified.json"
            mpath.write_text(json.dumps(_manifest_doc([a_manifest])), encoding="utf-8")
            vpath.write_text(json.dumps(_verified_doc(tier2_asset=a_manifest, runtime_asset=a_missing_rt)), encoding="utf-8")
            with self.assertRaisesRegex(sync_mod.EngineSyncError, "missing from mirror manifest"):
                sync_mod.sync_r2_engines(
                    bucket=BUCKET, endpoint_url=ENDPOINT, manifest_json=mpath,
                    verified_json=vpath, runner=fake_runner,
                )
            bad_schema = Path(tmp) / "bad.json"
            bad_schema.write_text(json.dumps({"schema_version": 2, "engines": {}}), encoding="utf-8")
            with self.assertRaisesRegex(sync_mod.EngineSyncError, "schema_version"):
                sync_mod.sync_r2_engines(
                    bucket=BUCKET, endpoint_url=ENDPOINT, manifest_json=mpath,
                    verified_json=bad_schema, runner=fake_runner,
                )
        self.assertEqual(uploads, [])

    def test_verified_json_dry_run_prints_target_and_uploads_nothing(self) -> None:
        a_eng = _make_asset("a-eng", "llama.tar.gz", b"dry-run-payload")
        uploads: list[list[str]] = []

        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                return _cp(0, json.dumps({"Buckets": [{"Name": BUCKET}]}))
            if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                return _cp(0, json.dumps({"Contents": [], "IsTruncated": False}))
            if cmd[:3] == ["aws", "s3", "cp"] and cmd[4] == "-":
                return _cp(1, stderr="404 Not Found")
            if cmd[:3] == ["aws", "s3", "cp"]:
                uploads.append(cmd)
                return _cp(0)
            raise AssertionError(f"unexpected cmd: {cmd}")

        with tempfile.TemporaryDirectory() as tmp:
            mpath = Path(tmp) / "manifest.json"
            vpath = Path(tmp) / "verified.json"
            spath = Path(tmp) / "summary.json"
            mpath.write_text(json.dumps(_manifest_doc([a_eng])), encoding="utf-8")
            vpath.write_text(json.dumps(_verified_doc(tier2_asset=a_eng)), encoding="utf-8")
            out = io.StringIO()
            with mock.patch.dict(os.environ, {"CLOUDFLARE_API_TOKEN": ""}, clear=False), contextlib.redirect_stdout(out):
                rc = sync_mod.sync_r2_engines(
                    bucket=BUCKET, endpoint_url=ENDPOINT, manifest_json=mpath,
                    verified_json=vpath, dry_run=True, summary_json=spath,
                    runner=fake_runner,
                )
            self.assertEqual(rc, 0)
            self.assertEqual(uploads, [])
            self.assertIn(f"[dry-run] Would upload s3://{BUCKET}/engines/verified.json", out.getvalue())
            summary = json.loads(spath.read_text(encoding="utf-8"))
            self.assertIs(summary["verified_uploaded"], False)

    def test_stale_cloudflare_api_usage_reconciles_target_bucket_after_prune_and_prior_delete(self) -> None:
        now = datetime(2026, 12, 24, 10, 0, 0, tzinfo=timezone.utc)
        active_payload = b"active-engine"
        active_asset = _make_asset("a-eng", "llama.tar.gz", active_payload)
        expired_key = f"engines/blobs/{'b' * 64}/expired.tar.gz"

        live_objs: dict[str, int] = {
            str(active_asset["r2_key"]): len(active_payload),
            expired_key: int(3.5 * GB),
            "releases/v0.0.72/studio.dmg": int(6.0 * GB),
        }
        prev_manifest = {
            "schema_version": 1, "tier": "tier2", "mirror_base": "https://updates.evolocal.ai",
            "total_bytes": len(active_payload), "assets": [],
            "retired": [{"r2_key": expired_key, "sha256": "b" * 64, "bytes": int(3.5 * GB), "retired_at": "2026-12-23T00:00:00Z"}],
        }
        uploaded: list[str] = []
        deleted: list[str] = []

        def stale_cf_fetcher(url: str, _: str) -> dict[str, budget.JsonData]:
            if url.endswith("/r2/buckets"):
                return {"success": True, "result": {"buckets": [{"name": BUCKET}, {"name": "other"}]}}
            if url.endswith(f"/r2/buckets/{BUCKET}/usage"):
                return {"success": True, "result": {"payloadSize": int(9.5 * GB), "metadataSize": 1000, "objectCount": 188}}
            if url.endswith("/r2/buckets/other/usage"):
                return {"success": True, "result": {"payloadSize": int(0.5 * GB), "metadataSize": 500, "objectCount": 10}}
            raise AssertionError(f"unexpected cf url: {url}")

        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                prefix = _flag_value(cmd, "--prefix") if "--prefix" in cmd else ""
                items = [{"Key": k, "Size": s} for k, s in live_objs.items() if k.startswith(prefix)]
                return _cp(0, json.dumps({"Contents": items, "IsTruncated": False}))
            if cmd[:3] == ["aws", "s3", "cp"] and cmd[4] == "-":
                if cmd[3].endswith("/engines/manifest.json"):
                    return _cp(0, json.dumps(prev_manifest))
                return _cp(1, stderr="404 Not Found")
            if cmd[:3] == ["aws", "s3", "rm"]:
                key = cmd[3].removeprefix(f"s3://{BUCKET}/")
                deleted.append(key)
                live_objs.pop(key, None)
                return _cp(0)
            if cmd[:3] == ["aws", "s3", "cp"]:
                uploaded.append(cmd[4].removeprefix(f"s3://{BUCKET}/"))
                return _cp(0)
            raise AssertionError(f"unexpected cmd: {cmd}")

        with tempfile.TemporaryDirectory() as tmp:
            mpath = Path(tmp) / "manifest.json"
            vpath = Path(tmp) / "verified.json"
            spath = Path(tmp) / "summary.json"
            mpath.write_text(json.dumps(_manifest_doc([active_asset])), encoding="utf-8")
            vpath.write_text(json.dumps(_verified_doc(tier2_asset=active_asset)), encoding="utf-8")

            rc1 = sync_mod.sync_r2_engines(
                bucket=BUCKET, endpoint_url=ENDPOINT, manifest_json=mpath, verified_json=vpath,
                account_id="acct1", api_token="tok", prune=True, grace_days=0, keep_releases=5,
                now=now, summary_json=spath, runner=fake_runner, api_fetcher=stale_cf_fetcher,
            )
            self.assertEqual(rc1, 0)
            self.assertEqual(deleted, [expired_key])
            self.assertEqual(uploaded, ["engines/manifest.json", f"engines/snapshots/{_sha(vpath.read_bytes())}/verified.json", "engines/verified.json"])
            s1 = json.loads(spath.read_text(encoding="utf-8"))
            self.assertEqual(s1["budget"]["source"], budget.SOURCE_CLOUDFLARE_API_RECONCILED)
            self.assertEqual(s1["status"], budget.STATUS_OK)
            self.assertEqual(s1["final_account_bytes"], int(6.5 * GB) + len(active_payload) + 1500)

            uploaded.clear()
            deleted.clear()
            rc2 = sync_mod.sync_r2_engines(
                bucket=BUCKET, endpoint_url=ENDPOINT, manifest_json=mpath, verified_json=vpath,
                account_id="acct1", api_token="tok", prune=True, grace_days=14, keep_releases=5,
                now=now, summary_json=spath, runner=fake_runner, api_fetcher=stale_cf_fetcher,
            )
            self.assertEqual(rc2, 0)
            self.assertEqual(deleted, [])
            self.assertEqual(uploaded, ["engines/manifest.json", f"engines/snapshots/{_sha(vpath.read_bytes())}/verified.json", "engines/verified.json"])

    def test_default_one_day_grace_period_enforced_across_tool_and_workflows(self) -> None:
        self.assertEqual(sync_mod.DEFAULT_GRACE_DAYS, 1)
        now = datetime(2027, 1, 1, 12, 0, 0, tzinfo=timezone.utc)
        active_payload = b"active-engine"
        active_asset = _make_asset("active", "active.tar.gz", active_payload)
        fresh_orphan = f"engines/blobs/{'4' * 64}/twelve-hours-old.tar.gz"
        expired_orphan = f"engines/blobs/{'5' * 64}/two-days-old.tar.gz"

        existing_blobs = [
            {"Key": str(active_asset["r2_key"]), "Size": len(active_payload)},
            {"Key": fresh_orphan, "Size": 100},
            {"Key": expired_orphan, "Size": 200},
        ]
        prev_manifest = {
            "schema_version": 1, "tier": "tier2", "mirror_base": "https://updates.evolocal.ai",
            "total_bytes": 0, "assets": [],
            "retired": [
                {"r2_key": fresh_orphan, "sha256": "4" * 64, "bytes": 100, "retired_at": "2027-01-01T00:00:00Z"},
                {"r2_key": expired_orphan, "sha256": "5" * 64, "bytes": 200, "retired_at": "2026-12-30T12:00:00Z"},
            ],
        }
        deleted: list[str] = []

        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                return _cp(0, json.dumps({"Buckets": [{"Name": BUCKET}]}))
            if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                prefix = _flag_value(cmd, "--prefix") if "--prefix" in cmd else ""
                items = existing_blobs if prefix in ("", "engines/blobs/") else []
                return _cp(0, json.dumps({"Contents": items, "IsTruncated": False}))
            if cmd[:3] == ["aws", "s3", "cp"] and cmd[4] == "-":
                if cmd[3].endswith("/engines/manifest.json"):
                    return _cp(0, json.dumps(prev_manifest))
                return _cp(1, stderr="404 Not Found")
            if cmd[:3] == ["aws", "s3", "cp"]:
                return _cp(0)
            if cmd[:3] == ["aws", "s3", "rm"]:
                deleted.append(cmd[3].removeprefix(f"s3://{BUCKET}/"))
                return _cp(0)
            raise AssertionError(f"unexpected cmd: {cmd}")

        with tempfile.TemporaryDirectory() as tmp:
            mpath = Path(tmp) / "manifest.json"
            mpath.write_text(json.dumps(_manifest_doc([active_asset])), encoding="utf-8")
            with mock.patch.dict(os.environ, {"CLOUDFLARE_API_TOKEN": ""}, clear=False):
                rc = sync_mod.sync_r2_engines(
                    bucket=BUCKET, endpoint_url=ENDPOINT, manifest_json=mpath,
                    prune=True, keep_releases=1, now=now, runner=fake_runner,
                )
        self.assertEqual(rc, 0)
        self.assertEqual(deleted, [expired_orphan])

        repo_root = Path(__file__).resolve().parent.parent
        radar_yml = (repo_root / ".github/workflows/engine-radar.yml").read_text(encoding="utf-8")
        sync_yml = (repo_root / ".github/workflows/sync-r2-engines.yml").read_text(encoding="utf-8")
        self.assertNotIn("--grace-days 14", radar_yml)
        self.assertEqual(radar_yml.count("--grace-days 1"), 2)
        self.assertNotIn("inputs.grace_days || '14'", sync_yml)
        self.assertIn("inputs.grace_days || '1'", sync_yml)
        self.assertRegex(
            sync_yml,
            r"grace_days:\s*\n\s*description:[^\n]*\n\s*type:\s*string\s*\n\s*default:\s*\"1\"",
        )


if __name__ == "__main__":
    unittest.main()
