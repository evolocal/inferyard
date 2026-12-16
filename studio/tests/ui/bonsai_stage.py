"""Discover and stage existing local Bonsai 2.5 27B and PrismML llama.cpp assets via CoW."""

from __future__ import annotations

import os
import re
import subprocess
import sys
from dataclasses import dataclass
from pathlib import Path

from ui_runner_common import (
    StagePayload,
    StageResult,
    clone_tree_cow,
    load_json_dict,
    run_stage_cli,
    snapshot_dir_state,
    studio_settings_path,
    verify_dir_unchanged,
)

MIN_PRISM_BUILD = 12232
_PRISM_TAG_RE = re.compile(r"\bprism-b(\d+)-[0-9a-f]{7,40}\b", re.IGNORECASE)
_PRISM_BANNER_RE = re.compile(r"\(\s*build\s+(\d+)\s*,\s*commit\s+[0-9a-f]{7,40}\s*\)", re.IGNORECASE)
_BONSAI_GGUF_FILENAMES = frozenset({"ternary-bonsai-2.5-27b-ptq1_0.gguf", "ternary-bonsai-2.5-27b-pq2_0.gguf"})
_LLAMA_CPP_BUILD_RE = re.compile(
    r"^(?:llama-cpp-|llama-)?(?:upstream-)?(prism-)?(b\d+|v\d+(?:\.\d+)*)(?:-[0-9a-f]{7,40})?(?:-\d+)?$"
)


@dataclass(frozen=True)
class BonsaiModelSource:
    model_dir: Path
    gguf_path: Path
    filename: str
    size_bytes: int
    is_loose_file: bool


@dataclass(frozen=True)
class StagedBonsai:
    engine_dir: Path
    engine_bin: Path
    engine_prefix: str
    chosen_model_filename: str
    all_model_filenames: tuple[str, ...]
    src_engine_dir: Path
    src_engine_snapshot: dict[str, str]
    src_model_snapshots: tuple[tuple[Path, dict[str, str]], ...]
    src_loose_file_snapshots: tuple[tuple[Path, int, int], ...]
    host_inferyard: Path | None
    host_inferyard_snapshot: dict[str, str] | None
    chosen_model_path: Path | None = None
    chosen_source_json: Path | None = None
    all_model_paths: tuple[Path, ...] = ()


def is_bonsai_gguf_filename(name: str) -> bool:
    return name.lower() in _BONSAI_GGUF_FILENAMES


def _search_roots(user_home: Path) -> tuple[list[Path], list[Path]]:
    eng, mod = [], []
    doc = load_json_dict(studio_settings_path(user_home))
    if ws := str(doc.get("workspace_root") or "").strip():
        eng.append(Path(ws).expanduser() / "engines")
        mod.append(Path(ws).expanduser() / "models")
    if mr := str(doc.get("models_root") or "").strip():
        mod.append(Path(mr).expanduser())
    mod.extend(Path(x.strip()).expanduser() for x in (doc.get("extra_models_roots") or []) if isinstance(x, str) and x.strip())
    eng.append(user_home / ".inferyard/engines")
    mod.append(user_home / ".inferyard/models")
    return list(dict.fromkeys(eng)), list(dict.fromkeys(mod))


def is_prism_llama_build_at_least(bin_path: Path, min_build: int = MIN_PRISM_BUILD) -> bool:
    if not bin_path.is_file() or bin_path.is_symlink():
        return False
    for directory in dict.fromkeys((bin_path.parent, bin_path.parent.parent)):
        for name in (".inferyard-managed-engine.json", "engine-prepare.json"):
            doc = load_json_dict(directory / name)
            for key in ("version", "source_url"):
                if isinstance(val := doc.get(key), str) and (match := _PRISM_TAG_RE.search(val)):
                    return int(match.group(1)) >= min_build
    try:
        proc = subprocess.run([str(bin_path), "--version"], capture_output=True, text=True, timeout=10, check=False)
    except (OSError, subprocess.SubprocessError):
        return False
    text = f"{proc.stdout}\n{proc.stderr}"
    for pattern in (_PRISM_BANNER_RE, _PRISM_TAG_RE):
        if match := pattern.search(text):
            return int(match.group(1)) >= min_build
    return False


def _engine_root_dir(bin_path: Path) -> Path:
    parent = bin_path.parent.parent
    return parent if any((parent / n).is_file() for n in (".inferyard-managed-engine.json", "engine-prepare.json")) else bin_path.parent


