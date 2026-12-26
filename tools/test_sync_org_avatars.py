import importlib.util
import json
import pathlib
import shutil
import struct
import tempfile
import unittest
import urllib.error
import zlib
from email.message import Message

import sync_org_avatars as mod


def _png_chunk(tag: bytes, data: bytes) -> bytes:
    return struct.pack(">I", len(data)) + tag + data + struct.pack(">I", zlib.crc32(tag + data))


def _make_png(width: int, height: int, rgba_pixel: bytes) -> bytes:
    row = b"\x00" + rgba_pixel * width
    return (
        b"\x89PNG\r\n\x1a\n"
        + _png_chunk(b"IHDR", struct.pack(">IIBBBBB", width, height, 8, 6, 0, 0, 0))
        + _png_chunk(b"IDAT", zlib.compress(row * height))
        + _png_chunk(b"IEND", b"")
    )


def _png_dimensions_and_corner(png: bytes) -> tuple[int, int, tuple[int, int, int, int]]:
    w, h, depth, kind = struct.unpack(">IIBB", png[16:26])
    assert depth == 8 and kind in (2, 6)
    pos, data = 8, b""
    while pos < len(png):
        length, tag = struct.unpack(">I4s", png[pos : pos + 8])
        if tag == b"IDAT":
            data += png[pos + 8 : pos + 8 + length]
        pos += 12 + length
    raw = zlib.decompress(data)
    pixel = raw[1:5] if kind == 6 else raw[1:4] + b"\xff"
    return w, h, (pixel[0], pixel[1], pixel[2], pixel[3])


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
                {
                    "publisher": "ModelScopeOrg",
                    "artifacts": [
                        {
                            "publisher": "ModelScopeOrg",
                            "sources": {"modelscope": {"repo": "ms-owner/Demo-Model"}},
                        }
                    ],
                },
            ]
        }
        missing = mod.collect_catalog_publishers(catalog, {"unsloth", "qwen"})
        self.assertNotIn("Unsloth", missing)
        self.assertEqual(missing["PrismML"]["hf"], ["prism-ml"])
        self.assertEqual(missing["Thinking Machines Lab"]["hf"], ["thinkingmachines"])
        self.assertEqual(missing["ModelScopeOrg"], {"hf": [], "ms": ["ms-owner"]})

    def test_sync_writes_studio_and_website_and_cleans_stale(self) -> None:
        sample_png = _make_png(64, 40, b"\x14\x1e\x32\xff")
        responses: dict[str, bytes] = {
            "https://huggingface.co/api/organizations/prism-ml/avatar": json.dumps(
                {"avatarUrl": "https://cdn-avatars.huggingface.co/v1/production/uploads/p/logo.png"}
            ).encode(),
            "https://cdn-avatars.huggingface.co/v1/production/uploads/p/logo.png": sample_png,
            "https://huggingface.co/api/users/defaultuser/avatar": json.dumps(
                {"avatarUrl": "https://huggingface.co/avatars/abcdef0123456789.svg"}
            ).encode(),
            "https://modelscope.cn/api/v1/users/ms-owner": json.dumps(
                {"Data": {"Avatar": "https://modelscope.cn/uploads/ms-owner.png"}}
            ).encode(),
            "https://modelscope.cn/uploads/ms-owner.png": sample_png,
        }

        def fake_fetch(url: str) -> bytes:
            if url not in responses:
                raise urllib.error.HTTPError(url, 404, "Not Found", Message(), None)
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
                                    {
                                        "publisher": "ModelScopeOrg",
                                        "sources": {"modelscope": {"repo": "ms-owner/Demo"}},
                                    },
                                ],
                            }
                        ]
                    }
                ),
                encoding="utf-8",
            )

            has_pillow_runtime = (
                importlib.util.find_spec("PIL") is not None or shutil.which("uv") is not None
            )
            normalize_fn = (
                mod.normalize_png_bytes
                if has_pillow_runtime
                else (lambda _raw, sz: _make_png(sz, sz, b"\x14\x1e\x32\xff"))
            )
            aliases, skipped = mod.sync_org_avatars(
                root, web, size=48, fetch_fn=fake_fetch, normalize_fn=normalize_fn
            )
            self.assertEqual(
                aliases,
                {
                    "ms-owner": "modelscopeorg.png",
                    "modelscopeorg": "modelscopeorg.png",
                    "prism-ml": "prismml.png",
                    "prismml": "prismml.png",
                },
            )
            self.assertEqual(skipped, ["defaultuser"])
            studio_out = root / "studio" / "internal" / "pages" / "brand_icons" / "org_avatars"
            self.assertFalse((studio_out / "stale.png").exists())
            w, h, corner = _png_dimensions_and_corner((studio_out / "prismml.png").read_bytes())
            self.assertEqual((w, h), (48, 48))
            self.assertEqual(corner[3], 255)
            self.assertEqual(mod.verify_manifest_dir(studio_out, studio_out / "manifest.json"), [])
            self.assertEqual(
                mod.verify_manifest_dir(
                    web / "public" / "images" / "orgs" / "avatars",
                    web / "src" / "modules" / "community" / "org-avatars-manifest.json",
                ),
                [],
            )

    def test_sync_aborts_without_modifying_existing_avatars_on_timeout(self) -> None:
        def timeout_fetch(url: str) -> bytes:
            raise TimeoutError(f"timed out: {url}")

        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp) / "inferyard"
            out_dir = root / "studio" / "internal" / "pages" / "brand_icons" / "org_avatars"
            (root / "models").mkdir(parents=True)
            out_dir.mkdir(parents=True)
            (out_dir / "existing.png").write_bytes(b"keep-me")
            (out_dir / "manifest.json").write_text(
                '{"aliases":{"prismml":"existing.png"}}\n', encoding="utf-8"
            )
            (root / "studio" / "internal" / "pages" / "model_identity.go").write_text(
                'add("unsloth-color.svg", false, "unsloth")\n', encoding="utf-8"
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
                                    }
                                ],
                            }
                        ]
                    }
                ),
                encoding="utf-8",
            )
            with self.assertRaises(RuntimeError):
                mod.sync_org_avatars(root, None, size=48, fetch_fn=timeout_fetch)
            self.assertEqual((out_dir / "existing.png").read_bytes(), b"keep-me")


if __name__ == "__main__":
    unittest.main()
