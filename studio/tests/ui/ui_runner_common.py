"""Shared helpers for macOS native UI test runners and isolated asset staging."""

from __future__ import annotations

import argparse
import json
import os
import plistlib
import shutil
import signal
import subprocess
import sys
import tempfile
import time
from collections.abc import Callable, Mapping, Sequence
from pathlib import Path
from typing import Protocol, TextIO, Union

UI_DIR = Path(__file__).resolve().parent
STUDIO_DIR = UI_DIR.parents[1]
REPO_ROOT = UI_DIR.parents[2]
_DESKTOP_ERRORS = (OSError, TypeError, ValueError, plistlib.InvalidFileException, subprocess.SubprocessError)
DESKTOP_UNAVAILABLE_EXIT_CODE = 75

JsonScalar = Union[str, int, float, bool, None]
JsonData = Union[JsonScalar, Sequence["JsonData"], Mapping[str, "JsonData"]]
StageDirSnapshot = tuple[str, Path, dict[str, str]]
StageFileSnapshot = tuple[str, Path, int, int]
StagePayload = dict[str, Union[str, list[str]]]
StageResult = tuple[StagePayload, list[StageDirSnapshot], list[StageFileSnapshot]]


class CommandResult(Protocol):
    returncode: int


class CommandRunner(Protocol):
    def __call__(
        self,
        command: list[str],
        /,
        *,
        stdout: TextIO,
        stderr: int,
        check: bool,
        env: dict[str, str],
    ) -> CommandResult: ...


def require_unlocked_desktop() -> None:
    result = subprocess.run(["ioreg", "-n", "Root", "-d1", "-a"], capture_output=True, check=True)
    state = plistlib.loads(result.stdout)
    if isinstance(state, list) and len(state) == 1:
        state = state[0]
    if not isinstance(state, dict) or not isinstance(state.get("IOConsoleUsers"), list):
        raise TypeError("cannot determine the active macOS desktop session")
    sessions = [s for s in state["IOConsoleUsers"] if isinstance(s, dict) and s.get("kCGSSessionOnConsoleKey") is True]
    if len(sessions) != 1 or sessions[0].get("kCGSessionLoginDoneKey") is not True:
        raise ValueError("native UI e2e requires a logged-in console desktop")
    if sessions[0].get("CGSSessionScreenIsLocked", False) is not False:
        raise ValueError("unlock the macOS desktop and keep it unlocked during native UI e2e")


def require_non_interactive_automation_mode() -> None:
    result = subprocess.run(
        ["/usr/bin/automationmodetool"],
        capture_output=True,
        text=True,
        check=True,
        timeout=10,
    )
    output = f"{result.stdout}\n{result.stderr}"
    lowered = output.lower()
    if "automation mode is enabled" in lowered or "does not require user authentication" in lowered:
        return
    if "requires user authentication" in lowered:
        raise ValueError(
            "macOS UI Automation Mode requires user authentication; "
            "run 'sudo automationmodetool enable-automationmode-without-authentication' "
            "for non-interactive native UI e2e"
        )
    detail = output.strip() or "empty output"
    raise ValueError(f"cannot determine macOS UI Automation Mode status: {detail}")


def require_non_interactive_desktop() -> None:
    require_unlocked_desktop()
    require_non_interactive_automation_mode()


def desktop_preflight_error(check_fn: Callable[[], None] | None = None) -> str | None:
    fn = require_unlocked_desktop if check_fn is None else check_fn
    try:
        fn()
    except _DESKTOP_ERRORS as exc:
        return str(exc)
    return None


def preflight_desktop(parser: argparse.ArgumentParser, check_fn: Callable[[], None] | None = None) -> None:
    if (reason := desktop_preflight_error(check_fn)) is not None:
        parser.error(f"desktop preflight failed: {reason}")


def resolve_derived_data(output_root: Path, override: Path | None) -> Path:
    return override.resolve() if override is not None else output_root.resolve().parent / "ui-derived-data"


def _go_build_env() -> dict[str, str]:
    return dict(
        os.environ,
        GOTOOLCHAIN="go1.27.3",
        GOPROXY=os.environ.get("GOPROXY", "https://goproxy.cn,direct"),
        CGO_ENABLED="0",
    )


def build_local_go_cli(output: Path, *, repo_root: Path = REPO_ROOT) -> Path:
    bin_name = "inferyard.exe" if sys.platform == "win32" else "inferyard"
    cli_path = output / "bin" / bin_name
    cli_path.parent.mkdir(parents=True, exist_ok=True)
    subprocess.run(
        ["go", "build", "-o", str(cli_path), "./cmd/inferyard"],
        cwd=repo_root,
        env=_go_build_env(),
        check=True,
    )
    return cli_path.resolve()


