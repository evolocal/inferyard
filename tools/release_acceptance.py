"""Collect observations and check coverage within a trusted run. No release authorization."""

from __future__ import annotations

import json
import os
import re
import subprocess
import tempfile
from collections.abc import Sequence
from dataclasses import dataclass
from pathlib import Path
from typing import TYPE_CHECKING

import release_gate_peer as peer
from release_hub import hub_environment, inspect_hub, prepare_hub
from release_acceptance_assets import (
    ROOT, candidate_sums, common, digest, native_target, require, sealed_package, standalone_names,
)
from release_acceptance_platform import PlatformEvidence, SMOKES, XCTEST, cli_plan, host_snapshot, positive

if TYPE_CHECKING:
    from release_identity import CandidateRef

LINKS = (("lan", "windows-amd64"), ("tsnet", "windows-amd64"), ("tsnet", "linux-amd64"))
HUB_TESTS = {
    "lan": ("TestRemoteNodeHostInterfacesAndHyperVFilter", "TestRemoteNodeLANRealBroadcast"),
    "tsnet": ("TestRemoteNodeTSNetReal",),
}


@dataclass(frozen=True)
class PeerEvidence:
    candidate: CandidateRef
    mode: str
    target: str
    node_id: str
    daemon: str
    tunnel_port: int
    tunnel_hits: int
    body: str


@dataclass(frozen=True)
class HubEvidence:
    candidate: CandidateRef
    mode: str
    target: str
    node_id: str
    snapshot_bytes: int
    tunnel_port: int
    body: str
    hub_commit: str
    hub_tree: str


def _node_id(value: common.JsonData) -> str:
    if not isinstance(value, str) or not value.strip():
        raise ValueError("missing paired node")
    return value


def measure_peer(candidate: CandidateRef, assets: Path, checksums: bytes, *, mode: str, code: str,
                 port: int, hub: str = "", ca_sha256: str = "", body: str = "") -> PeerEvidence:
    sums = candidate_sums(candidate, checksums)
    target = native_target()
    require((mode, target) in LINKS and positive(port) and port <= 65535, "invalid peer route")
    name = standalone_names(candidate.build.source.version, target)[1]
    daemon = assets.resolve() / name
    sha = digest(daemon, sums[name])
    before = host_snapshot()
    with tempfile.TemporaryDirectory(prefix="acceptance-peer-") as tmp:
        state = Path(tmp) / "state"
        if mode == "lan":
            lan = peer.run_lan_join(daemon=daemon, code=code, state_dir=state, hold_seconds=20, discover_port=port)
            require(lan["status"] == "passed" and lan["mode"] == "lan-join" and lan["elapsed_seconds"] >= 20,
                    "incomplete LAN join")
            result = PeerEvidence(candidate, mode, target, _node_id(lan["node_id"]), sha, 0, 0, "")
        else:
            require(bool(body.strip() and hub and ca_sha256), "missing tunnel parameters")
            ts = peer.run_tsnet_join(daemon=daemon, code=code, state_dir=state, hub=hub, ca_sha256=ca_sha256,
                                     tunnel_port=port, tunnel_body=body, authkey_file=None, delete_authkey_after=False,
                                     timeout_seconds=90, grace_seconds=8)
            require(ts["status"] == "passed" and ts["mode"] == "tsnet-join" and ts["tunnel_port"] == port
                    and port in ts["allowed_tunnel_ports"] and positive(ts["tunnel_hits"]), "missing peer tunnel hit")
            result = PeerEvidence(candidate, mode, target, _node_id(ts["node_id"]), sha, port, ts["tunnel_hits"], body)
    digest(daemon, sha)
    require(before == host_snapshot(), "peer host state changed")
    return result


def _hub_report(candidate: CandidateRef, mode: str, target: str, events: str, path: Path, port: int, body: str,
                identity: tuple[str, str]) -> HubEvidence:
    passed: list[str] = []
    for line in events.splitlines():
        event = json.loads(line)
        if event.get("Test") in HUB_TESTS[mode] and event.get("Action") in ("pass", "skip", "fail"):
            require(event["Action"] == "pass", "Hub test did not pass")
            passed.append(event["Test"])
    require(sorted(passed) == sorted(HUB_TESTS[mode]), "missing Hub test execution")
    doc = json.loads(path.read_text(encoding="utf-8"))
    hint, route = ("LAN", "lan") if mode == "lan" else ("Tailscale", "tailscale")
    require(doc.get("platform") == target.replace("-", "/") and doc.get("source_hint") == hint
            and doc.get("route_kind") == route, "Hub route mismatch")
    require(doc.get("device_rpc_ok") is True and positive(doc.get("snapshot_bytes")), "missing Hub RPC")
    if mode == "tsnet":
        require(doc.get("tunnel_checked") is True and doc.get("tunnel_status") == 200
                and positive(doc.get("tunnel_port")) and doc["tunnel_port"] == port
                and bool(body.strip()) and doc.get("tunnel_body") == body, "missing Hub tunnel response")
    return HubEvidence(candidate, mode, target, _node_id(doc.get("node_id")), doc["snapshot_bytes"],
                       port if mode == "tsnet" else 0, body if mode == "tsnet" else "", *identity)


