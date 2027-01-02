#!/usr/bin/env python3
"""Standalone per-platform native package, CLI, and UI acceptance runner (opt-in)."""

from __future__ import annotations

import argparse
import json
import os
import platform
import plistlib
import shutil
import subprocess
import sys
import tarfile
import tempfile
import time
from collections.abc import Iterator
from contextlib import contextmanager
from dataclasses import dataclass
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
TOOLS_DIR = ROOT / "tools"
UI_DIR = ROOT / "studio/tests/ui"
for _p in (str(ROOT / "studio/scripts"), str(TOOLS_DIR), str(UI_DIR)):
    if _p not in sys.path:
        sys.path.insert(0, _p)

import macos_sign
import release_common as common
from release_host_lock import check_host_lock
from release_manifest import sha256_file
import run_engines
import run_full_surface
import run_release
import run_remote_node
import smoke_common
import smoke_linux_atspi
import smoke_windows_uia
from ui_runner_common import load_json_dict, run_build_only, snapshot_dir_state

SMOKES = {
    "windows-amd64": (smoke_windows_uia.SUITE_NAME, "win32", "uia", "smoke_windows_uia.py"),
    "linux-amd64": (smoke_linux_atspi.SUITE_NAME, "linux", "atspi", "smoke_linux_atspi.py"),
}
XCTEST = (
    ("engines-real-lightweight", "run_engines.py", run_engines.PASS_MARKER),
    ("release", "run_release.py", run_release.PASS_MARKER),
    ("full-surface", "run_full_surface.py", run_full_surface.PASS_MARKER),
    (run_remote_node.SUITE_NAME, "run_remote_node.py", run_remote_node.PASS_MARKER),
)
DEFAULT_MACOS_CACHE_ROOT = Path(".cache/inferyard-ci")
DEFAULT_MACOS_DERIVED_DATA = DEFAULT_MACOS_CACHE_ROOT / "ui-derived-data"
DEFAULT_MACOS_ENGINE_CACHE = DEFAULT_MACOS_CACHE_ROOT / "engines-ui-cache"
_DIAGNOSTIC_FILES = ("run.json", "xcodebuild.log", "studio.json", "stub-receipts.json")
_DIAGNOSTIC_DIRS = ("Results.xcresult", "screenshots")


@dataclass(frozen=True)
class Programs:
    studio: Path
    cli: Path
    daemon: Path


def _require(condition: bool, message: str) -> None:
    if not condition:
        raise RuntimeError(message)


def native_target() -> str:
    os_name = {"darwin": "darwin", "linux": "linux", "win32": "windows"}[sys.platform]
    machine = platform.machine().lower()
    arch = {"x86_64": "amd64", "aarch64": "arm64"}.get(machine, machine)
    target = f"{os_name}-{arch}"
    _require(target in common.TARGETS, f"unsupported Studio platform: {target}")
    return target


def standalone_names(version: str, target: str) -> tuple[str, ...]:
    targets = (target, "darwin-amd64") if target == "darwin-arm64" else (target,)
    ext = ".exe" if target == "windows-amd64" else ""
    return tuple(f"{name}-v{version}-{arch}{ext}" for arch in targets for name in ("inferyard", "inferyardd"))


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


def _windows_state(install: Path, *, installed: bool) -> str:
    command = r"""
$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
foreach ($folder in 'Programs','CommonPrograms') {
  $menu = Join-Path ([Environment]::GetFolderPath($folder)) 'InferYard Studio'
  if (Test-Path -LiteralPath $menu) { throw 'Unexpected Start Menu entry' }
}
$key = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Uninstall\InferYard Studio_is1'
if (Test-Path -LiteralPath $key) { (Get-ItemProperty -LiteralPath $key -Name InstallLocation).InstallLocation }
else { '-' }
[Environment]::GetEnvironmentVariable('Path','User')
"""
    result = subprocess.run(
        ["powershell.exe", "-NoProfile", "-NonInteractive", "-Command", command],
        capture_output=True, text=True, encoding="utf-8", check=True,
    )
    location, _, user_path = result.stdout.partition("\n")
    _require(Path(location) == install if installed else location == "-", "unexpected uninstall registration")
    return user_path


