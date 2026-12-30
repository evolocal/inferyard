"""Pure semver, version-file, and changelog helpers for InferYard releases."""

from __future__ import annotations

from dataclasses import dataclass
import re
import sys
from pathlib import Path

STUDIO_VERSION = Path("studio/VERSION")
CHANGELOG = Path("CHANGELOG.md")
SEMVER_RE = re.compile(r"^(\d+)\.(\d+)\.(\d+)$")
_RELEASE_CHORE_RE = re.compile(r"^chore\(release\):", re.I)


class ReleaseError(RuntimeError):
    """Raised when a release preflight, edit, git/gh step, or check fails."""


@dataclass
class ReleaseContext:
    """Mutable progress tracker used for contextual error recovery hints."""

    branch_name: str | None = None
    tag_name: str | None = None
    pr_url: str | None = None
    merged: bool = False
    merge_sha: str | None = None


def print_recovery_hint(ctx: ReleaseContext) -> None:
    if ctx.merged and ctx.tag_name:
        target = f" {ctx.merge_sha}" if ctx.merge_sha else ""
        print(
            f"Recovery: PR {ctx.pr_url} is already merged on main.\n"
            f"  git fetch origin main && git checkout main && git pull --ff-only origin main\n"
            f"  git tag -a {ctx.tag_name}{target} -m 'Release {ctx.tag_name}' && git push origin {ctx.tag_name}",
            file=sys.stderr,
        )
    elif ctx.pr_url and ctx.tag_name:
        print(
            f"Recovery: Release PR is open at {ctx.pr_url}.\n"
            f"  gh pr merge {ctx.pr_url} --auto --squash --delete-branch\n"
            f"  git fetch origin main && git checkout main && git pull --ff-only origin main\n"
            f"  git tag -a {ctx.tag_name} <merge_sha> -m 'Release {ctx.tag_name}' && git push origin {ctx.tag_name}",
            file=sys.stderr,
        )
    elif ctx.branch_name:
        print(
            f"Recovery: local branch {ctx.branch_name} may still exist with uncommitted edits.\n"
            f"  git status && git restore --staged --worktree . && git checkout main && git branch -D {ctx.branch_name}",
            file=sys.stderr,
        )


def print_dry_run(
    current: str, next_version: str, bullets: list[str], warnings: list[str], *, prepare_only: bool
) -> None:
    tag_name = f"v{next_version}"
    print(f"Dry run: {current} -> {next_version} (tag {tag_name}, branch chore/release-{tag_name})")
    print("Files to update:")
    for rel in (STUDIO_VERSION, CHANGELOG):
        print(f"  - {rel.as_posix()}")
    print(f"\nChangelog preview:\n## {next_version}\n")
    print("\n".join(bullets) if bullets else "  (no commits since previous tag; pass --notes)")
    if warnings:
        print("\nPreflight warnings:\n" + "\n".join(f"  ! {w}" for w in warnings))
    mode = "prepare-only (local commit)" if prepare_only else "PR -> squash merge -> tag -> watch CI"
    print(f"\nMode: {mode}")


def parse_semver(version: str) -> tuple[int, int, int]:
    """Parse strict ``X.Y.Z`` numeric semver required by Studio Windows Inno Setup."""
    match = SEMVER_RE.fullmatch(version)
    if not match:
        raise ReleaseError(
            f"Invalid version {version!r}: expected strict numeric X.Y.Z (for example 0.0.8)."
        )
    return int(match.group(1)), int(match.group(2)), int(match.group(3))


def compute_next_version(current: str, target: str) -> str:
    """Resolve ``patch``/``minor``/``major`` or validate an explicit ``X.Y.Z`` version."""
    major, minor, patch = parse_semver(current)
    if target == "patch":
        return f"{major}.{minor}.{patch + 1}"
    if target == "minor":
        return f"{major}.{minor + 1}.0"
    if target == "major":
        return f"{major + 1}.0.0"
    if parse_semver(target) <= (major, minor, patch):
        raise ReleaseError(
            f"Target version {target} must be greater than current version {current}."
        )
    return target


def read_versions(root: Path) -> dict[str, str]:
    """Read the single repository version source (``studio/VERSION``) from ``root``."""
    version_path = root / STUDIO_VERSION
    if not version_path.is_file():
        raise ReleaseError(f"Missing version file: {STUDIO_VERSION.as_posix()}")

    studio_ver = version_path.read_text(encoding="utf-8").strip()
    if not studio_ver:
        raise ReleaseError(f"Missing version in {STUDIO_VERSION.as_posix()}")
    if not SEMVER_RE.fullmatch(studio_ver):
        raise ReleaseError(
            f"Invalid version {studio_ver!r} in {STUDIO_VERSION.as_posix()}: "
            "expected strict numeric X.Y.Z (for example 0.0.8)."
        )

    return {STUDIO_VERSION.as_posix(): studio_ver}


def resolve_current_version(root: Path) -> str:
    """Return the unified repository version from ``studio/VERSION``."""
    versions = read_versions(root)
    return versions[STUDIO_VERSION.as_posix()]


def update_studio_version(text: str, old: str, new: str) -> str:
    """Update the single-line semver string in ``studio/VERSION``."""
    parse_semver(new)
    current = text.strip()
    if current != old or "\n" in current or "\r" in current:
        raise ReleaseError(
            f"Expected {STUDIO_VERSION.as_posix()} to contain {old!r}, found {current!r}."
        )
    return f"{new}\n"


def format_changelog_bullets(
    subjects: list[str], custom_notes: list[str] | None = None
) -> list[str]:
    """Build normalized ``- ...`` changelog lines from custom notes or commit subjects."""
    if custom_notes is not None:
        cleaned = [re.sub(r"^[-*•]\s+", "", item.strip()) for item in custom_notes]
        return [f"- {line}" for line in cleaned if line]
    return [
        f"- {s.strip()}" for s in subjects if s.strip() and not _RELEASE_CHORE_RE.match(s.strip())
    ]


def prepend_changelog(text: str, version: str, bullets: list[str]) -> str:
    """Insert ``## <version>`` highlights under ``# Changelog``."""
    if re.search(rf"^##\s+v?{re.escape(version)}\s*$", text, re.M):
        raise ReleaseError(f"{CHANGELOG.as_posix()} already has a section for {version}.")
    if not bullets:
        raise ReleaseError(
            "No changelog entries found since latest tag; pass --notes '...' to provide highlights."
        )
    section = f"## {version}\n\n" + "\n".join(bullets) + "\n\n"
    header_match = re.match(r"^(#\s+Changelog\s*\n+)", text)
    if header_match:
        prefix = header_match.group(1).rstrip("\n") + "\n\n"
        return prefix + section + text[header_match.end() :].lstrip("\n")
    return "# Changelog\n\n" + section + text.lstrip("\n")