def measure_hub(candidate: CandidateRef, mode: str, target: str, ready: Path, *, port: int, body: str = "") -> HubEvidence:
    require(native_target() == "darwin-arm64" and (mode, target) in LINKS, "invalid Hub route")
    require(positive(port) and port <= 65535 and not ready.exists() and not ready.is_symlink(), "invalid Hub setup")
    prefix = f"INFERYARD_{mode.upper()}_"
    with tempfile.TemporaryDirectory(prefix="acceptance-hub-") as tmp:
        path = Path(tmp) / "evidence.json"
        product = Path(tmp) / "product"
        source = candidate.build.source
        clean = hub_environment()
        harness = prepare_hub(ROOT, product, source, clean)
        identity = inspect_hub(product, source, harness, clean)
        env = {**clean, prefix + "E2E": "1", prefix + "SKIP_AGENT": "0", prefix + "READY_FILE": str(ready.absolute()),
               prefix + "EVIDENCE_FILE": str(path), "INFERYARD_LAN_ALLOW_LOOPBACK": "0"}
        if mode == "tsnet":
            require(bool(body.strip()), "missing tunnel challenge")
            env.update(INFERYARD_TSNET_TUNNEL_EXPECT=body, INFERYARD_TSNET_TUNNEL_PORT=str(port),
                       INFERYARD_TS_AUTHKEY=os.environ.get("INFERYARD_TS_AUTHKEY", ""))
        else:
            env["INFERYARD_LAN_HUB_PORT"] = str(port)
        tests = "|".join(HUB_TESTS[mode])
        try:
            proc = subprocess.run(["go", "test", "-mod=readonly", "-json", "-timeout", "10m", "-count=1", "-run", f"^({tests})$", "./tests/e2e/"],
                                  cwd=product / "studio", env=env, text=True, capture_output=True, check=True)
            require(inspect_hub(product, source, harness, clean) == identity, "Hub source changed during execution")
            return _hub_report(candidate, mode, target, proc.stdout, path, port, body, identity)
        finally:
            ready.unlink(missing_ok=True)


def check_coverage(candidate: CandidateRef, checksums: bytes,
                   team: str, platforms: Sequence[PlatformEvidence], hubs: Sequence[HubEvidence],
                   peers: Sequence[PeerEvidence]) -> None:
    """Check measured content only. Authenticate the producer and candidate before calling."""
    sums = candidate_sums(candidate, checksums)
    for group, kind in ((platforms, PlatformEvidence), (hubs, HubEvidence), (peers, PeerEvidence)):
        require(all(type(item) is kind and item.candidate == candidate for item in group), "wrong candidate or evidence type")
    require(sorted(p.package.target for p in platforms) == sorted(common.TARGETS), "incomplete platform coverage")
    for result in platforms:
        target = result.package.target
        require(result.package == sealed_package(candidate, target, sums, team), "package mismatch")
        require(result.commands == tuple((name, rc) for name, (_, rc, _) in cli_plan().items())
                and all(type(rc) is int for _, rc in result.commands), "incomplete CLI checks")
        suites = (SMOKES[target][0],) if target in SMOKES else (*XCTEST, "engines-r2-smoke")
        require(tuple(name for name, _ in result.reports) == suites
                and all(re.fullmatch("[0-9a-f]{64}", sha) for _, sha in result.reports), "incomplete UI reports")
    for endpoints in (hubs, peers):
        require(sorted((e.mode, e.target) for e in endpoints) == sorted(LINKS), "incomplete network coverage")
    by_route = {(p.mode, p.target): p for p in peers}
    for hub in hubs:
        source = candidate.build.source
        require((hub.hub_commit, hub.hub_tree) == (source.source_commit, source.source_tree), "Hub product source mismatch")
        remote = by_route[hub.mode, hub.target]
        require(_node_id(hub.node_id) == remote.node_id and positive(hub.snapshot_bytes), "unmatched pairing or RPC")
        require(remote.daemon == sums[standalone_names(candidate.build.source.version, hub.target)[1]], "wrong peer daemon")
        if hub.mode == "tsnet":
            require(positive(remote.tunnel_hits) and positive(remote.tunnel_port) and remote.tunnel_port == hub.tunnel_port
                    and bool(hub.body.strip()) and hub.body == remote.body, "unmatched tunnel probe")
