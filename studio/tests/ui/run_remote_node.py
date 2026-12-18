"""Run native macOS UI E2E for the full Remote Machine lifecycle over loopback 127.0.0.1."""

from __future__ import annotations

import argparse
import json
import os
import shutil
import signal
import struct
import subprocess
import sys
import tempfile
import threading
import time
from dataclasses import dataclass
from http import HTTPStatus
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from types import TracebackType
from typing import IO
from urllib.parse import parse_qs, urlparse

from ui_runner_common import (
    STUDIO_DIR, JsonData, build_local_studio_app, execute_xcode_suite, preflight_desktop,
    require_unlocked_desktop, resolve_derived_data, snapshot_dir_state,
    terminate_workspace_processes, verify_dir_unchanged, write_studio_settings,
    xcode_command as _xcode_command,
)

SUITE_NAME = "remote-node-loopback"
ONLY_TESTING = "PreviewUITests/RemoteNodeLoopbackUITests"
PASS_MARKER = (
    "Test Case '-[PreviewUITests.RemoteNodeLoopbackUITests "
    "testRemoteNodeLoopbackFullLifecycle]' passed"
)
DEFAULT_TIMEOUT_SECONDS = 480
FAKE_ENGINE_DIR_NAME = "llama-cpp-fake"
FAKE_ENGINE_RELEASE = "prism-b10743-adfffbe"
FAKE_ENGINE_SOURCE_URL = (
    "https://github.com/PrismML-Eng/llama.cpp/releases/download/"
    f"{FAKE_ENGINE_RELEASE}/llama-{FAKE_ENGINE_RELEASE}-bin-macos-arm64.tar.gz"
)
SYNTHETIC_GGUF_FILENAME = "Remote-Demo-Q4_K_M.gguf"

_FAKE_LLAMA_SERVER_GO = r'''package main

import (
	"context"; "encoding/json"; "fmt"; "net/http"; "os"; "os/signal"
	"path/filepath"; "slices"; "strconv"; "strings"; "syscall"; "time"
)

type serverOpts struct { host, port, modelPath, alias string; nCtx int64 }

func parseOpts(args []string) serverOpts {
	o := serverOpts{host: "127.0.0.1", port: "8080", nCtx: 4096}
	for i := 0; i+1 < len(args); i++ {
		switch args[i] {
		case "--host": o.host, i = args[i+1], i+1
		case "--port": o.port, i = args[i+1], i+1
		case "-m", "--model": o.modelPath, i = args[i+1], i+1
		case "--alias", "--served-model-name": o.alias, i = args[i+1], i+1
		case "-c", "--ctx-size", "--context-length", "--max-model-len":
			if v, err := strconv.ParseInt(args[i+1], 10, 64); err == nil && v > 0 { o.nCtx = v }
			i++
		}
	}
	if o.alias == "" && o.modelPath != "" { o.alias = strings.TrimSuffix(filepath.Base(o.modelPath), filepath.Ext(o.modelPath)) }
	if o.alias == "" { o.alias = "Remote-Demo-Q4_K_M" }
	return o
}

func writeJSON(w http.ResponseWriter, payload any) { w.Header().Set("Content-Type", "application/json"); _ = json.NewEncoder(w).Encode(payload) }

func main() {
	args := os.Args[1:]
	if slices.Contains(args, "--version") { fmt.Println("version: 10743 (adfffbe41) prism-b10743-adfffbe"); return }
	o := parseOpts(args)
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, map[string]any{"status": "ok"}) })
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4"); _, _ = fmt.Fprint(w, "llamacpp:requests_processing 0\nllamacpp:requests_deferred 0\n")
	})
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, map[string]any{"data": []map[string]any{{"id": o.alias, "object": "model"}}}) })
	mux.HandleFunc("/props", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"build_info": "prism-b10743-adfffbe", "total_slots": 1, "default_generation_settings": map[string]any{"n_ctx": o.nCtx}, "model_path": o.modelPath, "chat_template": "{{ messages }}"})
	})
	mux.HandleFunc("/slots", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, []map[string]any{{"id": 0, "is_processing": false, "n_ctx": o.nCtx, "params": map[string]any{}}}) })
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any; _ = json.NewDecoder(r.Body).Decode(&body)
		reply, usage := "Remote loopback OK", map[string]any{"prompt_tokens": 4, "completion_tokens": 3}
		timings := map[string]any{"cache_n": 0, "prompt_n": 4, "prompt_ms": 12.0, "predicted_n": 3, "predicted_ms": 18.0}
		if stream, _ := body["stream"].(bool); stream {
			w.Header().Set("Content-Type", "text/event-stream"); flusher, _ := w.(http.Flusher)
			chunk, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"index": 0, "delta": map[string]any{"content": reply}, "finish_reason": "stop"}}, "usage": usage, "timings": timings})
			_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", chunk); if flusher != nil { flusher.Flush() }; return
		}
		writeJSON(w, map[string]any{"choices": []map[string]any{{"index": 0, "message": map[string]any{"role": "assistant", "content": reply}, "finish_reason": "stop"}}, "usage": usage, "timings": timings})
	})
	addr := o.host + ":" + o.port; srv := &http.Server{Addr: addr, Handler: mux}
	fmt.Printf("fake llama-server listening on http://%s (model=%s, ctx=%d)\n", addr, o.alias, o.nCtx); _ = os.Stdout.Sync()
	sigCh := make(chan os.Signal, 1); signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() { <-sigCh; ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second); defer cancel(); _ = srv.Shutdown(ctx) }()
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed { fmt.Fprintf(os.Stderr, "fake llama-server error: %v\n", err); os.Exit(1) }
}
'''


