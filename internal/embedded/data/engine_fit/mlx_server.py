"""Operator-started, local-only mlx-lm diagnostic/formal server (standalone Python 3.12+)."""

from __future__ import annotations

import argparse, hashlib, hmac, importlib.util, ipaddress, json, os, queue, re, select, socket, sys, threading, time, uuid
from collections.abc import Iterator, Mapping
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from typing import NoReturn, Protocol, TypedDict

TOOLS_DEPENDENCY = Path(__file__).resolve().parent / "mlx_tools.py"
_tools_spec = importlib.util.spec_from_file_location("inferyard_bundled_mlx_tools", TOOLS_DEPENDENCY)
_tools_mod = importlib.util.module_from_spec(_tools_spec)
_tools_spec.loader.exec_module(_tools_mod)
ChatPrompt, ToolCallSplitter, ToolSpec = _tools_mod.ChatPrompt, _tools_mod.ToolCallSplitter, _tools_mod.ToolSpec
validate_chat_messages, validate_tools, format_tool_calls = _tools_mod.validate_chat_messages, _tools_mod.validate_tools, _tools_mod.format_tool_calls

type WireScalar = str | int | float | bool | None
type WireData = WireScalar | list[WireData] | dict[str, WireData]
type JobEvent = tuple[str, str | tuple[str, int, int] | None]


class MultimodalPrompt(TypedDict):
    text: str
    images: list[str]


class _ImageLike(Protocol):
    def convert(self, mode: str) -> _ImageLike: ...


class PreparedMultimodalPrompt(TypedDict):
    formatted_prompt: str
    images: list[_ImageLike]


type PromptPayload = str | list[int] | MultimodalPrompt | PreparedMultimodalPrompt | ChatPrompt


class _BackendResponse(Protocol):
    text: str
    finish_reason: str | None
    generation_tokens: int
    prompt_tokens: int


class BackendProtocol(Protocol):
    version: str
    synthetic: bool
    max_model_len: int | None
    def prepare_prompt(self, prompt: PromptPayload, max_tokens: int, *, enable_thinking: bool | None = None) -> PromptPayload: ...
    def responses(self, prompt: PromptPayload, max_tokens: int) -> Iterator[_BackendResponse]: ...
    def synchronize(self) -> None: ...

PROTOCOL, FORMAL_PROTOCOL = "mlx-lm.v1", "mlx-lm-formal.v1"
MAX_MESSAGE_BYTES, MAX_BODY_BYTES, MAX_OUTPUT_BYTES, QUEUE_CAPACITY, SOCKET_TIMEOUT = 4 * 1024**2, 8 * 1024**2, 16 * 1024**2, 4, 10
BACKEND_DEPENDENCY = Path(__file__).resolve().parent / "mlx_backend.py"
_backend_spec = importlib.util.spec_from_file_location("inferyard_bundled_mlx_backend", BACKEND_DEPENDENCY)
_backend_mod = importlib.util.module_from_spec(_backend_spec)
_backend_spec.loader.exec_module(_backend_mod)
MAX_TOKENS, _normalize_tokens, _merge_vlm_final, MLXBackend = _backend_mod.MAX_TOKENS, _backend_mod._normalize_tokens, _backend_mod._merge_vlm_final, _backend_mod.MLXBackend

def _json(value: WireData) -> bytes: return json.dumps(value, ensure_ascii=False, allow_nan=False, separators=(",", ":")).encode()
def _object(pairs: list[tuple[str, WireData]]) -> dict[str, WireData]:
    if len(res := dict(pairs)) != len(pairs): raise ValueError("duplicate_json_key")
    return res
def _constant(_: str) -> NoReturn: raise ValueError("invalid_json_number")
def validate_context(value: int | None) -> int:
    if type(value) is not int or not 1 <= value <= MAX_TOKENS: raise ValueError("invalid_max_model_len")
    return value

_DATA_IMAGE_URI_RE = re.compile(r"^data:image/(?:png|jpeg|webp);base64,[A-Za-z0-9+/=\s]+$")

