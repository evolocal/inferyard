#!/usr/bin/env python3
"""Lightweight checkout development launcher for pure-Go InferYard Studio."""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import plistlib
import re
import secrets
import signal
import subprocess
import sys
import tempfile
import time
from collections.abc import Iterator, Mapping
from contextlib import contextmanager
from datetime import UTC, datetime
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
STATE_DIR_NAME = ".inferyard-dev"
_STUDIO_CONFIG_DIR_NAME = "InferYard Studio"

type JsonData = str | int | float | bool | None | list[JsonData] | dict[str, JsonData]


class DevError(RuntimeError):
    pass


def _is_link(path: Path) -> bool:
    return path.is_symlink() or (hasattr(path, "is_junction") and path.is_junction())


def _run(
    args: list[str], *, cwd: Path, env: dict[str, str] | None = None, capture: bool = False, timeout: int = 600
) -> subprocess.CompletedProcess[str]:
    try:
        res = subprocess.run(
            args, cwd=cwd, env=env, check=False, text=True,
            encoding="utf-8", errors="replace", capture_output=capture, timeout=timeout,
        )
    except (OSError, subprocess.TimeoutExpired) as exc:
        raise DevError(f"Command failed to run: {args[0]}") from exc
    if res.returncode != 0:
        detail = (res.stderr or res.stdout or "").strip() if capture else ""
        raise DevError(f"Command exited with {res.returncode}: {' '.join(args)}{f': {detail}' if detail else ''}")
    return res


def atomic_write_json(path: Path, value: Mapping[str, JsonData]) -> None:
    if _is_link(path):
        raise DevError(f"Refusing to write through symlink: {path}")
    path.parent.mkdir(parents=True, exist_ok=True)
    fd, tmp_name = tempfile.mkstemp(prefix=f".{path.name}-", dir=path.parent)
    tmp_path = Path(tmp_name)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as f:
            json.dump(value, f, ensure_ascii=False, indent=2)
            f.write("\n")
            f.flush()
            os.fsync(f.fileno())
        os.replace(tmp_path, path)
    finally:
        tmp_path.unlink(missing_ok=True)


def _read_json_dict(path: Path | None) -> dict[str, JsonData]:
    if path is None or _is_link(path) or not path.is_file():
        return {}
    try:
        raw = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return {}
    return raw if isinstance(raw, dict) else {}


def _safe_subdir(root: Path, *parts: str) -> Path:
    base = cursor = root.resolve()
    for part in parts:
        cursor = cursor / part
        if _is_link(cursor):
            raise DevError(f"Refusing to traverse link in development state: {cursor}")
    cursor.mkdir(parents=True, exist_ok=True)
    resolved = cursor.resolve()
    if resolved != base.joinpath(*parts) or not resolved.is_relative_to(base) or resolved == base:
        raise DevError(f"Development directory escapes expected state path: {cursor}")
    return resolved


