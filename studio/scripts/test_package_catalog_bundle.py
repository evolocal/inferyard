"""Integration and contract tests for single-source catalog bundling in studio/scripts/package.py."""

from __future__ import annotations

import json
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import package as pkg_mod


class PackageCatalogBundleTests(unittest.TestCase):
    def test_build_bundled_catalog_bytes_uses_go_single_source_and_includes_security(self) -> None:
        raw = pkg_mod.build_bundled_catalog_bytes()
        doc = json.loads(raw.decode("utf-8"))
        self.assertIsInstance(doc.get("catalog"), dict)
        self.assertIsInstance(doc.get("evidence"), dict)
        repo_security = json.loads(
            (pkg_mod.REPO_ROOT / "models" / "security-policy.json").read_text(encoding="utf-8")
        )
        self.assertEqual(doc.get("security"), repo_security)

    def test_prebuilt_catalog_bundle_override_and_validation(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            valid = Path(tmp) / "valid.bundle.json"
            payload = (json.dumps({"catalog": {"models": []}, "evidence": {}, "security": {"advisories": []}}) + "\n").encode("utf-8")
            valid.write_bytes(payload)
            self.assertEqual(pkg_mod.build_bundled_catalog_bytes(catalog_bundle=valid), payload)

            missing_sec = Path(tmp) / "missing-sec.bundle.json"
            missing_sec.write_text(json.dumps({"catalog": {}, "evidence": {}}), encoding="utf-8")
            with self.assertRaisesRegex(ValueError, "catalog_bundle_missing_security"):
                pkg_mod.build_bundled_catalog_bytes(catalog_bundle=missing_sec)


if __name__ == "__main__":
    unittest.main()
