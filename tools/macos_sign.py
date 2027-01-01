#!/usr/bin/env python3
"""macOS Developer ID signing, Apple notarization, and Gatekeeper verification for release CI."""

from __future__ import annotations

import argparse
import base64
import binascii
from concurrent.futures import ThreadPoolExecutor
import json
import os
import re
import secrets
import shutil
import subprocess
import sys
from collections.abc import Mapping, Sequence
from pathlib import Path
from typing import Protocol, TypedDict

REQUIRED_SECRET_ENVS: tuple[str, ...] = (
    "APPLE_TEAM_ID",
    "APPLE_API_KEY_ID",
    "APPLE_API_ISSUER_ID",
    "MACOS_CERT_P12_BASE64",
    "MACOS_CERT_P12_PASSWORD",
    "APPLE_API_KEY_P8_BASE64",
)

_TEAM_ID_RE = re.compile(r"^[A-Z0-9]{10}$")
_API_KEY_ID_RE = re.compile(r"^[A-Z0-9]{8,20}$")
_UUID_RE = re.compile(r"^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$")
_IDENTITY_LINE_RE = re.compile(
    r'^\s*\d+\)\s+([0-9A-Fa-f]{40})\s+"(Developer ID Application: [^"]+\(([A-Z0-9]{10})\))"\s*$'
)
_TEAM_LINE_RE = re.compile(r"^TeamIdentifier=([A-Z0-9]+)$", re.MULTILINE)
_AUTHORITY_LINE_RE = re.compile(r"^Authority=Developer ID Application: .+$", re.MULTILINE)
_FLAGS_LINE_RE = re.compile(r"^CodeDirectory\b.*\bflags=[^\n]*\(([^)]*)\)", re.MULTILINE)
_TIMESTAMP_LINE_RE = re.compile(r"^Timestamp=.+$", re.MULTILINE)
_APP_SANDBOX_TRUE_RE = re.compile(r"<key>\s*com\.apple\.security\.app-sandbox\s*</key>\s*<true\s*/>", re.DOTALL)
_XCODE_G2_REL = Path(
    "SharedFrameworks/DVTFoundation.framework/Versions/A/Resources/DeveloperIDCA-G2.cer"
)
_XCODE_G2_FALLBACK = Path("/Applications/Xcode.app/Contents") / _XCODE_G2_REL

class Runner(Protocol):
    def __call__(
        self,
        cmd: list[str],
        *,
        capture_output: bool = ...,
        text: bool = ...,
    ) -> subprocess.CompletedProcess[str]: ...


class _NotaryPayload(TypedDict, total=False):
    id: str
    status: str


def locate_developer_id_g2_ca(*, runner: Runner = subprocess.run) -> Path | None:
    """Locate Apple's Developer ID G2 intermediate CA bundled with Xcode (offline, no CDN fetch)."""
    proc = runner(["xcode-select", "-p"], capture_output=True, text=True)
    if proc.returncode == 0:
        dev_dir = proc.stdout.strip()
        if dev_dir:
            candidate = Path(dev_dir).parent / _XCODE_G2_REL
            if candidate.is_file():
                return candidate
    return _XCODE_G2_FALLBACK if _XCODE_G2_FALLBACK.is_file() else None


def _write_github_output(values: Mapping[str, str], output_path: str | None = None) -> None:
    target = output_path or os.environ.get("GITHUB_OUTPUT", "")
    if not target:
        return
    with Path(target).open("a", encoding="utf-8") as out:
        for key, val in values.items():
            out.write(f"{key}={val}\n")


def _run(
    cmd: Sequence[str], *, runner: Runner = subprocess.run, redact_cmd: str | None = None
) -> subprocess.CompletedProcess[str]:
    proc = runner(list(cmd), capture_output=True, text=True)
    if proc.returncode != 0:
        label = redact_cmd or " ".join(cmd)
        detail = (proc.stderr or proc.stdout or "").strip()
        raise SystemExit(f"{label} failed (exit {proc.returncode}): {detail}")
    return proc


