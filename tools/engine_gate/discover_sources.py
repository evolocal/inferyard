"""Per-upstream-kind release discovery handlers for GitHub Releases, PyPI, and paired wheels."""

from __future__ import annotations

import fnmatch
import os
import re
from collections.abc import Callable
from dataclasses import replace

from .manifest import get_driver_manifest
from .models import (
    ArtifactSpec,
    BuildSpec,
    JsonData,
    ManagedVenvSpec,
    ReleaseSpec,
    TrackCandidateDiff,
    VerificationSpec,
    utc_now_iso,
)

type JsonFetcher = Callable[[str, dict[str, str]], JsonData]
type HashDownloader = Callable[[str, dict[str, str]], tuple[str, int]]

_SHA256_HEX_RE = re.compile(r"^[0-9a-f]{64}$")
_CUDA_VER_RE = re.compile(r"cuda\s+(\d+\.\d+)", re.IGNORECASE)
_MACOSX_VER_RE = re.compile(r"macosx_(\d+)_(\d+)_arm64")


def github_headers() -> dict[str, str]:
    headers = {"Accept": "application/vnd.github+json", "User-Agent": "inferyard-engine-gate/1.0"}
    if token := os.environ.get("GITHUB_TOKEN", "").strip():
        headers["Authorization"] = f"Bearer {token}"
    return headers


def _extract_github_digest(asset: dict[str, JsonData]) -> str:
    raw = asset.get("digest")
    if isinstance(raw, str):
        val = raw.strip().lower().removeprefix("sha256:")
        if _SHA256_HEX_RE.fullmatch(val):
            return val
    return ""


_PUBLIC_DOWNLOAD_HEADERS: dict[str, str] = {"User-Agent": "inferyard-engine-gate/1.0"}


def _resolve_asset_hash_and_size(
    asset: dict[str, JsonData], *, no_download_hash: bool, hash_downloader: HashDownloader, headers: dict[str, str]
) -> tuple[str, int] | None:
    url = str(asset.get("browser_download_url") or "").strip()
    size_raw = asset.get("size")
    size = int(size_raw) if isinstance(size_raw, int) and not isinstance(size_raw, bool) and size_raw > 0 else 0
    if (digest := _extract_github_digest(asset)) and size > 0:
        return digest, size
    if no_download_hash or not url:
        return None
    dl_sha, dl_size = hash_downloader(url, _PUBLIC_DOWNLOAD_HEADERS)
    return (dl_sha.lower(), dl_size) if (_SHA256_HEX_RE.fullmatch(dl_sha.lower()) and dl_size > 0) else None


def _cuda_token(build: BuildSpec) -> str:
    m = _CUDA_VER_RE.search(build.variant)
    return m.group(1) if m is not None else "*"


def _asset_pattern(track: str, build: BuildSpec) -> str:
    plat, backend = build.platform, build.backend
    if track == "llama-cpp-upstream":
        return {
            ("darwin/arm64", "metal"): "llama-*-bin-macos-arm64.tar.gz",
            ("darwin/amd64", "cpu"): "llama-*-bin-macos-x64.tar.gz",
            ("linux/amd64", "cpu"): "llama-*-bin-ubuntu-x64.tar.gz",
            ("linux/amd64", "cuda"): f"llama-*-bin-ubuntu-cuda-{_cuda_token(build)}-x64.tar.gz",
            ("linux/arm64", "cpu"): "llama-*-bin-ubuntu-arm64.tar.gz",
            ("windows/amd64", "cpu"): "llama-*-bin-win-cpu-x64.zip",
        }.get((plat, backend), "")
    if track == "llama-cpp-prism":
        return {
            ("darwin/arm64", "metal"): "llama-*-bin-macos-arm64.tar.gz",
            ("darwin/amd64", "cpu"): "llama-*-bin-macos-x64.tar.gz",
            ("linux/amd64", "cpu"): "llama-*-bin-ubuntu-x64.tar.gz",
            ("linux/amd64", "cuda"): f"llama-*-bin-linux-cuda-{_cuda_token(build)}-x64.tar.gz",
            ("linux/arm64", "cpu"): "llama-*-bin-ubuntu-arm64.tar.gz",
        }.get((plat, backend), "")
    if track == "strata":
        return {
            "darwin/arm64": "strata-control-*-macos-arm64.tar.gz",
            "linux/amd64": "strata-control-*-linux-x86_64.tar.gz",
            "windows/amd64": "strata-control-*-windows-x86_64.zip",
        }.get(plat, "")
    if track == "polystrata":
        return {
            "darwin/arm64": "strata-poly-macos-arm64-*.tar.gz",
            "linux/amd64": "strata-poly-linux-x64-cuda*.tar.gz",
            "windows/amd64": "strata-poly-windows-x64-*.zip",
        }.get(plat, "")
    if track == "splash":
        return {"darwin/arm64": "splash-*-arm64-macos*.tar.gz"}.get(plat, "")
    if track == "ninfer" and build.gpu_series:
        if build.gpu_series == "50":
            return "ninfer-windows-x64-cuda13.4-sm75-80-86-89-120a-*.7z.001"
        return "ninfer-windows-x64-cuda12.9-sm60-61-70-75-80-86-89-*.7z.001"
    return ""


