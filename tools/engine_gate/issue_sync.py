"""Single-writer GitHub issue lifecycle for InferYard engine integration gate tracks."""

from __future__ import annotations

import json
import re
import subprocess
from collections.abc import Callable, Sequence
from dataclasses import dataclass
from datetime import UTC, datetime
from typing import TYPE_CHECKING

from ._util import REPO_ROOT
from .diagnose import redact_text
from .models import Attestation, JsonData, VerifiedCatalog, parse_utc
from .promote import PromotionReport, validate_target_attestation

if TYPE_CHECKING:
    from .healer import HealTask

type CommandRunner = Callable[[list[str]], subprocess.CompletedProcess[str]]

TRACK_MARKER_PREFIX = "engine-gate-track:"
FP_MARKER_PREFIX = "engine-gate-fp:"
VERSION_MARKER_PREFIX = "engine-gate-version:"


@dataclass(frozen=True)
class ResolvedTrack:
    track: str
    kind: str  # "promoted" or "baseline"
    version: str
    old_version: str
    verified_at: str


@dataclass(frozen=True)
class _ManagedIssue:
    number: int
    title: str
    body: str
    updated_at: str
    has_metadata: bool


def _default_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
    return subprocess.run(cmd, cwd=REPO_ROOT, capture_output=True, text=True, check=False)


def _extract_marker(body: str, prefix: str) -> str:
    match = re.search(rf"<!--\s*{re.escape(prefix)}([^\s>]+)\s*-->", body)
    return match.group(1) if match else ""


def _extract_title_version(title: str, track: str) -> str:
    prefix = f"[engine-gate] {track} "
    if not title.startswith(prefix):
        return ""
    rest = title[len(prefix):].strip().split()
    return rest[0] if rest else ""


def _parse_managed_track_issue(
    item: dict[str, JsonData], track: str, *, allow_minimal_stub: bool
) -> _ManagedIssue | None:
    raw_num = item.get("number")
    if not isinstance(raw_num, int) or isinstance(raw_num, bool):
        return None
    has_metadata = "title" in item or "body" in item
    if not has_metadata:
        if not allow_minimal_stub:
            return None
        return _ManagedIssue(raw_num, "", "", "", False)
    title = str(item.get("title") or "")
    body = str(item.get("body") or "")
    updated_at = str(item.get("updatedAt") or "")
    is_managed = (
        _extract_marker(body, TRACK_MARKER_PREFIX) == track
        or (title.startswith(f"[engine-gate] {track} ") and FP_MARKER_PREFIX in body)
    )
    if not is_managed:
        return None
    return _ManagedIssue(raw_num, title, body, updated_at, True)


def _list_managed_track_issues(
    track: str,
    *,
    repo_flags: list[str],
    runner: CommandRunner,
    allow_minimal_stub: bool,
    context: str,
) -> list[_ManagedIssue]:
    query = f'"[engine-gate] {track}"'
    res = runner([
        "gh", "issue", "list", *repo_flags, "--state", "open",
        "--search", query, "--limit", "50", "--json", "number,title,body,updatedAt",
    ])
    if res.returncode != 0:
        raise RuntimeError(f"gh issue list failed for {context}: {(res.stderr or res.stdout).strip()}")
    if not res.stdout.strip():
        return []
    parsed: JsonData = json.loads(res.stdout)
    if not isinstance(parsed, list):
        return []
    matched: list[_ManagedIssue] = []
    for item in parsed:
        if isinstance(item, dict):
            parsed_issue = _parse_managed_track_issue(item, track, allow_minimal_stub=allow_minimal_stub)
            if parsed_issue is not None:
                matched.append(parsed_issue)
    matched.sort(key=lambda issue: issue.number)
    return matched


