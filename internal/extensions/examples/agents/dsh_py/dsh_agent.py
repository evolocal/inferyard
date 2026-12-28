"""Zero-dependency InferYard Agent Bench driver for DeepSeek Harness / dsh (NDJSON JSON-RPC 2.0)."""

from __future__ import annotations

import hashlib
import json
import os
import shutil
import subprocess
import sys
import tempfile

BASE_OVERHEAD_BYTES = 42113

type JsonScalar = str | int | float | bool | None
type JsonData = JsonScalar | list[JsonData] | dict[str, JsonData]
type JsonObject = dict[str, JsonData]

MANIFEST: JsonObject = {
    "schema_version": 1,
    "id": "dsh",
    "version": "1.0.0",
    "display_name": "DSH",
    "description": "Zero-dependency Python stdlib Agent Bench driver for DeepSeek Harness (dsh).",
    "protocol_mode": "native_chat",
    "base_overhead_bytes": BASE_OVERHEAD_BYTES,
    "methods": ["manifest", "detect", "run"],
}


class RPCError(Exception):
    def __init__(self, code: int, message: str) -> None:
        super().__init__(message)
        self.code = code
        self.message = message


def sanitized_env(extra: dict[str, str]) -> dict[str, str]:
    strip_prefixes = ("OPENAI_", "ANTHROPIC_", "GEMINI_", "DSH_", "DEEPSEEK_", "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY")
    override_upper = {k.upper() for k in extra} | {"NO_PROXY", "FORCE_COLOR"}
    out: dict[str, str] = {}
    for k, v in os.environ.items():
        uk = k.upper()
        if uk in override_upper:
            continue
        if any(uk.startswith(p) for p in strip_prefixes):
            continue
        out[k] = v
    out["NO_PROXY"] = "127.0.0.1,localhost,::1"
    out.update(extra)
    return out


def resolve_binary(override: str) -> tuple[str | None, str]:
    target = override.strip() or "dsh"
    if os.sep in target or (os.altsep and os.altsep in target):
        abs_path = os.path.abspath(target)
        if not os.path.exists(abs_path):
            return None, f"binary not found: {abs_path}"
        if os.path.isdir(abs_path):
            return None, f"binary path is a directory: {abs_path}"
        return abs_path, ""
    found = shutil.which(target)
    if not found:
        return None, f"executable file not found in PATH: {target}"
    return os.path.abspath(found), ""


def sha256_file(path: str) -> str | None:
    try:
        real = os.path.realpath(path)
        h = hashlib.sha256()
        with open(real, "rb") as fh:
            for chunk in iter(lambda: fh.read(65536), b""):
                h.update(chunk)
        return h.hexdigest()
    except OSError:
        return None


def probe_version(bin_path: str) -> str:
    try:
        proc = subprocess.run(
            [bin_path, "--version"],
            capture_output=True,
            text=True,
            timeout=5,
            env=sanitized_env({"NO_COLOR": "1", "DSH_TELEMETRY_MODE": "DISABLED"}),
            check=False,
        )
        raw = (proc.stdout or "").strip() or (proc.stderr or "").strip()
        for line in raw.splitlines():
            trimmed = line.strip()
            if trimmed:
                return trimmed[:64]
    except (OSError, subprocess.SubprocessError):
        pass
    return "unknown"


def extract_session_id(events_path: str) -> str:
    try:
        with open(events_path, "r", encoding="utf-8", errors="replace") as fh:
            for raw_line in fh:
                line = raw_line.strip()
                if not line.startswith("{"):
                    continue
                try:
                    obj = json.loads(line)
                except json.JSONDecodeError:
                    continue
                if isinstance(obj, dict):
                    for key in ("session_id", "sessionId", "session"):
                        val = obj.get(key)
                        if isinstance(val, str) and val.strip():
                            return val.strip()
    except OSError:
        pass
    return ""


def summarize_stderr(stderr_path: str, rc: int) -> str:
    try:
        with open(stderr_path, "r", encoding="utf-8", errors="replace") as fh:
            lines = [ln.strip() for ln in fh.read().splitlines() if ln.strip()]
        if lines:
            return f"exit status {rc}: {lines[-1][:240]}"
    except OSError:
        pass
    return f"exit status {rc}"


def handle_detect(params: JsonObject) -> JsonObject:
    override = str(params.get("binary_override") or "")
    bin_path, err = resolve_binary(override)
    if not bin_path:
        return {
            "id": MANIFEST["id"],
            "display_name": MANIFEST["display_name"],
            "available": False,
            "binary_sha256": None,
            "base_overhead_bytes": BASE_OVERHEAD_BYTES,
            "detect_error": err,
        }
    return {
        "id": MANIFEST["id"],
        "display_name": MANIFEST["display_name"],
        "available": True,
        "binary_path": bin_path,
        "version": probe_version(bin_path),
        "binary_sha256": sha256_file(bin_path),
        "base_overhead_bytes": BASE_OVERHEAD_BYTES,
    }


