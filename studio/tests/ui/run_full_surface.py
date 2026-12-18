"""Run native macOS FullSurfaceUITests across all 10 Studio pages with zero external downloads."""

from __future__ import annotations

import argparse
import os
import shutil
import subprocess
import sys
import tempfile
import time
from collections.abc import Mapping
from pathlib import Path

from full_surface_stage import StagedFullSurfaceEnv, stage_full_surface_environment
from full_surface_stub import FullSurfaceStubs
from ui_runner_common import (
    STUDIO_DIR,
    JsonData,
    build_local_studio_app,
    execute_xcode_suite,
    preflight_desktop,
    require_unlocked_desktop,
    resolve_derived_data,
    snapshot_dir_state,
    terminate_workspace_processes,
    verify_dir_unchanged,
    xcode_command as _xcode_command,
)

PASS_MARKER = (
    "Test Case '-[PreviewUITests.FullSurfaceUITests testAllPagesAndCoreInteractions]' passed"
)
PUBLISHABLE_KEY = "sb_publishable_local_full_surface_test"
REQUIRED_RECEIPTS = ("submit", "feedback_post", "update_check")


def xcode_command(
    output: Path | None,
    derived_data: Path,
    *,
    test_without_building: bool = False,
    build_only: bool = False,
    timeout: int = 600,
) -> list[str]:
    if build_only:
        return _xcode_command(derived_data, action="build-for-testing", output=None, timeout=timeout)
    return _xcode_command(
        derived_data,
        action="test-without-building" if test_without_building else "test",
        output=output,
        only_testing="PreviewUITests/FullSurfaceUITests",
        timeout=timeout,
    )


def build_runner_env(
    app: Path,
    staged: StagedFullSurfaceEnv,
    stubs: FullSurfaceStubs,
    base_env: Mapping[str, str] | None = None,
) -> dict[str, str]:
    env = dict(os.environ if base_env is None else base_env)
    env.update({
        "TEST_RUNNER_INFERYARD_FULL_UI_APP": str(app.resolve()),
        "TEST_RUNNER_INFERYARD_FULL_UI_HOME": str(staged.home.resolve()),
        "TEST_RUNNER_INFERYARD_FULL_UI_WORKSPACE": str(staged.workspace.resolve()),
        "TEST_RUNNER_INFERYARD_HOST_LOCK_DIR": str(staged.host_lock_dir.resolve()),
        "TEST_RUNNER_INFERYARD_SUPABASE_URL": stubs.supabase_url,
        "TEST_RUNNER_INFERYARD_SUPABASE_PUBLISHABLE_KEY": PUBLISHABLE_KEY,
        "TEST_RUNNER_INFERYARD_AUTH_PATH": str(staged.auth_path.resolve()),
        "TEST_RUNNER_INFERYARD_APP_UPDATE_URL": stubs.update_url,
        "TEST_RUNNER_INFERYARD_NO_SYSTEM_PROXY": "1",
    })
    return env


def check_required_receipts(receipts: Mapping[str, int]) -> list[str]:
    return [key for key in REQUIRED_RECEIPTS if int(receipts.get(key, 0)) < 1]


def _snapshot_host_inferyard() -> tuple[Path, dict[str, str]] | None:
    host_dir = Path.home() / ".inferyard"
    if not host_dir.is_dir():
        return None
    return host_dir, snapshot_dir_state(host_dir)


def _dump_workspace_logs(workspace: Path) -> None:
    for log_path in sorted((workspace / "logs").glob("*.log"))[-4:]:
        tail = log_path.read_text(encoding="utf-8", errors="replace").splitlines()[-60:]
        print(f"=== {log_path.name} (tail) ===\n" + "\n".join(tail), flush=True)


