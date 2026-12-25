import json
import pathlib
import tempfile
import unittest
from io import BytesIO

import sync_org_avatars as mod

try:
    from PIL import Image
except ModuleNotFoundError:  # pragma: no cover
    Image = None


def _make_png(color: tuple[int, int, int, int], size: int = 32) -> bytes:
    assert Image is not None
    img = Image.new("RGBA", (size, size), color)
    buf = BytesIO()
    img.save(buf, format="PNG")
    return buf.getvalue()


class SyncOrgAvatarsTest(unittest.TestCase):
    def test_repo_manifest_is_valid(self) -> None:
        repo_root = pathlib.Path(__file__).resolve().parent.parent
        out_dir = repo_root / "studio" / "internal" / "pages" / "brand_icons" / "org_avatars"
        errors = mod.verify_manifest_dir(out_dir, out_dir / "manifest.json")
        self.assertEqual(errors, [])

    def test_is_default_avatar_url_filters_hf_identicons(self) -> None:
        self.assertTrue(
            mod.is_default_avatar_url("https://huggingface.co/avatars/69d38a934199fa57866dcd1a.svg")
        )
        self.assertFalse(
            mod.is_default_avatar_url(
                "https://cdn-avatars.huggingface.co/v1/production/uploads/abc/logo.png"
            )
        )

    def test_collect_catalog_publishers_skips_builtin_svgs(self) -> None:
        catalog: mod.CatalogDocument = {
            "models": [
                {
                    "publisher": "Community",
                    "artifacts": [
                        {
                            "publisher": "Unsloth",
                            "sources": {"hf": {"repo": "unsloth/Qwen4-GGUF"}},
                        },
                        {
                            "publisher": "PrismML",
                            "sources": {"hf": {"repo": "prism-ml/Ternary-Bonsai"}},
                        },
                    ],
                },
                {
                    "publisher": "Thinking Machines Lab",
                    "artifacts": [
                        {
                            "publisher": "Unsloth",
                            "sources": {"hf": {"repo": "unsloth/Inkling-2-Mini-GGUF"}},
                        }
                    ],
                },
            ]
        }
        missing = mod.collect_catalog_publishers(catalog, {"unsloth", "qwen"})
        self.assertNotIn("Unsloth", missing)
        self.assertEqual(missing["PrismML"]["hf"], ["prism-ml"])
        self.assertEqual(missing["Thinking Machines Lab"]["hf"], ["thinkingmachines"])

    @unittest.skipIf(Image is None, "Pillow not installed")
    def test_sync_writes_studio_and_website_and_cleans_stale(self) -> None:
        sample_png = _make_png((20, 30, 50, 255))
        responses: dict[str, bytes] = {
            "https://huggingface.co/api/organizations/prism-ml/avatar": json.dumps(
                {"avatarUrl": "https://cdn-avatars.huggingface.co/v1/production/uploads/p/logo.png"}
            ).encode(),
            "https://cdn-avatars.huggingface.co/v1/production/uploads/p/logo.png": sample_png,
            "https://huggingface.co/api/users/defaultuser/avatar": json.dumps(
                {"avatarUrl": "https://huggingface.co/avatars/abcdef0123456789.svg"}
            ).encode(),
        }

        def fake_fetch(url: str) -> bytes:
            if url not in responses:
                raise OSError(f"404 {url}")
            return responses[url]

        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp) / "inferyard"
            web = pathlib.Path(tmp) / "website"
            (root / "models").mkdir(parents=True)
            (root / "studio" / "internal" / "pages" / "brand_icons" / "org_avatars").mkdir(
                parents=True
            )
            (
                root / "studio" / "internal" / "pages" / "brand_icons" / "org_avatars" / "stale.png"
            ).write_bytes(b"stale")
            (root / "studio" / "internal" / "pages" / "model_identity.go").write_text(
                'add("unsloth-color.svg", false, "unsloth")\n',
                encoding="utf-8",
            )
            (root / "models" / "catalog.json").write_text(
                json.dumps(
                    {
                        "models": [
                            {
                                "publisher": "PrismML",
                                "artifacts": [
                                    {
                                        "publisher": "PrismML",
                                        "sources": {"hf": {"repo": "prism-ml/Bonsai"}},
                                    },
                                    {
                                        "publisher": "defaultuser",
                                        "sources": {"hf": {"repo": "defaultuser/Demo"}},
                                    },
                                ],
                            }
                        ]
                    }
                ),
                encoding="utf-8",
            )

            aliases, skipped = mod.sync_org_avatars(root, web, size=48, fetch_fn=fake_fetch)
            self.assertEqual(aliases, {"prism-ml": "prismml.png", "prismml": "prismml.png"})
            self.assertEqual(skipped, ["defaultuser"])
            studio_out = root / "studio" / "internal" / "pages" / "brand_icons" / "org_avatars"
            self.assertFalse((studio_out / "stale.png").exists())
            self.assertEqual(mod.verify_manifest_dir(studio_out, studio_out / "manifest.json"), [])
            self.assertEqual(
                mod.verify_manifest_dir(
                    web / "public" / "images" / "orgs" / "avatars",
                    web / "src" / "modules" / "community" / "org-avatars-manifest.json",
                ),
                [],
            )


if __name__ == "__main__":
    unittest.main()
