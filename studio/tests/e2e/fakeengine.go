package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

const (
	fakeBuildInfo = "b10743-adfffbe41"
	fakeAnswer    = "假引擎固定应答"
	fakeNCtx      = 4096
	DisplayName   = "Fake E2E Model"
)

type FakeAssets struct {
	Dir, Model, Template, Params, Manifest, ModelSHA256, TemplateSHA256 string
}

type fakeParams struct {
	DisplayName  string         `json:"display_name"`
	ModelPath    string         `json:"model_path"`
	TemplatePath string         `json:"template_path"`
	NCtx         int            `json:"n_ctx"`
	Generation   map[string]any `json:"generation"`
}

func DefaultGeneration() map[string]any {
	return map[string]any{
		"seed": 42, "temperature": 0.7, "top_k": 20, "top_p": 0.8,
		"min_p": 0.0, "presence_penalty": 0.0, "repeat_penalty": 1.0, "max_tokens": 128,
	}
}

func StartupArgs(modelPath, paramsPath, port string) []string {
	return []string{
		"-m", modelPath, "--host", "127.0.0.1", "--port", port,
		"-ngl", "0", "-t", "4", "-tb", "4", "--reasoning", "off",
		"--no-webui", "--no-cache-prompt", "--no-cache-idle-slots", "--cache-ram", "0",
		"--params-file", paramsPath,
	}
}

func writeFakeAssets(t *testing.T) *FakeAssets {
	t.Helper()
	dir := evalPath(t.TempDir())
	a := &FakeAssets{
		Dir: dir, Model: filepath.Join(dir, "fake-model.gguf"),
		Template: filepath.Join(dir, "chat-template.jinja"),
		Params:   filepath.Join(dir, "fake-engine-params.json"),
		Manifest: filepath.Join(dir, "engine-sha256.json"),
	}
	if err := os.WriteFile(a.Model, fakeGGUF(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a.Template, []byte("{{ messages }}"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeJSONFile(t, a.Params, fakeParams{
		DisplayName: DisplayName, ModelPath: a.Model, TemplatePath: a.Template,
		NCtx: fakeNCtx, Generation: DefaultGeneration(),
	})
	a.ModelSHA256 = sha256File(t, a.Model)
	a.TemplateSHA256 = sha256File(t, a.Template)
	return a
}

type fakeEngineSpec struct {
	host, port, alias, modelPath, chatTemplate string
	nCtx                                       int64
	nodeMode                                   bool
	params                                     map[string]any
}

func serveFakeEngineSpec(spec fakeEngineSpec) {
	var mu sync.Mutex
	params := make(map[string]any, len(spec.params))
	for k, v := range spec.params {
		params[k] = v
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		if spec.nodeMode {
			writeJSON(w, map[string]any{"status": "ok"})
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_, _ = fmt.Fprint(w, "llamacpp:requests_processing 0\nllamacpp:requests_deferred 0\n")
	})
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"data": []map[string]any{{"id": spec.alias, "object": "model"}}})
	})
	mux.HandleFunc("/props", func(w http.ResponseWriter, _ *http.Request) {
		props := map[string]any{
			"model_path": spec.modelPath, "default_generation_settings": map[string]any{"n_ctx": spec.nCtx},
		}
		if spec.chatTemplate != "" {
			props["build_info"] = fakeBuildInfo
			props["total_slots"] = 1
			props["chat_template"] = spec.chatTemplate
		}
		writeJSON(w, props)
	})
	mux.HandleFunc("/slots", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		cp := make(map[string]any, len(params))
		for k, v := range params {
			cp[k] = v
		}
		mu.Unlock()
		slot := map[string]any{"id": 0, "is_processing": false, "params": cp}
		if spec.nodeMode {
			slot["n_ctx"] = spec.nCtx
		}
		writeJSON(w, []map[string]any{slot})
	})
	mux.HandleFunc("/apply-template", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		readJSON(r, &body)
		rendered := renderMessages(body["messages"])
		if spec.nodeMode && len(rendered) > 1000 {
			rendered = "formal-rendered"
		}
		writeJSON(w, map[string]any{"prompt": rendered})
	})
	mux.HandleFunc("/tokenize", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		readJSON(r, &body)
		content, _ := body["content"].(string)
		n := tokenCount(content)
		if spec.nodeMode {
			n = max(1, n)
			if content == "formal-rendered" {
				n = 100
			}
		}
		toks := make([]int, n)
		for i := range toks {
			toks[i] = i
		}
		writeJSON(w, map[string]any{"tokens": toks})
	})
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		readJSON(r, &body)
		rendered := renderMessages(body["messages"])
		stream, _ := body["stream"].(bool)
		if !spec.nodeMode {
			usage := map[string]any{"prompt_tokens": tokenCount(rendered), "completion_tokens": tokenCount(fakeAnswer)}
			if stream {
				w.Header().Set("Content-Type", "text/event-stream")
				fl, _ := w.(http.Flusher)
				writeSSE(w, fl, map[string]any{"choices": []map[string]any{{"index": 0, "delta": map[string]any{"role": "assistant", "content": fakeAnswer}}}})
				writeSSE(w, fl, map[string]any{"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}}, "usage": usage})
				_, _ = io.WriteString(w, "data: [DONE]\n\n")
				if fl != nil {
					fl.Flush()
				}
				return
			}
			writeJSON(w, map[string]any{"choices": []map[string]any{{"index": 0, "message": map[string]any{"role": "assistant", "content": fakeAnswer}, "finish_reason": "stop"}}, "usage": usage})
			return
		}
		mu.Lock()
		for k, v := range body {
			params[k] = v
		}
		mu.Unlock()
		maxTok, _ := body["max_tokens"].(float64)
		promptN := max(1, tokenCount(rendered))
		if len(rendered) > 1000 {
			promptN = 100
		}
		outText := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100"><circle cx="50" cy="50" r="40"/></svg>`
		compN, finishReason := tokenCount(outText), "stop"
		if int(maxTok) == 256 {
			outText, compN, finishReason = "fixture", 256, "length"
		}
		usage := map[string]any{"prompt_tokens": promptN, "completion_tokens": compN}
		timings := map[string]any{"cache_n": 0, "prompt_n": promptN, "prompt_ms": 400.0, "predicted_n": compN, "predicted_ms": 500.0}
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			writeSSE(w, fl, map[string]any{"choices": []map[string]any{{"index": 0, "delta": map[string]any{"content": outText}, "finish_reason": finishReason}}, "usage": usage, "timings": timings})
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			if fl != nil {
				fl.Flush()
			}
			return
		}
		writeJSON(w, map[string]any{"choices": []map[string]any{{"index": 0, "message": map[string]any{"role": "assistant", "content": outText}, "finish_reason": finishReason}}, "usage": usage, "timings": timings})
	})
	if err := http.ListenAndServe(spec.host+":"+spec.port, mux); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func serveFakeEngine(paramsPath string) {
	raw, err := os.ReadFile(paramsPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "params unreadable:", err)
		os.Exit(2)
	}
	var p fakeParams
	if err := json.Unmarshal(raw, &p); err != nil {
		fmt.Fprintln(os.Stderr, "params invalid:", err)
		os.Exit(2)
	}
	tmpl, err := os.ReadFile(p.TemplatePath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "template unreadable:", err)
		os.Exit(2)
	}
	o := parseFakeServerOpts(os.Args[1:], "8080", int64(p.NCtx))
	serveFakeEngineSpec(fakeEngineSpec{
		host: o.host, port: o.port, alias: p.DisplayName, modelPath: p.ModelPath,
		chatTemplate: string(tmpl), nCtx: int64(p.NCtx), params: p.Generation,
	})
}

