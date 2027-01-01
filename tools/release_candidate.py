#!/usr/bin/env python3
"""Pre-release 3-platform candidate build, CI fetch, verify, and LAN relay helper."""

from __future__ import annotations

import argparse, hashlib, json, os, re, shutil, subprocess, sys, tempfile
from collections.abc import Callable, Sequence
from datetime import datetime, timezone
from pathlib import Path
from typing import NotRequired, Protocol, TypedDict

sys.path.insert(0, str(Path(__file__).resolve().parent))
from release_candidate_server import ServeInfo, detect_lan_ipv4, serve_verified_dir

ROOT = Path(__file__).resolve().parents[1]
VALID_TARGETS = ("darwin-arm64", "windows-amd64", "linux-amd64")
SMOKE_SCRIPT_RELPATHS = (
    "studio/tests/ui/smoke_windows_uia.py",
    "studio/tests/ui/smoke_linux_atspi.py",
    "studio/tests/ui/smoke_linux_x11.py",
    "studio/tests/ui/smoke_common.py",
    "studio/tests/ui/ui_runner_common.py",
    "tools/release_gate_peer.py",
)
_SEMVER_RE = re.compile(r"^\d+\.\d+\.\d+$")
_COMMIT_RE = re.compile(r"^[0-9a-f]{7,40}$")
_SHA256_RE = re.compile(r"^[0-9a-f]{64}$")


class AssetEntry(TypedDict):
    name: str
    relpath: str
    size: int
    sha256: str


class CandidateManifest(TypedDict):
    schema_version: int
    kind: str
    mode: str
    version: str
    tag: str
    source_commit: str
    dirty: bool
    built_at: str
    targets: list[str]
    assets: list[AssetEntry]


class VerifySummary(TypedDict):
    dir: str
    mode: str
    version: str
    source_commit: str
    verified_count: int
    missing_count: int
    partial: bool
    staged_scripts: NotRequired[list[str]]


class CommandRunner(Protocol):
    def __call__(
        self, args: Sequence[str], *, cwd: Path, env: dict[str, str] | None = None, capture: bool = False
    ) -> subprocess.CompletedProcess[str]: ...


class CandidateError(RuntimeError):
    """Raised when candidate build, fetch, verification, or serving fails."""


def _default_runner(
    args: Sequence[str], *, cwd: Path, env: dict[str, str] | None = None, capture: bool = False
) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        list(args), cwd=cwd, env=env, check=False, text=True, encoding="utf-8", errors="replace", capture_output=capture
    )


def _run_checked(
    args: Sequence[str], *, cwd: Path, env: dict[str, str] | None = None,
    capture: bool = True, runner: CommandRunner = _default_runner,
) -> subprocess.CompletedProcess[str]:
    proc = runner(args, cwd=cwd, env=env, capture=capture)
    if proc.returncode != 0:
        detail = (proc.stderr or proc.stdout or "").strip() if capture else ""
        raise CandidateError(f"command failed (exit {proc.returncode}): {' '.join(args)}{f': {detail}' if detail else ''}")
    return proc


def parse_targets(raw: str) -> tuple[str, ...]:
    items = [part.strip() for part in raw.split(",") if part.strip()]
    if not items:
        raise CandidateError("at least one target is required")
    deduped = tuple(dict.fromkeys(items))
    invalid = [t for t in deduped if t not in VALID_TARGETS]
    if invalid:
        raise CandidateError(
            f"unsupported target(s): {', '.join(invalid)} (valid: {', '.join(VALID_TARGETS)})"
        )
    return deduped


def sha256_file(path: Path) -> str:
    digest = hashlib.sha256()
    with path.open("rb") as fh:
        while chunk := fh.read(1024 * 1024):
            digest.update(chunk)
    return digest.hexdigest()


def parse_sha256sums(text: str) -> dict[str, str]:
    entries: dict[str, str] = {}
    for line_no, raw_line in enumerate(text.splitlines(), start=1):
        line = raw_line.strip()
        if not line:
            continue
        if "  " not in line:
            raise CandidateError(f"malformed SHA256SUMS line {line_no}: {line!r}")
        digest, relpath = line.split("  ", 1)
        digest_l = digest.strip().lower()
        rel = relpath.strip().replace("\\", "/")
        if not _SHA256_RE.fullmatch(digest_l):
            raise CandidateError(f"invalid SHA256 digest on line {line_no}: {digest!r}")
        if not rel or rel.startswith("/") or ".." in Path(rel).parts:
            raise CandidateError(f"unsafe relative path in SHA256SUMS line {line_no}: {rel!r}")
        if rel in entries:
            raise CandidateError(f"duplicate SHA256SUMS entry: {rel}")
        entries[rel] = digest_l
    if not entries:
        raise CandidateError("SHA256SUMS contains no entries")
    return entries


