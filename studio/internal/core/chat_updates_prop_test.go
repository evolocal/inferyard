package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"pgregory.net/rapid"

	"inferyard/internal/enginecatalog"
	"inferyard/internal/engines"
	"inferyard/studio/internal/inferyard"
)

func drawChatFloat(rt *rapid.T, label string, lo, hi float64) float64 {
	cands := []float64{math.NaN(), math.Inf(1), math.Inf(-1), rapid.Float64Range(lo-10, lo-0.01).Draw(rt, label+"_lo"), rapid.Float64Range(hi+0.01, hi+10).Draw(rt, label+"_hi"), rapid.Float64Range(lo, hi).Draw(rt, label+"_ok")}
	return cands[rapid.IntRange(0, len(cands)-1).Draw(rt, label+"_k")]
}

func TestPropB84549aChatParamsUTF8SSEAndTurnHistory(t *testing.T) {
	var mu sync.Mutex
	ct, body := "text/event-stream", ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		c, b := ct, body
		mu.Unlock()
		w.Header().Set("Content-Type", c)
		_, _ = io.WriteString(w, b)
	}))
	defer srv.Close()

	rapid.Check(t, func(rt *rapid.T) {
		temp := drawChatFloat(rt, "temp", 0, 2)
		topP := drawChatFloat(rt, "topp", 0.01, 1)
		maxTok := rapid.IntRange(-50, 80000).Draw(rt, "max_tok")
		norm := normalizeChatParams(ChatParams{Temperature: temp, TopP: topP, MaxTokens: maxTok})
		if math.IsNaN(norm.Temperature) || math.IsInf(norm.Temperature, 0) || norm.Temperature < 0 || norm.Temperature > 2 ||
			math.IsNaN(norm.TopP) || math.IsInf(norm.TopP, 0) || norm.TopP <= 0 || norm.TopP > 1 ||
			norm.MaxTokens < 64 || norm.MaxTokens > 65536 {
			rt.Fatalf("invalid normalized params: %+v from (%v,%v,%d)", norm, temp, topP, maxTok)
		}

		alphabet := []rune{'a', '错', '误', 'é', '🚀', 'x'}
		var sb strings.Builder
		for i := range rapid.IntRange(0, 310).Draw(rt, "err_runes") {
			sb.WriteRune(alphabet[rapid.IntRange(0, len(alphabet)-1).Draw(rt, fmt.Sprintf("r_%d", i))])
		}
		rawErr := "  " + sb.String() + "  "
		trunc, trimmed := truncateErrorText(rawErr), strings.TrimSpace(rawErr)
		if !utf8.ValidString(trunc) {
			rt.Fatalf("truncateErrorText invalid UTF-8: %q", trunc)
		}
		if len([]rune(trimmed)) > 240 {
			if len([]rune(trunc)) != 241 || !strings.HasSuffix(trunc, "…") {
				rt.Fatalf("bad truncated len=%d", len([]rune(trunc)))
			}
		} else if trunc != trimmed {
			rt.Fatalf("short text altered: %q vs %q", trunc, trimmed)
		}

		tok := rapid.StringMatching(`[a-z0-9]{1,10}`).Draw(rt, "tok")
		pt, ctok := rapid.IntRange(1, 500).Draw(rt, "pt"), rapid.IntRange(1, 200).Draw(rt, "ctok")
		mode := rapid.IntRange(0, 5).Draw(rt, "sse_mode")
		mu.Lock()
		switch mode {
		case 0:
			ct, body = "text/event-stream", fmt.Sprintf(": ping\n\ndata: {\"choices\":[{\"delta\":{\"content\":%q},\ndata: \"finish_reason\":\"stop\"}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":%d,\"completion_tokens\":%d}}", tok, pt, ctok)
		case 1:
			ct, body = "text/event-stream", fmt.Sprintf("data: {\"choices\":[{\"delta\":{\"content\":%q},\"finish_reason\":\"stop\"}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":%d", tok, pt)
		case 2:
			ct, body = "text/event-stream", "data: [DONE]\n\n"
		case 3:
			ct, body = "text/event-stream", fmt.Sprintf("data: {\"error\":%q}\n\ndata: [DONE]\n\n", "err-"+tok)
		case 4:
			ct, body = "application/json", `{}`
		default:
			ct, body = "application/json", fmt.Sprintf(`{"detail":%q}`, "detail-"+tok)
		}
		mu.Unlock()

		var got strings.Builder
		metrics, err := StreamChatCompletion(context.Background(), srv.Client(), ChatSendRequest{Endpoint: srv.URL, Model: "m", Prompt: "hi", Params: DefaultChatParams()}, nil, func(d ChatStreamDelta) { got.WriteString(d.Content) })
		if mode == 0 {
			if err != nil || got.String() != tok || metrics.PromptTokens != pt || metrics.CompletionTokens != ctok {
				rt.Fatalf("multiline+EOF usage failed: content=%q metrics=%+v err=%v", got.String(), metrics, err)
			}
		} else if err == nil {
			rt.Fatalf("mode=%d expected error, got nil", mode)
		}

		svc := &Service{Bus: NewEventBus()}
		svc.chat = &chatStore{service: svc}
		sess := svc.CreateChatSession("t-init", ChatParams{Temperature: 0.4, TopP: 0.8, MaxTokens: 512})
		n := rapid.IntRange(1, 4).Draw(rt, "hist_n")
		msgs := make([]ChatMessage, n)
		for i := range n {
			msgs[i] = ChatMessage{ID: fmt.Sprintf("m-%d", i), Role: pickStr(i%2 == 0, "user", "assistant"), Content: fmt.Sprintf("msg-%d", i), Status: ChatStatusDone}
		}
		svc.chat.mu.Lock()
		svc.chat.sessions[0].Messages = slices.Clone(msgs)
		svc.chat.mu.Unlock()
		wsPrompt := strings.Repeat(" ", rapid.IntRange(0, 4).Draw(rt, "ws_n"))
		if _, apiErr := svc.EditAndResendChatMessage(sess.ID, msgs[0].ID, ChatSendRequest{Endpoint: srv.URL, TargetID: "t-mut", Model: "m", Prompt: wsPrompt, Params: ChatParams{Temperature: 1.5, TopP: 0.5, MaxTokens: 1024}}); apiErr == nil || apiErr.Code != "invalid_request" {
			rt.Fatalf("expected invalid_request on empty edit: %+v", apiErr)
		}
		if after, _, _, _, ok := svc.ChatSessionSnapshot(sess.ID); !ok || len(after.Messages) != len(msgs) || after.TargetID != "t-init" || after.Params.Temperature != 0.4 {
			rt.Fatalf("rejected edit mutated session: %+v", after)
		}
		ghostID := "ghost-" + tok
		if _, apiErr := svc.SendChatMessage(ChatSendRequest{SessionID: ghostID, Endpoint: srv.URL, Model: "m", Prompt: wsPrompt}); apiErr == nil || apiErr.Code != "invalid_request" {
			rt.Fatalf("expected invalid_request on empty send: %+v", apiErr)
		}
		if _, _, _, _, exists := svc.ChatSessionSnapshot(ghostID); exists {
			rt.Fatalf("rejected SendChatMessage created ghost session %q", ghostID)
		}
	})
}