def _validate_message_content(content: WireData) -> str | MultimodalPrompt:
    if type(content) is str:
        if not content.strip() or len(content.encode()) > MAX_MESSAGE_BYTES:
            raise ValueError("invalid_request")
        return content
    if type(content) is not list or not content:
        raise ValueError("invalid_request")
    texts, images, total_bytes = [], [], 0
    for part in content:
        if type(part) is not dict or "type" not in part:
            raise ValueError("invalid_request")
        kind = part["type"]
        if kind == "text":
            if set(part) != {"type", "text"} or type(part["text"]) is not str:
                raise ValueError("invalid_request")
            total_bytes += len(part["text"].encode())
            if part["text"].strip():
                texts.append(part["text"])
        elif kind == "image_url":
            if set(part) != {"type", "image_url"} or type(part["image_url"]) is not dict:
                raise ValueError("invalid_request")
            img_obj = part["image_url"]
            if not (set(img_obj) == {"url"} or (set(img_obj) == {"url", "detail"} and type(img_obj["detail"]) is str)):
                raise ValueError("invalid_request")
            url = img_obj["url"]
            if type(url) is not str or not _DATA_IMAGE_URI_RE.fullmatch(url):
                raise ValueError("invalid_request")
            total_bytes += len(url.encode())
            images.append(url)
        else:
            raise ValueError("invalid_request")
        if total_bytes > MAX_MESSAGE_BYTES:
            raise ValueError("invalid_request")
    if not texts or not images:
        raise ValueError("invalid_request")
    return {"text": "\n".join(texts), "images": images}

def validate_request(body: WireData, model: str) -> tuple[str | MultimodalPrompt, int]:
    if type(body) is not dict or set(body) != {"model", "messages", "max_tokens", "temperature", "stream", "stream_options"} or body["model"] != model:
        raise ValueError("invalid_request")
    msgs = body["messages"]
    if (
        type(msgs) is not list or len(msgs) != 1 or type(msgs[0]) is not dict or set(msgs[0]) != {"role", "content"}
        or msgs[0]["role"] != "user" or type(body["max_tokens"]) is not int or not 1 <= body["max_tokens"] <= MAX_TOKENS
        or type(body["temperature"]) not in (int, float) or body["temperature"] != 0
        or body["stream"] is not True or type(body["stream_options"]) is not dict
        or set(body["stream_options"]) != {"include_usage"} or body["stream_options"]["include_usage"] is not True
    ):
        raise ValueError("invalid_request")
    return _validate_message_content(msgs[0]["content"]), body["max_tokens"]

def validate_formal_request(body: WireData, model: str) -> tuple[str | MultimodalPrompt | ChatPrompt, int, bool, bool | None]:
    if type(body) is not dict or type(body.get("stream")) is not bool:
        raise ValueError("invalid_request")
    enable_thinking, cleaned = None, dict(body)
    if "chat_template_kwargs" in cleaned:
        kw = cleaned.pop("chat_template_kwargs")
        if type(kw) is not dict or set(kw) != {"enable_thinking"} or type(kw["enable_thinking"]) is not bool:
            raise ValueError("invalid_request")
        enable_thinking = kw["enable_thinking"]
    has_tools = "tools" in cleaned or "tool_choice" in cleaned
    validated_tools = validate_tools(cleaned.pop("tools", None), cleaned.pop("tool_choice", None), MAX_MESSAGE_BYTES) if has_tools else None
    stream = cleaned["stream"]
    if not stream:
        if "stream_options" in cleaned:
            raise ValueError("invalid_request")
        cleaned["stream"], cleaned["stream_options"] = True, {"include_usage": True}
    msgs = cleaned.get("messages")
    if not has_tools and type(msgs) is list and len(msgs) == 1 and type(msgs[0]) is dict and msgs[0].get("role") == "user":
        prompt, max_tokens = validate_request(cleaned, model)
        return prompt, max_tokens, stream, enable_thinking
    if (
        set(cleaned) != {"model", "messages", "max_tokens", "temperature", "stream", "stream_options"}
        or cleaned["model"] != model
        or type(cleaned["max_tokens"]) is not int or not 1 <= cleaned["max_tokens"] <= MAX_TOKENS
        or type(cleaned["temperature"]) not in (int, float) or cleaned["temperature"] != 0
        or cleaned["stream"] is not True or type(cleaned["stream_options"]) is not dict
        or set(cleaned["stream_options"]) != {"include_usage"} or cleaned["stream_options"]["include_usage"] is not True
    ):
        raise ValueError("invalid_request")
    chat_msgs = validate_chat_messages(msgs, MAX_MESSAGE_BYTES)
    chat_prompt: ChatPrompt = {"messages": chat_msgs}
    if validated_tools is not None:
        chat_prompt["tools"] = validated_tools
    return chat_prompt, cleaned["max_tokens"], stream, enable_thinking

