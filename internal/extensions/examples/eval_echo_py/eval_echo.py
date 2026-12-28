"""Zero-dependency InferYard eval extension speaking NDJSON JSON-RPC 2.0 over stdio."""

from __future__ import annotations

import json
import sys
import urllib.error
import urllib.request

type JsonScalar = str | int | float | bool | None
type JsonData = JsonScalar | list[JsonData] | dict[str, JsonData]
type JsonObject = dict[str, JsonData]

MANIFEST: JsonObject = {
    "schema_version": 1,
    "id": "ext:echo-demo",
    "name": "ext:echo-demo",
    "version": "1.0.0",
    "display_name": "Echo Demo Eval",
    "description": "Zero-dependency Python stdlib reference eval extension with deterministic scoring and optional JudgeProxy support.",
    "tags": ["example", "echo", "reference"],
    "scorer_version": "ext:echo-demo@1.0.0",
    "needs_judge": False,
    "methods": ["manifest", "list_cases", "score_case"],
}

CASES: list[JsonObject] = [
    {
        "case_id": "echo-exact-01",
        "category": "instruction",
        "prompt": "Reply with the exact token INFERYARD_OK and nothing else.",
        "reference_answer": "INFERYARD_OK",
        "expected": "INFERYARD_OK",
        "match_mode": "exact",
    },
    {
        "case_id": "echo-contains-02",
        "category": "instruction",
        "prompt": "Write one short sentence confirming local inference is ready; it must include the exact word READY.",
        "reference_answer": "Local inference is READY.",
        "expected": "READY",
        "match_mode": "contains",
    },
    {
        "case_id": "echo-json-03",
        "category": "structured",
        "prompt": 'Return a JSON object with key "status" set to "ok" and nothing else.',
        "reference_answer": '{"status": "ok"}',
        "expected": {"status": "ok"},
        "match_mode": "json_kv",
    },
]

CASES_BY_ID: dict[str, JsonObject] = {str(c["case_id"]): c for c in CASES}


class RPCError(Exception):
    def __init__(self, code: int, message: str) -> None:
        super().__init__(message)
        self.code = code
        self.message = message


def call_judge_proxy(judge: JsonObject, case: JsonObject, answer: str) -> tuple[bool, str, str]:
    """Call InferYard's loopback JudgeProxy via stdlib urllib.request."""
    base_url = str(judge.get("base_url") or "").strip().rstrip("/")
    token = str(judge.get("token") or "").strip()
    if not base_url or not token:
        raise RPCError(-32602, "params.judge requires non-empty base_url and token")

    url = f"{base_url}/chat/completions"
    payload = {
        "model": str(judge.get("model") or "judge"),
        "temperature": 0,
        "max_tokens": 128,
        "messages": [
            {
                "role": "system",
                "content": 'You are a strict benchmark judge. Reply ONLY with JSON: {"pass": true|false, "reason": "..."}.',
            },
            {
                "role": "user",
                "content": (
                    f"Case ID: {case.get('case_id', '')}\n"
                    f"Prompt: {case.get('prompt', '')}\n"
                    f"Expected: {json.dumps(case.get('expected', case.get('reference_answer', '')), ensure_ascii=False)}\n"
                    f"Model Answer: {answer}"
                ),
            },
        ],
    }
    req = urllib.request.Request(
        url,
        data=json.dumps(payload, ensure_ascii=False).encode("utf-8"),
        headers={
            "Content-Type": "application/json",
            "Authorization": f"Bearer {token}",
        },
        method="POST",
    )
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    try:
        with opener.open(req, timeout=15) as resp:
            body = json.loads(resp.read().decode("utf-8"))
    except (urllib.error.URLError, TimeoutError, json.JSONDecodeError, OSError) as exc:
        raise RPCError(-32001, f"judge proxy request failed: {exc}") from exc

    choices = body.get("choices") or []
    content = ""
    if choices and isinstance(choices[0], dict):
        msg = choices[0].get("message") or {}
        if isinstance(msg, dict):
            content = str(msg.get("content") or "").strip()

    try:
        verdict = json.loads(content)
        if isinstance(verdict, dict) and isinstance(verdict.get("pass"), bool):
            reason = str(verdict.get("reason") or ("judge_pass" if verdict["pass"] else "judge_fail"))
            return verdict["pass"], reason, content
    except json.JSONDecodeError:
        pass

    lowered = content.lower()
    passed = lowered.startswith("pass") or '"pass": true' in lowered or '"pass":true' in lowered
    return passed, content or ("judge_pass" if passed else "judge_fail"), content


