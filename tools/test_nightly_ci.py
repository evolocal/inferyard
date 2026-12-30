"""Unit tests for Nightly CI runner busy fallback, host-lock probing, and macOS DMG detach."""

from __future__ import annotations

import io
import json
import os
import re
import subprocess
import sys
import tempfile
import unittest
import urllib.request
from collections.abc import Callable
from pathlib import Path
from types import TracebackType

sys.path.insert(0, str(Path(__file__).resolve().parent))
import release_ci

REPO_ROOT = Path(__file__).resolve().parents[1]


def _extract_step_script(rel_path: str, step_name: str) -> str:
    lines = (REPO_ROOT / rel_path).read_text(encoding="utf-8").splitlines()
    start = next(i for i, line in enumerate(lines) if f"name: {step_name}" in line)
    run_idx = next(i for i in range(start + 1, len(lines)) if lines[i].lstrip() == "run: |")
    body: list[str] = []
    indent = len(lines[run_idx]) - len(lines[run_idx].lstrip()) + 2
    for line in lines[run_idx + 1 :]:
        if line.strip() and (len(line) - len(line.lstrip())) < indent:
            break
        body.append(line[indent:] if len(line) >= indent else "")
    return "\n".join(body) + "\n"


def _extract_job_block(workflow_text: str, job_name: str) -> str:
    jobs_idx = workflow_text.find("\njobs:\n")
    assert jobs_idx != -1, "jobs: section not found"
    jobs_text = workflow_text[jobs_idx:]
    marker = f"\n  {job_name}:\n"
    idx = jobs_text.find(marker)
    assert idx != -1, f"job {job_name!r} not found"
    rest = jobs_text[idx + 1 :]
    m = re.search(r"\n  [A-Za-z0-9_-]+:\n", rest[len(job_name) + 3 :])
    return rest if m is None else rest[: len(job_name) + 3 + m.start()]


class _FakeResp(io.BytesIO):
    def __enter__(self) -> _FakeResp:
        return self

    def __exit__(self, *_: type[BaseException] | BaseException | TracebackType | None) -> None:
        self.close()


def _runner_opener(body: bytes) -> Callable[[urllib.request.Request], _FakeResp]:
    def opener(req: urllib.request.Request, **_: float) -> _FakeResp:
        assert req.full_url.endswith("/actions/runners?per_page=100")
        return _FakeResp(body)
    return opener


