"""Self-healing triage planner and deduplicated issue reporter for InferYard engine gates."""

from __future__ import annotations

import argparse
import hashlib
import json
import subprocess
import sys
from collections.abc import Callable, Sequence
from dataclasses import dataclass, replace
from datetime import datetime
from pathlib import Path

if __package__ in (None, ""):
    sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
    from engine_gate._util import DEFAULT_MANIFEST_PATH, REPO_ROOT
    from engine_gate.diagnose import (
        ACTION_AUTO_HEAL,
        ACTION_BLOCK_AND_REPORT,
        ACTION_FIX_ENV_FIXTURE,
        FailureDiagnosis,
        classify_failure,
        redact_text,
    )
    from engine_gate.manifest import load_catalog
    from engine_gate.models import STATUS_PASS, JsonData, VerifiedCatalog, utc_now_iso
    from engine_gate.promote import BlockedTrack, PromotedTrack, evaluate_promotion, load_attestations
else:
    from ._util import DEFAULT_MANIFEST_PATH, REPO_ROOT
    from .diagnose import (
        ACTION_AUTO_HEAL,
        ACTION_BLOCK_AND_REPORT,
        ACTION_FIX_ENV_FIXTURE,
        FailureDiagnosis,
        classify_failure,
        redact_text,
    )
    from .manifest import load_catalog
    from .models import STATUS_PASS, JsonData, VerifiedCatalog, utc_now_iso
    from .promote import BlockedTrack, PromotedTrack, evaluate_promotion, load_attestations

type CommandRunner = Callable[[list[str]], subprocess.CompletedProcess[str]]

ACTION_AWAIT_RUNNER = "AWAIT_RUNNER"


@dataclass(frozen=True)
class HealTask:
    track: str
    family: str
    old_version: str
    candidate_version: str
    action: str
    reasons: tuple[str, ...]
    diagnoses: tuple[FailureDiagnosis, ...]
    suspect_files: tuple[str, ...]
    repro_commands: tuple[str, ...]
    fingerprint: str

    def to_dict(self) -> dict[str, JsonData]:
        return {
            "track": self.track,
            "family": self.family,
            "old_version": self.old_version,
            "candidate_version": self.candidate_version,
            "action": self.action,
            "fingerprint": self.fingerprint,
            "reasons": list(self.reasons),
            "suspect_files": list(self.suspect_files),
            "repro_commands": list(self.repro_commands),
            "diagnoses": [d.to_dict() for d in self.diagnoses],
        }


@dataclass(frozen=True)
class HealPlan:
    generated_at: str
    promote: tuple[PromotedTrack, ...]
    auto_heal: tuple[HealTask, ...]
    block_and_report: tuple[HealTask, ...]
    fix_env_fixture: tuple[HealTask, ...]
    awaiting_runner: tuple[HealTask, ...] = ()

    def to_dict(self) -> dict[str, JsonData]:
        return {
            "schema_version": 1,
            "generated_at": self.generated_at,
            "counts": {
                "promote": len(self.promote),
                "auto_heal": len(self.auto_heal),
                "block_and_report": len(self.block_and_report),
                "fix_env_fixture": len(self.fix_env_fixture),
                "awaiting_runner": len(self.awaiting_runner),
            },
            "promote": [
                {
                    "track": p.track,
                    "family": p.family,
                    "old_version": p.old_version,
                    "new_version": p.new_version,
                    "targets": [a.target for a in p.attestations],
                }
                for p in self.promote
            ],
            "auto_heal": [t.to_dict() for t in self.auto_heal],
            "block_and_report": [t.to_dict() for t in self.block_and_report],
            "fix_env_fixture": [t.to_dict() for t in self.fix_env_fixture],
            "awaiting_runner": [t.to_dict() for t in self.awaiting_runner],
        }


