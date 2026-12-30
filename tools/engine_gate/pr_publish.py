"""Idempotent promotion PR publishing and fail-closed auto-merge for verified engine upgrades."""

from __future__ import annotations

import json
import re
import subprocess
import sys
import time
from collections.abc import Callable
from dataclasses import dataclass
from pathlib import Path

from ._util import REPO_ROOT

DEFAULT_PR_BRANCH = "chore/engine-gate-promote"
_PR_URL_RE = re.compile(r"/pull/(\d+)(?:\b|$)")
_FAILED_CONCLUSIONS = frozenset({
    "failure", "timed_out", "cancelled", "action_required", "startup_failure", "stale",
})
_PASSED_CONCLUSIONS = frozenset({"success", "skipped", "neutral"})
_MERGE_QUEUE_ERROR_MARKERS: tuple[str, ...] = (
    "merge queue", "branch policy", "auto-merge", "required status", "must be queued",
    "cannot be merged directly", "protected branch", "not mergeable", "waiting for",
    "match-head-commit",
)
_ASYNC_MERGE_OUTPUT_MARKERS: tuple[str, ...] = (
    "merge queue", "auto-merge", "automatically merged", "added to the queue",
)
_PR_MERGE_STATE_QUERY = (
    "query($owner:String!,$name:String!,$number:Int!){"
    "repository(owner:$owner,name:$name){"
    "pullRequest(number:$number){"
    "state headRefOid mergeCommit{oid} mergeQueueEntry{state} autoMergeRequest{enabledAt}"
    "}}}"
)

type JsonData = str | int | float | bool | None | list[JsonData] | dict[str, JsonData]
type CommandRunner = Callable[[list[str]], subprocess.CompletedProcess[str]]
type SleepFn = Callable[[float], None]
type ClockFn = Callable[[], float]


@dataclass(frozen=True)
class PromotionPR:
    number: int
    url: str
    head_sha: str
    message: str


def default_cmd_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
    return subprocess.run(cmd, cwd=REPO_ROOT, capture_output=True, text=True, check=False)


def _must(runner: CommandRunner, cmd: list[str]) -> subprocess.CompletedProcess[str]:
    res = runner(cmd)
    if res.returncode != 0:
        raise RuntimeError(f"command {' '.join(cmd)} failed: {(res.stderr or res.stdout).strip()}")
    return res


def verify_promoted_manifest_local(
    manifest_path: Path,
    *,
    runner: CommandRunner = default_cmd_runner,
) -> None:
    """Run local Go catalog, schema, embedded, and unit checks before pushing/merging a promotion."""
    checks: tuple[list[str], ...] = (
        ["go", "run", "./cmd/inferyard", "engine", "verify-catalog", "--file", str(manifest_path)],
        ["go", "run", "./cmd/export-schemas", "--check"],
        ["go", "run", "./cmd/pack-embedded", "--check"],
        ["go", "test", "-short", "./internal/enginecatalog", "./internal/provisioning", "./studio/internal/core"],
        [sys.executable, "-B", "-m", "unittest", "discover", "-s", "tools", "-p", "test_engine_gate*.py"],
    )
    for cmd in checks:
        _must(runner, cmd)


def _checkout_latest_base_for_manifest(
    manifest_path: Path,
    *,
    branch: str,
    base_branch: str,
    runner: CommandRunner,
    on_rebased: Callable[[Path], None] | None = None,
) -> None:
    """Base the promotion branch on latest origin/<base_branch>, failing closed on manifest drift."""
    base_ref = f"refs/remotes/origin/{base_branch}"
    orig_head = _must(runner, ["git", "rev-parse", "HEAD"]).stdout.strip()
    _must(runner, ["git", "fetch", "--no-tags", "origin", f"refs/heads/{base_branch}:{base_ref}"])
    base_sha = _must(runner, ["git", "rev-parse", base_ref]).stdout.strip()
    manifest_diff = runner(["git", "diff", "--quiet", "HEAD", base_ref, "--", str(manifest_path)])
    if manifest_diff.returncode == 1:
        raise RuntimeError(
            f"{manifest_path} changed on origin/{base_branch} while engine gate was running; "
            "refusing stale manifest overwrite"
        )
    if manifest_diff.returncode != 0:
        raise RuntimeError(
            f"command git diff --quiet HEAD {base_ref} -- {manifest_path} failed: "
            f"{(manifest_diff.stderr or manifest_diff.stdout).strip()}"
        )
    _must(runner, ["git", "checkout", "-B", branch, base_ref])
    if orig_head != base_sha and on_rebased is not None:
        on_rebased(manifest_path)


