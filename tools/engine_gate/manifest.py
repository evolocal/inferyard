"""Verified engine manifest parser, strict validator, and target build resolver."""

from __future__ import annotations

import contextlib
import json
import os
import re
import subprocess
from collections.abc import Iterator
from pathlib import Path

from .host import (
    CommandRunner,
    check_host_lock,
    detect_host_capabilities,
    normalize_arch,
    normalize_os,
    parse_apple_silicon_gen,
    parse_rtx_series,
    probe_darwin_hardware,
    probe_nvidia_gpu,
)
from .models import (
    CANDIDATE_VERIFICATION_STATUSES,
    VALID_ACQUIRE_MODES,
    VALID_ARTIFACT_ROLES,
    VALID_BACKENDS,
    VALID_CHANNELS,
    VALID_UPSTREAM_KINDS,
    VALID_VERIFICATION_STATUSES,
    ArtifactSpec,
    Attestation,
    BuildSpec,
    DriverManifest,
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
    "DriverManifest",
    "ManifestError",
    "check_host_lock",
    "compare_dot_version",
    "detect_host_capabilities",
    "driver_manifest_override",
    "find_builds_for_target",
    "get_driver_manifest",
    "load_catalog",
    "load_driver_manifest",
    "normalize_arch",
    "normalize_os",
    "parse_apple_silicon_gen",
    "parse_catalog",
    "parse_dot_version",
    "parse_driver_manifest",
    "parse_rtx_series",
    "probe_darwin_hardware",
    "probe_nvidia_gpu",
    "resolve_builds_for_host",
    "set_driver_manifest_override",
    "unsupported_reason",
]