def inspect_signing_env(env: Mapping[str, str]) -> tuple[bool, dict[str, str]]:
    """Return (enabled, cleaned_values); fail closed if secrets are only partially configured."""
    values = {name: env.get(name, "").strip() for name in REQUIRED_SECRET_ENVS}
    if not any(values.values()):
        return False, values
    missing = [name for name, val in values.items() if not val]
    if missing:
        raise SystemExit(
            "incomplete macOS signing configuration; missing required secret(s): "
            + ", ".join(missing)
        )
    if _TEAM_ID_RE.fullmatch(values["APPLE_TEAM_ID"]) is None:
        raise SystemExit("APPLE_TEAM_ID must be a 10-character uppercase alphanumeric Apple Team ID")
    if _API_KEY_ID_RE.fullmatch(values["APPLE_API_KEY_ID"]) is None:
        raise SystemExit("APPLE_API_KEY_ID has an unexpected format")
    if _UUID_RE.fullmatch(values["APPLE_API_ISSUER_ID"]) is None:
        raise SystemExit("APPLE_API_ISSUER_ID must be a UUID")
    return True, values


def _decode_base64_secret(name: str, encoded: str) -> bytes:
    try:
        raw = base64.b64decode("".join(encoded.split()), validate=True)
    except (binascii.Error, ValueError) as exc:
        raise SystemExit(f"{name} is not valid base64: {exc}") from exc
    if not raw:
        raise SystemExit(f"{name} decoded to empty bytes")
    return raw


def _write_private_file(path: Path, data: bytes) -> None:
    flags = os.O_WRONLY | os.O_CREAT | os.O_TRUNC | getattr(os, "O_NOFOLLOW", 0)
    fd = os.open(path, flags, 0o600)
    try:
        with os.fdopen(fd, "wb") as stream:
            stream.write(data)
    finally:
        os.chmod(path, 0o600)


def parse_user_keychains(stdout: str) -> list[str]:
    paths: list[str] = []
    for line in stdout.splitlines():
        cleaned = line.strip().strip('"')
        if cleaned and cleaned not in paths:
            paths.append(cleaned)
    return paths


def resolve_developer_id_identity(
    stdout: str, team_id: str, *, diagnostic_stdout: str = ""
) -> tuple[str, str]:
    """Resolve the unique Developer ID Application SHA-1 and display name for team_id."""
    all_dev_ids: list[tuple[str, str, str]] = []
    for line in stdout.splitlines():
        match = _IDENTITY_LINE_RE.match(line)
        if match:
            all_dev_ids.append((match.group(1).upper(), match.group(2), match.group(3)))
    matching = [(sha1, label) for sha1, label, tid in all_dev_ids if tid == team_id]
    if len(matching) == 1:
        return matching[0]
    if len(matching) > 1:
        raise SystemExit(
            f"ambiguous Developer ID Application identities for team {team_id}: "
            + ", ".join(label for _, label in matching)
        )
    if all_dev_ids:
        found = ", ".join(f"{label} (team {tid})" for _, label, tid in all_dev_ids)
        raise SystemExit(
            f"no Developer ID Application identity matched team {team_id}; found: {found}"
        )
    extra = f" | raw find-identity: {diagnostic_stdout.strip()}" if diagnostic_stdout.strip() else ""
    raise SystemExit(
        f"no valid Developer ID Application codesigning identity found for team {team_id}; "
        f"check that the .p12 includes its private key and Apple Developer ID G2 intermediate CA is trusted{extra}"
    )


