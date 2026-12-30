"""OpenAI multi-turn chat and tool-calling helpers for the local MLX formal server."""

from __future__ import annotations

import contextlib, importlib, json, uuid
from pathlib import Path
from typing import Protocol, TypedDict

type WireScalar = str | int | float | bool | None
type WireData = WireScalar | list[WireData] | dict[str, WireData]
type ChatMessage = dict[str, WireData]


class ChatPrompt(TypedDict, total=False):
    messages: list[ChatMessage]
    tools: list[dict[str, WireData]]


class ToolParserCallable(Protocol):
    def __call__(self, text: str, tools: list[dict[str, WireData]] | None = None) -> dict[str, WireData] | list[dict[str, WireData]]: ...


type ToolSpec = tuple[str, str, ToolParserCallable]

_ALLOWED_ROLES = frozenset({"system", "user", "assistant", "tool"})
_SIMPLE_ROLE_KEYS = frozenset({"role", "content"})
_ASSISTANT_KEYS = frozenset({"role", "content", "tool_calls"})
_TOOL_MSG_KEYS = frozenset({"role", "content", "tool_call_id", "name"})
_TOOL_CALL_KEYS = frozenset({"id", "type", "function"})
_TOOL_FN_CALL_KEYS = frozenset({"name", "arguments"})
_TOOL_DEF_FN_KEYS = frozenset({"name", "description", "parameters", "strict"})
_THINK_TAG_PAIRS = (("<|channel>thought", "<channel|>"), ("<think>", "</think>"))


class _ThinkingTokenizer(Protocol):
    chat_template: str | None
    has_thinking: bool
    think_start: str | None
    think_end: str | None
    all_special_tokens: list[str] | tuple[str, ...] | set[str] | None


class _ToolTokenizer(Protocol):
    has_tool_calling: bool
    tool_call_start: str | None
    tool_call_end: str | None
    tool_parser: ToolParserCallable | None


def detect_thinking_tags(tokenizer: _ThinkingTokenizer, processor: _ThinkingTokenizer | None, model_dir: Path) -> tuple[str, str] | None:
    if getattr(tokenizer, "has_thinking", False):
        s, e = getattr(tokenizer, "think_start", None), getattr(tokenizer, "think_end", None)
        if isinstance(s, str) and s and isinstance(e, str) and e:
            return s, e
    jinja_text = None
    if (jp := model_dir / "chat_template.jinja").is_file():
        with contextlib.suppress(OSError):
            jinja_text = jp.read_text(encoding="utf-8")
    for tpl in (getattr(tokenizer, "chat_template", None), getattr(processor, "chat_template", None) if processor else None, jinja_text):
        if isinstance(tpl, str):
            for s, e in _THINK_TAG_PAIRS:
                if s in tpl and e in tpl:
                    return s, e
    if isinstance(specials := getattr(tokenizer, "all_special_tokens", None), (list, tuple, set)):
        toks = set(specials)
        for s, e in _THINK_TAG_PAIRS:
            if s in toks and e in toks:
                return s, e
    return None


def _json_byte_len(value: WireData) -> int:
    return len(json.dumps(value, ensure_ascii=False, allow_nan=False, separators=(",", ":")).encode())


def _validate_assistant_tool_calls(raw_calls: WireData) -> list[dict[str, WireData]]:
    if type(raw_calls) is not list or not raw_calls:
        raise ValueError("invalid_request")
    out: list[dict[str, WireData]] = []
    for item in raw_calls:
        if type(item) is not dict or not set(item).issubset(_TOOL_CALL_KEYS):
            raise ValueError("invalid_request")
        call_id, call_type, fn = item.get("id"), item.get("type"), item.get("function")
        if type(call_id) is not str or not call_id.strip() or call_type != "function":
            raise ValueError("invalid_request")
        if type(fn) is not dict or set(fn) != _TOOL_FN_CALL_KEYS:
            raise ValueError("invalid_request")
        fn_name, fn_args = fn.get("name"), fn.get("arguments")
        if type(fn_name) is not str or not fn_name.strip() or type(fn_args) not in (str, dict):
            raise ValueError("invalid_request")
        out.append({"id": call_id, "type": "function", "function": {"name": fn_name, "arguments": fn_args}})
    return out


