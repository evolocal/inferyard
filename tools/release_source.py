from __future__ import annotations

import json
import re
import subprocess
import time
from collections.abc import Callable
from dataclasses import dataclass
from pathlib import Path

from release_files import CHANGELOG, STUDIO_VERSION, ReleaseError, parse_semver
from release_notes import extract_changelog_section

type JsonData = str | int | float | bool | None | list[JsonData] | dict[str, JsonData]

REPOSITORY = "evolocal/inferyard"
REPOSITORY_ID = 1409506294
_PR_QUERY = (
    'query($number:Int!){repository(owner:"evolocal",name:"inferyard"){databaseId nameWithOwner '
    'pullRequest(number:$number){number baseRefName headRepository{databaseId} state headRefOid '
    'mergeCommit{oid} mergeQueueEntry{state} autoMergeRequest{enabledAt}}}}'
)


def full_sha(value: JsonData) -> str:
    if not isinstance(value, str) or not re.fullmatch(r"[a-f0-9]{40}", value) or value == "0" * 40:
        raise ReleaseError("Expected a full Git SHA")
    return value


def pr_number(ref: str) -> int:
    match = re.fullmatch(rf"(?:https://github\.com/{REPOSITORY}/pull/)?([1-9][0-9]*)", ref)
    if not match:
        raise ReleaseError(f"Expected a PR number or URL in {REPOSITORY}")
    return int(match[1])


@dataclass(frozen=True)
class ReleaseSource:
    version: str
    version_pr: int
    version_merge_sha: str
    source_commit: str
    source_tree: str
    fix_pr: int | None = None

    def __post_init__(self) -> None:
        parse_semver(self.version)
        for value in (self.version_merge_sha, self.source_commit, self.source_tree):
            full_sha(value)
        if type(self.version_pr) is not int or self.version_pr <= 0:
            raise ReleaseError("Invalid version PR")
        if self.fix_pr is not None and (type(self.fix_pr) is not int or self.fix_pr <= 0 or self.fix_pr == self.version_pr):
            raise ReleaseError("Invalid fix PR")
        if (self.fix_pr is None) != (self.source_commit == self.version_merge_sha):
            raise ReleaseError("Product commit does not match the PR chain")

    @property
    def tag(self) -> str:
        return f"v{self.version}"


def _run_raw(
    args: list[str], *, cwd: Path, capture: bool = False, timeout: int = 600
) -> subprocess.CompletedProcess[str]:
    try:
        return subprocess.run(
            args, cwd=cwd, check=False, text=True, encoding="utf-8",
            errors="replace", capture_output=capture, timeout=timeout,
        )
    except (OSError, subprocess.TimeoutExpired) as exc:
        raise ReleaseError(f"Command failed to run: {' '.join(args)}") from exc


def _run(
    args: list[str], *, cwd: Path, capture: bool = False, timeout: int = 600
) -> subprocess.CompletedProcess[str]:
    result = _run_raw(args, cwd=cwd, capture=capture, timeout=timeout)
    if result.returncode != 0:
        detail = (result.stderr or result.stdout or "").strip() if capture else ""
        raise ReleaseError(
            f"Command exited with {result.returncode}: {' '.join(args)}"
            + (f": {detail}" if detail else "")
        )
    return result


def git(root: Path, *args: str) -> str:
    return _run(["git", *args], cwd=root, capture=True).stdout.strip()


def check_origin(root: Path) -> None:
    for flags in ([], ["--push"]):
        urls = git(root, "remote", "get-url", *flags, "--all", "origin")
        if not re.fullmatch(rf"(?:https://github\.com/|git@github\.com:|ssh://git@github\.com/){REPOSITORY}(?:\.git)?", urls):
            raise ReleaseError(f"Expected a single origin for {REPOSITORY}")


def _github(root: Path, *args: str) -> JsonData:
    result = _run(["gh", "api", *args, "--hostname", "github.com"], cwd=root, capture=True)
    try:
        return json.loads(result.stdout)
    except json.JSONDecodeError as exc:
        raise ReleaseError("Invalid GitHub response") from exc