class _ThinkingSplitter:
    def __init__(self, start_tag: str, end_tag: str, *, initial_reasoning: bool = False) -> None:
        self._start, self._end, self._state, self._buf = start_tag, end_tag, ("reasoning" if initial_reasoning else "leading"), ""
    def feed(self, chunk: str) -> list[tuple[str, str]]:
        if not chunk or self._state == "content": return [("content", chunk)] if chunk else []
        self._buf, out = self._buf + chunk, []
        while self._buf:
            if self._state == "leading":
                if not (rest := self._buf.lstrip()): break
                if rest.startswith(self._start): self._buf, self._state = rest[len(self._start):], "reasoning"
                elif self._start.startswith(rest): break
                else: out.append(("content", self._buf)); self._buf, self._state = "", "content"
            elif self._state == "reasoning":
                if (pos := self._buf.find(self._end)) != -1:
                    if pos: out.append(("reasoning", self._buf[:pos]))
                    self._buf, self._state = self._buf[pos + len(self._end):], "after_think"
                    continue
                tail = next((sz for sz in range(min(len(self._buf), len(self._end) - 1), 0, -1) if self._buf.endswith(self._end[:sz])), 0)
                if safe := len(self._buf) - tail: out.append(("reasoning", self._buf[:safe])); self._buf = self._buf[safe:]
                break
            elif self._state == "after_think":
                if not (trimmed := self._buf.lstrip("\r\n")): self._buf = ""; break
                out.append(("content", trimmed)); self._buf, self._state = "", "content"
            else:
                out.append(("content", self._buf)); self._buf = ""
        return out
    def flush(self) -> list[tuple[str, str]]:
        if not self._buf: return []
        buf, self._buf = self._buf, ""
        if self._state == "reasoning": return [("reasoning", buf)]
        return ([("content", t)] if (t := buf.lstrip("\r\n")) else []) if self._state == "after_think" else [("content", buf)]

class Job:
    def __init__(self, prompt: PromptPayload, max_tokens: int) -> None:
        self.prompt, self.max_tokens, self.output, self.cancelled = prompt, max_tokens, queue.Queue(maxsize=16), threading.Event()
    def publish(self, value: JobEvent) -> None:
        while not self.cancelled.is_set():
            try:
                self.output.put(value, timeout=0.1); return
            except queue.Full:
                continue
        raise RuntimeError("client_disconnected")

