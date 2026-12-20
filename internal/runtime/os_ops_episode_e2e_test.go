package runtime

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"sync/atomic"
	"testing"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/embedded"
	"inferyard/internal/store"
)

func buildRuntimeOSOpsCase(t *testing.T, id, alias string, maxTurns int) map[string]any {
	t.Helper()
	caseIDs := map[string]string{"windows": "win-01", "linux": "linux-01", "macos": "macos-01"}
	cid := caseIDs[alias]
	if cid == "" {
		cid = alias
	}
	raw, err := fs.ReadFile(embedded.BenchmarksFS(), "benchmarks/bundles/zh-os-ops.json")
	if err != nil {
		t.Fatalf("read zh-os-ops.json: %v", err)
	}
	var doc struct {
		Cases []map[string]any `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal zh-os-ops.json: %v", err)
	}
	for _, c := range doc.Cases {
		if c["case_id"] == cid {
			c["case_id"] = id
			if rules, ok := c["rules"].(map[string]any); ok {
				rules["max_turns"] = maxTurns
				if cid == "linux-01" {
					if st, ok := rules["initial_state"].(map[string]any); ok {
						if files, ok := st["files"].(map[string]any); ok {
							files["/var/log/evoworker/stale.tmp"] = map[string]any{"content": "stale\n", "mode": "0644", "owner": "root"}
						}
					}
				}
			}
			return c
		}
	}
	t.Fatalf("case %q not found in zh-os-ops.json", cid)
	return nil
}

func TestRunnerOSOpsFullVerifyRescoreAndReport(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	env := setupPrismTestEnv(t, 0)
	t.Setenv(hostLockDirEnv, env.lockDir)

	caseStop := buildRuntimeOSOpsCase(t, "linux-e2e-stop", "linux", 6)
	caseMaxTurns := buildRuntimeOSOpsCase(t, "linux-e2e-maxturns", "linux", 2)
	bundleDoc := map[string]any{
		"schema_version": int64(3),
		"bundle_id":      "test-prism-v3",
		"version":        "3.1.0",
		"language":       "zh-CN",
		"license_note":   "MIT",
		"task_protocol":  "quality",
		"answer_policy": map[string]any{
			"instruction_newlines":  "crlf_to_lf",
			"strip_line_edges":      true,
			"ignore_empty_lines":    true,
			"unicode_normalization": "none",
			"reasoning":             "separate_channel_excluded_content_unchanged",
		},
		"cases": []any{caseStop, caseMaxTurns},
	}
	bundleBytes, err := canonicaljson.MarshalCompact(bundleDoc)
	if err != nil {
		t.Fatalf("MarshalCompact(bundle): %v", err)
	}
	if err := os.WriteFile(env.bundlePath, bundleBytes, 0o644); err != nil {
		t.Fatalf("WriteFile(bundle): %v", err)
	}

	var toolReqCount atomic.Int32
	env.server.onChat = func(w http.ResponseWriter, _ *http.Request, body map[string]any) bool {
		if body["tools"] == nil {
			return false
		}
		n := toolReqCount.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		var payload string
		switch n {
		// Case 1: 3 turns ending normally with finish_reason="stop"
		case 1:
			payload = `data: {"choices":[{"index":0,"delta":{"reasoning_content":"inspecting service"},"finish_reason":null}]}` + "\n\n" +
				`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"chmod +x /opt/evoworker/bin/run.sh\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":30,"completion_tokens":15,"total_tokens":45},"timings":{"cache_n":0,"prompt_n":30,"prompt_ms":10.0,"predicted_n":15,"predicted_ms":100.0}}`
		case 2:
			payload = `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c2","type":"function","function":{"name":"write_file","arguments":"{\"path\":\"/etc/evoworker/worker.conf\",\"content\":\"WORKERS=4\\nDEBUG_DUMP=false\\nPORT=9100\\n\"}"}},{"index":1,"id":"c3","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"systemctl start evoworker.service\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":40,"completion_tokens":20,"total_tokens":60},"timings":{"cache_n":0,"prompt_n":40,"prompt_ms":12.0,"predicted_n":20,"predicted_ms":120.0}}`
		case 3:
			payload = `data: {"choices":[{"index":0,"delta":{"content":"已修复并验证通过。"},"finish_reason":"stop"}],"usage":{"prompt_tokens":50,"completion_tokens":10,"total_tokens":60},"timings":{"cache_n":0,"prompt_n":50,"prompt_ms":15.0,"predicted_n":10,"predicted_ms":80.0}}`
		// Case 2: 2 turns hitting max_turns with final finish_reason="tool_calls"
		case 4:
			payload = `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c4","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"chmod +x /opt/evoworker/bin/run.sh\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":30,"completion_tokens":12,"total_tokens":42},"timings":{"cache_n":0,"prompt_n":30,"prompt_ms":10.0,"predicted_n":12,"predicted_ms":90.0}}`
		default:
			payload = `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c5","type":"function","function":{"name":"write_file","arguments":"{\"path\":\"/etc/evoworker/worker.conf\",\"content\":\"WORKERS=4\\nDEBUG_DUMP=false\\nPORT=9100\\n\"}"}},{"index":1,"id":"c6","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"systemctl start evoworker.service\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":42,"completion_tokens":18,"total_tokens":60},"timings":{"cache_n":0,"prompt_n":42,"prompt_ms":11.0,"predicted_n":18,"predicted_ms":110.0}}`
		}
		_, _ = w.Write([]byte(payload + "\n\ndata: [DONE]\n\n"))
		return true
	}

	ws := t.TempDir()
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	res := ExecuteSingleRun(context.Background(), SingleRunOptions{
		ConfigPath:     env.configPath,
		PreflightFn:    env.mockPreflight(),
		SamplerFactory: mockMemorySampler,
		EnvironmentFn:  mockEnvSnapshot,
		WorkspaceDB:    wdb,
	})
	if res.ExitCode != 0 || res.Status != "finished" || res.Completeness != "complete" {
		t.Fatalf("ExecuteSingleRun failed: %+v", res)
	}
	if res.EvidenceDir == nil || res.RunID == nil {
		t.Fatalf("missing evidence dir or run id: %+v", res)
	}

	// VerifyManifest + ReadTrial + WriteStudioReport must all pass.
	td := verifyRunDir(t, *res.EvidenceDir, true)
	if len(td.Requests) != 2 {
		t.Fatalf("expected 2 requests, got %d", len(td.Requests))
	}
	for _, req := range td.Requests {
		if req["execution_state"] != "completed" || req["quality_state"] != "pass" {
			t.Fatalf("case %v expected completed/pass, got exec=%v quality=%v", req["case_id"], req["execution_state"], req["quality_state"])
		}
	}
}
