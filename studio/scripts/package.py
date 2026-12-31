"""Assemble Studio distributions and strict single-target release packages."""

import argparse
import json
import os
import plistlib
import shutil
import subprocess
import tarfile
import tempfile
from pathlib import Path

import release_common as common
import windows_installer

REPO_ROOT = Path(__file__).resolve().parents[2]
LICENSE_SOURCE = REPO_ROOT / "LICENSE"
MODELS_SOURCE_DIR = REPO_ROOT / "models"
DOTS_LICENSE_SOURCE = Path(__file__).resolve().parents[1] / "internal" / "dots" / "LICENSE"
KUBAI_LICENSE_SOURCE = (
    Path(__file__).resolve().parents[1] / "internal" / "icons" / "kubai" / "LICENSE"
)
THIRD_PARTY_NOTICE_SOURCES = (
    ("dots_license_missing", DOTS_LICENSE_SOURCE),
    ("kubai_license_missing", KUBAI_LICENSE_SOURCE),
)
RESOURCES_DIR = Path(__file__).resolve().parents[1] / "resources"
ICON_PNG_SOURCE = RESOURCES_DIR / "icon.png"
ICON_ICNS_SOURCE = RESOURCES_DIR / "icon.icns"
ICON_ICO_SOURCE = RESOURCES_DIR / "icon.ico"


def build_info(executable: Path) -> dict[str, common.JsonData]:
    result = subprocess.run(
        ["go", "version", "-m", "-json", str(executable)],
        check=True, capture_output=True, text=True,
    )
    data = json.loads(result.stdout)
    settings = {item["Key"]: item["Value"] for item in data.get("Settings", [])}
    return {
        "go_version": data.get("GoVersion"),
        "goos": settings.get("GOOS"),
        "goarch": settings.get("GOARCH"),
        "tags": sorted(settings.get("-tags", "").replace(",", " ").split()),
        "vcs_modified": settings.get("vcs.modified") == "true",
        "vcs_revision": settings.get("vcs.revision"),
        "vcs_time": settings.get("vcs.time"),
    }


def require_release_build(executable: Path) -> None:
    info = build_info(executable)
    if "release" not in info["tags"] or "mygo_noinspector" not in info["tags"]:
        raise ValueError(
            f"Refusing to package {executable}: rebuild with -tags release,mygo_noinspector"
        )


def require_verified_build(executable: Path, source_commit: str, target: str) -> dict[str, common.JsonData]:
    info = build_info(executable)
    common.validate_build_info(info, source_commit, target)
    return info


def require_verified_cli_build(
    executable: Path, source_commit: str, target: str
) -> dict[str, common.JsonData]:
    info = build_info(executable)
    common.validate_cli_build_info(info, source_commit, target)
    return info


def require_verified_daemon_build(
    executable: Path, source_commit: str, target: str
) -> dict[str, common.JsonData]:
    info = build_info(executable)
    common.validate_cli_build_info(info, source_commit, target)
    return info


def packaged_binary_relpath(target: str) -> str:
    executable = common.executable_name(target)
    if target.startswith("darwin"):
        return f"InferYard Studio.app/Contents/MacOS/{executable}"
    return executable


def packaged_cli_relpath(target: str) -> str:
    return common.packaged_cli_relpath(target)


def packaged_daemon_relpath(target: str) -> str:
    return common.packaged_daemon_relpath(target)


def third_party_notices_text() -> str:
    sections: list[str] = []
    for error_code, path in THIRD_PARTY_NOTICE_SOURCES:
        if not path.is_file():
            raise ValueError(error_code)
        sections.append(path.read_text(encoding="utf-8").strip())
    return ("\n\n" + "=" * 80 + "\n\n").join(sections) + "\n"


def load_validated_catalog_bundle(bundle_path: Path) -> bytes:
    if not bundle_path.is_file():
        raise ValueError(f"catalog_bundle_missing: {bundle_path}")
    raw = bundle_path.read_bytes()
    doc = json.loads(raw.decode("utf-8"))
    if not isinstance(doc, dict):
        raise ValueError("catalog_bundle_invalid")
    for key in ("catalog", "evidence", "security"):
        if not isinstance(doc.get(key), dict):
            raise ValueError(f"catalog_bundle_missing_{key}")
    return raw


