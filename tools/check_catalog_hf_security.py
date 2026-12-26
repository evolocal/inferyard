#!/usr/bin/env python3
from __future__ import annotations

import argparse
import concurrent.futures
from dataclasses import dataclass, field
from datetime import UTC, datetime
import json
import os
from pathlib import Path
import sys
import time
from typing import Callable, Sequence, TypedDict
import urllib.error
import urllib.parse
import urllib.request

DEFAULT_CATALOG_PATH = "models/catalog.json"
DEFAULT_POLICY_PATH = "models/security-policy.json"
DEFAULT_API_BASE = "https://huggingface.co/api/models"
USER_AGENT = "inferyard-modelguard-patrol/1.0"
UNSAFE_STATUS_TOKENS = frozenset({"unsafe", "infected", "malicious", "caution", "suspicious"})


class CatalogHostSpec(TypedDict, total=False):
    repo: str


class CatalogSourcesSpec(TypedDict, total=False):
    hf: CatalogHostSpec
    modelscope: CatalogHostSpec
    polystrata: dict[str, str]


class CatalogArtifactSpec(TypedDict, total=False):
    sources: CatalogSourcesSpec


class CatalogModelSpec(TypedDict, total=False):
    artifacts: list[CatalogArtifactSpec]


class CatalogDocument(TypedDict, total=False):
    models: list[CatalogModelSpec]


class FindingDict(TypedDict):
    repo: str
    code: str
    severity: str
    detail: str
    http_status: int
    already_blocked: bool
    files: list[str]


class RepoCheckResultDict(TypedDict):
    repo: str
    status: str
    http_status: int
    already_blocked: bool
    findings: list[FindingDict]


class PatrolReportDict(TypedDict):
    checked_at: str
    catalog_path: str
    repo_count: int
    clean_count: int
    finding_count: int
    findings: list[FindingDict]
    results: list[RepoCheckResultDict]


@dataclass(frozen=True)
class FetchResult:
    status_code: int
    body: str = ""
    retry_after: float | None = None
    error: str = ""


@dataclass(frozen=True)
class RepoFinding:
    repo: str
    code: str
    severity: str
    detail: str
    http_status: int
    already_blocked: bool = False
    files: tuple[str, ...] = ()

    def to_dict(self) -> FindingDict:
        return {
            "repo": self.repo,
            "code": self.code,
            "severity": self.severity,
            "detail": self.detail,
            "http_status": self.http_status,
            "already_blocked": self.already_blocked,
            "files": list(self.files),
        }


@dataclass(frozen=True)
class RepoCheckResult:
    repo: str
    status: str
    http_status: int
    already_blocked: bool = False
    findings: tuple[RepoFinding, ...] = ()

    def to_dict(self) -> RepoCheckResultDict:
        return {
            "repo": self.repo,
            "status": self.status,
            "http_status": self.http_status,
            "already_blocked": self.already_blocked,
            "findings": [item.to_dict() for item in self.findings],
        }


@dataclass(frozen=True)
class PatrolReport:
    checked_at: str
    catalog_path: str
    repo_count: int
    clean_count: int
    finding_count: int
    findings: tuple[RepoFinding, ...] = field(default_factory=tuple)
    results: tuple[RepoCheckResult, ...] = field(default_factory=tuple)

    def to_dict(self) -> PatrolReportDict:
        return {
            "checked_at": self.checked_at,
            "catalog_path": self.catalog_path,
            "repo_count": self.repo_count,
            "clean_count": self.clean_count,
            "finding_count": self.finding_count,
            "findings": [item.to_dict() for item in self.findings],
            "results": [item.to_dict() for item in self.results],
        }


Fetcher = Callable[[str, float, str], FetchResult]
SleepFn = Callable[[float], None]