func TestPropB84549bUpdateFallback404AndPartialEngineErrors(t *testing.T) {
	var primaryCode, fallbackCode, ghStatus, pypiStatus atomic.Int32
	primaryCode.Store(http.StatusInternalServerError)
	fallbackCode.Store(http.StatusNotFound)
	var pypiVer atomic.Value
	pypiVer.Store("0.35.0")

	appSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(int(pick(r.URL.Path == "/primary", primaryCode.Load(), fallbackCode.Load())))
	}))
	defer appSrv.Close()

	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/ggml-org/llama.cpp/releases/latest":
			if st := int(ghStatus.Load()); st != http.StatusOK {
				http.Error(w, "gh fail", st)
				return
			}
			_, _ = w.Write([]byte(`{"tag_name":"b13999","html_url":"https://example.com/tag/b13999","assets":[{"name":"llama-b13999-bin-macos-arm64.tar.gz","browser_download_url":"https://example.com/llama.tar.gz","size":100}]}`))
		case "/pypi/mlx-lm/json":
			if st := int(pypiStatus.Load()); st != http.StatusOK {
				http.Error(w, "pypi fail", st)
				return
			}
			_, _ = fmt.Fprintf(w, `{"info":{"version":%q}}`, pypiVer.Load().(string))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upSrv.Close()

	t.Cleanup(func() { enginecatalog.SetLive(nil) })
	ws := initTestWorkspace(t)
	llamaExe := filepath.Join(ws, "engines", "llama-cpp-b12973", "llama-server")
	propWriteFile(t, llamaExe, []byte("#!/bin/sh\n"), 0o755)
	propWriteFile(t, filepath.Join(filepath.Dir(llamaExe), "engine-prepare.json"), []byte(`{"source_url":"https://github.com/ggml-org/llama.cpp/releases/download/b12973/llama-b12973-bin-macos-arm64.tar.gz"}`), 0o600)
	mlxRoot := filepath.Join(ws, "engines", "mlx-lm-0.32.2")
	mlxPy := filepath.Join(mlxRoot, "venv", "bin", "python")
	propWriteFile(t, mlxPy, []byte("#!/bin/sh\n"), 0o755)
	propWriteFile(t, filepath.Join(mlxRoot, "venv", "lib", "python3.12", "site-packages", "mlx_lm-0.32.2.dist-info", "METADATA"), []byte("Name: mlx-lm\nVersion: 0.32.2\n"), 0o600)
	instRaw, _ := json.Marshal(map[string]any{"schema_version": 3, "definition": "local-engine-installation.v1", "family": "mlx-lm", "version": "0.32.2", "executable": mlxPy, "working_directory": mlxRoot, "runtime_roots": []string{filepath.Join(mlxRoot, "venv")}, "environment": map[string]string{}})
	propWriteFile(t, filepath.Join(mlxRoot, "installation.json"), instRaw, 0o600)

	curNow := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex
	stageRoot := t.TempDir()
	s := newTestService(t, ws, func(o *Options) {
		o.EngineUpdate = EngineUpdateOptions{
			Platform: "darwin/arm64", GitHubAPIBase: upSrv.URL, PyPIAPIBase: upSrv.URL,
			AllowUnverifiedUpstream: true, CachePath: filepath.Join(t.TempDir(), "partial-cache.json"),
			CacheTTL: time.Minute, DisableBackgroundCheck: true, HTTPClient: upSrv.Client(),
			Now: func() time.Time { nowMu.Lock(); defer nowMu.Unlock(); return curNow },
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		pStatus := rapid.SampledFrom([]int{http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusTooManyRequests, http.StatusNotFound}).Draw(rt, "p_status")
		primaryCode.Store(int32(pStatus))
		fallbackCode.Store(http.StatusNotFound)
		um := newUpdateManager(&Service{Bus: NewEventBus()}, UpdateOptions{
			APIURL: appSrv.URL + "/primary", FallbackAPIURL: appSrv.URL + "/fallback",
			CurrentVersion: "1.0.0", StagingRoot: stageRoot, AllowInsecureHTTP: true, CheckTimeout: 2 * time.Second, HTTPClient: appSrv.Client(),
		})
		st, err := um.checkForUpdate(context.Background(), true)
		if pStatus == http.StatusNotFound {
			if err != nil || st.State != UpdateUpToDate {
				rt.Fatalf("404+404 want UpdateUpToDate, got state=%q err=%v", st.State, err)
			}
		} else if err == nil || st.State != UpdateError {
			rt.Fatalf("primary=%d fallback=404 must fail, got state=%q err=%v", pStatus, st.State, err)
		}

		failKind := rapid.IntRange(0, 2).Draw(rt, "partial_kind")
		errSt := int32(rapid.SampledFrom([]int{http.StatusBadGateway, http.StatusInternalServerError}).Draw(rt, "up_err"))
		ghStatus.Store(pick[int32](failKind == 2, errSt, http.StatusOK))
		pypiStatus.Store(pick[int32](failKind == 0, errSt, http.StatusOK))
		pypiVer.Store(pickStr(failKind == 1, "   ", "0.35.0"))
		nowMu.Lock()
		curNow = curNow.Add(10 * time.Minute)
		nowMu.Unlock()
		if engSt, apiErr := s.CheckEngineUpdates(context.Background()); apiErr == nil || apiErr.Code != "engine_update_check_failed" || engSt.State != EngineUpdateCheckError {
			rt.Fatalf("partial failure kind=%d must fail: st=%+v err=%+v", failKind, engSt, apiErr)
		}
	})
}

