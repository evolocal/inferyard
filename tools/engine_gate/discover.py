"""Upstream release candidate discovery CLI for InferYard's verified engine catalog."""

from __future__ import annotations

import argparse
import hashlib
import json
import sys
import urllib.request
from collections.abc import Sequence
from dataclasses import replace
from pathlib import Path

if __package__ in (None, ""):
    sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
    from engine_gate._util import DEFAULT_MANIFEST_PATH
    from engine_gate.discover_sources import (
        HashDownloader,
        JsonFetcher,
        discover_github_release,
        discover_github_wheel,
        discover_paired_wheels,
        discover_pypi_package,
    )
    from engine_gate.manifest import load_catalog
    from engine_gate.models import (
        EngineFamilySpec,
        JsonData,
        ReleaseSpec,
        TrackCandidateDiff,
        VerifiedCatalog,
        utc_now_iso,
    )
else:
    from ._util import DEFAULT_MANIFEST_PATH
    from .discover_sources import (
        HashDownloader,
        JsonFetcher,
        discover_github_release,
        discover_github_wheel,
        discover_paired_wheels,
        discover_pypi_package,
    )
    from .manifest import load_catalog
    from .models import (
        EngineFamilySpec,
        JsonData,
        ReleaseSpec,
        TrackCandidateDiff,
        VerifiedCatalog,
        utc_now_iso,
    )

_CHUNK_SIZE = 1024 * 1024


def _default_fetch_json(url: str, headers: dict[str, str]) -> JsonData:
    req = urllib.request.Request(url, headers=headers)
    with urllib.request.urlopen(req, timeout=30) as resp:
        parsed: JsonData = json.loads(resp.read().decode("utf-8"))
        return parsed


def _default_hash_download(url: str, headers: dict[str, str]) -> tuple[str, int]:
    req = urllib.request.Request(url, headers=headers)
    hasher, total = hashlib.sha256(), 0
    with urllib.request.urlopen(req, timeout=300) as resp:
        while chunk := resp.read(_CHUNK_SIZE):
            hasher.update(chunk)
            total += len(chunk)
    return hasher.hexdigest(), total


def discover_candidates(
    base_catalog: VerifiedCatalog,
    *,
    tracks: Sequence[str] = (),
    no_download_hash: bool = False,
    fetch_json: JsonFetcher = _default_fetch_json,
    hash_downloader: HashDownloader = _default_hash_download,
) -> tuple[VerifiedCatalog, list[TrackCandidateDiff]]:
    """Probe upstream registries and return an updated candidate catalog + diff list without mutating base."""
    selected = {t.strip() for t in tracks if t.strip()}
    new_engines: dict[str, EngineFamilySpec] = {}
    diffs: list[TrackCandidateDiff] = []

    for fam_id, family in base_catalog.engines.items():
        new_releases: list[ReleaseSpec] = []
        for rel in family.releases:
            if selected and rel.track not in selected:
                new_releases.append(rel)
                continue
            kind = rel.upstream.kind
            if kind == "pinned_manual":
                new_releases.append(rel)
                diffs.append(TrackCandidateDiff(rel.track, rel.family, rel.version, rel.version, False, "pinned_manual"))
            elif kind == "github_release":
                updated, diff = discover_github_release(
                    rel, fetch_json=fetch_json, hash_downloader=hash_downloader, no_download_hash=no_download_hash
                )
                new_releases.append(updated)
                diffs.append(diff)
            elif kind == "pypi_package":
                updated, diff = discover_pypi_package(rel, fetch_json=fetch_json)
                new_releases.append(updated)
                diffs.append(diff)
            elif kind == "github_paired_wheels":
                updated, diff = discover_paired_wheels(
                    rel, fetch_json=fetch_json, hash_downloader=hash_downloader, no_download_hash=no_download_hash
                )
                new_releases.append(updated)
                diffs.append(diff)
            elif kind == "github_wheel":
                updated, diff = discover_github_wheel(
                    rel, fetch_json=fetch_json, hash_downloader=hash_downloader, no_download_hash=no_download_hash
                )
                new_releases.append(updated)
                diffs.append(diff)
            else:
                new_releases.append(rel)
                diffs.append(TrackCandidateDiff(rel.track, rel.family, rel.version, rel.version, False, f"unsupported kind {kind}"))
        new_engines[fam_id] = replace(family, releases=tuple(new_releases))

    candidate = replace(base_catalog, generated_at=utc_now_iso(), engines=new_engines)
    return candidate, diffs


def main(argv: Sequence[str] | None = None) -> int:
    p = argparse.ArgumentParser(description="Discover upstream candidate engine releases without modifying verified.json.")
    p.add_argument("--base", type=Path, default=DEFAULT_MANIFEST_PATH, help="Base engines/verified.json path")
    p.add_argument("--out-candidate", type=Path, required=True, help="Output candidate-verified.json path")
    p.add_argument("--out-diff", type=Path, default=None, help="Optional diff.json output path")
    p.add_argument("--track", action="append", default=[], help="Limit discovery to specific track(s)")
    p.add_argument("--no-download-hash", action="store_true", help="Skip streaming downloads when API omits digest")
    args = p.parse_args(list(argv) if argv is not None else None)

    base_path = args.base.resolve()
    out_path = args.out_candidate.resolve()
    if out_path == base_path:
        print("error: --out-candidate must not overwrite --base", file=sys.stderr)
        return 1

    base_catalog = load_catalog(base_path)
    candidate, diffs = discover_candidates(base_catalog, tracks=args.track, no_download_hash=bool(args.no_download_hash))
    out_path.parent.mkdir(parents=True, exist_ok=True)
    out_path.write_text(json.dumps(candidate.to_dict(), indent=2, ensure_ascii=False) + "\n", encoding="utf-8")

    diff_doc: dict[str, JsonData] = {
        "generated_at": utc_now_iso(),
        "base": str(base_path),
        "candidate": str(out_path),
        "changed_count": sum(d.changed for d in diffs),
        "tracks": [d.to_dict() for d in diffs],
    }
    if args.out_diff is not None:
        args.out_diff.parent.mkdir(parents=True, exist_ok=True)
        args.out_diff.write_text(json.dumps(diff_doc, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")

    for d in diffs:
        marker = "UPDATE" if d.changed else "KEEP"
        print(f"[{marker}] {d.track}: {d.old_version} -> {d.new_version} ({d.reason})")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
