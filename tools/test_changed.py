#!/usr/bin/env python3
"""Run fast L0 targeted checks for files changed in the local checkout or against a Git base."""

from __future__ import annotations

import argparse
from pathlib import Path
import subprocess
import sys

REPO_ROOT = Path(__file__).resolve().parents[1]
RUFF_CMD = [
    "uvx",
    "ruff==0.17.3",
    "check",
    "--target-version",
    "py315",
    "--line-length",
    "100",
    "--select",
    "E9,F403,F63,F7,F811,F82,B006,B012,B023,PLE",
]


def detect_changed_files(repo_root: Path, base: str | None) -> list[str]:
    files: set[str] = set()
    if base:
        proc = subprocess.run(
            ["git", "diff", "--name-only", base, "HEAD"],
            cwd=repo_root,
            capture_output=True,
            text=True,
            check=False,
        )
        if proc.returncode != 0:
            raise RuntimeError(proc.stderr.strip() or f"git diff {base} failed")
        files.update(line.strip() for line in proc.stdout.splitlines() if line.strip())
    else:
        for cmd in (
            ["git", "diff", "--name-only", "HEAD"],
            ["git", "ls-files", "--others", "--exclude-standard"],
        ):
            proc = subprocess.run(cmd, cwd=repo_root, capture_output=True, text=True, check=False)
            if proc.returncode == 0:
                files.update(line.strip() for line in proc.stdout.splitlines() if line.strip())
    return sorted(files)


def collect_plan(
    repo_root: Path, changed: list[str], full: bool
) -> tuple[list[tuple[str, list[str], Path]], list[str]]:
    root_go_pkgs: set[str] = set()
    studio_go_pkgs: set[str] = set()
    py_files: list[str] = []
    py_test_dirs: set[str] = set()
    run_schemas = False
    run_bundles = False
    run_catalog = False
    notes: list[str] = []

    for rel in changed:
        path = repo_root / rel
        if rel in (
            "MAINTENANCE.md",
            "AGENTS.md",
            "DESIGN.md",
            "CONTRIBUTING.md",
            "README.md",
            "README.zh-CN.md",
            "studio/README.md",
            "tools/README.md",
            "benchmarks/README.md",
            "report/glossary.md",
        ) or rel.startswith(("topology/", ".github/workflows/")):
            root_go_pkgs.add("./internal/governance")
            continue
        if rel in ("go.mod", "go.sum", "assets_embed.go"):
            root_go_pkgs.add("./internal/...")
            root_go_pkgs.add("./cmd/...")
            studio_go_pkgs.add("./...")
            continue
        if rel.startswith("schemas/"):
            run_schemas = True
            root_go_pkgs.add("./internal/contracts/schemas")
            root_go_pkgs.add("./internal/embedded")
            continue
        if rel.startswith("benchmarks/"):
            if not rel.endswith(".md"):
                run_bundles = True
                root_go_pkgs.add("./internal/bundles")
            continue
        if rel.startswith("models/"):
            if not rel.endswith(".md"):
                run_catalog = True
                root_go_pkgs.add("./internal/catalog")
            continue
        if rel.endswith(".go") and path.exists():
            pkg_dir = path.parent
            if rel.startswith("studio/"):
                sub = pkg_dir.relative_to(repo_root / "studio").as_posix()
                studio_go_pkgs.add("." if sub == "." else f"./{sub}")
            else:
                sub = pkg_dir.relative_to(repo_root).as_posix()
                root_go_pkgs.add("." if sub == "." else f"./{sub}")
            continue
        if rel.endswith(".py") and path.exists():
            py_files.append(rel)
            if rel.startswith("scripts/"):
                py_test_dirs.add("scripts")
            elif rel.startswith("studio/scripts/"):
                py_test_dirs.add("studio/scripts")
            elif rel.startswith("studio/tests/ui/"):
                py_test_dirs.add("studio/tests/ui")
            elif rel.startswith("tools/"):
                py_test_dirs.add("tools")

    commands: list[tuple[str, list[str], Path]] = []
    short_flag = [] if full else ["-short"]
    if run_schemas:
        commands.append(("schemas", ["go", "run", "./cmd/export-schemas", "--check"], repo_root))
    if run_bundles:
        commands.append(("bundles", ["go", "run", "./cmd/inferyard", "bundles", "verify"], repo_root))
    if run_catalog:
        commands.append(("catalog", ["go", "run", "./cmd/inferyard", "catalog", "verify"], repo_root))
    if root_go_pkgs:
        pkgs = sorted(root_go_pkgs)
        commands.append(("go-core", ["go", "test", *short_flag, *pkgs], repo_root))
    if studio_go_pkgs:
        pkgs = sorted(studio_go_pkgs)
        commands.append(("go-studio", ["go", "test", *short_flag, *pkgs], repo_root / "studio"))
    if py_files:
        commands.append(("ruff", [*RUFF_CMD, *py_files], repo_root))
        for test_dir in sorted(py_test_dirs):
            commands.append(
                (
                    f"py:{test_dir}",
                    [sys.executable, "-m", "unittest", "discover", "-s", test_dir, "-p", "test_*.py"],
                    repo_root,
                )
            )
    if not commands and changed:
        notes.append("No runnable checks matched changed files (docs/config-only change).")
    elif not commands:
        notes.append("No changed files detected.")
    return commands, notes


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base", default=None, help="Compare against a Git base revision (e.g. origin/main)")
    parser.add_argument("--full", action="store_true", help="Omit -short to include L2 integration tests")
    parser.add_argument("--dry-run", action="store_true", help="Print selected commands without running them")
    args = parser.parse_args(argv)

    changed = detect_changed_files(REPO_ROOT, args.base)
    commands, notes = collect_plan(REPO_ROOT, changed, args.full)
    for note in notes:
        print(note)
    for label, cmd, cwd in commands:
        rel_cwd = cwd.relative_to(REPO_ROOT).as_posix() if cwd != REPO_ROOT else "."
        print(f"[{label}] (cwd={rel_cwd}) {' '.join(cmd)}")
        if args.dry_run:
            continue
        proc = subprocess.run(cmd, cwd=cwd, check=False)
        if proc.returncode != 0:
            return proc.returncode
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
