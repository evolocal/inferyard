"""Zero-write Go review probe runner for InferYard.

Runs targeted `go test -mod=readonly` with optional out-of-repo `-overlay`
probe files while reusing the host GOCACHE/GOMODCACHE, isolating TMPDIR
outside the repository, and enforcing zero working-tree mutation.
"""

from __future__ import annotations

import argparse
import json
import os
import shutil
import subprocess
import sys
import tempfile
from dataclasses import dataclass
from pathlib import Path

EXIT_USAGE = 2
EXIT_REPO_DIRTY = 3
OVERLAY_FILENAME = ".review_overlay.json"
TMP_SUBDIR = ".tmp"


@dataclass(frozen=True)
class RepoSnapshot:
    head: str
    status: str
    ignored_entries: tuple[tuple[str, int, int], ...] = ()


@dataclass(frozen=True)
class ProbePlan:
    repo: Path
    probes_dir: Path
    auto_probes_dir: bool
    keep_dir: bool
    overlay_path: Path | None
    mounts: dict[str, str]
    go_args: list[str]
    race: bool


def is_within(path: Path, parent: Path) -> bool:
    resolved_path = path.resolve()
    resolved_parent = parent.resolve()
    return resolved_path == resolved_parent or resolved_parent in resolved_path.parents


def _snapshot_ignored_entries(repo: Path, status_text: str) -> tuple[tuple[str, int, int], ...]:
    entries: list[tuple[str, int, int]] = []
    for line in status_text.splitlines():
        if not line.startswith("!! "):
            continue
        raw_rel = line[3:].strip()
        if raw_rel.startswith('"') and raw_rel.endswith('"'):
            raw_rel = raw_rel[1:-1]
        target = repo / raw_rel.rstrip("/")
        if target.is_symlink() or target.is_file():
            st = target.lstat()
            entries.append((raw_rel, st.st_size, st.st_mtime_ns))
        elif target.is_dir():
            for root_str, dirnames, filenames in os.walk(target):
                dirnames.sort()
                filenames.sort()
                root_path = Path(root_str)
                for fname in filenames:
                    fpath = root_path / fname
                    st = fpath.lstat()
                    rel = fpath.relative_to(repo).as_posix()
                    entries.append((rel, st.st_size, st.st_mtime_ns))
    entries.sort()
    return tuple(entries)


def snapshot_repo(repo: Path) -> RepoSnapshot:
    head_proc = subprocess.run(
        ["git", "-C", str(repo), "rev-parse", "HEAD"],
        capture_output=True,
        text=True,
        check=False,
    )
    if head_proc.returncode != 0:
        raise ValueError(f"not a valid git repository: {repo} ({head_proc.stderr.strip()})")
    status_proc = subprocess.run(
        [
            "git",
            "-C",
            str(repo),
            "status",
            "--porcelain=v1",
            "--untracked-files=all",
            "--ignored=matching",
        ],
        capture_output=True,
        text=True,
        check=False,
    )
    if status_proc.returncode != 0:
        raise ValueError(f"git status failed for {repo}: {status_proc.stderr.strip()}")
    status_text = status_proc.stdout
    return RepoSnapshot(
        head=head_proc.stdout.strip(),
        status=status_text,
        ignored_entries=_snapshot_ignored_entries(repo, status_text),
    )


def parse_mount_spec(spec: str) -> tuple[str, Path]:
    if "=" not in spec:
        raise ValueError(f"invalid --mount {spec!r}: expected <repo_rel>=<external_file>")
    rel_raw, ext_raw = spec.split("=", 1)
    rel = rel_raw.strip()
    ext = ext_raw.strip()
    if not rel or not ext:
        raise ValueError(f"invalid --mount {spec!r}: both sides must be non-empty")
    return rel, Path(ext)


