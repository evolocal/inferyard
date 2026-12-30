#!/usr/bin/env python3
"""Deterministic daily ops preflight across InferYard CI, website CI, issues, and BJT curfew."""

from __future__ import annotations

import argparse
import json
import subprocess
import sys
import tempfile
from collections.abc import Callable, Sequence
from dataclasses import dataclass
from datetime import UTC, datetime, timedelta, timezone
from pathlib import Path
from zoneinfo import ZoneInfo, ZoneInfoNotFoundError

type JsonData = str | int | float | bool | None | list[JsonData] | dict[str, JsonData]
type CommandRunner = Callable[[list[str]], subprocess.CompletedProcess[str]]

DEFAULT_INFERYARD_REPO = "evolocal/inferyard"
DEFAULT_WEBSITE_REPO = "evolocal/website"
DEFAULT_FEEDBACK_PROJECT_REF = "qyztxpuzteyninwldgps"
TRIAGE_WARNING_STEP = "surface ai triage failure warning"
AWAITING_RUNNER_WARNING_STEP = "surface engine gate awaiting-runner warning"
FINALIZE_UPLOAD_STEP = "upload finalize summary and heal plan"
ENGINE_GATE_FINALIZE_ARTIFACT = "engine-gate-finalize"
DAILY_MAX_AGE_HOURS = 20.0
INGEST_MAX_AGE_HOURS = 28.0
_FAILED = frozenset({"failure", "timed_out", "cancelled", "action_required", "startup_failure"})


@dataclass(frozen=True)
class CurfewStatus:
    bjt_now: str
    curfew_bjt: str
    curfew_reached: bool
    minutes_until_curfew: int

    def to_dict(self) -> dict[str, JsonData]:
        return {"bjt_now": self.bjt_now, "curfew_bjt": self.curfew_bjt, "curfew_reached": self.curfew_reached, "minutes_until_curfew": self.minutes_until_curfew}


@dataclass(frozen=True)
class WorkflowSummary:
    repo: str
    workflow: str
    status: str
    conclusion: str
    run_id: int | None
    url: str
    created_at: str
    failed_jobs: tuple[str, ...]
    triage_warning_triggered: bool
    error: str = ""
    age_hours: float | None = None
    stale: bool = False
    awaiting_runner_warning_triggered: bool = False
    finalize_artifact_uploaded: bool = False

    def to_dict(self) -> dict[str, JsonData]:
        return {
            "repo": self.repo, "workflow": self.workflow, "status": self.status, "conclusion": self.conclusion,
            "run_id": self.run_id, "url": self.url, "created_at": self.created_at,
            "failed_jobs": list(self.failed_jobs), "triage_warning_triggered": self.triage_warning_triggered,
            "awaiting_runner_warning_triggered": self.awaiting_runner_warning_triggered,
            "error": self.error, "age_hours": self.age_hours, "stale": self.stale,
        }


@dataclass(frozen=True)
class IssueSummary:
    number: int
    title: str
    url: str

    def to_dict(self) -> dict[str, JsonData]:
        return {"number": self.number, "title": self.title, "url": self.url}


@dataclass(frozen=True)
class AwaitingTrackSummary:
    track: str
    old_version: str
    candidate_version: str
    reasons: tuple[str, ...]

    def to_dict(self) -> dict[str, JsonData]:
        return {
            "track": self.track, "old_version": self.old_version,
            "candidate_version": self.candidate_version, "reasons": list(self.reasons),
        }


@dataclass(frozen=True)
class FeedbackSummary:
    status: str
    open_count: int | None
    detail: str

    def to_dict(self) -> dict[str, JsonData]:
        return {"status": self.status, "open_count": self.open_count, "detail": self.detail}