# Offline fallback matching `inferyard engine list --json` so unit tests and
# dry-run planning work without compiling the Go binary every time.
_FALLBACK_DRIVER_MANIFEST_RAW: tuple[dict[str, JsonData], ...] = (
    {
        "id": "llama-cpp",
        "aliases": ["llama.cpp", "llama_cpp", "llama", "llamacpp", "llama_server_v1"],
        "display_name": "llama.cpp",
        "model_formats": ["gguf"],
        "primary_format": "gguf",
        "platforms": {
            "darwin": ["metal"],
            "linux": ["cpu", "cuda", "hip", "vulkan", "sycl"],
            "windows": ["cpu", "cuda", "vulkan", "sycl"],
        },
        "update_strategy": "direct_binary",
        "upgrade_platforms": ["darwin/arm64", "linux/amd64", "windows/amd64"],
        "github_repos": ["ggml-org/llama.cpp", "PrismML-Eng/llama.cpp"],
        "serve_binary_names": ["llama-server", "llama-server.exe"],
        "command_preview_prefix": ["llama-server", "-m", "<model>"],
        "supports_formal_mode": False,
        "supports_formal_benchmark": True,
        "supports_agent_bench": True,
        "supports_native_responses_api": False,
        "reports_cached_tokens": True,
        "supports_live_queue": True,
        "supports_web_ui": True,
        "requires_runtime_config": False,
        "supports_native_auto_tune": True,
        "timing_contract": "llama_cpp.server.timings.v1",
        "version_path": "/props",
    },
    {
        "id": "mlx-lm",
        "aliases": ["mlx_lm", "mlx"],
        "display_name": "mlx-lm",
        "model_formats": ["directory"],
        "primary_format": "directory",
        "platforms": {"darwin": ["metal"]},
        "update_strategy": "managed_venv",
        "upgrade_platforms": ["darwin/arm64"],
        "venv_package": "mlx-lm",
        "companion_packages": ["mlx-vlm", "tiktoken"],
        "pypi_package": "mlx-lm",
        "command_preview_prefix": ["python", "-m", "mlx_lm.server", "--model", "<model>"],
        "supports_formal_mode": True,
        "supports_formal_benchmark": True,
        "supports_agent_bench": True,
        "supports_native_responses_api": False,
        "reports_cached_tokens": False,
        "supports_live_queue": True,
        "supports_web_ui": False,
        "requires_runtime_config": False,
        "supports_native_auto_tune": True,
        "version_path": "/version",
        "apple_silicon_only": True,
    },
    {
        "id": "omlx",
        "display_name": "oMLX",
        "model_formats": ["directory"],
        "primary_format": "directory",
        "platforms": {"darwin": ["metal"]},
        "update_strategy": "managed_venv",
        "upgrade_platforms": ["darwin/arm64"],
        "venv_package": "omlx",
        "github_repos": ["jundot/omlx"],
        "serve_binary_names": ["omlx", "omlx-cli"],
        "command_preview_prefix": ["omlx", "serve", "--model-dir", "<model>"],
        "supports_formal_mode": False,
        "supports_formal_benchmark": True,
        "supports_agent_bench": True,
        "supports_native_responses_api": False,
        "reports_cached_tokens": True,
        "supports_live_queue": True,
        "supports_web_ui": True,
        "web_ui_path_suffix": "/admin",
        "requires_runtime_config": False,
        "timing_contract": "omlx.server.timings.v1",
        "version_path": "/api/status",
        "apple_silicon_only": True,
    },
    {
        "id": "vllm",
        "aliases": ["vllm-metal"],
        "display_name": "vLLM",
        "model_formats": ["directory"],
        "primary_format": "directory",
        "platforms": {"darwin": ["metal"], "linux": ["cuda"]},
        "update_strategy": "managed_venv",
        "upgrade_platforms": ["linux/amd64"],
        "venv_package": "vllm",
        "github_repos": ["vllm-project/vllm-metal"],
        "pypi_package": "vllm",
        "serve_binary_names": ["vllm"],
        "command_preview_prefix": ["vllm", "serve", "<model>"],
        "supports_formal_mode": False,
        "supports_formal_benchmark": True,
        "supports_agent_bench": True,
        "supports_native_responses_api": False,
        "reports_cached_tokens": True,
        "supports_live_queue": True,
        "supports_web_ui": True,
        "requires_runtime_config": False,
        "supports_native_auto_tune": True,
        "version_path": "/version",
        "supports_apple_metal_venv": True,
    },
    {
        "id": "splash",
        "aliases": ["splash-cli", "incoai-splash"],
        "display_name": "Splash",
        "description": "Apple Silicon Metal native LLM inference engine (GGUF & MLX)",
        "model_formats": ["gguf", "directory"],
        "primary_format": "gguf",
        "platforms": {"darwin": ["metal"]},
        "update_strategy": "direct_binary",
        "upgrade_platforms": ["darwin/arm64"],
        "github_repos": ["incoai/splash"],
        "serve_binary_names": ["splash"],
        "command_preview_prefix": ["splash", "serve", "--model", "<model>"],
        "supports_formal_mode": False,
        "supports_formal_benchmark": True,
        "supports_agent_bench": True,
        "supports_native_responses_api": True,
        "reports_cached_tokens": True,
        "supports_live_queue": True,
        "supports_web_ui": True,
        "requires_runtime_config": False,
        "supports_native_auto_tune": True,
        "timing_contract": "splash.server.timings.v1",
        "version_path": "/status",
        "apple_silicon_only": True,
        "min_macos_version": "26.4",
        "min_apple_silicon_gen": 3,
    },
    {
        "id": "strata",
        "display_name": "Strata",
        "model_formats": ["strata_pack", "gguf"],
        "primary_format": "strata_pack",
        "env_root_var": "STRATA_ROOT",
        "platforms": {"darwin": ["metal"], "linux": ["cuda", "hip"], "windows": ["cuda"]},
        "update_strategy": "managed_setup",
        "upgrade_platforms": ["darwin/arm64", "linux/amd64", "windows/amd64"],
        "github_repos": ["Niko1221/Strata"],
        "serve_binary_names": ["strata", "strata.exe"],
        "command_preview_prefix": ["python", "serve/server.py", "--engine", "strata", "--config", "<config>"],
        "supports_formal_mode": False,
        "supports_formal_benchmark": True,
        "supports_agent_bench": True,
        "supports_native_responses_api": False,
        "reports_cached_tokens": True,
        "supports_live_queue": True,
        "supports_web_ui": True,
        "requires_runtime_config": True,
        "supports_native_auto_tune": True,
        "timing_contract": "strata.server.timings.v1",
        "version_path": "/v1/status",
        "min_vram_mib": 12288,
    },
    {
        "id": "polystrata",
        "aliases": ["polystrata-server", "strata-poly"],
        "display_name": "PolyStrata",
        "model_formats": ["gguf", "strata_pack"],
        "primary_format": "strata_pack",
        "env_root_var": "POLYSTRATA_ROOT",
        "platforms": {"darwin": ["metal"], "linux": ["cuda", "hip"], "windows": ["cuda"]},
        "update_strategy": "managed_setup",
        "upgrade_platforms": ["darwin/arm64", "linux/amd64", "windows/amd64"],
        "github_repos": ["simplexai-labs/PolyStrata"],
        "serve_binary_names": ["strata-poly", "strata-poly.exe"],
        "command_preview_prefix": ["python", "serve/server.py", "--engine", "strata", "--config", "<config>"],
        "supports_formal_mode": False,
        "supports_formal_benchmark": True,
        "supports_agent_bench": True,
        "supports_native_responses_api": False,
        "reports_cached_tokens": True,
        "supports_live_queue": True,
        "supports_web_ui": True,
        "requires_runtime_config": True,
        "timing_contract": "strata.server.timings.v1",
        "version_path": "/v1/status",
    },
    {
        "id": "ninfer",
        "display_name": "NInfer",
        "model_formats": ["ninfer"],
        "primary_format": "ninfer",
        "platforms": {"windows": ["cuda"]},
        "update_strategy": "direct_binary",
        "upgrade_platforms": ["windows/amd64"],
        "github_repos": ["iamwavecut/ninfer-all"],
        "serve_binary_names": [
            "ninfer-serve",
            "ninfer-serve.exe",
            "ninfer-kvmem-server",
            "ninfer-kvmem-server.exe",
        ],
        "command_preview_prefix": ["ninfer-serve", "<model>"],
        "supports_formal_mode": False,
        "supports_formal_benchmark": True,
        "supports_agent_bench": True,
        "supports_native_responses_api": False,
        "reports_cached_tokens": False,
        "supports_live_queue": True,
        "supports_web_ui": True,
        "requires_runtime_config": False,
        "version_path": "/health",
        "min_vram_mib": 7680,
        "supported_gpu_series": ["gtx16", "rtx20", "rtx30", "rtx40", "rtx50"],
    },
)

