package e2e

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"inferyard/internal/config"
)

type capturedFakeRequest struct {
	Mode          string   `json:"mode"`
	Prompt        string   `json:"prompt"`
	ImageCount    int      `json:"image_count"`
	ImagePrefixes []string `json:"image_prefixes"`
	ImageLengths  []int    `json:"image_lengths"`
	TextParts     int      `json:"text_parts"`
	ToolCount     int      `json:"tool_count"`
	ToolNames     []string `json:"tool_names"`
	MessageRoles  []string `json:"message_roles"`
	ToolResults   []string `json:"tool_results"`
	ToolCallNames []string `json:"tool_call_names"`
}

const fakeMultimodalServerSrc = `package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

type captureRec struct {
	Mode          string   ` + "`json:\"mode\"`" + `
	Prompt        string   ` + "`json:\"prompt\"`" + `
	ImageCount    int      ` + "`json:\"image_count\"`" + `
	ImagePrefixes []string ` + "`json:\"image_prefixes\"`" + `
	ImageLengths  []int    ` + "`json:\"image_lengths\"`" + `
	TextParts     int      ` + "`json:\"text_parts\"`" + `
	ToolCount     int      ` + "`json:\"tool_count\"`" + `
	ToolNames     []string ` + "`json:\"tool_names\"`" + `
	MessageRoles  []string ` + "`json:\"message_roles\"`" + `
	ToolResults   []string ` + "`json:\"tool_results\"`" + `
	ToolCallNames []string ` + "`json:\"tool_call_names\"`" + `
}

func main() {
	args := os.Args[1:]
	for _, a := range args {
		if a == "--version" {
			fmt.Println("version: 10743 (adfffbe41)")
			return
		}
	}
	host, port, modelPath, alias, tmplFile, nCtx := "127.0.0.1", "8080", "", "", "", int64(8192)
	for i := 0; i < len(args); i++ {
		k, v, hasEq := strings.Cut(args[i], "=")
		nextVal := func() string {
			if hasEq {
				return v
			}
			if i+1 < len(args) {
				i++
				return args[i]
			}
			return ""
		}
		switch k {
		case "--host":
			host = nextVal()
		case "--port":
			port = nextVal()
		case "-m", "--model":
			modelPath = nextVal()
		case "--alias", "--served-model-name":
			alias = nextVal()
		case "-c", "--ctx-size", "--context-length":
			if n, err := strconv.ParseInt(nextVal(), 10, 64); err == nil && n > 0 {
				nCtx = n
			}
		case "--chat-template-file":
			tmplFile = nextVal()
		}
	}
	if alias == "" && modelPath != "" {
		alias = strings.TrimSuffix(filepath.Base(modelPath), filepath.Ext(modelPath))
	}
	tmpl := "{{ messages }}"
	if tmplFile != "" {
		if raw, err := os.ReadFile(tmplFile); err == nil {
			tmpl = string(raw)
		}
	}
	mode, logPath, answers := strings.TrimSpace(os.Getenv("INFERYARD_FAKE_MODE")), strings.TrimSpace(os.Getenv("INFERYARD_FAKE_LOG")), map[string]string{}
	if ansPath := strings.TrimSpace(os.Getenv("INFERYARD_FAKE_ANSWERS")); ansPath != "" {
		if raw, err := os.ReadFile(ansPath); err == nil {
			_ = json.Unmarshal(raw, &answers)
		}
	}
	var logMu sync.Mutex
	appendLog := func(rec captureRec) {
		if logPath == "" {
			return
		}
		if raw, err := json.Marshal(rec); err == nil {
			logMu.Lock()
			if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
				_, _ = f.Write(append(raw, '\n'))
				_ = f.Close()
			}
			logMu.Unlock()
		}
	}
	writeJSON := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	writeSSE := func(w http.ResponseWriter, chunks ...any) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		for _, c := range chunks {
			if raw, err := json.Marshal(c); err == nil {
				_, _ = fmt.Fprintf(w, "data: %s\n\n", raw)
				if fl != nil {
					fl.Flush()
				}
			}
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		if fl != nil {
			fl.Flush()
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, map[string]any{"status": "ok"}) })
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_, _ = io.WriteString(w, "llamacpp:requests_processing 0\nllamacpp:requests_deferred 0\n")
	})
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, map[string]any{"data": []map[string]any{{"id": alias, "object": "model"}}}) })
	mux.HandleFunc("/props", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"model_path": modelPath, "build_info": "b10743-adfffbe41", "total_slots": 1, "chat_template": tmpl, "default_generation_settings": map[string]any{"n_ctx": nCtx}})
	})
	mux.HandleFunc("/slots", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, []map[string]any{{"id": 0, "is_processing": false, "n_ctx": nCtx, "params": map[string]any{}}}) })
	mux.HandleFunc("/apply-template", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, map[string]any{"prompt": "rendered"}) })
	mux.HandleFunc("/tokenize", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, map[string]any{"tokens": []int{1, 2, 3, 4}}) })
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		var body map[string]any
		rawBody, _ := io.ReadAll(io.LimitReader(r.Body, 16<<20))
		_ = json.Unmarshal(rawBody, &body)
		stream, _ := body["stream"].(bool)
		msgs, _ := body["messages"].([]any)
		tools, _ := body["tools"].([]any)
		rec := captureRec{Mode: mode, ToolCount: len(tools)}
		for _, tRaw := range tools {
			if tm, ok := tRaw.(map[string]any); ok {
				if fn, ok := tm["function"].(map[string]any); ok {
					if nm, _ := fn["name"].(string); nm != "" {
						rec.ToolNames = append(rec.ToolNames, nm)
					}
				}
			}
		}
		var sysText, userText string
		for _, mRaw := range msgs {
			mm, ok := mRaw.(map[string]any)
			if !ok {
				continue
			}
			role, _ := mm["role"].(string)
			rec.MessageRoles = append(rec.MessageRoles, role)
			if tcs, ok := mm["tool_calls"].([]any); ok {
				for _, tcRaw := range tcs {
					if tc, ok := tcRaw.(map[string]any); ok {
						if fn, ok := tc["function"].(map[string]any); ok {
							if nm, _ := fn["name"].(string); nm != "" {
								rec.ToolCallNames = append(rec.ToolCallNames, nm)
							}
						}
					}
				}
			}
			switch c := mm["content"].(type) {
			case string:
				if role == "system" {
					sysText = c
				} else if role == "user" && userText == "" {
					userText = c
				} else if role == "tool" {
					rec.ToolResults = append(rec.ToolResults, c)
				}
			case []any:
				for _, pRaw := range c {
					pm, ok := pRaw.(map[string]any)
					if !ok {
						continue
					}
					if pm["type"] == "image_url" {
						rec.ImageCount++
						if iu, ok := pm["image_url"].(map[string]any); ok {
							if u, _ := iu["url"].(string); u != "" {
								rec.ImagePrefixes = append(rec.ImagePrefixes, u[:min(32, len(u))])
								rec.ImageLengths = append(rec.ImageLengths, len(u))
							}
						}
					} else if pm["type"] == "text" {
						rec.TextParts++
						if txt, _ := pm["text"].(string); txt != "" {
							userText = txt
						}
					}
				}
			}
		}
		rec.Prompt = userText
		appendLog(rec)
		timings := map[string]any{"cache_n": 0, "prompt_n": 24, "prompt_ms": 15.0, "predicted_n": 16, "predicted_ms": 120.0, "prompt_per_second": 1600.0, "predicted_per_second": 133.3}
		usage := map[string]any{"prompt_tokens": 24, "completion_tokens": 16}
		respondText := func(content string) {
			if stream {
				writeSSE(w,
					map[string]any{"choices": []map[string]any{{"index": 0, "delta": map[string]any{"role": "assistant", "content": content}, "finish_reason": nil}}},
					map[string]any{"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}}, "timings": timings},
					map[string]any{"choices": []any{}, "usage": usage},
				)
				return
			}
			writeJSON(w, map[string]any{"choices": []map[string]any{{"index": 0, "message": map[string]any{"role": "assistant", "content": content}, "finish_reason": "stop"}}, "usage": usage, "timings": timings})
		}
		respondTools := func(calls []map[string]any) {
			if stream {
				writeSSE(w, map[string]any{"choices": []map[string]any{{"index": 0, "delta": map[string]any{"role": "assistant", "tool_calls": calls}, "finish_reason": "tool_calls"}}, "timings": timings}, map[string]any{"choices": []any{}, "usage": usage})
				return
			}
			writeJSON(w, map[string]any{"choices": []map[string]any{{"index": 0, "message": map[string]any{"role": "assistant", "content": "", "tool_calls": calls}, "finish_reason": "tool_calls"}}, "usage": usage, "timings": timings})
		}
		if mode == "os-ops" && len(tools) > 0 {
			toolTurns := len(rec.ToolResults)
			if strings.Contains(userText, "EvoReportSvc") {
				if toolTurns == 0 {
					respondTools([]map[string]any{{"index": 0, "id": "call_w1", "type": "function", "function": map[string]any{"name": "run_command", "arguments": "{\"command\":\"Get-Content C:\\\\ProgramData\\\\EvoReport\\\\logs\\\\service.log\"}"}}})
					return
				}
				if toolTurns == 1 {
					respondTools([]map[string]any{
						{"index": 0, "id": "call_w2", "type": "function", "function": map[string]any{"name": "run_command", "arguments": "{\"command\":\"Stop-Process -Id 2140 -Force\"}"}},
						{"index": 1, "id": "call_w3", "type": "function", "function": map[string]any{"name": "write_file", "arguments": "{\"path\":\"C:\\\\ProgramData\\\\EvoReport\\\\config.json\",\"content\":\"{\\\"bind_port\\\":8080,\\\"mode\\\":\\\"production\\\",\\\"log_level\\\":\\\"info\\\"}\\n\"}"}},
						{"index": 2, "id": "call_w4", "type": "function", "function": map[string]any{"name": "run_command", "arguments": "{\"command\":\"Start-Service EvoReportSvc\"}"}},
					})
					return
				}
				respondText("已停止占用 8080 端口的进程 2140，修复 config.json 并启动 EvoReportSvc。")
				return
			}
			if toolTurns == 0 {
				cmd := "id"
				if strings.Contains(strings.ToLower(sysText), "windows") {
					cmd = "Get-Service"
				}
				argRaw, _ := json.Marshal(map[string]string{"command": cmd})
				respondTools([]map[string]any{{"index": 0, "id": "call_1", "type": "function", "function": map[string]any{"name": "run_command", "arguments": string(argRaw)}}})
				return
			}
			respondText("已完成排查并确认状态。")
			return
		}
		if mode == "vision" {
			if ans, ok := answers[strings.TrimSpace(userText)]; ok {
				respondText(ans)
				return
			}
		}
		if strings.Contains(userText, "北京") {
			respondText("北京")
			return
		}
		if strings.Contains(userText, "准备就绪") {
			respondText("准备就绪")
			return
		}
		respondText("<svg xmlns=\"http://www.w3.org/2000/svg\" viewBox=\"0 0 100 100\"><circle cx=\"50\" cy=\"50\" r=\"40\"/></svg>")
	})
	if err := http.ListenAndServe(host+":"+port, mux); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
`

