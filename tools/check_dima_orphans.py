#!/usr/bin/env python3
"""Detect and optionally reap deleted-home dima daemons blocking .dimcode-update.lock."""

from __future__ import annotations

import argparse
import json
import os
import shutil
import signal
import subprocess
import sys
import time
from collections.abc import Callable, Sequence
from dataclasses import dataclass
from pathlib import Path

try:
    import fcntl
except ImportError:
    fcntl = None

_DAEMON_NAMES = frozenset({"dimcode-server", "dimcode-server.exe", "dim-sharing", "dim-sharing.exe"})

type JsonData = str | int | float | bool | None | list[JsonData] | dict[str, JsonData]


@dataclass(frozen=True)
class ProcEntry:
    pid: int
    ppid: int
    command: str
    argv: tuple[str, ...] = ()


@dataclass(frozen=True)
class OrphanDaemon:
    pid: int
    ppid: int
    reason: str
    home_path: str
    command: str

    def to_dict(self) -> dict[str, JsonData]:
        return {
            "pid": self.pid,
            "ppid": self.ppid,
            "reason": self.reason,
            "home_path": self.home_path,
            "command": self.command,
        }


@dataclass(frozen=True)
class CheckReport:
    ok: bool
    orphans: tuple[OrphanDaemon, ...]
    reaped_pids: tuple[int, ...]
    surviving_pids: tuple[int, ...]
    update_lock_path: str | None
    update_lock_blocked: bool
    update_lock_state: str

    def to_dict(self) -> dict[str, JsonData]:
        orphan_dicts: list[JsonData] = [item.to_dict() for item in self.orphans]
        reaped: list[JsonData] = list(self.reaped_pids)
        surviving: list[JsonData] = list(self.surviving_pids)
        return {
            "ok": self.ok,
            "orphans": orphan_dicts,
            "reaped_pids": reaped,
            "surviving_pids": surviving,
            "update_lock_path": self.update_lock_path,
            "update_lock_blocked": self.update_lock_blocked,
            "update_lock_state": self.update_lock_state,
        }


def parse_ps_output(raw: str) -> list[ProcEntry]:
    entries: list[ProcEntry] = []
    for line in raw.splitlines():
        stripped = line.strip()
        if not stripped:
            continue
        parts = stripped.split(None, 3)
        if len(parts) < 4:
            continue
        try:
            pid = int(parts[0])
            ppid = int(parts[1])
        except ValueError:
            continue
        state = parts[2].strip()
        if state.startswith("Z"):
            continue
        if pid > 0:
            entries.append(ProcEntry(pid=pid, ppid=ppid, command=parts[3].strip()))
    return entries


def _list_linux_procfs() -> list[ProcEntry]:
    entries: list[ProcEntry] = []
    proc_root = Path("/proc")
    for child in proc_root.iterdir():
        if not child.name.isdigit():
            continue
        pid = int(child.name)
        try:
            raw_cmd = (child / "cmdline").read_bytes()
        except OSError:
            continue
        argv = tuple(
            part.decode("utf-8", errors="replace") for part in raw_cmd.split(b"\x00") if part
        )
        if not argv:
            continue
        ppid = 0
        try:
            stat_text = (child / "stat").read_text(encoding="utf-8", errors="replace")
            rparen = stat_text.rfind(")")
            if rparen != -1:
                fields = stat_text[rparen + 2 :].split()
                if fields and fields[0] in ("Z", "X"):
                    continue
                if len(fields) >= 2:
                    ppid = int(fields[1])
        except (OSError, ValueError):
            ppid = 0
        entries.append(ProcEntry(pid=pid, ppid=ppid, command=" ".join(argv), argv=argv))
    return entries


def list_processes() -> list[ProcEntry]:
    if os.name != "posix":
        return []
    if sys.platform.startswith("linux") and Path("/proc").is_dir():
        try:
            return _list_linux_procfs()
        except OSError:
            pass
    proc = subprocess.run(
        ["/bin/ps", "-axww", "-o", "pid=,ppid=,state=,command="],
        capture_output=True,
        text=True,
        timeout=5,
        check=False,
    )
    if proc.returncode != 0:
        return []
    return parse_ps_output(proc.stdout)


def _is_daemon_token(tok: str) -> bool:
    cleaned = tok.strip("\"'")
    if not cleaned:
        return False
    return Path(cleaned).name.lower() in _DAEMON_NAMES


def _extract_from_argv(argv: Sequence[str]) -> tuple[str | None, bool]:
    if not any(_is_daemon_token(tok) for tok in argv):
        return None, False
    product_home: str | None = None
    rust_home: str | None = None
    sock_parent: str | None = None
    i = 0
    while i < len(argv):
        tok = argv[i]
        if tok == "--product-home" and i + 1 < len(argv):
            product_home = argv[i + 1].strip("\"'")
            i += 2
            continue
        if tok.startswith("--product-home="):
            product_home = tok.split("=", 1)[1].strip("\"'")
            i += 1
            continue
        if tok == "--home" and i + 1 < len(argv):
            rust_home = argv[i + 1].strip("\"'")
            i += 2
            continue
        if tok.startswith("--home="):
            rust_home = tok.split("=", 1)[1].strip("\"'")
            i += 1
            continue
        cleaned = tok.strip("\"'")
        if cleaned.endswith("/daemon.sock") or cleaned.endswith("\\daemon.sock"):
            sock_parent = str(Path(cleaned).parent)
        i += 1
    return product_home or rust_home or sock_parent, True