def validate_chat_messages(msgs: WireData, max_bytes: int) -> list[ChatMessage]:
    if type(msgs) is not list or not msgs or _json_byte_len(msgs) > max_bytes:
        raise ValueError("invalid_request")
    out: list[ChatMessage] = []
    for msg in msgs:
        if type(msg) is not dict or "role" not in msg:
            raise ValueError("invalid_request")
        role = msg["role"]
        if type(role) is not str or role not in _ALLOWED_ROLES:
            raise ValueError("invalid_request")
        keys = set(msg)
        if role in ("system", "user"):
            content = msg.get("content")
            if keys != _SIMPLE_ROLE_KEYS or type(content) is not str or not content.strip():
                raise ValueError("invalid_request")
            out.append({"role": role, "content": content})
        elif role == "assistant":
            if not keys.issubset(_ASSISTANT_KEYS):
                raise ValueError("invalid_request")
            content = msg.get("content")
            if content is not None and type(content) is not str:
                raise ValueError("invalid_request")
            raw_calls = msg.get("tool_calls")
            calls = _validate_assistant_tool_calls(raw_calls) if raw_calls is not None else None
            if (content is None or not content.strip()) and not calls:
                raise ValueError("invalid_request")
            entry: ChatMessage = {"role": "assistant", "content": content if isinstance(content, str) else ""}
            if calls is not None:
                entry["tool_calls"] = calls
            out.append(entry)
        else:
            if not keys.issubset(_TOOL_MSG_KEYS) or "content" not in msg or type(msg["content"]) is not str:
                raise ValueError("invalid_request")
            entry = {"role": "tool", "content": msg["content"]}
            for opt in ("tool_call_id", "name"):
                if opt in msg:
                    val = msg[opt]
                    if type(val) is not str or not val.strip():
                        raise ValueError("invalid_request")
                    entry[opt] = val
            out.append(entry)
    return out


def validate_tools(raw_tools: WireData, raw_tool_choice: WireData, max_bytes: int) -> list[dict[str, WireData]] | None:
    if raw_tools is None:
        if raw_tool_choice is not None:
            raise ValueError("invalid_request")
        return None
    if type(raw_tools) is not list or not raw_tools or _json_byte_len(raw_tools) > max_bytes:
        raise ValueError("invalid_request")
    validated: list[dict[str, WireData]] = []
    for item in raw_tools:
        if type(item) is not dict or set(item) != {"type", "function"} or item["type"] != "function":
            raise ValueError("invalid_request")
        fn = item["function"]
        if type(fn) is not dict or not set(fn).issubset(_TOOL_DEF_FN_KEYS):
            raise ValueError("invalid_request")
        name = fn.get("name")
        if type(name) is not str or not name.strip():
            raise ValueError("invalid_request")
        if "description" in fn and type(fn["description"]) is not str:
            raise ValueError("invalid_request")
        if "parameters" in fn and type(fn["parameters"]) is not dict:
            raise ValueError("invalid_request")
        if "strict" in fn and type(fn["strict"]) is not bool:
            raise ValueError("invalid_request")
        validated.append({"type": "function", "function": dict(fn)})
    if raw_tool_choice is not None:
        if type(raw_tool_choice) is str:
            if raw_tool_choice == "auto":
                return validated
            if raw_tool_choice == "none":
                return None
            if raw_tool_choice == "required":
                raise ValueError("unsupported_tool_choice")
            raise ValueError("invalid_request")
        if type(raw_tool_choice) is dict:
            tc_fn = raw_tool_choice.get("function")
            if set(raw_tool_choice) != {"type", "function"} or raw_tool_choice.get("type") != "function" or type(tc_fn) is not dict or set(tc_fn) != {"name"} or type(tc_fn["name"]) is not str or not tc_fn["name"].strip():
                raise ValueError("invalid_request")
            raise ValueError("unsupported_tool_choice")
        raise ValueError("invalid_request")
    return validated


