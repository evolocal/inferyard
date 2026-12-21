"""Stage isolated workspace, fake llama-server, synthetic GGUF models, and seeded Studio artifacts."""

from __future__ import annotations

import contextlib
import hashlib
import json
import os
import sqlite3
import zipfile
from dataclasses import dataclass
from pathlib import Path

from fake_llama_stage import (
    build_fake_llama_server as _build_fake_llama_server, fake_llama_binary_name, write_synthetic_gguf,
)
from full_surface_stub import PELICAN_SVG, SEED_LOGIN, SEED_USER_ID
from ui_runner_common import JsonData, studio_settings_path, write_json, write_studio_settings

_BENCHMARK_ASSETS_ZIP = Path(__file__).resolve().parents[3] / "internal" / "embedded" / "benchmarks" / "assets.zip"
_WORKSPACE_BUNDLES = ("zh-core", "zh-svg-pelican", "zh-os-ops")
FAKE_ENGINE_DIRNAME = "llama-cpp-fake"
FAKE_ENGINE_NAME = f"{FAKE_ENGINE_DIRNAME} · llama-server"
FAKE_ENGINE_VERSION = "version: 12232 (f702476)"
FAKE_ENGINE_RELEASE = "b12232-f702476"
SMALL_MODEL_NAME = "Demo-Small-Q4_K_M.gguf"
LONGCTX_MODEL_NAME = "Demo-LongCtx-Q4_K_M.gguf"


@dataclass(frozen=True)
class StagedFullSurfaceEnv:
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


def _fake_llama_binary_name() -> str:
    return "llama-server.exe" if os.name == "nt" else fake_llama_binary_name()


def build_fake_llama_server(workspace: Path) -> Path:
    return _build_fake_llama_server(workspace / "engines" / FAKE_ENGINE_DIRNAME)


def _seed_workspace_bundles(workspace: Path) -> None:
    bundles_dir = workspace / "bundles"
    bundles_dir.mkdir(parents=True, exist_ok=True)
    entries: list[dict[str, JsonData]] = []
    with zipfile.ZipFile(_BENCHMARK_ASSETS_ZIP) as archive:
        for name in _WORKSPACE_BUNDLES:
            raw = archive.read(f"benchmarks/bundles/{name}.json")
            target = bundles_dir / f"{name}.json"
            target.write_bytes(raw)
            entries.append({"bundle": name, "bundle_path": str(target), "bundle_sha256": hashlib.sha256(raw).hexdigest(), "bundle_source": "builtin"})
    first, prep_path = entries[0], workspace / "preparation.json"
    write_json(prep_path, {
        "kind": "community_init.v1", "schema_version": 3, "out": str(workspace), "model_requests_sent": 0,
        "ready_to_run": False, "bundles": entries, "default_bundles": ["zh-core"],
        "bundle": first["bundle"], "bundle_path": first["bundle_path"], "bundle_sha256": first["bundle_sha256"], "preparation": str(prep_path),
    })