@dataclass(frozen=True)
class PreflightReport:
    curfew: CurfewStatus
    inferyard_hardware_train: WorkflowSummary
    inferyard_engine_radar: WorkflowSummary
    auto_heal_issues: tuple[IssueSummary, ...]
    blocked_engine_gate_issues: tuple[IssueSummary, ...]
    auto_heal_error: str
    website_ingest: WorkflowSummary
    website_ci: WorkflowSummary
    website_deploy: WorkflowSummary
    feedback: FeedbackSummary
    needs_attention: bool
    attention_reasons: tuple[str, ...]
    awaiting_engine_gate_tracks: tuple[AwaitingTrackSummary, ...] = ()

    def to_dict(self) -> dict[str, JsonData]:
        return {
            "curfew": self.curfew.to_dict(),
            "inferyard_hardware_train": self.inferyard_hardware_train.to_dict(),
            "inferyard_engine_radar": self.inferyard_engine_radar.to_dict(),
            "auto_heal_issues": [i.to_dict() for i in self.auto_heal_issues],
            "blocked_engine_gate_issues": [i.to_dict() for i in self.blocked_engine_gate_issues],
            "awaiting_engine_gate_tracks": [t.to_dict() for t in self.awaiting_engine_gate_tracks],
            "auto_heal_error": self.auto_heal_error,
            "website_ingest": self.website_ingest.to_dict(), "website_ci": self.website_ci.to_dict(),
            "website_deploy": self.website_deploy.to_dict(),
            "feedback": self.feedback.to_dict(), "needs_attention": self.needs_attention,
            "attention_reasons": list(self.attention_reasons),
        }


def default_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
    return subprocess.run(cmd, capture_output=True, text=True, check=False)


def compute_curfew(now: datetime | None = None, *, curfew_hour: int = 6, curfew_minute: int = 30) -> CurfewStatus:
    try:
        tz: ZoneInfo | timezone = ZoneInfo("Asia/Shanghai")
    except ZoneInfoNotFoundError:
        tz = timezone(timedelta(hours=8))
    current = (datetime.now(UTC) if now is None else now).astimezone(tz)
    now_mins, limit_mins = current.hour * 60 + current.minute, curfew_hour * 60 + curfew_minute
    reached = now_mins >= limit_mins
    return CurfewStatus(
        current.isoformat(timespec="seconds"), f"{curfew_hour:02d}:{curfew_minute:02d}",
        reached, 0 if reached else limit_mins - now_mins,
    )


def _parse_json(raw: str) -> tuple[JsonData, str]:
    try:
        parsed: JsonData = json.loads(raw)
        return parsed, ""
    except ValueError as exc:
        return None, f"invalid JSON: {exc}"


def _parse_utc_timestamp(raw: str) -> datetime | None:
    text = raw.strip()
    if not text:
        return None
    try:
        dt = datetime.fromisoformat(text.replace("Z", "+00:00"))
    except ValueError:
        return None
    return dt.replace(tzinfo=UTC) if dt.tzinfo is None else dt.astimezone(UTC)


def _inspect_run_jobs(
    repo: str, run_id: int, *, check_triage_warning: bool, check_awaiting_warning: bool = False, runner: CommandRunner
) -> tuple[tuple[str, ...], bool, bool, bool, str]:
    res = runner(["gh", "api", f"repos/{repo}/actions/runs/{run_id}/jobs?per_page=100"])
    if res.returncode != 0:
        return (), False, False, False, (res.stderr or res.stdout).strip() or f"gh api jobs exit {res.returncode}"
    doc, err = _parse_json(res.stdout)
    if err or not isinstance(doc, dict):
        return (), False, False, False, err or "jobs response is not a JSON object"
    failed: list[str] = []
    triage_triggered, awaiting_triggered, finalize_uploaded = False, False, False
    for job in (doc.get("jobs") if isinstance(doc.get("jobs"), list) else []):
        if not isinstance(job, dict):
            continue
        if str(job.get("conclusion") or "").lower() in _FAILED:
            failed.append(str(job.get("name") or "job"))
        if (check_triage_warning or check_awaiting_warning) and isinstance(steps := job.get("steps"), list):
            for step in steps:
                if not isinstance(step, dict):
                    continue
                name = str(step.get("name") or "").lower()
                concl = str(step.get("conclusion") or "").lower()
                if check_triage_warning and TRIAGE_WARNING_STEP in name and concl not in ("", "skipped"):
                    triage_triggered = True
                if check_awaiting_warning and AWAITING_RUNNER_WARNING_STEP in name and concl not in ("", "skipped"):
                    awaiting_triggered = True
                if check_awaiting_warning and FINALIZE_UPLOAD_STEP in name and concl == "success":
                    finalize_uploaded = True
    return tuple(failed), triage_triggered, awaiting_triggered, finalize_uploaded, ""


