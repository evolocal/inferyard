"""Run macOS UI smoke against a packaged production app and a real E2E report."""

from __future__ import annotations

import argparse
import os
import subprocess
import sys
import tempfile
from pathlib import Path

from ui_runner_common import (
    execute_xcode_suite, preflight_desktop, require_unlocked_desktop, resolve_derived_data,
    run_build_only, write_studio_settings, xcode_command as _xcode_command,
)

PASS_MARKER = "Test Case '-[PreviewUITests.ReleaseUITests testProductionPagesAndRealReport]' passed"


def prepare_home(output: Path, e2e_root: Path) -> tuple[Path, Path, Path]:
    home, workspace, host_lock_dir = output / "home", e2e_root / "workspace", output / "host-lock"
    host_lock_dir.mkdir(parents=True, exist_ok=True)
    write_studio_settings(home, workspace)
    return home, workspace, host_lock_dir


def xcode_command(output: Path | None, derived_data: Path, *, test_without_building: bool = False, build_only: bool = False) -> list[str]:
    if build_only:
        return _xcode_command(derived_data, action="build-for-testing", output=None, timeout=600)
    return _xcode_command(derived_data, action="test-without-building" if test_without_building else "test", output=output, only_testing="PreviewUITests/ReleaseUITests", timeout=300)


def main() -> int:
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--app", type=Path, default=None)
    p.add_argument("--e2e-root", type=Path, default=None)
    p.add_argument("--output-root", type=Path, default=Path("build/release-ui-e2e"))
    p.add_argument("--derived-data", type=Path, default=None)
    mode = p.add_mutually_exclusive_group()
    mode.add_argument("--build-only", action="store_true")
    mode.add_argument("--test-without-building", action="store_true")
    args = p.parse_args()
    if sys.platform != "darwin":
        p.error("production UI smoke requires macOS, a logged-in desktop, and Xcode")
    args.output_root.mkdir(parents=True, exist_ok=True)
    derived_data = resolve_derived_data(args.output_root, args.derived_data)
    derived_data.mkdir(parents=True, exist_ok=True)
    if args.build_only:
        return run_build_only(derived_data, label="UI e2e", runner=subprocess.run)
    if args.app is None or args.e2e_root is None:
        p.error("--app and --e2e-root are required unless --build-only is set")
    app, e2e_root = args.app.resolve(), args.e2e_root.resolve()
    if not app.is_dir():
        p.error(f"packaged .app is missing: {app}")
    reports = sorted(e2e_root.glob("workspace/reports/*/studio.json"))
    if len(reports) != 1:
        p.error(f"expected one real E2E studio.json, found {len(reports)}")
    preflight_desktop(p, require_unlocked_desktop)
    output = Path(tempfile.mkdtemp(prefix="run-", dir=args.output_root.resolve()))
    home, workspace, host_lock_dir = prepare_home(output, e2e_root)
    env = dict(
        os.environ,
        TEST_RUNNER_INFERYARD_RELEASE_APP=str(app),
        TEST_RUNNER_INFERYARD_RELEASE_HOME=str(home),
        TEST_RUNNER_INFERYARD_RELEASE_WORKSPACE=str(workspace),
        TEST_RUNNER_INFERYARD_RELEASE_HOST_LOCK_DIR=str(host_lock_dir),
    )
    return execute_xcode_suite(
        xcode_command(output, derived_data, test_without_building=args.test_without_building),
        env, output, suite="release", label="Production UI smoke", pass_marker=PASS_MARKER,
        test_name="ReleaseUITests", extra_manifest={"app": str(app), "report": str(reports[0])}, runner=subprocess.run,
    )


if __name__ == "__main__":
    raise SystemExit(main())
