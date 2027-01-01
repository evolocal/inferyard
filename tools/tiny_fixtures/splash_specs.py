"""Splash 1.9.3 family descriptors and shared constants for MoE GGUF and DFlash2 fixtures."""

from __future__ import annotations

import re
from dataclasses import dataclass

FLINT_CHAT_TEMPLATE = (
    "{%- for message in messages -%}"
    "<|{{ message['role'] }}|>\n{{ message['content'] }}"
    "{%- endfor -%}"
    "{%- if add_generation_prompt -%}<|assistant|>\n{%- endif -%}"
)

FLINT_STOP_TEXTS: tuple[tuple[int, str], ...] = (
    (150001, "<|end_of_text|>"),
    (150003, "<|user|>"),
    (150004, "<|assistant|>"),
    (150005, "<|observation|>"),
    (150006, "<think>"),
    (150007, "</think>"),
    (150010, "<tool_call>"),
    (150011, "</tool_call>"),
    (150012, "<arg_key>"),
    (150013, "</arg_key>"),
    (150014, "<arg_value>"),
    (150015, "</arg_value>"),
    (150018, "<|developer|>"),
    (150019, "<|MASK|>"),
)

MOE_ROUTER_RE = re.compile(r"^blk\.(\d+)\.ffn_gate_inp\.weight$")
MOE_EXPS_RE = re.compile(r"^blk\.(\d+)\.ffn_(?:gate|up|down|gate_up)_exps\.weight$")
MOE_SCALE_RE = re.compile(r"^blk\.(\d+)\.ffn_(?:gate|up|down|gate_up)_exps\.scale$")


@dataclass(frozen=True)
class SplashFamilySpec:
    key: str
    family_name: str
    gguf_arch: str
    model_type: str
    layers: int
    hidden_size: int
    vocab_size: int
    n_head: int
    n_kv: int
    head_dim: int
    experts: int
    experts_per_tok: int
    expert_intermediate: int
    shared_slices: int
    mask_token_id: int
    stop_tokens: tuple[int, ...]
    tokenizer_pre: str
    draft_q_heads: int
    draft_kv_heads: int
    draft_is_causal: bool
    draft_target_layer: int
    native_context: int
    rope_theta: float
    rms_eps: float = 1e-6


SPLASH_FAMILIES: dict[str, SplashFamilySpec] = {
    "flint": SplashFamilySpec(
        key="flint",
        family_name="Flint",
        gguf_arch="flint",
        model_type="flint",
        layers=49,
        hidden_size=2048,
        vocab_size=150144,
        n_head=32,
        n_kv=4,
        head_dim=128,
        experts=256,
        experts_per_tok=6,
        expert_intermediate=512,
        shared_slices=2,
        mask_token_id=150019,
        stop_tokens=(150001, 150003, 150005, 150018),
        tokenizer_pre="flint",
        draft_q_heads=16,
        draft_kv_heads=2,
        draft_is_causal=False,
        draft_target_layer=1,
        native_context=262144,
        rope_theta=10000.0,
    ),
    "qwen3.6": SplashFamilySpec(
        key="qwen3.6",
        family_name="Qwen3.6-35B-A3B",
        gguf_arch="qwen35moe",
        model_type="qwen3_5_moe_text",
        layers=40,
        hidden_size=2048,
        vocab_size=248320,
        n_head=16,
        n_kv=2,
        head_dim=256,
        experts=256,
        experts_per_tok=8,
        expert_intermediate=512,
        shared_slices=1,
        mask_token_id=248077,
        stop_tokens=(248044, 248046),
        tokenizer_pre="qwen35",
        draft_q_heads=16,
        draft_kv_heads=2,
        draft_is_causal=False,
        draft_target_layer=1,
        native_context=262144,
        rope_theta=10000000.0,
    ),
    "qwen4": SplashFamilySpec(
        key="qwen4",
        family_name="Qwen4-35B-A3B",
        gguf_arch="qwen4exp",
        model_type="qwen4_moe_text",
        layers=40,
        hidden_size=2048,
        vocab_size=248320,
        n_head=16,
        n_kv=2,
        head_dim=256,
        experts=256,
        experts_per_tok=8,
        expert_intermediate=512,
        shared_slices=1,
        mask_token_id=248077,
        stop_tokens=(248044, 248046),
        tokenizer_pre="qwen4",
        draft_q_heads=16,
        draft_kv_heads=2,
        draft_is_causal=True,
        draft_target_layer=1,
        native_context=1048576,
        rope_theta=10000000.0,
    ),
}

ARCH_TO_FAMILY: dict[str, SplashFamilySpec] = {spec.gguf_arch: spec for spec in SPLASH_FAMILIES.values()}
