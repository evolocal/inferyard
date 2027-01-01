"""Read attempt-scoped Actions artifacts from the pinned repository and verify their contents."""

from __future__ import annotations

import hashlib
import json
import os
import stat
import tempfile
from datetime import UTC, datetime
from pathlib import Path
from zipfile import ZipFile

from release_authorization import ACTIONS, ACCEPTANCE_PATH, Repository, _timestamp, _trusted_run
from release_files import ReleaseError
from release_identity import CandidateRef, _require, verify_github_candidate
from release_promotion import _stage_originals
from release_receipt import VerificationRef
from release_source import REPOSITORY, REPOSITORY_ID, JsonData, ReleaseSource, full_sha, git, resolve_release_source


def positive_id(value: str) -> int:
    if not value.isascii() or not value.isdecimal() or int(value) <= 0 or str(int(value)) != value:
        raise ReleaseError("Expected a positive decimal GitHub ID")
    return int(value)


def trusted_checkout(repo: Repository, path: str, workflow_id: int) -> tuple[int, int, str]:
    run = positive_id(os.environ["GITHUB_RUN_ID"])
    attempt = positive_id(os.environ["GITHUB_RUN_ATTEMPT"])
    sha = full_sha(os.environ["GITHUB_WORKFLOW_SHA"])
    _require(os.environ, GITHUB_REPOSITORY=REPOSITORY, GITHUB_REPOSITORY_ID=str(REPOSITORY_ID),
             GITHUB_EVENT_NAME="workflow_dispatch", GITHUB_REF="refs/heads/main", GITHUB_REF_PROTECTED="true",
             GITHUB_WORKFLOW_REF=f"{REPOSITORY}/{path}@refs/heads/main", GITHUB_SHA=sha)
    if git(repo.root, "rev-parse", "HEAD") != sha:
        raise ReleaseError("Control checkout mismatch")
    _require(_trusted_run(repo, run, attempt, workflow_id, path, sha), status="in_progress")
    return run, attempt, sha


def artifact_ref(repo: Repository, artifact_id: int) -> VerificationRef:
    artifact = repo.get(f"{ACTIONS}/artifacts/{artifact_id}")
    _require(artifact, id=artifact_id, expired=False)
    record = artifact.get("workflow_run")
    _require(record, repository_id=REPOSITORY_ID, head_repository_id=REPOSITORY_ID)
    run_id = record["id"]
    if type(run_id) is not int or run_id <= 0:
        raise ReleaseError("Missing artifact run")
    run = repo.get(f"{ACTIONS}/runs/{run_id}")
    _require(run, id=run_id)
    return VerificationRef(run_id, run["run_attempt"], artifact_id, artifact["digest"])


def document(repo: Repository, ref: VerificationRef, commit: str, name: str, member: str) -> dict[str, JsonData]:
    metadata = repo.get(f"{ACTIONS}/artifacts/{ref.artifact_id}")
    _require(metadata, id=ref.artifact_id, expired=False, name=name, digest=ref.artifact_digest)
    _require(metadata.get("workflow_run"), id=ref.run_id, head_sha=commit, repository_id=REPOSITORY_ID,
             head_repository_id=REPOSITORY_ID)
    if _timestamp(metadata.get("expires_at")) <= datetime.now(UTC):
        raise ReleaseError("Expired evidence artifact")
    with tempfile.TemporaryDirectory() as tmp:
        archive = Path(tmp) / "result.zip"
        repo.download(ref.artifact_id, archive)
        with archive.open("rb") as stream:
            if "sha256:" + hashlib.file_digest(stream, "sha256").hexdigest() != ref.artifact_digest:
                raise ReleaseError("Actions artifact digest mismatch")
            stream.seek(0)
            with ZipFile(stream) as bundle:
                if bundle.namelist() != [member]:
                    raise ReleaseError("Unexpected artifact entries")
                entry = bundle.getinfo(member)
                if (entry.orig_filename != member or entry.file_size > 1024 * 1024 or entry.external_attr & 0x10
                        or stat.S_IFMT(entry.external_attr >> 16) not in (0, stat.S_IFREG)):
                    raise ReleaseError("Invalid artifact entry")
                data = json.loads(bundle.read(entry))
                if not isinstance(data, dict):
                    raise ReleaseError("Expected a JSON object")
                return data


def product(repo: Repository, candidate: CandidateRef) -> ReleaseSource:
    claimed = candidate.build.source
    source = resolve_release_source(repo.root, claimed.version, str(claimed.version_pr),
                                    fix_pr=str(claimed.fix_pr) if claimed.fix_pr else None,
                                    source_commit=claimed.source_commit)
    if claimed != source or repo.published_commit(source.version) is not None:
        raise ReleaseError("Mismatched source or already published release")
    return source


def fetch_candidate(repo: Repository, work: Path) -> CandidateRef:
    trusted_checkout(repo, ACCEPTANCE_PATH, positive_id(os.environ["ACCEPTANCE_WORKFLOW_ID"]))
    ref = artifact_ref(repo, positive_id(os.environ["CANDIDATE_REFERENCE_ID"]))
    run = repo.get(f"{ACTIONS}/runs/{ref.run_id}")
    candidate = CandidateRef.from_dict(document(repo, ref, full_sha(run["head_sha"]),
                                                f"candidate-ref-{ref.run_attempt}", "candidate-ref.json"))
    _require(run, id=candidate.build.run_id, run_attempt=candidate.build.run_attempt, head_sha=candidate.build.workflow_commit)
    source = product(repo, candidate)
    archive = work / "candidate.zip"
    repo.download(candidate.artifact_id, archive)
    verify_github_candidate(repo.root, candidate, source=source, archive=archive)
    _, files = _stage_originals(archive, candidate, work / "assets")
    for path in files:
        if path.name.startswith(("inferyard-v", "inferyardd-v")):
            path.chmod(0o700)
    archive.unlink()
    return candidate
