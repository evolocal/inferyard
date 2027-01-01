from __future__ import annotations

import argparse
import hashlib
import json
import os
import shutil
import subprocess
import sys
from collections.abc import Mapping
from dataclasses import asdict
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "studio/scripts"))
import release_common as common
from release_files import ReleaseError
from release_identity import (
    WORKFLOW_ID, WORKFLOW_PATH, CandidateBuild, CandidateRef, PackageEvidence, _require, write_candidate_bundle,
)
from release_r2_smoke import required_binary_assets
from release_source import (
    REPOSITORY, REPOSITORY_ID, JsonData, ReleaseSource, _github, full_sha, git, published_commit, resolve_release_source,
)


def dispatch_source(root: Path, env: Mapping[str, str]) -> ReleaseSource:
    workflow = full_sha(env.get("GITHUB_WORKFLOW_SHA"))
    _require(env, GITHUB_REPOSITORY=REPOSITORY, GITHUB_REPOSITORY_ID=str(REPOSITORY_ID),
             GITHUB_EVENT_NAME="workflow_dispatch", GITHUB_REF="refs/heads/main", GITHUB_REF_PROTECTED="true",
             GITHUB_WORKFLOW_REF=f"{REPOSITORY}/{WORKFLOW_PATH}@refs/heads/main", GITHUB_SHA=workflow)
    if git(root, "rev-parse", "HEAD") != workflow:
        raise ReleaseError("Workflow revision mismatch")
    run_id = int(env["GITHUB_RUN_ID"])
    run = _github(root, f"repos/{REPOSITORY}/actions/runs/{run_id}")
    _require(run, id=run_id, run_attempt=int(env["GITHUB_RUN_ATTEMPT"]), workflow_id=WORKFLOW_ID,
             event="workflow_dispatch", path=WORKFLOW_PATH, head_branch="main", head_sha=workflow)
    if not env.get("VERSION") or not env.get("VERSION_PR"):
        raise ReleaseError("Use --resume with the version PR to obtain pinned workflow inputs")
    source = resolve_release_source(root, env["VERSION"], env["VERSION_PR"], fix_pr=env.get("FIX_PR") or None,
                                    source_commit=full_sha(env.get("SOURCE_COMMIT")))
    git(root, "merge-base", "--is-ancestor", source.source_commit, workflow)
    git(root, "merge-base", "--is-ancestor", workflow, "refs/remotes/origin/main")
    if published_commit(root, source.version):
        raise ReleaseError("Use recovery for the published version")
    return source


def _digest(path: Path) -> str:
    if path.is_symlink() or not path.is_file() or not path.stat().st_size:
        raise ReleaseError(f"Expected a nonempty regular file {path.name}")
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def app_digest(app: Path) -> str:
    if not app.is_dir() or app.is_symlink():
        raise ReleaseError("Missing mounted application")
    records = []
    for path in sorted(app.rglob("*")):
        name = path.relative_to(app).as_posix()
        if path.is_symlink():
            records.append((name, "link", os.readlink(path)))
        elif path.is_file():
            records.append((name, "file", _digest(path)))
    return hashlib.sha256(json.dumps(records, separators=(",", ":")).encode()).hexdigest()


def _embedded(receipt: dict[str, JsonData], field: str, name: str) -> str:
    item = receipt.get(field)
    if not isinstance(item, dict) or item.get("path") != name or not isinstance(item.get("sha256"), str):
        raise ReleaseError(f"Invalid package record for {name}")
    return item["sha256"]


def _verify_standalone(path: Path, source: ReleaseSource) -> None:
    result = subprocess.run(["go", "version", "-m", "-json", str(path)], check=True, text=True, capture_output=True)
    settings = {item["Key"]: item["Value"] for item in json.loads(result.stdout)["Settings"]}
    target = f"{settings['GOOS']}-{settings['GOARCH']}"
    if settings.get("vcs.revision") != source.source_commit or settings.get("vcs.modified") != "false":
        raise ReleaseError(f"Missing clean source provenance for {path.name}")
    if not path.name.removesuffix(".exe").endswith(f"-{target}"):
        raise ReleaseError(f"Wrong target for {path.name}")


def _identity(source: ReleaseSource, env: Mapping[str, str]) -> dict[str, JsonData]:
    return {"source": asdict(source), "workflow_commit": full_sha(env["GITHUB_WORKFLOW_SHA"]),
            "workflow_id": WORKFLOW_ID, "repository_id": int(env["GITHUB_REPOSITORY_ID"]),
            "run_id": int(env["GITHUB_RUN_ID"]), "run_attempt": int(env["GITHUB_RUN_ATTEMPT"])}


