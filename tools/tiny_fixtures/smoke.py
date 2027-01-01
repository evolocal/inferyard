"""Live local binary smoke verifier for Strata glimmer and Splash 1.9.3 fixtures."""

from __future__ import annotations

import json
import os
import platform
import signal
import socket
import subprocess
import time
import urllib.error
import urllib.request
from pathlib import Path
from typing import TypedDict


class ChatMessage(TypedDict):
    role: str
    content: str


class ChatRequest(TypedDict):
    model: str
    messages: list[ChatMessage]
    max_tokens: int
    temperature: int
    stream: bool


class SmokeResult(TypedDict):
    ok: bool
    engine: str
    model_id: str
    reply: str
    boot_plus_infer_s: float
    infer_s: float


def _pick_free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as sock:
        sock.bind(("127.0.0.1", 0))
        return int(sock.getsockname()[1])


def _http_get_raw(url: str, timeout_s: float = 3.0) -> tuple[int, str]:
    req = urllib.request.Request(url, method="GET", headers={"User-Agent": "inferyard-tiny-smoke/1.0"})
    try:
        with urllib.request.urlopen(req, timeout=timeout_s) as resp:
            return int(resp.status), resp.read().decode("utf-8", errors="replace").strip()
    except urllib.error.HTTPError as exc:
        code = int(exc.code)
        exc.close()
        return code, ""


def _http_post_chat(url: str, payload: ChatRequest, timeout_s: float) -> tuple[int, str]:
    data = json.dumps(payload).encode("utf-8")
    req = urllib.request.Request(
        url,
        data=data,
        method="POST",
        headers={"Content-Type": "application/json", "User-Agent": "inferyard-tiny-smoke/1.0"},
    )
    with urllib.request.urlopen(req, timeout=timeout_s) as resp:
        raw = resp.read().decode("utf-8", errors="replace").strip()
        parsed = json.loads(raw) if raw else {}
        choices = parsed.get("choices") if isinstance(parsed, dict) else None
        msg = choices[0].get("message") if isinstance(choices, list) and choices and isinstance(choices[0], dict) else {}
        content = str((msg or {}).get("content") or (msg or {}).get("reasoning_content") or "").strip()
        return int(resp.status), content


def _terminate_tree(proc: subprocess.Popen[str], timeout_s: float = 10.0) -> None:
    if proc.poll() is not None:
        return
    try:
        if platform.system() != "Windows":
            os.killpg(os.getpgid(proc.pid), signal.SIGTERM)
        else:
            proc.terminate()
    except OSError:
        pass
    try:
        proc.wait(timeout=timeout_s)
    except subprocess.TimeoutExpired:
        try:
            if platform.system() != "Windows":
                os.killpg(os.getpgid(proc.pid), signal.SIGKILL)
            else:
                proc.kill()
        except OSError:
            pass
        proc.wait(timeout=5.0)


def _poll_ready(base_url: str, proc: subprocess.Popen[str], health_paths: tuple[str, ...], timeout_s: float, default_model: str) -> str:
    deadline = time.monotonic() + timeout_s
    while time.monotonic() < deadline:
        if proc.poll() is not None:
            tail = ""
            if proc.stdout is not None:
                tail = proc.stdout.read().strip()[-1200:]
            raise RuntimeError(f"engine exited early with code {proc.returncode}: {tail}")
        ready = True
        for path in health_paths:
            try:
                status, raw = _http_get_raw(f"{base_url}{path}")
                if status == 404:
                    continue
                if status != 200:
                    ready = False
                    break
                doc = json.loads(raw) if raw else None
                if isinstance(doc, dict) and (doc.get("ready") is False or doc.get("loaded") is False):
                    ready = False
                break
            except (OSError, ValueError):
                ready = False
                break
        if ready:
            try:
                m_status, m_raw = _http_get_raw(f"{base_url}/v1/models")
                m_doc = json.loads(m_raw) if m_raw else None
                if m_status == 200 and isinstance(m_doc, dict):
                    data = m_doc.get("data")
                    if isinstance(data, list) and data and isinstance(data[0], dict):
                        mid = str(data[0].get("id") or "").strip()
                        if mid:
                            return mid
                    return default_model
            except (OSError, ValueError):
                pass
        time.sleep(0.2)
    raise TimeoutError(f"engine at {base_url} did not become ready within {timeout_s:.1f}s")


def run_live_smoke(
    engine: str,
    *,
    executable: Path,
    model_path: Path,
    draft_path: Path | None = None,
    server_script: Path | None = None,
    timeout_s: float = 120.0,
) -> SmokeResult:
    """Launch a real local Strata or Splash binary against a tiny fixture and verify chat inference."""
    port = _pick_free_port()
    base_url = f"http://127.0.0.1:{port}"
    served = "inferyard-tiny-smoke"
    env = {**os.environ, "HF_HUB_OFFLINE": "1", "TRANSFORMERS_OFFLINE": "1"}

    if engine == "splash":
        argv = [
            str(executable),
            "serve",
            "--model",
            "local/tiny-smoke",
            "--model-dir",
            str(model_path),
            "--served-model-name",
            served,
            "--announce-served-name",
            "--max-context",
            "2048",
            "--max-concurrent-requests",
            "1",
            "--offline",
            "--no-webui",
            "--host",
            "127.0.0.1",
            "--port",
            str(port),
        ]
        if draft_path is not None:
            argv.extend(["--draft-model", str(draft_path)])
        health_paths = ("/ready", "/health")
        cwd = executable.parent
    elif engine == "strata":
        if server_script is None:
            raise ValueError("strata smoke requires --server-script pointing to serve/server.py")
        argv = [
            str(executable),
            str(server_script),
            "--engine",
            "strata",
            "--config",
            str(model_path),
            "--host",
            "127.0.0.1",
            "--port",
            str(port),
        ]
        health_paths = ("/health",)
        cwd = server_script.parent.parent
    else:
        raise ValueError(f"unsupported smoke engine: {engine!r}")

    creationflags = getattr(subprocess, "CREATE_NEW_PROCESS_GROUP", 0) if platform.system() == "Windows" else 0
    proc = subprocess.Popen(
        argv,
        cwd=cwd,
        env=env,
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        text=True,
        start_new_session=(platform.system() != "Windows"),
        creationflags=creationflags,
    )
    t0 = time.perf_counter()
    try:
        model_id = _poll_ready(base_url, proc, health_paths, timeout_s, served)
        inf_t0 = time.perf_counter()
        status, content = _http_post_chat(
            f"{base_url}/v1/chat/completions",
            {
                "model": model_id,
                "messages": [{"role": "user", "content": "Reply with the single word OK."}],
                "max_tokens": 24,
                "temperature": 0,
                "stream": False,
            },
            timeout_s,
        )
        inf_s = time.perf_counter() - inf_t0
        if status != 200 or not content:
            raise RuntimeError(f"chat/completions failed: status={status} reply={content!r}")
        return {
            "ok": True,
            "engine": engine,
            "model_id": model_id,
            "reply": content[:80],
            "boot_plus_infer_s": round(time.perf_counter() - t0, 3),
            "infer_s": round(inf_s, 3),
        }
    finally:
        _terminate_tree(proc)
