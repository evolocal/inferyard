#!/usr/bin/env python3
"""Prepare or resume an InferYard version PR and pin the unpublished candidate source."""

from __future__ import annotations

import argparse
import json
import math
import shutil
import subprocess
import sys
import time
from collections.abc import Callable
from dataclasses import asdict
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from release_source import (
    REPOSITORY, _run, _run_raw, check_origin, full_sha, git, pr_number, published_commit, resolve_release_source,
)
from release_files import (
    CHANGELOG, SEMVER_RE, STUDIO_VERSION, ReleaseContext, ReleaseError, compute_next_version,
    format_changelog_bullets, parse_semver, prepend_changelog, print_dry_run,
    print_recovery_hint as _print_recovery_hint, read_versions, resolve_current_version,
    update_studio_version,
)

ROOT = Path(__file__).resolve().parents[1]

__all__ = [
    "CHANGELOG", "ROOT", "SEMVER_RE", "STUDIO_VERSION", "ReleaseContext", "ReleaseError",
    "build_parser", "check_hardware_train_advisory", "collect_commit_subjects",
    "compute_next_version", "format_changelog_bullets", "latest_version_tag", "main",
    "parse_semver", "preflight_git_and_gh", "prepend_changelog", "read_versions",
    "resolve_current_version", "run_local_checks", "run_release", "update_studio_version",
]

type SleepFn = Callable[[float], None]
type ClockFn = Callable[[], float]


def _git_ref_exists(root: Path, ref: str) -> bool:
    return subprocess.run(
        ["git", "rev-parse", "--verify", "--quiet", ref],
        cwd=root, check=False, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
    ).returncode == 0


def latest_version_tag(root: Path, current_version: str) -> str | None:
    """Find ``v<current_version>`` or fall back to the newest ``v*`` tag."""
    expected = f"v{current_version}"
    if _git_ref_exists(root, f"refs/tags/{expected}"):
        return expected
    res = subprocess.run(
        ["git", "describe", "--tags", "--match", "v*", "--abbrev=0"],
        cwd=root, check=False, text=True, capture_output=True,
    )
    return (res.stdout.strip() or None) if res.returncode == 0 else None


def collect_commit_subjects(root: Path, since_tag: str | None) -> list[str]:
    """Return commit subject lines since ``since_tag`` (or all commits if none)."""
    rev_range = f"{since_tag}..HEAD" if since_tag else "HEAD"
    out = _run(
        ["git", "log", "--no-merges", "--pretty=format:%s", rev_range], cwd=root, capture=True
    ).stdout
    return [line.strip() for line in out.splitlines() if line.strip()]


def run_local_checks(root: Path) -> None:
    """Run fast local checks before committing or opening the release PR."""
    cmds: tuple[tuple[list[str], Path], ...] = (
        (["go", "run", "./cmd/export-schemas", "--check"], root),
        (["go", "run", "./cmd/inferyard", "bundles", "verify"], root),
        (["go", "run", "./cmd/inferyard", "catalog", "verify"], root),
        ([sys.executable, "-m", "unittest", "discover", "-s", "scripts", "-p", "test_*.py"], root / "studio"),
        ([sys.executable, "-m", "unittest", "discover", "-s", "tests/ui", "-p", "test_*.py"], root / "studio"),
        ([sys.executable, "-m", "unittest", "discover", "-s", ".", "-p", "test_*.py"], root / "tools"),
    )
    for args, cwd in cmds:
        _run(args, cwd=cwd)