def _render_blocked_issue_body(task: HealTask) -> str:
    body_lines = [
        f"<!-- {TRACK_MARKER_PREFIX}{task.track} -->",
        f"<!-- {FP_MARKER_PREFIX}{task.fingerprint} -->",
        f"<!-- {VERSION_MARKER_PREFIX}{task.candidate_version} -->",
        f"Engine gate blocked `{task.track}` (`{task.old_version}` -> `{task.candidate_version}`).",
        "",
        "### Reasons",
        *[f"- {r}" for r in task.reasons],
    ]
    if task.diagnoses:
        body_lines.extend([
            "",
            "### Diagnosis",
            *[
                f"- `{d.target}` (`{d.failed_stage}` / `{d.failure_class}`): {d.reason}"
                for d in task.diagnoses
            ],
        ])
    if task.repro_commands:
        deduped_repros = tuple(dict.fromkeys(cmd.replace("/private/tmp/", "/tmp/") for cmd in task.repro_commands))
        body_lines.extend(["", "### Repro", *[f"```bash\n{cmd}\n```" for cmd in deduped_repros]])
    return redact_text("\n".join(body_lines)) + "\n"


def report_blocked_issues(
    tasks: Sequence[HealTask], *, repo: str = "", dry_run: bool = True, runner: CommandRunner = _default_runner
) -> list[str]:
    """Maintain one active GitHub issue per blocked engine track and archive duplicate legacy issues."""
    actions: list[str] = []
    repo_flags = ["--repo", repo] if repo.strip() else []
    for task in tasks:
        marker = f"{FP_MARKER_PREFIX}{task.fingerprint}"
        title = f"[engine-gate] {task.track} {task.candidate_version} blocked ({task.action.lower()})"
        body = _render_blocked_issue_body(task)
        if dry_run:
            actions.append(f"[dry-run] issue {marker}: {title}")
            continue

        matched = _list_managed_track_issues(
            task.track, repo_flags=repo_flags, runner=runner, allow_minimal_stub=True, context=marker,
        )
        if not matched:
            crt = runner(["gh", "issue", "create", *repo_flags, "--title", title, "--body", body])
            if crt.returncode != 0:
                raise RuntimeError(f"gh issue create failed: {(crt.stderr or crt.stdout).strip()}")
            actions.append(f"created {crt.stdout.strip()} ({marker})")
            continue

        primary = matched[-1]
        for dup in matched[:-1]:
            close_msg = f"Superseded by #{primary.number} (single-active engine-gate issue for `{task.track}`)."
            cls = runner(["gh", "issue", "close", str(dup.number), *repo_flags, "--comment", close_msg])
            if cls.returncode != 0:
                raise RuntimeError(f"gh issue close #{dup.number} failed: {(cls.stderr or cls.stdout).strip()}")
            actions.append(f"closed duplicate #{dup.number} -> #{primary.number} ({task.track})")

        if (
            primary.has_metadata
            and primary.title == title
            and _extract_marker(primary.body, TRACK_MARKER_PREFIX) == task.track
            and _extract_marker(primary.body, FP_MARKER_PREFIX) == task.fingerprint
            and _extract_marker(primary.body, VERSION_MARKER_PREFIX) == task.candidate_version
        ):
            actions.append(f"unchanged #{primary.number} ({marker})")
            continue

        if primary.has_metadata:
            edt = runner(["gh", "issue", "edit", str(primary.number), *repo_flags, "--title", title, "--body", body])
            if edt.returncode != 0:
                raise RuntimeError(f"gh issue edit #{primary.number} failed: {(edt.stderr or edt.stdout).strip()}")
        upd = runner(["gh", "issue", "comment", str(primary.number), *repo_flags, "--body", body])
        if upd.returncode != 0:
            raise RuntimeError(f"gh issue comment #{primary.number} failed: {(upd.stderr or upd.stdout).strip()}")
        actions.append(f"commented #{primary.number} ({marker})")
    return actions


def _earliest_tested_at(attestations: Sequence[Attestation]) -> str:
    return min(parse_utc(att.tested_at) for att in attestations).strftime("%Y-%m-%dT%H:%M:%SZ")


