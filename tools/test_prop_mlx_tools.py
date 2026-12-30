"""Property-based tests for embedded MLX formal server and tool-calling helpers (P-03, P-08a)."""

from __future__ import annotations

import importlib.util
import json
import random
import string
import unittest
from pathlib import Path
from types import ModuleType

type _JsonVal = str | int | float | bool | None | list[_JsonVal] | dict[str, _JsonVal]

REPO_ROOT = Path(__file__).resolve().parents[1]
ENGINE_FIT_DIR = REPO_ROOT / "internal" / "embedded" / "data" / "engine_fit"
EXPECTED_MAX_TOKENS = 524288
EXPECTED_MAX_MESSAGE_BYTES = 4 * 1024 * 1024
_ALPHABET = string.ascii_letters + string.digits + "_-"


def _load_engine_fit_module(name: str) -> ModuleType:
    path = ENGINE_FIT_DIR / f"{name}.py"
    if not path.is_file():
        raise AssertionError(f"missing engine_fit module: {path}")
    spec = importlib.util.spec_from_file_location(f"inferyard_prop_{name}", path)
    if spec is None or spec.loader is None:
        raise AssertionError(f"failed to create module spec for {path}")
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


def _rand_ident(rng: random.Random, min_len: int = 1, max_len: int = 16) -> str:
    return "".join(rng.choice(_ALPHABET) for _ in range(rng.randint(min_len, max_len)))


def _rand_text(rng: random.Random, min_len: int = 1, max_len: int = 40) -> str:
    chars = _ALPHABET + " .,:/{}[]()你好世界"
    text = "".join(rng.choice(chars) for _ in range(rng.randint(min_len, max_len)))
    return text if text.strip() else "x"


def _make_base_request(model: str, messages: list[dict[str, _JsonVal]], max_tokens: int, *, stream: bool = True) -> dict[str, _JsonVal]:
    body: dict[str, _JsonVal] = {
        "model": model,
        "messages": messages,
        "max_tokens": max_tokens,
        "temperature": 0,
        "stream": stream,
    }
    if stream:
        body["stream_options"] = {"include_usage": True}
    return body


def _make_valid_tools(rng: random.Random) -> list[dict[str, _JsonVal]]:
    tools: list[dict[str, _JsonVal]] = []
    for idx in range(rng.randint(1, 4)):
        fn: dict[str, _JsonVal] = {"name": f"fn_{idx}_{_rand_ident(rng, 2, 10)}"}
        if rng.random() < 0.7:
            fn["description"] = _rand_text(rng, 3, 24)
        if rng.random() < 0.7:
            fn["parameters"] = {"type": "object", "properties": {"q": {"type": "string"}}}
        if rng.random() < 0.5:
            fn["strict"] = rng.choice([True, False])
        tools.append({"type": "function", "function": fn})
    return tools


def _make_multiturn_messages(rng: random.Random) -> list[dict[str, _JsonVal]]:
    msgs: list[dict[str, _JsonVal]] = []
    if rng.random() < 0.6:
        msgs.append({"role": "system", "content": _rand_text(rng, 2, 30)})
    msgs.append({"role": "user", "content": _rand_text(rng, 2, 30)})
    for step in range(rng.randint(1, 3)):
        mode = rng.choice(["text", "calls", "both"])
        asst: dict[str, _JsonVal] = {"role": "assistant"}
        if mode in ("text", "both"):
            asst["content"] = _rand_text(rng, 1, 25)
        elif rng.random() < 0.5:
            asst["content"] = None
        if mode in ("calls", "both"):
            call_id = f"call_{step}_{_rand_ident(rng, 3, 8)}"
            fn_name = f"tool_{_rand_ident(rng, 2, 8)}"
            args_val: _JsonVal = json.dumps({"k": step}) if rng.random() < 0.5 else {"k": step}
            asst["tool_calls"] = [
                {"id": call_id, "type": "function", "function": {"name": fn_name, "arguments": args_val}}
            ]
            msgs.append(asst)
            tool_msg: dict[str, _JsonVal] = {"role": "tool", "content": _rand_text(rng, 0, 20) if rng.random() < 0.8 else ""}
            if rng.random() < 0.8:
                tool_msg["tool_call_id"] = call_id
            if rng.random() < 0.6:
                tool_msg["name"] = fn_name
            msgs.append(tool_msg)
        else:
            msgs.append(asst)
            msgs.append({"role": "user", "content": _rand_text(rng, 2, 25)})
    return msgs