func buildCustomFakeLlamaServer(t *testing.T, dst string) string {
	t.Helper()
	srcDir := t.TempDir()
	srcFile := filepath.Join(srcDir, "main.go")
	writeFile(t, srcFile, []byte(fakeMultimodalServerSrc), 0o600)
	mustOK(t, os.MkdirAll(filepath.Dir(dst), 0o755), "mkdir %s", filepath.Dir(dst))
	cmd := exec.Command("go", "build", "-o", dst, srcFile)
	cmd.Dir, cmd.Env = srcDir, withEnv(os.Environ(), "CGO_ENABLED", "0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build custom fake llama-server: %v\n%s", err, string(out))
	}
	return dst
}

func writeGGUFWithTemplate(t *testing.T, dst, displayName string, ctxLen uint32, chatTemplate string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w32 := func(v uint32) { _ = binary.Write(&buf, binary.LittleEndian, v) }
	w64 := func(v uint64) { _ = binary.Write(&buf, binary.LittleEndian, v) }
	wStr := func(s string) { w64(uint64(len(s))); buf.WriteString(s) }
	buf.WriteString("GGUF")
	w32(3)
	w64(1)
	kvs := [][2]any{
		{"general.name", displayName}, {"general.architecture", "llama"}, {"general.file_type", uint32(0)},
		{"llama.context_length", ctxLen}, {"llama.block_count", uint32(1)}, {"llama.attention.head_count", uint32(1)},
		{"llama.attention.head_count_kv", uint32(1)}, {"llama.attention.key_length", uint32(64)},
		{"tokenizer.chat_template", chatTemplate},
	}
	w64(uint64(len(kvs)))
	for _, kv := range kvs {
		wStr(kv[0].(string))
		if s, ok := kv[1].(string); ok {
			w32(8)
			wStr(s)
		} else {
			w32(4)
			w32(kv[1].(uint32))
		}
	}
	raw := buf.Bytes()
	writeFile(t, dst, raw, 0o600)
	return raw
}

