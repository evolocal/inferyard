"""Persistent content-addressed artifact, tool, and binary cache for engine_gate."""

from __future__ import annotations

import hashlib
import http.client
import os
import platform
import re
import shutil
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.request
from collections.abc import Callable, Sequence
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

from ._util import REPO_ROOT, resolve_inferyard_binary
from .engines import EnginePlan
from .models import ArtifactSpec, VerifiedCatalog

_SHA256_RE = re.compile(r"^[0-9a-f]{64}$")
_ARTIFACT_LOCKS_GUARD = threading.Lock()
_ARTIFACT_LOCKS: dict[str, threading.Lock] = {}
_CHUNK_SIZE = 1024 * 1024
DEFAULT_PREFETCH_MAX_BYTES = 260 * 1024 * 1024

type ArtifactDownloader = Callable[[str, Path, dict[str, str], float], None]


def default_cache_dir() -> Path:
    """Return the persistent per-user cache dir isolated from ~/.inferyard."""
    if env_cache := os.environ.get("INFERYARD_GATE_CACHE_DIR", "").strip():
        return Path(env_cache).expanduser().resolve()
    if platform.system() == "Windows":
        base = os.environ.get("LOCALAPPDATA", "").strip()
        root = Path(base) if base else (Path.home() / "AppData" / "Local")
        return (root / "inferyard-engine-gate").resolve()
    xdg = os.environ.get("XDG_CACHE_HOME", "").strip()
    root = Path(xdg).expanduser() if xdg else (Path.home() / ".cache")
    return (root / "inferyard-engine-gate").resolve()


def _lock_for_digest(key: str) -> threading.Lock:
    with _ARTIFACT_LOCKS_GUARD:
        lock = _ARTIFACT_LOCKS.get(key)
        if lock is None:
            lock = threading.Lock()
            _ARTIFACT_LOCKS[key] = lock
        return lock


def _safe_filename(raw: str) -> str:
    name = Path(raw.strip()).name
    if not name or name in {".", ".."} or "/" in name or "\\" in name:
        raise ValueError(f"unsafe cached artifact filename: {raw!r}")
    return name


def _sha256_file(path: Path) -> str:
    hasher = hashlib.sha256()
    with path.open("rb") as fh:
        while chunk := fh.read(_CHUNK_SIZE):
            hasher.update(chunk)
    return hasher.hexdigest()


def _marker_path(dest: Path) -> Path:
    return dest.with_name(f".{dest.name}.verified")


def _marker_matches(dest: Path, expected_sha: str) -> bool:
    marker = _marker_path(dest)
    if not dest.is_file() or not marker.is_file():
        return False
    try:
        st = dest.stat()
        want = f"{expected_sha}:{st.st_size}:{st.st_mtime_ns}"
        return marker.read_text(encoding="utf-8").strip() == want
    except OSError:
        return False


def _write_marker(dest: Path, sha: str) -> None:
    st = dest.stat()
    _marker_path(dest).write_text(f"{sha}:{st.st_size}:{st.st_mtime_ns}\n", encoding="utf-8")


def _public_download_headers(headers: dict[str, str] | None) -> dict[str, str]:
    out = {"User-Agent": "inferyard-engine-gate/1.0"}
    if headers:
        for k, v in headers.items():
            if k.lower() != "authorization":
                out[k] = v
    return out


def _default_download(url: str, dest: Path, headers: dict[str, str], timeout_s: float) -> None:
    budget = max(0.05, float(timeout_s))
    deadline = time.monotonic() + budget
    req = urllib.request.Request(url, headers=_public_download_headers(headers))
    with urllib.request.urlopen(req, timeout=budget) as resp, dest.open("wb") as out:
        read_fn = getattr(resp, "read1", resp.read)
        while True:
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise TimeoutError(f"download timed out after {budget:.1f}s: {url}")
            raw_fp = getattr(resp, "fp", None)
            raw_sock = getattr(getattr(raw_fp, "raw", None), "_sock", None)
            if raw_sock is not None and getattr(raw_sock, "fileno", lambda: -1)() >= 0 and hasattr(raw_sock, "settimeout"):
                raw_sock.settimeout(remaining)
            chunk = read_fn(65536)
            if not chunk:
                break
            out.write(chunk)


