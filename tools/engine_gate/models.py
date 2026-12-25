"""Strongly-typed domain models for the InferYard engine integration gate."""

from __future__ import annotations

import hashlib
import json
from dataclasses import dataclass, field
from datetime import UTC, datetime

type JsonData = str | int | float | bool | None | list[JsonData] | dict[str, JsonData]

EXIT_PASS = 0
EXIT_FAIL = 1
EXIT_SKIPPED_BUSY = 75
EXIT_SKIPPED_UNSUPPORTED = 76

STATUS_PASS = "PASS"
STATUS_FAIL = "FAIL"
STATUS_SKIPPED_BUSY = "SKIPPED_BUSY"
STATUS_SKIPPED_UNSUPPORTED = "SKIPPED_UNSUPPORTED"
STATUS_SKIPPED_UNCHANGED = "SKIPPED_UNCHANGED"

REQUIRED_STAGES: tuple[str, ...] = ("prepare", "start_health", "inference", "mini_benchmark", "teardown")
VALID_ARTIFACT_ROLES: frozenset[str] = frozenset({"engine", "runtime", "wheel", "plugin", "source"})
VALID_UPSTREAM_KINDS: frozenset[str] = frozenset(
    {"github_release", "github_wheel", "github_paired_wheels", "pypi_package", "pinned_manual"}
)
VALID_VERIFICATION_STATUSES: frozenset[str] = frozenset({"verified", "baseline_pinned"})
CANDIDATE_VERIFICATION_STATUSES: frozenset[str] = frozenset({"verified", "baseline_pinned", "pending", "unverified"})
VALID_ACQUIRE_MODES: frozenset[str] = frozenset(
    {"direct_download", "managed_venv", "managed_setup", "manual_archive", "external_page"}
)
VALID_BACKENDS: frozenset[str] = frozenset({"", "cpu", "metal", "cuda", "hip"})
VALID_CHANNELS: frozenset[str] = frozenset({"stable", "latest", "prerelease", "snapshot"})
NINFER_MIN_VRAM_MIB = 7680
NINFER_RTX_SERIES: frozenset[str] = frozenset({"20", "30", "40", "50"})


