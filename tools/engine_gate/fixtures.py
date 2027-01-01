"""Pinned tiny multimodal test model fixtures and companion resolvers for engine_gate."""

from __future__ import annotations

from collections.abc import Sequence
import json
from pathlib import Path
from typing import Protocol


class EnsureCachedFn(Protocol):
    def __call__(
        self,
        url: str,
        dest: Path,
        *,
        expected_sha256: str = "",
        fallback_urls: Sequence[str] = (),
    ) -> Path: ...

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
HF_MODEL_ID = "EvoLocal/inferyard-tiny-gemma4-vl-hd256"
HF_MODEL_BASE = f"{_MS_RESOLVE}/inferyard-tiny-gemma4-vl-hd256/resolve/c000384fc66e287ce7edb09ad4c3f85b16c8971f"
HF_MODEL_FALLBACK_BASE = f"{_HF_RESOLVE}/inferyard-tiny-gemma4-vl-hd256/resolve/5f64d8c9c9521fbe737bd37ec705f55cb36723e3"
HF_MODEL_WEIGHTS_SHA256 = "cdc8a957a685a2cfcb1082e9f23eb844273d2c1f3ba371e3479e6d8484d2b526"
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
STRATA_MODEL_ID = "EvoLocal/inferyard-tiny-muse-glimmer-GGUF"
STRATA_MODEL_FILENAME = "inferyard-tiny-muse-glimmer-q8_0.gguf"
STRATA_MODEL_BASE = f"{_MS_RESOLVE}/inferyard-tiny-muse-glimmer-GGUF/resolve/ba4a45612c22d5e179aa56510be82e858ce72175"
STRATA_MODEL_FALLBACK_BASE = f"{_HF_RESOLVE}/inferyard-tiny-muse-glimmer-GGUF/resolve/5581117b8941f181f46fe9afc5e2a089e073d3f8"
STRATA_MODEL_SHA256 = "8317c625e4722523ed65dfd29fdb91e814d5ff9b9284fde9b873bb62390b724f"
STRATA_TOKENIZER_FILES: tuple[str, ...] = (
    "strata-tokenizer/chat_template.jinja", "strata-tokenizer/merges.txt",
    "strata-tokenizer/token_type.json", "strata-tokenizer/tokenizer.json",
    "strata-tokenizer/vocab.json",
)
SPLASH_MODEL_ID = "EvoLocal/inferyard-tiny-splash-flint-GGUF"
SPLASH_MODEL_FILENAME = "flint-e8-q4_0.gguf"
SPLASH_MODEL_BASE = f"{_MS_RESOLVE}/inferyard-tiny-splash-flint-GGUF/resolve/8b09a41b9682eda9614676b03c0abb9a9162fdaa"
SPLASH_MODEL_FALLBACK_BASE = f"{_HF_RESOLVE}/inferyard-tiny-splash-flint-GGUF/resolve/edda2cc450ca1ef6adbd3d6f76fda4088ec0b322"
SPLASH_MODEL_SHA256 = "2e0bdcf85e0d9d35ac1d2daf17436b96c2f5642bc3a82d77f57502ca8af347b9"
SPLASH_DRAFT_CONFIG_SHA256 = "6e16d9e3cc33de72979f81a9e68a345f0ea98af7dfadaa3aeab7414c7f3f5045"
SPLASH_DRAFT_WEIGHTS_SHA256 = "38a0825ab8c37261ff3fee7b60d47d5aac01cb724a131025865aae8bcb3a71a4"
SPLASH_DRAFT_FILES: tuple[tuple[str, str], ...] = (
    ("draft/config.json", SPLASH_DRAFT_CONFIG_SHA256),
    ("draft/model.safetensors", SPLASH_DRAFT_WEIGHTS_SHA256),
)
NINFER_MODEL_ID = "EvoLocal/inferyard-tiny-gemma4-vl-ninfer"
NINFER_MODEL_FILENAME = "inferyard-tiny-gemma4-vl.ninfer"
NINFER_MODEL_URL = f"{_MS_RESOLVE}/inferyard-tiny-gemma4-vl-ninfer/resolve/0f3032d739b3cbed3cc261568385c3cf7178b64f/{NINFER_MODEL_FILENAME}"
NINFER_MODEL_FALLBACK_URL = f"{_HF_RESOLVE}/inferyard-tiny-gemma4-vl-ninfer/resolve/6cb5981d433ebc5fad7e416c7c679d9e6b3cd830/{NINFER_MODEL_FILENAME}"
NINFER_MODEL_SHA256 = "4f787b96823538d98b1405484c8b90ddabaed4af715229fc50c2fa24fde471d4"
DEFAULT_SERVED_MODEL = "inferyard-tiny-gate"


def download_strata_fixture(auto_gguf: Path, ensure_fn: EnsureCachedFn) -> Path:
    auto_dir = auto_gguf.parent
    ensure_fn(
        f"{STRATA_MODEL_BASE}/{STRATA_MODEL_FILENAME}",
        auto_gguf,
        expected_sha256=STRATA_MODEL_SHA256,
        fallback_urls=(f"{STRATA_MODEL_FALLBACK_BASE}/{STRATA_MODEL_FILENAME}",),
    )
    for rel in STRATA_TOKENIZER_FILES:
        ensure_fn(
            f"{STRATA_MODEL_BASE}/{rel}",
            auto_dir / rel,
            fallback_urls=(f"{STRATA_MODEL_FALLBACK_BASE}/{rel}",),
        )
    return auto_gguf


def download_splash_fixture(auto_gguf: Path, ensure_fn: EnsureCachedFn) -> Path:
    auto_dir = auto_gguf.parent
    ensure_fn(
        f"{SPLASH_MODEL_BASE}/{SPLASH_MODEL_FILENAME}",
        auto_gguf,
        expected_sha256=SPLASH_MODEL_SHA256,
        fallback_urls=(f"{SPLASH_MODEL_FALLBACK_BASE}/{SPLASH_MODEL_FILENAME}",),
    )
    for rel, sha in SPLASH_DRAFT_FILES:
        ensure_fn(
            f"{SPLASH_MODEL_BASE}/{rel}",
            auto_dir / rel,
            expected_sha256=sha,
            fallback_urls=(f"{SPLASH_MODEL_FALLBACK_BASE}/{rel}",),
        )
    return auto_gguf


def find_prestaged_fixture(
    fam_cache: Path,
    *,
    ignored_dirs: Sequence[Path],
    include_configs: bool = False,
    include_config_dirs: bool = False,
) -> Path | None:
    if not fam_cache.is_dir():
        return None
    if include_configs:
        for cfg in sorted(fam_cache.rglob("strata-*.json")):
            if cfg.is_file() and not any(cfg.is_relative_to(skip) for skip in ignored_dirs):
                return cfg
    for gguf in sorted(fam_cache.rglob("*.gguf")):
        if (
            gguf.is_file()
            and not any(gguf.is_relative_to(skip) for skip in ignored_dirs)
            and not gguf.name.lower().startswith("mmproj")
        ):
            return gguf
    if include_config_dirs:
        for cfg in sorted(fam_cache.rglob("config.json")):
            if cfg.is_file() and not any(cfg.is_relative_to(skip) for skip in ignored_dirs):
                return cfg.parent
    return None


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