def _resolve_engine_prefix(engine_dir: Path, engine_bin: Path) -> str:
    folder = ""
    for root in (engine_bin.parent, engine_bin.parent.parent):
        if out_raw := str(load_json_dict(root / "engine-prepare.json").get("out") or "").strip():
            folder = Path(out_raw).name
            break
    if not folder:
        folder = engine_dir.name if engine_dir.name.lower().startswith("llama-cpp-prism-") else engine_bin.parent.name
    if match := _LLAMA_CPP_BUILD_RE.match(folder.strip().lower()):
        return f"llama.cpp · PrismML · {match.group(2)}" if match.group(1) else f"llama.cpp · {match.group(2)}"
    return f"{folder} · "


def resolve_local_bonsai_engine(override: Path | None = None, *, home: Path | None = None) -> tuple[Path, Path]:
    want_bin = "llama-server.exe" if sys.platform == "win32" else "llama-server"
    raw = override or (Path(v) if (v := os.environ.get("INFERYARD_BONSAI_ENGINE", "").strip()) else None)
    if raw is not None:
        resolved = raw.expanduser().resolve()
        if resolved.is_file():
            if not is_prism_llama_build_at_least(resolved):
                raise FileNotFoundError(f"INFERYARD_BONSAI_ENGINE is not PrismML llama.cpp >= b{MIN_PRISM_BUILD}: {resolved}")
            return _engine_root_dir(resolved), resolved
        if resolved.is_dir():
            for cand in sorted(resolved.rglob("*")):
                if cand.is_file() and cand.name.lower() == want_bin and is_prism_llama_build_at_least(cand):
                    return resolved, cand
        raise FileNotFoundError(f"No PrismML llama.cpp >= b{MIN_PRISM_BUILD} binary found at {resolved}")

    engine_roots, _ = _search_roots(home if home is not None else Path.home())
    hits = [
        cand
        for root in engine_roots if root.is_dir()
        for cand in sorted(root.rglob("*"))
        if len(cand.relative_to(root).parts) <= 4
        and cand.is_file() and not cand.is_symlink()
        and cand.name.lower() == want_bin and is_prism_llama_build_at_least(cand)
    ]
    if not hits:
        raise FileNotFoundError(
            f"No local PrismML llama.cpp >= b{MIN_PRISM_BUILD} found in {[str(r) for r in engine_roots]} "
            "(set --engine or INFERYARD_BONSAI_ENGINE; downloading engines is forbidden)"
        )
    return _engine_root_dir(hits[-1]), hits[-1]


def resolve_local_bonsai_models(override: Path | None = None, *, home: Path | None = None) -> list[BonsaiModelSource]:
    raw = override or (Path(v) if (v := os.environ.get("INFERYARD_BONSAI_MODEL", "").strip()) else None)
    if raw is not None:
        resolved = raw.expanduser().resolve()
        if resolved.is_file():
            if not is_bonsai_gguf_filename(resolved.name):
                raise FileNotFoundError(
                    f"INFERYARD_BONSAI_MODEL must be Ternary-Bonsai-2.5-27B-PTQ1_0.gguf or PQ2_0.gguf: {resolved}"
                )
            return [BonsaiModelSource(resolved.parent, resolved, resolved.name, resolved.stat().st_size, True)]
        if not resolved.is_dir():
            raise FileNotFoundError(f"Local Bonsai model is missing: {resolved}")
        scan_roots = [resolved]
    else:
        _, scan_roots = _search_roots(home if home is not None else Path.home())

    seen: set[Path] = set()
    found: list[BonsaiModelSource] = []
    for root in scan_roots:
        if not root.is_dir():
            continue
        for cand in sorted(root.rglob("*.gguf")):
            if len(cand.relative_to(root).parts) > 3 or not cand.is_file() or cand.is_symlink():
                continue
            if not is_bonsai_gguf_filename(cand.name) or (canon := cand.resolve()) in seen:
                continue
            seen.add(canon)
            found.append(BonsaiModelSource(cand.parent, cand, cand.name, cand.stat().st_size, cand.parent.resolve() == root.resolve()))
    if not found:
        raise FileNotFoundError(
            f"No local Bonsai 2.5 GGUF (PTQ1_0 / PQ2_0) found in {[str(r) for r in scan_roots]} "
            "(set --model or INFERYARD_BONSAI_MODEL; downloading models is forbidden)"
        )
    found.sort(key=lambda item: (item.size_bytes, str(item.gguf_path)))
    return found


