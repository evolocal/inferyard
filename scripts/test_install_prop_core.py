"""Property-based URL and redirect policy tests for scripts/install.sh and scripts/install.ps1."""

from __future__ import annotations

import os
import random
import re
import shutil
import subprocess
import sys
import unittest
from pathlib import Path
from urllib.parse import urljoin, urlsplit

_SCRIPTS_DIR = Path(__file__).resolve().parent
if str(_SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(_SCRIPTS_DIR))

from test_install import INSTALL_PS1, INSTALL_SH

_SEED_URLS = 69601
_TRIALS = 120


def _extract_install_sh_functions() -> str:
    """Return scripts/install.sh with the trailing main invocation removed."""
    lines = INSTALL_SH.read_text(encoding="utf-8").splitlines()
    if not lines or lines[-1].strip() != 'main "$@"':
        raise AssertionError('scripts/install.sh must end with `main "$@"`')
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


class TestInstallScriptUrlPolicyProperties(unittest.TestCase):
    """Randomized property-based URL and redirect policy tests for installer scripts."""

    def test_prop_installer_scripts_url_and_redirect_policy(self) -> None:
        rng = random.Random(_SEED_URLS)
        bad_chars, https_re, loopback_re = _extract_ps1_url_regexes()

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


if __name__ == "__main__":
    unittest.main()
