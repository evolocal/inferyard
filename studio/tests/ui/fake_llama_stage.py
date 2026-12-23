"""Fake llama-server builder and synthetic GGUF fixture helpers for UI e2e tests."""

from __future__ import annotations

import os
import struct
import subprocess
import tempfile
from pathlib import Path

from ui_runner_common import go_build_env, write_json

_FAKE_LLAMA_GO_TMPL = r'''package main

import (
	"context"; "encoding/json"; "fmt"; "net"; "net/http"; "os"; "os/signal"
	"path/filepath"; "strconv"; "strings"; "syscall"; "time"
)

const pelicanSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 240 160"><rect width="240" height="160" fill="#eef6ff"/><circle cx="70" cy="120" r="24" fill="none" stroke="#2563eb" stroke-width="5"/><circle cx="170" cy="120" r="24" fill="none" stroke="#2563eb" stroke-width="5"/><path d="M70 120 L115 80 L170 120" fill="none" stroke="#1e293b" stroke-width="4"/><ellipse cx="118" cy="52" rx="22" ry="14" fill="#ffffff" stroke="#1e293b" stroke-width="3"/><polygon points="138,48 168,54 138,60" fill="#f59e0b"/></svg>`

func main() {
	host, port, modelPath, alias, ctxSize, flashAttn := "127.0.0.1", "8080", "__DEFAULT_MODEL__", "", 8192, false
	parseBoolOpt := func(v string) bool {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "on", "1", "true", "yes": return true
		default: return false
		}
	}
	for i, args := 0, os.Args[1:]; i < len(args); i++ {
		switch args[i] {
		case "--version", "-v": fmt.Println("__VERSION_BANNER__"); return
		case "--host": if i+1 < len(args) { i++; host = args[i] }
		case "--port": if i+1 < len(args) { i++; port = args[i] }
		case "-m", "--model": if i+1 < len(args) { i++; modelPath = args[i] }
		case "-a", "--alias", "--served-model-name": if i+1 < len(args) { i++; alias = args[i] }
		case "-c", "--ctx-size", "--context-length", "--max-model-len":
			if i+1 < len(args) { i++; if n, err := strconv.Atoi(args[i]); err == nil && n > 0 { ctxSize = n } }
		case "-fa", "--flash-attn":
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") { i++; flashAttn = parseBoolOpt(args[i]) } else { flashAttn = true }
		default:
			if v, ok := strings.CutPrefix(args[i], "--alias="); ok { alias = v }
			if v, ok := strings.CutPrefix(args[i], "-fa="); ok { flashAttn = parseBoolOpt(v) }
			if v, ok := strings.CutPrefix(args[i], "--flash-attn="); ok { flashAttn = parseBoolOpt(v) }
		}
	}
	modelName := filepath.Base(modelPath)
	if alias != "" { modelName = alias }
	writeJSON := func(w http.ResponseWriter, v any) { w.Header().Set("Content-Type", "application/json"); _ = json.NewEncoder(w).Encode(v) }
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, map[string]any{"status": "ok"}) })
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_, _ = fmt.Fprint(w, "llamacpp:requests_processing 0\nllamacpp:requests_deferred 0\nllamacpp:tokens_predicted_total 42\n")
	})
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"object": "list", "data": []map[string]any{{"id": modelName, "object": "model"}}})
	})
	mux.HandleFunc("/props", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"build_info": "__BUILD_INFO__", "total_slots": 1, "model_path": modelPath, "chat_template": "{{ messages }}", "default_generation_settings": map[string]any{"n_ctx": ctxSize, "model": modelName}})
	})
	mux.HandleFunc("/slots", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, []map[string]any{{"id": 0, "is_processing": false, "n_ctx": ctxSize, "params": map[string]any{"n_ctx": ctxSize}}})
	})
	mux.HandleFunc("/apply-template", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, map[string]any{"prompt": "formatted prompt"}) })
	mux.HandleFunc("/tokenize", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, map[string]any{"tokens": []int{1, 2, 3, 4, 5, 6, 7, 8}}) })
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		var req struct { Stream bool `json:"stream"`; Messages []struct{ Content any `json:"content"` } `json:"messages"` }
		_ = json.NewDecoder(r.Body).Decode(&req)
		prompt := ""; for _, m := range req.Messages { prompt += fmt.Sprint(m.Content) + "\n" }
		lower := strings.ToLower(prompt); answer := "__DEFAULT_REPLY__"
		if strings.Contains(lower, "svg") || strings.Contains(lower, "pelican") || strings.Contains(prompt, "鹈鹕") { answer = pelicanSVG }
		thinking := "先确认问题要点，再组织直接清晰的回复。"
		promptMS, predMS, promptTPS, predTPS := 37.5, 271.2, 320.0, 88.5
		if flashAttn { promptMS, predMS, promptTPS, predTPS = 30.8, 222.2, 390.0, 108.0 }
		timings := map[string]any{"cache_n": 0, "prompt_n": 12, "predicted_n": 24, "prompt_ms": promptMS, "predicted_ms": predMS, "prompt_per_second": promptTPS, "predicted_per_second": predTPS}
		usage := map[string]any{"prompt_tokens": 12, "completion_tokens": 24, "total_tokens": 36}
		if req.Stream {
			w.Header().Set("Content-Type", "text/event-stream"); w.Header().Set("Cache-Control", "no-cache"); fl, _ := w.(http.Flusher)
			for _, ch := range []map[string]any{
				{"id": "chatcmpl-fake", "object": "chat.completion.chunk", "model": modelName, "choices": []map[string]any{{"index": 0, "delta": map[string]any{"role": "assistant", "reasoning_content": thinking}, "finish_reason": nil}}},
				{"id": "chatcmpl-fake", "object": "chat.completion.chunk", "model": modelName, "choices": []map[string]any{{"index": 0, "delta": map[string]any{"content": answer}, "finish_reason": nil}}},
				{"id": "chatcmpl-fake", "object": "chat.completion.chunk", "model": modelName, "choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}}, "usage": usage, "timings": timings},
			} {
				raw, _ := json.Marshal(ch); _, _ = fmt.Fprintf(w, "data: %s\n\n", raw); if fl != nil { fl.Flush() }
			}
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n"); if fl != nil { fl.Flush() }; return
		}
		writeJSON(w, map[string]any{"id": "chatcmpl-fake", "object": "chat.completion", "model": modelName, "choices": []map[string]any{{"index": 0, "message": map[string]any{"role": "assistant", "reasoning_content": thinking, "content": answer}, "finish_reason": "stop"}}, "usage": usage, "timings": timings})
	})
	srv := &http.Server{Addr: net.JoinHostPort(host, port), Handler: mux}
	faLog := "off"; if flashAttn { faLog = "on" }
	fmt.Fprintf(os.Stderr, "fake llama-server listening on http://%s:%s model=%s flash_attn=%s\n", host, port, modelName, faLog)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM); defer stop()
	go func() { <-ctx.Done(); sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second); defer cancel(); _ = srv.Shutdown(sctx) }()
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed { fmt.Fprintln(os.Stderr, err); os.Exit(1) }
}
'''


