"""Run the three native acceptance jobs and seal their attempt-specific outputs."""

from __future__ import annotations

import argparse
import json
import os
import shutil
import subprocess
import tempfile
import time
from dataclasses import asdict
from pathlib import Path

from mint_tsnet_key import mint_ephemeral_keys
from release_acceptance import LINKS, HubEvidence, PeerEvidence, measure_hub, measure_peer
from release_acceptance_assets import ROOT, native_target, require
from release_acceptance_platform import measure_platform
from release_artifacts import document, fetch_candidate, positive_id, trusted_checkout
from release_authorization import ACCEPTANCE_PATH, GitHubRepository, Repository, dispatch_title
from release_files import ReleaseError
from release_host_lock import check_host_lock
from release_identity import CHECKSUMS, TARGETS, CandidateRef, _require
from release_receipt import RESULT, VerificationRef, _platform, _records, acceptance_receipt, canonical
from release_source import JsonData


def _wait(path: Path, timeout: int = 900) -> dict[str, JsonData]:
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if path.is_symlink():
            raise ReleaseError("Unexpected rendezvous link")
        if path.is_file():
            try:
                data = json.loads(path.read_text(encoding="utf-8"))
            except json.JSONDecodeError:
                time.sleep(0.2)
                continue
            if not isinstance(data, dict):
                raise ReleaseError("Invalid rendezvous data")
            return data
        time.sleep(0.5)
    raise ReleaseError("Timed out waiting for the other acceptance device")


def _connections(candidate: CandidateRef, work: Path, target: str) -> tuple[list[HubEvidence], list[PeerEvidence]]:
    share = Path(os.environ["INFERYARD_RELEASE_RENDEZVOUS"])
    require(share.is_absolute() and share.is_dir() and not share.is_symlink(), "Missing private runner rendezvous")
    run, attempt = (positive_id(os.environ[k]) for k in ("GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT"))
    prefix = f"{run}-{attempt}-{candidate.artifact_id}"
    hub = target == "darwin-arm64"
    hubs: list[HubEvidence] = []
    peers: list[PeerEvidence] = []
    assets = work / "assets"
    checksums = (assets / CHECKSUMS).read_bytes()
    oauth = {k: os.environ.pop(k) for k in ("INFERYARD_TS_OAUTH_CLIENT_ID", "INFERYARD_TS_OAUTH_CLIENT_SECRET")}
    require(all(v.strip() for v in oauth.values()), "Missing ephemeral key issuer")
    for mode, remote in LINKS:
        if not hub and remote != target:
            continue
        key = f"{prefix}-{mode}-{remote}"
        ready, waiting = share / f"{key}.json", share / f"{key}.waiting"
        port = positive_id(os.environ["LAN_PORT" if mode == "lan" else "TUNNEL_PORT"])
        body = key if mode == "tsnet" else ""
        if hub:
            _wait(waiting)
        else:
            with waiting.open("x", encoding="utf-8") as marker:
                marker.write("{}")
        try:
            details = {} if hub else _wait(ready)
            if mode == "tsnet":
                with tempfile.TemporaryDirectory() as tmp:
                    key_file = Path(tmp) / "ephemeral"
                    mint_ephemeral_keys(out_paths=[key_file], tags=[], env=oauth)
                    os.environ["INFERYARD_TS_AUTHKEY"] = key_file.read_text(encoding="utf-8").strip()
            if hub:
                hubs.append(measure_hub(candidate, mode, remote, ready, port=port, body=body))
            else:
                addrs = details.get("tsnet_addrs")
                peers.append(measure_peer(candidate, assets, checksums, mode=mode, code=details["code"], port=port,
                                          hub=addrs[0] if addrs else "", ca_sha256=details.get("ca_sha256", ""), body=body))
        finally:
            os.environ.pop("INFERYARD_TS_AUTHKEY", None)
            if not hub:
                waiting.unlink(missing_ok=True)
    return hubs, peers


def _check_device(target: str) -> None:
    require(target == native_target(), "Incorrect runner architecture")
    if check_host_lock() is not None:
        raise ReleaseError("Acceptance host is busy or unavailable")
    if target == "darwin-arm64":
        user = subprocess.check_output(["id", "-un"], text=True).strip()
        console = subprocess.check_output(["stat", "-f", "%Su", "/dev/console"], text=True).strip()
        require(user == os.environ["RELEASE_AQUA_USER"] and user != console, "Offscreen Aqua runner required")


