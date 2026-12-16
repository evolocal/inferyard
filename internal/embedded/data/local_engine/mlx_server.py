"""Operator-started local MLX formal server, standalone on Python 3.12+."""

from __future__ import annotations

import argparse
import hashlib
import importlib.util
import ipaddress
import json
import os
import queue
import re
import select
import socket
import sys
import time
import uuid
from collections.abc import Iterator, Mapping, Sequence
from pathlib import Path
from typing import TYPE_CHECKING, Protocol

if TYPE_CHECKING:
    from typing import TypeAlias

    _WireScalar: TypeAlias = str | int | float | bool | None
    _WireValue: TypeAlias = _WireScalar | Sequence["_WireValue"] | Mapping[str, "_WireValue"]

PROTOCOL = "mlx-lm-formal.v1"
DEPENDENCY = Path(__file__).resolve().parent.parent / "engine_fit" / "mlx_server.py"
_spec = importlib.util.spec_from_file_location("inferyard_bundled_mlx_queue", DEPENDENCY)
legacy = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(legacy)
GenerationQueue = legacy.GenerationQueue


class _FormalBackend(Protocol):
    version: str
    synthetic: bool
    max_model_len: int | None

    def prepare_prompt(
        self, prompt: str | list[int], max_tokens: int, *, enable_thinking: bool | None = None
    ) -> list[int]: ...
    def responses(self, prompt: str | list[int], max_tokens: int) -> Iterator[legacy._Chunk]: ...
    def synchronize(self) -> None: ...


def validate_request(body: _WireValue, model: str) -> tuple[str, int, bool, bool | None]:
    if type(body) is not dict or type(body.get("stream")) is not bool:
        raise ValueError("invalid_request")
    enable_thinking, cleaned = None, body
    if "chat_template_kwargs" in body:
        kw = body["chat_template_kwargs"]
        if type(kw) is not dict or set(kw) != {"enable_thinking"} or type(kw["enable_thinking"]) is not bool:
            raise ValueError("invalid_request")
        enable_thinking = kw["enable_thinking"]
        cleaned = {k: v for k, v in body.items() if k != "chat_template_kwargs"}
    stream = cleaned["stream"]
    if not stream:
        if "stream_options" in cleaned:
            raise ValueError("invalid_request")
        cleaned = {**cleaned, "stream": True, "stream_options": {"include_usage": True}}
    prompt, tokens = legacy.validate_request(cleaned, model)
    return prompt, tokens, stream, enable_thinking


def validate_context(value: int | None) -> int:
    if type(value) is not int or not 1 <= value <= 32768:
        raise ValueError("invalid_max_model_len")
    return value


def _suffix_prefix_len(text: str, marker: str) -> int:
    limit = min(len(text), len(marker) - 1)
    for size in range(limit, 0, -1):
        if text.endswith(marker[:size]):
            return size
    return 0


class _ThinkingTokenizer(Protocol):
    has_thinking: bool
    think_start: str | None
    think_end: str | None
    chat_template: str | None


class _TemplateOwner(Protocol):
    chat_template: str | None


class _QueueJob(Protocol):
    prompt: str | list[int]
    output: queue.Queue[tuple[str, str | tuple[str, int, int] | None]]


class _ThinkingSplitter:
    """Incrementally split model thinking blocks into reasoning vs content channels."""

    def __init__(self, start_tag: str, end_tag: str, *, initial_reasoning: bool = False) -> None:
        self._start, self._end = start_tag, end_tag
        self._state = "reasoning" if initial_reasoning else "leading"
        self._buf = ""

    def _step_leading(self, out: list[tuple[str, str]]) -> bool:
        rest = self._buf.lstrip()
        if not rest:
            return False
        if rest.startswith(self._start):
            self._buf, self._state = rest[len(self._start) :], "reasoning"
            return True
        if self._start.startswith(rest):
            return False
        out.append(("content", self._buf))
        self._buf, self._state = "", "content"
        return True

    def _step_reasoning(self, out: list[tuple[str, str]]) -> bool:
        pos = self._buf.find(self._end)
        if pos != -1:
            if pos:
                out.append(("reasoning", self._buf[:pos]))
            self._buf, self._state = self._buf[pos + len(self._end) :], "after_think"
            return True
        safe = len(self._buf) - _suffix_prefix_len(self._buf, self._end)
        if safe:
            out.append(("reasoning", self._buf[:safe]))
            self._buf = self._buf[safe:]
        return False

    def _step_after_think(self, out: list[tuple[str, str]]) -> bool:
        trimmed = self._buf.lstrip("\r\n")
        if not trimmed:
            self._buf = ""
            return False
        out.append(("content", trimmed))
        self._buf, self._state = "", "content"
        return True

    def feed(self, chunk: str) -> list[tuple[str, str]]:
        if not chunk:
            return []
        if self._state == "content":
            return [("content", chunk)]
        self._buf += chunk
        out: list[tuple[str, str]] = []
        steps = {
            "leading": self._step_leading,
            "reasoning": self._step_reasoning,
            "after_think": self._step_after_think,
        }
        while self._buf:
            step = steps.get(self._state)
            if step is None:
                out.append(("content", self._buf))
                self._buf = ""
                break
            if not step(out):
                break
        return out

    def flush(self) -> list[tuple[str, str]]:
        if not self._buf:
            return []
        buf, self._buf = self._buf, ""
        if self._state == "reasoning":
            return [("reasoning", buf)]
        if self._state == "after_think":
            trimmed = buf.lstrip("\r\n")
            return [("content", trimmed)] if trimmed else []
        return [("content", buf)]


