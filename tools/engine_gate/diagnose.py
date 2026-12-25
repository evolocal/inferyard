"""Failure classification, redaction, and diagnostic bundle capture for engine gate runs."""

from __future__ import annotations

import json
import re
from dataclasses import dataclass
from pathlib import Path

from ._util import format_target_slug
from .models import JsonData, utc_now_iso

CLASS_INFRA_TRANSIENT = "infra_transient"
CLASS_MISSING_FIXTURE = "missing_test_fixture"
CLASS_DEPENDENCY_CONFLICT = "prepare_dependency_conflict"
CLASS_DOWNLOAD_OR_CHECKSUM = "prepare_download_or_checksum"
CLASS_ENGINE_CHECK_PARSE = "engine_check_or_version_parse"
CLASS_CLI_OR_STARTUP = "cli_flag_or_startup_incompatible"
CLASS_API_CONTRACT = "api_contract_or_metrics_changed"
CLASS_BENCHMARK_VERIFY = "benchmark_or_verify_failed"
CLASS_AUTO_TUNE = "auto_tune_failed"
CLASS_MODEL_INCOMPATIBLE = "model_architecture_or_geometry_unsupported"
CLASS_UPSTREAM_CRASH = "upstream_runtime_crash"

ACTION_RETRY_TRANSIENT = "RETRY_TRANSIENT"
ACTION_AUTO_HEAL = "AUTO_HEAL"
ACTION_BLOCK_AND_REPORT = "BLOCK_AND_REPORT"
ACTION_FIX_ENV_FIXTURE = "FIX_ENV_FIXTURE"

_SECRET_PATTERNS: tuple[tuple[re.Pattern[str], str], ...] = (
    (re.compile(r"\b(gh[pousr]_[A-Za-z0-9_]{10,}|github_pat_[A-Za-z0-9_]{10,})\b"), "<redacted-github-token>"),
    (re.compile(r"\bhf_[A-Za-z0-9]{10,}\b"), "<redacted-hf-token>"),
    (re.compile(r"(?i)(authorization\s*[:=]\s*bearer\s+)\S+"), r"\1<redacted-token>"),
    (re.compile(r"(?i)(api[_-]?key\s*[:=]\s*)\S+"), r"\1<redacted-key>"),
    (re.compile(r"/Users/[^/\s\"']+/"), "/Users/<user>/"),
    (re.compile(r"/home/[^/\s\"']+/"), "/home/<user>/"),
    (re.compile(r"(?i)[A-Za-z]:(?:\\+|/)Users(?:\\+|/)[^\\/\r\n\"'<>|]+?(?:\\+|/)"), r"C:\\Users\\<user>\\"),
    (re.compile(r"inferyard-gate-(?:cli|[a-z0-9_-]+)-[A-Za-z0-9_]{6,}"), "inferyard-gate-<tmp>"),
)

_TRANSIENT_HINTS: tuple[str, ...] = (
    "timed out", "timeout", "connection reset", "temporary failure in name resolution",
    "remote end closed connection", "http 429", "http 502", "http 503", "http 504",
    "rate limit exceeded", "unexpected eof", "broken pipe", "network is unreachable",
    "strata_feed_check_failed",
)
_CRASH_HINTS: tuple[str, ...] = (
    "segmentation fault", "sigsegv", "sigabrt", "sigill", "illegal instruction",
    "bus error", "cuda error: an illegal memory access", "metal command buffer failed",
    "abort trap", "exited early (code -11)", "exited early (code -6)", "exited early (code -4)",
)
_MODEL_INCOMPATIBLE_HINTS: tuple[str, ...] = (
    "unsupported a/b geometry",
    "gdn control: unsupported",
    "unknown model architecture",
    "unsupported model architecture",
    "unsupported model type",
    "unsupported tensor type",
    "unsupported gguf version",
    "unsupported container version",
)
_DEP_HINTS: tuple[str, ...] = (
    "no solution found when resolving dependencies", "modulenotfounderror", "importerror",
    "mlx joint import check failed", "mlx joint version mismatch", "mlx_vlm import check failed",
    "could not find a version that satisfies", "incompatible wheel", "not a supported wheel",
    "uv pip install", "engine_install_failed",
)
_FIXTURE_HINTS: tuple[str, ...] = (
    "requires a model fixture", "requires a .ninfer model fixture", "path does not exist",
    "inferred model fixture missing", "no space left on device", "disk_full",
    "polystrata_gguf_architecture_unsupported",
    "polystrata_disk_insufficient",
    "polystrata_nvidia_driver_too_old",
    "polystrata_nvidia_driver_unverified",
    "polystrata_build_tools_missing",
    "polystrata_macos_too_old",
    "polystrata_xcode_clt_missing",
)
_CHECKSUM_HINTS: tuple[str, ...] = (
    "checksum", "sha256", "engine_checksum_mismatch", "engine_acquire_incomplete",
    "http error 404", "404 not found", "missing primary artifact", "unsafe_archive_entry",
)
_CLI_FLAG_HINTS: tuple[str, ...] = (
    "unrecognized arguments", "unknown option", "invalid argument", "error while parsing arguments",
    "local_engine_startup_mismatch", "inferyard config create failed", "exited early",
    "did not become ready",
)

