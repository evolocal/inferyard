"""Run local-only real macOS window UI E2E against existing local PolyStrata assets (not in CI)."""

from __future__ import annotations

import argparse
import gzip
import json
import os
import shutil
from pathlib import Path

from polystrata_stage import (
    WEIGHT_FLAGS,
    StagedPolystrata,
    clone_tree_cow,
    estimate_strata_disk_bytes,
    polystrata_config_display_name,
    resolve_local_installation,
    rewrite_prefixes,
    snapshot_dir_state,
    stage_local_polystrata,
    verify_dir_unchanged,
)
from ui_runner_common import (
    JsonData,
    add_real_ui_args,
    bootstrap_cli_workspace,
    build_local_go_cli,
    build_local_studio_app,
    execute_xcode_suite,
    prepare_real_ui_session,
    terminate_workspace_processes,
    write_studio_settings,
    xcode_command,
)

PASS_MARKER = "Test Case '-[PreviewUITests.PolystrataRealUITests testRealPolystrataStudioLifecycle]' passed"
__all__ = [
    "PASS_MARKER", "WEIGHT_FLAGS", "StagedPolystrata", "build_local_go_cli", "build_local_studio_app",
    "clone_tree_cow", "estimate_strata_disk_bytes", "main", "polystrata_config_display_name",
    "resolve_local_installation", "rewrite_prefixes", "snapshot_dir_state", "stage_local_polystrata",
    "terminate_workspace_processes", "verify_dir_unchanged",
]


def prepare_environment(output: Path, cli: Path, installation_path: Path) -> tuple[Path, Path, Path, StagedPolystrata]:
    workspace, host_lock_dir = bootstrap_cli_workspace(output, cli)
    staged = stage_local_polystrata(installation_path, workspace)
    home = output / "home"
    write_studio_settings(home, workspace, keep_services_on_quit=False, engine_installations=[str(staged.installation_path)])
    return home, workspace, host_lock_dir, staged


def _collect_run_summaries(workspace: Path) -> list[dict[str, JsonData]]:
    summaries: list[dict[str, JsonData]] = []
    for mf in sorted(workspace.glob("results/*/manifest.json")):
        try:
            mdoc = json.loads(mf.read_text(encoding="utf-8"))
            ev_gz = mf.parent / "events.jsonl.gz"
            ev_path = mf.parent / "events.jsonl"
            if ev_gz.is_file():
                with gzip.open(ev_gz, "rt", encoding="utf-8", errors="replace") as fh:
                    raw_lines = fh.read().splitlines()[-8:]
            elif ev_path.is_file():
                raw_lines = ev_path.read_text(encoding="utf-8", errors="replace").splitlines()[-8:]
            else:
                raw_lines = []
            last_events = [
                {"kind": ev.get("kind"), "phase": ev.get("phase"), "data": ev.get("data")}
                for line in raw_lines
                for ev in (json.loads(line),)
            ]
            summaries.append({
                "run_dir": mf.parent.name, "manifest_keys": sorted(mdoc.keys()),
                "stop_reason": mdoc.get("stop_reason"), "tail_events": last_events,
            })
        except (OSError, json.JSONDecodeError):
            pass
    return summaries


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    add_real_ui_args(parser, Path("build/polystrata-ui-e2e"))
    parser.add_argument("--installation", type=Path, default=None, help="local PolyStrata installation.json")
    args = parser.parse_args()
    installation_box: list[Path] = []

    def _resolve_inst() -> None:
        try:
            installation_box.append(resolve_local_installation(args.installation))
        except FileNotFoundError as exc:
            parser.error(str(exc))

    cli, output, derived_data, app = prepare_real_ui_session(
        parser, args,
        darwin_error="local PolyStrata native UI E2E requires macOS, an unlocked desktop, and Xcode",
        precheck=_resolve_inst,
    )
    home, workspace, host_lock_dir, staged = prepare_environment(output, cli, installation_box[0])
    try:
        print(f"PolyStrata real UI E2E artifacts: {output}\nStaged smallest local model: {staged.model_name}", flush=True)
        env = dict(
            os.environ,
            TEST_RUNNER_INFERYARD_POLYSTRATA_UI_APP=str(app),
            TEST_RUNNER_INFERYARD_POLYSTRATA_UI_HOME=str(home),
            TEST_RUNNER_INFERYARD_POLYSTRATA_UI_HOST_LOCK_DIR=str(host_lock_dir),
            TEST_RUNNER_INFERYARD_POLYSTRATA_UI_MODEL=staged.model_name,
        )

        def _post_check(code: int, _log: str) -> tuple[int, dict[str, list[dict[str, JsonData]]]]:
            runs = _collect_run_summaries(workspace)
            if runs:
                print(f"Run manifests: {json.dumps(runs, ensure_ascii=False)}", flush=True)
            return code, {"runs": runs}

        def _on_failure(log_text: str) -> None:
            if "Timed out while enabling automation mode" in log_text:
                print(
                    "macOS UI Automation authorization timed out: approve the desktop password "
                    "prompt or run `sudo automationmodetool enable-automationmode-without-authentication`.",
                    flush=True,
                )

        return execute_xcode_suite(
            xcode_command(derived_data, output=output, only_testing="PreviewUITests/PolystrataRealUITests", timeout=1800),
            env, output, suite="polystrata-real", label="PolyStrata real UI E2E",
            pass_marker=PASS_MARKER, test_name="PolystrataRealUITests",
            extra_manifest={"model": staged.model_name, "app": str(app)},
            workspace_for_report=workspace, post_check=_post_check, on_failure=_on_failure,
        )
    finally:
        terminate_workspace_processes(workspace)
        if not args.keep_workspace:
            shutil.rmtree(workspace, ignore_errors=True)
        verify_dir_unchanged("host PolyStrata working_directory", staged.src_work_dir, staged.work_snapshot)
        verify_dir_unchanged("host PolyStrata data_dir", staged.src_data_dir, staged.data_snapshot)


if __name__ == "__main__":
    raise SystemExit(main())
