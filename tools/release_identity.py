from __future__ import annotations

import hashlib
import json
import re
import stat
from collections.abc import Mapping, Sequence
from dataclasses import asdict, dataclass
from datetime import UTC, datetime
from pathlib import Path
from zipfile import BadZipFile, ZipFile

from release_files import ReleaseError
from release_r2_smoke import required_binary_assets
from release_source import REPOSITORY, REPOSITORY_ID, JsonData, ReleaseSource, _github, full_sha, git

type GitHubMetadata = Mapping[str, JsonData]
type AssetRecord = dict[str, str | int]

TARGETS = ("darwin-arm64", "linux-amd64", "windows-amd64")
WORKFLOW_ID = 424987017
WORKFLOW_PATH = ".github/workflows/release.yml"
ASSEMBLY_JOB = "Assemble release-candidate bundle"
MANIFEST = "candidate-manifest.json"
CHECKSUMS = "SHA256SUMS"


def _positive_id(value: int) -> None:
    if type(value) is not int or value < 1:
        raise ReleaseError("Expected a positive GitHub ID or attempt")


@dataclass(frozen=True)
class PackageEvidence:
    target: str
    archive_sha256: str
    studio_sha256: str
    cli_sha256: str
    daemon_sha256: str
    app_sha256: str | None

    def __post_init__(self) -> None:
        if self.target == "darwin-arm64":
            if not isinstance(self.app_sha256, str) or not re.fullmatch(r"[0-9a-f]{64}", self.app_sha256):
                raise ReleaseError("Missing mounted macOS app digest")
        elif self.app_sha256 is not None:
            raise ReleaseError("Unexpected macOS evidence")
        for digest in (self.archive_sha256, self.studio_sha256, self.cli_sha256, self.daemon_sha256):
            if not isinstance(digest, str) or not re.fullmatch(r"[0-9a-f]{64}", digest):
                raise ReleaseError("Invalid package digest")


@dataclass(frozen=True)
class CandidateBuild:
    source: ReleaseSource
    repository_id: int
    workflow_id: int
    workflow_commit: str
    run_id: int
    run_attempt: int
    packages: tuple[PackageEvidence, ...]

    def __post_init__(self) -> None:
        for value in (self.repository_id, self.workflow_id, self.run_id, self.run_attempt):
            _positive_id(value)
        if self.repository_id != REPOSITORY_ID or self.workflow_id != WORKFLOW_ID:
            raise ReleaseError("Unexpected candidate repository or workflow")
        full_sha(self.workflow_commit)
        if tuple(pkg.target for pkg in self.packages) != TARGETS:
            raise ReleaseError("Missing, duplicate or unordered package evidence")


@dataclass(frozen=True)
class CandidateRef:
    build: CandidateBuild
    checksums_sha256: str
    artifact_id: int
    artifact_digest: str

    def __post_init__(self) -> None:
        _positive_id(self.artifact_id)
        if not isinstance(self.artifact_digest, str) or not re.fullmatch(r"sha256:[0-9a-f]{64}", self.artifact_digest):
            raise ReleaseError("Expected the GitHub artifact digest")
        if not isinstance(self.checksums_sha256, str) or not re.fullmatch(r"[0-9a-f]{64}", self.checksums_sha256):
            raise ReleaseError("Expected the SHA256SUMS digest")

    @classmethod
    def from_dict(cls, data: GitHubMetadata) -> CandidateRef:
        try:
            record = dict(data)
            raw = record.pop("build")
            if not isinstance(raw, dict):
                raise ReleaseError("Missing candidate build metadata")
            build = raw.copy()
            source = ReleaseSource(**build.pop("source"))
            packages = tuple(PackageEvidence(**item) for item in build.pop("packages"))
            return cls(build=CandidateBuild(source=source, packages=packages, **build), **record)
        except (KeyError, TypeError, ValueError) as exc:
            raise ReleaseError("Invalid candidate reference") from exc


def _package_names(version: str) -> list[str]:
    return [f"inferyard-studio-v{version}-{target}{suffix}" for target, suffix in
            zip(TARGETS, (".dmg", ".tar.gz", ".exe"), strict=True)]