_SUSPECT_FILES_BY_FAMILY: dict[str, tuple[str, ...]] = {
    "llama-cpp": (
        "internal/engine/driver_llamacpp.go",
        "internal/adapters/local_adapter.go",
        "internal/adapters/prism.go",
        "internal/preparation/",
        "internal/provisioning/engine_catalog.go",
        "engines/verified.json",
    ),
    "mlx-lm": (
        "internal/engine/driver_mlxlm.go",
        "internal/engines/mlx_vlm.go",
        "internal/embedded/data/engine_fit/mlx_server.py",
        "internal/embedded/data/engine_fit/mlx_backend.py",
        "internal/provisioning/engine_catalog.go",
        "engines/verified.json",
    ),
    "vllm": (
        "internal/engine/driver_vllm.go",
        "internal/adapters/local_adapter.go",
        "internal/preparation/",
        "internal/provisioning/engine_catalog.go",
        "engines/verified.json",
    ),
    "omlx": (
        "internal/engine/driver_omlx.go",
        "internal/adapters/local_adapter.go",
        "internal/preparation/",
        "engines/verified.json",
    ),
    "splash": (
        "internal/engine/driver_splash.go",
        "internal/adapters/local_adapter.go",
        "internal/adapters/local_protocol.go",
        "internal/preparation/",
        "internal/provisioning/archive.go",
        "engines/verified.json",
    ),
    "strata": (
        "internal/engine/driver_strata.go",
        "internal/provisioning/managed_runtime.go",
        "studio/internal/core/engines_polystrata.go",
        "engines/verified.json",
    ),
    "polystrata": (
        "internal/engine/driver_strata.go",
        "internal/provisioning/polystrata.go",
        "studio/internal/core/engines_polystrata.go",
        "engines/verified.json",
    ),
    "ninfer": (
        "internal/engine/driver_ninfer.go",
        "internal/adapters/lab_adapter.go",
        "engines/verified.json",
    ),
}

_STAGE_EXTRA_FILES: dict[str, tuple[str, ...]] = {
    "prepare": ("tools/engine_gate/engines.py", "tools/engine_gate/discover_sources.py"),
    "start_health": ("internal/preparation/", "tools/engine_gate/contract_stages.py"),
    "inference": ("internal/adapters/", "tools/engine_gate/contract.py"),
    "mini_benchmark": ("internal/runtime/", "internal/evidence/", "tools/engine_gate/contract_stages.py"),
    "auto_tune": (
        "internal/tuning/",
        "cmd/inferyard/tune_cli.go",
        "cmd/inferyard/tune_strata.go",
        "tools/engine_gate/contract_stages.py",
    ),
}


