"""Stage isolated workspace, fake llama-server, synthetic GGUF models, and seeded Studio artifacts."""

from __future__ import annotations

import hashlib
import json
import os
import struct
import subprocess
import tempfile
import zipfile
from dataclasses import dataclass
from pathlib import Path

from full_surface_stub import PELICAN_SVG, SEED_LOGIN, SEED_USER_ID
from ui_runner_common import JsonData, studio_settings_path, write_studio_settings

_BENCHMARK_ASSETS_ZIP = Path(__file__).resolve().parents[3] / "internal" / "embedded" / "benchmarks" / "assets.zip"
_WORKSPACE_BUNDLES = ("zh-core", "zh-svg-pelican", "zh-os-ops")

FAKE_ENGINE_DIRNAME = "llama-cpp-fake"
FAKE_ENGINE_NAME = f"{FAKE_ENGINE_DIRNAME} · llama-server"
FAKE_ENGINE_VERSION = "version: 12232 (f702476)"
FAKE_ENGINE_RELEASE = "b12232-f702476"
SMALL_MODEL_NAME = "Demo-Small-Q4_K_M.gguf"
LONGCTX_MODEL_NAME = "Demo-LongCtx-Q4_K_M.gguf"

_FAKE_LLAMA_GO_SRC = r"""package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const pelicanSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 240 160"><rect width="240" height="160" fill="#eef6ff"/><circle cx="70" cy="120" r="24" fill="none" stroke="#2563eb" stroke-width="5"/><circle cx="170" cy="120" r="24" fill="none" stroke="#2563eb" stroke-width="5"/><path d="M70 120 L115 80 L170 120" fill="none" stroke="#1e293b" stroke-width="4"/><ellipse cx="118" cy="52" rx="22" ry="14" fill="#ffffff" stroke="#1e293b" stroke-width="3"/><polygon points="138,48 168,54 138,60" fill="#f59e0b"/></svg>`

func main() {
	host, port, modelPath, alias, ctxSize := "127.0.0.1", "8080", "Demo-Small-Q4_K_M.gguf", "", 8192
	for i, args := 0, os.Args[1:]; i < len(args); i++ {
		switch args[i] {
		case "--version", "-v":
			fmt.Println("version: 12232 (f702476)")
			return
		case "--host":
			if i+1 < len(args) { i++; host = args[i] }
		case "--port":
			if i+1 < len(args) { i++; port = args[i] }
		case "-m", "--model":
			if i+1 < len(args) { i++; modelPath = args[i] }
		case "-a", "--alias":
			if i+1 < len(args) { i++; alias = args[i] }
		case "-c", "--ctx-size":
			if i+1 < len(args) { i++; if n, err := strconv.Atoi(args[i]); err == nil && n > 0 { ctxSize = n } }
		default:
			if v, ok := strings.CutPrefix(args[i], "--alias="); ok { alias = v }
		}
	}
	modelName := filepath.Base(modelPath)
	if alias != "" { modelName = alias }
	writeJSON := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, map[string]any{"status": "ok"}) })
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("llamacpp:requests_processing 0\nllamacpp:requests_deferred 0\nllamacpp:tokens_predicted_total 42\n"))
	})
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"object": "list", "data": []map[string]any{{"id": modelName, "object": "model"}}})
	})
	mux.HandleFunc("/props", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{
			"build_info": "b12232-f702476", "total_slots": 1, "model_path": modelPath,
			"chat_template": "{{ messages }}",
			"default_generation_settings": map[string]any{"n_ctx": ctxSize, "model": modelName},
		})
	})
	mux.HandleFunc("/slots", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, []map[string]any{{"id": 0, "is_processing": false, "params": map[string]any{"n_ctx": ctxSize}}})
	})
	mux.HandleFunc("/apply-template", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, map[string]any{"prompt": "formatted prompt"}) })
	mux.HandleFunc("/tokenize", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, map[string]any{"tokens": []int{1, 2, 3, 4, 5, 6, 7, 8}}) })
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Stream   bool `json:"stream"`
			Messages []struct{ Role string `json:"role"`; Content any `json:"content"` } `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		prompt := ""
		for _, m := range req.Messages { prompt += fmt.Sprint(m.Content) + "\n" }
		lower := strings.ToLower(prompt)
		answer := "本地模拟引擎回复：测试通过，输出清晰准确。"
		if strings.Contains(lower, "svg") || strings.Contains(lower, "pelican") || strings.Contains(prompt, "鹈鹕") {
			answer = pelicanSVG
		}
		thinking := "先确认问题要点，再组织直接清晰的回复。"
		timings := map[string]any{"cache_n": 0, "prompt_n": 12, "predicted_n": 24, "prompt_ms": 37.5, "predicted_ms": 271.2, "prompt_per_second": 320.0, "predicted_per_second": 88.5}
		usage := map[string]any{"prompt_tokens": 12, "completion_tokens": 24, "total_tokens": 36}
		if req.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			flusher, _ := w.(http.Flusher)
			for _, chunk := range []map[string]any{
				{"id": "chatcmpl-fake", "object": "chat.completion.chunk", "model": modelName, "choices": []map[string]any{{"index": 0, "delta": map[string]any{"role": "assistant", "reasoning_content": thinking}, "finish_reason": nil}}},
				{"id": "chatcmpl-fake", "object": "chat.completion.chunk", "model": modelName, "choices": []map[string]any{{"index": 0, "delta": map[string]any{"content": answer}, "finish_reason": nil}}},
				{"id": "chatcmpl-fake", "object": "chat.completion.chunk", "model": modelName, "choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}}, "usage": usage, "timings": timings},
			} {
				raw, _ := json.Marshal(chunk)
				_, _ = fmt.Fprintf(w, "data: %s\n\n", raw)
				if flusher != nil { flusher.Flush() }
			}
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			if flusher != nil { flusher.Flush() }
			return
		}
		writeJSON(w, map[string]any{
			"id": "chatcmpl-fake", "object": "chat.completion", "model": modelName,
			"choices": []map[string]any{{"index": 0, "message": map[string]any{"role": "assistant", "reasoning_content": thinking, "content": answer}, "finish_reason": "stop"}},
			"usage": usage, "timings": timings,
		})
	})

	srv := &http.Server{Addr: net.JoinHostPort(host, port), Handler: mux}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
"""


