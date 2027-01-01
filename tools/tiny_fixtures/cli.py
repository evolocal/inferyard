"""Command-line interface for building and validating Strata and Splash tiny test fixtures."""

from __future__ import annotations

import argparse
import json
import sys
from pathlib import Path
from typing import TypedDict

from .muse_glimmer import (
    MuseGlimmerBuildResult,
    MuseGlimmerSpec,
    MuseGlimmerVerifyResult,
    build_tiny_muse_glimmer,
    verify_muse_glimmer_gguf,
)
from .smoke import SmokeResult, run_live_smoke
from .splash_draft import (
    SplashDraftBuildResult,
    SplashDraftVerifyResult,
    build_minimal_dflash2_draft,
    verify_splash_draft,
)
from .splash_gguf import (
    SplashGgufVerifyResult,
    SplashPruneResult,
    SplashSynthFlintResult,
    prune_moe_gguf,
    synthesize_flint_gguf,
    verify_splash_gguf,
)
from .splash_specs import SPLASH_FAMILIES

type BuildResult = MuseGlimmerBuildResult | SplashDraftBuildResult | SplashPruneResult | SplashSynthFlintResult
type VerifyResult = MuseGlimmerVerifyResult | SplashDraftVerifyResult | SplashGgufVerifyResult


class BuildVerifyEnvelope(TypedDict):
    build: BuildResult
    verify: VerifyResult


def _emit(payload: BuildVerifyEnvelope | VerifyResult | SmokeResult) -> None:
    print(json.dumps(payload, indent=2, ensure_ascii=False))


def _cmd_muse_glimmer(args: argparse.Namespace) -> int:
    spec = MuseGlimmerSpec(
        name=args.name,
        n_layers=args.layers,
        n_embd=args.hidden,
        n_ff=args.ff,
        n_head=args.heads,
        n_kv=args.kv_heads,
        head_dim=128,
        vocab_size=args.vocab_size,
        sliding_window=args.sliding_window,
        quant=args.quant,
    )
    extra_pairs: list[tuple[str, str]] = []
    if args.sft_json is not None:
        raw_pairs = json.loads(args.sft_json.expanduser().resolve().read_text(encoding="utf-8"))
        if not isinstance(raw_pairs, list):
            raise ValueError("--sft-json must contain a JSON array of [prompt, reply] pairs")
        for item in raw_pairs:
            if isinstance(item, list) and len(item) == 2:
                extra_pairs.append((str(item[0]), str(item[1])))
            elif isinstance(item, dict) and "prompt" in item and "reply" in item:
                extra_pairs.append((str(item["prompt"]), str(item["reply"])))
    built = build_tiny_muse_glimmer(
        args.out.expanduser().resolve(),
        spec,
        train=args.train,
        steps=args.steps,
        lr=args.lr,
        seed=args.seed,
        extra_sft_pairs=tuple(extra_pairs),
    )
    check = verify_muse_glimmer_gguf(Path(built["gguf_path"]))
    _emit({"build": built, "verify": check})
    return 0 if check["ok"] else 1


def _cmd_splash_draft(args: argparse.Namespace) -> int:
    built = build_minimal_dflash2_draft(
        args.family,
        args.out.expanduser().resolve(),
        num_layers=args.layers,
        intermediate_size=args.intermediate,
        q_heads=args.q_heads,
        kv_heads=args.kv_heads,
        seed=args.seed,
    )
    check = verify_splash_draft(Path(built["draft_dir"]), args.family)
    _emit({"build": built, "verify": check})
    return 0 if check["ok"] else 1


def _cmd_splash_prune(args: argparse.Namespace) -> int:
    indices = [int(tok.strip()) for tok in args.experts_list.split(",") if tok.strip()] if args.experts_list else None
    built = prune_moe_gguf(
        [p.expanduser().resolve() for p in args.src],
        args.out.expanduser().resolve(),
        keep_experts=args.experts,
        expert_indices=indices,
    )
    check = verify_splash_gguf(Path(built["out_path"]))
    _emit({"build": built, "verify": check})
    return 0 if check["ok"] else 1


def _cmd_splash_synth_flint(args: argparse.Namespace) -> int:
    out_path = args.out.expanduser().resolve()
    built = synthesize_flint_gguf(out_path, experts=args.experts, quant=args.quant, seed=args.seed)
    check = verify_splash_gguf(out_path)
    _emit({"build": built, "verify": check})
    return 0 if check["ok"] else 1


def _cmd_verify(args: argparse.Namespace) -> int:
    target = args.path.expanduser().resolve()
    if args.kind == "strata-glimmer":
        res = verify_muse_glimmer_gguf(target)
    elif args.kind == "splash-gguf":
        res = verify_splash_gguf(target)
    elif args.kind == "splash-draft":
        res = verify_splash_draft(target, args.family)
    else:
        raise ValueError(f"unsupported verify kind: {args.kind!r}")
    _emit(res)
    return 0 if res["ok"] else 1