def preflight_git_and_gh(
    root: Path, next_version: str, *, require_gh: bool, dry_run: bool
) -> list[str]:
    """Validate required tools, git tree/branch/sync state, and unused branch/tag names."""
    for tool in ["git", "go"] + (["gh"] if require_gh else []):
        if shutil.which(tool) is None:
            raise ReleaseError(f"Required executable not found in PATH: {tool}")

    branch_name, tag_name = f"chore/release-v{next_version}", f"v{next_version}"
    status = _run(["git", "status", "--porcelain"], cwd=root, capture=True).stdout.strip()
    branch = _run(["git", "rev-parse", "--abbrev-ref", "HEAD"], cwd=root, capture=True).stdout.strip()

    if dry_run:
        warnings: list[str] = []
        if status:
            warnings.append("working tree has uncommitted changes (clean tree required for release)")
        if branch != "main":
            warnings.append(f"current branch is {branch!r} (release must start from 'main')")
        if _git_ref_exists(root, f"refs/tags/{tag_name}"):
            warnings.append(f"tag {tag_name} already exists locally")
        if _git_ref_exists(root, f"refs/heads/{branch_name}"):
            warnings.append(f"branch {branch_name} already exists locally")
        return warnings

    if require_gh:
        check_origin(root)
        _run(["gh", "auth", "status", "--hostname", "github.com"], cwd=root, capture=True)
    if status:
        raise ReleaseError("Working tree is not clean; commit or stash changes before releasing.")
    if branch != "main":
        raise ReleaseError(f"Release must start from 'main' (currently on {branch!r}).")

    _run(["git", "fetch", "origin", "main", "--tags"], cwd=root, capture=True)
    local_head = _run(["git", "rev-parse", "HEAD"], cwd=root, capture=True).stdout.strip()
    remote_head = _run(["git", "rev-parse", "origin/main"], cwd=root, capture=True).stdout.strip()
    if local_head != remote_head:
        raise ReleaseError(f"Local 'main' ({local_head[:7]}) is not aligned with 'origin/main' ({remote_head[:7]}).")
    if _git_ref_exists(root, f"refs/tags/{tag_name}"):
        raise ReleaseError(f"Tag {tag_name} already exists.")
    if _git_ref_exists(root, f"refs/heads/{branch_name}"):
        raise ReleaseError(f"Local branch {branch_name} already exists.")
    if _run(["git", "ls-remote", "--heads", "origin", branch_name], cwd=root, capture=True).stdout.strip():
        raise ReleaseError(f"Remote branch origin/{branch_name} already exists.")
    return []


def _apply_version_bump(root: Path, current: str, next_version: str, bullets: list[str]) -> None:
    version_path = root / STUDIO_VERSION
    version_path.write_text(
        update_studio_version(version_path.read_text(encoding="utf-8"), current, next_version),
        encoding="utf-8",
    )
    cl_path = root / CHANGELOG
    cl_text = cl_path.read_text(encoding="utf-8") if cl_path.is_file() else ""
    cl_path.write_text(prepend_changelog(cl_text, next_version, bullets), encoding="utf-8")
    actual = resolve_current_version(root)
    if actual != next_version:
        raise ReleaseError(f"Version verification failed: expected {next_version}, got {actual}")


def check_hardware_train_advisory(root: Path, head_sha: str) -> str:
    """Best-effort read-only check of the latest green hardware-train.yml run on main."""
    cmd = [
        "gh", "run", "list", "--workflow", "hardware-train.yml",
        "--branch", "main", "--status", "success", "--limit", "1",
        "--json", "headSha,url,createdAt",
    ]
    try:
        res = _run_raw(cmd, cwd=root, capture=True, timeout=30)
    except ReleaseError as exc:
        return f"Hardware train advisory: unable to query hardware-train.yml ({exc}); continuing."
    if res.returncode != 0:
        return "Hardware train advisory: hardware-train.yml unavailable or gh query failed; continuing."
    try:
        runs = json.loads(res.stdout or "[]")
    except json.JSONDecodeError:
        return "Hardware train advisory: invalid JSON from hardware-train.yml query; continuing."
    if not isinstance(runs, list) or not runs or not isinstance(runs[0], dict):
        return "Hardware train advisory: no successful hardware-train.yml run found on main yet."

    latest = runs[0]
    train_sha = str(latest.get("headSha") or "").strip()
    url, created_at = str(latest.get("url") or "").strip(), str(latest.get("createdAt") or "").strip()
    if not train_sha:
        return "Hardware train advisory: latest hardware-train.yml run is missing headSha."
    suffix = f" ({url})" if url else ""
    if train_sha == head_sha:
        when = f" at {created_at}" if created_at else ""
        return f"Hardware train advisory: HEAD ({head_sha[:7]}) matches latest green hardware-train.yml{when}{suffix}."

    try:
        cnt = _run_raw(["git", "rev-list", "--count", f"{train_sha}..HEAD"], cwd=root, capture=True, timeout=30)
    except ReleaseError:
        cnt = subprocess.CompletedProcess([], 1, "", "")
    if cnt.returncode == 0 and cnt.stdout.strip().isdigit() and int(cnt.stdout.strip()) > 0:
        ahead = int(cnt.stdout.strip())
        return f"Hardware train advisory: HEAD ({head_sha[:7]}) is {ahead} commit(s) ahead of latest green hardware-train.yml ({train_sha[:7]}){suffix}."
    return f"Hardware train advisory: HEAD ({head_sha[:7]}) differs from latest green hardware-train.yml ({train_sha[:7]}){suffix}."


