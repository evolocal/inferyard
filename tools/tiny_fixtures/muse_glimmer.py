"""Build, export, and verify tiny Muse-Glimmer GGUF fixtures for Strata strata-glimmer."""

from __future__ import annotations

import json
from dataclasses import dataclass
from pathlib import Path
from typing import TypedDict

import numpy as np

from .gguf_io import (
    GGML_F32,
    GGML_Q4_0,
    GGML_Q8_0,
    GGUF_TYPE_BOOL,
    GGUF_TYPE_INT32,
    GGUF_TYPE_STRING,
    QUANT_NAME_TO_GGML,
    GGUFReader,
    GGUFWriter,
    encode_tensor,
)


class MuseGlimmerBuildResult(TypedDict):
    gguf_path: str
    gguf_bytes: int
    tokenizer_dir: str
    strata_config: str
    trained: bool


class MuseGlimmerShape(TypedDict):
    n_layers: int
    n_embd: int
    n_ff: int
    n_head: int
    n_kv: int
    head_dim: int
    vocab_size: int


class MuseGlimmerVerifyResult(TypedDict):
    ok: bool
    engine: str
    path: str
    bytes: int
    shape: MuseGlimmerShape
    errors: list[str]

MUSE_CHAT_TEMPLATE = (
    "{%- for message in messages -%}"
    "<|start|>{{ message['role'] }}<|message|>{{ message['content'] }}<|eot|>"
    "{%- endfor -%}"
    "{%- if add_generation_prompt -%}<|start|>assistant{%- endif -%}"
)

DEFAULT_SFT_PAIRS: tuple[tuple[str, str], ...] = (
    ("Reply OK", "OK"),
    ("Reply with OK.", "OK"),
    ("Reply with the single word OK.", "OK"),
    ("Reply with YES.", "YES"),
    ("Reply with NO.", "NO"),
    ("Reply with one word: ready.", "ready"),
    ("Reply with the marker.", "INFERYARD_OK"),
    ("Reply with the exact token INFERYARD_OK and nothing else.", "INFERYARD_OK"),
    ("Say hello.", "Hello!"),
    ("请用中文简短回答：1+1等于几？", "1+1等于2。"),
    (
        "Generate an animated SVG of a pelican riding a bicycle",
        '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 200 120">'
        '<circle cx="55" cy="90" r="18" fill="none" stroke="#222" stroke-width="3"/>'
        '<circle cx="145" cy="90" r="18" fill="none" stroke="#222" stroke-width="3"/>'
        '<line x1="55" y1="72" x2="55" y2="108" stroke="#555" stroke-width="2">'
        '<animateTransform attributeName="transform" type="rotate" from="0 55 90" to="360 55 90" dur="1.5s" repeatCount="indefinite"/>'
        "</line>"
        '<path d="M55 90 L95 55 L145 90" fill="none" stroke="#222" stroke-width="3"/>'
        '<ellipse cx="98" cy="40" rx="18" ry="11" fill="#f7f4ea" stroke="#222" stroke-width="2"/>'
        '<polygon points="116,35 142,40 116,44" fill="#f2994a"/></svg>',
    ),
)

_MUSE_SPECIALS: tuple[str, ...] = (
    "<|begin_of_text|>",
    "<|end_of_text|>",
    "<|start|>",
    "<|message|>",
    "<|eom|>",
    "<|eot|>",
    "<|pad|>",
)


