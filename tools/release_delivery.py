"""Connect verification, explicit dispatch, original release bytes and recovery."""

from __future__ import annotations

import argparse
import os
from pathlib import Path

import release_recovery
from release_acceptance_assets import ROOT, candidate_sums, digest, require
from release_artifacts import artifact_ref, document, positive_id, product, trusted_checkout
from release_authorization import (
    ACTIONS, PROMOTION_PATH, GitHubRepository, PromotionPolicy, Repository, _step, _timestamp,
    _trusted_run, attempt_jobs, consume_dispatch, dispatch_title, verify_producer,
)
from release_claim import binding, verify_claim
from release_files import ReleaseError
from release_identity import CHECKSUMS, CandidateRef, GitHubMetadata, _require
from release_promotion import _require_unpublished, prepare_originals
from release_receipt import RESULT, VerificationRef, verify_receipt
from release_source import REPOSITORY, ReleaseSource, full_sha, git

RECOVERY_PATH = ".github/workflows/recover-release-r2.yml"


def approvers() -> frozenset[int]:
    return frozenset(positive_id(value.strip()) for value in os.environ["RELEASE_APPROVER_IDS"].split(","))


def _actor(run: GitHubMetadata, allowed: frozenset[int]) -> None:
    actor = run.get("actor")
    if not isinstance(actor, dict) or type(actor.get("id")) is not int or actor["id"] not in allowed:
        raise ReleaseError("Unauthorized dispatch actor")
    _require(actor, type="User")
    _require(run.get("triggering_actor"), id=actor["id"], type="User")


def request(repo: Repository) -> tuple[PromotionPolicy, CandidateRef, VerificationRef, ReleaseSource, int]:
    workflow = positive_id(os.environ["PROMOTION_WORKFLOW_ID"])
    run, attempt, commit = trusted_checkout(repo, PROMOTION_PATH, workflow)
    require(attempt == 1, "Promotion requires a fresh dispatch")
    current = repo.get(f"{ACTIONS}/runs/{run}")
    allowed = approvers()
    _actor(current, allowed)
    ref = artifact_ref(repo, positive_id(os.environ["ACCEPTANCE_ID"]))
    acceptance_sha = full_sha(repo.get(f"{ACTIONS}/runs/{ref.run_id}")["head_sha"])
    git(repo.root, "merge-base", "--is-ancestor", acceptance_sha, commit)
    policy = PromotionPolicy(positive_id(os.environ["ACCEPTANCE_WORKFLOW_ID"]), acceptance_sha,
                             workflow, commit, allowed, os.environ["APPLE_TEAM_ID"])
    verify_producer(repo, policy, ref)
    record = document(repo, ref, acceptance_sha, f"release-acceptance-{ref.run_attempt}", RESULT)
    candidate = CandidateRef.from_dict(record["candidate"])
    _require(current, display_title=dispatch_title(candidate, ref))
    source = product(repo, candidate)
    return policy, candidate, ref, source, run


def recovery(repo: Repository) -> None:
    run, attempt, sha = trusted_checkout(repo, RECOVERY_PATH, positive_id(os.environ["RECOVERY_WORKFLOW_ID"]))
    require(attempt == 1, "Use a new recovery dispatch")
    allowed = approvers()
    _actor(repo.get(f"{ACTIONS}/runs/{run}"), allowed)
    promotion = positive_id(os.environ["PROMOTION_RUN_ID"])
    original = repo.get(f"{ACTIONS}/runs/{promotion}")
    control = full_sha(original["head_sha"])
    git(repo.root, "merge-base", "--is-ancestor", control, sha)
    original = _trusted_run(repo, promotion, 1, positive_id(os.environ["PROMOTION_WORKFLOW_ID"]), PROMOTION_PATH, control)
    _require(original, status="completed")
    _actor(original, allowed)
    tag, commit = os.environ["TAG"], full_sha(os.environ["COMMIT"])
    checksums = os.environ["CHECKSUMS_SHA256"]
    title = original["display_title"]
    require(isinstance(title, str) and title.startswith(f"Promote {tag} {commit} "), "Unauthorized recovery target")
    jobs = attempt_jobs(repo, promotion, 1)
    publisher, = (job for job in jobs if job.get("name") == "Promote accepted assets")
    _require(publisher, run_id=promotion, run_attempt=1, head_sha=control, status="completed")
    authorization = _step(publisher, "Authorize original payload")
    verify_claim(repo.root, promotion, os.environ, binding(title, checksums))
    release = release_recovery.latest_release(REPOSITORY, tag, commit, checksums)
    require(_timestamp(authorization["completed_at"]) <= _timestamp(release.published_at)
            <= _timestamp(publisher["completed_at"]), "Release was published outside the authorized job")


def _installers(repo: Repository, source: ReleaseSource, staging: Path) -> None:
    for name in ("install.sh", "install.ps1"):
        raw = release_recovery.read_command("git", "-C", str(repo.root), "show", f"{source.source_commit}:scripts/{name}")
        require(bool(raw.strip()), "Missing product installer")
        if name == "install.ps1":
            raw = raw.replace(b"\r\n", b"\n").replace(b"\n", b"\r\n")
        (staging / name).write_bytes(raw)


def deliver(repo: Repository, stage: str, work: Path) -> None:
    policy, candidate, ref, source, run = request(repo)
    if stage == "metadata":
        with Path(os.environ["GITHUB_OUTPUT"]).open("a", encoding="utf-8") as out:
            print(f"tag={source.tag}", f"version={source.version}", f"source_commit={source.source_commit}",
                  f"checksums_sha256={candidate.checksums_sha256}", sep="\n", file=out)
        return
    _require(os.environ, TAG=source.tag, SOURCE_COMMIT=source.source_commit, CHECKSUMS_SHA256=candidate.checksums_sha256)
    if stage == "prepare":
        work.mkdir(mode=0o700)
        prepare_originals(repo, policy, work, source, source.tag, candidate, ref)
        _installers(repo, source, work)
        return
    public = work / "public"
    checksums = (public / CHECKSUMS).read_bytes()
    sums = candidate_sums(candidate, checksums)
    require({path.name for path in public.iterdir()} == {*sums, CHECKSUMS}, "Unexpected public payload")
    for name, sha in {**sums, CHECKSUMS: candidate.checksums_sha256}.items():
        digest(public / name, sha)
    accepted_at = verify_producer(repo, policy, ref)
    verify_receipt(work / "acceptance.zip", ref, candidate, checksums, policy.apple_team, policy.acceptance_commit)
    _require_unpublished(repo, candidate, checksums)
    consume_dispatch(repo, policy, run, candidate, ref, accepted_at)
    _require_unpublished(repo, candidate, checksums)


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("stage", choices=("metadata", "prepare", "authorize", "recover", "published"))
    stage = parser.parse_args().stage
    repo = GitHubRepository(ROOT)
    work = ROOT / "delivery"
    if stage == "recover":
        recovery(repo)
    elif stage == "published":
        release = release_recovery.latest_release(REPOSITORY, os.environ["TAG"], os.environ["SOURCE_COMMIT"],
                                                  os.environ["CHECKSUMS_SHA256"])
        require(repo.published_commit(os.environ["TAG"][1:]) == os.environ["SOURCE_COMMIT"], "Tag or release changed")
        for name, asset in release.assets.items():
            digest(work / "public" / name, asset.sha256)
    else:
        deliver(repo, stage, work)


if __name__ == "__main__":
    main()