@dataclass(frozen=True)
class StagedRemoteEnv:
    home: Path; workspace: Path; host_lock_dir: Path; agent_state_dir: Path
    agent_workspace: Path; agent_lock_dir: Path; agent_home: Path
    fake_engine_binary: Path; synthetic_model_path: Path
    host_inferyard: Path; host_inferyard_snapshot: dict[str, str] | None


def go_build_env() -> dict[str, str]:
    return dict(os.environ, GOTOOLCHAIN="go1.27.3", GOPROXY=os.environ.get("GOPROXY", "https://goproxy.cn,direct"), CGO_ENABLED="0")


def build_local_inferyardd(output: Path, *, studio_dir: Path = STUDIO_DIR) -> Path:
    daemon_path = output / "bin" / "inferyardd"
    daemon_path.parent.mkdir(parents=True, exist_ok=True)
    subprocess.run(["go", "build", "-o", str(daemon_path), "./cmd/inferyardd"], cwd=studio_dir, env=go_build_env(), check=True)
    return daemon_path.resolve()


def build_synthetic_gguf(display_name: str = SYNTHETIC_GGUF_FILENAME, *, ctx_len: int = 4096, file_type: int = 15) -> bytes:
    """Build a minimal valid GGUF v3 binary accepted by InferYard's GGUF scanner."""
    kvs: list[tuple[str, int, str | int]] = [
        ("general.name", 8, display_name), ("general.architecture", 8, "llama"),
        ("general.file_type", 4, file_type), ("llama.context_length", 4, ctx_len),
        ("tokenizer.chat_template", 8, "{{ messages }}"),
    ]
    buf = bytearray(b"GGUF") + bytearray(struct.pack("<IQQ", 3, 1, len(kvs)))
    for key, kind, value in kvs:
        kb = key.encode("utf-8")
        buf.extend(struct.pack("<Q", len(kb)) + kb + struct.pack("<I", kind))
        if kind == 8:
            vb = str(value).encode("utf-8")
            buf.extend(struct.pack("<Q", len(vb)) + vb)
        else:
            buf.extend(struct.pack("<I", int(value)))
    return bytes(buf)


