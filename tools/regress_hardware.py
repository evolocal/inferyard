#!/usr/bin/env python3
"""Opt-in L4 real-hardware regression suite orchestrator (`mise run regress:hardware`).

Wraps heavy real-machine, cross-OS, release-gate, and native UI `mise` tasks with
platform filtering, suite selection, dry-run inspection, four-state exit classification,
and structured JSON summaries. Multi-node cross-OS orchestration across physical machines
(macOS / Linux / Windows) stays under `.agents/skills/multi-platform-e2e/SKILL.md`.
"""

from __future__ import annotations

import argparse
import json
import platform
import socket
import subprocess
import sys
import time
from collections.abc import Callable, Sequence
from dataclasses import dataclass
from datetime import datetime, timezone
from pathlib import Path
from typing import TypedDict

ROOT = Path(__file__).resolve().parents[1]
PLATFORMS = ("darwin", "linux", "windows")
PROFILES = ("fast", "macos-ui", "cross-os", "release-gate", "heavy", "all")

EXIT_SKIPPED_BUSY = 75
EXIT_SKIPPED_OFFLINE = 76
STATUS_PASS = "PASS"
STATUS_FAIL = "FAIL"
STATUS_SKIPPED_BUSY = "SKIPPED_BUSY"
STATUS_SKIPPED_OFFLINE = "SKIPPED_OFFLINE"
STATUS_SKIPPED_OS = "SKIPPED_OS"


@dataclass(frozen=True)
class HardwareSuite:
    name: str
    task: str
    platforms: tuple[str, ...]
    profiles: tuple[str, ...]
    invariants: tuple[str, ...]
    description: str


class HostInfo(TypedDict):
    platform: str
    arch: str
    hostname: str
    timestamp: str


SummaryCounts = TypedDict(
    "SummaryCounts",
    {
        "pass": int,
        "fail": int,
        "skipped_busy": int,
        "skipped_offline": int,
        "skipped_os": int,
    },
)


class SuiteRecord(TypedDict):
    name: str
    task: str
    status: str
    exit_code: int | None
    elapsed_seconds: float


class RegressionSummary(TypedDict):
    schema_version: int
    host: HostInfo
    profile: str
    only: list[str]
    strict_skips: bool
    counts: SummaryCounts
    suites: list[SuiteRecord]


SUITES: tuple[HardwareSuite, ...] = (
    HardwareSuite(
        "lan-e2e", "test:studio:e2e:lan", ("darwin", "linux", "windows"),
        ("fast", "cross-os", "release-gate", "all"), ("INV-NODE-05",),
        "Cross-host LAN zero-IP broadcast and Hyper-V interface E2E",
    ),
    HardwareSuite(
        "ui-engines-ci", "test:studio-ui:engines:ci", ("darwin",),
        ("fast", "macos-ui", "release-gate", "all"), ("INV-ENG-01", "INV-DL-02"),
        "Lightweight 3-engine (llama-cpp, mlx-lm, vllm) real macOS UI E2E with SmolLM2-135M",
    ),
    HardwareSuite(
        "ui-full-surface", "test:studio-ui:full-surface", ("darwin",),
        ("fast", "macos-ui", "release-gate", "all"), ("INV-UI-01",),
        "Full-surface 10-page real macOS UI E2E using local stubs (zero external downloads)",
    ),
    HardwareSuite(
        "ui-remote-node", "test:studio-ui:remote-node", ("darwin",),
        ("fast", "macos-ui", "release-gate", "all"), ("INV-NODE-01", "INV-NODE-02"),
        "Loopback remote-machine real macOS UI E2E (pairing, services, chat, rename, unpair)",
    ),
    HardwareSuite(
        "ui-smoke-windows", "test:studio-ui:smoke:windows", ("windows",),
        ("fast", "release-gate", "all"), ("INV-UI-02",),
        "Real Windows Studio UI smoke test",
    ),
    HardwareSuite(
        "ui-smoke-linux", "test:studio-ui:smoke:linux", ("linux",),
        ("fast", "release-gate", "all"), ("INV-UI-03",),
        "Real Linux Studio UI smoke test",
    ),
    HardwareSuite(
        "remote-linux-real", "test:studio:e2e:linux-real", ("darwin", "linux"),
        ("cross-os", "all"), ("INV-NODE-03", "INV-ENG-03"),
        "Cross-OS real Linux remote-node pairing, engine, and inference E2E",
    ),
    HardwareSuite(
        "remote-windows-real", "test:studio:e2e:windows-real", ("darwin", "windows"),
        ("cross-os", "all"), ("INV-NODE-04", "INV-ENG-04"),
        "Cross-OS real Windows remote-node pairing, engine, and inference E2E",
    ),
    HardwareSuite(
        "release-r2-smoke", "test:release:r2-smoke", ("darwin", "linux", "windows"),
        ("release-gate", "all"), ("INV-REL-01",),
        "Published R2 release manifest, checksums, assets, and installer smoke verification",
    ),
    HardwareSuite(
        "ui-pairing-expiry", "test:studio-ui:pairing-expiry", ("darwin",),
        ("macos-ui", "all"), ("INV-NODE-02",),
        "Real macOS UI E2E observing 5-minute idle pairing expiry and refresh",
    ),
    HardwareSuite(
        "ui-engines", "test:studio-ui:engines", ("darwin",),
        ("heavy", "all"), ("INV-ENG-01", "INV-DL-02"),
        "Real macOS UI E2E verifying one-click upgrade and execution across all local engines",
    ),
    HardwareSuite(
        "polystrata-e2e", "test:studio:e2e:polystrata", ("darwin", "linux", "windows"),
        ("heavy", "all"), ("INV-ENG-02",),
        "Real-machine PolyStrata 4-stage lifecycle E2E using local assets",
    ),
    HardwareSuite(
        "bonsai-e2e", "test:studio:e2e:bonsai", ("darwin", "linux", "windows"),
        ("heavy", "all"), ("INV-ENG-02",),
        "Real-machine Bonsai 2.5 27B lifecycle E2E using local assets",
    ),
    HardwareSuite(
        "ui-polystrata", "test:studio-ui:polystrata", ("darwin",),
        ("heavy", "all"), ("INV-ENG-02",),
        "Real macOS window UI E2E with local PolyStrata assets",
    ),
    HardwareSuite(
        "ui-bonsai", "test:studio-ui:bonsai", ("darwin",),
        ("heavy", "all"), ("INV-ENG-02",),
        "Real macOS window UI E2E with local Bonsai 2.5 27B assets",
    ),
)

