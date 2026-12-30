"""Fixed deterministic orchestrator for InferYard's daily multi-host engine integration gate."""

from __future__ import annotations

import argparse
import json
import os
import platform
import sys
import urllib.error
import urllib.request
from collections.abc import Callable, Sequence
from dataclasses import dataclass
from datetime import UTC, datetime
from pathlib import Path

if __package__ in (None, ""):
    sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
    from engine_gate._util import DEFAULT_MANIFEST_PATH
    from engine_gate.cache import default_cache_dir, import_prefetched_artifacts, prefetch_platform_artifacts
    from engine_gate.discover import collect_changed_targets, discover_candidates
    from engine_gate.healer import (
        build_heal_plan,
        collect_verified_tracks,
        render_heal_markdown,
        report_blocked_issues,
        resolve_healed_issues,
    )
    from engine_gate.manifest import load_catalog
    from engine_gate.models import (
        EXIT_FAIL, EXIT_PASS, EXIT_SKIPPED_BUSY, EXIT_SKIPPED_UNSUPPORTED,
        JsonData, VerifiedCatalog, utc_now_iso,
    )
    from engine_gate.pr_publish import (
        DEFAULT_PR_BRANCH, CommandRunner, auto_merge_promotion_pr,
        publish_promotion_pr, upsert_promotion_pr, verify_promoted_manifest_local,
    )
    from engine_gate.promote import evaluate_promotion, load_attestations, render_pr_body, verify_manifest_upgrade
    from engine_gate.runner import main as runner_main
else:
    from ._util import DEFAULT_MANIFEST_PATH
    from .cache import default_cache_dir, import_prefetched_artifacts, prefetch_platform_artifacts
    from .discover import collect_changed_targets, discover_candidates
    from .healer import (
        build_heal_plan,
        collect_verified_tracks,
        render_heal_markdown,
        report_blocked_issues,
        resolve_healed_issues,
    )
    from .manifest import load_catalog
    from .models import (
        EXIT_FAIL, EXIT_PASS, EXIT_SKIPPED_BUSY, EXIT_SKIPPED_UNSUPPORTED,
        JsonData, VerifiedCatalog, utc_now_iso,
    )
    from .pr_publish import (
        DEFAULT_PR_BRANCH, CommandRunner, auto_merge_promotion_pr,
        publish_promotion_pr, upsert_promotion_pr, verify_promoted_manifest_local,
    )
    from .promote import evaluate_promotion, load_attestations, render_pr_body, verify_manifest_upgrade
    from .runner import main as runner_main

EXIT_AUTO_HEAL = 2
MACOS_SELF_HOSTED_LABELS: tuple[str, ...] = ("self-hosted", "macOS", "ARM64", "macos-metal")
LINUX_SELF_HOSTED_LABELS: tuple[str, ...] = ("self-hosted", "Linux", "X64")
WINDOWS_SELF_HOSTED_LABELS: tuple[str, ...] = ("self-hosted", "Windows", "X64")

type RunnersFetcher = Callable[[str, str], list[dict[str, JsonData]]]


@dataclass(frozen=True)
class DispatchPlan:
    should_run: bool
    run_mode: str
    is_weekly_sweep: bool
    changed_tracks: tuple[str, ...]
    scope_targets: tuple[str, ...]
    run_macos: bool
    run_linux: bool
    run_windows: bool
    macos_runner: str | list[str]
    linux_runner: str | list[str]
    windows_runner: str | list[str]
    notes: tuple[str, ...]

    def to_github_outputs(self) -> dict[str, str]:
        return {
            "should_run": str(self.should_run).lower(),
            "run_mode": self.run_mode,
            "is_weekly_sweep": str(self.is_weekly_sweep).lower(),
            "changed_count": str(len(self.changed_tracks)),
            "changed_tracks": ",".join(self.changed_tracks),
            "run_macos": str(self.run_macos).lower(),
            "run_linux": str(self.run_linux).lower(),
            "run_windows": str(self.run_windows).lower(),
            "macos_runner_json": json.dumps(self.macos_runner),
            "linux_runner_json": json.dumps(self.linux_runner),
            "windows_runner_json": json.dumps(self.windows_runner),
        }

    def to_dict(self) -> dict[str, JsonData]:
        def _val(v: str | list[str]) -> JsonData:
            return list(v) if isinstance(v, list) else v

        return {
            "should_run": self.should_run, "run_mode": self.run_mode, "is_weekly_sweep": self.is_weekly_sweep,
            "changed_tracks": list(self.changed_tracks), "scope_targets": list(self.scope_targets),
            "run_macos": self.run_macos, "run_linux": self.run_linux, "run_windows": self.run_windows,
            "macos_runner": _val(self.macos_runner), "linux_runner": _val(self.linux_runner),
            "windows_runner": _val(self.windows_runner), "notes": list(self.notes),
        }