def mirror_blob_url(mirror_base: str, sha256: str, filename: str) -> str:
    base = mirror_base.strip().rstrip("/")
    if not base:
        return ""
    return f"{base}/engines/blobs/{sha256.lower()}/{_safe_filename(filename)}"


def ensure_cached_artifact(
    url: str,
    *,
    sha256: str,
    filename: str,
    cache_dir: Path,
    mirror_base: str = "",
    tier2_mirror: bool = False,
    headers: dict[str, str] | None = None,
    timeout_s: float = 300.0,
    deadline: float | None = None,
    downloader: ArtifactDownloader = _default_download,
) -> Path:
    """Return a SHA256-verified local cached copy of an engine archive or wheel."""
    norm_sha = sha256.strip().lower()
    if not _SHA256_RE.fullmatch(norm_sha):
        raise ValueError(f"invalid expected sha256: {sha256!r}")
    safe_name = _safe_filename(filename)
    dest = cache_dir / "artifacts" / norm_sha / safe_name

    with _lock_for_digest(f"{norm_sha}:{safe_name}"):
        if _marker_matches(dest, norm_sha):
            return dest
        if dest.is_file():
            if _sha256_file(dest) == norm_sha:
                _write_marker(dest, norm_sha)
                return dest
            dest.unlink(missing_ok=True)
            _marker_path(dest).unlink(missing_ok=True)

        dest.parent.mkdir(parents=True, exist_ok=True)
        sources: list[tuple[str, float, int]] = []
        if tier2_mirror and (m_url := mirror_blob_url(mirror_base, norm_sha, safe_name)) and m_url != url:
            sources.append((m_url, min(timeout_s, 30.0), 1))
        sources.append((url, timeout_s, 3))

        last_err: Exception | None = None
        req_headers = dict(headers or {})
        budget_exhausted = False
        for src_url, src_timeout, max_attempts in sources:
            for attempt in range(1, max_attempts + 1):
                attempt_timeout = src_timeout
                if deadline is not None:
                    remaining = deadline - time.monotonic()
                    if remaining <= 0:
                        last_err = last_err or TimeoutError(f"download budget exhausted for {safe_name}")
                        budget_exhausted = True
                        break
                    attempt_timeout = min(src_timeout, remaining)
                tmp = dest.with_name(f".{safe_name}.{os.getpid()}.{threading.get_ident()}.part")
                try:
                    downloader(src_url, tmp, req_headers, attempt_timeout)
                    actual = _sha256_file(tmp)
                    if actual != norm_sha:
                        tmp.unlink(missing_ok=True)
                        raise ValueError(f"sha256 mismatch for {src_url}: expected {norm_sha}, got {actual}")
                    tmp.replace(dest)
                    _write_marker(dest, norm_sha)
                    return dest
                except (urllib.error.URLError, http.client.HTTPException, TimeoutError, OSError, ValueError) as exc:
                    tmp.unlink(missing_ok=True)
                    last_err = exc
                    if isinstance(exc, urllib.error.HTTPError) and exc.code == 404:
                        break
                    if attempt < max_attempts:
                        backoff = float(min(2 ** (attempt - 1), 4))
                        if deadline is not None:
                            remaining = deadline - time.monotonic()
                            if remaining <= backoff:
                                budget_exhausted = True
                                break
                        time.sleep(backoff)
            if budget_exhausted:
                break
        assert last_err is not None
        raise RuntimeError(f"failed to cache artifact {safe_name} ({norm_sha[:12]}): {last_err}") from last_err