def build_bundled_catalog_bytes(catalog_bundle: Path | None = None) -> bytes:
    if catalog_bundle is not None:
        return load_validated_catalog_bundle(catalog_bundle)
    if not (MODELS_SOURCE_DIR / "catalog.json").is_file():
        raise ValueError("catalog_missing")
    if not (MODELS_SOURCE_DIR / "security-policy.json").is_file():
        raise ValueError("security_policy_missing")
    with tempfile.TemporaryDirectory(prefix="inferyard-package-catalog-") as tmp:
        out_path = Path(tmp) / "catalog.bundle.json"
        subprocess.run(
            [
                "go", "run", "./cmd/inferyard", "catalog", "build-bundle",
                "--models-dir", str(MODELS_SOURCE_DIR),
                "--out", str(out_path),
            ],
            cwd=REPO_ROOT,
            check=True,
        )
        return load_validated_catalog_bundle(out_path)


def assemble_distribution(
    directory: Path,
    version: str,
    target: str,
    binary: Path,
    cli_binary: Path | None = None,
    *,
    daemon_binary: Path | None = None,
    catalog_bundle: Path | None = None,
) -> None:
    executable = common.executable_name(target)
    if not LICENSE_SOURCE.is_file():
        raise ValueError("license_missing")
    if cli_binary is not None and not cli_binary.is_file():
        raise ValueError(f"cli build output missing: {cli_binary}")
    if daemon_binary is not None and not daemon_binary.is_file():
        raise ValueError(f"daemon build output missing: {daemon_binary}")
    notices = third_party_notices_text()
    bundled_catalog = build_bundled_catalog_bytes(catalog_bundle=catalog_bundle)
    directory.mkdir(parents=True)
    if target.startswith("darwin"):
        if not ICON_ICNS_SOURCE.is_file():
            raise ValueError("icon_icns_missing")
        bundle = directory / "InferYard Studio.app" / "Contents"
        (bundle / "MacOS").mkdir(parents=True)
        (bundle / "Resources").mkdir(parents=True)
        for loc in ("en", "zh-Hans"):
            (bundle / "Resources" / f"{loc}.lproj").mkdir(parents=True, exist_ok=True)
        shutil.copy2(binary, bundle / "MacOS" / executable)
        for src, rel in ((cli_binary, packaged_cli_relpath(target)), (daemon_binary, packaged_daemon_relpath(target))):
            if src is not None:
                dest = directory / rel
                shutil.copy2(src, dest)
                os.chmod(dest, 0o755)
        shutil.copy2(ICON_ICNS_SOURCE, bundle / "Resources" / "AppIcon.icns")
        shutil.copy2(LICENSE_SOURCE, bundle / "Resources" / "LICENSE")
        (bundle / "Resources" / "THIRD_PARTY_NOTICES.txt").write_text(notices, encoding="utf-8")
        (bundle / "Resources" / "catalog.bundle.json").write_bytes(bundled_catalog)
        with (bundle / "Info.plist").open("wb") as output:
            plistlib.dump(dict(CFBundleExecutable=executable, CFBundleIdentifier="com.inferyard.studio",
                               CFBundleName="InferYard Studio", CFBundleDisplayName="InferYard Studio",
                               CFBundleDevelopmentRegion="en",
                               CFBundleLocalizations=["en", "zh-Hans"],
                               CFBundleIconFile="AppIcon",
                               CFBundlePackageType="APPL", CFBundleVersion=version,
                               CFBundleShortVersionString=version, LSMinimumSystemVersion="12.0",
                               CFBundleURLTypes=[dict(
                                   CFBundleURLName="com.inferyard.studio.deeplink",
                                   CFBundleURLSchemes=["inferyard"],
                               )],
                               NSHighResolutionCapable=True, NSPrincipalClass="NSApplication"), output)
        return
    shutil.copy2(binary, directory / executable)
    for src, rel in ((cli_binary, packaged_cli_relpath(target)), (daemon_binary, packaged_daemon_relpath(target))):
        if src is not None:
            dest = directory / rel
            dest.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(src, dest)
            if target.startswith("linux"):
                os.chmod(dest, 0o755)
    shutil.copy2(LICENSE_SOURCE, directory / "LICENSE")
    (directory / "THIRD_PARTY_NOTICES.txt").write_text(notices, encoding="utf-8")
    (directory / "catalog.bundle.json").write_bytes(bundled_catalog)
    instructions = f"InferYard Studio {version} ({target})\n\n"
    if target.startswith("linux"):
        if not ICON_PNG_SOURCE.is_file():
            raise ValueError("icon_png_missing")
        shutil.copy2(ICON_PNG_SOURCE, directory / "icon.png")
        instructions += (
            "Run: ./inferyard-studio\n"
            "CLI: ./inferyard\n"
            "Daemon: ./inferyardd\n"
            "Native UI: GTK 4 (Wayland/X11). Desktop notifications need a notification service.\n"
        )
    else:
        if not ICON_ICO_SOURCE.is_file():
            raise ValueError("icon_ico_missing")
        shutil.copy2(ICON_ICO_SOURCE, directory / "icon.ico")
        instructions += (
            "Run: inferyard-studio.exe\n"
            "CLI: bin\\inferyard.exe (added to user PATH by installer)\n"
            "Daemon: bin\\inferyardd.exe\n"
            "Requires Windows 10/11; native UI uses Direct3D 11.\n"
        )
    instructions += (
        "\nStudio uses its built-in benchmark core and bundles the matching inferyard CLI. "
        "On launch, it checks hardware and prepares the workspace directories.\n"
        "Adjust the unified Workspace Directory, download source, or HTTP(S) proxy inline or in Settings.\n"
        "Desktop application with MyGo native UI and reports rendered from studio.json in the main window.\n"
        "Studio starts and manages the model engine, stops its owned engine on shutdown (unless keep-running is enabled), and never restarts it automatically.\n"
        "Unsigned build; not notarized.\n"
    )
    (directory / "README.txt").write_text(instructions)


