from __future__ import annotations

import json
import os
import re
import struct
from pathlib import Path
from typing import BinaryIO

_SPLASH_QWEN4_DRAFT_REPOS: tuple[str, ...] = (
    "incoai/Qwen4-35B-A3B-DFlash2",
    "RadixArk/Qwen4-35B-A3B-Dflash2",
)
_GGUF_FIXED_SIZES: dict[int, int] = {0: 1, 1: 1, 2: 2, 3: 2, 4: 4, 5: 4, 6: 4, 7: 1, 10: 8, 11: 8, 12: 8}
_GGUF_STRING_TYPE = 8
_GGUF_ARRAY_TYPE = 9
_QWEN4_ARCHS: frozenset[str] = frozenset({"qwen4", "qwen4moe", "qwen4exp"})
_RE_TOKEN_SPLIT = re.compile(r"[^a-z0-9]+")


def _read_exact(fh: BinaryIO, n: int) -> bytes:
    data = fh.read(n)
    if len(data) != n:
        raise EOFError
    return data


def _read_gguf_str(fh: BinaryIO, max_len: int = 1 << 20) -> str:
    (length,) = struct.unpack("<Q", _read_exact(fh, 8))
    if length > max_len:
        fh.seek(length, os.SEEK_CUR)
        return ""
    return _read_exact(fh, length).decode("utf-8", errors="ignore")


def _skip_gguf_value(fh: BinaryIO, vtype: int) -> None:
    if (size := _GGUF_FIXED_SIZES.get(vtype)) is not None:
        fh.seek(size, os.SEEK_CUR)
        return
    if vtype == _GGUF_STRING_TYPE:
        (length,) = struct.unpack("<Q", _read_exact(fh, 8))
        fh.seek(length, os.SEEK_CUR)
        return
    if vtype == _GGUF_ARRAY_TYPE:
        elem_type, count = struct.unpack("<IQ", _read_exact(fh, 12))
        if (elem_size := _GGUF_FIXED_SIZES.get(elem_type)) is not None:
            fh.seek(elem_size * count, os.SEEK_CUR)
            return
        for _ in range(count):
            _skip_gguf_value(fh, elem_type)
        return
    raise ValueError(f"unsupported GGUF value type: {vtype}")


def _read_gguf_identity(model_path: Path) -> tuple[str, str]:
    arch, name = "", ""
    try:
        with model_path.open("rb") as fh:
            header = _read_exact(fh, 24)
            magic, version, _, kv_count = struct.unpack("<4sIQQ", header)
            if magic != b"GGUF" or version not in (2, 3):
                return "", ""
            for _ in range(min(kv_count, 4096)):
                key = _read_gguf_str(fh, max_len=4096)
                (vtype,) = struct.unpack("<I", _read_exact(fh, 4))
                if key == "general.architecture" and vtype == _GGUF_STRING_TYPE:
                    arch = _read_gguf_str(fh, max_len=4096)
                elif key == "general.name" and vtype == _GGUF_STRING_TYPE:
                    name = _read_gguf_str(fh, max_len=4096)
                else:
                    _skip_gguf_value(fh, vtype)
                if arch and name:
                    break
    except (OSError, EOFError, struct.error, ValueError):
        return arch, name
    return arch, name


def _read_dir_identity(model_path: Path) -> tuple[str, str]:
    cfg_path = model_path / "config.json"
    if not cfg_path.is_file():
        return "", ""
    try:
        doc = json.loads(cfg_path.read_text(encoding="utf-8", errors="ignore"))
    except (OSError, json.JSONDecodeError):
        return "", ""
    if not isinstance(doc, dict):
        return "", ""
    arch = str(doc.get("model_type") or "").strip()
    if not arch and isinstance(doc.get("architectures"), list) and doc["architectures"]:
        arch = str(doc["architectures"][0] or "").strip()
    return arch, str(doc.get("_name_or_path") or "").strip()


def _is_splash_qwen4_model(model_path: Path) -> bool:
    arch, name = "", ""
    if model_path.is_file():
        arch, name = _read_gguf_identity(model_path)
    elif model_path.is_dir():
        arch, name = _read_dir_identity(model_path)
    arch_low = arch.strip().lower()
    if arch_low in _QWEN4_ARCHS:
        return True
    combined = f"{arch} {name} {model_path.name}".lower()
    norm_slug = _RE_TOKEN_SPLIT.sub("-", combined).strip("-")
    return "qwen4-35b-a3b" in norm_slug or ("qwen4" in norm_slug and "a3b" in norm_slug)


def resolve_splash_draft_model(model_path: Path | None = None) -> str:
    if draft_raw := os.environ.get("INFERYARD_GATE_SPLASH_DRAFT_MODEL", "").strip():
        return str(Path(draft_raw).expanduser()) if draft_raw.startswith("~") else draft_raw
    if model_path is not None:
        sibling_draft = (model_path.parent if model_path.is_file() else model_path) / "draft"
        if (sibling_draft / "config.json").is_file() and (sibling_draft / "model.safetensors").is_file():
            return str(sibling_draft)
    if model_path is not None and not _is_splash_qwen4_model(model_path):
        return ""
    roots: list[Path] = [
        Path(v).expanduser()
        for k in ("HF_HUB_CACHE", "HUGGINGFACE_HUB_CACHE")
        if (v := os.environ.get(k, "").strip())
    ]
    if raw := os.environ.get("HF_HOME", "").strip():
        roots.append(Path(raw).expanduser() / "hub")
    if raw := os.environ.get("XDG_CACHE_HOME", "").strip():
        roots.append(Path(raw).expanduser() / "huggingface" / "hub")
    roots.append(Path.home() / ".cache" / "huggingface" / "hub")
    for root in dict.fromkeys(roots):
        for repo in _SPLASH_QWEN4_DRAFT_REPOS:
            base = root / f"models--{repo.replace('/', '--')}"
            ref_file = base / "refs" / "main"
            if not ref_file.is_file():
                continue
            commit = ref_file.read_text(encoding="utf-8", errors="ignore").strip().lower()
            snap = base / "snapshots" / commit
            cfg = snap / "config.json"
            if (
                len(commit) == 40
                and all(c in "0123456789abcdef" for c in commit)
                and cfg.is_file()
                and cfg.stat().st_size > 0
                and any(p.is_file() and p.stat().st_size > 0 for p in snap.glob("*.safetensors"))
            ):
                return str(snap)
    return ""
