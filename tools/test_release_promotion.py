"""Exercise the real candidate verifier with isolated Actions and publication fixtures."""

from __future__ import annotations

import copy
import json
import sqlite3
import subprocess
from collections.abc import Mapping
from concurrent.futures import ThreadPoolExecutor
from contextlib import closing
from threading import Barrier
import shutil
import sys
import tempfile
import unittest
from dataclasses import asdict, replace
from pathlib import Path
from unittest.mock import patch
from zipfile import ZipFile

sys.path.insert(0, str(Path(__file__).resolve().parent))
import release_authorization as auth
import release_claim
import release_recovery
from release_acceptance import HubEvidence, LINKS, PeerEvidence
from release_acceptance_assets import candidate_sums, common, sealed_package, standalone_names
from release_acceptance_platform import PlatformEvidence, SMOKES, XCTEST, cli_plan
from release_files import ReleaseError
from release_identity import (
    ASSEMBLY_JOB, CHECKSUMS, MANIFEST, TARGETS, WORKFLOW_ID, WORKFLOW_PATH,
    CandidateBuild, CandidateRef, GitHubMetadata, PackageEvidence, write_candidate_bundle,
)
from release_promotion import RecoveryRequired, stage_promotion
from release_r2_smoke import required_binary_assets
from release_receipt import RESULT, VerificationRef, acceptance_receipt, canonical
from release_source import REPOSITORY, REPOSITORY_ID, JsonData, ReleaseSource

SUCCESS = {"status": "completed", "conclusion": "success"}
STAMP = "2025-01-01T12:00:00Z"
REPO = {"id": REPOSITORY_ID, "full_name": REPOSITORY}


class ConditionalStore:
    def __init__(self, root: Path) -> None:
        self.database = root / "remote.db"
        self.workspaces: set[Path] = set()
        self.barrier: Barrier | None = None
        self.drop_response = False
        self.ignore_condition = False
        self.conflict_code = "PreconditionFailed"
        with closing(sqlite3.connect(self.database)) as db:
            db.execute("CREATE TABLE objects (bucket TEXT, name TEXT, proof TEXT, PRIMARY KEY(bucket, name))")

    def keys(self) -> list[str]:
        with closing(sqlite3.connect(self.database)) as db:
            return [row[0] for row in db.execute("SELECT name FROM objects")]

    def put(self, cmd: list[str], *, cwd: Path, env: dict[str, str], **options: int | bool) -> subprocess.CompletedProcess[str]:
        if cmd[:3] == ["aws", "s3api", "head-object"]:
            with closing(sqlite3.connect(self.database)) as db:
                proof, = db.execute("SELECT proof FROM objects WHERE bucket=? AND name=?", (
                    cmd[cmd.index("--bucket") + 1], cmd[cmd.index("--key") + 1])).fetchone()
            return subprocess.CompletedProcess(cmd, 0, json.dumps({"Metadata": json.loads(proof), "ContentLength": 0, "ETag": "fixture"}), "")
        if (cmd[:3] != ["aws", "s3api", "put-object"] or cmd[cmd.index("--if-none-match") + 1] != "*"
                or cmd[cmd.index("--content-length") + 1] != "0" or "--body" in cmd or "--metadata" not in cmd
                or env.get("AWS_MAX_ATTEMPTS") != "1" or "GH_TOKEN" in env or options.get("check") is not False):
            raise AssertionError("Unexpected write or credential handoff")
        bucket, key = cmd[cmd.index("--bucket") + 1], cmd[cmd.index("--key") + 1]
        if self.barrier is not None and cwd not in self.workspaces:
            self.workspaces.add(cwd)
            self.barrier.wait(timeout=5)
        with closing(sqlite3.connect(self.database)) as db:
            try:
                metadata = dict(field.split("=", 1) for field in cmd[cmd.index("--metadata") + 1].split(","))
                db.execute("INSERT INTO objects VALUES(?, ?, ?)", (bucket, key, json.dumps(metadata)))
                db.commit()
            except sqlite3.IntegrityError:
                if not self.ignore_condition:
                    error = f"An error occurred ({self.conflict_code}) when calling the PutObject operation: rejected"
                    return subprocess.CompletedProcess(cmd, 254, "", error)
        if self.drop_response:
            raise subprocess.TimeoutExpired(cmd, 45)
        return subprocess.CompletedProcess(cmd, 0, '{"ETag":"fixture"}', "")