def extract_hf_repos(catalog_doc: CatalogDocument) -> list[str]:
    repos: set[str] = set()
    models_raw = catalog_doc.get("models")
    if not isinstance(models_raw, list):
        return []
    for model in models_raw:
        if not isinstance(model, dict):
            continue
        artifacts_raw = model.get("artifacts")
        if not isinstance(artifacts_raw, list):
            continue
        for artifact in artifacts_raw:
            if not isinstance(artifact, dict):
                continue
            sources_raw = artifact.get("sources")
            if not isinstance(sources_raw, dict):
                continue
            hf_raw = sources_raw.get("hf")
            if not isinstance(hf_raw, dict):
                continue
            repo_raw = hf_raw.get("repo")
            if isinstance(repo_raw, str):
                clean = repo_raw.strip().strip("/")
                if "/" in clean:
                    repos.add(clean)
    return sorted(repos)


def load_blocked_identities(policy_path: Path | None) -> tuple[set[str], set[str]]:
    if policy_path is None or not policy_path.is_file():
        return set(), set()
    raw = json.loads(policy_path.read_text(encoding="utf-8"))
    if not isinstance(raw, dict):
        return set(), set()
    advisories = raw.get("advisories")
    if not isinstance(advisories, list):
        return set(), set()
    blocked_repos: set[str] = set()
    blocked_publishers: set[str] = set()
    for adv in advisories:
        if not isinstance(adv, dict):
            continue
        status = str(adv.get("status") or "").strip().lower()
        severity = str(adv.get("severity") or "").strip().lower()
        scope = str(adv.get("scope") or "").strip().lower()
        if status != "active" or severity != "block":
            continue
        if scope == "repo":
            repo = str(adv.get("repo") or "").strip().strip("/").lower()
            if repo:
                blocked_repos.add(repo)
        elif scope == "publisher":
            pub = str(adv.get("publisher") or "").strip().lower()
            if pub:
                blocked_publishers.add(pub)
    return blocked_repos, blocked_publishers


def is_repo_blocked(repo: str, blocked_repos: set[str], blocked_publishers: set[str]) -> bool:
    low = repo.strip().strip("/").lower()
    return low in blocked_repos or low.split("/", 1)[0] in blocked_publishers


def default_http_fetch(url: str, timeout: float, hf_token: str) -> FetchResult:
    headers = {"User-Agent": USER_AGENT, "Accept": "application/json"}
    if hf_token:
        headers["Authorization"] = f"Bearer {hf_token}"
    req = urllib.request.Request(url, headers=headers, method="GET")
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            return FetchResult(status_code=int(resp.status), body=resp.read().decode("utf-8", errors="replace"))
    except urllib.error.HTTPError as exc:
        retry_after: float | None = None
        if exc.headers is not None and exc.headers.get("Retry-After") is not None:
            try:
                retry_after = max(0.0, min(float(str(exc.headers.get("Retry-After")).strip()), 30.0))
            except ValueError:
                retry_after = None
        try:
            body = exc.read().decode("utf-8", errors="replace")
        except OSError:
            body = ""
        return FetchResult(status_code=int(exc.code), body=body, retry_after=retry_after, error=str(exc))
    except (urllib.error.URLError, TimeoutError, OSError) as exc:
        return FetchResult(status_code=0, error=str(exc))


def fetch_with_retries(
    url: str,
    timeout: float,
    retries: int,
    hf_token: str,
    fetcher: Fetcher,
    sleep_fn: SleepFn,
) -> FetchResult:
    attempts = max(1, retries + 1)
    last = FetchResult(status_code=0, error="no_attempts")
    for attempt in range(attempts):
        last = fetcher(url, timeout, hf_token)
        retryable = last.status_code == 0 or last.status_code == 429 or last.status_code >= 500
        if not retryable or attempt + 1 >= attempts:
            return last
        delay = last.retry_after if last.retry_after is not None else min(float(2**attempt), 8.0)
        sleep_fn(delay)
    return last