func TestPropB85102UniformChatReasoningEffort(t *testing.T) {
	var bodyMu sync.Mutex
	var lastBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodyMu.Lock()
		lastBody = raw
		bodyMu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	rapid.Check(t, func(rt *rapid.T) {
		fam := rapid.SampledFrom([]string{"strata", "splash"}).Draw(rt, "fam")
		if !inferyard.UsesReasoningEffort(fam) {
			rt.Fatalf("expected %q to use reasoning_effort", fam)
		}
		model := rapid.StringMatching(`[a-zA-Z0-9._-]{2,18}`).Draw(rt, "other_model")
		if rapid.Bool().Draw(rt, "is_qwen4_35b") {
			model = rapid.SampledFrom([]string{"", "unsloth/", "local-"}).Draw(rt, "pfx") +
				rapid.SampledFrom([]string{"qwen4-35b-a3b", "Qwen4-35B-A3B", "QWEN4-35B-A3B"}).Draw(rt, "core") +
				rapid.SampledFrom([]string{"", "-balanced", "-Q4_K_M.gguf"}).Draw(rt, "sfx")
		}
		thinking := rapid.Bool().Draw(rt, "thinking")
		params := DefaultChatParams()
		params.ThinkingMode = thinking
		if _, err := StreamChatCompletion(context.Background(), srv.Client(), ChatSendRequest{Endpoint: srv.URL, EngineFamily: fam, Model: model, Prompt: "hi", Params: params}, nil, nil); err != nil {
			rt.Fatalf("StreamChatCompletion: %v", err)
		}
		bodyMu.Lock()
		raw := slices.Clone(lastBody)
		bodyMu.Unlock()
		var payload map[string]any
		if err := json.Unmarshal(raw, &payload); err != nil {
			rt.Fatalf("unmarshal: %v", err)
		}
		if want := pickStr(thinking, "medium", "none"); payload["reasoning_effort"] != want {
			rt.Fatalf("model=%q family=%q thinking=%v reasoning_effort=%v want %q", model, fam, thinking, payload["reasoning_effort"], want)
		}
	})
}

