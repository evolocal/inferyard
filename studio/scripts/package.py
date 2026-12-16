"""Assemble Studio distributions and strict single-target release packages."""

import argparse
import json
import plistlib
import shutil
import subprocess
import tarfile
import tempfile
from pathlib import Path

import release_common as common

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
    if "release" not in info["tags"]:
        raise ValueError(f"Refusing to package {executable}: rebuild with -tags release")


def require_verified_build(executable: Path, source_commit: str, target: str) -> dict[str, common.JsonData]:
    info = build_info(executable)
    common.validate_build_info(info, source_commit, target)
    return info


def packaged_binary_relpath(target: str) -> str:
    executable = common.executable_name(target)
    if target.startswith("darwin"):
        return f"InferYard Studio.app/Contents/MacOS/{executable}"
    return executable


def third_party_notices_text() -> str:
    sections: list[str] = []
    for error_code, path in THIRD_PARTY_NOTICE_SOURCES:
        if not path.is_file():
            raise ValueError(error_code)
        sections.append(path.read_text(encoding="utf-8").strip())
    return ("\n\n" + "=" * 80 + "\n\n").join(sections) + "\n"


def build_bundled_catalog_bytes() -> bytes:
    catalog_path = MODELS_SOURCE_DIR / "catalog.json"
    if not catalog_path.is_file():
        raise ValueError("catalog_missing")
    catalog = json.loads(catalog_path.read_text(encoding="utf-8"))
    evidence: dict[str, list[dict[str, common.JsonData]]] = {}
    evidence_dir = MODELS_SOURCE_DIR / "evidence"
    if evidence_dir.is_dir():
        for path in sorted(evidence_dir.glob("*.json")):
            doc = json.loads(path.read_text(encoding="utf-8"))
            artifact_id = doc.get("artifact_id")
            entries = doc.get("entries")
            if isinstance(artifact_id, str) and artifact_id and isinstance(entries, list):
                evidence[artifact_id] = [e for e in entries if isinstance(e, dict)]
    return (json.dumps({"catalog": catalog, "evidence": evidence}, ensure_ascii=False, indent=2) + "\n").encode("utf-8")


def assemble_distribution(directory: Path, version: str, target: str, binary: Path) -> None:
    executable = common.executable_name(target)
    if not LICENSE_SOURCE.is_file():
        raise ValueError("license_missing")
    notices = third_party_notices_text()
    bundled_catalog = build_bundled_catalog_bytes()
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
                               NSHighResolutionCapable=True, NSPrincipalClass="NSApplication"), output)
        return
    shutil.copy2(binary, directory / executable)
    shutil.copy2(LICENSE_SOURCE, directory / "LICENSE")
    (directory / "THIRD_PARTY_NOTICES.txt").write_text(notices, encoding="utf-8")
    (directory / "catalog.bundle.json").write_bytes(bundled_catalog)
    instructions = f"InferYard Studio {version} ({target})\n\n"
    if target.startswith("linux"):
        if not ICON_PNG_SOURCE.is_file():
            raise ValueError("icon_png_missing")
        shutil.copy2(ICON_PNG_SOURCE, directory / "icon.png")
        instructions += "Run: ./inferyard-studio\nNative UI: GTK 3 with OpenGL rendering. Desktop notifications need a notification service.\n"
    else:
        if not ICON_ICO_SOURCE.is_file():
            raise ValueError("icon_ico_missing")
        shutil.copy2(ICON_ICO_SOURCE, directory / "icon.ico")
        instructions += "Run: inferyard-studio.exe\nRequires Windows 10/11; native UI uses Direct3D 11.\n"
    instructions += (
        "\nOn launch, Studio automatically prepares the local runtime environment (uv, inferyard CLI, workspace directories, and hardware check) in a non-blocking top strip.\n"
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


def inno_path(path: Path) -> str:
    return str(path.resolve()).replace("/", "\\")


def make_windows_installer(archive: Path, distribution: Path) -> None:
    version = common.studio_version()
    executable = common.executable_name("windows-amd64")
    script = f"""[Setup]
AppName=InferYard Studio
AppVersion={version}
AppVerName=InferYard Studio {version}
AppPublisher=Xudong Guo
DefaultDirName={{autopf}}\\InferYard Studio
DefaultGroupName=InferYard Studio
PrivilegesRequired=lowest
PrivilegesRequiredOverridesAllowed=dialog
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
OutputDir={inno_path(archive.parent)}
OutputBaseFilename={archive.stem}
LicenseFile={inno_path(distribution / "LICENSE")}
InfoBeforeFile={inno_path(distribution / "README.txt")}
SetupIconFile={inno_path(distribution / "icon.ico")}
UninstallDisplayName=InferYard Studio
UninstallDisplayIcon={{app}}\\icon.ico
VersionInfoVersion={version}.0
VersionInfoCompany=Xudong Guo
VersionInfoDescription=InferYard Studio Installer
VersionInfoProductName=InferYard Studio
VersionInfoProductVersion={version}.0
DisableProgramGroupPage=yes
WizardStyle=modern
Compression=lzma2
SolidCompression=yes

[Files]
Source: "{inno_path(distribution / executable)}"; DestDir: "{{app}}"; Flags: ignoreversion
Source: "{inno_path(distribution / "LICENSE")}"; DestDir: "{{app}}"; Flags: ignoreversion
Source: "{inno_path(distribution / "THIRD_PARTY_NOTICES.txt")}"; DestDir: "{{app}}"; Flags: ignoreversion
Source: "{inno_path(distribution / "README.txt")}"; DestDir: "{{app}}"; Flags: ignoreversion
Source: "{inno_path(distribution / "icon.ico")}"; DestDir: "{{app}}"; Flags: ignoreversion
Source: "{inno_path(distribution / "catalog.bundle.json")}"; DestDir: "{{app}}"; Flags: ignoreversion

[Icons]
Name: "{{group}}\\InferYard Studio"; Filename: "{{app}}\\inferyard-studio.exe"; IconFilename: "{{app}}\\icon.ico"

[UninstallDelete]
Type: filesandordirs; Name: "{{app}}"
"""
    with tempfile.TemporaryDirectory() as directory:
        script_path = Path(directory) / "installer.iss"
        script_path.write_text(script, encoding="utf-8-sig")
        subprocess.run([
            r"C:\Program Files (x86)\Inno Setup 6\ISCC.exe", "/Qp", str(script_path)
        ], check=True)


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
            directory, version, target, root / "build" / target / common.executable_name(target)
        )
        print(f"{directory.relative_to(root)}: packaged")