def _detach_macos_dmg(mount: Path) -> None:
    last_err = ""
    for attempt in range(5):
        res = subprocess.run(["hdiutil", "detach", str(mount)], capture_output=True, text=True, check=False)
        if res.returncode == 0 or not mount.exists():
            return
        last_err = (res.stderr or res.stdout or f"exit {res.returncode}").strip()
        if attempt < 4:
            time.sleep(1.0)
    forced = subprocess.run(["hdiutil", "detach", "-force", str(mount)], capture_output=True, text=True, check=False)
    if forced.returncode != 0 and mount.exists():
        raise RuntimeError(f"failed to detach DMG {mount}: {forced.stderr.strip() or last_err}")


@contextmanager
def open_package(assets: Path, work: Path, *, version: str, target: str, apple_team_id: str = "") -> Iterator[Programs]:
    archive = assets / common.archive_name(version, target)
    _require(archive.is_file(), f"missing archive: {archive}")
    if target == "windows-amd64":
        install = work / "installed"
        before = _windows_state(install, installed=False)
        flags = ["/VERYSILENT", "/SUPPRESSMSGBOXES", "/NORESTART"]
        uninstaller = install / "unins000.exe"
        primary_err: BaseException | None = None
        try:
            subprocess.run([str(archive), "/SP-", *flags, "/NOICONS", "/TASKS=!addtopath", f"/DIR={install}"], check=True)
            _require(_windows_state(install, installed=True) == before, "installer changed PATH")
            _require(uninstaller.is_file(), "missing uninstaller")
            yield Programs(
                install / common.executable_name(target),
                install / common.packaged_cli_relpath(target),
                install / common.packaged_daemon_relpath(target),
            )
        except BaseException as exc:
            primary_err = exc
            raise
        finally:
            if uninstaller.is_file():
                subprocess.run([str(uninstaller), *flags], check=(primary_err is None))
            deadline = time.monotonic() + 30
            while time.monotonic() < deadline:
                if not install.exists():
                    try:
                        if _windows_state(install, installed=False) == before:
                            break
                    except RuntimeError:
                        pass
                time.sleep(0.2)
            if primary_err is None:
                _require(not install.exists(), "installer residue")
                _require(_windows_state(install, installed=False) == before, "uninstaller changed PATH")
    elif target == "darwin-arm64":
        mount = work / "mounted"
        subprocess.run(["hdiutil", "attach", "-readonly", "-nobrowse", "-mountpoint", str(mount), str(archive)], check=True)
        primary_err = None
        try:
            app = mount / "InferYard Studio.app"
            programs = Programs(
                app / "Contents/MacOS" / common.executable_name(target),
                mount / common.packaged_cli_relpath(target),
                mount / common.packaged_daemon_relpath(target),
            )
            with (app / "Contents/Info.plist").open("rb") as stream:
                metadata = plistlib.load(stream)
            _require(
                metadata.get("CFBundleExecutable") == programs.studio.name
                and metadata.get("CFBundleShortVersionString") == version,
                "unexpected DMG app executable or version",
            )
            if apple_team_id.strip():
                standalone = [assets / n for n in standalone_names(version, target)]
                for path in standalone:
                    _require(path.is_file(), f"missing standalone binary: {path.name}")
                macos_sign.verify_signed_artifacts(
                    dmg_path=archive, app_path=app, team_id=apple_team_id.strip(),
                    cli_paths=[programs.cli, programs.daemon, *standalone],
                )
            yield programs
        except BaseException as exc:
            primary_err = exc
            raise
        finally:
            try:
                _detach_macos_dmg(mount)
            except RuntimeError:
                if primary_err is None:
                    raise
    else:
        extracted = work / "extracted"
        extracted.mkdir()
        with tarfile.open(archive, "r:gz") as bundle:
            for member in bundle:
                _require(member.isfile() or member.isdir(), "unexpected archive link or special file")
                bundle.extract(member, extracted, filter="data")
        base = extracted / archive.name.removesuffix(".tar.gz")
        yield Programs(
            base / common.executable_name(target),
            base / common.packaged_cli_relpath(target),
            base / common.packaged_daemon_relpath(target),
        )


