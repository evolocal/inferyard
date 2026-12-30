#!/usr/bin/env python3
"""Deterministic SHA-256 verified model & engine asset fetcher for model E2E workflows."""

from __future__ import annotations

import argparse
import json
import sys
from collections.abc import Sequence
from pathlib import Path
from typing import Protocol

_TOOLS_DIR = Path(__file__).resolve().parents[1]
if str(_TOOLS_DIR) not in sys.path:
    sys.path.insert(0, str(_TOOLS_DIR))

from engine_gate._util import DEFAULT_MANIFEST_PATH, ensure_cached_file
from engine_gate.cache import mirror_blob_url
from engine_gate.engines import (
    GGUF_MMPROJ_FALLBACK_URL,
    GGUF_MMPROJ_FILENAME,
    GGUF_MMPROJ_SHA256,
    GGUF_MMPROJ_URL,
    GGUF_MODEL_FALLBACK_URL,
    GGUF_MODEL_FILENAME,
    GGUF_MODEL_SHA256,
    GGUF_MODEL_URL,
    GGUF_SOURCE_JSON_FALLBACK_URL,
    GGUF_SOURCE_JSON_URL,
)
from engine_gate.manifest import load_catalog
from engine_gate.models import ArtifactSpec, ReleaseSpec, VerifiedCatalog

class FileFetcher(Protocol):
    def __call__(
        self,
        url: str,
        dest: Path,
        *,
        timeout_s: float = 300.0,
        expected_sha256: str = "",
        fallback_urls: Sequence[str] = (),
    ) -> Path: ...


def fetch_tiny_gguf(
    dest_dir: Path,
    *,
    url: str = GGUF_MODEL_URL,
    fallback_url: str = GGUF_MODEL_FALLBACK_URL,
    sha256: str = GGUF_MODEL_SHA256,
    filename: str = GGUF_MODEL_FILENAME,
    timeout_s: float = 300.0,
    fetcher: FileFetcher = ensure_cached_file,
) -> Path:
    """Download and SHA-256 verify the EvoLocal tiny Gemma 4 VL GGUF fixture and mmproj companion (ModelScope primary, HF fallback)."""
    dest = dest_dir / filename
    fallbacks = (fallback_url,) if fallback_url and fallback_url != url else ()
    model_path = fetcher(url, dest, timeout_s=timeout_s, expected_sha256=sha256, fallback_urls=fallbacks)
    if url == GGUF_MODEL_URL and filename == GGUF_MODEL_FILENAME:
        fetcher(
            GGUF_MMPROJ_URL,
            dest_dir / GGUF_MMPROJ_FILENAME,
            timeout_s=timeout_s,
            expected_sha256=GGUF_MMPROJ_SHA256,
            fallback_urls=(GGUF_MMPROJ_FALLBACK_URL,),
        )
        fetcher(
            GGUF_SOURCE_JSON_URL,
            dest_dir / "source.json",
            timeout_s=timeout_s,
            fallback_urls=(GGUF_SOURCE_JSON_FALLBACK_URL,),
        )
    return model_path


def resolve_engine_specs(
    catalog: VerifiedCatalog,
    *,
    track: str,
    platform: str,
    backend: str = "",
) -> tuple[ReleaseSpec, ArtifactSpec, tuple[ArtifactSpec, ...]]:
    """Resolve primary engine archive and shared runtime archives for (track, platform, backend)."""
    rel = catalog.get_track(track)
    want_plat = platform.strip().lower()
    want_backend = backend.strip().lower()
    matched = [
        b
        for b in rel.builds
        if b.platform.strip().lower() == want_plat
        and (not want_backend or b.backend.strip().lower() == want_backend)
    ]
    if not matched:
        raise KeyError(
            f"no build in track {track!r} for platform={want_plat!r} backend={want_backend!r}"
        )
    build = matched[0]
    if not build.artifacts:
        raise ValueError(f"build {build.id!r} in track {track!r} has no downloadable artifacts")
    runtimes: list[ArtifactSpec] = []
    for ref in build.runtime_refs:
        rt = catalog.shared_runtimes.get(ref)
        if rt is None:
            raise KeyError(f"missing shared_runtime {ref!r} referenced by build {build.id!r}")
        runtimes.append(rt)
    return rel, build.artifacts[0], tuple(runtimes)


def artifact_candidate_urls(
    art: ArtifactSpec,
    mirror_base: str,
    *,
    prefer_mirror: bool = False,
) -> tuple[str, tuple[str, ...]]:
    """Return (primary_url, fallback_urls) honoring tier2_mirror and prefer_mirror."""
    mirror_url = (
        mirror_blob_url(mirror_base, art.sha256, art.filename)
        if art.tier2_mirror and mirror_base.strip()
        else ""
    )
    if mirror_url and mirror_url != art.url:
        return (mirror_url, (art.url,)) if prefer_mirror else (art.url, (mirror_url,))
    return art.url, ()