def _seed_history_run(workspace: Path, engine_bin: Path, model_path: Path) -> Path:
    run_dir = workspace / "results/hist-batch-1/hist-run-1"
    run_dir.mkdir(parents=True, exist_ok=True)
    cases = (
        ("inst-01", "instruction", "pass", 380.0, "请用两句话总结本地模型推理的优势。", "本地推理可保护隐私并保持离线低延迟。", "隐私保护与离线低延迟。"),
        ("math-01", "math", "pass", 420.0, "计算 17 * 23。", "17 * 23 = 391。", "391"),
        ("math-02", "math", "fail", 510.0, "求 1 到 100 所有偶数的和。", "2500", "2550"),
        ("qa-01", "qa", "unscorable", 460.0, "列举一个开源推理引擎。", "llama.cpp。", "llama.cpp / vLLM / mlx-lm"),
    )
    inputs_path = write_json(run_dir / "inputs.json", {
        "schema_version": 3, "evidence_layout_version": 2, "kind": "run_inputs.v1", "run_id": "hist-run-1",
        "documents": {
            "run": {"payload": {"kind": "run", "run_id": "hist-run-1", "trial_id": "trial-1", "diagnostic": False, "relation": "initial", "started_at": "2026-06-01T08:00:00Z", "definition_versions": {"scoring": "phase2.v3"}}},
            "config": {"payload": {"model": {"display_name": SMALL_MODEL_NAME, "local_path": str(model_path), "path": str(model_path)}, "engine": {"family": "llama-cpp", "name": FAKE_ENGINE_NAME, "adapter": "llama_server", "backend": "metal", "binary_path": str(engine_bin), "release": FAKE_ENGINE_RELEASE}, "generation": {"reasoning_mode": "on"}, "conditions": {"context_size": 8192}}},
            "bundle": {"payload": {"bundle_id": "zh-core-v3", "name": "zh-core", "version": "3.1.0", "cases": [{"case_id": c, "category": cat, "prompt": prm, "reference_answer": ref} for c, cat, _, _, prm, _, ref in cases]}},
            "selection": {"payload": {"case_ids": [c for c, *_ in cases], "scorer_version": "phase2.v3"}},
        },
    })
    events: list[dict[str, JsonData]] = []
    for idx, (cid, cat, qual, lat, _prm, resp, _ref) in enumerate(cases):
        s, req_id = idx * 3 + 1, f"req-{idx + 1}"
        u1, u2 = f"2026-06-01T08:00:{idx * 2 + 1:02d}Z", f"2026-06-01T08:00:{idx * 2 + 2:02d}Z"
        events.extend((
            {"seq": s, "utc": u1, "event_type": "request_started", "phase": "formal", "request_id": req_id, "data": {"case_id": cid}},
            {"seq": s + 1, "utc": u2, "event_type": "request_finished", "phase": "formal", "request_id": req_id, "data": {"case_id": cid, "execution_state": "completed", "latency_ms": lat, "content": resp}},
            {"seq": s + 2, "utc": u2, "event_type": "score", "phase": "formal", "request_id": req_id, "data": {"case_id": cid, "category": cat, "quality_state": qual, "scorer_version": "phase2.v3"}},
        ))
    events.append({"seq": len(events) + 1, "utc": "2026-06-01T08:00:12Z", "event_type": "run_stopped", "phase": "formal", "request_id": None, "data": {"reason": "plan_finished"}})
    events_path = run_dir / "events.jsonl"
    events_path.write_text("\n".join(json.dumps(e, ensure_ascii=False) for e in events) + "\n", encoding="utf-8")
    mfiles: dict[str, JsonData] = {rel: {"sha256": hashlib.sha256(raw).hexdigest(), "bytes": len(raw), "derived": False} for rel, fp in (("inputs.json", inputs_path), ("events.jsonl", events_path)) for raw in (fp.read_bytes(),)}
    write_json(run_dir / "manifest.json", {"schema_version": 3, "evidence_layout_version": 2, "run_id": "hist-run-1", "sealed": True, "files": mfiles})
    return run_dir