func runCLICmd(t *testing.T, env *Env, extraEnv []string, args ...string) (int, []byte, map[string]any, string) {
	t.Helper()
	cmd := env.CommandContext(context.Background(), env.CLIPath, args...)
	if len(extraEnv) > 0 {
		cmd.Env = withEnv(cmd.Env, extraEnv...)
	}
	var stderrBuf syncBuffer
	cmd.Stderr = &stderrBuf
	stdout, err := cmd.Output()
	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		require(t, errors.As(err, &exitErr), "exec %v failed: %v stderr=%s", args, err, stderrBuf.String())
		exitCode = exitErr.ExitCode()
	}
	var parsed map[string]any
	if len(bytes.TrimSpace(stdout)) > 0 {
		mustOK(t, json.Unmarshal(stdout, &parsed), "CLI %v non-JSON stdout (exit=%d stderr=%s):\n%s", args, exitCode, stderrBuf.String(), string(stdout))
	}
	return exitCode, stdout, parsed, stderrBuf.String()
}

func startFakeEngineSubprocess(t *testing.T, engineBin, workDir string, args []string, extraEnv []string, endpoint string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(engineBin, args...)
	cmd.Dir = workDir
	cmd.Env = withEnv(os.Environ(), extraEnv...)
	var outBuf syncBuffer
	cmd.Stdout, cmd.Stderr = &outBuf, &outBuf
	mustOK(t, cmd.Start(), "start fake engine %s %v", engineBin, args)
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	})
	waitUntil(t, 15*time.Second, 50*time.Millisecond, "fake engine health "+endpoint, func() bool {
		resp, err := (&http.Client{Timeout: time.Second}).Get(endpoint + "/health")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
	return cmd
}

func readCapturedFakeRequests(t *testing.T, logPath string) []capturedFakeRequest {
	t.Helper()
	f, err := os.Open(logPath)
	mustOK(t, err, "open fake request log %s", logPath)
	defer f.Close()
	var out []capturedFakeRequest
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		if line := strings.TrimSpace(sc.Text()); line != "" {
			var rec capturedFakeRequest
			mustOK(t, json.Unmarshal([]byte(line), &rec), "parse captured request: %s", line)
			out = append(out, rec)
		}
	}
	mustOK(t, sc.Err(), "scan fake request log")
	return out
}

