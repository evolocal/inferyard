#!/usr/bin/env python3
"""Cross-platform remote-peer helper for L4 release-gate LAN and tsnet E2E."""

from __future__ import annotations

import argparse
import http.server
import json
import os
import shutil
import subprocess
import sys
import threading
import time
from collections.abc import Mapping, Sequence
from pathlib import Path
from typing import TypedDict

_ISOLATED_ENV_DEFAULTS: dict[str, str] = {
    "INFERYARD_SUPABASE_URL": "off",
    "INFERYARD_CATALOG_URL": "off",
    "INFERYARD_NO_SYSTEM_PROXY": "1",
    "INFERYARD_SKIP_USER_PATH_MUTATION": "1",
}


class TSNetJoinSummary(TypedDict):
    mode: str
    status: str
    node_id: str
    state_dir: str
    allowed_tunnel_ports: list[int]
    tunnel_port: int
    tunnel_hits: int
    elapsed_seconds: float


class LANJoinSummary(TypedDict):
    mode: str
    status: str
    node_id: str
    state_dir: str
    hold_seconds: float
    elapsed_seconds: float


class PeerRunError(RuntimeError):
    """Raised when a remote-peer pairing, config patch, or connect step fails."""


def redact_secret(text: str, secret: str) -> str:
    """Scrub any occurrence of secret from diagnostic text before printing."""
    if not secret:
        return text
    return text.replace(secret, "<REDACTED>")


def build_isolated_env(
    base_env: Mapping[str, str] | None = None,
    *,
    auth_key: str = "",
) -> dict[str, str]:
    """Construct isolated child environment for inferyardd test runs."""
    env = dict(os.environ if base_env is None else base_env)
    env.update(_ISOLATED_ENV_DEFAULTS)
    if auth_key:
        env["INFERYARD_TS_AUTHKEY"] = auth_key
    else:
        env.pop("INFERYARD_TS_AUTHKEY", None)
    return env


def read_authkey(authkey_file: Path | None, base_env: Mapping[str, str] | None = None) -> str:
    """Load Tailscale auth key silently from file or INFERYARD_TS_AUTHKEY env."""
    if authkey_file is not None:
        raw = authkey_file.expanduser().read_text(encoding="utf-8")
        key = raw.strip()
        if not key:
            raise PeerRunError(f"auth key file is empty: {authkey_file}")
        return key
    env = os.environ if base_env is None else base_env
    key = env.get("INFERYARD_TS_AUTHKEY", "").strip()
    if not key:
        raise PeerRunError("missing Tailscale auth key (--authkey-file or INFERYARD_TS_AUTHKEY)")
    return key


def patch_allowed_tunnel_ports(config_path: Path, port: int) -> list[int]:
    """Patch agent_config.json using UTF-8 without BOM to allow the given tunnel port."""
    if port < 1 or port > 65535:
        raise PeerRunError(f"invalid tunnel port: {port}")
    raw_bytes = config_path.read_bytes()
    doc = json.loads(raw_bytes.decode("utf-8-sig"))
    if not isinstance(doc, dict):
        raise PeerRunError(f"unexpected JSON root in {config_path}")
    existing = doc.get("allowed_tunnel_ports")
    ports: list[int] = []
    if isinstance(existing, list):
        for item in existing:
            if isinstance(item, int) and item not in ports:
                ports.append(item)
    if port not in ports:
        ports.append(port)
    doc["allowed_tunnel_ports"] = ports
    encoded = (json.dumps(doc, indent=2, ensure_ascii=False) + "\n").encode("utf-8")
    tmp_path = config_path.with_suffix(config_path.suffix + ".tmp")
    tmp_path.write_bytes(encoded)
    tmp_path.replace(config_path)
    return ports


class _LocalProbeServer:
    """In-process loopback HTTP server used to verify cross-network tunnels."""

    def __init__(self, port: int, body: str) -> None:
        self._body = body.encode("utf-8")
        self.hit_event = threading.Event()
        self._lock = threading.Lock()
        self.hit_count = 0
        outer = self

        class _Handler(http.server.BaseHTTPRequestHandler):
            def do_GET(self) -> None:
                with outer._lock:
                    outer.hit_count += 1
                outer.hit_event.set()
                self.send_response(200)
                self.send_header("Content-Type", "text/plain; charset=utf-8")
                self.send_header("Content-Length", str(len(outer._body)))
                self.end_headers()
                self.wfile.write(outer._body)

            def log_message(self, fmt: str, *args: str | int | float | bool | None) -> None:
                del fmt, args

        self._server = http.server.ThreadingHTTPServer(("127.0.0.1", port), _Handler)
        self.port = int(self._server.server_address[1])
        self._thread = threading.Thread(target=self._server.serve_forever, daemon=True)

    def start(self) -> None:
        self._thread.start()

    def close(self) -> None:
        self._server.shutdown()
        self._server.server_close()
        self._thread.join(timeout=5.0)


