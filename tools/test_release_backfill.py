"""Unit tests for tools/release_backfill.py."""

from __future__ import annotations

import hashlib
import json
import subprocess
import sys
import tempfile
import unittest
from collections.abc import Callable
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))

import r2_account_budget as budget
import release_backfill as recovery


def _manifest(tag: str, *, asset_size: int = 7, **overrides: budget.JsonData) -> dict[str, budget.JsonData]:
    base: dict[str, budget.JsonData] = {
        "tag_name": tag,
        "name": tag,
        "body": "Release notes\n",
        "html_url": f"https://github.com/evolocal/inferyard/releases/tag/{tag}",
        "draft": False,
        "prerelease": False,
        "published_at": "2027-01-01T00:00:00Z",
        "assets": [
            {
                "name": "SHA256SUMS",
                "browser_download_url": f"https://updates.evolocal.ai/releases/{tag}/SHA256SUMS",
                "fallback_download_url": f"https://github.com/evolocal/inferyard/releases/download/{tag}/SHA256SUMS",
                "size": asset_size,
            },
            {
                "name": "file",
                "browser_download_url": f"https://updates.evolocal.ai/releases/{tag}/file",
                "fallback_download_url": f"https://github.com/evolocal/inferyard/releases/download/{tag}/file",
                "size": asset_size,
            },
        ],
    }
    base.update(overrides)
    return base


def _git(repo: Path, *args: str) -> None:
    subprocess.run(["git", *args], cwd=repo, check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)


def _make_remote_reader(mapping: dict[str, bytes | None]) -> Callable[[str, str, str], bytes | None]:
    def reader(bucket: str, endpoint_url: str, key: str) -> bytes | None:
        _ = (bucket, endpoint_url)
        return mapping.get(key)

    return reader


def _make_history_reader(repo: Path) -> Callable[[str, str, Path | None], tuple[frozenset[str], frozenset[str]]]:
    real_fn = recovery._git_installer_history

    def reader(tag: str, key: str, repo_root: Path | None = None) -> tuple[frozenset[str], frozenset[str]]:
        _ = repo_root
        return real_fn(tag, key, repo_root=repo)

    return reader


