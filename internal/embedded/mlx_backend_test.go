package embedded

import (
	"os/exec"
	"testing"
)

const mlxBackendBehavioralPyTest = `
import contextlib
import importlib.util
import json
import os
import sys
import tempfile
import types
from pathlib import Path

formal_path = Path(sys.argv[1])
spec = importlib.util.spec_from_file_location("formal_mlx_srv", formal_path)
formal = importlib.util.module_from_spec(spec)
spec.loader.exec_module(formal)
backend_mod = formal.legacy

with tempfile.TemporaryDirectory() as tmp:
    root = Path(tmp)

    # 1. Standard model directory without auto_map -> trust_remote_code stays False.
    plain_dir = root / "plain"
    plain_dir.mkdir()
    (plain_dir / "tokenizer_config.json").write_text(json.dumps({"chat_template": "{{ messages }}"}), encoding="utf-8")
    assert backend_mod._has_local_auto_map(plain_dir.resolve()) is False

    # 2. Local custom tokenizer/processor auto_map -> allowed (local-only).
    qwen4_dir = root / "qwen4"
    qwen4_dir.mkdir()
    (qwen4_dir / "tokenizer_config.json").write_text(
        json.dumps({"auto_map": {"AutoTokenizer": ["tokenization_qwen4.Qwen4Tokenizer", None]}}),
        encoding="utf-8",
    )
    (qwen4_dir / "processor_config.json").write_text(
        json.dumps({"auto_map": {"AutoProcessor": "processing_qwen4.Qwen4VLProcessor"}}),
        encoding="utf-8",
    )
    (qwen4_dir / "tokenization_qwen4.py").write_text(
        "from typing import TYPE_CHECKING\n"
        "import tiktoken\n"
        "from tokenizers import AddedToken\n"
        "if TYPE_CHECKING:\n"
        "    import never_installed_typecheck_dep\n"
        "class Qwen4Tokenizer:\n"
        "    def init_xgrammar(self):\n"
        "        from xgrammar import TokenizerInfo\n"
        "        return TokenizerInfo\n",
        encoding="utf-8",
    )
    (qwen4_dir / "processing_qwen4.py").write_text("class Qwen4VLProcessor:\n    pass\n", encoding="utf-8")
    assert backend_mod._has_local_auto_map(qwen4_dir.resolve()) is True

    # 3. Cross-repo remote auto_map or missing module or escaping symlink -> rejected.
    remote_dir = root / "remote"
    remote_dir.mkdir()
    (remote_dir / "tokenizer_config.json").write_text(
        json.dumps({"auto_map": {"AutoTokenizer": "evil/repo--tokenization_qwen4.Qwen4Tokenizer"}}),
        encoding="utf-8",
    )
    assert backend_mod._has_local_auto_map(remote_dir.resolve()) is False

    missing_dir = root / "missing"
    missing_dir.mkdir()
    (missing_dir / "tokenizer_config.json").write_text(
        json.dumps({"auto_map": {"AutoTokenizer": "nonexistent.Tok"}}),
        encoding="utf-8",
    )
    assert backend_mod._has_local_auto_map(missing_dir.resolve()) is False

    if os.name != "nt":
        ext_py = root / "outside.py"
        ext_py.write_text("class X:\n    pass\n", encoding="utf-8")
        esc_dir = root / "escape"
        esc_dir.mkdir()
        (esc_dir / "tokenizer_config.json").write_text(
            json.dumps({"auto_map": {"AutoTokenizer": "escaped.X"}}),
            encoding="utf-8",
        )
        (esc_dir / "escaped.py").symlink_to(ext_py)
        assert backend_mod._has_local_auto_map(esc_dir.resolve()) is False

    # 4. _module_level_imports & _scoped_local_imports ignore method-local xgrammar / TYPE_CHECKING
    #    while preserving top-level tiktoken/tokenizers and restoring transformers hook.
    imports = backend_mod._module_level_imports(qwen4_dir / "tokenization_qwen4.py")
    assert imports == ["tiktoken", "tokenizers", "typing"], f"unexpected imports: {imports}"

    dmu_mod = types.ModuleType("transformers.dynamic_module_utils")
    orig_get_imports = lambda p: ["orig_sentinel"]
    dmu_mod.get_imports = orig_get_imports
    tf_pkg = types.ModuleType("transformers")
    tf_pkg.dynamic_module_utils = dmu_mod
    sys.modules["transformers"] = tf_pkg
    sys.modules["transformers.dynamic_module_utils"] = dmu_mod

    outside_file = root / "other.py"
    outside_file.write_text("import os\n", encoding="utf-8")
    with backend_mod._scoped_local_imports(qwen4_dir.resolve(), True):
        assert dmu_mod.get_imports(qwen4_dir / "tokenization_qwen4.py") == ["tiktoken", "tokenizers", "typing"]
        assert dmu_mod.get_imports(outside_file) == ["orig_sentinel"]
    assert dmu_mod.get_imports is orig_get_imports

    # 5. MLXBackend passes trust_remote_code=True + local_files_only=True for local auto_map
    #    and falls back to mlx_vlm; keeps trust_remote_code=False for plain and remote models.
    load_calls = []
    vlm_calls = []

    class FakeTok:
        has_thinking = False
        chat_template = None
        all_special_tokens = ["<|im_end|>", "<think>", "</think>"]
        def decode(self, ids, skip_special_tokens=False):
            return "<|im_start|>assistant\n<think>" if ids == [1, 2] else "<|im_start|>assistant\n<think></think>"

    mlx_pkg = types.ModuleType("mlx")
    mlx_core = types.ModuleType("mlx.core")
    mlx_core.gpu = "gpu"
    mlx_core.new_thread_local_stream = lambda _d: "stream"
    mlx_core.stream = lambda _s: contextlib.nullcontext()
    mlx_core.synchronize = lambda _s: None
    mlx_pkg.core = mlx_core

    mlx_lm = types.ModuleType("mlx_lm")
    def fake_lm_load(path, **kw):
        load_calls.append((path, kw))
        if Path(path).name == "qwen4":
            raise ValueError("Model type qwen4_moe not supported.")
        return "lm-model", FakeTok()
    mlx_lm.load = fake_lm_load
    mlx_lm.stream_generate = lambda *a, **kw: iter(())
    mlx_lm_sample = types.ModuleType("mlx_lm.sample_utils")
    mlx_lm_sample.make_sampler = lambda temp=0: ("sampler", temp)

    mlx_vlm = types.ModuleType("mlx_vlm")
    def fake_vlm_load(path, **kw):
        vlm_calls.append((path, kw))
        return "vlm-model", types.SimpleNamespace(tokenizer=FakeTok(), chat_template=None)
    mlx_vlm.load = fake_vlm_load
    mlx_vlm.stream_generate = lambda *a, **kw: iter(())

    sys.modules["mlx"] = mlx_pkg
    sys.modules["mlx.core"] = mlx_core
    sys.modules["mlx_lm"] = mlx_lm
    sys.modules["mlx_lm.sample_utils"] = mlx_lm_sample
    sys.modules["mlx_vlm"] = mlx_vlm
    orig_version = backend_mod._backend_mod.version
    backend_mod._backend_mod.version = lambda _name: "0.32.2"
    os.environ.pop("HF_HUB_OFFLINE", None)
    try:
        b_plain = formal.MLXBackend(plain_dir, max_model_len=4096)
        assert load_calls[-1][1]["trust_remote_code"] is False
        assert load_calls[-1][1]["tokenizer_config"] == {"trust_remote_code": False}

        b_remote = formal.MLXBackend(remote_dir, max_model_len=4096)
        assert load_calls[-1][1]["trust_remote_code"] is False

        b_qwen4 = formal.MLXBackend(qwen4_dir, max_model_len=32768)
        assert load_calls[-1][1]["trust_remote_code"] is True
        assert load_calls[-1][1]["tokenizer_config"] == {"trust_remote_code": True, "local_files_only": True}
        assert len(vlm_calls) == 1
        assert vlm_calls[0][1] == {"lazy": False, "trust_remote_code": True, "local_files_only": True}

        # 6. Formal server detects <think>/</think> from custom tokenizer special tokens.
        assert b_qwen4._thinking == ("<think>", "</think>")
        assert b_qwen4.thinking_spec([1, 2]) == ("<think>", "</think>", True)
        assert b_qwen4.thinking_spec([3, 4]) == ("<think>", "</think>", False)

        splitter = formal._ThinkingSplitter("<think>", "</think>", initial_reasoning=True)
        segs = splitter.feed("reasoning step</think>\n\n42") + splitter.flush()
        assert segs == [("reasoning", "reasoning step"), ("content", "42")], f"unexpected segs: {segs}"
    finally:
        backend_mod._backend_mod.version = orig_version
`

func TestMaterializedMLXBackendCustomTokenizerAndThinking(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	mat, err := MaterializeMLX(t.TempDir())
	if err != nil {
		t.Fatalf("MaterializeMLX: %v", err)
	}
	cmd := exec.Command(py, "-B", "-c", mlxBackendBehavioralPyTest, mat.FormalPath)
	out, runErr := cmd.CombinedOutput()
	if runErr != nil {
		t.Fatalf("Python MLX backend behavioral test failed: %v\n%s", runErr, out)
	}
}
