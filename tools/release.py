#!/usr/bin/env python3
"""Fast PR-compliant release helper for InferYard CLI, inferyardd, and Studio."""

from __future__ import annotations

import argparse
import json
import re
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
type JsonData = str | int | float | bool | None | list[JsonData] | dict[str, JsonData]

_PR_URL_RE = re.compile(r"github\.com/([^/]+)/([^/]+)/pull/(\d+)")
_PR_NUM_RE = re.compile(r"(?:^|/)(\d+)(?:[/?#].*)?$")
_PR_MERGE_STATE_QUERY = (
    "query($owner:String!,$name:String!,$number:Int!){"
    "repository(owner:$owner,name:$name){"
    "pullRequest(number:$number){"
    "state headRefOid mergeCommit{oid} mergeQueueEntry{state} autoMergeRequest{enabledAt}"
    "}}}"
)
_AUTO_MERGE_FALLBACK_MARKERS: tuple[str, ...] = (
    "merge queue", "branch policy", "auto-merge", "required status", "must be queued",
    "cannot be merged directly", "protected branch", "not mergeable", "waiting for",
)


def _run_raw(
    args: list[str], *, cwd: Path, capture: bool = False, timeout: int = 600
) -> subprocess.CompletedProcess[str]:
    try:
        return subprocess.run(
            args, cwd=cwd, check=False, text=True, encoding="utf-8",
            errors="replace", capture_output=capture, timeout=timeout,
        )
    except (OSError, subprocess.TimeoutExpired) as exc:
        raise ReleaseError(f"Command failed to run: {' '.join(args)}") from exc


def _run(
    args: list[str], *, cwd: Path, capture: bool = False, timeout: int = 600
) -> subprocess.CompletedProcess[str]:
    result = _run_raw(args, cwd=cwd, capture=capture, timeout=timeout)
    if result.returncode != 0:
        detail = (result.stderr or result.stdout or "").strip() if capture else ""
        raise ReleaseError(
            f"Command exited with {result.returncode}: {' '.join(args)}"
            + (f": {detail}" if detail else "")
        )
    return result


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
        _run(["gh", "auth", "status"], cwd=root, capture=True)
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


def _repo_slug(root: Path) -> str:
    res = subprocess.run(["git", "remote", "get-url", "origin"], cwd=root, check=False, text=True, capture_output=True)
    raw = res.stdout.strip() if res.returncode == 0 else ""
    match = re.search(r"github\.com[:/]([^/]+/[^/.]+?)(?:\.git)?$", raw)
    return match.group(1) if match else "evolocal/inferyard"


def _repo_web_url(root: Path) -> str:
    return f"https://github.com/{_repo_slug(root)}"


def _parse_pr_ref(root: Path, pr_ref: str, repo: str = "") -> tuple[str, str, int]:
    cleaned = pr_ref.strip()
    url_match = _PR_URL_RE.search(cleaned)
    if url_match:
        owner, name, pr_num = url_match.group(1), url_match.group(2), int(url_match.group(3))
        if "/" in repo.strip():
            owner, name = repo.strip().split("/", 1)
        return owner, name, pr_num
    num_match = _PR_NUM_RE.search(cleaned)
    if not num_match:
        raise ReleaseError(f"Cannot parse PR number from {pr_ref!r}")
    slug = repo.strip() if "/" in repo.strip() else _repo_slug(root)
    owner, name = slug.split("/", 1)
    return owner, name, int(num_match.group(1))


def _query_pr_merge_state(root: Path, pr_ref: str, *, repo: str = "") -> dict[str, JsonData]:
    owner, name, pr_number = _parse_pr_ref(root, pr_ref, repo)
    res = _run(
        [
            "gh", "api", "graphql", "-f", f"query={_PR_MERGE_STATE_QUERY}",
            "-f", f"owner={owner}", "-f", f"name={name}", "-F", f"number={pr_number}",
        ],
        cwd=root, capture=True,
    )
    try:
        payload: JsonData = json.loads(res.stdout or "{}")
    except json.JSONDecodeError as exc:
        raise ReleaseError(f"Invalid JSON from gh api graphql for {pr_ref}: {exc}") from exc
    pr_doc = (
        payload["data"]["repository"].get("pullRequest")
        if isinstance(payload, dict)
        and isinstance(payload.get("data"), dict)
        and isinstance(payload["data"].get("repository"), dict)
        else None
    )
    if not isinstance(pr_doc, dict):
        raise ReleaseError(f"Unexpected gh api graphql payload for {pr_ref}: {payload!r}")
    return pr_doc


def _watch_release_workflow(root: Path, merge_sha: str, actions_url: str) -> None:
    run_id: int | None = None
    for _ in range(10):
        res = _run(
            ["gh", "run", "list", "--workflow", "release.yml", "--limit", "5", "--json", "databaseId,headSha,event,url"],
            cwd=root, capture=True,
        )
        for item in json.loads(res.stdout or "[]"):
            if item.get("event") == "push" and item.get("headSha") == merge_sha:
                run_id = int(item["databaseId"])
                break
        if run_id is not None:
            break
        time.sleep(3)
    if run_id is None:
        print(f"Release workflow not visible yet; monitor at: {actions_url}")
        return
    print(f"Watching release workflow run {run_id}...")
    _run(["gh", "run", "watch", str(run_id), "--exit-status"], cwd=root, capture=False, timeout=1800)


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


