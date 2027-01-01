"""Measure a Studio package against an already verified candidate and build receipt."""

from __future__ import annotations

import platform
import plistlib
import re
import subprocess
import sys
import tarfile
import time
from collections.abc import Iterator, Mapping
from contextlib import contextmanager
from dataclasses import dataclass
from pathlib import Path
from typing import TYPE_CHECKING

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "studio/scripts"))
import release_common as common
from macos_sign import verify_signed_artifacts
from release_candidate import parse_sha256sums, sha256_file

if TYPE_CHECKING:
    from release_identity import CandidateRef
    from release_source import ReleaseSource


@dataclass(frozen=True)
class Programs:
    studio: Path
    cli: Path
    daemon: Path


@dataclass(frozen=True)
class PackageEvidence:
    target: str
    archive: str
    studio: str
    cli: str
    daemon: str
    signing_team: str
    standalone: tuple[tuple[str, str], ...]
    app_sha256: str | None = None


def require(condition: bool, message: str) -> None:
    if not condition:
        raise ValueError(message)


def candidate_sums(candidate: CandidateRef, checksums: bytes) -> dict[str, str]:
    require(common.sha(checksums) == candidate.checksums_sha256, "wrong SHA256SUMS for candidate")
    return parse_sha256sums(checksums.decode("utf-8"))


def digest(path: Path, expected: str) -> str:
    require(path.is_file() and not path.is_symlink() and path.stat().st_size > 0, f"missing regular file: {path.name}")
    actual = sha256_file(path)
    require(actual == expected, f"checksum mismatch: {path.name}")
    return actual


def native_target() -> str:
    os_name = {"darwin": "darwin", "linux": "linux", "win32": "windows"}[sys.platform]
    machine = platform.machine().lower()
    arch = {"x86_64": "amd64", "aarch64": "arm64"}.get(machine, machine)
    target = f"{os_name}-{arch}"
    require(target in common.TARGETS, "unsupported Studio platform")
    return target


def standalone_names(version: str, target: str) -> tuple[str, ...]:
    targets = (target, "darwin-amd64") if target == "darwin-arm64" else (target,)
    ext = ".exe" if target == "windows-amd64" else ""
    return tuple(f"{name}-v{version}-{arch}{ext}" for arch in targets for name in ("inferyard", "inferyardd"))


def _record(receipt: Mapping[str, common.JsonData], key: str, path: str) -> str:
    record = receipt.get(key)
    if not isinstance(record, dict) or record.get("path") != path:
        raise ValueError(f"incorrect package receipt path: {key}")
    value = record.get("sha256")
    if not isinstance(value, str) or not re.fullmatch("[a-f0-9]{64}", value):
        raise ValueError(f"missing package digest: {key}")
    return value


def expected_package(product: ReleaseSource, target: str, sums: Mapping[str, str],
                     receipt: Mapping[str, common.JsonData], team: str) -> PackageEvidence:
    common.require_source_commit(product.source_commit)
    require(common.SEMVER.fullmatch(product.version) is not None, "invalid version")
    require(receipt.get("kind") == common.PACKAGE_KIND and receipt.get("source_dirty") is False
            and receipt.get("target") == target and receipt.get("version") == product.version
            and receipt.get("source_commit") == product.source_commit, "package source mismatch")
    info = receipt.get("build_info")
    if not isinstance(info, dict):
        raise ValueError("missing build info")
    common.validate_build_info(info, product.source_commit, target)
    archive = common.archive_name(product.version, target)
    require(_record(receipt, "archive", archive) == sums[archive], "final archive mismatch")
    prefix = common.distribution_name(product.version, target) + "/"
    mac = target == "darwin-arm64"
    studio = ("InferYard Studio.app/Contents/MacOS/" if mac else "") + common.executable_name(target)
    cli = _record(receipt, "cli_binary", prefix + common.packaged_cli_relpath(target))
    daemon = _record(receipt, "daemon_binary", prefix + common.packaged_daemon_relpath(target))
    return _expected_tools(product.version, target, sums, _record(receipt, "binary", prefix + studio), cli, daemon, team)


def sealed_package(candidate: CandidateRef, target: str, sums: Mapping[str, str], team: str) -> PackageEvidence:
    package, = (p for p in candidate.build.packages if p.target == target)
    version = candidate.build.source.version
    require(package.archive_sha256 == sums[common.archive_name(version, target)], "sealed archive mismatch")
    return _expected_tools(version, target, sums, package.studio_sha256, package.cli_sha256, package.daemon_sha256, team, package.app_sha256)