def _stop_process(proc: subprocess.Popen[str]) -> str:
    if proc.poll() is None:
        if sys.platform == "win32":
            subprocess.run(
                ["taskkill", "/F", "/T", "/PID", str(proc.pid)],
                stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL,
                check=False,
            )
        else:
            proc.terminate()
        try:
            _, stderr = proc.communicate(timeout=5.0)
            return stderr or ""
        except subprocess.TimeoutExpired:
            proc.kill()
            _, stderr = proc.communicate(timeout=5.0)
            return stderr or ""
    _, stderr = proc.communicate(timeout=5.0)
    return stderr or ""


def _parse_join_node_id(stdout: str) -> str:
    try:
        parsed = json.loads(stdout)
    except json.JSONDecodeError:
        return ""
    if isinstance(parsed, dict):
        node_id = parsed.get("node_id")
        if isinstance(node_id, str):
            return node_id.strip()
    return ""


def run_tsnet_join(
    *,
    daemon: Path,
    code: str,
    hub: str,
    ca_sha256: str,
    state_dir: Path,
    authkey_file: Path | None,
    tunnel_port: int,
    tunnel_body: str,
    timeout_seconds: float,
    grace_seconds: float,
    delete_authkey_after: bool,
) -> TSNetJoinSummary:
    """Run formal inferyardd tsnet join, UTF-8 no-BOM config patch, probe server, and connect."""
    started = time.monotonic()
    auth_key = read_authkey(authkey_file)
    resolved_state = state_dir.expanduser().resolve()
    if resolved_state.exists():
        shutil.rmtree(resolved_state)
    resolved_state.mkdir(parents=True, exist_ok=True)
    env = build_isolated_env(auth_key=auth_key)
    probe: _LocalProbeServer | None = None
    connect_proc: subprocess.Popen[str] | None = None
    try:
        join_cmd = [
            str(daemon),
            "node",
            "join",
            code,
            "--tsnet",
            "--hub",
            hub,
            "--ca-sha256",
            ca_sha256,
            "--state-dir",
            str(resolved_state),
            "--no-autostart",
            "--json",
        ]
        join_res = subprocess.run(
            join_cmd, env=env, capture_output=True, text=True, encoding="utf-8", errors="replace", check=False
        )
        if join_res.returncode != 0:
            detail = redact_secret((join_res.stderr or join_res.stdout or "").strip(), auth_key)
            raise PeerRunError(f"node join failed (exit {join_res.returncode}): {detail}")
        node_id = _parse_join_node_id(join_res.stdout)

        patched_ports: list[int] = []
        if tunnel_port > 0:
            cfg_path = resolved_state / "agent_config.json"
            if not cfg_path.is_file():
                raise PeerRunError(f"agent_config.json missing after join: {cfg_path}")
            patched_ports = patch_allowed_tunnel_ports(cfg_path, tunnel_port)
            probe = _LocalProbeServer(tunnel_port, tunnel_body)
            probe.start()

        connect_cmd = [str(daemon), "node", "connect", "--state-dir", str(resolved_state)]
        connect_proc = subprocess.Popen(
            connect_cmd,
            env=env,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.PIPE,
            text=True,
            encoding="utf-8",
            errors="replace",
        )

        deadline = time.monotonic() + timeout_seconds
        hit_at: float | None = None
        while True:
            rc = connect_proc.poll()
            if rc is not None:
                stderr = redact_secret(_stop_process(connect_proc).strip(), auth_key)
                connect_proc = None
                if hit_at is not None:
                    break
                raise PeerRunError(f"node connect exited early (exit {rc}): {stderr or '<no stderr>'}")
            if probe is not None:
                if hit_at is None and probe.hit_event.is_set():
                    hit_at = time.monotonic()
                if hit_at is not None and (time.monotonic() - hit_at) >= grace_seconds:
                    break
            elif time.monotonic() >= deadline:
                break
            if hit_at is None and time.monotonic() >= deadline:
                stderr = redact_secret(_stop_process(connect_proc).strip(), auth_key)
                connect_proc = None
                raise PeerRunError(
                    f"timed out after {timeout_seconds:.1f}s waiting for tunnel hit on 127.0.0.1:{tunnel_port}"
                    + (f" (connect stderr: {stderr})" if stderr else "")
                )
            time.sleep(0.15)

        return {
            "mode": "tsnet-join",
            "status": "passed",
            "node_id": node_id,
            "state_dir": str(resolved_state),
            "allowed_tunnel_ports": patched_ports,
            "tunnel_port": probe.port if probe is not None else 0,
            "tunnel_hits": probe.hit_count if probe is not None else 0,
            "elapsed_seconds": round(time.monotonic() - started, 3),
        }
    finally:
        if connect_proc is not None:
            _stop_process(connect_proc)
        if probe is not None:
            probe.close()
        if delete_authkey_after and authkey_file is not None:
            authkey_file.expanduser().unlink(missing_ok=True)