@dataclass(frozen=True)
class FailureDiagnosis:
    track: str
    family: str
    version: str
    target: str
    failed_stage: str
    failure_class: str
    recommended_action: str
    reason: str
    captured_at: str
    suspect_files: tuple[str, ...]
    server_log_tail: str = ""
    candidate_toml: str = ""
    auto_tune_json: str = ""
    repro_command: str = ""
    verify_command: str = ""
    diagnostic_dir: str = ""

    def to_dict(self) -> dict[str, JsonData]:
        out: dict[str, JsonData] = {
            "schema_version": 1,
            "track": self.track,
            "family": self.family,
            "version": self.version,
            "target": self.target,
            "failed_stage": self.failed_stage,
            "failure_class": self.failure_class,
            "recommended_action": self.recommended_action,
            "reason": self.reason,
            "captured_at": self.captured_at,
            "suspect_files": list(self.suspect_files),
            "repro_command": self.repro_command,
            "verify_command": self.verify_command,
        }
        if self.server_log_tail:
            out["server_log_tail"] = self.server_log_tail
        if self.candidate_toml:
            out["candidate_toml"] = self.candidate_toml
        if self.auto_tune_json:
            out["auto_tune_json"] = self.auto_tune_json
        if self.diagnostic_dir:
            out["diagnostic_dir"] = self.diagnostic_dir
        return out

    @classmethod
    def from_dict(cls, doc: dict[str, JsonData]) -> FailureDiagnosis:
        raw_files = doc.get("suspect_files")
        files = tuple(str(x) for x in raw_files if isinstance(x, str)) if isinstance(raw_files, list) else ()
        return cls(
            track=str(doc.get("track") or ""),
            family=str(doc.get("family") or ""),
            version=str(doc.get("version") or ""),
            target=str(doc.get("target") or ""),
            failed_stage=str(doc.get("failed_stage") or ""),
            failure_class=str(doc.get("failure_class") or ""),
            recommended_action=str(doc.get("recommended_action") or ""),
            reason=str(doc.get("reason") or ""),
            captured_at=str(doc.get("captured_at") or ""),
            suspect_files=files,
            server_log_tail=str(doc.get("server_log_tail") or ""),
            candidate_toml=str(doc.get("candidate_toml") or ""),
            auto_tune_json=str(doc.get("auto_tune_json") or ""),
            repro_command=str(doc.get("repro_command") or ""),
            verify_command=str(doc.get("verify_command") or ""),
            diagnostic_dir=str(doc.get("diagnostic_dir") or ""),
        )


def redact_text(raw: str) -> str:
    """Strip credentials and local username paths before persisting diagnostic artifacts."""
    out = raw
    for pattern, repl in _SECRET_PATTERNS:
        out = pattern.sub(repl, out)
    return out


def classify_failure(failed_stage: str, reason: str, server_log_tail: str = "") -> tuple[str, str]:
    """Classify a gate failure into (failure_class, recommended_action)."""
    hay = f"{reason}\n{server_log_tail}".lower()

    if any(h in hay for h in _FIXTURE_HINTS):
        return CLASS_MISSING_FIXTURE, ACTION_FIX_ENV_FIXTURE
    if any(h in hay for h in _CRASH_HINTS):
        return CLASS_UPSTREAM_CRASH, ACTION_BLOCK_AND_REPORT
    if any(h in hay for h in _MODEL_INCOMPATIBLE_HINTS):
        return CLASS_MODEL_INCOMPATIBLE, ACTION_BLOCK_AND_REPORT
    if any(h in hay for h in _TRANSIENT_HINTS):
        return CLASS_INFRA_TRANSIENT, ACTION_RETRY_TRANSIENT

    if failed_stage == "prepare":
        if "inferyard engine check failed" in hay or "version" in hay and "parse" in hay:
            return CLASS_ENGINE_CHECK_PARSE, ACTION_AUTO_HEAL
        if any(h in hay for h in _DEP_HINTS):
            return CLASS_DEPENDENCY_CONFLICT, ACTION_AUTO_HEAL
        if any(h in hay for h in _CHECKSUM_HINTS):
            return CLASS_DOWNLOAD_OR_CHECKSUM, ACTION_BLOCK_AND_REPORT
        return CLASS_DEPENDENCY_CONFLICT, ACTION_AUTO_HEAL

    if failed_stage == "start_health":
        if any(h in hay for h in _CLI_FLAG_HINTS):
            return CLASS_CLI_OR_STARTUP, ACTION_AUTO_HEAL
        return CLASS_CLI_OR_STARTUP, ACTION_AUTO_HEAL

    if failed_stage == "inference":
        return CLASS_API_CONTRACT, ACTION_AUTO_HEAL

    if failed_stage == "mini_benchmark":
        if "local_engine_startup_mismatch" in hay or "config create failed" in hay:
            return CLASS_CLI_OR_STARTUP, ACTION_AUTO_HEAL
        return CLASS_BENCHMARK_VERIFY, ACTION_AUTO_HEAL

    if failed_stage == "auto_tune":
        if any(h in hay for h in _CLI_FLAG_HINTS):
            return CLASS_CLI_OR_STARTUP, ACTION_AUTO_HEAL
        return CLASS_AUTO_TUNE, ACTION_AUTO_HEAL

    return CLASS_BENCHMARK_VERIFY, ACTION_AUTO_HEAL


