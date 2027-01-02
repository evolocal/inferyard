#!/usr/bin/env python3
"""Zero-rebuild release promotion verification and stale draft release cleanup helpers."""

from __future__ import annotations

import argparse
import json
import os
import re
import subprocess
import sys
from pathlib import Path
from typing import Protocol

_RUN_ID_RE = re.compile(r"^[1-9][0-9]*$")


class RunnerFn(Protocol):
    def __call__(
        self,
        args: list[str],
        *,
        capture_output: bool = True,
        text: bool = True,
        check: bool = False,
    ) -> subprocess.CompletedProcess[str]: ...


def validate_promote_inputs(*, promote_from_run_id: str, draft: bool) -> str:
    run_id = promote_from_run_id.strip()
    if not run_id:
        return ""
    if _RUN_ID_RE.fullmatch(run_id) is None:
        raise SystemExit(f"invalid promote_from_run_id: {promote_from_run_id!r} (expected positive integer workflow run ID)")
    if draft:
        raise SystemExit("promote_from_run_id cannot be combined with draft=true (promotion publishes a non-draft release)")
    return run_id


def _gh_api_stdout(endpoint: str, *, runner: RunnerFn = subprocess.run) -> str:
    proc = runner(["gh", "api", endpoint], capture_output=True, text=True, check=False)
    if proc.returncode != 0:
        raise SystemExit(f"gh api {endpoint} failed (exit {proc.returncode}): {(proc.stderr or proc.stdout).strip()}")
    return proc.stdout or "{}"


def verify_promoted_run(
    *,
    repo: str,
    run_id: str,
    source_json: Path,
    expected_version: str,
    expected_source_commit: str,
    runner: RunnerFn = subprocess.run,
) -> dict[str, str]:
    clean_id = validate_promote_inputs(promote_from_run_id=run_id, draft=False)
    if not clean_id:
        raise SystemExit("promote_from_run_id is required")
    if not source_json.is_file():
        raise SystemExit(f"promoted run {clean_id} is missing release-source.json at {source_json}")

    meta = json.loads(source_json.read_text(encoding="utf-8"))
    got_version = str(meta.get("version") or "").strip()
    got_commit = str(meta.get("source_commit") or "").strip().lower()
    want_version = expected_version.strip().lstrip("v")
    want_commit = expected_source_commit.strip().lower()
    if got_version != want_version:
        raise SystemExit(f"promoted run {clean_id} version mismatch: artifact={got_version!r} != requested={want_version!r}")
    if got_commit != want_commit:
        raise SystemExit(f"promoted run {clean_id} source_commit mismatch: artifact={got_commit!r} != requested={want_commit!r}")

    run_ep = f"repos/{repo}/actions/runs/{clean_id}"
    try:
        run_doc = json.loads(_gh_api_stdout(run_ep, runner=runner))
    except json.JSONDecodeError as exc:
        raise SystemExit(f"invalid JSON from gh api {run_ep}: {exc}") from exc
    if not isinstance(run_doc, dict):
        raise SystemExit(f"unexpected workflow run payload for {clean_id}")
    wf_path = str(run_doc.get("path") or "")
    if wf_path != ".github/workflows/release.yml":
        raise SystemExit(f"promoted run {clean_id} belongs to {wf_path!r}, expected '.github/workflows/release.yml'")
    if str(run_doc.get("status") or "") != "completed":
        raise SystemExit(f"promoted run {clean_id} is not completed (status={run_doc.get('status')!r})")
    if str(run_doc.get("conclusion") or "") != "success":
        raise SystemExit(f"promoted run {clean_id} did not succeed (conclusion={run_doc.get('conclusion')!r})")

    jobs_ep = f"repos/{repo}/actions/runs/{clean_id}/jobs?per_page=100"
    try:
        jobs_doc = json.loads(_gh_api_stdout(jobs_ep, runner=runner))
    except json.JSONDecodeError as exc:
        raise SystemExit(f"invalid JSON from gh api {jobs_ep}: {exc}") from exc
    jobs = jobs_doc.get("jobs") if isinstance(jobs_doc, dict) else None
    if not isinstance(jobs, list) or not jobs:
        raise SystemExit(f"promoted run {clean_id} returned no jobs")

    required_studio = {"Studio (darwin-arm64)", "Studio (linux-amd64)", "Studio (windows-amd64)"}
    studio_passed: set[str] = set()
    for job in jobs:
        if not isinstance(job, dict):
            continue
        name = str(job.get("name") or "")
        conclusion = str(job.get("conclusion") or "")
        if name in required_studio:
            if conclusion != "success":
                raise SystemExit(f"promoted run {clean_id} build job {name!r} did not succeed (conclusion={conclusion!r})")
            studio_passed.add(name)
        elif name.startswith("Native device acceptance ("):
            if conclusion != "success":
                raise SystemExit(f"promoted run {clean_id} acceptance job {name!r} did not succeed (conclusion={conclusion!r})")

    missing_studio = sorted(required_studio - studio_passed)
    if missing_studio:
        raise SystemExit(f"promoted run {clean_id} is missing successful Studio build jobs: {', '.join(missing_studio)}")
    return {"run_id": clean_id, "version": got_version, "source_commit": got_commit}