func TestPropG38ActivePrimaryMemorySummary(t *testing.T) {
	capAt, startedAfter := "2026-12-27T04:00:00Z", "2026-12-27T04:05:00Z"
	rapid.Check(t, func(rt *rapid.T) {
		totalGB := float64(rapid.IntRange(32, 128).Draw(rt, "total_gb"))
		freeGB := float64(rapid.IntRange(16, int(totalGB)).Draw(rt, "free_gb"))
		estGB := float64(rapid.IntRange(10, int(freeGB*10)-10).Draw(rt, "est_tenths")) / 10.0
		origin := rapid.SampledFrom([]string{EngineOriginBenchmark, EngineOriginAgentBench}).Draw(rt, "origin")
		state := rapid.SampledFrom([]string{"starting", "running"}).Draw(rt, "state")

		svc := &Service{}
		st := EngineState{ServiceID: "svc-" + origin, State: state, Origin: origin, ModelName: "Bench.gguf", EngineName: "llama-cpp", StartedAt: startedAfter, EstimatedMemoryGB: estGB}
		svc.withLock(func() {
			svc.device.Snapshot, svc.device.CapturedAt = propMacSnapshot(totalGB, freeGB), &capAt
			svc.services = map[string]*engineEntry{primaryEngineServiceKey: {state: st}}
		})
		if managed := svc.ManagedServices(); len(managed) != 0 {
			rt.Fatalf("non-standalone origin %q leaked into ManagedServices", origin)
		}
		sum := svc.CurrentServiceMemorySummary()
		assess := AssessDualLayerMemory(svc.device.Snapshot, &capAt, []EngineState{st}, ModelAsset{}, "", 0, nil, nil, "")
		if !sum.Known || sum.UsedGB != assess.Live.ManagedUsedGB || sum.UsedGB <= 0 || sum.RemainingGB != assess.Live.LiveFreeGB {
			rt.Fatalf("summary=%+v live=%+v", sum, assess.Live)
		}
	})
}