def _resolve_candidate(root: Path, args: argparse.Namespace, ctx: ReleaseContext,
                       sleep_fn: SleepFn, clock_fn: ClockFn) -> int:
    assert ctx.tag_name and ctx.pr_url
    source = resolve_release_source(
        root, ctx.tag_name[1:], ctx.pr_url, fix_pr=ctx.fix_pr, source_commit=ctx.source_commit,
        expected_head=ctx.pr_head, timeout=args.merge_timeout, interval=args.poll_interval,
        sleep=sleep_fn, clock=clock_fn,
    )
    ctx.source_commit = source.source_commit
    published = published_commit(root, source.version)
    if published:
        if published != source.source_commit:
            raise ReleaseError(f"{source.tag} already published from {published}. Recover the published commit only.")
        print(json.dumps({"state": "public", "tag": source.tag, "source_commit": published,
                          "recovery": "recover-release-r2.yml"}, sort_keys=True))
        return 0
    if args.build_candidate:
        command = ["gh", "workflow", "run", "release.yml", "--repo", f"github.com/{REPOSITORY}", "--ref", "main",
                   "-f", f"version={source.version}", "-f", f"version_pr={source.version_pr}",
                   "-f", f"source_commit={source.source_commit}"]
        if source.fix_pr:
            command.extend(["-f", f"fix_pr={source.fix_pr}"])
        result = _run(command, cwd=root, capture=True)
        print(result.stdout.strip() or "Dispatch accepted. Inspect Release runs before any retry.", file=sys.stderr)
    print(json.dumps({"state": "candidate", **asdict(source), "tag": source.tag}, sort_keys=True))
    return 0


def _resume(root: Path, args: argparse.Namespace, ctx: ReleaseContext,
            sleep_fn: SleepFn, clock_fn: ClockFn) -> int:
    if not args.target or args.prepare_only or args.dry_run or args.notes or args.wait_pr_checks or args.no_check:
        raise ReleaseError("Use an explicit X.Y.Z and --resume PR without version preparation options")
    parse_semver(args.target)
    number = pr_number(args.resume)
    ctx.fix_pr = str(pr_number(args.fix_pr)) if args.fix_pr is not None else None
    ctx.pr_head = full_sha(args.pr_head) if args.pr_head is not None else ""
    ctx.source_commit = full_sha(args.source_commit) if args.source_commit is not None else None
    ctx.pr_url = f"https://github.com/{REPOSITORY}/pull/{number}"
    ctx.tag_name = f"v{args.target}"
    return _resolve_candidate(root, args, ctx, sleep_fn, clock_fn)


