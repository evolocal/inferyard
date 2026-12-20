"""Property-based tests for scripts/install.sh and scripts/install.ps1."""

from __future__ import annotations

import hashlib
import os
import random
import re
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from urllib.parse import urljoin, urlsplit

_SCRIPTS_DIR = Path(__file__).resolve().parent
if str(_SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(_SCRIPTS_DIR))

from test_install import (
    INSTALL_PS1,
    INSTALL_SH,
    _FixtureServer,
    _host_asset_name,
    _run_install_sh,
)

_SEED_URLS = 69601
_SEED_SUMS = 69602
_TRIALS = 120
_HEX_CHARS = "0123456789abcdef"


def _extract_install_sh_functions() -> str:
    """Return scripts/install.sh with the trailing `main "$@"` invocation removed."""
    lines = INSTALL_SH.read_text(encoding="utf-8").splitlines()
    if not lines or lines[-1].strip() != 'main "$@"':
        raise AssertionError("scripts/install.sh must end with `main \"$@\"`")
    return "\n".join(lines[:-1]) + "\n"


def _extract_ps1_url_regexes() -> tuple[re.Pattern[str], re.Pattern[str], re.Pattern[str]]:
    """Verify and compile the exact URL validation regexes from scripts/install.ps1."""
    text = INSTALL_PS1.read_text(encoding="utf-8")
    start = text.index("function Test-ValidInstallerUrl")
    end = text.index("\n}", start) + 2
    fn_text = text[start:end]
    for snippet in (
        r"-match '[\s\x00-\x1f\x7f]'",
        r"-imatch '\Ahttps://[^/?#]+'",
        r"-imatch '\Ahttp://(?:127\.0\.0\.1|localhost|\[::1\])(?::\d+)?(?:/.*)?\z'",
    ):
        if snippet not in fn_text:
            raise AssertionError(f"Test-ValidInstallerUrl missing expected check: {snippet}")
    bad_chars = re.compile(r"[\s\x00-\x1f\x7f]")
    https_re = re.compile(r"\Ahttps://[^/?#]+", re.IGNORECASE)
    loopback_re = re.compile(
        r"\Ahttp://(?:127\.0\.0\.1|localhost|\[::1\])(?::\d+)?(?:/.*)?\Z", re.IGNORECASE
    )
    return bad_chars, https_re, loopback_re


def _ps1_valid_url(
    url: str,
    bad_chars: re.Pattern[str],
    https_re: re.Pattern[str],
    loopback_re: re.Pattern[str],
) -> bool:
    if not url or not url.strip() or bad_chars.search(url) is not None:
        return False
    return https_re.search(url) is not None or loopback_re.match(url) is not None


def _sh_valid_url_oracle(url: str) -> bool:
    if not url or re.search(r"[ \t\r\n\f\v\x01-\x1f\x7f]", url) is not None:
        return False
    if re.match(r"^https://[^/?#]+", url) is not None:
        return True
    return re.match(r"^http://(127\.0\.0\.1|localhost|\[::1\])(:[0-9]+)?(/.*)?\Z", url) is not None


def _simulate_ps1_open_safe_redirect_chain(
    start_url: str,
    hops: list[str],
    bad_chars: re.Pattern[str],
    https_re: re.Pattern[str],
    loopback_re: re.Pattern[str],
    max_redirects: int = 5,
) -> tuple[bool, str]:
    """Mirror scripts/install.ps1:Open-SafeHttpResponse redirect enforcement."""
    current = start_url
    require_https = urlsplit(current).scheme.lower() == "https"
    for hop_idx in range(max_redirects + 1):
        scheme = urlsplit(current).scheme.lower()
        if require_https and scheme != "https":
            return False, "downgrade"
        if not _ps1_valid_url(current, bad_chars, https_re, loopback_re):
            return False, "disallowed_url"
        if hop_idx >= len(hops):
            return True, current
        loc = hops[hop_idx]
        if not loc or not loc.strip():
            return False, "missing_location"
        if hop_idx == max_redirects:
            return False, "too_many_redirects"
        current = urljoin(current, loc)
    return False, "too_many_redirects"