def _build_studio_report(*, run_id: str, source_path: str, model_name: str, engine_bin: Path, decode_tps: float, output_tps: float, pass_math_second: bool) -> dict[str, JsonData]:
    mnum = 2 if pass_math_second else 1
    return {
        "schema_version": 3, "kind": "studio-report.v1",
        "runs": [{
            "source": {"run_id": run_id, "path": source_path}, "model": model_name, "threads": 8, "context_size": 8192, "diagnostic": False,
            "facets": {"bundle_label": "zh-core · 3.1.0"},
            "profile": {"title": f"{model_name} · llama-cpp", "engine": {"binary_path": str(engine_bin), "adapter": "llama_server", "backend": "metal", "family": "llama-cpp"}, "machine": {"cpu": "Apple M3 Max", "gpu": "Apple M3 Max", "logical_cpus": 16, "memory_total_bytes": 68719476736}},
            "summary": {"completion_rate": {"numerator": 4, "denominator": 4, "excluded": 0}, "stop_reason": "plan_finished"},
            "dashboard": {
                "quality": {"numerator": 1 + mnum, "denominator": 3, "excluded": 1, "complete": True, "reason": None},
                "categories": [
                    {"id": "instruction", "label": "指令遵循", "rate": {"numerator": 1, "denominator": 1, "excluded": 0}},
                    {"id": "math", "label": "数学推理", "rate": {"numerator": mnum, "denominator": 2, "excluded": 0}},
                    {"id": "qa", "label": "知识问答", "rate": {"numerator": 0, "denominator": 0, "excluded": 1}},
                ],
                "latency": {"sample_count": 4, "excluded": 0, "min": 380.0, "p50": 440.0, "p95": None, "max": 510.0},
                "sampled_peak_rss_bytes": 1610612736.0, "sampled_peak_rss_reason": None,
                "sampled_minimum_available_bytes": 42949672960.0, "minimum_available_reason": None,
                "sampled_peak_gpu_memory_bytes": 1610612736.0, "sampled_peak_gpu_memory_reason": None,
                "throughput": {"requests_per_second": 2.2, "requests_per_second_reason": None, "output_tokens_per_second": output_tps, "output_tokens_per_second_reason": None, "goodput_per_second": 1.65, "goodput_per_second_reason": None, "decode_tokens_per_second": decode_tps, "decode_tokens_per_second_reason": None},
            },
            "requests": [
                {"case_id": "inst-01", "category_label": "指令遵循", "state": "completed", "quality": "pass", "latency_ms": 380.0, "prompt": "请用两句话总结本地模型推理的优势。", "response": "本地推理可保护隐私数据不外传，并在离线环境中保持低延迟响应。", "reference_answer": "隐私保护与离线低延迟。"},
                {"case_id": "math-01", "category_label": "数学推理", "state": "completed", "quality": "pass", "latency_ms": 420.0, "prompt": "计算 17 * 23。", "response": "17 * 23 = 391。", "reference_answer": "391"},
                {"case_id": "math-02", "category_label": "数学推理", "state": "completed", "quality": "pass" if pass_math_second else "fail", "latency_ms": 510.0, "prompt": "求 1 到 100 所有偶数的和。", "response": "2550" if pass_math_second else "2500", "reference_answer": "2550"},
                {"case_id": "qa-01", "category_label": "知识问答", "state": "completed", "quality": "unscorable", "latency_ms": 460.0, "prompt": "列举一个开源推理引擎。", "response": "llama.cpp。", "reference_answer": "llama.cpp / vLLM / mlx-lm"},
            ],
            "svg_outputs": [{"case_id": "pelican-bike-01", "prompt": "用 SVG 画一只骑自行车的鹈鹕。", "status": "ok", "svg": PELICAN_SVG, "bytes": len(PELICAN_SVG.encode("utf-8"))}],
        }],
    }


