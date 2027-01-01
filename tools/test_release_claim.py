"""Offline tests of the AWS CLI boundary for create-only R2 claims."""

from __future__ import annotations

import json
import subprocess
import sys
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import release_claim as claim
from release_files import ReleaseError


class ClaimTests(unittest.TestCase):
    def setUp(self) -> None:
        self.environment = {"R2_ACCOUNT_ID": "a" * 32, "R2_BUCKET": "downloads", "RELEASE_CLAIMS_BUCKET": "claims",
                            "AWS_ACCESS_KEY_ID": "fixture", "AWS_SECRET_ACCESS_KEY": "fixture"}
        self.proof = "b" * 64
        self.operations: list[str] = []
        self.conflict = "ObjectLockedByBucketPolicy"
        self.metadata: dict[str, str] = {}
        self.head: dict[str, str | int | bool | dict[str, str]] = {"ETag": '"original"', "ContentLength": 0}
        self.fail_at = 0
        self.enterContext(patch.object(claim, "aws_run", side_effect=self.aws))

    def aws(self, cmd: list[str], **options: Path | int | bool | dict[str, str]) -> subprocess.CompletedProcess[str]:
        self.operations.append(cmd[2])
        self.assertEqual(cmd[cmd.index("--bucket") + 1], "claims")
        self.assertEqual(options["env"]["AWS_MAX_ATTEMPTS"], "1")
        if len(self.operations) == self.fail_at:
            raise subprocess.TimeoutExpired(cmd, 45)
        if cmd[2] == "head-object":
            return subprocess.CompletedProcess(cmd, 0, json.dumps({"Metadata": self.metadata, **self.head}), "")
        self.assertEqual(cmd[2], "put-object")
        if not self.metadata:
            self.metadata = dict(field.split("=", 1) for field in cmd[cmd.index("--metadata") + 1].split(","))
            return subprocess.CompletedProcess(cmd, 0, '{"ETag":"\\"original\\""}', "")
        message = f"An error occurred ({self.conflict}) when calling the PutObject operation: rejected"
        return subprocess.CompletedProcess(cmd, 254, "", message)

    def consume(self) -> None:
        claim.claim_dispatch(Path.cwd(), 30, self.environment, self.proof)

    def test_successful_create_then_bucket_lock_requires_owner_readback(self) -> None:
        self.consume()
        self.assertEqual(self.operations, ["put-object", "put-object", "head-object"])
        self.assertEqual(self.metadata["binding"], self.proof)
        self.assertRegex(self.metadata["write-id"], "^[0-9a-f]{32}$")

    def test_precondition_failure_requires_the_same_readback(self) -> None:
        self.conflict = "PreconditionFailed"
        self.consume()
        self.assertEqual(self.operations[-1], "head-object")

    def test_conflicts_on_initial_create_never_authorize(self) -> None:
        for code in ("ObjectLockedByBucketPolicy", "PreconditionFailed", "409", "ConditionalRequestConflict"):
            self.operations.clear()
            self.conflict = code
            self.metadata = {"binding": self.proof, "write-id": "2" * 32}
            with self.subTest(code=code), self.assertRaises(ReleaseError):
                self.consume()
            self.assertEqual(self.operations, ["put-object"])

    def test_only_exact_service_errors_from_the_second_put_are_eligible(self) -> None:
        for code in ("409", "Conflict", "ConditionalRequestConflict", "AccessDenied", "ObjectLockedByBucketPolicyExtra"):
            self.metadata.clear()
            self.operations.clear()
            self.conflict = code
            with self.subTest(code=code), self.assertRaises(ReleaseError):
                self.consume()
            self.assertEqual(self.operations, ["put-object", "put-object"])
        proper = "An error occurred (ObjectLockedByBucketPolicy) when calling the PutObject operation: locked"
        for status, error in (
            (254, "previous request (412)"), (254, "warning (PreconditionFailed)"),
            (254, proper.replace("PutObject", "HeadObject")), (254, proper + "\nrequest timed out"),
            (254, "An error occurred (409) when calling the PutObject operation: (ObjectLockedByBucketPolicy)"),
            (254, "An error occurred (AccessDenied) when calling the PutObject operation: (PreconditionFailed)"),
            (1, proper), (-9, proper),
        ):
            responses = [subprocess.CompletedProcess([], 0, '{"ETag":"first"}', ""),
                         subprocess.CompletedProcess([], status, "", error)]
            with self.subTest(error=error, status=status), patch.object(claim, "aws_run", side_effect=responses), self.assertRaises(ReleaseError):
                self.consume()

    def test_both_conflicts_require_exact_metadata_owner_length_and_etag(self) -> None:
        expected = {"binding": self.proof, "write-id": "1" * 32}
        for code in ("ObjectLockedByBucketPolicy", "PreconditionFailed", "412"):
            self.conflict = code
            for change in (
                {"Metadata": {**expected, "write-id": "2" * 32}}, {"Metadata": {**expected, "binding": "0" * 64}},
                {"Metadata": {"binding": self.proof}}, {"Metadata": {**expected, "other": "extra"}},
                {"ContentLength": 1}, {"ContentLength": False}, {"ContentLength": "0"}, {"ContentLength": None},
                {"ETag": '"other"'}, {"ETag": ""},
            ):
                self.metadata.clear()
                self.operations.clear()
                with (self.subTest(code=code, change=change), patch.dict(self.head, change),
                      patch.object(claim.secrets, "token_hex", return_value="1" * 32), self.assertRaises(ReleaseError)):
                    self.consume()
                self.assertEqual(self.operations, ["put-object", "put-object", "head-object"])

    def test_ambiguous_response_at_each_boundary_stops_without_retry(self) -> None:
        for self.fail_at in (1, 2, 3):
            self.metadata.clear()
            self.operations.clear()
            with self.subTest(stage=self.fail_at), self.assertRaisesRegex(ReleaseError, "Unknown authorization outcome"):
                self.consume()
            self.assertEqual(len(self.operations), self.fail_at)
        for raw in ("", "{}", '{"ETag":false}', "broken JSON"):
            with (self.subTest(raw=raw), patch.object(claim, "aws_run", return_value=subprocess.CompletedProcess([], 0, raw, "")) as send,
                  self.assertRaises(ReleaseError)):
                self.consume()
            self.assertEqual(send.call_count, 1)

    def test_failed_head_does_not_grant_publication_and_recovery_is_read_only(self) -> None:
        denied = subprocess.CompletedProcess([], 254, "", "An error occurred (403) when calling the HeadObject operation: Forbidden")
        with patch.object(claim, "aws_run", side_effect=[
            subprocess.CompletedProcess([], 0, '{"ETag":"first"}', ""),
            subprocess.CompletedProcess([], 254, "", "An error occurred (PreconditionFailed) when calling the PutObject operation: rejected"),
            denied,
        ]), self.assertRaises(ReleaseError):
            self.consume()
        self.consume()
        self.operations.clear()
        read_only = dict(self.environment, AWS_ACCESS_KEY_ID="reader")
        claim.verify_claim(Path.cwd(), 30, read_only, self.proof)
        with self.assertRaises(ReleaseError):
            claim.verify_claim(Path.cwd(), 30, read_only, "a" * 64)
        self.assertEqual(self.operations, ["head-object", "head-object"])
