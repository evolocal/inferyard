"""MLX model backend loader with verified local-only custom tokenizer support."""

from __future__ import annotations

import ast
import contextlib
import inspect
import json
import os
import re
from collections.abc import Iterator, Mapping
from importlib.metadata import version
from pathlib import Path
from types import SimpleNamespace
from typing import TYPE_CHECKING, Protocol

if TYPE_CHECKING:
    from typing import TypeAlias

    _ConfigScalar: TypeAlias = str | int | float | bool | None
    _ConfigValue: TypeAlias = _ConfigScalar | list["_ConfigValue"] | dict[str, "_ConfigValue"]
    _ConfigDict: TypeAlias = dict[str, _ConfigValue]

_AUTO_MAP_RE = re.compile(r"^[A-Za-z_][A-Za-z0-9_]*\.[A-Za-z_][A-Za-z0-9_]*$")
_TOKENIZER_CONFIG_FILES = (
    "tokenizer_config.json",
    "processor_config.json",
    "preprocessor_config.json",
    "video_preprocessor_config.json",
)
_MAX_LOCAL_MODULES = 32
_KNOWN_VLM_MODEL_TYPES = frozenset({
    "florence2",
    "idefics2",
    "idefics3",
    "internvl_chat",
    "llava",
    "llava_next",
    "mllama",
    "molmo",
    "paligemma",
    "pixtral",
    "qwen2_5_vl",
    "qwen2_vl",
    "qwen3_vl",
    "qwen3_vl_moe",
    "qwen4_moe",
    "smolvlm",
})
_VALID_KV_BITS = frozenset({4, 8})
_KV_QUANT_KEYS = frozenset({"kv_bits", "kv_group_size", "quantized_kv_start"})


def validate_tuning(
    *,
    kv_bits: int | None = None,
    kv_group_size: int | None = None,
    quantized_kv_start: int | None = None,
    prefill_step_size: int | None = None,
    max_kv_size: int | None = None,
) -> dict[str, int | None]:
    if kv_bits is not None and (type(kv_bits) is not int or kv_bits not in _VALID_KV_BITS):
        raise ValueError("invalid_kv_bits")
    if kv_group_size is not None and (type(kv_group_size) is not int or kv_group_size < 1):
        raise ValueError("invalid_kv_group_size")
    if quantized_kv_start is not None and (
        type(quantized_kv_start) is not int or quantized_kv_start < 0
    ):
        raise ValueError("invalid_quantized_kv_start")
    if prefill_step_size is not None and (
        type(prefill_step_size) is not int or prefill_step_size < 1
    ):
        raise ValueError("invalid_prefill_step_size")
    if max_kv_size is not None and (type(max_kv_size) is not int or max_kv_size < 1):
        raise ValueError("invalid_max_kv_size")
    if kv_bits is None and (kv_group_size is not None or quantized_kv_start is not None):
        raise ValueError("kv_bits_required_for_kv_quantization_params")
    if kv_bits is not None and max_kv_size is not None:
        raise ValueError("kv_bits_incompatible_with_max_kv_size")
    return {
        "kv_bits": kv_bits,
        "kv_group_size": kv_group_size,
        "quantized_kv_start": quantized_kv_start,
        "prefill_step_size": prefill_step_size,
        "max_kv_size": max_kv_size,
    }


class _CacheModel(Protocol):
    """Minimal structural contract for an MLX model inspected for custom cache hooks."""


class _InspectableFn(Protocol):
    """Minimal structural contract for a Python callable inspected via inspect.signature."""

    __name__: str


def _explicit_param_names(fn: _InspectableFn) -> tuple[set[str], bool]:
    params = inspect.signature(fn).parameters
    names = {
        name
        for name, param in params.items()
        if param.kind not in (inspect.Parameter.VAR_POSITIONAL, inspect.Parameter.VAR_KEYWORD)
    }
    accepts_var_kw = any(p.kind is inspect.Parameter.VAR_KEYWORD for p in params.values())
    return names, accepts_var_kw


def _model_ignores_max_kv_size(model: _CacheModel) -> bool:
    for target in (model, getattr(model, "language_model", None)):
        make_cache = getattr(target, "make_cache", None)
        if not callable(make_cache):
            continue
        names, accepts_var_kw = _explicit_param_names(make_cache)
        if "max_kv_size" not in names and not accepts_var_kw:
            return True
    return False


