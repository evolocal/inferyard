"""Staging and loopback controller helpers for RemoteNodeLoopbackUITests."""

from __future__ import annotations

import contextlib
import json
import os
import sqlite3
import subprocess
import threading
import time
from collections.abc import Callable
from dataclasses import dataclass
from http import HTTPStatus
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from types import TracebackType
from typing import IO
from urllib.parse import parse_qs, urlparse

from fake_llama_stage import build_fake_llama_server, write_synthetic_gguf
from ui_runner_common import JsonData, snapshot_host_inferyard, write_studio_settings

FAKE_ENGINE_DIR_NAME = "llama-cpp-fake"
FAKE_ENGINE_RELEASE = "prism-b10743-adfffbe"
FAKE_ENGINE_SOURCE_URL = f"https://github.com/PrismML-Eng/llama.cpp/releases/download/{FAKE_ENGINE_RELEASE}/llama-{FAKE_ENGINE_RELEASE}-bin-macos-arm64.tar.gz"
SYNTHETIC_GGUF_FILENAME = "Remote-Demo-Q4_K_M.gguf"
_AGENT_DB_SCHEMA_V1_SQL = """
CREATE TABLE IF NOT EXISTS agent_config_kv (key TEXT PRIMARY KEY, value_json TEXT NOT NULL, updated_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS remote_services (service_id TEXT PRIMARY KEY, receipt_json TEXT NOT NULL, status TEXT NOT NULL DEFAULT '', port INTEGER NOT NULL DEFAULT 0, updated_at TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS idx_remote_services_status ON remote_services(status);
CREATE INDEX IF NOT EXISTS idx_remote_services_port ON remote_services(port);
CREATE TABLE IF NOT EXISTS remote_jobs (job_id TEXT PRIMARY KEY, state TEXT NOT NULL DEFAULT '', cancel_requested INTEGER NOT NULL DEFAULT 0, job_json TEXT NOT NULL, context_speed_result_json TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS idx_remote_jobs_state ON remote_jobs(state);
PRAGMA user_version = 1;
"""


def _seed_agent_workspace_db(state_dir: Path, agent_workspace: Path) -> Path:
    db_path = state_dir / "remote-agent.db"
    payload = json.dumps({"path": str(agent_workspace), "previous": []}, ensure_ascii=False)
    with contextlib.closing(sqlite3.connect(db_path)) as conn:
        conn.executescript(_AGENT_DB_SCHEMA_V1_SQL)
        conn.execute(
            "INSERT OR REPLACE INTO agent_config_kv (key, value_json, updated_at) VALUES ('workspace', ?, '2026-06-01T08:00:00Z')",
            (payload,),
        )
        conn.commit()
    if os.name == "posix":
        db_path.chmod(0o600)
    return db_path


@dataclass(frozen=True)
class StagedRemoteEnv:
    home: Path
    workspace: Path
    host_lock_dir: Path
    agent_state_dir: Path
    agent_workspace: Path
    agent_lock_dir: Path
    agent_home: Path
    fake_engine_binary: Path
    synthetic_model_path: Path
    host_inferyard: Path
    host_inferyard_snapshot: dict[str, str] | None


def stage_fake_llama_server(agent_workspace: Path, _build_scratch: Path | None = None) -> Path:
    return build_fake_llama_server(
        (agent_workspace / "engines" / FAKE_ENGINE_DIR_NAME).resolve(),
        version_banner=f"version: 10743 (adfffbe41) {FAKE_ENGINE_RELEASE}",
        build_info=FAKE_ENGINE_RELEASE,
        default_model=SYNTHETIC_GGUF_FILENAME,
        default_reply="Remote loopback OK",
        source_url=FAKE_ENGINE_SOURCE_URL,
    )


def stage_remote_agent_environment(
    output: Path, *, host_home: Path | None = None,
    stage_engine_fn: Callable[[Path, Path | None], Path] = stage_fake_llama_server,
) -> StagedRemoteEnv:
    host_inf, host_snap = snapshot_host_inferyard(host_home)
    home, ws, hlock = (output / "home").resolve(), (output / "workspace").resolve(), (output / "host-lock").resolve()
    astate, aws, alock, ahome = (output / "agent-state").resolve(), (output / "agent-workspace").resolve(), (output / "agent-host-lock").resolve(), (output / "agent-home").resolve()
    for d in (home, ws, hlock, astate, aws / "engines", aws / "models", alock, ahome):
        d.mkdir(parents=True, exist_ok=True)
    astate.chmod(0o700); alock.chmod(0o700)
    _seed_agent_workspace_db(astate, aws)
    fake_bin = stage_engine_fn(aws, output)
    model = write_synthetic_gguf((aws / "models" / SYNTHETIC_GGUF_FILENAME).resolve(), name=SYNTHETIC_GGUF_FILENAME, context_length=4096, file_type=15, mode=0o600)
    write_studio_settings(home, ws, keep_services_on_quit=False)
    return StagedRemoteEnv(home, ws, hlock, astate, aws, alock, ahome, fake_bin, model, host_inf, host_snap)


