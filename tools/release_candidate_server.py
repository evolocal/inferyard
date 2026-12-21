"""Read-only auto-TTL LAN HTTP server for distributing verified release candidates."""

from __future__ import annotations

import http.server
import ipaddress
import json
import os
import posixpath
import re
import shutil
import socket
import subprocess
import sys
import threading
from collections.abc import Callable, Sequence
from datetime import datetime, timedelta, timezone
from pathlib import Path
from typing import NotRequired, TypedDict
from urllib.parse import unquote

_VIRTUAL_IFACE_PREFIXES = (
    "lo", "utun", "tun", "tap", "wg", "tailscale", "docker", "veth", "br-", "virbr",
    "vmnet", "awdl", "llw", "anpi", "bridge", "gif", "stf", "vethernet",
)
_FAKE_IP_NET = ipaddress.ip_network("198.18.0.0/15")
_CGNAT_NET = ipaddress.ip_network("100.64.0.0/10")
_RFC1918_NETS = (
    ipaddress.ip_network("192.168.0.0/16"),
    ipaddress.ip_network("10.0.0.0/8"),
    ipaddress.ip_network("172.16.0.0/12"),
)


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


def _is_usable_lan_ipv4(raw_ip: str) -> bool:
    try:
        addr = ipaddress.IPv4Address(raw_ip.strip())
    except ValueError:
        return False
    if addr.is_loopback or addr.is_link_local or addr.is_multicast or addr.is_unspecified:
        return False
    if addr in _FAKE_IP_NET or addr in _CGNAT_NET:
        return False
    return any(addr in net for net in _RFC1918_NETS)


def _is_virtual_interface(iface: str) -> bool:
    lower = iface.strip().lower().rstrip(":")
    return any(lower.startswith(prefix) for prefix in _VIRTUAL_IFACE_PREFIXES)


def select_preferred_lan_ipv4(candidates: Sequence[tuple[str, str]]) -> str | None:
    physical: list[tuple[int, str]] = []
    fallback: list[tuple[int, str]] = []
    for iface, raw_ip in candidates:
        ip = raw_ip.strip()
        if not _is_usable_lan_ipv4(ip):
            continue
        addr = ipaddress.IPv4Address(ip)
        rank = next((idx for idx, net in enumerate(_RFC1918_NETS) if addr in net), 9)
        bucket = fallback if _is_virtual_interface(iface) else physical
        bucket.append((rank, ip))
    if physical:
        physical.sort(key=lambda item: item[0])
        return physical[0][1]
    if fallback:
        fallback.sort(key=lambda item: item[0])
        return fallback[0][1]
    return None


def _parse_ifconfig_ipv4(output: str) -> list[tuple[str, str]]:
    found: list[tuple[str, str]] = []
    iface = ""
    for line in output.splitlines():
        if line and not line[0].isspace() and ":" in line:
            iface = line.split(":", 1)[0].strip()
            continue
        if m := re.search(r"\binet\s+(\d+\.\d+\.\d+\.\d+)\b", line):
            found.append((iface, m.group(1)))
    return found


def _parse_ip_addr_ipv4(output: str) -> list[tuple[str, str]]:
    found: list[tuple[str, str]] = []
    for line in output.splitlines():
        if m := re.match(r"^\d+:\s+(\S+)\s+inet\s+(\d+\.\d+\.\d+\.\d+)/", line.strip()):
            found.append((m.group(1), m.group(2)))
    return found


def detect_lan_ipv4() -> str:
    sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    try:
        sock.connect(("192.0.2.1", 80))
        probed = str(sock.getsockname()[0]).strip()
        if _is_usable_lan_ipv4(probed):
            return probed
    except OSError:
        probed = ""
    finally:
        sock.close()

    candidates: list[tuple[str, str]] = []
    if sys.platform.startswith("linux") and shutil.which("ip"):
        proc = subprocess.run(["ip", "-4", "-o", "addr", "show"], capture_output=True, text=True, check=False)
        if proc.returncode == 0:
            candidates.extend(_parse_ip_addr_ipv4(proc.stdout))
    elif shutil.which("ifconfig"):
        proc = subprocess.run(["ifconfig"], capture_output=True, text=True, check=False)
        if proc.returncode == 0:
            candidates.extend(_parse_ifconfig_ipv4(proc.stdout))
    if chosen := select_preferred_lan_ipv4(candidates):
        return chosen
    try:
        host_ips = [("", str(info[4][0])) for info in socket.getaddrinfo(socket.gethostname(), None, socket.AF_INET)]
        if chosen := select_preferred_lan_ipv4(host_ips):
            return chosen
    except OSError:
        host_ips = []
    del host_ips
    return probed if probed and probed != "0.0.0.0" else "127.0.0.1"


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
    advertise_ip: str | None = None,
    lan_ip_detector: Callable[[], str] = detect_lan_ipv4,
) -> ServeInfo:
    if ttl_seconds <= 0:
        raise ValueError("--ttl must be positive")
    server = http.server.ThreadingHTTPServer((bind, port), _make_readonly_handler(resolved_root))
    bound_port = int(server.server_address[1])
    chosen_ip = (
        advertise_ip.strip()
        if advertise_ip and advertise_ip.strip()
        else (lan_ip_detector() if bind in ("0.0.0.0", "") else bind)
    )
    expires_at = (datetime.now(timezone.utc) + timedelta(seconds=ttl_seconds)).strftime(
        "%Y-%m-%dT%H:%M:%SZ"
    )
    info: ServeInfo = {
        "url": f"http://{chosen_ip}:{bound_port}",
        "manifest_url": f"http://{chosen_ip}:{bound_port}/candidate-manifest.json",
        "sha256sums_url": f"http://{chosen_ip}:{bound_port}/SHA256SUMS",
        "bind": bind,
        "lan_ip": chosen_ip,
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