def _matches_asset_pattern(name: str, pattern: str) -> bool:
    if not pattern:
        return False
    lower = name.lower()
    if lower.endswith((".sha256", ".bottle.tar.gz", ".dmg")):
        return False
    return fnmatch.fnmatchcase(name, pattern)


def _pick_github_release(releases: JsonData, *, allow_prerelease: bool, require_assets: bool = True) -> dict[str, JsonData] | None:
    if not isinstance(releases, list):
        return None
    for item in releases:
        if not isinstance(item, dict) or item.get("draft") is True:
            continue
        if not allow_prerelease and item.get("prerelease") is True:
            continue
        if require_assets and not (isinstance(item.get("assets"), list) and item["assets"]):
            continue
        if isinstance(item.get("tag_name"), str) and item["tag_name"].strip():
            return item
    return None


def _pending_verification(ver: VerificationSpec) -> VerificationSpec:
    return VerificationSpec("pending", utc_now_iso(), ver.required_targets, ver.optional_targets, ())


def discover_github_release(
    rel: ReleaseSpec, *, fetch_json: JsonFetcher, hash_downloader: HashDownloader, no_download_hash: bool
) -> tuple[ReleaseSpec, TrackCandidateDiff]:
    headers = github_headers()
    latest = _pick_github_release(
        fetch_json(f"https://api.github.com/repos/{rel.upstream.repo}/releases?per_page=20", headers),
        allow_prerelease=rel.upstream.allow_prerelease,
    )
    if latest is None:
        return rel, TrackCandidateDiff(rel.track, rel.family, rel.version, rel.version, False, "no matching release")
    tag = str(latest["tag_name"]).strip()
    if tag in {rel.version, rel.revision}:
        return rel, TrackCandidateDiff(rel.track, rel.family, rel.version, rel.version, False, "up to date")

    raw_assets = latest.get("assets")
    assets = [a for a in raw_assets if isinstance(a, dict)] if isinstance(raw_assets, list) else []
    driver = get_driver_manifest().get(rel.family)
    tag_prefix = driver.version_tag_prefix if driver is not None else ""
    new_version = tag.removeprefix(tag_prefix) if tag_prefix else tag
    new_rel_id = f"{rel.family}-{new_version}" if rel.track == rel.family else f"{rel.track}-{new_version}"
    new_builds: list[BuildSpec] = []
    added_assets: list[str] = []

    for build in rel.builds:
        pattern = _asset_pattern(rel.track, build)
        matched = next((a for a in assets if isinstance(a.get("name"), str) and _matches_asset_pattern(a["name"], pattern)), None)
        if matched is None:
            if not build.auto_install:
                continue
            return rel, TrackCandidateDiff(rel.track, rel.family, rel.version, new_version, False, f"missing asset matching {pattern!r} for {build.id}")
        resolved = _resolve_asset_hash_and_size(matched, no_download_hash=no_download_hash, hash_downloader=hash_downloader, headers=headers)
        if resolved is None:
            return rel, TrackCandidateDiff(rel.track, rel.family, rel.version, new_version, False, f"missing sha256 digest for {matched.get('name')}")
        fname, dl_url = str(matched["name"]), str(matched["browser_download_url"])
        art0 = build.artifacts[0]
        art_label = art0.label.replace(rel.version, new_version) if art0.label and rel.version in art0.label else art0.label
        updated_art = replace(art0, release_id=new_rel_id, label=art_label, version=new_version, filename=fname, url=dl_url, sha256=resolved[0], bytes=resolved[1])
        feed_url = (
            f"https://github.com/{rel.upstream.repo}/releases/download/{tag}/{build.feed_url.rsplit('/', 1)[-1]}"
            if build.feed_url
            else ""
        )
        title = build.title.replace(rel.version, new_version) if build.title and rel.version in build.title else build.title
        new_builds.append(replace(build, title=title, artifacts=(updated_art,), feed_url=feed_url))
        added_assets.append(fname)
    if not new_builds:
        return rel, TrackCandidateDiff(rel.track, rel.family, rel.version, new_version, False, "no matching release assets")

    new_source = rel.source
    if rel.source is not None:
        if no_download_hash:
            return rel, TrackCandidateDiff(rel.track, rel.family, rel.version, new_version, False, "source archive hash requires download")
        src_url = f"https://github.com/{rel.upstream.repo}/archive/refs/tags/{tag}.tar.gz"
        src_sha, src_bytes = hash_downloader(src_url, _PUBLIC_DOWNLOAD_HEADERS)
        src_label = rel.source.label.replace(rel.version, new_version) if rel.source.label and rel.version in rel.source.label else rel.source.label
        new_source = replace(rel.source, release_id=new_rel_id, label=src_label, version=new_version, filename=f"{tag}.tar.gz", url=src_url, sha256=src_sha.lower(), bytes=src_bytes, commit="")
        added_assets.append(f"{tag}.tar.gz")

    feed_base = f"https://github.com/{rel.upstream.repo}/releases/download/{tag}" if rel.feed_base_url else ""
    updated = replace(
        rel, id=new_rel_id, version=new_version, revision=tag,
        release_url=f"https://github.com/{rel.upstream.repo}/releases/tag/{tag}",
        feed_base_url=feed_base, source=new_source, verification=_pending_verification(rel.verification), builds=tuple(new_builds),
    )
    return updated, TrackCandidateDiff(rel.track, rel.family, rel.version, new_version, True, f"github_release {tag}", tuple(added_assets))


