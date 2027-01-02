package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/agentbench"
	"inferyard/internal/evidence"
	"inferyard/internal/proxy"
)

func writeCLIAgentRunFixture(t *testing.T, runDir string) {
	t.Helper()
	noErr(t, os.MkdirAll(runDir, 0o700))
	f64 := func(v float64) *float64 { return &v }
	i64 := func(v int64) *int64 { return &v }
	runDoc := M{
		"schema_version": agentbench.SchemaVersion,
		"run_id":         "cli-ab-01",
		"suite":          agentbench.SuiteID,
		"profile":        agentbench.ProfileID,
		"started_at":     "2026-04-01T00:00:00Z",
		"finished_at":    "2026-04-01T00:01:00Z",
		"wall_time_s":    60.0,
		"model":          M{"display_name": "Qwen3-32B", "served_model": "qwen3-32b"},
		"engine":         M{"adapter": "splash", "release": "0.1.0", "base_url": "http://127.0.0.1:18080/v1"},
		"agent":          M{"id": "dima", "display_name": "Dima", "version": "0.1.0", "protocol_mode": "native_responses", "protocol_modes_observed": []string{"native_responses"}},
		"scenario": M{
			"id":                         agentbench.DefaultScenarioID,
			"version":                    "2.0.0",
			"context_tier":               agentbench.Tier200K,
			"target_start_tokens":        131072,
			"target_max_tokens":          196608,
			"sweet_spot_min_peak_tokens": 155648,
		},
		"calibration": M{
			"source":                     agentbench.CalibrationSourceTokenize,
			"sample_bytes":               4096,
			"sample_tokens":              1024,
			"bytes_per_token":            4.0,
			"driver_base_overhead_bytes": 1024,
			"seed_prompt_bytes":          524288,
		},
		"execution": M{"driver_exit_code": 0, "timed_out": false, "cancelled": false},
	}
	turns := []proxy.TurnRecord{
		{
			TurnIndex: 0, PrimaryIndex: 0, Role: proxy.TurnRolePrimary,
			APIEndpoint: "/v1/responses", ProtocolMode: proxy.ProtocolModeNativeResponses,
			HTTPStatus: 200, TTFTMS: f64(9000), TotalMS: f64(14000),
			PromptTokens: i64(136000), CompletionTokens: i64(250), ClientDecodeTPS: f64(45.0),
			ToolCallsCount: 1, ToolCallsValidJSON: 1,
		},
		{
			TurnIndex: 1, PrimaryIndex: 1, Role: proxy.TurnRolePrimary,
			APIEndpoint: "/v1/responses", ProtocolMode: proxy.ProtocolModeNativeResponses,
			HTTPStatus: 200, TTFTMS: f64(200), TotalMS: f64(5000),
			PromptTokens: i64(158000), CachedTokens: i64(136000), CompletionTokens: i64(200), ClientDecodeTPS: f64(41.0),
			CommonPrefixRatio: f64(0.95), ToolCallsCount: 1, ToolCallsValidJSON: 1,
		},
	}
	verif := agentbench.VerificationResult{
		Passed: true, PassedCount: 2, TotalCount: 2, Score: 1.0,
		Assertions: []agentbench.AssertionResult{
			{ID: "a1", Passed: true, Message: "ok"},
			{ID: "a2", Passed: true, Message: "ok"},
		},
	}
	writeJ := func(name string, v any) {
		raw, err := json.Marshal(v)
		noErr(t, err)
		noErr(t, os.WriteFile(filepath.Join(runDir, name), raw, 0o600))
	}
	writeJ("run.json", runDoc)
	var buf []byte
	for _, tr := range turns {
		b, err := json.Marshal(tr)
		noErr(t, err)
		buf = append(buf, b...)
		buf = append(buf, '\n')
	}
	noErr(t, os.WriteFile(filepath.Join(runDir, "turns.jsonl"), buf, 0o600))
	writeJ("verification.json", verif)
	files := M{}
	for _, name := range []string{"run.json", "turns.jsonl", "verification.json"} {
		sha, sz, err := evidence.SHA256File(filepath.Join(runDir, name))
		noErr(t, err)
		files[name] = M{"sha256": sha, "bytes": sz}
	}
	writeJ("manifest.json", M{
		"schema_version":          agentbench.SchemaVersion,
		"evidence_layout_version": 1,
		"kind":                    agentbench.ManifestKind,
		"run_id":                  "cli-ab-01",
		"sealed":                  true,
		"sealed_at":               "2026-04-01T00:01:01Z",
		"files":                   files,
	})
}

