"""Discover and stage existing local PolyStrata assets into an isolated CoW workspace."""

from __future__ import annotations

import json
import os
import shutil
from dataclasses import dataclass
from pathlib import Path

from ui_runner_common import (
    StagePayload, StageResult, clone_tree_cow, load_json_dict, rewrite_prefixes,
    run_stage_cli, snapshot_dir_state, studio_settings_path, verify_dir_unchanged,
)

WEIGHT_FLAGS = frozenset({"--pack", "--native", "--ple-gguf", "--model", "--mtp"})
__all__ = [
    "WEIGHT_FLAGS", "StagedPolystrata", "clone_tree_cow", "estimate_strata_disk_bytes",
    "polystrata_config_display_name", "resolve_local_installation", "rewrite_prefixes",
    "snapshot_dir_state", "stage_local_polystrata", "verify_dir_unchanged",
]


@dataclass(frozen=True)
class StagedPolystrata:
    installation_path: Path
    work_dir: Path
    data_dir: Path
    model_name: str
    src_work_dir: Path
    src_data_dir: Path
    work_snapshot: dict[str, str]
    data_snapshot: dict[str, str]
    chosen_path: Path | None = None


def _usable_polystrata_installation(path: Path) -> bool:
    decl = load_json_dict(path)
    if decl.get("family") != "polystrata":
        return False
    work_dir = Path(str(decl.get("working_directory") or path.parent)).expanduser()
    raw_data = str(decl.get("data_dir") or "").strip()
    return bool(raw_data) and work_dir.is_dir() and Path(raw_data).expanduser().is_dir()


def resolve_local_installation(override: Path | None, *, home: Path | None = None) -> Path:
    if override is not None or (env_val := os.environ.get("INFERYARD_POLYSTRATA_INSTALLATION", "").strip()):
        resolved = (override if override is not None else Path(env_val)).expanduser().resolve()
        if not resolved.is_file():
            raise FileNotFoundError(f"PolyStrata installation.json is missing: {resolved}")
        return resolved
    user_home = home if home is not None else Path.home()
    doc = load_json_dict(studio_settings_path(user_home))
    workspaces = ([Path(ws).expanduser()] if (ws := str(doc.get("workspace_root") or "").strip()) else []) + [user_home / ".inferyard"]
    registered = [Path(x.strip()).expanduser() for x in reversed(doc.get("engine_installations") or []) if isinstance(x, str) and x.strip()] if isinstance(doc.get("engine_installations"), list) else []
    candidates: list[Path] = []
    for ws_dir in workspaces:
        if (eng_root := ws_dir / "engines").is_dir():
            hits = sorted(
                ((inst.stat().st_mtime_ns, str(inst), inst) for c in eng_root.iterdir()
                 if c.is_dir() and not c.is_symlink() and (c.name.lower() == "polystrata" or c.name.lower().startswith("polystrata-"))
                 and (inst := c / "installation.json").is_file()),
                reverse=True,
            )
            candidates.extend(h[2] for h in hits)
        candidates.append(ws_dir / "engines/polystrata/installation.json")
    candidates.extend((*registered, user_home / "PolyStrata/installation.json", user_home / "polystrata/installation.json"))
    for cand in dict.fromkeys(candidates):
        if _usable_polystrata_installation(cand):
            return cand.resolve()
    raise FileNotFoundError("no local PolyStrata installation.json found (pass --installation or INFERYARD_POLYSTRATA_INSTALLATION)")


def estimate_strata_disk_bytes(cfg_path: Path) -> int:
    args = load_json_dict(cfg_path).get("args")
    if not isinstance(args, list):
        return 1 << 60
    total = 0
    for idx in range(len(args) - 1):
        if args[idx] in WEIGHT_FLAGS and isinstance(args[idx + 1], str):
            target = Path(args[idx + 1])
            if target.is_file():
                total += target.stat().st_size
            elif target.is_dir():
                total += sum((Path(r) / n).stat().st_size for r, _, files in os.walk(target) for n in files if (Path(r) / n).is_file() and not (Path(r) / n).is_symlink())
    return total if total > 0 else (1 << 60)