def score_deterministic(case: JsonObject, answer: str) -> tuple[bool, bool, str, str, list[JsonObject]]:
    mode = str(case.get("match_mode") or "exact")
    expected = case.get("expected", case.get("reference_answer", ""))
    cleaned = answer.strip()

    if mode == "exact":
        passed = cleaned == str(expected)
        rule = {"rule": "exact_match", "required": True, "passed": passed}
        return passed, passed, "exact_match" if passed else "exact_mismatch", (
            "Matched expected token exactly." if passed else f"Expected {expected!r}, got {cleaned!r}."
        ), [rule]

    if mode == "contains":
        needle = str(expected)
        passed = needle in cleaned
        rule = {"rule": "literal_contains", "required": True, "passed": passed}
        return passed, True, "substring_match" if passed else "substring_missing", (
            f"Found required token {needle!r}." if passed else f"Missing required token {needle!r}."
        ), [rule]

    if mode == "json_kv":
        try:
            parsed = json.loads(cleaned)
        except json.JSONDecodeError:
            rule = {"rule": "valid_json_object", "required": True, "passed": False}
            return False, False, "json_parse_failed", "Answer is not valid JSON.", [rule]
        if not isinstance(parsed, dict):
            rule = {"rule": "valid_json_object", "required": True, "passed": False}
            return False, False, "json_not_object", "Answer JSON must be an object.", [rule]
        exp_map = expected if isinstance(expected, dict) else {}
        passed = all(parsed.get(k) == v for k, v in exp_map.items())
        rules = [
            {"rule": "valid_json_object", "required": True, "passed": True},
            {"rule": "expected_kv_match", "required": True, "passed": passed},
        ]
        return passed, True, "json_kv_match" if passed else "json_kv_mismatch", (
            "All expected JSON fields matched." if passed else f"Expected fields {exp_map!r}, got {parsed!r}."
        ), rules

    raise RPCError(-32602, f"unsupported match_mode: {mode}")


def handle_score_case(params: JsonObject) -> JsonObject:
    inline_case = params.get("case") if isinstance(params.get("case"), dict) else None
    case_id = str(params.get("case_id") or (inline_case.get("case_id") if inline_case else "") or "").strip()
    if not case_id:
        raise RPCError(-32602, "params.case_id is required")

    case = CASES_BY_ID.get(case_id) or inline_case
    if case is None:
        raise RPCError(-32602, f"unknown case_id: {case_id}")

    raw_answer = params.get("answer")
    if raw_answer is None:
        raw_answer = params.get("response", params.get("output", ""))
    answer = str(raw_answer)
    finish_reason = str(params.get("finish_reason") or "").strip().lower()
    category = str(case.get("category") or "instruction")

    if finish_reason == "length":
        return {
            "case_id": case_id,
            "category": category,
            "scorer_id": MANIFEST["scorer_version"],
            "scorer_version": MANIFEST["scorer_version"],
            "passed": False,
            "score": 0.0,
            "quality_state": "fail",
            "format_ok": False,
            "content_ok": False,
            "explanation": "output_truncated",
            "reason": "Model output was truncated (finish_reason=length).",
            "metrics": {"judge_used": False, "format_ok": False, "explanation": "output_truncated"},
            "rule_results": [{"rule": "complete_output", "required": True, "passed": False}],
            "judge_used": False,
        }

    judge = params.get("judge")
    if isinstance(judge, dict) and judge:
        case_for_judge = dict(case)
        if params.get("prompt"):
            case_for_judge["prompt"] = str(params["prompt"])
        passed, reason, raw_judge = call_judge_proxy(judge, case_for_judge, answer)
        return {
            "case_id": case_id,
            "category": category,
            "scorer_id": MANIFEST["scorer_version"],
            "scorer_version": MANIFEST["scorer_version"],
            "passed": passed,
            "score": 1.0 if passed else 0.0,
            "quality_state": "pass" if passed else "fail",
            "format_ok": True,
            "content_ok": passed,
            "explanation": "judge_pass" if passed else "judge_fail",
            "reason": reason,
            "metrics": {"judge_used": True, "explanation": "judge_pass" if passed else "judge_fail"},
            "rule_results": [{"rule": "judge_verdict", "required": True, "passed": passed}],
            "judge_used": True,
            "judge_raw": raw_judge,
        }

    passed, format_ok, explanation, reason, rule_results = score_deterministic(case, answer)
    return {
        "case_id": case_id,
        "category": category,
        "scorer_id": MANIFEST["scorer_version"],
        "scorer_version": MANIFEST["scorer_version"],
        "passed": passed,
        "score": 1.0 if passed else 0.0,
        "quality_state": "pass" if passed else "fail",
        "format_ok": format_ok,
        "content_ok": passed,
        "explanation": explanation,
        "reason": reason,
        "metrics": {"judge_used": False, "format_ok": format_ok, "explanation": explanation},
        "rule_results": rule_results,
        "judge_used": False,
    }


def dispatch(method: str, params: JsonObject) -> JsonObject:
    if method == "manifest":
        return MANIFEST
    if method == "list_cases":
        return {"cases": CASES}
    if method == "score_case":
        return handle_score_case(params)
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
