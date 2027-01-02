"""Regression tests verifying GitHub Actions sparse-checkout dependency closure."""

from __future__ import annotations

import ast
import re
import subprocess
import sys
import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[1]
_JOB_HEADER_RE = re.compile(r"^  ([A-Za-z0-9_-]+):\s*$")
_SPARSE_HEADER_RE = re.compile(r"^(\s*)sparse-checkout:\s*\|\s*$")
_SCRIPT_REF_RE = re.compile(r"\b((?:tools|studio/scripts|scripts)/[A-Za-z0-9_./-]+\.py)\b")


def _parse_sparse_checkouts(workflow_path: Path) -> list[tuple[str, list[str], str]]:
    lines = workflow_path.read_text(encoding="utf-8").splitlines()
    job_spans: list[tuple[str, int, int]] = []
    in_jobs = False
    for idx, line in enumerate(lines):
        if line == "jobs:":
            in_jobs = True
            continue
        if in_jobs and line and not line[0].isspace():
            in_jobs = False
            continue
        if in_jobs:
            job_match = _JOB_HEADER_RE.match(line)
            if job_match is not None:
                job_spans.append((job_match.group(1), idx, len(lines)))
    for pos in range(len(job_spans) - 1):
        name, start, _ = job_spans[pos]
        job_spans[pos] = (name, start, job_spans[pos + 1][1])

    blocks: list[tuple[str, list[str], str]] = []
    for job_name, start, end in job_spans:
        i = start
        while i < end:
            sparse_match = _SPARSE_HEADER_RE.match(lines[i])
            if sparse_match is None:
                i += 1
                continue
            base_indent = len(sparse_match.group(1))
            entries: list[str] = []
            i += 1
            while i < end:
                entry_line = lines[i]
                if not entry_line.strip():
                    i += 1
                    continue
                indent = len(entry_line) - len(entry_line.lstrip(" "))
                if indent <= base_indent:
                    break
                entries.append(entry_line.strip())
                i += 1
            blocks.append((job_name, entries, "\n".join(lines[start:end])))
    return blocks


def _is_covered(rel_path: str, covered: set[str]) -> bool:
    return rel_path in covered or any(rel_path.startswith(entry.rstrip("/") + "/") for entry in covered)


def _local_tools_imports(
    py_path: Path, tools_modules: dict[str, str], tools_packages: dict[str, str]
) -> set[str]:
    tree = ast.parse(py_path.read_text(encoding="utf-8"))
    deps: set[str] = set()
    for node in ast.walk(tree):
        top_names: list[str] = []
        if isinstance(node, ast.Import):
            top_names = [alias.name.split(".")[0] for alias in node.names]
        elif isinstance(node, ast.ImportFrom) and node.level == 0 and node.module:
            top_names = [node.module.split(".")[0]]
        for top in top_names:
            if top in tools_modules:
                deps.add(tools_modules[top])
            elif top in tools_packages:
                deps.add(tools_packages[top])
    return deps


class WorkflowSparseCheckoutTests(unittest.TestCase):
    def test_all_workflow_sparse_checkouts_cover_scripts_and_local_imports(self) -> None:
        tools_dir = REPO_ROOT / "tools"
        tools_modules = {p.stem: p.relative_to(REPO_ROOT).as_posix() for p in tools_dir.glob("*.py")}
        tools_packages = {
            p.name: p.relative_to(REPO_ROOT).as_posix()
            for p in tools_dir.iterdir()
            if p.is_dir() and not p.name.startswith(".") and p.name != "__pycache__"
        }
        total_blocks = 0
        for wf_path in sorted((REPO_ROOT / ".github/workflows").glob("*.yml")):
            for job_name, entries, job_body in _parse_sparse_checkouts(wf_path):
                total_blocks += 1
                with self.subTest(workflow=wf_path.name, job=job_name):
                    covered = set(entries)
                    for entry in entries:
                        self.assertTrue((REPO_ROOT / entry).exists(), msg=f"missing path {entry}")
                    referenced = sorted(set(_SCRIPT_REF_RE.findall(job_body)))
                    missing_refs = [ref for ref in referenced if not _is_covered(ref, covered)]
                    self.assertEqual(missing_refs, [], msg=f"unlisted script refs: {missing_refs}")

                    visited: set[str] = set()
                    queue = list(entries)
                    missing_imports: dict[str, list[str]] = {}
                    while queue:
                        item = queue.pop(0)
                        target = REPO_ROOT / item
                        py_files = sorted(target.rglob("*.py")) if target.is_dir() else (
                            [target] if target.suffix == ".py" and target.exists() else []
                        )
                        for py_file in py_files:
                            rel = py_file.relative_to(REPO_ROOT).as_posix()
                            if rel in visited:
                                continue
                            visited.add(rel)
                            for dep in sorted(_local_tools_imports(py_file, tools_modules, tools_packages)):
                                if not _is_covered(dep, covered):
                                    missing_imports.setdefault(rel, []).append(dep)
                                if dep not in visited:
                                    queue.append(dep)
                    self.assertEqual(
                        missing_imports,
                        {},
                        msg=f"missing transitive local imports: {missing_imports}",
                    )
        self.assertGreaterEqual(total_blocks, 2)

    def test_release_workflow_entrypoints_execute_help(self) -> None:
        for script in (
            "tools/release_ci.py",
            "tools/release_manifest.py",
            "tools/release_notes.py",
            "tools/publish_r2_release.py",
            "tools/release_post_verify.py",
            "tools/release_promote.py",
            "tools/release_readiness_audit.py",
            "tools/release_acceptance_platform.py",
        ):
            with self.subTest(script=script):
                proc = subprocess.run(
                    [sys.executable, script, "--help"],
                    cwd=REPO_ROOT, capture_output=True, text=True, check=False,
                )
                self.assertEqual(proc.returncode, 0, msg=f"{script}: {proc.stderr}")


if __name__ == "__main__":
    unittest.main()