def resolve_cli_path(explicit: Path | None, output: Path, *, repo_root: Path = REPO_ROOT) -> Path:
    if explicit is not None:
        cli = explicit.expanduser().resolve()
        if not cli.is_file():
            raise FileNotFoundError(f"CLI executable is missing: {cli}")
        return cli
    return build_local_go_cli(output, repo_root=repo_root)


def studio_settings_path(user_home: Path) -> Path:
    if sys.platform == "darwin":
        return user_home / "Library/Application Support/InferYard Studio/settings.json"
    if sys.platform == "win32":
        base = Path(v) if (v := os.environ.get("APPDATA", "").strip()) else user_home / "AppData/Roaming"
        return base / "InferYard Studio/settings.json"
    base = Path(v) if (v := os.environ.get("XDG_CONFIG_HOME", "").strip()) else user_home / ".config"
    return base / "InferYard Studio/settings.json"


def load_json_dict(path: Path) -> dict[str, JsonData]:
    try:
        doc = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError):
        return {}
    return doc if isinstance(doc, dict) else {}


def build_local_studio_app(
    studio_dir: Path, output: Path, *, bundle_id: str = "local.inferyard.studio-polystrata-ui"
) -> Path:
    app = output / "app/InferYard Studio.app"
    macos_dir = app / "Contents/MacOS"
    macos_dir.mkdir(parents=True, exist_ok=True)
    subprocess.run(
        ["go", "build", "-o", str(macos_dir / "InferYard Studio"), "."],
        cwd=studio_dir,
        env=_go_build_env(),
        check=True,
    )
    info = {
        "CFBundleDevelopmentRegion": "en",
        "CFBundleDisplayName": "InferYard Studio",
        "CFBundleExecutable": "InferYard Studio",
        "CFBundleIdentifier": bundle_id,
        "CFBundleInfoDictionaryVersion": "6.0",
        "CFBundleLocalizations": ["en", "zh-Hans"],
        "CFBundleName": "InferYard Studio",
        "CFBundlePackageType": "APPL",
        "CFBundleShortVersionString": "0.0.0-local",
        "CFBundleVersion": "1",
        "LSMinimumSystemVersion": "14.0",
        "NSHighResolutionCapable": True,
        "NSPrincipalClass": "NSApplication",
    }
    (app / "Contents/Info.plist").write_bytes(plistlib.dumps(info))
    return app


def bootstrap_cli_workspace(output: Path, cli: Path) -> tuple[Path, Path]:
    host_dir = (output / "host").resolve()
    host_dir.mkdir(parents=True, exist_ok=True)
    workspace = output / "workspace"
    env = dict(os.environ, INFERYARD_HOST_LOCK_DIR=str(host_dir))
    subprocess.run([str(cli), "init", "--out", str(workspace)], env=env, check=True)
    return workspace, host_dir


def write_studio_settings(
    home: Path,
    workspace: Path,
    *,
    keep_services_on_quit: bool | None = None,
    engine_installations: list[str] | None = None,
) -> Path:
    settings_dir = home / "Library/Application Support/InferYard Studio"
    settings_dir.mkdir(parents=True, exist_ok=True)
    settings_dir.chmod(0o700)
    settings: dict[str, str | bool | list[str]] = {"workspace_root": str(workspace)}
    if keep_services_on_quit is not None:
        settings["keep_services_on_quit"] = keep_services_on_quit
    if engine_installations is not None:
        settings["engine_installations"] = engine_installations
    settings_path = settings_dir / "settings.json"
    settings_path.write_text(json.dumps(settings, indent=2) + "\n", encoding="utf-8")
    settings_path.chmod(0o600)
    return settings_path


def terminate_workspace_processes(workspace: Path) -> None:
    needle = str(workspace)
    proc = subprocess.run(["ps", "-ax", "-o", "pid=,command="], capture_output=True, text=True, check=False)
    for line in proc.stdout.splitlines():
        parts = line.strip().split(None, 1)
        if len(parts) == 2 and needle in parts[1]:
            try:
                if (pid := int(parts[0])) != os.getpid():
                    os.kill(pid, signal.SIGTERM)
            except (ValueError, ProcessLookupError, PermissionError):
                pass


def add_real_ui_args(
    parser: argparse.ArgumentParser, default_output_root: Path, *, allow_test_without_building: bool = False
) -> None:
    parser.add_argument("--app", type=Path, default=None, help="prebuilt InferYard Studio.app")
    parser.add_argument("--cli", type=Path, default=None, help="inferyard CLI executable")
    parser.add_argument("--output-root", type=Path, default=default_output_root)
    parser.add_argument("--derived-data", type=Path, default=None)
    if allow_test_without_building:
        parser.add_argument("--test-without-building", action="store_true", help="skip xcodebuild build step")
    parser.add_argument("--keep-workspace", action="store_true")


