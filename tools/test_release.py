"""Fast unit and temp-git integration tests for tools/release.py and tools/release_files.py."""

from __future__ import annotations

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


class ReleaseHelperTests(unittest.TestCase):
    def test_compute_next_version_and_read_versions(self) -> None:
        self.assertEqual(release.compute_next_version("0.0.7", "patch"), "0.0.8")
        self.assertEqual(release.compute_next_version("0.0.7", "minor"), "0.1.0")
        self.assertEqual(release.compute_next_version("0.0.7", "major"), "1.0.0")
        self.assertEqual(release.compute_next_version("0.0.7", "0.2.3"), "0.2.3")
        for bad in ("v0.0.8", "0.0.8-rc.1", "0.0.7", "0.0.6", "abc"):
            with self.subTest(bad=bad), self.assertRaises(release.ReleaseError):
                release.compute_next_version("0.0.7", bad)

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            with self.assertRaisesRegex(release.ReleaseError, "Missing version file"):
                release.read_versions(root)
            (root / "studio").mkdir()
            (root / "studio/VERSION").write_text("0.0.7\n", encoding="utf-8")
            self.assertEqual(release.read_versions(root), {"studio/VERSION": "0.0.7"})

    def test_dry_run_and_prepare_only_on_real_git_repo(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            work, _ = _init_repo_with_remote(Path(tmp))
            args = release.build_parser().parse_args(["patch", "--dry-run"])
            buf = io.StringIO()
            with contextlib.redirect_stdout(buf):
                self.assertEqual(release.run_release(args, root=work), 0)
            self.assertIn("0.0.8", buf.getvalue())
            self.assertEqual((work / "studio/VERSION").read_text(encoding="utf-8").strip(), "0.0.7")

            prep_args = release.build_parser().parse_args(["patch", "--prepare-only"])
            with mock.patch("release.run_local_checks") as m_checks, contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(release.run_release(prep_args, root=work), 0)
            m_checks.assert_not_called()
            self.assertEqual(_git(work, "rev-parse", "--abbrev-ref", "HEAD"), "chore/release-v0.0.8")
            self.assertEqual((work / "studio/VERSION").read_text(encoding="utf-8").strip(), "0.0.8")
            self.assertIn("## 0.0.8", (work / "CHANGELOG.md").read_text(encoding="utf-8"))

            _git(work, "checkout", "main")
            _git(work, "branch", "-D", "chore/release-v0.0.8")
            with self.assertRaisesRegex(release.ReleaseError, "cannot be combined"):
                release.run_release(release.build_parser().parse_args(["patch", "--check", "--no-check"]), root=work)
            check_args = release.build_parser().parse_args(["patch", "--prepare-only", "--check"])
            with mock.patch("release.run_local_checks") as m_checks2, contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(release.run_release(check_args, root=work), 0)
            m_checks2.assert_called_once_with(work)

    def test_pr_auto_merge_and_dispatch_uses_no_follow_tags(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            work, _ = _init_repo_with_remote(Path(tmp))
            real_run = subprocess.run
            calls: list[list[str]] = []
            merged_sha = "a" * 40

            def fake_run(args: list[str], **kwargs: Path | str | int | bool | None) -> subprocess.CompletedProcess[str]:
                calls.append(list(args))
                if args[0] == "git":
                    return real_run(args, **kwargs)
                if args[:3] == ["gh", "auth", "status"]:
                    return subprocess.CompletedProcess(args, 0, "", "")
                if args[:3] == ["gh", "run", "list"]:
                    return subprocess.CompletedProcess(args, 0, "[]", "")
                if args[:3] == ["gh", "pr", "create"]:
                    return subprocess.CompletedProcess(args, 0, "https://github.com/evolocal/inferyard/pull/999\n", "")
                if args[:3] == ["gh", "pr", "merge"]:
                    return subprocess.CompletedProcess(args, 0, "", "")
                if args[:3] == ["gh", "pr", "view"]:
                    return subprocess.CompletedProcess(
                        args, 0, json.dumps({"state": "MERGED", "mergeCommit": {"oid": merged_sha}}), ""
                    )
                if args[:3] == ["gh", "workflow", "run"]:
                    return subprocess.CompletedProcess(args, 0, "dispatched\n", "")
                raise AssertionError(f"Unexpected command: {args}")

            cli_args = release.build_parser().parse_args(
                ["patch", "--no-check", "--auto-merge", "--dispatch", "--draft"]
            )
            buf = io.StringIO()
            with mock.patch("release.subprocess.run", side_effect=fake_run), contextlib.redirect_stdout(buf):
                rc = release.run_release(cli_args, root=work, sleep_fn=lambda _: None)
            self.assertEqual(rc, 0)
            self.assertTrue(any(c[:3] == ["git", "push", "--no-follow-tags"] for c in calls))
            self.assertTrue(any(c[:3] == ["gh", "pr", "merge"] and "--auto" in c for c in calls))
            wf_cmd = next(c for c in calls if c[:3] == ["gh", "workflow", "run"])
            self.assertIn("version=0.0.8", wf_cmd)
            self.assertIn(f"source_commit={merged_sha}", wf_cmd)
            self.assertIn("draft=true", wf_cmd)
            self.assertIn("allow_hosted_macos_fallback=true", wf_cmd)
            self.assertFalse(any(arg.startswith("run_device_acceptance=") for arg in wf_cmd))

    def test_preflight_dispatch_only_wait_retry_advisory_and_changelog_guards(self) -> None:
        import release_files

        with tempfile.TemporaryDirectory() as tmp:
            work, _ = _init_repo_with_remote(Path(tmp))
            head = _git(work, "rev-parse", "HEAD")

            with self.assertRaisesRegex(release_files.ReleaseError, "already has a section"):
                release_files.prepend_changelog((work / "CHANGELOG.md").read_text(encoding="utf-8"), "0.0.7", ["- dup"])

            buf = io.StringIO()
            with contextlib.redirect_stderr(buf):
                release_files.print_recovery_hint(release_files.ReleaseContext(
                    branch_name="chore/release-v0.0.8", tag_name="v0.0.8",
                    pr_url="https://github.com/evolocal/inferyard/pull/999",
                ))
            self.assertIn("--dispatch-only", buf.getvalue())
            self.assertNotIn("--resume", buf.getvalue())

            (work / "dirty.txt").write_text("x", encoding="utf-8")
            with self.assertRaisesRegex(release.ReleaseError, "clean"):
                release.preflight_git_and_gh(work, "0.0.8", require_gh=False, dry_run=False)
            (work / "dirty.txt").unlink()

            with self.assertRaisesRegex(release.ReleaseError, "already exists"):
                release.preflight_git_and_gh(work, "0.0.7", require_gh=False, dry_run=False)

            _git(work, "checkout", "-b", "feature/other")
            (work / "other.txt").write_text("branch-only\n", encoding="utf-8")
            _git(work, "add", "other.txt")
            _git(work, "commit", "-m", "feat: unmerged")
            branch_sha = _git(work, "rev-parse", "HEAD")
            with self.assertRaisesRegex(release.ReleaseError, "start from 'main'"):
                release.preflight_git_and_gh(work, "0.0.8", require_gh=False, dry_run=False)
            _git(work, "checkout", "main")

            real_run = subprocess.run
            dispatched: list[list[str]] = []

            def dispatch_fake(args: list[str], **kwargs: Path | str | int | bool | None) -> subprocess.CompletedProcess[str]:
                if args[0] == "git":
                    return real_run(args, **kwargs)
                if args[:3] == ["gh", "auth", "status"]:
                    return subprocess.CompletedProcess(args, 0, "", "")
                if args[:3] == ["gh", "workflow", "run"]:
                    dispatched.append(list(args))
                    return subprocess.CompletedProcess(args, 0, "ok\n", "")
                raise AssertionError(f"unexpected: {args}")

            with mock.patch("release.subprocess.run", side_effect=dispatch_fake):
                bad_args = release.build_parser().parse_args(["0.0.7", "--dispatch-only", "--source-commit", branch_sha])
                with self.assertRaisesRegex(release.ReleaseError, "origin/main"):
                    release.run_release(bad_args, root=work)

                dry_args = release.build_parser().parse_args(["0.0.7", "--dispatch-only", "--source-commit", head[:10], "--dry-run"])
                dry_buf = io.StringIO()
                with contextlib.redirect_stdout(dry_buf):
                    self.assertEqual(release.run_release(dry_args, root=work), 0)
                self.assertEqual(dispatched, [])
                self.assertEqual(json.loads(dry_buf.getvalue())["state"], "dry-run")

                conflict_args = release.build_parser().parse_args(["0.0.7", "--dispatch-only", "--prepare-only"])
                with self.assertRaisesRegex(release.ReleaseError, "cannot be combined"):
                    release.run_release(conflict_args, root=work)

                ok_args = release.build_parser().parse_args(["0.0.7", "--dispatch-only", "--source-commit", head[:10]])
                with contextlib.redirect_stderr(io.StringIO()):
                    self.assertEqual(release.run_release(ok_args, root=work), 0)
            self.assertIn(f"source_commit={head}", dispatched[-1])

            poll_calls = 0
            now = [0.0]

            def flaky_view(args: list[str], **_: Path | str | int | bool | None) -> subprocess.CompletedProcess[str]:
                nonlocal poll_calls
                poll_calls += 1
                if poll_calls == 1:
                    return subprocess.CompletedProcess(args, 1, "", "502 Bad Gateway")
                return subprocess.CompletedProcess(args, 0, json.dumps({"state": "MERGED", "mergeCommit": {"oid": "b" * 40}}), "")

            with mock.patch("release.subprocess.run", side_effect=flaky_view):
                self.assertEqual(
                    release._wait_pr_merged(work, "https://github.com/o/r/pull/1", timeout=30.0, interval=1.0, sleep_fn=lambda s: now.__setitem__(0, now[0] + s), clock_fn=lambda: now[0]),
                    "b" * 40,
                )

            with mock.patch("release.subprocess.run", return_value=subprocess.CompletedProcess([], 0, json.dumps({"state": "CLOSED"}), "")):
                with self.assertRaisesRegex(release.ReleaseError, "closed"):
                    release._wait_pr_merged(work, "https://github.com/o/r/pull/1", timeout=30.0, interval=1.0, sleep_fn=lambda _: None, clock_fn=lambda: 0.0)

            now[0] = 0.0
            with mock.patch("release.subprocess.run", return_value=subprocess.CompletedProcess([], 0, json.dumps({"state": "OPEN"}), "")):
                with self.assertRaisesRegex(release.ReleaseError, "Timed out"):
                    release._wait_pr_merged(work, "https://github.com/o/r/pull/1", timeout=2.0, interval=1.0, sleep_fn=lambda s: now.__setitem__(0, now[0] + s), clock_fn=lambda: now[0])

            with mock.patch("release.subprocess.run", return_value=subprocess.CompletedProcess([], 0, "[]", "")):
                adv = release.check_hardware_train_advisory(work, head)
            self.assertIn("no successful hardware-train.yml", adv)


if __name__ == "__main__":
    unittest.main()
