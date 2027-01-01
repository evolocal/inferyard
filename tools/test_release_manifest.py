from __future__ import annotations

import json
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import release_manifest


class ReleaseManifestTest(unittest.TestCase):
    def test_build_release_manifest_lists_sorted_assets(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            assets = Path(tmp) / "assets"
            assets.mkdir()
            (assets / "inferyard-studio-v0.10.0-darwin-arm64.dmg").write_bytes(b"dmg-data")
            (assets / "SHA256SUMS").write_text(
                "abc  inferyard-studio-v0.10.0-darwin-arm64.dmg\n",
                encoding="utf-8",
                newline="\n",
            )

            manifest = release_manifest.build_release_manifest(
                tag="v0.10.0",
                repo="evolocal/inferyard",
                notes="## Highlights\n\n- Fixed rate limit\n",
                assets_dir=assets,
                published_at="2026-11-25T12:00:00Z",
            )

            self.assertEqual(manifest["tag_name"], "v0.10.0")
            self.assertEqual(manifest["name"], "v0.10.0")
            self.assertEqual(manifest["body"], "## Highlights\n\n- Fixed rate limit")
            self.assertEqual(
                manifest["html_url"],
                "https://github.com/evolocal/inferyard/releases/tag/v0.10.0",
            )
            self.assertFalse(manifest["draft"])
            self.assertFalse(manifest["prerelease"])
            self.assertEqual(manifest["published_at"], "2026-11-25T12:00:00Z")
            self.assertEqual(
                manifest["assets"],
                [
                    {
                        "name": "SHA256SUMS",
                        "browser_download_url": "https://updates.evolocal.ai/releases/v0.10.0/SHA256SUMS",
                        "fallback_download_url": "https://github.com/evolocal/inferyard/releases/download/v0.10.0/SHA256SUMS",
                        "size": len("abc  inferyard-studio-v0.10.0-darwin-arm64.dmg\n"),
                    },
                    {
                        "name": "inferyard-studio-v0.10.0-darwin-arm64.dmg",
                        "browser_download_url": "https://updates.evolocal.ai/releases/v0.10.0/inferyard-studio-v0.10.0-darwin-arm64.dmg",
                        "fallback_download_url": "https://github.com/evolocal/inferyard/releases/download/v0.10.0/inferyard-studio-v0.10.0-darwin-arm64.dmg",
                        "size": 8,
                    },
                ],
            )

    def test_build_release_manifest_custom_download_base_and_github_dedup(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            assets = root / "assets"
            assets.mkdir()
            (assets / "inferyard-v0.10.0-linux-amd64").write_bytes(b"cli")
            (assets / "SHA256SUMS").write_text("deadbeef  inferyard-v0.10.0-linux-amd64\n", encoding="utf-8")
            notes = root / "notes.md"
            notes.write_text("Release notes\n", encoding="utf-8")
            out_path = root / "out" / "latest.json"

            rc = release_manifest.main(
                [
                    "--tag",
                    "v0.10.0",
                    "--repo",
                    "evolocal/inferyard",
                    "--notes-file",
                    str(notes),
                    "--assets-dir",
                    str(assets),
                    "--published-at",
                    "2026-11-25T12:00:00Z",
                    "--download-base",
                    "https://cdn.example.com/releases/",
                    "--out",
                    str(out_path),
                ]
            )
            self.assertEqual(rc, 0)
            payload = json.loads(out_path.read_text(encoding="utf-8"))
            self.assertEqual(
                payload["assets"][1]["browser_download_url"],
                "https://cdn.example.com/releases/v0.10.0/inferyard-v0.10.0-linux-amd64",
            )
            self.assertEqual(
                payload["assets"][1]["fallback_download_url"],
                "https://github.com/evolocal/inferyard/releases/download/v0.10.0/inferyard-v0.10.0-linux-amd64",
            )

            github_manifest = release_manifest.build_release_manifest(
                tag="v0.10.0",
                repo="evolocal/inferyard",
                notes="Release notes",
                assets_dir=assets,
                published_at="2026-11-25T12:00:00Z",
                download_base="https://github.com/evolocal/inferyard/releases/download/",
            )
            for asset in github_manifest["assets"]:
                self.assertNotIn("fallback_download_url", asset)
                self.assertTrue(
                    asset["browser_download_url"].startswith(
                        "https://github.com/evolocal/inferyard/releases/download/v0.10.0/"
                    )
                )

    def test_build_release_manifest_url_encodes_tag_and_asset_names(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            assets = Path(tmp) / "assets"
            assets.mkdir()
            (assets / "inferyard studio+v0.10.0.dmg").write_bytes(b"dmg")
            (assets / "SHA256SUMS").write_text("abc  inferyard studio+v0.10.0.dmg\n", encoding="utf-8")

            manifest = release_manifest.build_release_manifest(
                tag="v0.10.0+rc 1",
                repo="evolocal/inferyard",
                notes="",
                assets_dir=assets,
                published_at="2026-11-25T12:00:00Z",
            )
            self.assertEqual(
                manifest["html_url"],
                "https://github.com/evolocal/inferyard/releases/tag/v0.10.0%2Brc%201",
            )
            dmg = next(a for a in manifest["assets"] if a["name"] == "inferyard studio+v0.10.0.dmg")
            self.assertEqual(
                dmg["browser_download_url"],
                "https://updates.evolocal.ai/releases/v0.10.0%2Brc%201/inferyard%20studio%2Bv0.10.0.dmg",
            )
            self.assertEqual(
                dmg["fallback_download_url"],
                "https://github.com/evolocal/inferyard/releases/download/v0.10.0%2Brc%201/inferyard%20studio%2Bv0.10.0.dmg",
            )

    def test_build_release_manifest_requires_checksums(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            assets = Path(tmp) / "assets"
            assets.mkdir()
            (assets / "inferyard-studio-v0.10.0-linux-amd64.tar.gz").write_bytes(b"tar")

            with self.assertRaisesRegex(ValueError, "SHA256SUMS"):
                release_manifest.build_release_manifest(
                    tag="v0.10.0",
                    repo="evolocal/inferyard",
                    notes="",
                    assets_dir=assets,
                )

            (assets / "SHA256SUMS").write_text("abc  inferyard-studio-v0.10.0-linux-amd64.tar.gz\n", encoding="utf-8")
            with self.assertRaisesRegex(ValueError, "download_base"):
                release_manifest.build_release_manifest(
                    tag="v0.10.0",
                    repo="evolocal/inferyard",
                    notes="",
                    assets_dir=assets,
                    download_base="   ",
                )

    def test_ignores_candidate_manifest_and_emits_checksums_sha256_github_output(self) -> None:
        import hashlib

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            assets = root / "assets"
            assets.mkdir()
            (assets / "inferyard-v0.10.0-linux-amd64").write_bytes(b"cli-bytes")
            sums = assets / "SHA256SUMS"
            sums.write_text("deadbeef  inferyard-v0.10.0-linux-amd64\n", encoding="utf-8")
            (assets / "candidate-manifest.json").write_text('{"ignored": true}\n', encoding="utf-8")
            notes = root / "notes.md"
            notes.write_text("notes\n", encoding="utf-8")
            out_path = root / "latest.json"
            gh_out = root / "gh_output.txt"

            want_sha = hashlib.sha256(sums.read_bytes()).hexdigest()
            self.assertEqual(release_manifest.sha256_file(sums), want_sha)

            rc = release_manifest.main([
                "--tag", "v0.10.0", "--repo", "evolocal/inferyard",
                "--notes-file", str(notes), "--assets-dir", str(assets),
                "--out", str(out_path), "--github-output", str(gh_out),
            ])
            self.assertEqual(rc, 0)
            payload = json.loads(out_path.read_text(encoding="utf-8"))
            self.assertNotIn("candidate-manifest.json", [a["name"] for a in payload["assets"]])
            self.assertIn(f"checksums_sha256={want_sha}", gh_out.read_text(encoding="utf-8"))


if __name__ == "__main__":
    unittest.main()