def make_dmg(archive: Path, distribution: Path) -> None:
    app_source = distribution / "InferYard Studio.app"
    if not app_source.is_dir():
        raise ValueError("app_bundle_missing")
    with tempfile.TemporaryDirectory() as staging_dir:
        staging = Path(staging_dir)
        shutil.copytree(app_source, staging / "InferYard Studio.app", symlinks=True)
        (staging / "Applications").symlink_to("/Applications")
        subprocess.run([
            "hdiutil", "create", "-fs", "HFS+", "-format", "UDZO",
            "-volname", "InferYard Studio", "-srcfolder", str(staging), str(archive),
        ], check=True)


inno_path = windows_installer.inno_path


def make_windows_installer(archive: Path, distribution: Path) -> None:
    windows_installer.compile_windows_installer(
        archive, distribution, common.studio_version(), run=subprocess.run
    )


def sign_macos_artifact(
    path: Path,
    identity: str,
    keychain: str | None = None,
    *,
    hardened_runtime: bool,
) -> None:
    command = ["codesign", "--force"]
    if hardened_runtime:
        command.extend(["--options", "runtime"])
    command.extend(["--timestamp", "--sign", identity])
    if keychain:
        command.extend(["--keychain", keychain])
    command.append(str(path))
    subprocess.run(command, check=True)


def make_archive(archive: Path, distribution: Path) -> None:
    if archive.suffix == ".dmg":
        make_dmg(archive, distribution)
    elif archive.suffix == ".exe":
        make_windows_installer(archive, distribution)
    else:
        with tarfile.open(archive, "x:gz") as bundle:
            bundle.add(distribution, arcname=distribution.name)


def package(root: Path) -> None:
    """Development entry used by build-all.sh: preflight everything, then write dist/."""
    root = Path(root)
    for target in common.TARGETS:
        require_release_build(root / "build" / target / common.executable_name(target))
        cli_binary = root / "build" / target / common.cli_executable_name(target)
        if not cli_binary.is_file():
            raise ValueError(f"cli build output missing: {cli_binary}")
        daemon_binary = root / "build" / target / common.daemon_executable_name(target)
        if not daemon_binary.is_file():
            raise ValueError(f"daemon build output missing: {daemon_binary}")
    version = common.studio_version()
    directories = [
        root / "dist" / common.distribution_name(version, target) for target in common.TARGETS
    ]
    existing = [str(directory) for directory in directories if directory.exists()]
    if existing:
        raise FileExistsError(
            "distribution already exists; remove dist/ outputs first: " + ", ".join(existing)
        )
    for target, directory in zip(common.TARGETS, directories):
        assemble_distribution(
            directory,
            version,
            target,
            root / "build" / target / common.executable_name(target),
            root / "build" / target / common.cli_executable_name(target),
            daemon_binary=root / "build" / target / common.daemon_executable_name(target),
        )
        print(f"{directory.relative_to(root)}: packaged")


