#!/usr/bin/env python3
"""Mint short-lived ephemeral Tailscale auth keys from an OAuth client for L4 tsnet E2E."""

from __future__ import annotations

import argparse
import base64
import getpass
import json
import os
import stat
import subprocess
import sys
from collections.abc import Callable, Mapping, Sequence
from dataclasses import dataclass
from pathlib import Path
from typing import NotRequired, Protocol, TypedDict
from urllib import error as url_error, parse as url_parse, request as url_request

KEYCHAIN_SERVICE = "inferyard-ci-ts-oauth"
KEYCHAIN_ACCOUNT = "default"
DEFAULT_OAUTH_FILE = Path.home() / ".config/inferyard-ci/ts-oauth.json"
DEFAULT_API_BASE = "https://api.tailscale.com"
DEFAULT_TAG = "tag:inferyard-ci"
_KEYCHAIN_B64_PREFIX = "b64:"


class MintError(RuntimeError):
    """Raised when loading OAuth credentials or minting Tailscale keys fails."""


@dataclass(frozen=True)
class OAuthCredentials:
    client_id: str
    client_secret: str
    tailnet: str
    source: str


class MintedKeyEntry(TypedDict):
    path: str
    key_id: str
    expires: str | None
    ephemeral: NotRequired[bool]
    reusable: NotRequired[bool]
    tags: NotRequired[list[str]]


class MintSummary(TypedDict):
    source: str
    tailnet: NotRequired[str]
    keys: list[MintedKeyEntry]


class HTTPPostFn(Protocol):
    def __call__(
        self, url: str, *, data: bytes, headers: Mapping[str, str], timeout: float
    ) -> tuple[int, bytes]: ...


class CommandRunner(Protocol):
    def __call__(
        self, args: Sequence[str], *, input_text: str | None = None
    ) -> subprocess.CompletedProcess[str]: ...


def _default_runner(
    args: Sequence[str], *, input_text: str | None = None
) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        list(args),
        input=input_text,
        capture_output=True,
        text=True,
        encoding="utf-8",
        errors="replace",
        check=False,
    )


def _default_http_post(
    url: str, *, data: bytes, headers: Mapping[str, str], timeout: float
) -> tuple[int, bytes]:
    req = url_request.Request(url, data=data, headers=dict(headers), method="POST")
    try:
        with url_request.urlopen(req, timeout=timeout) as resp:
            return int(resp.status), resp.read()
    except url_error.HTTPError as exc:
        body = exc.read()
        exc.close()
        return int(exc.code), body
    except url_error.URLError as exc:
        raise MintError(f"network error calling Tailscale API: {exc.reason}") from exc


def write_private_file(path: Path, text: str) -> Path:
    """Write text atomically to path with 0700 parent dir and 0600 file permissions."""
    resolved = path.expanduser().resolve()
    resolved.parent.mkdir(parents=True, exist_ok=True)
    if os.name == "posix":
        os.chmod(resolved.parent, 0o700)
    flags = os.O_WRONLY | os.O_CREAT | os.O_TRUNC | getattr(os, "O_NOFOLLOW", 0)
    fd = os.open(resolved, flags, 0o600)
    try:
        with os.fdopen(fd, "wb") as fh:
            fh.write(text.encode("utf-8"))
    finally:
        if os.name == "posix":
            os.chmod(resolved, 0o600)
    return resolved


def _parse_oauth_payload(raw: str, *, source: str) -> OAuthCredentials:
    text = raw.strip()
    if text.startswith(_KEYCHAIN_B64_PREFIX):
        try:
            text = base64.b64decode(text[len(_KEYCHAIN_B64_PREFIX) :].encode("ascii")).decode("utf-8")
        except Exception as exc:
            raise MintError(f"corrupt base64 OAuth credential in {source}") from exc
    try:
        doc = json.loads(text)
    except json.JSONDecodeError as exc:
        raise MintError(f"invalid JSON in OAuth credential ({source})") from exc
    if not isinstance(doc, dict):
        raise MintError(f"OAuth credential ({source}) must be a JSON object")
    cid = str(doc.get("client_id") or "").strip()
    secret = str(doc.get("client_secret") or "").strip()
    tailnet = str(doc.get("tailnet") or "-").strip() or "-"
    if not cid or not secret:
        raise MintError(f"OAuth credential ({source}) missing client_id or client_secret")
    return OAuthCredentials(client_id=cid, client_secret=secret, tailnet=tailnet, source=source)


def _check_private_file_mode(path: Path) -> None:
    if os.name != "posix":
        return
    mode = stat.S_IMODE(path.stat().st_mode)
    if mode & 0o077:
        raise MintError(
            f"OAuth credential file {path} has overly permissive mode {oct(mode)}; require 0600"
        )