def _load(work: Path) -> CandidateRef:
    return CandidateRef.from_dict(json.loads((work / "ref.json").read_bytes()))


def _device(stage: str, work: Path, target: str) -> None:
    _check_device(target)
    candidate = _load(work)
    if stage == "connections":
        hubs, peers = _connections(candidate, work, target)
        result = {"hubs": [asdict(h) for h in hubs], "peers": [asdict(p) for p in peers]}
        (work / "connections.json").write_bytes(canonical(result))
    else:
        assets = work / "assets"
        platform = measure_platform(candidate, assets, (assets / CHECKSUMS).read_bytes(), team=os.environ["APPLE_TEAM_ID"])
        result = json.loads((work / "connections.json").read_bytes())
        result.update(platforms=[asdict(platform)], run_id=positive_id(os.environ["GITHUB_RUN_ID"]),
                      run_attempt=positive_id(os.environ["GITHUB_RUN_ATTEMPT"]), harness_commit=os.environ["GITHUB_SHA"])
        (work / "measurement.json").write_bytes(canonical(result))


def seal(repo: Repository, candidate: CandidateRef, checksums: bytes, needs: dict[str, JsonData]) -> bytes:
    run, attempt, sha = trusted_checkout(repo, ACCEPTANCE_PATH, positive_id(os.environ["ACCEPTANCE_WORKFLOW_ID"]))
    platforms, hubs, peers = [], [], []
    for target in TARGETS:
        job = needs[target]
        _require(job, result="success")
        outputs = job["outputs"]
        ref = VerificationRef(run, attempt, positive_id(outputs["artifact_id"]),
                              "sha256:" + outputs["digest"].removeprefix("sha256:"))
        data = document(repo, ref, sha, f"measure-{attempt}-{target}", "measurement.json")
        _require(data, run_id=run, run_attempt=attempt, harness_commit=sha)
        platform, = (_platform(candidate, item) for item in _records(data, "platforms", candidate))
        require(platform.package.target == target, "Swapped platform results")
        platforms.append(platform)
        local_hubs = [HubEvidence(candidate, **item) for item in _records(data, "hubs", candidate)]
        local_peers = [PeerEvidence(candidate, **item) for item in _records(data, "peers", candidate)]
        require((target == "darwin-arm64" or not local_hubs) and all(p.target == target for p in local_peers),
                "Unexpected network evidence producer")
        hubs.extend(local_hubs)
        peers.extend(local_peers)
    return acceptance_receipt(candidate, checksums, os.environ["APPLE_TEAM_ID"], run_id=run, run_attempt=attempt,
                              harness_commit=sha, platforms=platforms, hubs=hubs, peers=peers)


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("stage", choices=("fetch", "connections", "package", "seal", "reference", "clean"))
    stage = parser.parse_args().stage
    work = Path(os.environ["RUNNER_TEMP"]) / "studio-acceptance"
    repo = GitHubRepository(ROOT)
    if stage == "clean":
        if work.exists():
            shutil.rmtree(work)
    elif stage in ("fetch", "seal"):
        work.mkdir(mode=0o700)
        candidate = fetch_candidate(repo, work)
        (work / "ref.json").write_bytes(canonical(asdict(candidate)))
        if stage == "seal":
            data = seal(repo, candidate, (work / "assets" / CHECKSUMS).read_bytes(), json.loads(os.environ["DEVICE_JOBS"]))
            (work / RESULT).write_bytes(data)
    elif stage == "reference":
        run, attempt, _ = trusted_checkout(repo, ACCEPTANCE_PATH, positive_id(os.environ["ACCEPTANCE_WORKFLOW_ID"]))
        ref = VerificationRef(run, attempt, positive_id(os.environ["ARTIFACT_ID"]),
                              "sha256:" + os.environ["ARTIFACT_DIGEST"].removeprefix("sha256:"))
        with Path(os.environ["GITHUB_STEP_SUMMARY"]).open("a", encoding="utf-8") as out:
            print(f"Acceptance artifact {ref.artifact_id} ({ref.artifact_digest})", file=out)
            print(f"\nPromotion request: `{dispatch_title(_load(work), ref)}`", file=out)
    else:
        _device(stage, work, os.environ["TARGET"])


if __name__ == "__main__":
    main()
