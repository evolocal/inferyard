#!/usr/bin/env python3
"""Opt-in L4 real-hardware regression suite orchestrator (`mise run regress:hardware`)."""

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

ROOT = Path(__file__).resolve().parents[1]
PLATFORMS = ("darwin", "linux", "windows")
PROFILES = ("fast", "macos-ui", "cross-os", "release-gate", "post-release", "engine-gate", "heavy", "all")

EXIT_SKIPPED_BUSY, EXIT_SKIPPED_OFFLINE = 75, 76
STATUS_PASS, STATUS_FAIL = "PASS", "FAIL"
STATUS_SKIPPED_BUSY, STATUS_SKIPPED_OFFLINE, STATUS_SKIPPED_OS = "SKIPPED_BUSY", "SKIPPED_OFFLINE", "SKIPPED_OS"

type JsonData = str | int | float | bool | None | list[JsonData] | dict[str, JsonData]


@dataclass(frozen=True)
class HardwareSuite:
    name: str
    task: str
    platforms: tuple[str, ...]
    profiles: tuple[str, ...]
    invariants: tuple[str, ...]
    description: str


SUITES: tuple[HardwareSuite, ...] = (
    HardwareSuite("lan-e2e", "test:studio:e2e:lan", PLATFORMS, ("cross-os", "all"), ("INV-NODE-05",), "Cross-host LAN zero-IP broadcast and Hyper-V interface E2E"),
    HardwareSuite("ui-engines-ci", "test:studio-ui:engines:ci", ("darwin",), ("fast", "macos-ui", "release-gate", "all"), ("INV-ENG-01", "INV-DL-02"), "Lightweight 3-engine (llama-cpp, mlx-lm, vllm) real macOS UI E2E with EvoLocal tiny Qwen3 models"),
    HardwareSuite("ui-full-surface", "test:studio-ui:full-surface", ("darwin",), ("fast", "macos-ui", "release-gate", "all"), ("INV-UI-01",), "Full-surface 10-page real macOS UI E2E using local stubs (zero external downloads)"),
    HardwareSuite("ui-remote-node", "test:studio-ui:remote-node", ("darwin",), ("fast", "macos-ui", "release-gate", "all"), ("INV-NODE-01", "INV-NODE-02"), "Loopback remote-machine real macOS UI E2E (pairing, services, chat, rename, unpair)"),
    HardwareSuite("ui-smoke-windows", "test:studio-ui:smoke:windows", ("windows",), ("fast", "release-gate", "all"), ("INV-UI-02",), "Real Windows Studio UI smoke test"),
    HardwareSuite("ui-smoke-linux", "test:studio-ui:smoke:linux", ("linux",), ("fast", "release-gate", "all"), ("INV-UI-03",), "Real Linux Studio UI smoke test"),
    HardwareSuite("remote-linux-real", "test:studio:e2e:linux-real", ("darwin", "linux"), ("cross-os", "all"), ("INV-NODE-03", "INV-ENG-03"), "Cross-OS real Linux remote-node pairing, engine, and inference E2E"),
    HardwareSuite("remote-windows-real", "test:studio:e2e:windows-real", ("darwin", "windows"), ("cross-os", "all"), ("INV-NODE-04", "INV-ENG-04"), "Cross-OS real Windows remote-node pairing, engine, and inference E2E"),
    HardwareSuite("remote-tsnet-real", "test:studio:e2e:tsnet", PLATFORMS, ("cross-os", "all"), ("INV-NODE-06",), "Cross-network embedded Tailscale (tsnet) pairing, RPC, and tunnel E2E"),
    HardwareSuite("engines-r2-smoke", "test:engines:r2-smoke", PLATFORMS, ("release-gate", "post-release", "all"), ("INV-DL-02",), "Published R2 Tier 2 engine mirror manifest and blob reachability verification"),
    HardwareSuite("engine-gate", "test:engine-gate:local", PLATFORMS, ("engine-gate", "all"), ("INV-ENG-05",), "Real-hardware 5-stage integration gate across all host-compatible engines"),
    HardwareSuite("release-r2-smoke", "test:release:r2-smoke", PLATFORMS, ("post-release", "all"), ("INV-REL-01",), "Published R2 release manifest, checksums, assets, and installer smoke verification"),
    HardwareSuite("ui-pairing-expiry", "test:studio-ui:pairing-expiry", ("darwin",), ("macos-ui", "all"), ("INV-NODE-02",), "Real macOS UI E2E observing 5-minute idle pairing expiry and refresh"),
    HardwareSuite("ui-engines", "test:studio-ui:engines", ("darwin",), ("heavy", "all"), ("INV-ENG-01", "INV-DL-02"), "Real macOS UI E2E verifying one-click upgrade and execution across all local engines"),
    HardwareSuite("polystrata-e2e", "test:studio:e2e:polystrata", PLATFORMS, ("heavy", "all"), ("INV-ENG-02",), "Real-machine PolyStrata 4-stage lifecycle E2E using local assets"),
    HardwareSuite("bonsai-e2e", "test:studio:e2e:bonsai", PLATFORMS, ("heavy", "all"), ("INV-ENG-02",), "Real-machine Bonsai 2.5 27B lifecycle E2E using local assets"),
    HardwareSuite("ui-polystrata", "test:studio-ui:polystrata", ("darwin",), ("heavy", "all"), ("INV-ENG-02",), "Real macOS window UI E2E with local PolyStrata assets"),
    HardwareSuite("ui-bonsai", "test:studio-ui:bonsai", ("darwin",), ("heavy", "all"), ("INV-ENG-02",), "Real macOS window UI E2E with local Bonsai 2.5 27B assets"),
)
SUITE_BY_NAME: dict[str, HardwareSuite] = {s.name: s for s in SUITES}