class GenerationQueue:
    def __init__(self, backend: BackendProtocol) -> None:
        if not re.fullmatch(r"[0-9][A-Za-z0-9.+_-]{0,127}", backend.version): raise ValueError("invalid_backend_version")
        self.backend, self.lock, self.preparation_lock = backend, threading.Lock(), threading.Lock()
        self.jobs: queue.Queue[Job] = queue.Queue(maxsize=QUEUE_CAPACITY)
        self.running = self.waiting = 0
        self.poisoned = self.closing = False
        self.active: Job | None = None
        self.thread = threading.Thread(target=self._work, daemon=True)
        self.thread.start()
    def metrics(self) -> tuple[int, int, int]:
        with self.lock: return self.running, self.waiting, int(self.poisoned or self.closing)
    def submit(self, prompt: PromptPayload, max_tokens: int, *, enable_thinking: bool | None = None) -> Job:
        with self.lock:
            if self.poisoned or self.closing: raise RuntimeError("service_poisoned")
            if self.waiting >= QUEUE_CAPACITY: raise queue.Full
            self.waiting += 1
        admitted = False
        try:
            if getattr(self.backend, "max_model_len", None) is not None or isinstance(prompt, dict):
                with self.preparation_lock:
                    with self.lock:
                        if self.poisoned or self.closing: raise RuntimeError("service_poisoned")
                    prompt = self.backend.prepare_prompt(prompt, max_tokens, **({"enable_thinking": enable_thinking} if enable_thinking is not None else {}))
            job = Job(prompt, max_tokens)
            with self.lock:
                if self.poisoned or self.closing: raise RuntimeError("service_poisoned")
                self.jobs.put_nowait(job); admitted = True
            return job
        finally:
            if not admitted:
                with self.lock: self.waiting -= 1
    def close(self) -> None:
        with self.lock:
            self.closing = True
            if self.active: self.active.cancelled.set()
        self.thread.join(timeout=2)
    def _work(self) -> None:
        while True:
            try: job = self.jobs.get(timeout=0.1)
            except queue.Empty:
                if self.closing: return
                continue
            with self.lock:
                self.waiting -= 1
                rejected = self.poisoned or self.closing or job.cancelled.is_set()
                if not rejected: self.running, self.active = 1, job
            if rejected:
                if not job.cancelled.is_set(): job.output.put_nowait(("error", None))
                continue
            self._generate(job)
    def _generate(self, job: Job) -> None:
        iterator = terminal = None
        failed = synchronized = closed = False
        output_bytes = prior_tokens = 0
        try:
            iterator = self.backend.responses(job.prompt, job.max_tokens)
            for resp in iterator:
                if job.cancelled.is_set(): raise RuntimeError("client_disconnected")
                count, prompt = resp.generation_tokens, resp.prompt_tokens
                if terminal is not None or type(resp.text) is not str or type(count) is not int or not prior_tokens < count <= job.max_tokens or type(prompt) is not int or not 1 <= prompt <= MAX_TOKENS or resp.finish_reason not in (None, "stop", "length"):
                    raise ValueError("invalid_backend_response")
                prior_tokens = count
                if (output_bytes := output_bytes + len(_json(resp.text))) > MAX_OUTPUT_BYTES: raise ValueError("response_too_large")
                if resp.text: job.publish(("text", resp.text))
                if resp.finish_reason is not None: terminal = (resp.finish_reason, prompt, count)
            if terminal is None: raise ValueError("missing_backend_finish")
        except Exception:
            failed = True
        finally:
            try:
                if iterator is not None: iterator.close()
                closed = True
            except Exception:
                failed = True
            try:
                self.backend.synchronize(); synchronized = True
            except Exception:
                failed = True
            with self.lock:
                self.poisoned |= failed or job.cancelled.is_set()
                if synchronized and closed: self.running, self.active = 0, None
        try: job.publish(("error", None) if failed else ("done", terminal))
        except RuntimeError:
            with self.lock: self.poisoned = True

class DiagnosticServer(ThreadingHTTPServer):
    daemon_threads, block_on_close = True, False
    def __init__(self, address: tuple[str, int], backend: BackendProtocol, served_model: str, api_key: str | None = None, *, formal: bool = False, formal_file: Path | None = None) -> None:
        if formal: validate_context(getattr(backend, "max_model_len", None))
        if not ipaddress.ip_address(address[0]).is_loopback: raise ValueError("loopback_required")
        if not served_model.strip() or len(served_model.encode()) > 4096: raise ValueError("invalid_served_model")
        self.formal, self.served_model, self.api_key = formal, served_model, api_key
        self.address_family = socket.AF_INET6 if ":" in address[0] else socket.AF_INET
        queue_hash = hashlib.sha256(Path(__file__).read_bytes() + BACKEND_DEPENDENCY.read_bytes() + TOOLS_DEPENDENCY.read_bytes()).hexdigest()
        self.source_hash = hashlib.sha256(formal_file.read_bytes()).hexdigest() if (formal and formal_file) else queue_hash
        self.queue_source_hash, self.capacity, self.generations = queue_hash, threading.BoundedSemaphore(32), GenerationQueue(backend)
        try: super().__init__(address, Handler)
        except Exception: self.generations.close(); raise
    def process_request(self, request: socket.socket | tuple[bytes, socket.socket], client_address: tuple[str, int]) -> None:
        if not self.capacity.acquire(blocking=False): return self.shutdown_request(request)
        try: super().process_request(request, client_address)
        except Exception: self.capacity.release(); raise
    def process_request_thread(self, request: socket.socket | tuple[bytes, socket.socket], client_address: tuple[str, int]) -> None:
        try: super().process_request_thread(request, client_address)
        finally: self.capacity.release()
    def server_close(self) -> None:
        super().server_close(); self.generations.close()