def fetch_verified_engine(
    manifest: Path,
    *,
    track: str,
    platform: str,
    backend: str = "",
    dest_dir: Path,
    prefer_mirror: bool = False,
    timeout_s: float = 300.0,
    fetcher: FileFetcher = ensure_cached_file,
) -> dict[str, str | list[str]]:
    """Fetch and SHA-256 verify a verified.json engine archive and its shared runtimes."""
    catalog = load_catalog(manifest.resolve(), allow_candidate_status=False)
    rel, primary, runtimes = resolve_engine_specs(
        catalog, track=track, platform=platform, backend=backend
    )

    def _download(art: ArtifactSpec) -> Path:
        primary_url, fallbacks = artifact_candidate_urls(
            art, catalog.mirror_base, prefer_mirror=prefer_mirror
        )
        dest = dest_dir / Path(art.filename).name
        return fetcher(
            primary_url,
            dest,
            timeout_s=timeout_s,
            expected_sha256=art.sha256,
            fallback_urls=fallbacks,
        )

    engine_path = _download(primary)
    runtime_paths = [_download(rt) for rt in runtimes]
    return {
        "track": rel.track,
        "version": rel.version,
        "engine_archive": str(engine_path),
        "runtime_archives": [str(p) for p in runtime_paths],
    }


_WINDOWS_MODEL_E2E_TRACKS = frozenset({"llama-cpp-prism-win"})


def select_model_e2e_tracks(
    manifest: Path,
    *,
    platform: str,
    backend: str,
    default_track: str,
    requested_tracks: str = "",
) -> list[dict[str, str]]:
    """Select verified llama-cpp model E2E (track, backend) targets for a platform."""
    catalog = load_catalog(manifest.resolve(), allow_candidate_status=False)
    want_plat = platform.strip().lower()
    want_backend = backend.strip().lower()
    requested = [item.strip() for item in requested_tracks.split(",") if item.strip()]
    if not requested:
        return [{"track": default_track.strip(), "backend": want_backend}]

    is_windows = want_plat == "windows/amd64"
    selected: list[dict[str, str]] = []
    seen: set[str] = set()
    for track in requested:
        if track in seen:
            continue
        seen.add(track)
        if is_windows and track not in _WINDOWS_MODEL_E2E_TRACKS:
            continue
        rel = catalog.find_track(track)
        if rel is None or rel.family.strip().lower() != "llama-cpp":
            continue
        avail = {
            b.backend.strip().lower()
            for b in rel.builds
            if b.platform.strip().lower() == want_plat and b.artifacts
        }
        if want_backend in avail:
            selected.append({"track": track, "backend": want_backend})
        elif not is_windows and want_backend != "cpu" and "cpu" in avail:
            selected.append({"track": track, "backend": "cpu"})
    return selected


def _build_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(description=__doc__)
    sub = p.add_subparsers(dest="command", required=True)

    m = sub.add_parser("fetch-model", help="Download and verify the EvoLocal tiny Gemma 4 VL GGUF model and mmproj companion.")
    m.add_argument("--dest-dir", type=Path, required=True)
    m.add_argument("--timeout", type=float, default=300.0)
    m.add_argument("--json", dest="as_json", action="store_true")

    e = sub.add_parser("fetch-engine", help="Resolve and verify an engine archive from verified.json.")
    e.add_argument("--manifest", type=Path, default=DEFAULT_MANIFEST_PATH)
    e.add_argument("--track", required=True)
    e.add_argument("--platform", required=True)
    e.add_argument("--backend", default="")
    e.add_argument("--dest-dir", type=Path, required=True)
    e.add_argument("--prefer-mirror", action="store_true")
    e.add_argument("--timeout", type=float, default=300.0)

    s = sub.add_parser("select-tracks", help="Select applicable llama-cpp model E2E tracks from verified.json.")
    s.add_argument("--manifest", type=Path, default=DEFAULT_MANIFEST_PATH)
    s.add_argument("--platform", required=True)
    s.add_argument("--backend", required=True)
    s.add_argument("--default-track", required=True)
    s.add_argument("--tracks", default="")
    return p


def main(argv: Sequence[str] | None = None) -> int:
    args = _build_parser().parse_args(list(argv) if argv is not None else None)
    if args.command == "fetch-model":
        model_path = fetch_tiny_gguf(args.dest_dir, timeout_s=float(args.timeout))
        if args.as_json:
            print(json.dumps({"model": str(model_path), "sha256": GGUF_MODEL_SHA256}))
        else:
            print(str(model_path))
        return 0
    if args.command == "fetch-engine":
        result = fetch_verified_engine(
            args.manifest,
            track=args.track,
            platform=args.platform,
            backend=args.backend,
            dest_dir=args.dest_dir,
            prefer_mirror=bool(args.prefer_mirror),
            timeout_s=float(args.timeout),
        )
        print(json.dumps(result))
        return 0
    if args.command == "select-tracks":
        tracks = select_model_e2e_tracks(
            args.manifest,
            platform=args.platform,
            backend=args.backend,
            default_track=args.default_track,
            requested_tracks=args.tracks,
        )
        print(json.dumps(tracks))
        return 0
    return 1


if __name__ == "__main__":
    raise SystemExit(main())