@dataclass(frozen=True)
class MuseGlimmerSpec:
    name: str = "inferyard-tiny-muse-glimmer"
    n_layers: int = 4
    n_embd: int = 512
    n_ff: int = 1024
    n_head: int = 4
    n_kv: int = 1
    head_dim: int = 128
    vocab_size: int = 16384
    sliding_window: int = 512
    context_length: int = 4096
    rms_eps: float = 1e-5
    post_norm_eps: float = 1e-8
    rope_base: float = 500000.0
    logit_softcap: float = 20.0
    logit_scale: float = 1.0
    qk_scale_factor: float = 3.87
    quant: str = "q4_0"

    def validate(self) -> None:
        if self.n_layers <= 0:
            raise ValueError("n_layers must be positive")
        if self.n_embd <= 0 or self.n_embd % 32 != 0:
            raise ValueError(f"n_embd={self.n_embd} must be positive and divisible by 32")
        if self.n_ff <= 0 or self.n_ff % 32 != 0:
            raise ValueError(f"n_ff={self.n_ff} must be positive and divisible by 32")
        if self.head_dim != 128:
            raise ValueError(f"strata-glimmer requires head_dim == 128 (got {self.head_dim})")
        if self.n_head <= 0 or self.n_kv <= 0 or self.n_head % self.n_kv != 0:
            raise ValueError(f"invalid head counts: n_head={self.n_head}, n_kv={self.n_kv}")
        if (self.n_head // self.n_kv) % 4 != 0:
            raise ValueError(
                f"strata-glimmer Metal k_flash_attn_prefill requires (n_head // n_kv) divisible by 4 "
                f"(got {self.n_head} // {self.n_kv} = {self.n_head // self.n_kv})"
            )
        if self.n_head % 4 != 0:
            raise ValueError(f"strata-glimmer Metal requires n_head divisible by 4 (got {self.n_head})")
        if self.n_kv * self.head_dim > 1024:
            raise ValueError(f"strata-glimmer requires n_kv * head_dim <= 1024 (got {self.n_kv * self.head_dim})")
        if self.vocab_size < 320:
            raise ValueError(f"vocab_size={self.vocab_size} must be >= 320 for byte-level BPE + specials")
        if self.quant.lower() not in QUANT_NAME_TO_GGML:
            raise ValueError(f"unsupported quant {self.quant!r}; choose from {sorted(QUANT_NAME_TO_GGML)}")

    def sw_pattern(self) -> list[bool]:
        return [(i % 4 != 3) for i in range(self.n_layers)]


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


@dataclass(frozen=True)
class TinyTokenizer:
    tokens: tuple[str, ...]
    token_types: tuple[int, ...]
    merges: tuple[str, ...]
    bos_id: int
    eos_id: int
    eot_id: int
    pad_id: int
    token_to_id: dict[str, int]
    byte_encoder: dict[int, str]

    def encode_text(self, text: str) -> list[int]:
        ids: list[int] = []
        pos = 0
        special_set = sorted(_MUSE_SPECIALS, key=len, reverse=True)
        while pos < len(text):
            matched = next((sp for sp in special_set if text.startswith(sp, pos)), None)
            if matched is not None:
                ids.append(self.token_to_id[matched])
                pos += len(matched)
                continue
            next_sp = len(text)
            for sp in special_set:
                idx = text.find(sp, pos)
                if idx != -1 and idx < next_sp:
                    next_sp = idx
            chunk = text[pos:next_sp].encode("utf-8")
            ids.extend(self.token_to_id[self.byte_encoder[b]] for b in chunk)
            pos = next_sp
        return ids


def build_tiny_muse_tokenizer(vocab_size: int) -> TinyTokenizer:
    b2u = _gpt2_bytes_to_unicode()
    tokens: list[str] = [b2u[b] for b in range(256)]
    types: list[int] = [1] * 256
    special_start = vocab_size - len(_MUSE_SPECIALS)
    for idx in range(256, special_start):
        tokens.append(f"<|extra_{idx}|>")
        types.append(1)
    for sp in _MUSE_SPECIALS:
        tokens.append(sp)
        types.append(3)
    token_to_id = {tok: i for i, tok in enumerate(tokens)}
    return TinyTokenizer(
        tokens=tuple(tokens),
        token_types=tuple(types),
        merges=(),
        bos_id=token_to_id["<|begin_of_text|>"],
        eos_id=token_to_id["<|end_of_text|>"],
        eot_id=token_to_id["<|eot|>"],
        pad_id=token_to_id["<|pad|>"],
        token_to_id=token_to_id,
        byte_encoder=b2u,
    )


def write_tokenizer_dir(tok: TinyTokenizer, out_dir: Path, context_length: int) -> Path:
    out_dir.mkdir(parents=True, exist_ok=True)
    vocab_map = {t: i for i, t in enumerate(tok.tokens)}
    (out_dir / "vocab.json").write_text(json.dumps(vocab_map, ensure_ascii=False), encoding="utf-8")
    (out_dir / "merges.txt").write_text("#version: 0.2\n" + "\n".join(tok.merges) + "\n", encoding="utf-8")
    (out_dir / "merges.json").write_text(json.dumps(list(tok.merges)), encoding="utf-8")
    (out_dir / "token_type.json").write_text(json.dumps(list(tok.token_types)), encoding="utf-8")
    (out_dir / "chat_template.jinja").write_text(MUSE_CHAT_TEMPLATE, encoding="utf-8")
    added = [
        {"id": tok.token_to_id[sp], "content": sp, "single_word": False, "lstrip": False, "rstrip": False, "normalized": False, "special": True}
        for sp in _MUSE_SPECIALS
    ]
    tok_json = {
        "version": "1.0",
        "truncation": None,
        "padding": None,
        "added_tokens": added,
        "normalizer": None,
        "pre_tokenizer": {"type": "ByteLevel", "add_prefix_space": False, "trim_offsets": True, "use_regex": False},
        "post_processor": {"type": "ByteLevel", "add_prefix_space": True, "trim_offsets": False, "use_regex": True},
        "decoder": {"type": "ByteLevel", "add_prefix_space": True, "trim_offsets": True, "use_regex": True},
        "model": {"type": "BPE", "dropout": None, "unk_token": None, "continuing_subword_prefix": None, "end_of_word_suffix": None, "fuse_unk": False, "byte_fallback": False, "vocab": vocab_map, "merges": list(tok.merges)},
    }
    (out_dir / "tokenizer.json").write_text(json.dumps(tok_json, ensure_ascii=False), encoding="utf-8")
    tok_cfg = {
        "tokenizer_class": "PreTrainedTokenizerFast",
        "model_max_length": context_length,
        "bos_token": "<|begin_of_text|>",
        "eos_token": "<|end_of_text|>",
        "pad_token": "<|pad|>",
        "chat_template": MUSE_CHAT_TEMPLATE,
        "clean_up_tokenization_spaces": False,
    }
    (out_dir / "tokenizer_config.json").write_text(json.dumps(tok_cfg, indent=2) + "\n", encoding="utf-8")
    return out_dir


def _synthetic_muse_glimmer_weights(spec: MuseGlimmerSpec, tok: TinyTokenizer, seed: int) -> dict[str, np.ndarray]:
    rng = np.random.default_rng(seed)
    q_dim, kv_dim = spec.n_head * spec.head_dim, spec.n_kv * spec.head_dim
    std = 0.02
    tok_embd = rng.normal(0.0, std, (spec.vocab_size, spec.n_embd)).astype(np.float32)
    out_w = rng.normal(0.0, std, (spec.vocab_size, spec.n_embd)).astype(np.float32)
    for ch in "OK":
        tid = tok.token_to_id[tok.byte_encoder[ord(ch)]]
        out_w[tid] += 0.25
    weights: dict[str, np.ndarray] = {
        "token_embd.weight": tok_embd,
        "output_norm.weight": np.ones((spec.n_embd,), dtype=np.float32),
        "output.weight": out_w,
    }
    for idx in range(spec.n_layers):
        p = f"blk.{idx}."
        weights[p + "attn_norm.weight"] = np.ones((spec.n_embd,), dtype=np.float32)
        weights[p + "post_attention_norm.weight"] = np.ones((spec.n_embd,), dtype=np.float32)
        weights[p + "ffn_norm.weight"] = np.ones((spec.n_embd,), dtype=np.float32)
        weights[p + "post_ffw_norm.weight"] = np.ones((spec.n_embd,), dtype=np.float32)
        weights[p + "attn_q_norm.weight"] = np.full((spec.head_dim,), spec.qk_scale_factor, dtype=np.float32)
        weights[p + "attn_k_norm.weight"] = np.ones((spec.head_dim,), dtype=np.float32)
        weights[p + "attn_q.weight"] = rng.normal(0.0, std, (q_dim, spec.n_embd)).astype(np.float32)
        weights[p + "attn_k.weight"] = rng.normal(0.0, std, (kv_dim, spec.n_embd)).astype(np.float32)
        weights[p + "attn_v.weight"] = rng.normal(0.0, std, (kv_dim, spec.n_embd)).astype(np.float32)
        weights[p + "attn_gate.weight"] = rng.normal(0.0, std, (q_dim, spec.n_embd)).astype(np.float32)
        weights[p + "attn_output.weight"] = rng.normal(0.0, std, (spec.n_embd, q_dim)).astype(np.float32)
        weights[p + "ffn_gate.weight"] = rng.normal(0.0, std, (spec.n_ff, spec.n_embd)).astype(np.float32)
        weights[p + "ffn_up.weight"] = rng.normal(0.0, std, (spec.n_ff, spec.n_embd)).astype(np.float32)
        weights[p + "ffn_down.weight"] = rng.normal(0.0, std, (spec.n_embd, spec.n_ff)).astype(np.float32)
    return weights


def build_tiny_muse_glimmer(
    out_dir: Path,
    spec: MuseGlimmerSpec = MuseGlimmerSpec(),
    *,
    train: bool = False,
    steps: int = 120,
    lr: float = 3e-3,
    seed: int = 20270101,
    extra_sft_pairs: tuple[tuple[str, str], ...] = (),
) -> MuseGlimmerBuildResult:
    """Generate a tiny Muse-Glimmer GGUF, sibling tokenizer directory, and Strata config."""
    spec.validate()
    out_dir.mkdir(parents=True, exist_ok=True)
    tok = build_tiny_muse_tokenizer(spec.vocab_size)
    tok_dir = write_tokenizer_dir(tok, out_dir / "tokenizer", spec.context_length)
    if train:
        from .muse_glimmer_train import train_muse_glimmer_torch

        weights = train_muse_glimmer_torch(spec, tok, steps, lr, seed, extra_pairs=extra_sft_pairs)
    else:
        weights = _synthetic_muse_glimmer_weights(spec, tok, seed)

    qtype = QUANT_NAME_TO_GGML[spec.quant.lower()]
    embd_qtype = GGML_Q8_0 if qtype == GGML_Q4_0 else qtype
    writer = GGUFWriter()
    writer.add_str("general.architecture", "muse-glimmer")
    writer.add_str("general.name", spec.name)
    writer.add_u32("muse-glimmer.block_count", spec.n_layers)
    writer.add_u32("muse-glimmer.embedding_length", spec.n_embd)
    writer.add_u32("muse-glimmer.feed_forward_length", spec.n_ff)
    writer.add_u32("muse-glimmer.context_length", spec.context_length)
    writer.add_u32("muse-glimmer.attention.head_count", spec.n_head)
    writer.add_u32("muse-glimmer.attention.head_count_kv", spec.n_kv)
    writer.add_u32("muse-glimmer.attention.key_length", spec.head_dim)
    writer.add_u32("muse-glimmer.attention.value_length", spec.head_dim)
    writer.add_u32("muse-glimmer.attention.sliding_window", spec.sliding_window)
    writer.add_array("muse-glimmer.attention.sliding_window_pattern", GGUF_TYPE_BOOL, spec.sw_pattern())
    writer.add_f32("muse-glimmer.attention.layer_norm_rms_epsilon", spec.rms_eps)
    writer.add_f32("muse-glimmer.attention.post_norm_eps", spec.post_norm_eps)
    writer.add_f32("muse-glimmer.rope.freq_base", spec.rope_base)
    writer.add_f32("muse-glimmer.final_logit_softcapping", spec.logit_softcap)
    writer.add_f32("muse-glimmer.logit_scale", spec.logit_scale)
    writer.add_str("tokenizer.ggml.model", "gpt2")
    writer.add_str("tokenizer.ggml.pre", "llama4")
    writer.add_array("tokenizer.ggml.tokens", GGUF_TYPE_STRING, tok.tokens)
    writer.add_array("tokenizer.ggml.token_type", GGUF_TYPE_INT32, tok.token_types)
    writer.add_array("tokenizer.ggml.merges", GGUF_TYPE_STRING, tok.merges)
    writer.add_u32("tokenizer.ggml.bos_token_id", tok.bos_id)
    writer.add_u32("tokenizer.ggml.eos_token_id", tok.eos_id)
    writer.add_u32("tokenizer.ggml.eot_token_id", tok.eot_id)
    writer.add_u32("tokenizer.ggml.padding_token_id", tok.pad_id)
    writer.add_bool("tokenizer.ggml.add_bos_token", False)
    writer.add_bool("tokenizer.ggml.add_eos_token", False)
    writer.add_str("tokenizer.chat_template", MUSE_CHAT_TEMPLATE)

    for name, arr in weights.items():
        if arr.ndim == 1:
            writer.add_tensor_bytes(name, (arr.shape[0],), GGML_F32, encode_tensor(arr, GGML_F32))
        else:
            t_qtype = embd_qtype if name in ("token_embd.weight", "output.weight") else qtype
            dims = (arr.shape[1], arr.shape[0])
            writer.add_tensor_bytes(name, dims, t_qtype, encode_tensor(arr, t_qtype))

    gguf_path = out_dir / f"{spec.name}-{spec.quant.lower()}.gguf"
    writer.write(gguf_path)
    cfg_path = out_dir / "strata-glimmer.json"
    cfg_doc = {
        "arch": "muse-glimmer",
        "exe": "component:strata-glimmer",
        "model_name": spec.name,
        "tokenizer": str(tok_dir),
        "context": 2048,
        "parallel": 1,
        "args": ["--model", str(gguf_path), "--max-context", "2048"],
    }
    cfg_path.write_text(json.dumps(cfg_doc, indent=2) + "\n", encoding="utf-8")
    return {
        "gguf_path": str(gguf_path),
        "gguf_bytes": gguf_path.stat().st_size,
        "tokenizer_dir": str(tok_dir),
        "strata_config": str(cfg_path),
        "trained": train,
    }


def verify_muse_glimmer_gguf(gguf_path: Path) -> MuseGlimmerVerifyResult:
    """Validate a Muse-Glimmer GGUF against Strata v0.2.48 glimmer_engine.cu & Metal rules."""
    reader = GGUFReader(gguf_path)
    errors: list[str] = []
    arch = reader.get("general.architecture")
    if arch != "muse-glimmer":
        errors.append(f"general.architecture={arch!r}, expected 'muse-glimmer'")
    n_layers = reader.get_int("muse-glimmer.block_count")
    n_embd = reader.get_int("muse-glimmer.embedding_length")
    n_ff = reader.get_int("muse-glimmer.feed_forward_length")
    n_head = reader.get_int("muse-glimmer.attention.head_count")
    n_kv = reader.get_int("muse-glimmer.attention.head_count_kv")
    head_dim = reader.get_int("muse-glimmer.attention.key_length")
    sw = reader.get_int("muse-glimmer.attention.sliding_window", -1)

    if n_layers <= 0:
        errors.append(f"block_count={n_layers} must be > 0")
    if n_embd <= 0 or n_embd % 32 != 0:
        errors.append(f"embedding_length={n_embd} must be positive and divisible by 32")
    if n_ff <= 0 or n_ff % 32 != 0:
        errors.append(f"feed_forward_length={n_ff} must be positive and divisible by 32")
    if head_dim != 128:
        errors.append(f"head_dim={head_dim} must equal 128")
    if n_head <= 0 or n_kv <= 0 or n_head % n_kv != 0:
        errors.append(f"invalid heads: n_head={n_head}, n_kv={n_kv}")
    elif (n_head // n_kv) % 4 != 0:
        errors.append(f"GQA ratio n_head // n_kv = {n_head // n_kv} must be divisible by 4 for Metal prefill")
    if n_head % 4 != 0:
        errors.append(f"n_head={n_head} must be divisible by 4 for Metal dispatch")
    if n_kv * head_dim > 1024:
        errors.append(f"n_kv * head_dim = {n_kv * head_dim} exceeds 1024")
    if sw < 0:
        errors.append(f"sliding_window={sw} must be >= 0")

    embd = reader.tensor_map.get("token_embd.weight")
    vocab = embd.dims[1] if embd is not None and len(embd.dims) == 2 else 0
    if embd is None or embd.dims != (n_embd, vocab) or vocab <= 0:
        errors.append("missing or invalid token_embd.weight")

    q_dim, kv_dim = n_head * head_dim, n_kv * head_dim
    required: list[tuple[str, tuple[int, ...]]] = [
        ("output_norm.weight", (n_embd,)),
        ("output.weight", (n_embd, vocab)),
    ]
    for idx in range(max(0, n_layers)):
        p = f"blk.{idx}."
        required.extend([
            (p + "attn_norm.weight", (n_embd,)),
            (p + "post_attention_norm.weight", (n_embd,)),
            (p + "ffn_norm.weight", (n_embd,)),
            (p + "post_ffw_norm.weight", (n_embd,)),
            (p + "attn_q_norm.weight", (head_dim,)),
            (p + "attn_k_norm.weight", (head_dim,)),
            (p + "attn_q.weight", (n_embd, q_dim)),
            (p + "attn_k.weight", (n_embd, kv_dim)),
            (p + "attn_v.weight", (n_embd, kv_dim)),
            (p + "attn_gate.weight", (n_embd, q_dim)),
            (p + "attn_output.weight", (q_dim, n_embd)),
            (p + "ffn_gate.weight", (n_embd, n_ff)),
            (p + "ffn_up.weight", (n_embd, n_ff)),
            (p + "ffn_down.weight", (n_ff, n_embd)),
        ])
    for tname, want_dims in required:
        info = reader.tensor_map.get(tname)
        if info is None:
            errors.append(f"missing tensor {tname}")
        elif info.dims != want_dims:
            errors.append(f"tensor {tname} dims={info.dims}, expected {want_dims}")
        elif reader.data_offset + info.offset + info.nbytes > reader.file_size:
            errors.append(f"tensor {tname} extends past EOF")

    tokens = reader.get("tokenizer.ggml.tokens")
    if not isinstance(tokens, list) or len(tokens) != vocab:
        errors.append("tokenizer.ggml.tokens missing or length != vocab_size")
    if not isinstance(reader.get("tokenizer.chat_template"), str) or not str(reader.get("tokenizer.chat_template")).strip():
        errors.append("tokenizer.chat_template missing or empty")

    return {
        "ok": not errors,
        "engine": "strata-glimmer",
        "path": str(gguf_path),
        "bytes": reader.file_size,
        "shape": {"n_layers": n_layers, "n_embd": n_embd, "n_ff": n_ff, "n_head": n_head, "n_kv": n_kv, "head_dim": head_dim, "vocab_size": vocab},
        "errors": errors,
    }