def _read_studio_version(root: Path, override: str | None) -> str:
    raw = override if override is not None else (root / "studio/VERSION").read_text(encoding="utf-8")
    version = raw.strip()
    if not _SEMVER_RE.fullmatch(version):
        raise CandidateError(f"invalid version (expected X.Y.Z): {version!r}")
    return version


def _read_git_state(root: Path, *, allow_dirty: bool, runner: CommandRunner) -> tuple[str, bool]:
    commit = _run_checked(
        ["git", "rev-parse", "HEAD"], cwd=root, capture=True, runner=runner
    ).stdout.strip().lower()
    if not re.fullmatch(r"[0-9a-f]{40}", commit):
        raise CandidateError(f"unexpected git HEAD commit SHA: {commit!r}")
    dirty = bool(
        _run_checked(
            ["git", "status", "--porcelain"], cwd=root, capture=True, runner=runner
        ).stdout.strip()
    )
    if dirty and not allow_dirty:
        raise CandidateError(
            "working tree has uncommitted changes; commit or pass --allow-dirty explicitly"
        )
    return commit, dirty


def stage_smoke_scripts(root: Path, out_dir: Path) -> list[str]:
    scripts_dir = out_dir / "scripts"
    scripts_dir.mkdir(parents=True, exist_ok=True)
    staged: list[str] = []
    for rel in SMOKE_SCRIPT_RELPATHS:
        src = root / rel
        if not src.is_file():
            raise CandidateError(f"missing smoke script source: {src}")
        dst = scripts_dir / src.name
        shutil.copy2(src, dst)
        staged.append(f"scripts/{src.name}")
    return sorted(staged)


def _write_sha256sums_file(base_dir: Path, relpaths: Sequence[str]) -> dict[str, str]:
    checksums: dict[str, str] = {}
    lines: list[str] = []
    for rel in sorted(relpaths):
        digest = sha256_file(base_dir / rel)
        checksums[rel] = digest
        lines.append(f"{digest}  {rel}\n")
    (base_dir / "SHA256SUMS").write_text("".join(lines), encoding="utf-8")
    return checksums


