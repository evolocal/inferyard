"""Zero-write Go review probe runner for InferYard."""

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

EXIT_USAGE, EXIT_REPO_DIRTY = 2, 3
OVERLAY_FILENAME = ".review_overlay.json"


@dataclass(frozen=True)
class RepoSnapshot:
    head: str
    status: str
    ignored_entries: tuple[tuple[str, int, int], ...] = ()


def is_within(path: Path, parent: Path) -> bool:
    rp, rpar = path.resolve(), parent.resolve()
    return rp == rpar or rpar in rp.parents


def _snapshot_ignored_entries(repo: Path, status_text: str) -> tuple[tuple[str, int, int], ...]:
    entries: list[tuple[str, int, int]] = []
    for line in status_text.splitlines():
        if not line.startswith("!! "):
            continue
        raw_rel = line[3:].strip().strip('"')
        target = repo / raw_rel.rstrip("/")
        if target.is_symlink() or target.is_file():
            st = target.lstat()
            entries.append((raw_rel, st.st_size, st.st_mtime_ns))
        elif target.is_dir():
            for root_str, dirnames, filenames in os.walk(target):
                dirnames.sort()
                for fname in sorted(filenames):
                    fp = Path(root_str) / fname
                    st = fp.lstat()
                    entries.append((fp.relative_to(repo).as_posix(), st.st_size, st.st_mtime_ns))
    return tuple(sorted(entries))


def snapshot_repo(repo: Path) -> RepoSnapshot:
    head = subprocess.run(["git", "-C", str(repo), "rev-parse", "HEAD"], capture_output=True, text=True, check=False)
    if head.returncode != 0:
        raise ValueError(f"not a valid git repository: {repo} ({head.stderr.strip()})")
    st = subprocess.run(["git", "-C", str(repo), "status", "--porcelain=v1", "--untracked-files=all", "--ignored=matching"], capture_output=True, text=True, check=False)
    if st.returncode != 0:
        raise ValueError(f"git status failed for {repo}: {st.stderr.strip()}")
    return RepoSnapshot(head.stdout.strip(), st.stdout, _snapshot_ignored_entries(repo, st.stdout))


def _validate_mount(repo: Path, rel_path: str, ext_file: Path, allow_replace: bool) -> tuple[str, str]:
    rel = Path(rel_path)
    if rel.is_absolute() or ".." in rel.parts:
        raise ValueError(f"mount target must stay inside repo without '..': {rel_path}")
    target = (repo / rel).resolve()
    if not is_within(target, repo) or target == repo.resolve():
        raise ValueError(f"mount target escapes repo: {rel_path}")
    if not allow_replace and target.exists():
        raise ValueError(f"mount target already exists in repo ({rel_path}); pass --allow-replace to override")
    ext_res = ext_file.resolve()
    if not ext_res.is_file():
        raise ValueError(f"probe source file does not exist: {ext_file}")
    if is_within(ext_res, repo):
        raise ValueError(f"probe source file must live outside the repo: {ext_file}")
    return str(target), str(ext_res)


def _collect_mounts(repo: Path, probes_dir: Path, explicit: list[str], allow_replace: bool) -> dict[str, str]:
    mounts: dict[str, str] = {}
    if explicit:
        for spec in explicit:
            if "=" not in spec or not all(p.strip() for p in spec.split("=", 1)):
                raise ValueError(f"invalid --mount {spec!r}: expected <repo_rel>=<external_file>")
            rel_s, ext_s = (p.strip() for p in spec.split("=", 1))
            target, source = _validate_mount(repo, rel_s, Path(ext_s), allow_replace)
            if target in mounts:
                raise ValueError(f"duplicate mount target: {rel_s}")
            mounts[target] = source
        return mounts
    if probes_dir.is_dir():
        for cand in sorted(probes_dir.rglob("*_test.go")):
            if cand.is_file() and not any(p.startswith(".") for p in cand.relative_to(probes_dir).parts):
                t, s = _validate_mount(repo, cand.relative_to(probes_dir).as_posix(), cand, allow_replace)
                mounts[t] = s
    return mounts


