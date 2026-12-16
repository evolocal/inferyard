"""Unit tests for tools/ensure_r2_cors.py."""

from __future__ import annotations

import json
import subprocess
import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from ensure_r2_cors import ensure_r2_cors, merge_public_read_cors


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

        rc = ensure_r2_cors("demo-bucket", "https://acct.r2.cloudflarestorage.com", runner=fake_runner)
        self.assertEqual(rc, 0)


if __name__ == "__main__":
    unittest.main()