def publish_promotion_pr(
    manifest_path: Path,
    pr_body_path: Path,
    *,
    promoted_summary: str,
    branch: str = DEFAULT_PR_BRANCH,
    base_branch: str = "main",
    repo: str = "",
    runner: CommandRunner = default_cmd_runner,
    on_rebased: Callable[[Path], None] | None = None,
) -> PromotionPR | None:
    """Create or update a single idempotent promotion PR and return its number and commit SHA."""
    title = f"chore(engines): promote verified upgrades ({promoted_summary})"
    repo_flags = ["--repo", repo] if repo.strip() else []

    runner(["git", "fetch", "--no-tags", "origin", f"refs/heads/{branch}:refs/remotes/origin/{branch}"])
    _checkout_latest_base_for_manifest(
        manifest_path, branch=branch, base_branch=base_branch, runner=runner, on_rebased=on_rebased,
    )
    _must(runner, ["git", "add", str(manifest_path)])
    if runner(["git", "diff", "--cached", "--quiet"]).returncode == 0:
        return None
    _must(runner, ["git", "commit", "-m", title])
    head_sha = _must(runner, ["git", "rev-parse", "HEAD"]).stdout.strip()
    _must(runner, ["git", "push", "--force-with-lease", "-u", "origin", branch])

    list_res = _must(runner, [
        "gh", "pr", "list", *repo_flags, "--head", branch, "--base", base_branch,
        "--state", "open", "--json", "number,url",
    ])
    existing = json.loads(list_res.stdout) if list_res.stdout.strip() else []
    if isinstance(existing, list) and existing and isinstance(existing[0], dict) and isinstance(existing[0].get("number"), int):
        pr_num = existing[0]["number"]
        pr_url = str(existing[0].get("url") or "")
        _must(runner, ["gh", "pr", "edit", str(pr_num), *repo_flags, "--title", title, "--body-file", str(pr_body_path)])
        return PromotionPR(pr_num, pr_url, head_sha, f"updated PR #{pr_num}: {pr_url}")

    created = _must(runner, [
        "gh", "pr", "create", *repo_flags, "--base", base_branch, "--head", branch,
        "--title", title, "--body-file", str(pr_body_path),
    ])
    created_url = created.stdout.strip()
    match = _PR_URL_RE.search(created_url)
    if match:
        pr_num = int(match.group(1))
    else:
        relist = _must(runner, [
            "gh", "pr", "list", *repo_flags, "--head", branch, "--base", base_branch,
            "--state", "open", "--json", "number,url",
        ])
        rows = json.loads(relist.stdout) if relist.stdout.strip() else []
        if not (isinstance(rows, list) and rows and isinstance(rows[0], dict) and isinstance(rows[0].get("number"), int)):
            raise RuntimeError(f"unable to resolve created PR number from output: {created_url!r}")
        pr_num = rows[0]["number"]
        created_url = str(rows[0].get("url") or created_url)
    return PromotionPR(pr_num, created_url, head_sha, f"created PR: {created_url}")


def upsert_promotion_pr(
    manifest_path: Path,
    pr_body_path: Path,
    *,
    promoted_summary: str,
    branch: str = DEFAULT_PR_BRANCH,
    base_branch: str = "main",
    repo: str = "",
    runner: CommandRunner = default_cmd_runner,
) -> str:
    """Create or update a single idempotent promotion PR without creating duplicate PRs."""
    pr = publish_promotion_pr(
        manifest_path, pr_body_path,
        promoted_summary=promoted_summary, branch=branch, base_branch=base_branch,
        repo=repo, runner=runner,
    )
    return pr.message if pr is not None else "no manifest diff to commit"


def _resolve_repo_slug(repo: str, runner: CommandRunner) -> str:
    if repo.strip():
        return repo.strip()
    res = _must(runner, ["gh", "repo", "view", "--json", "nameWithOwner"])
    payload = json.loads(res.stdout) if res.stdout.strip() else {}
    slug = str(payload.get("nameWithOwner") or "").strip() if isinstance(payload, dict) else ""
    if not slug:
        raise RuntimeError("failed to resolve GitHub repository slug for auto-merge")
    return slug


