from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import subprocess
import sys
import tempfile
from dataclasses import dataclass
from datetime import datetime
from pathlib import Path

from r2_account_budget import DEFAULT_HARD_LIMIT_GB, gb_to_bytes
from release_manifest import build_release_manifest
from release_r2_smoke import JsonData, parse_sha256sums, required_binary_assets


@dataclass(frozen=True)
class Asset:
    id: int
    size: int
    sha256: str


@dataclass(frozen=True)
class Release:
    id: int
    body: str
    published_at: str
    assets: dict[str, Asset]


def read_command(*cmd: str) -> bytes:
    return subprocess.run(list(cmd), check=True, stdout=subprocess.PIPE).stdout


def verify_source(tag: str, commit: str) -> None:
    source = read_command("git", "rev-parse", "--verify", f"refs/tags/{tag}^{{commit}}")
    if source.strip() != commit.encode():
        raise ValueError("release tag does not resolve to the requested commit")
    read_command("git", "merge-base", "--is-ancestor", commit, "HEAD")
    if read_command("git", "show", f"{commit}:studio/VERSION").strip() != tag[1:].encode():
        raise ValueError("studio/VERSION at the release commit does not match the tag")


def positive_int(value: JsonData, field: str) -> int:
    if type(value) is not int or value <= 0:
        raise ValueError(f"expected positive integer for {field}")
    return value


def latest_release(repo: str, tag: str, commit: str, checksums_sha256: str) -> Release:
    raw: JsonData = json.loads(read_command("gh", "api", f"repos/{repo}/releases/latest"))
    if not isinstance(raw, dict) or raw.get("draft") is not False or raw.get("prerelease") is not False:
        raise ValueError("expected a published stable GitHub release")
    if raw.get("tag_name") != tag or raw.get("target_commitish") != commit:
        raise ValueError("latest GitHub release does not match the requested tag and commit")
    body, published_at = raw.get("body"), raw.get("published_at")
    if not isinstance(body, str) or not body.strip():
        raise ValueError("missing release body")
    if not isinstance(published_at, str) or datetime.fromisoformat(published_at).tzinfo is None:
        raise ValueError("invalid published_at")
    expected = {*required_binary_assets(tag[1:]), "SHA256SUMS"}
    items = raw.get("assets")
    if not isinstance(items, list) or len(items) != len(expected):
        raise ValueError("unexpected release asset count")
    assets: dict[str, Asset] = {}
    ids: set[int] = set()
    for item in items:
        if not isinstance(item, dict):
            raise ValueError("invalid asset metadata")
        name, digest = item.get("name"), item.get("digest")
        if not isinstance(name, str) or name not in expected or name in assets:
            raise ValueError("unexpected or duplicate release asset name")
        if not isinstance(digest, str) or not re.fullmatch(r"sha256:[0-9a-f]{64}", digest):
            raise ValueError(f"invalid digest for {name}")
        asset_id = positive_int(item.get("id"), "asset id")
        if asset_id in ids:
            raise ValueError("duplicate release asset id")
        ids.add(asset_id)
        assets[name] = Asset(asset_id, positive_int(item.get("size"), "asset size"), digest[7:])
    if assets["SHA256SUMS"].sha256 != checksums_sha256:
        raise ValueError("GitHub SHA256SUMS digest does not match the supplied digest")
    if sum(asset.size for asset in assets.values()) > gb_to_bytes(DEFAULT_HARD_LIMIT_GB):
        raise ValueError("release assets exceed the R2 hard limit")
    return Release(positive_int(raw.get("id"), "release id"), body, published_at, assets)


def download(repo: str, asset: Asset, path: Path) -> None:
    cmd = ["gh", "api", f"repos/{repo}/releases/assets/{asset.id}", "-H", "Accept: application/octet-stream"]
    with path.open("xb") as output:
        subprocess.run(cmd, check=True, stdout=output)
    if path.stat().st_size != asset.size:
        raise ValueError(f"size mismatch for {path.name}")
    with path.open("rb") as stream:
        if hashlib.file_digest(stream, "sha256").hexdigest() != asset.sha256:
            raise ValueError(f"digest mismatch for {path.name}")


def prepare(repo: str, tag: str, commit: str, checksums_sha256: str, out: Path) -> None:
    verify_source(tag, commit)
    release = latest_release(repo, tag, commit, checksums_sha256)
    with tempfile.TemporaryDirectory(dir=out.parent) as tmp:
        stage = Path(tmp) / "release"
        assets = stage / "assets"
        assets.mkdir(parents=True)
        sums = assets / "SHA256SUMS"
        download(repo, release.assets[sums.name], sums)
        text = sums.read_text(encoding="utf-8")
        entries, errors = parse_sha256sums(text)
        expected = {name: a.sha256 for name, a in release.assets.items() if name != sums.name}
        if errors or entries != expected or sum(bool(line.strip()) for line in text.splitlines()) != len(expected):
            raise ValueError("SHA256SUMS must list each binary and its GitHub digest exactly once")
        for name in expected:
            download(repo, release.assets[name], assets / name)
        for name in ("install.sh", "install.ps1"):
            content = read_command("git", "show", f"{commit}:scripts/{name}")
            if not content.strip():
                raise ValueError(f"empty installer: {name}")
            if name == "install.ps1":
                content = content.replace(b"\r\n", b"\n").replace(b"\n", b"\r\n")
            (stage / name).write_bytes(content)
        manifest = build_release_manifest(
            tag=tag, repo=repo, notes=release.body, published_at=release.published_at, assets_dir=assets,
        )
        manifest["body"] = release.body
        (stage / "latest.json").write_text(json.dumps(manifest, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
        if latest_release(repo, tag, commit, checksums_sha256) != release:
            raise ValueError("latest GitHub release changed during recovery")
        stage.rename(out)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(allow_abbrev=False)
    parser.add_argument("--tag", required=True)
    parser.add_argument("--commit", required=True)
    parser.add_argument("--checksums-sha256", required=True)
    parser.add_argument("--out", required=True, type=Path)
    args = parser.parse_args(argv)
    repo = os.environ.get("GITHUB_REPOSITORY", "")
    try:
        if not re.fullmatch(r"v(?:0|[1-9][0-9]*)(?:\.(?:0|[1-9][0-9]*)){2}", args.tag):
            raise ValueError("expected tag vX.Y.Z")
        if not re.fullmatch(r"[0-9a-f]{40}", args.commit):
            raise ValueError("expected full lowercase commit SHA")
        if not re.fullmatch(r"[0-9a-f]{64}", args.checksums_sha256):
            raise ValueError("expected full lowercase SHA256SUMS digest")
        if not re.fullmatch(r"[A-Za-z0-9-]+/[A-Za-z0-9_.-]+", repo) or repo.split("/")[1] in (".", ".."):
            raise ValueError("invalid GITHUB_REPOSITORY")
        if not args.out.is_absolute() or ".." in args.out.parts or args.out.exists() or args.out.is_symlink():
            raise ValueError("--out must be a new absolute directory")
        prepare(repo, args.tag, args.commit, args.checksums_sha256, args.out)
    except (OSError, ValueError, subprocess.CalledProcessError) as exc:
        print(f"Release recovery failed: {exc}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
