"""Unit tests for Go reverse-dependency scope selection in tools/test_changed.py."""

from __future__ import annotations

import io
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import test_changed

REPO_ROOT = Path(__file__).resolve().parents[1]


def _write_text(path: Path, text: str) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text, encoding="utf-8")


def _build_synthetic_repo(root: Path) -> None:
    _write_text(root / "go.mod", "module example.com/demo\n\ngo 1.24\n")
    _write_text(
        root / "internal/base/base.go",
        'package base\n\nimport _ "embed"\n\n//go:embed data/asset.json\nvar Asset []byte\n\nfunc Value() int { return 1 }\n',
    )
    _write_text(root / "internal/base/data/asset.json", "{}\n")
    _write_text(
        root / "internal/mid/mid.go",
        'package mid\n\nimport "example.com/demo/internal/base"\n\nfunc Mid() int { return base.Value() }\n',
    )
    _write_text(
        root / "internal/leaf/leaf.go",
        'package leaf\n\nimport "example.com/demo/internal/mid"\n\nfunc Leaf() int { return mid.Mid() }\n',
    )
    _write_text(
        root / "internal/consumer/consumer.go",
        'package consumer\n\nimport "example.com/demo/internal/leaf"\n\nfunc Consume() int { return leaf.Leaf() }\n',
    )
    _write_text(
        root / "internal/testdep/testdep.go",
        "package testdep\n\nfunc Ok() bool { return true }\n",
    )
    _write_text(
        root / "internal/testdep/testdep_test.go",
        'package testdep_test\n\nimport (\n\t"testing"\n\t"example.com/demo/internal/leaf"\n)\n\nfunc TestLeaf(t *testing.T) { _ = leaf.Leaf() }\n',
    )
    _write_text(
        root / "internal/unrelated/unrelated.go",
        "package unrelated\n\nfunc Alone() int { return 42 }\n",
    )
    _write_text(
        root / "studio/main.go",
        'package main\n\nimport "example.com/demo/studio/internal/pages"\n\nfunc main() { _ = pages.Render() }\n',
    )
    _write_text(
        root / "studio/internal/core/core.go",
        'package core\n\nimport "example.com/demo/internal/base"\n\nfunc Load() int { return base.Value() }\n',
    )
    _write_text(
        root / "studio/internal/pages/pages.go",
        'package pages\n\nimport "example.com/demo/studio/internal/core"\n\nfunc Render() int { return core.Load() }\n',
    )
    _write_text(
        root / "studio/internal/dots/dots.go",
        "package dots\n\nfunc Dot() int { return 7 }\n",
    )