def _metadata(build: CandidateBuild, assets: list[AssetRecord]) -> tuple[bytes, bytes]:
    sums = "".join(f"{item['sha256']}  {item['name']}\n" for item in assets).encode()
    for package, name in zip(build.packages, _package_names(build.source.version), strict=True):
        if not any(item["name"] == name and item["sha256"] == package.archive_sha256 for item in assets):
            raise ReleaseError(f"Package digest mismatch for {package.target}")
    metadata = asdict(build)
    source = metadata.pop("source")
    manifest = {
        "schema_version": 2, "kind": "inferyard-release-candidate", "mode": "ci-release-candidate",
        "ref": "refs/heads/main", "tag": build.source.tag, "dirty": False,
        "macos_signed": True, "macos_notarized": True, "assets": assets,
        **metadata, **source,
    }
    return sums, (json.dumps(manifest, sort_keys=True, indent=2) + "\n").encode()


def _asset(name: str, size: int, digest: str) -> AssetRecord:
    if size <= 0:
        raise ReleaseError(f"Empty release asset {name}")
    return {"name": name, "relpath": name, "size": size, "sha256": digest}


def write_candidate_bundle(directory: Path, build: CandidateBuild) -> str:
    names = sorted(required_binary_assets(build.source.version))
    if directory.is_symlink() or sorted(p.name for p in directory.iterdir()) != names:
        raise ReleaseError("Expected only the complete release asset set")
    assets = []
    for name in names:
        path = directory / name
        if not path.is_file() or path.is_symlink():
            raise ReleaseError(f"Expected a regular release asset {name}")
        with path.open("rb") as stream:
            assets.append(_asset(name, path.stat().st_size, hashlib.file_digest(stream, "sha256").hexdigest()))
    sums, manifest = _metadata(build, assets)
    (directory / CHECKSUMS).write_bytes(sums)
    (directory / MANIFEST).write_bytes(manifest)
    return hashlib.sha256(sums).hexdigest()


def _require(record: GitHubMetadata | JsonData, **expected: str | int | bool) -> None:
    if not isinstance(record, Mapping):
        raise ReleaseError("Expected GitHub metadata")
    for field, value in expected.items():
        actual = record.get(field)
        if type(actual) is not type(value) or actual != value:
            raise ReleaseError(f"GitHub candidate metadata mismatch for {field}")


def _verify_github(ref: CandidateRef, run: GitHubMetadata, jobs: Sequence[GitHubMetadata], artifact: GitHubMetadata) -> None:
    build = ref.build
    _require(run, id=build.run_id, run_attempt=build.run_attempt, workflow_id=build.workflow_id,
             event="workflow_dispatch", path=WORKFLOW_PATH, head_branch="main", head_sha=build.workflow_commit,
             status="completed", conclusion="success")
    for key in ("repository", "head_repository"):
        _require(run.get(key), id=build.repository_id, full_name=REPOSITORY)
    for name in ("R2 preflight estimate (read-only)", "github-release", "Deferred R2 old-release cleanup"):
        if [job.get("conclusion") for job in jobs if job.get("name") == name] != ["skipped"]:
            raise ReleaseError(f"Production job {name} must be skipped")
    expected_jobs = {ASSEMBLY_JOB, "metadata",
                     "Candidate public CDN & bundle preflight (no R2 secrets)", "Enforce post-release verification outcome",
                     *(f"Studio ({target})" for target in TARGETS)}
    for name in expected_jobs:
        matches = [job for job in jobs if job.get("name") == name]
        if len(matches) != 1:
            raise ReleaseError(f"Missing or duplicate job {name}")
        _require(matches[0], run_id=build.run_id, run_attempt=build.run_attempt,
                 head_sha=build.workflow_commit, status="completed", conclusion="success")
        if name == "Studio (darwin-arm64)":
            steps = matches[0].get("steps")
            for check in ("Sign and notarize macOS release artifacts", "Mount and check macOS DMG"):
                if not isinstance(steps, list) or [step.get("conclusion") for step in steps
                        if isinstance(step, dict) and step.get("name") == check] != ["success"]:
                    raise ReleaseError(f"Missing successful signing check {check}")
    _require(artifact, id=ref.artifact_id, name=f"release-candidate-{build.run_attempt}", digest=ref.artifact_digest, expired=False)
    _require(artifact.get("workflow_run"), id=build.run_id, repository_id=build.repository_id,
             head_repository_id=build.repository_id, head_sha=build.workflow_commit)
    try:
        raw = artifact.get("expires_at")
        if not isinstance(raw, str):
            raise ReleaseError("Missing candidate expiration")
        expires = datetime.fromisoformat(raw)
        if expires <= datetime.now(UTC):
            raise ReleaseError("Expired candidate artifact")
    except (ValueError, TypeError) as exc:
        raise ReleaseError("Invalid candidate expiration") from exc


