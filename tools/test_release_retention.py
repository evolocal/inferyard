import hashlib
import json
import sys
import tempfile
import unittest
from datetime import datetime, timezone
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))

import r2_account_budget as budget
import release_retention as recovery


class RecoveryBudgetTests(unittest.TestCase):
    def setUp(self) -> None:
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.sha = "a" * 64
        self.key = f"engines/blobs/{self.sha}/retired.zip"
        self.old = dict(r2_key=self.key, bytes=100, sha256=self.sha, retired_at="2026-01-01T00:00:00Z")
        self.digest = hashlib.sha256(f"{self.key}\t100\t{self.sha}\t2026-01-01T00:00:00Z\n".encode()).hexdigest()
        self.now = datetime(2026, 1, 8, tzinfo=timezone.utc)
        live = dict(id="active", family="e", release_id="r", platform="windows", role="engine", filename="active.zip",
                    upstream_url="https://example.org/active.zip", r2_key=f"engines/blobs/{'b'*64}/active.zip", sha256="b"*64, bytes=4)
        self.manifest = dict(schema_version=1, assets=[live], retired=[self.old], extra="preserve")
        self.verified = dict(schema_version=1, engines={"e": {"releases": [{"builds": [{"artifacts": [dict(live, tier2_mirror=True)]}]}]}})
        self.files = [budget.S3Object(self.key, 100), budget.S3Object(live["r2_key"], 4)]

    def plan(self, digest: str | None = None) -> list[budget.S3Object]:
        return recovery.retirement_plan(self.manifest, self.verified, self.files, self.now, self.digest if digest is None else digest)

    def test_only_approved_expired_blobs(self) -> None:
        self.manifest["retired"].append(dict(self.old, r2_key=f"engines/blobs/{'c'*64}/new.zip", sha256="c"*64, retired_at="2026-01-07T00:00:00Z"))
        self.assertEqual(self.plan(), [self.files[0]])
        with self.assertRaises(ValueError):
            self.plan("0"*64)
        self.now = datetime(2026, 1, 7, 23, 59, 59, tzinfo=timezone.utc)
        with self.assertRaises(ValueError):
            self.plan()

    def test_fail_closed_on_live_reference_or_inventory_change(self) -> None:
        self.files[0] = budget.S3Object(self.key, 101)
        with self.assertRaises(ValueError):
            self.plan()
        self.files[0] = budget.S3Object(self.key, 100)
        self.verified["engines"]["e"]["releases"][0]["builds"][0]["artifacts"].append(dict(self.old, filename="retired.zip", tier2_mirror=True))
        with self.assertRaises((ValueError, RuntimeError)):
            self.plan()
        self.manifest["retired"].append(self.old)
        with self.assertRaises(ValueError):
            self.plan()

    def test_blocked_budget_and_preview_never_delete(self) -> None:
        args = dict(bucket="example", endpoint_url="https://example.org", account_id="acct", tag="v0.0.81", upload_bytes=100,
                    digest=self.digest, now=self.now)
        usage = budget.AccountUsage((), 8_999_999_990, "test")
        metadata = {
            ("example", "https://example.org", "engines/manifest.json"): self.manifest,
            ("example", "https://example.org", "engines/verified.json"): self.verified,
        }
        with patch.object(budget, "fetch_latest_release_tag", return_value="v0.0.80") as latest, \
             patch.object(budget, "measure_and_evaluate_budget", return_value=(usage, budget.evaluate_budget(usage, net_delta_bytes=100))), \
             patch.object(budget, "list_bucket_objects", return_value=self.files), \
             patch.object(budget, "read_s3_json_object", side_effect=lambda b, e, k: metadata[b, e, k]), \
             patch.object(budget, "delete_s3_keys") as delete, patch.object(recovery.registry, "upload_file_with_retry") as upload:
            recovery.prepare_capacity(**args, apply=False)
            with self.assertRaises(ValueError):
                recovery.prepare_capacity(**dict(args, upload_bytes=111), apply=True)
            latest.return_value = "v0.0.82"
            with self.assertRaises(ValueError):
                recovery.prepare_capacity(**args, apply=True)
            delete.assert_not_called()
            upload.assert_not_called()
            latest.return_value = "v0.0.80"
            docs = []
            upload.side_effect = lambda src, **kw: docs.append((kw["key"], json.loads(src.read_text())))
            recovery.prepare_capacity(**args, apply=True)
            delete.assert_called_once_with("example", "https://example.org", [self.files[0]])
            self.assertEqual(docs, [("engines/manifest.json", dict(self.manifest, retired=[]))])

    def test_capacity_without_retirement_does_not_read_engine_metadata(self) -> None:
        usage = budget.AccountUsage((), 7_000_000_000, "test")
        with patch.object(budget, "fetch_latest_release_tag", return_value="v0.0.80"), \
             patch.object(budget, "measure_and_evaluate_budget", return_value=(usage, budget.evaluate_budget(usage))), \
             patch.object(budget, "read_s3_json_object") as read, patch.object(budget, "delete_s3_keys") as delete:
            recovery.prepare_capacity(bucket="example", endpoint_url="https://example.org", account_id="acct",
                                      tag="v0.0.81", upload_bytes=100, digest="", now=self.now, apply=True)
            read.assert_not_called()
            delete.assert_not_called()

    def test_publish_requires_explicit_apply_and_rechecks_account_limit(self) -> None:
        root = self.root
        (root / "assets").mkdir()
        for name in ("assets/SHA256SUMS", "assets/file", "install.sh", "install.ps1", "latest.json"):
            (root / name).write_bytes(b"fixture")
        argv = ["recovery", "--tag", "v0.0.81", "--out", str(root)]
        with patch.dict("os.environ", R2_ACCOUNT_ID="account", R2_BUCKET="example"), \
             patch.object(recovery, "prepare_capacity") as check, \
             patch.object(budget, "list_bucket_objects", return_value=[]), \
             patch.object(recovery.publisher, "publish_upload_plan", return_value=1) as publish:
            with patch.object(sys, "argv", argv):
                self.assertEqual(recovery.main(), 0)
            self.assertFalse(check.call_args.kwargs["apply"])
            publish.assert_not_called()
            with patch.object(sys, "argv", [*argv, "--apply"]):
                self.assertEqual(recovery.main(), 1)
            self.assertTrue(check.call_args.kwargs["apply"])
            self.assertEqual(check.call_args.kwargs["upload_bytes"], 35)
            self.assertTrue(publish.call_args.kwargs["enforce_account_budget"])
            self.assertEqual(publish.call_args.kwargs["keep_releases"], 0)

    def test_retry_retains_approved_identity_after_partial_delete(self) -> None:
        sha = "c" * 64
        key = f"engines/blobs/{sha}/next.zip"
        self.manifest["retired"].append(dict(self.old, r2_key=key, sha256=sha))
        self.files[0] = budget.S3Object(key, 100)
        data = "".join("{r2_key}\t{bytes}\t{sha256}\t{retired_at}\n".format(**r) for r in self.manifest["retired"])
        digest = hashlib.sha256(data.encode()).hexdigest()
        approved = self.plan(digest)
        self.assertEqual([o for o in approved if o.size], [self.files[0]])
        with self.assertRaises(ValueError):
            self.plan(self.digest)

    def test_partial_release_is_verified_and_only_missing_files_are_charged(self) -> None:
        payload = self.root / "archive"
        payload.write_bytes(b"published")
        key = "releases/v0.0.81/archive"
        existing = budget.S3Object(key, 9)
        spec = recovery.publisher.UploadSpec(payload, key, "binary", "immutable")
        marker = recovery.publisher.UploadSpec(payload, "latest.json", "json", "mutable")
        with patch.object(budget, "list_bucket_objects", return_value=[existing]), \
             patch.object(recovery, "remote_digest", return_value=hashlib.sha256(b"published").hexdigest()) as digest:
            args = ("example", "https://example.org", "v0.0.81", [spec, marker])
            self.assertEqual(recovery.pending_uploads(*args), [marker])
            digest.return_value = "0" * 64
            with self.assertRaises(ValueError):
                recovery.pending_uploads(*args)

    def test_peak_counts_temporary_copy_but_not_overwritten_bytes_twice(self) -> None:
        plan = []
        objects = []
        for name in ("install.sh", "install.ps1", "latest.json"):
            path = self.root / name
            path.write_bytes(b"a" * 20)
            plan.append(recovery.publisher.UploadSpec(path, name, "text", "mutable"))
            objects.append(budget.S3Object(name, 20))
        with patch.object(budget, "list_bucket_objects", return_value=objects):
            self.assertEqual(recovery.publisher.peak_upload_bytes(plan, "example", "https://example.org"), 20)
            objects.pop(0)
            self.assertEqual(recovery.publisher.peak_upload_bytes(plan, "example", "https://example.org"), 40)

    def test_retry_repairs_manifest_without_deleting_more_if_capacity_suffices(self) -> None:
        usage = budget.AccountUsage((), 7_000_000_000, "test")
        with patch.object(budget, "fetch_latest_release_tag", return_value="v0.0.80"), \
             patch.object(budget, "measure_and_evaluate_budget", return_value=(usage, budget.evaluate_budget(usage))), \
             patch.object(budget, "list_bucket_objects", return_value=self.files[1:]), \
             patch.object(budget, "read_s3_json_object", side_effect=[self.manifest, self.verified]*2), \
             patch.object(budget, "delete_s3_keys") as delete, patch.object(recovery.registry, "upload_file_with_retry") as upload:
            recovery.prepare_capacity(bucket="example", endpoint_url="https://example.org", account_id="acct",
                                      tag="v0.0.81", upload_bytes=100, digest=self.digest, now=self.now, apply=True)
            delete.assert_not_called()
            upload.assert_called_once()