def inspect_engine_gate_awaiting(
    repo: str, run_id: int | None, *, expected: bool = False, runner: CommandRunner = default_runner
) -> tuple[tuple[AwaitingTrackSummary, ...], str]:
    if run_id is None:
        return (), ""
    with tempfile.TemporaryDirectory(prefix="inferyard-preflight-eg-") as tmp:
        res = runner([
            "gh", "run", "download", str(run_id), "--repo", repo,
            "-n", ENGINE_GATE_FINALIZE_ARTIFACT, "-D", tmp,
        ])
        if res.returncode != 0:
            if not expected:
                return (), ""
            detail = (res.stderr or res.stdout).strip() or f"exit {res.returncode}"
            return (), f"engine-gate-finalize artifact download failed ({detail})"
        plan_file = Path(tmp) / "heal-plan.json"
        if not plan_file.is_file():
            return (), "engine-gate-finalize artifact missing heal-plan.json" if expected else ""
        doc, err = _parse_json(plan_file.read_text(encoding="utf-8"))
        if err or not isinstance(doc, dict) or not isinstance(raw_items := doc.get("awaiting_runner"), list):
            return (), f"engine-gate-finalize invalid heal-plan.json ({err or 'missing awaiting_runner'})"
        tracks: list[AwaitingTrackSummary] = []
        for item in raw_items:
            if not isinstance(item, dict):
                continue
            track, cand = str(item.get("track") or "").strip(), str(item.get("candidate_version") or "").strip()
            if not track or not cand:
                continue
            old = str(item.get("old_version") or "").strip()
            reasons = tuple(str(r) for r in (item.get("reasons") if isinstance(item.get("reasons"), list) else []) if str(r))
            tracks.append(AwaitingTrackSummary(track, old, cand, reasons))
        return tuple(tracks), ""


def inspect_workflow(
    repo: str, workflow: str, *, branch: str = "main",
    check_triage_warning: bool = False, check_awaiting_warning: bool = False, max_age_hours: float | None = None,
    now: datetime | None = None, runner: CommandRunner = default_runner,
) -> WorkflowSummary:
    res = runner(["gh", "run", "list", "--repo", repo, "--workflow", workflow, "--branch", branch, "--limit", "1", "--json", "databaseId,status,conclusion,url,createdAt"])
    if res.returncode != 0:
        msg = (res.stderr or res.stdout).strip() or f"gh run list exit {res.returncode}"
        if any(tok in msg.lower() for tok in ("could not find any workflows", "http 404", "not found")):
            return WorkflowSummary(repo, workflow, "not_found", "", None, "", "", (), False)
        return WorkflowSummary(repo, workflow, "error", "", None, "", "", (), False, msg)
    doc, err = _parse_json(res.stdout or "[]")
    if err or not isinstance(doc, list):
        return WorkflowSummary(repo, workflow, "error", "", None, "", "", (), False, err or "unexpected run list JSON")
    if not doc or not isinstance(doc[0], dict):
        return WorkflowSummary(repo, workflow, "none", "", None, "", "", (), False)
    row = doc[0]
    run_id = int(raw_id) if isinstance(raw_id := row.get("databaseId"), int) and not isinstance(raw_id, bool) else None
    status, conclusion = str(row.get("status") or "").lower(), str(row.get("conclusion") or "").lower()
    created_at = str(row.get("createdAt") or "")
    age_hours: float | None = None
    stale = False
    if (created_dt := _parse_utc_timestamp(created_at)) is not None:
        now_utc = (datetime.now(UTC) if now is None else now).astimezone(UTC)
        raw_age_hours = max(0.0, (now_utc - created_dt).total_seconds() / 3600.0)
        age_hours = round(raw_age_hours, 2)
        if max_age_hours is not None and raw_age_hours > max_age_hours:
            stale = True
    failed_jobs, triage_triggered, awaiting_triggered, finalize_uploaded, job_err = (), False, False, False, ""
    if run_id is not None and (check_triage_warning or check_awaiting_warning or status != "completed" or conclusion in _FAILED):
        failed_jobs, triage_triggered, awaiting_triggered, finalize_uploaded, job_err = _inspect_run_jobs(
            repo, run_id, check_triage_warning=check_triage_warning,
            check_awaiting_warning=check_awaiting_warning, runner=runner,
        )
    return WorkflowSummary(
        repo, workflow, status, conclusion, run_id, str(row.get("url") or ""), created_at,
        failed_jobs, triage_triggered, job_err, age_hours=age_hours, stale=stale,
        awaiting_runner_warning_triggered=awaiting_triggered, finalize_artifact_uploaded=finalize_uploaded,
    )