def _gen_url_case(rng: random.Random) -> str:
    schemes = ["https", "http", "ftp", "file", "javascript", ""]
    hosts = [
        "updates.evolocal.ai",
        "example.com",
        "127.0.0.1",
        "localhost",
        "[::1]",
        "127.0.0.1@evil.com",
        "localhost.evil.com",
        "127.0.0.1.evil.com",
        "[::1].evil.com",
        "",
    ]
    ports = ["", ":8080", ":443", ":abc"]
    paths = ["", "/", "/releases/v0.1.0", "/a/b?x=1"]
    bad_chars = ["", " ", "\t", "\r", "\n", "\x01", "\x1f", "\x7f"]

    scheme = rng.choice(schemes)
    host = rng.choice(hosts)
    port = rng.choice(ports)
    path = rng.choice(paths)
    inject = rng.choice(bad_chars) if rng.random() < 0.28 else ""
    if scheme == "":
        return f"{host}{port}{path}{inject}"
    return f"{scheme}://{host}{port}{path}{inject}"


def _run_sh_batch_validate_url(urls: list[str]) -> list[bool]:
    """Run scripts/install.sh:validate_url on every URL in one fast sh process."""
    driver = (
        _extract_install_sh_functions()
        + '\ni=0\nwhile [ "$i" -lt "$N_URLS" ]; do\n'
        + '  eval "u=\\${U_${i}}"\n'
        + '  if validate_url "$u"; then printf "1\\n"; else printf "0\\n"; fi\n'
        + "  i=$((i + 1))\ndone\n"
    )
    env = {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "N_URLS": str(len(urls))}
    for idx, url in enumerate(urls):
        env[f"U_{idx}"] = url
    proc = subprocess.run(
        ["sh", "-c", driver], env=env, text=True, capture_output=True, timeout=20, check=False
    )
    if proc.returncode != 0:
        raise AssertionError(f"sh validate_url batch failed ({proc.returncode}): {proc.stderr}")
    lines = proc.stdout.splitlines()
    if len(lines) != len(urls):
        raise AssertionError(f"expected {len(urls)} results, got {len(lines)}")
    return [line == "1" for line in lines]


def _run_sh_batch_extract_sha(asset: str, sums_files: list[Path]) -> list[tuple[int, str]]:
    """Run scripts/install.sh:extract_expected_sha on all generated SHA256SUMS files."""
    driver = (
        _extract_install_sh_functions()
        + '\ni=0\nwhile [ "$i" -lt "$N_FILES" ]; do\n'
        + '  eval "f=\\${F_${i}}"\n  rc=0\n'
        + '  out=$(extract_expected_sha "$TARGET_ASSET" "$f") || rc=$?\n'
        + '  printf "%s %s\\n" "$rc" "$out"\n  i=$((i + 1))\ndone\n'
    )
    env = {
        "PATH": os.environ.get("PATH", "/usr/bin:/bin"),
        "N_FILES": str(len(sums_files)),
        "TARGET_ASSET": asset,
    }
    for idx, fpath in enumerate(sums_files):
        env[f"F_{idx}"] = str(fpath)
    proc = subprocess.run(
        ["sh", "-c", driver], env=env, text=True, capture_output=True, timeout=20, check=False
    )
    if proc.returncode != 0:
        raise AssertionError(f"sh extract_expected_sha failed ({proc.returncode}): {proc.stderr}")
    results: list[tuple[int, str]] = []
    for line in proc.stdout.splitlines():
        parts = line.split(" ", 1)
        results.append((int(parts[0]), parts[1] if len(parts) > 1 else ""))
    if len(results) != len(sums_files):
        raise AssertionError(f"expected {len(sums_files)} sha results, got {len(results)}")
    return results


def _ps1_parse_sums_oracle(asset: str, content: str) -> tuple[int, str]:
    """Mirror scripts/install.ps1:Invoke-DownloadAndVerify SHA256SUMS parser."""
    line_re = re.compile(r"^([0-9a-fA-F]{64})\s+\*?(?:\./)?(\S+)$")
    found: str | None = None
    for raw_line in content.splitlines():
        trimmed = raw_line.strip()
        match = line_re.match(trimmed)
        if match is None or match.group(2) != asset:
            continue
        candidate = match.group(1).lower()
        if found is None:
            found = candidate
        elif found != candidate:
            return 2, ""
    if found is None:
        return 1, ""
    return 0, found


def _rand_hex64(rng: random.Random) -> str:
    return "".join(rng.choice(_HEX_CHARS) for _ in range(64))