def stage_fake_llama_server(agent_workspace: Path, build_scratch: Path) -> Path:
    """Compile a tiny standalone Go fake llama-server plus Metal and prepare markers."""
    engine_dir = (agent_workspace / "engines" / FAKE_ENGINE_DIR_NAME).resolve()
    engine_dir.mkdir(parents=True, exist_ok=True)
    binary_path, src_dir = engine_dir / "llama-server", build_scratch / "fake-llama-src"
    src_dir.mkdir(parents=True, exist_ok=True)
    src_file = src_dir / "main.go"
    src_file.write_text(_FAKE_LLAMA_SERVER_GO, encoding="utf-8")
    subprocess.run(["go", "build", "-o", str(binary_path), str(src_file)], cwd=src_dir, env=go_build_env(), check=True)
    binary_path.chmod(0o755)
    shutil.rmtree(src_dir, ignore_errors=True)
    metal_lib = engine_dir / "libggml-metal.dylib"
    metal_lib.write_bytes(b"placeholder-libggml-metal\n")
    metal_lib.chmod(0o644)
    prepare_path = engine_dir / "engine-prepare.json"
    prepare_path.write_text(json.dumps({
        "family": "llama-cpp", "engine_release": FAKE_ENGINE_RELEASE,
        "engine": str(binary_path), "source_url": FAKE_ENGINE_SOURCE_URL,
    }, indent=2) + "\n", encoding="utf-8")
    prepare_path.chmod(0o600)
    return binary_path


def stage_remote_agent_environment(
    output: Path, *, host_home: Path | None = None
) -> StagedRemoteEnv:
    """Stage isolated Studio and remote-agent workspaces plus fake engine and model."""
    user_home = (host_home if host_home is not None else Path.home()).resolve()
    host_inferyard = user_home / ".inferyard"
    host_snap = snapshot_dir_state(host_inferyard) if host_inferyard.is_dir() else None
    home, workspace, host_lock_dir = (
        (output / "home").resolve(), (output / "workspace").resolve(), (output / "host-lock").resolve(),
    )
    agent_state_dir, agent_workspace, agent_lock_dir, agent_home = (
        (output / "agent-state").resolve(), (output / "agent-workspace").resolve(),
        (output / "agent-host-lock").resolve(), (output / "agent-home").resolve(),
    )
    for path in (
        home, workspace, host_lock_dir, agent_state_dir,
        agent_workspace / "engines", agent_workspace / "models", agent_lock_dir, agent_home,
    ):
        path.mkdir(parents=True, exist_ok=True)
    agent_state_dir.chmod(0o700)
    agent_lock_dir.chmod(0o700)

    # inferyardd's loadWorkspacesWithRef reads <state-dir>/workspace.json and migrates it.
    ws_cfg = agent_state_dir / "workspace.json"
    ws_cfg.write_text(json.dumps({"path": str(agent_workspace)}, indent=2) + "\n", encoding="utf-8")
    ws_cfg.chmod(0o600)

    fake_engine_binary = stage_fake_llama_server(agent_workspace, output)
    synthetic_model = (agent_workspace / "models" / SYNTHETIC_GGUF_FILENAME).resolve()
    synthetic_model.write_bytes(build_synthetic_gguf(SYNTHETIC_GGUF_FILENAME))
    synthetic_model.chmod(0o600)
    write_studio_settings(home, workspace, keep_services_on_quit=False)
    return StagedRemoteEnv(
        home=home, workspace=workspace, host_lock_dir=host_lock_dir,
        agent_state_dir=agent_state_dir, agent_workspace=agent_workspace,
        agent_lock_dir=agent_lock_dir, agent_home=agent_home,
        fake_engine_binary=fake_engine_binary, synthetic_model_path=synthetic_model,
        host_inferyard=host_inferyard, host_inferyard_snapshot=host_snap,
    )


def verify_host_inferyard_unchanged(staged: StagedRemoteEnv) -> None:
    if staged.host_inferyard_snapshot is not None:
        verify_dir_unchanged(
            "host ~/.inferyard", staged.host_inferyard, staged.host_inferyard_snapshot
        )
    elif staged.host_inferyard.exists():
        raise RuntimeError(f"host ~/.inferyard was created during E2E: {staged.host_inferyard}")