func TestPropG38ChatFirstAnswerMetricsJSONAndClone(t *testing.T) {
	var mu sync.Mutex
	var frames []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		fs := slices.Clone(frames)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		for _, f := range fs {
			_, _ = io.WriteString(w, "data: "+f+"\n\n")
		}
	}))
	defer srv.Close()

	rapid.Check(t, func(rt *rapid.T) {
		hasThink, hasWS, hasVis := rapid.Bool().Draw(rt, "think"), rapid.Bool().Draw(rt, "ws"), rapid.Bool().Draw(rt, "vis")
		if !hasThink && !hasVis {
			hasVis = true
		}
		var fs []string
		if hasThink {
			fs = append(fs, `{"choices":[{"delta":{"reasoning_content":"step"}}]}`)
		}
		if hasWS {
			fs = append(fs, `{"choices":[{"delta":{"content":"\n  "}}]}`)
		}
		if hasVis {
			fs = append(fs, `{"choices":[{"delta":{"content":"ans"},"finish_reason":"stop"}]}`)
		}
		fs = append(fs, `[DONE]`)
		mu.Lock()
		frames = fs
		mu.Unlock()

		metrics, err := StreamChatCompletion(context.Background(), srv.Client(), ChatSendRequest{Endpoint: srv.URL, Model: "m", Prompt: "hi", Params: DefaultChatParams()}, nil, nil)
		if err != nil {
			rt.Fatalf("StreamChatCompletion: %v", err)
		}
		raw, _ := json.Marshal(metrics)
		var doc map[string]any
		_ = json.Unmarshal(raw, &doc)
		ttft, hasTTFT := doc["ttft_ms"].(float64)
		fa, hasFA := doc["first_answer_ms"].(float64)
		if !hasTTFT || ttft < 1 {
			rt.Fatalf("expected ttft_ms >= 1, got %v", doc)
		}
		if hasVis && (!hasFA || fa < ttft) {
			rt.Fatalf("visible answer must set first_answer_ms >= ttft_ms, got %v", doc)
		}
		if !hasVis && hasFA {
			rt.Fatalf("reasoning/whitespace-only must omit first_answer_ms, got %v", doc)
		}
		cloned := metrics.Clone()
		if cloned.TTFTMs == nil || cloned.TTFTMs == metrics.TTFTMs {
			rt.Fatal("Clone aliased TTFTMs")
		}
		*cloned.TTFTMs = 777777
		if *metrics.TTFTMs == 777777 {
			rt.Fatal("mutating cloned TTFTMs mutated original")
		}
	})
}

