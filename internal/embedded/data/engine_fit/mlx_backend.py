"""MLX model backend loader with verified local-only custom tokenizer support."""

from __future__ import annotations

import ast, base64, contextlib, inspect, io, json, os, re
from collections.abc import Iterator
from importlib.metadata import version
from pathlib import Path
from types import SimpleNamespace
from typing import Protocol, TypedDict

type _JsonScalar = str | int | float | bool | None
type _JsonValue = _JsonScalar | list[_JsonValue] | dict[str, _JsonValue]


class _ImageLike(Protocol):
    def convert(self, mode: str) -> _ImageLike: ...


class MultimodalPrompt(TypedDict):
    text: str
    images: list[str]


class PreparedMultimodalPrompt(TypedDict, total=False):
    formatted_prompt: str
    images: list[_ImageLike]
    prompt_tokens: int
    prepared_inputs: dict[str, _TokenInputLike]


type _PromptInput = str | list[int] | MultimodalPrompt | PreparedMultimodalPrompt
type _PreparedInput = list[int] | PreparedMultimodalPrompt


class _ResponseLike(Protocol):
    text: str
    finish_reason: str | None
    generation_tokens: int
    prompt_tokens: int


class _GenerateCallable(Protocol):
    def __call__(self, *args: _JsonValue, **kwargs: _JsonValue) -> Iterator[_ResponseLike]: ...


class _ModelLike(Protocol):
    language_model: _ModelLike | None


class _TokenizerLike(Protocol):
    chat_template: str | None
    has_thinking: bool
    think_start: str | None
    think_end: str | None
    all_special_tokens: list[str] | tuple[str, ...] | set[str] | None
    def decode(self, tokens: list[int], skip_special_tokens: bool = False) -> str: ...
    def apply_chat_template(self, msgs: list[dict[str, str]], *, tokenize: bool = True, add_generation_prompt: bool = True, enable_thinking: bool = False) -> list[int]: ...


class _TokenInputLike(Protocol):
    input_ids: list[int] | list[list[int]]
    def tolist(self) -> list[int] | list[list[int]]: ...

MAX_TOKENS = 524288
_AUTO_MAP_RE = re.compile(r"^[A-Za-z_][A-Za-z0-9_]*\.[A-Za-z_][A-Za-z0-9_]*$")
_TOKENIZER_CONFIG_FILES = ("tokenizer_config.json", "processor_config.json", "preprocessor_config.json", "video_preprocessor_config.json")
_KNOWN_VLM_MODEL_TYPES = frozenset({"florence2", "idefics2", "idefics3", "internvl_chat", "llava", "llava_next", "mllama", "molmo", "paligemma", "pixtral", "qwen2_5_vl", "qwen2_vl", "qwen3_vl", "qwen3_vl_moe", "qwen4_moe", "smolvlm"})
_KV_QUANT_KEYS = frozenset({"kv_bits", "kv_group_size", "quantized_kv_start"})
_THINK_TAG_PAIRS = (("<|channel>thought", "<channel|>"), ("<think>", "</think>"))

def validate_tuning(*, kv_bits: int | None = None, kv_group_size: int | None = None, quantized_kv_start: int | None = None, prefill_step_size: int | None = None, max_kv_size: int | None = None) -> dict[str, int | None]:
    if kv_bits is not None and (type(kv_bits) is not int or kv_bits not in (4, 8)):
        raise ValueError("invalid_kv_bits")
    for name, val, lo in (("kv_group_size", kv_group_size, 1), ("quantized_kv_start", quantized_kv_start, 0), ("prefill_step_size", prefill_step_size, 1), ("max_kv_size", max_kv_size, 1)):
        if val is not None and (type(val) is not int or val < lo):
            raise ValueError(f"invalid_{name}")
    if kv_bits is None and (kv_group_size is not None or quantized_kv_start is not None):
        raise ValueError("kv_bits_required_for_kv_quantization_params")
    if kv_bits is not None and max_kv_size is not None:
        raise ValueError("kv_bits_incompatible_with_max_kv_size")
    return {"kv_bits": kv_bits, "kv_group_size": kv_group_size, "quantized_kv_start": quantized_kv_start, "prefill_step_size": prefill_step_size, "max_kv_size": max_kv_size}