SUITE_BY_NAME: dict[str, HardwareSuite] = {suite.name: suite for suite in SUITES}


def normalize_platform(raw: str | None = None) -> str:
    value = (raw if raw is not None else platform.system()).strip().lower()
    if value.startswith("darwin") or value == "macos":
        return "darwin"
    if value.startswith("linux"):
        return "linux"
    if value.startswith("win"):
        return "windows"
    return value or "unknown"


def classify_exit_code(exit_code: int) -> str:
    if exit_code == 0:
        return STATUS_PASS
    if exit_code == EXIT_SKIPPED_BUSY:
        return STATUS_SKIPPED_BUSY
    if exit_code == EXIT_SKIPPED_OFFLINE:
        return STATUS_SKIPPED_OFFLINE
    return STATUS_FAIL


def _parse_only(values: Sequence[str]) -> list[str]:
    names: list[str] = []
    seen: set[str] = set()
    for raw in values:
        for item in raw.split(","):
            name = item.strip()
            if name and name not in seen:
                seen.add(name)
                names.append(name)
    return names


def select_suites(
    profile: str,
    only: Sequence[str] | None,
    current_platform: str,
) -> tuple[list[HardwareSuite], list[HardwareSuite]]:
    if only:
        requested = _parse_only(only)
        if not requested:
            raise ValueError("--only requires at least one suite name")
        unknown = [name for name in requested if name not in SUITE_BY_NAME]
        if unknown:
            known = ", ".join(SUITE_BY_NAME)
            raise ValueError(f"Unknown hardware suite(s): {', '.join(unknown)}. Valid: {known}")
        selected: list[HardwareSuite] = []
        for name in requested:
            suite = SUITE_BY_NAME[name]
            if current_platform not in suite.platforms:
                supported = ", ".join(suite.platforms)
                raise ValueError(
                    f"Suite '{suite.name}' requires platform ({supported}); current platform is '{current_platform}'"
                )
            selected.append(suite)
        return selected, []

    if profile not in PROFILES:
        raise ValueError(f"Unknown profile '{profile}'. Valid: {', '.join(PROFILES)}")
    matched = [suite for suite in SUITES if profile in suite.profiles]
    runnable = [suite for suite in matched if current_platform in suite.platforms]
    skipped = [suite for suite in matched if current_platform not in suite.platforms]
    return runnable, skipped


def format_suite_table(current_platform: str) -> str:
    lines = [
        f"L4 hardware suites (host platform: {current_platform}):",
        f"  {'SUITE':<20} {'STATUS':<11} {'PROFILES':<32} {'MISE TASK':<30} DESCRIPTION",
    ]
    for suite in SUITES:
        status = "supported" if current_platform in suite.platforms else "other-os"
        profs = ",".join(suite.profiles)
        lines.append(
            f"  {suite.name:<20} {status:<11} {profs:<32} {suite.task:<30} {suite.description}"
        )
    lines.append(
        "\nMulti-node physical machine orchestration (macOS / Linux / Windows): "
        "see .agents/skills/multi-platform-e2e/SKILL.md"
    )
    return "\n".join(lines)


