"""Zero-dependency InferYard adaptive tuner extension speaking NDJSON JSON-RPC 2.0 over stdio."""

from __future__ import annotations

import json
import math
import sys

SOURCE_ID = "ext_tuner_demo"

type JsonScalar = str | int | float | bool | None
type JsonData = JsonScalar | list[JsonData] | dict[str, JsonData]
type JsonObject = dict[str, JsonData]

MANIFEST: JsonObject = {
    "schema_version": 1,
    "id": "ext-tuner-demo",
    "source_id": SOURCE_ID,
    "version": "1.0.0",
    "display_name": "Demo Adaptive Tuner",
    "description": "Zero-dependency Python stdlib reference adaptive CLI auto-tuner for SGLang.",
    "engines": ["sglang"],
    "adaptive": True,
    "methods": ["manifest", "plan", "suggest_next_arm", "sanitize_overlay"],
}

SUPPORTED_ENGINES = {"", "sglang", "sglang-server"}
VALID_ANSWER_CLASSES = {"", "exact", "placement", "nonrepeatable", "quality"}
ALLOWED_KV_DTYPES = {"auto", "fp8_e5m2", "fp8_e4m3"}
FORBIDDEN_FLAGS = {
    "--api-key",
    "--host",
    "--port",
    "--model-path",
    "--tokenizer-path",
    "--chat-template",
    "--ssl-keyfile",
    "--ssl-certfile",
}


class RPCError(Exception):
    def __init__(self, code: int, message: str) -> None:
        super().__init__(message)
        self.code = code
        self.message = message


def make_arm(name: str, description: str, knob: str, value: JsonScalar, answer_class: str, args: JsonObject) -> JsonObject:
    return {
        "plan": {
            "name": name,
            "description": description,
            "knob": knob,
            "value": value,
            "answer_class": answer_class,
        },
        "args": args,
    }


def extract_request(params: JsonObject) -> JsonObject:
    req = params.get("request")
    if isinstance(req, dict):
        return req
    return params


def handle_plan(params: JsonObject) -> JsonObject:
    req = extract_request(params)
    family = str(req.get("family") or "sglang").strip().lower()
    opts = req.get("options") if isinstance(req.get("options"), dict) else {}
    mode = str(opts.get("mode") or req.get("mode") or "quick").strip().lower() or "quick"
    goal = str(opts.get("goal") or req.get("goal") or "speed").strip().lower() or "speed"
    use = str(opts.get("use") or req.get("use") or "chat").strip().lower() or "chat"
    model = str(req.get("served_model") or req.get("model") or "").strip()
    allow_lossy = bool(opts.get("allow_lossy") or req.get("allow_lossy"))

    if family not in SUPPORTED_ENGINES:
        return {
            "plan": {
                "supported": False,
                "unsupported_reason": f"ext-tuner-demo only supports sglang (got {family!r})",
                "error_code": "unsupported_engine",
                "model": model,
                "mode": mode,
                "goal": goal,
                "use": use,
            },
            "arms": [],
        }

    is_room = goal == "room" or goal.startswith("room:")
    mem_frac = 0.75 if is_room else 0.85
    mem_name = "mem_frac_075" if is_room else "mem_frac_085"

    arms = [
        make_arm(
            mem_name,
            f"Set SGLang static KV memory fraction to {mem_frac}",
            "--mem-fraction-static",
            mem_frac,
            "exact",
            {"--mem-fraction-static": mem_frac},
        ),
        make_arm(
            "chunked_prefill_8192",
            "Set chunked prefill batch budget to 8192 tokens",
            "--chunked-prefill-size",
            8192,
            "exact",
            {"--chunked-prefill-size": 8192},
        ),
    ]

    skipped = []
    if allow_lossy:
        arms.append(
            make_arm(
                "kv_fp8",
                "Use FP8 KV cache quantization for higher memory headroom",
                "--kv-cache-dtype",
                "fp8_e5m2",
                "quality",
                {"--kv-cache-dtype": "fp8_e5m2"},
            )
        )
    else:
        skipped.append({"name": "kv_fp8", "reason": "Requires allow_lossy=true"})

    return {
        "plan": {
            "supported": True,
            "model": model,
            "mode": mode,
            "goal": goal,
            "use": use,
            "estimated_minutes": 1.5 if mode == "quick" else 3.0,
            "try": [a["plan"] for a in arms],
            "skipped": skipped,
            "raw_plan": {
                "tuner_id": MANIFEST["id"],
                "source_id": SOURCE_ID,
                "adaptive": True,
            },
        },
        "arms": arms,
    }