@dataclass(frozen=True)
class DriverManifest:
    """Declarative engine driver metadata exported by `inferyard engine list --json`."""

    id: str
    display_name: str
    description: str = ""
    aliases: tuple[str, ...] = ()
    model_formats: tuple[str, ...] = ()
    primary_format: str = ""
    env_root_var: str = ""
    platforms: dict[str, tuple[str, ...]] = field(default_factory=dict)
    update_strategy: str = ""
    upgrade_platforms: tuple[str, ...] = ()
    venv_package: str = ""
    companion_packages: tuple[str, ...] = ()
    github_repos: tuple[str, ...] = ()
    pypi_package: str = ""
    version_tag_prefix: str = ""
    serve_binary_names: tuple[str, ...] = ()
    command_preview_prefix: tuple[str, ...] = ()
    supports_formal_mode: bool = False
    supports_formal_benchmark: bool = False
    supports_agent_bench: bool = False
    supports_native_responses_api: bool = False
    reports_cached_tokens: bool = False
    supports_live_queue: bool = False
    supports_web_ui: bool = False
    web_ui_path_suffix: str = ""
    requires_runtime_config: bool = False
    supports_native_auto_tune: bool = False
    timing_contract: str = ""
    version_path: str = ""
    min_vram_mib: int = 0
    supported_gpu_series: tuple[str, ...] = ()
    apple_silicon_only: bool = False
    supports_apple_metal_venv: bool = False
    min_macos_version: str = ""
    min_apple_silicon_gen: int = 0

    def rtx_series_set(self) -> frozenset[str]:
        """Return normalized RTX series tokens (e.g. {'20', '30', '40', '50'}) from supported_gpu_series."""
        out: set[str] = set()
        for raw in self.supported_gpu_series:
            token = raw.strip().lower()
            if token.startswith("rtx") and token[3:].isdigit():
                out.add(token[3:])
            elif token.isdigit():
                out.add(token)
        return frozenset(out)

    @classmethod
    def from_dict(cls, doc: dict[str, JsonData]) -> DriverManifest:
        def _str(key: str) -> str:
            val = doc.get(key)
            return val.strip() if isinstance(val, str) else ""

        def _bool(key: str) -> bool:
            val = doc.get(key)
            return val if isinstance(val, bool) else False

        def _int(key: str) -> int:
            val = doc.get(key)
            return val if isinstance(val, int) and not isinstance(val, bool) else 0

        def _str_tuple(key: str) -> tuple[str, ...]:
            raw = doc.get(key)
            if not isinstance(raw, list):
                return ()
            return tuple(x.strip() for x in raw if isinstance(x, str) and x.strip())

        raw_plats = doc.get("platforms")
        platforms: dict[str, tuple[str, ...]] = {}
        if isinstance(raw_plats, dict):
            for k, v in raw_plats.items():
                if isinstance(k, str) and isinstance(v, list):
                    platforms[k.strip().lower()] = tuple(
                        x.strip().lower() for x in v if isinstance(x, str) and x.strip()
                    )

        return cls(
            id=_str("id"),
            display_name=_str("display_name") or _str("id"),
            description=_str("description"),
            aliases=_str_tuple("aliases"),
            model_formats=_str_tuple("model_formats"),
            primary_format=_str("primary_format"),
            env_root_var=_str("env_root_var"),
            platforms=platforms,
            update_strategy=_str("update_strategy"),
            upgrade_platforms=_str_tuple("upgrade_platforms"),
            venv_package=_str("venv_package"),
            companion_packages=_str_tuple("companion_packages"),
            github_repos=_str_tuple("github_repos"),
            pypi_package=_str("pypi_package"),
            version_tag_prefix=_str("version_tag_prefix"),
            serve_binary_names=_str_tuple("serve_binary_names"),
            command_preview_prefix=_str_tuple("command_preview_prefix"),
            supports_formal_mode=_bool("supports_formal_mode"),
            supports_formal_benchmark=_bool("supports_formal_benchmark"),
            supports_agent_bench=_bool("supports_agent_bench"),
            supports_native_responses_api=_bool("supports_native_responses_api"),
            reports_cached_tokens=_bool("reports_cached_tokens"),
            supports_live_queue=_bool("supports_live_queue"),
            supports_web_ui=_bool("supports_web_ui"),
            web_ui_path_suffix=_str("web_ui_path_suffix"),
            requires_runtime_config=_bool("requires_runtime_config"),
            supports_native_auto_tune=_bool("supports_native_auto_tune"),
            timing_contract=_str("timing_contract"),
            version_path=_str("version_path"),
            min_vram_mib=_int("min_vram_mib"),
            supported_gpu_series=_str_tuple("supported_gpu_series"),
            apple_silicon_only=_bool("apple_silicon_only"),
            supports_apple_metal_venv=_bool("supports_apple_metal_venv"),
            min_macos_version=_str("min_macos_version"),
            min_apple_silicon_gen=_int("min_apple_silicon_gen"),
        )


def utc_now_iso() -> str:
    """Return current UTC timestamp formatted as ISO-8601 Z string."""
    return datetime.now(UTC).strftime("%Y-%m-%dT%H:%M:%SZ")


def parse_utc(raw: str) -> datetime:
    """Parse an ISO-8601 timestamp string into a timezone-aware UTC datetime."""
    text = raw.strip()
    if not text:
        raise ValueError("empty timestamp")
    dt = datetime.fromisoformat(f"{text[:-1]}+00:00" if text.endswith("Z") else text)
    return dt.replace(tzinfo=UTC) if dt.tzinfo is None else dt.astimezone(UTC)


@dataclass(frozen=True)
class ArtifactSpec:
    id: str
    family: str
    release_id: str
    platform: str
    role: str
    filename: str
    url: str
    sha256: str
    bytes: int
    tier2_mirror: bool
    label: str = ""
    version: str = ""
    commit: str = ""

    def to_dict(self) -> dict[str, JsonData]:
        out: dict[str, JsonData] = {
            "id": self.id, "family": self.family, "release_id": self.release_id,
            "platform": self.platform, "role": self.role,
        }
        if self.label:
            out["label"] = self.label
        if self.version:
            out["version"] = self.version
        if self.commit:
            out["commit"] = self.commit
        out.update({"filename": self.filename, "url": self.url, "sha256": self.sha256, "bytes": self.bytes, "tier2_mirror": self.tier2_mirror})
        return out


@dataclass(frozen=True)
class ManagedVenvSpec:
    python: str
    packages: tuple[str, ...] = ()
    companion_packages: tuple[str, ...] = ()
    min_mlx_vlm_version: str = ""

    def to_dict(self) -> dict[str, JsonData]:
        out: dict[str, JsonData] = {"python": self.python, "packages": list(self.packages)}
        if self.companion_packages:
            out["companion_packages"] = list(self.companion_packages)
        if self.min_mlx_vlm_version:
            out["min_mlx_vlm_version"] = self.min_mlx_vlm_version
        return out


