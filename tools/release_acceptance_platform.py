"""Run the release checks with explicit packaged executables in a fresh directory."""

from __future__ import annotations

import json
import os
import shutil
import subprocess
import sys
import tempfile
from collections.abc import Mapping
from dataclasses import dataclass, replace
from pathlib import Path
from typing import TYPE_CHECKING

from release_acceptance_assets import (
    ROOT, PackageEvidence, Programs, candidate_sums, common, expected_package, native_target, open_package, require, sealed_package,
)
from release_candidate import sha256_file
import release_r2_smoke

if TYPE_CHECKING:
    from release_identity import CandidateRef

UI = ROOT / "studio/tests/ui"
sys.path.insert(0, str(UI))
import run_engines
import run_full_surface
import run_release
import run_remote_node
import smoke_common
import smoke_linux_atspi
import smoke_windows_uia
from ui_runner_common import load_json_dict, snapshot_dir_state

SMOKES = {
    "windows-amd64": (smoke_windows_uia.SUITE_NAME, "win32", "uia", "smoke_windows_uia.py"),
    "linux-amd64": (smoke_linux_atspi.SUITE_NAME, "linux", "atspi", "smoke_linux_atspi.py"),
}
XCTEST = {
    "engines-real-lightweight": ("run_engines.py", run_engines.PASS_MARKER),
    "release": ("run_release.py", run_release.PASS_MARKER),
    "full-surface": ("run_full_surface.py", run_full_surface.PASS_MARKER),
    run_remote_node.SUITE_NAME: ("run_remote_node.py", run_remote_node.PASS_MARKER),
}


@dataclass(frozen=True)
class PlatformEvidence:
    candidate: CandidateRef
    package: PackageEvidence
    commands: tuple[tuple[str, int], ...]
    reports: tuple[tuple[str, str], ...]


def cli_plan() -> dict[str, tuple[str, int, list[str]]]:
    return {
        "version": ("cli", 0, ["--version"]),
        "versions": ("cli", 0, ["--versions"]),
        "schema": ("cli", 0, ["--schema", "studio_report"]),
        "bundles": ("cli", 0, ["bundles", "verify"]),
        "device": ("cli", 0, ["device-check"]),
        "init": ("cli", 0, ["init", "--out", "new-workspace"]),
        "feedback": ("cli", 0, ["feedback", "--dry-run", "--title", "release-gate-ci", "--body", "zero-pollution", "--category", "bug"]),
        "daemon": ("daemon", 0, ["--version", "--no-autostart"]),
        "help": ("studio", 0, ["--help"]),
        "debug": ("studio", 2, ["--debug-ui"]),
        "join": ("daemon", 2, ["node", "join", "123-456", "--tsnet", "--state-dir", "join", "--no-autostart"]),
    }


def _commands(programs: Programs, version: str, target: str, work: Path) -> tuple[tuple[str, int], ...]:
    isolated = smoke_common.build_isolated_env(work, extra_env={"INFERYARD_SKIP_USER_PATH_MUTATION": "1"})
    results: list[tuple[str, int]] = []
    for name, (tool, expected, args) in cli_plan().items():
        binary = {"studio": programs.studio, "cli": programs.cli, "daemon": programs.daemon}[tool]
        proc = subprocess.run([str(binary), *args], cwd=work, env=isolated.env, capture_output=True,
                              text=True, encoding="utf-8", timeout=120, check=False)
        require(proc.returncode == expected, f"{name} exited {proc.returncode}, expected {expected}")
        output = proc.stdout + proc.stderr
        if name == "versions":
            info = json.loads(proc.stdout)
            require(info.get("tool_version") == version and (info.get("os"), info.get("arch")) == common.GOOS_GOARCH[target],
                    "unexpected CLI version or architecture")
        elif name in ("version", "daemon"):
            label = "inferyard" if name == "version" else "inferyardd"
            require(proc.stdout.split()[:2] == [label, version], f"unexpected {label} version")
        elif name == "help":
            require(bool(output.strip()) and "--debug-ui" not in output, "unexpected release help")
        elif name == "join":
            require("--tsnet pairing requires --hub" in output, "missing tsnet join validation")
        results.append((name, proc.returncode))
    return tuple(results)


