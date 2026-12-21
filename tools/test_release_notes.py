"""Unit tests for tools/release_notes.py."""

from __future__ import annotations

import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import release_notes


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
        self.assertNotIn("## macOS installation", rendered)
        self.assertNotIn("Developer ID signed and notarized", rendered)
        self.assertNotIn("xattr -dr com.apple.quarantine", rendered)
        self.assertTrue(rendered.startswith("## Highlights\n\n- Highlight A\n- Highlight B"))
        self.assertNotIn("chore(release)", rendered)
        self.assertTrue(rendered.endswith("\n"))

        rendered_no_cl = release_notes.render_release_notes(
            version="0.0.9", changelog_text=changelog, generated_text=generated
        )
        self.assertNotIn("## Highlights", rendered_no_cl)


if __name__ == "__main__":
    unittest.main()
