"""Run native macOS UI E2E for the full Remote Machine lifecycle over loopback 127.0.0.1."""

from __future__ import annotations

import argparse
import os
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

from remote_node_stage import (
    FAKE_ENGINE_DIR_NAME, SYNTHETIC_GGUF_FILENAME, RemoteAgentController, StagedRemoteEnv,
    stage_fake_llama_server, stage_remote_agent_environment,
)
from ui_runner_common import (
    STUDIO_DIR, add_real_ui_args, build_local_inferyardd, build_local_studio_app, dump_log_tails,
    execute_xcode_suite, preflight_desktop, require_unlocked_desktop, resolve_derived_data,
    run_build_only, terminate_workspace_processes, verify_host_inferyard_unchanged,
    xcode_command as _xcode_command,
)

SUITE_NAME = "remote-node-loopback"
ONLY_TESTING = "PreviewUITests/RemoteNodeLoopbackUITests"
PASS_MARKER = "Test Case '-[PreviewUITests.RemoteNodeLoopbackUITests testRemoteNodeLoopbackFullLifecycle]' passed"
DEFAULT_TIMEOUT_SECONDS = 480


def terminate_run_processes(output: Path) -> None:
    terminate_workspace_processes(output, force_after=2.0)


def main(argv: list[str] | None = None, *, host_home: Path | None = None) -> int:
    p = argparse.ArgumentParser(description=__doc__)
    add_real_ui_args(p, Path("build/remote-node-ui-e2e"), allow_build_only=True, out_dir_alias=True, default_timeout=DEFAULT_TIMEOUT_SECONDS, include_cli=False)
    p.add_argument("--inferyardd", type=Path, default=None, help="prebuilt inferyardd binary")
    args = p.parse_args(argv)
    if sys.platform != "darwin":
        p.error("remote node loopback UI E2E requires macOS, an unlocked desktop, and Xcode")
    if args.timeout < 30:
        p.error("--timeout must be at least 30 seconds")
    args.out_dir.mkdir(parents=True, exist_ok=True)
    derived_data = resolve_derived_data(args.out_dir, args.derived_data)
    derived_data.mkdir(parents=True, exist_ok=True)
    if args.build_only:
        return run_build_only(derived_data, label="UI e2e", runner=subprocess.run)

    explicit_daemon = args.inferyardd.expanduser().resolve() if args.inferyardd else None
    if explicit_daemon is not None and not explicit_daemon.is_file():
        p.error(f"inferyardd binary is missing: {explicit_daemon}")
    preflight_desktop(p, require_unlocked_desktop)
    output = Path(tempfile.mkdtemp(prefix="run-", dir=args.out_dir.resolve()))
    app = args.app.expanduser().resolve() if args.app is not None else build_local_studio_app(STUDIO_DIR, output, bundle_id=f"local.inferyard.studio-remote-ui.{output.name}")
    if not app.is_dir():
        shutil.rmtree(output, ignore_errors=True)
        p.error(f"Studio .app bundle is missing: {app}")
    daemon = explicit_daemon if explicit_daemon is not None else build_local_inferyardd(output)
    staged: StagedRemoteEnv = stage_remote_agent_environment(output, host_home=host_home, stage_engine_fn=stage_fake_llama_server)
    try:
        print(f"Remote node loopback UI E2E artifacts: {output}", flush=True)
        cmd = _xcode_command(derived_data, action="test-without-building" if args.test_without_building else "test", output=output, only_testing=ONLY_TESTING, timeout=args.timeout)
        with RemoteAgentController(daemon, staged, output) as ctrl:
            env = {
                **os.environ, "TEST_RUNNER_INFERYARD_REMOTE_UI_APP": str(app), "TEST_RUNNER_INFERYARD_REMOTE_UI_HOME": str(staged.home),
                "TEST_RUNNER_INFERYARD_REMOTE_UI_WORKSPACE": str(staged.workspace), "TEST_RUNNER_INFERYARD_HOST_LOCK_DIR": str(staged.host_lock_dir),
                "TEST_RUNNER_INFERYARD_REMOTE_UI_DAEMON": str(daemon), "TEST_RUNNER_INFERYARD_REMOTE_UI_AGENT_DIR": str(staged.agent_state_dir),
                "TEST_RUNNER_INFERYARD_REMOTE_UI_AGENT_WORKSPACE": str(staged.agent_workspace), "TEST_RUNNER_INFERYARD_REMOTE_UI_AGENT_LOCK_DIR": str(staged.agent_lock_dir),
                "TEST_RUNNER_INFERYARD_REMOTE_UI_CTRL_URL": ctrl.url,
            }
            return execute_xcode_suite(
                cmd, env, output, suite=SUITE_NAME, label="Remote node loopback UI E2E", pass_marker=PASS_MARKER, test_name="RemoteNodeLoopbackUITests",
                extra_manifest={"app": str(app), "daemon": str(daemon), "workspace": str(staged.workspace), "agent_dir": str(staged.agent_state_dir), "agent_workspace": str(staged.agent_workspace)},
                runner=subprocess.run, on_failure=lambda _log: dump_log_tails((output / "join.log", output / "connect.log")),
            )
    finally:
        terminate_run_processes(output)
        if not args.keep_workspace:
            for d in (staged.workspace, staged.agent_workspace, staged.agent_state_dir, staged.agent_home, staged.agent_lock_dir, staged.host_lock_dir, output / "bin"):
                shutil.rmtree(d, ignore_errors=True)
            if args.app is None:
                shutil.rmtree(output / "app", ignore_errors=True)
        verify_host_inferyard_unchanged(staged.host_inferyard, staged.host_inferyard_snapshot, forbid_creation=True)


if __name__ == "__main__":
    raise SystemExit(main())