class Handler(BaseHTTPRequestHandler):
    server: DiagnosticServer
    def setup(self) -> None: self.request.settimeout(SOCKET_TIMEOUT); super().setup()
    def log_message(self, *_: str | int | float | bool | None) -> None: pass
    def _authorized(self) -> bool:
        key, headers = self.server.api_key, self.headers.get_all("Authorization", [])
        return key is None or (len(headers) == 1 and hmac.compare_digest(headers[0].encode(), ("Bearer " + key).encode()))
    def _reply(self, status: int, body: WireData, content_type: str = "application/json") -> None:
        raw = _json(body) if content_type == "application/json" else str(body).encode()
        self.send_response(status)
        for k, v in (("Content-Type", content_type), ("Content-Length", str(len(raw))), ("Connection", "close")): self.send_header(k, v)
        self.end_headers(); self.wfile.write(raw)
    def _event(self, value: WireData) -> None: self.wfile.write(b"data: " + _json(value) + b"\n\n"); self.wfile.flush()
    def _check_connected(self) -> None:
        if select.select([self.connection], [], [], 0)[0] and not self.connection.recv(1, socket.MSG_PEEK): raise ConnectionError("client_disconnected")
    def _read_json_body(self) -> WireData:
        lengths = self.headers.get_all("Content-Length", [])
        if self.headers.get("Transfer-Encoding") is not None or len(lengths) != 1 or not lengths[0].isdigit() or not 1 <= (size := int(lengths[0])) <= MAX_BODY_BYTES or self.headers.get_content_type() != "application/json":
            raise ValueError("invalid_request_body")
        if len(raw := self.rfile.read(size)) != size: raise ValueError("incomplete_request_body")
        return json.loads(raw.decode(), object_pairs_hook=_object, parse_constant=_constant)
    def do_GET(self) -> None:
        if not self._authorized(): return self._reply(401, {"error": "authentication_required"})
        if self.path == "/v1/models": return self._reply(200, {"object": "list", "data": [{"id": self.server.served_model}]})
        if self.path == "/version":
            b = self.server.generations.backend
            if self.server.formal:
                payload = {"version": b.version, "local_engine_protocol": FORMAL_PROTOCOL, "local_engine_source_sha256": self.server.source_hash, "generation_queue_source_sha256": self.server.queue_source_hash, "synthetic": b.synthetic, "max_model_len": b.max_model_len}
                if isinstance(vt := getattr(b, "verified_tuning", None), Mapping): payload["verified_tuning"] = dict(vt)
                return self._reply(200, payload)
            return self._reply(200, {"version": b.version, "engine_fit_protocol": PROTOCOL, "engine_fit_source_sha256": self.server.source_hash, "synthetic": b.synthetic, "max_model_len": getattr(b, "max_model_len", None)})
        if self.path == "/metrics":
            names = ("num_requests_running", "num_requests_waiting", "poisoned")
            return self._reply(200, "".join(f"engine_fit:{n} {v}\n" for n, v in zip(names, self.server.generations.metrics(), strict=True)), "text/plain; version=0.0.4")
        return self._reply(404, {"error": "unknown_endpoint"})
    def do_POST(self) -> None:
        if not self._authorized(): return self._reply(401, {"error": "authentication_required"})
        if self.path != "/v1/chat/completions": return self._reply(404, {"error": "unknown_endpoint"})
        formal = self.server.formal
        req_tools: list[dict[str, WireData]] | None = None
        try:
            body = self._read_json_body()
            if formal:
                prompt, tokens, stream, enable_thinking = validate_formal_request(body, self.server.served_model)
                if isinstance(prompt, dict) and isinstance(raw_t := prompt.get("tools"), list):
                    req_tools = raw_t
                job = self.server.generations.submit(prompt, tokens, enable_thinking=enable_thinking)
            else:
                prompt, tokens = validate_request(body, self.server.served_model)
                stream, job = True, self.server.generations.submit(prompt, tokens)
        except (ValueError, UnicodeError, TimeoutError) as exc:
            err_msg = str(exc)
            if err_msg in ("multimodal_not_supported", "unsupported_tool_choice"):
                return self._reply(400, {"error": err_msg})
            return self._reply(400, {"error": "context_length_exceeded" if formal and err_msg == "context_length_exceeded" else "invalid_request"})
        except queue.Full: return self._reply(429, {"error": "generation_queue_full"})
        except RuntimeError: return self._reply(503, {"error": "service_poisoned"})
        completed = False
        try:
            if stream:
                self.send_response(200)
                for k, v in (("Content-Type", "text/event-stream"), ("Cache-Control", "no-cache"), ("Connection", "close")): self.send_header(k, v)
                self.end_headers()
            completed = self._respond(job, stream, formal, req_tools=req_tools)
        except (OSError, TimeoutError): pass
        finally:
            if not completed:
                job.cancelled.set()
                if formal:
                    with self.server.generations.lock: self.server.generations.poisoned = True
    def _respond(self, job: Job, stream: bool, formal: bool, *, req_tools: list[dict[str, WireData]] | None = None) -> bool:
        base = {"id": "chatcmpl-" + uuid.uuid4().hex, "model": self.server.served_model, **({"object": "chat.completion.chunk" if stream else "chat.completion", "created": int(time.time())} if formal else {})}
        spec = getattr(self.server.generations.backend, "thinking_spec", lambda _: None)(job.prompt) if formal else None
        splitter = _ThinkingSplitter(spec[0], spec[1], initial_reasoning=spec[2]) if spec is not None else None
        t_spec = getattr(self.server.generations.backend, "tool_spec", lambda: None)() if (formal and req_tools) else None
        t_splitter = ToolCallSplitter(t_spec[0], t_spec[1]) if t_spec is not None else None
        content_parts: list[str] = []
        reasoning_parts: list[str] = []
        tool_calls_out: list[dict[str, WireData]] = []
        tool_idx = 0
        def emit_tool_raw(raw_body: str) -> None:
            nonlocal tool_idx
            if t_spec is None:
                return
            formatted = format_tool_calls(t_spec[2], [raw_body], req_tools, streaming=stream, start_index=tool_idx)
            if not formatted:
                return
            tool_idx += len(formatted)
            if stream:
                self._event({**base, "choices": [{"index": 0, "delta": {"tool_calls": formatted}, "finish_reason": None}]})
            else:
                tool_calls_out.extend(formatted)
        def emit_content_piece(piece: str) -> None:
            if not piece:
                return
            if stream:
                self._event({**base, "choices": [{"index": 0, "delta": {"content": piece}, "finish_reason": None}]})
            else:
                content_parts.append(piece)
        def emit_segs(segs: list[tuple[str, str]]) -> None:
            for ch, piece in segs:
                if not piece:
                    continue
                if ch == "reasoning":
                    if stream:
                        self._event({**base, "choices": [{"index": 0, "delta": {"reasoning_content": piece}, "finish_reason": None}]})
                    else:
                        reasoning_parts.append(piece)
                elif t_splitter is not None:
                    for t_kind, t_val in t_splitter.feed(piece):
                        if t_kind == "tool_call":
                            emit_tool_raw(t_val)
                        else:
                            emit_content_piece(t_val)
                else:
                    emit_content_piece(piece)
        while True:
            if formal: self._check_connected()
            try: kind, value = job.output.get(timeout=0.1 if formal else 0.5)
            except queue.Empty:
                if stream: self.wfile.write(b": generation pending\n\n"); self.wfile.flush()
                continue
            if kind == "error":
                if not stream: self._reply(500, {"error": "generation_failed"})
                return False
            if kind == "text": emit_segs(splitter.feed(value) if splitter else [("content", value)]); continue
            if splitter: emit_segs(splitter.flush())
            if t_splitter:
                for t_kind, t_val in t_splitter.flush():
                    if t_kind == "tool_call":
                        emit_tool_raw(t_val)
                    else:
                        emit_content_piece(t_val)
            reason, pt, ct = value
            if tool_idx > 0 and reason == "stop":
                reason = "tool_calls"
            usage = {"prompt_tokens": pt, "completion_tokens": ct, "total_tokens": pt + ct}
            if formal: self._check_connected()
            if stream:
                self._event({**base, "choices": [{"index": 0, "delta": {}, "finish_reason": reason}]})
                self._event({**base, "choices": [], "usage": usage})
                self.wfile.write(b"data: [DONE]\n\n"); self.wfile.flush()
            else:
                msg: dict[str, WireData] = {"role": "assistant", "content": "".join(content_parts)}
                if reasoning_parts:
                    msg["reasoning_content"] = "".join(reasoning_parts)
                if tool_calls_out:
                    msg["tool_calls"] = tool_calls_out
                self._reply(200, {**base, "choices": [{"index": 0, "message": msg, "finish_reason": reason}], "usage": usage})
            return True