def _coalesce_segments(segs: list[tuple[str, str]]) -> list[tuple[str, str]]:
    out: list[tuple[str, str]] = []
    for kind, val in segs:
        if kind == "content" and out and out[-1][0] == "content":
            out[-1] = ("content", out[-1][1] + val)
        else:
            out.append((kind, val))
    return out


class TestPropMLXToolsAndServer(unittest.TestCase):
    mlx_server: ModuleType
    mlx_backend: ModuleType

    @classmethod
    def setUpClass(cls) -> None:
        cls.mlx_backend = _load_engine_fit_module("mlx_backend")
        cls.mlx_server = _load_engine_fit_module("mlx_server")

    def test_prop_p08a_mlx_server_long_context_limits(self) -> None:
        seed = 20260851
        rng = random.Random(seed)

        big_ascii = "a" * EXPECTED_MAX_MESSAGE_BYTES
        boundary_tokens = [32769, 65536, 131072, 262144, EXPECTED_MAX_TOKENS, 1, 32768]
        boundary_sizes = [65537, 131072, 1024 * 1024, EXPECTED_MAX_MESSAGE_BYTES, 1, 65536]

        for trial in range(80):
            model = f"mlx-{_rand_ident(rng, 2, 12)}"
            max_tokens = (
                boundary_tokens[trial]
                if trial < len(boundary_tokens)
                else rng.randint(32769, EXPECTED_MAX_TOKENS)
            )
            msg_len = (
                boundary_sizes[trial]
                if trial < len(boundary_sizes)
                else rng.randint(65537, 512 * 1024)
            )
            content = big_ascii[:msg_len]
            body = _make_base_request(model, [{"role": "user", "content": content}], max_tokens, stream=True)
            body["temperature"] = rng.choice([0, 0.0])
            ctx = f"seed={seed} trial={trial} max_tokens={max_tokens} msg_len={msg_len}"
            try:
                got_prompt, got_tokens = self.mlx_server.validate_request(body, model)
            except ValueError as exc:
                self.fail(f"valid long-context request rejected ({exc}): {ctx}")
            self.assertEqual(got_prompt, content, msg=ctx)
            self.assertEqual(got_tokens, max_tokens, msg=ctx)
            self.assertEqual(self.mlx_server.validate_context(max_tokens), max_tokens, msg=ctx)

        self.assertEqual(getattr(self.mlx_backend, "MAX_TOKENS", None), EXPECTED_MAX_TOKENS)
        self.assertEqual(getattr(self.mlx_server, "MAX_TOKENS", None), EXPECTED_MAX_TOKENS)
        self.assertEqual(getattr(self.mlx_server, "MAX_MESSAGE_BYTES", None), EXPECTED_MAX_MESSAGE_BYTES)

        for trial in range(80):
            model = f"mlx-{_rand_ident(rng, 2, 10)}"
            kind = trial % 5
            if kind == 0:
                bad_tokens: _JsonVal = rng.randint(EXPECTED_MAX_TOKENS + 1, EXPECTED_MAX_TOKENS * 2)
                content = "ok"
            elif kind == 1:
                bad_tokens = rng.choice([0, -1, -rng.randint(2, 10000), True, False, 16.0, "16"])
                content = "ok"
            elif kind == 2:
                bad_tokens = rng.randint(1, 2048)
                content = big_ascii + ("x" * rng.randint(1, 64))
            elif kind == 3:
                bad_tokens = rng.randint(1, 2048)
                multibyte = "中" * ((EXPECTED_MAX_MESSAGE_BYTES // 3) + 1)
                self.assertLess(len(multibyte), EXPECTED_MAX_MESSAGE_BYTES)
                self.assertGreater(len(multibyte.encode("utf-8")), EXPECTED_MAX_MESSAGE_BYTES)
                content = multibyte
            else:
                bad_tokens = rng.randint(1, 2048)
                content = " \t\n\r" * rng.randint(1, 4)
            body = _make_base_request(model, [{"role": "user", "content": content}], 64, stream=True)
            body["max_tokens"] = bad_tokens
            ctx = f"seed={seed} neg_trial={trial} kind={kind} bad_tokens={bad_tokens!r}"
            with self.assertRaises(ValueError, msg=ctx) as cm:
                self.mlx_server.validate_request(body, model)
            self.assertEqual(str(cm.exception), "invalid_request", msg=ctx)
            if kind in (0, 1):
                with self.assertRaises(ValueError, msg=ctx) as cm_ctx:
                    self.mlx_server.validate_context(bad_tokens)
                self.assertEqual(str(cm_ctx.exception), "invalid_max_model_len", msg=ctx)

    def test_prop_p03_formal_request_multiturn_and_tool_choice(self) -> None:
        seed = 20260913
        rng = random.Random(seed)
        for trial in range(80):
            model = f"mlx-formal-{_rand_ident(rng, 2, 10)}"
            msgs = _make_multiturn_messages(rng)
            stream = rng.choice([True, False])
            max_tokens = rng.randint(1, EXPECTED_MAX_TOKENS)
            body = _make_base_request(model, msgs, max_tokens, stream=stream)
            tools = _make_valid_tools(rng)
            include_tools = trial < 40 or rng.random() < 0.75
            tool_choice: _JsonVal = None
            if include_tools:
                body["tools"] = tools
                tool_choice = rng.choice([None, "auto", "none"])
                if tool_choice is not None:
                    body["tool_choice"] = tool_choice
            thinking = rng.choice([None, True, False])
            if thinking is not None:
                body["chat_template_kwargs"] = {"enable_thinking": thinking}
            ctx = f"seed={seed} trial={trial} stream={stream} include_tools={include_tools} tool_choice={tool_choice!r}"
            try:
                prompt, got_max, got_stream, got_think = self.mlx_server.validate_formal_request(body, model)
            except ValueError as exc:
                self.fail(f"valid formal multi-turn/tool request rejected ({exc}): {ctx}")
            self.assertEqual(got_max, max_tokens, msg=ctx)
            self.assertEqual(got_stream, stream, msg=ctx)
            self.assertEqual(got_think, thinking, msg=ctx)
            self.assertIsInstance(prompt, dict, msg=ctx)
            assert isinstance(prompt, dict)
            self.assertEqual(len(prompt["messages"]), len(msgs), msg=ctx)
            if include_tools and tool_choice != "none":
                self.assertEqual(prompt.get("tools"), tools, msg=ctx)
            else:
                self.assertNotIn("tools", prompt, msg=ctx)

        for trial in range(60):
            model = f"mlx-tc-{_rand_ident(rng, 2, 8)}"
            msgs = [{"role": "user", "content": _rand_text(rng, 2, 20)}]
            body = _make_base_request(model, msgs, rng.randint(1, 4096), stream=rng.choice([True, False]))
            tools = _make_valid_tools(rng)
            body["tools"] = tools
            if trial % 2 == 0:
                body["tool_choice"] = "required"
            else:
                body["tool_choice"] = {"type": "function", "function": {"name": _rand_ident(rng, 2, 12)}}
            ctx = f"seed={seed} unsupported_trial={trial} tc={body['tool_choice']!r}"
            with self.assertRaises(ValueError, msg=ctx) as cm:
                self.mlx_server.validate_formal_request(body, model)
            self.assertEqual(str(cm.exception), "unsupported_tool_choice", msg=ctx)

        for trial in range(80):
            model = f"mlx-bad-{_rand_ident(rng, 2, 8)}"
            msgs = _make_multiturn_messages(rng)
            body = _make_base_request(model, msgs, rng.randint(1, 4096), stream=True)
            kind = trial % 10
            if kind == 0:
                body["tool_choice"] = rng.choice(["auto", "none", "required"])
            elif kind == 1:
                body["tools"] = []
            elif kind == 2:
                body["tools"] = _make_valid_tools(rng)
                body["tool_choice"] = f"bad_{_rand_ident(rng, 2, 8)}"
            elif kind == 3:
                body["tools"] = _make_valid_tools(rng)
                body["tool_choice"] = {"type": "function", "function": {"name": "   "}}
            elif kind == 4:
                body["tools"] = _make_valid_tools(rng)
                body["tool_choice"] = {"type": "function", "function": {"name": "ok", "extra": 1}}
            elif kind == 5:
                body["messages"] = [{"role": "developer", "content": "hi"}]
            elif kind == 6:
                body["messages"] = [{"role": "user", "content": "hi", "extra": "bad"}]
            elif kind == 7:
                body["messages"] = [{"role": "assistant", "content": "   "}]
            elif kind == 8:
                body["messages"] = [
                    {
                        "role": "assistant",
                        "content": None,
                        "tool_calls": [{"id": "c1", "type": "function", "function": {"name": "f", "arguments": 123}}],
                    }
                ]
            else:
                body["messages"] = [{"role": "tool", "content": "ok", "tool_call_id": "  "}]
            ctx = f"seed={seed} malformed_trial={trial} kind={kind}"
            with self.assertRaises(ValueError, msg=ctx) as cm:
                self.mlx_server.validate_formal_request(body, model)
            self.assertEqual(str(cm.exception), "invalid_request", msg=ctx)

    def test_prop_p03_tool_call_splitter_chunk_invariance(self) -> None:
        mlx_tools = _load_engine_fit_module("mlx_tools")
        seed = 202609131
        rng = random.Random(seed)
        tag_pairs = [
            ("<tool_call>", "</tool_call>"),
            ("<|call|>", "<|/call|>"),
            ("<<<", ">>>"),
            ("[TOOL]", "[/TOOL]"),
        ]
        for trial in range(100):
            start_tag, end_tag = tag_pairs[trial % len(tag_pairs)]
            expected: list[tuple[str, str]] = []
            pieces: list[str] = []
            for _ in range(rng.randint(0, 4)):
                prefix = _rand_text(rng, 1, 18)
                decoy = start_tag[: rng.randint(1, max(1, len(start_tag) - 1))] + "!"
                if rng.random() < 0.4:
                    prefix += decoy
                if rng.random() < 0.3:
                    prefix += end_tag
                pieces.append(prefix)
                expected.append(("content", prefix))
                payload_body = json.dumps({"name": _rand_ident(rng, 2, 8), "arguments": {"v": rng.randint(0, 99)}})
                end_decoy = end_tag[: rng.randint(1, max(1, len(end_tag) - 1))] + "X"
                payload = payload_body + (end_decoy if rng.random() < 0.5 else "")
                pieces.append(start_tag + payload + end_tag)
                expected.append(("tool_call", payload))
            tail = _rand_text(rng, 0, 15)
            if tail:
                pieces.append(tail)
                expected.append(("content", tail))
            if rng.random() < 0.35:
                dangling = start_tag + _rand_text(rng, 1, 15)
                pieces.append(dangling)
                expected.append(("content", dangling))

            full_text = "".join(pieces)
            expected_coalesced = _coalesce_segments(expected)

            ref_splitter = mlx_tools.ToolCallSplitter(start_tag, end_tag)
            ref_out = _coalesce_segments(ref_splitter.feed(full_text) + ref_splitter.flush())
            ctx = f"seed={seed} trial={trial} tags={(start_tag, end_tag)!r} text={full_text!r}"
            self.assertEqual(ref_out, expected_coalesced, msg=ctx)

            for split_mode in range(3):
                chunks: list[str] = []
                idx = 0
                while idx < len(full_text):
                    step = 1 if split_mode == 0 else rng.randint(1, 6 if split_mode == 1 else 15)
                    chunks.append(full_text[idx : idx + step])
                    idx += step
                if rng.random() < 0.3:
                    chunks.insert(rng.randint(0, len(chunks)), "")
                splitter = mlx_tools.ToolCallSplitter(start_tag, end_tag)
                streamed: list[tuple[str, str]] = []
                for chunk in chunks:
                    streamed.extend(splitter.feed(chunk))
                streamed.extend(splitter.flush())
                self.assertEqual(
                    _coalesce_segments(streamed),
                    ref_out,
                    msg=f"{ctx} split_mode={split_mode} chunks={chunks!r}",
                )

    def test_prop_p03_mlx_tools_validators_and_formatters(self) -> None:
        mlx_tools = _load_engine_fit_module("mlx_tools")
        seed = 202609132
        rng = random.Random(seed)
        for trial in range(60):
            msgs = _make_multiturn_messages(rng)
            exact_bytes = len(json.dumps(msgs, ensure_ascii=False, allow_nan=False, separators=(",", ":")).encode())
            ctx = f"seed={seed} trial={trial} exact_bytes={exact_bytes}"
            validated_msgs = mlx_tools.validate_chat_messages(msgs, exact_bytes)
            self.assertEqual(len(validated_msgs), len(msgs), msg=ctx)
            with self.assertRaises(ValueError, msg=ctx) as cm:
                mlx_tools.validate_chat_messages(msgs, exact_bytes - 1)
            self.assertEqual(str(cm.exception), "invalid_request", msg=ctx)

            tools = _make_valid_tools(rng)
            tools_bytes = len(json.dumps(tools, ensure_ascii=False, allow_nan=False, separators=(",", ":")).encode())
            self.assertEqual(mlx_tools.validate_tools(tools, "auto", tools_bytes), tools, msg=ctx)
            self.assertIsNone(mlx_tools.validate_tools(tools, "none", tools_bytes), msg=ctx)
            with self.assertRaises(ValueError, msg=ctx) as cm_t:
                mlx_tools.validate_tools(tools, "auto", tools_bytes - 1)
            self.assertEqual(str(cm_t.exception), "invalid_request", msg=ctx)

            bad_strict = [{"type": "function", "function": {"name": "ok", "strict": rng.choice([0, 1, "true"])}}]
            with self.assertRaises(ValueError, msg=ctx):
                mlx_tools.validate_tools(bad_strict, None, 4096)

            orig_snapshot = json.dumps(validated_msgs, sort_keys=True)
            norm = mlx_tools.normalize_template_messages(validated_msgs)
            self.assertEqual(json.dumps(validated_msgs, sort_keys=True), orig_snapshot, msg=ctx)
            for item in norm:
                if item.get("role") == "assistant" and "tool_calls" in item:
                    for tc in item["tool_calls"]:
                        self.assertIsInstance(tc["function"]["arguments"], dict, msg=ctx)

            raw_calls = [
                json.dumps({"name": f"f_{i}", "arguments": {"n": i}})
                for i in range(rng.randint(1, 4))
            ]
            raw_calls.append("not-json")
            start_idx = rng.randint(0, 7)

            def parser(text: str, _: list[dict[str, _JsonVal]] | None = None) -> dict[str, _JsonVal]:
                return json.loads(text)

            stream_calls = mlx_tools.format_tool_calls(parser, raw_calls, tools, streaming=True, start_index=start_idx)
            batch_calls = mlx_tools.format_tool_calls(parser, raw_calls, tools, streaming=False, start_index=start_idx)
            self.assertEqual(len(stream_calls), len(raw_calls) - 1, msg=ctx)
            self.assertEqual(len(batch_calls), len(raw_calls) - 1, msg=ctx)
            for offset, (sc, bc) in enumerate(zip(stream_calls, batch_calls, strict=True)):
                self.assertEqual(sc["index"], start_idx + offset, msg=ctx)
                self.assertNotIn("index", bc, msg=ctx)
                self.assertTrue(str(sc["id"]).startswith("call_"), msg=ctx)
                self.assertIsInstance(sc["function"]["arguments"], str, msg=ctx)


if __name__ == "__main__":
    unittest.main()
