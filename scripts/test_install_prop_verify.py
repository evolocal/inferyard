"""Property-based checksum and dash-dir verification tests for scripts/install.sh and scripts/install.ps1."""

from __future__ import annotations

import hashlib
import os
import random
import re
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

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

_SEED_SUMS = 69602
_TRIALS = 120
_HEX_CHARS = "0123456789abcdef"


def _extract_install_sh_functions() -> str:
    """Return scripts/install.sh with the trailing main invocation removed."""
    lines = INSTALL_SH.read_text(encoding="utf-8").splitlines()
    if not lines or lines[-1].strip() != 'main "$@"':
        raise AssertionError('scripts/install.sh must end with `main "$@"`')
    return "\n".join(lines[:-1]) + "\n"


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


class TestInstallScriptVerifyProperties(unittest.TestCase):
    """Randomized property-based checksum and install-dir tests for installer scripts."""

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