def load_diagnostics(paths: Sequence[Path]) -> list[FailureDiagnosis]:
    """Load FailureDiagnosis objects from files or directories containing diagnosis.json."""
    files: list[Path] = []
    for path in paths:
        if path.is_dir():
            files.extend(sorted(p for p in path.rglob("diagnosis.json") if p.is_file()))
        elif path.is_file():
            files.append(path)
    out: list[FailureDiagnosis] = []
    for file_path in files:
        raw = json.loads(file_path.read_text(encoding="utf-8"))
        if isinstance(raw, dict) and "failure_class" in raw and "track" in raw:
            diag = FailureDiagnosis.from_dict(raw)
            if diag.failed_stage and diag.reason:
                fclass, action = classify_failure(diag.failed_stage, diag.reason, diag.server_log_tail)
                diag = replace(diag, failure_class=fclass, recommended_action=action)
            out.append(diag)
    return out


def compute_fingerprint(track: str, version: str, action: str, classes: Sequence[str]) -> str:
    """Stable short fingerprint used to deduplicate GitHub issue reports."""
    payload = f"{track}|{version}|{action}|{','.join(sorted(set(classes)))}"
    return hashlib.sha256(payload.encode("utf-8")).hexdigest()[:12]


def _pick_track_action(diagnoses: Sequence[FailureDiagnosis], reasons: Sequence[str]) -> str:
    if not diagnoses:
        if reasons and all(r.endswith(": missing attestation") for r in reasons):
            return ACTION_AWAIT_RUNNER
        return ACTION_BLOCK_AND_REPORT
    actions = {d.recommended_action for d in diagnoses}
    if ACTION_AUTO_HEAL in actions:
        return ACTION_AUTO_HEAL
    if ACTION_FIX_ENV_FIXTURE in actions and ACTION_BLOCK_AND_REPORT not in actions:
        return ACTION_FIX_ENV_FIXTURE
    return ACTION_BLOCK_AND_REPORT


def _build_heal_task(
    *,
    track: str,
    family: str,
    old_version: str,
    candidate_version: str,
    reasons: Sequence[str],
    diagnoses: Sequence[FailureDiagnosis],
) -> HealTask:
    action = _pick_track_action(diagnoses, reasons)
    suspects = tuple(dict.fromkeys(f for d in diagnoses for f in d.suspect_files))
    repros = tuple(dict.fromkeys(
        d.repro_command.replace("/private/tmp/", "/tmp/") for d in diagnoses if d.repro_command
    ))
    classes = [d.failure_class for d in diagnoses] or ["gate_blocked"]
    fp = compute_fingerprint(track, candidate_version, action, classes)
    return HealTask(
        track=track,
        family=family,
        old_version=old_version,
        candidate_version=candidate_version,
        action=action,
        reasons=tuple(reasons),
        diagnoses=tuple(diagnoses),
        suspect_files=suspects,
        repro_commands=repros,
        fingerprint=fp,
    )


def build_heal_plan(
    base_catalog: VerifiedCatalog,
    candidate_catalog: VerifiedCatalog,
    *,
    attestation_paths: Sequence[Path],
    diagnostic_paths: Sequence[Path],
    max_age_days: int = 7,
    now: datetime | None = None,
) -> HealPlan:
    """Route every candidate & baseline regression outcome to PROMOTE / AUTO_HEAL / BLOCK_AND_REPORT."""
    attestations = load_attestations(attestation_paths)
    diagnostics = load_diagnostics(diagnostic_paths)
    report = evaluate_promotion(base_catalog, candidate_catalog, attestations, max_age_days=max_age_days, now=now)

    passed_keys = {
        (att.track, att.version, att.target)
        for att in attestations
        if att.status == STATUS_PASS
    }
    diag_by_track: dict[str, list[FailureDiagnosis]] = {}
    for diag in diagnostics:
        if (diag.track, diag.version, diag.target) in passed_keys:
            continue
        diag_by_track.setdefault(diag.track, []).append(diag)

    auto_heal: list[HealTask] = []
    block_report: list[HealTask] = []
    fix_env: list[HealTask] = []
    awaiting_runner: list[HealTask] = []
    handled_tracks: set[str] = {p.track for p in report.promoted}

    def _route(task: HealTask) -> None:
        if task.action == ACTION_AUTO_HEAL:
            auto_heal.append(task)
        elif task.action == ACTION_FIX_ENV_FIXTURE:
            fix_env.append(task)
        elif task.action == ACTION_AWAIT_RUNNER:
            awaiting_runner.append(task)
        else:
            block_report.append(task)

    for blocked in report.blocked:
        assert isinstance(blocked, BlockedTrack)
        handled_tracks.add(blocked.track)
        matched_diags = [d for d in diag_by_track.get(blocked.track, []) if d.version == blocked.candidate_version]
        if not matched_diags:
            matched_diags = diag_by_track.get(blocked.track, [])
        _route(
            _build_heal_task(
                track=blocked.track,
                family=blocked.family,
                old_version=blocked.old_version,
                candidate_version=blocked.candidate_version,
                reasons=blocked.reasons,
                diagnoses=matched_diags,
            )
        )

    # Also capture baseline regression failures (unchanged tracks whose current verified release failed).
    for track, track_diags in sorted(diag_by_track.items()):
        if track in handled_tracks:
            continue
        first = track_diags[0]
        reasons = tuple(f"{d.target} ({d.failed_stage}): {d.reason}" for d in track_diags)
        _route(
            _build_heal_task(
                track=track,
                family=first.family,
                old_version=first.version,
                candidate_version=first.version,
                reasons=reasons,
                diagnoses=track_diags,
            )
        )

    return HealPlan(
        generated_at=utc_now_iso(),
        promote=report.promoted,
        auto_heal=tuple(auto_heal),
        block_and_report=tuple(block_report),
        fix_env_fixture=tuple(fix_env),
        awaiting_runner=tuple(awaiting_runner),
    )