@dataclass(frozen=True)
class BuildSpec:
    id: str
    platform: str
    variant: str
    backend: str
    acquire_mode: str
    auto_install: bool
    gpu_series: str = ""
    profile: str = ""
    feed_url: str = ""
    title: str = ""
    artifacts: tuple[ArtifactSpec, ...] = ()
    runtime_refs: tuple[str, ...] = ()
    managed_venv: ManagedVenvSpec | None = None

    def primary_sha256(self) -> str:
        return self.artifacts[0].sha256.lower() if self.artifacts else ""

    def package_pin(self) -> str:
        if self.managed_venv is not None and self.managed_venv.packages:
            return self.managed_venv.packages[0]
        return ""

    def expected_artifact_id(self) -> str:
        if sha := self.primary_sha256():
            return sha
        return f"pip:{pin}" if (pin := self.package_pin()) else ""

    def to_dict(self) -> dict[str, JsonData]:
        out: dict[str, JsonData] = {"id": self.id, "platform": self.platform, "variant": self.variant}
        if self.backend:
            out["backend"] = self.backend
        if self.gpu_series:
            out["gpu_series"] = self.gpu_series
        out.update({"acquire_mode": self.acquire_mode, "auto_install": self.auto_install})
        if self.profile:
            out["profile"] = self.profile
        if self.feed_url:
            out["feed_url"] = self.feed_url
        if self.title:
            out["title"] = self.title
        if self.runtime_refs:
            out["runtime_refs"] = list(self.runtime_refs)
        if self.managed_venv is not None:
            out["managed_venv"] = self.managed_venv.to_dict()
        out["artifacts"] = [a.to_dict() for a in self.artifacts]
        return out


@dataclass(frozen=True)
class UpstreamSpec:
    kind: str
    repo: str = ""
    companion_repo: str = ""
    package: str = ""
    companions: tuple[str, ...] = ()
    allow_prerelease: bool = False

    def to_dict(self) -> dict[str, JsonData]:
        out: dict[str, JsonData] = {"kind": self.kind}
        if self.repo:
            out["repo"] = self.repo
        if self.companion_repo:
            out["companion_repo"] = self.companion_repo
        if self.package:
            out["package"] = self.package
        if self.companions:
            out["companions"] = list(self.companions)
        if self.kind in {"github_release", "github_wheel", "github_paired_wheels", "pinned_manual"}:
            out["allow_prerelease"] = self.allow_prerelease
        return out


@dataclass(frozen=True)
class Attestation:
    target: str
    status: str
    tested_at: str
    runner: str
    stages: dict[str, str]
    track: str = ""
    family: str = ""
    version: str = ""
    os: str = ""
    arch: str = ""
    gpu: str = ""
    model: str = ""
    artifact_sha256: str = ""
    tok_per_sec: float | None = None
    elapsed_s: float = 0.0

    def to_manifest_dict(self) -> dict[str, JsonData]:
        """Serialize strictly matching schemas/engine_verified.schema.json #/$defs/attestation."""
        stages_dict: dict[str, JsonData] = {k: v for k, v in sorted(self.stages.items())}
        return {
            "target": self.target, "status": self.status, "os": self.os, "arch": self.arch,
            "gpu": self.gpu, "model": self.model, "artifact_sha256": self.artifact_sha256,
            "tok_per_sec": round(self.tok_per_sec, 3) if self.tok_per_sec is not None else None,
            "elapsed_s": round(max(0.0, self.elapsed_s), 3),
            "tested_at": self.tested_at, "runner": self.runner, "stages": stages_dict,
        }

    def to_file_dict(self) -> dict[str, JsonData]:
        """Serialize full attestation record including track/family/version for artifact files."""
        full: dict[str, JsonData] = {"track": self.track, "family": self.family, "version": self.version}
        full.update(self.to_manifest_dict())
        return full

    @classmethod
    def from_dict(cls, doc: dict[str, JsonData]) -> Attestation:
        raw_stages = doc.get("stages")
        stages: dict[str, str] = (
            {k: v for k, v in raw_stages.items() if isinstance(k, str) and isinstance(v, str)}
            if isinstance(raw_stages, dict)
            else {}
        )
        raw_tps, raw_elapsed = doc.get("tok_per_sec"), doc.get("elapsed_s")
        tps = float(raw_tps) if isinstance(raw_tps, (int, float)) and not isinstance(raw_tps, bool) else None
        elapsed = float(raw_elapsed) if isinstance(raw_elapsed, (int, float)) and not isinstance(raw_elapsed, bool) else 0.0
        return cls(
            target=str(doc.get("target") or ""), status=str(doc.get("status") or ""),
            tested_at=str(doc.get("tested_at") or ""), runner=str(doc.get("runner") or ""),
            stages=stages, track=str(doc.get("track") or ""), family=str(doc.get("family") or ""),
            version=str(doc.get("version") or ""), os=str(doc.get("os") or ""),
            arch=str(doc.get("arch") or ""), gpu=str(doc.get("gpu") or ""),
            model=str(doc.get("model") or ""), artifact_sha256=str(doc.get("artifact_sha256") or ""),
            tok_per_sec=tps, elapsed_s=elapsed,
        )


