#!/usr/bin/env python3
"""Upload versioned release assets, latest.json, and install scripts to Cloudflare R2."""

from __future__ import annotations

import argparse
import re
import subprocess
import sys
from collections.abc import Callable
from dataclasses import dataclass
from pathlib import Path
from urllib.parse import urlsplit

_SAFE_TAG_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]*$")
_LOOPBACK_HOSTS = frozenset({"127.0.0.1", "localhost", "::1"})

IMMUTABLE_CACHE_CONTROL = "public, max-age=31536000, immutable"
MUTABLE_CACHE_CONTROL = "public, max-age=300"

JSON_CONTENT_TYPE = "application/json; charset=utf-8"
TEXT_CONTENT_TYPE = "text/plain; charset=utf-8"
GZIP_CONTENT_TYPE = "application/gzip"
BINARY_CONTENT_TYPE = "application/octet-stream"

type Runner = Callable[[list[str]], subprocess.CompletedProcess[str]]


@dataclass(frozen=True)
class UploadSpec:
    source: Path
    key: str
    content_type: str
    cache_control: str


def _default_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
    return subprocess.run(cmd, capture_output=True, text=True, check=False)


def content_type_for_asset(name: str) -> str:
    """Return the HTTP Content-Type header value for a release asset filename."""
    if name == "SHA256SUMS":
        return TEXT_CONTENT_TYPE
    if name.lower().endswith(".tar.gz"):
        return GZIP_CONTENT_TYPE
    return BINARY_CONTENT_TYPE


def collect_release_assets(assets_dir: Path) -> list[Path]:
    """Return all release asset files sorted with SHA256SUMS last."""
    if not assets_dir.is_dir():
        raise ValueError(f"release assets directory does not exist: {assets_dir}")

    files = sorted(
        (p for p in assets_dir.iterdir() if p.is_file()),
        key=lambda p: p.name,
    )
    if not files:
        raise ValueError(f"no release assets found in {assets_dir}")

    checksums: Path | None = None
    artifacts: list[Path] = []
    for path in files:
        if path.name == "SHA256SUMS":
            checksums = path
        else:
            artifacts.append(path)

    if checksums is None:
        raise ValueError(f"SHA256SUMS missing from {assets_dir}")

    return [*artifacts, checksums]


def build_upload_plan(
    *,
    tag: str,
    assets_dir: Path,
    manifest_path: Path,
    install_sh: Path,
    install_ps1: Path,
) -> list[UploadSpec]:
    """Build the ordered R2 upload plan: assets, install scripts, then latest.json last."""
    if not tag or tag != tag.strip() or _SAFE_TAG_RE.fullmatch(tag) is None or ".." in tag:
        raise ValueError(f"invalid release tag: {tag!r}")
    clean_tag = tag

    assets = collect_release_assets(assets_dir)
    for label, path in (
        ("manifest", manifest_path),
        ("install.sh", install_sh),
        ("install.ps1", install_ps1),
    ):
        if not path.is_file():
            raise ValueError(f"{label} file not found: {path}")

    plan: list[UploadSpec] = [
        UploadSpec(
            source=path,
            key=f"releases/{clean_tag}/{path.name}",
            content_type=content_type_for_asset(path.name),
            cache_control=IMMUTABLE_CACHE_CONTROL,
        )
        for path in assets
    ]
    plan.extend(
        [
            UploadSpec(
                source=install_sh,
                key="install.sh",
                content_type=TEXT_CONTENT_TYPE,
                cache_control=MUTABLE_CACHE_CONTROL,
            ),
            UploadSpec(
                source=install_ps1,
                key="install.ps1",
                content_type=TEXT_CONTENT_TYPE,
                cache_control=MUTABLE_CACHE_CONTROL,
            ),
            UploadSpec(
                source=manifest_path,
                key="latest.json",
                content_type=JSON_CONTENT_TYPE,
                cache_control=MUTABLE_CACHE_CONTROL,
            ),
        ]
    )
    return plan