def render_heal_markdown(plan: HealPlan) -> str:
    """Render concise operator & healer-agent briefing Markdown."""
    lines = [
        "# Engine Gate Self-Healing Plan",
        "",
        f"- Promote ready: **{len(plan.promote)}**",
        f"- Auto-heal required: **{len(plan.auto_heal)}**",
        f"- Blocked upstream/checksum: **{len(plan.block_and_report)}**",
        f"- Environment/fixture gaps: **{len(plan.fix_env_fixture)}**",
        f"- Awaiting hardware runner: **{len(plan.awaiting_runner)}**",
        "",
    ]
    if plan.promote:
        lines.extend(["## Ready to Promote", "", "| Track | Family | Old -> New | Verified Targets |", "| --- | --- | --- | --- |"])
        for p in plan.promote:
            targets = ", ".join(a.target for a in p.attestations)
            lines.append(f"| `{p.track}` | `{p.family}` | `{p.old_version}` -> `{p.new_version}` | {targets} |")
        lines.append("")

    if plan.auto_heal:
        lines.extend(["## Auto-Heal Tasks (Fix Adapter / Dependencies & Re-verify)", ""])
        for t in plan.auto_heal:
            kind = "baseline regression" if t.old_version == t.candidate_version else f"candidate `{t.old_version}` -> `{t.candidate_version}`"
            lines.extend([
                f"### `{t.track}` ({kind}) `[fp:{t.fingerprint}]`",
                f"- Suspect files: {', '.join(f'`{f}`' for f in t.suspect_files) or 'none'}",
                *[f"- Reason: {r}" for r in t.reasons],
                *[f"- Repro: `{cmd}`" for cmd in t.repro_commands],
                "",
            ])

    if plan.block_and_report:
        lines.extend(["## Blocked & Report Upstream", ""])
        for t in plan.block_and_report:
            lines.append(f"- `{t.track}` (`{t.old_version}` -> `{t.candidate_version}`, `fp:{t.fingerprint}`): {'; '.join(t.reasons)}")
        lines.append("")

    if plan.fix_env_fixture:
        lines.extend(["## Environment / Fixture Action Needed", ""])
        for t in plan.fix_env_fixture:
            lines.append(f"- `{t.track}` (`{t.candidate_version}`, `fp:{t.fingerprint}`): {'; '.join(t.reasons)}")
        lines.append("")

    if plan.awaiting_runner:
        lines.extend(["## Awaiting Hardware Runner (Offline / Deferred)", ""])
        for t in plan.awaiting_runner:
            lines.append(f"- `{t.track}` (`{t.old_version}` -> `{t.candidate_version}`): {'; '.join(t.reasons)}")
        lines.append("")
    return "\n".join(lines)


def _default_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
    return subprocess.run(cmd, cwd=REPO_ROOT, capture_output=True, text=True, check=False)


