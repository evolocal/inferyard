#!/usr/bin/env python3
"""Opt-in L2 real-hardware regression suite orchestrator (`mise run regress:hardware`).

Wraps existing heavy real-machine and native macOS UI `mise` tasks with platform
filtering, suite selection, dry-run inspection, and timing summaries. Multi-node
cross-OS runs across physical machines (macOS / Linux / Windows) stay under
`.agents/skills/multi-platform-e2e/SKILL.md`.
"""

from __future__ import annotations

import argparse
import platform
import subprocess
import sys
import time
from collections.abc import Callable, Sequence
from dataclasses import dataclass
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
PROFILES = ("fast", "macos-ui", "heavy", "all")


@dataclass(frozen=True)
class HardwareSuite:
    name: str
    task: str
    platforms: tuple[str, ...]
    profiles: tuple[str, ...]
    invariants: tuple[str, ...]
    description: str


SUITES: tuple[HardwareSuite, ...] = (
    HardwareSuite(
        name="lan-e2e",
        task="test:studio:e2e:lan",
        platforms=("darwin", "linux", "windows"),
        profiles=("fast", "all"),
        invariants=("INV-NODE-05",),
        description="Cross-host LAN zero-IP broadcast and Hyper-V interface E2E",
    ),
    HardwareSuite(
        name="ui-engines-ci",
        task="test:studio-ui:engines:ci",
        platforms=("darwin",),
        profiles=("fast", "macos-ui", "all"),
        invariants=("INV-ENG-01", "INV-DL-02"),
        description="Lightweight 3-engine (llama-cpp, mlx-lm, vllm) real macOS UI E2E with SmolLM2-135M",
    ),
    HardwareSuite(
        name="ui-full-surface",
        task="test:studio-ui:full-surface",
        platforms=("darwin",),
        profiles=("fast", "macos-ui", "all"),
        invariants=("INV-UI-01",),
        description="Full-surface 10-page real macOS UI E2E using local stubs (zero external downloads)",
    ),
    HardwareSuite(
        name="ui-remote-node",
        task="test:studio-ui:remote-node",
        platforms=("darwin",),
        profiles=("fast", "macos-ui", "all"),
        invariants=("INV-NODE-01", "INV-NODE-02"),
        description="Loopback remote-machine real macOS UI E2E (pairing, services, chat, rename, unpair)",
    ),
    HardwareSuite(
        name="ui-pairing-expiry",
        task="test:studio-ui:pairing-expiry",
        platforms=("darwin",),
        profiles=("macos-ui", "all"),
        invariants=("INV-NODE-02",),
        description="Real macOS UI E2E observing 5-minute idle pairing expiry and refresh",
    ),
    HardwareSuite(
        name="ui-engines",
        task="test:studio-ui:engines",
        platforms=("darwin",),
        profiles=("heavy", "all"),
        invariants=("INV-ENG-01", "INV-DL-02"),
        description="Real macOS UI E2E verifying one-click upgrade and execution across all local engines",
    ),
    HardwareSuite(
        name="polystrata-e2e",
        task="test:studio:e2e:polystrata",
        platforms=("darwin", "linux", "windows"),
        profiles=("heavy", "all"),
        invariants=("INV-ENG-02",),
        description="Real-machine PolyStrata 4-stage lifecycle E2E using local assets",
    ),
    HardwareSuite(
        name="bonsai-e2e",
        task="test:studio:e2e:bonsai",
        platforms=("darwin", "linux", "windows"),
        profiles=("heavy", "all"),
        invariants=("INV-ENG-02",),
        description="Real-machine Bonsai 2.5 27B lifecycle E2E using local assets",
    ),
    HardwareSuite(
        name="ui-polystrata",
        task="test:studio-ui:polystrata",
        platforms=("darwin",),
        profiles=("heavy", "all"),
        invariants=("INV-ENG-02",),
        description="Real macOS window UI E2E with local PolyStrata assets",
    ),
    HardwareSuite(
        name="ui-bonsai",
        task="test:studio-ui:bonsai",
        platforms=("darwin",),
        profiles=("heavy", "all"),
        invariants=("INV-ENG-02",),
        description="Real macOS window UI E2E with local Bonsai 2.5 27B assets",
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
        f"L2 hardware suites (host platform: {current_platform}):",
        f"  {'SUITE':<20} {'STATUS':<11} {'PROFILES':<22} {'MISE TASK':<30} DESCRIPTION",
    ]
    for suite in SUITES:
        status = "supported" if current_platform in suite.platforms else "other-os"
        profs = ",".join(suite.profiles)
        lines.append(
            f"  {suite.name:<20} {status:<11} {profs:<22} {suite.task:<30} {suite.description}"
        )
    lines.append(
        "\nMulti-node physical machine orchestration (macOS / Linux / Windows): "
        "see .agents/skills/multi-platform-e2e/SKILL.md"
    )
    return "\n".join(lines)


def _run_mise_task(task: str) -> int:
    result = subprocess.run(["mise", "run", task], cwd=ROOT, check=False)
    return int(result.returncode)


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description="Run opt-in L2 real-hardware InferYard regression suites."
    )
    parser.add_argument(
        "--profile",
        choices=PROFILES,
        default="fast",
        help="Suite bundle to run when --only is omitted (default: fast)",
    )
    parser.add_argument(
        "--only",
        action="append",
        default=[],
        metavar="SUITE[,SUITE...]",
        help="Run specific suite name(s); overrides --profile",
    )
    parser.add_argument(
        "--list",
        action="store_true",
        help="List all L2 hardware suites and exit",
    )
    parser.add_argument(
        "--dry-run",
        action="store_true",
        help="Print exact mise commands for selected suites without executing",
    )
    parser.add_argument(
        "--keep-going",
        action="store_true",
        help="Continue executing remaining suites if one fails",
    )
    return parser


def main(
    argv: Sequence[str] | None = None,
    *,
    host_platform: str | None = None,
    runner: Callable[[str], int] = _run_mise_task,
) -> int:
    parser = build_parser()
    args = parser.parse_args(list(argv) if argv is not None else None)
    current_platform = normalize_platform(host_platform)

    if args.list:
        print(format_suite_table(current_platform))
        return 0

    try:
        selected, skipped = select_suites(args.profile, args.only, current_platform)
    except ValueError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 2

    if skipped:
        skipped_names = ", ".join(suite.name for suite in skipped)
        print(f"Skipping suites unsupported on {current_platform}: {skipped_names}")

    if not selected:
        print(f"No compatible hardware suites selected for platform '{current_platform}'.")
        return 0

    if args.dry_run:
        for suite in selected:
            print(f"[dry-run] {suite.name}: mise run {suite.task}")
        return 0

    failures = 0
    results: list[tuple[str, int, float]] = []
    for suite in selected:
        print(f"\n==> [{suite.name}] mise run {suite.task}", flush=True)
        started = time.perf_counter()
        rc = runner(suite.task)
        elapsed = time.perf_counter() - started
        results.append((suite.name, rc, elapsed))
        if rc != 0:
            failures += 1
            if not args.keep_going:
                break

    print("\nL2 hardware regression summary:")
    for name, rc, elapsed in results:
        label = "PASS" if rc == 0 else f"FAIL (exit {rc})"
        print(f"  {name:<20} {label:<14} {elapsed:6.1f}s")

    return 1 if failures else 0


if __name__ == "__main__":
    raise SystemExit(main())