def load_oauth_credentials(
    *,
    env: Mapping[str, str] | None = None,
    oauth_file: Path | None = None,
    platform_name: str = sys.platform,
    runner: CommandRunner = _default_runner,
) -> OAuthCredentials | None:
    """Resolve OAuth credentials from env -> macOS Keychain -> 0600 JSON file."""
    src_env = os.environ if env is None else env
    env_id = src_env.get("INFERYARD_TS_OAUTH_CLIENT_ID", "").strip()
    env_secret = src_env.get("INFERYARD_TS_OAUTH_CLIENT_SECRET", "").strip()
    if env_id or env_secret:
        if not (env_id and env_secret):
            raise MintError("both INFERYARD_TS_OAUTH_CLIENT_ID and INFERYARD_TS_OAUTH_CLIENT_SECRET must be set")
        tailnet = src_env.get("INFERYARD_TS_OAUTH_TAILNET", "-").strip() or "-"
        return OAuthCredentials(client_id=env_id, client_secret=env_secret, tailnet=tailnet, source="env")

    if platform_name == "darwin":
        proc = runner(["security", "find-generic-password", "-s", KEYCHAIN_SERVICE, "-a", KEYCHAIN_ACCOUNT, "-w"])
        if proc.returncode == 0 and proc.stdout.strip():
            return _parse_oauth_payload(proc.stdout, source="keychain")

    path = (oauth_file or DEFAULT_OAUTH_FILE).expanduser()
    if path.is_file():
        _check_private_file_mode(path)
        return _parse_oauth_payload(path.read_text(encoding="utf-8"), source=f"file:{path}")
    return None


def store_oauth_keychain(
    *,
    client_id: str,
    client_secret: str,
    tailnet: str = "-",
    platform_name: str = sys.platform,
    runner: CommandRunner = _default_runner,
) -> None:
    """Store OAuth credentials in macOS Keychain via security -i stdin (secret never in argv)."""
    if platform_name != "darwin":
        raise MintError("store-keychain is supported on macOS only; use store-file on Linux/Windows")
    cid, secret, tnet = client_id.strip(), client_secret.strip(), tailnet.strip() or "-"
    if not cid or not secret:
        raise MintError("client_id and client_secret must be non-empty")
    payload = json.dumps({"client_id": cid, "client_secret": secret, "tailnet": tnet}, separators=(",", ":"))
    encoded = _KEYCHAIN_B64_PREFIX + base64.b64encode(payload.encode("utf-8")).decode("ascii")
    cmd = f"add-generic-password -U -s {KEYCHAIN_SERVICE} -a {KEYCHAIN_ACCOUNT} -w {encoded}\n"
    proc = runner(["/usr/bin/security", "-i"], input_text=cmd)
    if proc.returncode != 0:
        detail = (proc.stderr or proc.stdout or "").replace(secret, "<REDACTED>").replace(encoded, "<REDACTED>").strip()
        raise MintError(f"failed to store OAuth credential in macOS Keychain: {detail}")


def store_oauth_file(*, path: Path, client_id: str, client_secret: str, tailnet: str = "-") -> Path:
    """Store OAuth credentials in a 0600 JSON file."""
    cid, secret, tnet = client_id.strip(), client_secret.strip(), tailnet.strip() or "-"
    if not cid or not secret:
        raise MintError("client_id and client_secret must be non-empty")
    body = json.dumps({"client_id": cid, "client_secret": secret, "tailnet": tnet}, indent=2) + "\n"
    return write_private_file(path, body)


def _normalize_tags(raw_tags: Sequence[str]) -> list[str]:
    tags: list[str] = []
    for raw in raw_tags:
        for part in raw.split(","):
            t = part.strip()
            if not t:
                continue
            if not t.startswith("tag:"):
                raise MintError(f"Tailscale OAuth tag must start with 'tag:': {t!r}")
            if t not in tags:
                tags.append(t)
    if not tags:
        tags.append(DEFAULT_TAG)
    return tags


