from __future__ import annotations

import hashlib
import io
import json
import os
import subprocess
import sys
import tempfile
import unittest
from contextlib import redirect_stderr
from pathlib import Path
from typing import BinaryIO
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
from release_r2_smoke import JsonData, required_binary_assets

TAG = "v0.0.81"
COMMIT = "abcd" * 10
REPO = "evolocal/inferyard"
API = f"repos/{REPO}/releases"
NAMES = required_binary_assets(TAG[1:])
INSTALLERS = {"install.sh": b"shell bytes\n", "install.ps1": b"powershell bytes\r\n"}


def sha(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


class ReleaseRecoveryTests(unittest.TestCase):
    def setUp(self) -> None:
        self.out = Path(self.enterContext(tempfile.TemporaryDirectory())) / "recovered"
        self.enterContext(patch.dict(os.environ, GITHUB_REPOSITORY=REPO))
        self.files = {name: b"\x00\xff" + name.encode() for name in NAMES}
        self.files["SHA256SUMS"] = "".join(
            f"{sha(data)}  {name}\n" for name, data in self.files.items()
        ).encode()
        self.assets = [
            {"id": index, "name": name, "size": len(data), "digest": f"sha256:{sha(data)}"}
            for index, (name, data) in enumerate(self.files.items(), start=1)
        ]
        self.release = {
            "id": 42, "tag_name": TAG, "target_commitish": COMMIT, "draft": False,
            "prerelease": False, "body": "  Release notes\r\n", "published_at": "2026-05-17T12:00:00Z",
            "assets": self.assets,
        }
        self.git: dict[tuple[str, ...], bytes | None] = {
            ("rev-parse", "--verify", f"refs/tags/{TAG}^{{commit}}"): COMMIT.encode() + b"\n",
            ("merge-base", "--is-ancestor", COMMIT, "HEAD"): b"",
            ("show", f"{COMMIT}:studio/VERSION"): b"0.0.81\n",
            **{("show", f"{COMMIT}:scripts/{name}"): content for name, content in INSTALLERS.items()},
        }
        self.latest_reads = 0
        self.downloads: list[str] = []
        self.refresh: dict[str, JsonData] = {}
        self.commands = self.enterContext(patch("subprocess.run", side_effect=self.command))

    def command(
        self, cmd: list[str], *, check: bool, stdout: BinaryIO | int, shell: bool = False
    ) -> subprocess.CompletedProcess[bytes]:
        self.assertTrue(check)
        self.assertFalse(shell)
        if cmd[0] == "git":
            data = self.git[tuple(cmd[1:])]
            if data is None:
                raise subprocess.CalledProcessError(1, cmd)
        elif cmd == ["gh", "api", f"{API}/latest"]:
            self.latest_reads += 1
            data = json.dumps(self.release | (self.refresh if self.latest_reads > 1 else {})).encode()
        else:
            self.assertEqual(cmd[:2], ["gh", "api"])
            self.assertEqual(cmd[3:], ["-H", "Accept: application/octet-stream"])
            ids = {f"{API}/assets/{i}": name for i, name in enumerate(self.files, 1)}
            name = ids[cmd[2]]
            self.downloads.append(name)
            data = self.files[name]
        if not isinstance(stdout, int):
            stdout.write(data)
            data = b""
        return subprocess.CompletedProcess(cmd, 0, data)

    def recover(self, **overrides: str) -> int:
        import release_recovery

        args = {"tag": TAG, "commit": COMMIT, "checksums_sha256": sha(self.files["SHA256SUMS"]),
                "out": str(self.out)} | overrides
        argv = [item for key, value in args.items() for item in ("--" + key.replace("_", "-"), value)]
        with redirect_stderr(io.StringIO()) as errors:
            status = release_recovery.main(argv)
        self.errors = errors.getvalue()
        return status

    def test_prepares_only_published_assets_and_pinned_installers(self) -> None:
        self.assertEqual(self.recover(), 0, self.errors)
        self.assertTrue((self.out / "latest.json").is_file(), "missing recovery manifest")
        self.assertEqual(self.latest_reads, 2)
        self.assertEqual(self.downloads[0], "SHA256SUMS")
        self.assertCountEqual(self.downloads, list(self.files))
        self.assertEqual({p.name for p in self.out.iterdir()}, {"assets", "latest.json", *INSTALLERS})
        assets = self.out / "assets"
        self.assertEqual({p.name: p.read_bytes() for p in assets.iterdir()}, self.files)
        for name, content in INSTALLERS.items():
            self.assertEqual((self.out / name).read_bytes(), content)
        manifest = json.loads((self.out / "latest.json").read_bytes())
        for key in ("tag_name", "body", "published_at", "draft", "prerelease"):
            self.assertEqual(manifest[key], self.release[key])
        self.assertEqual(len(manifest["assets"]), 14)
        for asset in manifest["assets"]:
            name = asset["name"]
            self.assertEqual(asset["size"], len(self.files[name]))
            self.assertEqual(asset["browser_download_url"], f"https://updates.evolocal.ai/releases/{TAG}/{name}")
            self.assertEqual(asset["fallback_download_url"], f"https://github.com/{REPO}/releases/download/{TAG}/{name}")

    def assert_rejected(self, **overrides: str) -> None:
        self.downloads.clear()
        self.latest_reads = 0
        self.assertNotEqual(self.recover(**overrides), 0)
        self.assertTrue(self.errors.strip())
        self.assertFalse(self.out.exists())

    def test_rejects_invalid_inputs_before_git_or_github(self) -> None:
        for field, values in {
            "tag": ("0.0.81", "v0.0.81-rc1", "v0.0.81\n", "v0.0.８１", "v0.0.81/../main"),
            "commit": (COMMIT[:-1], COMMIT.upper(), "g" * 40, COMMIT + "\n"),
            "checksums_sha256": ("f" * 63, "F" * 64, "z" * 64, "f" * 65),
            "out": ("relative", str(self.out.parent), str(self.out / ".." / "other")),
        }.items():
            for value in values:
                with self.subTest(field=field, value=value):
                    self.assert_rejected(**{field: value})
        with patch.dict(os.environ, GITHUB_REPOSITORY="owner/../other"):
            self.assert_rejected()
        self.commands.assert_not_called()

    def test_existing_output_is_untouched(self) -> None:
        self.out.mkdir()
        marker = self.out / "latest.json"
        marker.write_bytes(b"existing")
        self.assertNotEqual(self.recover(), 0)
        self.assertEqual(marker.read_bytes(), b"existing")
        self.commands.assert_not_called()

    def test_rejects_unrelated_or_mismatched_git_source_before_github(self) -> None:
        for key, value in [
            (("rev-parse", "--verify", f"refs/tags/{TAG}^{{commit}}"), b"a" * 40),
            (("merge-base", "--is-ancestor", COMMIT, "HEAD"), None),
            (("show", f"{COMMIT}:studio/VERSION"), b"0.0.82\n"),
        ]:
            with self.subTest(key=key), patch.dict(self.git, {key: value}):
                self.assert_rejected()
                self.assertEqual(self.latest_reads, 0)

    def test_rejects_wrong_or_incomplete_release_before_download(self) -> None:
        for key, value in [
            ("tag_name", "v0.0.82"), ("target_commitish", "main"), ("target_commitish", COMMIT[:8]),
            ("body", " \t\n"), ("body", None), ("published_at", ""), ("published_at", None),
            ("draft", True), ("draft", 0), ("prerelease", True), ("prerelease", None),
            ("assets", self.assets[:-1]), ("assets", [*self.assets, self.assets[0]]),
        ]:
            with self.subTest(key=key, value=value), patch.dict(self.release, {key: value}):
                self.assert_rejected()
                self.assertEqual(self.downloads, [])

    def test_validates_all_metadata_before_any_download(self) -> None:
        for key, values in {
            "name": (NAMES[0], "../escape", "/tmp/path", "other", None),
            "id": (0, -1, True, 1, 1.5, "2/../../escape", None),
            "size": (0, -1, True, 1.5, "1", None, 9_000_000_000),
            "digest": (None, "", "sha256:" + "f" * 63, "sha256:" + "A" * 64, "md5:" + "f" * 64),
        }.items():
            for value in values:
                with self.subTest(key=key, value=value), patch.dict(self.assets[-2], {key: value}):
                    self.assert_rejected()
                    self.assertEqual(self.downloads, [])
        self.assert_rejected(checksums_sha256="0" * 64)
        self.assertEqual(self.downloads, [])

    def test_corrupt_checksums_download_cannot_authorize_binaries(self) -> None:
        original = self.files["SHA256SUMS"]
        self.files["SHA256SUMS"] = b"X" + original[1:]
        self.assert_rejected(checksums_sha256=sha(original))
        self.assertEqual(self.downloads, ["SHA256SUMS"])

    def test_requires_exact_nonduplicated_checksums_matching_github(self) -> None:
        original = self.files["SHA256SUMS"]
        first, rest = original.split(b"\n", 1)
        for invalid in (
            rest, original + first, original + b"invalid\n", b"f" * 64 + original[64:],
            original.replace(NAMES[0].encode(), b"../other"), original + b"a" * 64 + b"  unknown\n",
        ):
            with self.subTest(length=len(invalid)):
                self.files["SHA256SUMS"] = invalid
                self.assets[-1].update(size=len(invalid), digest=f"sha256:{sha(invalid)}")
                self.assert_rejected()
                self.assertEqual(self.downloads, ["SHA256SUMS"])

    def test_checks_size_and_contents_independently(self) -> None:
        name = NAMES[0]
        with patch.dict(self.assets[0], size=len(self.files[name]) + 1):
            self.assert_rejected()
            self.assertIn("size", self.errors)
        self.files[name] = b"X" + self.files[name][1:]
        self.assert_rejected()
        self.assertIn("digest", self.errors)
        self.assertEqual(list(self.out.parent.iterdir()), [])

    def test_powershell_installer_normalizes_only_bare_lf(self) -> None:
        self.git[("show", f"{COMMIT}:scripts/install.ps1")] = b"first\nsecond\r\nlast\n"
        self.assertEqual(self.recover(), 0, self.errors)
        self.assertEqual((self.out / "install.ps1").read_bytes(), b"first\r\nsecond\r\nlast\r\n")
        self.assertEqual((self.out / "install.sh").read_bytes(), b"shell bytes\n")

    def test_missing_installer_aborts_preparation(self) -> None:
        self.git[("show", f"{COMMIT}:scripts/install.ps1")] = None
        self.assert_rejected()
        self.assertEqual(list(self.out.parent.iterdir()), [])

    def test_rechecks_release_identity_notes_and_assets_after_download(self) -> None:
        for change in (
            {"id": 43}, {"tag_name": "v0.0.82"}, {"prerelease": True}, {"body": "edited"},
            {"published_at": "2026-05-17T12:00:01Z"},
            {"assets": [self.assets[0] | {"id": 1234}, *self.assets[1:]]},
        ):
            with self.subTest(key=next(iter(change))):
                self.refresh = change
                self.assert_rejected()
                self.assertEqual(self.latest_reads, 2)
                self.assertCountEqual(self.downloads, list(self.files))
                self.assertEqual(list(self.out.parent.iterdir()), [])
