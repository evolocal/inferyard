"""Offline composition of the Actions boundaries with separate runner filesystems."""

from __future__ import annotations

import base64
import io
import json
import os
import subprocess
import sys
import unittest
from contextlib import redirect_stderr, redirect_stdout
from dataclasses import asdict
from pathlib import Path
from unittest.mock import patch
from zipfile import ZipFile

sys.path.insert(0, str(Path(__file__).resolve().parent))
import release_artifacts as artifacts
import release_authorization as auth
import release_claim
import release_delivery as delivery
import release_measure as measure
import release_relay as relay
import test_release_promotion as fixtures
from release_files import ReleaseError
from release_identity import CHECKSUMS, TARGETS
from release_receipt import canonical
from release_source import REPOSITORY, JsonData


class DeliveryTests(unittest.TestCase):
    def setUp(self) -> None:
        self.f = fixtures.PromotionTests()
        self.addCleanup(self.f.doCleanups)
        self.f.setUp()
        self.repo = self.f.repo
        self.env = dict(self.f.env, PROMOTION_WORKFLOW_ID="82", ACCEPTANCE_WORKFLOW_ID="81", ACCEPTANCE_ID="21",
                        RELEASE_APPROVER_IDS="91", APPLE_TEAM_ID=self.f.policy.apple_team, TAG=self.f.source.tag,
                        SOURCE_COMMIT=self.f.source.source_commit, CHECKSUMS_SHA256=self.f.candidate.checksums_sha256,
                        GITHUB_OUTPUT=str(self.f.root / "outputs"))
        self.enterContext(patch.object(artifacts, "resolve_release_source", return_value=self.f.source))
        self.enterContext(patch.object(delivery, "git", return_value=""))
        self.enterContext(patch.object(artifacts, "git", side_effect=lambda *_: os.environ["GITHUB_SHA"]))

    def test_separate_device_artifacts_to_public_bytes_and_one_dispatch(self) -> None:
        reference = self.f.root / "ref.zip"
        with ZipFile(reference, "w") as archive:
            archive.writestr("candidate-ref.json", canonical(asdict(self.f.candidate)))
        self.repo.artifact(12, "candidate-ref-2", self.f.build_run, reference)
        env = dict(self.env, GITHUB_RUN_ID="20", GITHUB_RUN_ATTEMPT="3", GITHUB_SHA="d" * 40,
                   GITHUB_WORKFLOW_SHA="d" * 40, GITHUB_WORKFLOW_REF=f"{REPOSITORY}/{auth.ACCEPTANCE_PATH}@refs/heads/main",
                   CANDIDATE_REFERENCE_ID="12")
        doc = json.loads(self.f.raw)
        needs: dict[str, JsonData] = {}
        with patch.dict(os.environ, env), patch.dict(self.f.run, status="in_progress", conclusion=None):
            for index, target in enumerate(TARGETS, 101):
                folder = self.f.root / target
                folder.mkdir()
                self.assertEqual(artifacts.fetch_candidate(self.repo, folder), self.f.candidate)
                measurement = {"run_id": 20, "run_attempt": 3, "harness_commit": "d" * 40,
                               "platforms": [p for p in doc["platforms"] if p["package"]["target"] == target],
                               "hubs": doc["hubs"] if target == "darwin-arm64" else [],
                               "peers": [p for p in doc["peers"] if p["target"] == target]}
                path = folder / "upload.zip"
                with ZipFile(path, "w") as archive:
                    archive.writestr("measurement.json", canonical(measurement))
                meta = self.repo.artifact(index, f"measure-3-{target}", self.f.run, path)
                needs[target] = {"result": "success", "outputs": {"artifact_id": str(index), "digest": meta["digest"]}}
            sums = (self.f.originals / CHECKSUMS).read_bytes()
            receipt = measure.seal(self.repo, self.f.candidate, sums, needs)
            with patch.dict(needs["linux-amd64"], result="skipped"), self.assertRaises(ReleaseError):
                measure.seal(self.repo, self.f.candidate, sums, needs)
            with patch.dict(needs["windows-amd64"], outputs=needs["linux-amd64"]["outputs"]), self.assertRaises(ReleaseError):
                measure.seal(self.repo, self.f.candidate, sums, needs)
        self.f.upload(receipt)
        work = self.f.root / "publish"
        with patch.dict(os.environ, self.env), patch.object(delivery.release_recovery, "read_command", return_value=b"installer\n"):
            delivery.deliver(self.repo, "metadata", work)
            delivery.deliver(self.repo, "prepare", work)
            self.assertEqual((work / "install.ps1").read_bytes(), b"installer\r\n")
            self.assertEqual({p.name: p.read_bytes() for p in (work / "public").iterdir()},
                             {n: (self.f.originals / n).read_bytes() for n in (*self.f.names, CHECKSUMS)})
            wrong = work / "public" / self.f.names[0]
            wrong.write_bytes(b"swapped")
            with self.assertRaisesRegex(ValueError, "checksum mismatch"):
                delivery.deliver(self.repo, "authorize", work)
            self.assertFalse(self.f.store.keys())
            wrong.write_bytes((self.f.originals / wrong.name).read_bytes())
            delivery.deliver(self.repo, "authorize", work)
            with self.assertRaisesRegex(ReleaseError, "already consumed"):
                delivery.deliver(self.repo, "authorize", work)
        self.assertEqual(len(self.f.store.keys()), 1)

    def test_wrong_hub_cannot_be_sealed_or_approved_on_any_route(self) -> None:
        doc = json.loads(self.f.raw)
        first = TARGETS[0]
        self.assertEqual(first, "darwin-arm64")
        needs: dict[str, JsonData] = {}
        for index, target in enumerate(TARGETS, 101):
            measurement = {"run_id": 20, "run_attempt": 3, "harness_commit": "d" * 40,
                           "platforms": [p for p in doc["platforms"] if p["package"]["target"] == target],
                           "hubs": doc["hubs"] if target == first else [],
                           "peers": [p for p in doc["peers"] if p["target"] == target]}
            if target == first:
                mac = measurement
            path = self.f.root / f"{target}.zip"
            with ZipFile(path, "w") as archive:
                archive.writestr("measurement.json", canonical(measurement))
            meta = self.repo.artifact(index, f"measure-3-{target}", self.f.run, path)
            needs[target] = {"result": "success", "outputs": {"artifact_id": str(index), "digest": meta["digest"]}}
        sums = (self.f.originals / CHECKSUMS).read_bytes()
        for hub in doc["hubs"]:
            for field in ("hub_commit", "hub_tree"):
                with self.subTest(mode=hub["mode"], target=hub["target"], field=field), patch.dict(hub, {field: "d" * 40}):
                    path = self.repo.downloads[101]
                    with ZipFile(path, "w") as archive:
                        archive.writestr("measurement.json", canonical(mac))
                    meta = self.repo.artifact(101, f"measure-3-{first}", self.f.run, path)
                    needs[first]["outputs"]["digest"] = meta["digest"]
                    with patch.object(measure, "trusted_checkout", return_value=(20, 3, "d" * 40)), patch.dict(os.environ, self.env):
                        with self.assertRaisesRegex(ValueError, "Hub product source mismatch"):
                            measure.seal(self.repo, self.f.candidate, sums, needs)
                    self.f.upload(canonical(doc))
                    with self.assertRaisesRegex(ReleaseError, "acceptance measurements"):
                        self.f.stage()
        self.assertFalse(self.f.store.keys())

    def test_missing_skipped_or_failed_acceptance_gate_blocks_promotion(self) -> None:
        gate = self.f.jobs.pop()
        self.assertEqual(gate["name"], auth.OUTCOME)
        with self.assertRaises(ReleaseError):
            self.f.stage()
        self.f.jobs.append(gate)
        for entry in (gate, gate["steps"][0]):
            for state in ("failure", "skipped", "cancelled"):
                with patch.dict(entry, conclusion=state), self.assertRaises(ReleaseError):
                    self.f.stage()
        self.assertFalse(self.f.store.keys())

    def test_recovery_needs_the_original_private_binding(self) -> None:
        self.f.stage()
        self.f.approval.update(status="completed", conclusion="failure")
        job = self.repo.responses[f"{auth.ACTIONS}/runs/30/attempts/1/jobs?per_page=100"]["jobs"][0]
        job.update(status="completed", steps=[{**fixtures.SUCCESS, "name": "Authorize original payload", "completed_at": fixtures.STAMP}])
        run = self.repo.run(40, 1, 83, delivery.RECOVERY_PATH, "e" * 40, ())
        run.update(status="in_progress", actor=self.f.approval["actor"], triggering_actor=self.f.approval["triggering_actor"])
        env = dict(self.env, GITHUB_RUN_ID="40", GITHUB_WORKFLOW_REF=f"{REPOSITORY}/{delivery.RECOVERY_PATH}@refs/heads/main",
                   RECOVERY_WORKFLOW_ID="83", PROMOTION_RUN_ID="30", COMMIT=self.f.source.source_commit)
        with patch.dict(os.environ, env), patch.object(delivery.release_recovery, "read_command", return_value=self.f.published_metadata()):
            delivery.recovery(self.repo)
            for key, value in (("CHECKSUMS_SHA256", "0" * 64), ("COMMIT", "3" * 40), ("TAG", "v1.2.4")):
                with patch.dict(os.environ, {key: value}), self.assertRaises((ReleaseError, ValueError)):
                    delivery.recovery(self.repo)
            with patch.dict(job["steps"][0], conclusion="skipped"), self.assertRaises(ReleaseError):
                delivery.recovery(self.repo)
            with patch.object(release_claim, "aws_run", side_effect=FileNotFoundError), self.assertRaises(ReleaseError):
                delivery.recovery(self.repo)
        self.assertEqual(len(self.f.store.keys()), 1)

    def test_encrypted_private_channel_with_disjoint_filesystems(self) -> None:
        store: dict[str, bytes] = {}
        key = base64.b64encode(os.urandom(32)).decode()
        log = io.StringIO()
        code = "745-194"

        def exchange(cmd: list[str], *, input: bytes, cwd: Path, env: dict[str, str], **options: int | bool) -> subprocess.CompletedProcess[bytes]:
            self.assertTrue(cwd.is_dir() and options["capture_output"])
            self.assertNotIn("RELEASE_PAIRING_KEY", env)
            self.assertNotIn(code, str(cmd))
            self.assertNotIn(code.encode(), input)
            self.assertNotIn(key, str(cmd))
            self.assertEqual(cmd[:2], ["aws", "s3"])
            if cmd[2] == "rm":
                del store[cmd[3]]
            elif cmd[3] == "-":
                store[cmd[4]] = input
            elif cmd[3] not in store:
                return subprocess.CompletedProcess(cmd, 1, b"", b"404")
            else:
                return subprocess.CompletedProcess(cmd, 0, store[cmd[3]], b"")
            return subprocess.CompletedProcess(cmd, 0, b"", b"")

        devices = []
        for target in TARGETS:
            work = self.f.root / target
            work.mkdir()
            devices.append(relay.PairingRelay(work, "d" * 32, "private-transfer", "fixture", "fixture", key))
        hub, linux, windows = devices
        with patch.object(relay, "aws_run", side_effect=exchange), redirect_stdout(log), redirect_stderr(log):
            for i, remote in enumerate((linux, windows)):
                name = f"20-3-11-tsnet-{i}.ready"
                hub.send(name, {"code": code})
                self.assertEqual(remote.receive(name), {"code": code})
                packet = next(iter(store))
                store[packet] = store[packet][:-1] + bytes([store[packet][-1] ^ 1])
                with self.assertRaises(ReleaseError):
                    remote.receive(name)
                hub.remove(name)
            with self.assertRaisesRegex(ReleaseError, "Timed out"):
                linux.receive("old-attempt", timeout=0)
            with self.assertRaises(ReleaseError):
                relay.PairingRelay(self.f.root, "d" * 32, "", "", "", key)
        self.assertEqual(log.getvalue(), "")
        self.assertFalse(store)
        self.assertTrue(all(not list(device.work.iterdir()) for device in devices))