def setup_signing_env(
    env: Mapping[str, str], state_root: Path, *, runner: Runner = subprocess.run
) -> dict[str, str]:
    """Create an isolated temporary keychain and .p8 key file for macOS release signing."""
    enabled, values = inspect_signing_env(env)
    if not enabled:
        print("macOS signing/notarization secrets not configured; continuing with unsigned build.")
        return {"enabled": "false", "identity": "", "keychain": "", "p8_path": "", "state_dir": ""}

    p12_bytes = _decode_base64_secret("MACOS_CERT_P12_BASE64", values["MACOS_CERT_P12_BASE64"])
    p8_bytes = _decode_base64_secret("APPLE_API_KEY_P8_BASE64", values["APPLE_API_KEY_P8_BASE64"])
    if b"BEGIN PRIVATE KEY" not in p8_bytes or b"END PRIVATE KEY" not in p8_bytes:
        raise SystemExit("APPLE_API_KEY_P8_BASE64 does not contain a PEM private key")

    state_dir = state_root / "inferyard-macos-signing"
    if state_dir.exists():
        shutil.rmtree(state_dir)
    state_dir.mkdir(parents=True, mode=0o700)
    os.chmod(state_dir, 0o700)

    keychain = state_dir / "signing.keychain-db"
    p12_path = state_dir / "cert.p12"
    p8_path = state_dir / "AuthKey.p8"
    kc_password = secrets.token_urlsafe(24)

    try:
        _write_private_file(p12_path, p12_bytes)
        _write_private_file(p8_path, p8_bytes)

        existing = parse_user_keychains(
            _run(["security", "list-keychains", "-d", "user"], runner=runner).stdout
        )
        _run(
            ["security", "create-keychain", "-p", kc_password, str(keychain)],
            runner=runner,
            redact_cmd="security create-keychain",
        )
        _run(["security", "set-keychain-settings", str(keychain)], runner=runner)
        _run(
            ["security", "unlock-keychain", "-p", kc_password, str(keychain)],
            runner=runner,
            redact_cmd="security unlock-keychain",
        )
        _run(
            [
                "security", "import", str(p12_path), "-k", str(keychain),
                "-P", values["MACOS_CERT_P12_PASSWORD"], "-f", "pkcs12", "-A",
                "-T", "/usr/bin/codesign", "-T", "/usr/bin/security",
            ],
            runner=runner,
            redact_cmd="security import .p12",
        )
        g2_ca = locate_developer_id_g2_ca(runner=runner)
        if g2_ca is not None:
            g2_proc = runner(
                ["security", "import", str(g2_ca), "-k", str(keychain), "-f", "x509", "-A"],
                capture_output=True,
                text=True,
            )
            g2_detail = (g2_proc.stderr or g2_proc.stdout or "").strip()
            if g2_proc.returncode != 0 and "already exists in the keychain" not in g2_detail.lower():
                raise SystemExit(
                    f"security import {g2_ca} failed (exit {g2_proc.returncode}): {g2_detail}"
                )
        _run(
            [
                "security", "set-key-partition-list", "-S", "apple-tool:,apple:,codesign:",
                "-s", "-k", kc_password, str(keychain),
            ],
            runner=runner,
            redact_cmd="security set-key-partition-list",
        )
        search_list = [str(keychain), *[p for p in existing if p != str(keychain)]]
        _run(["security", "list-keychains", "-d", "user", "-s", *search_list], runner=runner)
        p12_path.unlink(missing_ok=True)

        identities = _run(
            ["security", "find-identity", "-v", "-p", "codesigning", str(keychain)], runner=runner
        )
        try:
            sha1, label = resolve_developer_id_identity(identities.stdout, values["APPLE_TEAM_ID"])
        except SystemExit:
            raw_identities = runner(
                ["security", "find-identity", "-p", "codesigning", str(keychain)],
                capture_output=True,
                text=True,
            )
            sha1, label = resolve_developer_id_identity(
                identities.stdout,
                values["APPLE_TEAM_ID"],
                diagnostic_stdout=raw_identities.stdout if raw_identities.returncode == 0 else "",
            )
        print(f"Configured macOS Developer ID signing identity: {label}")
        return {
            "enabled": "true",
            "identity": sha1,
            "keychain": str(keychain),
            "p8_path": str(p8_path),
            "state_dir": str(state_dir),
        }
    except BaseException:
        cleanup_signing_env(keychain=keychain, state_dir=state_dir, runner=runner)
        raise


def cleanup_signing_env(
    *, keychain: Path | None, state_dir: Path | None, runner: Runner = subprocess.run
) -> None:
    """Remove the isolated temporary keychain from user search list and wipe secret files."""
    if keychain is not None:
        runner(["security", "delete-keychain", str(keychain)], capture_output=True, text=True)
        listed = runner(["security", "list-keychains", "-d", "user"], capture_output=True, text=True)
        if listed.returncode == 0:
            current = parse_user_keychains(listed.stdout)
            kc_str = str(keychain)
            if kc_str in current:
                remaining = [p for p in current if p != kc_str]
                if remaining:
                    runner(
                        ["security", "list-keychains", "-d", "user", "-s", *remaining],
                        capture_output=True,
                        text=True,
                    )
    if state_dir is not None and state_dir.exists():
        shutil.rmtree(state_dir, ignore_errors=True)


def _submit_notary(
    artifact: Path,
    *,
    p8_path: Path,
    key_id: str,
    issuer_id: str,
    runner: Runner = subprocess.run,
) -> str:
    auth_args = ["--key", str(p8_path), "--key-id", key_id, "--issuer", issuer_id]
    proc = runner(
        ["xcrun", "notarytool", "submit", str(artifact), *auth_args, "--wait", "--timeout", "25m", "--output-format", "json"],
        capture_output=True,
        text=True,
    )
    payload: _NotaryPayload = {}
    try:
        parsed = json.loads(proc.stdout or "{}")
        if isinstance(parsed, dict):
            payload = parsed
    except json.JSONDecodeError:
        payload = {}

    submission_id = str(payload.get("id") or "")
    status = str(payload.get("status") or "")
    if proc.returncode == 0 and status == "Accepted":
        print(f"Notarized {artifact.name}: status={status} id={submission_id}", flush=True)
        return submission_id

    log_detail = ""
    if submission_id:
        log_proc = runner(
            ["xcrun", "notarytool", "log", submission_id, *auth_args], capture_output=True, text=True
        )
        log_detail = (log_proc.stdout or log_proc.stderr or "").strip()
    detail = (proc.stderr or proc.stdout or "").strip()
    raise SystemExit(
        f"Apple notarization failed for {artifact.name} (status={status or 'unknown'} "
        f"id={submission_id or 'none'}): {detail}\n{log_detail}".strip()
    )