def store_verified_bytes_stream(
    url: str,
    *,
    filename: str,
    cache_dir: Path,
    headers: dict[str, str] | None = None,
    timeout_s: float = 300.0,
) -> tuple[str, int, Path]:
    """Stream-download a URL, compute its SHA256, and store it into the content-addressed cache."""
    safe_name = _safe_filename(filename)
    tmp_dir = cache_dir / "artifacts" / "_incoming"
    tmp_dir.mkdir(parents=True, exist_ok=True)
    fd, raw_tmp = tempfile.mkstemp(prefix=f".{safe_name}.", suffix=".part", dir=tmp_dir)
    os.close(fd)
    tmp = Path(raw_tmp)
    try:
        req = urllib.request.Request(url, headers=_public_download_headers(headers))
        hasher, total = hashlib.sha256(), 0
        with urllib.request.urlopen(req, timeout=timeout_s) as resp, tmp.open("wb") as out:
            while chunk := resp.read(_CHUNK_SIZE):
                hasher.update(chunk)
                out.write(chunk)
                total += len(chunk)
        digest = hasher.hexdigest()
        dest = cache_dir / "artifacts" / digest / safe_name
        with _lock_for_digest(f"{digest}:{safe_name}"):
            dest.parent.mkdir(parents=True, exist_ok=True)
            if _marker_matches(dest, digest):
                tmp.unlink(missing_ok=True)
            else:
                tmp.replace(dest)
                _write_marker(dest, digest)
        return digest, total, dest
    except BaseException:
        tmp.unlink(missing_ok=True)
        raise


def _cacheable_artifacts_for_plan(plan: EnginePlan) -> list[ArtifactSpec]:
    """Return plan artifacts whose prepare* CLI accepts local verified paths directly."""
    strategy = plan.driver.update_strategy if plan.driver is not None else plan.build.acquire_mode
    if strategy == "managed_venv":
        return [art for art in plan.build.artifacts if art.sha256 and art.url]
    if strategy == "managed_setup":
        items: list[ArtifactSpec] = []
        if plan.release.source is not None:
            items.append(plan.release.source)
        if plan.build.artifacts:
            items.append(plan.build.artifacts[0])
        return items
    return []


def stage_plan_artifacts(
    catalog: VerifiedCatalog,
    plan: EnginePlan,
    cache_dir: Path,
    *,
    headers: dict[str, str] | None = None,
    deadline: float | None = None,
    downloader: ArtifactDownloader = _default_download,
) -> dict[str, Path]:
    """Pre-populate and verify local cached copies of cacheable artifacts keyed by upstream URL."""
    staged: dict[str, Path] = {}
    for art in _cacheable_artifacts_for_plan(plan):
        if art.url in staged or not _SHA256_RE.fullmatch(art.sha256.strip().lower()):
            continue
        staged[art.url] = ensure_cached_artifact(
            art.url,
            sha256=art.sha256,
            filename=art.filename,
            cache_dir=cache_dir,
            mirror_base=catalog.mirror_base,
            tier2_mirror=art.tier2_mirror,
            headers=headers,
            deadline=deadline,
            downloader=downloader,
        )
    return staged


def _clean_git_head(repo_root: Path) -> str:
    head = subprocess.run(["git", "rev-parse", "--short=12", "HEAD"], cwd=repo_root, capture_output=True, text=True, check=False)
    if head.returncode != 0 or not head.stdout.strip():
        return ""
    status = subprocess.run(["git", "status", "--porcelain"], cwd=repo_root, capture_output=True, text=True, check=False)
    if status.returncode != 0 or status.stdout.strip():
        return ""
    return head.stdout.strip()


