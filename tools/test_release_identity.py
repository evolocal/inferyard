from __future__ import annotations

import hashlib
import json
import stat
import sys
import tempfile
import unittest
from dataclasses import asdict, replace
from pathlib import Path
from unittest.mock import patch
from zipfile import ZipFile, ZipInfo

sys.path.insert(0, str(Path(__file__).resolve().parent))
from release_files import ReleaseError
from release_identity import CandidateBuild, CandidateRef, GitHubMetadata, PackageEvidence, verify_candidate, verify_github_candidate, write_candidate_bundle
from release_r2_smoke import required_binary_assets
from release_source import ReleaseSource


class CandidateIdentityTests(unittest.TestCase):
    def setUp(self) -> None:
        root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.directory = root / "assets"
        self.directory.mkdir()
        self.archive = root / "candidate.zip"
        self.source = ReleaseSource("1.2.3", 12, "a" * 40, "a" * 40, "b" * 40)
        packages = tuple(PackageEvidence(target, hashlib.sha256(f"inferyard-studio-v1.2.3-{target}{ext}".encode()).hexdigest(),
                                         "1" * 64, "2" * 64, "3" * 64, "4" * 64 if ext == ".dmg" else None)
                         for target, ext in (("darwin-arm64", ".dmg"), ("linux-amd64", ".tar.gz"), ("windows-amd64", ".exe")))
        self.build = CandidateBuild(self.source, 1409506294, 424987017, "c" * 40, 27, 2, packages)
        repo = {"id": 1409506294, "full_name": "evolocal/inferyard"}
        self.run = {
            "id": 27, "run_attempt": 2, "workflow_id": 424987017, "path": ".github/workflows/release.yml",
            "event": "workflow_dispatch", "head_branch": "main", "head_sha": "c" * 40,
            "repository": repo, "head_repository": repo, "status": "completed", "conclusion": "success",
        }
        self.job = {
            "name": "Assemble release-candidate bundle", "run_id": 27, "run_attempt": 2,
            "head_sha": "c" * 40, "status": "completed", "conclusion": "success",
        }
        self.jobs = [self.job | {"name": name} for name in (
            "metadata", "Enforce post-release verification outcome", "Studio (darwin-arm64)", "Studio (linux-amd64)",
            "Studio (windows-amd64)", "Candidate public CDN & bundle preflight (no R2 secrets)",
        )]
        self.jobs.extend(self.job | {"name": name, "conclusion": "skipped"} for name in (
            "R2 preflight estimate (read-only)", "github-release", "Deferred R2 old-release cleanup",
        ))
        self.jobs[2]["steps"] = [{"name": name, "conclusion": "success"} for name in (
            "Sign and notarize macOS release artifacts", "Mount and check macOS DMG",
        )]
        self.artifact = {
            "id": 45, "name": "release-candidate-2", "expired": False, "expires_at": "2099-01-01T00:00:00Z",
            "workflow_run": {"id": 27, "repository_id": 1409506294, "head_repository_id": 1409506294,
                             "head_sha": "c" * 40},
        }
        self.names = required_binary_assets(self.source.version)
        for name in self.names:
            (self.directory / name).write_bytes(name.encode())
        self.sums = write_candidate_bundle(self.directory, self.build)
        self.manifest = self.directory / "candidate-manifest.json"
        self.pack()

    def pack(self, extra: str | ZipInfo | None = None) -> None:
        with ZipFile(self.archive, "w") as bundle:
            for path in self.directory.iterdir():
                bundle.write(path, path.name)
            if extra:
                bundle.writestr(extra, b"unexpected")
        digest = "sha256:" + hashlib.sha256(self.archive.read_bytes()).hexdigest()
        self.artifact["digest"] = digest
        self.ref = CandidateRef(self.build, self.sums, 45, digest)

    def verify(self, **changes: CandidateRef | ReleaseSource | GitHubMetadata) -> None:
        inputs = dict(ref=self.ref, source=self.source, run=self.run, jobs=[*self.jobs, changes.pop("job", self.job)],
                      artifact=self.artifact, archive=self.archive)
        verify_candidate(**(inputs | changes))

    def test_round_trip_binds_the_workflow_and_product_separately(self) -> None:
        doc = json.loads(self.manifest.read_text())
        self.assertEqual(doc["source_commit"], "a" * 40)
        self.assertEqual(doc["workflow_commit"], "c" * 40)
        self.assertEqual(doc["run_attempt"], 2)
        self.assertNotIn("artifact_digest", doc)
        self.assertNotIn("artifact_id", doc)
        ref = CandidateRef.from_dict(json.loads(json.dumps(asdict(self.ref))))
        self.verify(ref=ref)
        for source in (replace(self.source, source_commit="d" * 40, fix_pr=13),
                       replace(self.source, source_tree="f" * 40), replace(self.source, version="1.2.4")):
            with self.assertRaises(ReleaseError):
                self.verify(source=source)

    def test_run_attempt_job_and_upload_are_independent_checks(self) -> None:
        for label, changes in (
            ("run", {"run_attempt": 3, "id": 22, "head_sha": "a" * 40, "event": "push", "conclusion": "failure",
                     "status": "in_progress", "workflow_id": 5, "path": "other", "head_branch": "topic",
                     "repository": {"id": 42}, "head_repository": {"id": 42}}),
            ("job", {"run_attempt": 1, "run_id": 32, "conclusion": "skipped", "name": "other"}),
            ("artifact", {"id": 46, "name": "release-candidate-old", "digest": "sha256:" + "f" * 64,
                          "expired": True, "expires_at": "2020-01-01T00:00:00Z", "workflow_run": {"id": 28}}),
        ):
            for key, value in changes.items():
                with self.subTest(label=label, key=key), self.assertRaises(ReleaseError):
                    self.verify(**{label: getattr(self, label) | {key: value}})
        with self.assertRaises(ReleaseError):
            self.verify(ref=replace(self.ref, checksums_sha256="0" * 64))
        with self.assertRaises(ReleaseError):
            self.verify(run=self.run | {"conclusion": "cancelled"})

    def test_live_verifier_queries_latest_attempt_and_rejects_rerun_during_verification(self) -> None:
        jobs = [{"jobs": [self.job, *self.jobs]}]
        responses = [self.run, jobs, self.artifact]
        with (patch("release_identity.git"),
              patch("release_identity._github", side_effect=[*responses, self.run]) as api):
            verify_github_candidate(self.directory, self.ref, source=self.source, archive=self.archive)
        self.assertEqual([call.args[-1] for call in api.call_args_list], [
            "repos/evolocal/inferyard/actions/runs/27",
            "repos/evolocal/inferyard/actions/runs/27/attempts/2/jobs?per_page=100",
            "repos/evolocal/inferyard/actions/artifacts/45",
            "repos/evolocal/inferyard/actions/runs/27",
        ])
        with (patch("release_identity.git"),
              patch("release_identity._github", side_effect=[*responses, self.run | {"run_attempt": 3}]),
              self.assertRaisesRegex(ReleaseError, "run_attempt")):
            verify_github_candidate(self.directory, self.ref, source=self.source, archive=self.archive)

    def test_strict_identity_fields(self) -> None:
        for key, value in (("run_id", True), ("run_attempt", 0), ("workflow_commit", "a" * 8),
                           ("repository_id", 123), ("workflow_id", 42)):
            data = asdict(self.ref)
            data["build"][key] = value
            with self.subTest(key=key), self.assertRaises(ReleaseError):
                CandidateRef.from_dict(data)
        with self.assertRaises(ReleaseError):
            replace(self.source, source_commit="a" * 7)
        with self.assertRaises(ReleaseError):
            replace(self.ref, artifact_id=False)
        with self.assertRaises(ReleaseError):
            replace(self.ref, artifact_digest="")

    def test_manifest_rewritten_inside_a_new_upload_cannot_reuse_the_identity(self) -> None:
        doc = json.loads(self.manifest.read_text())
        for key, value in (("run_attempt", 1), ("schema_version", 1), ("mode", "local-cross-build"),
                           ("dirty", True), ("macos_signed", False), ("macos_notarized", False),
                           ("version", "1.2.4"), ("workflow_commit", "a" * 40), ("source_commit", "b" * 40)):
            self.manifest.write_text(json.dumps(doc | {key: value}, indent=2, sort_keys=True) + "\n")
            self.pack()
            with self.subTest(key=key), self.assertRaisesRegex(ReleaseError, "candidate-manifest"):
                self.verify()
        self.manifest.unlink()
        self.pack()
        with self.assertRaises(ReleaseError):
            self.verify()

    def test_modified_asset_and_recomputed_sums_fail_even_after_reupload(self) -> None:
        previous = self.ref
        old_metadata = self.artifact.copy()
        (self.directory / self.names[-1]).write_bytes(b"changed")
        (self.directory / "SHA256SUMS").unlink()
        self.manifest.unlink()
        write_candidate_bundle(self.directory, self.build)
        self.pack()
        with self.assertRaisesRegex(ReleaseError, "Downloaded artifact digest"):
            self.verify(ref=previous, artifact=old_metadata)
        with self.assertRaisesRegex(ReleaseError, "SHA256SUMS digest"):
            self.verify()

    def test_exact_regular_files_only(self) -> None:
        for name in ("extra.txt", "extra/", "../escape"):
            self.pack(name)
            with self.assertRaises(ReleaseError):
                self.verify()
        with self.assertWarns(UserWarning):
            self.pack(self.names[0])
        with self.assertRaises(ReleaseError):
            self.verify()
        item = self.directory / self.names[0]
        item.unlink()
        self.pack()
        with self.assertRaises(ReleaseError):
            self.verify()
        symlink = ZipInfo(item.name)
        symlink.external_attr = (stat.S_IFLNK | 0o777) << 16
        self.pack(symlink)
        with self.assertRaisesRegex(ReleaseError, "regular files"):
            self.verify()

    def test_sealing_refuses_partial_dirty_or_unsigned_builds(self) -> None:
        (self.directory / "SHA256SUMS").unlink()
        self.manifest.unlink()
        with self.assertRaises(ReleaseError):
            replace(self.build.packages[0], app_sha256=None)
        for step in self.jobs[2]["steps"]:
            step["conclusion"] = "skipped"
            with self.assertRaises(ReleaseError):
                self.verify()
            step["conclusion"] = "success"
        self.jobs.pop()
        with self.assertRaises(ReleaseError):
            self.verify()
        (self.directory / self.names[0]).unlink()
        with self.assertRaises(ReleaseError):
            write_candidate_bundle(self.directory, self.build)
