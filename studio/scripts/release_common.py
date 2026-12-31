"""Shared constants, byte checks and source identity for Studio release packaging."""

import hashlib
import re
from pathlib import Path

TARGETS = ("darwin-arm64", "linux-amd64", "windows-amd64")
GOOS_GOARCH = {
    "darwin-arm64": ("darwin", "arm64"),
    "linux-amd64": ("linux", "amd64"),
    "windows-amd64": ("windows", "amd64"),
}
STUDIO_ROOT = Path(__file__).resolve().parents[1]
PACKAGE_KIND = "studio-package.v1"
BUILD_INFO_KEYS = {
    "go_version",
    "goos",
    "goarch",
    "tags",
    "vcs_revision",
    "vcs_modified",
    "vcs_time",
}
COMMIT = re.compile(r"[0-9a-f]{40}")
SEMVER = re.compile(r"\d+\.\d+\.\d+")
JsonData = str | int | float | bool | None | list["JsonData"] | dict[str, "JsonData"]


def studio_version() -> str:
    """Read the single version source (studio/VERSION) of this checkout."""
    version = (STUDIO_ROOT / "VERSION").read_text(encoding="utf-8").strip()
    if SEMVER.fullmatch(version) is None:
        raise ValueError("studio_version_missing")
    return version


def executable_name(target: str) -> str:
    return "inferyard-studio.exe" if target.startswith("windows") else "inferyard-studio"


def cli_executable_name(target: str) -> str:
    return "inferyard.exe" if target.startswith("windows") else "inferyard"


def daemon_executable_name(target: str) -> str:
    return "inferyardd.exe" if target.startswith("windows") else "inferyardd"


def packaged_cli_relpath(target: str) -> str:
    executable = cli_executable_name(target)
    if target.startswith("darwin"):
        return f"InferYard Studio.app/Contents/MacOS/{executable}"
    if target.startswith("windows"):
        return f"bin/{executable}"
    return executable


def packaged_daemon_relpath(target: str) -> str:
    executable = daemon_executable_name(target)
    if target.startswith("darwin"):
        return f"InferYard Studio.app/Contents/MacOS/{executable}"
    if target.startswith("windows"):
        return f"bin/{executable}"
    return executable


def distribution_name(version: str, target: str) -> str:
    return f"inferyard-studio-v{version}-{target}"


def archive_name(version: str, target: str) -> str:
    suffixes = {"darwin-arm64": ".dmg", "linux-amd64": ".tar.gz", "windows-amd64": ".exe"}
    return f"{distribution_name(version, target)}{suffixes[target]}"


def sha(raw: bytes) -> str:
    return hashlib.sha256(raw).hexdigest()


def file_record(name: str, raw: bytes) -> dict[str, JsonData]:
    return {"path": str(name), "bytes": len(raw), "sha256": sha(raw)}


def require_source_commit(commit: JsonData) -> None:
    if not isinstance(commit, str) or COMMIT.fullmatch(commit) is None:
        raise ValueError("source_commit_invalid")


def _shape_mismatch(info: dict[str, JsonData]) -> bool:
    return (
        not isinstance(info, dict)
        or set(info) != BUILD_INFO_KEYS
        or not isinstance(info["go_version"], str)
        or not isinstance(info["vcs_time"], str)
    )


def _tags_shape_invalid(tags: JsonData) -> bool:
    return not isinstance(tags, list) or any(type(tag) is not str for tag in tags)


def _tags_invalid(tags: JsonData) -> bool:
    return (
        _tags_shape_invalid(tags)
        or "release" not in tags
        or "mygo_noinspector" not in tags
    )


def _validate_base_build_info(info: dict[str, JsonData], target: str) -> None:
    if _shape_mismatch(info) or _tags_shape_invalid(info["tags"]):
        raise ValueError("build_info_invalid")
    if (info["goos"], info["goarch"]) != GOOS_GOARCH[target]:
        raise ValueError("build_info_target_mismatch")


def validate_build_info(info: dict[str, JsonData], commit: str, target: str) -> None:
    """Require release tags and clean VCS evidence bound to the target platform."""
    _validate_base_build_info(info, target)
    if _tags_invalid(info["tags"]):
        raise ValueError("build_info_not_release")
    if info["vcs_modified"] is not False or info["vcs_revision"] != commit:
        raise ValueError("build_info_vcs_mismatch")


def validate_cli_build_info(info: dict[str, JsonData], commit: str, target: str) -> None:
    """Require clean VCS evidence bound to the target platform for the standalone CLI."""
    _validate_base_build_info(info, target)
    if info["vcs_modified"] is not False or info["vcs_revision"] != commit:
        raise ValueError("build_info_vcs_mismatch")