@dataclass(frozen=True)
class VerificationSpec:
    status: str
    verified_at: str
    required_targets: tuple[str, ...]
    optional_targets: tuple[str, ...] = ()
    attestations: tuple[Attestation, ...] = ()

    def to_dict(self) -> dict[str, JsonData]:
        out: dict[str, JsonData] = {
            "status": self.status,
            "verified_at": self.verified_at,
            "required_targets": list(self.required_targets),
        }
        if self.optional_targets:
            out["optional_targets"] = list(self.optional_targets)
        out["attestations"] = [a.to_manifest_dict() for a in self.attestations]
        return out


@dataclass(frozen=True)
class ReleaseSpec:
    family: str
    track: str
    id: str
    version: str
    revision: str
    distribution: str
    channel: str
    release_url: str
    min_inferyard_version: str
    upstream: UpstreamSpec
    verification: VerificationSpec
    builds: tuple[BuildSpec, ...]
    recommended: bool = False
    feed_base_url: str = ""
    source: ArtifactSpec | None = None

    def to_dict(self) -> dict[str, JsonData]:
        out: dict[str, JsonData] = {
            "track": self.track, "id": self.id, "version": self.version, "revision": self.revision,
            "distribution": self.distribution, "channel": self.channel,
            "recommended": self.recommended, "release_url": self.release_url,
        }
        if self.feed_base_url:
            out["feed_base_url"] = self.feed_base_url
        out["min_inferyard_version"] = self.min_inferyard_version
        out["upstream"] = self.upstream.to_dict()
        if self.source is not None:
            out["source"] = self.source.to_dict()
        out["verification"] = self.verification.to_dict()
        out["builds"] = [b.to_dict() for b in self.builds]
        return out


@dataclass(frozen=True)
class EngineFamilySpec:
    id: str
    name: str
    model_format: str
    homepage_url: str
    releases_url: str
    releases: tuple[ReleaseSpec, ...]

    def to_dict(self) -> dict[str, JsonData]:
        return {
            "id": self.id, "name": self.name, "model_format": self.model_format,
            "homepage_url": self.homepage_url, "releases_url": self.releases_url,
            "releases": [r.to_dict() for r in self.releases],
        }


