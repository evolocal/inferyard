import hashlib
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))

import r2_account_budget as budget
import release_backfill as recovery


class ReleaseBackfillTests(unittest.TestCase):
    def setUp(self) -> None:
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)

    def test_publish_requires_explicit_apply_and_rechecks_account_limit(self) -> None:
        root = self.root
        (root / "assets").mkdir()
        for name in ("assets/SHA256SUMS", "assets/file", "install.sh", "install.ps1", "latest.json"):
            (root / name).write_bytes(b"fixture")
        argv = ["recovery", "--tag", "v0.0.81", "--out", str(root)]
        with patch.dict("os.environ", R2_ACCOUNT_ID="account", R2_BUCKET="example"), \
             patch.object(budget, "fetch_latest_release_tag", return_value="v0.0.80") as latest, \
             patch.object(budget, "list_bucket_objects", return_value=[]), \
             patch.object(recovery.publisher, "publish_upload_plan", return_value=0) as publish:
            with patch.object(sys, "argv", argv):
                self.assertEqual(recovery.main(), 0)
            self.assertTrue(publish.call_args.kwargs["dry_run"])
            publish.reset_mock()
            with patch.object(sys, "argv", [*argv, "--apply"]):
                for tag in (None, "bad", "v0.0.81", "v0.0.82"):
                    latest.return_value = tag
                    with self.assertRaises(ValueError):
                        recovery.main()
            publish.assert_not_called()
            latest.return_value = "v0.0.80"
            publish.return_value = 1
            with patch.object(sys, "argv", [*argv, "--apply"]):
                self.assertEqual(recovery.main(), 1)
            self.assertFalse(publish.call_args.kwargs["dry_run"])
            self.assertTrue(publish.call_args.kwargs["resume"])
            self.assertTrue(publish.call_args.kwargs["enforce_account_budget"])
            self.assertEqual(publish.call_args.kwargs["keep_releases"], 0)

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