def sign_and_notarize(
    *,
    dmg_path: Path,
    cli_paths: Sequence[Path],
    identity: str,
    keychain: Path,
    p8_path: Path,
    key_id: str,
    issuer_id: str,
    state_dir: Path,
    runner: Runner = subprocess.run,
) -> None:
    """Sign standalone Darwin CLI binaries, notarize DMG + CLI bundle, and staple the DMG."""
    if not dmg_path.is_file():
        raise SystemExit(f"DMG not found for notarization: {dmg_path}")
    seen_cli_names: set[str] = set()
    for cli in cli_paths:
        if not cli.is_file():
            raise SystemExit(f"CLI binary not found for signing: {cli}")
        if cli.name in seen_cli_names:
            raise SystemExit(f"duplicate CLI binary basename for notarization: {cli.name}")
        seen_cli_names.add(cli.name)
    for cli in cli_paths:
        _run(
            [
                "codesign", "--force", "--options", "runtime", "--timestamp",
                "--keychain", str(keychain), "--sign", identity, str(cli),
            ],
            runner=runner,
        )

    if not cli_paths:
        _submit_notary(dmg_path, p8_path=p8_path, key_id=key_id, issuer_id=issuer_id, runner=runner)
        _run(["xcrun", "stapler", "staple", str(dmg_path)], runner=runner)
        return

    stage_dir = state_dir / "cli-notary-stage"
    zip_path = state_dir / "darwin-cli-notary.zip"
    if stage_dir.exists():
        shutil.rmtree(stage_dir)
    zip_path.unlink(missing_ok=True)
    stage_dir.mkdir(parents=True, mode=0o700)
    try:
        for cli in cli_paths:
            shutil.copy2(cli, stage_dir / cli.name)
        _run(["ditto", "-c", "-k", str(stage_dir), str(zip_path)], runner=runner)
        errors: list[str] = []
        with ThreadPoolExecutor(max_workers=2) as pool:
            futures = (
                pool.submit(_submit_notary, dmg_path, p8_path=p8_path, key_id=key_id, issuer_id=issuer_id, runner=runner),
                pool.submit(_submit_notary, zip_path, p8_path=p8_path, key_id=key_id, issuer_id=issuer_id, runner=runner),
            )
            for fut in futures:
                try:
                    fut.result()
                except SystemExit as exc:
                    errors.append(str(exc))
        if errors:
            raise SystemExit("\n\n".join(errors))
        _run(["xcrun", "stapler", "staple", str(dmg_path)], runner=runner)
    finally:
        shutil.rmtree(stage_dir, ignore_errors=True)
        zip_path.unlink(missing_ok=True)


def assert_codesign_metadata(
    output: str, *, artifact_label: str, team_id: str, require_runtime: bool
) -> None:
    """Verify Developer ID Authority, TeamIdentifier, timestamp, and Hardened Runtime in codesign -dvv."""
    if _AUTHORITY_LINE_RE.search(output) is None:
        raise SystemExit(f"{artifact_label}: missing Developer ID Application Authority in signature")
    team_match = _TEAM_LINE_RE.search(output)
    if team_match is None or team_match.group(1) != team_id:
        got = team_match.group(1) if team_match else "<missing>"
        raise SystemExit(f"{artifact_label}: expected TeamIdentifier={team_id}, got {got}")
    if _TIMESTAMP_LINE_RE.search(output) is None:
        raise SystemExit(f"{artifact_label}: missing secure Timestamp in signature")
    if require_runtime:
        flags_match = _FLAGS_LINE_RE.search(output)
        flags = {tok.strip() for tok in (flags_match.group(1).split(",") if flags_match else [])}
        if "runtime" not in flags:
            raise SystemExit(f"{artifact_label}: missing Hardened Runtime flag in signature")