def _needs_auto_merge_fallback(detail: str) -> bool:
    lower = detail.lower()
    return "conflict" not in lower and any(m in lower for m in _AUTO_MERGE_FALLBACK_MARKERS)


def _wait_for_pr_merge(
    root: Path, pr_url: str, *, expected_head_sha: str = "", repo: str = "",
    merge_timeout_s: float = 900.0, poll_interval_s: float = 5.0,
    sleep_fn: SleepFn = time.sleep, clock_fn: ClockFn = time.monotonic,
) -> str:
    deadline, interval = clock_fn() + max(1.0, float(merge_timeout_s)), max(0.1, float(poll_interval_s))
    seen_queued, seen_auto, last_state = False, False, ""
    while True:
        doc = _query_pr_merge_state(root, pr_url, repo=repo)
        state = str(doc.get("state") or "").upper()
        last_state = state or last_state
        head_oid = str(doc.get("headRefOid") or "").strip()
        if expected_head_sha and head_oid and head_oid != expected_head_sha:
            raise ReleaseError(f"Release PR {pr_url} head SHA drifted ({head_oid[:7]} != {expected_head_sha[:7]}).")
        mc, mq, auto_req = doc.get("mergeCommit"), doc.get("mergeQueueEntry"), doc.get("autoMergeRequest")
        merge_sha = str(mc.get("oid") or "").strip() if isinstance(mc, dict) else ""
        if state == "MERGED" and merge_sha:
            return merge_sha
        if state != "OPEN" and state != "MERGED":
            raise ReleaseError(f"Release PR {pr_url} was closed without merging (state={state or 'UNKNOWN'}); reopen or re-run release.")
        if isinstance(mq, dict) and mq:
            mq_state = str(mq.get("state") or "QUEUED")
            if not seen_queued:
                print(f"Release PR {pr_url} is in merge queue ({mq_state}); waiting for merge...")
            seen_queued = True
            if mq_state.upper() == "UNMERGEABLE":
                raise ReleaseError(f"Release PR {pr_url} became UNMERGEABLE in the merge queue; inspect checks and re-enqueue.")
        elif isinstance(auto_req, dict) and auto_req:
            seen_auto = True
        elif state == "OPEN" and (seen_queued or seen_auto):
            raise ReleaseError(f"Release PR {pr_url} was ejected from the merge queue while still OPEN; inspect checks and re-enqueue.")

        now = clock_fn()
        if now >= deadline:
            raise ReleaseError(f"Timed out after {int(merge_timeout_s)}s waiting for {pr_url} to merge (last state={last_state or 'unknown'}).")
        sleep_fn(min(interval, deadline - now))


def _merge_release_pr(
    root: Path, branch_name: str, tag_name: str, next_version: str, bullets: list[str],
    wait_checks: bool, ctx: ReleaseContext, *, merge_timeout_s: float = 900.0,
    poll_interval_s: float = 5.0, sleep_fn: SleepFn = time.sleep, clock_fn: ClockFn = time.monotonic,
) -> str:
    head_sha = _run(["git", "rev-parse", "HEAD"], cwd=root, capture=True).stdout.strip()
    _run(["git", "push", "-u", "origin", branch_name], cwd=root, capture=True)
    pr_body = f"## Release {tag_name}\n\n" + "\n".join(bullets)
    pr_res = _run(
        ["gh", "pr", "create", "--base", "main", "--head", branch_name, "--title", f"chore(release): prepare {tag_name}", "--body", pr_body],
        cwd=root, capture=True,
    )
    ctx.pr_url = pr_res.stdout.strip().splitlines()[-1].strip()
    if wait_checks:
        _run(["gh", "pr", "checks", ctx.pr_url, "--watch"], cwd=root, capture=False)

    _run(["git", "checkout", "main"], cwd=root, capture=True)
    merge_cmd = ["gh", "pr", "merge", ctx.pr_url, "--squash", "--delete-branch"]
    merge_res = _run_raw(merge_cmd, cwd=root, capture=True)
    if merge_res.returncode != 0:
        detail = (merge_res.stderr or merge_res.stdout or "").strip()
        if not _needs_auto_merge_fallback(detail):
            raise ReleaseError(f"Command exited with {merge_res.returncode}: {' '.join(merge_cmd)}" + (f": {detail}" if detail else ""))
        print(f"Direct squash requires merge queue/policy; enqueuing {ctx.pr_url} with --auto...")
        _run(["gh", "pr", "merge", ctx.pr_url, "--auto", "--squash", "--delete-branch"], cwd=root, capture=True)

    merge_sha = _wait_for_pr_merge(
        root, ctx.pr_url, expected_head_sha=head_sha, merge_timeout_s=merge_timeout_s,
        poll_interval_s=poll_interval_s, sleep_fn=sleep_fn, clock_fn=clock_fn,
    )
    ctx.merged, ctx.merge_sha = True, merge_sha
    _run(["git", "fetch", "origin", "main"], cwd=root, capture=True)
    pull_res = _run_raw(["git", "pull", "--ff-only", "origin", "main"], cwd=root, capture=True)
    if pull_res.returncode != 0:
        detail = (pull_res.stderr or pull_res.stdout or "").strip()
        print(f"Warning: best-effort git pull --ff-only origin main skipped: {detail}", file=sys.stderr)
    if _git_ref_exists(root, f"refs/heads/{branch_name}"):
        _run(["git", "branch", "-D", branch_name], cwd=root, capture=True)
    if subprocess.run(["git", "merge-base", "--is-ancestor", merge_sha, "origin/main"], cwd=root, check=False, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).returncode != 0:
        raise ReleaseError(f"Merged commit mismatch: {merge_sha} is not an ancestor of origin/main.")
    version_at_merge = _run(["git", "show", f"{merge_sha}:{STUDIO_VERSION.as_posix()}"], cwd=root, capture=True).stdout.strip()
    if version_at_merge != next_version:
        raise ReleaseError(f"Version at merged commit {merge_sha[:7]} is {version_at_merge!r}, expected {next_version!r}.")
    return merge_sha