def _fetch_repo_runners(repo: str, token: str) -> list[dict[str, JsonData]]:
    req = urllib.request.Request(
        f"https://api.github.com/repos/{repo}/actions/runners?per_page=100",
        headers={
            "Authorization": f"Bearer {token}",
            "Accept": "application/vnd.github+json",
            "X-GitHub-Api-Version": "2022-11-28",
            "User-Agent": "inferyard-engine-gate-pipeline/1.0",
        },
    )
    with urllib.request.urlopen(req, timeout=15) as resp:
        payload = json.loads(resp.read().decode("utf-8"))
    raw = payload.get("runners") if isinstance(payload, dict) else []
    return [item for item in raw if isinstance(item, dict)] if isinstance(raw, list) else []


def _has_online_runner(runners: Sequence[dict[str, JsonData]], required_labels: Sequence[str]) -> bool:
    want = {lbl.lower() for lbl in required_labels}
    for r in runners:
        if str(r.get("status") or "").lower() != "online" or not isinstance(r.get("labels"), list):
            continue
        have = {str(item.get("name") or "").lower() for item in r["labels"] if isinstance(item, dict)}
        if want.issubset(have):
            return True
    return False


def _env_truthy(name: str, env: dict[str, str]) -> bool:
    return env.get(name, "").strip().lower() in {"1", "true", "yes"}


def _all_catalog_targets(catalog: VerifiedCatalog, tracks: Sequence[str] = ()) -> list[str]:
    selected = {t.strip() for t in tracks if t.strip()}
    targets: set[str] = set()
    for rel in catalog.all_releases():
        if selected and rel.track not in selected:
            continue
        targets.update(rel.verification.required_targets)
        targets.update(rel.verification.optional_targets)
    return sorted(targets)


