"""Unit tests for tools/review_probe.py."""

from __future__ import annotations

import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import review_probe


def _init_go_repo(root: Path) -> Path:
    repo = root / "repo"
    (repo / "pkg").mkdir(parents=True)
    (repo / "go.mod").write_text("module example.com/probetest\n\ngo 1.22\n", encoding="utf-8")
    (repo / ".gitignore").write_text("dist/\n*.ignored\n", encoding="utf-8")
    (repo / "pkg/math.go").write_text("package pkg\n\nfunc Add(a, b int) int { return a + b }\n", encoding="utf-8")
    for args in (["git", "init", "-q"], ["git", "config", "user.email", "t@e.com"], ["git", "config", "user.name", "T"], ["git", "add", "."], ["git", "commit", "-q", "-m", "init"]):
        subprocess.run(args, cwd=str(repo), check=True)
    return repo


class ReviewProbeTests(unittest.TestCase):
    def test_build_env_and_usage_rejections(self) -> None:
        base = {"GOCACHE": "/host/gocache", "GOMODCACHE": "/host/gomodcache", "TMPDIR": "/old"}
        iso_tmp = Path("/tmp/iso")
        env = review_probe.build_go_test_env(base, iso_tmp, race=False)
        self.assertEqual((env["GOCACHE"], env["GOMODCACHE"], env["TMPDIR"]), ("/host/gocache", "/host/gomodcache", str(iso_tmp)))
        self.assertNotIn("CGO_ENABLED", env)
        self.assertEqual(review_probe.build_go_test_env(base, iso_tmp, race=True)["CGO_ENABLED"], "1")

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            repo = _init_go_repo(root)
            ext = root / "override.go"
            ext.write_text("package pkg\n", encoding="utf-8")
            for argv in (
                ["--repo", str(repo), "--probes-dir", str(repo / "probes"), "--", "./pkg"],
                ["--repo", str(repo), "--mount", f"pkg/math.go={ext}", "--", "./pkg"],
                ["--repo", str(repo), "--mount", f"../escape.go={ext}", "--", "./pkg"],
            ):
                self.assertEqual(review_probe.main(argv), review_probe.EXIT_USAGE)

    def test_overlay_probe_red_to_green_and_dirty_repo_guards(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            repo = _init_go_repo(root)
            probes = root / "probes"
            pf = probes / "pkg/r1_probe_test.go"
            pf.parent.mkdir(parents=True)
            pf.write_text('package pkg\nimport "testing"\nfunc TestR1(t *testing.T){ if Add(2,3)!=6 { t.Fatal("fail") } }\n', encoding="utf-8")
            self.assertEqual(review_probe.main(["--repo", str(repo), "--probes-dir", str(probes), "--", "./pkg", "-run", "TestR1", "-count=1"]), 1)
            ov = json.loads((probes / review_probe.OVERLAY_FILENAME).read_text(encoding="utf-8"))
            self.assertIn(str((repo / "pkg/r1_probe_test.go").resolve()), ov["Replace"])

            pf.write_text('package pkg\nimport "testing"\nfunc TestR1(t *testing.T){ if Add(2,3)!=5 { t.Fatal("fail") } }\n', encoding="utf-8")
            self.assertEqual(review_probe.main(["--repo", str(repo), "--probes-dir", str(probes), "--", "./pkg", "-run", "TestR1", "-count=1"]), 0)
            self.assertEqual(review_probe.snapshot_repo(repo).status, "")

            # Dirty untracked file and dirty ignored file both return EXIT_REPO_DIRTY (3).
            (repo / "dist").mkdir()
            (repo / "dist/keep.txt").write_text("ok", encoding="utf-8")
            for name, target in (("untracked", (repo / "accidental.txt").resolve()), ("ignored", (repo / "dist/new.txt").resolve())):
                with self.subTest(case=name):
                    pf.write_text(
                        f'package pkg\nimport ("os"; "testing")\nfunc TestDirty(t *testing.T){{ if err:=os.WriteFile({json.dumps(str(target))},[]byte("x"),0o644); err!=nil {{ t.Fatal(err) }} }}\n',
                        encoding="utf-8",
                    )
                    self.assertEqual(review_probe.main(["--repo", str(repo), "--probes-dir", str(probes), "--", "./pkg", "-run", "TestDirty", "-count=1"]), review_probe.EXIT_REPO_DIRTY)
                    os.unlink(target)


if __name__ == "__main__":
    unittest.main()