def _macos_wheel_sort_key(wheel: dict[str, JsonData]) -> tuple[int, int, str]:
    fname = str(wheel.get("filename") or "")
    m = _MACOSX_VER_RE.search(fname)
    if m is not None:
        return int(m.group(1)), int(m.group(2)), fname
    return 999, 999, fname


def _select_pypi_wheel(urls: list[dict[str, JsonData]], pkg: str) -> dict[str, JsonData] | None:
    wheels = [u for u in urls if isinstance(u.get("filename"), str) and str(u["filename"]).endswith(".whl")]
    if pkg == "mlx":
        arm = [w for w in wheels if "cp312" in str(w["filename"]) and "macosx" in str(w["filename"]) and "arm64" in str(w["filename"])]
        return min(arm, key=_macos_wheel_sort_key) if arm else None
    return next((w for w in wheels if str(w["filename"]).endswith("py3-none-any.whl")), wheels[0] if wheels else None)


def discover_pypi_package(rel: ReleaseSpec, *, fetch_json: JsonFetcher) -> tuple[ReleaseSpec, TrackCandidateDiff]:
    headers = {"User-Agent": "inferyard-engine-gate/1.0"}
    fetched: dict[str, tuple[str, dict[str, JsonData]]] = {}
    for pkg in (rel.upstream.package, *rel.upstream.companions):
        doc = fetch_json(f"https://pypi.org/pypi/{pkg}/json", headers)
        if not isinstance(doc, dict) or not isinstance(doc.get("info"), dict) or not isinstance(doc.get("urls"), list):
            return rel, TrackCandidateDiff(rel.track, rel.family, rel.version, rel.version, False, f"incomplete PyPI payload for {pkg}")
        ver = str(doc["info"].get("version") or "").strip()
        wheel = _select_pypi_wheel([u for u in doc["urls"] if isinstance(u, dict)], pkg)
        if not ver or wheel is None:
            return rel, TrackCandidateDiff(rel.track, rel.family, rel.version, rel.version, False, f"no suitable wheel for {pkg}=={ver}")
        fetched[pkg] = (ver, wheel)

    main_ver, build = fetched[rel.upstream.package][0], rel.builds[0]
    new_arts: list[ArtifactSpec] = []
    added_assets: list[str] = []
    any_changed = main_ver != rel.version
    for art in build.artifacts:
        pkg_key = art.label.strip().lower()
        if pkg_key not in fetched:
            new_arts.append(art)
            continue
        ver, whl = fetched[pkg_key]
        digests = whl.get("digests")
        sha = str(digests.get("sha256") or "").lower() if isinstance(digests, dict) else ""
        size = int(whl["size"]) if isinstance(whl.get("size"), int) else 0
        url, fname = str(whl.get("url") or ""), str(whl.get("filename") or "")
        if not _SHA256_HEX_RE.fullmatch(sha) or size <= 0 or not url:
            return rel, TrackCandidateDiff(rel.track, rel.family, rel.version, main_ver, False, f"invalid wheel digest for {pkg_key}")
        if sha != art.sha256 or ver != art.version:
            any_changed = True
            added_assets.append(fname)
        new_arts.append(replace(art, release_id=f"{pkg_key}-{ver}", version=ver, filename=fname, url=url, sha256=sha, bytes=size))

    if not any_changed:
        return rel, TrackCandidateDiff(rel.track, rel.family, rel.version, rel.version, False, "up to date")

    mv = build.managed_venv
    vlm_ver = fetched["mlx-vlm"][0] if "mlx-vlm" in fetched else (mv.min_mlx_vlm_version if mv else "")
    new_mv = replace(mv, min_mlx_vlm_version=vlm_ver) if mv is not None else None
    updated = replace(
        rel, id=f"{rel.family}-{main_ver}", version=main_ver, revision=main_ver,
        release_url=f"https://pypi.org/project/{rel.upstream.package}/{main_ver}/",
        verification=_pending_verification(rel.verification),
        builds=(replace(build, artifacts=tuple(new_arts), managed_venv=new_mv),),
    )
    return updated, TrackCandidateDiff(rel.track, rel.family, rel.version, main_ver, True, "pypi_package", tuple(added_assets))