func serveNodeFakeEngine(args []string) {
	if slices.Contains(args, "--version") {
		fmt.Println("prism-b10743-adfffbe")
		os.Exit(0)
	}
	o := parseFakeServerOpts(args, "8080", 4096)
	if o.alias == "" && o.modelPath != "" {
		o.alias = strings.TrimSuffix(filepath.Base(o.modelPath), filepath.Ext(o.modelPath))
	}
	tmpl := "{{ messages }}"
	if o.tmplFile != "" {
		if raw, err := os.ReadFile(o.tmplFile); err == nil {
			tmpl = string(raw)
		}
	}
	serveFakeEngineSpec(fakeEngineSpec{
		host: o.host, port: o.port, alias: o.alias, modelPath: o.modelPath,
		chatTemplate: tmpl, nCtx: o.nCtx, nodeMode: true, params: DefaultGeneration(),
	})
}

func serveStandaloneFakeEngine(args []string) {
	if slices.Contains(args, "--version") {
		fmt.Println("version: 10743 (adfffbe41)")
		os.Exit(0)
	}
	o := parseFakeServerOpts(args, "", 0)
	if o.alias == "" && o.modelPath != "" {
		o.alias = filepath.Base(o.modelPath)
	}
	if o.port == "" || o.modelPath == "" || o.nCtx <= 0 {
		os.Exit(2)
	}
	serveFakeEngineSpec(fakeEngineSpec{host: o.host, port: o.port, alias: o.alias, modelPath: o.modelPath, nCtx: o.nCtx})
}

func renderMessages(raw any) string {
	messages, _ := raw.([]any)
	var b strings.Builder
	for _, m := range messages {
		if mm, ok := m.(map[string]any); ok {
			content, _ := mm["content"].(string)
			b.WriteString(content + "\n")
		}
	}
	return b.String()
}

func tokenCount(s string) int { return len([]byte(s)) }

func writeJSON(w http.ResponseWriter, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data)
}

func writeSSE(w http.ResponseWriter, flusher http.Flusher, v any) {
	if data, err := json.Marshal(v); err == nil {
		_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
		if flusher != nil {
			flusher.Flush()
		}
	}
}

func readJSON(r *http.Request, v any) {
	defer r.Body.Close()
	if data, err := io.ReadAll(io.LimitReader(r.Body, 1<<20)); err == nil && len(data) > 0 {
		_ = json.Unmarshal(data, v)
	}
}

func sha256File(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(sha256Of(data))
}

func sha256Of(data []byte) []byte { sum := sha256.Sum256(data); return sum[:] }
func freePort(t *testing.T) string { t.Helper(); return fmt.Sprint(freePortInt(t)) }

func writeJSONFile(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}
