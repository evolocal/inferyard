#!/usr/bin/env python3
"""Prevent compiled binaries and oversized files from entering Git history."""

from __future__ import annotations

import argparse
from dataclasses import dataclass
from pathlib import Path
import struct
import subprocess
import sys

MAX_TRACKED_FILE_BYTES = 5 * 1024 * 1024
HEADER_PROBE_BYTES = 4096
REQUIRED_IGNORED_BUILD_OUTPUTS = (
    "inferyard",
    "inferyard.exe",
    "studio/studio",
    "studio/studio.exe",
    "studio/inferyardd",
    "studio/inferyardd.exe",
    "studio/core.test",
)
_MACHO_SINGLE_MAGICS = frozenset({
    b"\xfe\xed\xfa\xce",
    b"\xce\xfa\xed\xfe",
    b"\xfe\xed\xfa\xcf",
    b"\xcf\xfa\xed\xfe",
})
_MACHO_FAT_MAGICS = frozenset({
    b"\xca\xfe\xba\xbe",
    b"\xbe\xba\xfe\xca",
    b"\xca\xfe\xba\xbf",
    b"\xbf\xba\xfe\xca",
})


@dataclass(frozen=True)
class HygieneViolation:
    path: str
    reason: str


def detect_compiled_binary(header: bytes) -> str | None:
    if len(header) < 4:
        return None
    magic = header[:4]
    if magic == b"\x7fELF":
        return "ELF executable"
    if magic in _MACHO_SINGLE_MAGICS:
        return "Mach-O binary"
    if magic in _MACHO_FAT_MAGICS and len(header) >= 8:
        endian = ">" if magic[:2] == b"\xca\xfe" else "<"
        arch_count = struct.unpack(f"{endian}I", header[4:8])[0]
        if 1 <= arch_count <= 32:
            return "Mach-O universal binary"
    if header[:2] == b"MZ" and len(header) >= 64:
        pe_offset = struct.unpack("<I", header[60:64])[0]
        if 64 <= pe_offset <= len(header) - 4 and header[pe_offset : pe_offset + 4] == b"PE\x00\x00":
            return "Windows PE binary"
    return None


def _git_output(repo_root: Path, args: list[str]) -> bytes:
    return subprocess.check_output(["git", *args], cwd=repo_root)


def _check_blob(rel_path: str, size: int, header: bytes, max_bytes: int) -> list[HygieneViolation]:
    issues: list[HygieneViolation] = []
    if kind := detect_compiled_binary(header):
        issues.append(HygieneViolation(rel_path, f"compiled {kind} ({size} bytes)"))
    if size > max_bytes:
        limit_mib = max_bytes / (1024 * 1024)
        size_mib = size / (1024 * 1024)
        issues.append(HygieneViolation(rel_path, f"oversized file {size_mib:.2f} MiB exceeds {limit_mib:.1f} MiB cap"))
    return issues


def check_staged(repo_root: Path, *, max_bytes: int = MAX_TRACKED_FILE_BYTES) -> list[HygieneViolation]:
    raw = _git_output(repo_root, ["diff", "--cached", "--no-renames", "--name-only", "--diff-filter=AM", "-z"])
    violations: list[HygieneViolation] = []
    for entry in raw.split(b"\x00"):
        if not entry:
            continue
        rel = entry.decode("utf-8", errors="surrogateescape")
        size = int(_git_output(repo_root, ["cat-file", "-s", f":{rel}"]).strip())
        proc = subprocess.Popen(["git", "cat-file", "blob", f":{rel}"], cwd=repo_root, stdout=subprocess.PIPE)
        assert proc.stdout is not None
        header = proc.stdout.read(HEADER_PROBE_BYTES)
        proc.stdout.close()
        proc.wait()
        violations.extend(_check_blob(rel, size, header, max_bytes))
    return violations


def check_tracked(repo_root: Path, *, max_bytes: int = MAX_TRACKED_FILE_BYTES) -> list[HygieneViolation]:
    raw = _git_output(repo_root, ["ls-files", "-z"])
    violations: list[HygieneViolation] = []
    for entry in raw.split(b"\x00"):
        if not entry:
            continue
        rel = entry.decode("utf-8", errors="surrogateescape")
        full = repo_root / rel
        if not full.is_file() or full.is_symlink():
            continue
        size = full.stat().st_size
        with full.open("rb") as fh:
            header = fh.read(HEADER_PROBE_BYTES)
        violations.extend(_check_blob(rel, size, header, max_bytes))
    return violations


def check_gitignore_coverage(repo_root: Path, paths: tuple[str, ...] = REQUIRED_IGNORED_BUILD_OUTPUTS) -> list[HygieneViolation]:
    violations: list[HygieneViolation] = []
    for rel in paths:
        proc = subprocess.run(["git", "check-ignore", "-q", "--no-index", rel], cwd=repo_root, check=False)
        if proc.returncode != 0:
            violations.append(HygieneViolation(rel, "default Go build output is not ignored by .gitignore"))
    return violations


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Check Git staged or tracked files for compiled binaries and oversized files.")
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--staged", action="store_true", help="Inspect staged Git index entries (for pre-commit hooks).")
    mode.add_argument("--tracked", action="store_true", help="Inspect tracked files and .gitignore build-output coverage.")
    parser.add_argument("--repo-root", type=Path, default=Path(__file__).resolve().parents[1])
    parser.add_argument("--max-bytes", type=int, default=MAX_TRACKED_FILE_BYTES)
    parser.add_argument("--skip-gitignore", action="store_true", help="Skip .gitignore coverage assertion in --tracked mode.")
    args = parser.parse_args(argv)

    root = args.repo_root.resolve()
    violations = check_staged(root, max_bytes=args.max_bytes) if args.staged else check_tracked(root, max_bytes=args.max_bytes)
    if args.tracked and not args.skip_gitignore:
        violations.extend(check_gitignore_coverage(root))
    if not violations:
        return 0
    for item in violations:
        print(f"[repo-hygiene] BLOCKED {item.path}: {item.reason}", file=sys.stderr)
    print(
        "[repo-hygiene] Remove build outputs from the Git index (git rm --cached <path>) or output to dist/ / /dev/null.",
        file=sys.stderr,
    )
    return 1


if __name__ == "__main__":
    raise SystemExit(main())