def _tags_from_template(tpl: str | None) -> tuple[str, str] | None:
    if not isinstance(tpl, str):
        return None
    if "<|channel>thought" in tpl and "<channel|>" in tpl:
        return "<|channel>thought", "<channel|>"
    if "<think>" in tpl and "</think>" in tpl:
        return "<think>", "</think>"
    return None


def _read_template_jinja(model_dir: Path | None) -> str | None:
    if model_dir is None or not (jinja := model_dir / "chat_template.jinja").is_file():
        return None
    try:
        return jinja.read_text(encoding="utf-8")
    except OSError:
        return None


def _tags_from_special_tokens(tokenizer: _ThinkingTokenizer) -> tuple[str, str] | None:
    specials = getattr(tokenizer, "all_special_tokens", None)
    if not isinstance(specials, (list, tuple, set)):
        return None
    tokens = set(specials)
    if "<|channel>thought" in tokens and "<channel|>" in tokens:
        return "<|channel>thought", "<channel|>"
    if "<think>" in tokens and "</think>" in tokens:
        return "<think>", "</think>"
    return None


def _thinking_tags(
    tokenizer: _ThinkingTokenizer, processor: _TemplateOwner | None = None, model_dir: Path | None = None
) -> tuple[str, str] | None:
    if getattr(tokenizer, "has_thinking", False):
        start, end = getattr(tokenizer, "think_start", None), getattr(tokenizer, "think_end", None)
        if isinstance(start, str) and start and isinstance(end, str) and end:
            return start, end
    raw_tok_tpl = getattr(tokenizer, "chat_template", None)
    raw_proc_tpl = getattr(processor, "chat_template", None) if processor is not None else None
    candidates: tuple[str | None, ...] = (
        raw_tok_tpl if isinstance(raw_tok_tpl, str) else None,
        raw_proc_tpl if isinstance(raw_proc_tpl, str) else None,
        _read_template_jinja(model_dir),
    )
    for tpl in candidates:
        if (tags := _tags_from_template(tpl)) is not None:
            return tags
    return _tags_from_special_tokens(tokenizer)


class MLXBackend(legacy.MLXBackend):
    def __init__(
        self,
        model_path: str | Path,
        max_model_len: int,
        *,
        kv_bits: int | None = None,
        kv_group_size: int | None = None,
        quantized_kv_start: int | None = None,
        prefill_step_size: int | None = None,
        max_kv_size: int | None = None,
    ) -> None:
        super().__init__(
            model_path,
            max_model_len=validate_context(max_model_len),
            kv_bits=kv_bits,
            kv_group_size=kv_group_size,
            quantized_kv_start=quantized_kv_start,
            prefill_step_size=prefill_step_size,
            max_kv_size=max_kv_size,
        )
        self._model_dir = Path(model_path).resolve()
        self._thinking = _thinking_tags(self.tokenizer, self._vlm_processor, self._model_dir)

    def thinking_spec(self, prompt: str | list[int]) -> tuple[str, str, bool] | None:
        if self._thinking is None:
            return None
        start_tag, end_tag = self._thinking
        initial_reasoning = False
        if isinstance(prompt, list) and prompt and callable(getattr(self.tokenizer, "decode", None)):
            tail_ids = prompt[-32:]
            try:
                tail = self.tokenizer.decode(tail_ids, skip_special_tokens=False)
            except TypeError:
                tail = self.tokenizer.decode(tail_ids)
            if isinstance(tail, str):
                initial_reasoning = tail.rstrip().endswith(start_tag)
        return start_tag, end_tag, initial_reasoning

    def prepare_prompt(self, prompt: str | list[int], max_tokens: int, *, enable_thinking: bool | None = None) -> list[int]:
        if type(prompt) is list or enable_thinking is None:
            return super().prepare_prompt(prompt, max_tokens)
        try:
            tokens = self.tokenizer.apply_chat_template(
                [{"role": "user", "content": prompt}], tokenize=True, add_generation_prompt=True, enable_thinking=enable_thinking
            )
        except TypeError:
            return super().prepare_prompt(prompt, max_tokens)
        tokens = legacy._normalize_tokens(tokens)
        if type(tokens) is not list:
            raise ValueError("prompt_tokens_out_of_bounds")
        return super().prepare_prompt(tokens, max_tokens)