def cleanup_stale_draft(
    *,
    repo: str,
    tag: str,
    allow_published: bool = False,
    runner: RunnerFn = subprocess.run,
) -> list[int]:
    rel_ep = f"repos/{repo}/releases?per_page=100"
    try:
        releases = json.loads(_gh_api_stdout(rel_ep, runner=runner))
    except json.JSONDecodeError as exc:
        raise SystemExit(f"invalid JSON from gh api {rel_ep}: {exc}") from exc
    if not isinstance(releases, list):
        raise SystemExit(f"unexpected releases payload for {repo}")
    deleted_ids: list[int] = []
    for rel in releases:
        if not isinstance(rel, dict) or str(rel.get("tag_name") or "") != tag:
            continue
        rel_id = rel.get("id")
        if not bool(rel.get("draft")):
            if not allow_published:
                raise SystemExit(f"refusing to delete already-published non-draft release {tag} (id={rel_id})")
            continue
        if not isinstance(rel_id, int):
            continue
        item_ep = f"repos/{repo}/releases/{rel_id}"
        try:
            fresh = json.loads(_gh_api_stdout(item_ep, runner=runner))
        except json.JSONDecodeError as exc:
            raise SystemExit(f"invalid JSON from gh api {item_ep}: {exc}") from exc
        if not isinstance(fresh, dict) or str(fresh.get("tag_name") or "") != tag:
            raise SystemExit(f"release {rel_id} changed tag while verifying stale draft for {tag}")
        if not bool(fresh.get("draft")):
            if not allow_published:
                raise SystemExit(f"release {tag} (id={rel_id}) became published before stale draft deletion; aborting")
            continue
        proc = runner(["gh", "api", "-X", "DELETE", item_ep], capture_output=True, text=True, check=False)
        if proc.returncode != 0:
            raise SystemExit(f"failed to delete stale draft release {tag} (id={rel_id}): {(proc.stderr or proc.stdout).strip()}")
        deleted_ids.append(rel_id)
    return deleted_ids


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="cmd", required=True)

    p_val = sub.add_parser("validate-promote-inputs")
    p_val.add_argument("--promote-from-run-id", default="")
    p_val.add_argument("--draft", default="false")

    p_ver = sub.add_parser("verify-promoted-run")
    p_ver.add_argument("--repo", required=True)
    p_ver.add_argument("--run-id", required=True)
    p_ver.add_argument("--source-json", type=Path, required=True)
    p_ver.add_argument("--expected-version", required=True)
    p_ver.add_argument("--expected-source-commit", required=True)

    p_clean = sub.add_parser("cleanup-stale-draft")
    p_clean.add_argument("--repo", required=True)
    p_clean.add_argument("--tag", required=True)
    p_clean.add_argument("--allow-published", action="store_true")

    args = parser.parse_args(argv)
    if args.cmd == "validate-promote-inputs":
        clean_id = validate_promote_inputs(
            promote_from_run_id=args.promote_from_run_id,
            draft=str(args.draft).strip().lower() == "true",
        )
        if gh_out := os.environ.get("GITHUB_OUTPUT"):
            with Path(gh_out).open("a", encoding="utf-8") as fh:
                fh.write(f"promote_from_run_id={clean_id}\n")
        print(f"promote_from_run_id={clean_id or 'none'}")
    elif args.cmd == "verify-promoted-run":
        info = verify_promoted_run(
            repo=args.repo,
            run_id=args.run_id,
            source_json=args.source_json,
            expected_version=args.expected_version,
            expected_source_commit=args.expected_source_commit,
        )
        print(f"Verified promoted run {info['run_id']} for v{info['version']} @ {info['source_commit'][:12]}")
    elif args.cmd == "cleanup-stale-draft":
        deleted = cleanup_stale_draft(repo=args.repo, tag=args.tag, allow_published=bool(args.allow_published))
        if deleted:
            print(f"Deleted stale draft release(s) for {args.tag}: {deleted}")
        else:
            print(f"No stale draft release found for {args.tag}.")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