def parse_args(argv: list[str] | None = None) -> tuple[argparse.ArgumentParser, argparse.Namespace]:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--app", type=Path, default=None, help="prebuilt InferYard Studio.app")
    parser.add_argument(
        "--out-dir", "--output-root", dest="out_dir", type=Path,
        default=Path("build/full-surface-ui-e2e"),
        help="directory where isolated run-* artifacts are written",
    )
    parser.add_argument(
        "--derived-data", type=Path, default=None, help="shared build cache outside --out-dir"
    )
    parser.add_argument("--timeout", type=int, default=600, help="xcodebuild test timeout seconds")
    parser.add_argument("--keep-workspace", action="store_true", help="preserve staged workspace")
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--build-only", action="store_true", help="run xcodebuild build-for-testing")
    mode.add_argument(
        "--test-without-building", action="store_true", help="skip xcodebuild build step"
    )
    return parser, parser.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    parser, args = parse_args(argv)
    if sys.platform != "darwin":
        parser.error("full-surface UI E2E requires macOS, a logged-in desktop, and Xcode")
    if args.timeout <= 0:
        parser.error("--timeout must be positive")

    out_root = args.out_dir.expanduser().resolve()
    out_root.mkdir(parents=True, exist_ok=True)
    derived_data = resolve_derived_data(out_root, args.derived_data)
    derived_data.mkdir(parents=True, exist_ok=True)

    if args.build_only:
        print(f"Full-surface UI build-for-testing derived data: {derived_data}", flush=True)
        started = time.perf_counter()
        rc = subprocess.run(
            xcode_command(None, derived_data, build_only=True, timeout=args.timeout),
            check=False,
        ).returncode
        status = "passed" if rc == 0 else "failed"
        print(
            f"Full-surface UI build-for-testing {status}: {time.perf_counter() - started:.1f}s",
            flush=True,
        )
        return rc

    preflight_desktop(parser, require_unlocked_desktop)
    output = Path(tempfile.mkdtemp(prefix="run-", dir=out_root))
    if args.app is not None:
        app = args.app.expanduser().resolve()
        if not app.is_dir():
            shutil.rmtree(output, ignore_errors=True)
            parser.error(f"Studio .app bundle is missing: {app}")
    else:
        app = build_local_studio_app(
            STUDIO_DIR, output, bundle_id=f"local.inferyard.studio-full-ui.{output.name}"
        )

    host_snapshot = _snapshot_host_inferyard()
    receipts_path = output / "stub-receipts.json"
    staged: StagedFullSurfaceEnv | None = None
    with FullSurfaceStubs(receipts_path=receipts_path) as stubs:
        try:
            staged = stage_full_surface_environment(output, supabase_url=stubs.supabase_url)
            env = build_runner_env(app, staged, stubs)
            print(
                f"Full-surface UI artifacts: {output}\n"
                f"Stubs: community/update={stubs.supabase_url} external={stubs.external_url}",
                flush=True,
            )

            def _post_check(code: int, _log: str) -> tuple[int, dict[str, JsonData]]:
                receipts = stubs.receipts()
                stubs.write_receipts()
                missing = check_required_receipts(receipts)
                if code == 0 and missing:
                    code = 67
                    print(
                        f"FullSurfaceUITests missing required stub receipts: {', '.join(missing)}",
                        flush=True,
                    )
                return code, {
                    "stub_receipts": receipts,
                    "missing_receipts": missing,
                    "stub_receipts_path": str(receipts_path),
                }

            cmd = xcode_command(
                output,
                derived_data,
                test_without_building=args.test_without_building,
                timeout=args.timeout,
            )
            return execute_xcode_suite(
                cmd,
                env,
                output,
                suite="full-surface",
                label="Full-surface UI E2E",
                pass_marker=PASS_MARKER,
                test_name="FullSurfaceUITests",
                extra_manifest={
                    "app": str(app),
                    "supabase_url": stubs.supabase_url,
                    "update_url": stubs.update_url,
                    "external_url": stubs.external_url,
                    "timeout": args.timeout,
                },
                runner=subprocess.run,
                post_check=_post_check,
                on_failure=lambda _log: _dump_workspace_logs(staged.workspace) if staged else None,
            )
        finally:
            if staged is not None:
                terminate_workspace_processes(staged.workspace)
                if not args.keep_workspace:
                    shutil.rmtree(staged.workspace, ignore_errors=True)
                    shutil.rmtree(staged.home / ".cache", ignore_errors=True)
            if host_snapshot is not None:
                verify_dir_unchanged("host ~/.inferyard", host_snapshot[0], host_snapshot[1])


if __name__ == "__main__":
    raise SystemExit(main())