class TestGoReverseDependencyGraph(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.repo = Path(self._tmp.name)
        _build_synthetic_repo(self.repo)

    def tearDown(self) -> None:
        self._tmp.cleanup()

    def test_leaf_package_change_hits_leaf_and_dependents_only(self) -> None:
        for scope_only in (False, True):
            with self.subTest(scope_only=scope_only):
                plan = test_changed.compute_scope_plan(self.repo, ["internal/leaf/leaf.go"], scope_only=scope_only)
                self.assertEqual((plan.full_ci, plan.run_core, plan.run_studio, plan.studio_pkgs), (False, True, False, ()))
                self.assertEqual(plan.core_pkgs, ("./internal/consumer", "./internal/leaf", "./internal/testdep"))
                self.assertNotIn("./internal/unrelated", plan.core_pkgs)
                self.assertNotIn("./internal/base", plan.core_pkgs)

    def test_shared_base_change_reaches_transitive_core_and_studio_dependents(self) -> None:
        for scope_only in (False, True):
            with self.subTest(scope_only=scope_only):
                plan = test_changed.compute_scope_plan(self.repo, ["internal/base/base.go"], scope_only=scope_only)
                self.assertEqual(plan.core_pkgs, ("./internal/base", "./internal/consumer", "./internal/leaf", "./internal/mid", "./internal/testdep"))
                self.assertNotIn("./internal/unrelated", plan.core_pkgs)
                self.assertEqual((plan.run_studio, plan.studio_pkgs, plan.run_windows, plan.win_studio_pkgs), (True, (".", "./internal/core", "./internal/pages"), True, ("./internal/core", "./internal/pages")))
                self.assertNotIn("./internal/dots", plan.studio_pkgs)

    def test_embedded_asset_change_triggers_owning_package_and_dependents(self) -> None:
        for scope_only in (False, True):
            with self.subTest(scope_only=scope_only):
                plan = test_changed.compute_scope_plan(
                    self.repo, ["internal/base/data/asset.json"], scope_only=scope_only
                )
                self.assertIn("./internal/base", plan.core_pkgs)
                self.assertIn("./internal/consumer", plan.core_pkgs)
                self.assertIn("./internal/pages", plan.studio_pkgs)

    def test_missing_go_binary_falls_back_cleanly(self) -> None:
        with mock.patch.object(test_changed.subprocess, "run", side_effect=FileNotFoundError("go")):
            graph = test_changed.build_go_reverse_graph(self.repo, use_go_list=True)
        core, studio = test_changed.resolve_affected_packages(
            graph, {"example.com/demo/internal/base"}
        )
        self.assertIn("./internal/consumer", core)
        self.assertNotIn("./internal/unrelated", core)
        self.assertEqual(studio, [".", "./internal/core", "./internal/pages"])

    def test_scope_only_never_invokes_go_subprocess(self) -> None:
        with mock.patch.object(
            test_changed.subprocess, "run", side_effect=AssertionError("go list must not run")
        ):
            plan = test_changed.compute_scope_plan(
                self.repo, ["internal/leaf/leaf.go"], scope_only=True
            )
        self.assertEqual(
            plan.core_pkgs, ("./internal/consumer", "./internal/leaf", "./internal/testdep")
        )


class TestScopePlanRules(unittest.TestCase):
    def test_fail_closed_full_ci_triggers(self) -> None:
        cases: list[tuple[str, list[str] | None, bool]] = [
            ("go.mod", ["go.mod"], False),
            ("go.sum", ["go.sum"], False),
            ("assets_embed.go", ["assets_embed.go"], False),
            ("studio-check.yml", [".github/workflows/studio-check.yml"], False),
            ("pluvy config", [".pluvy/pluvy.json"], False),
            ("mise.toml", ["mise.toml"], False),
            ("unresolved base", None, False),
            ("force_full", ["MAINTENANCE.md"], True),
        ]
        for label, changed, force_full in cases:
            with self.subTest(case=label):
                plan = test_changed.compute_scope_plan(REPO_ROOT, changed, force_full=force_full, scope_only=True)
                self.assertEqual((plan.full_ci, plan.fast_path, plan.core_pkgs, plan.studio_pkgs), (True, "none", ("./internal/...", "./cmd/..."), (".", "./internal/...")))
                for flag in (plan.run_pluvy, plan.run_core, plan.run_studio, plan.run_studio_e2e, plan.run_python, plan.run_contracts, plan.run_governance, plan.run_race, plan.run_cross, plan.run_windows, plan.win_install):
                    self.assertTrue(flag)

    def test_governance_docs_and_topology_hit_internal_governance(self) -> None:
        for rel in ("MAINTENANCE.md", "topology/topology.json"):
            with self.subTest(changed=rel):
                plan = test_changed.compute_scope_plan(REPO_ROOT, [rel], scope_only=True)
                self.assertFalse(plan.full_ci)
                self.assertTrue(plan.run_core)
                self.assertTrue(plan.run_governance)
                self.assertEqual(plan.core_pkgs, ("./internal/governance",))
                self.assertFalse(plan.run_studio)
                self.assertFalse(plan.run_windows)
                cmds, _ = test_changed.collect_plan(REPO_ROOT, [rel], full=False)
                go_core = [cmd for label, cmd, _ in cmds if label == "go-core"]
                self.assertEqual(go_core, [["go", "test", "-short", "./internal/governance"]])

    def test_engine_track_mapping(self) -> None:
        cases = (
            (["internal/engine/driver_splash.go"], ("splash",)),
            (
                ["internal/engine/driver_llamacpp.go"],
                ("llama-cpp-prism", "llama-cpp-prism-win", "llama-cpp-upstream"),
            ),
            (
                ["internal/adapters/prism.go"],
                ("llama-cpp-prism", "llama-cpp-prism-win", "llama-cpp-upstream"),
            ),
            (["internal/engine/driver_mlxlm.go"], ("mlx-lm",)),
            (["internal/engine/driver_omlx.go"], ("omlx",)),
            (["internal/engine/driver_vllm.go"], ("vllm",)),
            (["internal/engine/driver_strata.go"], ("polystrata", "strata")),
            (["internal/engine/driver_ninfer.go"], ("ninfer",)),
            (["internal/adapters/ninfer_local_test.go"], ("ninfer",)),
            (["internal/provisioning/engine_prepare_ninfer_test.go"], ("ninfer",)),
        )
        for files, expected in cases:
            with self.subTest(files=files):
                plan = test_changed.compute_scope_plan(REPO_ROOT, files, scope_only=True)
                self.assertEqual(plan.engine_tracks, expected)

    def test_release_version_only_fast_path(self) -> None:
        for files in (["studio/VERSION", "CHANGELOG.md"], ["studio/VERSION"]):
            with self.subTest(files=files):
                plan = test_changed.compute_scope_plan(REPO_ROOT, files, scope_only=True)
                self.assertFalse(plan.full_ci)
                self.assertEqual(plan.fast_path, "release_version_only")
                self.assertTrue(plan.run_version)
                self.assertFalse(plan.run_windows)
                self.assertFalse(plan.run_core)
                self.assertFalse(plan.run_studio)
                self.assertFalse(plan.run_studio_e2e)
                self.assertFalse(plan.run_contracts)
                self.assertFalse(plan.run_pluvy)

    def test_engines_verified_only_fast_path(self) -> None:
        plan = test_changed.compute_scope_plan(
            REPO_ROOT, ["engines/verified.json"], scope_only=True
        )
        self.assertFalse(plan.full_ci)
        self.assertEqual(plan.fast_path, "engines_verified_only")
        self.assertTrue(plan.run_contracts)
        self.assertFalse(plan.run_windows)
        self.assertFalse(plan.run_core)
        self.assertFalse(plan.run_studio)
        self.assertFalse(plan.run_studio_e2e)
        self.assertFalse(plan.run_pluvy)
        self.assertFalse(plan.run_version)
        self.assertIn("llama-cpp-upstream", plan.engine_tracks)

    def test_docs_only_fast_path(self) -> None:
        gov_plan = test_changed.compute_scope_plan(
            REPO_ROOT, ["MAINTENANCE.md", "docs/guide.md"], scope_only=True
        )
        self.assertFalse(gov_plan.full_ci)
        self.assertEqual(gov_plan.fast_path, "docs_only")
        self.assertTrue(gov_plan.run_core)
        self.assertEqual(gov_plan.core_pkgs, ("./internal/governance",))
        self.assertTrue(gov_plan.run_governance)
        self.assertFalse(gov_plan.run_studio)
        self.assertFalse(gov_plan.run_windows)

        plain_plan = test_changed.compute_scope_plan(
            REPO_ROOT, ["docs/guide.md", ".github/PULL_REQUEST_TEMPLATE.md"], scope_only=True
        )
        self.assertFalse(plain_plan.full_ci)
        self.assertEqual(plain_plan.fast_path, "docs_only")
        self.assertFalse(plain_plan.run_core)
        self.assertTrue(plain_plan.run_governance)
        self.assertFalse(plain_plan.run_windows)

        embedded_plan = test_changed.compute_scope_plan(
            REPO_ROOT, ["internal/embedded/data/community/README.md"], scope_only=True
        )
        self.assertEqual(embedded_plan.fast_path, "none")

        mixed_plan = test_changed.compute_scope_plan(
            REPO_ROOT, ["README.md", "tools/dev.py"], scope_only=True
        )
        self.assertEqual(mixed_plan.fast_path, "none")
        self.assertTrue(mixed_plan.run_python)

        with tempfile.TemporaryDirectory() as td:
            repo = Path(td)
            git_env = {**os.environ, "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@e", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@e"}
            g = lambda *a: subprocess.run(["git", "-c", "commit.gpgsign=false", *a], cwd=repo, env=git_env, capture_output=True, text=True, check=True).stdout.strip()
            _write_text(repo / "internal/embedded/data/community/README.md", "same content\n")
            _write_text(repo / "docs/a.md", "doc content\n")
            g("init", "-q")
            g("add", ".")
            g("commit", "-q", "-m", "init")
            base_sha = g("rev-parse", "HEAD")
            g("mv", "docs/a.md", "docs/b.md")
            g("commit", "-q", "-m", "rename plain doc")
            self.assertEqual(test_changed.detect_changed_files(repo, base_sha), ["docs/a.md", "docs/b.md"])
            self.assertEqual(test_changed.compute_scope_plan(repo, test_changed.detect_changed_files(repo, base_sha), scope_only=True).fast_path, "docs_only")
            mid_sha = g("rev-parse", "HEAD")
            g("mv", "internal/embedded/data/community/README.md", "docs/community.md")
            g("commit", "-q", "-m", "move embedded readme")
            moved = test_changed.detect_changed_files(repo, mid_sha)
            self.assertEqual(moved, ["docs/community.md", "internal/embedded/data/community/README.md"])
            self.assertEqual(test_changed.compute_scope_plan(repo, moved, scope_only=True).fast_path, "none")

    def test_engines_verified_json_diff_extracts_changed_tracks_and_shared_runtimes(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            repo = Path(td)
            git_env = {**os.environ, "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@e", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@e"}

            def g(*args: str) -> str:
                return subprocess.run(["git", "-c", "commit.gpgsign=false", *args], cwd=repo, env=git_env, capture_output=True, text=True, check=True).stdout.strip()

            manifest = {
                "schema_version": 1,
                "mirror_base": "https://updates.evolocal.ai",
                "shared_runtimes": {"linux-cuda-12.8-cudart": {"sha256": "1" * 64}},
                "engines": {
                    "llama-cpp": {"releases": [
                        {"track": "llama-cpp-upstream", "version": "b100", "builds": [{"platform": "linux/amd64", "backend": "cuda", "runtime_refs": ["linux-cuda-12.8-cudart"]}]},
                        {"track": "llama-cpp-prism", "version": "p100", "builds": [{"platform": "linux/amd64", "backend": "cpu", "runtime_refs": []}]},
                    ]},
                    "mlx-lm": {"releases": [{"track": "mlx-lm", "version": "0.1", "builds": []}]},
                },
            }
            _write_text(repo / "engines/verified.json", json.dumps(manifest))
            g("init", "-q")
            g("add", ".")
            g("commit", "-q", "-m", "v1")
            sha1 = g("rev-parse", "HEAD")

            manifest["engines"]["llama-cpp"]["releases"][0]["version"] = "b101"
            _write_text(repo / "engines/verified.json", json.dumps(manifest))
            g("add", "engines/verified.json")
            g("commit", "-q", "-m", "bump upstream")
            sha2 = g("rev-parse", "HEAD")
            plan = test_changed.compute_scope_plan(repo, ["engines/verified.json"], scope_only=True, base_ref=sha1)
            self.assertEqual(plan.fast_path, "engines_verified_only")
            self.assertTrue(plan.run_contracts)
            self.assertFalse(plan.run_core)
            self.assertEqual(plan.engine_tracks, ("llama-cpp-upstream",))

            manifest["shared_runtimes"]["linux-cuda-12.8-cudart"]["sha256"] = "2" * 64
            _write_text(repo / "engines/verified.json", json.dumps(manifest))
            g("add", "engines/verified.json")
            g("commit", "-q", "-m", "bump shared runtime")
            rt_plan = test_changed.compute_scope_plan(repo, ["engines/verified.json"], scope_only=True, base_ref=sha2)
            self.assertEqual(rt_plan.fast_path, "engines_verified_only")
            self.assertEqual(rt_plan.engine_tracks, ("llama-cpp-upstream",))

            fail_closed = test_changed.compute_scope_plan(repo, ["engines/verified.json"], scope_only=True, base_ref="deadbeef" * 5)
            self.assertEqual(fail_closed.engine_tracks, ("llama-cpp-prism", "llama-cpp-upstream", "mlx-lm"))

    def test_race_windows_l2_and_python_scopes(self) -> None:
        hostlock_plan = test_changed.compute_scope_plan(
            REPO_ROOT, ["internal/hostlock/lock.go"], scope_only=True
        )
        self.assertTrue(hostlock_plan.run_race)
        self.assertIn("./internal/hostlock", hostlock_plan.race_core_pkgs)
        self.assertTrue(hostlock_plan.run_windows)
        self.assertIn("./internal/runtime", hostlock_plan.win_core_pkgs)

        pages_plan = test_changed.compute_scope_plan(
            REPO_ROOT, ["studio/internal/pages/settings.go"], scope_only=True
        )
        self.assertFalse(pages_plan.run_race)
        self.assertEqual(pages_plan.race_studio_pkgs, ())
        self.assertTrue(pages_plan.run_windows)
        self.assertIn("./internal/pages", pages_plan.win_studio_pkgs)

        remote_plan = test_changed.compute_scope_plan(
            REPO_ROOT, ["studio/internal/remotenode/agent.go"], scope_only=True
        )
        self.assertTrue(remote_plan.run_race)
        self.assertIn("./internal/remotenode", remote_plan.race_studio_pkgs)
        self.assertEqual(remote_plan.studio_l2_pkgs, ("./internal/remotenode",))

        py_plan = test_changed.compute_scope_plan(
            REPO_ROOT, ["tools/dev.py", "scripts/install.ps1"], scope_only=True
        )
        self.assertTrue(py_plan.run_python)
        self.assertEqual(py_plan.python_test_dirs, ("scripts", "tools"))
        self.assertTrue(py_plan.win_install)
        self.assertTrue(py_plan.run_windows)

    def test_studio_tests_e2e_and_ui_swift_scopes(self) -> None:
        for e2e_path in ("studio/tests/e2e/local_lifecycle_test.go", "studio/tests/e2e/fakeclient/main.go"):
            with self.subTest(e2e_path=e2e_path):
                with mock.patch.object(
                    test_changed.subprocess, "run", side_effect=AssertionError("go list must not run")
                ):
                    plan = test_changed.compute_scope_plan(REPO_ROOT, [e2e_path], scope_only=True)
                self.assertFalse(plan.full_ci)
                self.assertEqual(plan.fast_path, "none")
                self.assertTrue(plan.run_studio_e2e)
                self.assertTrue(plan.run_pluvy)
                self.assertTrue(plan.run_governance)
                self.assertFalse(plan.run_core)
                self.assertFalse(plan.run_studio)
                self.assertTrue(plan.to_dict()["run_studio_e2e"])
                self.assertIn("run_studio_e2e=true\n", test_changed.format_github_output(plan))
                cmds, notes = test_changed.collect_plan(REPO_ROOT, [e2e_path], full=False)
                self.assertEqual(notes, [])
                e2e_cmds = [(cmd, cwd) for label, cmd, cwd in cmds if label == "go-studio-e2e"]
                self.assertEqual(
                    e2e_cmds,
                    [(["go", "test", "-count=1", "-timeout", "10m", "./tests/e2e"], REPO_ROOT / "studio")],
                )

        readme_plan = test_changed.compute_scope_plan(
            REPO_ROOT, ["studio/tests/e2e/README.md"], scope_only=True
        )
        self.assertFalse(readme_plan.run_studio_e2e)

        core_cmds, _ = test_changed.collect_plan(REPO_ROOT, ["studio/internal/core/service.go"], full=False)
        compile_cmds = [(cmd, cwd) for label, cmd, cwd in core_cmds if label == "go-studio-e2e-compile"]
        self.assertEqual(
            compile_cmds,
            [(["go", "test", "-c", "-o", os.devnull, "./tests/e2e"], REPO_ROOT / "studio")],
        )

        for swift_path in ("studio/tests/ui/StudioUITestCase.swift", "studio/tests/ui/ReleaseUITests.swift"):
            with self.subTest(swift_path=swift_path):
                swift_plan = test_changed.compute_scope_plan(REPO_ROOT, [swift_path], scope_only=True)
                self.assertTrue(swift_plan.run_python)
                self.assertTrue(swift_plan.run_governance)
                self.assertEqual(swift_plan.python_test_dirs, ("studio/tests/ui",))
                self.assertFalse(swift_plan.run_studio_e2e)
                swift_cmds, swift_notes = test_changed.collect_plan(REPO_ROOT, [swift_path], full=False)
                self.assertEqual(swift_notes, [])
                self.assertTrue(any(label == "py:studio/tests/ui" for label, _, _ in swift_cmds))

    def test_embedded_assets_unclassified_files_tools_governance_and_widgets_race(self) -> None:
        for rel in ("models/catalog.json", "benchmarks/bundles/zh-core.json", "internal/embedded/data/methods.json", "internal/embedded/data/community/README.md", "schemas/studio_report.schema.json"):
            with self.subTest(embedded_trigger=rel):
                plan = test_changed.compute_scope_plan(REPO_ROOT, [rel], scope_only=True)
                self.assertTrue(plan.run_core)
                self.assertIn("./internal/embedded", plan.core_pkgs)

        for rel in ("assets/logo-icon.svg", ".gitattributes"):
            with self.subTest(unclassified=rel):
                plan = test_changed.compute_scope_plan(REPO_ROOT, [rel], scope_only=True)
                self.assertEqual(plan.fast_path, "none")
                self.assertTrue(plan.run_core)
                self.assertTrue(plan.run_governance)
                self.assertIn("./internal/governance", plan.core_pkgs)

        for rel, want_dirs in (
            ("studio/scripts/package.py", ("studio/scripts", "tools")),
            ("scripts/install.sh", ("scripts", "tools")),
            ("scripts/install.ps1", ("scripts", "tools")),
            ("studio/tests/ui/run_release.py", ("studio/tests/ui", "tools")),
            ("internal/governance/no_comments_test.go", ("tools",)),
            (".github/workflows/release.yml", ("tools",)),
        ):
            with self.subTest(tools_gov=rel):
                plan = test_changed.compute_scope_plan(REPO_ROOT, [rel], scope_only=True)
                self.assertTrue(plan.run_python)
                self.assertEqual(plan.python_test_dirs, want_dirs)

        self.assertIn("./internal/pages/widgets", test_changed.FULL_RACE_STUDIO_PKGS)
        full_plan = test_changed.compute_scope_plan(REPO_ROOT, ["go.mod"], scope_only=True)
        self.assertIn("./internal/pages/widgets", full_plan.race_studio_pkgs)


class TestCLIOutputs(unittest.TestCase):
    def test_cli_scope_only_emit_json_and_github_output(self) -> None:
        with tempfile.TemporaryDirectory() as tmpdir:
            tmp = Path(tmpdir)
            json_path = tmp / "scope.json"
            gh_path = tmp / "github_output.txt"
            with mock.patch.object(
                test_changed,
                "detect_changed_files",
                return_value=["internal/engine/driver_splash.go"],
            ):
                rc = test_changed.main([
                    "--base",
                    "HEAD~1",
                    "--scope-only",
                    "--emit-json",
                    str(json_path),
                    "--github-output",
                    str(gh_path),
                ])
            self.assertEqual(rc, 0)
            payload = json.loads(json_path.read_text(encoding="utf-8"))
            self.assertFalse(payload["full_ci"])
            self.assertEqual(payload["fast_path"], "none")
            self.assertEqual(payload["engine_tracks"], ["splash"])
            self.assertIn("./internal/engine", payload["core_pkgs"])

            gh_lines = dict(
                line.split("=", 1)
                for line in gh_path.read_text(encoding="utf-8").splitlines()
                if "=" in line
            )
            self.assertEqual(gh_lines["full_ci"], "false")
            self.assertEqual(gh_lines["fast_path"], "none")
            self.assertEqual(gh_lines["engine_tracks"], "splash")
            self.assertIn("./internal/engine", gh_lines["core_pkgs"].split())

    def test_cli_emit_json_stdout_and_unresolved_base_fail_closed(self) -> None:
        stdout_buf = io.StringIO()
        stderr_buf = io.StringIO()
        with (
            mock.patch.object(
                test_changed, "detect_changed_files", side_effect=RuntimeError("unknown rev")
            ),
            mock.patch.object(sys, "stdout", stdout_buf),
            mock.patch.object(sys, "stderr", stderr_buf),
        ):
            rc = test_changed.main(["--base", "deadbeef", "--scope-only", "--emit-json", "-"])
        self.assertEqual(rc, 0)
        payload = json.loads(stdout_buf.getvalue())
        self.assertTrue(payload["full_ci"])
        self.assertEqual(payload["core_pkgs"], ["./internal/...", "./cmd/..."])
        self.assertEqual(payload["studio_pkgs"], [".", "./internal/..."])
        self.assertIn("defaulting to full CI scope", stderr_buf.getvalue())


if __name__ == "__main__":
    unittest.main()
