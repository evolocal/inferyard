#!/usr/bin/env python3
"""Sync publishing-organization avatars from Hugging Face / ModelScope into static PNG assets.

Reads models/catalog.json, skips publishers already covered by hand-crafted official SVGs
in studio/internal/pages/model_identity.go, fetches custom uploaded avatars (skipping
default identicons), normalizes them to 96x96 square PNGs, and writes deterministic
manifest.json files for InferYard Studio (and optionally the EvoLocal website repo).
"""

from __future__ import annotations

import argparse
import importlib
import io
import json
import pathlib
import re
import shutil
import subprocess
import sys
import urllib.error
import urllib.parse
import urllib.request
from collections.abc import Callable
from dataclasses import dataclass, field
from typing import TypedDict

DEFAULT_AVATAR_SIZE = 96
MAX_IMAGE_BYTES = 5 * 1024 * 1024
HTTP_TIMEOUT_SECONDS = 15
USER_AGENT = "inferyard-org-avatar-sync/1.0"

# Known upstream Hugging Face organization handles for catalog model publishers
# that only appear via third-party quantization repos (no first-party hf.repo).
EXTRA_HF_OWNERS: dict[str, str] = {
    "thinking machines lab": "thinkingmachines",
}

_SVG_ALIAS_RE = re.compile(r'add\(\s*"[^"]+"\s*,\s*(?:true|false)\s*,\s*"([^"]+)"\s*\)')
_HF_DEFAULT_AVATAR_RE = re.compile(r"^https?://huggingface\.co/avatars/[0-9a-f]+\.svg(?:\?.*)?$", re.I)


def slugify_org(name: str) -> str:
    slug = re.sub(r"[^a-z0-9]+", "-", name.strip().lower()).strip("-")
    return slug or "org"


def parse_builtin_svg_aliases(model_identity_go: pathlib.Path) -> set[str]:
    text = model_identity_go.read_text(encoding="utf-8")
    aliases: set[str] = set()
    for match in _SVG_ALIAS_RE.finditer(text):
        for alias in match.group(1).split("|"):
            clean = alias.strip().lower()
            if clean:
                aliases.add(clean)
    return aliases


class ArtifactHostSpec(TypedDict, total=False):
    repo: str


class ArtifactSourcesSpec(TypedDict, total=False):
    hf: ArtifactHostSpec
    ms: ArtifactHostSpec


class CatalogArtifactSpec(TypedDict, total=False):
    publisher: str
    sources: ArtifactSourcesSpec


class CatalogModelSpec(TypedDict, total=False):
    publisher: str
    artifacts: list[CatalogArtifactSpec]


class CatalogDocument(TypedDict, total=False):
    models: list[CatalogModelSpec]


@dataclass
class _PublisherOwners:
    name: str
    hf: set[str] = field(default_factory=set)
    ms: set[str] = field(default_factory=set)


def collect_catalog_publishers(
    catalog_doc: CatalogDocument,
    builtin_aliases: set[str],
) -> dict[str, dict[str, list[str]]]:
    """Return missing publishers mapped to sorted unique hf/ms repo owners."""
    by_key: dict[str, _PublisherOwners] = {}

    def ensure_pub(name: str) -> _PublisherOwners | None:
        clean = name.strip()
        low = clean.lower()
        if not low or low == "community" or low in builtin_aliases:
            return None
        entry = by_key.get(low)
        if entry is None:
            entry = _PublisherOwners(name=clean)
            by_key[low] = entry
        return entry

    for model in catalog_doc.get("models", []):
        mp = str(model.get("publisher") or "").strip()
        ensure_pub(mp)
        for art in model.get("artifacts", []):
            ap = str(art.get("publisher") or "").strip() or mp
            entry = ensure_pub(ap)
            if entry is None:
                continue
            sources = art.get("sources") or {}
            hf_repo = str((sources.get("hf") or {}).get("repo") or "").strip()
            ms_repo = str((sources.get("ms") or {}).get("repo") or "").strip()
            if "/" in hf_repo:
                owner = hf_repo.split("/", 1)[0].strip()
                if owner:
                    entry.hf.add(owner)
            if "/" in ms_repo:
                owner = ms_repo.split("/", 1)[0].strip()
                if owner:
                    entry.ms.add(owner)

    result: dict[str, dict[str, list[str]]] = {}
    for low in sorted(by_key):
        entry = by_key[low]
        hf_owners = sorted(entry.hf, key=str.lower)
        ms_owners = sorted(entry.ms, key=str.lower)
        if any(o.lower() in builtin_aliases for o in hf_owners + ms_owners):
            continue
        extra = EXTRA_HF_OWNERS.get(low)
        if extra and all(o.lower() != extra.lower() for o in hf_owners):
            hf_owners.append(extra)
        result[entry.name] = {"hf": hf_owners, "ms": ms_owners}
    return result