def _explicit_param_names(fn: _GenerateCallable) -> tuple[set[str], bool]:
    params = inspect.signature(fn).parameters
    return {n for n, p in params.items() if p.kind not in (inspect.Parameter.VAR_POSITIONAL, inspect.Parameter.VAR_KEYWORD)}, any(p.kind is inspect.Parameter.VAR_KEYWORD for p in params.values())

def _check_kv_quant(model: _ModelLike, kv_bits: int, kv_group_size: int | None) -> str:
    gs = 64 if kv_group_size is None else kv_group_size
    for target in (model, getattr(model, "language_model", None)):
        if not callable(mc := getattr(target, "make_cache", None)):
            continue
        if any(p.default is inspect.Parameter.empty and p.kind not in (inspect.Parameter.VAR_POSITIONAL, inspect.Parameter.VAR_KEYWORD) for p in inspect.signature(mc).parameters.values()):
            return "unknown"
        if not isinstance(raw := mc(), (list, tuple)) or not raw:
            return "unknown"
        pending, saw = list(raw), False
        while pending:
            entry = pending.pop()
            if isinstance(nested := getattr(entry, "caches", None), (list, tuple)):
                pending.extend(nested)
            elif callable(to_q := getattr(entry, "to_quantized", None)):
                try:
                    to_q(group_size=gs, bits=kv_bits)
                except NotImplementedError:
                    return "unsupported"
                except (AttributeError, TypeError, ValueError):
                    return "unknown"
                saw = True
        return "supported" if saw else "unknown"
    return "supported"

def _resolve_tuning_support(generate_fn: _GenerateCallable, model: _ModelLike, tuning: dict[str, int | None], *, generate_step_fn: _GenerateCallable | None = None) -> tuple[dict[str, int], dict[str, int]]:
    active = {k: v for k, v in tuning.items() if v is not None}
    if not active:
        return {}, {}
    if "max_kv_size" in active:
        for target in (model, getattr(model, "language_model", None)):
            if callable(mc := getattr(target, "make_cache", None)):
                names, var_kw = _explicit_param_names(mc)
                if "max_kv_size" not in names and not var_kw:
                    raise ValueError("unsupported_mlx_tuning_param:max_kv_size")
    kv_status = _check_kv_quant(model, active["kv_bits"], active.get("kv_group_size")) if "kv_bits" in active else "supported"
    if kv_status == "unsupported":
        raise ValueError("unsupported_mlx_tuning_param:kv_bits")
    gen_names, gen_var_kw = _explicit_param_names(generate_fn)
    explicit, strict_check = set(gen_names), not gen_var_kw
    if gen_var_kw and callable(step_fn := generate_step_fn or getattr(inspect.getmodule(inspect.unwrap(generate_fn)), "generate_step", None)):
        step_names, step_var_kw = _explicit_param_names(step_fn)
        explicit, strict_check = explicit | step_names, not step_var_kw
    if strict_check:
        for key in active:
            if key not in explicit:
                raise ValueError(f"unsupported_mlx_tuning_param:{key}")
    return active, {k: v for k, v in active.items() if k in explicit and (kv_status == "supported" or k not in _KV_QUANT_KEYS)}

def _normalize_tokens(raw: list[int] | list[list[int]] | dict[str, list[int]] | _TokenInputLike) -> list[int]:
    if type(raw) is not list:
        raw = raw.get("input_ids") if callable(getattr(raw, "get", None)) else getattr(raw, "input_ids", raw)
        raw = raw.tolist() if callable(getattr(raw, "tolist", None)) else raw
    return raw[0] if type(raw) is list and len(raw) == 1 and type(raw[0]) is list else raw

def _merge_vlm_final(pending: _ResponseLike | None, resp: _ResponseLike) -> SimpleNamespace | None:
    if pending is None or pending.finish_reason is not None or resp.finish_reason is None or resp.generation_tokens != pending.generation_tokens or type(pending.text) is not str or type(resp.text) is not str:
        return None
    return SimpleNamespace(text=pending.text + resp.text, finish_reason=resp.finish_reason, generation_tokens=resp.generation_tokens, prompt_tokens=resp.prompt_tokens)

def _read_local_json_dict(path: Path, root: Path) -> dict[str, _JsonValue] | None:
    try:
        r = path.resolve(strict=True)
        d = json.loads(r.read_text(encoding="utf-8")) if r.is_file() and r.is_relative_to(root) else None
        return d if isinstance(d, dict) else None
    except (OSError, UnicodeError, ValueError):
        return None

