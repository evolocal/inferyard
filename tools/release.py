#!/usr/bin/env python3
"""Prepare an InferYard release PR and optionally merge + dispatch .github/workflows/release.yml."""

from __future__ import annotations

import argparse
import json
import math
import shutil
import subprocess
import sys
import time
from collections.abc import Callable
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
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


def _run_raw(
    args: list[str], *, cwd: Path, capture: bool = False, timeout: float | None = None
) -> subprocess.CompletedProcess[str]:
    try:
        return subprocess.run(
            args, cwd=cwd, check=False, text=True, capture_output=capture, timeout=timeout
        )
    except (OSError, subprocess.TimeoutExpired) as exc:
        raise ReleaseError(f"Command failed: {' '.join(args)} ({exc})") from exc


def _run(
    args: list[str], *, cwd: Path, capture: bool = False, timeout: float | None = None
) -> subprocess.CompletedProcess[str]:
    res = _run_raw(args, cwd=cwd, capture=capture, timeout=timeout)
    if res.returncode != 0:
        detail = (res.stderr or res.stdout or "").strip() if capture else ""
        suffix = f": {detail}" if detail else ""
        raise ReleaseError(f"Command exited {res.returncode}: {' '.join(args)}{suffix}")
    return res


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


def _wait_pr_merged(
    root: Path, pr_ref: str, *, timeout: float, interval: float, sleep_fn: SleepFn, clock_fn: ClockFn
) -> str:
    deadline = clock_fn() + timeout
    last_err = ""
    while True:
        res = _run_raw(["gh", "pr", "view", pr_ref, "--json", "state,mergeCommit"], cwd=root, capture=True, timeout=30)
        if res.returncode == 0:
            doc = json.loads(res.stdout or "{}")
            state = str(doc.get("state") or "").upper()
            if state == "MERGED":
                commit = (doc.get("mergeCommit") or {}).get("oid")
                if isinstance(commit, str) and len(commit) == 40:
                    return commit
                raise ReleaseError(f"PR {pr_ref} merged without a mergeCommit OID")
            if state == "CLOSED":
                raise ReleaseError(f"PR {pr_ref} was closed without merging")
            last_err = f"state={state or 'UNKNOWN'}"
        else:
            last_err = (res.stderr or res.stdout or f"exit {res.returncode}").strip()
        if clock_fn() >= deadline:
            raise ReleaseError(f"Timed out waiting for PR {pr_ref} to merge after {timeout:.0f}s ({last_err})")
        sleep_fn(interval)


def _enable_auto_merge(root: Path, pr_url: str, *, sleep_fn: SleepFn) -> None:
    last_err = ""
    for attempt in range(3):
        res = _run_raw(["gh", "pr", "merge", pr_url, "--auto"], cwd=root, capture=True, timeout=30)
        if res.returncode == 0:
            return
        last_err = (res.stderr or res.stdout or f"exit {res.returncode}").strip()
        if attempt < 2:
            sleep_fn(2.0)
    raise ReleaseError(f"Failed to enable auto-merge on {pr_url}: {last_err}")


def _dispatch_workflow(
    root: Path,
    *,
    version: str,
    source_commit: str,
    draft: bool,
    allow_hosted_macos_fallback: bool = True,
    promote_from_run_id: str = "",
) -> None:
    cmd = [
        "gh", "workflow", "run", "release.yml", "--ref", "main",
        "-f", f"version={version}",
        "-f", f"source_commit={source_commit}",
        "-f", f"draft={str(draft).lower()}",
        "-f", f"allow_hosted_macos_fallback={str(allow_hosted_macos_fallback).lower()}",
    ]
    if clean_promote := promote_from_run_id.strip():
        cmd.extend(["-f", f"promote_from_run_id={clean_promote}"])
    res = _run(cmd, cwd=root, capture=True)
    print(res.stdout.strip() or f"Dispatched release.yml for v{version} @ {source_commit[:12]}", file=sys.stderr)


