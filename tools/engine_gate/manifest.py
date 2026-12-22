"""Verified engine manifest parser, strict validator, and target build resolver."""

from __future__ import annotations

import json
import re
from pathlib import Path

from .host import (
    CommandRunner,
    check_host_lock,
    detect_host_capabilities,
    normalize_arch,
    normalize_os,
    parse_rtx_series,
    probe_nvidia_gpu,
)
from .models import (
    CANDIDATE_VERIFICATION_STATUSES,
    NINFER_MIN_VRAM_MIB,
    NINFER_RTX_SERIES,
    VALID_ACQUIRE_MODES,
    VALID_ARTIFACT_ROLES,
    VALID_BACKENDS,
    VALID_CHANNELS,
    VALID_UPSTREAM_KINDS,
    VALID_VERIFICATION_STATUSES,
    ArtifactSpec,
    Attestation,
    BuildSpec,
    EngineFamilySpec,
    HostCapabilities,
    JsonData,
    ManagedVenvSpec,
    ReleaseSpec,
    UpstreamSpec,
    VerificationSpec,
    VerifiedCatalog,
    split_target,
)

__all__ = [
    "CommandRunner",
    "ManifestError",
    "check_host_lock",
    "detect_host_capabilities",
    "find_builds_for_target",
    "load_catalog",
    "normalize_arch",
    "normalize_os",
    "parse_catalog",
    "parse_rtx_series",
    "probe_nvidia_gpu",
    "resolve_builds_for_host",
    "unsupported_reason",
]

_SHA256_RE = re.compile(r"^[0-9a-f]{64}$")
_URL_RE = re.compile(r"^https?://")


class ManifestError(ValueError):
    """Raised when an engines/verified.json catalog violates schema or invariants."""


def _req_str(obj: dict[str, JsonData], field: str, ctx: str, *, min_len: int = 1) -> str:
    val = obj.get(field)
    if not isinstance(val, str) or len(val.strip()) < min_len:
        raise ManifestError(f"{ctx}.{field} must be a non-empty string (min length {min_len})")
    return val.strip()


def _opt_str(obj: dict[str, JsonData], field: str, ctx: str) -> str:
    val = obj.get(field)
    if val is None:
        return ""
    if not isinstance(val, str):
        raise ManifestError(f"{ctx}.{field} must be a string")
    return val.strip()


def _req_bool(obj: dict[str, JsonData], field: str, ctx: str) -> bool:
    val = obj.get(field)
    if not isinstance(val, bool):
        raise ManifestError(f"{ctx}.{field} must be a boolean")
    return val


def _req_pos_int(obj: dict[str, JsonData], field: str, ctx: str) -> int:
    val = obj.get(field)
    if isinstance(val, bool) or not isinstance(val, int) or val <= 0:
        raise ManifestError(f"{ctx}.{field} must be a positive integer (got {val!r})")
    return val


def _req_str_list(obj: dict[str, JsonData], field: str, ctx: str, *, non_empty: bool = False) -> tuple[str, ...]:
    raw = obj.get(field)
    if raw is None and not non_empty:
        return ()
    if not isinstance(raw, list):
        raise ManifestError(f"{ctx}.{field} must be a list of strings")
    items: list[str] = []
    for idx, item in enumerate(raw):
        if not isinstance(item, str) or not item.strip():
            raise ManifestError(f"{ctx}.{field}[{idx}] must be a non-empty string")
        items.append(item.strip())
    if non_empty and not items:
        raise ManifestError(f"{ctx}.{field} must not be empty")
    return tuple(items)


def _parse_artifact(raw: JsonData, ctx: str) -> ArtifactSpec:
    if not isinstance(raw, dict):
        raise ManifestError(f"{ctx} must be a JSON object")
    role = _req_str(raw, "role", ctx)
    if role not in VALID_ARTIFACT_ROLES:
        raise ManifestError(f"{ctx}.role invalid: {role!r}")
    url = _req_str(raw, "url", ctx)
    if _URL_RE.match(url) is None:
        raise ManifestError(f"{ctx}.url must start with http:// or https://: {url!r}")
    sha256 = _req_str(raw, "sha256", ctx)
    if _SHA256_RE.fullmatch(sha256) is None:
        raise ManifestError(f"{ctx}.sha256 must be 64 lowercase hex chars: {sha256!r}")
    return ArtifactSpec(
        id=_req_str(raw, "id", ctx), family=_req_str(raw, "family", ctx),
        release_id=_req_str(raw, "release_id", ctx), platform=_req_str(raw, "platform", ctx),
        role=role, filename=_req_str(raw, "filename", ctx), url=url, sha256=sha256,
        bytes=_req_pos_int(raw, "bytes", ctx), tier2_mirror=_req_bool(raw, "tier2_mirror", ctx),
        label=_opt_str(raw, "label", ctx), version=_opt_str(raw, "version", ctx),
        commit=_opt_str(raw, "commit", ctx),
    )