def _run_cli_checks(programs: Programs, version: str, target: str, work: Path) -> None:
    isolated = smoke_common.build_isolated_env(work, extra_env={"INFERYARD_SKIP_USER_PATH_MUTATION": "1"})
    for name, (tool, expected, args) in cli_plan().items():
        binary = {"studio": programs.studio, "cli": programs.cli, "daemon": programs.daemon}[tool]
        proc = subprocess.run(
            [str(binary), *args], cwd=work, env=isolated.env,
            capture_output=True, text=True, encoding="utf-8", timeout=120, check=False,
        )
        _require(proc.returncode == expected, f"{name} exited {proc.returncode}, expected {expected}: {proc.stderr.strip()}")
        output = proc.stdout + proc.stderr
        if name == "versions":
            info = json.loads(proc.stdout)
            _require(
                info.get("tool_version") == version and (info.get("os"), info.get("arch")) == common.GOOS_GOARCH[target],
                "unexpected CLI version or architecture",
            )
        elif name in ("version", "daemon"):
            label = "inferyard" if name == "version" else "inferyardd"
            _require(proc.stdout.split()[:2] == [label, version], f"unexpected {label} version")
        elif name == "help":
            _require(bool(output.strip()) and "--debug-ui" not in output, "unexpected release help")
        elif name == "join":
            _require("--tsnet pairing requires --hub" in output, "missing tsnet join validation")


def _run_mac_ui(programs: Programs, work: Path, *, derived_data: Path, engine_cache_dir: Path) -> dict[str, str]:
    app = programs.studio.parents[2]
    derived_data.mkdir(parents=True, exist_ok=True)
    engine_cache_dir.mkdir(parents=True, exist_ok=True)
    rc = run_build_only(derived_data, label="Release acceptance UI", runner=subprocess.run)
    _require(rc == 0, f"xcodebuild build-for-testing failed with exit code {rc}")

    e2e = work / "e2e"
    extra_args = {
        "engines-real-lightweight": ["--lightweight", "--cli", str(programs.cli), "--cache-dir", str(engine_cache_dir)],
        "release": ["--e2e-root", str(e2e)],
        "full-surface": [],
        run_remote_node.SUITE_NAME: ["--inferyardd", str(programs.daemon)],
    }
    reports: dict[str, str] = {}
    for suite, script, marker in XCTEST:
        dest = work / suite
        subprocess.run(
            [
                sys.executable, str(UI_DIR / script),
                "--app", str(app),
                "--output-root", str(dest),
                "--derived-data", str(derived_data),
                "--test-without-building",
                *extra_args[suite],
            ],
            cwd=ROOT / "studio", check=True,
        )
        output, = dest.glob("run-*")
        doc = load_json_dict(output / "run.json")
        _require(doc.get("exit_code") == 0, f"XCTest {suite} failed: {doc}")
        log = (output / "xcodebuild.log").read_text(encoding="utf-8", errors="replace")
        _require(marker in log and (output / "Results.xcresult").is_dir(), f"missing XCTest pass marker: {suite}")
        if suite == "engines-real-lightweight":
            real = e2e / "workspace/reports/engines/studio.json"
            real.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(output / "studio.json", real)
        reports[suite] = sha256_file(output / "run.json")
    return reports


def host_snapshot() -> dict[str, dict[str, str] | None]:
    paths = [Path.home() / ".inferyard"]
    state: dict[str, dict[str, str] | None] = {}
    if sys.platform == "linux":
        xdg = os.environ.get("XDG_CONFIG_HOME", "").strip()
        paths.append((Path(xdg) if xdg else Path.home() / ".config") / "systemd/user")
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


