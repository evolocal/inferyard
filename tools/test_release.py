"""Unit and temp-git integration tests for tools/release.py and tools/release_files.py."""

from __future__ import annotations

import argparse
import contextlib
import io
import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import release


def _git(cwd: Path, *args: str) -> str:
    return subprocess.run(["git", *args], cwd=cwd, check=True, text=True, capture_output=True).stdout.strip()


def _init_repo_with_remote(root: Path) -> tuple[Path, Path]:
    origin, work = root / "origin.git", root / "work"
    subprocess.run(["git", "init", "--bare", "-b", "main", str(origin)], check=True, capture_output=True)
    subprocess.run(["git", "clone", str(origin), str(work)], check=True, capture_output=True)
    _git(work, "config", "user.name", "Tester")
    _git(work, "config", "user.email", "tester@example.invalid")

    (work / "studio").mkdir(parents=True)
    (work / "studio/VERSION").write_text("0.0.7\n", encoding="utf-8")
    (work / "CHANGELOG.md").write_text("# Changelog\n\n## 0.0.7\n\n- Initial\n", encoding="utf-8")
    _git(work, "add", ".")
    _git(work, "commit", "-m", "chore(release): prepare v0.0.7")
    _git(work, "tag", "-a", "v0.0.7", "-m", "Release v0.0.7")
    _git(work, "push", "-u", "origin", "main", "--tags")

    (work / "README.md").write_text("hello\n", encoding="utf-8")
    _git(work, "add", "README.md")
    _git(work, "commit", "-m", "feat: add fast widget (#171)")
    _git(work, "push", "origin", "main")
    return work, origin


