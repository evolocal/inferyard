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

    def to_dict(self) -> dict[str, JsonData]:
        return {
            "repo": self.repo, "workflow": self.workflow, "status": self.status, "conclusion": self.conclusion,
            "run_id": self.run_id, "url": self.url, "created_at": self.created_at,
            "failed_jobs": list(self.failed_jobs), "triage_warning_triggered": self.triage_warning_triggered, "error": self.error,
        }


@dataclass(frozen=True)
class IssueSummary:
    number: int
    title: str
    url: str

    def to_dict(self) -> dict[str, JsonData]:
        return {"number": self.number, "title": self.title, "url": self.url}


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
    inferyard_daily: WorkflowSummary
    auto_heal_issues: tuple[IssueSummary, ...]
    auto_heal_error: str
    website_ingest: WorkflowSummary
    website_ci: WorkflowSummary
    feedback: FeedbackSummary
    needs_attention: bool
    attention_reasons: tuple[str, ...]

    def to_dict(self) -> dict[str, JsonData]:
        return {
            "curfew": self.curfew.to_dict(), "inferyard_daily": self.inferyard_daily.to_dict(),
            "auto_heal_issues": [i.to_dict() for i in self.auto_heal_issues], "auto_heal_error": self.auto_heal_error,
            "website_ingest": self.website_ingest.to_dict(), "website_ci": self.website_ci.to_dict(),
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


def _inspect_run_jobs(
    repo: str, run_id: int, *, check_triage_warning: bool, runner: CommandRunner
) -> tuple[tuple[str, ...], bool, str]:
    res = runner(["gh", "api", f"repos/{repo}/actions/runs/{run_id}/jobs?per_page=100"])
    if res.returncode != 0:
        return (), False, (res.stderr or res.stdout).strip() or f"gh api jobs exit {res.returncode}"
    doc, err = _parse_json(res.stdout)
    if err or not isinstance(doc, dict):
        return (), False, err or "jobs response is not a JSON object"
    failed: list[str] = []
    triage_triggered = False
    for job in (doc.get("jobs") if isinstance(doc.get("jobs"), list) else []):
        if not isinstance(job, dict):
            continue
        if str(job.get("conclusion") or "").lower() in _FAILED:
            failed.append(str(job.get("name") or "job"))
        if check_triage_warning and isinstance(steps := job.get("steps"), list):
            for step in steps:
                if isinstance(step, dict) and TRIAGE_WARNING_STEP in str(step.get("name") or "").lower():
                    if str(step.get("conclusion") or "").lower() not in ("", "skipped"):
                        triage_triggered = True
    return tuple(failed), triage_triggered, ""


def inspect_workflow(
    repo: str, workflow: str, *, branch: str = "main",
    check_triage_warning: bool = False, runner: CommandRunner = default_runner,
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
    failed_jobs, triage_triggered, job_err = (), False, ""
    if run_id is not None and (check_triage_warning or status != "completed" or conclusion in _FAILED):
        failed_jobs, triage_triggered, job_err = _inspect_run_jobs(repo, run_id, check_triage_warning=check_triage_warning, runner=runner)
    return WorkflowSummary(repo, workflow, status, conclusion, run_id, str(row.get("url") or ""), str(row.get("createdAt") or ""), failed_jobs, triage_triggered, job_err)


def inspect_auto_heal_issues(repo: str, *, runner: CommandRunner = default_runner) -> tuple[tuple[IssueSummary, ...], str]:
    res = runner(["gh", "issue", "list", "--repo", repo, "--state", "open", "--limit", "100", "--json", "number,title,labels,url"])
    if res.returncode != 0:
        return (), (res.stderr or res.stdout).strip() or f"gh issue list exit {res.returncode}"
    doc, err = _parse_json(res.stdout or "[]")
    if err or not isinstance(doc, list):
        return (), err or "unexpected issue list JSON"
    matched: list[IssueSummary] = []
    for item in doc:
        if not isinstance(item, dict):
            continue
        title = str(item.get("title") or "")
        labels = [str(lb.get("name") or "").lower() for lb in (item.get("labels") if isinstance(item.get("labels"), list) else []) if isinstance(lb, dict)]
        if any(k in title.lower() for k in ("auto_heal", "auto-heal")) or any("auto_heal" in lb or "auto-heal" in lb for lb in labels):
            if isinstance(num := item.get("number"), int) and not isinstance(num, bool):
                matched.append(IssueSummary(num, title, str(item.get("url") or "")))
    return tuple(matched), ""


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
                first = ((res.stderr or res.stdout).strip().splitlines() or [f"exit {res.returncode}"])[0]
                return FeedbackSummary("skipped", None, f"unavailable ({first})")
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


def run_preflight(
    *, inferyard_repo: str = DEFAULT_INFERYARD_REPO, website_repo: str = DEFAULT_WEBSITE_REPO,
    branch: str = "main", feedback_script: Path | None = None,
    feedback_project_ref: str = DEFAULT_FEEDBACK_PROJECT_REF,
    now: datetime | None = None, runner: CommandRunner = default_runner,
) -> PreflightReport:
    curfew = compute_curfew(now)
    daily = inspect_workflow(inferyard_repo, "daily.yml", branch=branch, runner=runner)
    auto_heal, auto_heal_err = inspect_auto_heal_issues(inferyard_repo, runner=runner)
    ingest = inspect_workflow(website_repo, "ingest-and-deploy.yml", branch=branch, check_triage_warning=True, runner=runner)
    web_ci = inspect_workflow(website_repo, "ci.yml", branch=branch, runner=runner)
    feedback = inspect_feedback(feedback_script, project_ref=feedback_project_ref, runner=runner)
    reasons: list[str] = []
    for wf in (daily, ingest, web_ci):
        if wf.error:
            reasons.append(f"{wf.repo}/{wf.workflow}: {wf.error}")
        elif wf.failed_jobs:
            reasons.append(f"{wf.repo}/{wf.workflow} failed jobs: {', '.join(wf.failed_jobs)}")
        elif wf.conclusion in _FAILED:
            reasons.append(f"{wf.repo}/{wf.workflow} conclusion={wf.conclusion}")
        if wf.triage_warning_triggered:
            reasons.append(f"{wf.repo}/{wf.workflow} triggered AI triage failure warning")
    if auto_heal_err:
        reasons.append(f"{inferyard_repo} AUTO_HEAL query error: {auto_heal_err}")
    if auto_heal:
        reasons.append(f"{inferyard_repo} open AUTO_HEAL issues: {', '.join(f'#{i.number}' for i in auto_heal)}")
    if feedback.status == "ok" and (feedback.open_count or 0) > 0:
        reasons.append(f"feedback open tickets: {feedback.open_count}")
    return PreflightReport(curfew, daily, auto_heal, auto_heal_err, ingest, web_ci, feedback, bool(reasons), tuple(reasons))


def _fmt_wf(wf: WorkflowSummary) -> str:
    parts = [f"{wf.workflow}={wf.conclusion or wf.status}"]
    if wf.failed_jobs:
        parts.append(f"failed=[{', '.join(wf.failed_jobs)}]")
    if wf.triage_warning_triggered:
        parts.append("ai_triage_warning=true")
    if wf.error:
        parts.append(f"error={wf.error}")
    return " ".join(parts)


def render_markdown(report: PreflightReport) -> str:
    c = report.curfew
    curfew_txt = f"REACHED ({c.curfew_bjt} BJT)" if c.curfew_reached else f"{c.minutes_until_curfew}m left until {c.curfew_bjt} BJT"
    heal_txt = f"error={report.auto_heal_error}" if report.auto_heal_error else f"open={len(report.auto_heal_issues)}"
    reasons = "; ".join(report.attention_reasons) if report.attention_reasons else "all green"
    return "\n".join([
        f"- **Preflight** (`{c.bjt_now}` | curfew: {curfew_txt} | needs_attention: **{'YES' if report.needs_attention else 'NO'}**)",
        f"- **{report.inferyard_daily.repo}**: {_fmt_wf(report.inferyard_daily)} | AUTO_HEAL {heal_txt}",
        f"- **{report.website_ingest.repo}**: {_fmt_wf(report.website_ingest)}",
        f"- **{report.website_ci.repo}**: {_fmt_wf(report.website_ci)}",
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