def _verify_contents(ref: CandidateRef, bundle: ZipFile) -> None:
    names = sorted(required_binary_assets(ref.build.source.version))
    if sorted(bundle.namelist()) != sorted([*names, CHECKSUMS, MANIFEST]):
        raise ReleaseError("Unexpected or duplicate candidate archive entries")
    for entry in bundle.infolist():
        if (entry.orig_filename != entry.filename or stat.S_IFMT(entry.external_attr >> 16) not in (0, stat.S_IFREG)
                or entry.external_attr & 0x10):
            raise ReleaseError("Expected regular files in the candidate archive")
    assets = []
    for name in names:
        with bundle.open(name) as stream:
            digest = hashlib.file_digest(stream, "sha256").hexdigest()
            assets.append(_asset(name, bundle.getinfo(name).file_size, digest))
    sums, manifest = _metadata(ref.build, assets)
    if hashlib.sha256(sums).hexdigest() != ref.checksums_sha256:
        raise ReleaseError("Candidate SHA256SUMS digest mismatch")
    for name, expected in ((CHECKSUMS, sums), (MANIFEST, manifest)):
        if bundle.getinfo(name).file_size != len(expected) or bundle.read(name) != expected:
            raise ReleaseError(f"Invalid candidate {name}")


def verify_candidate(
    ref: CandidateRef, *, source: ReleaseSource, run: GitHubMetadata, jobs: Sequence[GitHubMetadata], artifact: GitHubMetadata, archive: Path,
) -> None:
    if ref.build.source != source:
        raise ReleaseError("Candidate does not match the selected release source")
    _verify_github(ref, run, jobs, artifact)
    try:
        with archive.open("rb") as stream:
            if "sha256:" + hashlib.file_digest(stream, "sha256").hexdigest() != ref.artifact_digest:
                raise ReleaseError("Downloaded artifact digest mismatch")
            stream.seek(0)
            with ZipFile(stream) as bundle:
                _verify_contents(ref, bundle)
    except ReleaseError:
        raise
    except (BadZipFile, OSError, RuntimeError) as exc:
        raise ReleaseError("Cannot read candidate archive") from exc


def verify_github_candidate(
    root: Path, ref: CandidateRef, *, source: ReleaseSource, archive: Path,
) -> None:
    build = ref.build
    if build.source != source:
        raise ReleaseError("Candidate does not match the selected release source")
    git(root, "merge-base", "--is-ancestor", source.source_commit, build.workflow_commit)
    git(root, "merge-base", "--is-ancestor", build.workflow_commit, "refs/remotes/origin/main")
    actions = f"repos/{REPOSITORY}/actions"
    path = f"{actions}/runs/{build.run_id}"
    run = _github(root, path)
    _require(run, run_attempt=build.run_attempt, status="completed", conclusion="success")
    pages = _github(root, "--paginate", "--slurp", f"{path}/attempts/{build.run_attempt}/jobs?per_page=100")
    if not isinstance(pages, list) or not all(isinstance(page, dict) and isinstance(page.get("jobs"), list) for page in pages):
        raise ReleaseError("Invalid candidate job list")
    jobs = [job for page in pages for job in page["jobs"]]
    if not all(isinstance(job, dict) for job in jobs):
        raise ReleaseError("Invalid job metadata")
    artifact = _github(root, f"{actions}/artifacts/{ref.artifact_id}")
    if not isinstance(artifact, dict) or not isinstance(run, dict):
        raise ReleaseError("Missing candidate metadata")
    verify_candidate(ref, source=source, run=run, jobs=jobs, artifact=artifact, archive=archive)
    _require(_github(root, path), run_attempt=build.run_attempt, status="completed", conclusion="success")
