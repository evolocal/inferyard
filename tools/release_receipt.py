"""Encode the measured acceptance set and check a digest-bound Actions result archive."""

from __future__ import annotations

import hashlib
import json
import re
import stat
from collections.abc import Sequence
from dataclasses import asdict, dataclass
from pathlib import Path
from zipfile import BadZipFile, ZipFile

from release_acceptance import HubEvidence, PeerEvidence, check_coverage
from release_acceptance_assets import PackageEvidence
from release_acceptance_platform import PlatformEvidence
from release_files import ReleaseError
from release_identity import CandidateRef
from release_source import JsonData, full_sha

RESULT = "acceptance.json"


@dataclass(frozen=True)
class VerificationRef:
    run_id: int
    run_attempt: int
    artifact_id: int
    artifact_digest: str

    def __post_init__(self) -> None:
        if any(type(v) is not int or v < 1 for v in (self.run_id, self.run_attempt, self.artifact_id)):
            raise ReleaseError("Invalid acceptance run, attempt or artifact ID")
        if not isinstance(self.artifact_digest, str) or not re.fullmatch(r"sha256:[0-9a-f]{64}", self.artifact_digest):
            raise ReleaseError("Invalid acceptance artifact digest")


def canonical(data: JsonData) -> bytes:
    return (json.dumps(data, sort_keys=True, separators=(",", ":"), allow_nan=False) + "\n").encode()


def acceptance_receipt(candidate: CandidateRef, checksums: bytes, team: str, *, run_id: int, run_attempt: int,
                       harness_commit: str, platforms: Sequence[PlatformEvidence], hubs: Sequence[HubEvidence],
                       peers: Sequence[PeerEvidence]) -> bytes:
    check_coverage(candidate, checksums, team, platforms, hubs, peers)
    return canonical({
        "kind": "inferyard-release-acceptance.v1", "run_id": run_id, "run_attempt": run_attempt,
        "harness_commit": full_sha(harness_commit), "candidate": asdict(candidate),
        "platforms": [asdict(item) for item in platforms], "hubs": [asdict(item) for item in hubs],
        "peers": [asdict(item) for item in peers],
    })


def _records(data: dict[str, JsonData], key: str, candidate: CandidateRef) -> list[dict[str, JsonData]]:
    items = data[key]
    if not isinstance(items, list):
        raise ReleaseError(f"Invalid {key} result list")
    records: list[dict[str, JsonData]] = []
    for item in items:
        if not isinstance(item, dict):
            raise ReleaseError(f"Invalid {key} measurement")
        ref = item.pop("candidate")
        if not isinstance(ref, dict) or CandidateRef.from_dict(ref) != candidate:
            raise ReleaseError(f"Mixed candidate in {key} results")
        records.append(item)
    return records


def _platform(candidate: CandidateRef, item: dict[str, JsonData]) -> PlatformEvidence:
    package = item["package"]
    if not isinstance(package, dict):
        raise ReleaseError("Missing measured package")
    package["standalone"] = tuple(tuple(pair) for pair in package["standalone"])
    return PlatformEvidence(candidate, PackageEvidence(**package), tuple(tuple(pair) for pair in item["commands"]),
                            tuple(tuple(pair) for pair in item["reports"]))


def verify_receipt(archive: Path, ref: VerificationRef, candidate: CandidateRef, checksums: bytes,
                   team: str, harness_commit: str) -> None:
    try:
        with archive.open("rb") as stream:
            if "sha256:" + hashlib.file_digest(stream, "sha256").hexdigest() != ref.artifact_digest:
                raise ReleaseError("Downloaded acceptance digest mismatch")
            stream.seek(0)
            with ZipFile(stream) as bundle:
                if bundle.namelist() != [RESULT]:
                    raise ReleaseError("Expected one acceptance receipt")
                entry = bundle.getinfo(RESULT)
                if (entry.orig_filename != RESULT or stat.S_IFMT(entry.external_attr >> 16) not in (0, stat.S_IFREG)
                        or entry.external_attr & 0x10 or not 0 < entry.file_size <= 1024 * 1024):
                    raise ReleaseError("Invalid acceptance file")
                raw = bundle.read(entry)
        doc = json.loads(raw)
        if not isinstance(doc, dict) or CandidateRef.from_dict(doc["candidate"]) != candidate:
            raise ReleaseError("Acceptance candidate mismatch")
        expected = acceptance_receipt(
            candidate, checksums, team, run_id=ref.run_id, run_attempt=ref.run_attempt, harness_commit=harness_commit,
            platforms=[_platform(candidate, item) for item in _records(doc, "platforms", candidate)],
            hubs=[HubEvidence(candidate, **item) for item in _records(doc, "hubs", candidate)],
            peers=[PeerEvidence(candidate, **item) for item in _records(doc, "peers", candidate)],
        )
        if expected != raw:
            raise ReleaseError("Acceptance receipt does not match the trusted run or canonical measurements")
    except ReleaseError:
        raise
    except (BadZipFile, OSError, RuntimeError, KeyError, TypeError, ValueError, AttributeError) as exc:
        raise ReleaseError("Invalid or incomplete acceptance measurements") from exc