def _cmd_smoke(args: argparse.Namespace) -> int:
    res = run_live_smoke(
        args.engine,
        executable=args.executable.expanduser().resolve(),
        model_path=args.model.expanduser().resolve(),
        draft_path=args.draft.expanduser().resolve() if args.draft else None,
        server_script=args.server_script.expanduser().resolve() if args.server_script else None,
        timeout_s=args.timeout,
    )
    _emit(res)
    return 0 if res["ok"] else 1


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(prog="python -m tools.tiny_fixtures")
    sub = parser.add_subparsers(dest="command", required=True)

    p_mg = sub.add_parser("muse-glimmer", help="Build and optionally SFT-train a tiny Muse-Glimmer GGUF for Strata.")
    p_mg.add_argument("--out", type=Path, required=True)
    p_mg.add_argument("--name", default="inferyard-tiny-muse-glimmer")
    p_mg.add_argument("--layers", type=int, default=4)
    p_mg.add_argument("--hidden", type=int, default=512)
    p_mg.add_argument("--ff", type=int, default=1024)
    p_mg.add_argument("--heads", type=int, default=4)
    p_mg.add_argument("--kv-heads", type=int, default=1)
    p_mg.add_argument("--vocab-size", type=int, default=1024)
    p_mg.add_argument("--sliding-window", type=int, default=512)
    p_mg.add_argument("--quant", default="q4_0", choices=("q4_0", "q8_0", "f16", "bf16", "f32"))
    p_mg.add_argument("--train", action="store_true", help="Run lightweight PyTorch SFT before exporting GGUF.")
    p_mg.add_argument("--sft-json", type=Path, default=None, help="Optional JSON file of extra [prompt, reply] SFT pairs.")
    p_mg.add_argument("--steps", type=int, default=120)
    p_mg.add_argument("--lr", type=float, default=3e-3)
    p_mg.add_argument("--seed", type=int, default=20270101)
    p_mg.set_defaults(func=_cmd_muse_glimmer)

    p_sd = sub.add_parser("splash-draft", help="Generate a 1-layer minimal BF16 DFlash2 draft directory for Splash 1.9.3.")
    p_sd.add_argument("--family", required=True, choices=sorted(SPLASH_FAMILIES))
    p_sd.add_argument("--out", type=Path, required=True)
    p_sd.add_argument("--layers", type=int, default=1)
    p_sd.add_argument("--intermediate", type=int, default=64)
    p_sd.add_argument("--q-heads", type=int, default=None)
    p_sd.add_argument("--kv-heads", type=int, default=None)
    p_sd.add_argument("--seed", type=int, default=20270101)
    p_sd.set_defaults(func=_cmd_splash_draft)

    p_sp = sub.add_parser("splash-prune", help="Stream-prune a Splash MoE GGUF (single or split) down to N routed experts.")
    p_sp.add_argument("--src", type=Path, nargs="+", required=True)
    p_sp.add_argument("--out", type=Path, required=True)
    p_sp.add_argument("--experts", type=int, default=8)
    p_sp.add_argument("--experts-list", default="", help="Optional comma-separated expert indices to retain.")
    p_sp.set_defaults(func=_cmd_splash_prune)

    p_sf = sub.add_parser("splash-synth-flint", help="Synthesize an offline 8-expert Flint GGUF for Splash smoke tests.")
    p_sf.add_argument("--out", type=Path, required=True)
    p_sf.add_argument("--experts", type=int, default=8)
    p_sf.add_argument("--quant", default="q4_0", choices=("q4_0", "q8_0", "f16"))
    p_sf.add_argument("--seed", type=int, default=20270101)
    p_sf.set_defaults(func=_cmd_splash_synth_flint)

    p_v = sub.add_parser("verify", help="Verify a generated GGUF or DFlash2 draft against Strata/Splash contracts.")
    p_v.add_argument("--kind", required=True, choices=("strata-glimmer", "splash-gguf", "splash-draft"))
    p_v.add_argument("--path", type=Path, required=True)
    p_v.add_argument("--family", default="flint", choices=sorted(SPLASH_FAMILIES))
    p_v.set_defaults(func=_cmd_verify)

    p_sm = sub.add_parser("smoke", help="Launch a real local Strata or Splash binary against a generated fixture.")
    p_sm.add_argument("--engine", required=True, choices=("strata", "splash"))
    p_sm.add_argument("--executable", type=Path, required=True)
    p_sm.add_argument("--model", type=Path, required=True)
    p_sm.add_argument("--draft", type=Path, default=None)
    p_sm.add_argument("--server-script", type=Path, default=None)
    p_sm.add_argument("--timeout", type=float, default=120.0)
    p_sm.set_defaults(func=_cmd_smoke)

    return parser


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    return int(args.func(args))


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