def run_lan_join(
    *,
    daemon: Path,
    code: str,
    state_dir: Path,
    hold_seconds: float,
    discover_port: int | None,
) -> LANJoinSummary:
    """Run zero-IP LAN broadcast node join and hold node connect while monitoring liveness."""
    started = time.monotonic()
    resolved_state = state_dir.expanduser().resolve()
    if resolved_state.exists():
        shutil.rmtree(resolved_state)
    resolved_state.mkdir(parents=True, exist_ok=True)
    env = build_isolated_env()
    connect_proc: subprocess.Popen[str] | None = None
    try:
        join_cmd = [
            str(daemon),
            "node",
            "join",
            code,
            "--state-dir",
            str(resolved_state),
            "--no-autostart",
            "--json",
        ]
        if discover_port is not None:
            join_cmd.extend(["--discover-port", str(discover_port)])
        join_res = subprocess.run(
            join_cmd, env=env, capture_output=True, text=True, encoding="utf-8", errors="replace", check=False
        )
        if join_res.returncode != 0:
            detail = (join_res.stderr or join_res.stdout or "").strip()
            raise PeerRunError(f"LAN node join failed (exit {join_res.returncode}): {detail}")
        node_id = _parse_join_node_id(join_res.stdout)

        connect_cmd = [str(daemon), "node", "connect", "--state-dir", str(resolved_state)]
        connect_proc = subprocess.Popen(
            connect_cmd,
            env=env,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.PIPE,
            text=True,
            encoding="utf-8",
            errors="replace",
        )
        deadline = time.monotonic() + hold_seconds
        while time.monotonic() < deadline:
            rc = connect_proc.poll()
            if rc is not None:
                stderr = _stop_process(connect_proc).strip()
                connect_proc = None
                raise PeerRunError(f"LAN node connect exited early (exit {rc}): {stderr or '<no stderr>'}")
            time.sleep(0.15)
        return {
            "mode": "lan-join",
            "status": "passed",
            "node_id": node_id,
            "state_dir": str(resolved_state),
            "hold_seconds": hold_seconds,
            "elapsed_seconds": round(time.monotonic() - started, 3),
        }
    finally:
        if connect_proc is not None:
            _stop_process(connect_proc)


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="cmd", required=True)

    p_ts = sub.add_parser("tsnet-join", help="Join Hub over tsnet, serve local HTTP probe, and hold connect")
    p_ts.add_argument("--daemon", type=Path, required=True, help="Path to formal inferyardd executable")
    p_ts.add_argument("--code", required=True, help="Six-digit pairing code from Hub")
    p_ts.add_argument("--hub", required=True, help="Hub Tailscale address (ip:port)")
    p_ts.add_argument("--ca-sha256", required=True, help="Pinned Hub CA SHA-256 fingerprint")
    p_ts.add_argument("--state-dir", type=Path, required=True, help="Isolated node state directory")
    p_ts.add_argument("--authkey-file", type=Path, default=None, help="File containing Tailscale auth key")
    p_ts.add_argument("--tunnel-port", type=int, default=18899, help="Local loopback HTTP probe port (0=disable)")
    p_ts.add_argument("--tunnel-body", default="tsnet-ci-ok", help="Expected HTTP 200 response body")
    p_ts.add_argument("--timeout", type=float, default=90.0, help="Seconds to wait for tunnel hit")
    p_ts.add_argument("--grace", type=float, default=8.0, help="Seconds to hold connect after first tunnel hit")
    p_ts.add_argument(
        "--delete-authkey-after",
        action="store_true",
        help="Delete --authkey-file after completion (recommended for ephemeral keys)",
    )

    p_lan = sub.add_parser("lan-join", help="Join Hub over zero-IP LAN broadcast and hold connect")
    p_lan.add_argument("--daemon", type=Path, required=True, help="Path to formal inferyardd executable")
    p_lan.add_argument("--code", required=True, help="Six-digit pairing code from Hub")
    p_lan.add_argument("--state-dir", type=Path, required=True, help="Isolated node state directory")
    p_lan.add_argument("--hold", type=float, default=20.0, help="Seconds to hold node connect")
    p_lan.add_argument("--discover-port", type=int, default=None, help="Optional UDP discovery port override")
    return parser


def main(argv: Sequence[str] | None = None) -> int:
    args = build_parser().parse_args(list(argv) if argv is not None else None)
    try:
        if args.cmd == "tsnet-join":
            summary = run_tsnet_join(
                daemon=args.daemon,
                code=args.code,
                hub=args.hub,
                ca_sha256=args.ca_sha256,
                state_dir=args.state_dir,
                authkey_file=args.authkey_file,
                tunnel_port=int(args.tunnel_port),
                tunnel_body=str(args.tunnel_body),
                timeout_seconds=float(args.timeout),
                grace_seconds=float(args.grace),
                delete_authkey_after=bool(args.delete_authkey_after),
            )
        elif args.cmd == "lan-join":
            summary = run_lan_join(
                daemon=args.daemon,
                code=args.code,
                state_dir=args.state_dir,
                hold_seconds=float(args.hold),
                discover_port=args.discover_port,
            )
        else:
            return 2
        print(json.dumps(summary, indent=2, ensure_ascii=False))
        return 0
    except PeerRunError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