def run_release(
    args: argparse.Namespace, *, root: Path = ROOT, ctx: ReleaseContext | None = None,
    sleep_fn: SleepFn = time.sleep, clock_fn: ClockFn = time.monotonic,
) -> int:
    """Execute or preview the InferYard release flow."""
    ctx = ctx or ReleaseContext()
    if not all(math.isfinite(v) and v > 0 for v in (args.merge_timeout, args.poll_interval)):
        raise ReleaseError("Merge timeout and poll interval must be finite positive numbers")
    if args.build_candidate and (not args.target or args.dry_run or args.prepare_only):
        raise ReleaseError("--build-candidate requires a merged version and cannot preview or prepare only")
    if args.resume is not None:
        return _resume(root, args, ctx, sleep_fn, clock_fn)
    if any(value is not None for value in (args.pr_head, args.fix_pr, args.source_commit)):
        raise ReleaseError("PR and source pins require --resume")
    current = resolve_current_version(root)

    if args.target is None:
        tag = latest_version_tag(root, current)
        bullets = format_changelog_bullets(collect_commit_subjects(root, tag), args.notes)
        print(f"Current version: {current} (latest tag: {tag or 'none'})")
        print(f"Pending commits since {tag or 'start'}: {len(bullets)}")
        print("\nUsage:\n  mise run release patch\n  mise run release patch --dry-run\n  mise run release 0.1.0 --prepare-only")
        return 0

    next_version = compute_next_version(current, args.target)
    warnings = preflight_git_and_gh(root, next_version, require_gh=not args.prepare_only, dry_run=args.dry_run)
    tag = latest_version_tag(root, current)
    bullets = format_changelog_bullets(collect_commit_subjects(root, tag), args.notes)
    if args.dry_run:
        print_dry_run(current, next_version, bullets, warnings, prepare_only=bool(args.prepare_only))
        return 0
    if not bullets:
        raise ReleaseError("No changelog entries found since latest tag; pass --notes '...' to provide highlights.")

    tag_name, branch_name = f"v{next_version}", f"chore/release-v{next_version}"
    full_head_sha = _run(["git", "rev-parse", "HEAD"], cwd=root, capture=True).stdout.strip()
    if not args.prepare_only and not published_commit(root, current):
        raise ReleaseError(f"Version {current} is unpublished. Use --resume with its version PR.")
    print(f"[1/6] Preflight ok (main @ {full_head_sha[:7]})")
    if not args.prepare_only:
        print(check_hardware_train_advisory(root, full_head_sha))

    git(root, "switch", "-c", branch_name)
    ctx.branch_name, ctx.tag_name = branch_name, tag_name
    print(f"[2/6] Created branch {branch_name}")

    _apply_version_bump(root, current, next_version, bullets)
    print(f"[3/6] Updated version and CHANGELOG to {next_version}")

    if args.no_check:
        print("[4/6] Skipped local checks (--no-check)")
    else:
        run_local_checks(root)
        print("[4/6] Local checks passed")

    stage = [p.as_posix() for p in (STUDIO_VERSION, CHANGELOG)]
    _run(["git", "add", "--", *stage], cwd=root, capture=True)
    _run(["git", "commit", "-m", f"chore(release): prepare {tag_name}"], cwd=root, capture=True)
    print(f"[5/6] Committed chore(release): prepare {tag_name}")

    if args.prepare_only:
        print(f"Prepared {branch_name} locally. After opening the version PR, run "
              f"mise run release {next_version} --resume <PR> --pr-head {git(root, 'rev-parse', 'HEAD')}")
        return 0

    ctx.pr_head = full_sha(git(root, "rev-parse", "HEAD"))
    git(root, "push", "--no-follow-tags", "-u", "origin", f"refs/heads/{branch_name}:refs/heads/{branch_name}")
    pr_body = f"## Release {tag_name}\n\n" + "\n".join(bullets)
    result = _run(
        ["gh", "pr", "create", "--repo", f"github.com/{REPOSITORY}", "--base", "main", "--head", branch_name,
         "--title", f"chore(release): prepare {tag_name}", "--body", pr_body], cwd=root, capture=True,
    )
    number = pr_number(result.stdout.strip())
    ctx.pr_url = f"https://github.com/{REPOSITORY}/pull/{number}"
    print(f"[6/6] Waiting for the owner to queue and merge {ctx.pr_url}", flush=True)
    git(root, "switch", "main")
    if args.wait_pr_checks:
        _run(["gh", "pr", "checks", ctx.pr_url, "--watch"], cwd=root)
    return _resolve_candidate(root, args, ctx, sleep_fn, clock_fn)


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=__doc__, allow_abbrev=False)
    parser.add_argument("target", nargs="?", help="Version bump (patch, minor, major) or strict X.Y.Z")
    parser.add_argument("--dry-run", action="store_true", help="Preview changes without modifying anything")
    parser.add_argument("--prepare-only", action="store_true", help="Commit on release branch without pushing")
    parser.add_argument("--notes", action="append", default=None, help="Custom changelog bullet (repeatable)")
    parser.add_argument("--no-check", action="store_true", help="Skip local schema/catalog/unit checks")
    parser.add_argument("--wait-pr-checks", action="store_true", help="Wait for PR checks before waiting for the owner merge")
    parser.add_argument("--build-candidate", action="store_true", help="Dispatch a fresh candidate on protected main")
    parser.add_argument("--resume", metavar="PR", help="Resolve an existing version PR for an explicit X.Y.Z")
    parser.add_argument("--pr-head", help="Require the original version PR head SHA on resume")
    parser.add_argument("--fix-pr", help="Use a merged same-version fix PR on resume")
    parser.add_argument("--source-commit", help="Require the exact product SHA on resume")
    parser.add_argument("--merge-timeout", type=float, default=900.0, help="Seconds to wait for PR merge queue")
    parser.add_argument("--poll-interval", type=float, default=5.0, help="Polling interval while waiting for merge")
    return parser


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    ctx = ReleaseContext()
    try:
        return run_release(args, ctx=ctx)
    except ReleaseError as exc:
        print(f"Error: {exc}", file=sys.stderr)
        _print_recovery_hint(ctx)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
