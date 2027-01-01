#!/usr/bin/env python3
"""Release workflow CI helper subcommands extracted from .github/workflows/release.yml."""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import sys
import urllib.error
import urllib.request
from collections.abc import Mapping, Sequence
from pathlib import Path
from types import TracebackType
from typing import Protocol

_TOOLS_DIR = str(Path(__file__).resolve().parent)
if _TOOLS_DIR not in sys.path:
    sys.path.insert(0, _TOOLS_DIR)

from release_host_lock import (
    HOST_LOCK_UNAVAILABLE_EXIT_CODE,
    _FCNTL,
    _describe_host_state,
    check_host_lock,
)

type _JsonData = str | int | float | bool | None | list[_JsonData] | dict[str, _JsonData]


class _ResponseStream(Protocol):
    def read(self) -> bytes: ...
    def __enter__(self) -> _ResponseStream: ...
    def __exit__(
        self,
        exc_type: type[BaseException] | None,
        exc: BaseException | None,
        tb: TracebackType | None,
    ) -> bool | None: ...


class UrlOpener(Protocol):
    def __call__(
        self, req: urllib.request.Request, *, timeout: float = ...
    ) -> _ResponseStream: ...


def _write_github_output(values: dict[str, str], output_path: str | None = None) -> None:
    target = output_path or os.environ.get("GITHUB_OUTPUT", "")
    if not target:
        return
    with Path(target).open("a", encoding="utf-8") as out:
        for key, val in values.items():
            out.write(f"{key}={val}\n")


_MACOS_BUILD_RUNNER_LABELS = ["self-hosted", "macOS", "ARM64", "macos-build"]
_MACOS_GUI_RUNNER_LABELS = ["self-hosted", "macOS", "ARM64", "macos-gui"]
_LINUX_RUNNER_LABELS = ["self-hosted", "Linux", "X64"]
_WINDOWS_RUNNER_LABELS = ["self-hosted", "Windows", "X64"]
_RUNNER_API_ERRORS = (OSError, urllib.error.URLError, ValueError, KeyError, TypeError, AttributeError)


def _is_truthy(raw: str) -> bool:
    return raw.strip().lower() in {"1", "true", "yes"}


def _fetch_repo_runners(token: str, repo: str, opener: UrlOpener) -> list[dict[str, _JsonData]]:
    req = urllib.request.Request(
        f"https://api.github.com/repos/{repo}/actions/runners?per_page=100",
        headers={
            "Authorization": f"Bearer {token}", "Accept": "application/vnd.github+json",
            "X-GitHub-Api-Version": "2022-11-28", "User-Agent": "inferyard-release-workflow",
        },
    )
    with opener(req, timeout=10) as resp:
        payload: _JsonData = json.loads(resp.read().decode("utf-8"))
    raw = payload.get("runners") if isinstance(payload, dict) else None
    return [r for r in raw if isinstance(r, dict)] if isinstance(raw, list) else []


def _matching_online_runners(
    runners: Sequence[dict[str, _JsonData]], required_labels: Sequence[str]
) -> list[dict[str, _JsonData]]:
    want = {lbl.lower() for lbl in required_labels}
    return [
        r for r in runners
        if str(r.get("status") or "").lower() == "online"
        and isinstance(raw_labels := r.get("labels"), list)
        and want.issubset({str(lbl.get("name") or "").lower() for lbl in raw_labels if isinstance(lbl, dict)})
    ]


def select_darwin_runner(
    *,
    token: str,
    repo: str,
    self_hosted_var: str,
    allow_hosted_fallback: bool = True,
    opener: UrlOpener = urllib.request.urlopen,
) -> tuple[dict[str, str], str]:
    use_self_hosted, reason, token = False, "default macos-15", token.strip()
    if token:
        try:
            matching_online = _matching_online_runners(_fetch_repo_runners(token, repo.strip(), opener), _MACOS_BUILD_RUNNER_LABELS)
            if any(not bool(r.get("busy", False)) for r in matching_online):
                use_self_hosted, reason = True, "self-hosted macOS ARM64 (macos-build) runner is online and idle (API check)"
            elif matching_online:
                reason = "self-hosted macOS ARM64 (macos-build) runner is busy (API check)"
            else:
                reason = "self-hosted macOS ARM64 (macos-build) runner is offline (API check)"
        except _RUNNER_API_ERRORS as exc:
            reason = f"runner API check failed ({exc})"
    elif self_hosted_var.strip().lower() == "true":
        use_self_hosted, reason = True, "vars.MACOS_SELF_HOSTED_RUNNER=true"
    if not use_self_hosted:
        if not allow_hosted_fallback:
            raise RuntimeError(f"{reason}; hosted macos-15 fallback disabled (allow_hosted_fallback=false)")
        if reason != "default macos-15":
            reason = f"{reason}; falling back to macos-15"
    return {
        "runner_json": json.dumps(_MACOS_BUILD_RUNNER_LABELS if use_self_hosted else "macos-15"),
        "is_self_hosted": str(use_self_hosted).lower(),
    }, reason