def _has_required_params(fn: _InspectableFn) -> bool:
    for param in inspect.signature(fn).parameters.values():
        if (
            param.default is inspect.Parameter.empty
            and param.kind not in (inspect.Parameter.VAR_POSITIONAL, inspect.Parameter.VAR_KEYWORD)
        ):
            return True
    return False


def _check_kv_quantization_cache_support(
    model: _CacheModel, kv_bits: int, kv_group_size: int | None
) -> str:
    group_size = 64 if kv_group_size is None else kv_group_size
    for target in (model, getattr(model, "language_model", None)):
        make_cache = getattr(target, "make_cache", None)
        if not callable(make_cache):
            continue
        if _has_required_params(make_cache):
            return "unknown"
        raw_caches = make_cache()
        if not isinstance(raw_caches, (list, tuple)) or not raw_caches:
            return "unknown"
        pending = list(raw_caches)
        saw_quantizable = False
        while pending:
            entry = pending.pop()
            nested = getattr(entry, "caches", None)
            if isinstance(nested, (list, tuple)):
                pending.extend(nested)
                continue
            to_quantized = getattr(entry, "to_quantized", None)
            if not callable(to_quantized):
                continue
            try:
                to_quantized(group_size=group_size, bits=kv_bits)
            except NotImplementedError:
                return "unsupported"
            except (AttributeError, TypeError, ValueError):
                return "unknown"
            saw_quantizable = True
        return "supported" if saw_quantizable else "unknown"
    return "supported"


def _resolve_tuning_support(
    generate_fn: _InspectableFn,
    model: _CacheModel,
    tuning: Mapping[str, int | None],
    *,
    generate_step_fn: _InspectableFn | None = None,
) -> tuple[dict[str, int], dict[str, int]]:
    active: dict[str, int] = {k: v for k, v in tuning.items() if v is not None}
    if not active:
        return {}, {}
    if "max_kv_size" in active and _model_ignores_max_kv_size(model):
        raise ValueError("unsupported_mlx_tuning_param:max_kv_size")
    kv_quant_status = "supported"
    if "kv_bits" in active:
        kv_quant_status = _check_kv_quantization_cache_support(
            model, active["kv_bits"], active.get("kv_group_size")
        )
        if kv_quant_status == "unsupported":
            raise ValueError("unsupported_mlx_tuning_param:kv_bits")
    gen_names, gen_var_kw = _explicit_param_names(generate_fn)
    if not gen_var_kw:
        for key in active:
            if key not in gen_names:
                raise ValueError(f"unsupported_mlx_tuning_param:{key}")
        verified = {
            k: v for k, v in active.items() if kv_quant_status == "supported" or k not in _KV_QUANT_KEYS
        }
        return active, verified
    step_fn = generate_step_fn
    if step_fn is None:
        mod = inspect.getmodule(inspect.unwrap(generate_fn))
        step_fn = getattr(mod, "generate_step", None) if mod is not None else None
    explicit = set(gen_names)
    if callable(step_fn):
        step_names, step_var_kw = _explicit_param_names(step_fn)
        explicit |= step_names
        if not step_var_kw:
            for key in active:
                if key not in explicit:
                    raise ValueError(f"unsupported_mlx_tuning_param:{key}")
    verified = {
        k: v
        for k, v in active.items()
        if k in explicit and (kv_quant_status == "supported" or k not in _KV_QUANT_KEYS)
    }
    return active, verified


class _Chunk(Protocol):
    text: str
    finish_reason: str | None
    generation_tokens: int
    prompt_tokens: int


def _normalize_tokens(raw: list[int] | list[list[int]] | Mapping[str, list[int] | list[list[int]]]) -> list[int]:
    if type(raw) is not list:
        raw = raw.get("input_ids") if callable(getattr(raw, "get", None)) else getattr(raw, "input_ids", raw)
        raw = raw.tolist() if callable(getattr(raw, "tolist", None)) else raw
    return raw[0] if type(raw) is list and len(raw) == 1 and type(raw[0]) is list else raw


def _merge_vlm_final(pending: _Chunk | None, resp: _Chunk) -> _Chunk | None:
    if (
        pending is None or pending.finish_reason is not None or resp.finish_reason is None
        or resp.generation_tokens != pending.generation_tokens or type(pending.text) is not str or type(resp.text) is not str
    ):
        return None
    return SimpleNamespace(
        text=pending.text + resp.text,
        finish_reason=resp.finish_reason,
        generation_tokens=resp.generation_tokens,
        prompt_tokens=resp.prompt_tokens,
    )