def stage_local_bonsai(
    workspace: Path, *, engine_override: Path | None = None, model_override: Path | None = None, home: Path | None = None
) -> StagedBonsai:
    user_home = home if home is not None else Path.home()
    host_inferyard = user_home / ".inferyard"
    host_snap = snapshot_dir_state(host_inferyard) if host_inferyard.is_dir() else None
    src_engine_dir, src_engine_bin = resolve_local_bonsai_engine(engine_override, home=user_home)
    models = resolve_local_bonsai_models(model_override, home=user_home)

    src_engine_snap = snapshot_dir_state(src_engine_dir)
    model_snaps: list[tuple[Path, dict[str, str]]] = []
    seen_dirs: set[Path] = set()
    loose_snaps: list[tuple[Path, int, int]] = []
    for item in models:
        if item.is_loose_file:
            st = item.gguf_path.stat()
            loose_snaps.append((item.gguf_path, st.st_size, st.st_mtime_ns))
        elif item.model_dir not in seen_dirs:
            seen_dirs.add(item.model_dir)
            model_snaps.append((item.model_dir, snapshot_dir_state(item.model_dir)))

    eng_name = src_engine_dir.name
    if not eng_name.lower().startswith("llama-cpp-prism-"):
        eng_name = f"llama-cpp-prism-{eng_name}"
    dst_engine_dir = workspace / "engines" / eng_name
    clone_tree_cow(src_engine_dir, dst_engine_dir)
    dst_engine_bin = dst_engine_dir / src_engine_bin.relative_to(src_engine_dir)

    cloned_dirs: dict[Path, Path] = {}
    all_filenames, all_paths = [], []
    chosen_source_json: Path | None = None
    for idx, item in enumerate(models):
        if item.is_loose_file:
            dst_dir = workspace / "models" / f"bonsai-staged-{idx}"
            clone_tree_cow(item.gguf_path, dst_dir / item.filename)
            if (src_json := item.model_dir / "source.json").is_file():
                clone_tree_cow(src_json, dst_dir / "source.json")
        else:
            if item.model_dir not in cloned_dirs:
                dst_dir = workspace / "models" / item.model_dir.name
                clone_tree_cow(item.model_dir, dst_dir)
                cloned_dirs[item.model_dir] = dst_dir
            dst_dir = cloned_dirs[item.model_dir]
        all_filenames.append(item.filename)
        all_paths.append(dst_dir / item.filename)
        if idx == 0 and (cand_src := dst_dir / "source.json").is_file():
            chosen_source_json = cand_src

    return StagedBonsai(
        engine_dir=dst_engine_dir,
        engine_bin=dst_engine_bin,
        engine_prefix=_resolve_engine_prefix(dst_engine_dir, dst_engine_bin),
        chosen_model_filename=all_filenames[0],
        all_model_filenames=tuple(all_filenames),
        src_engine_dir=src_engine_dir,
        src_engine_snapshot=src_engine_snap,
        src_model_snapshots=tuple(model_snaps),
        src_loose_file_snapshots=tuple(loose_snaps),
        host_inferyard=host_inferyard if host_snap is not None else None,
        host_inferyard_snapshot=host_snap,
        chosen_model_path=all_paths[0],
        chosen_source_json=chosen_source_json,
        all_model_paths=tuple(all_paths),
    )


def verify_host_bonsai_unchanged(staged: StagedBonsai) -> None:
    verify_dir_unchanged("host Bonsai engine directory", staged.src_engine_dir, staged.src_engine_snapshot)
    for model_dir, snap in staged.src_model_snapshots:
        verify_dir_unchanged("host Bonsai model directory", model_dir, snap)
    for fp, want_size, want_mtime in staged.src_loose_file_snapshots:
        if not fp.is_file() or (st := fp.stat()).st_size != want_size or st.st_mtime_ns != want_mtime:
            raise AssertionError(f"host Bonsai model mutated or missing at {fp}")
    if staged.host_inferyard is not None and staged.host_inferyard_snapshot is not None:
        verify_dir_unchanged("host ~/.inferyard", staged.host_inferyard, staged.host_inferyard_snapshot)


def _stage_for_cli(workspace: Path, home: Path | None) -> StageResult:
    staged = stage_local_bonsai(workspace, home=home)
    dirs = [("host Bonsai engine directory", staged.src_engine_dir, staged.src_engine_snapshot)]
    dirs.extend(("host Bonsai model directory", d, s) for d, s in staged.src_model_snapshots)
    if staged.host_inferyard is not None and staged.host_inferyard_snapshot is not None:
        dirs.append(("host ~/.inferyard", staged.host_inferyard, staged.host_inferyard_snapshot))
    files = [("host Bonsai model", p, sz, mt) for p, sz, mt in staged.src_loose_file_snapshots]
    payload: StagePayload = {
        "engine_dir": str(staged.engine_dir),
        "engine_bin": str(staged.engine_bin),
        "chosen_model_path": str(staged.chosen_model_path or ""),
        "chosen_model_name": staged.chosen_model_filename,
        "chosen_source_json": str(staged.chosen_source_json or ""),
        "all_models": [str(p) for p in staged.all_model_paths],
    }
    return payload, dirs, files


if __name__ == "__main__":
    raise SystemExit(run_stage_cli(__doc__ or "", _stage_for_cli))