def plan_daily_dispatch(
    candidate: VerifiedCatalog,
    changed_tracks: Sequence[str],
    changed_targets: Sequence[str],
    *,
    tracks_filter: Sequence[str] = (),
    force_all: bool = False,
    weekly_day: int = 6,
    now: datetime | None = None,
    repo: str = "",
    runner_token: str = "",
    env: dict[str, str] | None = None,
    runners_fetcher: RunnersFetcher = _fetch_repo_runners,
) -> DispatchPlan:
    """Compute minimal matrix dispatch plan while gracefully skipping offline self-hosted runners."""
    now_dt = now.astimezone(UTC) if now is not None else datetime.now(UTC)
    env_map = env if env is not None else dict(os.environ)
    is_weekly = weekly_day >= 0 and now_dt.isoweekday() == weekly_day
    changed = tuple(changed_tracks)
    notes: list[str] = []

    if force_all or is_weekly:
        run_mode = "full"
        scope_targets = tuple(_all_catalog_targets(candidate, tracks_filter))
        should_run = bool(scope_targets)
        notes.append("full sweep requested" if force_all else f"weekly full sweep (UTC weekday {now_dt.isoweekday()})")
    elif changed:
        run_mode = "delta"
        scope_targets = tuple(sorted(set(changed_targets)))
        should_run = bool(scope_targets)
        notes.append(f"delta run for {len(changed)} changed track(s): {', '.join(changed)}")
    else:
        return DispatchPlan(
            False, "noop", False, (), (), False, False, False,
            list(MACOS_SELF_HOSTED_LABELS), "ubuntu-24.04", list(WINDOWS_SELF_HOSTED_LABELS),
            ("no upstream changes detected; skipping all hardware runners",),
        )

    need_macos = any(t.startswith("darwin/") for t in scope_targets)
    need_linux_cuda, need_linux_cpu = "linux/amd64:cuda" in scope_targets, "linux/amd64:cpu" in scope_targets
    need_windows = any(t.startswith("windows/") for t in scope_targets)

    macos_online = _env_truthy("ENGINE_GATE_MACOS_RUNNER", env_map)
    linux_online = _env_truthy("ENGINE_GATE_LINUX_RUNNER", env_map)
    windows_online = _env_truthy("ENGINE_GATE_WINDOWS_RUNNER", env_map)

    if runner_token.strip() and repo.strip():
        try:
            runners = runners_fetcher(repo.strip(), runner_token.strip())
            macos_online = _has_online_runner(runners, MACOS_SELF_HOSTED_LABELS)
            linux_online = _has_online_runner(runners, LINUX_SELF_HOSTED_LABELS)
            windows_online = _has_online_runner(runners, WINDOWS_SELF_HOSTED_LABELS)
            notes.append(
                f"runner API probe: macOS={'online' if macos_online else 'offline'}, "
                f"Linux={'online' if linux_online else 'offline'}, Windows={'online' if windows_online else 'offline'}"
            )
        except (OSError, urllib.error.URLError, ValueError, KeyError, TypeError) as exc:
            notes.append(f"runner API probe failed ({type(exc).__name__}); using repo var fallback")

    run_macos = need_macos and macos_online
    if need_macos and not macos_online:
        notes.append("macOS self-hosted runner offline/unconfigured; skipping macOS job")

    linux_runner: str | list[str]
    if (need_linux_cuda or need_linux_cpu) and linux_online:
        run_linux, linux_runner = True, list(LINUX_SELF_HOSTED_LABELS)
    elif need_linux_cpu:
        run_linux, linux_runner = True, "ubuntu-24.04"
        notes.append("Linux GPU self-hosted runner offline; falling back to ubuntu-24.04 for CPU tracks")
    else:
        run_linux, linux_runner = False, "ubuntu-24.04"
        if need_linux_cuda:
            notes.append("Linux GPU self-hosted runner offline/unconfigured; skipping CUDA-only Linux job")

    run_windows = need_windows and windows_online
    if need_windows and not windows_online:
        notes.append("Windows self-hosted runner offline/unconfigured; deferring Windows tracks")

    return DispatchPlan(
        should_run, run_mode, is_weekly, changed, scope_targets,
        run_macos, run_linux, run_windows,
        list(MACOS_SELF_HOSTED_LABELS), linux_runner, list(WINDOWS_SELF_HOSTED_LABELS), tuple(notes),
    )


