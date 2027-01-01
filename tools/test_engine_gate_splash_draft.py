from __future__ import annotations

import json
import struct
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
from engine_gate._util import resolve_splash_draft_model


def _make_gguf(name: str, arch: str) -> bytes:
    def enc_str(s: str) -> bytes:
        raw = s.encode("utf-8")
        return struct.pack("<Q", len(raw)) + raw

    data = struct.pack("<4sIQQ", b"GGUF", 3, 0, 2)
    for k, v in (("general.name", name), ("general.architecture", arch)):
        data += enc_str(k) + struct.pack("<I", 8) + enc_str(v)
    return data


class TestSplashDraftDiscovery(unittest.TestCase):
    def test_discovers_qwen4_dflash2_by_model_facts(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            renamed_qwen4 = root / "model.gguf"
            renamed_qwen4.write_bytes(_make_gguf("Qwen4-35B-A3B", "qwen4exp"))
            qwen3_in_qwen4_dir = root / "qwen4-eval" / "qwen3.gguf"
            qwen3_in_qwen4_dir.parent.mkdir(parents=True)
            qwen3_in_qwen4_dir.write_bytes(_make_gguf("Qwen3", "qwen3"))
            qwen4_dir = root / "renamed-dir"
            qwen4_dir.mkdir()
            (qwen4_dir / "config.json").write_text(json.dumps({"model_type": "qwen4exp"}), encoding="utf-8")

            hf_hub = root / "hf-hub"
            commit = "a" * 40
            snap = hf_hub / "models--incoai--Qwen4-35B-A3B-DFlash2" / "snapshots" / commit
            (hf_hub / "models--incoai--Qwen4-35B-A3B-DFlash2" / "refs").mkdir(parents=True)
            (hf_hub / "models--incoai--Qwen4-35B-A3B-DFlash2" / "refs" / "main").write_text(commit + "\n", encoding="utf-8")
            snap.mkdir(parents=True)
            (snap / "config.json").write_text("{}", encoding="utf-8")
            (snap / "model.safetensors").write_bytes(b"weights")

            with patch.dict("os.environ", {"INFERYARD_GATE_SPLASH_DRAFT_MODEL": "", "HF_HUB_CACHE": str(hf_hub)}, clear=False):
                self.assertEqual(resolve_splash_draft_model(renamed_qwen4), str(snap))
                self.assertEqual(resolve_splash_draft_model(qwen4_dir), str(snap))
                self.assertEqual(resolve_splash_draft_model(qwen3_in_qwen4_dir), "")

            explicit = str(root / "custom-draft")
            with patch.dict("os.environ", {"INFERYARD_GATE_SPLASH_DRAFT_MODEL": explicit, "HF_HUB_CACHE": str(hf_hub)}, clear=False):
                self.assertEqual(resolve_splash_draft_model(qwen3_in_qwen4_dir), explicit)

    def test_discovers_sibling_draft_directory_for_flint_fixture(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            flint_gguf = root / "flint-e8-q4_0.gguf"
            flint_gguf.write_bytes(_make_gguf("inferyard-tiny-flint-e8", "flint"))
            draft_dir = root / "draft"
            draft_dir.mkdir()
            (draft_dir / "config.json").write_text("{}", encoding="utf-8")
            (draft_dir / "model.safetensors").write_bytes(b"BF16")
            with patch.dict("os.environ", {"INFERYARD_GATE_SPLASH_DRAFT_MODEL": ""}, clear=False):
                self.assertEqual(resolve_splash_draft_model(flint_gguf), str(draft_dir))


if __name__ == "__main__":
    unittest.main()