def _expected_tools(version: str, target: str, sums: Mapping[str, str], studio: str,
                    cli: str, daemon: str, team: str, app_sha256: str | None = None) -> PackageEvidence:
    mac = target == "darwin-arm64"
    standalone = tuple((name, sums[name]) for name in standalone_names(version, target))
    if mac:
        require(bool(team.strip()), "missing trusted Apple team")
    else:
        require((cli, daemon) == (standalone[0][1], standalone[1][1]), "embedded tool mismatch")
    return PackageEvidence(target, sums[common.archive_name(version, target)], studio,
                           cli, daemon, team if mac else "", standalone, app_sha256)


def _windows_state(install: Path, *, installed: bool) -> str:
    command = r"""
$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
foreach ($folder in 'Programs','CommonPrograms') {
  $menu = Join-Path ([Environment]::GetFolderPath($folder)) 'InferYard Studio'
  if (Test-Path -LiteralPath $menu) { throw 'Unexpected Start Menu entry' }
}
$key = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Uninstall\InferYard Studio_is1'
if (Test-Path -LiteralPath $key) { (Get-ItemProperty -LiteralPath $key -Name InstallLocation).InstallLocation }
else { '-' }
[Environment]::GetEnvironmentVariable('Path','User')
"""
    result = subprocess.run(["powershell.exe", "-NoProfile", "-NonInteractive", "-Command", command],
                            capture_output=True, text=True, encoding="utf-8", check=True)
    location, _, user_path = result.stdout.partition("\n")
    require(Path(location) == install if installed else location == "-", "unexpected uninstall registration")
    return user_path


@contextmanager
def _windows(archive: Path, install: Path) -> Iterator[Path]:
    before = _windows_state(install, installed=False)
    flags = ["/VERYSILENT", "/SUPPRESSMSGBOXES", "/NORESTART"]
    uninstaller = install / "unins000.exe"
    try:
        subprocess.run([str(archive), "/SP-", *flags, "/NOICONS", "/TASKS=!addtopath", f"/DIR={install}"], check=True)
        require(_windows_state(install, installed=True) == before, "installer changed PATH")
        require(uninstaller.is_file(), "missing uninstaller")
        yield install
    finally:
        if uninstaller.is_file():
            subprocess.run([str(uninstaller), *flags], check=True)
        deadline = time.monotonic() + 30
        while install.exists() and time.monotonic() < deadline:
            time.sleep(0.1)
        require(not install.exists(), "installer residue")
        require(_windows_state(install, installed=False) == before, "uninstaller changed PATH")


@contextmanager
def _open(archive: Path, root: Path, target: str) -> Iterator[Path]:
    if target == "windows-amd64":
        with _windows(archive, root / "installed") as install:
            yield install
    elif target == "darwin-arm64":
        mount = root / "mounted"
        subprocess.run(["hdiutil", "attach", "-readonly", "-nobrowse", "-mountpoint", str(mount), str(archive)], check=True)
        try:
            yield mount
        finally:
            subprocess.run(["hdiutil", "detach", str(mount)], check=True)
    else:
        extracted = root / "extracted"
        extracted.mkdir()
        with tarfile.open(archive, "r:gz") as bundle:
            for member in bundle:
                require(member.isfile() or member.isdir(), "unexpected archive link or special file")
                bundle.extract(member, extracted, filter="data")
        yield extracted / archive.name.removesuffix(".tar.gz")


@contextmanager
def open_package(assets: Path, root: Path, product: ReleaseSource, expected: PackageEvidence) -> Iterator[Programs]:
    target = expected.target
    require(target == native_target(), "wrong acceptance host")
    archive = assets / common.archive_name(product.version, target)
    digest(archive, expected.archive)
    for name, sha in expected.standalone:
        digest(assets / name, sha)
    with _open(archive, root, target) as base:
        app = base / "InferYard Studio.app"
        parent = app / "Contents/MacOS" if target == "darwin-arm64" else base
        programs = Programs(parent / common.executable_name(target), base / common.packaged_cli_relpath(target),
                            base / common.packaged_daemon_relpath(target))
        files = ((programs.studio, expected.studio), (programs.cli, expected.cli), (programs.daemon, expected.daemon))
        for path, sha in files:
            require(path.resolve(strict=True) == path, "program escaped package")
            digest(path, sha)
        if target == "darwin-arm64":
            from release_workflow import app_digest

            require(app_digest(app) == expected.app_sha256, "mounted app digest mismatch")
            with (app / "Contents/Info.plist").open("rb") as stream:
                metadata = plistlib.load(stream)
            require(metadata.get("CFBundleExecutable") == programs.studio.name
                    and metadata.get("CFBundleShortVersionString") == product.version, "unexpected DMG app executable or version")
            verify_signed_artifacts(dmg_path=archive, app_path=app, team_id=expected.signing_team,
                                    cli_paths=[programs.cli, programs.daemon, *(assets / n for n, _ in expected.standalone)])
        yield programs
        for path, sha in files:
            digest(path, sha)
    digest(archive, expected.archive)
    for name, sha in expected.standalone:
        digest(assets / name, sha)