def handle_suggest_next_arm(params: JsonObject) -> JsonObject:
    raw_history = params.get("history")
    if raw_history is None:
        raw_history = []
    if not isinstance(raw_history, list):
        raise RPCError(-32602, "params.history must be a list")

    history = [h for h in raw_history if isinstance(h, dict)]
    seen_names = {str(h.get("arm_name") or "") for h in history}

    if any(name.startswith("adaptive_") for name in seen_names):
        return {"done": True}

    baseline_tps = 0.0
    best_obs = None
    best_tps = -1.0
    had_mem_failure = False

    for obs in history:
        arm_name = str(obs.get("arm_name") or "")
        err = str(obs.get("error") or "").strip()
        args = obs.get("args") if isinstance(obs.get("args"), dict) else {}
        tps = obs.get("throughput_tps")
        valid_tps = isinstance(tps, (int, float)) and not isinstance(tps, bool) and math.isfinite(tps) and tps > 0

        if err:
            if "--mem-fraction-static" in args or "mem_frac" in arm_name:
                had_mem_failure = True
            continue
        if not valid_tps:
            continue

        tps_val = float(tps)
        if arm_name == "baseline":
            baseline_tps = tps_val
        if tps_val > best_tps:
            best_tps = tps_val
            best_obs = obs

    if had_mem_failure:
        arm = make_arm(
            "adaptive_mem_frac_078",
            "Back off static memory fraction to 0.78 after earlier probe failure",
            "--mem-fraction-static",
            0.78,
            "exact",
            {"--mem-fraction-static": 0.78},
        )
    elif best_obs is not None and best_obs.get("arm_name") != "baseline" and best_tps > baseline_tps:
        best_args = dict(best_obs.get("args") or {})
        best_args["--schedule-conservativeness"] = 0.3
        arm = make_arm(
            "adaptive_refine_best",
            f"Refine best arm ({best_obs.get('arm_name')}, {best_tps:.1f} tok/s) with aggressive scheduling",
            "--schedule-conservativeness",
            0.3,
            "exact",
            best_args,
        )
    else:
        arm = make_arm(
            "adaptive_mem_frac_088",
            "Probe slightly higher static memory fraction (0.88) from baseline observation",
            "--mem-fraction-static",
            0.88,
            "exact",
            {"--mem-fraction-static": 0.88},
        )

    return {"done": False, "arm": arm}


def validate_flag(flag: str, value: JsonData) -> JsonScalar:
    key = flag.strip()
    low = key.lower()
    if low in FORBIDDEN_FLAGS:
        raise RPCError(-32602, f"forbidden overlay flag: {flag}")
    if isinstance(value, str) and ("/" in value or "\\" in value or ".." in value):
        raise RPCError(-32602, f"path-like value not allowed for overlay flag: {flag}")

    if key == "--mem-fraction-static":
        if isinstance(value, bool) or not isinstance(value, (int, float)) or not math.isfinite(value):
            raise RPCError(-32602, f"{key} must be a finite number")
        fval = float(value)
        if not (0.10 <= fval <= 0.98):
            raise RPCError(-32602, f"{key} must be between 0.10 and 0.98")
        return round(fval, 4)

    if key == "--chunked-prefill-size":
        if isinstance(value, bool) or not isinstance(value, int) or not (256 <= value <= 65536):
            raise RPCError(-32602, f"{key} must be an integer between 256 and 65536")
        return value

    if key == "--schedule-conservativeness":
        if isinstance(value, bool) or not isinstance(value, (int, float)) or not math.isfinite(value):
            raise RPCError(-32602, f"{key} must be a finite number")
        fval = float(value)
        if not (0.10 <= fval <= 2.0):
            raise RPCError(-32602, f"{key} must be between 0.10 and 2.00")
        return round(fval, 4)

    if key == "--kv-cache-dtype":
        if not isinstance(value, str) or value.strip().lower() not in ALLOWED_KV_DTYPES:
            raise RPCError(-32602, f"{key} must be one of {sorted(ALLOWED_KV_DTYPES)}")
        return value.strip().lower()

    if key in ("--disable-radix-cache", "--enable-torch-compile"):
        if not isinstance(value, bool):
            raise RPCError(-32602, f"{key} must be a boolean")
        return value

    raise RPCError(-32602, f"unsupported overlay flag: {flag}")