def probe_all_runners(
    token: str,
    repo: str,
    env: Mapping[str, str] | None = None,
    opener: UrlOpener = urllib.request.urlopen,
) -> tuple[dict[str, str], str]:
    env_map = os.environ if env is None else env
    darwin_self = _is_truthy(env_map.get("MACOS_SELF_HOSTED_RUNNER", "")) or _is_truthy(env_map.get("ENGINE_GATE_MACOS_RUNNER", ""))
    linux_self = _is_truthy(env_map.get("ENGINE_GATE_LINUX_RUNNER", ""))
    windows_self = _is_truthy(env_map.get("ENGINE_GATE_WINDOWS_RUNNER", ""))
    clean_tok, clean_repo = token.strip(), repo.strip()
    if clean_tok and clean_repo:
        try:
            runners = _fetch_repo_runners(clean_tok, clean_repo, opener)
            darwin_online = _matching_online_runners(runners, _MACOS_GUI_RUNNER_LABELS)
            darwin_self = any(not bool(r.get("busy", False)) for r in darwin_online)
            linux_self = bool(_matching_online_runners(runners, _LINUX_RUNNER_LABELS))
            windows_self = bool(_matching_online_runners(runners, _WINDOWS_RUNNER_LABELS))
            d_st = "self-hosted(idle)" if darwin_self else ("busy->macos-15" if darwin_online else "offline->macos-15")
            reason = f"API probe: darwin={d_st}, linux={'self-hosted' if linux_self else 'ubuntu-24.04'}, windows={'self-hosted' if windows_self else 'windows-2025'}"
        except _RUNNER_API_ERRORS as exc:
            reason = f"runner API check failed ({exc}); using env var fallback"
    else:
        reason = "no token/repo; using env var fallback"
    return {
        "darwin_runner_json": json.dumps(_MACOS_GUI_RUNNER_LABELS if darwin_self else "macos-15"),
        "darwin_is_self_hosted": str(darwin_self).lower(),
        "linux_runner_json": json.dumps(_LINUX_RUNNER_LABELS if linux_self else "ubuntu-24.04"),
        "linux_is_self_hosted": str(linux_self).lower(),
        "windows_runner_json": json.dumps(_WINDOWS_RUNNER_LABELS if windows_self else "windows-2025"),
        "windows_is_self_hosted": str(windows_self).lower(),
    }, reason


def verify_cli_smoke(runner_temp: Path, expected_version: str) -> None:
    versions = json.loads((runner_temp / "versions.json").read_text(encoding="utf-8"))
    schema = json.loads((runner_temp / "studio_report.schema.json").read_text(encoding="utf-8"))
    if versions.get("tool_version") != expected_version:
        raise SystemExit(f"tool_version mismatch: {versions}")
    if not schema.get("$id"):
        raise SystemExit(f"schema missing $id: {schema}")


def verify_dmg_entries(mount_point: Path) -> None:
    entries = sorted(p.name for p in mount_point.iterdir() if not p.name.startswith("."))
    if entries != ["Applications", "InferYard Studio.app"]:
        raise SystemExit(f"unexpected DMG entries: {entries}")


_REQUIRED_STUDIO_PATTERNS: tuple[tuple[str, re.Pattern[str]], ...] = (
    (
        "inferyard-studio-v*-darwin-arm64.dmg",
        re.compile(r"^inferyard-studio-v(\d+\.\d+\.\d+)-darwin-arm64\.dmg$"),
    ),
    (
        "inferyard-studio-v*-linux-amd64.tar.gz",
        re.compile(r"^inferyard-studio-v(\d+\.\d+\.\d+)-linux-amd64\.tar\.gz$"),
    ),
    (
        "inferyard-studio-v*-windows-amd64.exe",
        re.compile(r"^inferyard-studio-v(\d+\.\d+\.\d+)-windows-amd64\.exe$"),
    ),
)