def is_default_avatar_url(url: str) -> bool:
    clean = url.strip()
    if not clean:
        return True
    if _HF_DEFAULT_AVATAR_RE.match(clean):
        return True
    lower = clean.lower()
    if "default_avatar" in lower or "default-avatar" in lower:
        return True
    return False


def http_get_bytes(url: str, timeout: int = HTTP_TIMEOUT_SECONDS) -> bytes:
    req = urllib.request.Request(url, headers={"User-Agent": USER_AGENT})
    with urllib.request.urlopen(req, timeout=timeout) as resp:
        data = resp.read(MAX_IMAGE_BYTES + 1)
        if len(data) > MAX_IMAGE_BYTES:
            raise ValueError(f"image exceeds {MAX_IMAGE_BYTES} bytes: {url}")
        return data


def _is_not_found_error(exc: BaseException) -> bool:
    return isinstance(exc, urllib.error.HTTPError) and exc.code in (404, 410)


def resolve_hf_avatar_url(
    owner: str,
    fetch_fn: Callable[[str], bytes] = http_get_bytes,
) -> tuple[str | None, str | None]:
    """Return (custom_avatar_url, fatal_fetch_error)."""
    quoted = urllib.parse.quote(owner, safe="")
    found_definitive = False
    last_err: str | None = None
    for kind in ("organizations", "users"):
        api_url = f"https://huggingface.co/api/{kind}/{quoted}/avatar"
        try:
            payload = json.loads(fetch_fn(api_url).decode("utf-8"))
        except (urllib.error.URLError, TimeoutError, ValueError, OSError) as exc:
            if not _is_not_found_error(exc):
                last_err = f"{api_url}: {exc}"
            continue
        found_definitive = True
        avatar_url = str(payload.get("avatarUrl") or "").strip()
        if avatar_url and not is_default_avatar_url(avatar_url):
            return avatar_url, None
    return None, (None if found_definitive else last_err)


def resolve_ms_avatar_url(
    owner: str,
    fetch_fn: Callable[[str], bytes] = http_get_bytes,
) -> tuple[str | None, str | None]:
    """Return (custom_avatar_url, fatal_fetch_error)."""
    quoted = urllib.parse.quote(owner, safe="")
    api_url = f"https://modelscope.cn/api/v1/users/{quoted}"
    try:
        payload = json.loads(fetch_fn(api_url).decode("utf-8"))
    except (urllib.error.URLError, TimeoutError, ValueError, OSError) as exc:
        if _is_not_found_error(exc):
            return None, None
        return None, f"{api_url}: {exc}"
    data = payload.get("Data") if isinstance(payload, dict) else None
    avatar_url = str((data or {}).get("Avatar") or "").strip() if isinstance(data, dict) else ""
    if avatar_url and not is_default_avatar_url(avatar_url):
        return avatar_url, None
    return None, None


def resolve_org_avatar_url(
    hf_owners: list[str],
    ms_owners: list[str],
    fetch_fn: Callable[[str], bytes] = http_get_bytes,
) -> tuple[str | None, str, str | None]:
    last_err: str | None = None
    for owner in hf_owners:
        url, err = resolve_hf_avatar_url(owner, fetch_fn=fetch_fn)
        if url:
            return url, f"hf:{owner}", None
        if err:
            last_err = err
    for owner in ms_owners:
        url, err = resolve_ms_avatar_url(owner, fetch_fn=fetch_fn)
        if url:
            return url, f"ms:{owner}", None
        if err:
            last_err = err
    return None, "", last_err