@dataclass(frozen=True)
class VerifiedCatalog:
    schema_version: int
    generated_at: str
    mirror_base: str
    shared_runtimes: dict[str, ArtifactSpec]
    engines: dict[str, EngineFamilySpec]

    def all_releases(self) -> tuple[ReleaseSpec, ...]:
        return tuple(rel for fam in self.engines.values() for rel in fam.releases)

    def find_track(self, track: str) -> ReleaseSpec | None:
        return next((rel for rel in self.all_releases() if rel.track == track), None)

    def build_verification_digest(self, release: ReleaseSpec, build: BuildSpec) -> str:
        """Compute canonical verification digest binding all build artifacts, runtimes, source, and venv pins."""
        has_extra_pkgs = bool(
            build.managed_venv is not None
            and (build.managed_venv.packages or build.managed_venv.companion_packages)
        )
        if not build.artifacts and build.managed_venv is not None and build.managed_venv.packages:
            if len(build.managed_venv.packages) == 1 and not build.managed_venv.companion_packages and not build.runtime_refs and release.source is None:
                return f"pip:{build.managed_venv.packages[0]}"
        if len(build.artifacts) == 1 and not build.runtime_refs and release.source is None and not has_extra_pkgs:
            return build.artifacts[0].sha256.lower()

        parts: list[str] = []
        for art in sorted(build.artifacts, key=lambda a: (a.id, a.filename)):
            parts.append(f"artifact:{art.id}:{art.sha256.lower()}")
        for ref in sorted(build.runtime_refs):
            rt = self.shared_runtimes.get(ref)
            rt_sha = rt.sha256.lower() if rt is not None else "missing"
            parts.append(f"runtime:{ref}:{rt_sha}")
        if release.source is not None:
            parts.append(f"source:{release.source.id}:{release.source.sha256.lower()}")
        if build.managed_venv is not None:
            mv = build.managed_venv
            parts.append(f"venv:{mv.python}:{','.join(sorted(mv.packages))}:{','.join(sorted(mv.companion_packages))}")
        if not parts:
            return ""
        raw = json.dumps(parts, separators=(",", ":")).encode("utf-8")
        return "bundle:" + hashlib.sha256(raw).hexdigest()

    def get_track(self, track: str) -> ReleaseSpec:
        for rel in self.all_releases():
            if rel.track == track:
                return rel
        raise KeyError(f"unknown engine track: {track!r}")

    def to_dict(self) -> dict[str, JsonData]:
        return {
            "schema_version": self.schema_version, "generated_at": self.generated_at,
            "mirror_base": self.mirror_base,
            "shared_runtimes": {k: v.to_dict() for k, v in self.shared_runtimes.items()},
            "engines": {k: v.to_dict() for k, v in self.engines.items()},
        }


@dataclass(frozen=True)
class HostCapabilities:
    os: str
    arch: str
    platform_key: str
    has_metal: bool
    has_cuda: bool
    gpu_name: str
    gpu_vram_mib: int
    rtx_series: str
    host_busy_reason: str | None = None
    runner_name: str = ""
    macos_version: str = ""
    apple_silicon_gen: int = 0

    def gpu_summary(self) -> str:
        if self.has_metal:
            return "Apple Silicon Metal"
        if self.gpu_name:
            return f"{self.gpu_name} ({self.gpu_vram_mib} MiB)" if self.gpu_vram_mib > 0 else self.gpu_name
        return "CPU"


@dataclass(frozen=True)
class StageOutcome:
    stage: str
    status: str
    elapsed_s: float
    detail: str = ""
    metrics: dict[str, JsonData] = field(default_factory=dict)

    def to_dict(self) -> dict[str, JsonData]:
        return {
            "stage": self.stage, "status": self.status,
            "elapsed_s": round(max(0.0, self.elapsed_s), 3),
            "detail": self.detail, "metrics": dict(self.metrics),
        }


@dataclass(frozen=True)
class EngineRunResult:
    track: str
    family: str
    version: str
    target: str
    status: str
    exit_code: int
    reason: str = ""
    attestation: Attestation | None = None
    stages: tuple[StageOutcome, ...] = ()
    diagnosis: dict[str, JsonData] | None = None
    attempts: int = 1

    def to_dict(self) -> dict[str, JsonData]:
        out: dict[str, JsonData] = {
            "track": self.track, "family": self.family, "version": self.version,
            "target": self.target, "status": self.status, "exit_code": self.exit_code,
            "reason": self.reason, "attempts": self.attempts,
            "stages": [s.to_dict() for s in self.stages],
            "attestation": self.attestation.to_file_dict() if self.attestation is not None else None,
        }
        if self.diagnosis is not None:
            out["diagnosis"] = self.diagnosis
        return out


@dataclass(frozen=True)
class TrackCandidateDiff:
    track: str
    family: str
    old_version: str
    new_version: str
    changed: bool
    reason: str = ""
    added_assets: tuple[str, ...] = ()

    def to_dict(self) -> dict[str, JsonData]:
        return {
            "track": self.track, "family": self.family, "old_version": self.old_version,
            "new_version": self.new_version, "changed": self.changed,
            "reason": self.reason, "added_assets": list(self.added_assets),
        }


def split_target(target: str) -> tuple[str, str]:
    """Split a target like 'linux/amd64:cuda' or 'darwin/arm64' into (platform, backend)."""
    if ":" in target:
        plat, backend = target.split(":", 1)
        return plat.strip(), backend.strip().lower()
    clean = target.strip()
    return (clean, "metal") if clean == "darwin/arm64" else (clean, "")


def target_for_build(build: BuildSpec) -> str:
    """Compute canonical verification target key for a BuildSpec."""
    if build.platform == "darwin/arm64":
        return "darwin/arm64"
    return f"{build.platform}:{build.backend}" if build.backend else build.platform