func TestAgentBenchCLICommandsAndLegacyRemovals(t *testing.T) {
	bin := sharedInferyardBin(t)

	code, _, _ := runCLICmd(t, bin, nil, "speed-results", "--batch", "/tmp/none")
	want(t, code == exitBlocked, "expected exitBlocked for removed speed-results, got %d", code)

	code, _, _ = runCLICmd(t, bin, nil, "plan", "--preset", "context-speed", "--dry-run")
	want(t, code == exitBlocked, "expected exitBlocked for removed plan --preset, got %d", code)
	code, _, _ = runCLICmd(t, bin, nil, "config", "create", "--profile", "context-speed")
	want(t, code == exitBlocked, "expected exitBlocked for removed config create --profile, got %d", code)

	code, out, _ := runCLICmd(t, bin, nil, "--schema", "agent_interaction_result")
	want(t, code == exitOK && strings.Contains(out, "agent_interaction_result"), "schema agent_interaction_result failed: code=%d", code)
	code, _, _ = runCLICmd(t, bin, nil, "--schema", "context_speed_result")
	want(t, code == exitBlocked, "expected exitBlocked for removed context_speed_result schema, got %d", code)

	code, out, _ = runCLICmd(t, bin, nil, "agent-bench", "drivers")
	want(t, code == exitOK, "agent-bench drivers failed: code=%d out=%s", code, out)
	env := decodeJSONEnv(t, out)
	want(t, env["command"] == "agent-bench drivers" && env["status"] == "listed", "unexpected drivers envelope: %+v", env)
	det, _ := env["details"].(M)
	drivers, _ := det["drivers"].(S)
	want(t, len(drivers) >= 2, "expected at least dima & codex in drivers: %+v", drivers)

	code, out, _ = runCLICmd(t, bin, nil, "agent-bench", "run", "--agent", "unknown-agent", "--endpoint", "http://127.0.0.1:18080/v1", "--model", "m")
	want(t, code == exitBlocked && strings.Contains(out, "dima") && strings.Contains(out, "codex"), "expected exitBlocked listing available drivers for unknown agent, got code=%d out=%s", code, out)
	code, _, _ = runCLICmd(t, bin, nil, "agent-bench", "run", "--agent", "dima", "--endpoint", "http://127.0.0.1:18080/v1", "--model", "m", "--context-size", "65536")
	want(t, code == exitBlocked, "expected exitBlocked for 65536 tier, got %d", code)
	code, _, _ = runCLICmd(t, bin, nil, "agent-bench", "run", "--agent", "dima", "--endpoint", "http://127.0.0.1:18080/v1", "--model", "m", "--engine-family", "unknown-eng")
	want(t, code == exitBlocked, "expected exitBlocked for unknown engine family, got %d", code)
	code, _, _ = runCLICmd(t, bin, nil, "agent-bench", "run", "--agent", "dima", "--endpoint", "http://127.0.0.1:18080/v1", "--model", "m", "--reasoning-mode", "on")
	want(t, code == exitBlocked, "expected exitBlocked for --reasoning-mode on, got %d", code)

	runDir := filepath.Join(t.TempDir(), "sealed-run")
	writeCLIAgentRunFixture(t, runDir)
	origManifest, err := os.ReadFile(filepath.Join(runDir, "manifest.json"))
	noErr(t, err)
	code, _, _ = runCLICmd(t, bin, nil, "agent-bench", "run", "--agent", "dima", "--endpoint", "http://127.0.0.1:18080/v1", "--model", "m", "--out", runDir)
	want(t, code == exitBlocked, "expected exitBlocked for occupied --out, got %d", code)
	afterManifest, err := os.ReadFile(filepath.Join(runDir, "manifest.json"))
	noErr(t, err)
	want(t, string(afterManifest) == string(origManifest), "occupied --out manifest.json was modified")
	code, out, _ = runCLICmd(t, bin, nil, "agent-bench", "results", "--run", runDir)
	want(t, code == exitOK, "agent-bench results failed: code=%d out=%s", code, out)
	resEnv := decodeJSONEnv(t, out)
	want(t, resEnv["kind"] == agentbench.ResultKind && resEnv["read_state"] == agentbench.ReadStateReadable && resEnv["run_id"] == "cli-ab-01", "unexpected results output: %+v", resEnv)

	noErr(t, os.WriteFile(filepath.Join(runDir, "verification.json"), []byte(`{"passed":false}`), 0o600))
	code, out, _ = runCLICmd(t, bin, nil, "agent-bench", "results", "--run", runDir)
	want(t, code == exitBlocked, "expected exitBlocked for tampered run, got %d", code)
	errEnv := decodeJSONEnv(t, out)
	want(t, errEnv["kind"] == agentbench.ResultKind && errEnv["read_state"] == agentbench.ReadStateError, "expected schema-valid error result: %+v", errEnv)
}