def positive(value: common.JsonData) -> bool:
    return type(value) is int and value > 0


def _smoke_report(path: Path, binary: Path, target: str) -> tuple[str, str]:
    suite, system, mode, _ = SMOKES[target]
    doc = load_json_dict(path)
    expected = {"suite": suite, "platform": system, "status": "passed", "exit_code": 0,
                "binary": str(binary), "accessibility_mode": mode, "locale": smoke_common.DEFAULT_LOCALE,
                "host_inferyard_unchanged": True, "leftover_pids": [], "leaked_i18n_keys": [], "reason": ""}
    for key, value in expected.items():
        require(type(doc.get(key)) is type(value) and doc[key] == value, f"{suite}: invalid {key}")
    plan = smoke_common.smoke_navigation_plan()
    ids = [plan.landing_page_id, *(step.page_id for step in plan.steps)]
    require(positive(doc.get("accessible_node_count")) and doc.get("pages_visited") == ids, "missing page visit")
    pages = doc.get("pages")
    if not isinstance(pages, list) or len(pages) != len(ids):
        raise ValueError("missing page results")
    for page, name in zip(pages, ids, strict=True):
        require(isinstance(page, dict) and page.get("page") == name and page.get("ok") is True
                and positive(page.get("control_count")) and page.get("missing_markers") == []
                and page.get("errors") == [] and page.get("leaked_i18n_keys") == [], f"invalid page: {name}")
    return suite, sha256_file(path)


def _xctest_report(output: Path, suite: str, app: Path) -> tuple[str, str]:
    path = output / "run.json"
    doc = load_json_dict(path)
    require(doc.get("app") == str(app) and doc.get("suite") == suite and type(doc.get("exit_code")) is int
            and doc["exit_code"] == 0, f"invalid {suite} result")
    log = (output / "xcodebuild.log").read_text(encoding="utf-8", errors="replace")
    require(XCTEST[suite][1] in log and (output / "Results.xcresult").is_dir(), f"missing XCTest: {suite}")
    if suite == "engines-real-lightweight":
        require(load_json_dict(output / "studio.json").get("schema_version") == 3, "missing engine report")
        require(doc.get("engines") == list(run_engines.LIGHTWEIGHT_ENGINES) and doc.get("upgrade_errors") == []
                and doc.get("report") == str(output / "studio.json"), "incomplete engine run")
    elif suite == "full-surface":
        receipts = doc.get("stub_receipts")
        require(isinstance(receipts, dict) and all(positive(receipts.get(k)) for k in run_full_surface.REQUIRED_RECEIPTS),
                "missing full-surface receipts")
    elif suite == run_remote_node.SUITE_NAME:
        require(doc.get("daemon") == str(app / "Contents/MacOS/inferyardd"), "unexpected loopback daemon")
    return suite, sha256_file(path)


