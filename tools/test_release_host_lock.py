"""Unit tests for cross-platform host lock probing and hardware-train host lock guards."""

from __future__ import annotations

import json
import os
import re
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import release_ci
import release_host_lock
from engine_gate import host as engine_gate_host
from test_nightly_ci import REPO_ROOT, _extract_job_block, _extract_step_script

_WINDOWS_LOCK_HOLDER_SCRIPT = """import ctypes
import sys


class Overlapped(ctypes.Structure):
    _fields_ = [
        ("Internal", ctypes.c_void_p),
        ("InternalHigh", ctypes.c_void_p),
        ("Offset", ctypes.c_uint32),
        ("OffsetHigh", ctypes.c_uint32),
        ("hEvent", ctypes.c_void_p),
    ]


k = ctypes.WinDLL("kernel32", use_last_error=True)
k.CreateFileW.argtypes = [
    ctypes.c_wchar_p,
    ctypes.c_uint32,
    ctypes.c_uint32,
    ctypes.c_void_p,
    ctypes.c_uint32,
    ctypes.c_uint32,
    ctypes.c_void_p,
]
k.CreateFileW.restype = ctypes.c_void_p
k.LockFileEx.argtypes = [
    ctypes.c_void_p,
    ctypes.c_uint32,
    ctypes.c_uint32,
    ctypes.c_uint32,
    ctypes.c_uint32,
    ctypes.POINTER(Overlapped),
]
k.LockFileEx.restype = ctypes.c_int
k.UnlockFileEx.argtypes = [
    ctypes.c_void_p,
    ctypes.c_uint32,
    ctypes.c_uint32,
    ctypes.c_uint32,
    ctypes.POINTER(Overlapped),
]
k.UnlockFileEx.restype = ctypes.c_int
k.CloseHandle.argtypes = [ctypes.c_void_p]
k.CloseHandle.restype = ctypes.c_int

h = k.CreateFileW(sys.argv[1], 0xC0000000, 7, None, 3, 0x02200000, None)
if h in (None, ctypes.c_void_p(-1).value):
    raise SystemExit(f"CreateFileW failed: {ctypes.get_last_error()}")
ov = Overlapped()
try:
    if k.LockFileEx(h, 3, 0, 1, 0, ctypes.byref(ov)) == 0:
        raise SystemExit(f"LockFileEx failed: {ctypes.get_last_error()}")
    print("LOCKED", flush=True)
    sys.stdin.read()
    k.UnlockFileEx(h, 0, 1, 0, ctypes.byref(ov))
finally:
    k.CloseHandle(h)
"""


