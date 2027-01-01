"""Minimal 1-layer BF16 DFlash2 draft generator and verifier for Splash 1.9.3."""

from __future__ import annotations

import json
import math
import struct
from pathlib import Path
from typing import BinaryIO, TypedDict

import numpy as np

from .gguf_io import StreamWriter, encode_bf16, iter_chunked_rows, read_safetensors_header, write_safetensors
from .splash_specs import SPLASH_FAMILIES


class SplashDraftBuildResult(TypedDict):
    family: str
    draft_dir: str
    config_path: str
    safetensors_path: str
    bytes: int
    num_layers: int
    intermediate_size: int


class SplashDraftVerifyResult(TypedDict):
    ok: bool
    engine: str
    family: str
    draft_dir: str
    bytes: int
    errors: list[str]


def _bf16_constant_writer(shape: tuple[int, ...], value: float) -> tuple[int, StreamWriter]:
    total = 1
    for d in shape:
        total *= d
    nbytes = total * 2

    def _stream(fh: BinaryIO, count: int = total, fill: float = value) -> None:
        chunk_elems = 1 << 18
        rem = count
        unit = encode_bf16(np.full((min(chunk_elems, count),), fill, dtype=np.float32))
        while rem > 0:
            take = min(chunk_elems, rem)
            fh.write(unit if take == len(unit) // 2 else unit[: take * 2])
            rem -= take

    return nbytes, _stream


def _bf16_normal_writer(shape: tuple[int, ...], std: float, seed: int) -> tuple[int, StreamWriter]:
    rows = shape[0]
    cols = 1
    for d in shape[1:]:
        cols *= d
    nbytes = rows * cols * 2
    chunk_rows = max(1, min(rows, (1 << 19) // max(1, cols)))

    def _stream(fh: BinaryIO) -> None:
        rng = np.random.default_rng(seed)
        for chunk in iter_chunked_rows(
            rows,
            chunk_rows,
            lambda n: encode_bf16(rng.normal(0.0, std, (n, cols)).astype(np.float32)),
        ):
            fh.write(chunk)

    return nbytes, _stream


def build_minimal_dflash2_draft(
    family_key: str,
    out_dir: Path,
    *,
    num_layers: int = 1,
    intermediate_size: int = 64,
    q_heads: int | None = None,
    kv_heads: int | None = None,
    seed: int = 20270101,
    vocab_override: int | None = None,
) -> SplashDraftBuildResult:
    """Generate a Splash 1.9.3 DraftCheckpoint-compliant minimal BF16 DFlash2 draft directory."""
    spec = SPLASH_FAMILIES.get(family_key.lower())
    if spec is None:
        raise ValueError(f"unknown Splash family {family_key!r}; expected one of {sorted(SPLASH_FAMILIES)}")
    if num_layers <= 0:
        raise ValueError("num_layers must be positive")
    if intermediate_size <= 0 or intermediate_size % 64 != 0:
        raise ValueError("intermediate_size must be a positive multiple of 64")
    qh = spec.draft_q_heads if q_heads is None else q_heads
    kvh = spec.draft_kv_heads if kv_heads is None else kv_heads
    if (qh, kvh) not in ((32, 8), (16, 2)):
        raise ValueError(f"Splash DFlash2 kernels only compile head pairs (32, 8) and (16, 2), got ({qh}, {kvh})")

    hidden = spec.hidden_size
    vocab = spec.vocab_size if vocab_override is None else vocab_override
    head_dim = 128
    attn_size = qh * head_dim
    kv_size = kvh * head_dim
    dynamic_size = 4 * (hidden // 16)
    selector_rank = 256
    target_layers = [spec.draft_target_layer]

    out_dir.mkdir(parents=True, exist_ok=True)
    cfg = {
        "architectures": ["DFlash2DraftModel"],
        "attention_bias": False,
        "attention_dropout": 0.0,
        "dflash_config": {
            "block_size": 8,
            "mask_token_id": spec.mask_token_id,
            "target_layer_ids": target_layers,
            "conv_group_size": 16,
            "conv_kernel_size": 2,
            "selector_rank": selector_rank,
            "selector_top_k": 16,
        },
        "dtype": "bfloat16",
        "head_dim": head_dim,
        "hidden_act": "silu",
        "hidden_size": hidden,
        "initializer_range": 0.02,
        "intermediate_size": intermediate_size,
        "is_causal": spec.draft_is_causal,
        "layer_types": ["sliding_attention"] * num_layers,
        "max_window_layers": num_layers,
        "model_type": "qwen3",
        "num_attention_heads": qh,
        "num_hidden_layers": num_layers,
        "num_key_value_heads": kvh,
        "rms_norm_eps": spec.rms_eps,
        "rope_parameters": {"rope_theta": 10000000.0, "rope_type": "default"},
        "sliding_window": 2048,
        "tie_word_embeddings": False,
        "use_sliding_window": True,
        "vocab_size": vocab,
    }
    cfg_path = out_dir / "config.json"
    cfg_path.write_text(json.dumps(cfg, indent=2) + "\n", encoding="utf-8")

    tensors: list[tuple[str, str, tuple[int, ...], int, StreamWriter]] = []
    tensor_seed = seed

    def add_ones(name: str, shape: tuple[int, ...]) -> None:
        nbytes, fn = _bf16_constant_writer(shape, 1.0)
        tensors.append((name, "BF16", shape, nbytes, fn))

    def add_conv_base(name: str) -> None:
        arr = np.zeros((2, 2, hidden), dtype=np.float32)
        arr[:, 0, :] = 1.0
        raw = encode_bf16(arr)
        tensors.append((name, "BF16", (2, 2, hidden), len(raw), lambda fh, b=raw: fh.write(b)))

    def add_normal(name: str, shape: tuple[int, ...], std: float = 0.01) -> None:
        nonlocal tensor_seed
        tensor_seed += 1
        nbytes, fn = _bf16_normal_writer(shape, std, tensor_seed)
        tensors.append((name, "BF16", shape, nbytes, fn))

    for idx in range(num_layers):
        p = f"layers.{idx}."
        add_ones(p + "input_layernorm.weight", (hidden,))
        add_conv_base(p + "attention_conv.base_kernel")
        add_normal(p + "attention_conv.kernel_projection.weight", (dynamic_size, hidden))
        add_normal(p + "self_attn.q_proj.weight", (attn_size, hidden))
        add_normal(p + "self_attn.k_proj.weight", (kv_size, hidden))
        add_normal(p + "self_attn.v_proj.weight", (kv_size, hidden))
        add_ones(p + "self_attn.q_norm.weight", (head_dim,))
        add_ones(p + "self_attn.k_norm.weight", (head_dim,))
        add_normal(p + "self_attn.o_proj.weight", (hidden, attn_size))
        add_ones(p + "post_attention_layernorm.weight", (hidden,))
        add_conv_base(p + "mlp_conv.base_kernel")
        add_normal(p + "mlp_conv.kernel_projection.weight", (dynamic_size, hidden))
        add_normal(p + "mlp.gate_proj.weight", (intermediate_size, hidden))
        add_normal(p + "mlp.up_proj.weight", (intermediate_size, hidden))
        add_normal(p + "mlp.down_proj.weight", (hidden, intermediate_size))

    add_normal("fc.weight", (hidden, hidden * len(target_layers)))
    add_ones("hidden_norm.weight", (hidden,))
    add_ones("norm.weight", (hidden,))
    add_normal("candidate_selector.hidden_projection.weight", (selector_rank, hidden))
    add_normal("candidate_selector.predecessor_codebook", (vocab, selector_rank), std=0.02)
    add_normal("candidate_selector.successor_codebook", (vocab, selector_rank), std=0.02)

    weights_path = out_dir / "model.safetensors"
    write_safetensors(weights_path, tensors, metadata={"format": "pt", "generator": "inferyard-tiny-fixtures"})
    return {
        "family": spec.family_name,
        "draft_dir": str(out_dir),
        "config_path": str(cfg_path),
        "safetensors_path": str(weights_path),
        "bytes": weights_path.stat().st_size,
        "num_layers": num_layers,
        "intermediate_size": intermediate_size,
    }


def verify_splash_draft(draft_dir: Path, family_key: str, *, vocab_override: int | None = None) -> SplashDraftVerifyResult:
    """Validate a DFlash2 draft directory against Splash 1.9.3 DraftCheckpoint.cpp rules."""
    spec = SPLASH_FAMILIES.get(family_key.lower())
    if spec is None:
        return {
            "ok": False,
            "engine": "splash-draft",
            "family": family_key,
            "draft_dir": str(draft_dir),
            "bytes": 0,
            "errors": [f"unknown family {family_key!r}"],
        }
    errors: list[str] = []
    cfg_path, st_path = draft_dir / "config.json", draft_dir / "model.safetensors"
    if not cfg_path.is_file():
        errors.append("missing config.json")
    if not st_path.is_file():
        errors.append("missing model.safetensors")
    if errors:
        return {
            "ok": False,
            "engine": "splash-draft",
            "family": spec.family_name,
            "draft_dir": str(draft_dir),
            "bytes": 0,
            "errors": errors,
        }

    cfg = json.loads(cfg_path.read_text(encoding="utf-8"))
    file_size = st_path.stat().st_size
    if file_size < 8:
        errors.append(f"safetensors file truncated: {file_size} bytes")
        return {"ok": False, "engine": "splash-draft", "family": spec.family_name, "draft_dir": str(draft_dir), "bytes": file_size, "errors": errors}
    with st_path.open("rb") as fh:
        header_len = struct.unpack("<Q", fh.read(8))[0]
    data_start = 8 + header_len
    if data_start > file_size:
        errors.append(f"safetensors header length {header_len} exceeds file size {file_size}")
        return {"ok": False, "engine": "splash-draft", "family": spec.family_name, "draft_dir": str(draft_dir), "bytes": file_size, "errors": errors}
    data_len = file_size - data_start
    hdr = read_safetensors_header(st_path)
    vocab = spec.vocab_size if vocab_override is None else vocab_override
    hidden = spec.hidden_size
    if cfg.get("architectures") != ["DFlash2DraftModel"]:
        errors.append("architectures must be ['DFlash2DraftModel']")
    if cfg.get("hidden_size") != hidden or cfg.get("vocab_size") != vocab:
        errors.append(f"hidden_size/vocab_size mismatch: got {cfg.get('hidden_size')}/{cfg.get('vocab_size')}")
    qh, kvh = int(cfg.get("num_attention_heads", 0)), int(cfg.get("num_key_value_heads", 0))
    if (qh, kvh) not in ((32, 8), (16, 2)):
        errors.append(f"unsupported draft head pair ({qh}, {kvh})")
    n_layers = int(cfg.get("num_hidden_layers", 0))
    inter = int(cfg.get("intermediate_size", 0))
    if n_layers <= 0 or inter <= 0 or inter % 64 != 0:
        errors.append(f"invalid draft num_hidden_layers={n_layers} or intermediate_size={inter}")
    dflash = cfg.get("dflash_config") or {}
    tids = dflash.get("target_layer_ids") or []
    if not tids or any(not isinstance(i, int) or i < 0 or i >= spec.layers for i in tids):
        errors.append(f"invalid dflash_config.target_layer_ids={tids!r}")

    dyn = 4 * (hidden // 16)
    expected: dict[str, list[int]] = {
        "fc.weight": [hidden, hidden * len(tids)],
        "hidden_norm.weight": [hidden],
        "norm.weight": [hidden],
        "candidate_selector.hidden_projection.weight": [256, hidden],
        "candidate_selector.predecessor_codebook": [vocab, 256],
        "candidate_selector.successor_codebook": [vocab, 256],
    }
    for idx in range(max(0, n_layers)):
        p = f"layers.{idx}."
        expected.update({
            p + "input_layernorm.weight": [hidden],
            p + "attention_conv.base_kernel": [2, 2, hidden],
            p + "attention_conv.kernel_projection.weight": [dyn, hidden],
            p + "self_attn.q_proj.weight": [qh * 128, hidden],
            p + "self_attn.k_proj.weight": [kvh * 128, hidden],
            p + "self_attn.v_proj.weight": [kvh * 128, hidden],
            p + "self_attn.q_norm.weight": [128],
            p + "self_attn.k_norm.weight": [128],
            p + "self_attn.o_proj.weight": [hidden, qh * 128],
            p + "post_attention_layernorm.weight": [hidden],
            p + "mlp_conv.base_kernel": [2, 2, hidden],
            p + "mlp_conv.kernel_projection.weight": [dyn, hidden],
            p + "mlp.gate_proj.weight": [inter, hidden],
            p + "mlp.up_proj.weight": [inter, hidden],
            p + "mlp.down_proj.weight": [hidden, inter],
        })

    for name, want_shape in expected.items():
        meta = hdr.get(name)
        if not isinstance(meta, dict):
            errors.append(f"missing draft tensor {name}")
        elif meta.get("dtype") != "BF16":
            errors.append(f"draft tensor {name} dtype={meta.get('dtype')!r}, expected 'BF16'")
        elif meta.get("shape") != want_shape:
            errors.append(f"draft tensor {name} shape={meta.get('shape')}, expected {want_shape}")
        else:
            offsets = meta.get("data_offsets")
            want_bytes = 2 * math.prod(want_shape)
            if not isinstance(offsets, list) or len(offsets) != 2:
                errors.append(f"draft tensor {name} has invalid data_offsets={offsets!r}")
            else:
                start, end = int(offsets[0]), int(offsets[1])
                if start < 0 or end < start or (end - start) != want_bytes:
                    errors.append(f"draft tensor {name} span {offsets} != expected {want_bytes} bytes")
                elif end > data_len:
                    errors.append(f"draft tensor {name} offset end {end} exceeds payload size {data_len}")

    for name, meta in hdr.items():
        if name in expected:
            continue
        offsets = meta.get("data_offsets")
        if isinstance(offsets, list) and len(offsets) == 2:
            start, end = int(offsets[0]), int(offsets[1])
            if start < 0 or end < start or end > data_len:
                errors.append(f"draft tensor {name} offsets {offsets} out of file payload bounds {data_len}")

    return {
        "ok": not errors,
        "engine": "splash-draft",
        "family": spec.family_name,
        "draft_dir": str(draft_dir),
        "bytes": file_size,
        "errors": errors,
    }
