from __future__ import annotations

import pathlib
import re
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
        self.assertTrue(model_data_plan.run_studio)
        self.assertTrue(model_data_plan.run_contracts)
        self.assertTrue(model_data_plan.run_governance)
        self.assertFalse(model_data_plan.run_windows)
        self.assertEqual(model_data_plan.studio_pkgs, ("./internal/core", "./internal/pages"))
        self.assertEqual(
            model_data_plan.core_pkgs,
            ("./internal/catalog", "./internal/community", "./internal/embedded", "./internal/governance", "./internal/platforms", "./internal/scoring"),
        )

        catalog_only = test_changed.compute_scope_plan(REPO_ROOT, ["models/catalog.json"], scope_only=True)
        self.assertEqual(catalog_only.fast_path, "none")
        self.assertTrue(catalog_only.run_studio)
        self.assertIn("./internal/pages", catalog_only.studio_pkgs)
        self.assertIn("./internal/catalog", catalog_only.core_pkgs)
        self.assertFalse(catalog_only.run_windows)

        bench_only = test_changed.compute_scope_plan(REPO_ROOT, ["benchmarks/bundles/zh-core.json"], scope_only=True)
        self.assertEqual(bench_only.fast_path, "none")
        self.assertTrue(bench_only.run_core)
        self.assertTrue(bench_only.run_contracts)
        self.assertTrue(bench_only.run_governance)
        self.assertFalse(bench_only.run_studio)
        self.assertFalse(bench_only.run_windows)
        for pkg in (
            "./internal/agentbench",
            "./internal/bundles",
            "./internal/contracts/canonicaljson",
            "./internal/embedded",
            "./internal/governance",
            "./internal/osenv",
            "./internal/reporting",
            "./internal/runtime",
            "./internal/scoring",
        ):
            self.assertIn(pkg, bench_only.core_pkgs)

    def test_all_windows_go_packages_covered_by_pr_and_merge_queue_ci(self) -> None:
        studio_check = (REPO_ROOT / ".github/workflows/studio-check.yml").read_text(encoding="utf-8")
        errs = _validate_windows_ci_coverage(REPO_ROOT, test_changed.WIN_CORE_PREFIXES, studio_check)
        self.assertEqual(errs, [], msg="\n".join(errs))

        missing_dimahome = tuple(p for p in test_changed.WIN_CORE_PREFIXES if p != "./internal/dimahome")
        bad_errs = _validate_windows_ci_coverage(REPO_ROOT, missing_dimahome, studio_check)
        self.assertTrue(any("./internal/dimahome" in e for e in bad_errs), msg=bad_errs)

        for rel_file, expected_pkg in (
            ("internal/dimahome/dimahome.go", "./internal/dimahome"),
            ("cmd/inferyard/agent_bench_test.go", "./cmd/inferyard"),
        ):
            plan = test_changed.compute_scope_plan(REPO_ROOT, [rel_file], scope_only=True)
            self.assertTrue(plan.run_windows, msg=f"{rel_file} must trigger windows-pr-gate")
            self.assertIn(expected_pkg, plan.win_core_pkgs, msg=f"{rel_file} must select {expected_pkg}")


def _discover_windows_go_packages(repo_root: pathlib.Path) -> list[str]:
    pkgs: set[str] = set()
    for root_name in ("internal", "cmd"):
        base = repo_root / root_name
        if not base.is_dir():
            continue
        for win_file in base.rglob("*_windows.go"):
            rel_dir = win_file.parent.relative_to(repo_root).as_posix()
            pkgs.add(f"./{rel_dir}")
    return sorted(pkgs)


def _extract_job_block(workflow_text: str, job_name: str) -> str:
    marker = f"\n  {job_name}:\n"
    start = workflow_text.index(marker) + 1
    rest = workflow_text[start + len(marker) - 1 :]
    nxt = re.search(r"\n  [a-zA-Z0-9_-]+:\n", rest)
    return rest if nxt is None else workflow_text[start : start + len(marker) - 1 + nxt.start()]


def _extract_pkg_tokens(text: str) -> tuple[str, ...]:
    return tuple(sorted(set(re.findall(r"\./(?:internal|cmd)/[A-Za-z0-9_./-]+", text))))


def _pkg_covered_by_tokens(pkg: str, tokens: tuple[str, ...]) -> bool:
    for tok in tokens:
        if tok == pkg:
            return True
        if tok.endswith("/..."):
            prefix = tok[:-4]
            if pkg == prefix or pkg.startswith(f"{prefix}/"):
                return True
    return False


def _validate_windows_ci_coverage(
    repo_root: pathlib.Path,
    win_core_prefixes: tuple[str, ...],
    studio_check_text: str,
) -> list[str]:
    required_pkgs = _discover_windows_go_packages(repo_root)
    win_pr_block = _extract_job_block(studio_check_text, "windows-pr-core")
    mq_core_block = _extract_job_block(studio_check_text, "mq-windows-core")
    mq_runtime_block = _extract_job_block(studio_check_text, "mq-windows-runtime")

    pr_tokens = _extract_pkg_tokens(win_pr_block)
    mq_tokens = _extract_pkg_tokens(mq_core_block + "\n" + mq_runtime_block)

    errors: list[str] = []
    for pkg in required_pkgs:
        if not any(pkg == p or pkg.startswith(f"{p}/") for p in win_core_prefixes):
            errors.append(f"tools/test_changed.py WIN_CORE_PREFIXES missing Windows package: {pkg}")
        if not _pkg_covered_by_tokens(pkg, pr_tokens):
            errors.append(f"studio-check.yml windows-pr-core (FULL_CI) missing Windows package: {pkg}")
        if not _pkg_covered_by_tokens(pkg, mq_tokens):
            errors.append(f"studio-check.yml mq-windows-core/runtime missing Windows package: {pkg}")
    return errors


if __name__ == "__main__":
    unittest.main()