@dataclass(frozen=True)
class StagedFullSurfaceEnv:
    """Paths produced by stage_full_surface_environment."""

    workspace: Path
    home: Path
    host_lock_dir: Path
    engine_path: Path
    small_model_path: Path
    longctx_model_path: Path
    auth_path: Path
    settings_path: Path
    report_alpha_path: Path
    report_beta_path: Path
    sweep_path: Path
    speed_task_path: Path
    speed_result_path: Path
    history_run_dir: Path
    presets_path: Path
    chat_sessions_path: Path


def _write_json(path: Path, payload: JsonData, *, mode: int | None = None) -> Path:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(payload, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    if mode is not None:
        path.chmod(mode)
    return path


def _gguf_str(value: str) -> bytes:
    raw = value.encode("utf-8")
    return struct.pack("<Q", len(raw)) + raw


def write_synthetic_gguf(path: Path, *, name: str, context_length: int) -> Path:
    """Write a ~150B valid GGUF v3 header file readable by InferYard asset scanning."""
    path.parent.mkdir(parents=True, exist_ok=True)
    buf = bytearray(b"GGUF")
    buf.extend(struct.pack("<IQQ", 3, 1, 5))
    for key, val in (
        ("general.name", name),
        ("general.architecture", "llama"),
        ("general.file_type", 0),
        ("llama.context_length", context_length),
        ("tokenizer.chat_template", "{{ messages }}"),
    ):
        buf.extend(_gguf_str(key))
        if isinstance(val, int):
            buf.extend(struct.pack("<II", 4, val))
        else:
            buf.extend(struct.pack("<I", 8))
            buf.extend(_gguf_str(val))
    path.write_bytes(bytes(buf))
    return path


def _fake_llama_binary_name() -> str:
    return "llama-server.exe" if os.name == "nt" else "llama-server"


def build_fake_llama_server(workspace: Path) -> Path:
    """Compile the standalone Go fake llama-server binary and place libggml-metal.dylib beside it."""
    engine_dir = workspace / "engines" / FAKE_ENGINE_DIRNAME
    engine_dir.mkdir(parents=True, exist_ok=True)
    binary_path = engine_dir / _fake_llama_binary_name()
    with tempfile.TemporaryDirectory(prefix="fake-llama-src-") as src_tmp:
        src_dir = Path(src_tmp)
        (src_dir / "go.mod").write_text("module fakellamaserver\n\ngo 1.22\n", encoding="utf-8")
        (src_dir / "main.go").write_text(_FAKE_LLAMA_GO_SRC, encoding="utf-8")
        env = dict(os.environ, CGO_ENABLED="0", GOTOOLCHAIN=os.environ.get("GOTOOLCHAIN", "go1.27.3"))
        subprocess.run(["go", "build", "-o", str(binary_path), "."], cwd=src_dir, env=env, check=True)
    binary_path.chmod(0o755)
    (engine_dir / "libggml-metal.dylib").write_bytes(b"fake-metal-dylib\n")
    return binary_path


def _seed_workspace_bundles(workspace: Path) -> None:
    bundles_dir = workspace / "bundles"
    bundles_dir.mkdir(parents=True, exist_ok=True)
    entries: list[dict[str, JsonData]] = []
    with zipfile.ZipFile(_BENCHMARK_ASSETS_ZIP) as archive:
        for name in _WORKSPACE_BUNDLES:
            raw = archive.read(f"benchmarks/bundles/{name}.json")
            target = bundles_dir / f"{name}.json"
            target.write_bytes(raw)
            entries.append({
                "bundle": name, "bundle_path": str(target),
                "bundle_sha256": hashlib.sha256(raw).hexdigest(), "bundle_source": "builtin",
            })
    first, prep_path = entries[0], workspace / "preparation.json"
    _write_json(prep_path, {
        "kind": "community_init.v1", "schema_version": 3, "out": str(workspace),
        "model_requests_sent": 0, "ready_to_run": False,
        "bundles": entries, "default_bundles": ["zh-core"],
        "bundle": first["bundle"], "bundle_path": first["bundle_path"], "bundle_sha256": first["bundle_sha256"],
        "preparation": str(prep_path),
    })


def _seed_history_run(workspace: Path, engine_bin: Path, model_path: Path) -> Path:
    run_dir = workspace / "results" / "hist-batch-1" / "hist-run-1"
    run_dir.mkdir(parents=True, exist_ok=True)
    cases = [
        ("inst-01", "instruction", "pass", 380.0, "请用两句话总结本地模型推理的优势。", "本地推理可保护隐私并保持离线低延迟。", "隐私保护与离线低延迟。"),
        ("math-01", "math", "pass", 420.0, "计算 17 * 23。", "17 * 23 = 391。", "391"),
        ("math-02", "math", "fail", 510.0, "求 1 到 100 所有偶数的和。", "2500", "2550"),
        ("qa-01", "qa", "unscorable", 460.0, "列举一个开源推理引擎。", "llama.cpp。", "llama.cpp / vLLM / mlx-lm"),
    ]
    inputs_doc = {
        "schema_version": 3, "evidence_layout_version": 2, "kind": "run_inputs.v1", "run_id": "hist-run-1",
        "documents": {
            "run": {"payload": {
                "kind": "run", "run_id": "hist-run-1", "trial_id": "trial-1", "diagnostic": False, "relation": "initial",
                "started_at": "2026-06-01T08:00:00Z", "definition_versions": {"scoring": "phase2.v3"},
            }},
            "config": {"payload": {
                "model": {"display_name": SMALL_MODEL_NAME, "local_path": str(model_path), "path": str(model_path)},
                "engine": {
                    "family": "llama-cpp", "name": FAKE_ENGINE_NAME, "adapter": "llama_server",
                    "backend": "metal", "binary_path": str(engine_bin), "release": FAKE_ENGINE_RELEASE,
                },
                "generation": {"reasoning_mode": "on"}, "conditions": {"context_size": 8192},
            }},
            "bundle": {"payload": {
                "bundle_id": "zh-core-v3", "name": "zh-core", "version": "3.1.0",
                "cases": [{"case_id": cid, "category": cat, "prompt": prm, "reference_answer": ref} for cid, cat, _, _, prm, _, ref in cases],
            }},
            "selection": {"payload": {
                "case_ids": [cid for cid, *_ in cases], "scorer_version": "phase2.v3",
            }},
        },
    }
    inputs_path = _write_json(run_dir / "inputs.json", inputs_doc)
    events: list[dict[str, JsonData]] = []
    seq = 1
    for idx, (cid, cat, qual, lat, _prm, resp, _ref) in enumerate(cases):
        req_id = f"req-{idx + 1}"
        utc_start = f"2026-06-01T08:00:{idx * 2 + 1:02d}Z"
        utc_end = f"2026-06-01T08:00:{idx * 2 + 2:02d}Z"
        events.append({"seq": seq, "utc": utc_start, "event_type": "request_started", "phase": "formal", "request_id": req_id, "data": {"case_id": cid}})
        events.append({"seq": seq + 1, "utc": utc_end, "event_type": "request_finished", "phase": "formal", "request_id": req_id, "data": {"case_id": cid, "execution_state": "completed", "latency_ms": lat, "content": resp}})
        events.append({"seq": seq + 2, "utc": utc_end, "event_type": "score", "phase": "formal", "request_id": req_id, "data": {"case_id": cid, "category": cat, "quality_state": qual, "scorer_version": "phase2.v3"}})
        seq += 3
    events.append({"seq": seq, "utc": "2026-06-01T08:00:12Z", "event_type": "run_stopped", "phase": "formal", "request_id": None, "data": {"reason": "plan_finished"}})
    events_path = run_dir / "events.jsonl"
    events_path.write_text("\n".join(json.dumps(e, ensure_ascii=False) for e in events) + "\n", encoding="utf-8")
    manifest_files = {
        rel: {"sha256": hashlib.sha256(raw).hexdigest(), "bytes": len(raw), "derived": False}
        for rel, fp in (("inputs.json", inputs_path), ("events.jsonl", events_path))
        for raw in (fp.read_bytes(),)
    }
    _write_json(run_dir / "manifest.json", {
        "schema_version": 3, "evidence_layout_version": 2, "run_id": "hist-run-1", "sealed": True, "files": manifest_files,
    })
    return run_dir


def _build_studio_report(
    *, run_id: str, source_path: str, model_name: str, engine_bin: Path,
    decode_tps: float, output_tps: float, pass_math_second: bool,
) -> dict[str, JsonData]:
    math_num = 2 if pass_math_second else 1
    svg_bytes = len(PELICAN_SVG.encode("utf-8"))
    return {
        "schema_version": 3, "kind": "studio-report.v1",
        "runs": [{
            "source": {"run_id": run_id, "path": source_path},
            "model": model_name, "threads": 8, "context_size": 8192, "diagnostic": False,
            "facets": {"bundle_label": "zh-core · 3.1.0"},
            "profile": {
                "title": f"{model_name} · llama-cpp",
                "engine": {"binary_path": str(engine_bin), "adapter": "llama_server", "backend": "metal", "family": "llama-cpp"},
                "machine": {"cpu": "Apple M3 Max", "gpu": "Apple M3 Max", "logical_cpus": 16, "memory_total_bytes": 68719476736},
            },
            "summary": {"completion_rate": {"numerator": 4, "denominator": 4, "excluded": 0}, "stop_reason": "plan_finished"},
            "dashboard": {
                "quality": {"numerator": 1 + math_num, "denominator": 3, "excluded": 1, "complete": True, "reason": None},
                "categories": [
                    {"id": "instruction", "label": "指令遵循", "rate": {"numerator": 1, "denominator": 1, "excluded": 0}},
                    {"id": "math", "label": "数学推理", "rate": {"numerator": math_num, "denominator": 2, "excluded": 0}},
                    {"id": "qa", "label": "知识问答", "rate": {"numerator": 0, "denominator": 0, "excluded": 1}},
                ],
                "latency": {"sample_count": 4, "excluded": 0, "min": 380.0, "p50": 440.0, "p95": None, "max": 510.0},
                "sampled_peak_rss_bytes": 1610612736.0, "sampled_peak_rss_reason": None,
                "sampled_minimum_available_bytes": 42949672960.0, "minimum_available_reason": None,
                "sampled_peak_gpu_memory_bytes": 1610612736.0, "sampled_peak_gpu_memory_reason": None,
                "throughput": {
                    "requests_per_second": 2.2, "requests_per_second_reason": None,
                    "output_tokens_per_second": output_tps, "output_tokens_per_second_reason": None,
                    "goodput_per_second": 1.65, "goodput_per_second_reason": None,
                    "decode_tokens_per_second": decode_tps, "decode_tokens_per_second_reason": None,
                },
            },
            "requests": [
                {"case_id": "inst-01", "category_label": "指令遵循", "state": "completed", "quality": "pass", "latency_ms": 380.0, "prompt": "请用两句话总结本地模型推理的优势。", "response": "本地推理可保护隐私数据不外传，并在离线环境中保持低延迟响应。", "reference_answer": "隐私保护与离线低延迟。"},
                {"case_id": "math-01", "category_label": "数学推理", "state": "completed", "quality": "pass", "latency_ms": 420.0, "prompt": "计算 17 * 23。", "response": "17 * 23 = 391。", "reference_answer": "391"},
                {"case_id": "math-02", "category_label": "数学推理", "state": "completed", "quality": "pass" if pass_math_second else "fail", "latency_ms": 510.0, "prompt": "求 1 到 100 所有偶数的和。", "response": "2550" if pass_math_second else "2500", "reference_answer": "2550"},
                {"case_id": "qa-01", "category_label": "知识问答", "state": "completed", "quality": "unscorable", "latency_ms": 460.0, "prompt": "列举一个开源推理引擎。", "response": "llama.cpp。", "reference_answer": "llama.cpp / vLLM / mlx-lm"},
            ],
            "svg_outputs": [{"case_id": "pelican-bike-01", "prompt": "用 SVG 画一只骑自行车的鹈鹕。", "status": "ok", "svg": PELICAN_SVG, "bytes": svg_bytes}],
        }],
    }


def _seed_sweep_and_speed(workspace: Path) -> tuple[Path, Path, Path]:
    base_req = {"model": SMALL_MODEL_NAME, "engine": FAKE_ENGINE_NAME, "context_size": 8192, "port": 0, "lan_access": False, "preset_name": ""}
    sweep_path = _write_json(workspace / "sweeps" / "sweep-demo-1" / "sweep.json", {
        "schema_version": 1, "id": "sweep-demo-1", "node_id": "", "state": "completed",
        "created_at": "2026-06-01T08:00:00Z", "updated_at": "2026-06-01T08:05:00Z",
        "family": "llama-cpp", "bundle": "zh-core", "reasoning_mode": "on", "speed_floor_tps": 10.0,
        "base": base_req,
        "hardware": {"hardware": {"apple_silicon": True, "memory_total_bytes": 68719476736}, "captured_at": "2026-06-01T08:00:00Z", "os": "darwin", "arch": "arm64", "engine_version": FAKE_ENGINE_RELEASE},
        "items": [{
            "index": 0, "status": "done", "round": 1, "values": {"flash_attention": "on"},
            "params": {"flash_attention": True}, "request": base_req, "finished_at": "2026-06-01T08:05:00Z",
            "metrics": {"passed": 3, "valid": 4, "rate": 0.75, "decode_tokens_per_second": 88.5, "output_tokens_per_second": 84.0, "peak_memory_bytes": 1610612736.0, "quality_complete": True},
        }],
        "recommendation": {"index": 0, "reason": "only_qualified", "speed_metric": "decode_tps"},
    })
    plan_sha = hashlib.sha256(b"speed-demo-1-plan").hexdigest()
    trial_ids = ["t1", "t2", "t3", "t4", "t5"]
    speed_batch_dir = workspace / "results" / "speed-demo-1"
    speed_dir = workspace / "logs" / "context-speed-tasks"
    speed_task_path = _write_json(speed_dir / "speed-demo-1.json", {
        "version": 1,
        "task": {
            "task_id": "speed-demo-1", "kind": "context_speed", "state": "done", "backend": "metal",
            "model_name": LONGCTX_MODEL_NAME, "engine_name": FAKE_ENGINE_NAME,
            "created_at": "2026-06-01T09:00:00Z", "started_at": "2026-06-01T09:00:01Z", "finished_at": "2026-06-01T09:01:00Z",
            "context_speed": {
                "display_model": LONGCTX_MODEL_NAME, "display_engine": FAKE_ENGINE_NAME,
                "completed": 5, "model": LONGCTX_MODEL_NAME, "engine": FAKE_ENGINE_NAME,
                "context": 65536, "stage": "done",
                "plan": {"path": str(speed_batch_dir / "frozen-plan" / "plan.json"), "sha256": plan_sha, "trial_ids": trial_ids, "max_wall_seconds": 600.0},
                "batch": {"path": str(speed_batch_dir), "runs": []},
            },
        },
    })
    speed_result_path = _write_json(speed_dir / "speed-demo-1.result.json", {
        "schema_version": 3, "kind": "context_speed_result.v1", "read_state": "readable", "profile": "context-speed.v1",
        "source": {"plan_sha256": plan_sha, "batch_path": str(speed_batch_dir)},
        "metadata": {
            "model": {"display_name": LONGCTX_MODEL_NAME, "format": "gguf"},
            "engine": {"family": "llama-cpp", "release": FAKE_ENGINE_RELEASE, "backend": "metal"},
            "selected_context_tokens": 65536,
        },
        "execution": {"counts": {"completed": 5, "not_executed": 0, "cancelled": 0, "invalid": 0}},
        "measurement": {"status": "complete", "valid_count": 5, "reasons": []},
        "samples": [
            {
                "trial_id": tid, "measurement": {"status": "valid", "reasons": []},
                "columns": {
                    "context": {"value": 65536}, "prompt_length": {"value": 49152},
                    "time": {"value": 12.0 + i * 0.2}, "prefill": {"value": 4100.0 - i * 15.0}, "decode": {"value": 64.5 + i * 0.4},
                },
            }
            for i, tid in enumerate(trial_ids)
        ],
        "summary": {"columns": {
            "context": {"value": 65536}, "prompt_length": {"value": 49152},
            "time": {"min": 12.0, "median": 12.4, "max": 12.8},
            "prefill": {"min": 4040.0, "median": 4070.0, "max": 4100.0},
            "decode": {"min": 64.5, "median": 65.3, "max": 66.1},
        }},
    })
    return sweep_path, speed_task_path, speed_result_path


def stage_full_surface_environment(
    output_dir: Path, *, supabase_url: str, build_engine: bool = True
) -> StagedFullSurfaceEnv:
    """Populate a completely self-contained isolated workspace & home for FullSurfaceUITests."""
    root = output_dir.resolve()
    workspace, home, host_lock_dir = root / "workspace", root / "home", root / "host"
    for folder in (
        workspace / "engines", workspace / "models", workspace / "results",
        workspace / "reports", workspace / "sweeps", workspace / "logs" / "context-speed-tasks",
        workspace / "assets", workspace / "preflight", workspace / "candidates", workspace / "bound",
        home, host_lock_dir,
    ):
        folder.mkdir(parents=True, exist_ok=True)

    _seed_workspace_bundles(workspace)
    if build_engine:
        engine_path = build_fake_llama_server(workspace)
    else:
        engine_dir = workspace / "engines" / FAKE_ENGINE_DIRNAME
        engine_dir.mkdir(parents=True, exist_ok=True)
        engine_path = engine_dir / _fake_llama_binary_name()
        engine_path.write_text("#!/bin/sh\necho 'version: 12232 (f702476)'\n", encoding="utf-8")
        engine_path.chmod(0o755)
        (engine_dir / "libggml-metal.dylib").write_bytes(b"fake-metal-dylib\n")

    small_model = write_synthetic_gguf(workspace / "models" / SMALL_MODEL_NAME, name="Demo Small", context_length=8192)
    longctx_model = write_synthetic_gguf(workspace / "models" / LONGCTX_MODEL_NAME, name="Demo LongCtx", context_length=262144)
    history_run_dir = _seed_history_run(workspace, engine_path, small_model)
    report_alpha_path = _write_json(
        workspace / "reports" / "rep-alpha" / "studio.json",
        _build_studio_report(run_id="hist-run-1", source_path=str(history_run_dir), model_name=SMALL_MODEL_NAME, engine_bin=engine_path, decode_tps=88.5, output_tps=84.0, pass_math_second=False),
    )
    report_beta_path = _write_json(
        workspace / "reports" / "rep-beta" / "studio.json",
        _build_studio_report(run_id="hist-run-2", source_path=str(workspace / "results" / "hist-batch-2" / "hist-run-2"), model_name=LONGCTX_MODEL_NAME, engine_bin=engine_path, decode_tps=96.2, output_tps=91.4, pass_math_second=True),
    )
    sweep_path, speed_task_path, speed_result_path = _seed_sweep_and_speed(workspace)
    presets_path = _write_json(workspace / "service-presets.json", {
        "version": 1,
        "presets": [{"preset_name": "Demo Preset", "model": SMALL_MODEL_NAME, "engine": FAKE_ENGINE_NAME, "context_size": 8192, "last_started_at": "2026-06-01T08:00:00Z"}],
    })
    settings_path = write_studio_settings(home, workspace, keep_services_on_quit=False)
    chat_sessions_path = _write_json(studio_settings_path(home).parent / "chat-sessions.json", {
        "version": 1,
        "sessions": [{
            "id": "chat-seeded-1", "title": "Seeded UI Chat", "target_id": "",
            "messages": [
                {"id": "m-1", "role": "user", "content": "介绍一下 InferYard Studio。", "status": "done", "created_at": "2026-06-01T08:29:00Z"},
                {"id": "m-2", "role": "assistant", "thinking": "概括核心推理与测评能力。", "content": "InferYard Studio 提供本地模型服务管理、对话体验与可复现测评报告。", "status": "done", "created_at": "2026-06-01T08:29:05Z"},
            ],
            "params": {"thinking_mode": True, "temperature": 0.7, "top_p": 0.9, "max_tokens": 2048},
            "created_at": "2026-06-01T08:29:00Z", "updated_at": "2026-06-01T08:30:00Z",
        }],
    })
    clean_supabase = supabase_url.rstrip("/")
    auth_path = _write_json(home / ".config" / "inferyard" / "auth.json", {
        "schema_version": 1, "supabase_url": clean_supabase,
        "access_token": "test-access-token", "refresh_token": "test-refresh-token",
        "expires_at": "2035-01-01T00:00:00Z", "user_id": SEED_USER_ID, "github_login": SEED_LOGIN,
        "avatar_url": f"{clean_supabase}/storage/v1/object/public/avatars/{SEED_LOGIN}.png",
        "updated_at": "2026-06-01T08:00:00Z",
    }, mode=0o600)

    return StagedFullSurfaceEnv(
        workspace=workspace, home=home, host_lock_dir=host_lock_dir,
        engine_path=engine_path, small_model_path=small_model, longctx_model_path=longctx_model,
        auth_path=auth_path, settings_path=settings_path,
        report_alpha_path=report_alpha_path, report_beta_path=report_beta_path,
        sweep_path=sweep_path, speed_task_path=speed_task_path, speed_result_path=speed_result_path,
        history_run_dir=history_run_dir, presets_path=presets_path, chat_sessions_path=chat_sessions_path,
    )
