"""Exchange short-lived pairing data across independent runners without using Actions artifacts."""

from __future__ import annotations

import json
import os
import re
import subprocess
import time
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from subprocess import run as aws_run

from release_acceptance import HubEvidence, measure_hub
from release_files import ReleaseError
from release_identity import CandidateRef
from release_source import JsonData


class PairingRelay:
    def __init__(self, work: Path, account: str, bucket: str, access: str, secret: str, key: str) -> None:
        if (not re.fullmatch("[0-9a-f]{32}", account) or not re.fullmatch("[a-z0-9][a-z0-9-]{1,61}[a-z0-9]", bucket)
                or not all(v.strip() for v in (access, secret, key))):
            raise ReleaseError("Private acceptance relay is not configured")
        self.work = work
        self.bucket = bucket
        self.endpoint = f"https://{account}.r2.cloudflarestorage.com"
        self.env = {k: os.environ[k] for k in ("PATH", "HOME", "SYSTEMROOT", "TEMP", "TMP") if k in os.environ}
        self.credentials = dict(self.env, AWS_ACCESS_KEY_ID=access, AWS_SECRET_ACCESS_KEY=secret, AWS_MAX_ATTEMPTS="1",
                                AWS_DEFAULT_REGION="auto", AWS_REQUEST_CHECKSUM_CALCULATION="when_required",
                                AWS_RESPONSE_CHECKSUM_VALIDATION="when_required", AWS_EC2_METADATA_DISABLED="true")
        self.cipher_env = dict(self.env, RELEASE_PAIRING_KEY=key)

    @classmethod
    def from_environment(cls, work: Path) -> PairingRelay:
        return cls(work, *(os.environ.pop("RELEASE_PAIRING_" + key, "") for key in
                           ("ACCOUNT_ID", "BUCKET", "ACCESS_KEY_ID", "SECRET_ACCESS_KEY", "KEY")))

    def _cipher(self, op: str, name: str, data: bytes) -> bytes:
        cmd = ["node", str(Path(__file__).with_name("release_pairing.mjs")), op, name]
        result = subprocess.run(cmd, input=data, env=self.cipher_env, capture_output=True, timeout=10, check=False)
        if result.returncode:
            raise ReleaseError("Pairing message authentication or encryption failed")
        return result.stdout

    def _transfer(self, name: str, operation: str, data: bytes = b"") -> bytes | None:
        url = f"s3://{self.bucket}/rendezvous/{name}"
        command = {"send": ["cp", "-", url], "receive": ["cp", url, "-"], "remove": ["rm", url]}[operation]
        result = aws_run(["aws", "s3", *command, "--endpoint-url", self.endpoint, "--only-show-errors"],
                         input=data, cwd=self.work, env=self.credentials, capture_output=True, timeout=30, check=False)
        if result.returncode:
            if operation == "receive" and any(word in result.stderr for word in (b"404", b"NoSuchKey", b"Not Found")):
                return None
            raise ReleaseError(f"Private pairing relay {operation} failed")
        return result.stdout

    def send(self, name: str, data: dict[str, JsonData]) -> None:
        self._transfer(name, "send", self._cipher("send", name, json.dumps(data).encode()))

    def receive(self, name: str, timeout: float = 900) -> dict[str, JsonData]:
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            raw = self._transfer(name, "receive")
            if raw is not None:
                result = json.loads(self._cipher("receive", name, raw))
                if not isinstance(result, dict):
                    raise ReleaseError("Invalid pairing message")
                return result
            time.sleep(2)
        raise ReleaseError("Timed out waiting for the other device")

    def remove(self, name: str) -> None:
        self._transfer(name, "remove")

    def hub(self, candidate: CandidateRef, mode: str, target: str, name: str, port: int, body: str) -> HubEvidence:
        ready = self.work / "pairing.json"
        with ThreadPoolExecutor(max_workers=1) as worker:
            future = worker.submit(measure_hub, candidate, mode, target, ready, port=port, body=body)
            while not future.done():
                if ready.is_file() and not ready.is_symlink():
                    try:
                        record = json.loads(ready.read_bytes())
                    except json.JSONDecodeError:
                        time.sleep(0.1)
                        continue
                    ready.unlink()
                    try:
                        self.send(name, {key: record[key] for key in ("code", "tsnet_addrs", "ca_sha256") if key in record})
                        return future.result()
                    finally:
                        self.remove(name)
                time.sleep(0.2)
            future.result()
            raise ReleaseError("Hub ended before emitting pairing information")