def run_release(
    args: argparse.Namespace, *, root: Path = ROOT, ctx: ReleaseContext | None = None,
    sleep_fn: SleepFn = time.sleep, clock_fn: ClockFn = time.monotonic,
) -> int:
    """Execute or preview the InferYard release flow."""
    ctx = ctx or ReleaseContext()
    if not all(math.isfinite(v) and v > 0 for v in (args.merge_timeout, args.poll_interval)):
        raise ReleaseError("Merge timeout and poll interval must be finite positive numbers")

    if args.check and args.no_check:
        raise ReleaseError("--check cannot be combined with --no-check")

    if args.dispatch_only:
        if args.prepare_only:
            raise ReleaseError("--dispatch-only cannot be combined with --prepare-only")
        current = resolve_current_version(root)
        version = args.target or current
        parse_semver(version)
        raw_ref = args.source_commit.strip() or "HEAD"
        commit = _run(["git", "rev-parse", "--verify", f"{raw_ref}^{{commit}}"], cwd=root, capture=True).stdout.strip()
        if _git_ref_exists(root, "refs/remotes/origin/main"):
            anc = _run_raw(["git", "merge-base", "--is-ancestor", commit, "origin/main"], cwd=root, capture=True)
            if anc.returncode != 0:
                raise ReleaseError(f"Commit {commit[:12]} is not an ancestor of origin/main; merge it first.")
        if args.dry_run:
            print(json.dumps({
                "state": "dry-run", "version": version, "tag": f"v{version}", "source_commit": commit,
                "draft": bool(args.draft),
                "allow_hosted_macos_fallback": bool(args.allow_hosted_macos_fallback),
                "promote_from_run_id": args.promote_from_run_id.strip(),
            }, sort_keys=True))
            return 0
        _dispatch_workflow(
            root, version=version, source_commit=commit,
            draft=bool(args.draft),
            allow_hosted_macos_fallback=bool(args.allow_hosted_macos_fallback),
            promote_from_run_id=args.promote_from_run_id.strip(),
        )
        print(json.dumps({"state": "dispatched", "version": version, "tag": f"v{version}", "source_commit": commit}, sort_keys=True))
        return 0

    current = resolve_current_version(root)
    if args.target is None:
        tag = latest_version_tag(root, current)
        bullets = format_changelog_bullets(collect_commit_subjects(root, tag), args.notes)
        print(f"Current version: {current} (latest tag: {tag or 'none'})")
        print(f"Pending commits since {tag or 'start'}: {len(bullets)}")
        print("\nUsage:\n  mise run release patch\n  mise run release patch --dry-run\n  mise run release patch --auto-merge --dispatch")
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
    print(f"[1/6] Preflight ok (main @ {full_head_sha[:7]})")
    if not args.prepare_only:
        print(check_hardware_train_advisory(root, full_head_sha))

    _run(["git", "switch", "-c", branch_name], cwd=root, capture=True)
    ctx.branch_name, ctx.tag_name = branch_name, tag_name
    print(f"[2/6] Created branch {branch_name}")

    _apply_version_bump(root, current, next_version, bullets)
    print(f"[3/6] Updated version and CHANGELOG to {next_version}")

    if args.check:
        run_local_checks(root)
        print("[4/6] Local checks passed")
    else:
        print("[4/6] Skipped local checks (PR CI validates version bumps; pass --check to run locally)")

    stage = [p.as_posix() for p in (STUDIO_VERSION, CHANGELOG)]
    _run(["git", "add", "--", *stage], cwd=root, capture=True)
    _run(["git", "commit", "-m", f"chore(release): prepare {tag_name}"], cwd=root, capture=True)
    print(f"[5/6] Committed chore(release): prepare {tag_name}")

    if args.prepare_only:
        print(f"Prepared {branch_name} locally.")
        return 0

    _run(["git", "push", "--no-follow-tags", "-u", "origin", f"refs/heads/{branch_name}:refs/heads/{branch_name}"], cwd=root, capture=True)
    pr_body = f"## Release {tag_name}\n\n" + "\n".join(bullets)
    result = _run(
        ["gh", "pr", "create", "--base", "main", "--head", branch_name,
         "--title", f"chore(release): prepare {tag_name}", "--body", pr_body],
        cwd=root, capture=True,
    )
    pr_url = result.stdout.strip().splitlines()[-1].strip()
    ctx.pr_url = pr_url
    _run(["git", "switch", "main"], cwd=root, capture=True)

    if args.auto_merge:
        _enable_auto_merge(root, pr_url, sleep_fn=sleep_fn)
        print(f"[6/6] Enabled auto-merge on {pr_url}", flush=True)
    else:
        print(f"[6/6] Created release PR {pr_url}", flush=True)

    if args.wait_pr_checks:
        _run(["gh", "pr", "checks", pr_url, "--watch"], cwd=root)

    if args.dispatch or args.wait_merge:
        commit = _wait_pr_merged(
            root, pr_url, timeout=args.merge_timeout, interval=args.poll_interval,
            sleep_fn=sleep_fn, clock_fn=clock_fn,
        )
        ctx.source_commit = commit
        if args.dispatch:
            _dispatch_workflow(
                root, version=next_version, source_commit=commit,
                draft=bool(args.draft),
                allow_hosted_macos_fallback=bool(args.allow_hosted_macos_fallback),
                promote_from_run_id=args.promote_from_run_id.strip(),
            )
        print(json.dumps({"state": "dispatched" if args.dispatch else "merged", "version": next_version,
                          "tag": tag_name, "source_commit": commit, "pr_url": pr_url}, sort_keys=True))
    else:
        print(json.dumps({"state": "pr_opened", "version": next_version, "tag": tag_name, "pr_url": pr_url}, sort_keys=True))
    return 0


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=__doc__, allow_abbrev=False)
    parser.add_argument("target", nargs="?", help="Version bump (patch, minor, major) or strict X.Y.Z")
    parser.add_argument("--dry-run", action="store_true", help="Preview changes without modifying anything")
    parser.add_argument("--prepare-only", action="store_true", help="Commit on release branch without pushing")
    parser.add_argument("--notes", action="append", default=None, help="Custom changelog bullet (repeatable)")
    parser.add_argument("--check", action="store_true", help="Run local schema/catalog/unit checks before committing")
    parser.add_argument("--no-check", action="store_true", help="No-op (local checks are skipped by default)")
    parser.add_argument("--auto-merge", action="store_true", help="Enable GitHub auto-merge via Merge Queue on the release PR")
    parser.add_argument("--wait-pr-checks", action="store_true", help="Watch PR checks via gh pr checks --watch")
    parser.add_argument("--wait-merge", action="store_true", help="Wait for the release PR to merge into main")
    parser.add_argument("--dispatch", action="store_true", help="Wait for PR merge and dispatch release.yml on main")
    parser.add_argument("--dispatch-only", action="store_true", help="Dispatch release.yml directly for an already-merged commit")
    parser.add_argument("--source-commit", default="", help="Optional commit SHA for --dispatch-only (defaults to HEAD)")
    parser.add_argument("--draft", action="store_true", help="Pass draft=true when dispatching release.yml")
    parser.add_argument("--no-hosted-macos-fallback", dest="allow_hosted_macos_fallback", action="store_false", default=True, help="Pass allow_hosted_macos_fallback=false when dispatching release.yml")
    parser.add_argument("--promote-from-run-id", default="", help="Completed Release run ID whose verified artifacts to promote without rebuilding")
    parser.add_argument("--merge-timeout", type=float, default=900.0, help="Seconds to wait for PR merge")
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