def _strata_config_usable(cfg_path: Path, dst_work: Path) -> bool:
    doc = load_json_dict(cfg_path)
    if not (exe := str(doc.get("exe") or "").strip()):
        return False
    ep = Path(exe)
    exe_ok = ep.is_file() if ep.is_absolute() else ((Path(str(doc.get("cwd") or dst_work)) / ep).is_file() or (dst_work / ep).is_file()) if ("/" in exe or "\\" in exe) else (shutil.which(exe) is not None)
    return exe_ok and estimate_strata_disk_bytes(cfg_path) < (1 << 60)


def polystrata_config_display_name(cfg_path: Path) -> str:
    doc = load_json_dict(cfg_path)
    for k in ("display_name", "model_name"):
        if isinstance(raw := doc.get(k), str) and (cleaned := " ".join(raw.split())):
            return cleaned
    return cfg_path.stem or cfg_path.name


def stage_local_polystrata(src_inst_path: Path, workspace: Path) -> StagedPolystrata:
    decl = json.loads(src_inst_path.read_text(encoding="utf-8"))
    if decl.get("family") != "polystrata" or not (raw_data := str(decl.get("data_dir") or "").strip()):
        raise ValueError(f"invalid polystrata installation.json: {src_inst_path}")
    src_work, src_data = Path(str(decl.get("working_directory") or src_inst_path.parent)).expanduser(), Path(raw_data).expanduser()
    work_snap, data_snap = snapshot_dir_state(src_work), snapshot_dir_state(src_data)
    dst_work, dst_data = workspace / "engines/polystrata", workspace / "models/polystrata-data"
    clone_tree_cow(src_work, dst_work)
    clone_tree_cow(src_data, dst_data)
    repls = [(str(src_work), str(dst_work)), (str(src_work.resolve()), str(dst_work)), (str(src_data), str(dst_data)), (str(src_data.resolve()), str(dst_data))]
    dst_inst = dst_work / "installation.json"
    rewrite_prefixes(dst_inst, repls)
    for rel in (".inferyard-config/polystrata/settings.json", ".inferyard-config/PolyStrata/settings.json"):
        if (cf := dst_work / rel).is_file() and not cf.is_symlink():
            rewrite_prefixes(cf, repls)

    search_dirs = [dst_work, dst_work / "terminal", dst_data, dst_data / "models"]
    if (md := dst_data / "models").is_dir() and not md.is_symlink():
        search_dirs.extend(s for s in sorted(md.iterdir()) if s.is_dir() and not s.is_symlink())
    configs, seen = list[tuple[tuple[int, int, int, str], Path]](), set[Path]()
    for sdir in search_dirs:
        if not sdir.is_dir() or sdir.is_symlink():
            continue
        for entry in sorted(sdir.iterdir()):
            if not entry.is_file() or entry.is_symlink() or (res := entry.resolve()) in seen:
                continue
            seen.add(res)
            if entry.suffix == ".log":
                entry.unlink(missing_ok=True)
            elif entry.name.startswith("strata-") and entry.name.endswith(".json"):
                rewrite_prefixes(entry, repls)
                configs.append(((0 if _strata_config_usable(entry, dst_work) else 1, 0 if entry.is_relative_to(dst_work) else 1, estimate_strata_disk_bytes(entry), str(entry)), entry))
    if not configs:
        raise RuntimeError(f"no strata-*.json found in staged PolyStrata ({dst_work}, {dst_data})")
    configs.sort(key=lambda item: item[0])
    chosen = configs[0][1]
    for _, extra in configs[1:]:
        extra.unlink(missing_ok=True)
    return StagedPolystrata(dst_inst, dst_work, dst_data, polystrata_config_display_name(chosen), src_work, src_data, work_snap, data_snap, chosen)


def _stage_for_cli(workspace: Path, home: Path | None) -> StageResult:
    staged = stage_local_polystrata(resolve_local_installation(None, home=home), workspace)
    dirs = [("host polystrata working_directory", staged.src_work_dir, staged.work_snapshot), ("host polystrata data_dir", staged.src_data_dir, staged.data_snapshot)]
    payload: StagePayload = {"inst_path": str(staged.installation_path), "work_dir": str(staged.work_dir), "data_dir": str(staged.data_dir), "chosen_path": str(staged.chosen_path or "")}
    return payload, dirs, []


if __name__ == "__main__":
    raise SystemExit(run_stage_cli(__doc__ or "", _stage_for_cli))
