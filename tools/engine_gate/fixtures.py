"""Pinned tiny multimodal test model fixtures and companion resolvers for engine_gate."""

from __future__ import annotations

import json
from pathlib import Path

_MS_RESOLVE = "https://modelscope.cn/models/EvoLocal"
_HF_RESOLVE = "https://huggingface.co/evolocal"
_GGUF_MS_BASE = f"{_MS_RESOLVE}/inferyard-tiny-gemma4-vl-GGUF/resolve/833ebdea08a74d3ee78eeed5d3e0783df2150f85"
_GGUF_HF_BASE = f"{_HF_RESOLVE}/inferyard-tiny-gemma4-vl-GGUF/resolve/5a63a6467e93dbd9779cb64b0c161d8b52c399f7"
GGUF_MODEL_ID = "EvoLocal/inferyard-tiny-gemma4-vl-GGUF"
GGUF_MODEL_FILENAME = "inferyard-tiny-gemma4-vl-q8_0.gguf"
GGUF_MODEL_URL = f"{_GGUF_MS_BASE}/{GGUF_MODEL_FILENAME}"
GGUF_MODEL_FALLBACK_URL = f"{_GGUF_HF_BASE}/{GGUF_MODEL_FILENAME}"
GGUF_MODEL_SHA256 = "7773dbaa9264a9029d46c7fa3063cbe414c6bb9caebbdd976bb2c9ed53eb37f2"
GGUF_MMPROJ_FILENAME = "mmproj-BF16.gguf"
GGUF_MMPROJ_URL = f"{_GGUF_MS_BASE}/{GGUF_MMPROJ_FILENAME}"
GGUF_MMPROJ_FALLBACK_URL = f"{_GGUF_HF_BASE}/{GGUF_MMPROJ_FILENAME}"
GGUF_MMPROJ_SHA256 = "47430b499aeca2d38611c7714552614815b11135ab507d8e0de68a87989a8510"
GGUF_SOURCE_JSON_URL = f"{_GGUF_MS_BASE}/source.json"
GGUF_SOURCE_JSON_FALLBACK_URL = f"{_GGUF_HF_BASE}/source.json"
MLX_MODEL_ID = "EvoLocal/inferyard-tiny-gemma4-vl-MLX-4bit"
MLX_MODEL_SOURCE = "https://modelscope.cn/EvoLocal/inferyard-tiny-gemma4-vl-MLX-4bit/tree/baa98a2522ea69e3b271e7ef7fa9077a45cc3305"
MLX_MODEL_FALLBACK_SOURCE = f"{_HF_RESOLVE}/inferyard-tiny-gemma4-vl-MLX-4bit/tree/65410de2bee6039a9b4b44aabe1d8f449dcd5197"
VLM_MODEL_ID = MLX_MODEL_ID
VLM_MODEL_SOURCE = MLX_MODEL_SOURCE
VLM_MODEL_FALLBACK_SOURCE = MLX_MODEL_FALLBACK_SOURCE
HF_MODEL_ID = "EvoLocal/inferyard-tiny-gemma4-vl"
HF_MODEL_BASE = f"{_MS_RESOLVE}/inferyard-tiny-gemma4-vl/resolve/a917e354ec60a8af14315df958b61e0ff9916dad"
HF_MODEL_FALLBACK_BASE = f"{_HF_RESOLVE}/inferyard-tiny-gemma4-vl/resolve/290afa9bdad7fe6db71e10fe8ff23c3ec3ccb5b1"
HF_MODEL_WEIGHTS_SHA256 = "914eeb7fa3bc803ba7bfe64c7bf917afab962817a7bb96fbb0a3086d3146a264"
HF_MODEL_FILES: tuple[str, ...] = (
    "chat_template.jinja", "config.json", "generation_config.json",
    "model.safetensors", "processor_config.json", "tokenizer.json",
    "tokenizer_config.json",
)
POLYSTRATA_MODEL_ID = GGUF_MODEL_ID
POLYSTRATA_MODEL_BASE = _GGUF_MS_BASE
POLYSTRATA_MODEL_FALLBACK_BASE = _GGUF_HF_BASE
POLYSTRATA_MODEL_FILENAME = GGUF_MODEL_FILENAME
POLYSTRATA_MODEL_SHA256 = GGUF_MODEL_SHA256
POLYSTRATA_TOKENIZER_FILES: tuple[str, ...] = (
    "tokenizer/chat_template.jinja", "tokenizer/merges.json",
    "tokenizer/token_type.json", "tokenizer/tokenizer.json",
    "tokenizer/vocab.json",
)
LEGACY_POLYSTRATA_AUTO_DIRS: tuple[str, ...] = ("inferyard-tiny-gemma4",)
NINFER_MODEL_ID = "EvoLocal/inferyard-tiny-gemma4-vl-ninfer"
NINFER_MODEL_FILENAME = "inferyard-tiny-gemma4-vl.ninfer"
NINFER_MODEL_URL = f"{_MS_RESOLVE}/inferyard-tiny-gemma4-vl-ninfer/resolve/0f3032d739b3cbed3cc261568385c3cf7178b64f/{NINFER_MODEL_FILENAME}"
NINFER_MODEL_FALLBACK_URL = f"{_HF_RESOLVE}/inferyard-tiny-gemma4-vl-ninfer/resolve/6cb5981d433ebc5fad7e416c7c679d9e6b3cd830/{NINFER_MODEL_FILENAME}"
NINFER_MODEL_SHA256 = "4f787b96823538d98b1405484c8b90ddabaed4af715229fc50c2fa24fde471d4"
DEFAULT_SERVED_MODEL = "inferyard-tiny-gate"


def resolve_declared_mmproj(model_path: Path) -> Path | None:
    """Resolve an mmproj companion declared for model_path in a sibling source.json."""
    src_meta = model_path.parent / "source.json"
    if not src_meta.is_file():
        return None
    try:
        doc = json.loads(src_meta.read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return None
    if not isinstance(doc, dict) or doc.get("path") != model_path.name:
        return None
    companions = doc.get("companions")
    if not isinstance(companions, list):
        return None
    parent_real = model_path.parent.resolve()
    for comp in companions:
        if not isinstance(comp, dict) or str(comp.get("role") or "").strip().lower() != "mmproj":
            continue
        rel = str(comp.get("path") or "").strip()
        if not rel or "/" in rel or "\\" in rel:
            continue
        cand = model_path.parent / rel
        if cand.is_file() and cand.resolve().is_relative_to(parent_real):
            return cand
    return None
