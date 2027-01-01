"""Verify Actions provenance and consume one explicit dispatch for an immutable release request."""

from __future__ import annotations

import hashlib
from os import environ
import re
import subprocess
from dataclasses import asdict, dataclass
from datetime import UTC, datetime
from pathlib import Path
from typing import Protocol

import release_source
from release_claim import binding, claim_dispatch
from release_files import ReleaseError
from release_identity import CandidateRef, GitHubMetadata, TARGETS, _require
from release_receipt import VerificationRef, canonical
from release_source import REPOSITORY, REPOSITORY_ID, JsonData, full_sha

ACTIONS = f"repos/{REPOSITORY}/actions"
ACCEPTANCE_PATH = ".github/workflows/release-acceptance.yml"
PROMOTION_PATH = ".github/workflows/promote-release.yml"
SEAL = "Seal acceptance"
OUTCOME = "Verify acceptance outcome"
OUTCOME_STEP = "Require trusted dispatch and complete acceptance"
UPLOAD = "Upload acceptance"


class Repository(Protocol):
    root: Path
    def get(self, endpoint: str) -> GitHubMetadata: ...
    def download(self, artifact_id: int, destination: Path) -> None: ...
    def published_commit(self, version: str) -> str | None: ...


@dataclass(frozen=True)
class GitHubRepository:
    root: Path

    def get(self, endpoint: str) -> GitHubMetadata:
        response = release_source._github(self.root, endpoint)
        if not isinstance(response, dict):
            raise ReleaseError("Invalid Actions API response")
        return response

    def download(self, artifact_id: int, destination: Path) -> None:
        with destination.open("xb") as stream:
            subprocess.run(["gh", "api", "--hostname", "github.com", f"{ACTIONS}/artifacts/{artifact_id}/zip"],
                           cwd=self.root, check=True, timeout=600, stdout=stream)

    def published_commit(self, version: str) -> str | None:
        release_source.check_origin(self.root)
        return release_source.published_commit(self.root, version)


@dataclass(frozen=True)
class PromotionPolicy:
    acceptance_workflow_id: int
    acceptance_commit: str
    promotion_workflow_id: int
    promotion_commit: str
    approver_ids: frozenset[int]
    apple_team: str

    def __post_init__(self) -> None:
        full_sha(self.acceptance_commit)
        full_sha(self.promotion_commit)
        if not self.approver_ids or self.acceptance_workflow_id == self.promotion_workflow_id:
            raise ReleaseError("Missing approvers or distinct trusted workflows")
        for value in (self.acceptance_workflow_id, self.promotion_workflow_id, *self.approver_ids):
            if type(value) is not int or value < 1:
                raise ReleaseError("Invalid trusted GitHub identity")
        if not re.fullmatch("[A-Z0-9]{10}", self.apple_team):
            raise ReleaseError("Missing trusted signing team")


def dispatch_title(candidate: CandidateRef, verification: VerificationRef) -> str:
    source = candidate.build.source
    intent = canonical({"action": "promote", "tag": source.tag, "candidate": asdict(candidate),
                        "acceptance": asdict(verification)})
    return f"Promote {source.tag} {source.source_commit} {hashlib.sha256(intent).hexdigest()}"


def attempt_jobs(repo: Repository, run_id: int, attempt: int) -> list[GitHubMetadata]:
    page = repo.get(f"{ACTIONS}/runs/{run_id}/attempts/{attempt}/jobs?per_page=100")
    jobs = page.get("jobs")
    if not isinstance(jobs, list) or not jobs or not all(isinstance(job, dict) for job in jobs):
        raise ReleaseError("Missing Actions jobs for attempt")
    _require(page, total_count=len(jobs))
    return jobs


def _timestamp(value: JsonData) -> datetime:
    if not isinstance(value, str):
        raise ReleaseError("Missing Actions timestamp")
    try:
        stamp = datetime.fromisoformat(value)
    except ValueError as exc:
        raise ReleaseError("Invalid Actions timestamp") from exc
    if stamp.tzinfo is None:
        raise ReleaseError("Actions timestamp without timezone")
    return stamp


def _trusted_run(repo: Repository, run_id: int, attempt: int, workflow: int, path: str, commit: str) -> GitHubMetadata:
    run = repo.get(f"{ACTIONS}/runs/{run_id}")
    _require(run, id=run_id, run_attempt=attempt, workflow_id=workflow, path=path, event="workflow_dispatch",
             head_branch="main", head_sha=commit)
    for key in ("repository", "head_repository"):
        _require(run.get(key), id=REPOSITORY_ID, full_name=REPOSITORY)
    return run


def _step(job: GitHubMetadata, name: str) -> GitHubMetadata:
    steps = job.get("steps")
    if not isinstance(steps, list):
        raise ReleaseError("Missing acceptance job steps")
    matches = [step for step in steps if isinstance(step, dict) and step.get("name") == name]
    if len(matches) != 1:
        raise ReleaseError(f"Missing or duplicate acceptance step {name}")
    _require(matches[0], status="completed", conclusion="success")
    return matches[0]


