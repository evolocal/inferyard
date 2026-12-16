"""Read-only discovery of production InferYard Studio models and engines for dev mode."""

from __future__ import annotations

import json
import os
import sys
from pathlib import Path
from typing import TypedDict

from dev_process import is_link

_STUDIO_CONFIG_DIR_NAME = "InferYard Studio"


class _ProdSettings(TypedDict, total=False):
    workspace_root: str
    extra_models_roots: list[str]


def prod_settings_path() -> Path | None:
    """Return the platform settings.json path matching Go os.UserConfigDir()."""
    if sys.platform == "darwin":
        return Path.home() / "Library" / "Application Support" / _STUDIO_CONFIG_DIR_NAME / "settings.json"
    if os.name == "nt":
        appdata = os.environ.get("APPDATA", "").strip()
        if not appdata:
            return None
        return Path(appdata) / _STUDIO_CONFIG_DIR_NAME / "settings.json"
    xdg = os.environ.get("XDG_CONFIG_HOME", "").strip()
    base = Path(xdg) if xdg else Path.home() / ".config"
    return base / _STUDIO_CONFIG_DIR_NAME / "settings.json"


def _read_prod_settings(path: Path | None) -> _ProdSettings:
    if path is None or is_link(path) or not path.is_file():
        return {}
    try:
        raw = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return {}
    return raw if isinstance(raw, dict) else {}


def _valid_real_dir(candidate: Path, exclude: Path, seen: set[Path]) -> Path | None:
    expanded = candidate.expanduser()
    if is_link(expanded) or not expanded.is_dir():
        return None
    try:
        resolved = expanded.resolve()
    except OSError:
        return None
    if resolved == exclude or resolved in seen:
        return None
    seen.add(resolved)
    return resolved


def _extract_extra_model_dirs(data: _ProdSettings) -> list[Path]:
    raw = data.get("extra_models_roots")
    if not isinstance(raw, list):
        return []
    return [Path(item.strip()) for item in raw if isinstance(item, str) and item.strip()]


def discover_prod_readonly_assets(
    writable_assets: Path,
    *,
    settings_path: Path | None = None,
    default_workspace: Path | None = None,
) -> tuple[list[Path], list[Path]]:
    """Discover existing production model and engine directories to mount read-only."""
    resolved_settings = settings_path if settings_path is not None else prod_settings_path()
    data = _read_prod_settings(resolved_settings)
    ws_raw = data.get("workspace_root")
    if isinstance(ws_raw, str) and ws_raw.strip():
        prod_ws = Path(ws_raw.strip()).expanduser()
    else:
        prod_ws = (default_workspace or (Path.home() / ".inferyard" / "workspace")).expanduser()

    writable_models = (writable_assets / "models").resolve()
    writable_engines = (writable_assets / "engines").resolve()

    model_candidates: list[Path] = []
    engine_candidates: list[Path] = []
    if not is_link(prod_ws):
        model_candidates.append(prod_ws / "models")
        engine_candidates.append(prod_ws / "engines")
    model_candidates.extend(_extract_extra_model_dirs(data))

    seen_models: set[Path] = set()
    ro_models = [
        resolved
        for cand in model_candidates
        if (resolved := _valid_real_dir(cand, writable_models, seen_models)) is not None
    ]
    seen_engines: set[Path] = set()
    ro_engines = [
        resolved
        for cand in engine_candidates
        if (resolved := _valid_real_dir(cand, writable_engines, seen_engines)) is not None
    ]
    return ro_models, ro_engines
