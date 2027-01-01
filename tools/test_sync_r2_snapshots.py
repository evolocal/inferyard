"""Unit tests for immutable engines/snapshots/<sha256>/verified.json archiving, pruning, and rollback."""

from __future__ import annotations

import hashlib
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
import r2_registry as registry
import sync_r2_engines as sync_mod

BUCKET = "evolocal-updates"
ENDPOINT = "https://acct123.r2.cloudflarestorage.com"


def _cp(rc: int = 0, stdout: str = "", stderr: str = "") -> subprocess.CompletedProcess[str]:
    return subprocess.CompletedProcess([], rc, stdout, stderr)


def _sha(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


class SyncR2EngineSnapshotTests(unittest.TestCase):
    def test_sync_archives_immutable_snapshot_and_prunes_oldest_snapshots(self) -> None:
        payload = b"tier2-blob"
        blob_sha = _sha(payload)
        blob_key = f"engines/blobs/{blob_sha}/engine.tar.gz"
        old_sha_1 = "1" * 64
        old_sha_2 = "2" * 64
        uploaded: list[tuple[str, str]] = []
        deleted: list[str] = []

        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                return _cp(0, json.dumps({"Buckets": [{"Name": BUCKET}]}))
            if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                prefix = cmd[cmd.index("--prefix") + 1] if "--prefix" in cmd else ""
                if prefix == sync_mod.BLOBS_PREFIX:
                    return _cp(0, json.dumps({"Contents": [{"Key": blob_key, "Size": len(payload)}], "IsTruncated": False}))
                if prefix == sync_mod.VERIFIED_SNAPSHOTS_PREFIX:
                    return _cp(
                        0,
                        json.dumps(
                            {
                                "Contents": [
                                    {"Key": f"engines/snapshots/{old_sha_1}/verified.json", "Size": 100, "LastModified": "2026-12-01T00:00:00Z"},
                                    {"Key": f"engines/snapshots/{old_sha_2}/verified.json", "Size": 100, "LastModified": "2026-12-10T00:00:00Z"},
                                ],
                                "IsTruncated": False,
                            }
                        ),
                    )
                return _cp(0, json.dumps({"Contents": [], "IsTruncated": False}))
            if cmd[:3] == ["aws", "s3", "cp"] and cmd[4] == "-":
                return _cp(1, stderr="404 Not Found")
            if cmd[:3] == ["aws", "s3", "cp"]:
                uploaded.append((cmd[4], cmd[cmd.index("--cache-control") + 1]))
                return _cp(0)
            if cmd[:3] == ["aws", "s3", "rm"]:
                deleted.append(cmd[3])
                return _cp(0)
            raise AssertionError(f"unexpected cmd: {cmd}")

        with tempfile.TemporaryDirectory() as tmp:
            mpath = Path(tmp) / "manifest.json"
            vpath = Path(tmp) / "verified.json"
            spath = Path(tmp) / "summary.json"
            mpath.write_text(
                json.dumps(
                    {
                        "schema_version": 1,
                        "tier": "tier2",
                        "mirror_base": "https://updates.evolocal.ai",
                        "total_bytes": len(payload),
                        "assets": [
                            {
                                "id": "eng-1",
                                "family": "llama-cpp",
                                "release_id": "b1",
                                "platform": "darwin/arm64",
                                "role": "engine",
                                "filename": "engine.tar.gz",
                                "upstream_url": "https://example.invalid/engine.tar.gz",
                                "r2_key": blob_key,
                                "r2_url": f"https://updates.evolocal.ai/{blob_key}",
                                "sha256": blob_sha,
                                "bytes": len(payload),
                            }
                        ],
                        "retired": [],
                    }
                ),
                encoding="utf-8",
            )
            vpath.write_text(
                json.dumps(
                    {
                        "schema_version": 1,
                        "engines": {
                            "llama-cpp": {
                                "releases": [
                                    {
                                        "builds": [
                                            {
                                                "artifacts": [
                                                    {"tier2_mirror": True, "sha256": blob_sha, "filename": "engine.tar.gz"}
                                                ]
                                            }
                                        ]
                                    }
                                ]
                            }
                        },
                    }
                ),
                encoding="utf-8",
            )
            v_sha = _sha(vpath.read_bytes())
            with mock.patch.dict(os.environ, {"CLOUDFLARE_API_TOKEN": ""}, clear=False):
                rc = sync_mod.sync_r2_engines(
                    bucket=BUCKET,
                    endpoint_url=ENDPOINT,
                    manifest_json=mpath,
                    verified_json=vpath,
                    keep_snapshots=1,
                    prune=True,
                    summary_json=spath,
                    runner=fake_runner,
                )
            self.assertEqual(rc, 0)
            self.assertEqual(
                uploaded,
                [
                    (f"s3://{BUCKET}/engines/manifest.json", registry.MUTABLE_CACHE_CONTROL),
                    (f"s3://{BUCKET}/engines/snapshots/{v_sha}/verified.json", registry.IMMUTABLE_CACHE_CONTROL),
                    (f"s3://{BUCKET}/engines/verified.json", registry.MUTABLE_CACHE_CONTROL),
                ],
            )
            self.assertEqual(deleted, [f"s3://{BUCKET}/engines/snapshots/{old_sha_1}/verified.json"])
            summary = json.loads(spath.read_text(encoding="utf-8"))
            self.assertEqual(summary["verified_sha256"], v_sha)
            self.assertEqual(summary["verified_snapshot_key"], f"engines/snapshots/{v_sha}/verified.json")

    def test_rollback_verified_catalog_restores_manifest_and_refuses_when_blobs_missing(self) -> None:
        target_sha = "a" * 64
        blob_sha = "b" * 64
        blob_key = f"engines/blobs/{blob_sha}/engine.tar.gz"
        snap_doc = {
            "schema_version": 1,
            "mirror_base": "https://updates.evolocal.ai",
            "engines": {
                "llama-cpp": {
                    "releases": [
                        {
                            "builds": [
                                {
                                    "artifacts": [
                                        {
                                            "id": "eng-1",
                                            "family": "llama-cpp",
                                            "release_id": "b1",
                                            "platform": "darwin/arm64",
                                            "role": "engine",
                                            "filename": "engine.tar.gz",
                                            "url": "https://example.invalid/engine.tar.gz",
                                            "sha256": blob_sha,
                                            "bytes": 64,
                                            "tier2_mirror": True,
                                        }
                                    ]
                                }
                            ]
                        }
                    ]
                }
            },
        }
        copies: list[tuple[str, str]] = []
        uploaded_manifests: list[dict[str, budget.JsonData]] = []
        blobs_present = True

        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                return _cp(0, json.dumps({"Buckets": [{"Name": BUCKET}]}))
            if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                prefix = cmd[cmd.index("--prefix") + 1] if "--prefix" in cmd else ""
                items = [{"Key": blob_key, "Size": 64}] if blobs_present else []
                if prefix in ("", "engines/"):
                    items.append({"Key": f"engines/snapshots/{target_sha}/verified.json", "Size": 512})
                return _cp(0, json.dumps({"Contents": items, "IsTruncated": False}))
            if cmd[:3] == ["aws", "s3", "cp"] and cmd[4] == "-":
                if cmd[3].endswith("verified.json"):
                    return _cp(0, json.dumps(snap_doc))
                return _cp(1, stderr="404 Not Found")
            if cmd[:3] == ["aws", "s3", "cp"]:
                uploaded_manifests.append(json.loads(Path(cmd[3]).read_text(encoding="utf-8")))
                return _cp(0)
            if cmd[:3] == ["aws", "s3api", "copy-object"]:
                copies.append((cmd[cmd.index("--copy-source") + 1], cmd[cmd.index("--key") + 1]))
                return _cp(0)
            raise AssertionError(f"unexpected cmd: {cmd}")

        with mock.patch.dict(os.environ, {"CLOUDFLARE_API_TOKEN": ""}, clear=False):
            rc = sync_mod.rollback_verified_catalog(
                bucket=BUCKET,
                endpoint_url=ENDPOINT,
                rollback_sha256=target_sha,
                runner=fake_runner,
            )
            self.assertEqual(rc, 0)
            self.assertEqual(len(uploaded_manifests), 1)
            self.assertEqual(copies, [(f"{BUCKET}/engines/snapshots/{target_sha}/verified.json", "engines/verified.json")])

            blobs_present = False
            with self.assertRaisesRegex(sync_mod.EngineSyncError, "missing from R2"):
                sync_mod.rollback_verified_catalog(
                    bucket=BUCKET,
                    endpoint_url=ENDPOINT,
                    rollback_sha256=target_sha,
                    runner=fake_runner,
                )

    def test_rollback_restores_previous_manifest_when_verified_copy_fails(self) -> None:
        target_sha = "a" * 64
        blob_sha = "b" * 64
        blob_key = f"engines/blobs/{blob_sha}/engine.tar.gz"
        snap_doc = {
            "schema_version": 1,
            "mirror_base": "https://updates.evolocal.ai",
            "engines": {
                "llama-cpp": {
                    "releases": [
                        {
                            "builds": [
                                {
                                    "artifacts": [
                                        {
                                            "id": "eng-1",
                                            "family": "llama-cpp",
                                            "release_id": "b1",
                                            "platform": "darwin/arm64",
                                            "role": "engine",
                                            "filename": "engine.tar.gz",
                                            "url": "https://example.invalid/engine.tar.gz",
                                            "sha256": blob_sha,
                                            "bytes": 64,
                                            "tier2_mirror": True,
                                        }
                                    ]
                                }
                            ]
                        }
                    ]
                }
            },
        }
        prev_manifest: dict[str, budget.JsonData] = {"schema_version": 1, "tier": "tier2", "assets": [{"id": "old"}], "retired": []}
        live_verified: dict[str, budget.JsonData] = {"schema_version": 1, "engines": {}}
        state: dict[str, dict[str, budget.JsonData]] = {"engines/manifest.json": prev_manifest, "engines/verified.json": live_verified}

        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                return _cp(0, json.dumps({"Buckets": [{"Name": BUCKET}]}))
            if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                prefix = cmd[cmd.index("--prefix") + 1] if "--prefix" in cmd else ""
                items = [{"Key": blob_key, "Size": 64}]
                if prefix in ("", "engines/"):
                    items.append({"Key": f"engines/snapshots/{target_sha}/verified.json", "Size": 512})
                return _cp(0, json.dumps({"Contents": items, "IsTruncated": False}))
            if cmd[:3] == ["aws", "s3", "cp"] and cmd[4] == "-":
                key = cmd[3].split("/", 3)[3]
                if key == f"engines/snapshots/{target_sha}/verified.json":
                    return _cp(0, json.dumps(snap_doc))
                if key in state:
                    return _cp(0, json.dumps(state[key]))
                return _cp(1, stderr="404 Not Found")
            if cmd[:3] == ["aws", "s3", "cp"]:
                key = cmd[4].split("/", 3)[3]
                state[key] = json.loads(Path(cmd[3]).read_text(encoding="utf-8"))
                return _cp(0)
            if cmd[:3] == ["aws", "s3api", "copy-object"]:
                return _cp(1, stderr="503 ServiceUnavailable")
            raise AssertionError(f"unexpected cmd: {cmd}")

        with mock.patch.dict(os.environ, {"CLOUDFLARE_API_TOKEN": ""}, clear=False):
            with self.assertRaisesRegex(sync_mod.EngineSyncError, "503 ServiceUnavailable"):
                sync_mod.rollback_verified_catalog(
                    bucket=BUCKET,
                    endpoint_url=ENDPOINT,
                    rollback_sha256=target_sha,
                    runner=fake_runner,
                )
        self.assertEqual(state["engines/manifest.json"], prev_manifest)
        self.assertEqual(state["engines/verified.json"], live_verified)

    def test_default_one_day_grace_period_enforced_across_tool_and_workflows(self) -> None:
        self.assertEqual(sync_mod.DEFAULT_GRACE_DAYS, 1)
        now = datetime(2027, 1, 1, 12, 0, 0, tzinfo=timezone.utc)
        active_payload = b"active-engine"
        active_sha = _sha(active_payload)
        active_key = f"engines/blobs/{active_sha}/active.tar.gz"
        fresh_orphan = f"engines/blobs/{'4' * 64}/twelve-hours-old.tar.gz"
        expired_orphan = f"engines/blobs/{'5' * 64}/two-days-old.tar.gz"

        existing_blobs = [
            {"Key": active_key, "Size": len(active_payload)},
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
        desired_manifest = {
            "schema_version": 1, "tier": "tier2", "mirror_base": "https://updates.evolocal.ai",
            "total_bytes": len(active_payload), "retired": [],
            "assets": [{
                "id": "active", "family": "llama.cpp", "release_id": "b5000", "platform": "darwin-arm64",
                "role": "runtime", "filename": "active.tar.gz",
                "upstream_url": "https://github.com/ggml-org/llama.cpp/releases/download/b5000/active.tar.gz",
                "r2_key": active_key, "r2_url": f"https://updates.evolocal.ai/{active_key}",
                "sha256": active_sha, "bytes": len(active_payload),
            }],
        }
        deleted: list[str] = []

        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                return _cp(0, json.dumps({"Buckets": [{"Name": BUCKET}]}))
            if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                prefix = cmd[cmd.index("--prefix") + 1] if "--prefix" in cmd else ""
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
            mpath.write_text(json.dumps(desired_manifest), encoding="utf-8")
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
