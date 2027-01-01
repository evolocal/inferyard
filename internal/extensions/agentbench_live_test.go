package extensions

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"inferyard/internal/agentbench"
)

func TestLivePiDSHExternalDriversEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("live external driver test skipped in -short mode")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not on PATH")
	}
	if !python312OrNewer() {
		t.Skip("example extension scripts require Python 3.12+")
	}
	if _, err := exec.LookPath("pi"); err != nil {
		t.Skip("pi binary not on PATH")
	}
	if _, err := exec.LookPath("dsh"); err != nil {
		t.Skip("dsh binary not on PATH")
	}

	t.Cleanup(func() { ApplyToCore(nil) })
	extDir, err := filepath.Abs("examples")
	if err != nil {
		t.Fatalf("resolve examples dir: %v", err)
	}
	if _, err := Reload(extDir); err != nil {
		t.Fatalf("reload examples extensions: %v", err)
	}

	upstream := newLiveProbeUpstream(t)
	defer upstream.Close()

	for _, agentID := range []string{"pi", "dsh"} {
		t.Run(agentID, func(t *testing.T) {
			drv, lookupErr := agentbench.LookupDriver(agentID)
			if lookupErr != nil {
				t.Fatalf("LookupDriver(%s): %v", agentID, lookupErr)
			}
			if info := drv.Detect(context.Background(), ""); !info.Available {
				t.Skipf("%s not usable in this environment: %s", agentID, info.DetectError)
			}
			runDir := filepath.Join(t.TempDir(), agentID+"-live-run")
			ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
			defer cancel()
			res, runErr := agentbench.Run(ctx, agentbench.RunOptions{
				RunDir:                    runDir,
				UpstreamBaseURL:           upstream.URL + "/v1",
				ServedModel:               "mock-local",
				ModelDisplayName:          "mock-local",
				AgentID:                   agentID,
				ScenarioID:                agentbench.DefaultScenarioID,
				ContextTier:               agentbench.Tier128K,
				Timeout:                   90 * time.Second,
				TargetStartOverrideTokens: 512,
			})
			if runErr != nil {
				t.Fatalf("agentbench.Run(%s) failed: %v", agentID, runErr)
			}
			if res.ReadState != agentbench.ReadStateReadable || !res.Sealed {
				t.Fatalf("unexpected run state: read_state=%s sealed=%v error=%+v", res.ReadState, res.Sealed, res.Error)
			}
			if res.Agent == nil || res.Agent.ID != agentID {
				t.Fatalf("unexpected agent in result: %+v", res.Agent)
			}
			if res.Execution == nil || res.Execution.DriverExitCode != 0 {
				t.Fatalf("driver did not exit 0: %+v", res.Execution)
			}
			if res.Metrics == nil || res.Metrics.PrimaryTurns < 1 {
				t.Fatalf("expected at least one primary turn: %+v", res.Metrics)
			}
			for _, name := range []string{"agent-events.jsonl", "agent-stderr.log", "turns.jsonl", "manifest.json"} {
				if _, err := os.Stat(filepath.Join(runDir, name)); err != nil {
					t.Fatalf("missing artifact %s: %v", name, err)
				}
			}
		})
	}
}

func python312OrNewer() bool {
	out, err := exec.Command("python3", "-c", "import sys; print(1 if sys.version_info >= (3, 12) else 0)").Output()
	return err == nil && strings.TrimSpace(string(out)) == "1"
}

type liveProbeUpstream struct {
	*httptest.Server
	callNum int
}

func newLiveProbeUpstream(t *testing.T) *liveProbeUpstream {
	t.Helper()
	u := &liveProbeUpstream{}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"object": "list",
			"data":   []map[string]any{{"id": "mock-local", "object": "model", "owned_by": "test"}},
		})
	})
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		u.callNum++
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		streaming, _ := body["stream"].(bool)
		promptTok := 128
		if pn, ok := body["max_tokens"].(float64); ok {
			promptTok = int(pn)
		}
		writeLiveProbeChat(w, streaming, u.callNum, promptTok)
	})
	u.Server = httptest.NewServer(mux)
	t.Cleanup(u.Close)
	return u
}

func writeLiveProbeChat(w http.ResponseWriter, streaming bool, callNum, promptTok int) {
	id := fmt.Sprintf("chatcmpl-live-%d", callNum)
	created := time.Now().Unix()
	usage := map[string]any{
		"prompt_tokens":     promptTok,
		"completion_tokens": 24,
		"total_tokens":      promptTok + 24,
	}
	content := "Acknowledged. I reviewed the task and environment; no further action required from this probe response."
	if !streaming {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": id, "object": "chat.completion", "created": created, "model": "mock-local",
			"choices": []map[string]any{{"index": 0, "message": map[string]any{"role": "assistant", "content": content}, "finish_reason": "stop"}},
			"usage":   usage,
		})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	flusher, _ := w.(http.Flusher)
	emit := func(payload map[string]any) {
		b, _ := json.Marshal(payload)
		_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
		if flusher != nil {
			flusher.Flush()
		}
	}
	emit(map[string]any{
		"id": id, "object": "chat.completion.chunk", "created": created, "model": "mock-local",
		"choices": []map[string]any{{"index": 0, "delta": map[string]any{"role": "assistant", "content": content}, "finish_reason": nil}},
	})
	emit(map[string]any{
		"id": id, "object": "chat.completion.chunk", "created": created, "model": "mock-local",
		"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
		"usage":   usage,
	})
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}
