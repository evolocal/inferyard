"""Run native macOS FullSurfaceUITests across all 10 Studio pages with zero external downloads."""

from __future__ import annotations

import argparse
import os
import shutil
import subprocess
import sys
import tempfile
from collections.abc import Mapping
from pathlib import Path

from full_surface_stage import StagedFullSurfaceEnv, stage_full_surface_environment
from full_surface_stub import FullSurfaceStubs
from ui_runner_common import (
    STUDIO_DIR, JsonData, add_real_ui_args, build_local_studio_app, dump_log_tails,
    execute_xcode_suite, preflight_desktop, require_unlocked_desktop, resolve_derived_data,
    run_build_only, snapshot_host_inferyard, terminate_workspace_processes,
    verify_host_inferyard_unchanged, xcode_command as _xcode_command,
)

PASS_MARKER = "Test Case '-[PreviewUITests.FullSurfaceUITests testAllPagesAndCoreInteractions]' passed"
PUBLISHABLE_KEY = "sb_publishable_local_full_surface_test"
REQUIRED_RECEIPTS = (
    "external_health",
    "external_models",
    "submit",
    "aggregates",
    "public_submissions",
    "public_svgs",
    "public_profiles",
    "profile_ensure",
    "my_submissions",
    "submission_withdraw",
    "submission_delete",
    "profile_patch",
    "feedback_list",
    "storage",
    "feedback_post",
    "feedback_close",
    "feedback_delete",
    "update_check",
    "update_dmg",
    "update_checksums",
)


def _snapshot_host_inferyard() -> tuple[Path, dict[str, str]] | None:
    d, snap = snapshot_host_inferyard()
    return (d, snap) if snap is not None else None


def main(argv: list[str] | None = None) -> int:
    p = argparse.ArgumentParser(description=__doc__)
    add_real_ui_args(p, Path("build/full-surface-ui-e2e"), allow_build_only=True, out_dir_alias=True, default_timeout=600, include_cli=False)
    args = p.parse_args(argv)
    if sys.platform != "darwin":
        p.error("full-surface UI E2E requires macOS, a logged-in desktop, and Xcode")
    if args.timeout <= 0:
        p.error("--timeout must be positive")
    out_root = args.out_dir.expanduser().resolve()
    out_root.mkdir(parents=True, exist_ok=True)
    derived_data = resolve_derived_data(out_root, args.derived_data)
    derived_data.mkdir(parents=True, exist_ok=True)
    if args.build_only:
        return run_build_only(derived_data, label="Full-surface UI", runner=subprocess.run)

    preflight_desktop(p, require_unlocked_desktop)
    output = Path(tempfile.mkdtemp(prefix="run-", dir=out_root))
    app = args.app.expanduser().resolve() if args.app is not None else build_local_studio_app(STUDIO_DIR, output, bundle_id=f"local.inferyard.studio-full-ui.{output.name}")
    if not app.is_dir():
        shutil.rmtree(output, ignore_errors=True)
        p.error(f"Studio .app bundle is missing: {app}")

    host_snap = _snapshot_host_inferyard()
    receipts_path = output / "stub-receipts.json"
    staged: StagedFullSurfaceEnv | None = None
    with FullSurfaceStubs(receipts_path=receipts_path) as stubs:
        try:
            staged = stage_full_surface_environment(output, supabase_url=stubs.supabase_url)
            env = {
                **os.environ, "TEST_RUNNER_INFERYARD_FULL_UI_APP": str(app.resolve()),
                "TEST_RUNNER_INFERYARD_FULL_UI_HOME": str(staged.home.resolve()),
                "TEST_RUNNER_INFERYARD_FULL_UI_WORKSPACE": str(staged.workspace.resolve()),
                "TEST_RUNNER_INFERYARD_HOST_LOCK_DIR": str(staged.host_lock_dir.resolve()),
                "TEST_RUNNER_INFERYARD_SUPABASE_URL": stubs.supabase_url,
                "TEST_RUNNER_INFERYARD_SUPABASE_PUBLISHABLE_KEY": PUBLISHABLE_KEY,
                "TEST_RUNNER_INFERYARD_AUTH_PATH": str(staged.auth_path.resolve()),
                "TEST_RUNNER_INFERYARD_APP_UPDATE_URL": stubs.update_url,
                "TEST_RUNNER_INFERYARD_FULL_UI_EXTERNAL_URL": stubs.external_url,
                "TEST_RUNNER_INFERYARD_NO_SYSTEM_PROXY": "1",
            }
            print(f"Full-surface UI artifacts: {output}\nStubs: {stubs.supabase_url} / {stubs.external_url}", flush=True)

            def _post(code: int, _: str) -> tuple[int, Mapping[str, JsonData]]:
                receipts = stubs.receipts()
                stubs.write_receipts()
                missing = [k for k in REQUIRED_RECEIPTS if int(receipts.get(k, 0)) < 1]
                if code == 0 and missing:
                    code = 67
                    print(f"FullSurfaceUITests missing required stub receipts: {', '.join(missing)}", flush=True)
                return code, {"stub_receipts": receipts, "missing_receipts": missing, "stub_receipts_path": str(receipts_path)}

            cmd = _xcode_command(derived_data, action="test-without-building" if args.test_without_building else "test", output=output, only_testing="PreviewUITests/FullSurfaceUITests", timeout=args.timeout)
            return execute_xcode_suite(
                cmd, env, output, suite="full-surface", label="Full-surface UI E2E", pass_marker=PASS_MARKER, test_name="FullSurfaceUITests",
                extra_manifest={"app": str(app), "supabase_url": stubs.supabase_url, "update_url": stubs.update_url, "external_url": stubs.external_url, "timeout": args.timeout},
                runner=subprocess.run, post_check=_post, on_failure=lambda _: dump_log_tails(sorted((staged.workspace / "logs").glob("*.log"))[-4:], max_lines=60) if staged else None,
            )
        finally:
            if staged is not None:
                terminate_workspace_processes(staged.workspace)
                if not args.keep_workspace:
                    shutil.rmtree(staged.workspace, ignore_errors=True)
                    shutil.rmtree(staged.home / ".cache", ignore_errors=True)
            if host_snap is not None:
                verify_host_inferyard_unchanged(host_snap[0], host_snap[1])


if __name__ == "__main__":
    raise SystemExit(main())