def resolve_cached_binary(
    explicit: Path | None,
    work_root: Path,
    cache_dir: Path,
    *,
    repo_root: Path = REPO_ROOT,
) -> Path:
    """Resolve inferyard CLI, caching builds by clean git HEAD SHA to skip redundant go build."""
    if explicit is not None or os.environ.get("INFERYARD_CLI", "").strip():
        return resolve_inferyard_binary(explicit, work_root, repo_root=repo_root)
    head_sha = _clean_git_head(repo_root)
    if not head_sha:
        return resolve_inferyard_binary(None, work_root, repo_root=repo_root)

    ext = ".exe" if platform.system() == "Windows" else ""
    plat_tag = f"{platform.system().lower()}-{platform.machine().lower()}"
    bin_dir = cache_dir / "bin"
    cached = bin_dir / f"inferyard-{plat_tag}-{head_sha}{ext}"
    with _lock_for_digest(f"bin:{plat_tag}:{head_sha}"):
        if cached.is_file() and cached.stat().st_size > 0:
            return cached.resolve()
        bin_dir.mkdir(parents=True, exist_ok=True)
        tmp = bin_dir / f".inferyard-{plat_tag}-{head_sha}.{os.getpid()}.part{ext}"
        go_bin = shutil.which("go") or "go"
        res = subprocess.run(
            [go_bin, "build", "-o", str(tmp), "./cmd/inferyard"],
            cwd=repo_root,
            env={**os.environ, "CGO_ENABLED": "0"},
            capture_output=True,
            text=True,
            check=False,
        )
        if res.returncode != 0:
            tmp.unlink(missing_ok=True)
            raise RuntimeError(f"failed to build cmd/inferyard (exit {res.returncode}): {(res.stderr or res.stdout).strip()}")
        tmp.replace(cached)
        existing = sorted(
            (p for p in bin_dir.glob(f"inferyard-*{ext}") if not p.name.startswith(".")),
            key=lambda p: p.stat().st_mtime,
            reverse=True,
        )
        for stale in existing[3:]:
            stale.unlink(missing_ok=True)
        return cached.resolve()


def collect_platform_prefetch_specs(
    base_catalog: VerifiedCatalog,
    candidate_catalog: VerifiedCatalog,
    *,
    platform_prefix: str,
    tracks: Sequence[str] = (),
    changed_tracks: Sequence[str] = (),
    force_all: bool = False,
    max_bytes: int = DEFAULT_PREFETCH_MAX_BYTES,
) -> list[ArtifactSpec]:
    """Select bounded candidate artifacts for a target OS prefix to prefetch ahead of self-hosted runs."""
    track_filter = {t.strip() for t in tracks if t.strip()}
    changed_set = {t.strip() for t in changed_tracks if t.strip()}
    specs: list[ArtifactSpec] = []
    seen: set[tuple[str, str]] = set()

    def _add(art: ArtifactSpec, *, skip_shas: set[str]) -> None:
        norm_sha = art.sha256.strip().lower()
        if not art.url or not _SHA256_RE.fullmatch(norm_sha) or norm_sha in skip_shas:
            return
        if art.bytes > max_bytes:
            return
        safe_name = _safe_filename(art.filename)
        key = (norm_sha, safe_name)
        if key not in seen:
            seen.add(key)
            specs.append(art)

    for rel in candidate_catalog.all_releases():
        if track_filter and rel.track not in track_filter:
            continue
        if not force_all and rel.track not in changed_set:
            continue
        base_rel = base_catalog.find_track(rel.track)
        base_shas: set[str] = set()
        if not force_all and base_rel is not None:
            for b in base_rel.builds:
                if b.platform.startswith(platform_prefix):
                    base_shas.update(a.sha256.strip().lower() for a in b.artifacts if a.sha256)
            if base_rel.source is not None and base_rel.source.sha256:
                base_shas.add(base_rel.source.sha256.strip().lower())

        matched_builds = [b for b in rel.builds if b.platform.startswith(platform_prefix)]
        if not matched_builds:
            continue
        if rel.source is not None:
            _add(rel.source, skip_shas=base_shas)
        for build in matched_builds:
            for art in build.artifacts:
                _add(art, skip_shas=base_shas)
            for ref in build.runtime_refs:
                rt = candidate_catalog.shared_runtimes.get(ref)
                if rt is None:
                    continue
                base_rt = base_catalog.shared_runtimes.get(ref)
                rt_skip = {base_rt.sha256.strip().lower()} if (base_rt is not None and base_rt.sha256) else set()
                _add(rt, skip_shas=rt_skip)
    return specs