def _parse_managed_venv(raw: JsonData, ctx: str) -> ManagedVenvSpec | None:
    if raw is None:
        return None
    if not isinstance(raw, dict):
        raise ManifestError(f"{ctx} must be a JSON object")
    return ManagedVenvSpec(
        python=_req_str(raw, "python", ctx),
        packages=_req_str_list(raw, "packages", ctx),
        companion_packages=_req_str_list(raw, "companion_packages", ctx),
        min_mlx_vlm_version=_opt_str(raw, "min_mlx_vlm_version", ctx),
    )


def _parse_upstream(raw: JsonData, ctx: str) -> UpstreamSpec:
    if not isinstance(raw, dict):
        raise ManifestError(f"{ctx} must be a JSON object")
    kind = _req_str(raw, "kind", ctx)
    if kind not in VALID_UPSTREAM_KINDS:
        raise ManifestError(f"{ctx}.kind invalid: {kind!r}")
    allow_pre = raw.get("allow_prerelease", False)
    if not isinstance(allow_pre, bool):
        raise ManifestError(f"{ctx}.allow_prerelease must be a boolean")
    return UpstreamSpec(
        kind=kind, repo=_opt_str(raw, "repo", ctx), companion_repo=_opt_str(raw, "companion_repo", ctx),
        package=_opt_str(raw, "package", ctx), companions=_req_str_list(raw, "companions", ctx),
        allow_prerelease=allow_pre,
    )


def _parse_verification(raw: JsonData, ctx: str, *, allow_candidate_status: bool) -> VerificationSpec:
    if not isinstance(raw, dict):
        raise ManifestError(f"{ctx} must be a JSON object")
    status = _req_str(raw, "status", ctx)
    allowed = CANDIDATE_VERIFICATION_STATUSES if allow_candidate_status else VALID_VERIFICATION_STATUSES
    if status not in allowed:
        raise ManifestError(f"{ctx}.status invalid: {status!r}")
    raw_atts = raw.get("attestations")
    if not isinstance(raw_atts, list):
        raise ManifestError(f"{ctx}.attestations must be a list")
    atts: list[Attestation] = []
    for idx, item in enumerate(raw_atts):
        if not isinstance(item, dict):
            raise ManifestError(f"{ctx}.attestations[{idx}] must be an object")
        atts.append(Attestation.from_dict(item))
    return VerificationSpec(
        status=status, verified_at=_req_str(raw, "verified_at", ctx, min_len=20),
        required_targets=_req_str_list(raw, "required_targets", ctx, non_empty=True),
        optional_targets=_req_str_list(raw, "optional_targets", ctx),
        attestations=tuple(atts),
    )