_REQUIRED_INFERYARDD_PATTERNS: tuple[tuple[str, re.Pattern[str]], ...] = (
    ("inferyardd-v*-darwin-arm64", re.compile(r"^inferyardd-v(\d+\.\d+\.\d+)-darwin-arm64$")),
    ("inferyardd-v*-darwin-amd64", re.compile(r"^inferyardd-v(\d+\.\d+\.\d+)-darwin-amd64$")),
    ("inferyardd-v*-linux-amd64", re.compile(r"^inferyardd-v(\d+\.\d+\.\d+)-linux-amd64$")),
    ("inferyardd-v*-linux-arm64", re.compile(r"^inferyardd-v(\d+\.\d+\.\d+)-linux-arm64$")),
    (
        "inferyardd-v*-windows-amd64.exe",
        re.compile(r"^inferyardd-v(\d+\.\d+\.\d+)-windows-amd64\.exe$"),
    ),
)

_REQUIRED_INFERYARD_PATTERNS: tuple[tuple[str, re.Pattern[str]], ...] = (
    ("inferyard-v*-darwin-arm64", re.compile(r"^inferyard-v(\d+\.\d+\.\d+)-darwin-arm64$")),
    ("inferyard-v*-darwin-amd64", re.compile(r"^inferyard-v(\d+\.\d+\.\d+)-darwin-amd64$")),
    ("inferyard-v*-linux-amd64", re.compile(r"^inferyard-v(\d+\.\d+\.\d+)-linux-amd64$")),
    ("inferyard-v*-linux-arm64", re.compile(r"^inferyard-v(\d+\.\d+\.\d+)-linux-arm64$")),
    (
        "inferyard-v*-windows-amd64.exe",
        re.compile(r"^inferyard-v(\d+\.\d+\.\d+)-windows-amd64\.exe$"),
    ),
)


def _validate_asset_group(
    names: list[str],
    kind: str,
    patterns: tuple[tuple[str, re.Pattern[str]], ...],
) -> str:
    missing: list[str] = []
    versions: set[str] = set()
    for label, pattern in patterns:
        matches = [m for name in names if (m := pattern.fullmatch(name)) is not None]
        if not matches:
            missing.append(label)
        elif len(matches) > 1:
            raise SystemExit(f"duplicate {kind} release assets matching {label}: {names}")
        else:
            versions.add(matches[0].group(1))
    if missing:
        raise SystemExit(
            f"missing required {kind} release assets: {', '.join(missing)} (got {names})"
        )
    if len(versions) != 1:
        raise SystemExit(f"mismatched {kind} release versions: {sorted(versions)}")
    return next(iter(versions))


def _validate_release_asset_files(assets_dir: Path, *, expected_count: int = 13) -> tuple[list[Path], str]:
    ignored = {"SHA256SUMS", "candidate-manifest.json"}
    files = sorted(p for p in assets_dir.iterdir() if p.is_file() and p.name not in ignored)
    names = [p.name for p in files]
    studio_version = _validate_asset_group(names, "studio", _REQUIRED_STUDIO_PATTERNS)
    inferyardd_version = _validate_asset_group(names, "inferyardd", _REQUIRED_INFERYARDD_PATTERNS)
    inferyard_version = _validate_asset_group(names, "inferyard", _REQUIRED_INFERYARD_PATTERNS)
    if len({studio_version, inferyardd_version, inferyard_version}) != 1:
        raise SystemExit(
            "mismatched release asset versions: "
            f"studio={studio_version} inferyardd={inferyardd_version} inferyard={inferyard_version}"
        )
    if len(files) != expected_count:
        raise SystemExit(f"expected {expected_count} release assets, got {names}")
    return files, studio_version


def generate_sha256sums(assets_dir: Path, *, expected_count: int = 13) -> Path:
    files, _ = _validate_release_asset_files(assets_dir, expected_count=expected_count)
    lines = [f"{hashlib.sha256(p.read_bytes()).hexdigest()}  {p.name}\n" for p in files]
    out = assets_dir / "SHA256SUMS"
    out.write_text("".join(lines), encoding="utf-8")
    return out