def evaluate_hf_payload(repo: str, res: FetchResult, already_blocked: bool) -> RepoCheckResult:
    if res.status_code == 404:
        f = RepoFinding(repo, "repo_not_found", "warning", "Hugging Face API returned 404 (removed, renamed, or private).", 404, already_blocked)
        return RepoCheckResult(repo, "anomaly", 404, already_blocked, (f,))
    if res.status_code in (401, 403):
        f = RepoFinding(repo, "repo_access_denied", "warning", f"Hugging Face API returned HTTP {res.status_code} (gated or restricted).", res.status_code, already_blocked)
        return RepoCheckResult(repo, "anomaly", res.status_code, already_blocked, (f,))
    if res.status_code != 200:
        f = RepoFinding(repo, "fetch_error", "error", res.error or f"Unexpected HTTP status {res.status_code}", res.status_code, already_blocked)
        return RepoCheckResult(repo, "error", res.status_code, already_blocked, (f,))
    try:
        payload = json.loads(res.body)
    except json.JSONDecodeError as exc:
        f = RepoFinding(repo, "fetch_error", "error", f"Invalid JSON payload from Hugging Face API: {exc}", 200, already_blocked)
        return RepoCheckResult(repo, "error", 200, already_blocked, (f,))
    if not isinstance(payload, dict):
        f = RepoFinding(repo, "fetch_error", "error", "Unexpected non-object JSON payload from Hugging Face API.", 200, already_blocked)
        return RepoCheckResult(repo, "error", 200, already_blocked, (f,))

    findings: list[RepoFinding] = []
    if payload.get("disabled") is True:
        findings.append(RepoFinding(repo, "repo_disabled", "critical", "Repository is flagged disabled=true by Hugging Face.", 200, already_blocked))

    sec_raw = payload.get("securityStatus")
    if sec_raw is None:
        sec_raw = payload.get("securityRepoStatus")
    if isinstance(sec_raw, str) and sec_raw.strip().lower() in UNSAFE_STATUS_TOKENS:
        findings.append(RepoFinding(repo, "hf_security_unsafe", "critical", f"Hugging Face securityStatus={sec_raw.strip()!r}.", 200, already_blocked))
    elif isinstance(sec_raw, dict):
        flagged_files: list[str] = []
        files_with_issue = sec_raw.get("filesWithIssue")
        if isinstance(files_with_issue, list):
            for entry in files_with_issue:
                if isinstance(entry, dict):
                    path_val = str(entry.get("path") or entry.get("file") or "").strip()
                    level_val = str(entry.get("level") or entry.get("status") or "unsafe").strip()
                    flagged_files.append(f"{path_val} ({level_val})" if path_val else level_val)
                elif isinstance(entry, str) and entry.strip():
                    flagged_files.append(entry.strip())
        status_str = str(sec_raw.get("status") or "").strip().lower()
        if flagged_files or status_str in UNSAFE_STATUS_TOKENS:
            detail = f"Hugging Face securityStatus.status={status_str!r}." if status_str in UNSAFE_STATUS_TOKENS else "Hugging Face securityStatus flagged unsafe files."
            if flagged_files:
                detail = f"{detail} Files: {', '.join(flagged_files[:5])}"
            findings.append(RepoFinding(repo, "hf_security_unsafe", "critical", detail, 200, already_blocked, tuple(flagged_files)))

    if findings:
        return RepoCheckResult(repo, "anomaly", 200, already_blocked, tuple(findings))
    return RepoCheckResult(repo, "clean", 200, already_blocked)


def patrol_catalog(
    catalog_path: Path,
    policy_path: Path | None = None,
    *,
    workers: int = 5,
    timeout: float = 15.0,
    retries: int = 2,
    api_base: str = DEFAULT_API_BASE,
    hf_token: str = "",
    fetcher: Fetcher = default_http_fetch,
    sleep_fn: SleepFn = time.sleep,
) -> PatrolReport:
    catalog_doc = json.loads(catalog_path.read_text(encoding="utf-8"))
    if not isinstance(catalog_doc, dict):
        raise ValueError(f"catalog file {catalog_path} must contain a JSON object")
    repos = extract_hf_repos(catalog_doc)
    blocked_repos, blocked_publishers = load_blocked_identities(policy_path)
    base = api_base.rstrip("/")

    def check_one(repo: str) -> RepoCheckResult:
        url = f"{base}/{urllib.parse.quote(repo, safe='/')}?securityStatus=true"
        res = fetch_with_retries(url, timeout, retries, hf_token, fetcher, sleep_fn)
        return evaluate_hf_payload(repo, res, is_repo_blocked(repo, blocked_repos, blocked_publishers))

    max_workers = max(1, min(workers, len(repos) or 1))
    with concurrent.futures.ThreadPoolExecutor(max_workers=max_workers) as pool:
        results = list(pool.map(check_one, repos))

    all_findings: list[RepoFinding] = []
    clean_count = 0
    for item in results:
        if item.status == "clean":
            clean_count += 1
        all_findings.extend(item.findings)

    return PatrolReport(
        checked_at=datetime.now(UTC).strftime("%Y-%m-%dT%H:%M:%SZ"),
        catalog_path=str(catalog_path),
        repo_count=len(repos),
        clean_count=clean_count,
        finding_count=len(all_findings),
        findings=tuple(all_findings),
        results=tuple(results),
    )


