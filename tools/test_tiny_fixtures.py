"""Offline unit tests for tools/tiny_fixtures codecs, builders, pruners, and verifiers."""

from __future__ import annotations

import importlib.util
import json
import sys
import tempfile
import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[1]
if str(REPO_ROOT) not in sys.path:
    sys.path.insert(0, str(REPO_ROOT))

from tools.tiny_fixtures.splash_specs import SPLASH_FAMILIES

HAS_NUMPY = importlib.util.find_spec("numpy") is not None

if HAS_NUMPY:
    import numpy as np
    from tools.tiny_fixtures.cli import main as cli_main
    from tools.tiny_fixtures.gguf_io import (
        GGML_F32,
        GGML_Q4_0,
        GGML_Q8_0,
        GGUF_TYPE_BOOL,
        GGUF_TYPE_INT32,
        GGUF_TYPE_STRING,
        GGUF_TYPE_UINT32,
        GGUFReader,
        GGUFWriter,
        decode_bf16,
        dequant_q4_0,
        dequant_q8_0,
        encode_bf16,
        encode_q4_0,
        encode_q8_0,
        encode_tensor,
    )
    from tools.tiny_fixtures.muse_glimmer import (
        MuseGlimmerSpec,
        build_tiny_muse_glimmer,
        verify_muse_glimmer_gguf,
    )
    from tools.tiny_fixtures.splash_draft import (
        build_minimal_dflash2_draft,
        verify_splash_draft,
    )
    from tools.tiny_fixtures.splash_gguf import (
        prune_moe_gguf,
        verify_splash_gguf,
    )


class SplashSpecsTests(unittest.TestCase):
    def test_splash_families_define_expected_contracts(self) -> None:
        self.assertEqual(set(SPLASH_FAMILIES), {"flint", "qwen3.6", "qwen4"})
        self.assertEqual(SPLASH_FAMILIES["flint"].gguf_arch, "flint")
        self.assertEqual(SPLASH_FAMILIES["flint"].layers, 49)