def normalize_platform(raw: str | None = None) -> str:
    val = (raw if raw is not None else platform.system()).strip().lower()
    if val.startswith("darwin") or val == "macos":
        return "darwin"
    if val.startswith("linux"):
        return "linux"
    if val.startswith("win"):
        return "windows"
    return val or "unknown"


def classify_exit_code(exit_code: int) -> str:
    return {0: STATUS_PASS, EXIT_SKIPPED_BUSY: STATUS_SKIPPED_BUSY, EXIT_SKIPPED_OFFLINE: STATUS_SKIPPED_OFFLINE}.get(exit_code, STATUS_FAIL)


def _parse_only(values: Sequence[str]) -> list[str]:
    return list(dict.fromkeys(name for raw in values for part in raw.split(",") if (name := part.strip())))


def select_suites(profile: str, only: Sequence[str] | None, current_platform: str) -> tuple[list[HardwareSuite], list[HardwareSuite]]:
    if only:
        requested = _parse_only(only)
        if not requested:
            raise ValueError("--only requires at least one suite name")
        if unknown := [n for n in requested if n not in SUITE_BY_NAME]:
            raise ValueError(f"Unknown hardware suite(s): {', '.join(unknown)}. Valid: {', '.join(SUITE_BY_NAME)}")
        selected: list[HardwareSuite] = []
        for name in requested:
            suite = SUITE_BY_NAME[name]
            if current_platform not in suite.platforms:
                raise ValueError(f"Suite '{suite.name}' requires platform ({', '.join(suite.platforms)}); current platform is '{current_platform}'")
            selected.append(suite)
        return selected, []
    if profile not in PROFILES:
        raise ValueError(f"Unknown profile '{profile}'. Valid: {', '.join(PROFILES)}")
    matched = [s for s in SUITES if profile in s.profiles]
    return [s for s in matched if current_platform in s.platforms], [s for s in matched if current_platform not in s.platforms]


def format_suite_table(current_platform: str) -> str:
    rows = [
        f"L4 hardware suites (host platform: {current_platform}):",
        f"  {'SUITE':<20} {'STATUS':<11} {'PROFILES':<32} {'MISE TASK':<30} DESCRIPTION",
        *(
            f"  {s.name:<20} {'supported' if current_platform in s.platforms else 'other-os':<11} {','.join(s.profiles):<32} {s.task:<30} {s.description}"
            for s in SUITES
        ),
        "\nMulti-node physical machine orchestration (macOS / Linux / Windows): see .agents/skills/multi-platform-e2e/SKILL.md",
    ]
    return "\n".join(rows)