def build_summary(
    *,
    current_platform: str,
    profile: str,
    only: list[str],
    strict_skips: bool,
    executed: list[SuiteRecord],
    skipped_os: list[HardwareSuite],
) -> RegressionSummary:
    skipped_records: list[SuiteRecord] = [
        {
            "name": suite.name,
            "task": suite.task,
            "status": STATUS_SKIPPED_OS,
            "exit_code": None,
            "elapsed_seconds": 0.0,
        }
        for suite in skipped_os
    ]
    all_records = [*executed, *skipped_records]
    counts: SummaryCounts = {
        "pass": sum(1 for r in all_records if r["status"] == STATUS_PASS),
        "fail": sum(1 for r in all_records if r["status"] == STATUS_FAIL),
        "skipped_busy": sum(1 for r in all_records if r["status"] == STATUS_SKIPPED_BUSY),
        "skipped_offline": sum(1 for r in all_records if r["status"] == STATUS_SKIPPED_OFFLINE),
        "skipped_os": len(skipped_records),
    }
    return {
        "schema_version": 1,
        "host": {
            "platform": current_platform,
            "arch": platform.machine(),
            "hostname": socket.gethostname(),
            "timestamp": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        },
        "profile": profile,
        "only": only,
        "strict_skips": strict_skips,
        "counts": counts,
        "suites": all_records,
    }


def _run_mise_task(task: str) -> int:
    result = subprocess.run(["mise", "run", task], cwd=ROOT, check=False)
    return int(result.returncode)


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description="Run opt-in L4 real-hardware InferYard regression suites.")
    parser.add_argument("--profile", choices=PROFILES, default="fast", help="Suite bundle when --only is omitted")
    parser.add_argument("--only", action="append", default=[], metavar="SUITE[,SUITE...]", help="Specific suite(s)")
    parser.add_argument("--list", action="store_true", help="List all L4 hardware suites and exit")
    parser.add_argument("--dry-run", action="store_true", help="Print mise commands without executing")
    parser.add_argument("--keep-going", action="store_true", help="Continue running remaining suites on failure")
    parser.add_argument("--summary-json", type=Path, default=None, help="Write four-state JSON summary path")
    parser.add_argument("--strict-skips", action="store_true", help="Treat SKIPPED_BUSY (75) / SKIPPED_OFFLINE (76) as failure")
    parser.add_argument("--platform", choices=PLATFORMS, default=None, help="Override host platform for planning")
    return parser


def _write_summary(path: Path | None, summary: RegressionSummary) -> None:
    if path is None:
        return
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(summary, indent=2) + "\n", encoding="utf-8")


def main(
    argv: Sequence[str] | None = None,
    *,
    host_platform: str | None = None,
    runner: Callable[[str], int] = _run_mise_task,
) -> int:
    parser = build_parser()
    args = parser.parse_args(list(argv) if argv is not None else None)
    effective_platform = args.platform if args.platform is not None else host_platform
    current_platform = normalize_platform(effective_platform)

    if args.list:
        print(format_suite_table(current_platform))
        return 0

    try:
        selected, skipped = select_suites(args.profile, args.only, current_platform)
    except ValueError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 2

    only_names = _parse_only(args.only) if args.only else []
    if skipped:
        skipped_names = ", ".join(suite.name for suite in skipped)
        print(f"Skipping suites unsupported on {current_platform}: {skipped_names}")

    if not selected:
        print(f"No compatible hardware suites selected for platform '{current_platform}'.")
        _write_summary(
            args.summary_json,
            build_summary(
                current_platform=current_platform,
                profile=args.profile,
                only=only_names,
                strict_skips=bool(args.strict_skips),
                executed=[],
                skipped_os=skipped,
            ),
        )
        return 0

    if args.dry_run:
        for suite in selected:
            print(f"[dry-run] {suite.name}: mise run {suite.task}")
        return 0

    executed: list[SuiteRecord] = []
    for suite in selected:
        print(f"\n==> [{suite.name}] mise run {suite.task}", flush=True)
        started = time.perf_counter()
        rc = runner(suite.task)
        elapsed = time.perf_counter() - started
        status = classify_exit_code(rc)
        executed.append(
            {
                "name": suite.name,
                "task": suite.task,
                "status": status,
                "exit_code": rc,
                "elapsed_seconds": round(elapsed, 3),
            }
        )
        if status == STATUS_FAIL and not args.keep_going:
            break

    summary = build_summary(
        current_platform=current_platform,
        profile=args.profile,
        only=only_names,
        strict_skips=bool(args.strict_skips),
        executed=executed,
        skipped_os=skipped,
    )
    _write_summary(args.summary_json, summary)

    print("\nL4 hardware regression summary:")
    for record in executed:
        label = (
            record["status"]
            if record["status"] == STATUS_PASS
            else f"{record['status']} (exit {record['exit_code']})"
        )
        print(f"  {record['name']:<20} {label:<26} {record['elapsed_seconds']:6.1f}s")

    counts = summary["counts"]
    if counts["fail"] > 0:
        return 1
    if args.strict_skips and (counts["skipped_busy"] > 0 or counts["skipped_offline"] > 0):
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