def run_release(
    args: argparse.Namespace, *, root: Path = ROOT, ctx: ReleaseContext | None = None,
    sleep_fn: SleepFn = time.sleep, clock_fn: ClockFn = time.monotonic,
) -> int:
    """Execute or preview the InferYard release flow."""
    ctx = ctx or ReleaseContext()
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
    ctx.branch_name, ctx.tag_name = branch_name, tag_name
    full_head_sha = _run(["git", "rev-parse", "HEAD"], cwd=root, capture=True).stdout.strip()
    print(f"[1/7] Preflight ok (main @ {full_head_sha[:7]})")
    if not args.prepare_only:
        print(check_hardware_train_advisory(root, full_head_sha))

    _run(["git", "checkout", "-b", branch_name], cwd=root, capture=True)
    print(f"[2/7] Created branch {branch_name}")

    _apply_version_bump(root, current, next_version, bullets)
    print(f"[3/7] Updated version and CHANGELOG to {next_version}")

    if args.no_check:
        print("[4/7] Skipped local checks (--no-check)")
    else:
        run_local_checks(root)
        print("[4/7] Local checks passed")

    stage = [p.as_posix() for p in (STUDIO_VERSION, CHANGELOG)]
    _run(["git", "add", "--", *stage], cwd=root, capture=True)
    _run(["git", "commit", "-m", f"chore(release): prepare {tag_name}"], cwd=root, capture=True)
    print(f"[5/7] Committed chore(release): prepare {tag_name}")

    if args.prepare_only:
        print(
            f"\nPrepared locally. Next steps:\n  git push -u origin {branch_name}\n"
            f"  gh pr create --base main --head {branch_name} --title 'chore(release): prepare {tag_name}'\n"
            f"  git checkout main && git pull --ff-only origin main\n"
            f"  git tag -a {tag_name} -m 'Release {tag_name}' && git push origin {tag_name}"
        )
        return 0

    merge_sha = _merge_release_pr(
        root, branch_name, tag_name, next_version, bullets, args.wait_pr_checks, ctx,
        merge_timeout_s=float(getattr(args, "merge_timeout", 900.0)),
        poll_interval_s=float(getattr(args, "poll_interval", 5.0)),
        sleep_fn=sleep_fn, clock_fn=clock_fn,
    )
    print(f"[6/7] Merged {ctx.pr_url} onto main @ {merge_sha[:7]}")

    _run(["git", "tag", "-a", tag_name, merge_sha, "-m", f"Release {tag_name}"], cwd=root, capture=True)
    _run(["git", "push", "origin", tag_name], cwd=root, capture=True)
    repo_url = _repo_web_url(root)
    actions_url = f"{repo_url}/actions/workflows/release.yml"
    print(
        f"[7/7] Pushed tag {tag_name} -> {merge_sha[:7]}\n  Actions: {actions_url}\n"
        f"  Release: {repo_url}/releases/tag/{tag_name}"
    )
    if not args.no_watch:
        _watch_release_workflow(root, merge_sha, actions_url)
    return 0


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("target", nargs="?", help="Version bump (patch, minor, major) or strict X.Y.Z")
    parser.add_argument("--dry-run", action="store_true", help="Preview changes without modifying anything")
    parser.add_argument("--prepare-only", action="store_true", help="Commit on release branch without pushing")
    parser.add_argument("--notes", action="append", default=None, help="Custom changelog bullet (repeatable)")
    parser.add_argument("--no-check", action="store_true", help="Skip local schema/catalog/unit checks")
    parser.add_argument("--wait-pr-checks", action="store_true", help="Wait for PR checks before merging")
    parser.add_argument("--no-watch", action="store_true", help="Do not watch release.yml after pushing tag")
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