_FALLBACK_DRIVER_MANIFEST: dict[str, DriverManifest] = {
    m.id: m for m in (DriverManifest.from_dict(item) for item in _FALLBACK_DRIVER_MANIFEST_RAW)
}
_LOADED_DRIVER_MANIFEST_CACHE: dict[str, dict[str, DriverManifest]] = {}
_ACTIVE_DRIVER_MANIFEST: dict[str, DriverManifest] | None = None
_OVERRIDE_DRIVER_MANIFEST: dict[str, DriverManifest] | None = None


def parse_driver_manifest(raw: JsonData) -> dict[str, DriverManifest]:
    """Parse JSON output of `inferyard engine list --json` into an id -> DriverManifest map."""
    if not isinstance(raw, list):
        raise ManifestError("driver manifest JSON must be a list of driver objects")
    out: dict[str, DriverManifest] = {}
    for idx, item in enumerate(raw):
        if not isinstance(item, dict):
            raise ManifestError(f"driver manifest[{idx}] must be a JSON object")
        dm = DriverManifest.from_dict(item)
        if not dm.id:
            raise ManifestError(f"driver manifest[{idx}].id must be non-empty")
        out[dm.id] = dm
    if not out:
        raise ManifestError("driver manifest must contain at least one driver")
    return out


def set_driver_manifest_override(manifest: dict[str, DriverManifest] | None) -> None:
    """Inject (or clear when None) an explicit driver manifest map for tests."""
    global _OVERRIDE_DRIVER_MANIFEST
    _OVERRIDE_DRIVER_MANIFEST = dict(manifest) if manifest is not None else None


