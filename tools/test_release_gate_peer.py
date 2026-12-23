"""Unit tests for tools/release_gate_peer.py."""

from __future__ import annotations

import json
import socket
import stat
import sys
import tempfile
import textwrap
import time
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import release_gate_peer as peer


def _write_fake_daemon(path: Path, body: str) -> Path:
    script = f"#!{sys.executable}\n" + textwrap.dedent(body)
    path.write_text(script, encoding="utf-8")
    path.chmod(path.stat().st_mode | stat.S_IXUSR)
    if sys.platform == "win32":
        cmd = path.with_suffix(".cmd")
        cmd.write_text(f'@echo off\r\n"{sys.executable}" "{path}" %*\r\n', encoding="utf-8")
        return cmd
    return path


def _free_loopback_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as sock:
        sock.bind(("127.0.0.1", 0))
        return int(sock.getsockname()[1])


class ReleaseGatePeerTests(unittest.TestCase):
    def test_patch_allowed_tunnel_ports_strips_bom_and_writes_utf8_no_bom(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            cfg = Path(td) / "agent_config.json"
            bom_payload = b"\xef\xbb\xbf" + json.dumps({"node_id": "n1", "allowed_tunnel_ports": [8080]}).encode("utf-8")
            cfg.write_bytes(bom_payload)
            ports = peer.patch_allowed_tunnel_ports(cfg, 18899)
            self.assertEqual(ports, [8080, 18899])
            raw = cfg.read_bytes()
            self.assertFalse(raw.startswith(b"\xef\xbb\xbf"), "must write UTF-8 without BOM")
            parsed = json.loads(raw.decode("utf-8"))
            self.assertEqual(parsed["allowed_tunnel_ports"], [8080, 18899])
            self.assertEqual(peer.patch_allowed_tunnel_ports(cfg, 18899), [8080, 18899])

    def test_tsnet_join_hits_probe_and_deletes_ephemeral_key(self) -> None:
        probe_port = _free_loopback_port()
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            state_dir = root / "tsnet-node"
            key_file = root / "ephemeral.key"
            secret = "tskey-auth-secret-should-never-leak"
            key_file.write_text(secret + "\n", encoding="utf-8")
            marker = root / "probe-body.txt"
            fake = _write_fake_daemon(
                root / "fake_inferyardd.py",
                f"""
                import json, os, sys, time
                from pathlib import Path
                from urllib import request

                args = sys.argv[1:]
                state = Path(args[args.index("--state-dir") + 1])
                if args[:2] == ["node", "join"]:
                    assert os.environ.get("INFERYARD_TS_AUTHKEY") == {secret!r}
                    assert "--tsnet" in args and "--no-autostart" in args
                    (state / "agent_config.json").write_text(json.dumps({{"node_id": "node-test-1"}}), encoding="utf-8")
                    print(json.dumps({{"node_id": "node-test-1"}}))
                    sys.exit(0)
                if args[:2] == ["node", "connect"]:
                    assert "--no-autostart" not in args
                    raw = (state / "agent_config.json").read_bytes()
                    assert not raw.startswith(b"\\xef\\xbb\\xbf")
                    cfg = json.loads(raw.decode("utf-8"))
                    port = cfg["allowed_tunnel_ports"][0]
                    with request.urlopen(f"http://127.0.0.1:{{port}}/", timeout=5) as resp:
                        Path({str(marker)!r}).write_text(resp.read().decode("utf-8"), encoding="utf-8")
                    time.sleep(10)
                """,
            )
            res = peer.run_tsnet_join(
                daemon=fake,
                code="123456",
                hub="100.64.0.1:48860",
                ca_sha256="a" * 64,
                state_dir=state_dir,
                authkey_file=key_file,
                tunnel_port=probe_port,
                tunnel_body="tsnet-ci-ok",
                timeout_seconds=10.0,
                grace_seconds=0.3,
                delete_authkey_after=True,
            )
            self.assertEqual(res["status"], "passed")
            self.assertEqual(res["node_id"], "node-test-1")
            self.assertEqual(res["tunnel_hits"], 1)
            self.assertEqual(marker.read_text(encoding="utf-8"), "tsnet-ci-ok")
            self.assertFalse(key_file.exists(), "ephemeral key file should be deleted")

    def test_tsnet_join_fast_fails_when_connect_exits_early_and_redacts_key(self) -> None:
        probe_port = _free_loopback_port()
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            key_file = root / "k.key"
            secret = "tskey-auth-redact-me"
            key_file.write_text(secret, encoding="utf-8")
            fake = _write_fake_daemon(
                root / "fake_fail.py",
                f"""
                import json, sys
                from pathlib import Path

                args = sys.argv[1:]
                state = Path(args[args.index("--state-dir") + 1])
                if args[:2] == ["node", "join"]:
                    (state / "agent_config.json").write_text(json.dumps({{"node_id": "n2"}}), encoding="utf-8")
                    print(json.dumps({{"node_id": "n2"}}))
                    sys.exit(0)
                print("boom with secret " + {secret!r}, file=sys.stderr)
                sys.exit(1)
                """,
            )
            started = time.monotonic()
            with self.assertRaises(peer.PeerRunError) as ctx:
                peer.run_tsnet_join(
                    daemon=fake,
                    code="654321",
                    hub="100.64.0.2:48860",
                    ca_sha256="b" * 64,
                    state_dir=root / "state",
                    authkey_file=key_file,
                    tunnel_port=probe_port,
                    tunnel_body="ok",
                    timeout_seconds=30.0,
                    grace_seconds=0.2,
                    delete_authkey_after=False,
                )
            self.assertLess(time.monotonic() - started, 5.0)
            msg = str(ctx.exception)
            self.assertIn("exited early", msg)
            self.assertNotIn(secret, msg)
            self.assertIn("<REDACTED>", msg)

    def test_lan_join_succeeds_and_checks_early_exit(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            fake = _write_fake_daemon(
                root / "fake_lan.py",
                """
                import json, sys, time

                args = sys.argv[1:]
                if args[:2] == ["node", "join"]:
                    assert "--hub" not in args and "--tsnet" not in args
                    print(json.dumps({"node_id": "lan-node-1"}))
                    sys.exit(0)
                if args[:2] == ["node", "connect"]:
                    time.sleep(10)
                """,
            )
            res = peer.run_lan_join(
                daemon=fake,
                code="745-794",
                state_dir=root / "lan-state",
                hold_seconds=0.4,
                discover_port=None,
            )
            self.assertEqual(res["status"], "passed")
            self.assertEqual(res["node_id"], "lan-node-1")


if __name__ == "__main__":
    unittest.main()