class ReleaseBackfillTests(unittest.TestCase):
    def setUp(self) -> None:
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)

    def _seed_stage(
        self,
        tag: str = "v0.0.81",
        *,
        install_sh: bytes = b"#!/bin/sh\necho v81\n",
        install_ps1: bytes = b"Write-Host v81\r\n",
    ) -> Path:
        root = self.root / f"stage-{tag}"
        (root / "assets").mkdir(parents=True, exist_ok=True)
        for name in ("assets/SHA256SUMS", "assets/file"):
            (root / name).write_bytes(b"fixture")
        (root / "install.sh").write_bytes(install_sh)
        (root / "install.ps1").write_bytes(install_ps1)
        (root / "latest.json").write_text(json.dumps(_manifest(tag)), encoding="utf-8")
        return root

    def _seed_git_repo(self) -> tuple[Path, dict[str, bytes]]:
        repo = self.root / "repo"
        (repo / "scripts").mkdir(parents=True)
        _git(repo, "init", "-q")
        _git(repo, "config", "user.email", "test@example.com")
        _git(repo, "config", "user.name", "test")

        versions = {
            "sh_v80": b"#!/bin/sh\necho v80\n",
            "ps1_v80": b"Write-Host v80\n",
            "sh_v81": b"#!/bin/sh\necho v81\n",
            "ps1_v81_lf": b"Write-Host v81\nline2\n",
            "ps1_v81_crlf": b"Write-Host v81\r\nline2\r\n",
            "sh_main_hotfix": b"#!/bin/sh\necho hotfix-after-v81\n",
            "ps1_main_hotfix": b"Write-Host hotfix-after-v81\r\n",
        }
        (repo / "scripts/install.sh").write_bytes(versions["sh_v80"])
        (repo / "scripts/install.ps1").write_bytes(versions["ps1_v80"])
        _git(repo, "add", ".")
        _git(repo, "commit", "-q", "-m", "v0.0.80")
        _git(repo, "tag", "v0.0.80")

        (repo / "scripts/install.sh").write_bytes(versions["sh_v81"])
        (repo / "scripts/install.ps1").write_bytes(versions["ps1_v81_lf"])
        _git(repo, "add", ".")
        _git(repo, "commit", "-q", "-m", "v0.0.81")
        _git(repo, "tag", "v0.0.81")

        (repo / "scripts/install.sh").write_bytes(versions["sh_main_hotfix"])
        (repo / "scripts/install.ps1").write_bytes(versions["ps1_main_hotfix"])
        _git(repo, "add", ".")
        _git(repo, "commit", "-q", "-m", "independent installer hotfix")
        return repo, versions

    def test_publish_requires_explicit_apply_and_rechecks_account_limit(self) -> None:
        root = self._seed_stage("v0.0.81")
        gh_out = self.root / "gh_output.txt"
        argv = ["--tag", "v0.0.81", "--out", str(root), "--github-output", str(gh_out)]
        with patch.dict("os.environ", R2_ACCOUNT_ID="account", R2_BUCKET="example"), \
             patch.object(budget, "read_s3_json_object", return_value=_manifest("v0.0.80")) as latest, \
             patch.object(budget, "list_bucket_objects", return_value=[]), \
             patch.object(recovery, "read_remote_bytes", return_value=None), \
             patch.object(recovery.publisher, "publish_upload_plan", return_value=0) as publish:
            self.assertEqual(recovery.main(argv), 0)
            self.assertTrue(publish.call_args.kwargs["dry_run"])
            self.assertIn("already_complete=false", gh_out.read_text(encoding="utf-8"))
            publish.reset_mock()

            for bad_remote in (None, {"tag_name": "bad"}, _manifest("v0.0.82")):
                latest.return_value = bad_remote
                with self.subTest(remote=bad_remote), self.assertRaises(ValueError):
                    recovery.main([*argv, "--apply"])
            publish.assert_not_called()

            latest.return_value = _manifest("v0.0.80")
            publish.return_value = 1
            self.assertEqual(recovery.main([*argv, "--apply"]), 1)
            self.assertFalse(publish.call_args.kwargs["dry_run"])
            self.assertTrue(publish.call_args.kwargs["resume"])
            self.assertTrue(publish.call_args.kwargs["enforce_account_budget"])
            self.assertEqual(publish.call_args.kwargs["keep_releases"], 0)

    def test_complete_equal_version_performs_zero_writes_including_eol_and_newer_installer(self) -> None:
        repo, versions = self._seed_git_repo()
        root = self._seed_stage(
            "v0.0.81",
            install_sh=versions["sh_v81"],
            install_ps1=versions["ps1_v81_crlf"],
        )
        gh_out = self.root / "gh_output.txt"
        fixture_sha = hashlib.sha256(b"fixture").hexdigest()
        remote_latest = _manifest("v0.0.81", body="Release notes\r\n", published_at="2027-01-01T00:00:04Z")

        remote_installers = {
            "install.sh": versions["sh_main_hotfix"],
            "install.ps1": versions["ps1_v81_lf"],
        }

        with patch.dict("os.environ", R2_ACCOUNT_ID="account", R2_BUCKET="example"), \
             patch.object(budget, "read_s3_json_object", return_value=remote_latest), \
             patch.object(budget, "list_bucket_objects", return_value=[
                 budget.S3Object("releases/v0.0.81/file", 7),
                 budget.S3Object("releases/v0.0.81/SHA256SUMS", 7),
             ]), \
             patch.object(recovery, "remote_digest", return_value=fixture_sha), \
             patch.object(recovery, "read_remote_bytes", side_effect=_make_remote_reader(remote_installers)), \
             patch.object(recovery, "_git_installer_history", side_effect=_make_history_reader(repo)), \
             patch.object(recovery.publisher, "publish_upload_plan") as publish:
            rc = recovery.main(["--tag", "v0.0.81", "--out", str(root), "--apply", "--github-output", str(gh_out)])
        self.assertEqual(rc, 0)
        publish.assert_not_called()
        outputs = gh_out.read_text(encoding="utf-8")
        self.assertIn("already_complete=true", outputs)
        self.assertIn("pending_uploads=0", outputs)

    def test_real_git_history_preserves_independent_installer_and_eol_and_upgrades_older(self) -> None:
        repo, versions = self._seed_git_repo()
        root = self._seed_stage(
            "v0.0.81",
            install_sh=versions["sh_v81"],
            install_ps1=versions["ps1_v81_crlf"],
        )

        with self.subTest(case="upgrade_preserves_hotfix_and_skips_eol_only_diff"):
            remote_installers: dict[str, bytes | None] = {
                "install.sh": versions["sh_main_hotfix"],
                "install.ps1": versions["ps1_v81_lf"],
            }
            with patch.object(budget, "read_s3_json_object", return_value=_manifest("v0.0.80")), \
                 patch.object(budget, "list_bucket_objects", return_value=[]), \
                 patch.object(recovery, "read_remote_bytes", side_effect=_make_remote_reader(remote_installers)):
                plan, complete = recovery.plan_backfill(
                    bucket="example", endpoint_url="https://example.org", tag="v0.0.81", root=root, repo_root=repo
                )
            self.assertFalse(complete)
            self.assertEqual(
                [spec.key for spec in plan],
                ["releases/v0.0.81/file", "releases/v0.0.81/SHA256SUMS", "latest.json"],
            )

        with self.subTest(case="upgrade_replaces_stale_v80_installer_and_missing_ps1"):
            remote_installers = {
                "install.sh": versions["sh_v80"],
                "install.ps1": None,
            }
            with patch.object(budget, "read_s3_json_object", return_value=_manifest("v0.0.80")), \
                 patch.object(budget, "list_bucket_objects", return_value=[]), \
                 patch.object(recovery, "read_remote_bytes", side_effect=_make_remote_reader(remote_installers)):
                plan, complete = recovery.plan_backfill(
                    bucket="example", endpoint_url="https://example.org", tag="v0.0.81", root=root, repo_root=repo
                )
            self.assertFalse(complete)
            self.assertEqual(
                [spec.key for spec in plan],
                ["releases/v0.0.81/file", "releases/v0.0.81/SHA256SUMS", "install.sh", "install.ps1", "latest.json"],
            )

        with self.subTest(case="upgrade_preserves_post_checkout_unknown_non_ancestor_installer"):
            remote_installers = {
                "install.sh": b"#!/bin/sh\necho landed-after-checkout\n",
                "install.ps1": b"   \r\n",
            }
            with patch.object(budget, "read_s3_json_object", return_value=_manifest("v0.0.80")), \
                 patch.object(budget, "list_bucket_objects", return_value=[]), \
                 patch.object(recovery, "read_remote_bytes", side_effect=_make_remote_reader(remote_installers)):
                plan, complete = recovery.plan_backfill(
                    bucket="example", endpoint_url="https://example.org", tag="v0.0.81", root=root, repo_root=repo
                )
            self.assertFalse(complete)
            self.assertEqual(
                [spec.key for spec in plan],
                ["releases/v0.0.81/file", "releases/v0.0.81/SHA256SUMS", "install.ps1", "latest.json"],
            )

        with self.subTest(case="equal_version_zero_writes_with_real_git_repo"):
            fixture_sha = hashlib.sha256(b"fixture").hexdigest()
            remote_installers = {
                "install.sh": versions["sh_main_hotfix"],
                "install.ps1": versions["ps1_v81_lf"],
            }
            with patch.object(budget, "read_s3_json_object", return_value=_manifest("v0.0.81")), \
                 patch.object(budget, "list_bucket_objects", return_value=[
                     budget.S3Object("releases/v0.0.81/file", 7),
                     budget.S3Object("releases/v0.0.81/SHA256SUMS", 7),
                 ]), \
                 patch.object(recovery, "remote_digest", return_value=fixture_sha), \
                 patch.object(recovery, "read_remote_bytes", side_effect=_make_remote_reader(remote_installers)):
                plan, complete = recovery.plan_backfill(
                    bucket="example", endpoint_url="https://example.org", tag="v0.0.81", root=root, repo_root=repo
                )
            self.assertTrue(complete)
            self.assertEqual(plan, [])

    def test_equal_version_backfills_only_missing_items_and_rejects_conflicts(self) -> None:
        root = self._seed_stage("v0.0.81")
        fixture_sha = hashlib.sha256(b"fixture").hexdigest()

        with self.subTest(case="missing_immutable_and_installer"):
            remote_installers: dict[str, bytes | None] = {
                "install.sh": None,
                "install.ps1": b"Write-Host v81\n",
            }
            with patch.dict("os.environ", R2_ACCOUNT_ID="account", R2_BUCKET="example"), \
                 patch.object(budget, "read_s3_json_object", return_value=_manifest("v0.0.81")), \
                 patch.object(budget, "list_bucket_objects", return_value=[
                     budget.S3Object("releases/v0.0.81/SHA256SUMS", 7),
                 ]), \
                 patch.object(recovery, "remote_digest", return_value=fixture_sha), \
                 patch.object(recovery, "read_remote_bytes", side_effect=_make_remote_reader(remote_installers)), \
                 patch.object(recovery.publisher, "publish_upload_plan", return_value=0) as publish:
                rc = recovery.main(["--tag", "v0.0.81", "--out", str(root), "--apply"])
            self.assertEqual(rc, 0)
            uploaded_keys = [spec.key for spec in publish.call_args.args[0]]
            self.assertEqual(uploaded_keys, ["releases/v0.0.81/file", "install.sh"])
            self.assertEqual(publish.call_args.kwargs["keep_releases"], 0)

        for label, bad_manifest in (
            ("wrong_size", _manifest("v0.0.81", asset_size=99)),
            ("draft_true", _manifest("v0.0.81", draft=True)),
            ("prerelease_true", _manifest("v0.0.81", prerelease=True)),
            ("wrong_html_url", _manifest("v0.0.81", html_url="https://example.invalid/bad")),
            ("empty_body", _manifest("v0.0.81", body="   ")),
            ("naive_published_at", _manifest("v0.0.81", published_at="2027-01-01T00:00:00")),
        ):
            with self.subTest(conflict=label), \
                 patch.dict("os.environ", R2_ACCOUNT_ID="account", R2_BUCKET="example"), \
                 patch.object(budget, "read_s3_json_object", return_value=bad_manifest), \
                 patch.object(budget, "list_bucket_objects", return_value=[
                     budget.S3Object("releases/v0.0.81/file", 7),
                     budget.S3Object("releases/v0.0.81/SHA256SUMS", 7),
                 ]), \
                 patch.object(recovery, "remote_digest", return_value=fixture_sha), \
                 patch.object(recovery.publisher, "publish_upload_plan") as publish:
                with self.assertRaises(ValueError):
                    recovery.main(["--tag", "v0.0.81", "--out", str(root), "--apply"])
                publish.assert_not_called()

    def test_partial_release_is_verified_and_only_missing_files_are_charged(self) -> None:
        payload = self.root / "archive"
        payload.write_bytes(b"published")
        key = "releases/v0.0.81/archive"
        existing = budget.S3Object(key, 9)
        spec = recovery.publisher.UploadSpec(payload, key, "binary", "immutable")
        marker = recovery.publisher.UploadSpec(payload, "latest.json", "json", "mutable")
        with patch.object(budget, "list_bucket_objects", return_value=[existing]), \
             patch.object(recovery, "remote_digest", return_value=hashlib.sha256(b"published").hexdigest()) as digest:
            args = ("example", "https://example.org", "v0.0.81", [spec, marker])
            self.assertEqual(recovery.pending_uploads(*args), [marker])
            digest.return_value = "0" * 64
            with self.assertRaises(ValueError):
                recovery.pending_uploads(*args)

        with patch.object(
            budget,
            "list_bucket_objects",
            return_value=[existing, budget.S3Object("releases/v0.0.81/unexpected.bin", 4)],
        ), patch.object(recovery, "remote_digest", return_value=hashlib.sha256(b"published").hexdigest()):
            with self.assertRaises(ValueError):
                recovery.pending_uploads("example", "https://example.org", "v0.0.81", [spec, marker])

    def test_peak_counts_temporary_copy_but_not_overwritten_bytes_twice(self) -> None:
        plan: list[recovery.publisher.UploadSpec] = []
        objects: list[budget.S3Object] = []
        for name in ("install.sh", "install.ps1", "latest.json"):
            path = self.root / name
            path.write_bytes(b"a" * 20)
            plan.append(recovery.publisher.UploadSpec(path, name, "text", "mutable"))
            objects.append(budget.S3Object(name, 20))
        with patch.object(budget, "list_bucket_objects", return_value=objects):
            self.assertEqual(recovery.publisher.peak_upload_bytes(plan, "example", "https://example.org"), 20)
            objects.pop(0)
            self.assertEqual(recovery.publisher.peak_upload_bytes(plan, "example", "https://example.org"), 40)


if __name__ == "__main__":
    unittest.main()
