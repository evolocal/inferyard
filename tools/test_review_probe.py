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
    pkg = repo / "pkg"
    pkg.mkdir(parents=True)
    (repo / "go.mod").write_text("module example.com/probetest\n\ngo 1.22\n", encoding="utf-8")
    (repo / ".gitignore").write_text("dist/\n*.ignored\n", encoding="utf-8")
    (pkg / "math.go").write_text(
        "package pkg\n\nfunc Add(a, b int) int { return a + b }\n",
        encoding="utf-8",
    )
    subprocess.run(["git", "init", "-q"], cwd=str(repo), check=True)
    subprocess.run(["git", "config", "user.email", "test@example.com"], cwd=str(repo), check=True)
    subprocess.run(["git", "config", "user.name", "Test"], cwd=str(repo), check=True)
    subprocess.run(["git", "add", "."], cwd=str(repo), check=True)
    subprocess.run(["git", "commit", "-q", "-m", "init"], cwd=str(repo), check=True)
    return repo


class ReviewProbeTests(unittest.TestCase):
    def test_build_env_preserves_host_gocache_and_isolates_tmpdir(self) -> None:
        base = {"GOCACHE": "/host/gocache", "GOMODCACHE": "/host/gomodcache", "TMPDIR": "/old"}
        tmp = Path("/tmp/isolated-probe")
        env = review_probe.build_go_test_env(base, tmp, race=False)
        self.assertEqual(env["GOCACHE"], "/host/gocache")
        self.assertEqual(env["GOMODCACHE"], "/host/gomodcache")
        self.assertEqual(env["TMPDIR"], str(tmp))
        self.assertNotIn("CGO_ENABLED", env)

        race_env = review_probe.build_go_test_env(base, tmp, race=True)
        self.assertEqual(race_env["CGO_ENABLED"], "1")

    def test_rejects_probes_dir_inside_repo_and_existing_target_override(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            repo = _init_go_repo(root)
            inside = repo / "probes"
            rc_inside = review_probe.main(
                ["--repo", str(repo), "--probes-dir", str(inside), "--", "./pkg"]
            )
            self.assertEqual(rc_inside, review_probe.EXIT_USAGE)

            ext = root / "override.go"
            ext.write_text("package pkg\n", encoding="utf-8")
            rc_replace = review_probe.main(
                ["--repo", str(repo), "--mount", f"pkg/math.go={ext}", "--", "./pkg"]
            )
            self.assertEqual(rc_replace, review_probe.EXIT_USAGE)

            rc_escape = review_probe.main(
                ["--repo", str(repo), "--mount", f"../escape.go={ext}", "--", "./pkg"]
            )
            self.assertEqual(rc_escape, review_probe.EXIT_USAGE)

    def test_overlay_probe_red_to_green_and_preserves_probes_dir(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            repo = _init_go_repo(root)
            probes_dir = root / "probes-r1"
            probe_file = probes_dir / "pkg" / "r1_b1_probe_test.go"
            probe_file.parent.mkdir(parents=True)
            probe_file.write_text(
                'package pkg\n\nimport "testing"\n\n'
                'func TestR1B1Probe(t *testing.T) {\n'
                '  if got := Add(2, 3); got != 6 { t.Fatalf("got %d, want 6", got) }\n'
                '}\n',
                encoding="utf-8",
            )

            rc_fail = review_probe.main(
                [
                    "--repo",
                    str(repo),
                    "--probes-dir",
                    str(probes_dir),
                    "--",
                    "./pkg",
                    "-run",
                    "TestR1B1Probe",
                    "-count=1",
                ]
            )
            self.assertEqual(rc_fail, 1)
            self.assertTrue(probe_file.is_file())
            overlay_json = json.loads(
                (probes_dir / review_probe.OVERLAY_FILENAME).read_text(encoding="utf-8")
            )
            self.assertIn(str((repo / "pkg" / "r1_b1_probe_test.go").resolve()), overlay_json["Replace"])
            self.assertEqual(review_probe.snapshot_repo(repo).status, "")

            probe_file.write_text(
                'package pkg\n\nimport "testing"\n\n'
                'func TestR1B1Probe(t *testing.T) {\n'
                '  if got := Add(2, 3); got != 5 { t.Fatalf("got %d, want 5", got) }\n'
                '}\n',
                encoding="utf-8",
            )
            rc_pass = review_probe.main(
                [
                    "--repo",
                    str(repo),
                    "--probes-dir",
                    str(probes_dir),
                    "--",
                    "./pkg",
                    "-run",
                    "TestR1B1Probe",
                    "-count=1",
                ]
            )
            self.assertEqual(rc_pass, 0)
            self.assertEqual(review_probe.snapshot_repo(repo).status, "")

    def test_dirty_repo_guard_returns_exit_code_3(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            repo = _init_go_repo(root)
            probes_dir = root / "probes-dirty"
            probe_file = probes_dir / "pkg" / "dirty_probe_test.go"
            probe_file.parent.mkdir(parents=True)
            dirty_target = (repo / "accidental.txt").resolve()
            probe_file.write_text(
                'package pkg\n\nimport (\n  "os"\n  "testing"\n)\n\n'
                'func TestDirtyWrite(t *testing.T) {\n'
                f'  if err := os.WriteFile({json.dumps(str(dirty_target))}, []byte("oops"), 0o644); err != nil {{ t.Fatal(err) }}\n'
                '}\n',
                encoding="utf-8",
            )

            rc = review_probe.main(
                [
                    "--repo",
                    str(repo),
                    "--probes-dir",
                    str(probes_dir),
                    "--",
                    "./pkg",
                    "-run",
                    "TestDirtyWrite",
                    "-count=1",
                ]
            )
            self.assertEqual(rc, review_probe.EXIT_REPO_DIRTY)
            self.assertTrue(dirty_target.exists())
            os.unlink(dirty_target)

    def test_ignored_path_write_returns_exit_code_3_even_in_existing_dir(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            repo = _init_go_repo(root)
            dist_dir = repo / "dist"
            dist_dir.mkdir()
            (dist_dir / "keep.txt").write_text("preexisting", encoding="utf-8")

            probes_dir = root / "probes-ignored"
            probe_file = probes_dir / "pkg" / "ignored_probe_test.go"
            probe_file.parent.mkdir(parents=True)
            ignored_target = (dist_dir / "new-artifact.txt").resolve()
            probe_file.write_text(
                'package pkg\n\nimport (\n  "os"\n  "testing"\n)\n\n'
                "func TestIgnoredWrite(t *testing.T) {\n"
                f'  if err := os.WriteFile({json.dumps(str(ignored_target))}, []byte("oops"), 0o644); err != nil {{ t.Fatal(err) }}\n'
                "}\n",
                encoding="utf-8",
            )

            rc = review_probe.main(
                [
                    "--repo",
                    str(repo),
                    "--probes-dir",
                    str(probes_dir),
                    "--",
                    "./pkg",
                    "-run",
                    "TestIgnoredWrite",
                    "-count=1",
                ]
            )
            self.assertEqual(rc, review_probe.EXIT_REPO_DIRTY)
            self.assertTrue(ignored_target.exists())
            os.unlink(ignored_target)


if __name__ == "__main__":
    unittest.main()