def prefetch_platform_artifacts(
    base_catalog: VerifiedCatalog,
    candidate_catalog: VerifiedCatalog,
    *,
    platform_prefix: str,
    out_dir: Path,
    tracks: Sequence[str] = (),
    changed_tracks: Sequence[str] = (),
    force_all: bool = False,
    max_bytes: int = DEFAULT_PREFETCH_MAX_BYTES,
    workers: int = 4,
    timeout_s: float = 120.0,
    downloader: ArtifactDownloader = _default_download,
) -> list[Path]:
    """Best-effort parallel SHA256-verified prefetch of bounded platform artifacts into out_dir."""
    specs = collect_platform_prefetch_specs(
        base_catalog, candidate_catalog,
        platform_prefix=platform_prefix, tracks=tracks, changed_tracks=changed_tracks,
        force_all=force_all, max_bytes=max_bytes,
    )
    if not specs:
        return []
    out_dir.mkdir(parents=True, exist_ok=True)
    pool_size = max(1, min(int(workers), len(specs)))
    budget = max(1.0, float(timeout_s))
    deadline = time.monotonic() + budget
    per_attempt_timeout = min(60.0, budget)

    def _fetch_one(art: ArtifactSpec) -> Path | None:
        try:
            return ensure_cached_artifact(
                art.url, sha256=art.sha256, filename=art.filename, cache_dir=out_dir,
                mirror_base=candidate_catalog.mirror_base, tier2_mirror=art.tier2_mirror,
                timeout_s=per_attempt_timeout, deadline=deadline, downloader=downloader,
            )
        except (OSError, RuntimeError, ValueError) as exc:
            print(f"[prefetch] warning: skipped {art.filename}: {exc}", file=sys.stderr)
            return None

    with ThreadPoolExecutor(max_workers=pool_size) as pool:
        paths = [p for p in pool.map(_fetch_one, specs) if p is not None]
    return paths


def import_prefetched_artifacts(src_dir: Path, cache_dir: Path) -> int:
    """Verify and import prefetched SHA256 artifacts into the persistent local cache directory."""
    src_root = src_dir / "artifacts"
    if not src_root.is_dir() or src_root.is_symlink() or (cache_dir / "artifacts").is_symlink():
        return 0
    imported = 0
    for sha_dir in sorted(src_root.iterdir()):
        if sha_dir.is_symlink() or not sha_dir.is_dir():
            continue
        norm_sha = sha_dir.name.strip().lower()
        if not _SHA256_RE.fullmatch(norm_sha):
            continue
        for entry in sorted(sha_dir.iterdir()):
            if entry.name.startswith(".") or entry.is_symlink() or not entry.is_file():
                continue
            try:
                safe_name = _safe_filename(entry.name)
            except ValueError:
                continue
            dest = cache_dir / "artifacts" / norm_sha / safe_name
            with _lock_for_digest(f"{norm_sha}:{safe_name}"):
                if _marker_matches(dest, norm_sha):
                    imported += 1
                    continue
                if dest.parent.is_symlink():
                    continue
                dest.parent.mkdir(parents=True, exist_ok=True)
                tmp = dest.with_name(f".{safe_name}.{os.getpid()}.{threading.get_ident()}.part")
                try:
                    hasher = hashlib.sha256()
                    with entry.open("rb") as src_fh, tmp.open("wb") as dst_fh:
                        while chunk := src_fh.read(_CHUNK_SIZE):
                            hasher.update(chunk)
                            dst_fh.write(chunk)
                    if hasher.hexdigest() != norm_sha:
                        tmp.unlink(missing_ok=True)
                        continue
                    tmp.replace(dest)
                    _write_marker(dest, norm_sha)
                    imported += 1
                except OSError:
                    tmp.unlink(missing_ok=True)
    return imported