_STUDIO_DB_SCHEMA_V1_SQL = """
CREATE TABLE IF NOT EXISTS studio_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS chat_sessions (session_id TEXT PRIMARY KEY, title TEXT NOT NULL DEFAULT '', target_id TEXT NOT NULL DEFAULT '', params_json TEXT NOT NULL, updated_at TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS idx_chat_sessions_updated_at ON chat_sessions(updated_at DESC);
CREATE TABLE IF NOT EXISTS chat_messages (session_id TEXT NOT NULL, ord INTEGER NOT NULL, message_id TEXT NOT NULL, role TEXT NOT NULL, content TEXT NOT NULL DEFAULT '', thinking TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT '', model_label TEXT NOT NULL DEFAULT '', engine_label TEXT NOT NULL DEFAULT '', error_text TEXT NOT NULL DEFAULT '', metrics_json TEXT NOT NULL DEFAULT '{}', created_at TEXT NOT NULL, PRIMARY KEY (session_id, ord), FOREIGN KEY (session_id) REFERENCES chat_sessions(session_id) ON DELETE CASCADE);
CREATE INDEX IF NOT EXISTS idx_chat_messages_session_msg ON chat_messages(session_id, message_id);
CREATE TABLE IF NOT EXISTS service_presets (scope_key TEXT NOT NULL, node_id TEXT NOT NULL, model TEXT NOT NULL, engine TEXT NOT NULL, preset_name TEXT NOT NULL, port INTEGER NOT NULL DEFAULT 0, lan_access INTEGER NOT NULL DEFAULT 0, context_size INTEGER NOT NULL DEFAULT 0, gpu_layers INTEGER, threads INTEGER, extra_args_json TEXT NOT NULL DEFAULT '[]', formal INTEGER NOT NULL DEFAULT 0, last_started_at TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL, PRIMARY KEY (scope_key, node_id, model, engine, preset_name));
CREATE INDEX IF NOT EXISTS idx_service_presets_scope_node ON service_presets(scope_key, node_id, last_started_at DESC);
CREATE TABLE IF NOT EXISTS service_exits (scope_key TEXT NOT NULL, notice_id TEXT NOT NULL, service_id TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '', engine TEXT NOT NULL DEFAULT '', created_ord INTEGER NOT NULL DEFAULT 0, payload_json TEXT NOT NULL, updated_at TEXT NOT NULL, PRIMARY KEY (scope_key, notice_id));
CREATE INDEX IF NOT EXISTS idx_service_exits_scope_ord ON service_exits(scope_key, created_ord DESC);
CREATE TABLE IF NOT EXISTS remote_nodes (node_id TEXT PRIMARY KEY, transport TEXT NOT NULL, display_name TEXT NOT NULL DEFAULT '', hostname TEXT NOT NULL DEFAULT '', platform TEXT NOT NULL DEFAULT '', revoked INTEGER NOT NULL DEFAULT 0, record_json TEXT NOT NULL, updated_at TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS idx_remote_nodes_revoked ON remote_nodes(revoked);
CREATE TABLE IF NOT EXISTS remote_reports_cache (scope_key TEXT NOT NULL, node_id TEXT NOT NULL, remote_report_id TEXT NOT NULL, modified_at TEXT NOT NULL, meta_json TEXT NOT NULL, summary_runs_json TEXT NOT NULL DEFAULT '[]', studio_json BLOB NOT NULL, updated_at TEXT NOT NULL, PRIMARY KEY (scope_key, node_id, remote_report_id));
CREATE INDEX IF NOT EXISTS idx_remote_reports_scope_node ON remote_reports_cache(scope_key, node_id, modified_at DESC);
CREATE TABLE IF NOT EXISTS kv_cache (cache_key TEXT PRIMARY KEY, value_json TEXT NOT NULL, expires_at TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS idx_kv_cache_expires_at ON kv_cache(expires_at);
PRAGMA user_version = 1;
"""


def _seed_studio_presets_db(settings_dir: Path, workspace: Path) -> Path:
    db_path = settings_dir / "studio.db"
    db_path.parent.mkdir(parents=True, exist_ok=True)
    scope_key = str(workspace.resolve())
    with contextlib.closing(sqlite3.connect(db_path)) as conn:
        conn.executescript(_STUDIO_DB_SCHEMA_V1_SQL)
        conn.execute(
            """INSERT OR REPLACE INTO service_presets
               (scope_key, node_id, model, engine, preset_name, port, lan_access, context_size, gpu_layers, threads, extra_args_json, formal, last_started_at, updated_at)
               VALUES (?, '', ?, ?, 'Demo Preset', 0, 0, 8192, NULL, NULL, '[]', 0, '2026-06-01T08:00:00Z', '2026-06-01T08:00:00Z')""",
            (scope_key, SMALL_MODEL_NAME, FAKE_ENGINE_NAME),
        )
        conn.commit()
    if os.name == "posix":
        db_path.chmod(0o600)
    return db_path


