from __future__ import annotations

import pathlib
import sys
import unittest

TOOLS_DIR = pathlib.Path(__file__).resolve().parent
REPO_ROOT = TOOLS_DIR.parent
if str(TOOLS_DIR) not in sys.path:
    sys.path.insert(0, str(TOOLS_DIR))

import test_changed


class TestScopePlanEmbeddedAndGovernanceEdges(unittest.TestCase):
    def test_embedded_assets_unclassified_files_tools_governance_and_widgets_race(self) -> None:
        for rel in (
            "models/catalog.json",
            "benchmarks/bundles/zh-core.json",
            "internal/embedded/data/methods.json",
            "internal/embedded/data/community/README.md",
            "schemas/studio_report.schema.json",
        ):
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
            (".github/workflows/release.yml", ("tools",)),
        ):
            with self.subTest(tools_gov=rel):
                plan = test_changed.compute_scope_plan(REPO_ROOT, [rel], scope_only=True)
                self.assertTrue(plan.run_python)
                self.assertEqual(plan.python_test_dirs, want_dirs)

        gov_go = test_changed.compute_scope_plan(
            REPO_ROOT, ["internal/governance/no_comments_test.go"], scope_only=True
        )
        self.assertTrue(gov_go.run_governance)
        self.assertFalse(gov_go.run_python)
        self.assertIn("./internal/governance", gov_go.core_pkgs)

        self.assertIn("./internal/pages/widgets", test_changed.FULL_RACE_STUDIO_PKGS)
        full_plan = test_changed.compute_scope_plan(REPO_ROOT, ["go.mod"], scope_only=True)
        self.assertIn("./internal/pages/widgets", full_plan.race_studio_pkgs)

        model_data_plan = test_changed.compute_scope_plan(
            REPO_ROOT,
            ["internal/embedded/models/assets.zip", "models/evidence/model-qwen4-35b-a3b-ud-q3kxl.json"],
            scope_only=True,
        )
        self.assertEqual(model_data_plan.fast_path, "none")
        self.assertTrue(model_data_plan.run_core)
        self.assertTrue(model_data_plan.run_contracts)
        self.assertTrue(model_data_plan.run_governance)
        self.assertFalse(model_data_plan.run_windows)
        self.assertFalse(model_data_plan.run_studio)
        self.assertEqual(
            model_data_plan.core_pkgs,
            ("./internal/catalog", "./internal/embedded", "./internal/governance", "./internal/scoring"),
        )


if __name__ == "__main__":
    unittest.main()