def verify_sha256sums(
    assets_dir: Path, *, expected_version: str = "", expected_count: int = 13
) -> Path:
    files, asset_version = _validate_release_asset_files(assets_dir, expected_count=expected_count)
    want_ver = expected_version.strip().lstrip("v")
    if want_ver and asset_version != want_ver:
        raise SystemExit(f"release asset version mismatch: expected {want_ver}, got {asset_version}")
    sha_path = assets_dir / "SHA256SUMS"
    if not sha_path.is_file():
        raise SystemExit(f"SHA256SUMS missing from {assets_dir}")
    recorded: dict[str, str] = {}
    for raw_line in sha_path.read_text(encoding="utf-8").splitlines():
        line = raw_line.strip()
        if not line:
            continue
        parts = line.split("  ", 1)
        if len(parts) != 2 or not re.fullmatch(r"[0-9a-f]{64}", parts[0].lower()):
            raise SystemExit(f"malformed SHA256SUMS entry: {raw_line!r}")
        digest, name = parts[0].lower(), parts[1].strip()
        if name in recorded:
            raise SystemExit(f"duplicate SHA256SUMS entry: {name!r}")
        recorded[name] = digest
    expected_names = {p.name for p in files}
    if set(recorded) != expected_names:
        raise SystemExit(
            f"SHA256SUMS file set mismatch: recorded={sorted(recorded)} actual={sorted(expected_names)}"
        )
    for path in files:
        actual = hashlib.sha256(path.read_bytes()).hexdigest()
        if actual != recorded[path.name]:
            raise SystemExit(
                f"SHA256 mismatch for {path.name}: expected {recorded[path.name]}, got {actual}"
            )
    return sha_path


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="cmd", required=True)
    sub.add_parser("select-darwin-runner")
    sub.add_parser("probe-runners")
    lock_p = sub.add_parser("check-host-lock")
    lock_p.add_argument("--lock-dir", type=Path, default=None)
    sub.add_parser("verify-cli-smoke")
    sub.add_parser("verify-dmg-entries")
    sha_p = sub.add_parser("generate-sha256sums")
    sha_p.add_argument("assets_dir", type=Path, default=Path("release-assets"), nargs="?")
    ver_p = sub.add_parser("verify-sha256sums")
    ver_p.add_argument("assets_dir", type=Path, default=Path("release-assets"), nargs="?")
    ver_p.add_argument("--expected-version", default="")
    args = parser.parse_args(argv)

    if args.cmd == "select-darwin-runner":
        raw_fallback = os.environ.get("ALLOW_HOSTED_MACOS_FALLBACK", "").strip()
        allow_fallback = True if not raw_fallback else _is_truthy(raw_fallback)
        try:
            outputs, reason = select_darwin_runner(
                token=os.environ.get("RUNNER_STATUS_TOKEN", ""),
                repo=os.environ.get("REPOSITORY", ""),
                self_hosted_var=os.environ.get("MACOS_SELF_HOSTED_RUNNER", ""),
                allow_hosted_fallback=allow_fallback,
            )
        except RuntimeError as exc:
            print(f"ERROR: {exc}", file=sys.stderr)
            return 1
        print(f"Selected darwin-arm64 runner: {outputs['runner_json']} ({reason})")
        _write_github_output(outputs)
        return 0
    if args.cmd == "probe-runners":
        outputs, reason = probe_all_runners(
            token=os.environ.get("RUNNER_STATUS_TOKEN", ""),
            repo=os.environ.get("REPOSITORY") or os.environ.get("GITHUB_REPOSITORY", ""),
            env=os.environ,
        )
        print(f"Probed runners ({reason}): {json.dumps(outputs, sort_keys=True)}")
        _write_github_output(outputs)
        return 0
    if args.cmd == "check-host-lock":
        if (reason := check_host_lock(args.lock_dir)) is not None:
            print(reason, file=sys.stderr)
            return HOST_LOCK_UNAVAILABLE_EXIT_CODE
        return 0
    if args.cmd == "verify-cli-smoke":
        verify_cli_smoke(Path(os.environ["RUNNER_TEMP"]), os.environ["EXPECTED_VERSION"])
        return 0
    if args.cmd == "verify-dmg-entries":
        verify_dmg_entries(Path(os.environ["MOUNT_POINT"]))
        return 0
    if args.cmd == "generate-sha256sums":
        generate_sha256sums(args.assets_dir)
        return 0
    if args.cmd == "verify-sha256sums":
        verify_sha256sums(args.assets_dir, expected_version=args.expected_version)
        return 0
    return 1


if __name__ == "__main__":
    raise SystemExit(main())