def validate_mount_pair(
    repo: Path,
    rel_path: str,
    ext_file: Path,
    allow_replace: bool,
) -> tuple[str, str]:
    rel = Path(rel_path)
    if rel.is_absolute() or ".." in rel.parts:
        raise ValueError(f"mount target must stay inside repo without '..': {rel_path}")
    target = (repo / rel).resolve()
    if not is_within(target, repo) or target == repo.resolve():
        raise ValueError(f"mount target escapes repo: {rel_path}")
    if not allow_replace and target.exists():
        raise ValueError(
            f"mount target already exists in repo ({rel_path}); pass --allow-replace to override"
        )
    ext_resolved = ext_file.resolve()
    if not ext_resolved.is_file():
        raise ValueError(f"probe source file does not exist: {ext_file}")
    if is_within(ext_resolved, repo):
        raise ValueError(f"probe source file must live outside the repo: {ext_file}")
    return str(target), str(ext_resolved)


def collect_mounts(
    repo: Path,
    probes_dir: Path,
    explicit_mounts: list[str],
    allow_replace: bool,
) -> dict[str, str]:
    mounts: dict[str, str] = {}
    if explicit_mounts:
        for spec in explicit_mounts:
            rel_path, ext_file = parse_mount_spec(spec)
            target, source = validate_mount_pair(repo, rel_path, ext_file, allow_replace)
            if target in mounts:
                raise ValueError(f"duplicate mount target: {rel_path}")
            mounts[target] = source
        return mounts

    if not probes_dir.is_dir():
        return mounts

    for candidate in sorted(probes_dir.rglob("*_test.go")):
        if not candidate.is_file():
            continue
        rel_parts = candidate.relative_to(probes_dir).parts
        if any(part.startswith(".") for part in rel_parts):
            continue
        rel_path = Path(*rel_parts).as_posix()
        target, source = validate_mount_pair(repo, rel_path, candidate, allow_replace)
        mounts[target] = source
    return mounts