def _normalize_with_pillow(raw: bytes, size: int) -> bytes:
    pil_image = importlib.import_module("PIL.Image")
    with pil_image.open(io.BytesIO(raw)) as img:
        rgba = img.convert("RGBA")
        w, h = rgba.size
        side = min(w, h)
        left = (w - side) // 2
        top = (h - side) // 2
        cropped = rgba.crop((left, top, left + side, top + side))
        resampling = getattr(pil_image, "Resampling", pil_image).LANCZOS

        # Composite transparent-background marks onto a contrasting opaque canvas
        # so dark transparent logos (e.g. PrismML) remain crisp in Dark Mode too.
        alpha_min, _ = cropped.getchannel("A").getextrema()
        if alpha_min < 250:
            get_pixels = getattr(cropped, "get_flattened_data", cropped.getdata)
            pixels = list(get_pixels())
            opaque = [px for px in pixels if px[3] >= 128]
            avg_luma = (
                sum(0.299 * r + 0.587 * g + 0.114 * b for r, g, b, _ in opaque) / len(opaque)
                if opaque
                else 0.0
            )
            bg = (255, 255, 255, 255) if avg_luma < 140 else (24, 24, 27, 255)
            bbox = cropped.getbbox()
            touches_edge = bbox is not None and (
                bbox[0] <= 2 or bbox[1] <= 2 or bbox[2] >= side - 2 or bbox[3] >= side - 2
            )
            pad = max(4, size // 10) if touches_edge else 0
            inner = size - pad * 2
            fg = cropped.resize((inner, inner), resampling)
            canvas = pil_image.new("RGBA", (size, size), bg)
            canvas.alpha_composite(fg, (pad, pad))
            resized = canvas
        else:
            resized = cropped.resize((size, size), resampling)

        out = io.BytesIO()
        resized.save(out, format="PNG", optimize=True)
        return out.getvalue()


def normalize_png_bytes(raw: bytes, size: int = DEFAULT_AVATAR_SIZE) -> bytes:
    """Center-crop to square and encode as an optimized opaque-backed RGBA PNG via Pillow."""
    try:
        return _normalize_with_pillow(raw, size)
    except ModuleNotFoundError:
        pass

    uv_bin = shutil.which("uv")
    if uv_bin:
        proc = subprocess.run(
            [
                uv_bin,
                "run",
                "--with",
                "pillow",
                "python",
                str(pathlib.Path(__file__).resolve()),
                "--normalize-stdin",
                str(size),
            ],
            input=raw,
            check=True,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
        )
        return proc.stdout

    raise RuntimeError(
        "Pillow is required to normalize avatar PNGs; run via: uv run --with pillow python tools/sync_org_avatars.py"
    )


def write_avatar_outputs(
    out_dir: pathlib.Path,
    manifest_path: pathlib.Path,
    files: dict[str, bytes],
    aliases: dict[str, str],
) -> None:
    out_dir.mkdir(parents=True, exist_ok=True)
    manifest_path.parent.mkdir(parents=True, exist_ok=True)

    for filename, content in sorted(files.items()):
        target = out_dir / filename
        if not target.exists() or target.read_bytes() != content:
            target.write_bytes(content)

    for existing in sorted(out_dir.glob("*.png")):
        if existing.name not in files:
            existing.unlink()

    manifest = {"aliases": {k: aliases[k] for k in sorted(aliases)}}
    manifest_path.write_text(
        json.dumps(manifest, indent=2, ensure_ascii=False) + "\n",
        encoding="utf-8",
    )


def verify_manifest_dir(out_dir: pathlib.Path, manifest_path: pathlib.Path) -> list[str]:
    errors: list[str] = []
    if not manifest_path.exists():
        return [f"missing manifest: {manifest_path}"]
    data = json.loads(manifest_path.read_text(encoding="utf-8"))
    aliases = data.get("aliases")
    if not isinstance(aliases, dict):
        return [f"invalid aliases object in {manifest_path}"]
    referenced: set[str] = set()
    for alias, filename in aliases.items():
        if not isinstance(alias, str) or alias != alias.strip().lower() or not alias:
            errors.append(f"invalid alias key {alias!r} in {manifest_path}")
        if not isinstance(filename, str) or not filename.endswith(".png") or "/" in filename:
            errors.append(f"invalid filename {filename!r} for alias {alias!r}")
            continue
        referenced.add(filename)
        if not (out_dir / filename).is_file():
            errors.append(f"missing avatar file {out_dir / filename} for alias {alias!r}")
    for existing in sorted(out_dir.glob("*.png")):
        if existing.name not in referenced:
            errors.append(f"unreferenced avatar file {existing}")
    return errors


def sync_org_avatars(
    repo_root: pathlib.Path,
    website_dir: pathlib.Path | None,
    size: int = DEFAULT_AVATAR_SIZE,
    fetch_fn: Callable[[str], bytes] = http_get_bytes,
    normalize_fn: Callable[[bytes, int], bytes] = normalize_png_bytes,
) -> tuple[dict[str, str], list[str]]:
    catalog_path = repo_root / "models" / "catalog.json"
    identity_path = repo_root / "studio" / "internal" / "pages" / "model_identity.go"
    studio_out = repo_root / "studio" / "internal" / "pages" / "brand_icons" / "org_avatars"
    studio_manifest = studio_out / "manifest.json"

    catalog_doc = json.loads(catalog_path.read_text(encoding="utf-8"))
    builtin_aliases = parse_builtin_svg_aliases(identity_path)
    missing = collect_catalog_publishers(catalog_doc, builtin_aliases)

    files: dict[str, bytes] = {}
    aliases: dict[str, str] = {}
    skipped: list[str] = []
    failures: list[str] = []

    for pub, owners in missing.items():
        avatar_url, source, err = resolve_org_avatar_url(
            owners["hf"], owners["ms"], fetch_fn=fetch_fn
        )
        if err:
            failures.append(f"{pub} ({err})")
            continue
        if not avatar_url:
            skipped.append(pub)
            continue
        try:
            raw = fetch_fn(avatar_url)
        except (urllib.error.URLError, TimeoutError, ValueError, OSError) as exc:
            failures.append(f"{pub} ({avatar_url}: {exc})")
            continue
        png = normalize_fn(raw, size)
        filename = f"{slugify_org(pub)}.png"
        files[filename] = png
        for alias in [pub, *owners["hf"], *owners["ms"]]:
            clean = alias.strip().lower()
            if clean and clean not in builtin_aliases:
                aliases[clean] = filename
        print(f"synced {pub:28s} -> {filename:28s} ({len(png):5d} B, {source})")

    if failures:
        raise RuntimeError(
            "aborted avatar sync before writing due to fetch errors: " + "; ".join(failures)
        )

    write_avatar_outputs(studio_out, studio_manifest, files, aliases)
    if website_dir is not None:
        web_out = website_dir / "public" / "images" / "orgs" / "avatars"
        web_manifest = website_dir / "src" / "modules" / "community" / "org-avatars-manifest.json"
        write_avatar_outputs(web_out, web_manifest, files, aliases)

    return aliases, skipped


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--repo-root",
        type=pathlib.Path,
        default=pathlib.Path(__file__).resolve().parent.parent,
        help="Path to the inferyard repository root",
    )
    parser.add_argument(
        "--website-dir",
        type=pathlib.Path,
        default=None,
        help="Optional path to the paired evolocal/website checkout to sync in parallel",
    )
    parser.add_argument(
        "--size",
        type=int,
        default=DEFAULT_AVATAR_SIZE,
        help="Output square PNG size in pixels (default: 96)",
    )
    parser.add_argument(
        "--check",
        action="store_true",
        help="Verify existing manifest and avatar files without network access",
    )
    parser.add_argument(
        "--normalize-stdin",
        type=int,
        default=None,
        help=argparse.SUPPRESS,
    )
    args = parser.parse_args(argv)

    if args.normalize_stdin is not None:
        sys.stdout.buffer.write(_normalize_with_pillow(sys.stdin.buffer.read(), args.normalize_stdin))
        return 0

    repo_root = args.repo_root.resolve()
    studio_out = repo_root / "studio" / "internal" / "pages" / "brand_icons" / "org_avatars"
    if args.check:
        errors = verify_manifest_dir(studio_out, studio_out / "manifest.json")
        if args.website_dir is not None:
            web_dir = args.website_dir.resolve()
            errors.extend(
                verify_manifest_dir(
                    web_dir / "public" / "images" / "orgs" / "avatars",
                    web_dir / "src" / "modules" / "community" / "org-avatars-manifest.json",
                )
            )
        if errors:
            for err in errors:
                print(f"ERROR: {err}", file=sys.stderr)
            return 1
        print("org avatar manifests verified cleanly")
        return 0

    website_dir = args.website_dir.resolve() if args.website_dir is not None else None
    try:
        aliases, skipped = sync_org_avatars(repo_root, website_dir, size=args.size)
    except RuntimeError as exc:
        print(f"ERROR: {exc}", file=sys.stderr)
        return 1
    print(f"\nSynced {len(set(aliases.values()))} avatars ({len(aliases)} aliases).")
    if skipped:
        print(f"Kept monogram fallback ({len(skipped)}): {', '.join(skipped)}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