def inspect_engine_gate_issues(
    repo: str, *, runner: CommandRunner = default_runner
) -> tuple[tuple[IssueSummary, ...], tuple[IssueSummary, ...], str]:
    res = runner(["gh", "issue", "list", "--repo", repo, "--state", "open", "--limit", "100", "--json", "number,title,labels,url"])
    if res.returncode != 0:
        return (), (), (res.stderr or res.stdout).strip() or f"gh issue list exit {res.returncode}"
    doc, err = _parse_json(res.stdout or "[]")
    if err or not isinstance(doc, list):
        return (), (), err or "unexpected issue list JSON"
    auto_heal: list[IssueSummary] = []
    blocked: list[IssueSummary] = []
    for item in doc:
        if not isinstance(item, dict):
            continue
        if not isinstance(num := item.get("number"), int) or isinstance(num, bool):
            continue
        title = str(item.get("title") or "")
        title_low = title.lower()
        labels = [str(lb.get("name") or "").lower() for lb in (item.get("labels") if isinstance(item.get("labels"), list) else []) if isinstance(lb, dict)]
        summary = IssueSummary(num, title, str(item.get("url") or ""))
        if any(k in title_low for k in ("auto_heal", "auto-heal")) or any("auto_heal" in lb or "auto-heal" in lb for lb in labels):
            auto_heal.append(summary)
        elif "[engine-gate]" in title_low or any("engine-gate" in lb for lb in labels):
            blocked.append(summary)
    return tuple(auto_heal), tuple(blocked), ""


def inspect_auto_heal_issues(repo: str, *, runner: CommandRunner = default_runner) -> tuple[tuple[IssueSummary, ...], str]:
    auto_heal, _, err = inspect_engine_gate_issues(repo, runner=runner)
    return auto_heal, err


def _parse_feedback_count(raw: str) -> int | None:
    doc, err = _parse_json(raw.strip())
    if err:
        return None
    if isinstance(doc, list):
        return len(doc)
    if isinstance(doc, dict):
        for key in ("open_count", "count"):
            if isinstance(val := doc.get(key), int) and not isinstance(val, bool):
                return val
        if isinstance(tickets := doc.get("tickets"), list):
            return len(tickets)
    return None


def inspect_feedback(
    script_path: Path | None,
    *,
    project_ref: str = DEFAULT_FEEDBACK_PROJECT_REF,
    runner: CommandRunner = default_runner,
) -> FeedbackSummary:
    if script_path is None:
        return FeedbackSummary("skipped", None, "no --feedback-script provided")
    resolved = script_path.expanduser()
    if not resolved.is_file():
        return FeedbackSummary("skipped", None, f"script not found: {resolved}")
    if resolved.suffix in {".mjs", ".js", ".cjs"}:
        with tempfile.TemporaryDirectory(prefix="inferyard-preflight-fb-") as tmp:
            cmd = ["node", str(resolved), "pull", "--project-ref", project_ref, "--out", tmp]
            try:
                res = runner(cmd)
            except OSError as exc:
                return FeedbackSummary("skipped", None, f"execution failed: {exc}")
            if res.returncode != 0:
                return FeedbackSummary("skipped", None, f"unavailable (exit {res.returncode})")
            index_file = Path(tmp) / "index.json"
            if not index_file.is_file():
                return FeedbackSummary("skipped", None, "missing index.json from feedback pull")
            count = _parse_feedback_count(index_file.read_text(encoding="utf-8"))
            if count is None:
                return FeedbackSummary("skipped", None, "unparseable index.json from feedback pull")
            return FeedbackSummary("ok", count, f"{count} open ticket(s)")
    cmd = [sys.executable, str(resolved)] if resolved.suffix == ".py" else ["bash", str(resolved)]
    try:
        res = runner(cmd)
    except OSError as exc:
        return FeedbackSummary("skipped", None, f"execution failed: {exc}")
    if res.returncode != 0:
        first = ((res.stderr or res.stdout).strip().splitlines() or [f"exit {res.returncode}"])[0]
        return FeedbackSummary("skipped", None, f"unavailable ({first})")
    if (count := _parse_feedback_count(res.stdout)) is not None:
        return FeedbackSummary("ok", count, f"{count} open ticket(s)")
    nonempty = [ln for ln in res.stdout.splitlines() if ln.strip()]
    return FeedbackSummary("ok", len(nonempty), f"{len(nonempty)} line(s)")


