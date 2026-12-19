"""Unit tests for Nightly CI runner busy fallback, host-lock probing, and workflow wiring."""

from __future__ import annotations

import io
import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from types import TracebackType

sys.path.insert(0, str(Path(__file__).resolve().parent))
import regress_hardware
import release_ci

REPO_ROOT = Path(__file__).resolve().parents[1]


class _FakeResp(io.BytesIO):
    def __enter__(self) -> _FakeResp:
        return self

    def __exit__(
        self,
        exc_type: type[BaseException] | None,
        exc: BaseException | None,
        tb: TracebackType | None,
    ) -> None:
        self.close()


class NightlyCITests(unittest.TestCase):
    def test_select_darwin_runner_skips_busy_self_hosted_runners(self) -> None:
        all_busy = json.dumps(
            {
                "runners": [
                    {
                        "status": "online",
                        "busy": True,
                        "labels": [
                            {"name": "self-hosted"},
                            {"name": "macOS"},
                            {"name": "ARM64"},
                        ],
                    }
                ]
            }
        ).encode("utf-8")
        out, reason = release_ci.select_darwin_runner(
            token="tok",
            repo="owner/repo",
            self_hosted_var="",
            opener=lambda _req, timeout=10: _FakeResp(all_busy),
        )
        self.assertEqual(out["is_self_hosted"], "false")
        self.assertEqual(json.loads(out["runner_json"]), "macos-15")
        self.assertIn("busy", reason)

        fallback_to_other_idle = json.dumps(
            {
                "runners": [
                    {
                        "status": "online",
                        "busy": True,
                        "labels": [
                            {"name": "self-hosted"},
                            {"name": "macOS"},
                            {"name": "ARM64"},
                        ],
                    },
                    {
                        "status": "online",
                        "busy": False,
                        "labels": [{"name": "self-hosted"}, {"name": "macOS"}, {"name": "ARM64"}],
                    },
                ]
            }
        ).encode("utf-8")
        other_out, other_reason = release_ci.select_darwin_runner(
            token="tok",
            repo="owner/repo",
            self_hosted_var="",
            opener=lambda _req, timeout=10: _FakeResp(fallback_to_other_idle),
        )
        self.assertEqual(other_out["is_self_hosted"], "true")
        self.assertEqual(json.loads(other_out["runner_json"]), ["self-hosted", "macOS", "ARM64"])
        self.assertIn("idle", other_reason)

    @unittest.skipIf(sys.platform == "win32", "Unix flock host lock probe is macOS/Linux only")
    def test_check_host_lock_idle_dirty_held_and_symlink(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            lock_dir = Path(td)
            self.assertIsNone(release_ci.check_host_lock(lock_dir))
            self.assertEqual(release_ci.main(["check-host-lock", "--lock-dir", str(lock_dir)]), 0)

            state_path = lock_dir / "inferyard-host.state.json"
            state_path.write_text(json.dumps({"dirty": False, "run_id": "clean-1"}), encoding="utf-8")
            self.assertIsNone(release_ci.check_host_lock(lock_dir))

            state_path.write_text(
                json.dumps({"dirty": True, "run_id": "dirty-1", "pid": 4242}),
                encoding="utf-8",
            )
            dirty_reason = release_ci.check_host_lock(lock_dir)
            self.assertIsNotNone(dirty_reason)
            assert dirty_reason is not None
            self.assertIn("dirty", dirty_reason)
            self.assertIn("dirty-1", dirty_reason)
            self.assertEqual(
                release_ci.main(["check-host-lock", "--lock-dir", str(lock_dir)]),
                release_ci.HOST_LOCK_UNAVAILABLE_EXIT_CODE,
            )

            # Hold an exclusive flock from a real child process while state is clean.
            state_path.write_text(
                json.dumps({"dirty": False, "run_id": "live-bench-9", "pid": 9999}),
                encoding="utf-8",
            )
            lock_path = lock_dir / "inferyard-host.lock"
            lock_path.touch(mode=0o600)
            holder = subprocess.Popen(
                [
                    sys.executable,
                    "-c",
                    (
                        "import fcntl, sys; "
                        "f = open(sys.argv[1], 'r+b'); "
                        "fcntl.flock(f.fileno(), fcntl.LOCK_EX); "
                        "print('LOCKED', flush=True); "
                        "sys.stdin.read()"
                    ),
                    str(lock_path),
                ],
                stdin=subprocess.PIPE,
                stdout=subprocess.PIPE,
                text=True,
            )
            try:
                assert holder.stdout is not None
                self.assertEqual(holder.stdout.readline().strip(), "LOCKED")
                held_reason = release_ci.check_host_lock(lock_dir)
                self.assertIsNotNone(held_reason)
                assert held_reason is not None
                self.assertIn("host lock held", held_reason)
                self.assertIn("live-bench-9", held_reason)
                self.assertEqual(
                    release_ci.main(["check-host-lock", "--lock-dir", str(lock_dir)]),
                    release_ci.HOST_LOCK_UNAVAILABLE_EXIT_CODE,
                )
            finally:
                if holder.stdin is not None:
                    holder.stdin.close()
                if holder.stdout is not None:
                    holder.stdout.close()
                holder.wait(timeout=10)

            self.assertIsNone(release_ci.check_host_lock(lock_dir))

            target = lock_dir / "real-target"
            target.write_text("", encoding="utf-8")
            lock_path.unlink()
            lock_path.symlink_to(target)
            symlink_reason = release_ci.check_host_lock(lock_dir)
            self.assertIsNotNone(symlink_reason)
            assert symlink_reason is not None
            self.assertIn("symlink", symlink_reason)

    def test_nightly_workflows_remove_duplicate_cron_and_cover_packaging_and_installers(self) -> None:
        nightly_text = (REPO_ROOT / ".github/workflows/nightly.yml").read_text(encoding="utf-8")
        macos_text = (REPO_ROOT / ".github/workflows/nightly-macos.yml").read_text(encoding="utf-8")
        cli_smoke_text = (REPO_ROOT / "tools/ci_cli_smoke.sh").read_text(encoding="utf-8")
        detach_text = (REPO_ROOT / "tools/detach_macos_dmg.sh").read_text(encoding="utf-8")

        self.assertNotIn("\n  schedule:\n", nightly_text)
        for snippet in (
            "workflow_dispatch:",
            "packaging-smoke:",
            "scripts/package.py",
            "verify_windows_installer.ps1",
            "scripts/install.sh",
            "bash tools/ci_cli_smoke.sh",
            "id: env_ready",
            "steps.env_ready.conclusion == 'success'",
        ):
            self.assertIn(snippet, nightly_text)

        for snippet in (
            "python3 tools/release_ci.py check-host-lock",
            "need_model_fallback: ${{ steps.host_lock.outputs.need_model_fallback }}",
            "run_go_test_parallel.py --package ./internal/pages --also-test . --also-test ./internal/...",
            "go test -race ./internal/hostlock ./internal/runtime",
            "bash ../tools/verify_macos_dmg.sh",
            "bash ../tools/detach_macos_dmg.sh",
            "bash tools/ci_cli_smoke.sh",
            "bash tools/ci_macos_model_e2e.sh",
            "bash ../tools/ci_macos_release_ui.sh",
            "always() && !cancelled()",
            "id: env_ready",
            "id: release_e2e",
            "steps.release_e2e.conclusion == 'success'",
        ):
            self.assertIn(snippet, macos_text)

        for snippet in ("hdiutil detach", "hdiutil detach -force"):
            self.assertIn(snippet, detach_text)

        for snippet in ("--bundle zh-os-ops", "./cmd/inferyardd", "bundles verify", "catalog verify"):
            self.assertIn(snippet, cli_smoke_text)

    def test_nightly_macos_and_hardware_regression_cover_full_surface_and_remote_node_ui(self) -> None:
        macos_text = (REPO_ROOT / ".github/workflows/nightly-macos.yml").read_text(encoding="utf-8")

        self.assertGreaterEqual(
            macos_text.count("tests/ui/run_full_surface.py --test-without-building"),
            2,
            "nightly-macos.yml must run full-surface UI E2E in both macos-suite and macos-ui-fallback",
        )
        self.assertGreaterEqual(
            macos_text.count("tests/ui/run_remote_node.py --test-without-building"),
            2,
            "nightly-macos.yml must run remote-node UI E2E in both macos-suite and macos-ui-fallback",
        )
        self.assertIn("studio-full-surface-ui-results", macos_text)
        self.assertIn("studio-remote-node-ui-results", macos_text)

        for profile in ("fast", "macos-ui"):
            selected, _ = regress_hardware.select_suites(profile, None, "darwin")
            names = {suite.name for suite in selected}
            self.assertIn("ui-full-surface", names)
            self.assertIn("ui-remote-node", names)

    def test_macos_dmg_cleanup_script_retries_and_propagates_errors(self) -> None:
        if os.name != "posix":
            self.skipTest("bash DMG cleanup script test requires POSIX")
        workflow_text = (REPO_ROOT / ".github/workflows/nightly-macos.yml").read_text(encoding="utf-8")
        release_text = (REPO_ROOT / ".github/workflows/release.yml").read_text(encoding="utf-8")
        detach_script = REPO_ROOT / "tools/detach_macos_dmg.sh"
        expected_mount_env = (
            "MOUNT_POINT: ${{ runner.temp }}/inferyard-studio-nightly-dmg-"
            "${{ github.run_id }}-${{ github.run_attempt }}"
        )
        self.assertEqual(
            workflow_text.count(expected_mount_env),
            2,
            "DMG smoke and cleanup steps must share the same per-run unique MOUNT_POINT",
        )
        self.assertIn("bash ../tools/detach_macos_dmg.sh", workflow_text)
        self.assertIn("rm -rf build/darwin-arm64 dist/studio-darwin-arm64", workflow_text)

        expected_release_mount_env = (
            "MOUNT_POINT: ${{ runner.temp }}/inferyard-studio-release-dmg-"
            "${{ github.run_id }}-${{ github.run_attempt }}"
        )
        self.assertEqual(
            release_text.count(expected_release_mount_env),
            2,
            "Release DMG verify and detach steps must share the same per-run unique MOUNT_POINT",
        )
        self.assertIn("bash ../tools/detach_macos_dmg.sh", release_text)

        def run_case(mode: str) -> tuple[int, list[str], bool]:
            with tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                bin_dir = root / "bin"
                work_dir = root / "studio"
                temp_dir = root / "temp"
                mount_dir = temp_dir / "inferyard-studio-nightly-dmg-50425407705-1"
                bin_dir.mkdir()
                work_dir.mkdir(parents=True)
                mount_dir.mkdir(parents=True)
                log_file = root / "calls.log"
                state_file = root / "detach_count"
                state_file.write_text("0", encoding="utf-8")

                sleep_stub = bin_dir / "sleep"
                sleep_stub.write_text("#!/bin/sh\necho sleep >> \"$STUB_LOG\"\n", encoding="utf-8")
                sleep_stub.chmod(0o755)

                hdiutil_stub = bin_dir / "hdiutil"
                hdiutil_stub.write_text(
                    "#!/bin/sh\n"
                    "cmd=\"$1\"; shift\n"
                    "echo \"hdiutil:$cmd:$*\" >> \"$STUB_LOG\"\n"
                    "if [ \"$cmd\" = info ]; then\n"
                    "  if [ \"$STUB_MODE\" = info_fail ]; then exit 1; fi\n"
                    "  printf '/dev/disk8s1\\tApple_HFS\\t%s/inferyard-studio-nightly-dmg\\n' \"$RUNNER_TEMP\"\n"
                    "  printf '/dev/disk9s1\\tApple_HFS\\t%s0\\n' \"$MOUNT_POINT\"\n"
                    "  if [ \"$STUB_MODE\" = sibling_mount_only ]; then exit 0; fi\n"
                    "  if [ \"$STUB_MODE\" = resolved_path ]; then\n"
                    "    printf '/dev/disk10s1\\tApple_HFS\\t%s\\n' \"$REAL_MOUNT_POINT\"\n"
                    "  else\n"
                    "    printf '/dev/disk10s1\\tApple_HFS\\t%s\\n' \"$MOUNT_POINT\"\n"
                    "  fi\n"
                    "  if [ \"$STUB_MODE\" = big_info ]; then\n"
                    "    i=0; while [ \"$i\" -lt 4000 ]; do echo \"padding-line-$i-0123456789abcdef\"; i=$((i+1)); done\n"
                    "  fi\n"
                    "  exit 0\n"
                    "fi\n"
                    "if [ \"$cmd\" = detach ]; then\n"
                    "  if [ \"$1\" = -force ]; then\n"
                    "    [ \"$STUB_MODE\" = force_fail ] && exit 16\n"
                    "    exit 0\n"
                    "  fi\n"
                    "  c=$(cat \"$STUB_COUNT\"); c=$((c+1)); echo \"$c\" > \"$STUB_COUNT\"\n"
                    "  if [ \"$STUB_MODE\" = transient_busy ] && [ \"$c\" -lt 3 ]; then exit 16; fi\n"
                    "  if [ \"$STUB_MODE\" = persistent_busy ] || [ \"$STUB_MODE\" = force_fail ]; then exit 16; fi\n"
                    "  exit 0\n"
                    "fi\n"
                    "exit 1\n",
                    encoding="utf-8",
                )
                hdiutil_stub.chmod(0o755)

                env = dict(os.environ)
                env["PATH"] = f"{bin_dir}:{env.get('PATH', '')}"
                env["RUNNER_TEMP"] = str(temp_dir)
                env["MOUNT_POINT"] = str(mount_dir)
                env["REAL_MOUNT_POINT"] = str(mount_dir.resolve())
                env["STUB_LOG"] = str(log_file)
                env["STUB_COUNT"] = str(state_file)
                env["STUB_MODE"] = mode
                res = subprocess.run(
                    ["bash", "--noprofile", "--norc", str(detach_script)],
                    cwd=work_dir,
                    env=env,
                    capture_output=True,
                    text=True,
                    check=False,
                )
                calls = log_file.read_text(encoding="utf-8").splitlines() if log_file.exists() else []
                mount_removed = not mount_dir.exists()
                return res.returncode, calls, mount_removed

        rc, calls, mount_removed = run_case("transient_busy")
        self.assertEqual((rc, mount_removed), (0, True))
        self.assertEqual(sum(1 for c in calls if c.startswith("hdiutil:detach:") and "-force" not in c), 3)
        self.assertFalse(any("-force" in c for c in calls))

        rc, calls, mount_removed = run_case("persistent_busy")
        self.assertEqual((rc, mount_removed), (0, True))
        self.assertEqual(sum(1 for c in calls if c.startswith("hdiutil:detach:") and "-force" not in c), 5)
        self.assertEqual(sum(1 for c in calls if "-force" in c), 1)

        rc, calls, mount_removed = run_case("big_info")
        self.assertEqual((rc, mount_removed), (0, True))
        self.assertEqual(sum(1 for c in calls if c.startswith("hdiutil:detach:")), 1)

        rc, calls, mount_removed = run_case("resolved_path")
        self.assertEqual((rc, mount_removed), (0, True))
        self.assertEqual(sum(1 for c in calls if c.startswith("hdiutil:detach:")), 1)

        rc, calls, mount_removed = run_case("sibling_mount_only")
        self.assertEqual((rc, mount_removed), (0, True))
        self.assertEqual(sum(1 for c in calls if c.startswith("hdiutil:detach:")), 0)

        rc, calls, mount_removed = run_case("info_fail")
        self.assertNotEqual(rc, 0)
        self.assertFalse(mount_removed)

        rc, calls, mount_removed = run_case("force_fail")
        self.assertEqual(rc, 16)
        self.assertFalse(mount_removed)

    def test_pr_workflows_cover_windows_fast_checks_and_expanded_race(self) -> None:
        studio_check_text = (REPO_ROOT / ".github/workflows/studio-check.yml").read_text(encoding="utf-8")
        package_check_text = (REPO_ROOT / ".github/workflows/package-check.yml").read_text(encoding="utf-8")

        for snippet in (
            "scope:",
            "windows-fast:",
            "runs-on: windows-2025",
            "./internal/localnode",
            "./internal/remotenode",
            "./internal/transfer",
            "../internal/hostlock",
            "../internal/runtime",
            "../internal/store",
            "./cmd/inferyardd",
            "./internal/supervisor/...",
            "--package ./internal/pages",
        ):
            self.assertIn(snippet, studio_check_text)

        for snippet in (
            "runs-on: windows-2025",
            "discover -s scripts -p 'test_*.py'",
            "discover -s studio/scripts -p 'test_*.py'",
            "discover -s studio/tests/ui -p 'test_*.py'",
        ):
            self.assertIn(snippet, package_check_text)


if __name__ == "__main__":
    unittest.main()
