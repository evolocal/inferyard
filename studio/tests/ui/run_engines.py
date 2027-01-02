"""Run real macOS window UI E2E verifying one-click upgrade and execution across engines."""

from __future__ import annotations

import argparse
import json
import os
import shutil
from pathlib import Path

from engines_stage import (
    ALL_UPGRADABLE_ENGINES, LIGHTWEIGHT_ENGINES, parse_engines_arg,
    stage_engines_environment, verify_host_assets_unchanged, verify_post_upgrade_disk_state,
)
from ui_runner_common import (
    add_real_ui_args, dump_log_tails, execute_xcode_suite, prepare_real_ui_session,
    terminate_workspace_processes, xcode_command,
)

PASS_MARKER = "Test Case '-[PreviewUITests.EnginesRealUITests testAllSupportedEnginesUpgradeAndRun]' passed"
__all__ = ["ALL_UPGRADABLE_ENGINES", "LIGHTWEIGHT_ENGINES", "PASS_MARKER", "main", "parse_engines_arg", "stage_engines_environment", "verify_post_upgrade_disk_state"]


def main() -> int:
    p = argparse.ArgumentParser(description=__doc__)
    add_real_ui_args(p, Path("build/engines-ui-e2e"), allow_test_without_building=True)
    p.add_argument("--engines", type=str, default="all", help="comma-separated engines, 'lightweight', or 'all'")
    p.add_argument("--lightweight", action="store_true", help="3-engine lightweight tier with inferyard-tiny-gemma4-vl")
    p.add_argument("--installation", type=Path, default=None, help="local PolyStrata installation.json")
    p.add_argument("--cache-dir", type=Path, default=Path("build/engines-ui-cache"))
    args = p.parse_args()
    eng_box: list[tuple[str, ...]] = []
    cli, output, derived_data, app = prepare_real_ui_session(
        p, args, darwin_error="real-machine Studio engines UI E2E requires macOS, an unlocked desktop, and Xcode",
        bundle_id_prefix="local.inferyard.studio-engines-ui",
        precheck=lambda: eng_box.append(parse_engines_arg(args.engines, lightweight=args.lightweight)),
    )
    engines = eng_box[0]
    cache_dir = args.cache_dir.expanduser().resolve()
    cache_dir.mkdir(parents=True, exist_ok=True)
    uv_cache_dir = (
        Path(raw_uv).expanduser().resolve()
        if (raw_uv := os.environ.get("UV_CACHE_DIR", "").strip())
        else (cache_dir / "uv-cache")
    )
    uv_cache_dir.mkdir(parents=True, exist_ok=True)
    try:
        staged = stage_engines_environment(output, cli, cache_dir, engines, polystrata_installation=args.installation, uv_cache_dir=uv_cache_dir)
    except FileNotFoundError as exc:
        shutil.rmtree(output, ignore_errors=True)
        p.error(str(exc))
    try:
        print(f"Engines real UI E2E artifacts: {output}\nSelected engines: {', '.join(engines)}", flush=True)
        env = dict(
            os.environ, TEST_RUNNER_INFERYARD_ENGINES_UI_APP=str(app), TEST_RUNNER_INFERYARD_ENGINES_UI_HOME=str(staged.home),
            TEST_RUNNER_INFERYARD_ENGINES_UI_HOST_LOCK_DIR=str(staged.host_lock_dir), TEST_RUNNER_INFERYARD_ENGINES_UI_ENGINES=",".join(engines),
            TEST_RUNNER_INFERYARD_ENGINES_UI_POLYSTRATA_MODEL=staged.polystrata.model_name if staged.polystrata else "",
            TEST_RUNNER_UV_CACHE_DIR=str(uv_cache_dir),
            TEST_RUNNER_INFERYARD_ENGINES_UI_PATH=os.environ.get("PATH", ""),
        )
        for k in ("INFERYARD_ENGINE_UPDATE_GITHUB_API", "INFERYARD_ENGINE_UPDATE_PYPI_API"):
            if v := os.environ.get(k, "").strip():
                env[f"TEST_RUNNER_{k}"] = v

        def _post(code: int, _: str) -> tuple[int, dict[str, dict[str, str] | list[str]]]:
            vers, errs = verify_post_upgrade_disk_state(staged.workspace, engines)
            if code == 0 and errs:
                code = 67
                print("\n".join(f"Post-upgrade verification failed: {e}" for e in errs), flush=True)
            if vers:
                print(f"Upgraded versions: {json.dumps(vers, ensure_ascii=False)}", flush=True)
            return code, {"upgraded_versions": vers, "upgrade_errors": errs}

        return execute_xcode_suite(
            xcode_command(derived_data, action="test-without-building" if args.test_without_building else "test", output=output, only_testing="PreviewUITests/EnginesRealUITests", timeout=2400),
            env, output, suite="engines-real-lightweight" if engines == LIGHTWEIGHT_ENGINES else "engines-real",
            label="Engines real UI E2E", pass_marker=PASS_MARKER, test_name="EnginesRealUITests",
            extra_manifest={"engines": list(engines), "app": str(app)}, workspace_for_report=staged.workspace,
            post_check=_post, on_failure=lambda _: dump_log_tails(sorted((staged.workspace / "logs").glob("*.log"))[-4:]),
        )
    finally:
        terminate_workspace_processes(staged.workspace)
        if not args.keep_workspace:
            shutil.rmtree(staged.workspace, ignore_errors=True)
            shutil.rmtree(staged.home / ".cache", ignore_errors=True)
        verify_host_assets_unchanged(staged)


if __name__ == "__main__":
    raise SystemExit(main())