def handle_sanitize_overlay(params: JsonObject) -> JsonObject:
    wrapped = isinstance(params.get("overlay"), dict)
    ov = params["overlay"] if wrapped else params
    if not isinstance(ov, dict):
        raise RPCError(-32602, "overlay must be a JSON object")

    source = str(ov.get("source") or SOURCE_ID).strip()
    if source != SOURCE_ID:
        raise RPCError(-32602, f"unexpected overlay source: {source!r} (want {SOURCE_ID!r})")

    answer_class = str(ov.get("answer_class") or "").strip().lower()
    if answer_class not in VALID_ANSWER_CLASSES:
        raise RPCError(-32602, f"invalid answer_class: {answer_class!r}")

    raw_args = ov.get("args") or {}
    if not isinstance(raw_args, dict):
        raise RPCError(-32602, "overlay.args must be a JSON object")

    clean_args = {}
    for flag, val in raw_args.items():
        if not isinstance(flag, str) or not flag.strip().startswith("-"):
            raise RPCError(-32602, f"invalid CLI flag name: {flag!r}")
        if val is None:
            continue
        clean_args[flag.strip()] = validate_flag(flag, val)

    clean = {
        "source": SOURCE_ID,
        "args": clean_args,
    }
    if answer_class:
        clean["answer_class"] = answer_class
    for opt_key in (
        "answer_notice",
        "mode",
        "use",
        "goal",
        "gain_pct",
        "base_decode_tok_s",
        "chosen_decode_tok_s",
        "pairs",
        "faster_pairs",
    ):
        if opt_key in ov and ov[opt_key] is not None:
            clean[opt_key] = ov[opt_key]

    return {"overlay": clean} if wrapped else clean


def dispatch(method: str, params: JsonObject) -> JsonObject:
    if method == "manifest":
        return MANIFEST
    if method == "plan":
        return handle_plan(params)
    if method == "suggest_next_arm":
        return handle_suggest_next_arm(params)
    if method == "sanitize_overlay":
        return handle_sanitize_overlay(params)
    raise RPCError(-32601, f"method not found: {method}")


def write_response(payload: JsonObject) -> None:
    sys.stdout.write(json.dumps(payload, ensure_ascii=False, separators=(",", ":")) + "\n")
    sys.stdout.flush()


def main() -> int:
    for raw_line in sys.stdin:
        line = raw_line.strip()
        if not line:
            continue
        req_id = None
        try:
            req = json.loads(line)
            if not isinstance(req, dict):
                raise RPCError(-32600, "request must be a JSON object")
            req_id = req.get("id")
            if req.get("jsonrpc") != "2.0" or not isinstance(req.get("method"), str):
                raise RPCError(-32600, "invalid JSON-RPC 2.0 request")
            params = req.get("params")
            if params is None:
                params = {}
            elif not isinstance(params, dict):
                raise RPCError(-32602, "params must be a JSON object")
            result = dispatch(req["method"], params)
            write_response({"jsonrpc": "2.0", "id": req_id, "result": result})
        except json.JSONDecodeError as exc:
            write_response({"jsonrpc": "2.0", "id": None, "error": {"code": -32700, "message": f"parse error: {exc}"}})
        except RPCError as exc:
            write_response({"jsonrpc": "2.0", "id": req_id, "error": {"code": exc.code, "message": exc.message}})
        except (ValueError, KeyError, TypeError, OSError, RuntimeError) as exc:
            write_response({"jsonrpc": "2.0", "id": req_id, "error": {"code": -32603, "message": f"internal error: {exc}"}})
    return 0


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except (BrokenPipeError, KeyboardInterrupt):
        raise SystemExit(0)