def exchange_oauth_token(
    creds: OAuthCredentials,
    *,
    api_base: str = DEFAULT_API_BASE,
    http_post: HTTPPostFn = _default_http_post,
    timeout: float = 20.0,
) -> str:
    """Exchange OAuth client credentials for a short-lived Tailscale API access token."""
    form = url_parse.urlencode(
        {"client_id": creds.client_id, "client_secret": creds.client_secret, "grant_type": "client_credentials"}
    ).encode("utf-8")
    url = f"{api_base.rstrip('/')}/api/v2/oauth/token"
    status, body = http_post(
        url,
        data=form,
        headers={"Content-Type": "application/x-www-form-urlencoded", "Accept": "application/json"},
        timeout=timeout,
    )
    if status < 200 or status >= 300:
        raise MintError(f"Tailscale OAuth token exchange failed (HTTP {status})")
    try:
        doc = json.loads(body.decode("utf-8"))
    except (UnicodeDecodeError, json.JSONDecodeError) as exc:
        raise MintError("Tailscale OAuth token response is not valid JSON") from exc
    token = str(doc.get("access_token") or "").strip() if isinstance(doc, dict) else ""
    if not token:
        raise MintError("Tailscale OAuth token response missing access_token")
    return token


def mint_ephemeral_keys(
    *,
    out_paths: Sequence[Path],
    tags: Sequence[str],
    expiry_seconds: int = 300,
    reusable: bool = False,
    ephemeral: bool = True,
    description: str = "inferyard-ci-ephemeral",
    api_base: str = DEFAULT_API_BASE,
    oauth_file: Path | None = None,
    fallback_static_file: Path | None = None,
    env: Mapping[str, str] | None = None,
    platform_name: str = sys.platform,
    runner: CommandRunner = _default_runner,
    http_post: HTTPPostFn = _default_http_post,
) -> MintSummary:
    """Mint one distinct short-lived Tailscale auth key per path and write each as 0600."""
    if not out_paths:
        raise MintError("at least one output path (--out or --out-files) is required")
    if expiry_seconds < 60 or expiry_seconds > 3600:
        raise MintError("--expiry-seconds must be in 60..3600")
    norm_tags = _normalize_tags(tags)
    creds = load_oauth_credentials(env=env, oauth_file=oauth_file, platform_name=platform_name, runner=runner)

    if creds is None:
        if fallback_static_file is not None and fallback_static_file.expanduser().is_file():
            static_path = fallback_static_file.expanduser()
            _check_private_file_mode(static_path)
            static_key = static_path.read_text(encoding="utf-8").strip()
            if not static_key:
                raise MintError(f"fallback static auth key file is empty: {static_path}")
            written: list[MintedKeyEntry] = []
            for dst in out_paths:
                resolved = write_private_file(dst, static_key + "\n")
                written.append({"path": str(resolved), "key_id": "static-fallback", "expires": None})
            return {"source": "static-fallback", "keys": written}
        raise MintError(
            "Tailscale OAuth credentials not found (run `mint_tsnet_key.py store-keychain` or `store-file`)"
        )

    access_token = exchange_oauth_token(creds, api_base=api_base, http_post=http_post)
    tailnet_seg = url_parse.quote(creds.tailnet, safe="")
    url = f"{api_base.rstrip('/')}/api/v2/tailnet/{tailnet_seg}/keys"
    req_body = json.dumps(
        {
            "capabilities": {
                "devices": {
                    "create": {
                        "reusable": reusable,
                        "ephemeral": ephemeral,
                        "preauthorized": True,
                        "tags": norm_tags,
                    }
                }
            },
            "expirySeconds": expiry_seconds,
            "description": description,
        }
    ).encode("utf-8")

    minted: list[MintedKeyEntry] = []
    for dst in out_paths:
        status, body = http_post(
            url,
            data=req_body,
            headers={
                "Authorization": f"Bearer {access_token}",
                "Content-Type": "application/json",
                "Accept": "application/json",
            },
            timeout=20.0,
        )
        if status < 200 or status >= 300:
            raise MintError(f"Tailscale key mint failed (HTTP {status})")
        try:
            doc = json.loads(body.decode("utf-8"))
        except (UnicodeDecodeError, json.JSONDecodeError) as exc:
            raise MintError("Tailscale key mint response is not valid JSON") from exc
        raw_key = str(doc.get("key") or "").strip() if isinstance(doc, dict) else ""
        if not raw_key:
            raise MintError("Tailscale key mint response missing key")
        resolved = write_private_file(dst, raw_key + "\n")
        minted.append(
            {
                "path": str(resolved),
                "key_id": str(doc.get("id") or ""),
                "expires": str(doc.get("expires") or ""),
                "ephemeral": ephemeral,
                "reusable": reusable,
                "tags": norm_tags,
            }
        )
    return {"source": creds.source, "tailnet": creds.tailnet, "keys": minted}


