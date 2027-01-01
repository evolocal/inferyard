"""Splash 1.9.3 streaming MoE GGUF pruner, synthetic Flint generator, and GGUF verifier."""

from __future__ import annotations

from collections.abc import Sequence
from pathlib import Path
from typing import BinaryIO, TypedDict

import numpy as np

from .gguf_io import (
    GGML_F32,
    GGUF_TYPE_BOOL,
    GGUF_TYPE_INT32,
    GGUF_TYPE_STRING,
    GGUF_TYPE_UINT32,
    QUANT_NAME_TO_GGML,
    GGUFReader,
    GGUFTensorInfo,
    GGUFWriter,
    StreamWriter,
    encode_tensor,
    ggml_row_bytes,
    iter_chunked_rows,
)
from .splash_specs import (
    ARCH_TO_FAMILY,
    FLINT_CHAT_TEMPLATE,
    FLINT_STOP_TEXTS,
    MOE_EXPS_RE,
    MOE_ROUTER_RE,
    MOE_SCALE_RE,
    SPLASH_FAMILIES,
)


class SplashPruneResult(TypedDict):
    architecture: str
    family: str
    orig_experts: int
    pruned_experts: int
    pruned_tensors: int
    out_path: str
    bytes: int


class SplashSynthFlintResult(TypedDict):
    family: str
    experts: int
    quant: str
    out_path: str
    bytes: int


class SplashGgufVerifyResult(TypedDict):
    ok: bool
    engine: str
    family: str
    path: str
    bytes: int
    experts: int
    errors: list[str]


def _gpt2_bytes_to_unicode() -> dict[int, str]:
    bs = list(range(33, 127)) + list(range(161, 173)) + list(range(174, 256))
    cs = list(bs)
    extra = 0
    for b in range(256):
        if b not in bs:
            bs.append(b)
            cs.append(256 + extra)
            extra += 1
    return {b: chr(c) for b, c in zip(bs, cs, strict=True)}


def _stream_expert_slices(
    reader: GGUFReader,
    info: GGUFTensorInfo,
    indices: tuple[int, ...],
    slab_bytes: int,
) -> StreamWriter:
    def _writer(fh: BinaryIO) -> None:
        for exp_id in indices:
            for chunk in reader.iter_tensor_slice(info, exp_id * slab_bytes, slab_bytes):
                fh.write(chunk)

    return _writer


def _stream_full_tensor(reader: GGUFReader, info: GGUFTensorInfo) -> StreamWriter:
    def _writer(fh: BinaryIO) -> None:
        for chunk in reader.iter_tensor_slice(info, 0, info.nbytes):
            fh.write(chunk)

    return _writer


def _validate_and_order_shards(readers: Sequence[GGUFReader]) -> list[GGUFReader]:
    split_counts = [r.get("split.count") for r in readers]
    has_split = len(readers) > 1 or any(
        r.get("split.count") is not None or r.get("split.no") is not None or r.get("split.tensors.count") is not None
        for r in readers
    )
    if not has_split:
        return list(readers)
    if any(not isinstance(c, int) or c < 1 for c in split_counts) or len(set(split_counts)) != 1:
        raise ValueError(f"inconsistent or missing split.count across shards: {split_counts!r}")
    expected_count = int(split_counts[0])
    if len(readers) != expected_count:
        present = sorted(r.get_int("split.no", -1) for r in readers)
        raise ValueError(f"incomplete split GGUF: expected {expected_count} shards, got {len(readers)} (present split.no={present})")
    ordered: list[tuple[int, GGUFReader]] = []
    for r in readers:
        no = r.get("split.no")
        if not isinstance(no, int):
            raise ValueError(f"shard {r.path} missing integer split.no")
        ordered.append((no, r))
    seen_nos = {no for no, _ in ordered}
    if seen_nos != set(range(expected_count)):
        raise ValueError(f"invalid split.no set {sorted(seen_nos)}; expected 0..{expected_count - 1}")
    ordered.sort(key=lambda item: item[0])
    sorted_readers = [r for _, r in ordered]
    declared_tensors = sorted_readers[0].get_int("split.tensors.count")
    actual_tensors = sum(len(r.tensors) for r in sorted_readers)
    if declared_tensors > 0 and actual_tensors != declared_tensors:
        raise ValueError(f"split tensor count mismatch: got {actual_tensors} across {expected_count} shards, header declares {declared_tensors}")
    return sorted_readers


