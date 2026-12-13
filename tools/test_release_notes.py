"""Unit tests for tools/release_notes.py."""

from __future__ import annotations

import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import release_notes  # noqa: E402


class ReleaseNotesTests(unittest.TestCase):
    def test_extract_filter_and_render_notes(self) -> None:
        changelog = "# Changelog\n\n## 0.0.8\n\n- Highlight A\n- Highlight B\n\n## 0.0.7\n\n- Older\n"
        self.assertEqual(
            release_notes.extract_changelog_section(changelog, "0.0.8"),
            "- Highlight A\n- Highlight B",
        )
        self.assertEqual(release_notes.extract_changelog_section("## v0.0.8\n\n- A\n", "0.0.8"), "- A")
        self.assertEqual(release_notes.extract_changelog_section(changelog, "0.0.9"), "")

        generated = (
            "## What's Changed\n"
            "* feat: fast release (#171)\n"
            "* chore(release): prepare v0.0.8 (#172)\n\n\n"
            "**Full Changelog**: https://example.com/compare/v0.0.7...v0.0.8\n"
        )
        filtered = release_notes.filter_generated_notes(generated)
        self.assertNotIn("chore(release)", filtered)
        self.assertIn("* feat: fast release (#171)", filtered)
        self.assertIn("**Full Changelog**:", filtered)

        rendered = release_notes.render_release_notes(
            version="0.0.8", changelog_text=changelog, generated_text=generated
        )
        self.assertIn("## macOS installation", rendered)
        self.assertIn("Developer ID signed and notarized", rendered)
        self.assertNotIn("xattr -dr com.apple.quarantine", rendered)
        self.assertIn("## Highlights\n\n- Highlight A\n- Highlight B", rendered)
        self.assertNotIn("chore(release)", rendered)
        self.assertTrue(rendered.endswith("\n"))

        rendered_no_cl = release_notes.render_release_notes(
            version="0.0.9", changelog_text=changelog, generated_text=generated
        )
        self.assertNotIn("## Highlights", rendered_no_cl)

    def test_cli_writes_output_file(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            cl, gen, out = root / "CHANGELOG.md", root / "generated.md", root / "sub/notes.md"
            cl.write_text("# Changelog\n\n## 0.0.8\n\n- Item 1\n", encoding="utf-8")
            gen.write_text("## What's Changed\n* chore(release): prepare v0.0.8\n* fix: bug\n", encoding="utf-8")
            rc = release_notes.main(
                ["--version", "0.0.8", "--changelog", str(cl), "--generated", str(gen), "--out", str(out)]
            )
            self.assertEqual(rc, 0)
            text = out.read_text(encoding="utf-8")
            self.assertIn("## Highlights\n\n- Item 1", text)
            self.assertIn("* fix: bug", text)
            self.assertNotIn("chore(release)", text)


if __name__ == "__main__":
    unittest.main()