def _extract_delimited_flag(command: str, flag: str) -> str | None:
    for sep in (" ", "="):
        needle = f" {flag}{sep}"
        idx = command.find(needle)
        if idx >= 0:
            rest = command[idx + len(needle) :].lstrip()
        elif command.startswith(f"{flag}{sep}"):
            rest = command[len(flag) + 1 :].lstrip()
        else:
            continue
        if not rest:
            continue
        end = len(rest)
        next_flag = rest.find(" --")
        if 0 <= next_flag < end:
            end = next_flag
        if flag == "--home":
            serve_idx = rest.find(" serve ")
            if 0 <= serve_idx < end:
                end = serve_idx
        value = rest[:end].strip().strip("\"'")
        if value:
            return value
    return None


def _extract_serve_sock_parent(command: str) -> str | None:
    idx = command.find(" serve ")
    if idx < 0:
        return None
    rest = command[idx + len(" serve ") :].lstrip()
    next_flag = rest.find(" --")
    if next_flag >= 0:
        rest = rest[:next_flag]
    cleaned = rest.strip().strip("\"'")
    if cleaned.endswith("/daemon.sock") or cleaned.endswith("\\daemon.sock"):
        return str(Path(cleaned).parent)
    return None


def extract_dima_daemon_home(proc: ProcEntry) -> tuple[str | None, bool]:
    if proc.argv:
        return _extract_from_argv(proc.argv)
    tokens = proc.command.split()
    if not tokens or not any(_is_daemon_token(tok) for tok in tokens):
        return None, False
    product_home = _extract_delimited_flag(proc.command, "--product-home")
    if product_home:
        return product_home, True
    rust_home = _extract_delimited_flag(proc.command, "--home")
    if rust_home:
        return rust_home, True
    return _extract_serve_sock_parent(proc.command), True


def _normalize_scope_prefixes(home_prefix: Path | None) -> tuple[str, ...]:
    if home_prefix is None:
        return ()
    raw = os.path.normpath(str(home_prefix))
    resolved = os.path.normpath(str(home_prefix.resolve()))
    prefixes = [raw]
    if resolved not in prefixes:
        prefixes.append(resolved)
    return tuple(prefixes)


def _matches_home_prefixes(home_path: str, prefixes: tuple[str, ...]) -> bool:
    if not prefixes:
        return True
    norm_home = os.path.normpath(home_path)
    resolved_home = os.path.normpath(str(Path(home_path).resolve()))
    for prefix in prefixes:
        for candidate in (norm_home, resolved_home):
            if candidate == prefix or candidate.startswith(prefix + os.sep):
                return True
    return False


def classify_orphans(
    procs: Sequence[ProcEntry],
    self_pid: int,
    home_prefix: Path | None = None,
    path_exists: Callable[[str], bool] = os.path.exists,
) -> list[OrphanDaemon]:
    prefixes = _normalize_scope_prefixes(home_prefix)
    orphans: list[OrphanDaemon] = []
    for proc in procs:
        if proc.pid <= 0 or proc.pid == self_pid:
            continue
        home_path, is_daemon = extract_dima_daemon_home(proc)
        if not is_daemon or not home_path:
            continue
        if not _matches_home_prefixes(home_path, prefixes):
            continue
        if not path_exists(home_path):
            orphans.append(
                OrphanDaemon(
                    pid=proc.pid,
                    ppid=proc.ppid,
                    reason="deleted-home",
                    home_path=home_path,
                    command=proc.command,
                )
            )
    return orphans


def resolve_update_lock_path(dima_bin: str | None = None) -> Path | None:
    resolved_bin = dima_bin or shutil.which("dima")
    if not resolved_bin:
        return None
    cur = Path(resolved_bin).resolve().parent
    seen: set[Path] = set()
    for _ in range(10):
        if cur in seen:
            break
        seen.add(cur)
        candidate = cur / ".dimcode-update.lock"
        if candidate.is_file():
            return candidate
        if cur.parent == cur:
            break
        cur = cur.parent
    return None


def probe_update_lock(lock_path: Path | None) -> tuple[bool, str]:
    if lock_path is None or not lock_path.exists():
        return False, "not-found"
    if fcntl is None:
        return False, "unsupported"
    try:
        fd = os.open(lock_path, os.O_RDWR)
    except PermissionError:
        try:
            fd = os.open(lock_path, os.O_RDONLY)
        except OSError as exc:
            return False, f"error:{exc}"
    except OSError as exc:
        return False, f"error:{exc}"
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        return True, "locked"
    except OSError as exc:
        return False, f"error:{exc}"
    else:
        fcntl.flock(fd, fcntl.LOCK_UN)
        return False, "free"
    finally:
        os.close(fd)