def report_blocked_issues(
    tasks: Sequence[HealTask], *, repo: str = "", dry_run: bool = True, runner: CommandRunner = _default_runner
) -> list[str]:
    """Create or update deduplicated GitHub issues for blocked/unfixable engine gate failures."""
    actions: list[str] = []
    repo_flags = ["--repo", repo] if repo.strip() else []
    for task in tasks:
        marker = f"engine-gate-fp:{task.fingerprint}"
        title = f"[engine-gate] {task.track} {task.candidate_version} blocked ({task.action.lower()})"
        body_lines = [
            f"<!-- {marker} -->",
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
        body = redact_text("\n".join(body_lines)) + "\n"

        if dry_run:
            actions.append(f"[dry-run] issue {marker}: {title}")
            continue

        list_res = runner(["gh", "issue", "list", *repo_flags, "--state", "open", "--search", marker, "--json", "number"])
        if list_res.returncode != 0:
            raise RuntimeError(f"gh issue list failed for {marker}: {(list_res.stderr or list_res.stdout).strip()}")
        existing_num: int | None = None
        if list_res.stdout.strip():
            parsed = json.loads(list_res.stdout)
            if isinstance(parsed, list) and parsed and isinstance(parsed[0], dict) and isinstance(parsed[0].get("number"), int):
                existing_num = int(parsed[0]["number"])

        if existing_num is not None:
            upd = runner(["gh", "issue", "comment", str(existing_num), *repo_flags, "--body", body])
            if upd.returncode != 0:
                raise RuntimeError(f"gh issue comment #{existing_num} failed: {(upd.stderr or upd.stdout).strip()}")
            actions.append(f"commented #{existing_num} ({marker})")
        else:
            crt = runner(["gh", "issue", "create", *repo_flags, "--title", title, "--body", body])
            if crt.returncode != 0:
                raise RuntimeError(f"gh issue create failed: {(crt.stderr or crt.stdout).strip()}")
            actions.append(f"created {crt.stdout.strip()} ({marker})")
    return actions


def build_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(description="Build self-healing plan from engine gate attestations and diagnostics.")
    p.add_argument("--base", type=Path, default=DEFAULT_MANIFEST_PATH, help="Base verified manifest JSON")
    p.add_argument("--candidate", type=Path, default=None, help="Candidate manifest JSON (defaults to --base)")
    p.add_argument("--attestations", type=Path, action="append", default=[], help="Attestation JSON files or dirs")
    p.add_argument("--diagnostics", type=Path, action="append", default=[], help="Diagnostics JSON files or dirs")
    p.add_argument("--max-age-days", type=int, default=7, help="Attestation freshness window in days")
    p.add_argument("--out-json", type=Path, default=None, help="Write structured heal-plan.json")
    p.add_argument("--out-md", type=Path, default=None, help="Write Markdown healing summary")
    p.add_argument("--report-issues", action="store_true", help="Create/update deduplicated GitHub issues for blocked tracks")
    p.add_argument("--repo", default="", help="Optional owner/name passed to gh issue commands")
    return p


def main(argv: Sequence[str] | None = None) -> int:
    args = build_parser().parse_args(list(argv) if argv is not None else None)
    base_cat = load_catalog(args.base.resolve(), allow_candidate_status=False)
    cand_path = args.candidate.resolve() if args.candidate is not None else args.base.resolve()
    cand_cat = load_catalog(cand_path, allow_candidate_status=True)

    plan = build_heal_plan(
        base_cat, cand_cat,
        attestation_paths=args.attestations, diagnostic_paths=args.diagnostics,
        max_age_days=args.max_age_days,
    )
    md = render_heal_markdown(plan)
    if args.out_json is not None:
        args.out_json.parent.mkdir(parents=True, exist_ok=True)
        args.out_json.write_text(json.dumps(plan.to_dict(), indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
    if args.out_md is not None:
        args.out_md.parent.mkdir(parents=True, exist_ok=True)
        args.out_md.write_text(md, encoding="utf-8")
    print(md)

    if plan.block_and_report or plan.fix_env_fixture:
        targets = (*plan.block_and_report, *plan.fix_env_fixture)
        for line in report_blocked_issues(targets, repo=args.repo, dry_run=not args.report_issues):
            print(line)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
