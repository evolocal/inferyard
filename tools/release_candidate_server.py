"""Read-only auto-TTL LAN HTTP server for distributing verified release candidates."""

from __future__ import annotations

import http.server
import json
import os
import posixpath
import shutil
import socket
import threading
from collections.abc import Callable
from datetime import datetime, timedelta, timezone
from pathlib import Path
from typing import NotRequired, TypedDict
from urllib.parse import unquote


class ServeInfo(TypedDict):
    url: str
    manifest_url: str
    sha256sums_url: str
    bind: str
    lan_ip: str
    port: int
    pid: int
    dir: str
    version: str
    source_commit: str
    expires_at: str
    stopped_by: NotRequired[str]


def detect_lan_ipv4() -> str:
    sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    try:
        sock.connect(("192.0.2.1", 80))
        ip = str(sock.getsockname()[0]).strip()
        return ip or "127.0.0.1"
    except OSError:
        return "127.0.0.1"
    finally:
        sock.close()


def _make_readonly_handler(serve_root: Path) -> type[http.server.BaseHTTPRequestHandler]:
    resolved_root = serve_root.resolve()

    class _CandidateHandler(http.server.BaseHTTPRequestHandler):
        def _resolve_target(self) -> Path | None:
            raw_path = unquote(self.path.split("?", 1)[0])
            norm = posixpath.normpath(raw_path).lstrip("/")
            if not norm or norm == "." or norm.startswith("..") or "/../" in f"/{norm}/":
                return None
            target = resolved_root / norm
            if target.is_symlink():
                return None
            resolved = target.resolve()
            try:
                resolved.relative_to(resolved_root)
            except ValueError:
                return None
            return resolved if resolved.is_file() else None

        def _send_file(self, *, include_body: bool) -> None:
            target = self._resolve_target()
            if target is None:
                self.send_response(404)
                self.end_headers()
                return
            size = target.stat().st_size
            self.send_response(200)
            ctype = "application/json" if target.suffix == ".json" else "application/octet-stream"
            self.send_header("Content-Type", ctype)
            self.send_header("Content-Length", str(size))
            self.end_headers()
            if include_body:
                with target.open("rb") as fh:
                    shutil.copyfileobj(fh, self.wfile)

        def do_HEAD(self) -> None:
            self._send_file(include_body=False)

        def do_GET(self) -> None:
            self._send_file(include_body=True)

        def log_message(self, fmt: str, *args: str | int | float | bool | None) -> None:
            del fmt, args

    return _CandidateHandler


def serve_verified_dir(
    resolved_root: Path,
    *,
    version: str,
    source_commit: str,
    bind: str = "0.0.0.0",
    port: int = 0,
    ttl_seconds: int = 1800,
    ready_file: Path | None = None,
    lan_ip_detector: Callable[[], str] = detect_lan_ipv4,
) -> ServeInfo:
    if ttl_seconds <= 0:
        raise ValueError("--ttl must be positive")
    server = http.server.ThreadingHTTPServer((bind, port), _make_readonly_handler(resolved_root))
    bound_port = int(server.server_address[1])
    advertise_ip = lan_ip_detector() if bind in ("0.0.0.0", "") else bind
    expires_at = (datetime.now(timezone.utc) + timedelta(seconds=ttl_seconds)).strftime(
        "%Y-%m-%dT%H:%M:%SZ"
    )
    info: ServeInfo = {
        "url": f"http://{advertise_ip}:{bound_port}",
        "manifest_url": f"http://{advertise_ip}:{bound_port}/candidate-manifest.json",
        "sha256sums_url": f"http://{advertise_ip}:{bound_port}/SHA256SUMS",
        "bind": bind,
        "lan_ip": advertise_ip,
        "port": bound_port,
        "pid": os.getpid(),
        "dir": str(resolved_root),
        "version": version,
        "source_commit": source_commit,
        "expires_at": expires_at,
    }
    if ready_file is not None:
        rf = ready_file.expanduser().resolve()
        rf.parent.mkdir(parents=True, exist_ok=True)
        rf.write_text(json.dumps(info, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
    print(json.dumps(info, ensure_ascii=False), flush=True)

    timer = threading.Timer(float(ttl_seconds), server.shutdown)
    timer.daemon = True
    timer.start()
    try:
        server.serve_forever(poll_interval=0.2)
    except KeyboardInterrupt:
        info["stopped_by"] = "interrupt"
    finally:
        timer.cancel()
        server.server_close()
    return info