class TestInstallScriptProperties(unittest.TestCase):
    """Randomized property-based tests for INF-696-scripts-01 and INF-696-scripts-02."""

    # INF-696-scripts-01: installer_scripts_enforce_https_or_loopback_http_and_safe_redirects
    def test_prop_installer_scripts_url_and_redirect_policy(self) -> None:
        rng = random.Random(_SEED_URLS)
        bad_chars, https_re, loopback_re = _extract_ps1_url_regexes()

        # Verify Open-SafeHttpResponse security contract tokens exist in install.ps1.
        ps1_text = INSTALL_PS1.read_text(encoding="utf-8")
        for token in (
            "function Open-SafeHttpResponse",
            "[int]$MaxRedirects = 5",
            "$Req.AllowAutoRedirect = $false",
            "$RequireHttps -and -not $CurrentUri.Scheme.Equals('https'",
            "Test-ValidInstallerUrl -Url $CurrentUri.AbsoluteUri",
            "if ($Hop -eq $MaxRedirects)",
        ):
            self.assertIn(token, ps1_text, msg=f"install.ps1 missing token: {token}")

        # Generate >= 120 randomized URLs plus targeted spoofing boundary cases.
        urls: list[str] = [
            "http://example.com/releases",
            "http://127.0.0.1@evil.com/releases",
            "http://localhost.evil.com/releases",
            "http://[::1].evil.com/releases",
            "ftp://updates.evolocal.ai/releases",
            "file:///etc/passwd",
            "https://updates.evolocal.ai/bad\nline",
            "http://127.0.0.1:8080/releases",
            "http://localhost/releases",
            "http://[::1]:9000/releases",
            "https://updates.evolocal.ai/releases",
        ]
        while len(urls) < _TRIALS:
            urls.append(_gen_url_case(rng))

        sh_results: list[bool] = []
        if sys.platform != "win32":
            sh_results = _run_sh_batch_validate_url(urls)

        for idx, url in enumerate(urls):
            want_sh = _sh_valid_url_oracle(url)
            got_ps1 = _ps1_valid_url(url, bad_chars, https_re, loopback_re)
            ctx = f"seed={_SEED_URLS} trial={idx} url={url!r}"

            if sh_results:
                self.assertEqual(sh_results[idx], want_sh, msg=f"install.sh validate_url mismatch ({ctx})")
            self.assertEqual(got_ps1, want_sh, msg=f"install.ps1 Test-ValidInstallerUrl mismatch ({ctx})")

            # Security invariants: control/whitespace, non-http(s), or non-loopback http MUST fail.
            if re.search(r"[\s\x00-\x1f\x7f]", url) is not None:
                self.assertFalse(got_ps1, msg=f"accepted whitespace/control char ({ctx})")
                if sh_results:
                    self.assertFalse(sh_results[idx], msg=f"sh accepted whitespace/control ({ctx})")
            if url.lower().startswith("http://"):
                try:
                    parsed = urlsplit(url)
                    is_loopback = (
                        parsed.username is None
                        and parsed.password is None
                        and (parsed.hostname or "").lower() in {"127.0.0.1", "localhost", "::1"}
                    )
                except ValueError:
                    is_loopback = False
                if not is_loopback:
                    self.assertFalse(got_ps1, msg=f"ps1 accepted non-loopback http ({ctx})")
                    if sh_results:
                        self.assertFalse(sh_results[idx], msg=f"sh accepted non-loopback http ({ctx})")

        # Property check on Open-SafeHttpResponse redirect state machine across >= 120 chains.
        hop_pool = [
            "https://updates.evolocal.ai/next",
            "http://127.0.0.1:8080/step",
            "http://example.com/downgrade",
            "http://127.0.0.1@evil.com/spoof",
            "ftp://updates.evolocal.ai/bad",
            "/relative-hop",
            "",
        ]
        for idx in range(_TRIALS):
            start = rng.choice(
                ["https://updates.evolocal.ai/start", "http://127.0.0.1:8080/start"]
            )
            hop_count = rng.randint(0, 8)
            hops = [rng.choice(hop_pool) for _ in range(hop_count)]
            ok, reason = _simulate_ps1_open_safe_redirect_chain(
                start, hops, bad_chars, https_re, loopback_re, max_redirects=5
            )
            ctx = f"seed={_SEED_URLS} redirect_trial={idx} start={start!r} hops={hops!r}"
            if hop_count > 5:
                self.assertFalse(ok, msg=f"allowed >5 redirect hops ({ctx})")
            if start.startswith("https://") and any(h.startswith("http://") for h in hops[:6]):
                self.assertFalse(ok, msg=f"allowed HTTPS->HTTP downgrade ({ctx})")
            if any(h == "" for h in hops[:6]):
                self.assertFalse(ok, msg=f"allowed empty redirect Location ({ctx})")
            if ok:
                self.assertTrue(
                    _ps1_valid_url(reason, bad_chars, https_re, loopback_re),
                    msg=f"accepted invalid final redirect URL {reason!r} ({ctx})",
                )

        # If pwsh is installed on this host, also spot-check live PowerShell Test-ValidInstallerUrl.
        pwsh = shutil.which("pwsh")
        if pwsh is not None:
            fn_start = ps1_text.index("function Test-ValidInstallerUrl")
            fn_end = ps1_text.index("\n}", fn_start) + 2
            fn_def = ps1_text[fn_start:fn_end]
            sample = urls[:12]
            ps_checks = "; ".join(
                f"Write-Output (Test-ValidInstallerUrl -Url '{u.replace(chr(39), chr(39) * 2)}')"
                for u in sample
                if "\n" not in u and "\r" not in u and "\x00" not in u
            )
            res = subprocess.run(
                [pwsh, "-NoProfile", "-Command", f"{fn_def}\n{ps_checks}"],
                text=True,
                capture_output=True,
                timeout=20,
                check=False,
            )
            self.assertEqual(res.returncode, 0, msg=f"pwsh live check failed: {res.stderr}")

    # INF-696-scripts-02: installer_scripts_reject_conflicting_duplicate_sha256sums
    def test_prop_installer_scripts_reject_conflicting_duplicate_sha256sums(self) -> None:
        rng = random.Random(_SEED_SUMS)
        version = "0.0.91"
        asset = _host_asset_name(version) if sys.platform != "win32" else f"inferyard-v{version}-windows-amd64.exe"
        ps1_text = INSTALL_PS1.read_text(encoding="utf-8")
        self.assertIn("Conflicting SHA-256 entries for $AssetName in SHA256SUMS", ps1_text)

        generated: list[tuple[str, int, str]] = []
        with tempfile.TemporaryDirectory() as tmp:
            tmp_root = Path(tmp)
            sums_files: list[Path] = []
            for trial in range(_TRIALS):
                n_matches = rng.choice([0, 1, 2, 3, 4])
                conflict = n_matches >= 2 and rng.random() < 0.5
                primary_hex = _rand_hex64(rng)
                lines: list[str] = []

                # Noise lines (comments, blanks, unrelated assets, malformed lines).
                for _ in range(rng.randint(0, 4)):
                    noise_kind = rng.choice(["comment", "blank", "other_asset", "short_hash"])
                    if noise_kind == "comment":
                        lines.append("# generated checksum manifest")
                    elif noise_kind == "blank":
                        lines.append("")
                    elif noise_kind == "other_asset":
                        lines.append(f"{_rand_hex64(rng)}  inferyard-v{version}-other-arch")
                    else:
                        lines.append(f"deadbeef  {asset}")

                used_digests: set[str] = set()
                for m_idx in range(n_matches):
                    digest = primary_hex
                    if conflict and m_idx == n_matches - 1:
                        alt = _rand_hex64(rng)
                        while alt == primary_hex:
                            alt = _rand_hex64(rng)
                        digest = alt
                    used_digests.add(digest)
                    rendered = digest.upper() if rng.random() < 0.5 else digest
                    prefix = rng.choice(["", "*", "./", "*./"])
                    sep = rng.choice(["  ", " ", "\t"])
                    lines.append(f"{rendered}{sep}{prefix}{asset}")

                rng.shuffle(lines)
                eol = rng.choice(["\n", "\r\n"])
                content = eol.join(lines) + eol

                if len(used_digests) == 0:
                    want_rc, want_hex = 1, ""
                elif len(used_digests) == 1:
                    want_rc, want_hex = 0, primary_hex
                else:
                    want_rc, want_hex = 2, ""

                fpath = tmp_root / f"sums_{trial}.txt"
                fpath.write_bytes(content.encode("utf-8"))
                sums_files.append(fpath)
                generated.append((content, want_rc, want_hex))

            sh_out: list[tuple[int, str]] = []
            if sys.platform != "win32":
                sh_out = _run_sh_batch_extract_sha(asset, sums_files)

            for trial, (content, want_rc, want_hex) in enumerate(generated):
                ctx = f"seed={_SEED_SUMS} trial={trial} content={content!r}"
                ps1_rc, ps1_hex = _ps1_parse_sums_oracle(asset, content)
                self.assertEqual((ps1_rc, ps1_hex), (want_rc, want_hex), msg=f"ps1 mismatch ({ctx})")
                if sh_out:
                    sh_rc, sh_hex = sh_out[trial]
                    self.assertEqual(sh_rc, want_rc, msg=f"sh rc mismatch ({ctx})")
                    if want_rc == 0:
                        self.assertEqual(sh_hex, want_hex, msg=f"sh hex mismatch ({ctx})")

        if sys.platform != "win32":
            payload = b"#!/bin/sh\necho 'prop-ok'\n"
            good_hex = hashlib.sha256(payload).hexdigest()
            conflict_hex = "0" * 64 if good_hex != "0" * 64 else "1" * 64
            conflict_sums = f"{good_hex}  *{asset}\r\n{conflict_hex}  ./{asset}\n".encode()
            with (
                _FixtureServer({f"/{asset}": payload, "/SHA256SUMS": conflict_sums}) as srv,
                tempfile.TemporaryDirectory() as tmp,
            ):
                bin_dir = Path(tmp) / "bin"
                res = _run_install_sh(
                    ["--version", version, "--dir", str(bin_dir)],
                    env_overrides={"INFERYARD_DOWNLOAD_BASE": srv.base_url},
                )
                self.assertNotEqual(res.returncode, 0, msg="conflicting SHA256SUMS must fail")
                self.assertIn("conflicting sha-256", res.stderr.lower())
                self.assertFalse((bin_dir / "inferyard").exists())

            dup_sums = f"{good_hex.upper()}  *{asset}\r\n{good_hex}  ./{asset}\n".encode()
            with (
                _FixtureServer({f"/{asset}": payload, "/SHA256SUMS": dup_sums}) as srv,
                tempfile.TemporaryDirectory() as tmp,
            ):
                bin_dir = Path(tmp) / "dup-ok-bin"
                res = _run_install_sh(
                    ["--version", version, "--dir", str(bin_dir)],
                    env_overrides={"INFERYARD_DOWNLOAD_BASE": srv.base_url},
                )
                self.assertEqual(res.returncode, 0, msg=f"matching dup failed: {res.stderr}")
                self.assertEqual((bin_dir / "inferyard").read_bytes(), payload)

    # INF-696-scripts-02: install.sh handles dash-prefixed install dir names safely via '--'
    def test_prop_installer_sh_dash_prefixed_install_dir(self) -> None:
        if sys.platform == "win32":
            return
        rng = random.Random(_SEED_SUMS + 1)
        version = "0.0.91"
        asset = _host_asset_name(version)
        payload = b"#!/bin/sh\necho 'dash-ok'\n"
        sums = f"{hashlib.sha256(payload).hexdigest()}  {asset}\n".encode()

        with _FixtureServer({f"/{asset}": payload, "/SHA256SUMS": sums}) as srv:
            candidates = [
                "-" + "".join(rng.choice("abcdefgh") for _ in range(rng.randint(1, 6)))
                for _ in range(10)
            ]
            for idx, dirname in enumerate(candidates):
                with tempfile.TemporaryDirectory() as tmp:
                    res = _run_install_sh(
                        ["--version", version, "--dir", dirname],
                        env_overrides={"INFERYARD_DOWNLOAD_BASE": srv.base_url},
                        cwd=tmp,
                    )
                    if res.returncode != 0:
                        minimal = dirname
                        for n in range(1, len(dirname)):
                            cand = dirname[: n + 1]
                            with tempfile.TemporaryDirectory() as stmp:
                                sres = _run_install_sh(
                                    ["--version", version, "--dir", cand],
                                    env_overrides={"INFERYARD_DOWNLOAD_BASE": srv.base_url},
                                    cwd=stmp,
                                )
                                if sres.returncode != 0:
                                    minimal, res = cand, sres
                                    break
                        self.fail(
                            f"install.sh failed on dash-prefixed --dir (seed={_SEED_SUMS + 1} "
                            f"trial={idx} orig={dirname!r} shrunk={minimal!r} "
                            f"rc={res.returncode}): {res.stderr.strip()}"
                        )
                    self.assertEqual((Path(tmp) / dirname / "inferyard").read_bytes(), payload)


if __name__ == "__main__":
    unittest.main()
