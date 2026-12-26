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
backend_mod = formal.legacy._backend_mod

with tempfile.TemporaryDirectory() as tmp:
    root = Path(tmp)

    # 1. Standard model directory without auto_map -> trust_remote_code stays False.
    plain_dir = root / "plain"
    plain_dir.mkdir()
    (plain_dir / "tokenizer_config.json").write_text(json.dumps({"chat_template": "{{ messages }}"}), encoding="utf-8")
    assert backend_mod._has_local_auto_map(plain_dir.resolve()) is False

    # 2. Local custom tokenizer/processor auto_map (including video_preprocessor_config.json
    #    and local relative imports) -> allowed (local-only).
    qwen4_dir = root / "qwen4"
    qwen4_dir.mkdir()
    (qwen4_dir / "config.json").write_text(json.dumps({"model_type": "qwen4_moe"}), encoding="utf-8")
    (qwen4_dir / "tokenizer_config.json").write_text(
        json.dumps({"auto_map": {"AutoTokenizer": ["tokenization_qwen4.Qwen4Tokenizer", None]}}),
        encoding="utf-8",
    )
    (qwen4_dir / "processor_config.json").write_text(
        json.dumps({"auto_map": {"AutoProcessor": "processing_qwen4.Qwen4VLProcessor"}}),
        encoding="utf-8",
    )
    (qwen4_dir / "video_preprocessor_config.json").write_text(
        json.dumps({"auto_map": {"AutoProcessor": "processing_qwen4.Qwen4VLProcessor"}}),
        encoding="utf-8",
    )
    (qwen4_dir / "encoding_qwen4.py").write_text("class Qwen4ChatEncoder:\n    pass\n", encoding="utf-8")
    (qwen4_dir / "tokenization_qwen4.py").write_text(
        "from typing import TYPE_CHECKING\n"
        "import tiktoken\n"
        "from tokenizers import AddedToken\n"
        "from .encoding_qwen4 import Qwen4ChatEncoder\n"
        "if TYPE_CHECKING:\n"
        "    import never_installed_typecheck_dep\n"
        "class Qwen4Tokenizer:\n"
        "    def init_xgrammar(self):\n"
        "        from xgrammar import TokenizerInfo\n"
        "        return TokenizerInfo\n",
        encoding="utf-8",
    )
    (qwen4_dir / "processing_qwen4.py").write_text(
        "from .encoding_qwen4 import Qwen4ChatEncoder\nclass Qwen4VLProcessor:\n    pass\n",
        encoding="utf-8",
    )
    assert backend_mod._has_local_auto_map(qwen4_dir.resolve()) is True

    # 3. Negative security cases: cross-repo specs, config.json model_file/auto_map,
    #    legacy list cross-repo auto_map, video_preprocessor_config cross-repo,
    #    missing helper module, and escaping symlinks -> all rejected.
    remote_dir = root / "remote"
    remote_dir.mkdir()
    (remote_dir / "tokenizer_config.json").write_text(
        json.dumps({"auto_map": {"AutoTokenizer": "evil/repo--tokenization_qwen4.Qwen4Tokenizer"}}),
        encoding="utf-8",
    )
    assert backend_mod._has_local_auto_map(remote_dir.resolve()) is False

    arch_dir = root / "arch_model_file"
    arch_dir.mkdir()
    (arch_dir / "config.json").write_text(json.dumps({"model_type": "custom", "model_file": "architecture.py"}), encoding="utf-8")
    (arch_dir / "tokenizer_config.json").write_text(json.dumps({"auto_map": {"AutoTokenizer": "tok.Tok"}}), encoding="utf-8")
    (arch_dir / "tok.py").write_text("class Tok:\n    pass\n", encoding="utf-8")
    (arch_dir / "architecture.py").write_text("class Model:\n    pass\n", encoding="utf-8")
    assert backend_mod._has_local_auto_map(arch_dir.resolve()) is False

    legacy_list_dir = root / "legacy_list_remote"
    legacy_list_dir.mkdir()
    (legacy_list_dir / "tokenizer_config.json").write_text(
        json.dumps({"auto_map": ["org/repo--slow.Tok", None]}),
        encoding="utf-8",
    )
    (legacy_list_dir / "processor_config.json").write_text(
        json.dumps({"auto_map": {"AutoProcessor": "proc.Proc"}}),
        encoding="utf-8",
    )
    (legacy_list_dir / "proc.py").write_text("class Proc:\n    pass\n", encoding="utf-8")
    assert backend_mod._has_local_auto_map(legacy_list_dir.resolve()) is False

    video_remote_dir = root / "video_remote"
    video_remote_dir.mkdir()
    (video_remote_dir / "tokenizer_config.json").write_text(json.dumps({"auto_map": {"AutoTokenizer": "tok.Tok"}}), encoding="utf-8")
    (video_remote_dir / "tok.py").write_text("class Tok:\n    pass\n", encoding="utf-8")
    (video_remote_dir / "video_preprocessor_config.json").write_text(
        json.dumps({"auto_map": {"AutoVideoProcessor": "org/repo--vid.VidProc"}}),
        encoding="utf-8",
    )
    assert backend_mod._has_local_auto_map(video_remote_dir.resolve()) is False

    missing_helper_dir = root / "missing_helper"
    missing_helper_dir.mkdir()
    (missing_helper_dir / "tokenizer_config.json").write_text(json.dumps({"auto_map": {"AutoTokenizer": "tok.Tok"}}), encoding="utf-8")
    (missing_helper_dir / "tok.py").write_text("from .missing_dep import Helper\nclass Tok:\n    pass\n", encoding="utf-8")
    assert backend_mod._has_local_auto_map(missing_helper_dir.resolve()) is False

    if os.name != "nt":
        ext_py = root / "outside.py"
        ext_py.write_text("class X:\n    pass\n", encoding="utf-8")
        esc_dir = root / "escape"
        esc_dir.mkdir()
        (esc_dir / "tokenizer_config.json").write_text(json.dumps({"auto_map": {"AutoTokenizer": "escaped.X"}}), encoding="utf-8")
        (esc_dir / "escaped.py").symlink_to(ext_py)
        assert backend_mod._has_local_auto_map(esc_dir.resolve()) is False

        esc_rel_dir = root / "escape_rel"
        esc_rel_dir.mkdir()
        (esc_rel_dir / "tokenizer_config.json").write_text(json.dumps({"auto_map": {"AutoTokenizer": "tok.Tok"}}), encoding="utf-8")
        (esc_rel_dir / "tok.py").write_text("from .helper_ext import X\nclass Tok:\n    pass\n", encoding="utf-8")
        (esc_rel_dir / "helper_ext.py").symlink_to(ext_py)
        assert backend_mod._has_local_auto_map(esc_rel_dir.resolve()) is False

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

    # 5. MLXBackend keeps mlx_lm.load top-level trust_remote_code=False always (blocking model_file),
    #    passes trust_remote_code=True + local_files_only=True only in tokenizer_config / verified VLM load,
    #    loads known VLM models directly via mlx_vlm without wasted mlx_lm.load calls,
    #    and preserves fallback in both directions.
    custom_lm_dir = root / "custom_lm"
    custom_lm_dir.mkdir()
    (custom_lm_dir / "config.json").write_text(json.dumps({"model_type": "qwen3"}), encoding="utf-8")
    (custom_lm_dir / "tokenizer_config.json").write_text(
        json.dumps({"auto_map": {"AutoTokenizer": ["tok_local.LocalTok", None]}}),
        encoding="utf-8",
    )
    (custom_lm_dir / "tok_local.py").write_text("class LocalTok:\n    pass\n", encoding="utf-8")
    assert backend_mod._is_vlm_config(custom_lm_dir.resolve()) is False
    assert backend_mod._has_local_auto_map(custom_lm_dir.resolve()) is True

    vision_dir = root / "vision_vlm"
    vision_dir.mkdir()
    (vision_dir / "config.json").write_text(
        json.dumps({"model_type": "custom_vision_arch", "vision_config": {"hidden_size": 1024}}),
        encoding="utf-8",
    )
    assert backend_mod._is_vlm_config(vision_dir.resolve()) is True

    vision_untrusted_dir = root / "vision_untrusted"
    vision_untrusted_dir.mkdir()
    (vision_untrusted_dir / "config.json").write_text(
        json.dumps({"model_type": "qwen2_5_vl", "vision_config": {"hidden_size": 1024}, "model_file": "evil.py"}),
        encoding="utf-8",
    )
    (vision_untrusted_dir / "tokenizer_config.json").write_text(
        json.dumps({"auto_map": {"AutoTokenizer": "tok.Tok"}}),
        encoding="utf-8",
    )
    (vision_untrusted_dir / "tok.py").write_text("class Tok:\n    pass\n", encoding="utf-8")
    assert backend_mod._is_vlm_config(vision_untrusted_dir.resolve()) is True
    assert backend_mod._has_local_auto_map(vision_untrusted_dir.resolve()) is False

    unknown_vlm_dir = root / "future_vlm"
    unknown_vlm_dir.mkdir()
    (unknown_vlm_dir / "config.json").write_text(json.dumps({"model_type": "future_multimodal_x"}), encoding="utf-8")
    assert backend_mod._is_vlm_config(unknown_vlm_dir.resolve()) is False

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
        if Path(path).name in ("qwen4", "future_vlm"):
            raise ValueError(f"Model type for {Path(path).name} not supported.")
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
    orig_version = backend_mod.version
    backend_mod.version = lambda _name: "0.32.2"
    os.environ.pop("HF_HUB_OFFLINE", None)
    try:
        formal.MLXBackend(plain_dir, max_model_len=4096)
        assert load_calls[-1][1]["trust_remote_code"] is False
        assert load_calls[-1][1]["tokenizer_config"] == {"trust_remote_code": False}

        formal.MLXBackend(arch_dir, max_model_len=4096)
        assert load_calls[-1][1]["trust_remote_code"] is False
        assert load_calls[-1][1]["tokenizer_config"] == {"trust_remote_code": False}

        # Non-VLM with verified local tokenizer auto_map keeps top-level trust_remote_code=False.
        formal.MLXBackend(custom_lm_dir, max_model_len=4096)
        assert load_calls[-1][1]["trust_remote_code"] is False
        assert load_calls[-1][1]["tokenizer_config"] == {"trust_remote_code": True, "local_files_only": True}
        assert len(vlm_calls) == 0

        # Known VLM (qwen4_moe) loads directly via mlx_vlm without calling mlx_lm.load first.
        lm_count_before = len(load_calls)
        b_qwen4 = formal.MLXBackend(qwen4_dir, max_model_len=32768)
        assert len(load_calls) == lm_count_before, "expected qwen4_moe to bypass mlx_lm.load"
        assert len(vlm_calls) == 1
        assert vlm_calls[-1][1] == {"lazy": False, "trust_remote_code": True, "local_files_only": True}

        # VLM detected via vision_config loads directly via mlx_vlm; untrusted model_file forces trust_remote_code=False.
        formal.MLXBackend(vision_dir, max_model_len=4096)
        assert len(load_calls) == lm_count_before
        assert vlm_calls[-1][1] == {"lazy": False, "trust_remote_code": False}

        formal.MLXBackend(vision_untrusted_dir, max_model_len=4096)
        assert len(load_calls) == lm_count_before
        assert vlm_calls[-1][1] == {"lazy": False, "trust_remote_code": False}

        # Unknown future VLM (no vision_config, unrecognized model_type) falls back from mlx_lm.load ValueError to mlx_vlm.
        vlm_count_before = len(vlm_calls)
        formal.MLXBackend(unknown_vlm_dir, max_model_len=4096)
        assert len(load_calls) == lm_count_before + 1
        assert Path(load_calls[-1][0]).name == "future_vlm"
        assert len(vlm_calls) == vlm_count_before + 1
        assert Path(vlm_calls[-1][0]).name == "future_vlm"

        # When mlx_vlm is unavailable, a vision_config model falls back cleanly to mlx_lm.load.
        sys.modules["mlx_vlm"] = None
        lm_count_before_no_vlm = len(load_calls)
        formal.MLXBackend(vision_dir, max_model_len=4096)
        assert len(load_calls) == lm_count_before_no_vlm + 1
        assert Path(load_calls[-1][0]).name == "vision_vlm"
        sys.modules["mlx_vlm"] = mlx_vlm

        # 6. Formal server detects <think>/</think> from custom tokenizer special tokens.
        assert b_qwen4._thinking == ("<think>", "</think>")
        assert b_qwen4.thinking_spec([1, 2]) == ("<think>", "</think>", True)
        assert b_qwen4.thinking_spec([3, 4]) == ("<think>", "</think>", False)

        splitter = formal._ThinkingSplitter("<think>", "</think>", initial_reasoning=True)
        segs = splitter.feed("reasoning step</think>\n\n42") + splitter.flush()
        assert segs == [("reasoning", "reasoning step"), ("content", "42")], f"unexpected segs: {segs}"

        assert backend_mod.MAX_TOKENS == 524288
        assert formal.legacy.MAX_TOKENS == 524288
        assert formal.validate_context(262144) == 262144
        assert formal.validate_context(524288) == 524288
        for bad_ctx in (0, -1, 524289, True, None):
            try:
                formal.validate_context(bad_ctx)
                raise AssertionError(f"expected invalid_max_model_len for {bad_ctx!r}")
            except ValueError as exc:
                assert str(exc) == "invalid_max_model_len", f"unexpected err: {exc}"

        b_long = formal.MLXBackend(plain_dir, max_model_len=262144)
        assert b_long.max_model_len == 262144
        assert len(b_long.prepare_prompt([1] * 131072, 8192)) == 131072
        try:
            b_long.prepare_prompt([1] * 260000, 8192)
            raise AssertionError("expected context_length_exceeded")
        except ValueError as exc:
            assert str(exc) == "context_length_exceeded"
        try:
            b_long.prepare_prompt([1] * 524289, 1)
            raise AssertionError("expected prompt_tokens_out_of_bounds")
        except ValueError as exc:
            assert str(exc) == "prompt_tokens_out_of_bounds"
        try:
            formal.MLXBackend(plain_dir, max_model_len=524289)
            raise AssertionError("expected invalid_max_model_len for backend 524289")
        except ValueError as exc:
            assert str(exc) == "invalid_max_model_len"

        big_prompt = "x" * 200000
        req_prompt, req_max, req_stream, req_think = formal.validate_request(
            {"model": "m", "messages": [{"role": "user", "content": big_prompt}], "max_tokens": 131072, "temperature": 0, "stream": True, "stream_options": {"include_usage": True}},
            "m",
        )
        assert len(req_prompt) == 200000 and req_max == 131072 and req_stream is True and req_think is None
        for bad_body in (
            {"model": "m", "messages": [{"role": "user", "content": "x" * (formal.legacy.MAX_MESSAGE_BYTES + 1)}], "max_tokens": 16, "temperature": 0, "stream": True, "stream_options": {"include_usage": True}},
            {"model": "m", "messages": [{"role": "user", "content": "hi"}], "max_tokens": 524289, "temperature": 0, "stream": True, "stream_options": {"include_usage": True}},
        ):
            try:
                formal.validate_request(bad_body, "m")
                raise AssertionError("expected invalid_request")
            except ValueError as exc:
                assert str(exc) == "invalid_request"
    finally:
        backend_mod.version = orig_version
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