@contextlib.contextmanager
def driver_manifest_override(manifest: dict[str, DriverManifest]) -> Iterator[dict[str, DriverManifest]]:
    """Temporarily override the active driver manifest (e.g. in unit tests)."""
    global _OVERRIDE_DRIVER_MANIFEST
    prev = _OVERRIDE_DRIVER_MANIFEST
    _OVERRIDE_DRIVER_MANIFEST = dict(manifest)
    try:
        yield _OVERRIDE_DRIVER_MANIFEST
    finally:
        _OVERRIDE_DRIVER_MANIFEST = prev


def load_driver_manifest(
    inferyard_bin: Path | None = None,
    *,
    strict: bool = False,
    activate: bool = True,
) -> dict[str, DriverManifest]:
    """Load driver metadata from `inferyard engine list --json` with safe offline fallback."""
    global _ACTIVE_DRIVER_MANIFEST
    if inferyard_bin is None and _OVERRIDE_DRIVER_MANIFEST is not None:
        return dict(_OVERRIDE_DRIVER_MANIFEST)

    candidate_bin = inferyard_bin
    if candidate_bin is None:
        if env_cli := os.environ.get("INFERYARD_CLI", "").strip():
            p = Path(env_cli).expanduser().resolve()
            if p.is_file():
                candidate_bin = p

    if candidate_bin is not None:
        resolved_key = str(candidate_bin.expanduser().resolve())
        if resolved_key in _LOADED_DRIVER_MANIFEST_CACHE:
            loaded = _LOADED_DRIVER_MANIFEST_CACHE[resolved_key]
            if activate:
                _ACTIVE_DRIVER_MANIFEST = loaded
            return dict(loaded)
        try:
            proc = subprocess.run(
                [resolved_key, "engine", "list", "--json"],
                capture_output=True,
                text=True,
                timeout=15.0,
                check=False,
            )
            if proc.returncode != 0:
                raise ManifestError(
                    f"`{resolved_key} engine list --json` failed (exit {proc.returncode}): "
                    f"{(proc.stderr or proc.stdout).strip()}"
                )
            parsed = parse_driver_manifest(json.loads(proc.stdout))
            _LOADED_DRIVER_MANIFEST_CACHE[resolved_key] = parsed
            if activate:
                _ACTIVE_DRIVER_MANIFEST = parsed
            return dict(parsed)
        except (OSError, subprocess.SubprocessError, ValueError, ManifestError):
            if strict:
                raise

    return dict(_ACTIVE_DRIVER_MANIFEST or _FALLBACK_DRIVER_MANIFEST)


def get_driver_manifest() -> dict[str, DriverManifest]:
    """Return the active driver manifest (test override > loaded CLI manifest > built-in fallback)."""
    if _OVERRIDE_DRIVER_MANIFEST is not None:
        return dict(_OVERRIDE_DRIVER_MANIFEST)
    if _ACTIVE_DRIVER_MANIFEST is not None:
        return dict(_ACTIVE_DRIVER_MANIFEST)
    return dict(_FALLBACK_DRIVER_MANIFEST)

_SHA256_RE = re.compile(r"^[0-9a-f]{64}$")
_URL_RE = re.compile(r"^https?://")
_LEADING_DOT_VER_RE = re.compile(r"^v?(\d+(?:\.\d+)*)")


def parse_dot_version(raw: str) -> tuple[int, ...] | None:
    """Parse a leading numeric dot-separated version such as '26.4' or '27.2.1'."""
    match = _LEADING_DOT_VER_RE.match(raw.strip())
    if match is None:
        return None
    return tuple(int(part) for part in match.group(1).split("."))


def compare_dot_version(a: str, b: str) -> int | None:
    """Compare two dot-separated numeric versions (-1, 0, 1), or None if either fails to parse."""
    va = parse_dot_version(a)
    vb = parse_dot_version(b)
    if va is None or vb is None:
        return None
    width = max(len(va), len(vb))
    pa = va + (0,) * (width - len(va))
    pb = vb + (0,) * (width - len(vb))
    if pa < pb:
        return -1
    if pa > pb:
        return 1
    return 0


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