def build_synthetic_gguf(name: str, *, context_length: int = 4096, file_type: int = 0) -> bytes:
    buf = bytearray(b"GGUF") + bytearray(struct.pack("<IQQ", 3, 1, 5))
    for key, val in (
        ("general.name", name),
        ("general.architecture", "llama"),
        ("general.file_type", file_type),
        ("llama.context_length", context_length),
        ("tokenizer.chat_template", "{{ messages }}"),
    ):
        kb = key.encode("utf-8")
        buf.extend(struct.pack("<Q", len(kb)) + kb)
        if isinstance(val, int):
            buf.extend(struct.pack("<II", 4, val))
        else:
            vb = val.encode("utf-8")
            buf.extend(struct.pack("<IQ", 8, len(vb)) + vb)
    return bytes(buf)


def write_synthetic_gguf(
    path: Path, *, name: str, context_length: int = 4096, file_type: int = 0, mode: int | None = None
) -> Path:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(build_synthetic_gguf(name, context_length=context_length, file_type=file_type))
    if mode is not None:
        path.chmod(mode)
    return path


def fake_llama_binary_name() -> str:
    return "llama-server.exe" if os.name == "nt" else "llama-server"


def build_fake_llama_server(
    engine_dir: Path,
    *,
    version_banner: str = "version: 12232 (f702476)",
    build_info: str = "b12232-f702476",
    default_model: str = "Demo-Small-Q4_K_M.gguf",
    default_reply: str = "本地模拟引擎回复：测试通过，输出清晰准确。",
    source_url: str | None = None,
) -> Path:
    engine_dir.mkdir(parents=True, exist_ok=True)
    binary_path = engine_dir / fake_llama_binary_name()
    src = (
        _FAKE_LLAMA_GO_TMPL.replace("__VERSION_BANNER__", version_banner)
        .replace("__BUILD_INFO__", build_info)
        .replace("__DEFAULT_MODEL__", default_model)
        .replace("__DEFAULT_REPLY__", default_reply)
    )
    with tempfile.TemporaryDirectory(prefix="fake-llama-src-") as src_tmp:
        src_dir = Path(src_tmp)
        (src_dir / "go.mod").write_text("module fakellamaserver\n\ngo 1.22\n", encoding="utf-8")
        (src_dir / "main.go").write_text(src, encoding="utf-8")
        subprocess.run(["go", "build", "-o", str(binary_path), "."], cwd=src_dir, env=go_build_env(), check=True)
    binary_path.chmod(0o755)
    (engine_dir / "libggml-metal.dylib").write_bytes(b"fake-metal-dylib\n")
    if source_url is not None:
        write_json(
            engine_dir / "engine-prepare.json",
            {"family": "llama-cpp", "engine_release": build_info, "engine": str(binary_path), "source_url": source_url},
            mode=0o600,
        )
    return binary_path.resolve()
