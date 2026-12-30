"""Unit tests for immutable R2 catalog snapshot publishing and rollback."""

from __future__ import annotations

import hashlib
import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import publish_r2_catalog as pub_mod
import r2_account_budget as budget
import r2_registry as registry

BUCKET = "evolocal-updates"
ENDPOINT = "https://acct123.r2.cloudflarestorage.com"


def _seed_catalog_files(tmp: Path, payload: bytes = b'{"catalog":{"models":[]},"evidence":{}}\n') -> tuple[Path, Path, Path, str]:
    sha = hashlib.sha256(payload).hexdigest()
    bundle = tmp / "catalog.bundle.json"
    sha_file = tmp / "catalog.bundle.json.sha256"
    meta = tmp / "catalog-meta.json"
    bundle.write_bytes(payload)
    sha_file.write_text(f"{sha}  catalog.bundle.json\n", encoding="utf-8")
    meta.write_text(
        json.dumps(
            {
                "schema_version": 1,
                "definition": "catalog-bundle-meta.v1",
                "sha256": sha,
                "bytes": len(payload),
                "family_count": 5,
                "evidence_artifact_count": 12,
                "generated_at": "2026-12-30T15:00:00Z",
                "source_commit": "a" * 40,
            }
        ),
        encoding="utf-8",
    )
    return bundle, sha_file, meta, sha