def run_cli(*, formal: bool = False, formal_file: Path | None = None, description: str | None = None) -> int:
    p = argparse.ArgumentParser(description=description or __doc__)
    flags = [("--model", {"required": True, "type": Path}), ("--host", {"default": "127.0.0.1"}), ("--port", {"required": True, "type": int}), ("--served-model-name", {"required": True}), ("--api-key-env", {}), ("--max-model-len", {"required": formal, "type": int})]
    if formal: flags += [(f, {"type": int}) for f in ("--kv-bits", "--kv-group-size", "--quantized-kv-start", "--prefill-step-size", "--max-kv-size")]
    for flag, kw in flags: p.add_argument(flag, **kw)
    args, err_prefix = p.parse_args(), "mlx_formal_server_startup_or_runtime_failed" if formal else "mlx_engine_fit_server_startup_or_runtime_failed"
    try:
        if formal: validate_context(args.max_model_len)
        if sys.platform != "darwin" or not 1 <= args.port <= 65535 or not ipaddress.ip_address(args.host).is_loopback: raise ValueError("native_macos_loopback_port_required")
        if not args.served_model_name.strip() or len(args.served_model_name.encode()) > 4096: raise ValueError("invalid_served_model")
        key = None
        if args.api_key_env:
            if not re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]*", args.api_key_env) or not (key := os.environ.get(args.api_key_env)) or len(key) > 512 or any(not 33 <= ord(c) <= 126 for c in key):
                raise ValueError("invalid_api_key_environment")
        tuning = {k: getattr(args, k, None) for k in ("kv_bits", "kv_group_size", "quantized_kv_start", "prefill_step_size", "max_kv_size")} if formal else {}
        backend = MLXBackend(args.model, max_model_len=args.max_model_len, **tuning)
        if formal: print(f"[inferyard-mlx-formal] max_model_len={backend.max_model_len} verified_tuning={json.dumps(backend.verified_tuning, sort_keys=True)}", file=sys.stderr, flush=True)
        with DiagnosticServer((args.host, args.port), backend, args.served_model_name, key, formal=formal, formal_file=formal_file) as server:
            server.serve_forever()
    except KeyboardInterrupt: return 130
    except Exception as exc:
        detail = " ".join(str(exc).splitlines())[:240]
        print(f"{err_prefix}: {type(exc).__name__}: {detail}" if detail else f"{err_prefix}: {type(exc).__name__}", file=sys.stderr)
        return 2
    return 0

def main() -> int: return run_cli(formal=False)
if __name__ == "__main__": raise SystemExit(main())