def write_overlay(probes_dir: Path, mounts: dict[str, str]) -> Path | None:
    if not mounts:
        return None
    overlay_path = probes_dir / OVERLAY_FILENAME
    payload = {"Replace": mounts}
    overlay_path.write_text(json.dumps(payload, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    return overlay_path


def build_go_test_cmd(
    overlay_path: Path | None,
    race: bool,
    go_args: list[str],
) -> list[str]:
    cmd = ["go", "test", "-mod=readonly"]
    if overlay_path is not None:
        cmd.extend(["-overlay", str(overlay_path)])
    if race:
        cmd.append("-race")
    cmd.extend(go_args)
    return cmd


def build_go_test_env(
    base_env: dict[str, str],
    tmp_dir: Path,
    race: bool,
) -> dict[str, str]:
    env = dict(base_env)
    env["TMPDIR"] = str(tmp_dir)
    if race:
        env["CGO_ENABLED"] = "1"
    return env


def parse_args(argv: list[str]) -> argparse.Namespace:
    parser = argparse.ArgumentParser(
        description=(
            "Run targeted Go review probes with host GOCACHE reuse, out-of-repo TMPDIR, "
            "optional -overlay mounts, and zero-write git status guardrails."
        )
    )
    parser.add_argument("--repo", default=".", help="Target repository root (default: cwd).")
    parser.add_argument(
        "--probes-dir",
        default="",
        help=(
            "Out-of-repo directory holding probe *_test.go files and temporary artifacts. "
            "Preserved on exit when explicitly provided."
        ),
    )
    parser.add_argument(
        "--mount",
        action="append",
        default=[],
        help="Explicit overlay mount <repo_rel>=<external_file> (repeatable).",
    )
    parser.add_argument(
        "--allow-replace",
        action="store_true",
        help="Allow --mount or --probes-dir to overlay an existing repository file.",
    )
    parser.add_argument("--race", action="store_true", help="Run go test with -race (CGO_ENABLED=1).")
    parser.add_argument(
        "--keep",
        action="store_true",
        help="Keep auto-created temporary probe directory after exit.",
    )
    parser.add_argument(
        "go_args",
        nargs=argparse.REMAINDER,
        help="Arguments forwarded to `go test` (pass `--` before flags such as `-run`).",
    )
    return parser.parse_args(argv)


def prepare_plan(args: argparse.Namespace) -> ProbePlan:
    repo = Path(args.repo).resolve()
    go_args = list(args.go_args)
    if go_args and go_args[0] == "--":
        go_args = go_args[1:]
    if not go_args:
        raise ValueError("pass at least one go test target after '--' (e.g. ./internal/runtime -run TestX)")

    before = snapshot_repo(repo)
    auto_probes_dir = not bool(args.probes_dir)
    if auto_probes_dir:
        prefix = f"inferyard-review-probe-{before.head[:8]}-"
        probes_dir = Path(tempfile.mkdtemp(prefix=prefix)).resolve()
    else:
        probes_dir = Path(args.probes_dir).expanduser().resolve()
        if is_within(probes_dir, repo):
            raise ValueError(f"--probes-dir must live outside the repository: {probes_dir}")
        probes_dir.mkdir(parents=True, exist_ok=True)

    mounts = collect_mounts(repo, probes_dir, list(args.mount), bool(args.allow_replace))
    overlay_path = write_overlay(probes_dir, mounts)
    return ProbePlan(
        repo=repo,
        probes_dir=probes_dir,
        auto_probes_dir=auto_probes_dir,
        keep_dir=bool(args.keep) or not auto_probes_dir,
        overlay_path=overlay_path,
        mounts=mounts,
        go_args=go_args,
        race=bool(args.race),
    )


def execute_probe(plan: ProbePlan) -> int:
    before = snapshot_repo(plan.repo)
    work_tmp = plan.probes_dir / TMP_SUBDIR
    work_tmp.mkdir(parents=True, exist_ok=True)
    cmd = build_go_test_cmd(plan.overlay_path, plan.race, plan.go_args)
    env = build_go_test_env(dict(os.environ), work_tmp, plan.race)

    try:
        proc = subprocess.run(cmd, cwd=str(plan.repo), env=env, check=False)
        exit_code = int(proc.returncode)
    finally:
        if plan.auto_probes_dir and not plan.keep_dir:
            shutil.rmtree(plan.probes_dir, ignore_errors=True)
        elif work_tmp.exists():
            shutil.rmtree(work_tmp, ignore_errors=True)

    after = snapshot_repo(plan.repo)
    if after != before:
        before_ignored = set(before.ignored_entries)
        after_ignored = set(after.ignored_entries)
        added_ignored = sorted(p for p, _, _ in (after_ignored - before_ignored))
        removed_ignored = sorted(p for p, _, _ in (before_ignored - after_ignored))
        ignored_note = ""
        if added_ignored or removed_ignored:
            ignored_note = (
                f"  ignored added/modified: {', '.join(added_ignored) or '(none)'}\n"
                f"  ignored removed/old   : {', '.join(removed_ignored) or '(none)'}\n"
            )
        sys.stderr.write(
            "[review_probe] ERROR: repository working tree or HEAD changed during probe run!\n"
            f"  HEAD before: {before.head}\n"
            f"  HEAD after : {after.head}\n"
            f"  status before:\n{before.status or '  (clean)\n'}"
            f"  status after:\n{after.status or '  (clean)\n'}"
            f"{ignored_note}"
        )
        return EXIT_REPO_DIRTY

    if exit_code != 0 and plan.keep_dir and plan.mounts:
        sys.stderr.write(
            f"[review_probe] probe failed (exit {exit_code}); probes preserved at: {plan.probes_dir}\n"
        )
    return exit_code


def main(argv: list[str] | None = None) -> int:
    try:
        args = parse_args(sys.argv[1:] if argv is None else argv)
        plan = prepare_plan(args)
    except ValueError as exc:
        sys.stderr.write(f"[review_probe] {exc}\n")
        return EXIT_USAGE
    return execute_probe(plan)


if __name__ == "__main__":
    raise SystemExit(main())