def _verify_local_module_tree(root: Path, entry_mod: str) -> bool:
    visited, stack = set(), [entry_mod]
    while stack:
        if (mod := stack.pop()) in visited:
            continue
        if len(visited) >= 32:
            return False
        visited.add(mod)
        try:
            real = (root / f"{mod}.py").resolve(strict=True)
            if not real.is_file() or not real.is_relative_to(root):
                return False
            tree = ast.parse(real.read_text(encoding="utf-8"))
        except (OSError, UnicodeError, SyntaxError):
            return False
        for node in ast.walk(tree):
            if isinstance(node, ast.ImportFrom) and node.level > 0:
                if node.level > 1:
                    return False
                for rel_mod in ([node.module.split(".", 1)[0]] if node.module else [a.name for a in node.names]):
                    if not rel_mod or not rel_mod.isidentifier():
                        return False
                    stack.append(rel_mod)
    return True

def _is_vlm_config(root: Path) -> bool:
    if (cfg := _read_local_json_dict(root / "config.json", root)) is None:
        return False
    if isinstance(cfg.get("vision_config"), dict):
        return True
    raw_mt = cfg.get("model_type")
    if not isinstance(raw_mt, str) or not raw_mt.strip():
        raw_mt = cfg["text_config"].get("model_type") if isinstance(cfg.get("text_config"), dict) else None
    mt = raw_mt.strip().lower() if isinstance(raw_mt, str) else ""
    return bool(mt) and ("qwen4" in mt or "qwen-4" in mt or mt in _KNOWN_VLM_MODEL_TYPES or mt.endswith(("_vl", "-vl", "_vl_moe", "-vl-moe")))

def _has_local_auto_map(root: Path) -> bool:
    if (cfg_path := root / "config.json").exists():
        if (cfg := _read_local_json_dict(cfg_path, root)) is None or cfg.get("model_file") is not None or cfg.get("auto_map"):
            return False
    found = False
    for name in _TOKENIZER_CONFIG_FILES:
        if not (cfg_file := root / name).exists():
            continue
        data = _read_local_json_dict(cfg_file, root)
        am = data.get("auto_map") if data is not None else False
        if data is None or (am is not None and not isinstance(am, (dict, list))):
            return False
        items = [x for v in am.values() for x in (v if isinstance(v, list) else [v])] if isinstance(am, dict) else (list(am) if isinstance(am, list) else [])
        for item in items:
            if item is not None:
                if not isinstance(item, str) or not _AUTO_MAP_RE.fullmatch(item) or not _verify_local_module_tree(root, item.split(".", 1)[0]):
                    return False
                found = True
    return found

def _module_level_imports(filename: str | os.PathLike[str]) -> list[str]:
    found, stack = set(), list(ast.parse(Path(filename).read_text(encoding="utf-8")).body)
    while stack:
        node = stack.pop()
        if isinstance(node, ast.Import):
            found.update(a.name.split(".", 1)[0] for a in node.names if a.name)
        elif isinstance(node, ast.ImportFrom) and node.level == 0 and node.module:
            found.add(node.module.split(".", 1)[0])
        elif isinstance(node, ast.If):
            t = node.test
            is_tc = (isinstance(t, ast.Name) and t.id == "TYPE_CHECKING") or (isinstance(t, ast.Attribute) and t.attr == "TYPE_CHECKING")
            stack.extend(node.orelse if is_tc else (*node.body, *node.orelse))
        elif isinstance(node, (ast.With, ast.AsyncWith)):
            stack.extend(node.body)
    return sorted(found)

@contextlib.contextmanager
def _scoped_local_imports(root: Path, enabled: bool) -> Iterator[None]:
    if not enabled:
        yield
        return
    try:
        import transformers.dynamic_module_utils as dmu
    except ImportError:
        yield
        return
    orig = dmu.get_imports
    def patched(filename: str | os.PathLike[str]) -> list[str]:
        try:
            r = Path(filename).resolve(strict=True)
            return _module_level_imports(r) if r.is_relative_to(root) else orig(filename)
        except OSError:
            return orig(filename)
    dmu.get_imports = patched
    try:
        yield
    finally:
        dmu.get_imports = orig