def render_markdown(report: PatrolReport) -> str:
    lines = [
        "### ModelGuard Daily Hugging Face Security Patrol",
        "",
        f"- Checked at: `{report.checked_at}`",
        f"- Catalog repos inspected: **{report.repo_count}** (clean: **{report.clean_count}**, findings: **{report.finding_count}**)",
        "- Policy mutation: **none** (`models/security-policy.json` is never auto-modified; review and apply `inferyard catalog block` if confirmed).",
        "",
    ]
    if not report.findings:
        lines.append("All catalog Hugging Face repositories passed `securityStatus` and availability checks.")
        return "\n".join(lines) + "\n"

    lines.extend(["| Repository | Code | Severity | HTTP | Already Blocked | Detail |", "|---|---|---|---:|---|---|"])
    for finding in report.findings:
        blocked_label = "yes" if finding.already_blocked else "no"
        safe_detail = finding.detail.replace("|", "\\|").replace("\n", " ")
        lines.append(f"| `{finding.repo}` | `{finding.code}` | `{finding.severity}` | {finding.http_status} | {blocked_label} | {safe_detail} |")
    return "\n".join(lines) + "\n"


def parse_args(argv: Sequence[str] | None = None) -> argparse.Namespace:
    parser = argparse.ArgumentParser(description="Audit Hugging Face repositories referenced in models/catalog.json.")
    parser.add_argument("--catalog", default=DEFAULT_CATALOG_PATH, help="Path to models/catalog.json")
    parser.add_argument("--policy", default=DEFAULT_POLICY_PATH, help="Optional path to models/security-policy.json")
    parser.add_argument("--workers", type=int, default=5, help="Maximum concurrent HF API requests")
    parser.add_argument("--timeout", type=float, default=15.0, help="Per-request HTTP timeout in seconds")
    parser.add_argument("--retries", type=int, default=2, help="Retries on HTTP 429/5xx or network error")
    parser.add_argument("--out-json", default="", help="Optional path to write structured JSON report")
    parser.add_argument("--out-markdown", default="", help="Optional path to write Markdown triage summary")
    parser.add_argument("--fail-on-findings", action="store_true", help="Exit non-zero if any findings are reported")
    return parser.parse_args(argv)


def main(
    argv: Sequence[str] | None = None,
    *,
    fetcher: Fetcher = default_http_fetch,
    sleep_fn: SleepFn = time.sleep,
) -> int:
    args = parse_args(argv)
    catalog_path = Path(args.catalog)
    policy_path = Path(args.policy) if args.policy else None
    hf_token = os.environ.get("HF_TOKEN", "").strip()
    report = patrol_catalog(
        catalog_path,
        policy_path,
        workers=args.workers,
        timeout=args.timeout,
        retries=args.retries,
        hf_token=hf_token,
        fetcher=fetcher,
        sleep_fn=sleep_fn,
    )
    payload_json = json.dumps(report.to_dict(), indent=2) + "\n"
    if args.out_json:
        out_json = Path(args.out_json)
        out_json.parent.mkdir(parents=True, exist_ok=True)
        out_json.write_text(payload_json, encoding="utf-8")
    if args.out_markdown:
        out_md = Path(args.out_markdown)
        out_md.parent.mkdir(parents=True, exist_ok=True)
        out_md.write_text(render_markdown(report), encoding="utf-8")
    sys.stdout.write(payload_json)
    return 1 if args.fail_on_findings and report.finding_count > 0 else 0


if __name__ == "__main__":
    raise SystemExit(main())