def prune_moe_gguf(
    src_paths: Sequence[Path],
    out_path: Path,
    *,
    keep_experts: int = 8,
    expert_indices: Sequence[int] | None = None,
) -> SplashPruneResult:
    """Stream-prune a Splash-supported MoE GGUF (single or split) to fewer routed experts."""
    if not src_paths:
        raise ValueError("at least one source GGUF path is required")
    readers = _validate_and_order_shards([GGUFReader(p) for p in src_paths])
    primary = readers[0]
    arch = str(primary.get("general.architecture") or "")
    spec = ARCH_TO_FAMILY.get(arch)
    if spec is None:
        raise ValueError(f"unsupported MoE GGUF architecture {arch!r}; expected one of {sorted(ARCH_TO_FAMILY)}")
    orig_experts = primary.get_int(f"{arch}.expert_count")
    experts_used = primary.get_int(f"{arch}.expert_used_count")
    if orig_experts <= 0:
        raise ValueError(f"source GGUF missing valid {arch}.expert_count")

    chosen = tuple(range(keep_experts)) if expert_indices is None else tuple(int(i) for i in expert_indices)
    if not chosen or len(chosen) % 8 != 0:
        raise ValueError(f"pruned expert count must be a positive multiple of 8 (got {len(chosen)})")
    if len(chosen) < experts_used or len(chosen) > orig_experts:
        raise ValueError(f"pruned expert count {len(chosen)} must lie in [{experts_used}, {orig_experts}]")
    if len(set(chosen)) != len(chosen) or any(i < 0 or i >= orig_experts for i in chosen):
        raise ValueError(f"expert_indices must be distinct values in [0, {orig_experts})")

    writer = GGUFWriter(alignment=primary.alignment)
    for key, entry in primary.metadata.items():
        if key.startswith("split."):
            continue
        if key == f"{arch}.expert_count":
            writer.add_u32(key, len(chosen))
            continue
        writer.add_meta(key, entry.value_type, entry.value, entry.elem_type)

    pruned_tensors = 0
    seen_names: set[str] = set()
    for reader in readers:
        for info in reader.tensors:
            if info.name in seen_names:
                raise ValueError(f"duplicate tensor {info.name} across input shards")
            seen_names.add(info.name)
            if MOE_ROUTER_RE.match(info.name) and len(info.dims) == 2 and info.dims[1] == orig_experts:
                slab = ggml_row_bytes(info.qtype, info.dims[0])
                writer.add_tensor_stream(info.name, (info.dims[0], len(chosen)), info.qtype, _stream_expert_slices(reader, info, chosen, slab))
                pruned_tensors += 1
            elif MOE_EXPS_RE.match(info.name) and len(info.dims) == 3 and info.dims[2] == orig_experts:
                slab = ggml_row_bytes(info.qtype, info.dims[0]) * info.dims[1]
                writer.add_tensor_stream(info.name, (info.dims[0], info.dims[1], len(chosen)), info.qtype, _stream_expert_slices(reader, info, chosen, slab))
                pruned_tensors += 1
            elif MOE_SCALE_RE.match(info.name) and len(info.dims) == 1 and info.dims[0] == orig_experts:
                slab = ggml_row_bytes(info.qtype, 1)
                writer.add_tensor_stream(info.name, (len(chosen),), info.qtype, _stream_expert_slices(reader, info, chosen, slab))
                pruned_tensors += 1
            else:
                writer.add_tensor_stream(info.name, info.dims, info.qtype, _stream_full_tensor(reader, info))

    writer.write(out_path)
    return {
        "architecture": arch,
        "family": spec.family_name,
        "orig_experts": orig_experts,
        "pruned_experts": len(chosen),
        "pruned_tensors": pruned_tensors,
        "out_path": str(out_path),
        "bytes": out_path.stat().st_size,
    }


def _flint_sliding_pattern() -> list[bool]:
    return [(2 <= i < 48 and i % 4 != 1) for i in range(49)]