class ReleaseHostLockTests(unittest.TestCase):
    def test_single_owner_host_lock_delegation(self) -> None:
        self.assertIs(release_ci.check_host_lock, release_host_lock.check_host_lock)
        self.assertIs(engine_gate_host.check_host_lock, release_host_lock.check_host_lock)

    def test_describe_host_state_supports_go_hostlock_schema_and_safety(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            state_path = Path(td) / "inferyard-host.state.json"
            self.assertEqual(release_host_lock._describe_host_state(state_path), (False, ""))

            state_path.write_text(
                json.dumps(
                    {
                        "schema_version": 1,
                        "dirty": True,
                        "dirty_token": "tok-1",
                        "run_id": "20261230T124800Z-abc",
                        "server_pid": 61348,
                        "kind": "run",
                    }
                ),
                encoding="utf-8",
            )
            dirty, summary = release_host_lock._describe_host_state(state_path)
            self.assertTrue(dirty)
            self.assertIn("run_id=20261230T124800Z-abc", summary)
            self.assertIn("server_pid=61348", summary)
            self.assertIn("kind=run", summary)

            state_path.write_text("{invalid-json", encoding="utf-8")
            dirty_bad, summary_bad = release_host_lock._describe_host_state(state_path)
            self.assertTrue(dirty_bad)
            self.assertIn("state invalid JSON", summary_bad)

            state_path.write_text("[]", encoding="utf-8")
            dirty_arr, summary_arr = release_host_lock._describe_host_state(state_path)
            self.assertTrue(dirty_arr)
            self.assertIn("not a JSON object", summary_arr)

            dirty_rp, summary_rp = release_host_lock._describe_host_state(
                state_path, is_reparse=lambda _: True
            )
            self.assertTrue(dirty_rp)
            self.assertIn("reparse point", summary_rp)

    def test_windows_host_lock_probe_matrix(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            lock_dir = Path(td)
            state_path = lock_dir / "inferyard-host.state.json"

            self.assertIsNone(
                release_host_lock._check_windows_host_lock(
                    lock_dir,
                    probe_lock=lambda _: release_host_lock.WindowsLockProbe("missing"),
                    is_reparse=lambda _: False,
                )
            )

            state_path.write_text(
                json.dumps(
                    {
                        "dirty": False,
                        "run_id": "live-win-1",
                        "server_pid": 61348,
                        "kind": "run",
                    }
                ),
                encoding="utf-8",
            )
            held = release_host_lock._check_windows_host_lock(
                lock_dir,
                probe_lock=lambda _: release_host_lock.WindowsLockProbe("held"),
                is_reparse=lambda _: False,
            )
            self.assertIsNotNone(held)
            assert held is not None
            self.assertIn("host lock held", held)
            self.assertIn("live-win-1", held)
            self.assertIn("server_pid=61348", held)

            state_path.write_text(
                json.dumps({"dirty": True, "run_id": "dirty-win-2", "server_pid": 7777}),
                encoding="utf-8",
            )
            dirty_idle = release_host_lock._check_windows_host_lock(
                lock_dir,
                probe_lock=lambda _: release_host_lock.WindowsLockProbe("idle"),
                is_reparse=lambda _: False,
            )
            self.assertIsNotNone(dirty_idle)
            assert dirty_idle is not None
            self.assertIn("dirty host state", dirty_idle)
            self.assertIn("dirty-win-2", dirty_idle)

            for probe, expected in (
                (
                    release_host_lock.WindowsLockProbe("unsafe", "reparse point"),
                    "unsafe host lock reparse point",
                ),
                (
                    release_host_lock.WindowsLockProbe("unreadable", "winerr=5"),
                    "host lock unreadable (winerr=5)",
                ),
                (
                    release_host_lock.WindowsLockProbe("error", "LockFileEx winerr=6"),
                    "host lock probe failed (LockFileEx winerr=6)",
                ),
            ):
                with self.subTest(probe=probe):
                    reason = release_host_lock._check_windows_host_lock(
                        lock_dir,
                        probe_lock=lambda _, p=probe: p,
                        is_reparse=lambda _: False,
                    )
                    self.assertIsNotNone(reason)
                    assert reason is not None
                    self.assertIn(expected, reason)

    def test_windows_default_dir_resolution_and_dispatch(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            default_dir = Path(td)
            (default_dir / "inferyard-host.state.json").write_text(
                json.dumps({"dirty": True, "run_id": "default-dir-dirty"}),
                encoding="utf-8",
            )
            with mock.patch.dict(os.environ, {"INFERYARD_HOST_LOCK_DIR": ""}, clear=False):
                reason = release_host_lock._check_windows_host_lock(
                    None,
                    resolve_default_dir=lambda: default_dir,
                    probe_lock=lambda _: release_host_lock.WindowsLockProbe("missing"),
                    is_reparse=lambda _: False,
                )
                self.assertIn("default-dir-dirty", reason or "")

                missing_dir_reason = release_host_lock._check_windows_host_lock(
                    None,
                    resolve_default_dir=lambda: None,
                    probe_lock=lambda _: release_host_lock.WindowsLockProbe("missing"),
                    is_reparse=lambda _: False,
                )
                self.assertEqual(missing_dir_reason, "windows host lock directory unavailable")

            with (
                mock.patch.object(release_host_lock.sys, "platform", "win32"),
                mock.patch.object(
                    release_host_lock,
                    "_check_windows_host_lock",
                    return_value="host lock held by active benchmark",
                ) as win_mock,
            ):
                self.assertEqual(
                    release_host_lock.check_host_lock(default_dir),
                    "host lock held by active benchmark",
                )
                win_mock.assert_called_once_with(default_dir)

    def test_windows_long_path_formatting(self) -> None:
        self.assertEqual(
            release_host_lock._windows_long_path(Path("\\\\?\\C:\\ProgramData\\inferyard-host.lock")),
            "\\\\?\\C:\\ProgramData\\inferyard-host.lock",
        )
        self.assertEqual(
            release_host_lock._windows_long_path(Path("C:\\ProgramData\\inferyard-host.lock")),
            "\\\\?\\C:\\ProgramData\\inferyard-host.lock",
        )
        self.assertEqual(
            release_host_lock._windows_long_path(Path("\\\\server\\share\\lock")),
            "\\\\?\\UNC\\server\\share\\lock",
        )
        compile(_WINDOWS_LOCK_HOLDER_SCRIPT, "<windows-lock-holder>", "exec")

    @unittest.skipUnless(sys.platform == "win32", "Native Win32 LockFileEx probe test is Windows-only")
    def test_windows_native_lockfileex_held_and_released(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            lock_dir = Path(td)
            lock_path = lock_dir / "inferyard-host.lock"
            state_path = lock_dir / "inferyard-host.state.json"
            lock_path.write_bytes(b"")
            state_path.write_text(
                json.dumps({"dirty": False, "run_id": "win-native-1", "server_pid": 4321}),
                encoding="utf-8",
            )
            self.assertIsNone(release_host_lock.check_host_lock(lock_dir))
            holder = subprocess.Popen(
                [sys.executable, "-c", _WINDOWS_LOCK_HOLDER_SCRIPT, str(lock_path)],
                stdin=subprocess.PIPE,
                stdout=subprocess.PIPE,
                text=True,
            )
            try:
                assert holder.stdout is not None and holder.stdin is not None
                self.assertEqual(holder.stdout.readline().strip(), "LOCKED")
                reason = release_host_lock.check_host_lock(lock_dir)
                self.assertIsNotNone(reason)
                assert reason is not None
                self.assertIn("host lock held", reason)
                self.assertIn("win-native-1", reason)
                self.assertEqual(
                    release_ci.main(["check-host-lock", "--lock-dir", str(lock_dir)]),
                    release_host_lock.HOST_LOCK_UNAVAILABLE_EXIT_CODE,
                )
            finally:
                for stream in (holder.stdin, holder.stdout):
                    if stream:
                        stream.close()
                holder.wait(timeout=10)
            self.assertIsNone(release_host_lock.check_host_lock(lock_dir))

    def test_hardware_train_linux_and_windows_host_lock_guards(self) -> None:
        train_text = (REPO_ROOT / ".github/workflows/hardware-train.yml").read_text(encoding="utf-8")
        for job_name, step_name, run_step_name in (
            ("linux-hardware", "Check Linux host lock for model E2E", "Download assets and run Linux model E2E"),
            ("windows-hardware", "Check Windows host lock for model E2E", "Download assets and run Windows model E2E"),
        ):
            blk = _extract_job_block(train_text, job_name)
            self.assertIn(f"- name: {step_name}\n", blk, msg=job_name)
            self.assertLess(blk.index(step_name), blk.index(run_step_name), msg=job_name)
            self.assertIn("tools/release_ci.py check-host-lock", blk, msg=job_name)
            self.assertIn("steps.host_lock.outputs.run_model_here == 'true'", blk, msg=job_name)

        win_script = _extract_step_script(
            ".github/workflows/hardware-train.yml", "Check Windows host lock for model E2E"
        )
        for token in (
            "$env:IS_SELF_HOSTED -ne 'true'",
            "tools/release_ci.py check-host-lock",
            "$status -eq 0",
            "$status -eq 75",
            "::warning::",
            "GITHUB_STEP_SUMMARY",
            "run_model_here=false",
            "throw ",
        ):
            self.assertIn(token, win_script)
        busy_branch = re.search(r"(?ms)elseif\s*\(\$status\s*-eq\s*75\)\s*\{(.*?)\}\s*else\s*\{", win_script)
        self.assertIsNotNone(busy_branch, msg="missing explicit $status -eq 75 branch")
        assert busy_branch is not None
        self.assertIn("exit 0", busy_branch.group(1))

        if os.name != "posix":
            return
        linux_script = _extract_step_script(
            ".github/workflows/hardware-train.yml", "Check Linux host lock for model E2E"
        )

        def run_linux_guard(*, self_hosted: str, lock_rc: int, lock_msg: str) -> tuple[int, str, str, dict[str, str], str]:
            with tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                bin_dir, out_file, sum_file = root / "bin", root / "gh_out", root / "gh_sum"
                bin_dir.mkdir()
                out_file.write_text("", encoding="utf-8")
                sum_file.write_text("", encoding="utf-8")
                mise_stub = bin_dir / "mise"
                mise_stub.write_text(
                    '#!/bin/sh\n[ -n "$STUB_MSG" ] && printf \'%s\\n\' "$STUB_MSG" >&2\nexit "$STUB_RC"\n',
                    encoding="utf-8",
                )
                mise_stub.chmod(0o755)
                env = {
                    **{k: v for k, v in os.environ.items() if k != "BASH_ENV"},
                    "PATH": f"{bin_dir}:{os.environ.get('PATH', '')}",
                    "GITHUB_OUTPUT": str(out_file),
                    "GITHUB_STEP_SUMMARY": str(sum_file),
                    "IS_SELF_HOSTED": self_hosted,
                    "STUB_RC": str(lock_rc),
                    "STUB_MSG": lock_msg,
                }
                res = subprocess.run(
                    ["bash", "--noprofile", "--norc", "-c", linux_script],
                    env=env,
                    capture_output=True,
                    text=True,
                    check=False,
                )
                outputs = dict(
                    line.split("=", 1)
                    for line in out_file.read_text(encoding="utf-8").splitlines()
                    if "=" in line
                )
                return res.returncode, res.stdout, res.stderr, outputs, sum_file.read_text(encoding="utf-8")

        rc_cloud, _, _, out_cloud, _ = run_linux_guard(self_hosted="false", lock_rc=75, lock_msg="ignored")
        self.assertEqual((rc_cloud, out_cloud.get("run_model_here")), (0, "true"))

        rc_idle, _, _, out_idle, _ = run_linux_guard(self_hosted="true", lock_rc=0, lock_msg="")
        self.assertEqual((rc_idle, out_idle.get("run_model_here")), (0, "true"))

        rc_busy, stdout_busy, _, out_busy, summary_busy = run_linux_guard(
            self_hosted="true",
            lock_rc=75,
            lock_msg="host lock held by active benchmark (run_id=live-1)",
        )
        self.assertEqual((rc_busy, out_busy.get("run_model_here")), (0, "false"))
        self.assertIn("::warning::", stdout_busy)
        self.assertIn("live-1", stdout_busy)
        self.assertIn("linux-hardware: skipped", summary_busy)

        rc_err, _, stderr_err, out_err, _ = run_linux_guard(
            self_hosted="true", lock_rc=2, lock_msg="boom"
        )
        self.assertEqual((rc_err, out_err.get("run_model_here")), (2, None))
        self.assertIn("Unexpected Linux host lock check failure", stderr_err)

    def test_unix_env_override_cannot_blind_default_or_shared_host_lock(self) -> None:
        if release_host_lock._FCNTL is None:
            self.skipTest("Unix flock host lock test requires fcntl")
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            env_dir = root / "env-override-empty"
            default_dir = root / "default-var-tmp"
            shared_dir = root / "shared-lock"
            env_dir.mkdir(mode=0o700)
            default_dir.mkdir(mode=0o700)
            shared_dir.mkdir(mode=0o770)
            os.chmod(shared_dir, 0o770)

            (default_dir / "inferyard-host.state.json").write_text(
                json.dumps({"dirty": True, "run_id": "xd-live-bench", "server_pid": 48516}),
                encoding="utf-8",
            )
            with mock.patch.dict(os.environ, {"INFERYARD_HOST_LOCK_DIR": str(env_dir)}, clear=False):
                dirs = release_host_lock._unix_host_lock_dirs(
                    None, default_dir=default_dir, shared_dir=shared_dir
                )
                self.assertEqual(dirs, [env_dir, shared_dir, default_dir])
                reason = release_host_lock._check_unix_host_lock(
                    None, default_dir=default_dir, shared_dir=shared_dir
                )
            self.assertIsNotNone(reason)
            assert reason is not None
            self.assertIn("xd-live-bench", reason)

            (default_dir / "inferyard-host.state.json").unlink()
            (shared_dir / "inferyard-host.state.json").write_text(
                json.dumps({"dirty": True, "run_id": "shared-live-bench", "server_pid": 5555}),
                encoding="utf-8",
            )
            with mock.patch.dict(os.environ, {"INFERYARD_HOST_LOCK_DIR": ""}, clear=False):
                reason_shared = release_host_lock._check_unix_host_lock(
                    None, default_dir=default_dir, shared_dir=shared_dir
                )
            self.assertIsNotNone(reason_shared)
            assert reason_shared is not None
            self.assertIn("shared-live-bench", reason_shared)

            world_dir = root / "world-shared"
            world_dir.mkdir()
            os.chmod(world_dir, 0o775)
            self.assertFalse(release_host_lock._is_verified_shared_group_dir(world_dir))
            self.assertTrue(release_host_lock._is_verified_shared_group_dir(shared_dir))

            (default_dir / "inferyard-host.state.json").write_text(
                json.dumps({"dirty": True, "run_id": "symlink-bypass-test"}),
                encoding="utf-8",
            )
            nested_empty = root / "nested" / "sub"
            nested_empty.mkdir(parents=True)
            sym_dir = root / "sym-parent"
            sym_dir.symlink_to(nested_empty)
            tricky_env = f"{sym_dir}/../{default_dir.name}"
            with mock.patch.dict(os.environ, {"INFERYARD_HOST_LOCK_DIR": tricky_env}, clear=False):
                reason_sym = release_host_lock._check_unix_host_lock(
                    None, default_dir=default_dir, shared_dir=None
                )
            self.assertIsNotNone(reason_sym)
            assert reason_sym is not None
            self.assertIn("symlink-bypass-test", reason_sym)


if __name__ == "__main__":
    unittest.main()
