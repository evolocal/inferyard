#!/usr/bin/env python3
from __future__ import annotations

import hashlib
import json
from pathlib import Path
import struct
import tempfile
import unittest

import check_modelguard_templates as tool


def _write_minimal_gguf(path: Path, arch: str, template: str) -> None:
    def kv_str(k: str, v: str) -> bytes:
        kb = k.encode("utf-8")
        vb = v.encode("utf-8")
        return struct.pack("<Q", len(kb)) + kb + struct.pack("<I", 8) + struct.pack("<Q", len(vb)) + vb

    header = b"GGUF" + struct.pack("<IQQ", 3, 0, 2)
    path.write_bytes(header + kv_str("general.architecture", arch) + kv_str("tokenizer.chat_template", template))


class CheckModelguardTemplatesTest(unittest.TestCase):
    def test_extract_and_export_gguf_and_dir_templates(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            gguf = root / "sample.gguf"
            tpl = "{% for m in messages %}{{ m.content }}{% endfor %}"
            _write_minimal_gguf(gguf, "qwen35", tpl)

            got_tpl, got_arch = tool.extract_chat_template(gguf)
            self.assertEqual(got_tpl, tpl)
            self.assertEqual(got_arch, "qwen35")

            corpus = root / "corpus"
            entry = tool.export_benign_template(gguf, corpus_dir=corpus, slug="sample-qwen35", model_id="sample")
            self.assertEqual(entry["family"], "qwen35")
            self.assertEqual(entry["sha256"], hashlib.sha256(tpl.encode("utf-8")).hexdigest())
            manifest = json.loads((corpus / "manifest.json").read_text(encoding="utf-8"))
            self.assertEqual(len(manifest["templates"]), 1)
            self.assertEqual((corpus / "sample-qwen35.jinja").read_text(encoding="utf-8"), tpl)

    def test_discover_mixed_dir_and_fail_on_block(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            m1 = root / "m1"
            m1.mkdir()
            _write_minimal_gguf(m1 / "a.gguf", "qwen35", "{{ messages }}")
            (m1 / "chat_template.jinja").write_text("{{ messages }}", encoding="utf-8")
            m2 = root / "m2"
            m2.mkdir()
            (m2 / "tokenizer_config.json").write_text(json.dumps({"chat_template": "{{ messages }}"}), encoding="utf-8")

            targets = tool.discover_model_targets(root)
            self.assertEqual(len(targets), 3)
            self.assertIn((m1 / "a.gguf").resolve(), targets)
            self.assertIn(m1.resolve(), targets)
            self.assertIn(m2.resolve(), targets)

            def fake_runner(target: Path, *, repo_root: Path, inferyard_bin: str = "") -> tool.AuditResult:
                if target.name == "a.gguf":
                    return {
                        "target": str(target),
                        "exit_code": 2,
                        "verdict": "block",
                        "template_sha256": "",
                        "can_override": True,
                        "findings": [{"code": "chat_template_injection"}],
                    }
                return {
                    "target": str(target),
                    "exit_code": 0,
                    "verdict": "pass",
                    "template_sha256": "",
                    "can_override": True,
                    "findings": [],
                }

            results = tool.audit_models_dir(root, repo_root=root, runner=fake_runner)
            self.assertEqual(sum(1 for r in results if r["verdict"] == "block"), 1)


if __name__ == "__main__":
    unittest.main()