def package_target(
    target: str,
    source_commit: str,
    out: Path,
    root: Path = common.STUDIO_ROOT,
    *,
    cli_binary: Path | None = None,
    daemon_binary: Path | None = None,
    catalog_bundle: Path | None = None,
    sign_identity: str | None = None,
    sign_keychain: str | None = None,
) -> dict[str, common.JsonData]:
    """Package one verified release target into an output directory with a receipt."""
    if target not in common.TARGETS:
        raise ValueError(f"unknown target: {target}")
    if sign_keychain and not sign_identity:
        raise ValueError("sign_keychain requires sign_identity")
    common.require_source_commit(source_commit)
    binary = Path(root) / "build" / target / common.executable_name(target)
    if not binary.is_file():
        raise ValueError(f"build output missing: {binary}")
    resolved_cli = (
        Path(cli_binary)
        if cli_binary is not None
        else Path(root) / "build" / target / common.cli_executable_name(target)
    )
    if not resolved_cli.is_file():
        raise ValueError(f"cli build output missing: {resolved_cli}")
    resolved_daemon = (
        Path(daemon_binary)
        if daemon_binary is not None
        else Path(root) / "build" / target / common.daemon_executable_name(target)
    )
    if not resolved_daemon.is_file():
        raise ValueError(f"daemon build output missing: {resolved_daemon}")
    info = require_verified_build(binary, source_commit, target)
    require_verified_cli_build(resolved_cli, source_commit, target)
    require_verified_daemon_build(resolved_daemon, source_commit, target)
    version = common.studio_version()
    distribution = common.distribution_name(version, target)
    dist_dir = out / distribution
    archive = out / common.archive_name(version, target)
    receipt_path = out / f"studio-package-{target}.json"
    existing = [str(path) for path in (dist_dir, archive, receipt_path) if path.exists()]
    if existing:
        raise FileExistsError("package outputs already exist: " + ", ".join(existing))
    out_existed = out.exists()
    out.mkdir(parents=True, exist_ok=True)
    try:
        assemble_distribution(
            dist_dir, version, target, binary, resolved_cli,
            daemon_binary=resolved_daemon, catalog_bundle=catalog_bundle,
        )
        if sign_identity and target.startswith("darwin"):
            for rel in (packaged_cli_relpath(target), packaged_daemon_relpath(target), "InferYard Studio.app"):
                sign_macos_artifact(dist_dir / rel, sign_identity, sign_keychain, hardened_runtime=True)
        make_archive(archive, dist_dir)
        if sign_identity and target.startswith("darwin"):
            sign_macos_artifact(archive, sign_identity, sign_keychain, hardened_runtime=False)
        archive_raw = archive.read_bytes()
        binary_relpath = packaged_binary_relpath(target)
        binary_raw = (dist_dir / binary_relpath).read_bytes()
        cli_relpath = packaged_cli_relpath(target)
        cli_raw = (dist_dir / cli_relpath).read_bytes()
        daemon_relpath = packaged_daemon_relpath(target)
        daemon_raw = (dist_dir / daemon_relpath).read_bytes()
        receipt = {
            "kind": common.PACKAGE_KIND,
            "version": version,
            "source_commit": source_commit,
            "source_dirty": False,
            "target": target,
            "archive": common.file_record(archive.name, archive_raw),
            "binary": common.file_record(f"{distribution}/{binary_relpath}", binary_raw),
            "cli_binary": common.file_record(f"{distribution}/{cli_relpath}", cli_raw),
            "daemon_binary": common.file_record(f"{distribution}/{daemon_relpath}", daemon_raw),
            "build_info": info,
        }
        with receipt_path.open("x", encoding="utf-8") as stream:
            json.dump(receipt, stream, indent=2)
            stream.write("\n")
    except BaseException:
        if not out_existed:
            shutil.rmtree(out, ignore_errors=True)
        else:
            shutil.rmtree(dist_dir, ignore_errors=True)
            archive.unlink(missing_ok=True)
            receipt_path.unlink(missing_ok=True)
        raise
    return receipt


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--target", choices=common.TARGETS)
    parser.add_argument("--source-commit", help="full source SHA the build must match")
    parser.add_argument("--out", type=Path, help="output directory for the package")
    parser.add_argument(
        "--cli-binary",
        type=Path,
        help="path to standalone inferyard CLI binary (defaults to build/<target>/inferyard[.exe])",
    )
    parser.add_argument(
        "--daemon-binary",
        type=Path,
        help="path to standalone inferyardd daemon binary (defaults to build/<target>/inferyardd[.exe])",
    )
    parser.add_argument(
        "--catalog-bundle",
        type=Path,
        help="optional pre-built catalog.bundle.json (defaults to building via inferyard catalog build-bundle)",
    )
    parser.add_argument("--sign-identity", help="macOS codesign identity (SHA-1 or Common Name)")
    parser.add_argument("--sign-keychain", help="optional macOS keychain path for codesign")
    args = parser.parse_args()
    if args.target is None:
        package(Path(__file__).resolve().parent.parent)
        return
    if args.out is None:
        parser.error("--out is required with --target")
    receipt = package_target(
        args.target,
        args.source_commit,
        args.out,
        cli_binary=args.cli_binary,
        daemon_binary=args.daemon_binary,
        catalog_bundle=args.catalog_bundle,
        sign_identity=args.sign_identity,
        sign_keychain=args.sign_keychain,
    )
    print(json.dumps({
        "receipt": str(args.out / f"studio-package-{args.target}.json"),
        "target": args.target,
        "version": receipt["version"],
        "source_commit": receipt["source_commit"],
    }))


if __name__ == "__main__":
    main()