def _write_json(path: Path, payload: dict[str, JsonData]) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(payload, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")


def _write_github_outputs(path: Path, outputs: dict[str, str]) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    with path.open("a", encoding="utf-8") as fh:
        for k, v in outputs.items():
            fh.write(f"{k}={v}\n")


def _cmd_discover(args: argparse.Namespace) -> int:
    base_path, out_dir = args.base.resolve(), args.out_dir.resolve()
    out_dir.mkdir(parents=True, exist_ok=True)
    base_cat = load_catalog(base_path)
    cache_dir = args.cache_dir.expanduser().resolve() if args.cache_dir is not None else None
    candidate, diffs = discover_candidates(
        base_cat, tracks=args.track, no_download_hash=bool(args.no_download_hash),
        cache_dir=cache_dir, workers=max(1, int(args.workers)),
    )
    cand_path = out_dir / "candidate.json"
    _write_json(cand_path, candidate.to_dict())

    changed_tracks = [d.track for d in diffs if d.changed]
    changed_targets = collect_changed_targets(candidate, diffs)
    _write_json(out_dir / "diff.json", {
        "generated_at": utc_now_iso(), "base": str(base_path), "candidate": str(cand_path),
        "changed_count": len(changed_tracks), "changed_tracks": list(changed_tracks),
        "changed_targets": list(changed_targets), "tracks": [d.to_dict() for d in diffs],
    })
    dispatch = plan_daily_dispatch(
        candidate, changed_tracks, changed_targets,
        tracks_filter=args.track, force_all=bool(args.force_all), weekly_day=int(args.weekly_day),
        repo=args.repo or os.environ.get("GITHUB_REPOSITORY", ""),
        runner_token=os.environ.get(args.runner_token_env, ""),
    )
    prefetched: list[Path] = []
    if args.prefetch_windows_dir is not None and dispatch.run_windows:
        prefetched = prefetch_platform_artifacts(
            base_cat, candidate, platform_prefix="windows/", out_dir=args.prefetch_windows_dir.resolve(),
            tracks=args.track, changed_tracks=changed_tracks, force_all=(dispatch.run_mode == "full"),
            workers=max(1, int(args.workers)),
        )
        print(f"[PREFETCH] staged {len(prefetched)} Windows candidate artifact(s)")
    _write_json(out_dir / "dispatch.json", dispatch.to_dict())
    if args.github_output is not None:
        outputs = dispatch.to_github_outputs()
        outputs["has_windows_prefetch"] = str(bool(prefetched)).lower()
        _write_github_outputs(args.github_output, outputs)

    for d in diffs:
        print(f"[{'UPDATE' if d.changed else 'KEEP'}] {d.track}: {d.old_version} -> {d.new_version} ({d.reason})")
    for note in dispatch.notes:
        print(f"[DISPATCH] {note}")
    return EXIT_PASS


def _cmd_run_host(args: argparse.Namespace) -> int:
    out_dir = args.out_dir.resolve()
    cache_dir = args.cache_dir.expanduser().resolve() if args.cache_dir is not None else default_cache_dir()
    if args.prefetch_dir is not None and args.prefetch_dir.exists():
        imported = import_prefetched_artifacts(args.prefetch_dir.resolve(), cache_dir)
        print(f"[run-host] imported {imported} verified prefetched artifact(s)", flush=True)
    argv = [
        "--manifest", str(args.candidate.resolve()),
        "--base", str(args.base.resolve()),
        "--cache-dir", str(cache_dir),
        "--attestation-dir", str(out_dir / "attestations"),
        "--diagnostics-dir", str(out_dir / "diagnostics"),
        "--summary-json", str(out_dir / f"summary-{platform.system().lower()}-{platform.machine().lower()}.json"),
        "--prepare-workers", str(max(1, int(args.prepare_workers))),
        "--retries", str(max(0, int(args.retries))),
        "--keep-going",
    ]
    if args.prepare_timeout is not None:
        argv.extend(["--prepare-timeout", str(args.prepare_timeout)])
    if not args.force_all:
        argv.append("--changed-only")
    for trk in args.track:
        argv.extend(["--track", trk])
    for eng in args.engine:
        argv.extend(["--engine", eng])
    if args.inferyard_bin is not None:
        argv.extend(["--inferyard-bin", str(args.inferyard_bin.resolve())])

    rc = runner_main(argv)
    if args.allow_partial_exit and rc in {EXIT_PASS, EXIT_FAIL, EXIT_SKIPPED_BUSY, EXIT_SKIPPED_UNSUPPORTED}:
        if rc == EXIT_SKIPPED_BUSY:
            print("::warning::Engine gate host run skipped (exit 75: runner host lock busy or dirty); candidate tracks remain in AWAIT_RUNNER.")
        print(f"[run-host] completed with runner exit={rc} (partial results preserved for finalize)")
        return EXIT_PASS
    return rc


def _cmd_finalize(args: argparse.Namespace) -> int:
    base_cat = load_catalog(args.base.resolve(), allow_candidate_status=False)
    cand_cat = load_catalog(args.candidate.resolve(), allow_candidate_status=True)
    out_dir = args.out_dir.resolve()
    out_dir.mkdir(parents=True, exist_ok=True)

    att_paths = [p.resolve() for p in args.attestations if p.exists()]
    diag_paths = [p.resolve() for p in args.diagnostics if p.exists()]
    attestations = load_attestations(att_paths)
    report = evaluate_promotion(base_cat, cand_cat, attestations, max_age_days=int(args.max_age_days))
    plan = build_heal_plan(base_cat, cand_cat, attestation_paths=att_paths, diagnostic_paths=diag_paths, max_age_days=int(args.max_age_days))

    pr_body_path = out_dir / "promote-pr-body.md"
    pr_body_path.write_text(render_pr_body(report), encoding="utf-8")
    heal_md = render_heal_markdown(plan)
    _write_json(out_dir / "heal-plan.json", plan.to_dict())
    (out_dir / "heal-plan.md").write_text(heal_md, encoding="utf-8")

    actions: list[str] = []
    pr_merged = pr_merged_written = merge_failed = False
    promoted_manifest = ""
    if report.promoted and args.write_manifest is not None:
        violations = verify_manifest_upgrade(base_cat, report.merged_catalog, max_age_days=int(args.max_age_days))
        if violations:
            for v in violations:
                print(f"ERROR: fail-closed check rejected merged manifest: {v}", file=sys.stderr)
            return EXIT_FAIL
        target_manifest = args.write_manifest.resolve()
        canonical_manifest = DEFAULT_MANIFEST_PATH.resolve()
        if args.auto_merge and not args.dry_run and target_manifest != canonical_manifest:
            print(f"ERROR: --auto-merge requires --write-manifest to target {canonical_manifest}", file=sys.stderr)
            return EXIT_FAIL
        prior_bytes = target_manifest.read_bytes() if target_manifest.is_file() else None
        promoted_summary = ", ".join(f"{p.track} {p.new_version}" for p in report.promoted)
        if not args.dry_run:
            tmp_manifest = target_manifest.with_name(f".{target_manifest.name}.{os.getpid()}.tmp")
            tmp_manifest.write_text(json.dumps(report.merged_catalog.to_dict(), indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
            tmp_manifest.replace(target_manifest)
            promoted_manifest = str(target_manifest)
            pr = None
            try:
                if args.auto_merge:
                    verify_promoted_manifest_local(target_manifest)
                if args.open_pr:
                    rebased_verify = verify_promoted_manifest_local if args.auto_merge else None
                    pr = publish_promotion_pr(target_manifest, pr_body_path, promoted_summary=promoted_summary, branch=args.pr_branch, repo=args.repo, on_rebased=rebased_verify)
                    actions.append(pr.message if pr is not None else "no manifest diff to commit")
            except (RuntimeError, OSError) as exc:
                if prior_bytes is not None:
                    target_manifest.write_bytes(prior_bytes)
                print(f"ERROR: pre-merge local Go verification or PR publish failed: {exc}", file=sys.stderr)
                return EXIT_FAIL
            if args.open_pr and args.auto_merge and pr is not None:
                pr_merged, merge_failed, merge_msg = auto_merge_promotion_pr(
                    pr, expected_manifest_relpath="engines/verified.json", repo=args.repo,
                    wait_timeout_s=float(args.auto_merge_timeout),
                )
                actions.append(merge_msg)
                if pr_merged and args.github_output is not None:
                    _write_github_outputs(args.github_output, {"pr_merged": "true"})
                    pr_merged_written = True
        elif args.open_pr:
            actions.append(f"[dry-run] would upsert PR on {args.pr_branch}: {promoted_summary}")

    if args.report_issues:
        issue_targets = [*plan.block_and_report, *plan.fix_env_fixture, *(plan.auto_heal if args.report_auto_heal_issues else ())]
        if issue_targets:
            actions.extend(report_blocked_issues(issue_targets, repo=args.repo, dry_run=bool(args.dry_run)))
        resolved_tracks = collect_verified_tracks(
            base_cat, report, attestations,
            blocked_tracks={t.track for t in (*plan.auto_heal, *plan.block_and_report, *plan.fix_env_fixture)},
            awaiting_tracks={t.track for t in plan.awaiting_runner},
            pr_merged=pr_merged, max_age_days=int(args.max_age_days),
        )
        if resolved_tracks:
            actions.extend(resolve_healed_issues(resolved_tracks, repo=args.repo, dry_run=bool(args.dry_run)))

    awaiting_csv = ",".join(f"{t.track}@{t.candidate_version}" for t in plan.awaiting_runner)
    if plan.awaiting_runner:
        print(f"::warning::Engine gate left {len(plan.awaiting_runner)} track(s) unverified (AWAIT_RUNNER): {awaiting_csv}")
    exit_code = EXIT_FAIL if merge_failed else (EXIT_AUTO_HEAL if plan.auto_heal else EXIT_PASS)
    summary_md = heal_md + ("\n## Pipeline Actions\n\n" + "\n".join(f"- {a}" for a in actions) + "\n" if actions else "")
    (out_dir / "finalize-summary.md").write_text(summary_md, encoding="utf-8")
    _write_json(out_dir / "finalize-summary.json", {
        "generated_at": utc_now_iso(), "exit_code": exit_code, "promoted_count": len(report.promoted),
        "promoted_manifest_path": promoted_manifest, "pr_merged": pr_merged,
        "auto_heal_count": len(plan.auto_heal), "blocked_count": len(plan.block_and_report),
        "fix_env_count": len(plan.fix_env_fixture), "awaiting_runner_count": len(plan.awaiting_runner), "actions": list(actions),
    })
    if args.github_output is not None:
        gh_out = {"promoted_count": str(len(report.promoted)), "promoted_manifest_path": promoted_manifest, "awaiting_runner_count": str(len(plan.awaiting_runner)), "awaiting_runner_tracks": awaiting_csv}
        if not pr_merged_written:
            gh_out["pr_merged"] = str(pr_merged).lower()
        _write_github_outputs(args.github_output, gh_out)
    if args.step_summary is not None:
        args.step_summary.parent.mkdir(parents=True, exist_ok=True)
        with args.step_summary.open("a", encoding="utf-8") as fh:
            fh.write(summary_md + "\n")
    print(summary_md)
    return exit_code


def build_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(description="Fixed deterministic daily engine integration gate pipeline.")
    sub = p.add_subparsers(dest="command", required=True)

    d = sub.add_parser("discover", help="Probe upstreams in parallel and compute minimal runner matrix.")
    d.add_argument("--base", type=Path, default=DEFAULT_MANIFEST_PATH)
    d.add_argument("--out-dir", type=Path, required=True)
    d.add_argument("--track", action="append", default=[])
    d.add_argument("--cache-dir", type=Path, default=None)
    d.add_argument("--force-all", action="store_true")
    d.add_argument("--weekly-day", type=int, default=6)
    d.add_argument("--workers", type=int, default=6)
    d.add_argument("--no-download-hash", action="store_true")
    d.add_argument("--repo", default="")
    d.add_argument("--runner-token-env", default="RUNNER_STATUS_TOKEN")
    d.add_argument("--prefetch-windows-dir", type=Path, default=None)
    d.add_argument("--github-output", type=Path, default=None)

    r = sub.add_parser("run-host", help="Run fast pipelined delta/full engine gate on current host.")
    r.add_argument("--base", type=Path, default=DEFAULT_MANIFEST_PATH)
    r.add_argument("--candidate", type=Path, required=True)
    r.add_argument("--out-dir", type=Path, required=True)
    r.add_argument("--track", action="append", default=[])
    r.add_argument("--engine", action="append", default=[])
    r.add_argument("--force-all", action="store_true")
    r.add_argument("--prepare-workers", type=int, default=4)
    r.add_argument("--prepare-timeout", type=float, default=None)
    r.add_argument("--prefetch-dir", type=Path, default=None)
    r.add_argument("--retries", type=int, default=1)
    r.add_argument("--cache-dir", type=Path, default=None)
    r.add_argument("--inferyard-bin", type=Path, default=None)
    r.add_argument("--allow-partial-exit", action="store_true")

    f = sub.add_parser("finalize", help="Promote verified tracks, upsert PR, file deduplicated Issues, exit 2 on AUTO_HEAL.")
    f.add_argument("--base", type=Path, default=DEFAULT_MANIFEST_PATH)
    f.add_argument("--candidate", type=Path, required=True)
    f.add_argument("--attestations", type=Path, action="append", default=[])
    f.add_argument("--diagnostics", type=Path, action="append", default=[])
    f.add_argument("--out-dir", type=Path, required=True)
    f.add_argument("--write-manifest", type=Path, default=None)
    f.add_argument("--open-pr", action="store_true")
    f.add_argument("--auto-merge", action="store_true")
    f.add_argument("--auto-merge-timeout", type=float, default=480.0)
    f.add_argument("--pr-branch", default=DEFAULT_PR_BRANCH)
    f.add_argument("--report-issues", action="store_true")
    f.add_argument("--report-auto-heal-issues", action="store_true")
    f.add_argument("--repo", default="")
    f.add_argument("--max-age-days", type=int, default=7)
    f.add_argument("--dry-run", action="store_true")
    f.add_argument("--github-output", type=Path, default=None)
    f.add_argument("--step-summary", type=Path, default=None)
    return p


def main(argv: Sequence[str] | None = None) -> int:
    args = build_parser().parse_args(list(argv) if argv is not None else None)
    handlers = {"discover": _cmd_discover, "run-host": _cmd_run_host, "finalize": _cmd_finalize}
    fn = handlers.get(args.command)
    return fn(args) if fn is not None else EXIT_FAIL


if __name__ == "__main__":
    raise SystemExit(main())