def _matching_pids(needle: str) -> list[int]:
    proc = subprocess.run(["ps", "-ax", "-o", "pid=,command="], capture_output=True, text=True, check=False)
    pids: list[int] = []
    self_pid = os.getpid()
    for line in proc.stdout.splitlines():
        parts = line.strip().split(None, 1)
        if len(parts) == 2 and needle in parts[1]:
            try:
                if (pid := int(parts[0])) != self_pid:
                    pids.append(pid)
            except ValueError:
                continue
    return pids


def terminate_run_processes(output: Path) -> None:
    """Terminate any lingering inferyardd, fake llama-server, or Studio processes for this run."""
    terminate_workspace_processes(output)
    needle = str(output)
    deadline = time.monotonic() + 2.0
    while time.monotonic() < deadline:
        if not _matching_pids(needle):
            return
        time.sleep(0.1)
    for pid in _matching_pids(needle):
        try:
            os.kill(pid, signal.SIGKILL)
        except (ProcessLookupError, PermissionError):
            pass


def xcode_command(
    output: Path | None, derived_data: Path, *, test_without_building: bool = False,
    build_only: bool = False, timeout: int = DEFAULT_TIMEOUT_SECONDS,
) -> list[str]:
    if build_only:
        return _xcode_command(derived_data, action="build-for-testing", output=None, timeout=timeout)
    return _xcode_command(
        derived_data, action="test-without-building" if test_without_building else "test",
        output=output, only_testing=ONLY_TESTING, timeout=timeout,
    )


class RemoteAgentController:
    """Unsandboxed loopback helper that runs inferyardd node join/connect for XCUITest."""

    def __init__(self, daemon: Path, staged: StagedRemoteEnv, output: Path) -> None:
        self._daemon, self._staged, self._output = daemon, staged, output
        self._lock = threading.Lock()
        self._procs: dict[str, subprocess.Popen[bytes]] = {}
        self._handles: list[IO[bytes]] = []
        self._server = ThreadingHTTPServer(("127.0.0.1", 0), self._make_handler())
        self._server.daemon_threads = True
        self.url = f"http://127.0.0.1:{int(self._server.server_address[1])}"
        self._thread = threading.Thread(target=self._server.serve_forever, daemon=True)
        self._thread.start()

    def _spawn(self, name: str, args: list[str], *, include_port_start: bool) -> None:
        env = {
            "HOME": str(self._staged.agent_home), "INFERYARD_AUTOSTART_NO_SPAWN": "1",
            "INFERYARD_HOST_LOCK_DIR": str(self._staged.agent_lock_dir),
            "PATH": os.environ.get("PATH", "/usr/bin:/bin:/usr/sbin:/sbin"),
        }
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
        log_path = self._output / f"{name}.log"
        tail = "\n".join(log_path.read_text(encoding="utf-8", errors="replace").splitlines()[-40:]) if log_path.is_file() else ""
        code = None if proc is None else proc.poll()
        return {"running": proc is not None and code is None, "exit_code": code, "log_tail": tail}

    def stop_processes(self) -> None:
        with self._lock:
            procs, handles = list(self._procs.values()), list(self._handles)
            self._procs.clear(); self._handles.clear()
        for proc in procs:
            if proc.poll() is None: proc.terminate()
        deadline = time.monotonic() + 3.0
        while time.monotonic() < deadline and any(p.poll() is None for p in procs):
            time.sleep(0.1)
        for proc in procs:
            if proc.poll() is None: proc.kill()
        for handle in handles:
            try: handle.close()
            except OSError: pass

    def close(self) -> None:
        self.stop_processes(); self._server.shutdown(); self._server.server_close(); self._thread.join(timeout=2.0)

    def __enter__(self) -> RemoteAgentController: return self
    def __exit__(self, _t: type[BaseException] | None, _v: BaseException | None, _tb: TracebackType | None) -> None: self.close()

    def _make_handler(self) -> type[BaseHTTPRequestHandler]:
        ctrl = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, fmt: str, *args: str | int | float | BaseException | None) -> None: del fmt, args

            def _send(self, status: int, body: dict[str, JsonData]) -> None:
                raw = json.dumps(body).encode("utf-8")
                self.send_response(status); self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(raw))); self.end_headers(); self.wfile.write(raw)

            def _read_body(self) -> dict[str, JsonData]:
                n = int(self.headers.get("Content-Length") or "0")
                if n <= 0: return {}
                try: doc = json.loads(self.rfile.read(n).decode("utf-8"))
                except (UnicodeDecodeError, json.JSONDecodeError): return {}
                return doc if isinstance(doc, dict) else {}

            def do_GET(self) -> None:
                parsed = urlparse(self.path)
                name = (parse_qs(parsed.query).get("name") or [""])[0]
                if parsed.path != "/status": self._send(HTTPStatus.NOT_FOUND, {"error": "not_found"})
                elif name not in {"join", "connect"}: self._send(HTTPStatus.BAD_REQUEST, {"error": "invalid_name"})
                else: self._send(HTTPStatus.OK, ctrl._status(name))

            def do_POST(self) -> None:
                path = urlparse(self.path).path
                if path == "/stop":
                    ctrl.stop_processes(); self._send(HTTPStatus.OK, {"ok": True}); return
                body = self._read_body(); port = body.get("hub_port")
                if not isinstance(port, int) or isinstance(port, bool) or not (1 <= port <= 65535):
                    self._send(HTTPStatus.BAD_REQUEST, {"error": "invalid_hub_port"}); return
                state_dir = str(ctrl._staged.agent_state_dir)
                if path == "/join":
                    code = str(body.get("pair_code") or "")
                    if len(code) != 6 or not code.isdigit():
                        self._send(HTTPStatus.BAD_REQUEST, {"error": "invalid_pair_code"}); return
                    ctrl._spawn("join", ["node", "join", code, "--hub", f"127.0.0.1:{port}", "--state-dir", state_dir, "--no-autostart"], include_port_start=False)
                    self._send(HTTPStatus.OK, {"ok": True})
                elif path == "/connect":
                    ctrl._spawn("connect", ["node", "connect", "--state-dir", state_dir, "--hub", f"127.0.0.1:{port}"], include_port_start=True)
                    self._send(HTTPStatus.OK, {"ok": True})
                else:
                    self._send(HTTPStatus.NOT_FOUND, {"error": "not_found"})

        return Handler