def _seed_sweep_and_speed(workspace: Path) -> tuple[Path, Path, Path]:
    base_req: dict[str, JsonData] = {"model": SMALL_MODEL_NAME, "engine": FAKE_ENGINE_NAME, "context_size": 8192, "port": 0, "lan_access": False, "preset_name": ""}
    sweep_path = write_json(workspace / "sweeps/sweep-demo-1/sweep.json", {
        "schema_version": 1, "id": "sweep-demo-1", "node_id": "", "state": "completed", "created_at": "2026-06-01T08:00:00Z", "updated_at": "2026-06-01T08:05:00Z",
        "family": "llama-cpp", "bundle": "zh-core", "reasoning_mode": "on", "speed_floor_tps": 10.0, "base": base_req,
        "hardware": {"hardware": {"apple_silicon": True, "memory_total_bytes": 68719476736}, "captured_at": "2026-06-01T08:00:00Z", "os": "darwin", "arch": "arm64", "engine_version": FAKE_ENGINE_RELEASE},
        "items": [{"index": 0, "status": "done", "round": 1, "values": {"flash_attention": "on"}, "params": {"flash_attention": True}, "request": base_req, "finished_at": "2026-06-01T08:05:00Z", "metrics": {"passed": 3, "valid": 4, "rate": 0.75, "decode_tokens_per_second": 88.5, "output_tokens_per_second": 84.0, "peak_memory_bytes": 1610612736.0, "quality_complete": True}}],
        "recommendation": {"index": 0, "reason": "only_qualified", "speed_metric": "decode_tps"},
    })
    plan_sha, tids = hashlib.sha256(b"speed-demo-1-plan").hexdigest(), ["t1", "t2", "t3", "t4", "t5"]
    batch_dir, sdir = workspace / "results/speed-demo-1", workspace / "logs/context-speed-tasks"
    task_p = write_json(sdir / "speed-demo-1.json", {
        "version": 1, "task": {"task_id": "speed-demo-1", "kind": "context_speed", "state": "done", "backend": "metal", "model_name": LONGCTX_MODEL_NAME, "engine_name": FAKE_ENGINE_NAME, "created_at": "2026-06-01T09:00:00Z", "started_at": "2026-06-01T09:00:01Z", "finished_at": "2026-06-01T09:01:00Z", "context_speed": {"display_model": LONGCTX_MODEL_NAME, "display_engine": FAKE_ENGINE_NAME, "completed": 5, "model": LONGCTX_MODEL_NAME, "engine": FAKE_ENGINE_NAME, "context": 65536, "stage": "done", "plan": {"path": str(batch_dir / "frozen-plan/plan.json"), "sha256": plan_sha, "trial_ids": tids, "max_wall_seconds": 600.0}, "batch": {"path": str(batch_dir), "runs": []}}},
    })
    res_p = write_json(sdir / "speed-demo-1.result.json", {
        "schema_version": 3, "kind": "context_speed_result.v1", "read_state": "readable", "profile": "context-speed.v1",
        "source": {"plan_sha256": plan_sha, "batch_path": str(batch_dir)},
        "metadata": {"model": {"display_name": LONGCTX_MODEL_NAME, "format": "gguf"}, "engine": {"family": "llama-cpp", "release": FAKE_ENGINE_RELEASE, "backend": "metal"}, "selected_context_tokens": 65536},
        "execution": {"counts": {"completed": 5, "not_executed": 0, "cancelled": 0, "invalid": 0}},
        "measurement": {"status": "complete", "valid_count": 5, "reasons": []},
        "samples": [{"trial_id": tid, "measurement": {"status": "valid", "reasons": []}, "columns": {"context": {"value": 65536}, "prompt_length": {"value": 49152}, "time": {"value": 12.0 + i * 0.2}, "prefill": {"value": 4100.0 - i * 15.0}, "decode": {"value": 64.5 + i * 0.4}}} for i, tid in enumerate(tids)],
        "summary": {"columns": {"context": {"value": 65536}, "prompt_length": {"value": 49152}, "time": {"min": 12.0, "median": 12.4, "max": 12.8}, "prefill": {"min": 4040.0, "median": 4070.0, "max": 4100.0}, "decode": {"min": 64.5, "median": 65.3, "max": 66.1}}},
    })
    return sweep_path, task_p, res_p