def render_dsh_cordis_patch_yaml(
    proxy_base_url: str,
    served_model: str,
    context_window: int,
    max_tokens: int,
) -> str:
    url_q = json.dumps(proxy_base_url)
    model_q = json.dumps(served_model)
    return (
        "- insert:\n"
        "    - id: llm-pi-ai-inferyard\n"
        "      name: '@deepseek-ai/dsh-llm-pi-ai/provider'\n"
        "      config:\n"
        "        provider: inferyard\n"
        '        displayName: "InferYard"\n'
        "        apiKeyEnv: INFERYARD_PROXY_TOKEN\n"
        "        api: openai-completions\n"
        f"        baseURL: {url_q}\n"
        "        compat:\n"
        "          maxTokensField: max_tokens\n"
        "        models:\n"
        f"          - id: {model_q}\n"
        f"            name: {model_q}\n"
        f"            contextWindow: {context_window}\n"
        f"            maxTokens: {max_tokens}\n"
        "            input: [text]\n"
    )


def render_dsh_model_patch_yaml(served_model: str) -> str:
    model_q = json.dumps(served_model)
    return (
        "- id: agent-default-model\n"
        "  config:\n"
        "    provider: inferyard\n"
        f"    model: {model_q}\n"
    )


def handle_run(params: JsonObject) -> JsonObject:
    workspace_dir = str(params.get("workspace_dir") or "").strip()
    run_dir = str(params.get("run_dir") or "").strip()
    proxy_base_url = str(params.get("proxy_base_url") or "").strip()
    proxy_auth_token = str(params.get("proxy_auth_token") or "not-needed")
    served_model = str(params.get("served_model") or "").strip()
    context_tier = int(params.get("context_tier") or 131072)
    initial_prompt = str(params.get("initial_prompt") or "")
    binary_path = str(params.get("binary_path") or "")
    timeout_ms = int(params.get("timeout_ms") or 0)

    if not workspace_dir or not run_dir or not proxy_base_url or not served_model:
        raise RPCError(-32602, "workspace_dir, run_dir, proxy_base_url, and served_model are required")

    bin_path, err = resolve_binary(binary_path)
    if not bin_path:
        return {"exit_code": -1, "timed_out": False, "cancelled": False, "error_message": err}

    events_rel = "agent-events.jsonl"
    stderr_rel = "agent-stderr.log"
    events_path = os.path.join(run_dir, events_rel)
    stderr_path = os.path.join(run_dir, stderr_rel)

    effective_ctx = context_tier if context_tier > 0 else 131072
    max_tokens = 8192
    if max_tokens > effective_ctx // 4:
        max_tokens = max(1024, effective_ctx // 4)

    dsh_home = tempfile.mkdtemp(prefix="iy-dsh-")
    try:
        cordis_patch_path = os.path.join(dsh_home, "cordis.patch.yml")
        model_patch_path = os.path.join(dsh_home, "headless-model.patch.yml")
        with open(cordis_patch_path, "w", encoding="utf-8") as fh:
            fh.write(render_dsh_cordis_patch_yaml(proxy_base_url, served_model, effective_ctx, max_tokens))
        with open(model_patch_path, "w", encoding="utf-8") as fh:
            fh.write(render_dsh_model_patch_yaml(served_model))

        env = sanitized_env(
            {
                "DSH_HOME": dsh_home,
                "DSH_TELEMETRY_MODE": "DISABLED",
                "INFERYARD_PROXY_TOKEN": proxy_auth_token,
                "NO_COLOR": "1",
            }
        )
        cmd = [
            bin_path,
            "--profile",
            "headless",
            "--patch",
            model_patch_path,
            "--json",
            "--permission-mode",
            "workspace-write",
            "--approval-policy",
            "never",
            "-",
        ]
        timeout_s = (timeout_ms / 1000.0) if timeout_ms > 0 else None

        timed_out = False
        exit_code = -1
        error_msg = ""

        with open(events_path, "wb") as ev_fh, open(stderr_path, "wb") as err_fh:
            proc = subprocess.Popen(
                cmd,
                cwd=workspace_dir,
                env=env,
                stdin=subprocess.PIPE,
                stdout=ev_fh,
                stderr=err_fh,
            )
            try:
                proc.communicate(input=initial_prompt.encode("utf-8"), timeout=timeout_s)
                exit_code = proc.returncode if proc.returncode is not None else -1
            except subprocess.TimeoutExpired:
                timed_out = True
                proc.kill()
                proc.wait()
                exit_code = -1
                error_msg = "agent run timed out"

        if not timed_out and exit_code != 0:
            error_msg = summarize_stderr(stderr_path, exit_code)

        return {
            "exit_code": exit_code,
            "timed_out": timed_out,
            "cancelled": False,
            "session_id": extract_session_id(events_path),
            "events_file": events_rel,
            "stderr_file": stderr_rel,
            "error_message": error_msg,
        }
    finally:
        shutil.rmtree(dsh_home, ignore_errors=True)


def dispatch(method: str, params: JsonObject) -> JsonObject:
    if method == "manifest":
        return MANIFEST
    if method == "detect":
        return handle_detect(params)
    if method == "run":
        return handle_run(params)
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