def package_target(
    target: str,
    source_commit: str,
    out: Path,
    root: Path = common.STUDIO_ROOT,
    *,
    sign_identity: str | None = None,
    sign_keychain: str | None = None,
) -> dict[str, common.JsonData]:
    """Package one verified release target into a new output directory with a receipt."""
    if target not in common.TARGETS:
        raise ValueError(f"unknown target: {target}")
    if sign_keychain and not sign_identity:
        raise ValueError("sign_keychain requires sign_identity")
    common.require_source_commit(source_commit)
    binary = Path(root) / "build" / target / common.executable_name(target)
    if not binary.is_file():
        raise ValueError(f"build output missing: {binary}")
    info = require_verified_build(binary, source_commit, target)
    version = common.studio_version()
    out.mkdir(parents=True)
    try:
        distribution = common.distribution_name(version, target)
        assemble_distribution(out / distribution, version, target, binary)
        if sign_identity and target.startswith("darwin"):
            sign_macos_artifact(
                out / distribution / "InferYard Studio.app",
                sign_identity,
                sign_keychain,
                hardened_runtime=True,
            )
        archive = out / common.archive_name(version, target)
        make_archive(archive, out / distribution)
        if sign_identity and target.startswith("darwin"):
            sign_macos_artifact(
                archive,
                sign_identity,
                sign_keychain,
                hardened_runtime=False,
            )
        archive_raw = archive.read_bytes()
        binary_relpath = packaged_binary_relpath(target)
        binary_raw = (out / distribution / binary_relpath).read_bytes()
        receipt = {
            "kind": common.PACKAGE_KIND,
            "version": version,
            "source_commit": source_commit,
            "source_dirty": False,
            "target": target,
            "archive": common.file_record(archive.name, archive_raw),
            "binary": common.file_record(
                f"{distribution}/{binary_relpath}", binary_raw
            ),
            "build_info": info,
        }
        with (out / f"studio-package-{target}.json").open("x", encoding="utf-8") as stream:
            json.dump(receipt, stream, indent=2)
            stream.write("\n")
    except BaseException:
        shutil.rmtree(out, ignore_errors=True)
        raise
    return receipt


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--target", choices=common.TARGETS)
    parser.add_argument("--source-commit", help="full source SHA the build must match")
    parser.add_argument("--out", type=Path, help="new output directory for the package")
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