def verify_producer(repo: Repository, policy: PromotionPolicy, ref: VerificationRef) -> datetime:
    run = _trusted_run(repo, ref.run_id, ref.run_attempt, policy.acceptance_workflow_id,
                       ACCEPTANCE_PATH, policy.acceptance_commit)
    _require(run, status="completed", conclusion="success")
    jobs = attempt_jobs(repo, ref.run_id, ref.run_attempt)
    names = {*(f"Accept ({target})" for target in TARGETS), SEAL, OUTCOME}
    if len(jobs) != len(names) or {job.get("name") for job in jobs} != names:
        raise ReleaseError("Missing, duplicate or unexpected acceptance jobs")
    for job in jobs:
        _require(job, run_id=ref.run_id, run_attempt=ref.run_attempt, head_sha=policy.acceptance_commit,
                 status="completed", conclusion="success")
        if job["name"] == OUTCOME:
            _step(job, OUTCOME_STEP)
        elif job["name"] != SEAL:
            _step(job, "Verify candidate and source")
            _step(job, "Upload measurements")
            _step(job, "Remove isolated acceptance files")
            _step(job, "Measure package")
            _step(job, "Measure connections")
    seal = next(job for job in jobs if job["name"] == SEAL)
    _step(seal, "Check coverage")
    upload = _step(seal, UPLOAD)
    artifact = repo.get(f"{ACTIONS}/artifacts/{ref.artifact_id}")
    _require(artifact, id=ref.artifact_id, name=f"release-acceptance-{ref.run_attempt}", expired=False,
             digest=ref.artifact_digest)
    _require(artifact.get("workflow_run"), id=ref.run_id, head_sha=policy.acceptance_commit,
             repository_id=REPOSITORY_ID, head_repository_id=REPOSITORY_ID)
    created = _timestamp(artifact.get("created_at"))
    finished = _timestamp(seal.get("completed_at"))
    if not (_timestamp(upload.get("started_at")) <= created <= _timestamp(upload.get("completed_at"))
            <= finished <= datetime.now(UTC) < _timestamp(artifact.get("expires_at"))):
        raise ReleaseError("Expired acceptance or artifact outside the verified upload step")
    return finished


def consume_dispatch(repo: Repository, policy: PromotionPolicy, run_id: int, candidate: CandidateRef,
                     verification: VerificationRef, accepted_at: datetime) -> None:
    if type(run_id) is not int or run_id < 1:
        raise ReleaseError("Missing promotion run ID")
    run = _trusted_run(repo, run_id, 1, policy.promotion_workflow_id, PROMOTION_PATH, policy.promotion_commit)
    title = dispatch_title(candidate, verification)
    _require(run, status="in_progress", display_title=title)
    if "conclusion" not in run or run["conclusion"] is not None:
        raise ReleaseError("Promotion is no longer active")
    actor = run.get("actor")
    if not isinstance(actor, dict) or type(actor.get("id")) is not int or actor["id"] not in policy.approver_ids:
        raise ReleaseError("Dispatch actor is not an authorized approver")
    _require(actor, type="User")
    _require(run.get("triggering_actor"), id=actor["id"], type="User")
    if not accepted_at <= _timestamp(run.get("created_at")) <= datetime.now(UTC):
        raise ReleaseError("Authorization must follow acceptance")
    if not environ.get("GH_TOKEN", "").strip():
        raise ReleaseError("Missing GitHub promotion credential")
    _require(environ, GITHUB_REPOSITORY=REPOSITORY, GITHUB_REPOSITORY_ID=str(REPOSITORY_ID),
             GITHUB_EVENT_NAME="workflow_dispatch", GITHUB_REF="refs/heads/main", GITHUB_REF_PROTECTED="true",
             GITHUB_WORKFLOW_REF=f"{REPOSITORY}/{PROMOTION_PATH}@refs/heads/main", GITHUB_RUN_ID=str(run_id),
             GITHUB_RUN_ATTEMPT="1", GITHUB_SHA=policy.promotion_commit, GITHUB_WORKFLOW_SHA=policy.promotion_commit,
             GITHUB_ACTOR_ID=str(actor["id"]))
    jobs = attempt_jobs(repo, run_id, 1)
    publishing = [job for job in jobs if job.get("name") == "Promote accepted assets"]
    if len(publishing) != 1:
        raise ReleaseError("Missing or duplicate promotion job")
    _require(publishing[0], run_id=run_id, run_attempt=1, head_sha=policy.promotion_commit, status="in_progress")
    _step(publishing[0], "Preflight accepted release")
    claim_dispatch(repo.root, run_id, environ, binding(title, candidate.checksums_sha256))
    for current_id, attempt, status, conclusion in (
        (candidate.build.run_id, candidate.build.run_attempt, "completed", "success"),
        (verification.run_id, verification.run_attempt, "completed", "success"),
        (run_id, 1, "in_progress", None),
    ):
        current = repo.get(f"{ACTIONS}/runs/{current_id}")
        _require(current, id=current_id, run_attempt=attempt, status=status)
        if "conclusion" not in current or current["conclusion"] != conclusion:
            raise ReleaseError("Workflow changed during authorization")