def _merged_commit(
    root: Path, number: int, expected_head: str, timeout: float, interval: float,
    sleep: Callable[[float], None], clock: Callable[[], float],
) -> str:
    deadline = clock() + timeout
    queued = False
    while True:
        payload = _github(root, "graphql", "-f", f"query={_PR_QUERY}", "-F", f"number={number}")
        if not isinstance(payload, dict) or payload.get("errors") or not isinstance(payload.get("data"), dict):
            raise ReleaseError("Invalid PR response")
        repo = payload["data"].get("repository")
        if not isinstance(repo, dict) or repo.get("databaseId") != REPOSITORY_ID or repo.get("nameWithOwner") != REPOSITORY:
            raise ReleaseError("Unexpected GitHub repository")
        pr = repo.get("pullRequest")
        if (not isinstance(pr, dict) or pr.get("number") != number or pr.get("baseRefName") != "main"
                or pr.get("headRepository") != {"databaseId": REPOSITORY_ID}):
            raise ReleaseError(f"Expected PR #{number} from {REPOSITORY} into main")
        head = full_sha(pr.get("headRefOid"))
        if expected_head and head != expected_head:
            raise ReleaseError(f"PR #{number} head SHA drifted")
        expected_head = head
        if pr.get("state") == "MERGED":
            merge = pr.get("mergeCommit")
            return full_sha(merge.get("oid") if isinstance(merge, dict) else None)
        if pr.get("state") != "OPEN":
            raise ReleaseError(f"PR #{number} was closed without merging")
        entry = pr.get("mergeQueueEntry")
        if isinstance(entry, dict) and entry.get("state") == "UNMERGEABLE":
            raise ReleaseError(f"PR #{number} is UNMERGEABLE")
        if entry or pr.get("autoMergeRequest"):
            queued = True
        elif queued:
            raise ReleaseError(f"PR #{number} was ejected from the merge queue")
        remaining = deadline - clock()
        if remaining <= 0:
            raise ReleaseError(f"Timed out waiting for PR #{number} to merge")
        sleep(min(interval, remaining))


def _check_version(root: Path, sha: str, version: str) -> None:
    if git(root, "show", f"{sha}:{STUDIO_VERSION.as_posix()}") != version:
        raise ReleaseError(f"Expected studio/VERSION {version} at {sha}")
    text = git(root, "show", f"{sha}:{CHANGELOG.as_posix()}")
    headings = re.findall(r"^##[ \t]+v?([0-9]+\.[0-9]+\.[0-9]+)[ \t]*$", text, re.M)
    if headings[:1] != [version] or headings.count(version) != 1 or not extract_changelog_section(text, version):
        raise ReleaseError(f"Expected a unique leading CHANGELOG.md entry for {version} at {sha}")


def resolve_release_source(
    root: Path, version: str, version_pr: str, *, fix_pr: str | None = None,
    source_commit: str | None = None, expected_head: str = "", timeout: float = 0,
    interval: float = 5, sleep: Callable[[float], None] = time.sleep, clock: Callable[[], float] = time.monotonic,
) -> ReleaseSource:
    parse_semver(version)
    number = pr_number(version_pr)
    fix = pr_number(fix_pr) if fix_pr is not None else None
    if source_commit is not None:
        full_sha(source_commit)
    check_origin(root)
    merged = _merged_commit(root, number, expected_head, timeout, interval, sleep, clock)
    product = _merged_commit(root, fix, "", 0, interval, sleep, clock) if fix else merged
    if source_commit is not None and product != source_commit:
        raise ReleaseError("Requested product SHA does not match the merged PR")
    git(root, "fetch", "--no-tags", "origin", "refs/heads/main:refs/remotes/origin/main")
    git(root, "merge-base", "--is-ancestor", product, "refs/remotes/origin/main")
    if fix:
        git(root, "merge-base", "--is-ancestor", merged, product)
        _check_version(root, product, version)
    _check_version(root, merged, version)
    previous = git(root, "show", f"{merged}^1:{STUDIO_VERSION.as_posix()}")
    if parse_semver(previous) >= parse_semver(version):
        raise ReleaseError("Version PR must introduce the requested version")
    return ReleaseSource(version, number, merged, product, git(root, "rev-parse", f"{product}^{{tree}}"), fix)


def published_commit(root: Path, version: str) -> str | None:
    target = parse_semver(version)
    tag = f"v{version}"
    pages = _github(root, "--paginate", "--slurp", f"repos/{REPOSITORY}/releases?per_page=100")
    if not isinstance(pages, list) or not pages or not all(isinstance(page, list) for page in pages):
        raise ReleaseError("Invalid GitHub release listing")
    published = None
    for page in pages:
        for item in page:
            if not isinstance(item, dict) or not isinstance(item.get("tag_name"), str):
                raise ReleaseError("Invalid GitHub release")
            name = item["tag_name"]
            if re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+", name) and parse_semver(name[1:]) > target:
                raise ReleaseError(f"Newer GitHub release {name} exists")
            if name == tag:
                if published or item.get("draft") is not False or item.get("prerelease") is not False or not item.get("published_at"):
                    raise ReleaseError(f"Inspect existing draft or conflicting release for {tag}")
                published = full_sha(item.get("target_commitish"))
    refs = {}
    for line in git(root, "ls-remote", "--tags", "origin", "refs/tags/v*").splitlines():
        oid, ref = line.split()
        name = ref.removeprefix("refs/tags/").removesuffix("^{}")
        if re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+", name) and parse_semver(name[1:]) > target:
            raise ReleaseError(f"Newer tag {name} exists")
        refs[ref] = oid
    commit = refs.get(f"refs/tags/{tag}^{{}}", refs.get(f"refs/tags/{tag}"))
    if commit != published:
        raise ReleaseError(f"Inspect existing tag and GitHub release for {tag} before recovery")
    return published