def _read_secret_input(*, from_stdin: bool, prompt_fn: Callable[[str], str] = getpass.getpass) -> str:
    if from_stdin:
        return sys.stdin.read().strip()
    return prompt_fn("Tailscale OAuth Client Secret: ").strip()


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="cmd", required=True)

    p_status = sub.add_parser("status", help="Check whether OAuth credentials are configured (no secrets printed)")
    p_status.add_argument("--oauth-file", type=Path, default=None, help="Override OAuth JSON file path")

    p_kc = sub.add_parser("store-keychain", help="Store OAuth Client ID/Secret in macOS Keychain")
    p_kc.add_argument("--client-id", required=True, help="Tailscale OAuth Client ID")
    p_kc.add_argument("--tailnet", default="-", help="Tailscale tailnet name (default: '-' for own tailnet)")
    p_kc.add_argument("--secret-stdin", action="store_true", help="Read OAuth Client Secret from stdin")

    p_file = sub.add_parser("store-file", help="Store OAuth Client ID/Secret in a 0600 JSON file")
    p_file.add_argument("--client-id", required=True, help="Tailscale OAuth Client ID")
    p_file.add_argument("--tailnet", default="-", help="Tailscale tailnet name (default: '-' for own tailnet)")
    p_file.add_argument("--oauth-file", type=Path, default=DEFAULT_OAUTH_FILE, help="Destination 0600 JSON path")
    p_file.add_argument("--secret-stdin", action="store_true", help="Read OAuth Client Secret from stdin")

    p_mint = sub.add_parser("mint", help="Mint short-lived single-use ephemeral Tailscale auth key file(s)")
    p_mint.add_argument("--out", type=Path, action="append", default=[], help="Output 0600 key path (repeatable)")
    p_mint.add_argument("--out-files", default="", help="Comma-separated output 0600 key paths")
    p_mint.add_argument("--tag", action="append", default=[], help=f"ACL tag (default: {DEFAULT_TAG})")
    p_mint.add_argument("--expiry-seconds", type=int, default=300, help="Key TTL in seconds (60..3600, default: 300)")
    p_mint.add_argument("--reusable", action="store_true", help="Mint reusable keys instead of single-use")
    p_mint.add_argument("--no-ephemeral", action="store_true", help="Disable ephemeral node auto-cleanup")
    p_mint.add_argument("--description", default="inferyard-ci-ephemeral", help="Key description in Tailscale Admin")
    p_mint.add_argument("--oauth-file", type=Path, default=None, help="Override OAuth JSON file path")
    p_mint.add_argument("--api-base", default=DEFAULT_API_BASE, help="Tailscale API base URL")
    p_mint.add_argument(
        "--fallback-static-file",
        type=Path,
        default=None,
        help="Optional static 0600 ts-authkey fallback when OAuth is not yet configured",
    )
    return parser


def main(argv: Sequence[str] | None = None) -> int:
    args = build_parser().parse_args(list(argv) if argv is not None else None)
    try:
        if args.cmd == "status":
            creds = load_oauth_credentials(oauth_file=args.oauth_file)
            if creds is None:
                print(json.dumps({"configured": False, "source": "none"}, indent=2))
                return 0
            prefix = creds.client_id[:6] + "…" if len(creds.client_id) > 6 else creds.client_id
            print(
                json.dumps(
                    {"configured": True, "source": creds.source, "client_id_prefix": prefix, "tailnet": creds.tailnet},
                    indent=2,
                )
            )
            return 0
        if args.cmd == "store-keychain":
            secret = _read_secret_input(from_stdin=bool(args.secret_stdin))
            store_oauth_keychain(client_id=args.client_id, client_secret=secret, tailnet=args.tailnet)
            print(json.dumps({"stored": True, "source": "keychain", "service": KEYCHAIN_SERVICE}, indent=2))
            return 0
        if args.cmd == "store-file":
            secret = _read_secret_input(from_stdin=bool(args.secret_stdin))
            written = store_oauth_file(
                path=args.oauth_file, client_id=args.client_id, client_secret=secret, tailnet=args.tailnet
            )
            print(json.dumps({"stored": True, "source": "file", "path": str(written)}, indent=2))
            return 0
        if args.cmd == "mint":
            out_paths = list(args.out)
            if args.out_files:
                out_paths.extend(Path(p.strip()) for p in args.out_files.split(",") if p.strip())
            res = mint_ephemeral_keys(
                out_paths=out_paths,
                tags=args.tag,
                expiry_seconds=int(args.expiry_seconds),
                reusable=bool(args.reusable),
                ephemeral=not bool(args.no_ephemeral),
                description=str(args.description),
                api_base=str(args.api_base),
                oauth_file=args.oauth_file,
                fallback_static_file=args.fallback_static_file,
            )
            print(json.dumps(res, indent=2, ensure_ascii=False))
            return 0
        return 2
    except MintError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
