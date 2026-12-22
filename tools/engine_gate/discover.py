"""Upstream release candidate discovery CLI for InferYard's verified engine catalog."""

from __future__ import annotations

import argparse
import hashlib
import json
import sys
import urllib.parse
import urllib.request
from collections.abc import Sequence
from concurrent.futures import ThreadPoolExecutor
from dataclasses import replace
from pathlib import Path

if __package__ in (None, ""):
    sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
    from engine_gate._util import DEFAULT_MANIFEST_PATH
    from engine_gate.cache import store_verified_bytes_stream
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
    from .cache import store_verified_bytes_stream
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


def _caching_hash_downloader(cache_dir: Path) -> HashDownloader:
    def _download(url: str, headers: dict[str, str]) -> tuple[str, int]:
        parsed = urllib.parse.urlparse(url)
        fname = Path(urllib.parse.unquote(parsed.path)).name or "archive.bin"
        digest, total, _ = store_verified_bytes_stream(url, filename=fname, cache_dir=cache_dir, headers=headers)
        return digest, total

    return _download


def _discover_one_release(
    rel: ReleaseSpec,
    *,
    selected: set[str],
    no_download_hash: bool,
    fetch_json: JsonFetcher,
    hash_downloader: HashDownloader,
) -> tuple[ReleaseSpec, TrackCandidateDiff | None]:
    if selected and rel.track not in selected:
        return rel, None
    kind = rel.upstream.kind
    if kind == "pinned_manual":
        return rel, TrackCandidateDiff(rel.track, rel.family, rel.version, rel.version, False, "pinned_manual")
    if kind == "github_release":
        return discover_github_release(
            rel, fetch_json=fetch_json, hash_downloader=hash_downloader, no_download_hash=no_download_hash
        )
    if kind == "pypi_package":
        return discover_pypi_package(rel, fetch_json=fetch_json)
    if kind == "github_paired_wheels":
        return discover_paired_wheels(
            rel, fetch_json=fetch_json, hash_downloader=hash_downloader, no_download_hash=no_download_hash
        )
    if kind == "github_wheel":
        return discover_github_wheel(
            rel, fetch_json=fetch_json, hash_downloader=hash_downloader, no_download_hash=no_download_hash
        )
    return rel, TrackCandidateDiff(rel.track, rel.family, rel.version, rel.version, False, f"unsupported kind {kind}")


def discover_candidates(
    base_catalog: VerifiedCatalog,
    *,
    tracks: Sequence[str] = (),
    no_download_hash: bool = False,
    fetch_json: JsonFetcher = _default_fetch_json,
    hash_downloader: HashDownloader | None = None,
    cache_dir: Path | None = None,
    workers: int = 6,
) -> tuple[VerifiedCatalog, list[TrackCandidateDiff]]:
    """Probe upstream registries in parallel and return an updated candidate catalog + diff list."""
    selected = {t.strip() for t in tracks if t.strip()}
    eff_downloader = (
        hash_downloader
        if hash_downloader is not None
        else (_caching_hash_downloader(cache_dir) if cache_dir is not None else _default_hash_download)
    )
    ordered_items: list[tuple[str, ReleaseSpec]] = [
        (fam_id, rel) for fam_id, family in base_catalog.engines.items() for rel in family.releases
    ]
    max_workers = max(1, min(int(workers), len(ordered_items) or 1))
    if max_workers == 1:
        resolved = [
            _discover_one_release(
                rel, selected=selected, no_download_hash=no_download_hash,
                fetch_json=fetch_json, hash_downloader=eff_downloader,
            )
            for _, rel in ordered_items
        ]
    else:
        with ThreadPoolExecutor(max_workers=max_workers) as pool:
            futures = [
                pool.submit(
                    _discover_one_release,
                    rel,
                    selected=selected,
                    no_download_hash=no_download_hash,
                    fetch_json=fetch_json,
                    hash_downloader=eff_downloader,
                )
                for _, rel in ordered_items
            ]
            resolved = [fut.result() for fut in futures]

    grouped: dict[str, list[ReleaseSpec]] = {fam_id: [] for fam_id in base_catalog.engines}
    diffs: list[TrackCandidateDiff] = []
    for (fam_id, _), (updated_rel, diff) in zip(ordered_items, resolved, strict=True):
        grouped[fam_id].append(updated_rel)
        if diff is not None:
            diffs.append(diff)

    new_engines: dict[str, EngineFamilySpec] = {
        fam_id: replace(family, releases=tuple(grouped[fam_id]))
        for fam_id, family in base_catalog.engines.items()
    }
    candidate = replace(base_catalog, generated_at=utc_now_iso(), engines=new_engines)
    return candidate, diffs


def collect_changed_targets(candidate: VerifiedCatalog, diffs: Sequence[TrackCandidateDiff]) -> list[str]:
    """Return sorted deduplicated required+optional targets across all changed tracks."""
    changed_tracks = {d.track for d in diffs if d.changed}
    targets: set[str] = set()
    for rel in candidate.all_releases():
        if rel.track in changed_tracks:
            targets.update(rel.verification.required_targets)
            targets.update(rel.verification.optional_targets)
    return sorted(targets)


def main(argv: Sequence[str] | None = None) -> int:
    p = argparse.ArgumentParser(description="Discover upstream candidate engine releases without modifying verified.json.")
    p.add_argument("--base", type=Path, default=DEFAULT_MANIFEST_PATH, help="Base engines/verified.json path")
    p.add_argument("--out-candidate", type=Path, required=True, help="Output candidate-verified.json path")
    p.add_argument("--out-diff", type=Path, default=None, help="Optional diff.json output path")
    p.add_argument("--track", action="append", default=[], help="Limit discovery to specific track(s)")
    p.add_argument("--cache-dir", type=Path, default=None, help="Optional persistent cache dir for hashed source downloads")
    p.add_argument("--workers", type=int, default=6, help="Parallel upstream probe workers (default 6)")
    p.add_argument("--no-download-hash", action="store_true", help="Skip streaming downloads when API omits digest")
    args = p.parse_args(list(argv) if argv is not None else None)

    base_path = args.base.resolve()
    out_path = args.out_candidate.resolve()
    if out_path == base_path:
        print("error: --out-candidate must not overwrite --base", file=sys.stderr)
        return 1

    base_catalog = load_catalog(base_path)
    cache_dir = args.cache_dir.expanduser().resolve() if args.cache_dir is not None else None
    candidate, diffs = discover_candidates(
        base_catalog,
        tracks=args.track,
        no_download_hash=bool(args.no_download_hash),
        cache_dir=cache_dir,
        workers=max(1, int(args.workers)),
    )
    out_path.parent.mkdir(parents=True, exist_ok=True)
    out_path.write_text(json.dumps(candidate.to_dict(), indent=2, ensure_ascii=False) + "\n", encoding="utf-8")

    changed_tracks = [d.track for d in diffs if d.changed]
    diff_doc: dict[str, JsonData] = {
        "generated_at": utc_now_iso(),
        "base": str(base_path),
        "candidate": str(out_path),
        "changed_count": len(changed_tracks),
        "changed_tracks": list(changed_tracks),
        "changed_targets": list(collect_changed_targets(candidate, diffs)),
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