class PublishR2CatalogTests(unittest.TestCase):
    def test_publish_uploads_immutable_snapshots_before_live_pointers_and_prunes_old_snapshots(self) -> None:
        with tempfile.TemporaryDirectory() as tmp_str:
            tmp = Path(tmp_str)
            bundle, sha_file, meta, sha = _seed_catalog_files(tmp)
            summary_path = tmp / "summary.json"
            old_sha_1 = "1" * 64
            old_sha_2 = "2" * 64
            uploaded: list[tuple[str, str, str]] = []
            deleted: list[str] = []
            uploaded_meta_docs: list[dict[str, budget.JsonData]] = []

            def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
                if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                    return subprocess.CompletedProcess(cmd, 0, json.dumps({"Buckets": [{"Name": BUCKET}]}), "")
                if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                    prefix = cmd[cmd.index("--prefix") + 1] if "--prefix" in cmd else ""
                    if prefix in ("catalog/v1/", "catalog/v1/snapshots/"):
                        return subprocess.CompletedProcess(
                            cmd,
                            0,
                            json.dumps(
                                {
                                    "IsTruncated": False,
                                    "Contents": [
                                        {"Key": f"catalog/v1/snapshots/{old_sha_1}/catalog.bundle.json", "Size": 100, "LastModified": "2026-12-01T00:00:00Z"},
                                        {"Key": f"catalog/v1/snapshots/{old_sha_2}/catalog.bundle.json", "Size": 100, "LastModified": "2026-12-10T00:00:00Z"},
                                    ],
                                }
                            ),
                            "",
                        )
                    return subprocess.CompletedProcess(cmd, 0, json.dumps({"IsTruncated": False, "Contents": []}), "")
                if cmd[:3] == ["aws", "s3", "cp"]:
                    src, dst = Path(cmd[3]), cmd[4]
                    ct = cmd[cmd.index("--content-type") + 1]
                    cc = cmd[cmd.index("--cache-control") + 1]
                    uploaded.append((dst, ct, cc))
                    if dst.endswith("catalog-meta.json"):
                        uploaded_meta_docs.append(json.loads(src.read_text(encoding="utf-8")))
                    return subprocess.CompletedProcess(cmd, 0, "", "")
                if cmd[:3] == ["aws", "s3", "rm"]:
                    deleted.append(cmd[3])
                    return subprocess.CompletedProcess(cmd, 0, "", "")
                raise AssertionError(f"unexpected cmd: {cmd}")

            rc = pub_mod.publish_r2_catalog(
                bundle_path=bundle,
                sha256_path=sha_file,
                meta_path=meta,
                bucket=BUCKET,
                endpoint_url=ENDPOINT,
                keep_snapshots=1,
                prune=True,
                summary_json=summary_path,
                runner=fake_runner,
            )
            self.assertEqual(rc, 0)
            self.assertEqual(
                uploaded,
                [
                    (f"s3://{BUCKET}/catalog/v1/snapshots/{sha}/catalog.bundle.json", registry.JSON_CONTENT_TYPE, registry.IMMUTABLE_CACHE_CONTROL),
                    (f"s3://{BUCKET}/catalog/v1/snapshots/{sha}/catalog.bundle.json.sha256", registry.TEXT_CONTENT_TYPE, registry.IMMUTABLE_CACHE_CONTROL),
                    (f"s3://{BUCKET}/catalog/v1/snapshots/{sha}/catalog-meta.json", registry.JSON_CONTENT_TYPE, registry.IMMUTABLE_CACHE_CONTROL),
                    (f"s3://{BUCKET}/catalog/v1/catalog.bundle.json", registry.JSON_CONTENT_TYPE, registry.MUTABLE_CACHE_CONTROL),
                    (f"s3://{BUCKET}/catalog/v1/catalog.bundle.json.sha256", registry.TEXT_CONTENT_TYPE, registry.MUTABLE_CACHE_CONTROL),
                    (f"s3://{BUCKET}/catalog/v1/catalog-meta.json", registry.JSON_CONTENT_TYPE, registry.MUTABLE_CACHE_CONTROL),
                ],
            )
            self.assertEqual(deleted, [f"s3://{BUCKET}/catalog/v1/snapshots/{old_sha_1}/catalog.bundle.json"])
            self.assertEqual(len(uploaded_meta_docs), 2)
            for doc in uploaded_meta_docs:
                self.assertEqual(doc["snapshot_key"], f"catalog/v1/snapshots/{sha}/catalog.bundle.json")
                self.assertEqual(doc["snapshot_url"], f"https://updates.evolocal.ai/catalog/v1/snapshots/{sha}/catalog.bundle.json")
            summary = json.loads(summary_path.read_text(encoding="utf-8"))
            self.assertEqual(summary["sha256"], sha)
            self.assertEqual(summary["pruned_snapshot_shas"], [old_sha_1])

    def test_publish_rejects_checksum_mismatch_before_touching_r2(self) -> None:
        with tempfile.TemporaryDirectory() as tmp_str:
            tmp = Path(tmp_str)
            bundle, sha_file, meta, _ = _seed_catalog_files(tmp)
            sha_file.write_text("0" * 64 + "  catalog.bundle.json\n", encoding="utf-8")

            def fail_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
                raise AssertionError(f"should not run aws command on invalid checksum: {cmd}")

            with self.assertRaisesRegex(pub_mod.CatalogPublishError, "sha256 file mismatch"):
                pub_mod.publish_r2_catalog(
                    bundle_path=bundle,
                    sha256_path=sha_file,
                    meta_path=meta,
                    bucket=BUCKET,
                    endpoint_url=ENDPOINT,
                    runner=fail_runner,
                )

    def test_rollback_verifies_immutable_snapshot_and_copies_to_live_pointers(self) -> None:
        target_sha = "f" * 64
        copies: list[tuple[str, str, str, str]] = []

        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                return subprocess.CompletedProcess(cmd, 0, json.dumps({"Buckets": [{"Name": BUCKET}]}), "")
            if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                return subprocess.CompletedProcess(
                    cmd,
                    0,
                    json.dumps(
                        {
                            "IsTruncated": False,
                            "Contents": [
                                {"Key": f"catalog/v1/snapshots/{target_sha}/catalog.bundle.json", "Size": 128},
                                {"Key": f"catalog/v1/snapshots/{target_sha}/catalog.bundle.json.sha256", "Size": 90},
                                {"Key": f"catalog/v1/snapshots/{target_sha}/catalog-meta.json", "Size": 180},
                            ],
                        }
                    ),
                    "",
                )
            if cmd[:3] == ["aws", "s3", "cp"] and cmd[4] == "-":
                return subprocess.CompletedProcess(
                    cmd,
                    0,
                    json.dumps(
                        {
                            "schema_version": 1,
                            "definition": "catalog-bundle-meta.v1",
                            "sha256": target_sha,
                            "bytes": 128,
                            "family_count": 3,
                            "evidence_artifact_count": 4,
                        }
                    ),
                    "",
                )
            if cmd[:3] == ["aws", "s3api", "copy-object"]:
                copies.append(
                    (
                        cmd[cmd.index("--copy-source") + 1],
                        cmd[cmd.index("--key") + 1],
                        cmd[cmd.index("--content-type") + 1],
                        cmd[cmd.index("--cache-control") + 1],
                    )
                )
                return subprocess.CompletedProcess(cmd, 0, "", "")
            raise AssertionError(f"unexpected cmd: {cmd}")

        rc = pub_mod.rollback_r2_catalog(
            bucket=BUCKET,
            endpoint_url=ENDPOINT,
            rollback_sha256=target_sha,
            runner=fake_runner,
        )
        self.assertEqual(rc, 0)
        self.assertEqual(
            copies,
            [
                (f"{BUCKET}/catalog/v1/snapshots/{target_sha}/catalog.bundle.json", "catalog/v1/catalog.bundle.json", registry.JSON_CONTENT_TYPE, registry.MUTABLE_CACHE_CONTROL),
                (f"{BUCKET}/catalog/v1/snapshots/{target_sha}/catalog.bundle.json.sha256", "catalog/v1/catalog.bundle.json.sha256", registry.TEXT_CONTENT_TYPE, registry.MUTABLE_CACHE_CONTROL),
                (f"{BUCKET}/catalog/v1/snapshots/{target_sha}/catalog-meta.json", "catalog/v1/catalog-meta.json", registry.JSON_CONTENT_TYPE, registry.MUTABLE_CACHE_CONTROL),
            ],
        )

    def test_publish_counts_live_objects_in_budget_and_protects_live_snapshot_when_blocked(self) -> None:
        with tempfile.TemporaryDirectory() as tmp_str:
            tmp = Path(tmp_str)
            bundle, sha_file, meta, _ = _seed_catalog_files(tmp, payload=b'{"catalog":{"models":[]},"pad":"' + b"x" * 2048 + b'"}\n')
            stale_sha = "0" * 64
            live_sha = "1" * 64
            newer_sha = "2" * 64
            deleted: list[str] = []

            def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
                if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                    return subprocess.CompletedProcess(cmd, 0, json.dumps({"Buckets": [{"Name": BUCKET}]}), "")
                if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                    return subprocess.CompletedProcess(
                        cmd,
                        0,
                        json.dumps(
                            {
                                "IsTruncated": False,
                                "Contents": [
                                    {"Key": "catalog/v1/catalog-meta.json", "Size": 100},
                                    {"Key": f"catalog/v1/snapshots/{stale_sha}/catalog.bundle.json", "Size": 100, "LastModified": "2026-11-01T00:00:00Z"},
                                    {"Key": f"catalog/v1/snapshots/{live_sha}/catalog.bundle.json", "Size": 100, "LastModified": "2026-12-01T00:00:00Z"},
                                    {"Key": f"catalog/v1/snapshots/{newer_sha}/catalog.bundle.json", "Size": 100, "LastModified": "2026-12-10T00:00:00Z"},
                                ],
                            }
                        ),
                        "",
                    )
                if cmd[:3] == ["aws", "s3", "cp"] and cmd[4] == "-":
                    return subprocess.CompletedProcess(cmd, 0, json.dumps({"sha256": live_sha}), "")
                if cmd[:3] == ["aws", "s3", "rm"]:
                    deleted.append(cmd[3])
                    return subprocess.CompletedProcess(cmd, 0, "", "")
                raise AssertionError(f"unexpected cmd: {cmd}")

            rc = pub_mod.publish_r2_catalog(
                bundle_path=bundle,
                sha256_path=sha_file,
                meta_path=meta,
                bucket=BUCKET,
                endpoint_url=ENDPOINT,
                soft_limit_gb=1e-7,
                hard_limit_gb=3e-6,
                keep_snapshots=1,
                prune=True,
                runner=fake_runner,
            )
            self.assertEqual(rc, 1)
            self.assertEqual(deleted, [f"s3://{BUCKET}/catalog/v1/snapshots/{stale_sha}/catalog.bundle.json"])


if __name__ == "__main__":
    unittest.main()