def _verify_pr_scope(
    pr: PromotionPR,
    *,
    expected_manifest_relpath: str,
    base_branch: str,
    repo_slug: str,
    runner: CommandRunner,
) -> str | None:
    res = _must(runner, [
        "gh", "pr", "view", str(pr.number), "--repo", repo_slug,
        "--json", "state,headRefOid,baseRefName,files",
    ])
    doc = json.loads(res.stdout) if res.stdout.strip() else {}
    if not isinstance(doc, dict):
        return "invalid gh pr view response"
    if str(doc.get("state") or "").upper() != "OPEN":
        return f"PR #{pr.number} is no longer OPEN (state={doc.get('state')!r})"
    if str(doc.get("baseRefName") or "") != base_branch:
        return f"PR #{pr.number} base branch mismatch ({doc.get('baseRefName')!r} != {base_branch!r})"
    if str(doc.get("headRefOid") or "") != pr.head_sha:
        return f"PR #{pr.number} head SHA drifted ({doc.get('headRefOid')!r} != {pr.head_sha!r})"
    raw_files = doc.get("files")
    paths = [str(item.get("path") or "") for item in raw_files if isinstance(item, dict)] if isinstance(raw_files, list) else []
    want = expected_manifest_relpath.strip().lstrip("./")
    if paths != [want]:
        return f"PR #{pr.number} modified unexpected files {paths!r} (expected only [{want!r}])"
    return None


def _evaluate_commit_checks(
    repo_slug: str,
    head_sha: str,
    *,
    runner: CommandRunner,
) -> tuple[str, str]:
    """Return ('none'|'pending'|'passed'|'failed', detail) across workflow runs, check runs, and statuses."""
    wf_res = _must(runner, ["gh", "api", f"repos/{repo_slug}/actions/runs?head_sha={head_sha}&per_page=100"])
    wf_doc = json.loads(wf_res.stdout) if wf_res.stdout.strip() else {}
    wf_runs = wf_doc.get("workflow_runs") if isinstance(wf_doc, dict) else []
    if not isinstance(wf_runs, list):
        wf_runs = []

    runs_res = _must(runner, ["gh", "api", f"repos/{repo_slug}/commits/{head_sha}/check-runs"])
    runs_doc = json.loads(runs_res.stdout) if runs_res.stdout.strip() else {}
    check_runs = runs_doc.get("check_runs") if isinstance(runs_doc, dict) else []
    if not isinstance(check_runs, list):
        check_runs = []

    stat_res = _must(runner, ["gh", "api", f"repos/{repo_slug}/commits/{head_sha}/status"])
    stat_doc = json.loads(stat_res.stdout) if stat_res.stdout.strip() else {}
    statuses = stat_doc.get("statuses") if isinstance(stat_doc, dict) else []
    if not isinstance(statuses, list):
        statuses = []

    if not wf_runs and not check_runs and not statuses:
        return "none", "no CI checks registered on commit"

    if (
        wf_runs
        and not check_runs
        and not statuses
        and all(
            isinstance(wf, dict)
            and str(wf.get("conclusion") or "").lower() == "action_required"
            and isinstance(wf.get("triggering_actor"), dict)
            and str(wf["triggering_actor"].get("login") or "").lower() == "github-actions[bot]"
            for wf in wf_runs
        )
    ):
        return "none", "bot-triggered workflows blocked by GitHub anti-recursion (0 check-runs)"

    failed: list[str] = []
    pending: list[str] = []
    for wf in wf_runs:
        if not isinstance(wf, dict):
            continue
        name = str(wf.get("name") or "workflow")
        status = str(wf.get("status") or "").lower()
        conclusion = str(wf.get("conclusion") or "").lower()
        if status != "completed" or not conclusion:
            pending.append(name)
        elif conclusion in _FAILED_CONCLUSIONS or conclusion not in _PASSED_CONCLUSIONS:
            failed.append(f"{name}={conclusion}")

    for run in check_runs:
        if not isinstance(run, dict):
            continue
        name = str(run.get("name") or "check-run")
        status = str(run.get("status") or "").lower()
        conclusion = str(run.get("conclusion") or "").lower()
        if status != "completed" or not conclusion:
            pending.append(name)
        elif conclusion in _FAILED_CONCLUSIONS or conclusion not in _PASSED_CONCLUSIONS:
            failed.append(f"{name}={conclusion}")

    for st in statuses:
        if not isinstance(st, dict):
            continue
        ctx = str(st.get("context") or "status")
        state = str(st.get("state") or "").lower()
        if state in {"pending", "expected", ""}:
            pending.append(ctx)
        elif state != "success":
            failed.append(f"{ctx}={state}")

    if failed:
        return "failed", ", ".join(failed)
    if pending:
        return "pending", ", ".join(pending)
    return "passed", f"{len(wf_runs)} workflow(s), {len(check_runs)} check-run(s), {len(statuses)} status(es) green"