func TestPropG39SideBySideEngineUpdateCoverageAndCounts(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		fam := rapid.SampledFrom([]string{"omlx", "mlx-lm", "vllm"}).Draw(rt, "venv_fam")
		oldMin := rapid.IntRange(1, 5).Draw(rt, "old_min")
		newMin := rapid.IntRange(1, 20).Draw(rt, "new_min")
		oldVer, newVer := fmt.Sprintf("0.%d.0", oldMin), fmt.Sprintf("99.%d.0", newMin)
		hasLatest, oldManaged := rapid.Bool().Draw(rt, "has_latest"), rapid.Bool().Draw(rt, "old_managed")
		newComplete := fam != "mlx-lm" || rapid.Bool().Draw(rt, "new_has_vlm")
		mlxVLM := pickStr(fam == "mlx-lm", "9.9.9", "")

		engs := []registryEntry{{engine: EngineAsset{Name: fam + "-old", Family: fam, InstallMode: "managed_venv", Deletable: true, Managed: oldManaged, MLXVLMVersion: mlxVLM}, family: fam, path: "/engines/" + fam + "-old/installation.json"}}
		vers := map[string]string{fam + "-old": oldVer}
		if hasLatest {
			engs = append(engs, registryEntry{engine: EngineAsset{Name: fam + "-new", Family: fam, InstallMode: "managed_venv", Deletable: true, Managed: true, MLXVLMVersion: pickStr(newComplete, mlxVLM, "")}, family: fam, path: "/engines/" + fam + "-new/installation.json"})
			vers[fam+"-new"] = newVer
		}
		rKey := fam
		if fam == "omlx" || fam == "vllm" {
			rKey = fam + ":darwin/arm64:cp312"
		}
		out := evaluateEngineUpdates(engineUpdateEvalInput{
			platform: "darwin/arm64", remoteNode: true, engines: engs, versionByName: vers,
			defaultVLLMPyMinor: "12", defaultPyMinors: map[string]string{fam: "12"},
			remote: map[string]remoteEngineRelease{rKey: {Key: rKey, Family: fam, Version: newVer, WheelURLs: []string{"https://example.com/" + fam + "-" + newVer + "-cp312-cp312-macosx_14_0_arm64.whl"}}},
		})
		oldInfo := out[fam+"-old"]
		wantSuppressed := hasLatest && newComplete && oldManaged
		if !oldInfo.HasUpdate || oldInfo.LatestInstalled != wantSuppressed || (wantSuppressed && oldInfo.Action != EngineUpdateActionNone) {
			rt.Fatalf("fam=%s hasLatest=%v newComplete=%v oldManaged=%v info=%+v", fam, hasLatest, newComplete, oldManaged, oldInfo)
		}
		wantCount := pick(wantSuppressed, 0, 1)
		if hasLatest && !newComplete {
			wantCount = 2
		}
		if got := countUpdatableEngineTargets(out); got != wantCount {
			rt.Fatalf("countUpdatableEngineTargets = %d, want %d (out=%+v)", got, wantCount, out)
		}
		if c := countUpdatableEngineTargets(map[string]EngineUpdateInfo{
			"up":    {Engine: "up", Family: "llama-cpp", Distribution: "ggml-org", HasUpdate: true, InstalledVersion: "b8500", LatestVersion: "b9500"},
			"prism": {Engine: "prism", Family: "llama-cpp", Distribution: "PrismML", HasUpdate: false, InstalledVersion: "b9500", LatestVersion: "b9500"},
		}); c != 1 {
			rt.Fatalf("distinct distribution masked update: got %d", c)
		}
		if c := countUpdatableEngineTargets(map[string]EngineUpdateInfo{
			"old": {Engine: "old", Family: "mlx-lm", HasUpdate: true, InstalledVersion: "0.20.0", LatestVersion: "0.30.0"},
			"new": {Engine: "new", Family: "mlx-lm", HasUpdate: false, InstalledVersion: "0.30.0", LatestVersion: "0.30.0", MissingComponents: []string{"tiktoken"}},
		}); c != 1 {
			rt.Fatalf("missing components suppressed outdated count: got %d", c)
		}
	})
}