@unittest.skipUnless(HAS_NUMPY, "numpy is required for tiny_fixtures codec and builder tests")
class CodecRoundTripTests(unittest.TestCase):
    def test_bf16_q8_0_q4_0_round_trip(self) -> None:
        rng = np.random.default_rng(7)
        arr = rng.normal(0.0, 0.5, (4, 64)).astype(np.float32)

        bf16_rec = decode_bf16(encode_bf16(arr), arr.shape)
        self.assertLess(float(np.max(np.abs(bf16_rec - arr))), 0.02)

        q8_rec = dequant_q8_0(encode_q8_0(arr), arr.shape)
        self.assertLess(float(np.max(np.abs(q8_rec - arr))), 0.02)

        q4_rec = dequant_q4_0(encode_q4_0(arr), arr.shape)
        self.assertLess(float(np.mean(np.abs(q4_rec - arr))), 0.10)

    def test_gguf_v3_metadata_and_tensor_round_trip(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            out = Path(td) / "sample.gguf"
            mat = np.arange(64, dtype=np.float32).reshape(2, 32)
            writer = GGUFWriter()
            writer.add_str("general.architecture", "muse-glimmer")
            writer.add_u32("muse-glimmer.block_count", 2)
            writer.add_f32("muse-glimmer.logit_scale", 1.5)
            writer.add_bool("tokenizer.ggml.add_bos_token", False)
            writer.add_array("muse-glimmer.attention.sliding_window_pattern", GGUF_TYPE_BOOL, [True, False])
            writer.add_array("tokenizer.ggml.tokens", GGUF_TYPE_STRING, ["a", "b"])
            writer.add_tensor_bytes("w.weight", (32, 2), GGML_Q8_0, encode_q8_0(mat))
            writer.write(out)

            reader = GGUFReader(out)
            self.assertEqual(reader.get("general.architecture"), "muse-glimmer")
            self.assertEqual(reader.get("muse-glimmer.block_count"), 2)
            self.assertAlmostEqual(reader.get("muse-glimmer.logit_scale"), 1.5, places=5)
            self.assertEqual(reader.get("muse-glimmer.attention.sliding_window_pattern"), [True, False])
            self.assertEqual(reader.get("tokenizer.ggml.tokens"), ["a", "b"])
            raw = reader.read_tensor_bytes("w.weight")
            rec = dequant_q8_0(raw, (2, 32))
            self.assertLess(float(np.max(np.abs(rec - mat))), 0.6)


@unittest.skipUnless(HAS_NUMPY, "numpy is required for tiny_fixtures codec and builder tests")
class TinyMuseGlimmerTests(unittest.TestCase):
    def test_build_and_verify_tiny_muse_glimmer(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            out_dir = Path(td) / "mg"
            spec = MuseGlimmerSpec(n_layers=2, n_embd=128, n_ff=256, n_head=4, n_kv=1, vocab_size=512, quant="q4_0")
            built = build_tiny_muse_glimmer(out_dir, spec, train=False, seed=42)
            gguf_path = Path(built["gguf_path"])
            self.assertTrue(gguf_path.is_file())
            self.assertTrue((Path(built["tokenizer_dir"]) / "tokenizer.json").is_file())
            cfg = json.loads(Path(built["strata_config"]).read_text(encoding="utf-8"))
            self.assertEqual(cfg["arch"], "muse-glimmer")
            self.assertEqual(cfg["exe"], "component:strata-glimmer")

            check = verify_muse_glimmer_gguf(gguf_path)
            self.assertTrue(check["ok"], check["errors"])
            self.assertEqual(check["shape"]["head_dim"], 128)
            self.assertEqual(check["shape"]["n_layers"], 2)

    def test_spec_rejects_invalid_strata_glimmer_constraints(self) -> None:
        with self.assertRaises(ValueError):
            MuseGlimmerSpec(head_dim=64).validate()
        with self.assertRaises(ValueError):
            MuseGlimmerSpec(n_embd=100).validate()
        with self.assertRaises(ValueError):
            MuseGlimmerSpec(n_head=2, n_kv=2).validate()
        with self.assertRaises(ValueError):
            MuseGlimmerSpec(n_head=4, n_kv=2).validate()
        with self.assertRaises(ValueError):
            MuseGlimmerSpec(n_head=16, n_kv=16).validate()


@unittest.skipUnless(HAS_NUMPY, "numpy is required for tiny_fixtures codec and builder tests")
class SplashDraftAndPrunerTests(unittest.TestCase):
    def test_minimal_dflash2_draft_flint_and_qwen(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            for family in ("flint", "qwen3.6", "qwen4"):
                draft_dir = Path(td) / f"draft-{family}"
                built = build_minimal_dflash2_draft(family, draft_dir, num_layers=1, intermediate_size=64, vocab_override=512)
                check = verify_splash_draft(Path(built["draft_dir"]), family, vocab_override=512)
                self.assertTrue(check["ok"], f"{family}: {check['errors']}")
                self.assertGreater(built["bytes"], 0)
            st_file = Path(td) / "draft-flint" / "model.safetensors"
            with st_file.open("rb") as fh:
                hdr_len = int.from_bytes(fh.read(8), "little")
            st_file.write_bytes(st_file.read_bytes()[: 8 + hdr_len])
            trunc = verify_splash_draft(st_file.parent, "flint", vocab_override=512)
            self.assertFalse(trunc["ok"])
            self.assertTrue(any("exceeds payload size" in e for e in trunc["errors"]))

    def test_streaming_moe_pruner_preserves_selected_experts_across_shards(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            shard1 = Path(td) / "flint-00001-of-00002.gguf"
            shard2 = Path(td) / "flint-00002-of-00002.gguf"
            out = Path(td) / "flint-pruned-e8.gguf"
            orig_e, keep_e, hidden, inter = 16, 8, 64, 32
            chosen = (1, 3, 5, 7, 9, 11, 13, 15)

            router = np.arange(orig_e * hidden, dtype=np.float32).reshape(orig_e, hidden)
            gate_exps = np.arange(orig_e * inter * hidden, dtype=np.float32).reshape(orig_e, inter, hidden) / 100.0
            fused_exps = np.arange(orig_e * (2 * inter) * hidden, dtype=np.float32).reshape(orig_e, 2 * inter, hidden) / 200.0
            scales = np.arange(orig_e, dtype=np.float32) + 1.0

            w1 = GGUFWriter()
            w1.add_str("general.architecture", "flint")
            w1.add_u32("flint.block_count", 49)
            w1.add_u32("flint.embedding_length", hidden)
            w1.add_u32("flint.expert_count", orig_e)
            w1.add_u32("flint.expert_used_count", 6)
            w1.add_u32("split.no", 0)
            w1.add_u32("split.count", 2)
            w1.add_u32("split.tensors.count", 4)
            w1.add_str("tokenizer.ggml.model", "gpt2")
            w1.add_str("tokenizer.ggml.pre", "flint")
            w1.add_array("tokenizer.ggml.tokens", GGUF_TYPE_STRING, [f"t{i}" for i in range(64)])
            w1.add_array("tokenizer.ggml.token_type", GGUF_TYPE_INT32, [1] * 64)
            w1.add_array("tokenizer.ggml.eog_token_ids", GGUF_TYPE_UINT32, [1])
            w1.add_str("tokenizer.chat_template", "{{ messages }}")
            w1.add_tensor_bytes("blk.2.ffn_gate_inp.weight", (hidden, orig_e), GGML_F32, encode_tensor(router, GGML_F32))
            w1.add_tensor_bytes("blk.2.ffn_gate_exps.weight", (hidden, inter, orig_e), GGML_Q8_0, encode_q8_0(gate_exps))
            w1.write(shard1)

            w2 = GGUFWriter()
            w2.add_u32("split.no", 1)
            w2.add_u32("split.count", 2)
            w2.add_tensor_bytes("blk.2.ffn_gate_up_exps.weight", (hidden, 2 * inter, orig_e), GGML_Q4_0, encode_q4_0(fused_exps))
            w2.add_tensor_bytes("blk.2.ffn_gate_exps.scale", (orig_e,), GGML_F32, encode_tensor(scales, GGML_F32))
            w2.write(shard2)

            res = prune_moe_gguf([shard1, shard2], out, keep_experts=keep_e, expert_indices=chosen)
            self.assertEqual(res["pruned_experts"], keep_e)
            self.assertEqual(res["pruned_tensors"], 4)

            pruned = GGUFReader(out)
            self.assertEqual(pruned.get("flint.expert_count"), keep_e)
            self.assertIsNone(pruned.get("split.count"))
            self.assertEqual(pruned.tensor_map["blk.2.ffn_gate_inp.weight"].dims, (hidden, keep_e))
            self.assertEqual(pruned.tensor_map["blk.2.ffn_gate_exps.weight"].dims, (hidden, inter, keep_e))
            self.assertEqual(pruned.tensor_map["blk.2.ffn_gate_up_exps.weight"].dims, (hidden, 2 * inter, keep_e))
            self.assertEqual(pruned.tensor_map["blk.2.ffn_gate_exps.scale"].dims, (keep_e,))

            got_router = np.frombuffer(pruned.read_tensor_bytes("blk.2.ffn_gate_inp.weight"), dtype="<f4").reshape(keep_e, hidden)
            np.testing.assert_array_equal(got_router, router[list(chosen)])
            got_scales = np.frombuffer(pruned.read_tensor_bytes("blk.2.ffn_gate_exps.scale"), dtype="<f4")
            np.testing.assert_array_equal(got_scales, scales[list(chosen)])

            raw_src_gate = GGUFReader(shard1).read_tensor_bytes("blk.2.ffn_gate_exps.weight")
            slab = len(raw_src_gate) // orig_e
            expected_raw = b"".join(raw_src_gate[i * slab : (i + 1) * slab] for i in chosen)
            self.assertEqual(pruned.read_tensor_bytes("blk.2.ffn_gate_exps.weight"), expected_raw)

            with self.assertRaises(ValueError):
                prune_moe_gguf([shard1, shard2], out, keep_experts=6)
            with self.assertRaises(ValueError):
                prune_moe_gguf([shard1], out, keep_experts=keep_e)

    def test_verify_splash_gguf_rejects_mismatched_dimensions(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            bad = Path(td) / "bad-flint.gguf"
            w = GGUFWriter()
            w.add_str("general.architecture", "flint")
            w.add_u32("flint.block_count", 4)
            w.add_u32("flint.embedding_length", 512)
            w.add_u32("flint.expert_count", 6)
            w.add_u32("flint.expert_used_count", 6)
            w.write(bad)
            res = verify_splash_gguf(bad)
            self.assertFalse(res["ok"])
            self.assertTrue(any("loaded layers=4" in e for e in res["errors"]))

    def test_cli_muse_glimmer_and_verify(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            out_dir = Path(td) / "cli-mg"
            rc = cli_main([
                "muse-glimmer",
                "--out",
                str(out_dir),
                "--layers",
                "2",
                "--hidden",
                "128",
                "--ff",
                "256",
                "--heads",
                "4",
                "--kv-heads",
                "1",
                "--vocab-size",
                "512",
            ])
            self.assertEqual(rc, 0)
            gguf_file = out_dir / "inferyard-tiny-muse-glimmer-q4_0.gguf"
            self.assertEqual(cli_main(["verify", "--kind", "strata-glimmer", "--path", str(gguf_file)]), 0)


if __name__ == "__main__":
    unittest.main()