class NightlyCITests(unittest.TestCase):
    def test_select_darwin_runner_skips_busy_self_hosted_runners(self) -> None:
        labels = [{"name": "self-hosted"}, {"name": "macOS"}, {"name": "ARM64"}]
        all_busy = json.dumps({"runners": [{"status": "online", "busy": True, "labels": labels}]}).encode("utf-8")
        out, reason = release_ci.select_darwin_runner(token="tok", repo="o/r", self_hosted_var="", opener=_runner_opener(all_busy))
        self.assertEqual((out["is_self_hosted"], json.loads(out["runner_json"])), ("false", "macos-15"))
        self.assertIn("busy", reason)

        mixed = json.dumps({"runners": [{"status": "online", "busy": True, "labels": labels}, {"status": "online", "busy": False, "labels": labels}]}).encode("utf-8")
        out2, reason2 = release_ci.select_darwin_runner(token="tok", repo="o/r", self_hosted_var="", opener=_runner_opener(mixed))
        self.assertEqual((out2["is_self_hosted"], json.loads(out2["runner_json"])), ("true", ["self-hosted", "macOS", "ARM64"]))
        self.assertIn("idle", reason2)

    @unittest.skipIf(sys.platform == "win32", "Unix flock host lock probe is macOS/Linux only")
    def test_check_host_lock_idle_dirty_held_and_symlink(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            lock_dir = Path(td)
            self.assertIsNone(release_ci.check_host_lock(lock_dir))
            self.assertEqual(release_ci.main(["check-host-lock", "--lock-dir", str(lock_dir)]), 0)

            state_path = lock_dir / "inferyard-host.state.json"
            state_path.write_text(json.dumps({"dirty": False, "run_id": "clean-1"}), encoding="utf-8")
            self.assertIsNone(release_ci.check_host_lock(lock_dir))

            state_path.write_text(json.dumps({"dirty": True, "run_id": "dirty-1", "pid": 4242}), encoding="utf-8")
            dirty_reason = release_ci.check_host_lock(lock_dir) or ""
            self.assertIn("dirty-1", dirty_reason)
            self.assertEqual(release_ci.main(["check-host-lock", "--lock-dir", str(lock_dir)]), release_ci.HOST_LOCK_UNAVAILABLE_EXIT_CODE)

            state_path.write_text(json.dumps({"dirty": False, "run_id": "live-bench-9", "pid": 9999}), encoding="utf-8")
            lock_path = lock_dir / "inferyard-host.lock"
            lock_path.touch(mode=0o600)
            holder = subprocess.Popen(
                [sys.executable, "-c", "import fcntl, sys; f=open(sys.argv[1],'r+b'); fcntl.flock(f.fileno(),fcntl.LOCK_EX); print('LOCKED',flush=True); sys.stdin.read()", str(lock_path)],
                stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True,
            )
            try:
                assert holder.stdout is not None
                self.assertEqual(holder.stdout.readline().strip(), "LOCKED")
                held_reason = release_ci.check_host_lock(lock_dir) or ""
                self.assertIn("live-bench-9", held_reason)
                self.assertEqual(release_ci.main(["check-host-lock", "--lock-dir", str(lock_dir)]), release_ci.HOST_LOCK_UNAVAILABLE_EXIT_CODE)
            finally:
                if holder.stdin:
                    holder.stdin.close()
                if holder.stdout:
                    holder.stdout.close()
                holder.wait(timeout=10)
            self.assertIsNone(release_ci.check_host_lock(lock_dir))

            target = lock_dir / "real-target"
            target.write_text("", encoding="utf-8")
            lock_path.unlink()
            lock_path.symlink_to(target)
            self.assertIn("symlink", release_ci.check_host_lock(lock_dir) or "")

    def test_macos_dmg_cleanup_script_retries_and_propagates_errors(self) -> None:
        if os.name != "posix":
            self.skipTest("bash DMG cleanup script test requires POSIX")
        detach_script = REPO_ROOT / "tools/detach_macos_dmg.sh"

        def run_case(mode: str) -> tuple[int, list[str], bool]:
            with tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                bin_dir, work_dir, temp_dir = root / "bin", root / "studio", root / "temp"
                mount_dir = temp_dir / "inferyard-studio-nightly-dmg-50425407705-1"
                for d in (bin_dir, work_dir, mount_dir):
                    d.mkdir(parents=True)
                log_file, state_file = root / "calls.log", root / "detach_count"
                state_file.write_text("0", encoding="utf-8")
                (bin_dir / "sleep").write_text('#!/bin/sh\necho sleep >> "$STUB_LOG"\n', encoding="utf-8")
                (bin_dir / "sleep").chmod(0o755)
                (bin_dir / "hdiutil").write_text(
                    '#!/bin/sh\ncmd="$1"; shift\necho "hdiutil:$cmd:$*" >> "$STUB_LOG"\n'
                    'if [ "$cmd" = info ]; then\n'
                    '  [ "$STUB_MODE" = info_fail ] && exit 1\n'
                    '  printf \'/dev/disk8s1\\tApple_HFS\\t%s/inferyard-studio-nightly-dmg\\n\' "$RUNNER_TEMP"\n'
                    '  printf \'/dev/disk9s1\\tApple_HFS\\t%s0\\n\' "$MOUNT_POINT"\n'
                    '  [ "$STUB_MODE" = sibling_mount_only ] && exit 0\n'
                    '  if [ "$STUB_MODE" = resolved_path ]; then printf \'/dev/disk10s1\\tApple_HFS\\t%s\\n\' "$REAL_MOUNT_POINT"; else printf \'/dev/disk10s1\\tApple_HFS\\t%s\\n\' "$MOUNT_POINT"; fi\n'
                    '  if [ "$STUB_MODE" = big_info ]; then i=0; while [ "$i" -lt 4000 ]; do echo "padding-$i-0123456789abcdef"; i=$((i+1)); done; fi\n'
                    '  exit 0\nfi\n'
                    'if [ "$cmd" = detach ]; then\n'
                    '  if [ "$1" = -force ]; then [ "$STUB_MODE" = force_fail ] && exit 16; exit 0; fi\n'
                    '  c=$(cat "$STUB_COUNT"); c=$((c+1)); echo "$c" > "$STUB_COUNT"\n'
                    '  [ "$STUB_MODE" = transient_busy ] && [ "$c" -lt 3 ] && exit 16\n'
                    '  if [ "$STUB_MODE" = persistent_busy ] || [ "$STUB_MODE" = force_fail ]; then exit 16; fi\n'
                    '  exit 0\nfi\nexit 1\n',
                    encoding="utf-8",
                )
                (bin_dir / "hdiutil").chmod(0o755)
                env = {
                    **os.environ, "PATH": f"{bin_dir}:{os.environ.get('PATH', '')}",
                    "RUNNER_TEMP": str(temp_dir), "MOUNT_POINT": str(mount_dir),
                    "REAL_MOUNT_POINT": str(mount_dir.resolve()), "STUB_LOG": str(log_file),
                    "STUB_COUNT": str(state_file), "STUB_MODE": mode,
                }
                res = subprocess.run(["bash", "--noprofile", "--norc", str(detach_script)], cwd=work_dir, env=env, capture_output=True, text=True, check=False)
                calls = log_file.read_text(encoding="utf-8").splitlines() if log_file.exists() else []
                return res.returncode, calls, not mount_dir.exists()

        cases = (
            ("transient_busy", 0, True, 3, 0), ("persistent_busy", 0, True, 5, 1),
            ("big_info", 0, True, 1, 0), ("resolved_path", 0, True, 1, 0),
            ("sibling_mount_only", 0, True, 0, 0), ("force_fail", 16, False, 5, 1),
        )
        for mode, want_rc, want_rm, want_normal, want_force in cases:
            with self.subTest(mode=mode):
                rc, calls, removed = run_case(mode)
                self.assertEqual((rc, removed), (want_rc, want_rm))
                self.assertEqual(sum(1 for c in calls if c.startswith("hdiutil:detach:") and "-force" not in c), want_normal)
                self.assertEqual(sum(1 for c in calls if "-force" in c), want_force)
        rc, _, removed = run_case("info_fail")
        self.assertNotEqual(rc, 0)
        self.assertFalse(removed)

    def test_pr_scope_detection_handles_large_diffs_without_sigpipe(self) -> None:
        if os.name != "posix":
            self.skipTest("bash workflow scope test requires POSIX")

        def run_scope(
            rel_path: str,
            step_name: str,
            changed_lines: list[str],
            *,
            event_name: str = "pull_request",
            pr_base_sha: str = "abc123",
            pr_labels: str = "",
            merge_group_base_sha: str = "",
        ) -> dict[str, str]:
            script = _extract_step_script(rel_path, step_name)
            with tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                bin_dir, out_file, diff_file = root / "bin", root / "github_output", root / "diff.txt"
                bin_dir.mkdir()
                out_file.write_text("", encoding="utf-8")
                diff_file.write_text("\n".join(changed_lines) + ("\n" if changed_lines else ""), encoding="utf-8")
                git_stub = bin_dir / "git"
                git_stub.write_text(
                    '#!/bin/sh\n'
                    'if [ "$1" = "cat-file" ]; then exit 0; fi\n'
                    'if [ "$1" = "diff" ]; then cat "$STUB_DIFF_FILE"; exit 0; fi\n'
                    'exit 1\n',
                    encoding="utf-8",
                )
                git_stub.chmod(0o755)
                env = {k: v for k, v in os.environ.items() if k != "BASH_ENV"}
                env.update({
                    "PATH": f"{bin_dir}:{os.environ.get('PATH', '')}",
                    "GITHUB_OUTPUT": str(out_file),
                    "EVENT_NAME": event_name,
                    "PR_BASE_SHA": pr_base_sha,
                    "PR_LABELS": pr_labels,
                    "MERGE_GROUP_BASE_SHA": merge_group_base_sha,
                    "STUB_DIFF_FILE": str(diff_file),
                })
                res = subprocess.run(["bash", "--noprofile", "--norc", "-c", script], cwd=REPO_ROOT, env=env, capture_output=True, text=True, check=False)
                self.assertEqual(res.returncode, 0, msg=f"{rel_path} failed: {res.stderr}")
                outputs: dict[str, str] = {}
                for raw in out_file.read_text(encoding="utf-8").splitlines():
                    k, sep, v = raw.partition("=")
                    if sep:
                        outputs[k] = v
                return outputs

        large_diff = [
            "cmd/inferyard/main.go",
            "internal/hostlock/lock.go",
            "internal/platforms/host_windows.go",
            "studio/internal/core/service.go",
            "studio/internal/pages/dashboard.go",
            "studio/scripts/build.py",
            "scripts/install.ps1",
            "models/catalog.json",
            "studio/VERSION",
            *[f"docs/padding/file_{i:04d}_with_extra_segment_to_exceed_pipe_buffer.md" for i in range(2500)],
        ]
        all_flags = (
            "run_pluvy", "run_core", "run_studio", "run_python", "run_contracts",
            "run_governance", "run_version", "run_race", "run_cross", "run_windows", "win_install",
        )
        studio_out = run_scope(".github/workflows/studio-check.yml", "Determine tiered CI scope", large_diff)
        self.assertEqual((studio_out.get("full_ci"), studio_out.get("fast_path"), studio_out.get("is_merge_group"), studio_out.get("base_sha")), ("false", "none", "false", "abc123"))
        for key in all_flags:
            self.assertEqual(studio_out.get(key), "true", msg=f"studio-check {key}={studio_out.get(key)!r}")
        self.assertIn("./cmd/inferyard", studio_out.get("core_l2_pkgs", "").split())
        self.assertIn("./internal/core", studio_out.get("studio_l2_pkgs", "").split())

        empty_studio = run_scope(".github/workflows/studio-check.yml", "Determine tiered CI scope", [])
        self.assertEqual((empty_studio.get("fast_path"), empty_studio.get("is_merge_group")), ("none", "false"))
        for key in all_flags:
            self.assertEqual(empty_studio.get(key), "false", msg=f"empty studio-check {key}={empty_studio.get(key)!r}")

        verified_only = run_scope(".github/workflows/studio-check.yml", "Determine tiered CI scope", ["engines/verified.json"])
        self.assertEqual((verified_only.get("fast_path"), verified_only.get("run_contracts")), ("engines_verified_only", "true"))
        for key in (k for k in all_flags if k != "run_contracts"):
            self.assertEqual(verified_only.get(key), "false", msg=f"verified-only {key}={verified_only.get(key)!r}")

        ver_only = run_scope(".github/workflows/studio-check.yml", "Determine tiered CI scope", ["studio/VERSION", "CHANGELOG.md"])
        self.assertEqual((ver_only.get("fast_path"), ver_only.get("run_version")), ("release_version_only", "true"))
        for key in (k for k in all_flags if k != "run_version"):
            self.assertEqual(ver_only.get(key), "false", msg=f"version-only {key}={ver_only.get(key)!r}")

        tools_only = run_scope(".github/workflows/studio-check.yml", "Determine tiered CI scope", ["tools/daily_ops_preflight.py"])
        self.assertEqual((tools_only.get("run_python"), tools_only.get("python_test_dirs"), tools_only.get("run_pluvy"), tools_only.get("run_windows")), ("true", "tools", "true", "false"))

        mg_fast = run_scope(
            ".github/workflows/studio-check.yml", "Determine tiered CI scope", ["studio/VERSION", "CHANGELOG.md"],
            event_name="merge_group", pr_base_sha="", merge_group_base_sha="deadbeef",
        )
        self.assertEqual((mg_fast.get("is_merge_group"), mg_fast.get("fast_path"), mg_fast.get("base_sha")), ("true", "release_version_only", "deadbeef"))

        mg_full = run_scope(
            ".github/workflows/studio-check.yml", "Determine tiered CI scope", ["internal/engine/driver_splash.go"],
            event_name="merge_group", pr_base_sha="", merge_group_base_sha="deadbeef",
        )
        self.assertEqual((mg_full.get("is_merge_group"), mg_full.get("fast_path"), mg_full.get("base_sha"), mg_full.get("full_ci")), ("true", "none", "deadbeef", "false"))

        dispatch_full = run_scope(
            ".github/workflows/studio-check.yml", "Determine tiered CI scope", [],
            event_name="workflow_dispatch", pr_base_sha="",
        )
        self.assertEqual((dispatch_full.get("is_merge_group"), dispatch_full.get("full_ci"), dispatch_full.get("run_core"), dispatch_full.get("win_install")), ("true", "true", "true", "true"))

        for ui_path in ("studio/internal/design/tokens.go", "studio/internal/design/shell/shell.go", "studio/internal/dots/lattice.go"):
            with self.subTest(ui_path=ui_path):
                out = run_scope(".github/workflows/studio-check.yml", "Determine tiered CI scope", [ui_path])
                self.assertEqual((out.get("run_studio"), out.get("run_windows")), ("true", "true"))
                self.assertTrue(out.get("win_studio_pkgs", "").split())

    def test_unified_workflow_topology_invariants(self) -> None:
        wf_dir = REPO_ROOT / ".github/workflows"
        for removed in ("package-check.yml", "nightly.yml", "nightly-macos.yml", "engine-gate-daily.yml"):
            self.assertFalse((wf_dir / removed).exists(), msg=f"legacy workflow should be removed: {removed}")
        daily_text = (wf_dir / "daily.yml").read_text(encoding="utf-8")
        self.assertIn("workflow_dispatch:", daily_text)
        self.assertNotIn("\n  schedule:", daily_text)
        self.assertIn("./.github/actions/macos-xcuitest", daily_text)
        self.assertTrue((REPO_ROOT / ".github/actions/macos-xcuitest/action.yml").is_file())
        sync_text = (wf_dir / "sync-r2-engines.yml").read_text(encoding="utf-8")
        self.assertIn("workflow_dispatch:", sync_text)
        self.assertNotIn("schedule:", sync_text)
        self.assertNotIn("\n  push:", sync_text)

        xcui_text = (REPO_ROOT / ".github/actions/macos-xcuitest/action.yml").read_text(encoding="utf-8")
        eg_text = (wf_dir / "engine-gate.yml").read_text(encoding="utf-8")
        for label, text in (("daily.yml", daily_text), ("engine-gate.yml", eg_text), ("macos-xcuitest", xcui_text)):
            self.assertNotIn("SmolLM2-135M", text, msg=f"stale SmolLM2-135M reference in {label}")
            self.assertNotIn("hf-mirror.com", text, msg=f"stale hf-mirror.com reference in {label}")
        self.assertNotIn("updates.evolocal.ai/engines/blobs/", daily_text)
        self.assertIn("tools/model_e2e/fetch_assets.py", daily_text)
        self.assertIn("--account-id \"${R2_ACCOUNT_ID}\"", daily_text)
        self.assertIn("--soft-gb 7.5", daily_text)
        self.assertIn("cleanup-source-staging:", daily_text)
        self.assertIn("--extra-key \"engines/staging/${SOURCE_SHA256}/repo-source.tar.gz\"", daily_text)
        win_block = daily_text.split("  engine-gate-windows:", 1)[1].split("  engine-gate-finalize:", 1)[0]
        self.assertIn("timeout-minutes: 30", win_block)
        self.assertIn('"--prepare-timeout", "600"', win_block)

    def test_studio_check_and_daily_ui_package_coverage(self) -> None:
        wf_dir = REPO_ROOT / ".github/workflows"
        studio_text = (wf_dir / "studio-check.yml").read_text(encoding="utf-8")
        daily_text = (wf_dir / "daily.yml").read_text(encoding="utf-8")

        for label, block in (
            ("studio-check windows-pr-gate", _extract_job_block(studio_text, "windows-pr-gate")),
            ("studio-check mq-pages-race", _extract_job_block(studio_text, "mq-pages-race")),
            ("studio-check mq-windows-full", _extract_job_block(studio_text, "mq-windows-full")),
            ("daily linux-race", _extract_job_block(daily_text, "linux-race")),
            ("daily macos-suite", _extract_job_block(daily_text, "macos-suite")),
        ):
            for pkg in ("./internal/pages", "./internal/design", "./internal/dots"):
                self.assertIn(pkg, block, msg=f"{label} missing {pkg}")

        ci_gate_block = _extract_job_block(studio_text, "ci-gate")
        for job in ("scope", "fast-path", "linux-pr-gate", "windows-pr-gate", "race-pr-gate", "mq-linux-full", "mq-pages-race", "mq-windows-full"):
            self.assertIn(job, ci_gate_block, msg=f"ci-gate missing dependency/check for {job}")
        self.assertNotIn("actions/cache@", studio_text)
        self.assertNotIn("actions/cache/save@", studio_text)

    def test_daily_force_all_sets_is_weekly(self) -> None:
        if os.name != "posix":
            self.skipTest("bash daily scope test requires POSIX")
        script = _extract_step_script(".github/workflows/daily.yml", "Compute Nightly scope and weekly sweep")

        def run_gate(weekday: str, force_all: str, run_nightly: str, recent_commit: str) -> dict[str, str]:
            with tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                bin_dir, out_file = root / "bin", root / "github_output"
                bin_dir.mkdir()
                out_file.write_text("", encoding="utf-8")
                date_stub = bin_dir / "date"
                date_stub.write_text('#!/bin/sh\necho "$STUB_WEEKDAY"\n', encoding="utf-8")
                date_stub.chmod(0o755)
                git_stub = bin_dir / "git"
                git_stub.write_text('#!/bin/sh\n[ -n "$STUB_RECENT" ] && echo "$STUB_RECENT"\nexit 0\n', encoding="utf-8")
                git_stub.chmod(0o755)
                env = {k: v for k, v in os.environ.items() if k != "BASH_ENV"}
                env.update({
                    "PATH": f"{bin_dir}:{os.environ.get('PATH', '')}",
                    "GITHUB_OUTPUT": str(out_file),
                    "FORCE_ALL": force_all,
                    "RUN_NIGHTLY": run_nightly,
                    "STUB_WEEKDAY": weekday,
                    "STUB_RECENT": recent_commit,
                })
                res = subprocess.run(["bash", "--noprofile", "--norc", "-c", script], env=env, capture_output=True, text=True, check=False)
                self.assertEqual(res.returncode, 0, msg=res.stderr)
                return dict(line.split("=", 1) for line in out_file.read_text(encoding="utf-8").splitlines() if "=" in line)

        cases = (
            ("2", "true", "true", "", "true", "true"),
            ("2", "false", "true", "", "false", "false"),
            ("2", "false", "true", "abc1234 feat: test", "false", "true"),
            ("6", "false", "true", "", "true", "true"),
            ("2", "true", "false", "", "true", "false"),
        )
        for weekday, force_all, run_nightly, recent, want_weekly, want_nightly in cases:
            with self.subTest(weekday=weekday, force_all=force_all, run_nightly=run_nightly, recent=bool(recent)):
                got = run_gate(weekday, force_all, run_nightly, recent)
                self.assertEqual((got.get("is_weekly"), got.get("nightly_should_run")), (want_weekly, want_nightly))

    def test_weekly_native_ui_jobs_harden_exit_codes_and_headless_xvfb(self) -> None:
        daily_text = (REPO_ROOT / ".github/workflows/daily.yml").read_text(encoding="utf-8")
        linux_block = _extract_job_block(daily_text, "weekly-linux-ui")
        win_block = _extract_job_block(daily_text, "weekly-windows-ui")

        for label, block in (("weekly-linux-ui", linux_block), ("weekly-windows-ui", win_block)):
            self.assertNotIn("continue-on-error:", block, msg=f"{label} must not use blanket continue-on-error")
            for token in ("75", "76", "::warning::", "::error::"):
                self.assertIn(token, block, msg=f"{label} missing {token}")
        self.assertIn("xvfb-run -a", linux_block)
        self.assertIn("dbus-run-session --", linux_block)
        self.assertIn('exit "$rc"', linux_block)
        self.assertIn("$LASTEXITCODE", win_block)
        self.assertIn("exit $rc", win_block)

        if os.name != "posix":
            return
        script = _extract_step_script(".github/workflows/daily.yml", "Build release Studio binary and run Linux AT-SPI smoke")

        def run_linux_step(
            *, smoke_rc: int, display: str = "", wayland: str = "", dbus: str = ""
        ) -> tuple[int, str, str, list[str]]:
            with tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                bin_dir, runner_temp, log_file = root / "bin", root / "temp", root / "calls.log"
                bin_dir.mkdir()
                runner_temp.mkdir()
                (bin_dir / "mise").write_text(
                    '#!/bin/sh\necho "mise:${GIO_USE_VFS:-}:$*" >> "$STUB_LOG"\n'
                    'case "$*" in *smoke_linux_atspi.py*) exit "$STUB_SMOKE_RC" ;; esac\nexit 0\n',
                    encoding="utf-8",
                )
                (bin_dir / "mise").chmod(0o755)
                (bin_dir / "xvfb-run").write_text(
                    '#!/bin/sh\necho "xvfb-run:$1" >> "$STUB_LOG"\nshift\nexec "$@"\n',
                    encoding="utf-8",
                )
                (bin_dir / "xvfb-run").chmod(0o755)
                (bin_dir / "dbus-run-session").write_text(
                    '#!/bin/sh\necho "dbus-run-session:$1" >> "$STUB_LOG"\nshift\nexec "$@"\n',
                    encoding="utf-8",
                )
                (bin_dir / "dbus-run-session").chmod(0o755)
                env = {k: v for k, v in os.environ.items() if k not in ("BASH_ENV", "DISPLAY", "WAYLAND_DISPLAY", "DBUS_SESSION_BUS_ADDRESS")}
                env.update({
                    "PATH": f"{bin_dir}:{os.environ.get('PATH', '')}",
                    "RUNNER_TEMP": str(runner_temp),
                    "STUB_LOG": str(log_file),
                    "STUB_SMOKE_RC": str(smoke_rc),
                })
                if display:
                    env["DISPLAY"] = display
                if wayland:
                    env["WAYLAND_DISPLAY"] = wayland
                if dbus:
                    env["DBUS_SESSION_BUS_ADDRESS"] = dbus
                res = subprocess.run(["bash", "--noprofile", "--norc", "-c", script], env=env, capture_output=True, text=True, check=False)
                calls = log_file.read_text(encoding="utf-8").splitlines() if log_file.exists() else []
                return res.returncode, res.stdout, res.stderr, calls

        rc0, out0, _, calls0 = run_linux_step(smoke_rc=0)
        self.assertEqual(rc0, 0)
        self.assertNotIn("::warning::", out0)
        self.assertIn("xvfb-run:-a", calls0)
        self.assertIn("dbus-run-session:--", calls0)
        self.assertTrue(any(c.startswith("mise:local:exec -- python studio/tests/ui/smoke_linux_atspi.py") for c in calls0))

        rc_dbus, _, _, calls_dbus = run_linux_step(smoke_rc=0, dbus="unix:path=/tmp/bus")
        self.assertEqual(rc_dbus, 0)
        self.assertIn("xvfb-run:-a", calls_dbus)
        self.assertFalse(any(c.startswith("dbus-run-session:") for c in calls_dbus))

        rc_disp, _, _, calls_disp = run_linux_step(smoke_rc=0, display=":0")
        self.assertEqual(rc_disp, 0)
        self.assertFalse(any(c.startswith("xvfb-run:") for c in calls_disp))

        for skip_rc in (75, 76):
            with self.subTest(skip_rc=skip_rc):
                rc_skip, out_skip, _, _ = run_linux_step(smoke_rc=skip_rc)
                self.assertEqual(rc_skip, 0)
                self.assertIn("::warning::", out_skip)
                self.assertIn(str(skip_rc), out_skip)

        rc_fail, _, err_fail, _ = run_linux_step(smoke_rc=1)
        self.assertEqual(rc_fail, 1)
        self.assertIn("::error::", err_fail)


if __name__ == "__main__":
    unittest.main()
