"""Stage the exact public payload from a verified download, without executing archive content."""

from __future__ import annotations

import hashlib
import shutil
import tempfile
from collections.abc import Iterator
from contextlib import contextmanager
from datetime import datetime
from pathlib import Path
from zipfile import ZipFile

import release_recovery
from release_acceptance_assets import candidate_sums
from release_authorization import PromotionPolicy, Repository, consume_dispatch, verify_producer
from release_files import ReleaseError
from release_identity import CHECKSUMS, CandidateRef, verify_github_candidate
from release_r2_smoke import required_binary_assets
from release_receipt import VerificationRef, verify_receipt
from release_source import REPOSITORY, ReleaseSource


class RecoveryRequired(ReleaseError):
    """The selected original payload is already public. Only post-release recovery applies."""


def _require_unpublished(repo: Repository, candidate: CandidateRef, checksums: bytes) -> None:
    source = candidate.build.source
    published = repo.published_commit(source.version)
    if published is None:
        return
    if published != source.source_commit:
        raise ReleaseError("Published release targets a different product commit")
    try:
        release = release_recovery.latest_release(REPOSITORY, source.tag, published, candidate.checksums_sha256)
    except ValueError as exc:
        raise ReleaseError("Cannot verify the published release for recovery") from exc
    sums = candidate_sums(candidate, checksums)
    if {name: item.sha256 for name, item in release.assets.items()} != {**sums, CHECKSUMS: candidate.checksums_sha256}:
        raise ReleaseError("Published asset digests differ from the accepted candidate")
    raise RecoveryRequired(f"Already published. Use recovery for {source.tag} at {published} with SHA256SUMS {candidate.checksums_sha256}")


def _stage_originals(archive: Path, candidate: CandidateRef, public: Path) -> tuple[bytes, tuple[Path, ...]]:
    names = required_binary_assets(candidate.build.source.version)
    public.mkdir(mode=0o700)
    with ZipFile(archive) as bundle:
        checksums = bundle.read(CHECKSUMS)
        sums = candidate_sums(candidate, checksums)
        for name in names:
            with bundle.open(name) as source, (public / name).open("xb") as destination:
                shutil.copyfileobj(source, destination)
            with (public / name).open("rb") as stream:
                if hashlib.file_digest(stream, "sha256").hexdigest() != sums[name]:
                    raise ReleaseError(f"Staged asset digest mismatch for {name}")
        with (public / CHECKSUMS).open("xb") as stream:
            stream.write(checksums)
    return checksums, tuple(public / name for name in (*names, CHECKSUMS))


def prepare_originals(repo: Repository, policy: PromotionPolicy, root: Path, source: ReleaseSource, tag: str,
                      candidate: CandidateRef, verification: VerificationRef) -> tuple[tuple[Path, ...], datetime]:
    if tag != source.tag or candidate.build.source != source:
        raise ReleaseError("Promotion tag or product source mismatch")
    archive, receipt = root / "candidate.zip", root / "acceptance.zip"
    repo.download(candidate.artifact_id, archive)
    repo.download(verification.artifact_id, receipt)
    verify_github_candidate(repo.root, candidate, source=source, archive=archive)
    checksums, files = _stage_originals(archive, candidate, root / "public")
    accepted_at = verify_producer(repo, policy, verification)
    verify_receipt(receipt, verification, candidate, checksums, policy.apple_team, policy.acceptance_commit)
    _require_unpublished(repo, candidate, checksums)
    return files, accepted_at


@contextmanager
def stage_promotion(repo: Repository, policy: PromotionPolicy, *, source: ReleaseSource, tag: str,
                    candidate: CandidateRef, verification: VerificationRef,
                    promotion_run_id: int) -> Iterator[tuple[Path, ...]]:
    with tempfile.TemporaryDirectory(prefix="release-promotion-") as tmp:
        files, accepted_at = prepare_originals(repo, policy, Path(tmp), source, tag, candidate, verification)
        checksums = files[-1].read_bytes()
        consume_dispatch(repo, policy, promotion_run_id, candidate, verification, accepted_at)
        _require_unpublished(repo, candidate, checksums)
        yield files