func detailsMap(t *testing.T, doc map[string]any) map[string]any {
	t.Helper()
	det, ok := doc["details"].(map[string]any)
	require(t, ok, "missing details in %+v", doc)
	return det
}

func strFromMap(m map[string]any, key string) string { v, _ := m[key].(string); return v }

func stringSliceFromAny(v any) []string {
	raw, _ := v.([]any)
	out := make([]string, 0, len(raw))
	for _, it := range raw {
		if s, ok := it.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func candidateStartupSpec(t *testing.T, candidateDir string) (args []string, workDir string) {
	t.Helper()
	cfg, err := config.LoadConfig(filepath.Join(candidateDir, "candidate.toml"))
	mustOK(t, err, "LoadConfig candidate.toml")
	eng, _ := cfg["engine"].(map[string]any)
	workDir, _ = eng["working_directory"].(string)
	args = stringSliceFromAny(eng["startup_args"])
	require(t, len(args) > 0 && workDir != "", "invalid startup spec in candidate.toml: args=%v workDir=%q", args, workDir)
	return args, workDir
}

func extractRunDirFromResult(t *testing.T, res map[string]any) string {
	t.Helper()
	if ev, ok := res["evidence_dir"].(string); ok && ev != "" {
		return ev
	}
	det, _ := res["details"].(map[string]any)
	return cmp.Or(strFromMap(det, "evidence_dir"), strFromMap(det, "run_dir"))
}
