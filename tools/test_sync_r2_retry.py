"""Unit tests for transient R2 multipart upload retry in tools/sync_r2_engines.py."""

from __future__ import annotations

import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import sync_r2_engines as sync_mod


class SyncR2UploadRetryTests(unittest.TestCase):
    def test_upload_retries_transient_invalid_part_and_succeeds(self) -> None:
        calls: list[list[str]] = []
        sleeps: list[float] = []

        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            calls.append(cmd)
            if len(calls) < 3:
                return subprocess.CompletedProcess(
                    cmd, 1, "",
                    "An error occurred (InvalidPart) when calling the CompleteMultipartUpload operation",
                )
            return subprocess.CompletedProcess(cmd, 0, "", "")

        with tempfile.TemporaryDirectory() as tmp:
            blob = Path(tmp) / "engine.tar.gz"
            blob.write_bytes(b"payload")
            sync_mod._upload_file(
                blob, bucket="evolocal-updates", key="engines/blobs/a/engine.tar.gz",
                endpoint_url="https://acct.r2.cloudflarestorage.com",
                content_type="application/gzip", cache_control="public, max-age=31536000, immutable",
                runner=fake_runner, sleep_fn=sleeps.append,
            )
        self.assertEqual(len(calls), 3)
        self.assertEqual(sleeps, [2.0, 4.0])

    def test_upload_does_not_retry_non_transient_access_denied(self) -> None:
        calls = 0

        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            nonlocal calls
            calls += 1
            return subprocess.CompletedProcess(cmd, 1, "", "An error occurred (AccessDenied)")

        with tempfile.TemporaryDirectory() as tmp:
            blob = Path(tmp) / "engine.tar.gz"
            blob.write_bytes(b"payload")
            with self.assertRaisesRegex(sync_mod.EngineSyncError, "AccessDenied"):
                sync_mod._upload_file(
                    blob, bucket="evolocal-updates", key="engines/blobs/a/engine.tar.gz",
                    endpoint_url="https://acct.r2.cloudflarestorage.com",
                    content_type="application/gzip", cache_control="public, max-age=31536000, immutable",
                    runner=fake_runner, sleep_fn=lambda _: None,
                )
        self.assertEqual(calls, 1)


if __name__ == "__main__":
    unittest.main()