def stage_full_surface_environment(output_dir: Path, *, supabase_url: str, build_engine: bool = True) -> StagedFullSurfaceEnv:
    root = output_dir.resolve()
    workspace, home, host_lock_dir = root / "workspace", root / "home", root / "host"
    for d in (workspace / "engines", workspace / "models", workspace / "results", workspace / "reports", workspace / "sweeps", workspace / "logs/context-speed-tasks", workspace / "assets", workspace / "preflight", workspace / "candidates", workspace / "bound", home, host_lock_dir):
        d.mkdir(parents=True, exist_ok=True)
    _seed_workspace_bundles(workspace)
    if build_engine:
        engine_path = build_fake_llama_server(workspace)
    else:
        ed = workspace / "engines" / FAKE_ENGINE_DIRNAME
        ed.mkdir(parents=True, exist_ok=True)
        engine_path = ed / _fake_llama_binary_name()
        engine_path.write_text("#!/bin/sh\necho 'version: 12232 (f702476)'\n", encoding="utf-8")
        engine_path.chmod(0o755)
        (ed / "libggml-metal.dylib").write_bytes(b"fake-metal-dylib\n")
    small = write_synthetic_gguf(workspace / "models" / SMALL_MODEL_NAME, name="Demo Small", context_length=8192)
    longctx = write_synthetic_gguf(workspace / "models" / LONGCTX_MODEL_NAME, name="Demo LongCtx", context_length=262144)
    hist_dir = _seed_history_run(workspace, engine_path, small)
    rep_a = write_json(workspace / "reports/rep-alpha/studio.json", _build_studio_report(run_id="hist-run-1", source_path=str(hist_dir), model_name=SMALL_MODEL_NAME, engine_bin=engine_path, decode_tps=88.5, output_tps=84.0, pass_math_second=False))
    rep_b = write_json(workspace / "reports/rep-beta/studio.json", _build_studio_report(run_id="hist-run-2", source_path=str(workspace / "results/hist-batch-2/hist-run-2"), model_name=LONGCTX_MODEL_NAME, engine_bin=engine_path, decode_tps=96.2, output_tps=91.4, pass_math_second=True))
    sweep_p, speed_tp, speed_rp = _seed_sweep_and_speed(workspace)
    settings_p = write_studio_settings(home, workspace, keep_services_on_quit=False)
    presets_p = _seed_studio_presets_db(settings_p.parent, workspace)
    chats_p = write_json(studio_settings_path(home).parent / "chat-sessions.json", {
        "version": 1, "sessions": [{"id": "chat-seeded-1", "title": "Seeded UI Chat", "target_id": "", "messages": [{"id": "m-1", "role": "user", "content": "介绍一下 InferYard Studio。", "status": "done", "created_at": "2026-06-01T08:29:00Z"}, {"id": "m-2", "role": "assistant", "thinking": "概括核心推理与测评能力。", "content": "InferYard Studio 提供本地模型服务管理、对话体验与可复现测评报告。", "status": "done", "created_at": "2026-06-01T08:29:05Z"}], "params": {"thinking_mode": True, "temperature": 0.7, "top_p": 0.9, "max_tokens": 2048}, "created_at": "2026-06-01T08:29:00Z", "updated_at": "2026-06-01T08:30:00Z"}],
    })
    clean_sb = supabase_url.rstrip("/")
    auth_p = write_json(home / ".config/inferyard/auth.json", {
        "schema_version": 1, "supabase_url": clean_sb, "access_token": "test-access-token", "refresh_token": "test-refresh-token",
        "expires_at": "2035-01-01T00:00:00Z", "user_id": SEED_USER_ID, "github_login": SEED_LOGIN,
        "avatar_url": f"{clean_sb}/storage/v1/object/public/avatars/{SEED_LOGIN}.png", "updated_at": "2026-06-01T08:00:00Z",
    }, mode=0o600)
    return StagedFullSurfaceEnv(workspace, home, host_lock_dir, engine_path, small, longctx, auth_p, settings_p, rep_a, rep_b, sweep_p, speed_tp, speed_rp, hist_dir, presets_p, chats_p)