def _parse_build(
    raw: JsonData, ctx: str, shared_runtimes: dict[str, ArtifactSpec], seen_build_ids: set[str]
) -> BuildSpec:
    if not isinstance(raw, dict):
        raise ManifestError(f"{ctx} must be a JSON object")
    build_id = _req_str(raw, "id", ctx)
    if build_id in seen_build_ids:
        raise ManifestError(f"duplicate build id {build_id!r}")
    seen_build_ids.add(build_id)
    backend = _opt_str(raw, "backend", ctx)
    if backend not in VALID_BACKENDS:
        raise ManifestError(f"{ctx}.backend invalid: {backend!r}")
    acquire_mode = _req_str(raw, "acquire_mode", ctx)
    if acquire_mode not in VALID_ACQUIRE_MODES:
        raise ManifestError(f"{ctx}.acquire_mode invalid: {acquire_mode!r}")
    rt_refs = _req_str_list(raw, "runtime_refs", ctx)
    for ref in rt_refs:
        if ref not in shared_runtimes:
            raise ManifestError(f"{ctx}.runtime_refs references unknown shared_runtime {ref!r}")
    raw_arts = raw.get("artifacts", [])
    if not isinstance(raw_arts, list):
        raise ManifestError(f"{ctx}.artifacts must be a list")
    artifacts = tuple(_parse_artifact(a, f"{ctx}.artifacts[{i}]") for i, a in enumerate(raw_arts))
    return BuildSpec(
        id=build_id, platform=_req_str(raw, "platform", ctx), variant=_opt_str(raw, "variant", ctx),
        backend=backend, acquire_mode=acquire_mode, auto_install=_req_bool(raw, "auto_install", ctx),
        gpu_series=_opt_str(raw, "gpu_series", ctx), profile=_opt_str(raw, "profile", ctx),
        feed_url=_opt_str(raw, "feed_url", ctx), title=_opt_str(raw, "title", ctx),
        artifacts=artifacts, runtime_refs=rt_refs,
        managed_venv=_parse_managed_venv(raw.get("managed_venv"), f"{ctx}.managed_venv"),
    )


def parse_catalog(doc: dict[str, JsonData], *, allow_candidate_status: bool = False) -> VerifiedCatalog:
    """Validate and parse a verified engine catalog JSON document."""
    sv = doc.get("schema_version")
    if isinstance(sv, bool) or sv != 1:
        raise ManifestError(f"schema_version must equal 1 (got {sv!r})")
    generated_at = _req_str(doc, "generated_at", "catalog", min_len=20)
    mirror_base = _req_str(doc, "mirror_base", "catalog")
    if _URL_RE.match(mirror_base) is None:
        raise ManifestError(f"catalog.mirror_base must start with http:// or https://: {mirror_base!r}")

    raw_runtimes = doc.get("shared_runtimes")
    if not isinstance(raw_runtimes, dict) or not raw_runtimes:
        raise ManifestError("catalog.shared_runtimes must be a non-empty object")
    shared_runtimes = {k: _parse_artifact(v, f"shared_runtimes.{k}") for k, v in raw_runtimes.items()}

    raw_engines = doc.get("engines")
    if not isinstance(raw_engines, dict) or not raw_engines:
        raise ManifestError("catalog.engines must be a non-empty object")

    seen_tracks: set[str] = set()
    seen_build_ids: set[str] = set()
    engines: dict[str, EngineFamilySpec] = {}
    for fam_key, fam_raw in raw_engines.items():
        fctx = f"engines.{fam_key}"
        if not isinstance(fam_raw, dict):
            raise ManifestError(f"{fctx} must be an object")
        fam_id = _req_str(fam_raw, "id", fctx)
        if fam_id != fam_key:
            raise ManifestError(f"{fctx}.id {fam_id!r} mismatches key {fam_key!r}")
        raw_releases = fam_raw.get("releases")
        if not isinstance(raw_releases, list) or not raw_releases:
            raise ManifestError(f"{fctx}.releases must be a non-empty list")
        releases: list[ReleaseSpec] = []
        for r_idx, rel_raw in enumerate(raw_releases):
            rctx = f"{fctx}.releases[{r_idx}]"
            if not isinstance(rel_raw, dict):
                raise ManifestError(f"{rctx} must be an object")
            track = _req_str(rel_raw, "track", rctx)
            if track in seen_tracks:
                raise ManifestError(f"duplicate track {track!r}")
            seen_tracks.add(track)
            channel = _req_str(rel_raw, "channel", rctx)
            if channel not in VALID_CHANNELS:
                raise ManifestError(f"{rctx}.channel invalid: {channel!r}")
            release_url = _req_str(rel_raw, "release_url", rctx)
            if _URL_RE.match(release_url) is None:
                raise ManifestError(f"{rctx}.release_url must be http(s): {release_url!r}")
            raw_builds = rel_raw.get("builds")
            if not isinstance(raw_builds, list) or not raw_builds:
                raise ManifestError(f"{rctx}.builds must be a non-empty list")
            builds = tuple(
                _parse_build(b, f"{rctx}.builds[{bi}]", shared_runtimes, seen_build_ids)
                for bi, b in enumerate(raw_builds)
            )
            source_raw = rel_raw.get("source")
            source_art = _parse_artifact(source_raw, f"{rctx}.source") if source_raw is not None else None
            rec = rel_raw.get("recommended", False)
            if not isinstance(rec, bool):
                raise ManifestError(f"{rctx}.recommended must be a boolean")
            releases.append(
                ReleaseSpec(
                    family=fam_id, track=track, id=_req_str(rel_raw, "id", rctx),
                    version=_req_str(rel_raw, "version", rctx), revision=_req_str(rel_raw, "revision", rctx),
                    distribution=_req_str(rel_raw, "distribution", rctx), channel=channel,
                    release_url=release_url, min_inferyard_version=_req_str(rel_raw, "min_inferyard_version", rctx),
                    upstream=_parse_upstream(rel_raw.get("upstream"), f"{rctx}.upstream"),
                    verification=_parse_verification(
                        rel_raw.get("verification"), f"{rctx}.verification",
                        allow_candidate_status=allow_candidate_status,
                    ),
                    builds=builds, recommended=rec, feed_base_url=_opt_str(rel_raw, "feed_base_url", rctx),
                    source=source_art,
                )
            )
        engines[fam_key] = EngineFamilySpec(
            id=fam_id, name=_req_str(fam_raw, "name", fctx),
            model_format=_req_str(fam_raw, "model_format", fctx),
            homepage_url=_req_str(fam_raw, "homepage_url", fctx),
            releases_url=_req_str(fam_raw, "releases_url", fctx),
            releases=tuple(releases),
        )
    return VerifiedCatalog(1, generated_at, mirror_base, shared_runtimes, engines)