def record_package(root: Path, source: ReleaseSource, env: Mapping[str, str]) -> None:
    target = env["TARGET"]
    if target not in common.TARGETS:
        raise ReleaseError("Invalid package target")
    if target == "darwin-arm64":
        _require(env, SIGNING_ENABLED="true", NOTARIZE_RESULT="success", DMG_RESULT="success")
    directory = root / "studio/dist" / f"studio-{target}"
    receipt = json.loads((directory / f"studio-package-{target}.json").read_text(encoding="utf-8"))
    _require(receipt, kind=common.PACKAGE_KIND, version=source.version, source_commit=source.source_commit,
             source_dirty=False, target=target)
    common.validate_build_info(receipt["build_info"], source.source_commit, target)
    archive = common.archive_name(source.version, target)
    original = _embedded(receipt, "archive", archive)
    final = _digest(directory / archive)
    if target != "darwin-arm64" and original != final:
        raise ReleaseError("Package changed after assembly")
    prefix = common.distribution_name(source.version, target) + "/"
    binary = common.executable_name(target)
    if target == "darwin-arm64":
        binary = "InferYard Studio.app/Contents/MacOS/" + binary
    embedded = [_embedded(receipt, key, prefix + name) for key, name in (
        ("binary", binary), ("cli_binary", common.packaged_cli_relpath(target)),
        ("daemon_binary", common.packaged_daemon_relpath(target)),
    )]
    app_sha256 = None
    if target == "darwin-arm64":
        app = Path(env["MOUNT_POINT"]) / "InferYard Studio.app"
        actual = [_digest(app / "Contents/MacOS" / name) for name in ("inferyard-studio", "inferyard", "inferyardd")]
        if actual != embedded:
            raise ReleaseError("Mounted application differs from the signed package receipt")
        app_sha256 = app_digest(app)
    package = PackageEvidence(target, final, *embedded, app_sha256=app_sha256)
    standalone = {}
    for name in required_binary_assets(source.version):
        if not name.startswith("inferyard-studio-") and f"-{target.split('-')[0]}-" in name:
            _verify_standalone(directory / name, source)
            standalone[name] = _digest(directory / name)
    record = {**_identity(source, env), "package": asdict(package), "standalone": standalone}
    (directory / "receipt.json").write_text(json.dumps(record), encoding="utf-8")


def assemble(root: Path, source: ReleaseSource, env: Mapping[str, str]) -> dict[str, JsonData]:
    identity = _identity(source, env)
    destination = root / "release-assets"
    destination.mkdir()
    packages = []
    for target in common.TARGETS:
        platform = target.split("-")[0]
        directory = root / "incoming" / f"studio-dist-{identity['run_attempt']}-{target}"
        names = {name for name in required_binary_assets(source.version) if f"-{platform}-" in name}
        if directory.is_symlink() or {path.name for path in directory.iterdir()} != names | {"receipt.json"}:
            raise ReleaseError(f"Unexpected assets for {target}")
        receipt = json.loads((directory / "receipt.json").read_text(encoding="utf-8"))
        package = PackageEvidence(**receipt.pop("package"))
        standalone = receipt.pop("standalone")
        if receipt != identity or package.target != target:
            raise ReleaseError(f"Stale build receipt for {target}")
        packages.append(package)
        for name in names:
            path = directory / name
            if path.is_symlink() or not path.is_file():
                raise ReleaseError(f"Invalid asset {name}")
            if not name.startswith("inferyard-studio-") and standalone.get(name) != _digest(path):
                raise ReleaseError(f"Standalone digest mismatch for {name}")
            shutil.move(path, destination / name)
    build = CandidateBuild(source, REPOSITORY_ID, WORKFLOW_ID, env["GITHUB_WORKFLOW_SHA"],
                           int(env["GITHUB_RUN_ID"]), int(env["GITHUB_RUN_ATTEMPT"]), tuple(packages))
    digest = write_candidate_bundle(destination, build)
    return {"build": asdict(build), "checksums_sha256": digest}


def uploaded_reference(root: Path, env: Mapping[str, str]) -> CandidateRef:
    data = json.loads((root / "build.json").read_text(encoding="utf-8"))
    digest = env["ARTIFACT_DIGEST"].removeprefix("sha256:")
    ref = CandidateRef.from_dict({**data, "artifact_id": int(env["ARTIFACT_ID"]), "artifact_digest": f"sha256:{digest}"})
    artifact = _github(root, f"repos/{REPOSITORY}/actions/artifacts/{ref.artifact_id}")
    _require(artifact, id=ref.artifact_id, name=f"release-candidate-{ref.build.run_attempt}",
             digest=ref.artifact_digest, expired=False)
    _require(artifact["workflow_run"], id=ref.build.run_id, repository_id=REPOSITORY_ID,
             head_repository_id=REPOSITORY_ID, head_sha=ref.build.workflow_commit)
    return ref


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("stage", choices=("resolve", "receipt", "assemble", "reference"))
    stage = parser.parse_args().stage
    env, root = os.environ, Path.cwd()
    if stage == "resolve":
        source = dispatch_source(root, env)
        with Path(env["GITHUB_OUTPUT"]).open("a", encoding="utf-8") as out:
            print(f"source={json.dumps(asdict(source))}", f"version={source.version}", f"tag={source.tag}",
                  f"source_commit={source.source_commit}", f"source_tree={source.source_tree}", sep="\n", file=out)
    elif stage == "reference":
        ref = uploaded_reference(root, env)
        (root / "candidate-ref.json").write_text(json.dumps(asdict(ref), indent=2) + "\n", encoding="utf-8")
        with Path(env["GITHUB_STEP_SUMMARY"]).open("a", encoding="utf-8") as out:
            print(f"Candidate {ref.build.source.tag} at {ref.build.source.source_commit}\n\n"
                  f"Artifact {ref.artifact_id} ({ref.artifact_digest})", file=out)
    else:
        source = ReleaseSource(**json.loads(env["SOURCE_JSON"]))
        if stage == "receipt":
            record_package(root.parent, source, env)
        else:
            record = assemble(root, source, env)
            (root / "build.json").write_text(json.dumps(record), encoding="utf-8")


if __name__ == "__main__":
    main()