def discover_paired_wheels(
    rel: ReleaseSpec, *, fetch_json: JsonFetcher, hash_downloader: HashDownloader, no_download_hash: bool
) -> tuple[ReleaseSpec, TrackCandidateDiff]:
    headers = github_headers()
    main_raw = fetch_json(f"https://api.github.com/repos/{rel.upstream.repo}/releases?per_page=20", headers)
    comp_raw = fetch_json(f"https://api.github.com/repos/{rel.upstream.companion_repo}/releases?per_page=20", headers)
    if not isinstance(main_raw, list) or not isinstance(comp_raw, list):
        return rel, TrackCandidateDiff(rel.track, rel.family, rel.version, rel.version, False, "invalid GitHub response")

    def _index(items: list[JsonData]) -> dict[str, tuple[str, dict[str, JsonData]]]:
        indexed: dict[str, tuple[str, dict[str, JsonData]]] = {}
        for item in items:
            if not isinstance(item, dict) or item.get("draft") is True or (not rel.upstream.allow_prerelease and item.get("prerelease") is True):
                continue
            tag = str(item.get("tag_name") or "").strip()
            ver = tag.lstrip("v")
            assets = item.get("assets")
            if not ver or not isinstance(assets, list):
                continue
            whl = next(
                (a for a in assets if isinstance(a, dict) and isinstance(a.get("name"), str)
                 and "cp312" in a["name"] and "macosx" in a["name"] and "arm64" in a["name"] and a["name"].endswith(".whl")),
                None,
            )
            if whl is not None and ver not in indexed:
                indexed[ver] = (tag, whl)
        return indexed

    main_idx, comp_idx = _index(main_raw), _index(comp_raw)
    chosen_ver = next((v for v in main_idx if v in comp_idx), None)
    if chosen_ver is None:
        return rel, TrackCandidateDiff(rel.track, rel.family, rel.version, rel.version, False, "no matching paired cp312 wheel version")
    if chosen_ver == rel.version:
        return rel, TrackCandidateDiff(rel.track, rel.family, rel.version, rel.version, False, "up to date")

    main_tag, main_whl = main_idx[chosen_ver]
    _, comp_whl = comp_idx[chosen_ver]
    res_main = _resolve_asset_hash_and_size(main_whl, no_download_hash=no_download_hash, hash_downloader=hash_downloader, headers=headers)
    res_comp = _resolve_asset_hash_and_size(comp_whl, no_download_hash=no_download_hash, hash_downloader=hash_downloader, headers=headers)
    if res_main is None or res_comp is None:
        return rel, TrackCandidateDiff(rel.track, rel.family, rel.version, chosen_ver, False, "missing paired wheel digest")

    new_rel_id = f"{rel.family}-{chosen_ver}"
    new_builds: list[BuildSpec] = []
    for build in rel.builds:
        if build.platform == "darwin/arm64" and len(build.artifacts) >= 2:
            a0 = replace(build.artifacts[0], release_id=new_rel_id, version=main_tag, filename=str(main_whl["name"]), url=str(main_whl["browser_download_url"]), sha256=res_main[0], bytes=res_main[1])
            a1 = replace(build.artifacts[1], release_id=new_rel_id, version=chosen_ver, filename=str(comp_whl["name"]), url=str(comp_whl["browser_download_url"]), sha256=res_comp[0], bytes=res_comp[1])
            new_builds.append(replace(build, artifacts=(a0, a1)))
        elif build.platform == "linux/amd64" and build.managed_venv is not None:
            driver = get_driver_manifest().get(rel.family)
            pkg_name = rel.upstream.package or (driver.venv_package if driver is not None and driver.venv_package else rel.family)
            new_builds.append(replace(build, managed_venv=ManagedVenvSpec(build.managed_venv.python, (f"{pkg_name}=={chosen_ver}",), build.managed_venv.companion_packages)))
        else:
            new_builds.append(build)

    updated = replace(
        rel, id=new_rel_id, version=chosen_ver, revision=chosen_ver,
        release_url=f"https://github.com/{rel.upstream.repo}/releases/tag/{main_tag}",
        verification=_pending_verification(rel.verification), builds=tuple(new_builds),
    )
    return updated, TrackCandidateDiff(rel.track, rel.family, rel.version, chosen_ver, True, "github_paired_wheels", (str(main_whl["name"]), str(comp_whl["name"])))


