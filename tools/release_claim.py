"""Consume a GitHub dispatch once across all release runners using an empty R2 object."""

from __future__ import annotations

import hashlib
import json
import re
import subprocess
from collections.abc import Mapping
from pathlib import Path
from subprocess import run as aws_run

from release_files import ReleaseError
from release_source import REPOSITORY_ID


def _put(root: Path, command: list[str], env: dict[str, str]) -> bool:
    try:
        result = aws_run(command, cwd=root, env=env, check=False, capture_output=True, text=True, timeout=45)
    except (OSError, subprocess.SubprocessError):
        raise ReleaseError("Unknown authorization outcome. Check publication state before a new dispatch") from None
    if result.returncode != 0:
        if "(PreconditionFailed)" in result.stderr or "(412)" in result.stderr:
            return False
        raise ReleaseError("Cannot confirm conditional R2 write. Check publication state before a new dispatch")
    response = json.loads(result.stdout)
    if not isinstance(response, dict) or not isinstance(response.get("ETag"), str) or not response["ETag"].strip():
        raise ReleaseError("Missing R2 write receipt")
    return True


def _store(run_id: int, environment: Mapping[str, str]) -> tuple[list[str], dict[str, str]]:
    account = environment.get("R2_ACCOUNT_ID", "")
    bucket = environment.get("RELEASE_CLAIMS_BUCKET", "")
    public = environment.get("R2_BUCKET", "").strip()
    if (not re.fullmatch("[0-9a-f]{32}", account) or not re.fullmatch("[a-z0-9][a-z0-9-]{1,61}[a-z0-9]", bucket)
            or not public or public == bucket):
        raise ReleaseError("Missing or invalid private R2 authorization store")
    credentials = ("AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY")
    if any(not environment.get(name, "").strip() for name in credentials):
        raise ReleaseError("Missing R2 authorization credentials")
    env = {key: environment[key] for key in (*credentials, "PATH", "HOME", "SYSTEMROOT") if key in environment}
    env.update(AWS_DEFAULT_REGION="auto", AWS_MAX_ATTEMPTS="1", AWS_EC2_METADATA_DISABLED="true",
               AWS_REQUEST_CHECKSUM_CALCULATION="when_required", AWS_RESPONSE_CHECKSUM_VALIDATION="when_required")
    key = hashlib.sha256(f"release-authorization:{REPOSITORY_ID}:{run_id}".encode()).hexdigest()
    return ["--endpoint-url", f"https://{account}.r2.cloudflarestorage.com", "--bucket", bucket,
            "--key", f"release-claims/{key}", "--output", "json", "--no-cli-pager"], env


def binding(title: str, checksums: str) -> str:
    return hashlib.sha256(f"{title}\n{checksums}".encode()).hexdigest()


def claim_dispatch(root: Path, run_id: int, environment: Mapping[str, str], proof: str) -> None:
    args, env = _store(run_id, environment)
    command = ["aws", "s3api", "put-object", *args, "--if-none-match", "*", "--content-length", "0",
               "--metadata", f"binding={proof}", "--cache-control", "no-store"]
    if not _put(root, command, env):
        raise ReleaseError("Authorization already consumed")
    if _put(root, command, env):
        raise ReleaseError("R2 did not enforce conditional creation")


def verify_claim(root: Path, run_id: int, environment: Mapping[str, str], proof: str) -> None:
    args, env = _store(run_id, environment)
    command = ["aws", "s3api", "head-object", *args]
    response = aws_run(command, cwd=root, env=env, check=True, capture_output=True, text=True, timeout=45)
    data = json.loads(response.stdout)
    if data.get("Metadata") != {"binding": proof} or data.get("ContentLength") != 0:
        raise ReleaseError("Published release lacks its private authorization binding")
