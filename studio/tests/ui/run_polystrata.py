"""Run local-only real macOS window UI E2E against existing local PolyStrata assets (not in CI)."""

from __future__ import annotations

import argparse
import gzip
import json
import os
import shutil
from pathlib import Path

from polystrata_stage import (
    WEIGHT_FLAGS, StagedPolystrata, clone_tree_cow, estimate_strata_disk_bytes,
    polystrata_config_display_name, resolve_local_installation, rewrite_prefixes,
    snapshot_dir_state, stage_local_polystrata, verify_dir_unchanged,
)
from ui_runner_common import (
    JsonData, add_real_ui_args, bootstrap_cli_workspace, build_local_go_cli,
    build_local_studio_app, execute_xcode_suite, prepare_real_ui_session,
    terminate_workspace_processes, write_studio_settings, xcode_command,
)

PASS_MARKER = "Test Case '-[PreviewUITests.PolystrataRealUITests testRealPolystrataStudioLifecycle]' passed"
__all__ = [
    "PASS_MARKER", "WEIGHT_FLAGS", "StagedPolystrata", "build_local_go_cli", "build_local_studio_app",
    "clone_tree_cow", "estimate_strata_disk_bytes", "main", "polystrata_config_display_name",
    "resolve_local_installation", "rewrite_prefixes", "snapshot_dir_state", "stage_local_polystrata",
    "terminate_workspace_processes", "verify_dir_unchanged",
]


def _collect_run_summaries(workspace: Path) -> list[dict[str, JsonData]]:
    out: list[dict[str, JsonData]] = []
    for mf in sorted(workspace.glob("results/*/manifest.json")):
        try:
            mdoc = json.loads(mf.read_text(encoding="utf-8"))
            ev_gz, ev_p = mf.parent / "events.jsonl.gz", mf.parent / "events.jsonl"
            if ev_gz.is_file():
                with gzip.open(ev_gz, "rt", encoding="utf-8", errors="replace") as fh:
                    lines = fh.read().splitlines()[-8:]
            elif ev_p.is_file():
                lines = ev_p.read_text(encoding="utf-8", errors="replace").splitlines()[-8:]
            else:
                lines = []
            out.append({"run_dir": mf.parent.name, "manifest_keys": sorted(mdoc.keys()), "stop_reason": mdoc.get("stop_reason"), "tail_events": [{"kind": ev.get("kind"), "phase": ev.get("phase"), "data": ev.get("data")} for ln in lines for ev in (json.loads(ln),)]})
        except (OSError, json.JSONDecodeError):
            pass
    return out


def main() -> int:
    p = argparse.ArgumentParser(description=__doc__)
    add_real_ui_args(p, Path("build/polystrata-ui-e2e"))
    p.add_argument("--installation", type=Path, default=None, help="local PolyStrata installation.json")
    args = p.parse_args()
    inst_box: list[Path] = []
    cli, output, derived_data, app = prepare_real_ui_session(
        p, args, darwin_error="local PolyStrata native UI E2E requires macOS, an unlocked desktop, and Xcode",
        precheck=lambda: inst_box.append(resolve_local_installation(args.installation)),
    )
    workspace, host_lock_dir = bootstrap_cli_workspace(output, cli)
    staged = stage_local_polystrata(inst_box[0], workspace)
    home = output / "home"
    write_studio_settings(home, workspace, keep_services_on_quit=False, engine_installations=[str(staged.installation_path)])
    try:
        print(f"PolyStrata real UI E2E artifacts: {output}\nModel: {staged.model_name}", flush=True)
        env = dict(os.environ, TEST_RUNNER_INFERYARD_POLYSTRATA_UI_APP=str(app), TEST_RUNNER_INFERYARD_POLYSTRATA_UI_HOME=str(home), TEST_RUNNER_INFERYARD_POLYSTRATA_UI_HOST_LOCK_DIR=str(host_lock_dir), TEST_RUNNER_INFERYARD_POLYSTRATA_UI_MODEL=staged.model_name)
        return execute_xcode_suite(
            xcode_command(derived_data, output=output, only_testing="PreviewUITests/PolystrataRealUITests", timeout=1800),
            env, output, suite="polystrata-real", label="PolyStrata real UI E2E", pass_marker=PASS_MARKER,
            test_name="PolystrataRealUITests", extra_manifest={"model": staged.model_name, "app": str(app)},
            workspace_for_report=workspace, post_check=lambda code, _log: (code, {"runs": _collect_run_summaries(workspace)}),
        )
    finally:
        terminate_workspace_processes(workspace)
        if not args.keep_workspace:
            shutil.rmtree(workspace, ignore_errors=True)
        verify_dir_unchanged("host PolyStrata working_directory", staged.src_work_dir, staged.work_snapshot)
        verify_dir_unchanged("host PolyStrata data_dir", staged.src_data_dir, staged.data_snapshot)


if __name__ == "__main__":
    raise SystemExit(main())
