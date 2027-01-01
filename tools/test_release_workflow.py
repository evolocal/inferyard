from __future__ import annotations

import contextlib
import hashlib
import io
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from dataclasses import asdict
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import release
import release_workflow as workflow
from release_files import ReleaseError
from release_identity import CandidateRef
from release_r2_smoke import required_binary_assets
from release_source import ReleaseSource
from test_release import GitHub, _git, _init_repo_with_remote
from test_release_verify_gate import _extract_job_block
from test_workflow_sparse_checkout import _copy_sparse_entries, _parse_sparse_checkouts


class WorkflowSourceTests(unittest.TestCase):
    def setUp(self) -> None:
        self.work, _ = _init_repo_with_remote(Path(self.enterContext(tempfile.TemporaryDirectory())))
        self.github = GitHub(self.work)
        (self.work / "studio/VERSION").write_text("0.0.8\n")
        (self.work / "CHANGELOG.md").write_text("## 0.0.8\n\n- Candidate\n")
        _git(self.work, "commit", "-am", "release")
        self.product = _git(self.work, "rev-parse", "HEAD")
        self.github.pull_requests[123] = [{"state": "MERGED", "mergeCommit": {"oid": self.product}}]
        _git(self.work, "commit", "--allow-empty", "-m", "workflow change")
        _git(self.work, "push", "origin", "main")
        self.trusted = _git(self.work, "rev-parse", "HEAD")
        self.env = {
            "GITHUB_SHA": self.trusted, "GITHUB_WORKFLOW_SHA": self.trusted, "GITHUB_REF": "refs/heads/main",
            "GITHUB_WORKFLOW_REF": "evolocal/inferyard/.github/workflows/release.yml@refs/heads/main",
            "GITHUB_REPOSITORY": "evolocal/inferyard", "GITHUB_REPOSITORY_ID": "1409506294",
            "GITHUB_EVENT_NAME": "workflow_dispatch", "GITHUB_REF_PROTECTED": "true", "GITHUB_RUN_ID": "17",
            "GITHUB_RUN_ATTEMPT": "2", "VERSION": "0.0.8", "VERSION_PR": "123", "SOURCE_COMMIT": self.product,
        }
        self.run = {"id": 17, "workflow_id": 424987017, "path": ".github/workflows/release.yml", "run_attempt": 2,
                    "event": "workflow_dispatch", "head_branch": "main", "head_sha": self.trusted}

    def test_only_protected_workflow_can_resolve_the_merged_source(self) -> None:
        with patch("subprocess.run", side_effect=self.github), patch.object(workflow, "_github", return_value=self.run):
            source = workflow.dispatch_source(self.work, self.env)
            self.assertEqual(source.source_commit, self.product)
            self.assertNotEqual(source.source_commit, self.trusted)
            for key, value in (("GITHUB_REF", "refs/tags/v0.0.8"), ("GITHUB_REF", "refs/heads/topic"),
                               ("GITHUB_EVENT_NAME", "push"), ("GITHUB_REPOSITORY_ID", "23"),
                               ("GITHUB_REF_PROTECTED", "false"), ("GITHUB_WORKFLOW_SHA", self.product),
                               ("GITHUB_RUN_ATTEMPT", "3"), ("SOURCE_COMMIT", self.trusted), ("VERSION", "0.0.9")):
                with self.subTest(field=key), self.assertRaises(ReleaseError):
                    workflow.dispatch_source(self.work, self.env | {key: value})
            legacy = {k: v for k, v in self.env.items() if k.startswith("GITHUB_")}
            with self.assertRaisesRegex(ReleaseError, "--resume"):
                workflow.dispatch_source(self.work, legacy | {"CANDIDATE_ONLY": "true"})
            self.github.releases.append(self.github.public("0.0.8", self.product))
            with self.assertRaisesRegex(ReleaseError, "recovery"):
                workflow.dispatch_source(self.work, self.env)

    def test_cli_dispatch_pins_all_inputs_and_public_resume_never_dispatches(self) -> None:
        args = release.build_parser().parse_args(["0.0.8", "--resume", "123", "--build-candidate"])
        with (patch("subprocess.run", side_effect=self.github), contextlib.redirect_stdout(io.StringIO()) as output,
              contextlib.redirect_stderr(io.StringIO()) as status):
            release.run_release(args, root=self.work)
        self.assertIn("/actions/runs/17", status.getvalue())
        self.assertEqual(json.loads(output.getvalue())["source_commit"], self.product)
        commands = [cmd for cmd in self.github.calls if cmd[:3] == ["gh", "workflow", "run"]]
        self.assertEqual(commands, [["gh", "workflow", "run", "release.yml", "--repo", "github.com/evolocal/inferyard",
                                     "--ref", "main", "-f", "version=0.0.8", "-f", "version_pr=123", "-f", f"source_commit={self.product}"]])
        _git(self.work, "tag", "v0.0.8", self.product)
        _git(self.work, "push", "origin", "refs/tags/v0.0.8")
        self.github.releases.append(self.github.public("0.0.8", self.product))
        self.github.calls.clear()
        with patch("subprocess.run", side_effect=self.github), contextlib.redirect_stdout(io.StringIO()) as output:
            release.run_release(args, root=self.work)
        self.assertEqual(json.loads(output.getvalue())["state"], "public")
        self.assertFalse(any(cmd[:2] == ["gh", "workflow"] for cmd in self.github.calls))

    def test_actual_graph_separates_product_from_control_and_rejects_legacy_inputs(self) -> None:
        text = (Path(__file__).resolve().parents[1] / ".github/workflows/release.yml").read_text()
        entry = text.split("permissions:", 1)[0]
        for old in ("  push:", "candidate_only:", "draft:", "publish:"):
            self.assertNotIn(old, entry)
        for key in ("version", "version_pr", "source_commit"):
            self.assertIn("required: true", "\n".join(entry.split(f"      {key}:\n")[1].splitlines()[:3]))
        self.assertNotIn("contents: write", text)
        metadata = _extract_job_block(text, "metadata")
        self.assertIn("github.ref == 'refs/heads/main'", metadata)
        self.assertIn("github.ref_protected", metadata)
        self.assertIn("tools/release_workflow.py resolve", metadata)
        build = _extract_job_block(text, "studio")
        self.assertIn("ref: ${{ needs.metadata.outputs.source_commit }}", build)
        self.assertNotIn("github.sha", build)
        self.assertNotIn(" ../tools/", build)
        self.assertIn("../../tools/verify_windows_installer.ps1", build)
        self.assertLess(build.index("id: notarize"), build.index("id: dmg"))
        self.assertLess(build.index("id: dmg"), build.index("release_workflow.py receipt"))
        self.assertLess(build.index("release_workflow.py receipt"), build.index("Detach macOS DMG"))
        bundle = _extract_job_block(text, "candidate-bundle")
        self.assertIn("studio-dist-${{ github.run_attempt }}-*", bundle)
        self.assertIn("steps.bundle.outputs.artifact-id", bundle)
        self.assertIn("steps.bundle.outputs.artifact-digest", bundle)
        self.assertLess(bundle.index("release_workflow.py assemble"), bundle.index("id: bundle"))
        self.assertLess(bundle.index("id: bundle"), bundle.index("release_workflow.py reference"))
        self.assertNotIn("secrets.", bundle)
        self.assertNotIn("gh release create", text)
        self.assertNotIn("secrets.R2_", text)
        promote = (Path(__file__).resolve().parents[1] / ".github/workflows/promote-release.yml").read_text()
        self.assertIn("--verify-tag", _extract_job_block(promote, "github-release"))


