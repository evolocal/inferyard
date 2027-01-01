"""Consume a GitHub dispatch once across all release runners using an empty R2 object."""

from __future__ import annotations

import hashlib
import json
import re
import secrets
import subprocess
from collections.abc import Mapping
from pathlib import Path
from subprocess import run as aws_run

from release_files import ReleaseError
from release_source import REPOSITORY_ID, JsonData


_CONFLICT = re.compile(
    r"An error occurred \((?:PreconditionFailed|412|ObjectLockedByBucketPolicy)\) "
    r"when calling the PutObject operation: [^\r\n]+"
)


def _request(root: Path, command: list[str], env: dict[str, str]) -> dict[str, JsonData] | None:
    try:
        result = aws_run(command, cwd=root, env=env, check=False, capture_output=True, text=True, timeout=45)
    except (OSError, subprocess.SubprocessError):
        raise ReleaseError("Unknown authorization outcome. Check publication state before a new dispatch") from None
    if result.returncode != 0:
        if (command[2] == "put-object" and result.returncode == 254 and not result.stdout.strip()
                and _CONFLICT.fullmatch(result.stderr.strip())):
            return None
        raise ReleaseError("Cannot confirm R2 authorization. Check publication state before a new dispatch")
    try:
        response = json.loads(result.stdout)
    except json.JSONDecodeError:
        raise ReleaseError("Invalid R2 authorization receipt") from None
    if result.stderr.strip() or not isinstance(response, dict) or not isinstance(response.get("ETag"), str) or not response["ETag"].strip():
        raise ReleaseError("Missing or ambiguous R2 authorization receipt")
    return response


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


def _read_claim(root: Path, args: list[str], env: dict[str, str], proof: str) -> tuple[str, str]:
    data = _request(root, ["aws", "s3api", "head-object", *args], env)
    if data is None or type(data.get("ContentLength")) is not int or data["ContentLength"] != 0:
        raise ReleaseError("Unexpected authorization object length")
    metadata = data.get("Metadata")
    if (not isinstance(metadata, dict) or set(metadata) != {"binding", "write-id"} or metadata["binding"] != proof
            or not isinstance(metadata["write-id"], str) or not re.fullmatch("[0-9a-f]{32}", metadata["write-id"])):
        raise ReleaseError("Invalid private authorization metadata")
    return metadata["write-id"], data["ETag"]


def claim_dispatch(root: Path, run_id: int, environment: Mapping[str, str], proof: str) -> None:
    args, env = _store(run_id, environment)
    write_id = secrets.token_hex(16)
    command = ["aws", "s3api", "put-object", *args, "--if-none-match", "*", "--content-length", "0",
               "--metadata", f"binding={proof},write-id={write_id}", "--cache-control", "no-store"]
    created = _request(root, command, env)
    if created is None:
        raise ReleaseError("Authorization already consumed")
    if _request(root, command, env) is not None:
        raise ReleaseError("R2 did not enforce conditional creation")
    if _read_claim(root, args, env, proof) != (write_id, created["ETag"]):
        raise ReleaseError("Authorization object does not match this write")


def verify_claim(root: Path, run_id: int, environment: Mapping[str, str], proof: str) -> None:
    args, env = _store(run_id, environment)
    _read_claim(root, args, env, proof)