def _decode_tool_arguments(raw_args: WireData) -> dict[str, WireData]:
    if isinstance(raw_args, dict):
        return raw_args
    if not isinstance(raw_args, str):
        return {}
    stripped = raw_args.strip()
    if not stripped:
        return {}
    try:
        parsed = json.loads(stripped)
    except ValueError:
        return {"_raw": raw_args}
    return parsed if isinstance(parsed, dict) else {"_raw": raw_args}


class _ChatTemplateTokenizer(Protocol):
    def apply_chat_template(self, msgs: list[ChatMessage], **kwargs: WireData) -> list[int] | list[list[int]] | dict[str, list[int]]: ...


def apply_chat_tokens(tokenizer: _ChatTemplateTokenizer, msgs: list[ChatMessage], *, tools: list[dict[str, WireData]] | None, enable_thinking: bool | None) -> list[int] | list[list[int]] | dict[str, list[int]]:
    base_kw: dict[str, WireData] = {"tokenize": True, "add_generation_prompt": True}
    attempts: list[dict[str, WireData]] = []
    if tools is not None and enable_thinking is not None:
        attempts.append({"tools": tools, "enable_thinking": enable_thinking})
    if tools is not None:
        attempts.append({"tools": tools})
    if enable_thinking is not None:
        attempts.append({"enable_thinking": enable_thinking})
    attempts.append({})
    for opt in attempts:
        try:
            return tokenizer.apply_chat_template(msgs, **base_kw, **opt)
        except TypeError:
            continue
    return tokenizer.apply_chat_template(msgs, tokenize=True, add_generation_prompt=True)


def normalize_template_messages(messages: list[ChatMessage]) -> list[ChatMessage]:
    out: list[ChatMessage] = []
    for msg in messages:
        copied: ChatMessage = dict(msg)
        raw_calls = copied.get("tool_calls")
        if copied.get("role") == "assistant" and isinstance(raw_calls, list):
            norm_calls: list[WireData] = []
            for tc in raw_calls:
                if not isinstance(tc, dict):
                    continue
                fn = tc.get("function")
                if not isinstance(fn, dict):
                    continue
                norm_calls.append({
                    "id": tc.get("id"),
                    "type": tc.get("type", "function"),
                    "function": {"name": fn.get("name"), "arguments": _decode_tool_arguments(fn.get("arguments"))},
                })
            copied["tool_calls"] = norm_calls
        out.append(copied)
    return out


class ToolCallSplitter:
    def __init__(self, start_tag: str, end_tag: str) -> None:
        self._start, self._end, self._state, self._buf, self._tool_buf = start_tag, end_tag, "content", "", ""

    def feed(self, chunk: str) -> list[tuple[str, str]]:
        if not chunk:
            return []
        self._buf, out = self._buf + chunk, []
        while self._buf:
            if self._state == "content":
                if (pos := self._buf.find(self._start)) != -1:
                    if pos:
                        out.append(("content", self._buf[:pos]))
                    self._buf, self._state, self._tool_buf = self._buf[pos + len(self._start):], "tool", ""
                    continue
                tail = next((sz for sz in range(min(len(self._buf), len(self._start) - 1), 0, -1) if self._buf.endswith(self._start[:sz])), 0)
                if safe := len(self._buf) - tail:
                    out.append(("content", self._buf[:safe]))
                    self._buf = self._buf[safe:]
                break
            if (pos := self._buf.find(self._end)) != -1:
                out.append(("tool_call", self._tool_buf + self._buf[:pos]))
                self._buf, self._state, self._tool_buf = self._buf[pos + len(self._end):], "content", ""
                continue
            tail = next((sz for sz in range(min(len(self._buf), len(self._end) - 1), 0, -1) if self._buf.endswith(self._end[:sz])), 0)
            if safe := len(self._buf) - tail:
                self._tool_buf += self._buf[:safe]
                self._buf = self._buf[safe:]
            break
        return out

    def flush(self) -> list[tuple[str, str]]:
        if self._state == "tool":
            leftover = self._start + self._tool_buf + self._buf
            self._buf = self._tool_buf = ""
            self._state = "content"
            return [("content", leftover)] if leftover else []
        if not self._buf:
            return []
        buf, self._buf = self._buf, ""
        return [("content", buf)]