class CandidateReceiptTests(unittest.TestCase):
    def setUp(self) -> None:
        self.root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.source = ReleaseSource("1.2.3", 12, "a" * 40, "a" * 40, "b" * 40)
        self.env = {"GITHUB_WORKFLOW_SHA": "c" * 40, "GITHUB_REPOSITORY_ID": "1409506294",
                    "GITHUB_RUN_ID": "17", "GITHUB_RUN_ATTEMPT": "2", "MOUNT_POINT": str(self.root / "mnt"),
                    "SIGNING_ENABLED": "true", "NOTARIZE_RESULT": "success", "DMG_RESULT": "success"}
        self.app = self.root / "mnt/InferYard Studio.app"
        self.bin = self.app / "Contents/MacOS"
        self.bin.mkdir(parents=True)
        for target in workflow.common.TARGETS:
            self.seed(target)

    def seed(self, target: str) -> None:
        directory = self.root / f"studio/dist/studio-{target}"
        directory.mkdir(parents=True)
        platform, arch = target.split("-")
        for name in required_binary_assets(self.source.version):
            if f"-{platform}-" in name:
                (directory / name).write_bytes(name.encode())
        archive = workflow.common.archive_name(self.source.version, target)
        receipt = {
            "kind": "studio-package.v1", "version": "1.2.3", "source_commit": self.source.source_commit,
            "source_dirty": False, "target": target, "archive": workflow.common.file_record(archive, archive.encode()),
            "build_info": {"goos": platform, "goarch": arch, "go_version": "go1.27.3", "vcs_time": "now",
                           "vcs_modified": False, "vcs_revision": self.source.source_commit, "tags": ["release", "mygo_noinspector"]},
        }
        for key, name in (("binary", workflow.common.executable_name(target)),
                          ("cli_binary", workflow.common.packaged_cli_relpath(target)),
                          ("daemon_binary", workflow.common.packaged_daemon_relpath(target))):
            if platform == "darwin":
                name = f"InferYard Studio.app/Contents/MacOS/{Path(name).name}"
                (self.bin / Path(name).name).write_bytes(key.encode())
                (directory / archive).write_bytes(b"stapled")
            receipt[key] = workflow.common.file_record(f"inferyard-studio-v1.2.3-{target}/{name}", key.encode())
        (directory / f"studio-package-{target}.json").write_text(json.dumps(receipt))

    def go(self, cmd: list[str], **kwargs: bool) -> subprocess.CompletedProcess[str]:
        self.assertTrue(kwargs["check"])
        self.assertEqual(cmd[:4], ["go", "version", "-m", "-json"])
        platform, arch = Path(cmd[-1]).name.removesuffix(".exe").split("-")[-2:]
        settings = {"GOOS": platform, "GOARCH": arch, "vcs.revision": self.source.source_commit, "vcs.modified": "false"}
        doc = {"Settings": [{"Key": key, "Value": value} for key, value in settings.items()]}
        return subprocess.CompletedProcess(cmd, 0, json.dumps(doc))

    def stage(self) -> None:
        for target in workflow.common.TARGETS:
            with patch("subprocess.run", side_effect=self.go):
                workflow.record_package(self.root, self.source, self.env | {"TARGET": target})
            directory = self.root / f"studio/dist/studio-{target}"
            destination = self.root / f"incoming/studio-dist-2-{target}"
            destination.mkdir(parents=True)
            for path in directory.iterdir():
                if not path.name.startswith("studio-package-"):
                    shutil.copy(path, destination)

    def test_stapled_bytes_and_mounted_app_reach_external_reference(self) -> None:
        self.stage()
        repo = Path(__file__).resolve().parents[1]
        blocks = _parse_sparse_checkouts(repo / ".github/workflows/release.yml")
        entries = next(paths for job, paths, _ in blocks if job == "candidate-bundle")
        _copy_sparse_entries(repo, entries, self.root)
        proc = subprocess.run([sys.executable, "tools/release_workflow.py", "assemble"], cwd=self.root,
                              env={**os.environ, **self.env, "SOURCE_JSON": json.dumps(asdict(self.source))},
                              capture_output=True, text=True)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        files = {p.name for p in (self.root / "release-assets").iterdir()}
        self.assertEqual(files, {*required_binary_assets("1.2.3"), "candidate-manifest.json", "SHA256SUMS"})
        doc = json.loads((self.root / "release-assets/candidate-manifest.json").read_text())
        package = doc["packages"][0]
        self.assertEqual(package["archive_sha256"], hashlib.sha256(b"stapled").hexdigest())
        self.assertEqual(package["studio_sha256"], hashlib.sha256(b"binary").hexdigest())
        self.assertEqual(package["app_sha256"], workflow.app_digest(self.app))
        self.assertNotIn("artifact_id", doc)
        artifact = {"id": 81, "digest": "sha256:" + "d" * 64, "name": "release-candidate-2", "expired": False,
                    "workflow_run": {"id": 17, "head_sha": "c" * 40, "repository_id": 1409506294, "head_repository_id": 1409506294}}
        upload = {"ARTIFACT_ID": "81", "ARTIFACT_DIGEST": "d" * 64}
        with patch.object(workflow, "_github", return_value=artifact):
            ref = workflow.uploaded_reference(self.root, upload)
            self.assertEqual(CandidateRef.from_dict(asdict(ref)), ref)
            self.assertEqual(asdict(ref.build.packages[0]), package)
            with self.assertRaises(ReleaseError):
                workflow.uploaded_reference(self.root, upload | {"ARTIFACT_ID": "82"})

    def test_signing_and_embedded_identity_must_be_observed(self) -> None:
        env = self.env | {"TARGET": "darwin-arm64"}
        for key in ("SIGNING_ENABLED", "NOTARIZE_RESULT", "DMG_RESULT"):
            with self.subTest(key=key), self.assertRaises(ReleaseError):
                workflow.record_package(self.root, self.source, env | {key: "skipped"})
        (self.bin / "inferyard-studio").write_bytes(b"different")
        with self.assertRaisesRegex(ReleaseError, "Mounted"):
            workflow.record_package(self.root, self.source, env)

    def test_wrong_attempt_and_wrong_package_are_rejected(self) -> None:
        self.stage()
        receipt = self.root / "incoming/studio-dist-2-darwin-arm64/receipt.json"
        doc = json.loads(receipt.read_text())
        receipt.write_text(json.dumps(doc | {"run_attempt": 1}))
        with self.assertRaisesRegex(ReleaseError, "Stale"):
            workflow.assemble(self.root, self.source, self.env)
        (self.root / "release-assets").rmdir()
        receipt.write_text(json.dumps(doc))
        (receipt.parent / "inferyard-studio-v1.2.3-darwin-arm64.dmg").write_bytes(b"swapped")
        with self.assertRaisesRegex(ReleaseError, "Package digest"):
            workflow.assemble(self.root, self.source, self.env)