def _collect_workflow_reasons(
    wf: WorkflowSummary, *, require_present: bool, require_completed: bool
) -> list[str]:
    reasons: list[str] = []
    if wf.error:
        reasons.append(f"{wf.repo}/{wf.workflow}: {wf.error}")
    elif require_present and wf.status in ("none", "not_found"):
        reasons.append(f"{wf.repo}/{wf.workflow} missing ({wf.status})")
    elif require_completed and wf.status != "completed":
        reasons.append(f"{wf.repo}/{wf.workflow} not completed ({wf.status})")
    elif wf.failed_jobs:
        reasons.append(f"{wf.repo}/{wf.workflow} failed jobs: {', '.join(wf.failed_jobs)}")
    elif wf.conclusion in _FAILED:
        reasons.append(f"{wf.repo}/{wf.workflow} conclusion={wf.conclusion}")
    if wf.stale:
        reasons.append(f"{wf.repo}/{wf.workflow} stale ({wf.age_hours}h old)")
    if wf.triage_warning_triggered:
        reasons.append(f"{wf.repo}/{wf.workflow} triggered AI triage failure warning")
    if wf.awaiting_runner_warning_triggered:
        reasons.append(f"{wf.repo}/{wf.workflow} triggered engine-gate awaiting-runner warning")
    return reasons


def run_preflight(
    *, inferyard_repo: str = DEFAULT_INFERYARD_REPO, website_repo: str = DEFAULT_WEBSITE_REPO,
    branch: str = "main", feedback_script: Path | None = None,
    feedback_project_ref: str = DEFAULT_FEEDBACK_PROJECT_REF,
    now: datetime | None = None, runner: CommandRunner = default_runner,
) -> PreflightReport:
    curfew = compute_curfew(now)
    hardware_train = inspect_workflow(
        inferyard_repo, "hardware-train.yml", branch=branch, max_age_hours=DAILY_MAX_AGE_HOURS, now=now, runner=runner,
    )
    engine_radar = inspect_workflow(
        inferyard_repo, "engine-radar.yml", branch=branch,
        check_awaiting_warning=True, max_age_hours=DAILY_MAX_AGE_HOURS, now=now, runner=runner,
    )
    awaiting_eg, awaiting_err = (
        inspect_engine_gate_awaiting(
            inferyard_repo, engine_radar.run_id, expected=engine_radar.finalize_artifact_uploaded, runner=runner,
        )
        if engine_radar.status == "completed" and engine_radar.run_id is not None
        else ((), "")
    )
    auto_heal, blocked_eg, auto_heal_err = inspect_engine_gate_issues(inferyard_repo, runner=runner)
    ingest = inspect_workflow(
        website_repo, "ingest-and-deploy.yml", branch=branch,
        check_triage_warning=True, max_age_hours=INGEST_MAX_AGE_HOURS, now=now, runner=runner,
    )
    web_ci = inspect_workflow(website_repo, "ci.yml", branch=branch, runner=runner)
    web_deploy = inspect_workflow(website_repo, "deploy-static.yml", branch=branch, runner=runner)
    feedback = inspect_feedback(feedback_script, project_ref=feedback_project_ref, runner=runner)
    reasons: list[str] = [
        *_collect_workflow_reasons(hardware_train, require_present=True, require_completed=True),
        *_collect_workflow_reasons(engine_radar, require_present=True, require_completed=True),
        *_collect_workflow_reasons(ingest, require_present=True, require_completed=False),
        *_collect_workflow_reasons(web_ci, require_present=False, require_completed=False),
        *_collect_workflow_reasons(web_deploy, require_present=False, require_completed=False),
    ]
    if awaiting_err:
        reasons.append(f"{inferyard_repo}/engine-radar.yml {awaiting_err}")
    if awaiting_eg:
        summary = ", ".join(
            f"{t.track}@{t.candidate_version} ({'; '.join(t.reasons) or 'missing attestation'})"
            for t in awaiting_eg
        )
        reasons.append(f"{inferyard_repo}/engine-radar.yml engine-gate awaiting runner: {summary}")
    if auto_heal_err:
        reasons.append(f"{inferyard_repo} AUTO_HEAL query error: {auto_heal_err}")
    if auto_heal:
        reasons.append(f"{inferyard_repo} open AUTO_HEAL issues: {', '.join(f'#{i.number}' for i in auto_heal)}")
    if feedback.status == "ok" and (feedback.open_count or 0) > 0:
        reasons.append(f"feedback open tickets: {feedback.open_count}")
    return PreflightReport(
        curfew, hardware_train, engine_radar, auto_heal, blocked_eg, auto_heal_err, ingest, web_ci, web_deploy,
        feedback, bool(reasons), tuple(reasons), awaiting_engine_gate_tracks=awaiting_eg,
    )