def _mac_reports(programs: Programs, work: Path) -> tuple[tuple[str, str], ...]:
    app = programs.studio.parents[2]
    e2e = work / "e2e"
    args = {"engines-real-lightweight": ["--lightweight", "--cli", str(programs.cli), "--cache-dir", str(work / "cache")],
            "release": ["--e2e-root", str(e2e)], "full-surface": [],
            run_remote_node.SUITE_NAME: ["--inferyardd", str(programs.daemon)]}
    reports: list[tuple[str, str]] = []
    for suite, (script, _) in XCTEST.items():
        dest = work / suite
        subprocess.run([sys.executable, str(UI / script), "--app", str(app), "--output-root", str(dest), *args[suite]],
                       cwd=ROOT / "studio", check=True)
        output, = dest.glob("run-*")
        reports.append(_xctest_report(output, suite, app))
        if suite == "engines-real-lightweight":
            real = e2e / "workspace/reports/engines/studio.json"
            real.parent.mkdir(parents=True)
            shutil.copyfile(output / "studio.json", real)
        if suite == "release":
            require(load_json_dict(output / "run.json").get("report") == str(e2e / "workspace/reports/engines/studio.json"),
                    "production UI used a different report")
    mirror = release_r2_smoke.run_smoke(engines_only=True, expected_verified_json=ROOT / "engines/verified.json")
    require(mirror["status"] == release_r2_smoke.STATUS_PASS and mirror["engines_checked"] is True
            and mirror["verified_engines_checked"] is True and bool(mirror["checked_engine_assets"]), "engine mirror incomplete")
    reports.append(("engines-r2-smoke", common.sha(json.dumps(mirror, sort_keys=True).encode())))
    return tuple(reports)


def _require_clean_processes(work: Path) -> None:
    ps = subprocess.run(["ps", "-axww", "-o", "command="], check=True, capture_output=True, text=True)
    require(bool(ps.stdout.strip()) and str(work) not in ps.stdout, "acceptance processes remain or inventory missing")


def host_snapshot() -> dict[str, dict[str, str] | None]:
    paths = [Path.home() / ".inferyard"]
    state: dict[str, dict[str, str] | None] = {}
    if sys.platform == "linux":
        paths.append(Path(os.environ.get("XDG_CONFIG_HOME", Path.home() / ".config")) / "systemd/user")
    if sys.platform == "win32":
        import winreg

        paths.append(Path(os.environ["LOCALAPPDATA"]) / "InferYard")
        try:
            with winreg.OpenKey(winreg.HKEY_CURRENT_USER, r"Software\Microsoft\Windows\CurrentVersion\Run") as key:
                value, kind = winreg.QueryValueEx(key, "InferYardAgent")
            state["InferYardAgent"] = {str(kind): str(value)}
        except FileNotFoundError:
            state["InferYardAgent"] = None
    for path in paths:
        state[str(path)] = snapshot_dir_state(path) if path.is_dir() else None
    return state


def measure_platform(candidate: CandidateRef, assets: Path, checksums: bytes,
                     receipt: Mapping[str, common.JsonData] | None = None, *, team: str = "") -> PlatformEvidence:
    sums = candidate_sums(candidate, checksums)
    target = native_target()
    expected = sealed_package(candidate, target, sums, team)
    if receipt is not None:
        raw = expected_package(candidate.build.source, target, sums, receipt, team)
        require(replace(raw, app_sha256=expected.app_sha256) == expected, "package receipt differs from sealed candidate")
    before = host_snapshot()
    with tempfile.TemporaryDirectory(prefix="studio-acceptance-") as tmp:
        work = Path(tmp).resolve()
        assets = assets.resolve()
        with open_package(assets, work, candidate.build.source, expected) as programs:
            daemon = assets / expected.standalone[1][0] if target == "darwin-arm64" else programs.daemon
            commands = _commands(Programs(programs.studio, programs.cli, daemon), candidate.build.source.version, target, work / "cli")
            if target in SMOKES:
                out = work / "ui"
                subprocess.run([sys.executable, str(UI / SMOKES[target][3]), "--binary", str(programs.studio),
                                "--out-dir", str(out)], env={**os.environ, "GIO_USE_VFS": "local",
                                                           "INFERYARD_SKIP_USER_PATH_MUTATION": "1"}, check=True)
                reports = (_smoke_report(out / "run.json", programs.studio, target),)
            else:
                reports = _mac_reports(programs, work)
            if target != "windows-amd64":
                _require_clean_processes(work)
    require(before == host_snapshot(), "host state changed")
    return PlatformEvidence(candidate, expected, commands, reports)
