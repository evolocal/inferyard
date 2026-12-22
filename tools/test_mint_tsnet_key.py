"""Unit tests for tools/mint_tsnet_key.py."""

from __future__ import annotations

import base64
import json
import os
import stat
import subprocess
import sys
import tempfile
import unittest
from collections.abc import Mapping, Sequence
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import mint_tsnet_key as mk


class MintTSNetKeyTests(unittest.TestCase):
    def test_store_and_load_keychain_uses_stdin_never_argv(self) -> None:
        recorded: list[tuple[list[str], str | None]] = []
        stored_value = ""

        def fake_runner(args: Sequence[str], *, input_text: str | None = None) -> subprocess.CompletedProcess[str]:
            nonlocal stored_value
            argv = list(args)
            recorded.append((argv, input_text))
            if argv == ["/usr/bin/security", "-i"]:
                assert input_text is not None
                stored_value = input_text.strip().split(" -w ", 1)[1]
                return subprocess.CompletedProcess(argv, 0, "", "")
            if argv[:2] == ["security", "find-generic-password"]:
                return subprocess.CompletedProcess(argv, 0, stored_value + "\n", "")
            return subprocess.CompletedProcess(argv, 1, "", "unexpected")

        secret = "tskey-client-secret-value-123"
        mk.store_oauth_keychain(
            client_id="cid-abc123", client_secret=secret, tailnet="-", platform_name="darwin", runner=fake_runner
        )
        self.assertEqual(recorded[0][0], ["/usr/bin/security", "-i"])
        self.assertNotIn(secret, " ".join(recorded[0][0]))
        self.assertTrue(stored_value.startswith("b64:"))
        decoded = json.loads(base64.b64decode(stored_value[4:]).decode("utf-8"))
        self.assertEqual(decoded["client_id"], "cid-abc123")

        loaded = mk.load_oauth_credentials(env={}, platform_name="darwin", runner=fake_runner)
        self.assertIsNotNone(loaded)
        assert loaded is not None
        self.assertEqual((loaded.client_id, loaded.client_secret, loaded.tailnet, loaded.source), ("cid-abc123", secret, "-", "keychain"))

    def test_file_permissions_enforced_and_mint_writes_distinct_0600_ephemeral_keys(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            oauth_path = root / "ts-oauth.json"
            mk.store_oauth_file(path=oauth_path, client_id="cid-file", client_secret="sec-file", tailnet="example.com")
            if os.name == "posix":
                self.assertEqual(stat.S_IMODE(oauth_path.stat().st_mode), 0o600)
                oauth_path.chmod(0o644)
                with self.assertRaisesRegex(mk.MintError, "overly permissive"):
                    mk.load_oauth_credentials(env={}, oauth_file=oauth_path, platform_name="linux")
                oauth_path.chmod(0o600)

            calls: list[tuple[str, bytes, dict[str, str]]] = []
            counter = 0

            def fake_post(
                url: str, *, data: bytes, headers: Mapping[str, str], timeout: float
            ) -> tuple[int, bytes]:
                nonlocal counter
                del timeout
                calls.append((url, data, dict(headers)))
                if url.endswith("/api/v2/oauth/token"):
                    return 200, json.dumps({"access_token": "tok-ephemeral-access"}).encode("utf-8")
                counter += 1
                return (
                    200,
                    json.dumps(
                        {
                            "id": f"kMint{counter}",
                            "key": f"tskey-auth-kMint{counter}-secret{counter}",
                            "expires": "2026-12-22T08:00:00Z",
                        }
                    ).encode("utf-8"),
                )

            hub_key, peer_key = root / "out/hub.key", root / "out/peer.key"
            summary = mk.mint_ephemeral_keys(
                out_paths=[hub_key, peer_key],
                tags=["tag:inferyard-ci"],
                expiry_seconds=300,
                oauth_file=oauth_path,
                env={},
                platform_name="linux",
                http_post=fake_post,
            )
            self.assertEqual(summary["tailnet"], "example.com")
            keys_meta = summary["keys"]
            assert isinstance(keys_meta, list) and len(keys_meta) == 2
            self.assertEqual(hub_key.read_text(encoding="utf-8"), "tskey-auth-kMint1-secret1\n")
            self.assertEqual(peer_key.read_text(encoding="utf-8"), "tskey-auth-kMint2-secret2\n")
            if os.name == "posix":
                self.assertEqual(stat.S_IMODE(hub_key.stat().st_mode), 0o600)
                self.assertEqual(stat.S_IMODE(peer_key.stat().st_mode), 0o600)

            # Verify minted key payload requests single-use, ephemeral, preauthorized, tagged key.
            mint_req = json.loads(calls[1][1].decode("utf-8"))
            create_caps = mint_req["capabilities"]["devices"]["create"]
            self.assertEqual(
                create_caps,
                {"reusable": False, "ephemeral": True, "preauthorized": True, "tags": ["tag:inferyard-ci"]},
            )
            self.assertEqual(mint_req["expirySeconds"], 300)
            # Ensure summary output never leaks the raw minted key or OAuth secret.
            dumped = json.dumps(summary)
            self.assertNotIn("tskey-auth-", dumped)
            self.assertNotIn("sec-file", dumped)

    def test_static_fallback_and_validation_guards(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            static = mk.write_private_file(root / "static.key", "tskey-auth-static-1\n")
            out = root / "copied.key"
            summary = mk.mint_ephemeral_keys(
                out_paths=[out],
                tags=["tag:inferyard-ci"],
                oauth_file=root / "missing.json",
                fallback_static_file=static,
                env={},
                platform_name="linux",
            )
            self.assertEqual(summary["source"], "static-fallback")
            self.assertEqual(out.read_text(encoding="utf-8"), "tskey-auth-static-1\n")

            with self.assertRaisesRegex(mk.MintError, "start with 'tag:'"):
                mk.mint_ephemeral_keys(out_paths=[out], tags=["inferyard-ci"], env={}, platform_name="linux")
            with self.assertRaisesRegex(mk.MintError, "60..3600"):
                mk.mint_ephemeral_keys(
                    out_paths=[out], tags=["tag:inferyard-ci"], expiry_seconds=10, env={}, platform_name="linux"
                )


if __name__ == "__main__":
    unittest.main()
