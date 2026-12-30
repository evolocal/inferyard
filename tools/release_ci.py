#!/usr/bin/env python3
"""Release workflow CI helper subcommands extracted from .github/workflows/release.yml."""

from __future__ import annotations

import argparse
import errno
import hashlib
import json
import os
import re
import sys
import urllib.error
import urllib.request
from collections.abc import Mapping, Sequence
from pathlib import Path
from types import ModuleType, TracebackType
from typing import Protocol

type _JsonData = str | int | float | bool | None | list[_JsonData] | dict[str, _JsonData]

_FCNTL: ModuleType | None
try:
    import fcntl as _fcntl_mod

    _FCNTL = _fcntl_mod
except ImportError:
    _FCNTL = None

HOST_LOCK_UNAVAILABLE_EXIT_CODE = 75
_DEFAULT_UNIX_HOST_LOCK_DIR = Path("/var/tmp")
_HOST_LOCK_FILENAME = "inferyard-host.lock"
_HOST_STATE_FILENAME = "inferyard-host.state.json"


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


def validate_version(
    root: Path,
    *,
    event_name: str,
    ref: str,
    ref_type: str,
    ref_name: str,
    candidate_only: bool = False,
) -> dict[str, str]:
    version_path = root / "studio/VERSION"
    if not version_path.is_file():
        raise SystemExit("release version missing in studio/VERSION")
    version = version_path.read_text(encoding="utf-8").strip()
    if not version:
        raise SystemExit("release version missing in studio/VERSION")
    if not re.fullmatch(r"\d+\.\d+\.\d+", version):
        raise SystemExit(f"invalid release version in studio/VERSION (expected X.Y.Z): {version}")
    expected_tag = f"v{version}"
    if ref_type == "tag" and ref_name != expected_tag:
        raise SystemExit(f"tag mismatch: ref={ref_name} expected={expected_tag}")
    is_release_tag = ref == f"refs/tags/{expected_tag}"
    is_main_branch = ref == "refs/heads/main"
    is_tag_push = event_name == "push" and is_release_tag
    allow_release = is_tag_push or (
        event_name == "workflow_dispatch"
        and not candidate_only
        and (is_main_branch or is_release_tag)
    )
    if event_name == "push" and not is_tag_push:
        raise SystemExit(f"unexpected push ref: {ref} expected=refs/tags/{expected_tag}")
    return {
        "version": version,
        "tag": expected_tag,
        "allow_release": str(allow_release).lower(),
        "is_tag_push": str(is_tag_push).lower(),
    }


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


def _describe_host_state(state_path: Path) -> tuple[bool, str]:
    try:
        raw = state_path.read_text(encoding="utf-8")
    except FileNotFoundError:
        return False, ""
    except OSError as exc:
        return True, f"state unreadable ({exc})"
    try:
        doc = json.loads(raw)
    except ValueError as exc:
        return True, f"state invalid JSON ({exc})"
    if not isinstance(doc, dict):
        return True, "state is not a JSON object"
    parts: list[str] = []
    if run_id := doc.get("run_id"):
        parts.append(f"run_id={run_id}")
    if pid := doc.get("pid"):
        parts.append(f"pid={pid}")
    if phase := doc.get("phase"):
        parts.append(f"phase={phase}")
    summary = ", ".join(parts)
    if doc.get("dirty") is True:
        return True, f"dirty host state ({summary or 'no metadata'})"
    return False, summary


def check_host_lock(lock_dir: Path | None = None) -> str | None:
    """Return a non-empty busy reason when InferYard's host lock is held or dirty on Unix."""
    if _FCNTL is None:
        return None
    env_dir = os.environ.get("INFERYARD_HOST_LOCK_DIR", "").strip()
    target_dir = lock_dir if lock_dir is not None else (
        Path(env_dir) if env_dir else _DEFAULT_UNIX_HOST_LOCK_DIR
    )
    lock_path = target_dir / _HOST_LOCK_FILENAME
    state_path = target_dir / _HOST_STATE_FILENAME
    state_dirty, state_summary = _describe_host_state(state_path)

    open_flags = os.O_RDWR | getattr(os, "O_NOFOLLOW", 0) | getattr(os, "O_CLOEXEC", 0)
    try:
        fd = os.open(lock_path, open_flags)
    except FileNotFoundError:
        return state_summary if state_dirty else None
    except OSError as exc:
        if exc.errno == errno.ELOOP:
            return f"unsafe host lock symlink at {lock_path}"
        if exc.errno in (errno.EACCES, errno.EPERM):
            return f"host lock unreadable ({exc})"
        raise

    try:
        try:
            _FCNTL.flock(fd, _FCNTL.LOCK_EX | _FCNTL.LOCK_NB)
        except OSError as exc:
            if exc.errno in (errno.EWOULDBLOCK, errno.EAGAIN):
                detail = f" ({state_summary})" if state_summary else ""
                return f"host lock held by active benchmark{detail}"
            raise
        _FCNTL.flock(fd, _FCNTL.LOCK_UN)
    finally:
        os.close(fd)

    return state_summary if state_dirty else None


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