class FormalServer(legacy.DiagnosticServer):
    def __init__(self, address: tuple[str, int], backend: _FormalBackend, served_model: str, api_key: str | None = None) -> None:
        validate_context(getattr(backend, "max_model_len", None))
        super().__init__(address, backend, served_model, api_key)
        self.RequestHandlerClass = Handler
        self.source_hash = hashlib.sha256(Path(__file__).read_bytes()).hexdigest()
        self.queue_source_hash = hashlib.sha256(DEPENDENCY.read_bytes() + legacy.BACKEND_DEPENDENCY.read_bytes()).hexdigest()


class Handler(legacy.Handler):
    server: FormalServer

    def do_GET(self) -> None:
        if self.path != "/version":
            return super().do_GET()
        if not self._authorized():
            return self._reply(401, {"error": "authentication_required"})
        b = self.server.generations.backend
        payload: dict[str, _WireValue] = {
            "version": b.version, "local_engine_protocol": PROTOCOL,
            "local_engine_source_sha256": self.server.source_hash,
            "generation_queue_source_sha256": self.server.queue_source_hash,
            "synthetic": b.synthetic, "max_model_len": b.max_model_len,
        }
        et = getattr(b, "effective_tuning", None)
        if isinstance(et, Mapping):
            payload["effective_tuning"] = dict(et)
        return self._reply(200, payload)

    def _body(self) -> tuple[str, int, bool, bool | None]:
        lengths = self.headers.get_all("Content-Length", [])
        if (
            self.headers.get("Transfer-Encoding") is not None or len(lengths) != 1 or not lengths[0].isdigit()
            or not 1 <= (size := int(lengths[0])) <= legacy.MAX_BODY_BYTES
            or self.headers.get_content_type() != "application/json"
        ):
            raise ValueError("invalid_request_body")
        raw = self.rfile.read(size)
        if len(raw) != size:
            raise ValueError("incomplete_request_body")
        body = json.loads(raw.decode(), object_pairs_hook=legacy._object, parse_constant=legacy._constant)
        return validate_request(body, self.server.served_model)

    def _check_connected(self) -> None:
        readable, _, _ = select.select([self.connection], [], [], 0)
        if readable and not self.connection.recv(1, socket.MSG_PEEK):
            raise ConnectionError("client_disconnected")

    def do_POST(self) -> None:
        if not self._authorized():
            return self._reply(401, {"error": "authentication_required"})
        if self.path != "/v1/chat/completions":
            return self._reply(404, {"error": "unknown_endpoint"})
        try:
            prompt, tokens, stream, enable_thinking = self._body()
            job = self.server.generations.submit(prompt, tokens, enable_thinking=enable_thinking)
        except (ValueError, UnicodeError, TimeoutError) as exc:
            return self._reply(400, {"error": "context_length_exceeded" if str(exc) == "context_length_exceeded" else "invalid_request"})
        except queue.Full:
            return self._reply(429, {"error": "generation_queue_full"})
        except RuntimeError:
            return self._reply(503, {"error": "service_poisoned"})
        completed = False
        try:
            if stream:
                self.send_response(200)
                for k, v in (("Content-Type", "text/event-stream"), ("Cache-Control", "no-cache"), ("Connection", "close")):
                    self.send_header(k, v)
                self.end_headers()
            completed = self._respond(job, stream)
        except (OSError, TimeoutError):  # fmt: skip
            pass
        finally:
            if not completed:
                job.cancelled.set()
                with self.server.generations.lock:
                    self.server.generations.poisoned = True

    def _make_splitter(self, prompt: str | list[int]) -> _ThinkingSplitter | None:
        spec_fn = getattr(self.server.generations.backend, "thinking_spec", None)
        spec = spec_fn(prompt) if callable(spec_fn) else None
        return _ThinkingSplitter(spec[0], spec[1], initial_reasoning=spec[2]) if spec is not None else None

    def _emit_segments(
        self,
        base: dict[str, str | int],
        stream: bool,
        segments: list[tuple[str, str]],
        content_parts: list[str],
        reasoning_parts: list[str],
    ) -> None:
        for channel, piece in segments:
            if not piece:
                continue
            if stream:
                delta = {"reasoning_content": piece} if channel == "reasoning" else {"content": piece}
                self._event({**base, "choices": [{"index": 0, "delta": delta, "finish_reason": None}]})
            elif channel == "reasoning":
                reasoning_parts.append(piece)
            else:
                content_parts.append(piece)

    def _finish_response(
        self,
        base: dict[str, str | int],
        stream: bool,
        terminal: tuple[str, int, int],
        content_parts: list[str],
        reasoning_parts: list[str],
    ) -> None:
        reason, prompt_tokens, completion_tokens = terminal
        usage = {"prompt_tokens": prompt_tokens, "completion_tokens": completion_tokens, "total_tokens": prompt_tokens + completion_tokens}
        self._check_connected()
        if stream:
            self._event({**base, "choices": [{"index": 0, "delta": {}, "finish_reason": reason}]})
            self._event({**base, "choices": [], "usage": usage})
            self.wfile.write(b"data: [DONE]\n\n")
            self.wfile.flush()
            return
        message = {"role": "assistant", "content": "".join(content_parts)}
        if reasoning_parts:
            message["reasoning_content"] = "".join(reasoning_parts)
        self._reply(200, {**base, "choices": [{"index": 0, "message": message, "finish_reason": reason}], "usage": usage})

    def _respond(self, job: _QueueJob, stream: bool) -> bool:
        base: dict[str, str | int] = {
            "id": "chatcmpl-" + uuid.uuid4().hex,
            "object": "chat.completion.chunk" if stream else "chat.completion",
            "created": int(time.time()), "model": self.server.served_model,
        }
        splitter = self._make_splitter(job.prompt)
        content_parts: list[str] = []
        reasoning_parts: list[str] = []
        while True:
            self._check_connected()
            try:
                kind, value = job.output.get(timeout=0.1)
            except queue.Empty:
                if stream:
                    self.wfile.write(b": generation pending\n\n")
                    self.wfile.flush()
                continue
            if kind == "error":
                if not stream:
                    self._reply(500, {"error": "generation_failed"})
                return False
            if kind == "text" and isinstance(value, str):
                segs = splitter.feed(value) if splitter is not None else [("content", value)]
                self._emit_segments(base, stream, segs, content_parts, reasoning_parts)
                continue
            if splitter is not None:
                self._emit_segments(base, stream, splitter.flush(), content_parts, reasoning_parts)
            assert isinstance(value, tuple)
            self._finish_response(base, stream, value, content_parts, reasoning_parts)
            return True