@contextmanager
def launcher_lock(state_dir: Path) -> Iterator[None]:
    state_dir.mkdir(parents=True, exist_ok=True)
    lock_path = state_dir / "launcher.lock"
    if _is_link(lock_path):
        raise DevError(f"Unsafe launcher lock symlink: {lock_path}")
    with lock_path.open("a+b") as stream:
        try:
            if os.name == "nt":
                import msvcrt

                if not lock_path.stat().st_size:
                    stream.write(b"\0")
                    stream.flush()
                stream.seek(0)
                msvcrt.locking(stream.fileno(), msvcrt.LK_NBLCK, 1)
            else:
                import fcntl

                fcntl.flock(stream.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
        except OSError as exc:
            raise DevError("Another development launcher command is already running") from exc
        try:
            yield
        finally:
            if os.name == "nt":
                stream.seek(0)
                msvcrt.locking(stream.fileno(), msvcrt.LK_UNLCK, 1)
            else:
                fcntl.flock(stream.fileno(), fcntl.LOCK_UN)


def _git_out(root: Path, *args: str) -> str:
    try:
        res = subprocess.run(["git", "-C", str(root), *args], capture_output=True, text=True, check=False)
    except OSError:
        return ""
    return res.stdout.strip() if res.returncode == 0 else ""


def current_branch(root: Path) -> str:
    if ref := _git_out(root, "symbolic-ref", "--quiet", "--short", "HEAD"):
        return ref
    if commit := _git_out(root, "rev-parse", "HEAD"):
        return f"detached-{commit}"
    return "local"


def _go_env() -> dict[str, str]:
    env = os.environ.copy()
    env.setdefault("GOPROXY", "https://goproxy.cn,direct")
    return {**env, "CGO_ENABLED": "0", "GOWORK": "off", "GOFLAGS": "-mod=readonly"}


def build_studio_staged(root: Path, state_dir: Path) -> tuple[Path, Path]:
    print("Building InferYard Studio...", flush=True)
    bin_root = state_dir / "bin"
    final_bin = (
        bin_root / "InferYard Studio Dev.app/Contents/MacOS/inferyard-studio"
        if sys.platform == "darwin"
        else bin_root / ("inferyard-studio.exe" if os.name == "nt" else "inferyard-studio")
    )
    final_bin.parent.mkdir(parents=True, exist_ok=True)
    if sys.platform == "darwin":
        ver_file = root / "studio/VERSION"
        raw_ver = ver_file.read_text(encoding="utf-8").strip() if ver_file.is_file() else ""
        ver = raw_ver if re.fullmatch(r"\d+\.\d+\.\d+", raw_ver) else "0.0.0-dev"
        (final_bin.parent.parent / "Info.plist").write_bytes(plistlib.dumps({
            "CFBundleExecutable": final_bin.name, "CFBundleIdentifier": "local.inferyard.studio.dev",
            "CFBundleName": "InferYard Studio Dev", "CFBundleDisplayName": "InferYard Studio Dev",
            "CFBundlePackageType": "APPL", "CFBundleShortVersionString": ver, "CFBundleVersion": ver,
            "LSMinimumSystemVersion": "12.0", "NSHighResolutionCapable": True,
        }))
    staged = final_bin.with_name(f"{final_bin.stem}.next{final_bin.suffix}")
    ldflags = f"-X inferyard/studio/internal/core.BuildTime={datetime.now(UTC).strftime('%Y-%m-%dT%H:%M:%SZ')}"
    _run(["go", "build", "-ldflags", ldflags, "-o", str(staged), "."], cwd=root / "studio", env=_go_env())
    _run([str(staged), "--help"], cwd=root, capture=True, timeout=15)
    return staged.resolve(), final_bin


def build_daemon_staged(root: Path, studio_final_bin: Path) -> tuple[Path, Path]:
    name = "inferyardd.exe" if os.name == "nt" else "inferyardd"
    final_daemon = studio_final_bin.with_name(name)
    final_daemon.parent.mkdir(parents=True, exist_ok=True)
    staged_daemon = final_daemon.with_name(f"{final_daemon.stem}.next{final_daemon.suffix}")
    ver_file = root / "studio/VERSION"
    raw_ver = ver_file.read_text(encoding="utf-8").strip() if ver_file.is_file() else ""
    ver = raw_ver if re.fullmatch(r"\d+\.\d+\.\d+", raw_ver) else "dev"
    ldflags = f"-X main.version={ver} -X inferyard/internal/embedded.VersionOverride={ver}"
    _run(["go", "build", "-ldflags", ldflags, "-o", str(staged_daemon), "./cmd/inferyardd"], cwd=root / "studio", env=_go_env())
    _run([str(staged_daemon), "--version"], cwd=root, capture=True, timeout=15)
    return staged_daemon.resolve(), final_daemon


def _prepare_assets_root(assets: Path) -> Path:
    assets = assets.expanduser()
    if _is_link(assets):
        raise DevError(f"Refusing to use link as development assets directory: {assets}")
    assets.mkdir(parents=True, exist_ok=True)
    if _is_link(assets) or not assets.is_dir():
        raise DevError(f"Development assets path is not a real directory: {assets}")
    resolved = assets.resolve()
    for name in ("models", "engines"):
        child = resolved / name
        if _is_link(child):
            raise DevError(f"Refusing to use link as development assets directory: {child}")
        child.mkdir(parents=True, exist_ok=True)
    return resolved


def resolve_assets_dir(root: Path, state_dir: Path, explicit: str | None = None) -> Path:
    if requested := (explicit or "").strip() or os.environ.get("INFERYARD_DEV_ASSETS", "").strip():
        return _prepare_assets_root(Path(requested))
    if common := _git_out(root.resolve(), "rev-parse", "--path-format=absolute", "--git-common-dir"):
        main_root = Path(common).parent
        if main_root.is_dir() and main_root.resolve() != root.resolve():
            main_state, main_assets = main_root / STATE_DIR_NAME, main_root / STATE_DIR_NAME / "assets"
            if not _is_link(main_state) and not _is_link(main_assets) and main_assets.is_dir():
                return _prepare_assets_root(main_assets)
    assets = _safe_subdir(state_dir, "assets")
    for sub in ("models", "engines"):
        _safe_subdir(state_dir, "assets", sub)
    return assets


def discover_prod_readonly_assets(
    writable_assets: Path, *, settings_path: Path | None = None, default_workspace: Path | None = None
) -> tuple[list[Path], list[Path]]:
    if settings_path is None:
        if sys.platform == "darwin":
            settings_path = Path.home() / "Library/Application Support" / _STUDIO_CONFIG_DIR_NAME / "settings.json"
        elif os.name == "nt":
            appdata = os.environ.get("APPDATA", "").strip()
            settings_path = Path(appdata) / _STUDIO_CONFIG_DIR_NAME / "settings.json" if appdata else None
        else:
            xdg = os.environ.get("XDG_CONFIG_HOME", "").strip()
            settings_path = (Path(xdg) if xdg else Path.home() / ".config") / _STUDIO_CONFIG_DIR_NAME / "settings.json"
    data = _read_json_dict(settings_path)
    ws_raw = data.get("workspace_root")
    prod_ws = (
        Path(ws_raw.strip()).expanduser() if isinstance(ws_raw, str) and ws_raw.strip()
        else (default_workspace or (Path.home() / ".inferyard/workspace")).expanduser()
    )
    extras = data.get("extra_models_roots")
    extra_models = [Path(x.strip()) for x in extras if isinstance(x, str) and x.strip()] if isinstance(extras, list) else []

    def _collect(cands: list[Path], exclude: Path) -> list[Path]:
        out, seen = list[Path](), set[Path]()
        for cand in cands:
            exp = cand.expanduser()
            if not _is_link(exp) and exp.is_dir() and (res := exp.resolve()) != exclude and res not in seen:
                seen.add(res)
                out.append(res)
        return out

    base_m = [] if _is_link(prod_ws) else [prod_ws / "models"]
    base_e = [] if _is_link(prod_ws) else [prod_ws / "engines"]
    return _collect(base_m + extra_models, (writable_assets / "models").resolve()), _collect(base_e, (writable_assets / "engines").resolve())


def resolve_profile(state_dir: Path, branch: str, *, rebuild: bool) -> tuple[Path, Path]:
    key = hashlib.sha256(branch.encode("utf-8")).hexdigest()[:20]
    profiles_root = _safe_subdir(state_dir, "profiles", key)
    pointer = profiles_root / "current.json"
    if not rebuild and isinstance(saved := _read_json_dict(pointer).get("profile_root"), str) and saved:
        cand = Path(saved)
        if not _is_link(cand) and cand.is_dir() and cand.resolve().is_relative_to(profiles_root):
            return cand.resolve(), pointer
    profile = (profiles_root / f"profile-{datetime.now(UTC).strftime('%Y%m%dT%H%M%S%fZ')}").resolve()
    profile.mkdir(parents=True, exist_ok=True)
    return profile, pointer


def ensure_workspace(root: Path, profile: Path) -> Path:
    workspace = profile / "workspace"
    if _read_json_dict(workspace / "preparation.json").get("kind") == "community_init.v1":
        return workspace
    if workspace.exists() or workspace.is_symlink():
        raise DevError(f"Development workspace is not initialized: {workspace}; run `mise run dev:rebuild`")
    _run(["go", "run", "./cmd/inferyard", "init", "--out", str(workspace)], cwd=root, env=_go_env(), capture=True)
    if _read_json_dict(workspace / "preparation.json").get("kind") != "community_init.v1":
        raise DevError(f"Workspace initialization did not produce a valid workspace: {workspace}")
    return workspace


def _pid_matches_binary(pid: int, expected_binary: str) -> bool:
    if pid <= 0:
        return False
    if os.name == "nt":
        res = subprocess.run(["tasklist", "/FI", f"PID eq {pid}", "/FO", "CSV", "/NH"], capture_output=True, text=True, check=False)
        return res.returncode == 0 and f'"{pid}"' in res.stdout and Path(expected_binary).name.lower() in res.stdout.lower()
    try:
        os.kill(pid, 0)
    except (ProcessLookupError, PermissionError):
        return False
    line = subprocess.run(["ps", "-p", str(pid), "-o", "stat=,command="], capture_output=True, text=True, check=False).stdout.strip()
    return bool(line) and not line.split()[0].startswith("Z") and Path(expected_binary).name in line


def _verify_clean_shutdown(data: Mapping[str, JsonData]) -> None:
    if isinstance(status_raw := data.get("status_file"), str) and status_raw:
        sp = Path(status_raw)
        if _is_link(sp):
            raise DevError(f"Refusing to read symlink shutdown status: {sp}")
        if sp.is_file():
            status = _read_json_dict(sp)
            if status.get("pid") != data.get("pid") or status.get("state") != "stopped":
                raise DevError(f"Previous dev Studio did not shut down cleanly ({status.get('error') or status.get('state')!r}); inspect {data.get('log', '')}")
        elif data.get("state") != "starting":
            raise DevError(f"Missing Studio shutdown confirmation at {sp}; inspect {data.get('log', '')}")
    if isinstance(profile_raw := data.get("profile"), str) and profile_raw:
        owner = Path(profile_raw) / "workspace/logs/engine-owner.json"
        if owner.exists() or owner.is_symlink():
            raise DevError(f"Engine ownership record still exists at {owner}; stop or clear the orphaned engine first")


def stop_recorded(state_dir: Path, *, timeout: float = 30.0) -> bool:
    session_file = state_dir / "session.json"
    if not session_file.exists() and not session_file.is_symlink():
        return False
    if _is_link(session_file):
        raise DevError(f"Refusing to read symlink session record: {session_file}")
    data = _read_json_dict(session_file)
    raw_pid, binary = data.get("pid"), str(data.get("binary", ""))
    if not isinstance(raw_pid, int) or isinstance(raw_pid, bool) or not binary:
        raise DevError(f"Invalid development session record: {session_file}")
    if not _pid_matches_binary(raw_pid, binary):
        _verify_clean_shutdown(data)
        session_file.unlink(missing_ok=True)
        return False
    if os.name == "nt":
        subprocess.run(["taskkill", "/PID", str(raw_pid)], capture_output=True, check=False)
    else:
        try:
            os.kill(raw_pid, signal.SIGTERM)
        except ProcessLookupError:
            _verify_clean_shutdown(data)
            session_file.unlink(missing_ok=True)
            return True
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if not _pid_matches_binary(raw_pid, binary):
            _verify_clean_shutdown(data)
            session_file.unlink(missing_ok=True)
            return True
        time.sleep(0.2)
    raise DevError(f"Development Studio (PID {raw_pid}) did not exit within {int(timeout)}s; inspect {data.get('log', '')}")


def launch_studio(
    root: Path, state_dir: Path, binary: Path, profile: Path, assets: Path, label: str,
    *, readonly_assets: tuple[list[Path], list[Path]] = ([], []), ready_timeout: float = 15.0,
) -> dict[str, JsonData]:
    logs_dir = state_dir / "logs"
    logs_dir.mkdir(parents=True, exist_ok=True)
    tag = f"{datetime.now(UTC).strftime('%Y%m%dT%H%M%SZ')}-{secrets.token_hex(4)}"
    log_path, status_file, session_file = logs_dir / f"studio-{tag}.log", logs_dir / f"studio-{tag}.status.json", state_dir / "session.json"
    ro_models, ro_engines = readonly_assets
    cmd = [
        str(binary), "--dev-profile", str(profile), "--dev-assets", str(assets),
        *(flag for d in ro_models for flag in ("--dev-ro-models", str(d))),
        *(flag for d in ro_engines for flag in ("--dev-ro-engines", str(d))),
        "--dev-label", label, "--dev-status", str(status_file),
    ]
    spawn_kw: dict[str, Path | int | bool] = {"cwd": root, "creationflags": getattr(subprocess, "CREATE_NEW_PROCESS_GROUP", 0)} if os.name == "nt" else {"cwd": root, "start_new_session": True}
    with log_path.open("ab") as stream:
        proc = subprocess.Popen(cmd, stdout=stream, stderr=subprocess.STDOUT, **spawn_kw)
    record: dict[str, JsonData] = {
        "state": "starting", "pid": proc.pid, "binary": str(binary), "profile": str(profile), "assets": str(assets),
        "ro_models": [str(d) for d in ro_models], "ro_engines": [str(d) for d in ro_engines], "status_file": str(status_file), "log": str(log_path),
    }
    atomic_write_json(session_file, record)
    deadline = time.monotonic() + ready_timeout
    while time.monotonic() < deadline:
        if (code := proc.poll()) is not None:
            session_file.unlink(missing_ok=True)
            raise DevError(f"Development Studio exited early with code {code}; inspect {log_path}")
        if (st := _read_json_dict(status_file)).get("state") == "ready" and st.get("pid") == proc.pid:
            record["state"] = "ready"
            atomic_write_json(session_file, record)
            return record
        time.sleep(0.1)
    proc.terminate()
    try:
        proc.wait(timeout=10)
    except subprocess.TimeoutExpired:
        proc.kill()
    session_file.unlink(missing_ok=True)
    raise DevError(f"Development Studio (PID {proc.pid}) did not become ready within {int(ready_timeout)}s; inspect {log_path}")


def develop(root: Path, action: str, *, prepare_only: bool = False, assets_dir: str | None = None, isolated: bool = False) -> None:
    root = root.resolve()
    state_dir = _safe_subdir(root, STATE_DIR_NAME)
    with launcher_lock(state_dir):
        for name in ("active.json", "pending.json"):
            if (legacy := state_dir / name).exists() or legacy.is_symlink():
                raise DevError(f"Legacy development state found at {legacy}; stop previous dev instance and remove it")
        if action == "stop":
            print("Stopped development Studio." if stop_recorded(state_dir) else "No running development Studio recorded.")
            return
        branch = current_branch(root)
        staged_bin, final_bin = build_studio_staged(root, state_dir)
        staged_daemon, final_daemon = build_daemon_staged(root, final_bin)
        assets = resolve_assets_dir(root, state_dir, assets_dir)
        is_iso = isolated or os.environ.get("INFERYARD_DEV_ISOLATED", "").strip().lower() in {"1", "true", "yes"}
        ro_models, ro_engines = ([], []) if is_iso else discover_prod_readonly_assets(assets)
        profile, pointer = resolve_profile(state_dir, branch, rebuild=(action == "rebuild"))
        workspace = ensure_workspace(root, profile)
        if prepare_only:
            print(f"Prepared development build without launching Studio: {staged_bin} (daemon: {staged_daemon})\nWorkspace: {workspace}")
            return
        stop_recorded(state_dir)
        os.replace(staged_bin, final_bin)
        os.replace(staged_daemon, final_daemon)
        label = branch[:19] if branch.startswith("detached-") and len(branch) > 19 else branch
        session = launch_studio(root, state_dir, final_bin.resolve(), profile, assets, label, readonly_assets=(ro_models, ro_engines))
        atomic_write_json(pointer, {"profile_root": str(profile)})
        print(f"Development Studio started (PID {session['pid']}) [{label}]\nWorkspace: {workspace}")
        for title, items in (("Read-only prod models", ro_models), ("Read-only prod engines", ro_engines)):
            if items:
                print(f"{title}: {', '.join(str(p) for p in items)}")
        print(f"Log: {session['log']}")


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", nargs="?", choices=("start", "rebuild", "stop"), default="start")
    parser.add_argument("--prepare-only", action="store_true", help="Build Studio and initialize workspace without opening a window")
    parser.add_argument("--assets", metavar="DIR", help="Directory for downloaded models and engines")
    parser.add_argument("--isolated", action="store_true", help="Do not mount production Studio models and engines read-only")
    args = parser.parse_args(argv)
    if args.action == "stop" and (args.prepare_only or args.assets or args.isolated):
        parser.error("--prepare-only, --assets, and --isolated cannot be combined with stop")
    try:
        develop(ROOT, args.action, prepare_only=args.prepare_only, assets_dir=args.assets, isolated=args.isolated)
    except (DevError, OSError) as exc:
        print(f"Development launcher: {exc}", file=sys.stderr)
        return 1
    except KeyboardInterrupt:
        print("Interrupted.", file=sys.stderr)
        return 130
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