def _is_merge_queue_error(detail: str) -> bool:
    lower = detail.lower()
    return "conflict" not in lower and any(m in lower for m in _MERGE_QUEUE_ERROR_MARKERS)


def _is_async_merge_output(stdout: str, stderr: str) -> bool:
    combined = f"{stdout}\n{stderr}".lower()
    return any(m in combined for m in _ASYNC_MERGE_OUTPUT_MARKERS)


def _query_pr_merge_state(
    *, repo: str, pr_number: int, runner: CommandRunner = default_cmd_runner,
) -> tuple[dict[str, JsonData] | None, str]:
    slug = repo.strip()
    if "/" not in slug:
        return None, f"invalid GitHub repo slug: {repo!r}"
    owner, name = slug.split("/", 1)
    res = runner([
        "gh", "api", "graphql", "-f", f"query={_PR_MERGE_STATE_QUERY}",
        "-f", f"owner={owner}", "-f", f"name={name}", "-F", f"number={pr_number}",
    ])
    if res.returncode != 0:
        return None, (res.stderr or res.stdout or "").strip() or f"gh api graphql exit {res.returncode}"
    try:
        payload: JsonData = json.loads(res.stdout) if res.stdout.strip() else {}
    except json.JSONDecodeError as exc:
        return None, f"invalid JSON ({exc})"
    pr_doc = (
        payload["data"]["repository"].get("pullRequest")
        if isinstance(payload, dict)
        and isinstance(payload.get("data"), dict)
        and isinstance(payload["data"].get("repository"), dict)
        else None
    )
    if not isinstance(pr_doc, dict):
        return None, "unexpected gh api graphql response"
    return pr_doc, ""


def _wait_for_pr_merged(
    pr: PromotionPR, *, repo_slug: str, deadline: float, interval: float,
    async_expected: bool, runner: CommandRunner, sleep_fn: SleepFn, clock_fn: ClockFn,
) -> tuple[bool, bool, str]:
    seen_queued, seen_auto, last_state = False, False, ""
    while True:
        doc, err = _query_pr_merge_state(repo=repo_slug, pr_number=pr.number, runner=runner)
        if err or doc is None:
            return False, True, f"auto-merge failed while polling PR #{pr.number}: {err}"

        state = str(doc.get("state") or "").upper()
        last_state = state or last_state
        head_oid = str(doc.get("headRefOid") or "").strip()
        if head_oid and head_oid != pr.head_sha:
            return False, True, f"auto-merge failed for PR #{pr.number}: head SHA drifted ({head_oid!r} != {pr.head_sha!r})"
        if state == "MERGED":
            return True, False, f"auto-merged PR #{pr.number} ({pr.head_sha[:12]}): {pr.url}"
        if state != "OPEN":
            return False, True, f"auto-merge failed for PR #{pr.number}: PR closed without merging"

        mq, auto_req = doc.get("mergeQueueEntry"), doc.get("autoMergeRequest")
        if isinstance(mq, dict) and mq:
            seen_queued = True
            if str(mq.get("state") or "").upper() == "UNMERGEABLE":
                return False, True, f"auto-merge failed for PR #{pr.number}: merge queue marked entry UNMERGEABLE"
        else:
            if seen_queued:
                return False, True, f"auto-merge failed for PR #{pr.number}: ejected from merge queue while still OPEN"
            if isinstance(auto_req, dict) and auto_req:
                seen_auto = True
            elif seen_auto:
                return False, True, f"auto-merge failed for PR #{pr.number}: auto-merge cancelled or ejected from merge queue while still OPEN"
            elif not async_expected:
                return True, False, f"auto-merged PR #{pr.number} ({pr.head_sha[:12]}): {pr.url}"

        now = clock_fn()
        if now >= deadline:
            return False, False, f"auto-merge deferred for PR #{pr.number}: timed out waiting for merge queue (state={last_state or 'unknown'})"
        sleep_fn(min(interval, deadline - now))