def assert_non_sandboxed_entitlements(output: str, *, artifact_label: str) -> None:
    """Reject accidental App Sandbox entitlement that breaks local engines, sockets, and hostlock."""
    if _APP_SANDBOX_TRUE_RE.search(output) is not None:
        raise SystemExit(f"{artifact_label}: unexpected com.apple.security.app-sandbox entitlement")


def verify_signed_artifacts(
    *,
    dmg_path: Path,
    app_path: Path,
    cli_paths: Sequence[Path],
    team_id: str,
    runner: Runner = subprocess.run,
) -> None:
    """Verify Developer ID signatures, Hardened Runtime, non-sandbox boundary, notarization, and Gatekeeper."""
    _run(["codesign", "--verify", "--verbose=2", str(dmg_path)], runner=runner)
    dmg_info = _run(["codesign", "-dvv", str(dmg_path)], runner=runner)
    assert_codesign_metadata(dmg_info.stderr + "\n" + dmg_info.stdout, artifact_label=dmg_path.name, team_id=team_id, require_runtime=False)
    _run(["xcrun", "stapler", "validate", str(dmg_path)], runner=runner)
    _run(["spctl", "--assess", "--type", "open", "--context", "context:primary-signature", "--verbose=4", str(dmg_path)], runner=runner)

    _run(["codesign", "--verify", "--deep", "--strict", "--verbose=2", str(app_path)], runner=runner)
    app_info = _run(["codesign", "-dvv", str(app_path)], runner=runner)
    assert_codesign_metadata(app_info.stderr + "\n" + app_info.stdout, artifact_label=app_path.name, team_id=team_id, require_runtime=True)
    app_ent = _run(["codesign", "-d", "--entitlements", ":-", str(app_path)], runner=runner)
    assert_non_sandboxed_entitlements(app_ent.stdout + "\n" + app_ent.stderr, artifact_label=app_path.name)
    _run(["spctl", "--assess", "--type", "execute", "--verbose=4", str(app_path)], runner=runner)

    for cli in cli_paths:
        _run(["codesign", "--verify", "--strict", "--verbose=2", str(cli)], runner=runner)
        cli_info = _run(["codesign", "-dvv", str(cli)], runner=runner)
        assert_codesign_metadata(cli_info.stderr + "\n" + cli_info.stdout, artifact_label=cli.name, team_id=team_id, require_runtime=True)
        cli_ent = _run(["codesign", "-d", "--entitlements", ":-", str(cli)], runner=runner)
        assert_non_sandboxed_entitlements(cli_ent.stdout + "\n" + cli_ent.stderr, artifact_label=cli.name)
    print(f"Verified macOS Developer ID signature, non-sandbox boundary, notarization, and Gatekeeper for team {team_id}.")


def main(argv: Sequence[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="cmd", required=True)
    sub.add_parser("setup").add_argument("--state-root", type=Path, required=True)
    notarize_p = sub.add_parser("notarize")
    notarize_p.add_argument("--dmg", type=Path, required=True)
    notarize_p.add_argument("--cli", type=Path, action="append", default=[])
    notarize_p.add_argument("--identity", required=True)
    notarize_p.add_argument("--keychain", type=Path, required=True)
    notarize_p.add_argument("--p8", type=Path, required=True)
    notarize_p.add_argument("--state-dir", type=Path, required=True)
    verify_p = sub.add_parser("verify")
    verify_p.add_argument("--dmg", type=Path, required=True)
    verify_p.add_argument("--app", type=Path, required=True)
    verify_p.add_argument("--cli", type=Path, action="append", default=[])
    verify_p.add_argument("--team-id", required=True)
    cleanup_p = sub.add_parser("cleanup")
    cleanup_p.add_argument("--keychain", type=Path, default=None)
    cleanup_p.add_argument("--state-dir", type=Path, default=None)
    args = parser.parse_args(argv)
    if args.cmd == "setup":
        _write_github_output(setup_signing_env(os.environ, args.state_root))
        return 0
    if args.cmd == "notarize":
        sign_and_notarize(
            dmg_path=args.dmg, cli_paths=args.cli, identity=args.identity, keychain=args.keychain,
            p8_path=args.p8, key_id=os.environ["APPLE_API_KEY_ID"].strip(),
            issuer_id=os.environ["APPLE_API_ISSUER_ID"].strip(), state_dir=args.state_dir,
        )
        return 0
    if args.cmd == "verify":
        verify_signed_artifacts(dmg_path=args.dmg, app_path=args.app, cli_paths=args.cli, team_id=args.team_id.strip())
        return 0
    if args.cmd == "cleanup":
        cleanup_signing_env(keychain=args.keychain, state_dir=args.state_dir)
        return 0
    return 1


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