class SemverAndFileUpdateTests(unittest.TestCase):
    def test_compute_next_version_bumps_and_rejects_invalid(self) -> None:
        self.assertEqual(release.compute_next_version("0.0.7", "patch"), "0.0.8")
        self.assertEqual(release.compute_next_version("0.0.7", "minor"), "0.1.0")
        self.assertEqual(release.compute_next_version("0.0.7", "major"), "1.0.0")
        self.assertEqual(release.compute_next_version("0.0.7", "0.2.3"), "0.2.3")
        for bad in ("v0.0.8", "0.0.8-rc.1", "0.0", "0.0.7", "0.0.6", "abc"):
            with self.subTest(bad=bad), self.assertRaises(release.ReleaseError):
                release.compute_next_version("0.0.7", bad)

    def test_read_versions_rejects_missing_and_invalid_studio_version(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            with self.assertRaises(release.ReleaseError) as ctx:
                release.read_versions(root)
            self.assertEqual(str(ctx.exception), "Missing version file: studio/VERSION")

            (root / "studio").mkdir(parents=True)
            for bad in ("", "\n", "v0.0.7\n", "0.0.7\n0.0.8\n"):
                (root / "studio/VERSION").write_text(bad, encoding="utf-8")
                with self.subTest(bad=bad), self.assertRaises(release.ReleaseError) as ctx:
                    release.read_versions(root)
                self.assertIn("studio/VERSION", str(ctx.exception))

            (root / "studio/VERSION").write_text("0.0.7\n", encoding="utf-8")
            self.assertEqual(release.read_versions(root), {"studio/VERSION": "0.0.7"})
            self.assertEqual(release.resolve_current_version(root), "0.0.7")

    def test_changelog_formatting_and_prepending(self) -> None:
        bullets = release.format_changelog_bullets(
            ["chore(release): prepare v0.0.7", "  ", "feat: alpha", "fix: beta"]
        )
        self.assertEqual(bullets, ["- feat: alpha", "- fix: beta"])
        self.assertEqual(
            release.format_changelog_bullets(["ignored"], [" - custom one ", "• custom two"]),
            ["- custom one", "- custom two"],
        )
        updated = release.prepend_changelog("# Changelog\n\n## 0.0.7\n\n- Old\n", "0.0.8", bullets)
        self.assertTrue(updated.startswith("# Changelog\n\n## 0.0.8\n\n- feat: alpha\n- fix: beta\n\n## 0.0.7"))
        with self.assertRaises(release.ReleaseError) as dup_ctx:
            release.prepend_changelog(updated, "0.0.8", bullets)
        self.assertIn("CHANGELOG.md", str(dup_ctx.exception))
        with self.assertRaises(release.ReleaseError):
            release.prepend_changelog("# Changelog\n", "0.0.9", [])


class ReleaseWorkflowIntegrationTests(unittest.TestCase):
    def _args(
        self,
        target: str | None,
        *,
        dry_run: bool = False,
        prepare_only: bool = False,
        notes: list[str] | None = None,
        no_check: bool = False,
        wait_pr_checks: bool = False,
        no_watch: bool = False,
    ) -> argparse.Namespace:
        return argparse.Namespace(
            target=target,
            dry_run=dry_run,
            prepare_only=prepare_only,
            notes=notes,
            no_check=no_check,
            wait_pr_checks=wait_pr_checks,
            no_watch=no_watch,
        )

    def test_no_args_and_dry_run_do_not_mutate_repo(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            work, _ = _init_repo_with_remote(Path(tmp))
            before_head = _git(work, "rev-parse", "HEAD")

            buf = io.StringIO()
            with contextlib.redirect_stdout(buf):
                self.assertEqual(release.run_release(self._args(None), root=work), 0)
            self.assertIn("Current version: 0.0.7", buf.getvalue())
            self.assertIn("Pending commits since v0.0.7: 1", buf.getvalue())

            buf = io.StringIO()
            with mock.patch("shutil.which", return_value="/usr/bin/mock"), contextlib.redirect_stdout(buf):
                self.assertEqual(release.run_release(self._args("patch", dry_run=True), root=work), 0)
            self.assertIn("Dry run: 0.0.7 -> 0.0.8", buf.getvalue())
            self.assertIn("- feat: add fast widget (#171)", buf.getvalue())
            self.assertEqual(_git(work, "rev-parse", "HEAD"), before_head)
            self.assertEqual(release.resolve_current_version(work), "0.0.7")

    def test_prepare_only_commits_on_release_branch_without_pushing(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            work, origin = _init_repo_with_remote(Path(tmp))
            main_head = _git(work, "rev-parse", "HEAD")
            with (
                mock.patch("shutil.which", return_value="/usr/bin/mock"),
                mock.patch.object(release, "run_local_checks") as mock_checks,
                contextlib.redirect_stdout(io.StringIO()),
            ):
                rc = release.run_release(self._args("patch", prepare_only=True), root=work)
            self.assertEqual(rc, 0)
            mock_checks.assert_called_once_with(work)
            self.assertEqual(_git(work, "rev-parse", "--abbrev-ref", "HEAD"), "chore/release-v0.0.8")
            self.assertEqual(_git(work, "log", "-1", "--pretty=format:%s"), "chore(release): prepare v0.0.8")
            self.assertEqual((work / "studio/VERSION").read_text(encoding="utf-8"), "0.0.8\n")
            self.assertIn("## 0.0.8", (work / "CHANGELOG.md").read_text(encoding="utf-8"))
            self.assertEqual(_git(work, "rev-parse", "main"), main_head)
            self.assertEqual(_git(origin, "ls-remote", "--heads", ".", "chore/release-v0.0.8"), "")

    def test_full_pr_merge_tag_push_flow(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            work, origin = _init_repo_with_remote(tmp_path)
            real_run, state = subprocess.run, {}

            def fake_run(
                args: list[str], **kw: Path | str | int | bool | None
            ) -> subprocess.CompletedProcess[str] | subprocess.CompletedProcess[bytes]:
                if args and args[0] == "gh":
                    sub = args[1:3]
                    if sub == ["auth", "status"]:
                        return subprocess.CompletedProcess(args, 0, stdout="", stderr="")
                    if sub == ["pr", "create"]:
                        return subprocess.CompletedProcess(args, 0, stdout="https://github.com/o/r/pull/172\n", stderr="")
                    if sub == ["pr", "merge"]:
                        sim = tmp_path / "sim"
                        real_run(["git", "clone", "-b", "main", str(origin), str(sim)], check=True, capture_output=True)
                        _git(sim, "config", "user.name", "GitHub")
                        _git(sim, "config", "user.email", "noreply@github.com")
                        _git(sim, "merge", "--squash", "origin/chore/release-v0.0.8")
                        _git(sim, "commit", "-m", "chore(release): prepare v0.0.8 (#172)")
                        _git(sim, "push", "origin", "main")
                        _git(sim, "push", "origin", "--delete", "chore/release-v0.0.8")
                        state["merge_sha"] = _git(sim, "rev-parse", "HEAD")
                        return subprocess.CompletedProcess(args, 0, stdout="", stderr="")
                    if sub == ["pr", "view"]:
                        return subprocess.CompletedProcess(args, 0, stdout=state["merge_sha"] + "\n", stderr="")
                    if sub == ["run", "list"]:
                        payload = json.dumps([{"databaseId": 999, "headSha": state["merge_sha"], "event": "push"}])
                        return subprocess.CompletedProcess(args, 0, stdout=payload, stderr="")
                    if sub == ["run", "watch"]:
                        state["watched"] = args[3]
                        return subprocess.CompletedProcess(args, 0, stdout="", stderr="")
                return real_run(args, **kw)

            buf = io.StringIO()
            with (
                mock.patch("shutil.which", return_value="/usr/bin/mock"),
                mock.patch("subprocess.run", side_effect=fake_run),
                mock.patch.object(release, "run_local_checks"),
                contextlib.redirect_stdout(buf),
            ):
                rc = release.run_release(self._args("patch"), root=work)
            self.assertEqual(rc, 0)
            self.assertNotIn("PyPI", buf.getvalue())
            self.assertEqual(state.get("watched"), "999")
            self.assertEqual(_git(work, "rev-parse", "--abbrev-ref", "HEAD"), "main")
            self.assertEqual(_git(origin, "rev-parse", "v0.0.8^{commit}"), state["merge_sha"])
            self.assertEqual((work / "studio/VERSION").read_text(encoding="utf-8"), "0.0.8\n")
            self.assertEqual(_git(work, "branch", "--list", "chore/release-v0.0.8"), "")

    def test_guardrails_reject_dirty_non_main_existing_tag_and_merge_mismatch(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            work, _ = _init_repo_with_remote(Path(tmp))
            (work / "dirty.txt").write_text("x\n", encoding="utf-8")
            with mock.patch("shutil.which", return_value="/usr/bin/mock"), self.assertRaises(release.ReleaseError):
                release.preflight_git_and_gh(work, "0.0.8", require_gh=False, dry_run=False)
            (work / "dirty.txt").unlink()

            _git(work, "checkout", "-b", "other")
            with mock.patch("shutil.which", return_value="/usr/bin/mock"), self.assertRaises(release.ReleaseError):
                release.preflight_git_and_gh(work, "0.0.8", require_gh=False, dry_run=False)
            _git(work, "checkout", "main")

            _git(work, "tag", "v0.0.8")
            with mock.patch("shutil.which", return_value="/usr/bin/mock"), self.assertRaises(release.ReleaseError):
                release.preflight_git_and_gh(work, "0.0.8", require_gh=False, dry_run=False)
            _git(work, "tag", "-d", "v0.0.8")

            real_run = subprocess.run

            def bad_merge_gh(
                args: list[str], **kw: Path | str | int | bool | None
            ) -> subprocess.CompletedProcess[str] | subprocess.CompletedProcess[bytes]:
                if args and args[0] == "gh":
                    if args[1:3] in (["auth", "status"], ["pr", "merge"]):
                        return subprocess.CompletedProcess(args, 0, stdout="", stderr="")
                    if args[1:3] == ["pr", "create"]:
                        return subprocess.CompletedProcess(args, 0, stdout="https://example.invalid/pr/1\n", stderr="")
                    if args[1:3] == ["pr", "view"]:
                        return subprocess.CompletedProcess(args, 0, stdout="0" * 40 + "\n", stderr="")
                return real_run(args, **kw)

            with (
                mock.patch("shutil.which", return_value="/usr/bin/mock"),
                mock.patch("subprocess.run", side_effect=bad_merge_gh),
                mock.patch.object(release, "run_local_checks"),
                contextlib.redirect_stdout(io.StringIO()),
                self.assertRaises(release.ReleaseError) as ctx,
            ):
                release.run_release(self._args("patch"), root=work)
            self.assertIn("Merged commit mismatch", str(ctx.exception))
            self.assertEqual(_git(work, "tag", "--list", "v0.0.8"), "")


if __name__ == "__main__":
    unittest.main()