def prepare_real_ui_session(
    parser: argparse.ArgumentParser,
    args: argparse.Namespace,
    *,
    darwin_error: str,
    bundle_id_prefix: str | None = None,
    precheck: Callable[[], None] | None = None,
) -> tuple[Path, Path, Path, Path]:
    if sys.platform != "darwin":
        parser.error(darwin_error)
    explicit_cli: Path | None = None
    if args.cli is not None:
        explicit_cli = args.cli.expanduser().resolve()
        if not explicit_cli.is_file():
            parser.error(f"CLI executable is missing: {explicit_cli}")
    if precheck is not None:
        precheck()
    preflight_desktop(parser)
    args.output_root.mkdir(parents=True, exist_ok=True)
    output = Path(tempfile.mkdtemp(prefix="run-", dir=args.output_root.resolve()))
    derived_data = resolve_derived_data(args.output_root, args.derived_data)
    derived_data.mkdir(parents=True, exist_ok=True)
    cli = resolve_cli_path(explicit_cli, output)
    bundle_id = f"{bundle_id_prefix}.{output.name}" if bundle_id_prefix else "local.inferyard.studio-polystrata-ui"
    app = args.app.expanduser().resolve() if args.app else build_local_studio_app(STUDIO_DIR, output, bundle_id=bundle_id)
    if not app.is_dir():
        parser.error(f"Studio .app bundle is missing: {app}")
    return cli, output, derived_data, app


def xcode_command(
    derived_data: Path,
    *,
    action: str = "test",
    output: Path | None = None,
    only_testing: str | None = None,
    timeout: int = 600,
) -> list[str]:
    cmd = [
        "xcodebuild", action,
        "-project", str(UI_DIR / "PreviewUI.xcodeproj"),
        "-scheme", "PreviewUI",
        "-destination", "platform=macOS",
        "-derivedDataPath", str(derived_data),
    ]
    if action != "build-for-testing":
        assert output is not None
        cmd.extend(["-resultBundlePath", str(output / "Results.xcresult"), "-parallel-testing-enabled", "NO"])
        if only_testing:
            cmd.append(f"-only-testing:{only_testing}")
        cmd.extend([
            "-test-timeouts-enabled", "YES",
            "-default-test-execution-time-allowance", str(timeout),
            "-maximum-test-execution-time-allowance", str(timeout),
        ])
    return cmd


def execute_xcode_suite(
    command: list[str],
    env: dict[str, str],
    output: Path,
    *,
    suite: str,
    label: str,
    pass_marker: str | None = None,
    test_name: str = "",
    tail_lines: int = 200,
    extra_manifest: Mapping[str, JsonData] | None = None,
    runner: CommandRunner = subprocess.run,
    workspace_for_report: Path | None = None,
    post_check: Callable[[int, str], tuple[int, Mapping[str, JsonData]]] | None = None,
    on_failure: Callable[[str], None] | None = None,
    elapsed_label: str = "build and test",
) -> int:
    log = output / "xcodebuild.log"
    with log.open("w", encoding="utf-8") as stream:
        started = time.perf_counter()
        result = runner(command, stdout=stream, stderr=subprocess.STDOUT, check=False, env=env)
        elapsed = time.perf_counter() - started
    log_text = log.read_text(encoding="utf-8", errors="replace")
    exit_code = int(result.returncode)
    if pass_marker and exit_code == 0 and pass_marker not in log_text:
        exit_code = 65
        print(f"{test_name or suite} did not report a passing result", flush=True)

    manifest: dict[str, JsonData] = {"suite": suite, "elapsed_seconds": elapsed, **(extra_manifest or {})}
    if post_check is not None:
        exit_code, extra = post_check(exit_code, log_text)
        manifest.update(extra)
    if workspace_for_report is not None:
        copied = ""
        if exit_code == 0:
            reports = sorted(workspace_for_report.glob("reports/*/studio.json"))
            if not reports:
                exit_code = 66
                print(f"{test_name or suite} produced no studio.json report", flush=True)
            elif json.loads(reports[-1].read_text(encoding="utf-8")).get("schema_version") != 3:
                exit_code = 66
                print("Generated studio.json did not match schema_version=3", flush=True)
            else:
                shutil.copyfile(reports[-1], output / "studio.json")
                copied = str(output / "studio.json")
        manifest["report"] = copied
    manifest["exit_code"] = exit_code

    (output / "run.json").write_text(json.dumps(manifest, indent=2) + "\n", encoding="utf-8")
    print(f"{label} {'passed' if exit_code == 0 else 'failed'}; {elapsed_label}: {elapsed:.1f}s", flush=True)
    if exit_code:
        if on_failure is not None:
            on_failure(log_text)
        lines = log_text.splitlines()
        print("\n".join([*(line for line in lines[:-tail_lines] if ": error:" in line), *lines[-tail_lines:]]))
    return exit_code


