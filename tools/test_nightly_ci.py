"""Unit tests for Nightly CI runner busy fallback, host-lock probing, and macOS DMG detach."""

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
import release_ci

REPO_ROOT = Path(__file__).resolve().parents[1]


class _FakeResp(io.BytesIO):
    def __enter__(self) -> _FakeResp:
        return self

    def __exit__(self, exc_type: type[BaseException] | None, exc: BaseException | None, tb: TracebackType | None) -> None:
        self.close()


class NightlyCITests(unittest.TestCase):
    def test_select_darwin_runner_skips_busy_self_hosted_runners(self) -> None:
        labels = [{"name": "self-hosted"}, {"name": "macOS"}, {"name": "ARM64"}]
        all_busy = json.dumps({"runners": [{"status": "online", "busy": True, "labels": labels}]}).encode("utf-8")
        out, reason = release_ci.select_darwin_runner(token="tok", repo="o/r", self_hosted_var="", opener=lambda _r, timeout=10: _FakeResp(all_busy))
        self.assertEqual((out["is_self_hosted"], json.loads(out["runner_json"])), ("false", "macos-15"))
        self.assertIn("busy", reason)

        mixed = json.dumps({"runners": [{"status": "online", "busy": True, "labels": labels}, {"status": "online", "busy": False, "labels": labels}]}).encode("utf-8")
        out2, reason2 = release_ci.select_darwin_runner(token="tok", repo="o/r", self_hosted_var="", opener=lambda _r, timeout=10: _FakeResp(mixed))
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


if __name__ == "__main__":
    unittest.main()