def build_test_runner_env(
    app: Path, daemon: Path, staged: StagedRemoteEnv, *, ctrl_url: str | None = None
) -> dict[str, str]:
    env = dict(
        os.environ,
        TEST_RUNNER_INFERYARD_REMOTE_UI_APP=str(app),
        TEST_RUNNER_INFERYARD_REMOTE_UI_HOME=str(staged.home),
        TEST_RUNNER_INFERYARD_REMOTE_UI_WORKSPACE=str(staged.workspace),
        TEST_RUNNER_INFERYARD_HOST_LOCK_DIR=str(staged.host_lock_dir),
        TEST_RUNNER_INFERYARD_REMOTE_UI_DAEMON=str(daemon),
        TEST_RUNNER_INFERYARD_REMOTE_UI_AGENT_DIR=str(staged.agent_state_dir),
        TEST_RUNNER_INFERYARD_REMOTE_UI_AGENT_WORKSPACE=str(staged.agent_workspace),
        TEST_RUNNER_INFERYARD_REMOTE_UI_AGENT_LOCK_DIR=str(staged.agent_lock_dir),
    )
    if ctrl_url:
        env["TEST_RUNNER_INFERYARD_REMOTE_UI_CTRL_URL"] = ctrl_url
    return env


def _dump_agent_logs_on_failure(output: Path) -> None:
    for log_name in ("join.log", "connect.log"):
        if (log_path := output / log_name).is_file():
            tail = log_path.read_text(encoding="utf-8", errors="replace").splitlines()[-80:]
            print(f"=== {log_name} (tail) ===\n" + "\n".join(tail), flush=True)