def build_go_test_env(base_env: dict[str, str], tmp_dir: Path, race: bool) -> dict[str, str]:
    env = {**base_env, "TMPDIR": str(tmp_dir)}
    if race:
        env["CGO_ENABLED"] = "1"
    return env


def main(argv: list[str] | None = None) -> int:
    p = argparse.ArgumentParser(description="Run zero-write Go review probes with host GOCACHE reuse and optional -overlay mounts.")
    p.add_argument("--repo", default=".")
    p.add_argument("--probes-dir", default="")
    p.add_argument("--mount", action="append", default=[])
    p.add_argument("--allow-replace", action="store_true")
    p.add_argument("--race", action="store_true")
    p.add_argument("--keep", action="store_true")
    p.add_argument("go_args", nargs=argparse.REMAINDER)
    args = p.parse_args(sys.argv[1:] if argv is None else argv)
    try:
        repo = Path(args.repo).resolve()
        go_args = list(args.go_args[1:] if args.go_args and args.go_args[0] == "--" else args.go_args)
        if not go_args:
            raise ValueError("pass at least one go test target after '--' (e.g. ./internal/runtime -run TestX)")
        before = snapshot_repo(repo)
        auto_dir = not bool(args.probes_dir)
        if auto_dir:
            probes_dir = Path(tempfile.mkdtemp(prefix=f"inferyard-review-probe-{before.head[:8]}-")).resolve()
        else:
            probes_dir = Path(args.probes_dir).expanduser().resolve()
            if is_within(probes_dir, repo):
                raise ValueError(f"--probes-dir must live outside the repository: {probes_dir}")
            probes_dir.mkdir(parents=True, exist_ok=True)
        mounts = _collect_mounts(repo, probes_dir, list(args.mount), bool(args.allow_replace))
    except ValueError as exc:
        sys.stderr.write(f"[review_probe] {exc}\n")
        return EXIT_USAGE

    overlay_path: Path | None = None
    if mounts:
        overlay_path = probes_dir / OVERLAY_FILENAME
        overlay_path.write_text(json.dumps({"Replace": mounts}, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    keep_dir = bool(args.keep) or not auto_dir
    work_tmp = probes_dir / ".tmp"
    work_tmp.mkdir(parents=True, exist_ok=True)
    cmd = ["go", "test", "-mod=readonly", *(["-overlay", str(overlay_path)] if overlay_path else []), *(["-race"] if args.race else []), *go_args]
    try:
        exit_code = int(subprocess.run(cmd, cwd=str(repo), env=build_go_test_env(dict(os.environ), work_tmp, bool(args.race)), check=False).returncode)
    finally:
        shutil.rmtree(probes_dir if auto_dir and not keep_dir else work_tmp, ignore_errors=True)

    after = snapshot_repo(repo)
    if after != before:
        b_ign, a_ign = set(before.ignored_entries), set(after.ignored_entries)
        added, removed = sorted(x for x, _, _ in a_ign - b_ign), sorted(x for x, _, _ in b_ign - a_ign)
        ign_note = f"  ignored added/modified: {', '.join(added) or '(none)'}\n  ignored removed/old   : {', '.join(removed) or '(none)'}\n" if (added or removed) else ""
        sys.stderr.write(
            "[review_probe] ERROR: repository working tree or HEAD changed during probe run!\n"
            f"  HEAD before: {before.head}\n  HEAD after : {after.head}\n"
            f"  status before:\n{before.status or '  (clean)\n'}  status after:\n{after.status or '  (clean)\n'}{ign_note}"
        )
        return EXIT_REPO_DIRTY
    if exit_code != 0 and keep_dir and mounts:
        sys.stderr.write(f"[review_probe] probe failed (exit {exit_code}); probes preserved at: {probes_dir}\n")
    return exit_code


if __name__ == "__main__":
    raise SystemExit(main())