def _read_tool_parser_type(model_dir: Path) -> str | None:
    cfg_path = model_dir / "tokenizer_config.json"
    with contextlib.suppress(OSError, UnicodeError, ValueError):
        raw = json.loads(cfg_path.read_text(encoding="utf-8"))
        if isinstance(raw, dict) and isinstance(tpt := raw.get("tool_parser_type"), str) and tpt.strip():
            return tpt.strip()
    return None


def detect_tool_spec(tokenizer: _ToolTokenizer, model_dir: Path) -> ToolSpec | None:
    if getattr(tokenizer, "has_tool_calling", False):
        start, end, parser = getattr(tokenizer, "tool_call_start", None), getattr(tokenizer, "tool_call_end", None), getattr(tokenizer, "tool_parser", None)
        if isinstance(start, str) and start and isinstance(end, str) and end and callable(parser):
            return start, end, parser
    parser_type = _read_tool_parser_type(model_dir)
    if parser_type is None:
        with contextlib.suppress(ImportError, AttributeError, TypeError, ValueError):
            tu = importlib.import_module("mlx_lm.tokenizer_utils")
            infer_fn = getattr(tu, "_infer_tool_parser", None)
            if callable(infer_fn):
                inferred = infer_fn(tokenizer)
                if isinstance(inferred, str) and inferred.strip():
                    parser_type = inferred.strip()
    if not parser_type:
        return None
    with contextlib.suppress(ImportError, AttributeError):
        mod = importlib.import_module(f"mlx_lm.tool_parsers.{parser_type}")
        start, end, parser = getattr(mod, "tool_call_start", None), getattr(mod, "tool_call_end", None), getattr(mod, "parse_tool_call", None)
        if isinstance(start, str) and start and isinstance(end, str) and end and callable(parser):
            return start, end, parser
    return None


def _invoke_tool_parser(tool_parser: ToolParserCallable, text: str, tools: list[dict[str, WireData]] | None) -> WireData:
    try:
        return tool_parser(text, tools)
    except TypeError:
        return tool_parser(text)


def format_tool_calls(tool_parser: ToolParserCallable, raw_calls: list[str], tools: list[dict[str, WireData]] | None, *, streaming: bool, start_index: int = 0) -> list[dict[str, WireData]]:
    result: list[dict[str, WireData]] = []
    idx = start_index
    for raw_text in raw_calls:
        try:
            parsed = _invoke_tool_parser(tool_parser, raw_text, tools)
        except (ValueError, KeyError, TypeError):
            continue
        items = parsed if isinstance(parsed, list) else ([parsed] if isinstance(parsed, dict) else [])
        for tc in items:
            if not isinstance(tc, dict):
                continue
            name = tc.get("name")
            if not isinstance(name, str) or not name.strip():
                continue
            tc_id = tc.get("id")
            call_id = tc_id if isinstance(tc_id, str) and tc_id.strip() else f"call_{uuid.uuid4().hex[:24]}"
            raw_args = tc.get("arguments")
            if isinstance(raw_args, str):
                args_str = raw_args
            else:
                args_str = json.dumps({} if raw_args is None else raw_args, ensure_ascii=False)
            entry: dict[str, WireData] = {
                "id": call_id,
                "type": "function",
                "function": {"name": name.strip(), "arguments": args_str},
            }
            if streaming:
                entry["index"] = idx
                idx += 1
            result.append(entry)
    return result