def build_candidate(
    root: Path, out_dir: Path, *, targets: Sequence[str], allow_dirty: bool = False,
    version_override: str | None = None, include_scripts: bool = True, runner: CommandRunner = _default_runner,
) -> CandidateManifest:
    version = _read_studio_version(root, version_override)
    commit, dirty = _read_git_state(root, allow_dirty=allow_dirty, runner=runner)
    resolved_out = out_dir.expanduser().resolve()
    resolved_out.mkdir(parents=True, exist_ok=True)
    build_time = datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    studio_ldflags = (
        f"-X inferyard/studio/internal/core.BuildTime={build_time} "
        f"-X inferyard/studio/internal/core.GitCommit={commit} "
        f"-X inferyard/internal/embedded.VersionOverride={version}"
    )
    cli_ldflags = f"-X main.version={version} -X inferyard/internal/embedded.VersionOverride={version}"

    relpaths: list[str] = []
    for target in targets:
        goos, goarch = target.split("-", 1)
        ext = ".exe" if goos == "windows" else ""
        target_dir = resolved_out / target
        target_dir.mkdir(parents=True, exist_ok=True)
        env = {**os.environ, "CGO_ENABLED": "0", "GOOS": goos, "GOARCH": goarch}
        builds = (
            (root / "studio", target_dir / f"inferyard-studio{ext}", ["go", "build", "-tags", "release,mygo_noinspector", "-ldflags", studio_ldflags, "-o"], "."),
            (root, target_dir / f"inferyard{ext}", ["go", "build", "-ldflags", cli_ldflags, "-o"], "./cmd/inferyard"),
            (root / "studio", target_dir / f"inferyardd{ext}", ["go", "build", "-ldflags", cli_ldflags, "-o"], "./cmd/inferyardd"),
        )
        for cwd, out_bin, prefix, pkg in builds:
            _run_checked([*prefix, str(out_bin), pkg], cwd=cwd, env=env, capture=True, runner=runner)
            if not out_bin.is_file():
                raise CandidateError(f"expected compiled binary missing: {out_bin}")
            relpaths.append(f"{target}/{out_bin.name}")

    if include_scripts:
        relpaths.extend(stage_smoke_scripts(root, resolved_out))

    checksums = _write_sha256sums_file(resolved_out, relpaths)
    assets: list[AssetEntry] = [
        {"name": Path(rel).name, "relpath": rel, "size": (resolved_out / rel).stat().st_size, "sha256": checksums[rel]}
        for rel in sorted(relpaths)
    ]
    manifest: CandidateManifest = {
        "schema_version": 1, "kind": "inferyard-release-candidate", "mode": "local-cross-build",
        "version": version, "tag": f"v{version}", "source_commit": commit, "dirty": dirty,
        "built_at": build_time, "targets": list(targets), "assets": assets,
    }
    (resolved_out / "candidate-manifest.json").write_text(json.dumps(manifest, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
    return manifest


def _load_manifest_metadata(manifest_path: Path) -> tuple[str, str, str]:
    try:
        doc = json.loads(manifest_path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        raise CandidateError(f"failed to read {manifest_path}: {exc}") from exc
    if not isinstance(doc, dict):
        raise CandidateError(f"{manifest_path} is not a JSON object")
    raw_commit = doc.get("source_commit")
    raw_version = doc.get("version")
    raw_mode = doc.get("mode")
    source_commit = raw_commit.strip().lower() if isinstance(raw_commit, str) else ""
    version = raw_version.strip() if isinstance(raw_version, str) else ""
    mode = raw_mode.strip() if isinstance(raw_mode, str) else ""
    return source_commit, version, mode


def verify_candidate_dir(
    candidate_dir: Path, *, expect_commit: str | None = None, partial: bool = False
) -> VerifySummary:
    root = candidate_dir.expanduser().resolve()
    sha_path = root / "SHA256SUMS"
    if not sha_path.is_file():
        raise CandidateError(f"missing SHA256SUMS in {root}")
    expected = parse_sha256sums(sha_path.read_text(encoding="utf-8"))
    verified: list[str] = []
    missing: list[str] = []
    mismatches: list[str] = []
    for rel, want_sha in expected.items():
        path = (root / rel).resolve()
        try:
            path.relative_to(root)
        except ValueError as exc:
            raise CandidateError(f"path escapes candidate root: {rel}") from exc
        if not path.is_file():
            missing.append(rel)
            continue
        got_sha = sha256_file(path)
        if got_sha != want_sha:
            mismatches.append(f"{rel}: expected {want_sha}, got {got_sha}")
        else:
            verified.append(rel)
    if mismatches:
        raise CandidateError("SHA256 mismatch: " + "; ".join(mismatches))
    if not partial and missing:
        raise CandidateError("missing files listed in SHA256SUMS: " + ", ".join(missing))
    if partial and not verified:
        raise CandidateError("no files from SHA256SUMS were present to verify")

    manifest_path = root / "candidate-manifest.json"
    source_commit = ""
    version = ""
    mode = ""
    if manifest_path.is_file():
        source_commit, version, mode = _load_manifest_metadata(manifest_path)
    elif expect_commit:
        raise CandidateError(f"missing candidate-manifest.json required to verify commit {expect_commit}")

    if expect_commit:
        needle = expect_commit.strip().lower()
        if not _COMMIT_RE.fullmatch(needle):
            raise CandidateError(f"invalid --expect-commit SHA: {expect_commit!r}")
        if not source_commit or not source_commit.startswith(needle):
            raise CandidateError(
                f"source_commit mismatch: expected prefix {needle}, got {source_commit or '<empty>'}"
            )

    return {
        "dir": str(root),
        "mode": mode,
        "version": version,
        "source_commit": source_commit,
        "verified_count": len(verified),
        "missing_count": len(missing),
        "partial": partial,
    }


def _flatten_downloaded_artifacts(stage_dir: Path, out_dir: Path) -> list[Path]:
    copied: list[Path] = []
    for path in sorted(stage_dir.rglob("*")):
        if not path.is_file():
            continue
        dest = out_dir / path.name
        shutil.copy2(path, dest)
        copied.append(dest)
    return copied


def _infer_asset_version(out_dir: Path) -> str:
    for path in sorted(out_dir.iterdir()):
        if not path.is_file():
            continue
        m = re.search(r"-v(\d+\.\d+\.\d+)-", path.name)
        if m is not None:
            return m.group(1)
    return ""


def fetch_ci_candidate(
    root: Path, out_dir: Path, *, repo: str, run_id: str | None = None, tag: str | None = None,
    expect_commit: str | None = None, include_scripts: bool = True, runner: CommandRunner = _default_runner,
) -> VerifySummary:
    if bool(run_id) == bool(tag):
        raise CandidateError("specify exactly one of --run-id or --tag")
    resolved_out = out_dir.expanduser().resolve()
    resolved_out.mkdir(parents=True, exist_ok=True)
    if run_id:
        clean_run = run_id.strip()
        with tempfile.TemporaryDirectory(prefix="inferyard-fetch-ci-") as td:
            stage, meta_stage = Path(td) / "assets", Path(td) / "meta"
            stage.mkdir(); meta_stage.mkdir()
            _run_checked(["gh", "run", "download", clean_run, "-R", repo, "-p", "studio-dist-*", "-D", str(stage)], cwd=root, capture=True, runner=runner)
            _flatten_downloaded_artifacts(stage, resolved_out)
            if not (resolved_out / "candidate-manifest.json").is_file():
                _run_checked(["gh", "run", "download", clean_run, "-R", repo, "-n", "release-source", "-D", str(meta_stage)], cwd=root, capture=True, runner=runner)
                src_files = list(meta_stage.rglob("release-source.json"))
                if not src_files:
                    raise CandidateError(f"release-source artifact for run {clean_run} is missing release-source.json")
                doc = json.loads(src_files[0].read_text(encoding="utf-8"))
                source_commit = str(doc.get("source_commit") or "").strip().lower() if isinstance(doc, dict) else ""
                if not re.fullmatch(r"[0-9a-f]{40}", source_commit):
                    raise CandidateError(f"release-source.json for run {clean_run} has invalid source_commit: {source_commit!r}")
                version = (str(doc.get("version") or "").strip() if isinstance(doc, dict) else "") or _infer_asset_version(resolved_out)
                meta = {"schema_version": 1, "mode": "ci-release-run", "run_id": clean_run, "version": version, "source_commit": source_commit}
                (resolved_out / "candidate-manifest.json").write_text(json.dumps(meta, indent=2) + "\n", encoding="utf-8")
        if not (resolved_out / "SHA256SUMS").is_file():
            asset_rels = sorted(p.name for p in resolved_out.iterdir() if p.is_file() and p.name not in ("SHA256SUMS", "candidate-manifest.json"))
            _write_sha256sums_file(resolved_out, asset_rels)
    else:
        clean_tag = (tag or "").strip()
        _run_checked(["gh", "release", "download", clean_tag, "-R", repo, "-D", str(resolved_out)], cwd=root, capture=True, runner=runner)
        if not (resolved_out / "candidate-manifest.json").is_file():
            view = _run_checked(["gh", "release", "view", clean_tag, "-R", repo, "--json", "targetCommitish,tagName"], cwd=root, capture=True, runner=runner)
            doc = json.loads(view.stdout or "{}")
            meta = {"schema_version": 1, "mode": "github-release", "tag": clean_tag, "version": clean_tag.lstrip("v") or _infer_asset_version(resolved_out), "source_commit": str(doc.get("targetCommitish") or "").strip() or (expect_commit or "")}
            (resolved_out / "candidate-manifest.json").write_text(json.dumps(meta, indent=2) + "\n", encoding="utf-8")
    summary = verify_candidate_dir(resolved_out, expect_commit=expect_commit, partial=False)
    if include_scripts:
        staged = stage_smoke_scripts(root, resolved_out)
        script_lines = [f"{sha256_file(resolved_out / rel)}  {Path(rel).name}\n" for rel in staged]
        (resolved_out / "scripts" / "SHA256SUMS").write_text("".join(script_lines), encoding="utf-8")
        summary["staged_scripts"] = list(staged)
    return summary


def serve_candidate_dir(
    candidate_dir: Path,
    *,
    bind: str = "0.0.0.0",
    port: int = 0,
    ttl_seconds: int = 1800,
    ready_file: Path | None = None,
    advertise_ip: str | None = None,
    lan_ip_detector: Callable[[], str] = detect_lan_ipv4,
) -> ServeInfo:
    if ttl_seconds <= 0:
        raise CandidateError("--ttl must be positive")
    verified = verify_candidate_dir(candidate_dir, partial=False)
    return serve_verified_dir(
        Path(verified["dir"]),
        version=verified["version"],
        source_commit=verified["source_commit"],
        bind=bind,
        port=port,
        ttl_seconds=ttl_seconds,
        ready_file=ready_file,
        advertise_ip=advertise_ip,
        lan_ip_detector=lan_ip_detector,
    )


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="cmd", required=True)

    p_build = sub.add_parser("build", help="Cross-compile pre-release candidate binaries locally")
    p_build.add_argument("--out", type=Path, required=True, help="Output candidate directory")
    p_build.add_argument("--targets", default=",".join(VALID_TARGETS), help="Comma-separated target triples")
    p_build.add_argument("--version", default=None, help="Override version (defaults to studio/VERSION)")
    p_build.add_argument("--allow-dirty", action="store_true", help="Allow building from a dirty working tree")
    p_build.add_argument("--no-scripts", action="store_true", help="Do not stage UI smoke scripts")

    p_fetch = sub.add_parser("fetch-ci", help="Download a release.yml run or GitHub Release for local inspection")
    p_fetch.add_argument("--out", type=Path, required=True, help="Destination directory")
    p_fetch.add_argument("--run-id", default=None, help="GitHub Actions release.yml run ID")
    p_fetch.add_argument("--tag", default=None, help="GitHub Draft or published Release tag (e.g. v0.0.68)")
    p_fetch.add_argument("--repo", default="evolocal/inferyard", help="GitHub repository (owner/name)")
    p_fetch.add_argument("--expect-commit", default=None, help="Expected source_commit SHA or prefix")
    p_fetch.add_argument("--no-scripts", action="store_true", help="Do not stage local UI smoke scripts")

    p_verify = sub.add_parser("verify", help="Verify SHA256SUMS and candidate-manifest.json commit")
    p_verify.add_argument("dir", type=Path, help="Candidate directory to verify")
    p_verify.add_argument("--expect-commit", default=None, help="Expected source_commit SHA or prefix")
    p_verify.add_argument("--partial", action="store_true", help="Verify only the subset of files present on disk")

    p_serve = sub.add_parser("serve", help="Serve a verified candidate directory read-only over LAN with auto-TTL")
    p_serve.add_argument("--dir", type=Path, required=True, help="Verified candidate directory")
    p_serve.add_argument("--bind", default="0.0.0.0", help="Bind address (default: 0.0.0.0)")
    p_serve.add_argument("--port", type=int, default=0, help="TCP port (default: 0 = auto)")
    p_serve.add_argument("--ttl", type=int, default=1800, help="Auto-shutdown TTL seconds (default: 1800)")
    p_serve.add_argument("--advertise-ip", default=None, help="Explicit LAN IPv4 to advertise in manifest URLs")
    p_serve.add_argument("--ready-file", type=Path, default=None, help="Optional JSON file written once ready")
    return parser


def main(argv: Sequence[str] | None = None, *, root: Path = ROOT, runner: CommandRunner = _default_runner) -> int:
    args = build_parser().parse_args(list(argv) if argv is not None else None)
    try:
        if args.cmd == "build":
            res = build_candidate(
                root, args.out, targets=parse_targets(args.targets), allow_dirty=bool(args.allow_dirty),
                version_override=args.version, include_scripts=not bool(args.no_scripts), runner=runner,
            )
            print(json.dumps(res, indent=2, ensure_ascii=False))
            return 0
        if args.cmd == "fetch-ci":
            res = fetch_ci_candidate(
                root, args.out, repo=args.repo, run_id=args.run_id, tag=args.tag,
                expect_commit=args.expect_commit, include_scripts=not bool(args.no_scripts), runner=runner,
            )
            print(json.dumps(res, indent=2, ensure_ascii=False))
            return 0
        if args.cmd == "verify":
            res = verify_candidate_dir(args.dir, expect_commit=args.expect_commit, partial=bool(args.partial))
            print(json.dumps(res, indent=2, ensure_ascii=False))
            return 0
        if args.cmd == "serve":
            serve_candidate_dir(
                args.dir, bind=args.bind, port=int(args.port),
                ttl_seconds=int(args.ttl), ready_file=args.ready_file, advertise_ip=args.advertise_ip,
            )
            return 0
    except CandidateError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1
    return 1


if __name__ == "__main__":
    raise SystemExit(main())
