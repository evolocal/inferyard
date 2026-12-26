package agentbench

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"inferyard/internal/proxy"
)

type turnsLogProbeDriver struct {
	id  string
	run func(ctx context.Context, req DriverRunRequest) (DriverRunOutcome, error)
}

func (d turnsLogProbeDriver) ID() string              { return d.id }
func (d turnsLogProbeDriver) DisplayName() string     { return d.id }
func (d turnsLogProbeDriver) BaseOverheadBytes() int  { return 0 }
func (d turnsLogProbeDriver) DefaultProtocolMode(map[string]string) proxy.ProtocolMode {
	return proxy.ProtocolModeNativeChat
}
func (d turnsLogProbeDriver) Detect(context.Context, string) DriverInfo {
	return DriverInfo{ID: d.id, DisplayName: d.id, Available: true, Version: "1.0.0"}
}
func (d turnsLogProbeDriver) Run(ctx context.Context, req DriverRunRequest) (DriverRunOutcome, error) {
	return d.run(ctx, req)
}

func sendProxyChatTurn(t *testing.T, baseURL, token string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(baseURL, "/")+"/chat/completions", bytes.NewReader([]byte(`{"model":"demo","messages":[{"role":"user","content":"hi"}]}`)))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post proxy: %v", err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected proxy HTTP 200, got %d", resp.StatusCode)
	}
}

func TestRunBlocksSealingWhenTurnsLogPersistFails(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"c1","object":"chat.completion","model":"demo","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":4,"total_tokens":14}}`)
	}))
	defer upstream.Close()

	origExt := activeDrivers.Load()
	t.Cleanup(func() { activeDrivers.Store(origExt) })

	if err := SetExternalDrivers([]Driver{
		turnsLogProbeDriver{
			id: "turns-log-fail",
			run: func(_ context.Context, req DriverRunRequest) (DriverRunOutcome, error) {
				turnsPath := filepath.Join(req.RunDir, "turns.jsonl")
				backupPath := filepath.Join(req.RunDir, "turns.jsonl.bak")

				sendProxyChatTurn(t, req.ProxyBaseURL, req.ProxyAuthToken)

				if err := os.Rename(turnsPath, backupPath); err != nil {
					return DriverRunOutcome{ExitCode: 1}, err
				}
				if err := os.Mkdir(turnsPath, 0o755); err != nil {
					return DriverRunOutcome{ExitCode: 1}, err
				}
				sendProxyChatTurn(t, req.ProxyBaseURL, req.ProxyAuthToken)
				if err := os.Remove(turnsPath); err != nil {
					return DriverRunOutcome{ExitCode: 1}, err
				}
				if err := os.Rename(backupPath, turnsPath); err != nil {
					return DriverRunOutcome{ExitCode: 1}, err
				}
				return DriverRunOutcome{ExitCode: 0}, nil
			},
		},
		turnsLogProbeDriver{
			id: "turns-log-zero",
			run: func(_ context.Context, _ DriverRunRequest) (DriverRunOutcome, error) {
				return DriverRunOutcome{ExitCode: 0}, nil
			},
		},
	}); err != nil {
		t.Fatalf("SetExternalDrivers: %v", err)
	}

	failDir := filepath.Join(t.TempDir(), "fail-run")
	_, err := Run(context.Background(), RunOptions{
		RunDir:                    failDir,
		UpstreamBaseURL:           upstream.URL,
		ServedModel:               "demo",
		AgentID:                   "turns-log-fail",
		ScenarioID:                "",
		ContextTier:               Tier128K,
		Timeout:                   30 * time.Second,
		TargetStartOverrideTokens: 100,
	})
	if err == nil || !strings.Contains(err.Error(), "persist turns log") {
		t.Fatalf("expected persist turns log error, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(failDir, "manifest.json")); !os.IsNotExist(statErr) {
		t.Fatalf("manifest.json must not be sealed when turns.jsonl write failed (statErr=%v)", statErr)
	}
	if raw, readErr := os.ReadFile(filepath.Join(failDir, "turns.jsonl")); readErr != nil || len(bytes.TrimSpace(raw)) == 0 {
		t.Fatalf("expected original turns.jsonl preserved, err=%v len=%d", readErr, len(raw))
	}

	// Normal zero-request run still seals cleanly.
	zeroDir := filepath.Join(t.TempDir(), "zero-run")
	res, err := Run(context.Background(), RunOptions{
		RunDir:                    zeroDir,
		UpstreamBaseURL:           upstream.URL,
		ServedModel:               "demo",
		AgentID:                   "turns-log-zero",
		ScenarioID:                "",
		ContextTier:               Tier128K,
		Timeout:                   30 * time.Second,
		TargetStartOverrideTokens: 100,
	})
	if err != nil {
		t.Fatalf("expected zero-turn run to succeed, got %v", err)
	}
	if res == nil {
		t.Fatal("expected non-nil result")
	}
	if _, statErr := os.Stat(filepath.Join(zeroDir, "manifest.json")); statErr != nil {
		t.Fatalf("expected manifest.json sealed on healthy zero-turn run: %v", statErr)
	}
}