def _read_local_json_dict(path: Path, root: Path) -> _ConfigDict | None:
    try:
        resolved = path.resolve(strict=True)
        if not resolved.is_file() or not resolved.is_relative_to(root):
            return None
        data = json.loads(resolved.read_text(encoding="utf-8"))
        return data if isinstance(data, dict) else None
    except (OSError, UnicodeError, ValueError):
        return None


def _extract_auto_map_specs(auto_map: _ConfigValue) -> list[str] | None:
    if auto_map is None:
        return []
    if isinstance(auto_map, dict):
        raw_items = []
        for value in auto_map.values():
            raw_items.extend(value if isinstance(value, list) else [value])
    elif isinstance(auto_map, list):
        raw_items = list(auto_map)
    else:
        return None
    specs: list[str] = []
    for item in raw_items:
        if item is None:
            continue
        if not isinstance(item, str) or not _AUTO_MAP_RE.fullmatch(item):
            return None
        specs.append(item)
    return specs


def _verify_local_module_tree(root: Path, entry_mod: str) -> bool:
    visited: set[str] = set()
    stack = [entry_mod]
    while stack:
        mod = stack.pop()
        if mod in visited:
            continue
        if len(visited) >= _MAX_LOCAL_MODULES:
            return False
        visited.add(mod)
        try:
            mod_real = (root / f"{mod}.py").resolve(strict=True)
            if not mod_real.is_file() or not mod_real.is_relative_to(root):
                return False
            tree = ast.parse(mod_real.read_text(encoding="utf-8"))
        except (OSError, UnicodeError, SyntaxError):
            return False
        for node in ast.walk(tree):
            if isinstance(node, ast.ImportFrom) and node.level > 0:
                if node.level > 1:
                    return False
                if node.module:
                    rel_mod = node.module.split(".", 1)[0]
                    if not rel_mod.isidentifier():
                        return False
                    stack.append(rel_mod)
                else:
                    for alias in node.names:
                        if not alias.name or not alias.name.isidentifier():
                            return False
                        stack.append(alias.name)
    return True


def _is_vlm_config(root: Path) -> bool:
    """Return True when root/config.json indicates a VLM model so mlx_vlm can be loaded directly."""
    cfg_data = _read_local_json_dict(root / "config.json", root)
    if cfg_data is None:
        return False
    if isinstance(cfg_data.get("vision_config"), dict):
        return True
    raw_mt = cfg_data.get("model_type")
    if not isinstance(raw_mt, str) or not raw_mt.strip():
        text_cfg = cfg_data.get("text_config")
        raw_mt = text_cfg.get("model_type") if isinstance(text_cfg, dict) else None
    if not isinstance(raw_mt, str):
        return False
    mt = raw_mt.strip().lower()
    if not mt:
        return False
    if "qwen4" in mt or "qwen-4" in mt:
        return True
    return mt in _KNOWN_VLM_MODEL_TYPES or mt.endswith(("_vl", "-vl", "_vl_moe", "-vl-moe"))


def _has_local_auto_map(root: Path) -> bool:
    """Return True only when tokenizer/processor auto_map exists, all targets and relative
    dependencies live strictly inside root, and config.json declares no custom architecture."""
    cfg_path = root / "config.json"
    if cfg_path.exists():
        cfg_data = _read_local_json_dict(cfg_path, root)
        if cfg_data is None or cfg_data.get("model_file") is not None or cfg_data.get("auto_map"):
            return False
    found = False
    for name in _TOKENIZER_CONFIG_FILES:
        cfg_file = root / name
        if not cfg_file.exists():
            continue
        data = _read_local_json_dict(cfg_file, root)
        if data is None:
            return False
        specs = _extract_auto_map_specs(data.get("auto_map"))
        if specs is None:
            return False
        for spec in specs:
            if not _verify_local_module_tree(root, spec.split(".", 1)[0]):
                return False
            found = True
    return found