class OfflineRepository:
    def __init__(self, root: Path) -> None:
        self.root = root
        self.responses: dict[str, dict[str, JsonData]] = {}
        self.downloads: dict[int, Path] = {}
        self.published: str | None = None
        self.tag_target: str | None = None

    def get(self, endpoint: str) -> GitHubMetadata:
        return self.responses[endpoint]

    def download(self, artifact_id: int, destination: Path) -> None:
        shutil.copyfile(self.downloads[artifact_id], destination)

    def published_commit(self, version: str) -> str | None:
        release = {"tag_name": f"v{version}", "draft": False, "prerelease": False,
                   "published_at": STAMP, "target_commitish": self.published}
        target = self.tag_target or self.published
        refs = f"{target}\trefs/tags/v{version}" if target else ""
        with (patch.object(auth.release_source, "check_origin"), patch.object(auth.release_source, "git", return_value=refs),
              patch.object(auth.release_source, "_github", return_value=[[release] if self.published else []])):
            return auth.GitHubRepository(Path.cwd()).published_commit(version)

    def run(self, number: int, attempt: int, workflow: int, path: str, commit: str,
            names: tuple[str, ...]) -> dict[str, JsonData]:
        run = {**SUCCESS, "repository": REPO, "head_repository": REPO, "head_branch": "main", "id": number,
               "workflow_id": workflow, "path": path, "event": "workflow_dispatch", "head_sha": commit,
               "run_attempt": attempt, "created_at": STAMP}
        self.responses[f"{auth.ACTIONS}/runs/{number}"] = run
        jobs = [{**SUCCESS, "name": name, "run_id": number, "run_attempt": attempt, "head_sha": commit,
                 "completed_at": STAMP} for name in names]
        self.responses[f"{auth.ACTIONS}/runs/{number}/attempts/{attempt}/jobs?per_page=100"] = {
            "jobs": jobs, "total_count": len(jobs),
        }
        return run

    def artifact(self, number: int, name: str, run: GitHubMetadata, archive: Path) -> dict[str, JsonData]:
        result = {"name": name, "id": number, "digest": "sha256:" + common.sha(archive.read_bytes()),
                  "created_at": STAMP, "expires_at": "2099-01-01T00:00:00Z", "expired": False,
                  "workflow_run": {"id": run["id"], "repository_id": REPOSITORY_ID,
                                   "head_repository_id": REPOSITORY_ID, "head_sha": run["head_sha"]}}
        self.downloads[number] = archive
        self.responses[f"{auth.ACTIONS}/artifacts/{number}"] = result
        return result