def parse_args(argv: list[str] | None = None) -> tuple[argparse.ArgumentParser, argparse.Namespace]:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--app", type=Path, default=None, help="prebuilt InferYard Studio.app")
    parser.add_argument("--inferyardd", type=Path, default=None, help="prebuilt inferyardd binary")
    parser.add_argument(
        "--out-dir", "--output-root", dest="out_dir", type=Path,
        default=Path("build/remote-node-ui-e2e"), help="artifact output root",
    )
    parser.add_argument("--derived-data", type=Path, default=None, help="shared DerivedData cache")
    parser.add_argument("--timeout", type=int, default=DEFAULT_TIMEOUT_SECONDS, help="test timeout")
    parser.add_argument("--keep-workspace", action="store_true", help="keep workspaces after run")
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--build-only", action="store_true", help="run xcodebuild build-for-testing")
    mode.add_argument("--test-without-building", action="store_true", help="skip xcodebuild build")
    return parser, parser.parse_args(argv)


def main(argv: list[str] | None = None, *, host_home: Path | None = None) -> int:
    parser, args = parse_args(argv)
    if sys.platform != "darwin":
        parser.error("remote node loopback UI E2E requires macOS, an unlocked desktop, and Xcode")
    if args.timeout < 30:
        parser.error("--timeout must be at least 30 seconds")

    args.out_dir.mkdir(parents=True, exist_ok=True)
    derived_data = resolve_derived_data(args.out_dir, args.derived_data)
    derived_data.mkdir(parents=True, exist_ok=True)
    if args.build_only:
        print(f"UI e2e build-for-testing derived data: {derived_data}", flush=True)
        started = time.perf_counter()
        rc = subprocess.run(xcode_command(None, derived_data, build_only=True, timeout=args.timeout), check=False).returncode
        print(f"UI e2e build-for-testing {'passed' if rc == 0 else 'failed'}: {time.perf_counter() - started:.1f}s", flush=True)
        return rc

    explicit_daemon = args.inferyardd.expanduser().resolve() if args.inferyardd else None
    if explicit_daemon is not None and not explicit_daemon.is_file():
        parser.error(f"inferyardd binary is missing: {explicit_daemon}")
    preflight_desktop(parser, require_unlocked_desktop)

    output = Path(tempfile.mkdtemp(prefix="run-", dir=args.out_dir.resolve()))
    app = (
        args.app.expanduser().resolve() if args.app is not None
        else build_local_studio_app(STUDIO_DIR, output, bundle_id=f"local.inferyard.studio-remote-ui.{output.name}")
    )
    if not app.is_dir():
        shutil.rmtree(output, ignore_errors=True)
        parser.error(f"Studio .app bundle is missing: {app}")

    daemon = explicit_daemon if explicit_daemon is not None else build_local_inferyardd(output)
    staged = stage_remote_agent_environment(output, host_home=host_home)
    try:
        print(f"Remote node loopback UI E2E artifacts: {output}", flush=True)
        cmd = xcode_command(output, derived_data, test_without_building=args.test_without_building, timeout=args.timeout)
        with RemoteAgentController(daemon, staged, output) as ctrl:
            return execute_xcode_suite(
                cmd, build_test_runner_env(app, daemon, staged, ctrl_url=ctrl.url), output,
                suite=SUITE_NAME, label="Remote node loopback UI E2E", pass_marker=PASS_MARKER,
                test_name="RemoteNodeLoopbackUITests",
                extra_manifest={
                    "app": str(app), "daemon": str(daemon), "workspace": str(staged.workspace),
                    "agent_dir": str(staged.agent_state_dir), "agent_workspace": str(staged.agent_workspace),
                },
                runner=subprocess.run, on_failure=lambda _log: _dump_agent_logs_on_failure(output),
            )
    finally:
        terminate_run_processes(output)
        if not args.keep_workspace:
            for d in (
                staged.workspace, staged.agent_workspace, staged.agent_state_dir,
                staged.agent_home, staged.agent_lock_dir, staged.host_lock_dir, output / "bin",
            ):
                shutil.rmtree(d, ignore_errors=True)
            if args.app is None:
                shutil.rmtree(output / "app", ignore_errors=True)
        verify_host_inferyard_unchanged(staged)


if __name__ == "__main__":
    raise SystemExit(main())