def _module_level_imports(filename: str | os.PathLike[str]) -> list[str]:
    """Return top-level external imports only, ignoring lazy method-local imports (e.g. init_xgrammar)."""
    tree = ast.parse(Path(filename).read_text(encoding="utf-8"))
    found: set[str] = set()
    stack = list(tree.body)
    while stack:
        node = stack.pop()
        if isinstance(node, ast.Import):
            found.update(a.name.split(".", 1)[0] for a in node.names if a.name)
        elif isinstance(node, ast.ImportFrom) and node.level == 0 and node.module:
            found.add(node.module.split(".", 1)[0])
        elif isinstance(node, ast.If):
            test = node.test
            is_tc = (isinstance(test, ast.Name) and test.id == "TYPE_CHECKING") or (
                isinstance(test, ast.Attribute) and test.attr == "TYPE_CHECKING"
            )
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
            resolved = Path(filename).resolve(strict=True)
            return _module_level_imports(resolved) if resolved.is_relative_to(root) else orig(filename)
        except OSError:
            return orig(filename)

    dmu.get_imports = patched
    try:
        yield
    finally:
        dmu.get_imports = orig


class MLXBackend:
    """All model operations use public MLX APIs and one explicitly tracked stream."""

    synthetic = False

    def __init__(
        self,
        model_path: str | Path,
        max_model_len: int | None = None,
        *,
        kv_bits: int | None = None,
        kv_group_size: int | None = None,
        quantized_kv_start: int | None = None,
        prefill_step_size: int | None = None,
        max_kv_size: int | None = None,
    ) -> None:
        if max_model_len is not None and (type(max_model_len) is not int or not 1 <= max_model_len <= 32768):
            raise ValueError("invalid_max_model_len")
        self.max_model_len = max_model_len
        self.configured_tuning: dict[str, int | None] = validate_tuning(
            kv_bits=kv_bits,
            kv_group_size=kv_group_size,
            quantized_kv_start=quantized_kv_start,
            prefill_step_size=prefill_step_size,
            max_kv_size=max_kv_size,
        )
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
            loaded = False
            vlm_err: Exception | None = None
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
        self.sampler = make_sampler(temp=0) if self.sampler is None else self.sampler
        self._generate_tuning, self.verified_tuning = _resolve_tuning_support(
            self.generate, self.model, self.configured_tuning
        )
        self.synchronize()

    def _try_load_vlm(self, root: Path, local_only: bool, trust_local: bool = False) -> bool:
        try:
            import mlx_vlm
        except ImportError:
            return False
        if os.name == "posix":
            from multiprocessing import resource_tracker
            resource_tracker.ensure_running()
        kw = {"trust_remote_code": trust_local, **({"local_files_only": True} if local_only else {})}
        self.model, self._vlm_processor = mlx_vlm.load(str(root), lazy=False, **kw)
        self.tokenizer, self.generate = getattr(self._vlm_processor, "tokenizer", self._vlm_processor), mlx_vlm.stream_generate
        try:
            from mlx_vlm.generate.common import generation_stream
            from mlx_vlm.sample_utils import make_sampler as vlm_sampler
            self._vlm_stream, self.sampler = generation_stream, vlm_sampler(temp=0.0)
        except ImportError:
            pass
        return True

    def prepare_prompt(self, prompt: str | list[int], max_tokens: int) -> list[int]:
        raw = prompt if type(prompt) is list else self.tokenizer.apply_chat_template([{"role": "user", "content": prompt}], tokenize=True, add_generation_prompt=True)
        tokens = _normalize_tokens(raw)
        if type(tokens) is not list or not 1 <= len(tokens) <= 32768:
            raise ValueError("prompt_tokens_out_of_bounds")
        if self.max_model_len is not None and len(tokens) + max_tokens > self.max_model_len:
            raise ValueError("context_length_exceeded")
        return tokens

    def responses(self, prompt: str | list[int], max_tokens: int) -> Iterator[_Chunk]:
        tokens = self.prepare_prompt(prompt, max_tokens)
        if self._vlm_processor is not None:
            return self._vlm_responses(tokens, max_tokens)
        return self.generate(
            self.model,
            self.tokenizer,
            prompt=tokens,
            max_tokens=max_tokens,
            sampler=self.sampler,
            stream=self.stream,
            **self._generate_tuning,
        )

    def _vlm_responses(self, tokens: list[int], max_tokens: int) -> Iterator[_Chunk]:
        input_ids = self.mx.array([tokens])
        mask = self.mx.ones(input_ids.shape, dtype=self.mx.int32)
        gen = self.generate(
            self.model,
            self._vlm_processor,
            prompt="",
            input_ids=input_ids,
            mask=mask,
            max_tokens=max_tokens,
            temperature=0.0,
            sampler=self.sampler,
            **self._generate_tuning,
        )
        pending = None
        try:
            for resp in gen:
                if (merged := _merge_vlm_final(pending, resp)) is not None:
                    pending = merged
                    continue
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