class PromotionTests(unittest.TestCase):
    def setUp(self) -> None:
        self.root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.repo = OfflineRepository(self.root)
        self.policy = auth.PromotionPolicy(81, "d" * 40, 82, "e" * 40, frozenset({91}), "AB12CD34EF")
        self.store = ConditionalStore(self.root)
        self.env = {
            "GITHUB_REPOSITORY": REPOSITORY, "GITHUB_REPOSITORY_ID": str(REPOSITORY_ID),
            "GITHUB_EVENT_NAME": "workflow_dispatch", "GITHUB_REF": "refs/heads/main", "GITHUB_REF_PROTECTED": "true",
            "GITHUB_WORKFLOW_REF": f"{REPOSITORY}/{auth.PROMOTION_PATH}@refs/heads/main", "GITHUB_RUN_ID": "30",
            "GITHUB_RUN_ATTEMPT": "1", "GITHUB_SHA": "e" * 40, "GITHUB_WORKFLOW_SHA": "e" * 40,
            "GITHUB_ACTOR_ID": "91", "GH_TOKEN": "fixture", "R2_ACCOUNT_ID": "1" * 32, "R2_BUCKET": "offline-fixture", "RELEASE_CLAIMS_BUCKET": "offline-private",
            "AWS_ACCESS_KEY_ID": "fixture", "AWS_SECRET_ACCESS_KEY": "fixture",
        }
        self.enterContext(patch.object(auth, "environ", self.env))
        self.enterContext(patch.object(release_claim, "aws_run", self.store.put))
        self.source = ReleaseSource("1.2.3", 12, "a" * 40, "a" * 40, "b" * 40)
        self.originals = self.root / "originals"
        self.originals.mkdir()
        self.names = required_binary_assets(self.source.version)
        for name in self.names:
            (self.originals / name).write_bytes(b"\x00\xff" + name.encode() + b"\r\n")
        self.candidate = self.build_candidate()

        def github(root: Path, *args: str) -> JsonData:
            self.assertTrue(root.is_dir())
            response = self.repo.responses[args[-1]]
            if args[:-1] == ("--paginate", "--slurp"):
                return [response]
            return response

        self.enterContext(patch("release_identity._github", side_effect=github))
        self.enterContext(patch("release_identity.git", return_value=""))
        self.run = self.repo.run(20, 3, 81, auth.ACCEPTANCE_PATH, "d" * 40,
                                 (*(f"Accept ({target})" for target in TARGETS), auth.SEAL, auth.OUTCOME))
        self.jobs = self.repo.responses[f"{auth.ACTIONS}/runs/20/attempts/3/jobs?per_page=100"]["jobs"]
        for job in self.jobs:
            steps = ("Check coverage", auth.UPLOAD) if job["name"] == auth.SEAL else ("Measure package", "Measure connections", "Upload measurements", "Verify candidate and source", "Remove isolated acceptance files")
            if job["name"] == auth.OUTCOME:
                steps = (auth.OUTCOME_STEP,)
            job["steps"] = [{**SUCCESS, "name": step, "started_at": STAMP, "completed_at": STAMP} for step in steps]
        self.approval = self.dispatch(30)
        self.raw = self.measurements()
        self.upload(self.raw)

    def dispatch(self, run_id: int) -> dict[str, JsonData]:
        approval = self.repo.run(run_id, 1, 82, auth.PROMOTION_PATH, "e" * 40, ("Promote accepted assets",))
        approval.update(status="in_progress", conclusion=None, actor={"id": 91, "type": "User"},
                        triggering_actor={"id": 91, "type": "User"})
        self.repo.responses[f"{auth.ACTIONS}/runs/{run_id}/attempts/1/jobs?per_page=100"]["jobs"][0].update(
            status="in_progress", conclusion=None, steps=[{**SUCCESS, "name": "Preflight accepted release"}])
        return approval

    def published_metadata(self) -> bytes:
        return canonical({"tag_name": self.source.tag, "target_commitish": self.source.source_commit,
                          "draft": False, "prerelease": False, "body": "fixture", "id": 1024, "published_at": STAMP,
                          "assets": [{"name": name, "size": (self.originals / name).stat().st_size, "id": i,
                                      "digest": "sha256:" + common.sha((self.originals / name).read_bytes())}
                                     for i, name in enumerate((*self.names, CHECKSUMS), start=1)]})

    def build_candidate(self) -> CandidateRef:
        def digest(name: str) -> str:
            return common.sha((self.originals / name).read_bytes())

        packages = []
        for target in TARGETS:
            cli, daemon = standalone_names(self.source.version, target)[:2]
            packages.append(PackageEvidence(target, digest(common.archive_name(self.source.version, target)),
                                            "1" * 64, digest(cli), digest(daemon), "2" * 64 if target == "darwin-arm64" else None))
        build = CandidateBuild(self.source, REPOSITORY_ID, WORKFLOW_ID, "c" * 40, 10, 2, tuple(packages))
        sums = write_candidate_bundle(self.originals, build)
        archive = self.root / "candidate.zip"
        with ZipFile(archive, "w") as bundle:
            for path in self.originals.iterdir():
                bundle.write(path, path.name)
        self.build_run = self.repo.run(10, 2, WORKFLOW_ID, WORKFLOW_PATH, build.workflow_commit, (
            ASSEMBLY_JOB, "metadata", "R2 preflight estimate (read-only)", "github-release",
            "Deferred R2 old-release cleanup", "Candidate public CDN & bundle preflight (no R2 secrets)",
            "Enforce post-release verification outcome", *(f"Studio ({target})" for target in TARGETS)))
        jobs = self.repo.responses[f"{auth.ACTIONS}/runs/10/attempts/2/jobs?per_page=100"]["jobs"]
        for job in jobs:
            if job["name"] in ("R2 preflight estimate (read-only)", "github-release", "Deferred R2 old-release cleanup"):
                job["conclusion"] = "skipped"
        self.signing = next(job for job in jobs if job["name"] == "Studio (darwin-arm64)")
        self.signing["steps"] = [{**SUCCESS, "name": name} for name in (
            "Sign and notarize macOS release artifacts", "Mount and check macOS DMG")]
        artifact = self.repo.artifact(11, "release-candidate-2", self.build_run, archive)
        return CandidateRef.from_dict({"build": asdict(build), "artifact_digest": artifact["digest"],
                                       "artifact_id": 11, "checksums_sha256": sums})

    def measurements(self) -> bytes:
        checksums = (self.originals / CHECKSUMS).read_bytes()
        sums = candidate_sums(self.candidate, checksums)
        platforms, hubs, peers = [], [], []
        for target in TARGETS:
            package = sealed_package(self.candidate, target, sums, self.policy.apple_team)
            commands = tuple((name, plan[1]) for name, plan in cli_plan().items())
            suites = (SMOKES[target][0],) if target in SMOKES else (*XCTEST, "engines-r2-smoke")
            platforms.append(PlatformEvidence(self.candidate, package, commands, tuple((s, "f" * 64) for s in suites)))
        for mode, target in LINKS:
            node = mode + target
            port, body = (23456, node) if mode == "tsnet" else (0, "")
            daemon = sums[standalone_names(self.source.version, target)[1]]
            hubs.append(HubEvidence(self.candidate, mode, target, node, 123, port, body,
                                      self.source.source_commit, self.source.source_tree))
            peers.append(PeerEvidence(self.candidate, mode, target, node, daemon, port, int(bool(port)), body))
        return acceptance_receipt(self.candidate, checksums, self.policy.apple_team, run_id=20, run_attempt=3,
                                  harness_commit=self.policy.acceptance_commit, platforms=platforms, hubs=hubs, peers=peers)

    def upload(self, raw: bytes) -> None:
        archive = self.root / "acceptance.zip"
        with ZipFile(archive, "w") as bundle:
            bundle.writestr(RESULT, raw)
        self.artifact = self.repo.artifact(21, "release-acceptance-3", self.run, archive)
        self.verification = VerificationRef(20, 3, 21, self.artifact["digest"])
        self.approval["display_title"] = auth.dispatch_title(self.candidate, self.verification)

    def stage(self, *, tag: str = "v1.2.3", run_id: int = 30) -> tuple[Path, ...]:
        return self.enterContext(stage_promotion(self.repo, self.policy, source=self.source, tag=tag,
                                                 candidate=self.candidate, verification=self.verification,
                                                 promotion_run_id=run_id))

    def test_only_original_bytes_and_no_execution_or_replay(self) -> None:
        with patch("subprocess.Popen", side_effect=AssertionError("unexpected process")):
            files = self.stage()
            self.assertEqual(len(files), 14)
            self.assertEqual({p.name for p in files}, {*self.names, CHECKSUMS})
            self.assertEqual(set(files[0].parent.iterdir()), set(files))
            self.assertFalse((files[0].parent / MANIFEST).exists())
            for file in files:
                self.assertEqual(file.read_bytes(), (self.originals / file.name).read_bytes())
                self.assertFalse(file.stat().st_mode & 0o111)
            self.assertIsNone(self.repo.tag_target)
            with self.assertRaisesRegex(ReleaseError, "already consumed"):
                self.stage()

    def test_wrong_tag_or_existing_release_never_consumes_authorization(self) -> None:
        with self.assertRaisesRegex(ReleaseError, "tag"):
            self.stage(tag="v1.2.4")
        for current in (self.source.source_commit, "9" * 40):
            with patch.object(self.repo, "tag_target", current), self.assertRaisesRegex(ReleaseError, "tag"):
                self.stage()
            with (patch.object(self.repo, "published", current), patch.object(release_recovery, "read_command", return_value=self.published_metadata()),
                  self.assertRaisesRegex(ReleaseError, "[Pp]ublished")):
                self.stage()
        self.assertEqual(self.store.keys(), [])

    def test_current_api_attempt_and_trusted_issuer_are_mandatory(self) -> None:
        for record, mutations in (
            (self.build_run, {"run_attempt": 3, "head_sha": self.source.source_commit}),
            (self.signing["steps"][0], {"conclusion": "skipped"}),
            (self.run, {"run_attempt": 4, "event": "pull_request", "head_branch": "other", "path": "bad.yml",
                        "head_sha": "f" * 40, "workflow_id": 99, "head_repository": {"id": 7}, "conclusion": "cancelled"}),
            (self.jobs[0], {"run_attempt": 1, "run_id": 1, "name": "other", "conclusion": "skipped"}),
            (self.jobs[2]["steps"][1], {"conclusion": "skipped"}),
            (self.artifact, {"id": 22, "expired": True, "name": "release-acceptance-1", "digest": "sha256:" + "9" * 64,
                             "expires_at": "2020-01-01T00:00:00Z", "created_at": "2021-02-03T00:00:00Z"}),
            (self.artifact["workflow_run"], {"id": 21, "head_repository_id": 4}),
            (self.approval, {"run_attempt": 2, "event": "push", "head_sha": "f" * 40, "workflow_id": 9,
                             "status": "completed", "conclusion": "cancelled", "actor": {"id": 8, "type": "User"}, "triggering_actor": {"id": 8},
                             "display_title": "approved=true", "created_at": "2020-01-01T00:00:00Z"}),
        ):
            for key, value in mutations.items():
                with self.subTest(field=key, value=value), patch.dict(record, {key: value}), self.assertRaises(ReleaseError):
                    self.stage()
        self.assertEqual(self.store.keys(), [])

    def test_approval_does_not_transfer_to_other_artifacts_or_product(self) -> None:
        other_source = replace(self.source, source_commit="7" * 40, fix_pr=99)
        for candidate, verification in (
            (replace(self.candidate, artifact_id=12), self.verification),
            (replace(self.candidate, build=replace(self.candidate.build, source=other_source)), self.verification),
            (self.candidate, replace(self.verification, artifact_id=23)),
            (self.candidate, replace(self.verification, artifact_digest="sha256:" + "f" * 64)),
        ):
            with patch.dict(self.approval, display_title=auth.dispatch_title(candidate, verification)), self.assertRaises(ReleaseError):
                self.stage()
        self.assertEqual(self.store.keys(), [])

    def test_resealed_but_incomplete_or_mixed_measurements_are_rejected(self) -> None:
        for group, field, value in (("platforms", "reports", []), ("platforms", "commands", []),
                                     ("hubs", "snapshot_bytes", 0), ("peers", "tunnel_hits", 0),
                                     ("platforms", "status", "dry_run"), ("peers", "candidate", {"approved": True})):
            doc = json.loads(self.raw)
            doc[group][-1][field] = value
            self.upload(canonical(doc))
            with self.subTest(field=field), self.assertRaises(ReleaseError):
                self.stage()
        for field, value in (("platforms", []), ("peers", []), ("hubs", []), ("run_attempt", 1),
                             ("run_id", 21), ("harness_commit", "0" * 40), ("approved", True)):
            self.upload(canonical(json.loads(self.raw) | {field: value}))
            with self.subTest(field=field), self.assertRaises(ReleaseError):
                self.stage()
        self.upload(b'{"approved":true}')
        with self.assertRaises(ReleaseError):
            self.stage()
        self.assertEqual(self.store.keys(), [])

    def test_unavailable_store_or_failed_consumer_cannot_reopen_authorization(self) -> None:
        with self.assertRaisesRegex(RuntimeError, "interrupted"):
            with stage_promotion(self.repo, self.policy, source=self.source, tag=self.source.tag, candidate=self.candidate,
                                 verification=self.verification, promotion_run_id=30) as paths:
                self.assertTrue(paths[-1].is_file())
                raise RuntimeError("interrupted")
        self.assertFalse(paths[-1].exists())
        with self.assertRaisesRegex(ReleaseError, "already consumed"):
            self.stage()

    def test_two_runner_directories_contend_for_one_approval(self) -> None:
        self._assert_one_winner()

    def test_bucket_lock_allows_exactly_one_runner_and_no_replay(self) -> None:
        self.store.conflict_code = "ObjectLockedByBucketPolicy"
        self._assert_one_winner()

    def _assert_one_winner(self) -> None:
        self.store.barrier = Barrier(2)

        def contend(work: Path) -> str:
            work.mkdir()
            repo = copy.copy(self.repo)
            repo.root = work
            try:
                with stage_promotion(repo, self.policy, source=self.source, tag=self.source.tag, candidate=self.candidate,
                                     verification=self.verification, promotion_run_id=30) as files:
                    self.assertEqual(len(files), 14)
                    return "authorized"
            except ReleaseError as exc:
                return str(exc)

        dirs = (self.root / "runner-a", self.root / "runner-b")
        with patch.object(OfflineRepository, "published_commit", return_value=None), ThreadPoolExecutor(max_workers=2) as workers:
            outcomes = list(workers.map(contend, dirs))
        self.assertCountEqual(outcomes, ["authorized", "Authorization already consumed"])
        self.assertEqual(self.store.workspaces, set(dirs))
        self.assertEqual(len(self.store.keys()), 1)
        self.store.barrier = None
        self.repo.root = self.root / "clean-runner"
        self.repo.root.mkdir()
        with self.assertRaisesRegex(ReleaseError, "already consumed"):
            self.stage()

    def test_run_changes_during_consumption_burn_the_approval(self) -> None:
        def change_after_claim(root: Path, run_id: int, environment: Mapping[str, str], proof: str) -> None:
            release_claim.claim_dispatch(root, run_id, environment, proof)
            self.run["run_attempt"] = 4

        with patch.object(auth, "claim_dispatch", side_effect=change_after_claim), self.assertRaisesRegex(ReleaseError, "run_attempt"):
            self.stage()
        self.assertEqual(len(self.store.keys()), 1)
        self.run["run_attempt"] = 3
        with self.assertRaisesRegex(ReleaseError, "already consumed"):
            self.stage()

    def test_lost_acknowledgement_needs_a_new_dispatch_not_a_rerun(self) -> None:
        self.store.drop_response = True
        with self.assertRaisesRegex(ReleaseError, "Unknown authorization outcome"):
            self.stage()
        self.store.drop_response = False
        self.assertEqual(len(self.store.keys()), 1)
        with self.assertRaisesRegex(ReleaseError, "already consumed"):
            self.stage()
        with patch.dict(self.approval, run_attempt=2), patch.dict(self.env, GITHUB_RUN_ATTEMPT="2"), self.assertRaises(ReleaseError):
            self.stage()
        self.approval.update(status="completed", conclusion="failure")
        renewed = self.dispatch(31)
        renewed["display_title"] = auth.dispatch_title(self.candidate, self.verification)
        with self.assertRaisesRegex(ReleaseError, "GITHUB_RUN_ID"):
            self.stage(run_id=31)
        self.env["GITHUB_RUN_ID"] = "31"
        self.assertEqual(len(self.stage(run_id=31)), 14)
        self.assertEqual(len(self.store.keys()), 2)

    def test_published_during_claim_routes_only_matching_bytes_to_recovery(self) -> None:
        with (patch.object(self.repo, "published_commit", side_effect=[None, self.source.source_commit]),
              patch.object(release_recovery, "read_command", return_value=self.published_metadata()),
              self.assertRaises(RecoveryRequired)):
            self.stage()
        self.assertEqual(len(self.store.keys()), 1)
        self.repo.published = self.source.source_commit
        for index in (0, -1):
            doc = json.loads(self.published_metadata())
            doc["assets"][index]["digest"] = "sha256:" + "0" * 64
            with patch.object(release_recovery, "read_command", return_value=canonical(doc)), self.assertRaises(ReleaseError) as caught:
                self.stage()
            self.assertNotIsInstance(caught.exception, RecoveryRequired)
        self.assertEqual(len(self.store.keys()), 1)

    def test_missing_authority_or_unsupported_conditions_never_yield(self) -> None:
        for key in ("R2_BUCKET", "R2_ACCOUNT_ID", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "GH_TOKEN",
                    "GITHUB_REF_PROTECTED", "GITHUB_ACTOR_ID", "GITHUB_WORKFLOW_SHA", "GITHUB_RUN_ATTEMPT"):
            with self.subTest(key=key), patch.dict(self.env, {key: ""}), self.assertRaises(ReleaseError):
                self.stage()
        self.assertFalse(self.store.keys())
        with patch.dict(self.env, RELEASE_CLAIMS_BUCKET=self.env["R2_BUCKET"]), self.assertRaises(ReleaseError):
            self.stage()
        self.store.ignore_condition = True
        with self.assertRaisesRegex(ReleaseError, "conditional creation"):
            self.stage()

    def test_github_adapter_uses_only_requested_artifact_and_attempt(self) -> None:
        repo = auth.GitHubRepository(self.root)
        with patch.object(auth.release_source, "_github", return_value={"jobs": self.jobs, "total_count": len(self.jobs)}) as api:
            self.assertEqual(auth.attempt_jobs(repo, 20, 3), self.jobs)
            api.assert_called_once_with(self.root, f"{auth.ACTIONS}/runs/20/attempts/3/jobs?per_page=100")
        with patch.object(auth.subprocess, "run") as download:
            repo.download(21, self.root / "download.zip")
            self.assertEqual(download.call_args.args[0], ["gh", "api", "--hostname", "github.com", f"{auth.ACTIONS}/artifacts/21/zip"])
            self.assertTrue(download.call_args.kwargs["check"])

    def test_replacement_after_upload_fails_before_yield(self) -> None:
        for artifact_id in (11, 21):
            path = self.repo.downloads[artifact_id]
            raw = path.read_bytes()
            path.write_bytes(raw + b"modified")
            with self.assertRaisesRegex(ReleaseError, "digest mismatch"):
                self.stage()
            path.write_bytes(raw)
        self.assertEqual(self.store.keys(), [])
