from __future__ import annotations

import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from tools.engine_gate._util import resolve_splash_draft_model


class TestSplashDraftDiscovery(unittest.TestCase):
    def test_discovers_qwen4_dflash2_from_hf_cache(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            qwen4 = root / "Qwen4-35B-A3B-UD-IQ4_XS-00001-of-00002.gguf"
            other = root / "tiny-qwen3.gguf"
            hf_hub = root / "hf-hub"
            commit = "a" * 40
            snap = hf_hub / "models--incoai--Qwen4-35B-A3B-DFlash2" / "snapshots" / commit
            (hf_hub / "models--incoai--Qwen4-35B-A3B-DFlash2" / "refs").mkdir(parents=True)
            (hf_hub / "models--incoai--Qwen4-35B-A3B-DFlash2" / "refs" / "main").write_text(commit + "\n", encoding="utf-8")
            snap.mkdir(parents=True)
            (snap / "config.json").write_text("{}", encoding="utf-8")
            (snap / "model.safetensors").write_bytes(b"weights")

            with patch.dict("os.environ", {"INFERYARD_GATE_SPLASH_DRAFT_MODEL": "", "HF_HUB_CACHE": str(hf_hub)}, clear=False):
                self.assertEqual(resolve_splash_draft_model(qwen4), str(snap))
                self.assertEqual(resolve_splash_draft_model(other), "")

            explicit = str(root / "custom-draft")
            with patch.dict("os.environ", {"INFERYARD_GATE_SPLASH_DRAFT_MODEL": explicit, "HF_HUB_CACHE": str(hf_hub)}, clear=False):
                self.assertEqual(resolve_splash_draft_model(other), explicit)


if __name__ == "__main__":
    unittest.main()