def snapshot_dir_state(root: Path) -> dict[str, str]:
    snap: dict[str, str] = {}
    for dirpath, dirnames, filenames in os.walk(root, followlinks=False):
        current = Path(dirpath)
        rel_dir = current.relative_to(root)
        kept: list[str] = []
        for name in sorted(dirnames):
            child = current / name
            rel = str(rel_dir / name) if rel_dir != Path(".") else name
            if child.is_symlink():
                snap[rel] = f"sym:{os.readlink(child)}"
            elif name == ".venv":
                snap[rel] = "dir:.venv"
            else:
                snap[rel] = "dir"
                kept.append(name)
        dirnames[:] = kept
        for name in sorted(filenames):
            child = current / name
            rel = str(rel_dir / name) if rel_dir != Path(".") else name
            snap[rel] = f"sym:{os.readlink(child)}" if child.is_symlink() else f"file:{(st := child.lstat()).st_size}:{st.st_mtime_ns}"
    return snap


def verify_dir_unchanged(label: str, root: Path, expected: dict[str, str]) -> None:
    if snapshot_dir_state(root) != expected:
        raise RuntimeError(f"{label} was mutated during E2E: {root}")


def clone_tree_cow(src: Path, dst: Path) -> None:
    dst.parent.mkdir(parents=True, exist_ok=True)
    if sys.platform == "darwin":
        if subprocess.run(["/bin/cp", "-cR", str(src), str(dst)], capture_output=True, check=False).returncode == 0:
            return
    if sys.platform != "win32" and shutil.which("cp"):
        subprocess.run(["cp", "-R", str(src), str(dst)], check=True)
        return
    if src.is_dir():
        shutil.copytree(src, dst, symlinks=True)
    else:
        shutil.copy2(src, dst)


def rewrite_prefixes(path: Path, replacements: list[tuple[str, str]]) -> None:
    raw = updated = path.read_text(encoding="utf-8")
    for old, new in replacements:
        if old and old != new:
            updated = updated.replace(old, new)
    if updated != raw:
        path.write_text(updated, encoding="utf-8")


def run_stage_cli(
    description: str,
    stage_fn: Callable[[Path, Path | None], StageResult],
) -> int:
    parser = argparse.ArgumentParser(description=description)
    parser.add_argument("--verify", type=Path, default=None)
    parser.add_argument("--workspace", type=Path, default=None)
    parser.add_argument("--home", type=Path, default=None)
    parser.add_argument("--snapshot-out", type=Path, default=None)
    args = parser.parse_args()
    if args.verify is not None:
        doc = json.loads(args.verify.read_text(encoding="utf-8"))
        for entry in doc.get("dirs", []):
            verify_dir_unchanged(entry["label"], Path(entry["path"]), entry["state"])
        for entry in doc.get("files", []):
            fp = Path(entry["path"])
            if not fp.is_file() or (st := fp.stat()).st_size != entry["size"] or st.st_mtime_ns != entry["mtime_ns"]:
                raise AssertionError(f"{entry['label']} mutated or missing at {fp}")
        return 0
    assert args.workspace is not None
    payload, dirs, files = stage_fn(args.workspace, args.home)
    if args.snapshot_out is not None:
        args.snapshot_out.parent.mkdir(parents=True, exist_ok=True)
        args.snapshot_out.write_text(
            json.dumps({
                "dirs": [{"label": lbl, "path": str(p), "state": snap} for lbl, p, snap in dirs],
                "files": [{"label": lbl, "path": str(p), "size": sz, "mtime_ns": mt} for lbl, p, sz, mt in files],
            }),
            encoding="utf-8",
        )
    print(json.dumps(payload))
    return 0


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Shared macOS native UI runner helpers.")
    parser.add_argument(
        "--check-desktop",
        action="store_true",
        help=(
            "exit 0 when an unlocked macOS console desktop supports non-interactive UI "
            "automation, or 75 when unavailable"
        ),
    )
    args = parser.parse_args(argv)
    if not args.check_desktop:
        parser.error("specify --check-desktop")
    if (reason := desktop_preflight_error(require_non_interactive_desktop)) is not None:
        print(reason, file=sys.stderr)
        return DESKTOP_UNAVAILABLE_EXIT_CODE
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