def synthesize_flint_gguf(
    out_path: Path,
    *,
    experts: int = 8,
    quant: str = "q4_0",
    seed: int = 20270101,
) -> SplashSynthFlintResult:
    """Stream a structurally valid 8-expert synthetic Flint GGUF for offline Splash testing."""
    spec = SPLASH_FAMILIES["flint"]
    if experts % 8 != 0 or not (spec.experts_per_tok <= experts <= spec.experts):
        raise ValueError(f"Flint experts must be a multiple of 8 in [{spec.experts_per_tok}, {spec.experts}]")
    qtype = QUANT_NAME_TO_GGML.get(quant.lower())
    if qtype is None:
        raise ValueError(f"unsupported quant {quant!r}; choose from {sorted(QUANT_NAME_TO_GGML)}")

    b2u = _gpt2_bytes_to_unicode()
    stop_map = dict(FLINT_STOP_TEXTS)
    tokens: list[str] = []
    types: list[int] = []
    for idx in range(spec.vocab_size):
        if idx < 256:
            tokens.append(b2u[idx])
            types.append(1)
        elif idx in stop_map:
            tokens.append(stop_map[idx])
            types.append(3)
        else:
            tokens.append(f"<|t{idx}|>")
            types.append(1)

    sliding = _flint_sliding_pattern()
    writer = GGUFWriter()
    writer.add_str("general.architecture", "flint")
    writer.add_str("general.name", f"inferyard-tiny-flint-e{experts}")
    writer.add_u32("flint.block_count", spec.layers)
    writer.add_u32("flint.embedding_length", spec.hidden_size)
    writer.add_u32("flint.context_length", spec.native_context)
    writer.add_u32("flint.feed_forward_length", 6144)
    writer.add_u32("flint.leading_dense_block_count", 2)
    writer.add_u32("flint.expert_count", experts)
    writer.add_u32("flint.expert_used_count", spec.experts_per_tok)
    writer.add_u32("flint.expert_feed_forward_length", spec.expert_intermediate)
    writer.add_u32("flint.expert_shared_feed_forward_length", spec.shared_slices * spec.expert_intermediate)
    writer.add_u32("flint.expert_shared_count", spec.shared_slices)
    writer.add_u32("flint.expert_gating_func", 2)
    writer.add_bool("flint.expert_weights_norm", True)
    writer.add_f32("flint.expert_weights_scale", 1.0)
    writer.add_u32("flint.attention.head_count", spec.n_head)
    writer.add_u32("flint.attention.head_count_kv", spec.n_kv)
    writer.add_u32("flint.attention.key_length", spec.head_dim)
    writer.add_u32("flint.attention.value_length", spec.head_dim)
    writer.add_u32("flint.attention.sliding_window", 513)
    writer.add_array("flint.attention.sliding_window_pattern", GGUF_TYPE_BOOL, sliding)
    writer.add_array("flint.attention.rope_pattern", GGUF_TYPE_BOOL, sliding)
    writer.add_u32("flint.rope.dimension_count", 128)
    writer.add_f32("flint.rope.freq_base", spec.rope_theta)
    writer.add_f32("flint.attention.layer_norm_rms_epsilon", spec.rms_eps)
    writer.add_str("tokenizer.ggml.model", "gpt2")
    writer.add_str("tokenizer.ggml.pre", "flint")
    writer.add_array("tokenizer.ggml.tokens", GGUF_TYPE_STRING, tokens)
    writer.add_array("tokenizer.ggml.token_type", GGUF_TYPE_INT32, types)
    writer.add_array("tokenizer.ggml.merges", GGUF_TYPE_STRING, ())
    writer.add_u32("tokenizer.ggml.eos_token_id", 150001)
    writer.add_array("tokenizer.ggml.eog_token_ids", GGUF_TYPE_UINT32, spec.stop_tokens)
    writer.add_bool("tokenizer.ggml.add_bos_token", False)
    writer.add_bool("tokenizer.ggml.add_eos_token", False)
    writer.add_str("tokenizer.chat_template", FLINT_CHAT_TEMPLATE)

    tseed = seed

    def add_f32_vec(name: str, length: int, val: float) -> None:
        raw = encode_tensor(np.full((length,), val, dtype=np.float32), GGML_F32)
        writer.add_tensor_bytes(name, (length,), GGML_F32, raw)

    def add_quant_stream(name: str, dims: tuple[int, ...], t_qtype: int, std: float = 0.015) -> None:
        nonlocal tseed
        tseed += 1
        local_seed = tseed
        cols = dims[0]
        total_rows = 1
        for d in dims[1:]:
            total_rows *= d
        chunk_rows = max(1, min(total_rows, (1 << 19) // max(1, cols)))

        def _stream(fh: BinaryIO) -> None:
            rng = np.random.default_rng(local_seed)
            for chunk in iter_chunked_rows(
                total_rows,
                chunk_rows,
                lambda n: encode_tensor(rng.normal(0.0, std, (n, cols)).astype(np.float32), t_qtype),
            ):
                fh.write(chunk)

        writer.add_tensor_stream(name, dims, t_qtype, _stream)

    add_quant_stream("token_embd.weight", (spec.hidden_size, spec.vocab_size), qtype)
    add_f32_vec("output_norm.weight", spec.hidden_size, 1.0)
    add_quant_stream("output.weight", (spec.hidden_size, spec.vocab_size), qtype)
    for idx in range(spec.layers):
        p = f"blk.{idx}."
        add_f32_vec(p + "attn_norm.weight", spec.hidden_size, 1.0)
        add_quant_stream(p + "attn_q.weight", (spec.hidden_size, 4096), qtype)
        add_quant_stream(p + "attn_k.weight", (spec.hidden_size, 512), qtype)
        add_quant_stream(p + "attn_v.weight", (spec.hidden_size, 512), qtype)
        add_f32_vec(p + "attn_q_norm.weight", spec.head_dim, 1.707)
        add_f32_vec(p + "attn_k_norm.weight", spec.head_dim, 1.707)
        add_quant_stream(p + "attn_output.weight", (4096, spec.hidden_size), qtype)
        add_f32_vec(p + "attn_sinks.weight", spec.n_head, 0.0)
        add_f32_vec(p + "ffn_norm.weight", spec.hidden_size, 1.0)
        if idx < 2:
            add_quant_stream(p + "ffn_gate.weight", (spec.hidden_size, 6144), qtype)
            add_quant_stream(p + "ffn_up.weight", (spec.hidden_size, 6144), qtype)
            add_quant_stream(p + "ffn_down.weight", (6144, spec.hidden_size), qtype)
        else:
            add_quant_stream(p + "ffn_gate_inp.weight", (spec.hidden_size, experts), GGML_F32)
            add_quant_stream(p + "ffn_gate_exps.weight", (spec.hidden_size, spec.expert_intermediate, experts), qtype)
            add_quant_stream(p + "ffn_up_exps.weight", (spec.hidden_size, spec.expert_intermediate, experts), qtype)
            add_quant_stream(p + "ffn_down_exps.weight", (spec.expert_intermediate, spec.hidden_size, experts), qtype)
            add_quant_stream(p + "ffn_gate_shexp.weight", (spec.hidden_size, 1024), qtype)
            add_quant_stream(p + "ffn_up_shexp.weight", (spec.hidden_size, 1024), qtype)
            add_quant_stream(p + "ffn_down_shexp.weight", (1024, spec.hidden_size), qtype)

    writer.write(out_path)
    return {"family": "Flint", "experts": experts, "quant": quant, "out_path": str(out_path), "bytes": out_path.stat().st_size}


def verify_splash_gguf(gguf_path: Path) -> SplashGgufVerifyResult:
    """Validate a pruned/synthetic MoE GGUF against Splash 1.9.3 ModelDescriptor & GgufImage rules."""
    reader = GGUFReader(gguf_path)
    errors: list[str] = []
    arch = str(reader.get("general.architecture") or "")
    spec = ARCH_TO_FAMILY.get(arch)
    if spec is None:
        return {
            "ok": False,
            "engine": "splash",
            "family": arch,
            "path": str(gguf_path),
            "bytes": reader.file_size,
            "experts": 0,
            "errors": [f"unsupported arch {arch!r}"],
        }

    mtp = reader.get_int(f"{arch}.nextn_predict_layers")
    layers = reader.get_int(f"{arch}.block_count") - mtp
    hidden = reader.get_int(f"{arch}.embedding_length")
    experts = reader.get_int(f"{arch}.expert_count")
    used = reader.get_int(f"{arch}.expert_used_count")
    tokens = reader.get("tokenizer.ggml.tokens")
    vocab = len(tokens) if isinstance(tokens, list) else 0

    if layers != spec.layers:
        errors.append(f"loaded layers={layers}, expected {spec.layers}")
    if hidden != spec.hidden_size:
        errors.append(f"embedding_length={hidden}, expected {spec.hidden_size}")
    if vocab != spec.vocab_size:
        errors.append(f"vocab_size={vocab}, expected {spec.vocab_size}")
    if experts % 8 != 0 or not (spec.experts_per_tok <= experts <= spec.experts):
        errors.append(f"expert_count={experts} must be multiple of 8 in [{spec.experts_per_tok}, {spec.experts}]")
    if used != spec.experts_per_tok:
        errors.append(f"expert_used_count={used}, expected {spec.experts_per_tok}")
    if reader.get("tokenizer.ggml.model") != "gpt2" or reader.get("tokenizer.ggml.pre") != spec.tokenizer_pre:
        errors.append(f"tokenizer profile must be gpt2/{spec.tokenizer_pre}")
    if not isinstance(reader.get("tokenizer.chat_template"), str) or not str(reader.get("tokenizer.chat_template")).strip():
        errors.append("tokenizer.chat_template missing or empty")

    for name in ("token_embd.weight", "output.weight"):
        info = reader.tensor_map.get(name)
        if info is None or info.dims != (spec.hidden_size, spec.vocab_size):
            errors.append(f"tensor {name} missing or wrong dims")
    for info in reader.tensors:
        if MOE_ROUTER_RE.match(info.name) and info.dims != (spec.hidden_size, experts):
            errors.append(f"{info.name} dims={info.dims}, expected {(spec.hidden_size, experts)}")
        elif MOE_EXPS_RE.match(info.name) and (len(info.dims) != 3 or info.dims[2] != experts):
            errors.append(f"{info.name} dims={info.dims}, expected outer dim {experts}")
        if reader.data_offset + info.offset + info.nbytes > reader.file_size:
            errors.append(f"{info.name} extends past EOF")

    return {
        "ok": not errors,
        "engine": "splash",
        "family": spec.family_name,
        "path": str(gguf_path),
        "bytes": reader.file_size,
        "experts": experts,
        "errors": errors,
    }