def load_catalog(path: Path, *, allow_candidate_status: bool = False) -> VerifiedCatalog:
    """Load and validate an engines/verified.json file from disk."""
    try:
        raw = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        raise ManifestError(f"failed to read catalog {path}: {exc}") from exc
    if not isinstance(raw, dict):
        raise ManifestError(f"catalog {path} must contain a JSON object")
    return parse_catalog(raw, allow_candidate_status=allow_candidate_status)


def find_builds_for_target(release: ReleaseSpec, target: str) -> tuple[BuildSpec, ...]:
    """Return all BuildSpecs in release that correspond to a canonical target string."""
    plat, backend = split_target(target)
    return tuple(
        b for b in release.builds if b.platform == plat and (not backend or not b.backend or b.backend == backend)
    )


def resolve_builds_for_host(release: ReleaseSpec, host: HostCapabilities) -> list[tuple[str, BuildSpec]]:
    """Resolve all (target, BuildSpec) pairs for a release runnable on this host."""
    all_targets = list(dict.fromkeys((*release.verification.required_targets, *release.verification.optional_targets)))
    resolved: list[tuple[str, BuildSpec]] = []
    for target in all_targets:
        plat, backend = split_target(target)
        if host.platform_key != plat:
            continue
        if (backend == "metal" and not host.has_metal) or (backend == "cuda" and not host.has_cuda):
            continue
        if release.family == "ninfer" and (
            host.os != "windows"
            or host.arch != "amd64"
            or not host.has_cuda
            or host.rtx_series not in NINFER_RTX_SERIES
            or host.gpu_vram_mib < NINFER_MIN_VRAM_MIB
        ):
            continue
        candidates = find_builds_for_target(release, target)
        if not candidates:
            continue
        if release.family == "ninfer" or any(b.gpu_series for b in candidates):
            if (picked := next((b for b in candidates if b.gpu_series == host.rtx_series), None)) is not None:
                resolved.append((target, picked))
        else:
            resolved.append((target, candidates[0]))
    return resolved


def unsupported_reason(release: ReleaseSpec, host: HostCapabilities) -> str:
    """Return a clear diagnostic explanation when a track cannot run on this host."""
    targets = (*release.verification.required_targets, *release.verification.optional_targets)
    if release.family == "ninfer":
        return (
            f"ninfer requires windows/amd64 + NVIDIA RTX 20/30/40/50 + >= {NINFER_MIN_VRAM_MIB} MiB VRAM "
            f"(host: {host.platform_key}, gpu={host.gpu_summary()})"
        )
    return f"track {release.track} targets {list(targets)} not supported on {host.platform_key} (gpu={host.gpu_summary()})"
