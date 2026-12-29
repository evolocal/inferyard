package embedded

import (
	"os/exec"
	"testing"
)

const mlxMultimodalPyTest = `
import base64, importlib.util, io, sys, types
from pathlib import Path

formal_path = Path(sys.argv[1])
spec = importlib.util.spec_from_file_location("inferyard_mlx_formal_mm", formal_path)
formal = importlib.util.module_from_spec(spec)
spec.loader.exec_module(formal)
backend_mod = formal.legacy._backend_mod

tiny_png = base64.b64decode(
    "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
)
data_uri = "data:image/png;base64," + base64.b64encode(tiny_png).decode("ascii")

body = {
    "model": "qwen-vl",
    "messages": [
        {
            "role": "user",
            "content": [
                {"type": "image_url", "image_url": {"url": data_uri}},
                {"type": "text", "text": "describe this image"},
            ],
        }
    ],
    "max_tokens": 64,
    "temperature": 0,
    "stream": True,
    "stream_options": {"include_usage": True},
}
req_prompt, req_max, req_stream, req_think = formal.validate_request(body, "qwen-vl")
assert isinstance(req_prompt, dict)
assert req_prompt["text"] == "describe this image"
assert req_prompt["images"] == [data_uri]
assert req_max == 64 and req_stream is True and req_think is None

for bad_content in (
    [],
    [{"type": "text", "text": "only text"}],
    [{"type": "image_url", "image_url": {"url": "http://127.0.0.1/ssrf.png"}}, {"type": "text", "text": "x"}],
    [{"type": "image_url", "image_url": {"url": "file:///etc/passwd"}}, {"type": "text", "text": "x"}],
    [{"type": "image_url", "image_url": {"url": data_uri}}],
):
    bad_body = dict(body, messages=[{"role": "user", "content": bad_content}])
    try:
        formal.validate_request(bad_body, "qwen-vl")
        raise AssertionError(f"expected invalid_request for {bad_content!r}")
    except ValueError as exc:
        assert str(exc) == "invalid_request", f"unexpected err: {exc}"

text_only = object.__new__(backend_mod.MLXBackend)
text_only._vlm_processor = None
text_only.max_model_len = 4096
try:
    text_only.prepare_prompt(req_prompt, 64)
    raise AssertionError("expected multimodal_not_supported for text-only backend")
except ValueError as exc:
    assert str(exc) == "multimodal_not_supported", f"unexpected err: {exc}"

fake_pil_mod = types.ModuleType("PIL")
fake_img_mod = types.ModuleType("PIL.Image")
class FakeImg:
    def __init__(self, raw):
        self.raw = raw
    def __enter__(self):
        return self
    def __exit__(self, *args):
        return False
    def convert(self, mode):
        return ("RGB", len(self.raw))
fake_img_mod.open = lambda buf: FakeImg(buf.read())
fake_pil_mod.Image = fake_img_mod

fake_vlm_pkg = types.ModuleType("mlx_vlm")
fake_prompt_utils = types.ModuleType("mlx_vlm.prompt_utils")
fake_vlm_utils = types.ModuleType("mlx_vlm.utils")
def fake_apply_chat_template(proc, cfg, text, num_images=0, return_messages=False, **kw):
    if return_messages:
        return [{"role": "user", "content": [{"type": "image"}] * num_images + [{"type": "text", "text": text}]}]
    return f"<img:{num_images}>{text}"
fake_prompt_utils.apply_chat_template = fake_apply_chat_template
prep_calls = {"count": 0}
def fake_prepare_inputs(proc, images=None, prompts=None, image_token_index=None, add_special_tokens=False):
    prep_calls["count"] += 1
    expanded = proc(images=images, prompts=prompts)
    return {
        "input_ids": expanded,
        "pixel_values": ("px", len(images or ())),
        "attention_mask": ("mask", len(expanded)),
        "image_grid_thw": ("grid", len(images or ())),
    }
fake_vlm_utils.prepare_inputs = fake_prepare_inputs
fake_vlm_utils.should_add_special_tokens = lambda mt, proc: False
fake_vlm_pkg.prompt_utils = fake_prompt_utils
fake_vlm_pkg.utils = fake_vlm_utils

orig_mods = {k: sys.modules.get(k) for k in ("PIL", "PIL.Image", "mlx_vlm", "mlx_vlm.prompt_utils", "mlx_vlm.utils")}
sys.modules["PIL"] = fake_pil_mod
sys.modules["PIL.Image"] = fake_img_mod
sys.modules["mlx_vlm"] = fake_vlm_pkg
sys.modules["mlx_vlm.prompt_utils"] = fake_prompt_utils
sys.modules["mlx_vlm.utils"] = fake_vlm_utils
try:
    captured = {}
    vlm = object.__new__(backend_mod.MLXBackend)
    vlm._vlm_processor = types.SimpleNamespace(chat_template="<jinja>", encode=lambda s: list(range(len(s.split()))))
    vlm.tokenizer = None
    vlm.model = types.SimpleNamespace(config={"model_type": "qwen3_vl"})
    vlm.max_model_len = 4096
    vlm.sampler = object()
    vlm._generate_tuning = {}
    vlm._thinking = ("<think>", "</think>")
    def fake_gen(model, proc, *, prompt="", image=None, max_tokens=0, **kw):
        captured["prompt"] = prompt
        captured["image"] = image
        captured["max_tokens"] = max_tokens
        captured["kw"] = kw
        yield types.SimpleNamespace(text="ok", finish_reason="stop", generation_tokens=1, prompt_tokens=12)
    vlm.generate = fake_gen
    prepared = vlm.prepare_prompt(req_prompt, 64)
    assert prepared["formatted_prompt"] == "<img:1>describe this image"
    assert prepared["images"] == [("RGB", len(tiny_png))]
    assert vlm.thinking_spec(prepared) == ("<think>", "</think>", False)
    resps = list(vlm.responses(prepared, 64))
    assert len(resps) == 1 and resps[0].text == "ok"
    assert captured["prompt"] == "<img:1>describe this image"
    assert captured["image"] == [("RGB", len(tiny_png))]

    over_prompt = {"text": " ".join(["tok"] * 3500), "images": [data_uri]}
    try:
        vlm.prepare_prompt(over_prompt, 1024)
        raise AssertionError("expected context_length_exceeded for multimodal budget overflow")
    except ValueError as exc:
        assert str(exc) == "context_length_exceeded", f"unexpected err: {exc}"
    exact_prompt = {"text": " ".join(["tok"] * 3072), "images": [data_uri]}
    exact_prep = vlm.prepare_prompt(exact_prompt, 1024)
    assert exact_prep["prompt_tokens"] == 3072

    class CallableProc:
        chat_template = "<jinja>"
        def __call__(self, images=None, prompts=None):
            return list(range(3072 + 512 * len(images or ())))
    vlm_exp = object.__new__(backend_mod.MLXBackend)
    vlm_exp._vlm_processor = CallableProc()
    vlm_exp.tokenizer = None
    vlm_exp.model = types.SimpleNamespace(config={"model_type": "qwen3_vl"})
    vlm_exp.max_model_len = 4096
    vlm_exp.sampler = object()
    vlm_exp._generate_tuning = {}
    vlm_exp._thinking = None
    vlm_exp.generate = fake_gen
    try:
        vlm_exp.prepare_prompt(req_prompt, 513)
        raise AssertionError("expected context_length_exceeded when expanded image tokens exceed max_model_len")
    except ValueError as exc:
        assert str(exc) == "context_length_exceeded", f"unexpected err: {exc}"
    prep_calls["count"] = 0
    exp_ok = vlm_exp.prepare_prompt(req_prompt, 512)
    assert exp_ok["prompt_tokens"] == 3584 and prep_calls["count"] == 1
    assert list(vlm_exp.responses(exp_ok, 512))[0].text == "ok"
    assert prep_calls["count"] == 1
    assert captured["kw"]["pixel_values"] == ("px", 1)
    assert captured["kw"]["image_grid_thw"] == ("grid", 1)

    py_tok = types.SimpleNamespace(
        chat_template=None,
        encode=lambda s: list(range(len(s.split()))),
        apply_chat_template=lambda msgs, tokenize=False, add_generation_prompt=True, enable_thinking=None: (
            f"<|im_start|>user\n<|image_pad|>{msgs[0]['content'][-1]['text']}<|im_end|>\n<|im_start|>assistant\n"
            + ("<think>" if enable_thinking else "<think></think>")
        ),
    )
    vlm_py = object.__new__(backend_mod.MLXBackend)
    vlm_py._vlm_processor = types.SimpleNamespace(chat_template=None)
    vlm_py.tokenizer = py_tok
    vlm_py.model = types.SimpleNamespace(config={"model_type": "qwen4_moe"})
    vlm_py.max_model_len = 4096
    vlm_py._thinking = ("<think>", "</think>")
    prep_on = vlm_py.prepare_prompt(req_prompt, 64, enable_thinking=True)
    assert prep_on["formatted_prompt"].endswith("<think>")
    assert vlm_py.thinking_spec(prep_on) == ("<think>", "</think>", True)
    prep_off = vlm_py.prepare_prompt(req_prompt, 64, enable_thinking=False)
    assert prep_off["formatted_prompt"].endswith("<think></think>")
    assert vlm_py.thinking_spec(prep_off) == ("<think>", "</think>", False)
finally:
    for k, v in orig_mods.items():
        if v is None:
            sys.modules.pop(k, None)
        else:
            sys.modules[k] = v
`

func TestMaterializedMLXMultimodalSupport(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	mat, err := MaterializeMLX(t.TempDir())
	if err != nil {
		t.Fatalf("MaterializeMLX: %v", err)
	}
	cmd := exec.Command(py, "-B", "-c", mlxMultimodalPyTest, mat.FormalPath)
	out, runErr := cmd.CombinedOutput()
	if runErr != nil {
		t.Fatalf("Python MLX multimodal test failed: %v\n%s", runErr, out)
	}
}
