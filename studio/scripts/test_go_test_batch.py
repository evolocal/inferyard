from __future__ import annotations

import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


BATCH = Path(__file__).with_name("go_test_batch.py")
WRITE_CACHE = """
import os
from pathlib import Path
import sys

cache = Path(os.environ["GOCACHE"])
(cache / "test-artifact").write_text("built")
print(cache)
print(os.environ["GOMODCACHE"])
sys.exit(int(sys.argv[1]))
"""


class GoTestBatchTests(unittest.TestCase):
    def setUp(self) -> None:
        parent = tempfile.TemporaryDirectory()
        self.addCleanup(parent.cleanup)
        self.host = Path(parent.name)
        self.env = dict(os.environ, GOCACHE=parent.name, GOMODCACHE="modules", CI="")
        self.env.pop("INFERYARD_BATCH_GOCACHE", None)

    def run_batch(self, *args: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run(
            [sys.executable, str(BATCH), *args],
            env=self.env, capture_output=True, text=True, check=False,
        )

    def test_success_and_failure_clean_only_the_disposable_cache(self) -> None:
        marker = self.host / "keep"
        marker.write_text("host")
        for status in (0, 17):
            with self.subTest(status=status):
                result = self.run_batch("--", sys.executable, "-c", WRITE_CACHE, str(status))
                self.assertEqual(result.returncode, status, result.stderr)
                cache, modules = result.stdout.splitlines()
                self.assertTrue(Path(cache).is_absolute())
                self.assertNotEqual(Path(cache), self.host)
                self.assertFalse(Path(cache).exists())
                self.assertEqual(modules, "modules")
                self.assertEqual(list(self.host.iterdir()), [marker])

    def test_nested_batch_uses_outer_cache_until_outer_exit(self) -> None:
        script = """
import os, pathlib, subprocess, sys
cache = pathlib.Path(os.environ["GOCACHE"])
subprocess.run([sys.executable, sys.argv[1], sys.executable, "-c", sys.argv[2], "0"], check=True)
print(cache)
print((cache / "test-artifact").read_text())
"""
        result = self.run_batch(sys.executable, "-c", script, str(BATCH), WRITE_CACHE)
        self.assertEqual(result.returncode, 0, result.stderr)
        inner, _, outer, contents = result.stdout.splitlines()
        self.assertEqual(inner, outer)
        self.assertEqual(contents, "built")
        self.assertFalse(Path(outer).exists())

    def test_ci_keeps_its_configured_cache(self) -> None:
        self.env["CI"] = "true"
        result = self.run_batch(sys.executable, "-c", WRITE_CACHE, "0")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((self.host / "test-artifact").read_text(), "built")


if __name__ == "__main__":
    unittest.main()