def generate_sha256sums(assets_dir: Path, *, expected_count: int = 13) -> Path:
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
    lines = [f"{hashlib.sha256(p.read_bytes()).hexdigest()}  {p.name}\n" for p in files]
    out = assets_dir / "SHA256SUMS"
    out.write_text("".join(lines), encoding="utf-8")
    return out


def write_candidate_manifest(
    assets_dir: Path,
    *,
    version: str,
    source_commit: str,
    ref: str,
    run_id: str = "",
    mode: str = "ci-release-candidate",
) -> Path:
    if not re.fullmatch(r"\d+\.\d+\.\d+", version.strip()):
        raise SystemExit(f"invalid candidate version (expected X.Y.Z): {version!r}")
    commit = source_commit.strip().lower()
    if not re.fullmatch(r"[0-9a-f]{40}", commit):
        raise SystemExit(f"invalid candidate source_commit (expected 40-char hex SHA): {source_commit!r}")
    sha_path = generate_sha256sums(assets_dir)
    expected_marker = f"inferyard-studio-v{version.strip()}-darwin-arm64.dmg"
    assets: list[dict[str, str | int]] = []
    for raw_line in sha_path.read_text(encoding="utf-8").splitlines():
        line = raw_line.strip()
        if not line:
            continue
        digest, name = line.split("  ", 1)
        target_path = assets_dir / name
        assets.append(
            {"name": name, "relpath": name, "size": target_path.stat().st_size, "sha256": digest}
        )
    if not any(entry["name"] == expected_marker for entry in assets):
        raise SystemExit(
            f"candidate manifest version {version.strip()} does not match asset set ({expected_marker} missing)"
        )
    manifest: dict[str, str | int | list[dict[str, str | int]]] = {
        "schema_version": 1,
        "kind": "inferyard-release-candidate",
        "mode": mode,
        "version": version.strip(),
        "tag": f"v{version.strip()}",
        "source_commit": commit,
        "ref": ref.strip(),
        "run_id": run_id.strip(),
        "assets": assets,
    }
    out = assets_dir / "candidate-manifest.json"
    out.write_text(json.dumps(manifest, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
    return out


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="cmd", required=True)
    sub.add_parser("validate-version")
    sub.add_parser("select-darwin-runner")
    sub.add_parser("probe-runners")
    lock_p = sub.add_parser("check-host-lock")
    lock_p.add_argument("--lock-dir", type=Path, default=None)
    sub.add_parser("verify-cli-smoke")
    sub.add_parser("verify-dmg-entries")
    sha_p = sub.add_parser("generate-sha256sums")
    sha_p.add_argument("assets_dir", type=Path, default=Path("release-assets"), nargs="?")
    cand_p = sub.add_parser("write-candidate-manifest")
    cand_p.add_argument("assets_dir", type=Path, default=Path("release-assets"), nargs="?")
    cand_p.add_argument("--version", required=True)
    cand_p.add_argument("--source-commit", required=True)
    cand_p.add_argument("--ref", default="")
    cand_p.add_argument("--run-id", default="")
    args = parser.parse_args(argv)

    if args.cmd == "validate-version":
        outputs = validate_version(
            Path.cwd(),
            event_name=os.environ.get("EVENT_NAME", ""),
            ref=os.environ.get("REF", ""),
            ref_type=os.environ.get("REF_TYPE", ""),
            ref_name=os.environ.get("REF_NAME", ""),
            candidate_only=os.environ.get("CANDIDATE_ONLY", "").strip().lower() == "true",
        )
        _write_github_output(outputs)
        return 0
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
    if args.cmd == "write-candidate-manifest":
        write_candidate_manifest(
            args.assets_dir,
            version=args.version,
            source_commit=args.source_commit,
            ref=args.ref,
            run_id=args.run_id,
        )
        return 0
    return 1


if __name__ == "__main__":
    raise SystemExit(main())