def auto_merge_promotion_pr(
    pr: PromotionPR,
    *,
    expected_manifest_relpath: str = "engines/verified.json",
    base_branch: str = "main",
    repo: str = "",
    wait_timeout_s: float = 480.0,
    grace_period_s: float = 25.0,
    poll_interval_s: float = 15.0,
    allow_no_checks_after_local_verify: bool = True,
    runner: CommandRunner = default_cmd_runner,
    sleep_fn: SleepFn = time.sleep,
    clock_fn: ClockFn = time.monotonic,
) -> tuple[bool, bool, str]:
    """Wait for commit-pinned PR CI and squash-merge only if scope, SHA, and checks are clean.

    Returns (merged, ci_failed, message).
    """
    repo_slug = _resolve_repo_slug(repo, runner)
    started = clock_fn()
    deadline = started + max(1.0, float(wait_timeout_s))
    grace_until = started + max(0.0, float(grace_period_s))
    interval = max(1.0, float(poll_interval_s))

    while True:
        if scope_err := _verify_pr_scope(
            pr, expected_manifest_relpath=expected_manifest_relpath,
            base_branch=base_branch, repo_slug=repo_slug, runner=runner,
        ):
            return False, True, f"auto-merge refused: {scope_err}"

        state, detail = _evaluate_commit_checks(repo_slug, pr.head_sha, runner=runner)
        if state == "failed":
            return False, True, f"auto-merge blocked for PR #{pr.number}: CI failed ({detail})"
        now = clock_fn()
        if state == "passed":
            if now >= grace_until:
                break
            if now >= deadline:
                return False, False, f"auto-merge deferred for PR #{pr.number}: grace window incomplete"
            sleep_fn(min(interval, grace_until - now, deadline - now))
            continue
        if state == "none":
            if now >= grace_until:
                if allow_no_checks_after_local_verify:
                    break
                return False, True, f"auto-merge refused for PR #{pr.number}: no CI checks registered"
            if now >= deadline:
                return False, False, f"auto-merge deferred for PR #{pr.number}: no checks before timeout"
            sleep_fn(min(interval, grace_until - now, deadline - now))
            continue
        if now >= deadline:
            return False, False, f"auto-merge deferred for PR #{pr.number}: CI still pending ({detail})"
        sleep_fn(min(interval, deadline - now))

    if scope_err := _verify_pr_scope(
        pr, expected_manifest_relpath=expected_manifest_relpath,
        base_branch=base_branch, repo_slug=repo_slug, runner=runner,
    ):
        return False, True, f"auto-merge refused before merge: {scope_err}"

    merge_res = runner([
        "gh", "pr", "merge", str(pr.number), "--repo", repo_slug,
        "--squash", "--delete-branch", "--match-head-commit", pr.head_sha,
    ])
    used_auto = False
    if merge_res.returncode != 0:
        detail = (merge_res.stderr or merge_res.stdout or "").strip()
        if not _is_merge_queue_error(detail):
            return False, True, f"auto-merge failed for PR #{pr.number}: {detail}"
        used_auto = True
        merge_res = runner([
            "gh", "pr", "merge", str(pr.number), "--repo", repo_slug,
            "--auto", "--squash", "--delete-branch",
        ])
        if merge_res.returncode != 0:
            auto_detail = (merge_res.stderr or merge_res.stdout or "").strip()
            return False, True, f"auto-merge failed to enqueue PR #{pr.number}: {auto_detail}"

    async_expected = used_auto or _is_async_merge_output(merge_res.stdout, merge_res.stderr)
    return _wait_for_pr_merged(
        pr,
        repo_slug=repo_slug,
        deadline=deadline,
        interval=interval,
        async_expected=async_expected,
        runner=runner,
        sleep_fn=sleep_fn,
        clock_fn=clock_fn,
    )