def _collect_acceptance_diagnostics(work: Path, diagnostics_dir: Path) -> None:
    dst_root = diagnostics_dir.expanduser().resolve()
    dst_root.mkdir(parents=True, exist_ok=True)
    for suite, _, _ in XCTEST:
        suite_dir = work / suite
        if not suite_dir.is_dir():
            continue
        for run_dir in sorted(suite_dir.glob("run-*")):
            if not run_dir.is_dir():
                continue
            target_dir = dst_root / suite / run_dir.name
            for name in _DIAGNOSTIC_FILES:
                src = run_dir / name
                if src.is_file():
                    target_dir.mkdir(parents=True, exist_ok=True)
                    shutil.copy2(src, target_dir / name)
            for name in _DIAGNOSTIC_DIRS:
                src_dir = run_dir / name
                if src_dir.is_dir():
                    target_dir.mkdir(parents=True, exist_ok=True)
                    shutil.copytree(src_dir, target_dir / name, dirs_exist_ok=True)
    ui_dir = work / "ui"
    if ui_dir.is_dir():
        ui_dst = dst_root / "ui"
        for item in sorted(ui_dir.rglob("*")):
            if item.is_file() and item.suffix.lower() in (".json", ".log", ".png", ".txt"):
                rel = item.relative_to(ui_dir)
                out_file = ui_dst / rel
                out_file.parent.mkdir(parents=True, exist_ok=True)
                shutil.copy2(item, out_file)


def run_platform_acceptance(
    *,
    version: str,
    assets_dir: Path,
    target: str = "",
    apple_team_id: str = "",
    derived_data: Path | None = None,
    engine_cache_dir: Path | None = None,
    diagnostics_dir: Path | None = None,
) -> dict[str, str | dict[str, str]]:
    actual_target = native_target()
    if target:
        _require(target == actual_target, f"expected runner target {target}, running on {actual_target}")
    if (lock_reason := check_host_lock()) is not None:
        raise RuntimeError(f"Acceptance host is busy or unavailable: {lock_reason}")

    resolved_derived = (derived_data or (Path.home() / DEFAULT_MACOS_DERIVED_DATA)).expanduser().resolve()
    resolved_cache = (engine_cache_dir or (Path.home() / DEFAULT_MACOS_ENGINE_CACHE)).expanduser().resolve()
    before = host_snapshot()
    with tempfile.TemporaryDirectory(prefix="studio-acceptance-") as tmp:
        work = Path(tmp).resolve()
        try:
            with open_package(assets_dir.resolve(), work, version=version, target=actual_target, apple_team_id=apple_team_id) as programs:
                _run_cli_checks(programs, version, actual_target, work / "cli")
                if actual_target in SMOKES:
                    suite, _, _, script = SMOKES[actual_target]
                    out = work / "ui"
                    subprocess.run(
                        [sys.executable, str(UI_DIR / script), "--binary", str(programs.studio), "--out-dir", str(out)],
                        env={**os.environ, "GIO_USE_VFS": "local", "INFERYARD_SKIP_USER_PATH_MUTATION": "1"},
                        check=True,
                    )
                    doc = load_json_dict(out / "run.json")
                    _require(doc.get("status") == "passed" and doc.get("exit_code") == 0, f"{suite} failed: {doc}")
                    reports = {suite: sha256_file(out / "run.json")}
                else:
                    reports = _run_mac_ui(programs, work, derived_data=resolved_derived, engine_cache_dir=resolved_cache)
        finally:
            if diagnostics_dir is not None:
                _collect_acceptance_diagnostics(work, diagnostics_dir)
    _require(before == host_snapshot(), "host state changed during acceptance")
    return {"status": "PASS", "target": actual_target, "version": version, "reports": reports}


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--version", required=True)
    parser.add_argument("--assets-dir", type=Path, required=True)
    parser.add_argument("--target", default="")
    parser.add_argument("--apple-team-id", default=os.environ.get("APPLE_TEAM_ID", ""))
    parser.add_argument("--derived-data", type=Path, default=None)
    parser.add_argument("--engine-cache-dir", type=Path, default=None)
    parser.add_argument("--diagnostics-dir", type=Path, default=None)
    args = parser.parse_args(argv)
    try:
        summary = run_platform_acceptance(
            version=args.version, assets_dir=args.assets_dir, target=args.target,
            apple_team_id=args.apple_team_id, derived_data=args.derived_data,
            engine_cache_dir=args.engine_cache_dir, diagnostics_dir=args.diagnostics_dir,
        )
        print(json.dumps(summary, indent=2, sort_keys=True))
    except (RuntimeError, ValueError, subprocess.CalledProcessError) as exc:
        print(f"ERROR: {exc}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
