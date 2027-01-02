"""Unit tests for Nightly CI runner busy fallback, host-lock probing, and macOS DMG detach."""

from __future__ import annotations

import io
import json
import os
import re
import shutil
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
        labels = [{"name": "self-hosted"}, {"name": "macOS"}, {"name": "ARM64"}, {"name": "macos-build"}]
        all_busy = json.dumps({"runners": [{"status": "online", "busy": True, "labels": labels}]}).encode("utf-8")
        out, reason = release_ci.select_darwin_runner(token="tok", repo="o/r", self_hosted_var="", opener=_runner_opener(all_busy))
        self.assertEqual((out["is_self_hosted"], json.loads(out["runner_json"])), ("false", "macos-15"))
        self.assertIn("busy", reason)

        mixed = json.dumps({"runners": [{"status": "online", "busy": True, "labels": labels}, {"status": "online", "busy": False, "labels": labels}]}).encode("utf-8")
        out2, reason2 = release_ci.select_darwin_runner(token="tok", repo="o/r", self_hosted_var="", opener=_runner_opener(mixed))
        self.assertEqual((out2["is_self_hosted"], json.loads(out2["runner_json"])), ("true", ["self-hosted", "macOS", "ARM64", "macos-build"]))
        self.assertIn("idle", reason2)

    @unittest.skipIf(sys.platform == "win32", "Unix flock host lock probe is macOS/Linux only")
    def test_check_host_lock_idle_dirty_held_and_symlink(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            lock_dir = Path(td)
            self.assertIsNone(release_ci.check_host_lock(lock_dir))
            self.assertEqual(release_ci.main(["check-host-lock", "--lock-dir", str(lock_dir)]), 0)
            state_path, lock_path = lock_dir / "inferyard-host.state.json", lock_dir / "inferyard-host.lock"
            state_path.write_text(json.dumps({"dirty": False, "run_id": "clean-1"}), encoding="utf-8")
            self.assertIsNone(release_ci.check_host_lock(lock_dir))
            state_path.write_text(json.dumps({"dirty": True, "run_id": "dirty-1", "pid": 4242}), encoding="utf-8")
            self.assertIn("dirty-1", release_ci.check_host_lock(lock_dir) or "")
            self.assertEqual(release_ci.main(["check-host-lock", "--lock-dir", str(lock_dir)]), release_ci.HOST_LOCK_UNAVAILABLE_EXIT_CODE)
            state_path.write_text(json.dumps({"dirty": False, "run_id": "live-bench-9", "pid": 9999}), encoding="utf-8")
            lock_path.touch(mode=0o600)
            holder = subprocess.Popen(
                [sys.executable, "-c", "import fcntl, sys; f=open(sys.argv[1],'r+b'); fcntl.flock(f.fileno(),fcntl.LOCK_EX); print('LOCKED',flush=True); sys.stdin.read()", str(lock_path)],
                stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True,
            )
            try:
                assert holder.stdout is not None and holder.stdin is not None
                self.assertEqual(holder.stdout.readline().strip(), "LOCKED")
                self.assertIn("live-bench-9", release_ci.check_host_lock(lock_dir) or "")
                self.assertEqual(release_ci.main(["check-host-lock", "--lock-dir", str(lock_dir)]), release_ci.HOST_LOCK_UNAVAILABLE_EXIT_CODE)
            finally:
                for stream in (holder.stdin, holder.stdout):
                    if stream:
                        stream.close()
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
                for name, body in (
                    ("sleep", '#!/bin/sh\necho sleep >> "$STUB_LOG"\n'),
                    (
                        "hdiutil",
                        '#!/bin/sh\ncmd="$1"; shift\necho "hdiutil:$cmd:$*" >> "$STUB_LOG"\n'
                        'if [ "$cmd" = info ]; then\n  [ "$STUB_MODE" = info_fail ] && exit 1\n'
                        '  printf \'/dev/disk8s1\\tApple_HFS\\t%s/inferyard-studio-nightly-dmg\\n\' "$RUNNER_TEMP"\n'
                        '  printf \'/dev/disk9s1\\tApple_HFS\\t%s0\\n\' "$MOUNT_POINT"\n'
                        '  [ "$STUB_MODE" = sibling_mount_only ] && exit 0\n'
                        '  if [ "$STUB_MODE" = resolved_path ]; then printf \'/dev/disk10s1\\tApple_HFS\\t%s\\n\' "$REAL_MOUNT_POINT"; else printf \'/dev/disk10s1\\tApple_HFS\\t%s\\n\' "$MOUNT_POINT"; fi\n'
                        '  if [ "$STUB_MODE" = big_info ]; then i=0; while [ "$i" -lt 4000 ]; do echo "padding-$i-0123456789abcdef"; i=$((i+1)); done; fi\n  exit 0\nfi\n'
                        'if [ "$cmd" = detach ]; then\n  if [ "$1" = -force ]; then [ "$STUB_MODE" = force_fail ] && exit 16; exit 0; fi\n'
                        '  c=$(cat "$STUB_COUNT"); c=$((c+1)); echo "$c" > "$STUB_COUNT"\n'
                        '  [ "$STUB_MODE" = transient_busy ] && [ "$c" -lt 3 ] && exit 16\n'
                        '  if [ "$STUB_MODE" = persistent_busy ] || [ "$STUB_MODE" = force_fail ]; then exit 16; fi\n  exit 0\nfi\nexit 1\n',
                    ),
                ):
                    (bin_dir / name).write_text(body, encoding="utf-8")
                    (bin_dir / name).chmod(0o755)
                env = {
                    **os.environ, "PATH": f"{bin_dir}:{os.environ.get('PATH', '')}",
                    "RUNNER_TEMP": str(temp_dir), "MOUNT_POINT": str(mount_dir),
                    "REAL_MOUNT_POINT": str(mount_dir.resolve()), "STUB_LOG": str(log_file),
                    "STUB_COUNT": str(state_file), "STUB_MODE": mode,
                }
                res = subprocess.run(["bash", "--noprofile", "--norc", str(detach_script)], cwd=work_dir, env=env, capture_output=True, text=True, check=False)
                return res.returncode, (log_file.read_text(encoding="utf-8").splitlines() if log_file.exists() else []), not mount_dir.exists()

        for mode, want_rc, want_rm, want_normal, want_force in (
            ("transient_busy", 0, True, 3, 0), ("persistent_busy", 0, True, 5, 1),
            ("big_info", 0, True, 1, 0), ("resolved_path", 0, True, 1, 0),
            ("sibling_mount_only", 0, True, 0, 0), ("force_fail", 16, False, 5, 1),
        ):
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

        def run_scope(rel_path: str, step_name: str, changed_lines: list[str], *, event_name: str = "pull_request", pr_base_sha: str = "abc123", pr_labels: str = "", merge_group_base_sha: str = "") -> dict[str, str]:
            script = _extract_step_script(rel_path, step_name)
            with tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                bin_dir, out_file, diff_file = root / "bin", root / "github_output", root / "diff.txt"
                bin_dir.mkdir()
                out_file.write_text("", encoding="utf-8")
                diff_file.write_text("\n".join(changed_lines) + ("\n" if changed_lines else ""), encoding="utf-8")
                git_stub = bin_dir / "git"
                git_stub.write_text('#!/bin/sh\nif [ "$1" = "cat-file" ]; then exit 0; fi\nif [ "$1" = "diff" ]; then cat "$STUB_DIFF_FILE"; exit 0; fi\nexit 1\n', encoding="utf-8")
                git_stub.chmod(0o755)
                env = {**{k: v for k, v in os.environ.items() if k != "BASH_ENV"}, "PATH": f"{bin_dir}:{os.environ.get('PATH', '')}", "GITHUB_OUTPUT": str(out_file), "EVENT_NAME": event_name, "PR_BASE_SHA": pr_base_sha, "PR_LABELS": pr_labels, "MERGE_GROUP_BASE_SHA": merge_group_base_sha, "STUB_DIFF_FILE": str(diff_file)}
                res = subprocess.run(["bash", "--noprofile", "--norc", "-c", script], cwd=REPO_ROOT, env=env, capture_output=True, text=True, check=False)
                self.assertEqual(res.returncode, 0, msg=f"{rel_path} failed: {res.stderr}")
                return dict(line.split("=", 1) for line in out_file.read_text(encoding="utf-8").splitlines() if "=" in line)

        large_diff = ["cmd/inferyard/main.go", "internal/hostlock/lock.go", "internal/platforms/host_windows.go", "studio/internal/core/service.go", "studio/internal/pages/dashboard.go", "studio/scripts/build.py", "scripts/install.ps1", "models/catalog.json", "studio/VERSION", *[f"docs/padding/file_{i:04d}_with_extra_segment_to_exceed_pipe_buffer.md" for i in range(2500)]]
        all_flags = ("run_pluvy", "run_core", "run_studio", "run_python", "run_contracts", "run_governance", "run_version", "run_race", "run_cross", "run_windows", "win_install")
        studio_out = run_scope(".github/workflows/studio-check.yml", "Determine tiered CI scope", large_diff)
        self.assertEqual((studio_out.get("full_ci"), studio_out.get("fast_path"), studio_out.get("is_merge_group"), studio_out.get("base_sha")), ("false", "none", "false", "abc123"))
        for key in all_flags:
            self.assertEqual(studio_out.get(key), "true", msg=f"studio-check {key}={studio_out.get(key)!r}")
        self.assertIn("./cmd/inferyard", studio_out.get("core_l2_pkgs", "").split())
        self.assertIn("./internal/core", studio_out.get("studio_l2_pkgs", "").split())
        empty_studio = run_scope(".github/workflows/studio-check.yml", "Determine tiered CI scope", [])
        self.assertEqual((empty_studio.get("fast_path"), empty_studio.get("is_merge_group"), empty_studio.get("run_studio_e2e")), ("none", "false", "false"))
        for key in all_flags:
            self.assertEqual(empty_studio.get(key), "false", msg=f"empty studio-check {key}={empty_studio.get(key)!r}")
        verified_only = run_scope(".github/workflows/studio-check.yml", "Determine tiered CI scope", ["engines/verified.json"])
        self.assertEqual((verified_only.get("fast_path"), verified_only.get("run_contracts"), verified_only.get("run_studio_e2e")), ("engines_verified_only", "true", "false"))
        for key in (k for k in all_flags if k != "run_contracts"):
            self.assertEqual(verified_only.get(key), "false", msg=f"verified-only {key}={verified_only.get(key)!r}")
        ver_only = run_scope(".github/workflows/studio-check.yml", "Determine tiered CI scope", ["studio/VERSION", "CHANGELOG.md"])
        self.assertEqual((ver_only.get("fast_path"), ver_only.get("run_version"), ver_only.get("run_studio_e2e")), ("release_version_only", "true", "false"))
        for key in (k for k in all_flags if k != "run_version"):
            self.assertEqual(ver_only.get(key), "false", msg=f"version-only {key}={ver_only.get(key)!r}")
        tools_only = run_scope(".github/workflows/studio-check.yml", "Determine tiered CI scope", ["tools/daily_ops_preflight.py"])
        self.assertEqual((tools_only.get("run_python"), tools_only.get("python_test_dirs"), tools_only.get("run_pluvy"), tools_only.get("run_windows"), tools_only.get("run_studio_e2e")), ("true", "tools", "true", "false", "false"))
        e2e_only = run_scope(".github/workflows/studio-check.yml", "Determine tiered CI scope", ["studio/tests/e2e/local_lifecycle_test.go"])
        self.assertEqual((e2e_only.get("fast_path"), e2e_only.get("run_studio_e2e"), e2e_only.get("run_pluvy"), e2e_only.get("run_core"), e2e_only.get("run_studio")), ("none", "true", "true", "false", "false"))
        swift_only = run_scope(".github/workflows/studio-check.yml", "Determine tiered CI scope", ["studio/tests/ui/ReleaseUITests.swift"])
        self.assertEqual((swift_only.get("run_python"), swift_only.get("python_test_dirs"), swift_only.get("run_studio_e2e")), ("true", "studio/tests/ui", "false"))
        mg_fast = run_scope(".github/workflows/studio-check.yml", "Determine tiered CI scope", ["studio/VERSION", "CHANGELOG.md"], event_name="merge_group", pr_base_sha="", merge_group_base_sha="deadbeef")
        self.assertEqual((mg_fast.get("is_merge_group"), mg_fast.get("fast_path"), mg_fast.get("base_sha")), ("true", "release_version_only", "deadbeef"))
        mg_full = run_scope(".github/workflows/studio-check.yml", "Determine tiered CI scope", ["internal/engine/driver_splash.go"], event_name="merge_group", pr_base_sha="", merge_group_base_sha="deadbeef")
        self.assertEqual((mg_full.get("is_merge_group"), mg_full.get("fast_path"), mg_full.get("base_sha"), mg_full.get("full_ci")), ("true", "none", "deadbeef", "false"))
        dispatch_full = run_scope(".github/workflows/studio-check.yml", "Determine tiered CI scope", [], event_name="workflow_dispatch", pr_base_sha="")
        self.assertEqual((dispatch_full.get("is_merge_group"), dispatch_full.get("full_ci"), dispatch_full.get("run_core"), dispatch_full.get("run_studio_e2e"), dispatch_full.get("win_install")), ("true", "true", "true", "true", "true"))
        for ui_path in ("studio/internal/design/tokens.go", "studio/internal/design/shell/shell.go", "studio/internal/dots/lattice.go"):
            with self.subTest(ui_path=ui_path):
                out = run_scope(".github/workflows/studio-check.yml", "Determine tiered CI scope", [ui_path])
                self.assertEqual((out.get("run_studio"), out.get("run_windows")), ("true", "true"))
                self.assertTrue(out.get("win_studio_pkgs", "").split())

    def test_unified_workflow_topology_invariants(self) -> None:
        wf_dir = REPO_ROOT / ".github/workflows"
        for removed in ("package-check.yml", "nightly.yml", "nightly-macos.yml", "engine-gate-daily.yml", "daily.yml"):
            self.assertFalse((wf_dir / removed).exists(), msg=f"legacy workflow should be removed: {removed}")
        wfs = {n: (wf_dir / n).read_text(encoding="utf-8") for n in (
            "hardware-train.yml", "engine-radar.yml", "catalog-security.yml",
            "sync-r2-engines.yml", "publish-catalog.yml", "release.yml", "engine-gate.yml",
        )}
        xcui_text = (REPO_ROOT / ".github/actions/macos-xcuitest/action.yml").read_text(encoding="utf-8")
        train_text, radar_text = wfs["hardware-train.yml"], wfs["engine-radar.yml"]

        for name in ("hardware-train.yml", "engine-radar.yml", "catalog-security.yml", "sync-r2-engines.yml"):
            self.assertIn("workflow_dispatch:", wfs[name], msg=name)
            self.assertNotIn("\n  schedule:", wfs[name], msg=name)
        self.assertNotIn("\n  push:", wfs["sync-r2-engines.yml"])
        self.assertIn("./.github/actions/macos-xcuitest", train_text)
        self.assertTrue((REPO_ROOT / ".github/actions/macos-xcuitest/action.yml").is_file())

        bare_mac_re = re.compile(r'\[\s*"self-hosted"\s*,\s*"macOS"\s*,\s*"ARM64"\s*\]')
        for label, text in (*((k, wfs[k]) for k in ("hardware-train.yml", "engine-radar.yml", "catalog-security.yml", "engine-gate.yml", "release.yml")), ("macos-xcuitest", xcui_text)):
            self.assertNotIn("SmolLM2-135M", text, msg=label)
            self.assertNotIn("hf-mirror.com", text, msg=label)
            self.assertIsNone(bare_mac_re.search(text), msg=f"bare macOS self-hosted label set in {label}")
        for label in ("hardware-train.yml", "engine-radar.yml"):
            self.assertNotIn("updates.evolocal.ai/engines/blobs/", wfs[label], msg=label)
            self.assertIn("cleanup-source-staging:", wfs[label], msg=label)
            self.assertIn('--extra-key "engines/staging/${SOURCE_SHA256}/repo-source.tar.gz"', wfs[label], msg=label)
        self.assertIn("tools/model_e2e/fetch_assets.py", train_text)
        for job in ("linux-full", "linux-race", "windows-full-a", "windows-full-b", "linux-hardware", "windows-hardware", "macos-hardware"):
            self.assertIn("\n    needs: plan\n", _extract_job_block(train_text, job), msg=job)
        for job in ("engine-gate-macos", "engine-gate-linux", "engine-gate-windows"):
            self.assertIn("\n    needs: plan\n", _extract_job_block(radar_text, job), msg=job)

        for tok in ('--account-id "${R2_ACCOUNT_ID}"', "--soft-gb 7.5", "actions/create-github-app-token@", "ENGINE_RADAR_APP_ID"):
            self.assertIn(tok, radar_text)
        win_block = _extract_job_block(radar_text, "engine-gate-windows")
        self.assertIn("timeout-minutes: 30", win_block)
        self.assertIn('"--prepare-timeout", "600"', win_block)
        auto_heal_script = _extract_step_script(".github/workflows/engine-radar.yml", "Surface AUTO_HEAL action required (exit 2)")
        self.assertIn("::notice::", auto_heal_script)
        self.assertNotIn("exit 1", auto_heal_script)
        self.assertIn("chore/engine-gate-promote", _extract_job_block(wfs["engine-gate.yml"], "cpu-integration-gate"))
        for name in ("hardware-train.yml", "engine-radar.yml", "engine-gate.yml", "sync-r2-engines.yml", "publish-catalog.yml", "release.yml"):
            self.assertIn("actions/cache/restore@", wfs[name], msg=name)
            self.assertIn("go-build-${{ runner.os }}-nocgo-v1-", wfs[name], msg=name)
            self.assertIsNone(re.search(r"key:\s*go-build-.*\$\{\{\s*github\.sha\s*\}\}", wfs[name]), msg=name)
        for wf_text, job_name, step_names in (
            (radar_text, "engine-gate-macos", ("Run pipelined macOS integration gate",)),
            (radar_text, "engine-gate-linux", ("Warm Linux artifact cache from R2 staging mirror", "Run pipelined Linux integration gate")),
            (radar_text, "engine-gate-windows", ("Warm Windows artifact cache from R2 staging mirror", "Run pipelined Windows integration gate")),
            (train_text, "macos-hardware", ("Install mise tools (self-hosted macOS)",)),
        ):
            block = _extract_job_block(wf_text, job_name)
            for step_name in step_names:
                idx = block.index(f"- name: {step_name}\n")
                nxt = block.find("\n      - name: ", idx + 1)
                self.assertIn("GITHUB_TOKEN: ${{ secrets.GITHUB_TOKEN }}", block[idx:] if nxt == -1 else block[idx:nxt], msg=f"{job_name}/{step_name}")
        fin_block = _extract_job_block(radar_text, "engine-gate-finalize")
        idx = fin_block.index("- name: Surface engine gate awaiting-runner warning\n")
        nxt = fin_block.find("\n      - name: ", idx + 1)
        warn_step = fin_block[idx:] if nxt == -1 else fin_block[idx:nxt]
        self.assertIn("steps.finalize.outputs.awaiting_runner_count", warn_step)
        self.assertIn("::warning::", warn_step)

    def test_studio_check_and_daily_ui_package_coverage(self) -> None:
        wf_dir = REPO_ROOT / ".github/workflows"
        studio_text = (wf_dir / "studio-check.yml").read_text(encoding="utf-8")
        train_text = (wf_dir / "hardware-train.yml").read_text(encoding="utf-8")
        for label, block in (
            ("studio-check windows-pr-ui", _extract_job_block(studio_text, "windows-pr-ui")),
            ("studio-check mq-pages-race", _extract_job_block(studio_text, "mq-pages-race")),
            ("studio-check mq-windows-ui", _extract_job_block(studio_text, "mq-windows-ui")),
            ("hardware-train linux-race", _extract_job_block(train_text, "linux-race")),
            ("hardware-train macos-hardware", _extract_job_block(train_text, "macos-hardware")),
        ):
            for pkg in ("./internal/pages", "./internal/pages/widgets", "./internal/design", "./internal/dots"):
                self.assertIn(pkg, block, msg=f"{label} missing {pkg}")
        ci_gate_block = _extract_job_block(studio_text, "ci-gate")
        for job in ("scope", "fast-path", "linux-pr-static", "linux-pr-go", "windows-pr-core", "windows-pr-studio", "windows-pr-ui", "race-pr-backend", "race-pr-pages", "mq-linux-pluvy", "mq-linux-python", "mq-linux-core", "mq-linux-studio", "mq-backend-race", "mq-pages-race", "mq-cross-compile", "mq-windows-core", "mq-windows-runtime", "mq-windows-studio", "mq-windows-ui"):
            self.assertIn(job, ci_gate_block, msg=f"ci-gate missing dependency/check for {job}")
        self.assertIn("run_studio_e2e: ${{ steps.changes.outputs.run_studio_e2e }}", _extract_job_block(studio_text, "scope"))
        linux_pr_block, mq_linux_block = _extract_job_block(studio_text, "linux-pr-go"), _extract_job_block(studio_text, "mq-linux-studio")
        for tok in ("needs.scope.outputs.run_studio_e2e == 'true'", "needs.scope.outputs.run_governance == 'true'", "go -C studio test -c -o /dev/null ./tests/e2e", "go -C studio build -o /dev/null ./tests/e2e/fakeclient", "go -C studio test -count=1 -timeout 10m ./tests/e2e"):
            self.assertIn(tok, linux_pr_block, msg=f"linux-pr-go missing {tok}")
        self.assertIn("go -C studio test -count=1 -timeout 10m ./tests/e2e", mq_linux_block)
        self.assertNotIn("actions/cache@", studio_text)
        self.assertNotIn("actions/cache/save@", studio_text)
        conc_line = next(ln.strip() for ln in studio_text.splitlines() if ln.strip().startswith("group:"))
        self.assertIn("github.event_name == 'pull_request' && github.event.action == 'labeled' && github.event.label.name != 'ci:full' && '-noop-label'", conc_line)
        eval_group = lambda ev, act, lbl, pr, mg, ref="refs/heads/main": f"Studio checks-{pr or mg or ref}{'-noop-label' if (ev == 'pull_request' and act == 'labeled' and lbl != 'ci:full') else ''}"
        self.assertEqual((eval_group("pull_request", "synchronize", "", "915", ""), eval_group("pull_request", "labeled", "ci:full", "915", ""), eval_group("pull_request", "labeled", "enhancement", "915", ""), eval_group("merge_group", "checks_requested", "", "", "abc123")), ("Studio checks-915", "Studio checks-915", "Studio checks-915-noop-label", "Studio checks-abc123"))

    def test_hardware_train_scope_mode_and_only_jobs(self) -> None:
        if os.name != "posix":
            self.skipTest("bash hardware-train scope test requires POSIX")
        train_text = (REPO_ROOT / ".github/workflows/hardware-train.yml").read_text(encoding="utf-8")
        for tok in ("delta_skipped: ${{ steps.scope.outputs.delta_skipped }}", "resolved_tracks: ${{ steps.scope.outputs.resolved_tracks }}"):
            self.assertIn(tok, _extract_job_block(train_text, "plan"))
        for job, hardcoded, bad_mkdir in (
            ("linux-hardware", "--track llama-cpp-prism", 'mkdir -p "$run_out"'),
            ("windows-hardware", "'--track', 'llama-cpp-prism-win'", "New-Item -ItemType Directory -Force -Path $runOut"),
        ):
            blk = _extract_job_block(train_text, job)
            self.assertIn("RESOLVED_TRACKS: ${{ needs.plan.outputs.resolved_tracks }}", blk)
            self.assertIn("fetch_assets.py select-tracks", blk)
            self.assertNotIn(hardcoded, blk)
            self.assertNotIn(bad_mkdir, blk)
        self.assertNotIn('"$RUNNER_TEMP/inferyard-e2e"', _extract_job_block(train_text, "linux-hardware").split("go build")[0].split("rm -rf")[1])
        sc_win = _extract_job_block((REPO_ROOT / ".github/workflows/studio-check.yml").read_text(encoding="utf-8"), "windows-pr-ui")
        self.assertIn("--also-test ./internal/icons/...", sc_win)
        self.assertIn("--also-test ./internal/pages/widgets", sc_win)
        script = _extract_step_script(".github/workflows/hardware-train.yml", "Compute hardware train scope and job plan")

        def run_plan(weekday: str, mode: str, force_all: str, only_jobs: str, recent_commit: str) -> dict[str, str]:
            with tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                bin_dir, out_file = root / "bin", root / "github_output"
                bin_dir.mkdir()
                out_file.write_text("", encoding="utf-8")
                for name, body in (("date", '#!/bin/sh\necho "$STUB_WEEKDAY"\n'), ("git", '#!/bin/sh\n[ -n "$STUB_RECENT" ] && echo "$STUB_RECENT"\nexit 0\n')):
                    (bin_dir / name).write_text(body, encoding="utf-8")
                    (bin_dir / name).chmod(0o755)
                env = {
                    **{k: v for k, v in os.environ.items() if k != "BASH_ENV"},
                    "PATH": f"{bin_dir}:{os.environ.get('PATH', '')}", "GITHUB_OUTPUT": str(out_file),
                    "MODE": mode, "FORCE_ALL": force_all, "ONLY_JOBS": only_jobs,
                    "STUB_WEEKDAY": weekday, "STUB_RECENT": recent_commit,
                }
                res = subprocess.run(["bash", "--noprofile", "--norc", "-c", script], env=env, capture_output=True, text=True, check=False)
                self.assertEqual(res.returncode, 0, msg=res.stderr)
                return dict(line.split("=", 1) for line in out_file.read_text(encoding="utf-8").splitlines() if "=" in line)

        for weekday, mode, force_all, only_jobs, recent, want in (
            ("2", "full", "false", "", "", {"is_weekly": "false", "run_heavy": "false", "delta_skipped": "false", "run_macos_hardware": "false"}),
            ("2", "full", "false", "", "abc feat", {"is_weekly": "false", "run_heavy": "true", "run_linux_full": "true", "run_macos_hardware": "true", "run_weekly_linux_ui": "false"}),
            ("6", "full", "false", "", "", {"is_weekly": "true", "run_heavy": "true", "run_weekly_linux_ui": "true", "run_weekly_windows_ui": "true"}),
            ("2", "full", "true", "", "", {"is_weekly": "true", "run_heavy": "true", "run_macos_hardware": "true", "run_weekly_linux_ui": "true"}),
            ("2", "delta-nonintrusive", "true", "", "", {"delta_skipped": "false", "run_linux_hardware": "true", "run_windows_hardware": "true", "run_macos_hardware": "false", "run_linux_full": "false", "run_weekly_linux_ui": "false"}),
            ("2", "full", "false", "linux-hardware", "", {"run_linux_hardware": "true", "run_windows_hardware": "false", "run_macos_hardware": "false", "run_linux_full": "false"}),
            ("2", "delta-nonintrusive", "false", "macos-hardware, linux-hardware", "", {"run_linux_hardware": "true", "run_windows_hardware": "false", "run_macos_hardware": "false"}),
            ("2", "delta-nonintrusive", "false", "macos-hardware", "", {"run_linux_hardware": "false", "run_windows_hardware": "false", "run_macos_hardware": "false"}),
        ):
            with self.subTest(weekday=weekday, mode=mode, force_all=force_all, only_jobs=only_jobs):
                got = run_plan(weekday, mode, force_all, only_jobs, recent)
                for k, v in want.items():
                    self.assertEqual(got.get(k), v, msg=f"{k}={got.get(k)!r}")

        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp) / "repo"
            for sub in ("tools", "docs", "internal/engine", "engines"):
                (repo / sub).mkdir(parents=True)
            (repo / "tools/test_changed.py").write_text((REPO_ROOT / "tools/test_changed.py").read_text(encoding="utf-8"), encoding="utf-8")
            (repo / "go.mod").write_text("module inferyard\n\ngo 1.27\n", encoding="utf-8")
            (repo / "docs/note.md").write_text("v1\n", encoding="utf-8")
            (repo / "internal/engine/driver_splash.go").write_text("package engine\n", encoding="utf-8")
            manifest = {"schema_version": 1, "mirror_base": "https://updates.evolocal.ai", "shared_runtimes": {}, "engines": {"llama-cpp": {"releases": [{"track": "llama-cpp-upstream", "version": "b1", "builds": []}, {"track": "llama-cpp-prism", "version": "p1", "builds": []}]}}}
            (repo / "engines/verified.json").write_text(json.dumps(manifest), encoding="utf-8")
            git_env = {**os.environ, "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@e", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@e"}

            def g(*args: str) -> str:
                return subprocess.run(["git", "-c", "commit.gpgsign=false", *args], cwd=repo, env=git_env, capture_output=True, text=True, check=True).stdout.strip()

            def run_real(*, base_sha: str = "", tracks: str = "", only_jobs: str = "") -> tuple[dict[str, str], str, str]:
                out_file, sum_file = Path(tmp) / "out.txt", Path(tmp) / "summary.md"
                out_file.write_text("", encoding="utf-8")
                sum_file.write_text("", encoding="utf-8")
                env = {
                    **{k: v for k, v in os.environ.items() if k != "BASH_ENV"},
                    "PATH": f"{Path(sys.executable).parent}:{os.environ.get('PATH', '')}",
                    "GITHUB_OUTPUT": str(out_file), "GITHUB_STEP_SUMMARY": str(sum_file),
                    "MODE": "delta-nonintrusive", "FORCE_ALL": "false",
                    "ONLY_JOBS": only_jobs, "TRACKS": tracks, "BASE_SHA": base_sha,
                }
                res = subprocess.run(["bash", "--noprofile", "--norc", "-c", script], cwd=repo, env=env, capture_output=True, text=True, check=False)
                self.assertEqual(res.returncode, 0, msg=res.stderr)
                return dict(line.split("=", 1) for line in out_file.read_text(encoding="utf-8").splitlines() if "=" in line), res.stdout, sum_file.read_text(encoding="utf-8")

            g("init", "-q")
            g("add", ".")
            g("commit", "-q", "-m", "init")
            sha_init = g("rev-parse", "HEAD")
            (repo / "docs/note.md").write_text("v2\n", encoding="utf-8")
            g("add", "docs/note.md")
            g("commit", "-q", "-m", "docs")
            docs_out, docs_log, docs_sum = run_real(base_sha=sha_init)
            self.assertEqual((docs_out["delta_skipped"], docs_out["run_heavy"], docs_out["run_linux_hardware"], docs_out["run_windows_hardware"], docs_out["run_macos_hardware"]), ("true", "false", "false", "false", "false"))
            self.assertIn("zero engine/core/hardware changes detected", docs_log)
            self.assertIn("delta_skipped: `true`", docs_sum)
            exp_out, _, exp_sum = run_real(base_sha=sha_init, tracks="vllm")
            self.assertEqual((exp_out["delta_skipped"], exp_out["resolved_tracks"], exp_out["run_linux_hardware"], exp_out["run_windows_hardware"], exp_out["run_macos_hardware"]), ("false", "vllm", "true", "true", "false"))
            self.assertIn("resolved_tracks: `vllm`", exp_sum)
            miss_out, miss_log, _ = run_real(base_sha="deadbeef" * 5)
            self.assertEqual((miss_out["delta_skipped"], miss_out["run_linux_hardware"], miss_out["run_windows_hardware"], miss_out["run_macos_hardware"]), ("false", "true", "true", "false"))
            self.assertIn("::warning::", miss_log)
            sha_docs = g("rev-parse", "HEAD")
            (repo / "internal/engine/driver_splash.go").write_text("package engine\nconst Splash = 1\n", encoding="utf-8")
            g("add", "internal/engine/driver_splash.go")
            g("commit", "-q", "-m", "splash")
            eng_out, _, eng_sum = run_real(base_sha=sha_docs)
            self.assertEqual((eng_out["delta_skipped"], eng_out["run_linux_hardware"], eng_out["run_windows_hardware"], eng_out["run_macos_hardware"]), ("false", "true", "true", "false"))
            self.assertIn("splash", eng_out["resolved_tracks"].split(","))
            self.assertIn("resolved_tracks: `splash`", eng_sum)
            mac_only, _, _ = run_real(base_sha=sha_docs, only_jobs="macos-hardware")
            self.assertEqual((mac_only["run_macos_hardware"], mac_only["run_linux_hardware"], mac_only["run_windows_hardware"]), ("false", "false", "false"))
            sha_eng = g("rev-parse", "HEAD")
            manifest["engines"]["llama-cpp"]["releases"][0]["version"] = "b2"
            (repo / "engines/verified.json").write_text(json.dumps(manifest), encoding="utf-8")
            g("add", "engines/verified.json")
            g("commit", "-q", "-m", "bump upstream")
            man_out, _, _ = run_real(base_sha=sha_eng)
            self.assertEqual((man_out["delta_skipped"], man_out["run_linux_hardware"], man_out["run_windows_hardware"], man_out["run_macos_hardware"], man_out["resolved_tracks"]), ("false", "true", "true", "false", "llama-cpp-upstream"))

    def test_weekly_native_ui_jobs_harden_exit_codes_and_headless_xvfb(self) -> None:
        train_text = (REPO_ROOT / ".github/workflows/hardware-train.yml").read_text(encoding="utf-8")
        linux_block, win_block = _extract_job_block(train_text, "weekly-linux-ui"), _extract_job_block(train_text, "weekly-windows-ui")
        for label, block in (("weekly-linux-ui", linux_block), ("weekly-windows-ui", win_block)):
            self.assertNotIn("continue-on-error:", block, msg=f"{label} must not use blanket continue-on-error")
            self.assertNotIn("::warning::", block, msg=f"{label} must not downgrade exit 75/76 to warning")
            for token in ("75", "76", "::error::", "if: always()", "./cmd/inferyardd"):
                self.assertIn(token, block, msg=f"{label} missing {token}")
        for tok in ('xvfb-run -a -s "-screen 0 1440x900x24"', "ATSPI_DBUS_IMPLEMENTATION=dbus-daemon", "from gi.repository import Atspi", "dbus-run-session --", 'exit "$rc"'):
            self.assertIn(tok, linux_block)
        win_script = _extract_step_script(".github/workflows/hardware-train.yml", "Build release Studio binary and run Windows UIA smoke")
        self.assertIn("$LASTEXITCODE", win_script)
        self.assertEqual(len(re.findall(r"\bexit\s+0\b", win_script)), 1, msg="only rc=0 branch may exit 0")
        for code in ("75", "76"):
            branch = re.search(rf"(?ms)^\s*{code}\s*\{{(.*?)\}}", win_script)
            self.assertIsNotNone(branch, msg=f"weekly-windows-ui missing switch branch for {code}")
            assert branch is not None
            self.assertIn("::error::", branch.group(1))
            self.assertIn("exit $rc", branch.group(1))
            self.assertNotIn("exit 0", branch.group(1))
        if os.name != "posix":
            return
        script = _extract_step_script(".github/workflows/hardware-train.yml", "Build release Studio binary and run Linux AT-SPI smoke")

        def run_linux_step(*, smoke_rc: int, display: str = "", dbus: str = "", sys_gi: bool = False, with_xvfb: bool = True) -> tuple[int, str, str, list[str]]:
            with tempfile.TemporaryDirectory() as tmp:
                bin_dir, tools_dir, runner_temp, log_file = Path(tmp) / "bin", Path(tmp) / "tools", Path(tmp) / "temp", Path(tmp) / "calls.log"
                bin_dir.mkdir(); tools_dir.mkdir(); runner_temp.mkdir()
                for tool in ("bash", "env", "mkdir", "rm"): (tools_dir / tool).symlink_to(shutil.which(tool) or f"/usr/bin/{tool}")
                sys_py = bin_dir / "sys-python3"
                sys_py.write_text(f'#!/bin/sh\n[ "$1" = "-c" ] && exit {0 if sys_gi else 1}\necho "syspy:${{GIO_USE_VFS:-}}:$*" >> "$STUB_LOG"\nexit "$STUB_SMOKE_RC"\n', encoding="utf-8"); sys_py.chmod(0o755)
                stubs = {"mise": '#!/bin/sh\necho "mise:${GIO_USE_VFS:-}:$*" >> "$STUB_LOG"\ncase "$*" in *smoke_linux_atspi.py*) echo "mise-env:${WAYLAND_DISPLAY:-unset}:${DISPLAY:-unset}:${GDK_BACKEND:-unset}:${HYPRLAND_INSTANCE_SIGNATURE:-unset}:${XDG_SESSION_TYPE:-unset}:${XDG_CURRENT_DESKTOP:-unset}:${GDK_SCALE:-unset}" >> "$STUB_LOG"; exit "$STUB_SMOKE_RC" ;; esac\nexit 0\n', "dbus-run-session": '#!/bin/sh\necho "dbus-run-session:$1" >> "$STUB_LOG"\nshift\nexec "$@"\n', **({"xvfb-run": '#!/bin/sh\necho "xvfb-run:$1:$2:$3" >> "$STUB_LOG"\necho "xvfb-env:${WAYLAND_DISPLAY:-unset}:${DISPLAY:-unset}:${GDK_BACKEND:-unset}:${DBUS_SESSION_BUS_ADDRESS:-unset}:${XDG_SESSION_TYPE:-unset}:${XDG_CURRENT_DESKTOP:-unset}:${HYPRLAND_INSTANCE_SIGNATURE:-unset}:${GDK_SCALE:-unset}:${ATSPI_DBUS_IMPLEMENTATION:-unset}" >> "$STUB_LOG"\nshift 3\nexec "$@"\n'} if with_xvfb else {})}
                for name, body in stubs.items(): (bin_dir / name).write_text(body, encoding="utf-8"); (bin_dir / name).chmod(0o755)
                base_env = {k: v for k, v in os.environ.items() if k not in ("BASH_ENV", "DISPLAY", "WAYLAND_DISPLAY", "DBUS_SESSION_BUS_ADDRESS", "GDK_BACKEND", "XDG_SESSION_TYPE", "XDG_CURRENT_DESKTOP", "HYPRLAND_INSTANCE_SIGNATURE", "GDK_SCALE")}
                base_env.update({"WAYLAND_DISPLAY": "wayland-1", "GDK_BACKEND": "wayland,x11,*", "XDG_SESSION_TYPE": "wayland", "XDG_CURRENT_DESKTOP": "Hyprland", "HYPRLAND_INSTANCE_SIGNATURE": "sig-desktop", "GDK_SCALE": "2"})
                env = {**base_env, "PATH": f"{bin_dir}:{tools_dir}", "RUNNER_TEMP": str(runner_temp), "STUB_LOG": str(log_file), "STUB_SMOKE_RC": str(smoke_rc), "LINUX_ATSPI_PYTHON": str(sys_py), **({"DISPLAY": display} if display else {}), **({"DBUS_SESSION_BUS_ADDRESS": dbus} if dbus else {})}
                res = subprocess.run(["bash", "--noprofile", "--norc", "-c", script], env=env, capture_output=True, text=True, check=False)
                return res.returncode, res.stdout, res.stderr, (log_file.read_text(encoding="utf-8").splitlines() if log_file.exists() else [])

        stripped_env, stripped_smoke_env = "xvfb-env" + ":unset" * 8 + ":dbus-daemon", "mise-env" + ":unset" * 7
        rc0, out0, err0, calls0 = run_linux_step(smoke_rc=0)
        self.assertEqual((rc0, "::warning::" in out0, "::error::" in err0, "xvfb-run:-a:-s:-screen 0 1440x900x24" in calls0, "dbus-run-session:--" in calls0, stripped_env in calls0), (0, False, False, True, True, True))
        self.assertTrue(any(c.startswith("mise:local:exec -- python studio/tests/ui/smoke_linux_atspi.py") for c in calls0))
        rc_sys, out_sys, err_sys, calls_sys = run_linux_step(smoke_rc=0, sys_gi=True)
        self.assertEqual((rc_sys, "::warning::" in out_sys, "::error::" in err_sys, stripped_env in calls_sys), (0, False, False, True))
        self.assertTrue(any(c.startswith("syspy:local:studio/tests/ui/smoke_linux_atspi.py") for c in calls_sys))
        for kwargs in ({"dbus": "unix:path=/tmp/bus"}, {"display": ":0"}, {"display": ":0", "dbus": "unix:path=/tmp/bus"}):
            rc_case, _, _, calls_case = run_linux_step(smoke_rc=0, **kwargs)
            self.assertEqual((rc_case, "xvfb-run:-a:-s:-screen 0 1440x900x24" in calls_case, any(c.startswith("dbus-run-session:") for c in calls_case), stripped_env in calls_case, stripped_smoke_env in calls_case), (0, True, True, True, True))
        rc_missing, _, err_missing, calls_missing = run_linux_step(smoke_rc=0, with_xvfb=False)
        self.assertEqual((rc_missing, "::error::" in err_missing, "xvfb-run" in err_missing, any("smoke_linux_atspi.py" in c for c in calls_missing)), (1, True, True, False))
        for fail_rc in (75, 76, 1):
            with self.subTest(fail_rc=fail_rc):
                rc_fail, out_fail, err_fail, _ = run_linux_step(smoke_rc=fail_rc)
                self.assertEqual(rc_fail, fail_rc)
                self.assertIn("::error::", err_fail)
                self.assertIn(str(fail_rc), err_fail)
                self.assertNotIn("::warning::", out_fail + err_fail)


if __name__ == "__main__":
    unittest.main()
