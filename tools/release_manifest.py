#!/usr/bin/env python3
"""Generate a static latest.json update manifest compatible with InferYard Studio."""

from __future__ import annotations

import argparse
import json
from datetime import datetime, timezone
from pathlib import Path
from typing import NotRequired, TypedDict
from urllib.parse import quote

DEFAULT_R2_RELEASES_BASE = "https://updates.evolocal.ai/releases"


class ReleaseAsset(TypedDict):
    name: str
    browser_download_url: str
    fallback_download_url: NotRequired[str]
    size: int


class ReleaseManifest(TypedDict):
    tag_name: str
    name: str
    body: str
    html_url: str
    draft: bool
    prerelease: bool
    published_at: str
    assets: list[ReleaseAsset]


def build_release_manifest(
    *,
    tag: str,
    repo: str,
    notes: str,
    assets_dir: Path,
    published_at: str | None = None,
    download_base: str = DEFAULT_R2_RELEASES_BASE,
) -> ReleaseManifest:
    """Build a GitHub-Release-compatible JSON manifest for static hosting."""
    clean_tag = tag.strip()
    if not clean_tag:
        raise ValueError("tag must not be empty")
    clean_repo = repo.strip().strip("/")
    if "/" not in clean_repo:
        raise ValueError(f"invalid repository slug: {repo!r}")
    clean_download_base = download_base.strip().rstrip("/")
    if not clean_download_base:
        raise ValueError("download_base must not be empty")

    asset_files = sorted(
        (p for p in assets_dir.iterdir() if p.is_file()),
        key=lambda p: p.name,
    )
    if not asset_files:
        raise ValueError(f"no release assets found in {assets_dir}")

    names = {p.name for p in asset_files}
    if "SHA256SUMS" not in names:
        raise ValueError(f"SHA256SUMS missing from {assets_dir}")

    timestamp = (published_at or "").strip()
    if not timestamp:
        timestamp = datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")

    encoded_tag = quote(clean_tag, safe="")
    primary_prefix = f"{clean_download_base}/{encoded_tag}"
    github_prefix = f"https://github.com/{clean_repo}/releases/download/{encoded_tag}"

    assets: list[ReleaseAsset] = []
    for path in asset_files:
        encoded_name = quote(path.name, safe="")
        primary_url = f"{primary_prefix}/{encoded_name}"
        github_url = f"{github_prefix}/{encoded_name}"
        size = path.stat().st_size
        if primary_url != github_url:
            assets.append(
                {
                    "name": path.name,
                    "browser_download_url": primary_url,
                    "fallback_download_url": github_url,
                    "size": size,
                }
            )
        else:
            assets.append(
                {
                    "name": path.name,
                    "browser_download_url": primary_url,
                    "size": size,
                }
            )

    return {
        "tag_name": clean_tag,
        "name": clean_tag,
        "body": notes.strip(),
        "html_url": f"https://github.com/{clean_repo}/releases/tag/{encoded_tag}",
        "draft": False,
        "prerelease": False,
        "published_at": timestamp,
        "assets": assets,
    }


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--tag", required=True, help="Release tag, e.g. v0.10.0")
    parser.add_argument("--repo", required=True, help="GitHub repository slug, e.g. owner/repo")
    parser.add_argument("--notes-file", type=Path, required=True, help="Path to release notes markdown")
    parser.add_argument("--assets-dir", type=Path, required=True, help="Directory containing release assets")
    parser.add_argument("--published-at", help="Optional ISO-8601 UTC timestamp")
    parser.add_argument(
        "--download-base",
        default=DEFAULT_R2_RELEASES_BASE,
        help=f"Primary release asset download base URL (default: {DEFAULT_R2_RELEASES_BASE})",
    )
    parser.add_argument("--out", type=Path, required=True, help="Output JSON path")
    args = parser.parse_args(argv)

    notes = args.notes_file.read_text(encoding="utf-8") if args.notes_file.is_file() else ""
    manifest = build_release_manifest(
        tag=args.tag,
        repo=args.repo,
        notes=notes,
        assets_dir=args.assets_dir,
        published_at=args.published_at,
        download_base=args.download_base,
    )
    args.out.parent.mkdir(parents=True, exist_ok=True)
    args.out.write_text(json.dumps(manifest, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