def is_retryable_failure(failed_stage: str, reason: str, server_log_tail: str = "") -> bool:
    """Return True only when the failure matches transient network/infra faults."""
    fclass, action = classify_failure(failed_stage, reason, server_log_tail)
    return fclass == CLASS_INFRA_TRANSIENT and action == ACTION_RETRY_TRANSIENT


def suspect_files_for(family: str, failed_stage: str) -> tuple[str, ...]:
    """Return ordered repository files most likely responsible for adapting this engine/stage."""
    base = _SUSPECT_FILES_BY_FAMILY.get(family, ("engines/verified.json",))
    extra = _STAGE_EXTRA_FILES.get(failed_stage, ())
    return tuple(dict.fromkeys((*base, *extra)))


def _read_tail_redacted(path: Path, max_lines: int = 120) -> str:
    if not path.is_file():
        return ""
    lines = path.read_text(encoding="utf-8", errors="replace").splitlines()
    return redact_text("\n".join(lines[-max_lines:]))


def capture_failure_diagnostics(
    *,
    diagnostics_dir: Path | None,
    track: str,
    family: str,
    version: str,
    target: str,
    failed_stage: str,
    reason: str,
    work_dir: Path,
    log_path: Path,
    manifest_hint: str = "engines/verified.json",
) -> FailureDiagnosis:
    """Build (and optionally persist) a redacted diagnostic bundle before work_dir cleanup."""
    log_tail = _read_tail_redacted(log_path, max_lines=120)
    cand_path = work_dir / "bench-ops" / "candidate" / "candidate.toml"
    cand_text = _read_tail_redacted(cand_path, max_lines=160) if cand_path.is_file() else ""
    auto_tune_path = work_dir / "auto-tune.json"
    auto_tune_text = _read_tail_redacted(auto_tune_path, max_lines=200) if auto_tune_path.is_file() else ""
    clean_reason = redact_text(reason)
    fclass, action = classify_failure(failed_stage, clean_reason, log_tail)
    suspects = suspect_files_for(family, failed_stage)
    clean_manifest_hint = redact_text(manifest_hint)
    tune_flag = " --with-tune" if failed_stage == "auto_tune" else ""
    repro = redact_text(
        f"mise exec -- python tools/engine_gate/runner.py --manifest {clean_manifest_hint} "
        f"--track {track}{tune_flag} --diagnostics-dir /tmp/engine-gate-diag"
    )
    verify = redact_text(f"mise run regress:fast && {repro}")

    out_dir_str = ""
    if diagnostics_dir is not None:
        slug = f"{track}__{format_target_slug(target)}"
        bundle_dir = diagnostics_dir / slug
        bundle_dir.mkdir(parents=True, exist_ok=True)
        out_dir_str = redact_text(str(bundle_dir))
        if log_tail:
            (bundle_dir / "server.log").write_text(log_tail + "\n", encoding="utf-8")
        if cand_text:
            (bundle_dir / "candidate.toml").write_text(cand_text + "\n", encoding="utf-8")
        if auto_tune_text:
            (bundle_dir / "auto-tune.json").write_text(auto_tune_text + "\n", encoding="utf-8")

    diag = FailureDiagnosis(
        track=track,
        family=family,
        version=version,
        target=target,
        failed_stage=failed_stage,
        failure_class=fclass,
        recommended_action=action,
        reason=clean_reason,
        captured_at=utc_now_iso(),
        suspect_files=suspects,
        server_log_tail=log_tail,
        candidate_toml=cand_text,
        auto_tune_json=auto_tune_text,
        repro_command=repro,
        verify_command=verify,
        diagnostic_dir=out_dir_str,
    )
    if diagnostics_dir is not None:
        slug = f"{track}__{format_target_slug(target)}"
        (diagnostics_dir / slug / "diagnosis.json").write_text(
            json.dumps(diag.to_dict(), indent=2, ensure_ascii=False) + "\n",
            encoding="utf-8",
        )
    return diag