def resolve_builds_for_host(
    release: ReleaseSpec,
    host: HostCapabilities,
    *,
    driver_manifest: dict[str, DriverManifest] | None = None,
) -> list[tuple[str, BuildSpec]]:
    """Resolve all (target, BuildSpec) pairs for a release runnable on this host."""
    manifest = driver_manifest if driver_manifest is not None else get_driver_manifest()
    driver = manifest.get(release.family)
    min_vram = driver.min_vram_mib if driver is not None else 0
    allowed_rtx = driver.rtx_series_set() if driver is not None else frozenset()
    apple_only = driver.apple_silicon_only if driver is not None else False
    min_macos = driver.min_macos_version.strip() if driver is not None else ""
    min_apple_gen = driver.min_apple_silicon_gen if driver is not None else 0

    all_targets = list(dict.fromkeys((*release.verification.required_targets, *release.verification.optional_targets)))
    resolved: list[tuple[str, BuildSpec]] = []
    for target in all_targets:
        plat, backend = split_target(target)
        if host.platform_key != plat:
            continue
        if (backend == "metal" and not host.has_metal) or (backend == "cuda" and not host.has_cuda):
            continue
        if apple_only and not (host.os == "darwin" and host.arch == "arm64" and host.has_metal):
            continue
        if min_apple_gen > 0 and host.apple_silicon_gen < min_apple_gen:
            continue
        if min_macos:
            cmp_val = compare_dot_version(host.macos_version, min_macos)
            if cmp_val is None or cmp_val < 0:
                continue
        if min_vram > 0 and backend == "cuda" and host.gpu_vram_mib < min_vram:
            continue
        if allowed_rtx and host.rtx_series not in allowed_rtx:
            continue
        candidates = find_builds_for_target(release, target)
        if not candidates:
            continue
        if allowed_rtx or any(b.gpu_series for b in candidates):
            if (picked := next((b for b in candidates if b.gpu_series == host.rtx_series), None)) is not None:
                resolved.append((target, picked))
        else:
            resolved.append((target, candidates[0]))
    return resolved


def unsupported_reason(
    release: ReleaseSpec,
    host: HostCapabilities,
    *,
    driver_manifest: dict[str, DriverManifest] | None = None,
) -> str:
    """Return a clear diagnostic explanation when a track cannot run on this host."""
    manifest = driver_manifest if driver_manifest is not None else get_driver_manifest()
    driver = manifest.get(release.family)
    targets = (*release.verification.required_targets, *release.verification.optional_targets)
    if driver is not None and (driver.min_macos_version or driver.min_apple_silicon_gen > 0):
        reqs = [f"targets {list(targets)}"]
        if driver.min_apple_silicon_gen > 0:
            reqs.append(f"Apple M{driver.min_apple_silicon_gen}+")
        if driver.min_macos_version:
            reqs.append(f"macOS {driver.min_macos_version}+")
        host_details = [host.platform_key, f"gpu={host.gpu_summary()}"]
        if host.os == "darwin":
            chip = f"Apple M{host.apple_silicon_gen}" if host.apple_silicon_gen > 0 else "unknown Apple Silicon"
            host_details.append(f"chip={chip}")
            host_details.append(f"macOS={host.macos_version or 'unknown'}")
        return f"{release.family} requires {' + '.join(reqs)} (host: {', '.join(host_details)})"
    if driver is not None and (driver.min_vram_mib > 0 or driver.rtx_series_set()):
        reqs = [f"targets {list(targets)}"]
        if series := sorted(driver.rtx_series_set()):
            reqs.append(f"NVIDIA RTX {'/'.join(series)}")
        if driver.min_vram_mib > 0:
            reqs.append(f">= {driver.min_vram_mib} MiB VRAM")
        return f"{release.family} requires {' + '.join(reqs)} (host: {host.platform_key}, gpu={host.gpu_summary()})"
    return f"track {release.track} targets {list(targets)} not supported on {host.platform_key} (gpu={host.gpu_summary()})"
