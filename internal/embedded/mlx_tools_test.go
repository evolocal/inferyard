package embedded

import (
	"os/exec"
	"testing"
)

const mlxToolsUnitPyTest = `
import importlib.util, json, sys, tempfile, types
from pathlib import Path

formal_path = Path(sys.argv[1])
spec = importlib.util.spec_from_file_location("inferyard_mlx_formal_tools", formal_path)
formal = importlib.util.module_from_spec(spec)
spec.loader.exec_module(formal)
tools_mod = formal.legacy._tools_mod
backend_mod = formal.legacy._backend_mod

splitter = tools_mod.ToolCallSplitter("<tool_call>", "</tool_call>")
raw = 'prefix <tool_call>{"name":"a","arguments":{"x":1}}</tool_call> mid <tool_call>{"name":"b","arguments":{}}</tool_call> tail'
events = []
for ch in raw:
    events.extend(splitter.feed(ch))
events.extend(splitter.flush())
content = "".join(v for k, v in events if k == "content")
calls = [v for k, v in events if k == "tool_call"]
assert content == "prefix  mid  tail", f"content={content!r}"
assert len(calls) == 2, f"calls={calls!r}"

unclosed = tools_mod.ToolCallSplitter("<tool_call>", "</tool_call>")
u_ev = unclosed.feed("hi <tool_call>partial") + unclosed.flush()
assert "".join(v for k, v in u_ev if k == "content") == "hi <tool_call>partial"

def parse_json_tc(text, tools):
    obj = json.loads(text)
    return {"name": obj["name"], "arguments": obj["arguments"]}

stream_out = tools_mod.format_tool_calls(parse_json_tc, calls, None, streaming=True, start_index=0)
assert len(stream_out) == 2
assert stream_out[0]["index"] == 0 and stream_out[1]["index"] == 1
assert stream_out[0]["function"]["name"] == "a"
assert json.loads(stream_out[0]["function"]["arguments"]) == {"x": 1}
assert tools_mod.format_tool_calls(parse_json_tc, ["{bad json"], None, streaming=False) == []

msgs = [
    {"role": "system", "content": "sys"},
    {"role": "user", "content": "u1"},
    {
        "role": "assistant",
        "content": "",
        "tool_calls": [
            {"id": "c1", "type": "function", "function": {"name": "run", "arguments": '{"cmd":"pwd"}'}},
            {"id": "c2", "type": "function", "function": {"name": "bad", "arguments": "{not-json"}},
        ],
    },
    {"role": "tool", "tool_call_id": "c1", "name": "run", "content": '{"ok":true}'},
]
norm = tools_mod.normalize_template_messages(msgs)
assert norm[2]["tool_calls"][0]["function"]["arguments"] == {"cmd": "pwd"}
assert norm[2]["tool_calls"][1]["function"]["arguments"] == {"_raw": "{not-json"}
assert msgs[2]["tool_calls"][0]["function"]["arguments"] == '{"cmd":"pwd"}'

captured = {}
class FakeStrictTemplateTokenizer:
    has_tool_calling = True
    tool_call_start = "<tool_call>"
    tool_call_end = "</tool_call>"
    tool_parser = staticmethod(parse_json_tc)
    def apply_chat_template(self, messages, *, tokenize=True, add_generation_prompt=True, tools=None, enable_thinking=None):
        for m in messages:
            for tc in m.get("tool_calls", []):
                if not isinstance(tc["function"]["arguments"], dict):
                    raise TypeError("arguments must be dict")
        captured["messages"] = messages
        captured["tools"] = tools
        captured["enable_thinking"] = enable_thinking
        return [10, 20, 30, 40]

b = object.__new__(backend_mod.MLXBackend)
b._vlm_processor = None
b.tokenizer = FakeStrictTemplateTokenizer()
b.max_model_len = 256
tool_defs = [{"type": "function", "function": {"name": "run", "parameters": {"type": "object"}}}]
toks = b.prepare_prompt({"messages": msgs, "tools": tool_defs}, 64, enable_thinking=True)
assert toks == [10, 20, 30, 40]
assert captured["tools"] == tool_defs and captured["enable_thinking"] is True
assert captured["messages"][2]["tool_calls"][0]["function"]["arguments"] == {"cmd": "pwd"}

with tempfile.TemporaryDirectory() as tmp:
    spec_out = tools_mod.detect_tool_spec(b.tokenizer, Path(tmp))
    assert spec_out is not None and spec_out[0] == "<tool_call>" and spec_out[1] == "</tool_call>"

for bad_body in (
    {"model": "m", "messages": [{"role": "user", "content": "hi"}], "max_tokens": 16, "temperature": 0, "stream": True, "stream_options": {"include_usage": True}, "tool_choice": "auto"},
    {"model": "m", "messages": [{"role": "tool", "content": "x", "extra": 1}], "max_tokens": 16, "temperature": 0, "stream": True, "stream_options": {"include_usage": True}},
    {"model": "m", "messages": [{"role": "assistant", "content": ""}], "max_tokens": 16, "temperature": 0, "stream": True, "stream_options": {"include_usage": True}},
    {"model": "m", "messages": [{"role": "user", "content": "hi"}], "max_tokens": 16, "temperature": 0, "stream": True, "stream_options": {"include_usage": True}, "tools": []},
):
    try:
        formal.validate_request(bad_body, "m")
        raise AssertionError(f"expected invalid_request for {bad_body!r}")
    except ValueError as exc:
        assert str(exc) == "invalid_request", f"unexpected err: {exc}"

assert tools_mod.validate_tools(tool_defs, "auto", 4096) == tool_defs
assert tools_mod.validate_tools(tool_defs, "none", 4096) is None
for unsupported_tc in ("required", {"type": "function", "function": {"name": "run"}}):
    try:
        tools_mod.validate_tools(tool_defs, unsupported_tc, 4096)
        raise AssertionError(f"expected unsupported_tool_choice for {unsupported_tc!r}")
    except ValueError as exc:
        assert str(exc) == "unsupported_tool_choice", f"unexpected err: {exc}"
`

func TestMaterializedMLXToolCallingHelpers(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	mat, err := MaterializeMLX(t.TempDir())
	if err != nil {
		t.Fatalf("MaterializeMLX: %v", err)
	}
	cmd := exec.Command(py, "-B", "-c", mlxToolsUnitPyTest, mat.FormalPath)
	out, runErr := cmd.CombinedOutput()
	if runErr != nil {
		t.Fatalf("Python MLX tool-calling unit test failed: %v\n%s", runErr, out)
	}
}