def collect_verified_tracks(
    base_catalog: VerifiedCatalog,
    report: PromotionReport,
    attestations: Sequence[Attestation],
    *,
    blocked_tracks: set[str],
    awaiting_tracks: set[str],
    pr_merged: bool,
    max_age_days: int = 7,
    now: datetime | None = None,
) -> list[ResolvedTrack]:
    """Return tracks verified cleanly enough to close their managed engine-gate issue."""
    now_dt = now.astimezone(UTC) if now is not None else datetime.now(UTC)
    resolved: list[ResolvedTrack] = []

    if pr_merged:
        for promo in report.promoted:
            if promo.track in blocked_tracks or promo.track in awaiting_tracks:
                continue
            merged_rel = report.merged_catalog.get_track(promo.track)
            req_targets = set(merged_rel.verification.required_targets)
            req_atts = [att for att in promo.attestations if att.target in req_targets] or list(promo.attestations)
            if not req_atts:
                continue
            resolved.append(ResolvedTrack(
                track=promo.track, kind="promoted", version=promo.new_version,
                old_version=promo.old_version, verified_at=_earliest_tested_at(req_atts),
            ))

    base_by_track = {rel.track: rel for rel in base_catalog.all_releases()}
    for track in report.unchanged:
        if track in blocked_tracks or track in awaiting_tracks:
            continue
        base_rel = base_by_track.get(track)
        if base_rel is None or not base_rel.verification.required_targets:
            continue
        verified_atts: list[Attestation] = []
        for req_target in base_rel.verification.required_targets:
            pool = [a for a in attestations if a.target == req_target and a.track in ("", track)]
            valid = [
                att for att in pool
                if not validate_target_attestation(
                    base_catalog, base_rel, req_target, att,
                    now=now_dt, max_age_days=max_age_days, require_version_match=True,
                )
            ]
            if not valid:
                verified_atts.clear()
                break
            verified_atts.append(max(valid, key=lambda att: parse_utc(att.tested_at)))
        if verified_atts:
            resolved.append(ResolvedTrack(
                track=track, kind="baseline", version=base_rel.version,
                old_version=base_rel.version, verified_at=_earliest_tested_at(verified_atts),
            ))
    return resolved


def resolve_healed_issues(
    resolved_tracks: Sequence[ResolvedTrack],
    *,
    repo: str = "",
    dry_run: bool = True,
    runner: CommandRunner = _default_runner,
) -> list[str]:
    """Close managed engine-gate issues whose track passed full verification, refusing stale reruns."""
    actions: list[str] = []
    repo_flags = ["--repo", repo] if repo.strip() else []
    for item in resolved_tracks:
        if dry_run:
            actions.append(f"[dry-run] resolve {item.track} ({item.kind} {item.version})")
            continue
        matched = _list_managed_track_issues(
            item.track, repo_flags=repo_flags, runner=runner, allow_minimal_stub=False, context=f"resolve:{item.track}",
        )
        verified_dt = parse_utc(item.verified_at)
        for issue in matched:
            issue_ver = _extract_marker(issue.body, VERSION_MARKER_PREFIX) or _extract_title_version(issue.title, item.track)
            issue_updated: datetime | None = None
            if issue.updated_at:
                try:
                    issue_updated = parse_utc(issue.updated_at)
                except ValueError:
                    issue_updated = None

            if item.kind == "baseline":
                if issue_ver != item.version:
                    actions.append(f"skipped #{issue.number} ({item.track}: tracks {issue_ver or 'unknown'}, baseline={item.version})")
                    continue
                if issue_updated is not None and issue_updated > verified_dt:
                    actions.append(f"skipped #{issue.number} ({item.track}: stale baseline rerun older than issue update)")
                    continue
            elif issue_updated is not None and issue_updated > verified_dt:
                actions.append(f"skipped #{issue.number} ({item.track}: stale promotion rerun older than {issue_ver or 'issue update'})")
                continue

            if item.kind == "promoted":
                detail = f"Engine gate promoted and merged `{item.track}` (`{item.old_version}` -> `{item.version}`) across all required targets."
            else:
                detail = f"Engine gate verified baseline `{item.track}` `{item.version}` across all required targets."
            cls = runner(["gh", "issue", "close", str(issue.number), *repo_flags, "--comment", detail])
            if cls.returncode != 0:
                raise RuntimeError(f"gh issue close #{issue.number} failed: {(cls.stderr or cls.stdout).strip()}")
            actions.append(f"closed #{issue.number} ({item.track}: {item.kind} {item.version})")
    return actions
