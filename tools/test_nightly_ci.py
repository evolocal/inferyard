"""Unit tests for Nightly CI runner busy fallback, host-lock probing, and workflow wiring."""

from __future__ import annotations

import io
import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from types import TracebackType

sys.path.insert(0, str(Path(__file__).resolve().parent))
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
                            {"name": "64g"},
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
                            {"name": "64g"},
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

        self.assertNotIn("\n  schedule:\n", nightly_text)
        for snippet in (
            "workflow_dispatch:",
            "packaging-smoke:",
            "scripts/package.py",
            "verify_windows_installer.ps1",
            "scripts/install.sh",
            "bash tools/ci_cli_smoke.sh",
        ):
            self.assertIn(snippet, nightly_text)

        for snippet in (
            "python3 tools/release_ci.py check-host-lock",
            "need_model_fallback: ${{ steps.host_lock.outputs.need_model_fallback }}",
            "run_go_test_parallel.py --package ./internal/pages --also-test . --also-test ./internal/...",
            "go test -race ./internal/hostlock ./internal/runtime",
            "bash ../tools/verify_macos_dmg.sh",
            "hdiutil detach",
            "bash tools/ci_cli_smoke.sh",
            "bash tools/ci_macos_model_e2e.sh",
            "bash ../tools/ci_macos_release_ui.sh",
            "always() && !cancelled()",
        ):
            self.assertIn(snippet, macos_text)

        for snippet in ("--bundle zh-os-ops", "./cmd/inferyardd", "bundles verify", "catalog verify"):
            self.assertIn(snippet, cli_smoke_text)


if __name__ == "__main__":
    unittest.main()
