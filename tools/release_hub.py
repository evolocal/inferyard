"""Resolve the tested Hub from a clean product tree with only the trusted E2E harness replaced."""

from __future__ import annotations

import os
import subprocess
from pathlib import Path

from release_files import ReleaseError
from release_source import ReleaseSource, full_sha

HARNESS = "studio/tests/e2e"
PACKAGE = "studio/internal/remote"


def _run(cwd: Path, env: dict[str, str], *args: str) -> str:
    result = subprocess.run(args, cwd=cwd, env=env, capture_output=True, text=True, check=False)
    if result.returncode:
        raise ReleaseError(f"Hub source check failed during {args[0]} {args[1]}")
    return result.stdout.strip()


def hub_environment() -> dict[str, str]:
    env = {k: v for k, v in os.environ.items() if not k.startswith(("GIT_", "GITHUB_", "ACTIONS_", "AWS_", "INFERYARD_TS_", "INFERYARD_TSNET_", "RELEASE_PAIRING_"))}
    env.pop("GH_TOKEN", None)
    env.update(GOENV="off", GOWORK="off", GOFLAGS="", GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull)
    return env


def prepare_hub(control: Path, destination: Path, source: ReleaseSource, env: dict[str, str]) -> str:
    harness = full_sha(_run(control, env, "git", "rev-parse", "HEAD"))
    if harness != os.environ.get("GITHUB_SHA", harness):
        raise ReleaseError("Hub harness does not match the trusted control revision")
    commit = full_sha(source.source_commit)
    _run(control, env, "git", "clone", "--quiet", "--shared", "--no-checkout", "--", str(control), str(destination))
    _run(destination, env, "git", "switch", "--quiet", "--detach", commit)
    _run(destination, env, "git", "restore", "--source", harness, "--staged", "--worktree", "--", HARNESS)
    return harness


def inspect_hub(root: Path, source: ReleaseSource, harness: str, env: dict[str, str]) -> tuple[str, str]:
    resolved = _run(root / "studio", env, "go", "list", "-deps", "-test", "-mod=readonly", "-f",
                    '{{if eq .ImportPath "inferyard/studio/internal/remote"}}{{.Dir}}{{end}}', "./tests/e2e/")
    directory = Path(resolved)
    if not directory.is_absolute() or directory.resolve() != root.resolve() / PACKAGE:
        raise ReleaseError("Go resolved the Hub outside the pinned product")
    commit, tree = _run(directory, env, "git", "rev-parse", "HEAD", "HEAD^{tree}").splitlines()
    if (commit, tree) != (source.source_commit, source.source_tree):
        raise ReleaseError("Hub revision or tree differs from the selected product")
    _run(root, env, "git", "diff", "--quiet", "--no-ext-diff", commit, "--", ".", f":(exclude){HARNESS}")
    _run(root, env, "git", "diff", "--quiet", "--no-ext-diff", harness, "--", HARNESS)
    if _run(root, env, "git", "ls-files", "--others"):
        raise ReleaseError("Untracked files in Hub source")
    return commit, tree