def _pid_alive(pid: int) -> bool:
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        return True
    if sys.platform.startswith("linux"):
        try:
            stat_text = Path(f"/proc/{pid}/stat").read_text(encoding="utf-8", errors="replace")
            rparen = stat_text.rfind(")")
            if rparen != -1:
                fields = stat_text[rparen + 2 :].split()
                if fields and fields[0] in ("Z", "X"):
                    return False
        except OSError:
            return False
        return True
    proc = subprocess.run(
        ["/bin/ps", "-p", str(pid), "-o", "state="],
        capture_output=True,
        text=True,
        timeout=2,
        check=False,
    )
    if proc.returncode != 0:
        return False
    state = proc.stdout.strip()
    return bool(state) and not state.startswith("Z")


def _wait_pids_gone(pids: Sequence[int], timeout: float) -> list[int]:
    deadline = time.monotonic() + timeout
    remaining = list(pids)
    while remaining:
        remaining = [pid for pid in remaining if _pid_alive(pid)]
        if not remaining or time.monotonic() >= deadline:
            break
        time.sleep(0.025)
    return remaining


def reap_orphans(
    orphans: Sequence[OrphanDaemon],
    term_grace: float = 2.0,
    kill_grace: float = 2.0,
) -> tuple[list[int], list[int]]:
    pids = sorted({o.pid for o in orphans if o.pid > 0})
    if not pids:
        return [], []
    for pid in pids:
        try:
            os.kill(pid, signal.SIGTERM)
        except ProcessLookupError:
            pass
    surviving = _wait_pids_gone(pids, term_grace)
    if surviving:
        for pid in surviving:
            try:
                os.kill(pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
        surviving = _wait_pids_gone(surviving, kill_grace)
    reaped = [pid for pid in pids if pid not in surviving]
    return reaped, surviving


def build_arg_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description="Check for deleted-home orphaned dima daemons and .dimcode-update.lock."
    )
    parser.add_argument("--json", action="store_true", help="Emit structured JSON output.")
    parser.add_argument(
        "--reap",
        action="store_true",
        help="Terminate detected deleted-home orphaned dima daemons (SIGTERM then SIGKILL).",
    )
    parser.add_argument(
        "--home-prefix",
        type=Path,
        default=None,
        help="Restrict detection and reaping to daemons whose home is under PATH.",
    )
    parser.add_argument(
        "--lock-path",
        type=Path,
        default=None,
        help="Explicit path to .dimcode-update.lock to probe.",
    )
    return parser


def run_check(args: argparse.Namespace) -> tuple[int, CheckReport]:
    procs = list_processes()
    orphans = classify_orphans(procs, os.getpid(), home_prefix=args.home_prefix)
    lock_path = args.lock_path if args.lock_path is not None else resolve_update_lock_path()
    reaped_pids: list[int] = []
    surviving_pids: list[int] = []
    if args.reap and orphans:
        reaped_pids, surviving_pids = reap_orphans(orphans)
        procs = list_processes()
        orphans = classify_orphans(procs, os.getpid(), home_prefix=args.home_prefix)
    lock_blocked, lock_state = probe_update_lock(lock_path)
    ok = len(orphans) == 0 and len(surviving_pids) == 0
    report = CheckReport(
        ok=ok,
        orphans=tuple(orphans),
        reaped_pids=tuple(reaped_pids),
        surviving_pids=tuple(surviving_pids),
        update_lock_path=str(lock_path) if lock_path is not None else None,
        update_lock_blocked=lock_blocked,
        update_lock_state=lock_state,
    )
    return (0 if ok else 1), report


def main(argv: Sequence[str] | None = None) -> int:
    args = build_arg_parser().parse_args(argv)
    code, report = run_check(args)
    if args.json:
        print(json.dumps(report.to_dict(), indent=2))
        return code
    if not report.orphans:
        lock_path = report.update_lock_path or "(none)"
        print(
            f"OK: no orphaned dima daemons found (update lock {lock_path}: "
            f"{report.update_lock_state})"
        )
        return code
    print(f"FAIL: found {len(report.orphans)} orphaned dima daemon(s):", file=sys.stderr)
    for item in report.orphans:
        print(
            f"  - PID {item.pid} (PPID {item.ppid}) [{item.reason}] "
            f"home={item.home_path}",
            file=sys.stderr,
        )
    if report.update_lock_blocked:
        print(
            f"  update lock BLOCKED: {report.update_lock_path} (dima update will fail)",
            file=sys.stderr,
        )
    pids_str = " ".join(str(item.pid) for item in report.orphans)
    print(
        f"Remediation: python tools/check_dima_orphans.py --reap  (or: kill {pids_str})",
        file=sys.stderr,
    )
    return code


if __name__ == "__main__":
    raise SystemExit(main())