func TestAgentBenchCLIDynamicExternalDriverDiscovery(t *testing.T) {
	bin := sharedInferyardBin(t)
	extDir := stageExampleExtensions(t)
	env := []string{"INFERYARD_EXT_DIR=" + extDir}

	code, out, _ := runCLICmd(t, bin, env, "agent-bench", "drivers")
	want(t, code == exitOK, "agent-bench drivers with ext dir failed: code=%d out=%s", code, out)
	doc := decodeJSONEnv(t, out)
	det, _ := doc["details"].(M)
	drivers, _ := det["drivers"].(S)
	var seenPi, seenDSH bool
	for _, raw := range drivers {
		m, _ := raw.(M)
		if m["id"] == "pi" {
			seenPi = true
		}
		if m["id"] == "dsh" {
			seenDSH = true
		}
	}
	want(t, seenPi && seenDSH, "expected external pi and dsh drivers in agent-bench drivers, got %+v", drivers)

	code, out, _ = runCLICmd(t, bin, env, "agent-bench", "run", "--agent", "pi", "--endpoint", "http://127.0.0.1:18080/v1", "--model", "m", "--context-size", "65536")
	want(t, code == exitBlocked && strings.Contains(out, "context-size"), "expected external agent pi to pass driver lookup and reach context-size check: code=%d out=%s", code, out)

	code, out, _ = runCLICmd(t, bin, env, "agent-bench", "run", "--agent", "pi", "--endpoint", "http://127.0.0.1:18080/v1", "--model", "m", "--context-size", "65536", "--agent-binary", "/nonexistent/pi")
	want(t, code == exitBlocked && strings.Contains(out, "context-size"), "expected --agent-binary to parse and reach context-size check: code=%d out=%s", code, out)

	missingDima := filepath.Join(t.TempDir(), "nonexistent-dima")
	code, out, _ = runCLICmd(t, bin, env, "agent-bench", "run", "--agent", "dima", "--endpoint", "http://127.0.0.1:18080/v1", "--model", "m", "--context-size", "131072", "--agent-binary", missingDima)
	missingEnv := decodeJSONEnv(t, out)
	missingDet, _ := missingEnv["details"].(M)
	missingDetail, _ := missingDet["detail"].(string)
	want(t, code > 0 && strings.Contains(missingDetail, missingDima), "expected --agent-binary to be passed to the driver and fail on the missing binary: code=%d out=%s", code, out)
}

func TestAgentBenchTestCLIHookBinaryAndV2ScenarioRegistration(t *testing.T) {
	bin := sharedInferyardBin(t)

	ws := filepath.Join(t.TempDir(), "ws-v2")
	tier, _ := agentbench.LookupTierSpec(agentbench.Tier200K)
	cal := agentbench.CalibrationResult{BytesPerToken: 3.2, SeedPromptBytes: 1024}
	_, err := agentbench.MaterializeScenario(ws, agentbench.ScenarioIDRadixKVv2, tier, cal, 65040)
	noErr(t, err)

	code, out, errOut := runCLICmd(t, bin, nil, agentbench.AgentBenchTestCLIFlag, "--dir", ws)
	want(t, code == 1 && strings.Contains(out, "Summary: 5/10 passed, 5 failed"),
		"binary __agent-bench-test baseline mismatch: code=%d out=%q err=%q", code, out, errOut)

	code, _, _ = runCLICmd(t, bin, nil, agentbench.AgentBenchTestCLIFlag, "--dir", ws, "--holdout")
	want(t, code == 2, "binary __agent-bench-test must reject --holdout with exit 2, got %d", code)

	code, out, errOut = runCLICmd(t, bin, nil, "agent-bench", "run", "--help")
	helpText := out + errOut
	want(t, code == exitOK && strings.Contains(helpText, "-scenario") && strings.Contains(helpText, agentbench.ScenarioIDRadixKVv2), "agent-bench run --help should advertise default scenario %s: code=%d out=%s err=%s", agentbench.ScenarioIDRadixKVv2, code, out, errOut)

	code, out, _ = runCLICmd(t, bin, nil, "agent-bench", "run", "--agent", "dima", "--endpoint", "http://127.0.0.1:18080/v1", "--model", "m", "--scenario", agentbench.ScenarioIDRadixKVv2, "--context-size", "65536")
	want(t, code == exitBlocked && strings.Contains(out, "context-size"), "v2 scenario should validate and reach context-size check: code=%d out=%s", code, out)

	code, out, _ = runCLICmd(t, bin, nil, "agent-bench", "run", "--agent", "dima", "--endpoint", "http://127.0.0.1:18080/v1", "--model", "m", "--scenario", "agent-repo-debug-v1", "--context-size", "204800")
	want(t, code == exitBlocked && strings.Contains(out, "invalid --scenario") && strings.Contains(out, "agent-repo-debug-v1"), "retired v1 scenario must be rejected: code=%d out=%s", code, out)
}