def _fmt_wf(wf: WorkflowSummary) -> str:
    parts = [f"{wf.workflow}={wf.conclusion or wf.status}"]
    if wf.failed_jobs:
        parts.append(f"failed=[{', '.join(wf.failed_jobs)}]")
    if wf.stale and wf.age_hours is not None:
        parts.append(f"stale={wf.age_hours}h")
    if wf.triage_warning_triggered:
        parts.append("ai_triage_warning=true")
    if wf.awaiting_runner_warning_triggered:
        parts.append("awaiting_runner_warning=true")
    if wf.error:
        parts.append(f"error={wf.error}")
    return " ".join(parts)


def render_markdown(report: PreflightReport) -> str:
    c = report.curfew
    curfew_txt = f"REACHED ({c.curfew_bjt} BJT)" if c.curfew_reached else f"{c.minutes_until_curfew}m left until {c.curfew_bjt} BJT"
    heal_txt = f"error={report.auto_heal_error}" if report.auto_heal_error else f"open={len(report.auto_heal_issues)}"
    reasons = "; ".join(report.attention_reasons) if report.attention_reasons else "all green"
    awaiting_suffix = f" | ENGINE_GATE awaiting={len(report.awaiting_engine_gate_tracks)}" if report.awaiting_engine_gate_tracks else ""
    return "\n".join([
        f"- **Preflight** (`{c.bjt_now}` | curfew: {curfew_txt} | needs_attention: **{'YES' if report.needs_attention else 'NO'}**)",
        f"- **{report.inferyard_hardware_train.repo}**: {_fmt_wf(report.inferyard_hardware_train)} | {_fmt_wf(report.inferyard_engine_radar)} | AUTO_HEAL {heal_txt} | ENGINE_GATE blocked={len(report.blocked_engine_gate_issues)}{awaiting_suffix}",
        f"- **{report.website_ingest.repo}**: {_fmt_wf(report.website_ingest)}",
        f"- **{report.website_ci.repo}**: {_fmt_wf(report.website_ci)} | {_fmt_wf(report.website_deploy)}",
        f"- **Feedback**: {report.feedback.status} ({report.feedback.detail}) | **Reasons**: {reasons}",
    ])


def main(argv: Sequence[str] | None = None, *, runner: CommandRunner = default_runner) -> int:
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--inferyard-repo", default=DEFAULT_INFERYARD_REPO)
    p.add_argument("--website-repo", default=DEFAULT_WEBSITE_REPO)
    p.add_argument("--branch", default="main")
    p.add_argument("--feedback-script", type=Path, default=None)
    p.add_argument("--feedback-project-ref", default=DEFAULT_FEEDBACK_PROJECT_REF)
    p.add_argument("--json", dest="as_json", action="store_true")
    p.add_argument("--fail-on-attention", action="store_true")
    args = p.parse_args(list(argv) if argv is not None else None)
    report = run_preflight(
        inferyard_repo=str(args.inferyard_repo), website_repo=str(args.website_repo),
        branch=str(args.branch), feedback_script=args.feedback_script,
        feedback_project_ref=str(args.feedback_project_ref), runner=runner,
    )
    print(json.dumps(report.to_dict(), ensure_ascii=False, indent=2) if args.as_json else render_markdown(report))
    return 1 if (args.fail_on_attention and report.needs_attention) else 0


if __name__ == "__main__":
    raise SystemExit(main())