class RemoteAgentController:
    """Unsandboxed loopback HTTP helper running inferyardd node join/connect for XCUITest."""

    def __init__(self, daemon: Path, staged: StagedRemoteEnv, output: Path) -> None:
        self._daemon, self._staged, self._output = daemon, staged, output
        self._lock, self._procs, self._handles = threading.Lock(), dict[str, subprocess.Popen[bytes]](), list[IO[bytes]]()
        self._server = ThreadingHTTPServer(("127.0.0.1", 0), self._make_handler())
        self._server.daemon_threads = True
        self.url = f"http://127.0.0.1:{int(self._server.server_address[1])}"
        self._thread = threading.Thread(target=self._server.serve_forever, daemon=True)
        self._thread.start()

    def _spawn(self, name: str, args: list[str], *, include_port_start: bool) -> None:
        env = {"HOME": str(self._staged.agent_home), "INFERYARD_AUTOSTART_NO_SPAWN": "1", "INFERYARD_HOST_LOCK_DIR": str(self._staged.agent_lock_dir), "PATH": os.environ.get("PATH", "/usr/bin:/bin:/usr/sbin:/sbin")}
        if include_port_start:
            env["INFERYARD_SERVICE_PORT_START"] = "19350"
        handle = (self._output / f"{name}.log").open("wb")
        proc = subprocess.Popen([str(self._daemon), *args], env=env, stdout=handle, stderr=subprocess.STDOUT)
        with self._lock:
            self._procs[name] = proc
            self._handles.append(handle)

    def _status(self, name: str) -> dict[str, JsonData]:
        with self._lock:
            proc = self._procs.get(name)
        lp = self._output / f"{name}.log"
        tail = "\n".join(lp.read_text(encoding="utf-8", errors="replace").splitlines()[-40:]) if lp.is_file() else ""
        code = None if proc is None else proc.poll()
        return {"running": proc is not None and code is None, "exit_code": code, "log_tail": tail}

    def stop_processes(self) -> None:
        with self._lock:
            procs, handles = list(self._procs.values()), list(self._handles)
            self._procs.clear(); self._handles.clear()
        for p in procs:
            if p.poll() is None:
                p.terminate()
        deadline = time.monotonic() + 3.0
        while time.monotonic() < deadline and any(p.poll() is None for p in procs):
            time.sleep(0.1)
        for p in procs:
            if p.poll() is None:
                p.kill()
        for h in handles:
            try:
                h.close()
            except OSError:
                pass

    def close(self) -> None:
        self.stop_processes(); self._server.shutdown(); self._server.server_close(); self._thread.join(timeout=2.0)

    def __enter__(self) -> RemoteAgentController:
        return self

    def __exit__(self, _t: type[BaseException] | None, _v: BaseException | None, _tb: TracebackType | None) -> None:
        self.close()

    def _make_handler(self) -> type[BaseHTTPRequestHandler]:
        ctrl = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, fmt: str, *args: str | int | float | bool | None) -> None:
                del fmt, args

            def _send(self, status: int, body: dict[str, JsonData]) -> None:
                raw = json.dumps(body).encode("utf-8")
                self.send_response(status); self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(raw))); self.end_headers(); self.wfile.write(raw)

            def _read_body(self) -> dict[str, JsonData]:
                n = int(self.headers.get("Content-Length") or "0")
                if n <= 0:
                    return {}
                try:
                    doc = json.loads(self.rfile.read(n).decode("utf-8"))
                except (UnicodeDecodeError, json.JSONDecodeError):
                    return {}
                return doc if isinstance(doc, dict) else {}

            def do_GET(self) -> None:
                parsed = urlparse(self.path)
                name = (parse_qs(parsed.query).get("name") or [""])[0]
                if parsed.path != "/status":
                    self._send(HTTPStatus.NOT_FOUND, {"error": "not_found"})
                elif name not in {"join", "connect"}:
                    self._send(HTTPStatus.BAD_REQUEST, {"error": "invalid_name"})
                else:
                    self._send(HTTPStatus.OK, ctrl._status(name))

            def do_POST(self) -> None:
                path = urlparse(self.path).path
                if path == "/stop":
                    ctrl.stop_processes(); self._send(HTTPStatus.OK, {"ok": True}); return
                body = self._read_body(); port = body.get("hub_port")
                if not isinstance(port, int) or isinstance(port, bool) or not (1 <= port <= 65535):
                    self._send(HTTPStatus.BAD_REQUEST, {"error": "invalid_hub_port"}); return
                sdir = str(ctrl._staged.agent_state_dir)
                if path == "/join":
                    code = str(body.get("pair_code") or "")
                    if len(code) != 6 or not code.isdigit():
                        self._send(HTTPStatus.BAD_REQUEST, {"error": "invalid_pair_code"}); return
                    ctrl._spawn("join", ["node", "join", code, "--hub", f"127.0.0.1:{port}", "--state-dir", sdir, "--no-autostart"], include_port_start=False)
                    self._send(HTTPStatus.OK, {"ok": True})
                elif path == "/connect":
                    ctrl._spawn("connect", ["node", "connect", "--state-dir", sdir, "--hub", f"127.0.0.1:{port}"], include_port_start=True)
                    self._send(HTTPStatus.OK, {"ok": True})
                else:
                    self._send(HTTPStatus.NOT_FOUND, {"error": "not_found"})

        return Handler