def main() -> int:
    p = argparse.ArgumentParser(description=__doc__)
    for flag, kw in (
        ("--model", {"required": True, "type": Path}), ("--host", {"default": "127.0.0.1"}),
        ("--port", {"required": True, "type": int}), ("--served-model-name", {"required": True}),
        ("--api-key-env", {}), ("--max-model-len", {"required": True, "type": int}),
        ("--kv-bits", {"type": int}), ("--kv-group-size", {"type": int}),
        ("--quantized-kv-start", {"type": int}), ("--prefill-step-size", {"type": int}),
        ("--max-kv-size", {"type": int}),
    ):
        p.add_argument(flag, **kw)
    args = p.parse_args()
    try:
        validate_context(args.max_model_len)
        if sys.platform != "darwin" or not 1 <= args.port <= 65535 or not ipaddress.ip_address(args.host).is_loopback:
            raise ValueError("native_macos_loopback_port_required")
        if not args.served_model_name.strip() or len(args.served_model_name.encode()) > 4096:
            raise ValueError("invalid_served_model")
        key = None
        if args.api_key_env:
            if not re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]*", args.api_key_env):
                raise ValueError("invalid_api_key_environment")
            key = os.environ.get(args.api_key_env)
            if not key or len(key) > 512 or any(not 33 <= ord(c) <= 126 for c in key):
                raise ValueError("invalid_api_key_environment")
        backend = MLXBackend(
            args.model,
            max_model_len=args.max_model_len,
            kv_bits=args.kv_bits,
            kv_group_size=args.kv_group_size,
            quantized_kv_start=args.quantized_kv_start,
            prefill_step_size=args.prefill_step_size,
            max_kv_size=args.max_kv_size,
        )
        print(
            f"[inferyard-mlx-formal] max_model_len={backend.max_model_len} "
            f"effective_tuning={json.dumps(backend.effective_tuning, sort_keys=True)}",
            file=sys.stderr,
            flush=True,
        )
        with FormalServer((args.host, args.port), backend, args.served_model_name, key) as server:
            server.serve_forever()
    except KeyboardInterrupt:
        return 130
    # pluvy: ignore-next-line flow.swallow -- top-level CLI main logs startup or runtime failures to stderr and exits with code 2
    except Exception as exc:
        detail = " ".join(str(exc).splitlines())[:240]
        print(f"mlx_formal_server_startup_or_runtime_failed: {type(exc).__name__}: {detail}" if detail else f"mlx_formal_server_startup_or_runtime_failed: {type(exc).__name__}", file=sys.stderr)
        return 2
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
