"""Run the Hub harness against two offline revisions of a minimal product module."""

from __future__ import annotations

import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import release_acceptance as acceptance
from release_files import ReleaseError
from release_hub import HARNESS, PACKAGE, hub_environment, inspect_hub, prepare_hub
from release_source import ReleaseSource


class HubSourceTests(unittest.TestCase):
    def setUp(self) -> None:
        self.work = Path(self.enterContext(tempfile.TemporaryDirectory())).resolve()
        self.repo = self.work / "control"
        self.repo.mkdir()
        self.enterContext(patch.dict(os.environ, GOPROXY="off", GOWORK="off", GOFLAGS="", GIT_CONFIG_GLOBAL=os.devnull))
        self.git("init", "-q", "-b", "main")
        (self.repo / "go.mod").write_text("module inferyard\n\ngo 1.22\n", encoding="utf-8")
        package, tests = self.repo / PACKAGE, self.repo / HARNESS
        package.mkdir(parents=True)
        tests.mkdir(parents=True)
        self.hub = package / "discovery.go"
        self.hub.write_text("package remote\nconst Revision = 1\n", encoding="utf-8")
        (tests / "old_test.go").write_text('package e2e\nimport _ "inferyard/studio/internal/remote"\nfunc init(){panic("obsolete harness")}\n', encoding="utf-8")
        commit = self.commit("version 1.0.0")
        self.source = ReleaseSource("1.0.0", 10, commit, commit, self.git("rev-parse", "HEAD^{tree}"))
        self.hub.write_text("package remote\nconst Revision = 2\n", encoding="utf-8")
        (tests / "old_test.go").unlink()
        (tests / "hub_test.go").write_text('''package e2e
import (
    "inferyard/studio/internal/remote"
    "os"
    "testing"
)
func TestRemoteNodeHostInterfacesAndHyperVFilter(t *testing.T) {}
func TestRemoteNodeLANRealBroadcast(t *testing.T) { check(t, "LAN") }
func TestRemoteNodeTSNetReal(t *testing.T) { check(t, "TSNET") }
func check(t *testing.T, mode string) {
    if remote.Revision != 1 { t.Fatal("wrong Hub") }
    if err := os.WriteFile(os.Getenv("INFERYARD_"+mode+"_EVIDENCE_FILE"), []byte(os.Getenv("FIXTURE_RESULT")), 0600); err != nil { t.Fatal(err) }
}
''', encoding="utf-8")
        self.control = self.commit("new discovery implementation, same version")
        self.enterContext(patch.dict(os.environ, GITHUB_SHA=self.control, GOWORK="/invalid/workspace", GOFLAGS="-overlay=untrusted"))

    def git(self, *args: str) -> str:
        return subprocess.check_output(["git", "-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid", *args],
                                       cwd=self.repo, text=True).strip()

    def commit(self, message: str) -> str:
        self.git("add", ".")
        self.git("commit", "-qm", message)
        return self.git("rev-parse", "HEAD")

    def test_all_routes_link_the_product_but_run_the_new_harness(self) -> None:
        import json

        candidate = SimpleNamespace(build=SimpleNamespace(source=self.source))
        self.assertNotEqual(self.control, self.source.source_commit)
        for mode, target in acceptance.LINKS:
            ts = mode == "tsnet"
            doc = {"node_id": "fixture", "platform": target.replace("-", "/"), "source_hint": "Tailscale" if ts else "LAN",
                   "route_kind": "tailscale" if ts else "lan", "device_rpc_ok": True, "snapshot_bytes": 8,
                   "tunnel_checked": ts, "tunnel_status": 200, "tunnel_body": "test", "tunnel_port": 10101}
            with (self.subTest(mode=mode, target=target), patch.object(acceptance, "ROOT", self.repo),
                  patch.object(acceptance, "native_target", return_value="darwin-arm64"),
                  patch.dict(os.environ, FIXTURE_RESULT=json.dumps(doc), INFERYARD_TS_AUTHKEY="fixture")):
                result = acceptance.measure_hub(candidate, mode, target, self.work / "ready", port=10101, body="test")
                self.assertEqual((result.hub_commit, result.hub_tree), (self.source.source_commit, self.source.source_tree))
        self.assertEqual(self.git("status", "--porcelain"), "")

    def test_control_tree_or_modified_product_cannot_supply_hub(self) -> None:
        env = hub_environment()
        with self.assertRaisesRegex(ReleaseError, "Hub revision"):
            inspect_hub(self.repo, self.source, self.control, env)
        product = self.work / "product"
        prepare_hub(self.repo, product, self.source, env)
        (product / PACKAGE / self.hub.name).write_bytes(self.hub.read_bytes())
        with self.assertRaisesRegex(ReleaseError, "Hub source"):
            inspect_hub(product, self.source, self.control, env)