def build_summary(
    *, current_platform: str, profile: str, only: list[str], strict_skips: bool,
    executed: list[dict[str, JsonData]], skipped_os: list[HardwareSuite],
) -> dict[str, JsonData]:
    skipped_recs: list[dict[str, JsonData]] = [
        {"name": s.name, "task": s.task, "status": STATUS_SKIPPED_OS, "exit_code": None, "elapsed_seconds": 0.0}
        for s in skipped_os
    ]
    all_recs = [*executed, *skipped_recs]
    counts: dict[str, JsonData] = {
        "pass": sum(r["status"] == STATUS_PASS for r in all_recs),
        "fail": sum(r["status"] == STATUS_FAIL for r in all_recs),
        "skipped_busy": sum(r["status"] == STATUS_SKIPPED_BUSY for r in all_recs),
        "skipped_offline": sum(r["status"] == STATUS_SKIPPED_OFFLINE for r in all_recs),
        "skipped_os": len(skipped_recs),
    }
    return {
        "schema_version": 1,
        "host": {"platform": current_platform, "arch": platform.machine(), "hostname": socket.gethostname(), "timestamp": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")},
        "profile": profile, "only": list(only), "strict_skips": strict_skips, "counts": counts, "suites": list(all_recs),
    }


def _run_mise_task(task: str) -> int:
    return int(subprocess.run(["mise", "run", task], cwd=ROOT, check=False).returncode)


def _write_summary(path: Path | None, summary: dict[str, JsonData]) -> None:
    if path is not None:
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(json.dumps(summary, indent=2) + "\n", encoding="utf-8")


def main(
    argv: Sequence[str] | None = None, *, host_platform: str | None = None, runner: Callable[[str], int] = _run_mise_task
) -> int:
    p = argparse.ArgumentParser(description="Run opt-in L4 real-hardware InferYard regression suites.")
    p.add_argument("--profile", choices=PROFILES, default="fast", help="Suite bundle when --only is omitted")
    p.add_argument("--only", action="append", default=[], metavar="SUITE[,SUITE...]", help="Specific suite(s)")
    p.add_argument("--list", action="store_true", help="List all L4 hardware suites and exit")
    p.add_argument("--dry-run", action="store_true", help="Print mise commands without executing")
    p.add_argument("--keep-going", action="store_true", help="Continue running remaining suites on failure")
    p.add_argument("--summary-json", type=Path, default=None, help="Write four-state JSON summary path")
    p.add_argument("--strict-skips", action="store_true", help="Treat SKIPPED_BUSY (75) / SKIPPED_OFFLINE (76) as failure")
    p.add_argument("--platform", choices=PLATFORMS, default=None, help="Override host platform for planning")
    args = p.parse_args(list(argv) if argv is not None else None)
    cur_plat = normalize_platform(args.platform if args.platform is not None else host_platform)
    if args.list:
        print(format_suite_table(cur_plat))
        return 0
    try:
        selected, skipped = select_suites(args.profile, args.only, cur_plat)
    except ValueError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 2
    only_names = _parse_only(args.only) if args.only else []
    if skipped:
        print(f"Skipping suites unsupported on {cur_plat}: {', '.join(s.name for s in skipped)}")
    if not selected:
        print(f"No compatible hardware suites selected for platform '{cur_plat}'.")
        _write_summary(args.summary_json, build_summary(current_platform=cur_plat, profile=args.profile, only=only_names, strict_skips=bool(args.strict_skips), executed=[], skipped_os=skipped))
        return 0
    if args.dry_run:
        for s in selected:
            print(f"[dry-run] {s.name}: mise run {s.task}")
        return 0
    executed: list[dict[str, JsonData]] = []
    for s in selected:
        print(f"\n==> [{s.name}] mise run {s.task}", flush=True)
        started = time.perf_counter()
        rc = runner(s.task)
        status = classify_exit_code(rc)
        executed.append({"name": s.name, "task": s.task, "status": status, "exit_code": rc, "elapsed_seconds": round(time.perf_counter() - started, 3)})
        if status == STATUS_FAIL and not args.keep_going:
            break
    summary = build_summary(current_platform=cur_plat, profile=args.profile, only=only_names, strict_skips=bool(args.strict_skips), executed=executed, skipped_os=skipped)
    _write_summary(args.summary_json, summary)
    print("\nL4 hardware regression summary:")
    for rec in executed:
        lbl = str(rec["status"]) if rec["status"] == STATUS_PASS else f"{rec['status']} (exit {rec['exit_code']})"
        print(f"  {str(rec['name']):<20} {lbl:<26} {float(rec['elapsed_seconds'] or 0):6.1f}s")
    counts = summary["counts"]
    assert isinstance(counts, dict)
    if int(counts["fail"] or 0) > 0:
        return 1
    if args.strict_skips and (int(counts["skipped_busy"] or 0) > 0 or int(counts["skipped_offline"] or 0) > 0):
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