func TestPropG52AgentBenchHistoryIgnoresResultSidecars(t *testing.T) {
	ws := initTestWorkspace(t)
	s := newTestService(t, ws)
	tasksDir := filepath.Join(ws, "logs", "agent-bench-tasks")

	rapid.Check(t, func(rt *rapid.T) {
		_ = os.RemoveAll(tasksDir)
		nTasks, nSidecars := rapid.IntRange(1, 5).Draw(rt, "n_tasks"), rapid.IntRange(1, 5).Draw(rt, "n_sidecars")
		wantIDs := make(map[string]bool, nTasks)
		for i := range nTasks {
			id := fmt.Sprintf("task-%d-%s", i, rapid.StringMatching(`[a-z0-9]{3,6}`).Draw(rt, fmt.Sprintf("tid_%d", i)))
			wantIDs[id] = true
			raw, _ := json.Marshal(map[string]any{"version": 1, "task": map[string]any{"task_id": id, "kind": "agent_bench", "state": "done", "created_at": "2026-12-25T01:01:00Z", "agent_bench": map[string]any{"model": "m", "engine": "llama-cpp", "agent_id": "codex", "context": 131072, "stage": "done"}}})
			propWriteFile(rt, filepath.Join(tasksDir, id+".json"), raw, 0o600)
		}
		for i := range nSidecars {
			sid := fmt.Sprintf("side-%d-%s", i, rapid.StringMatching(`[a-z0-9]{3,6}`).Draw(rt, fmt.Sprintf("sid_%d", i)))
			propWriteFile(rt, filepath.Join(tasksDir, sid+".result.json"), []byte(`{"schema_version":1,"read_state":"readable"}`), 0o600)
		}
		_ = os.MkdirAll(filepath.Join(tasksDir, "nested.json"), 0o755)
		hist, apiErr := s.AgentBenchHistory()
		if apiErr != nil || len(hist) != len(wantIDs) {
			rt.Fatalf("history len=%d want %d err=%+v", len(hist), len(wantIDs), apiErr)
		}
		for _, row := range hist {
			if strings.HasSuffix(row.TaskId, ".result") || !wantIDs[row.TaskId] {
				rt.Fatalf("unexpected task id %q", row.TaskId)
			}
		}
	})
}

func TestPropG67EngineCheckCancelVsDeadline(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		mode := rapid.IntRange(0, 5).Draw(rt, "mode")
		ctx, wantCode := context.Background(), "engine_check_error"
		var fnErr error
		switch mode {
		case 0:
			var cancel context.CancelFunc
			ctx, cancel = context.WithCancel(ctx)
			cancel()
			wantCode = "cancelled"
		case 1:
			var cancel context.CancelFunc
			ctx, cancel = context.WithDeadline(ctx, time.Now().Add(-time.Second))
			defer cancel()
		case 2:
			fnErr, wantCode = context.Canceled, "cancelled"
		case 3:
			fnErr, wantCode = fmt.Errorf("wrap: %w", context.Canceled), "cancelled"
		case 4:
			fnErr = pick[error](rapid.Bool().Draw(rt, "wrap_dl"), fmt.Errorf("wrap: %w", context.DeadlineExceeded), context.DeadlineExceeded)
		default:
			fnErr = errors.New("probe failed")
		}
		if _, apiErr := runEngineCheckOpts(ctx, func(context.Context, engines.CheckOptions) (*engines.CheckExecution, error) { return nil, fnErr }, engines.CheckOptions{}); apiErr == nil || apiErr.Code != wantCode {
			rt.Fatalf("mode=%d got %+v, want %q", mode, apiErr, wantCode)
		}
	})
}
