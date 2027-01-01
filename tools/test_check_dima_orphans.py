"""Tests for tools/check_dima_orphans.py including live deleted-home lock reproduction."""

from __future__ import annotations

import json
import os
import shutil
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import check_dima_orphans


class TestCheckDimaOrphans(unittest.TestCase):
    def test_parse_ps_and_classify_deleted_homes_and_spaces(self) -> None:
        raw = (
            "78861 1 Ss /private/var/folders/b6/abc/T/tmp.ISymV8nYf9/.dimcode/rust/dimcode-server "
            "app-server --home /private/var/folders/b6/abc/T/tmp.ISymV8nYf9/.dimcode/rust "
            "--product-home /private/var/folders/b6/abc/T/tmp.ISymV8nYf9/.dimcode\n"
            "78862 78861 S /opt/bin/dim-sharing --home "
            "/private/var/folders/b6/abc/T/tmp.ISymV8nYf9/.dimcode/rust "
            "serve /private/var/folders/b6/abc/T/tmp.ISymV8nYf9/.dimcode/rust/daemon.sock\n"
            "90001 1 Ss /tmp/iy-d-12345/rust/dimcode-server app-server "
            "--home /tmp/iy-d-12345/rust --product-home /tmp/iy-d-12345\n"
            "90002 1 Ss /Users/example/.dimcode-alpha/rust/dimcode-server app-server "
            "--home /Users/example/.dimcode-alpha/rust "
            "--product-home /Users/example/.dimcode-alpha\n"
            "90003 1 Z /tmp/iy-d-zombie/rust/dimcode-server app-server "
            "--home /tmp/iy-d-zombie/rust --product-home /tmp/iy-d-zombie\n"
            "90004 1 Ss /tmp/iy-d-space/Project Data/.dimcode-alpha/rust/dimcode-server "
            "app-server --home /tmp/iy-d-space/Project Data/.dimcode-alpha/rust "
            "--product-home /tmp/iy-d-space/Project Data/.dimcode-alpha --web-assets /opt/web\n"
        )
        procs = check_dima_orphans.parse_ps_output(raw)
        existing = {
            "/tmp/iy-d-12345",
            "/Users/example/.dimcode-alpha",
            "/tmp/iy-d-space/Project Data/.dimcode-alpha",
        }

        orphans = check_dima_orphans.classify_orphans(
            procs, self_pid=99999, path_exists=lambda p: p in existing
        )
        self.assertEqual([o.pid for o in orphans], [78861, 78862])
        self.assertEqual([o.reason for o in orphans], ["deleted-home", "deleted-home"])

        scoped = check_dima_orphans.classify_orphans(
            procs,
            self_pid=99999,
            home_prefix=Path("/tmp/other-scope"),
            path_exists=lambda p: p in existing,
        )
        self.assertEqual(scoped, [])

    @unittest.skipUnless(os.name == "posix", "POSIX flock and setsid reproduction")
    def test_detects_and_reaps_live_deleted_home_orphan_holding_update_lock(self) -> None:
        with tempfile.TemporaryDirectory(prefix="iy-orphan-test-") as base:
            base_path = Path(base)
            lock_path = base_path / ".dimcode-update.lock"
            lock_path.write_text("", encoding="utf-8")
            ready_file = base_path / "ready"

            ephemeral = Path(tempfile.mkdtemp(prefix="tmp.orphanrepro"))
            product_home = ephemeral / ".dimcode"
            rust_home = product_home / "rust"
            rust_home.mkdir(parents=True, exist_ok=True)

            fake_server = rust_home / "dimcode-server"
            fake_server.write_text(
                f"#!{sys.executable}\n"
                "import fcntl, pathlib, signal, sys, time\n"
                "lock_path = pathlib.Path(sys.argv[sys.argv.index('--lock') + 1])\n"
                "ready_path = pathlib.Path(sys.argv[sys.argv.index('--ready') + 1])\n"
                "fh = lock_path.open('r+b')\n"
                "fcntl.flock(fh.fileno(), fcntl.LOCK_SH)\n"
                "ready_path.write_text('ok', encoding='utf-8')\n"
                "signal.signal(signal.SIGTERM, lambda *_: sys.exit(0))\n"
                "while True:\n"
                "    time.sleep(1)\n",
                encoding="utf-8",
            )
            fake_server.chmod(0o755)

            proc = subprocess.Popen(
                [
                    str(fake_server),
                    "app-server",
                    "--home",
                    str(rust_home),
                    "--product-home",
                    str(product_home),
                    "--lock",
                    str(lock_path),
                    "--ready",
                    str(ready_file),
                ],
                start_new_session=True,
                stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL,
            )
            try:
                deadline = time.monotonic() + 5.0
                while not ready_file.exists() and time.monotonic() < deadline:
                    time.sleep(0.02)
                self.assertTrue(ready_file.exists(), "simulated dimcode-server did not acquire lock")

                shutil.rmtree(ephemeral)
                self.assertFalse(product_home.exists())

                tool_path = Path(__file__).resolve().parent / "check_dima_orphans.py"
                detected = subprocess.run(
                    [
                        sys.executable,
                        str(tool_path),
                        "--json",
                        "--home-prefix",
                        str(ephemeral),
                        "--lock-path",
                        str(lock_path),
                    ],
                    capture_output=True,
                    text=True,
                    check=False,
                )
                self.assertEqual(detected.returncode, 1, msg=detected.stdout + detected.stderr)
                report = json.loads(detected.stdout)
                self.assertFalse(report["ok"])
                self.assertTrue(report["update_lock_blocked"])
                self.assertEqual([o["pid"] for o in report["orphans"]], [proc.pid])
                self.assertEqual(report["orphans"][0]["reason"], "deleted-home")

                reaped = subprocess.run(
                    [
                        sys.executable,
                        str(tool_path),
                        "--json",
                        "--reap",
                        "--home-prefix",
                        str(ephemeral),
                        "--lock-path",
                        str(lock_path),
                    ],
                    capture_output=True,
                    text=True,
                    check=False,
                )
                self.assertEqual(reaped.returncode, 0, msg=reaped.stdout + reaped.stderr)
                reap_report = json.loads(reaped.stdout)
                self.assertTrue(reap_report["ok"])
                self.assertEqual(reap_report["reaped_pids"], [proc.pid])
                self.assertFalse(reap_report["update_lock_blocked"])
                proc.wait(timeout=5)
            finally:
                if proc.poll() is None:
                    os.kill(proc.pid, signal.SIGKILL)
                    proc.wait(timeout=5)
                shutil.rmtree(ephemeral, ignore_errors=True)


if __name__ == "__main__":
    unittest.main()