def discover_github_wheel(
    rel: ReleaseSpec, *, fetch_json: JsonFetcher, hash_downloader: HashDownloader, no_download_hash: bool
) -> tuple[ReleaseSpec, TrackCandidateDiff]:
    headers = github_headers()
    latest = _pick_github_release(
        fetch_json(f"https://api.github.com/repos/{rel.upstream.repo}/releases?per_page=20", headers),
        allow_prerelease=rel.upstream.allow_prerelease,
    )
    if latest is None:
        return rel, TrackCandidateDiff(rel.track, rel.family, rel.version, rel.version, False, "no matching release")
    tag = str(latest["tag_name"]).strip()
    ver = tag.lstrip("v")
    if ver == rel.version or tag == rel.revision:
        return rel, TrackCandidateDiff(rel.track, rel.family, rel.version, rel.version, False, "up to date")

    raw_assets = latest.get("assets")
    assets = [a for a in raw_assets if isinstance(a, dict)] if isinstance(raw_assets, list) else []
    whl = next(
        (a for a in assets if isinstance(a.get("name"), str) and "cp312" in a["name"] and "macosx" in a["name"] and a["name"].endswith(".whl")),
        None,
    )
    if whl is None:
        return rel, TrackCandidateDiff(rel.track, rel.family, rel.version, ver, False, "no cp312 macOS wheel found")
    resolved = _resolve_asset_hash_and_size(whl, no_download_hash=no_download_hash, hash_downloader=hash_downloader, headers=headers)
    if resolved is None:
        return rel, TrackCandidateDiff(rel.track, rel.family, rel.version, ver, False, "missing wheel digest")

    new_rel_id, build = f"{rel.family}-{ver}", rel.builds[0]
    new_art = replace(build.artifacts[0], release_id=new_rel_id, version=ver, filename=str(whl["name"]), url=str(whl["browser_download_url"]), sha256=resolved[0], bytes=resolved[1])
    updated = replace(
        rel, id=new_rel_id, version=ver, revision=ver,
        release_url=f"https://github.com/{rel.upstream.repo}/releases/tag/{tag}",
        verification=_pending_verification(rel.verification), builds=(replace(build, artifacts=(new_art,)),),
    )
    return updated, TrackCandidateDiff(rel.track, rel.family, rel.version, ver, True, "github_wheel", (str(whl["name"]),))