def _decode_data_uri_image(uri: str) -> _ImageLike:
    if not isinstance(uri, str) or ";base64," not in uri or not uri.startswith("data:image/"):
        raise ValueError("invalid_image_data_uri")
    _, b64 = uri.split(";base64,", 1)
    raw = base64.b64decode(b64, validate=True)
    from PIL import Image
    with Image.open(io.BytesIO(raw)) as img:
        return img.convert("RGB")

def _detect_thinking_tags(tokenizer: _TokenizerLike, processor: _TokenizerLike | None, model_dir: Path) -> tuple[str, str] | None:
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

class MLXBackend:
    synthetic = False
    def __init__(self, model_path: str | Path, max_model_len: int | None = None, *, kv_bits: int | None = None, kv_group_size: int | None = None, quantized_kv_start: int | None = None, prefill_step_size: int | None = None, max_kv_size: int | None = None) -> None:
        if max_model_len is not None and (type(max_model_len) is not int or not 1 <= max_model_len <= MAX_TOKENS):
            raise ValueError("invalid_max_model_len")
        self.max_model_len = max_model_len
        self.configured_tuning = validate_tuning(kv_bits=kv_bits, kv_group_size=kv_group_size, quantized_kv_start=quantized_kv_start, prefill_step_size=prefill_step_size, max_kv_size=max_kv_size)
        root = Path(model_path)
        if root.is_symlink() or not root.is_dir():
            raise ValueError("local_model_directory_required")
        root = root.resolve(strict=True)
        offline = os.environ.get("HF_HUB_OFFLINE", "").strip().lower() in ("1", "true", "yes")
        import mlx.core as mx
        from mlx_lm import load, stream_generate
        from mlx_lm.sample_utils import make_sampler
        self.mx, self.generate, self.version = mx, stream_generate, version("mlx-lm")
        self.stream = getattr(mx, "new_thread_unsafe_stream", mx.new_thread_local_stream)(mx.gpu)
        self._vlm_processor = self._vlm_stream = self.sampler = None
        trust_local = _has_local_auto_map(root)
        local_only = offline or trust_local
        tok_cfg = {"trust_remote_code": trust_local, **({"local_files_only": True} if local_only else {})}
        prefer_vlm = _is_vlm_config(root)
        with mx.stream(self.stream), _scoped_local_imports(root, trust_local):
            loaded, vlm_err = False, None
            if prefer_vlm:
                try:
                    loaded = self._try_load_vlm(root, local_only, trust_local)
                except (ValueError, ModuleNotFoundError) as exc:
                    vlm_err = exc
            if not loaded:
                try:
                    self.model, self.tokenizer = load(str(root), tokenizer_config=tok_cfg, trust_remote_code=False, lazy=False)
                except (ValueError, ModuleNotFoundError):
                    if vlm_err is not None:
                        raise vlm_err
                    if prefer_vlm or not self._try_load_vlm(root, local_only, trust_local):
                        raise
        self.sampler = self.sampler or make_sampler(temp=0)
        self._generate_tuning, self.verified_tuning = _resolve_tuning_support(self.generate, self.model, self.configured_tuning)
        self._model_dir, self._thinking = root, _detect_thinking_tags(self.tokenizer, self._vlm_processor, root)
        self.synchronize()

    def _try_load_vlm(self, root: Path, local_only: bool, trust_local: bool = False) -> bool:
        try:
            import mlx_vlm
        except ImportError:
            return False
        if os.name == "posix":
            from multiprocessing import resource_tracker
            resource_tracker.ensure_running()
        self.model, self._vlm_processor = mlx_vlm.load(str(root), lazy=False, trust_remote_code=trust_local, **({"local_files_only": True} if local_only else {}))
        self.tokenizer, self.generate = getattr(self._vlm_processor, "tokenizer", self._vlm_processor), mlx_vlm.stream_generate
        with contextlib.suppress(ImportError):
            from mlx_vlm.generate.common import generation_stream
            from mlx_vlm.sample_utils import make_sampler as vlm_sampler
            self._vlm_stream, self.sampler = generation_stream, vlm_sampler(temp=0.0)
        return True

    def thinking_spec(self, prompt: _PromptInput) -> tuple[str, str, bool] | None:
        if self._thinking is None:
            return None
        start_tag, end_tag, initial = self._thinking[0], self._thinking[1], False
        if isinstance(prompt, dict) and isinstance(fp := prompt.get("formatted_prompt"), str):
            initial = fp.rstrip().endswith(start_tag)
        elif isinstance(prompt, list) and prompt and callable(getattr(self.tokenizer, "decode", None)):
            try:
                tail = self.tokenizer.decode(prompt[-32:], skip_special_tokens=False)
            except TypeError:
                tail = self.tokenizer.decode(prompt[-32:])
            initial = isinstance(tail, str) and tail.rstrip().endswith(start_tag)
        return start_tag, end_tag, initial

    def _format_multimodal_prompt(self, text: str, num_images: int, enable_thinking: bool | None) -> str:
        from mlx_vlm.prompt_utils import apply_chat_template
        cfg = getattr(self.model, "config", None)
        think_kw = {"enable_thinking": enable_thinking} if enable_thinking is not None else {}
        tok = getattr(self, "tokenizer", None)
        if getattr(self._vlm_processor, "chat_template", None) is None and getattr(tok, "chat_template", None) is None:
            messages = apply_chat_template(self._vlm_processor, cfg, text, num_images=num_images, return_messages=True)
            if isinstance(messages, list):
                for target in (self._vlm_processor, tok):
                    fn = getattr(target, "apply_chat_template", None)
                    if not callable(fn):
                        continue
                    try:
                        rendered = fn(messages, tokenize=False, add_generation_prompt=True, **think_kw)
                    except TypeError:
                        try:
                            rendered = fn(messages, tokenize=False, add_generation_prompt=True)
                        except (TypeError, ValueError):
                            continue
                    except ValueError:
                        continue
                    if isinstance(rendered, str) and rendered:
                        return rendered
        try:
            formatted = apply_chat_template(self._vlm_processor, cfg, text, num_images=num_images, **think_kw)
        except TypeError:
            formatted = apply_chat_template(self._vlm_processor, cfg, text, num_images=num_images)
        if not isinstance(formatted, str) or not formatted:
            raise ValueError("invalid_request")
        return formatted

    def _measure_multimodal_inputs(self, formatted: str, images: list[_ImageLike]) -> tuple[int, dict[str, _TokenInputLike] | None]:
        if callable(self._vlm_processor):
            try:
                from mlx_vlm.utils import prepare_inputs, should_add_special_tokens
            except ImportError:
                prepare_inputs = None
            if callable(prepare_inputs):
                cfg = getattr(self.model, "config", None)
                mt = cfg.get("model_type") if isinstance(cfg, dict) else getattr(cfg, "model_type", None)
                img_idx = cfg.get("image_token_index") if isinstance(cfg, dict) else getattr(cfg, "image_token_index", None)
                add_sp = should_add_special_tokens(mt, self._vlm_processor) if isinstance(mt, str) and mt else False
                raw_in = prepare_inputs(self._vlm_processor, images=images, prompts=formatted, image_token_index=img_idx, add_special_tokens=add_sp)
                if isinstance(raw_in, dict) and (ids := raw_in.get("input_ids")) is not None:
                    shape = getattr(ids, "shape", None)
                    tok_n = int(shape[-1]) if isinstance(shape, tuple) and shape else len(_normalize_tokens(ids))
                    extra = {k: v for k, v in raw_in.items() if k not in ("input_ids", "pixel_values", "attention_mask")}
                    prepared_in: dict[str, _TokenInputLike] = {"input_ids": ids, **extra}
                    if (pv := raw_in.get("pixel_values")) is not None:
                        prepared_in["pixel_values"] = pv
                    if (am := raw_in.get("attention_mask")) is not None:
                        prepared_in["mask"] = am
                    return tok_n, prepared_in
        for target in (getattr(self, "tokenizer", None), self._vlm_processor):
            if callable(enc := getattr(target, "encode", None)):
                return len(_normalize_tokens(enc(formatted))), None
        raise ValueError("prompt_tokens_out_of_bounds")

    def _prepare_multimodal_prompt(self, prompt: MultimodalPrompt | PreparedMultimodalPrompt, max_tokens: int, *, enable_thinking: bool | None = None) -> PreparedMultimodalPrompt:
        if self._vlm_processor is None:
            raise ValueError("multimodal_not_supported")
        if "formatted_prompt" in prompt and "images" in prompt:
            pt = prompt.get("prompt_tokens")
            if isinstance(pt, int) and self.max_model_len is not None and pt + max_tokens > self.max_model_len:
                raise ValueError("context_length_exceeded")
            return prompt
        text, raw_images = prompt.get("text"), prompt.get("images")
        if not isinstance(text, str) or not isinstance(raw_images, list) or not raw_images:
            raise ValueError("invalid_request")
        images = [_decode_data_uri_image(uri) for uri in raw_images]
        formatted = self._format_multimodal_prompt(text, len(images), enable_thinking)
        prompt_tokens, prepared_inputs = self._measure_multimodal_inputs(formatted, images)
        if not 1 <= prompt_tokens <= MAX_TOKENS:
            raise ValueError("prompt_tokens_out_of_bounds")
        if self.max_model_len is not None and prompt_tokens + max_tokens > self.max_model_len:
            raise ValueError("context_length_exceeded")
        out: PreparedMultimodalPrompt = {"formatted_prompt": formatted, "images": images, "prompt_tokens": prompt_tokens}
        if prepared_inputs is not None:
            out["prepared_inputs"] = prepared_inputs
        return out

    def prepare_prompt(self, prompt: _PromptInput, max_tokens: int, *, enable_thinking: bool | None = None) -> _PreparedInput:
        if isinstance(prompt, dict):
            return self._prepare_multimodal_prompt(prompt, max_tokens, enable_thinking=enable_thinking)
        if type(prompt) is list:
            raw = prompt
        else:
            msgs = [{"role": "user", "content": prompt}]
            try:
                raw = self.tokenizer.apply_chat_template(msgs, tokenize=True, add_generation_prompt=True, **({"enable_thinking": enable_thinking} if enable_thinking is not None else {}))
            except TypeError:
                raw = self.tokenizer.apply_chat_template(msgs, tokenize=True, add_generation_prompt=True)
        tokens = _normalize_tokens(raw)
        if type(tokens) is not list or not 1 <= len(tokens) <= MAX_TOKENS:
            raise ValueError("prompt_tokens_out_of_bounds")
        if self.max_model_len is not None and len(tokens) + max_tokens > self.max_model_len:
            raise ValueError("context_length_exceeded")
        return tokens

    def responses(self, prompt: _PromptInput, max_tokens: int) -> Iterator[_ResponseLike]:
        prepared = self.prepare_prompt(prompt, max_tokens)
        if isinstance(prepared, dict):
            return self._vlm_multimodal_responses(prepared, max_tokens)
        if self._vlm_processor is None:
            return self.generate(self.model, self.tokenizer, prompt=prepared, max_tokens=max_tokens, sampler=self.sampler, stream=self.stream, **self._generate_tuning)
        return self._vlm_responses(prepared, max_tokens)

    def _vlm_multimodal_responses(self, prepared: PreparedMultimodalPrompt, max_tokens: int) -> Iterator[_ResponseLike]:
        extra = prepared.get("prepared_inputs") or {}
        gen = self.generate(self.model, self._vlm_processor, prompt=str(prepared["formatted_prompt"]), image=prepared["images"], max_tokens=max_tokens, temperature=0.0, sampler=self.sampler, **self._generate_tuning, **extra)
        pending = None
        try:
            for resp in gen:
                if (merged := _merge_vlm_final(pending, resp)) is not None:
                    pending = merged
                else:
                    if pending is not None:
                        yield pending
                    pending = resp
            if pending is not None:
                yield pending
        finally:
            if hasattr(gen, "close"):
                gen.close()

    def _vlm_responses(self, tokens: list[int], max_tokens: int) -> Iterator[_ResponseLike]:
        ids = self.mx.array([tokens])
        gen = self.generate(self.model, self._vlm_processor, prompt="", input_ids=ids, mask=self.mx.ones(ids.shape, dtype=self.mx.int32), max_tokens=max_tokens, temperature=0.0, sampler=self.sampler, **self._generate_tuning)
        pending = None
        try:
            for resp in gen:
                if (merged := _merge_vlm_final(pending, resp)) is not None:
                    pending = merged
                else:
                    if pending is not None:
                        yield pending
                    pending = resp
            if pending is not None:
                yield pending
        finally:
            if hasattr(gen, "close"):
                gen.close()

    def synchronize(self) -> None:
        self.mx.synchronize(self._vlm_stream if self._vlm_stream is not None else self.stream)
