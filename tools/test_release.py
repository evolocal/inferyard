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
from release_source import JsonData


def _git(cwd: Path, *args: str) -> str:
    return subprocess.run(["git", *args], cwd=cwd, check=True, text=True, capture_output=True).stdout.strip()


class GitHub:
    def __init__(self, work: Path) -> None:
        self.work = work
        self.run = subprocess.run
        self.pull_requests = {}
        self.releases = [self.public("0.0.7", _git(work, "rev-parse", "v0.0.7^{commit}"))]
        self.calls = []
        self.url = "git@github.com:evolocal/inferyard.git"
        self.repo_id = 1409506294
        self.after_create = None

    @staticmethod
    def public(version: str, sha: str) -> dict[str, JsonData]:
        return {"tag_name": f"v{version}", "target_commitish": sha, "draft": False,
                "prerelease": False, "published_at": "2026-12-30T00:00:00Z"}

    def __call__(
        self, args: list[str], **kwargs: Path | str | int | bool | None
    ) -> subprocess.CompletedProcess[str] | subprocess.CompletedProcess[bytes]:
        self.calls.append(args)
        if args[:3] == ["git", "remote", "get-url"]:
            return subprocess.CompletedProcess(args, 0, self.url, "")
        if args[0] == "git":
            return self.run(args, **kwargs)
        if args[:3] == ["gh", "auth", "status"]:
            output = ""
        elif args[:3] == ["gh", "run", "list"] and "hardware-train.yml" in args:
            output = json.dumps([{"headSha": _git(self.work, "rev-parse", "HEAD")}])
        elif args[:3] == ["gh", "workflow", "run"]:
            output = "https://github.com/evolocal/inferyard/actions/runs/17"
        elif args[:3] == ["gh", "pr", "create"] and self.after_create:
            self.after_create()
            output = "https://github.com/evolocal/inferyard/pull/172"
        elif args[:3] == ["gh", "api", "graphql"]:
            num = int(next(v for v in args if v.startswith("number=")).split("=")[1])
            views = self.pull_requests[num]
            view = views.pop(0) if len(views) > 1 else views[0]
            pr = {"number": num, "baseRefName": "main", "headRepository": {"databaseId": self.repo_id},
                  "headRefOid": "1" * 40, "state": "OPEN", **view}
            output = json.dumps({"data": {"repository": {"databaseId": self.repo_id,
                                 "nameWithOwner": "evolocal/inferyard", "pullRequest": pr}}})
        elif args[:2] == ["gh", "api"] and "repos/evolocal/inferyard/releases?per_page=100" in args:
            output = json.dumps([self.releases])
        else:
            raise AssertionError(f"Unexpected external command {args}")
        return subprocess.CompletedProcess(args, 0, output, "")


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
    def _args(self, target: str | None, **options: bool) -> argparse.Namespace:
        args = release.build_parser().parse_args([target] if target else [])
        return argparse.Namespace(**(vars(args) | options))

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
                mock.patch.object(release, "check_hardware_train_advisory") as mock_adv,
                contextlib.redirect_stdout(io.StringIO()) as preview,
            ):
                rc = release.run_release(self._args("patch", prepare_only=True), root=work)
            self.assertEqual(rc, 0)
            mock_checks.assert_called_once_with(work)
            mock_adv.assert_not_called()
            self.assertIn("--resume", preview.getvalue())
            self.assertNotIn("git tag", preview.getvalue())
            self.assertEqual(_git(work, "rev-parse", "--abbrev-ref", "HEAD"), "chore/release-v0.0.8")
            self.assertEqual(_git(work, "log", "-1", "--pretty=format:%s"), "chore(release): prepare v0.0.8")
            self.assertEqual((work / "studio/VERSION").read_text(encoding="utf-8"), "0.0.8\n")
            self.assertIn("## 0.0.8", (work / "CHANGELOG.md").read_text(encoding="utf-8"))
            self.assertEqual(_git(work, "rev-parse", "main"), main_head)
            self.assertEqual(_git(origin, "ls-remote", "--heads", ".", "chore/release-v0.0.8"), "")

    def test_unpublished_version_cannot_be_bumped_again(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            work, origin = _init_repo_with_remote(Path(tmp))
            github = GitHub(work)
            (work / "studio/VERSION").write_text("0.0.8\n")
            (work / "CHANGELOG.md").write_text("## 0.0.8\n\n- Unpublished\n")
            _git(work, "commit", "-am", "chore(release): prepare v0.0.8")
            _git(work, "push", "origin", "main")
            with (
                mock.patch("shutil.which", return_value="mock"),
                mock.patch("subprocess.run", side_effect=github),
                self.assertRaisesRegex(release.ReleaseError, "--resume"),
            ):
                release.run_release(self._args("patch"), root=work)
            self.assertEqual(_git(work, "branch", "--show-current"), "main")
            self.assertEqual(_git(origin, "branch", "--list", "chore/release-*"), "")

    def test_full_pr_merge_tag_push_flow(self) -> None:
        self._assert_owner_merge(advance=0)

    def test_merge_queue_fallback_and_high_concurrency_main_advance(self) -> None:
        self._assert_owner_merge(advance=2)

    def _assert_owner_merge(self, *, advance: int) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            work, origin = _init_repo_with_remote(Path(tmp))
            github = GitHub(work)
            _git(work, "config", "push.followTags", "true")
            _git(work, "tag", "-a", "v3.4.5", "-m", "unrelated local tag")
            clock = [0.0]
            buf = io.StringIO()

            def simulate_owner_merge() -> None:
                sim = Path(tmp) / "sim"
                _git(work, "clone", str(origin), str(sim))
                _git(sim, "config", "user.name", "GitHub")
                _git(sim, "config", "user.email", "noreply@example.invalid")
                _git(sim, "merge", "--squash", "origin/chore/release-v0.0.8")
                _git(sim, "commit", "-m", "chore(release): prepare v0.0.8 (#172)")
                merged = _git(sim, "rev-parse", "HEAD")
                for n in range(advance):
                    (sim / "README.md").write_text(f"concurrent update {n}", encoding="utf-8")
                    _git(sim, "commit", "-am", f"concurrent update {n}")
                _git(sim, "push", "origin", "main")
                head = _git(work, "rev-parse", "HEAD")
                github.pull_requests[172] = [
                    {"headRefOid": head, "mergeQueueEntry": {"state": state}} for state in ("QUEUED", "AWAITING_CHECKS") if advance
                ] + [{"headRefOid": head, "state": "MERGED", "mergeCommit": {"oid": merged}}]

            github.after_create = simulate_owner_merge
            with (
                mock.patch("shutil.which", return_value="mock"),
                mock.patch("subprocess.run", side_effect=github),
                mock.patch.object(release, "run_local_checks"),
                contextlib.redirect_stdout(buf),
            ):
                rc = release.run_release(
                    self._args("patch"), root=work, clock_fn=lambda: clock[0],
                    sleep_fn=lambda s: clock.__setitem__(0, clock[0] + s),
                )
            self.assertEqual(rc, 0)
            self.assertIn("matches latest green hardware-train.yml", buf.getvalue())
            self.assertEqual(_git(origin, "tag", "--list"), "v0.0.7")
            self.assertEqual(_git(work, "tag", "--list", "v0.0.8"), "")
            self.assertEqual(_git(work, "branch", "--show-current"), "main")
            source = json.loads(buf.getvalue().splitlines()[-1])
            self.assertEqual(source["source_commit"], _git(origin, "rev-parse", f"main~{advance}"))
            self.assertEqual(source["source_tree"], _git(origin, "rev-parse", f"main~{advance}^{{tree}}"))
            self.assertEqual(source["version_pr"], 172)
            self.assertEqual(clock[0], 10 if advance else 0)

    def test_hardware_train_advisory_match_ahead_missing_and_error(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            work, _ = _init_repo_with_remote(Path(tmp))
            head = _git(work, "rev-parse", "HEAD")
            prev = _git(work, "rev-parse", "HEAD~1")
            tags_before = _git(work, "tag", "--list")
            real_run = subprocess.run

            def _run_adv(gh_result: subprocess.CompletedProcess[str] | Exception) -> str:
                def fake_run(
                    args: list[str], **kw: Path | str | int | bool | None
                ) -> subprocess.CompletedProcess[str] | subprocess.CompletedProcess[bytes]:
                    if args and args[0] == "gh":
                        self.assertIn("--status", args)
                        self.assertIn("success", args)
                        self.assertNotIn("--conclusion", args)
                        if isinstance(gh_result, Exception):
                            raise gh_result
                        return gh_result
                    return real_run(args, **kw)

                with mock.patch("subprocess.run", side_effect=fake_run):
                    return release.check_hardware_train_advisory(work, head)

            msg_match = _run_adv(subprocess.CompletedProcess([], 0, json.dumps([{"headSha": head, "url": "https://example.invalid/run/1", "createdAt": "2026-12-30T01:00:00Z"}]), ""))
            self.assertIn("matches latest green hardware-train.yml", msg_match)
            self.assertIn("https://example.invalid/run/1", msg_match)

            msg_ahead = _run_adv(subprocess.CompletedProcess([], 0, json.dumps([{"headSha": prev, "url": "https://example.invalid/run/2", "createdAt": "2026-12-29T01:00:00Z"}]), ""))
            self.assertIn("is 1 commit(s) ahead of latest green hardware-train.yml", msg_ahead)

            msg_none = _run_adv(subprocess.CompletedProcess([], 0, "[]", ""))
            self.assertIn("no successful hardware-train.yml run found on main yet", msg_none)

            msg_missing = _run_adv(subprocess.CompletedProcess([], 1, "", "HTTP 404: workflow not found"))
            self.assertIn("continuing", msg_missing)

            msg_oserr = _run_adv(OSError("gh missing"))
            self.assertIn("continuing", msg_oserr)
            self.assertEqual(_git(work, "tag", "--list"), tags_before)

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
            github = GitHub(work)
            github.pull_requests[172] = [{"state": "MERGED", "mergeCommit": {"oid": "a" * 40}}]
            args = release.build_parser().parse_args(["0.0.8", "--resume", "172"])
            with mock.patch("subprocess.run", side_effect=github), self.assertRaisesRegex(release.ReleaseError, "is-ancestor"):
                release.run_release(args, root=work)
            self.assertEqual(_git(work, "tag", "--list", "v0.0.8"), "")


class ReleaseResumeTests(unittest.TestCase):
    def setUp(self) -> None:
        tmp = self.enterContext(tempfile.TemporaryDirectory())
        self.work, self.origin = _init_repo_with_remote(Path(tmp))
        self.github = GitHub(self.work)
        self.before = _git(self.work, "rev-parse", "HEAD")
        (self.work / "studio/VERSION").write_text("0.0.8\n")
        (self.work / "CHANGELOG.md").write_text("# Changelog\n\n## 0.0.8\n\n- New\n")
        self.merged = self.commit("Prepare 0.0.8")
        self.github.pull_requests[172] = [self.pr(self.merged)]
        self.ctx = release.ReleaseContext()

    def commit(self, title: str) -> str:
        _git(self.work, "commit", "-am", title)
        _git(self.work, "push", "origin", "main")
        return _git(self.work, "rev-parse", "HEAD")

    @staticmethod
    def pr(sha: str) -> dict[str, JsonData]:
        return {"state": "MERGED", "mergeCommit": {"oid": sha}}

    def resume(self, *options: str, version: str = "0.0.8", pr: str = "172") -> str:
        args = release.build_parser().parse_args([version, "--resume", pr, "--merge-timeout", "3", *options])
        output = io.StringIO()
        clock = [0.0]
        self.ctx = release.ReleaseContext()
        with mock.patch("subprocess.run", side_effect=self.github), contextlib.redirect_stdout(output):
            rc = release.run_release(args, root=self.work, ctx=self.ctx, clock_fn=lambda: clock[0],
                                     sleep_fn=lambda s: clock.__setitem__(0, clock[0] + s))
            self.assertEqual(rc, 0)
        return output.getvalue()

    def tearDown(self) -> None:
        for args in self.github.calls:
            if args[0] == "git":
                self.assertIn(args[1], ("remote", "fetch", "merge-base", "show", "rev-parse", "ls-remote"))
            else:
                self.assertEqual(args[:2], ["gh", "api"])
                self.assertNotIn("mutation", " ".join(args))

    def test_timeout_recovers_original_pr_then_fix_requires_a_new_product_identity(self) -> None:
        self.github.pull_requests[172] = [{"mergeQueueEntry": {"state": "QUEUED"}}]
        with self.assertRaisesRegex(release.ReleaseError, "Timed out"):
            self.resume("--pr-head", "1" * 40)
        with contextlib.redirect_stderr(io.StringIO()) as err:
            release._print_recovery_hint(self.ctx)
        self.assertIn("--resume https://github.com/evolocal/inferyard/pull/172 --pr-head " + "1" * 40, err.getvalue())
        self.assertNotIn("git tag", err.getvalue())
        self.github.pull_requests[172] = [self.pr(self.merged)]
        original = json.loads(self.resume())
        (self.work / "README.md").write_text("fix")
        fix = self.commit("Fix product")
        self.github.pull_requests[175] = [self.pr(fix)]
        self.assertEqual(json.loads(self.resume()), original)
        updated = json.loads(self.resume("--fix-pr", "175", "--source-commit", fix))
        self.assertEqual(updated["source_commit"], fix)
        self.assertEqual(updated["version_merge_sha"], self.merged)
        self.assertNotEqual(updated["source_tree"], original["source_tree"])
        with self.assertRaises(release.ReleaseError):
            self.resume("--source-commit", fix)
        with self.assertRaises(release.ReleaseError):
            self.resume("--fix-pr", "175", "--source-commit", self.merged)
        with self.assertRaises(release.ReleaseError):
            self.resume(pr="175")

    def test_merge_queue_ejection_and_closed_unmerged_raise_with_recovery_hint(self) -> None:
        queued = {"mergeQueueEntry": {"state": "QUEUED"}}
        for views, error in (
            ([queued, {}], "ejected"), ([{"state": "CLOSED"}], "closed without merging"),
            ([queued, {"headRefOid": "f" * 40}], "drifted"),
            ([{"mergeQueueEntry": {"state": "UNMERGEABLE"}}], "UNMERGEABLE"),
            ([{"baseRefName": "other"}], "into main"), ([{"headRepository": {"databaseId": 3}}], "into main"),
            ([self.pr(self.merged[:8])], "full Git SHA"), ([self.pr("b" * 40)], "is-ancestor"),
            ([self.pr(self.before)], "studio/VERSION"),
        ):
            self.github.pull_requests[172] = views
            with self.subTest(error=error), self.assertRaisesRegex(release.ReleaseError, error):
                self.resume()
            with contextlib.redirect_stderr(io.StringIO()) as err:
                release._print_recovery_hint(self.ctx)
            self.assertIn("--resume https://github.com/evolocal/inferyard/pull/172", err.getvalue())
            self.assertNotIn("git tag", err.getvalue())

    def test_wrong_repository_and_short_source_pin(self) -> None:
        for url in ("https://github.com/other/inferyard/pull/172", "https://fakegithub.com/evolocal/inferyard/pull/172"):
            with self.assertRaises(release.ReleaseError):
                self.resume(pr=url)
        with self.assertRaises(release.ReleaseError):
            self.resume("--source-commit", self.merged[:10])
        self.github.repo_id = 42
        with self.assertRaisesRegex(release.ReleaseError, "repository"):
            self.resume()
        self.github.url = "https://github.com/other/inferyard"
        with self.assertRaisesRegex(release.ReleaseError, "origin"):
            self.resume()

    def test_fix_requires_ancestry_version_and_changelog(self) -> None:
        self.github.pull_requests[173] = [self.pr(self.before)]
        with self.assertRaisesRegex(release.ReleaseError, "is-ancestor"):
            self.resume("--fix-pr", "173")
        for text in ("## 0.0.80\n- Wrong", "## 0.0.8\n", "## 0.0.8\n- First\n## 0.0.8\n- Second"):
            (self.work / "CHANGELOG.md").write_text(text)
            self.github.pull_requests[173] = [self.pr(self.commit("Bad changelog"))]
            with self.assertRaisesRegex(release.ReleaseError, "CHANGELOG"):
                self.resume("--fix-pr", "173")
        (self.work / "studio/VERSION").write_text("0.0.9\n")
        self.github.pull_requests[173] = [self.pr(self.commit("Next version"))]
        with self.assertRaisesRegex(release.ReleaseError, "studio/VERSION"):
            self.resume("--fix-pr", "173")
        self.assertEqual(json.loads(self.resume())["source_commit"], self.merged)

    def test_tag_draft_public_and_newer_release_stop_rebuilds(self) -> None:
        _git(self.origin, "tag", "v0.0.8", self.merged)
        with self.assertRaisesRegex(release.ReleaseError, "tag"):
            self.resume()
        item = self.github.public("0.0.8", self.merged)
        self.github.releases.append(item)
        item["draft"] = True
        with self.assertRaisesRegex(release.ReleaseError, "draft"):
            self.resume()
        item["draft"] = False
        self.assertIn("recover-release-r2.yml", self.resume())
        item["target_commitish"] = self.before
        with self.assertRaisesRegex(release.ReleaseError, "tag"):
            self.resume()
        self.github.releases.append(self.github.public("0.0.9", self.merged))
        with self.assertRaisesRegex(release.ReleaseError, "Newer"):
            self.resume()

    def test_resume_rejects_legacy_and_ambiguous_options(self) -> None:
        with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
            self.resume("--no-watch")
        for flags in (["--prepare-only"], ["--dry-run"], ["--notes", "msg"], ["--no-check"]):
            with self.assertRaises(release.ReleaseError):
                self.resume(*flags)
        with self.assertRaises(release.ReleaseError):
            self.resume(version="patch")
        self.assertFalse(self.github.calls)


if __name__ == "__main__":
    unittest.main()