def build_s3_cp_command(spec: UploadSpec, *, bucket: str, endpoint_url: str) -> list[str]:
    """Construct the aws s3 cp command for a single UploadSpec."""
    return [
        "aws",
        "s3",
        "cp",
        str(spec.source),
        f"s3://{bucket}/{spec.key}",
        "--endpoint-url",
        endpoint_url,
        "--content-type",
        spec.content_type,
        "--cache-control",
        spec.cache_control,
        "--no-progress",
    ]


def publish_r2_release(
    *,
    tag: str,
    bucket: str,
    endpoint_url: str,
    assets_dir: Path,
    manifest_path: Path,
    install_sh: Path,
    install_ps1: Path,
    dry_run: bool = False,
    runner: Runner = _default_runner,
) -> int:
    """Upload versioned assets and install scripts to R2 before updating latest.json."""
    clean_bucket = bucket.strip().strip("/")
    if not clean_bucket or "/" in clean_bucket:
        raise ValueError(f"invalid R2 bucket: {bucket!r}")
    clean_endpoint = endpoint_url.strip()
    if not clean_endpoint:
        raise ValueError("endpoint_url must not be empty")
    if any(ch.isspace() or ord(ch) < 32 or ord(ch) == 127 for ch in clean_endpoint):
        raise ValueError(f"invalid endpoint_url: {endpoint_url!r}")
    parsed_endpoint = urlsplit(clean_endpoint)
    host = (parsed_endpoint.hostname or "").lower()
    if not host:
        raise ValueError(f"invalid endpoint_url: {endpoint_url!r}")
    if parsed_endpoint.scheme != "https" and not (
        parsed_endpoint.scheme == "http" and host in _LOOPBACK_HOSTS
    ):
        raise ValueError(f"endpoint_url must use https:// (got {endpoint_url!r})")

    plan = build_upload_plan(
        tag=tag,
        assets_dir=assets_dir,
        manifest_path=manifest_path,
        install_sh=install_sh,
        install_ps1=install_ps1,
    )

    for spec in plan:
        target = f"s3://{clean_bucket}/{spec.key}"
        if dry_run:
            print(f"[dry-run] {spec.source} -> {target} ({spec.content_type}; {spec.cache_control})")
            continue
        cmd = build_s3_cp_command(spec, bucket=clean_bucket, endpoint_url=clean_endpoint)
        res = runner(cmd)
        if res.returncode != 0:
            detail = (res.stderr or res.stdout or "").strip()
            print(f"Failed to upload {spec.source} to {target}: {detail}", file=sys.stderr)
            return res.returncode or 1
        print(f"Uploaded {spec.source.name} -> {target} ({spec.content_type}; {spec.cache_control})")

    return 0


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--tag", required=True, help="Release tag, e.g. v0.10.0")
    parser.add_argument("--bucket", required=True, help="Cloudflare R2 bucket name")
    parser.add_argument("--endpoint-url", required=True, help="Cloudflare R2 S3 API endpoint URL")
    parser.add_argument(
        "--assets-dir",
        type=Path,
        required=True,
        help="Directory containing release assets and SHA256SUMS",
    )
    parser.add_argument("--manifest", type=Path, required=True, help="Path to generated latest.json")
    parser.add_argument("--install-sh", type=Path, required=True, help="Path to scripts/install.sh")
    parser.add_argument(
        "--install-ps1",
        type=Path,
        required=True,
        help="Path to scripts/install.ps1",
    )
    parser.add_argument("--dry-run", action="store_true", help="Print upload plan without running aws")
    args = parser.parse_args(argv)

    return publish_r2_release(
        tag=args.tag,
        bucket=args.bucket,
        endpoint_url=args.endpoint_url,
        assets_dir=args.assets_dir,
        manifest_path=args.manifest,
        install_sh=args.install_sh,
        install_ps1=args.install_ps1,
        dry_run=args.dry_run,
    )


if __name__ == "__main__":
    raise SystemExit(main())
