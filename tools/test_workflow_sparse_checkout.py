"""Regression tests verifying GitHub Actions sparse-checkout dependency closure."""

from __future__ import annotations

import ast
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[1]
_JOB_HEADER_RE = re.compile(r"^  ([A-Za-z0-9_-]+):\s*$")
_SPARSE_HEADER_RE = re.compile(r"^(\s*)sparse-checkout:\s*\|\s*$")
_SCRIPT_REF_RE = re.compile(r"\b((?:tools|scripts)/[A-Za-z0-9_./-]+\.py)\b")
_GO_TARGETS = ("darwin-arm64", "darwin-amd64", "linux-amd64", "linux-arm64", "windows-amd64.exe")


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


def _copy_sparse_entries(root: Path, entries: list[str], dest: Path) -> None:
    for entry in entries:
        src = root / entry
        dst = dest / entry
        dst.parent.mkdir(parents=True, exist_ok=True)
        if src.is_dir():
            shutil.copytree(src, dst, dirs_exist_ok=True)
        else:
            shutil.copy2(src, dst)


def _seed_release_assets(assets: Path, version: str) -> None:
    assets.mkdir(parents=True, exist_ok=True)
    payloads = {
        f"inferyard-studio-v{version}-darwin-arm64.dmg": b"studio-darwin",
        f"inferyard-studio-v{version}-linux-amd64.tar.gz": b"studio-linux",
        f"inferyard-studio-v{version}-windows-amd64.exe": b"studio-windows",
        **{
            f"{kind}-v{version}-{target}": f"{kind}-{target}".encode()
            for kind in ("inferyardd", "inferyard")
            for target in _GO_TARGETS
        },
    }
    for name, data in payloads.items():
        (assets / name).write_bytes(data)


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
        self.assertGreaterEqual(total_blocks, 7)

    def test_release_workflow_sparse_checkouts_execute_in_isolation(self) -> None:
        repo_version = (REPO_ROOT / "studio/VERSION").read_text(encoding="utf-8").strip()
        by_job = {
            job_name: entries
            for job_name, entries, _ in _parse_sparse_checkouts(REPO_ROOT / ".github/workflows/release.yml")
        }
        self.assertTrue(
            {
                "metadata",
                "r2-preflight-estimate",
                "candidate-bundle",
                "candidate-r2-preflight",
                "github-release",
                "post-release-verify",
                "cache-safety-window",
                "post-release-cleanup",
            }
            <= set(by_job)
        )

        with self.subTest(job="metadata"), tempfile.TemporaryDirectory() as td:
            work = Path(td)
            _copy_sparse_entries(REPO_ROOT, by_job["metadata"], work)
            gh_out = work / "meta.out"
            env = {
                **os.environ,
                "EVENT_NAME": "workflow_dispatch",
                "REF": "refs/heads/main",
                "REF_TYPE": "branch",
                "REF_NAME": "main",
                "CANDIDATE_ONLY": "true",
                "GITHUB_OUTPUT": str(gh_out),
            }
            proc = subprocess.run(
                [sys.executable, "tools/release_ci.py", "validate-version"],
                cwd=work, env=env, capture_output=True, text=True, check=False,
            )
            self.assertEqual(proc.returncode, 0, msg=proc.stderr)
            parsed = dict(line.split("=", 1) for line in gh_out.read_text(encoding="utf-8").splitlines() if "=" in line)
            self.assertEqual(
                parsed,
                {"version": repo_version, "tag": f"v{repo_version}", "allow_release": "false", "is_tag_push": "false"},
            )
            runner_out = work / "runner.out"
            runner_env = {
                **os.environ,
                "RUNNER_STATUS_TOKEN": "",
                "MACOS_SELF_HOSTED_RUNNER": "",
                "ALLOW_HOSTED_MACOS_FALLBACK": "true",
                "GITHUB_OUTPUT": str(runner_out),
            }
            proc_runner = subprocess.run(
                [sys.executable, "tools/release_ci.py", "select-darwin-runner"],
                cwd=work, env=runner_env, capture_output=True, text=True, check=False,
            )
            self.assertEqual(proc_runner.returncode, 0, msg=proc_runner.stderr)
            self.assertIn("is_self_hosted=false", runner_out.read_text(encoding="utf-8"))

        with self.subTest(job="candidate-bundle"), tempfile.TemporaryDirectory() as td:
            work = Path(td)
            _copy_sparse_entries(REPO_ROOT, by_job["candidate-bundle"], work)
            _seed_release_assets(work / "release-assets", repo_version)
            for cmd in (
                [sys.executable, "tools/release_ci.py", "generate-sha256sums", "release-assets"],
                [
                    sys.executable, "tools/release_ci.py", "write-candidate-manifest", "release-assets",
                    "--version", repo_version, "--source-commit", "a" * 40, "--ref", "refs/heads/main", "--run-id", "52873662892",
                ],
            ):
                proc = subprocess.run(cmd, cwd=work, capture_output=True, text=True, check=False)
                self.assertEqual(proc.returncode, 0, msg=f"{cmd}: {proc.stderr}")
            manifest = json.loads((work / "release-assets/candidate-manifest.json").read_text(encoding="utf-8"))
            self.assertEqual((manifest["version"], len(manifest["assets"])), (repo_version, 13))

        with self.subTest(job="github-release"), tempfile.TemporaryDirectory() as td:
            work = Path(td)
            _copy_sparse_entries(REPO_ROOT, by_job["github-release"], work)
            _seed_release_assets(work / "release-assets", repo_version)
            for cmd in (
                [sys.executable, "tools/release_ci.py", "generate-sha256sums", "release-assets"],
                [sys.executable, "tools/release_notes.py", "--help"],
                [sys.executable, "tools/release_manifest.py", "--help"],
                [sys.executable, "tools/release_r2_preflight.py", "--help"],
                [sys.executable, "tools/publish_r2_release.py", "--help"],
                [sys.executable, "tools/r2_account_budget.py", "--help"],
                [sys.executable, "tools/ensure_r2_cors.py", "--help"],
            ):
                proc = subprocess.run(cmd, cwd=work, capture_output=True, text=True, check=False)
                self.assertEqual(proc.returncode, 0, msg=f"{cmd}: {proc.stderr}")
            self.assertTrue((work / "release-assets/SHA256SUMS").is_file())

        for job_name, script in (
            ("r2-preflight-estimate", "tools/release_r2_preflight.py"),
            ("candidate-r2-preflight", "tools/release_r2_preflight.py"),
            ("cache-safety-window", "tools/release_r2_guard.py"),
            ("post-release-cleanup", "tools/r2_account_budget.py"),
        ):
            with self.subTest(job=job_name), tempfile.TemporaryDirectory() as td:
                work = Path(td)
                _copy_sparse_entries(REPO_ROOT, by_job[job_name], work)
                proc = subprocess.run([sys.executable, script, "--help"], cwd=work, capture_output=True, text=True, check=False)
                self.assertEqual(proc.returncode, 0, msg=f"{job_name}: {proc.stderr}")

        with self.subTest(job="post-release-verify"), tempfile.TemporaryDirectory() as td:
            work = Path(td)
            _copy_sparse_entries(REPO_ROOT, by_job["post-release-verify"], work)
            for cmd in (
                [sys.executable, "tools/release_r2_smoke.py", "--help"],
                [sys.executable, "tools/release_post_verify.py", "--help"],
            ):
                proc = subprocess.run(cmd, cwd=work, capture_output=True, text=True, check=False)
                self.assertEqual(proc.returncode, 0, msg=f"{cmd}: {proc.stderr}")

        recover_by_job = {
            job_name: entries
            for job_name, entries, _ in _parse_sparse_checkouts(REPO_ROOT / ".github/workflows/recover-release-r2.yml")
        }
        self.assertTrue({"post-release-verify", "verify-gate"} <= set(recover_by_job))
        self.assertIn("verify-gate", by_job)
        with self.subTest(job="recover-post-release-verify"), tempfile.TemporaryDirectory() as td:
            work = Path(td)
            _copy_sparse_entries(REPO_ROOT, recover_by_job["post-release-verify"], work)
            proc = subprocess.run(
                [sys.executable, "tools/release_post_verify.py", "--help"],
                cwd=work, capture_output=True, text=True, check=False,
            )
            self.assertEqual(proc.returncode, 0, msg=proc.stderr)
        for label, entries in (("release-verify-gate", by_job["verify-gate"]), ("recover-verify-gate", recover_by_job["verify-gate"])):
            with self.subTest(job=label), tempfile.TemporaryDirectory() as td:
                work = Path(td)
                _copy_sparse_entries(REPO_ROOT, entries, work)
                proc = subprocess.run(
                    [sys.executable, "tools/release_verify_gate.py", "--help"],
                    cwd=work, capture_output=True, text=True, check=False,
                )
                self.assertEqual(proc.returncode, 0, msg=proc.stderr)


if __name__ == "__main__":
    unittest.main()
