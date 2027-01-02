package community

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/agentbench"
	"inferyard/internal/evidence"
	"inferyard/internal/proxy"
	"inferyard/internal/store"
)

type contractAggregateExpectation struct {
	ArtifactID                string `json:"artifact_id"`
	Suite                     string `json:"suite"`
	AgentID                   string `json:"agent_id"`
	ContextTier               int    `json:"context_tier"`
	ScenarioID                string `json:"scenario_id,omitempty"`
	ExpectedMedianPeakMem     int64  `json:"expected_median_peak_mem_bytes"`
	ExpectedMedianPeakGPUMem  int64  `json:"expected_median_peak_gpu_mem_bytes"`
	ExpectedSampleCount       int    `json:"expected_sample_count"`
	RequireLaunchConfig       bool   `json:"require_launch_config"`
	RequireCategoryPassRates  bool   `json:"require_category_pass_rates"`
	RequireMedianAgentMetrics bool   `json:"require_median_agent_metrics"`
}

type contractAggregateVerifyInput struct {
	RawAggregates json.RawMessage                `json:"raw_aggregates"`
	Expectations  []contractAggregateExpectation `json:"expectations"`
}

type contractDeepLinkCase struct {
	URL      string `json:"url"`
	Expected struct {
		ArtifactID    string            `json:"artifact_id"`
		Title         string            `json:"title"`
		Engine        string            `json:"engine"`
		ContextSize   int64             `json:"context_size"`
		GPULayers     *int              `json:"gpu_layers"`
		Threads       *int              `json:"threads"`
		Formal        bool              `json:"formal"`
		ExtraArgs     []string          `json:"extra_args"`
		Env           map[string]string `json:"env"`
		RequestParams map[string]any    `json:"request_params"`
		Tuning        *LaunchTuning     `json:"tuning"`
	} `json:"expected"`
}

func TestCrossRepoContractBridge(t *testing.T) {
	mode := strings.TrimSpace(os.Getenv("INFERYARD_CONTRACT_BRIDGE"))
	if mode == "" {
		t.Skip("contract bridge mode disabled")
	}
	switch mode {
	case "emit":
		runContractBridgeEmit(t)
	case "verify-aggregates":
		runContractBridgeVerifyAggregates(t)
	case "verify-deeplinks":
		runContractBridgeVerifyDeepLinks(t)
	default:
		t.Fatalf("unsupported INFERYARD_CONTRACT_BRIDGE mode: %q", mode)
	}
}

func writeContractModelsDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	doc := `{"definition":"model-catalog.v1","models":[{"id":"contract-family","title":"Contract Qwen3","artifacts":[{"id":"contract-qwen3-8b-q4"},{"id":"contract-qwen3-vl-8b-q4"},{"id":"contract-qwen3-ops-8b-q4"},{"id":"contract-qwen3-coder-30b-q4"}]}]}`
	if err := os.WriteFile(filepath.Join(dir, "catalog.json"), []byte(doc), 0o600); err != nil {
		t.Fatalf("write catalog.json: %v", err)
	}
	return dir
}

func runContractBridgeEmit(t *testing.T) {
	t.Helper()
	outPath := strings.TrimSpace(os.Getenv("INFERYARD_CONTRACT_OUT"))
	if outPath == "" {
		t.Fatal("INFERYARD_CONTRACT_OUT is required in emit mode")
	}
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(t.TempDir(), "empty-cache"))
	modelsDir := writeContractModelsDir(t)

	ctx := context.Background()
	ws := t.TempDir()
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	envJSON := `{"gpu_model":"Apple M4 Max","cpu_model":"Apple M4 Max","memory_total_bytes":68719476736}`
	llamaCfg := `{"model":{"display_name":"Qwen3-8B-Q4_K_M","artifact_id":"contract-qwen3-8b-q4"},"engine":{"adapter":"local_openai_v1","family":"llama-cpp","backend":"metal","startup_args":["-m","/tmp/qwen3.gguf","-c","16384","--n-gpu-layers","99","--threads","8","-fa","on","--cache-type-k","q8_0"],"tuning":{"source":"llama_cpp_auto","answer_class":"exact","mode":"quick","gain_pct":18.5,"base_tps":40.0,"tuned_tps":47.4,"changed_args":["-fa","--cache-type-k"],"changed_env":["GGML_METAL_FUSION"],"changed_request_params":["temperature"]}},"conditions":{"context_size":16384},"generation":{"reasoning_mode":"off"}}`

	strataCfgPath := filepath.Join(t.TempDir(), "strata-tuned.json")
	if err := os.WriteFile(strataCfgPath, []byte(`{"exe":"component:strata-q4-lite","args":["--pack","/tmp/pack","--max-context","32768","--prefill","8192","--kv","q8_0","--kv-grow"],"env":{"STRATA_CUDA_GRAPHS":"1"},"sampling":{"strata_tune":{"draft_len":4,"fast_path":true}},"inferyard_tuning":{"source":"strata_auto","answer_class":"placement","mode":"thorough","gain_pct":21.5,"base_decode_tok_s":60.0,"chosen_decode_tok_s":72.9,"args":{"--kv-grow":true,"--prefill":8192,"--kv":"q8_0"},"env":{"STRATA_CUDA_GRAPHS":"1"},"per_request":{"draft_len":4,"fast_path":true}}}`), 0o600); err != nil {
		t.Fatalf("write strata config: %v", err)
	}
	strataCfgRaw, _ := json.Marshal(map[string]any{
		"model":      map[string]any{"display_name": "Qwen3-Ops-8B-Q4_K_M", "artifact_id": "contract-qwen3-ops-8b-q4"},
		"engine":     map[string]any{"adapter": "polystrata", "family": "strata", "backend": "cuda", "polystrata_config_path": strataCfgPath, "startup_args": []string{"/opt/strata/serve/server.py", "--engine", "strata", "--config", strataCfgPath}},
		"conditions": map[string]any{"context_size": 32768},
		"generation": map[string]any{"reasoning_mode": "off"},
	})

	sealAndProject := func(rec store.RunRecord, params store.RunSealParams, artifactID string) SubmissionPayload {
		t.Helper()
		if err := wdb.BeginRun(ctx, rec); err != nil {
			t.Fatalf("BeginRun(%s): %v", rec.RunID, err)
		}
		if _, err := wdb.SealRun(ctx, params); err != nil {
			t.Fatalf("SealRun(%s): %v", rec.RunID, err)
		}
		sub, err := ProjectStoreRun(ctx, wdb, rec.RunID, ProjectOptions{Visibility: "public", ArtifactID: artifactID, ModelsDir: modelsDir})
		if err != nil {
			t.Fatalf("ProjectStoreRun(%s): %v", rec.RunID, err)
		}
		return sub
	}

	core1 := sealAndProject(
		store.RunRecord{RunID: "contract-core-1", RunPath: "db://runs/contract-core-1", BundleID: "zh-core", BundleVersion: "3.1.0", ModelName: "Qwen3-8B-Q4_K_M", EngineFamily: "llama-cpp", Backend: "metal", ContextSize: 16384, TotalCases: 10, ConfigSnapshotJSON: llamaCfg, EnvSnapshotJSON: envJSON},
		store.RunSealParams{RunID: "contract-core-1", Status: "complete", Completeness: "complete", StopReason: "plan_finished", ScorerVersion: "phase2.v3", BundleVersion: "3.1.0", PassedCases: 9, ValidCases: 10, TotalCases: 10, DecodeTPS: f64p(47.4), OutputTPS: f64p(45.1), LatencyP50MS: f64p(21.0), LatencyP95MS: f64p(38.5), PeakMemoryBytes: i64p(1001), PeakGPUMemoryBytes: i64p(2001), CategoryScoresJSON: `{"instruction":{"passed":3,"total":3,"pass_rate":1},"math":{"passed":3,"total":4,"pass_rate":0.75},"qa":{"passed":3,"total":3,"pass_rate":1}}`, ConfigSnapshotJSON: llamaCfg, EnvSnapshotJSON: envJSON},
		"contract-qwen3-8b-q4",
	)
	core2 := sealAndProject(
		store.RunRecord{RunID: "contract-core-2", RunPath: "db://runs/contract-core-2", BundleID: "zh-core", BundleVersion: "3.1.0", ModelName: "Qwen3-8B-Q4_K_M", EngineFamily: "llama-cpp", Backend: "metal", ContextSize: 16384, TotalCases: 10, ConfigSnapshotJSON: llamaCfg, EnvSnapshotJSON: envJSON},
		store.RunSealParams{RunID: "contract-core-2", Status: "complete", Completeness: "complete", StopReason: "plan_finished", ScorerVersion: "phase2.v3", BundleVersion: "3.1.0", PassedCases: 8, ValidCases: 10, TotalCases: 10, DecodeTPS: f64p(49.4), OutputTPS: f64p(46.2), LatencyP50MS: f64p(23.0), LatencyP95MS: f64p(40.0), PeakMemoryBytes: i64p(1002), PeakGPUMemoryBytes: i64p(2002), CategoryScoresJSON: `{"instruction":{"passed":3,"total":3,"pass_rate":1},"math":{"passed":2,"total":4,"pass_rate":0.5},"qa":{"passed":3,"total":3,"pass_rate":1}}`, ConfigSnapshotJSON: llamaCfg, EnvSnapshotJSON: envJSON},
		"contract-qwen3-8b-q4",
	)
	vision := sealAndProject(
		store.RunRecord{RunID: "contract-vision-1", RunPath: "db://runs/contract-vision-1", BundleID: "zh-vision", BundleVersion: "1.0.0", ModelName: "Qwen3-VL-8B-Q4_K_M", EngineFamily: "llama-cpp", Backend: "metal", ContextSize: 16384, TotalCases: 10, ConfigSnapshotJSON: llamaCfg, EnvSnapshotJSON: envJSON},
		store.RunSealParams{RunID: "contract-vision-1", Status: "complete", Completeness: "complete", StopReason: "plan_finished", ScorerVersion: "phase2.v3", BundleVersion: "1.0.0", PassedCases: 8, ValidCases: 10, TotalCases: 10, DecodeTPS: f64p(38.2), LatencyP50MS: f64p(45.0), LatencyP95MS: f64p(80.0), PeakMemoryBytes: i64p(6_500_000_000), PeakGPUMemoryBytes: i64p(5_200_000_000), CategoryScoresJSON: `{"vision_ocr":{"passed":2,"total":2,"pass_rate":1},"vision_chart":{"passed":2,"total":2,"pass_rate":1},"vision_struct":{"passed":2,"total":2,"pass_rate":1},"vision_spatial":{"passed":1,"total":2,"pass_rate":0.5},"vision_dev_multi":{"passed":1,"total":2,"pass_rate":0.5}}`, ConfigSnapshotJSON: llamaCfg, EnvSnapshotJSON: envJSON},
		"contract-qwen3-vl-8b-q4",
	)
	osOpsEnv := `{"gpu_model":"NVIDIA GeForce RTX 4090","cpu_model":"AMD Ryzen 9 7950X","memory_total_bytes":68719476736}`
	osOps := sealAndProject(
		store.RunRecord{RunID: "contract-os-ops-1", RunPath: "db://runs/contract-os-ops-1", BundleID: "zh-os-ops", BundleVersion: "1.0.0", ModelName: "Qwen3-Ops-8B-Q4_K_M", EngineFamily: "strata", Backend: "cuda", ContextSize: 32768, TotalCases: 6, ConfigSnapshotJSON: string(strataCfgRaw), EnvSnapshotJSON: osOpsEnv},
		store.RunSealParams{RunID: "contract-os-ops-1", Status: "complete", Completeness: "complete", StopReason: "plan_finished", ScorerVersion: "phase2.v3", BundleVersion: "1.0.0", PassedCases: 5, ValidCases: 6, TotalCases: 6, DecodeTPS: f64p(72.9), LatencyP50MS: f64p(19.5), LatencyP95MS: f64p(31.0), PeakMemoryBytes: i64p(7_000_000_000), PeakGPUMemoryBytes: i64p(6_000_000_000), CategoryScoresJSON: `{"os_windows":{"passed":2,"total":2,"pass_rate":1},"os_linux":{"passed":2,"total":2,"pass_rate":1},"os_macos":{"passed":1,"total":2,"pass_rate":0.5}}`, ConfigSnapshotJSON: string(strataCfgRaw), EnvSnapshotJSON: osOpsEnv},
		"contract-qwen3-ops-8b-q4",
	)

	cdataPelican := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 240 240"><style><![CDATA[.wing { fill: #f8fafc; } g > path { stroke: #0f172a; stroke-width: 2; }]]></style><g class="wing"><path d="M20 120 Q120 40 220 120"/><circle cx="80" cy="170" r="28"/><circle cx="160" cy="170" r="28"/></g></svg>`
	unsafePelican := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100"><script>alert(1)</script><circle cx="50" cy="50" r="20"/></svg>`
	rawSVGs, _ := json.Marshal([]map[string]string{
		{"case_id": "svg-pelican-bad", "response_text": "```svg\n" + unsafePelican + "\n```"},
		{"case_id": "svg-pelican-cdata", "response_text": "```svg\n" + cdataPelican + "\n```"},
	})
	pelican := sealAndProject(
		store.RunRecord{RunID: "contract-pelican-1", RunPath: "db://runs/contract-pelican-1", BundleID: "zh-svg-pelican", BundleVersion: "1.0.0", ModelName: "Qwen3-8B-Q4_K_M", EngineFamily: "llama-cpp", Backend: "metal", ContextSize: 16384, TotalCases: 2, ConfigSnapshotJSON: llamaCfg, EnvSnapshotJSON: envJSON},
		store.RunSealParams{RunID: "contract-pelican-1", Status: "complete", Completeness: "complete", StopReason: "plan_finished", ScorerVersion: "phase2.v3", BundleVersion: "1.0.0", TotalCases: 2, DecodeTPS: f64p(46.0), PeakMemoryBytes: i64p(5_000_000_000), PeakGPUMemoryBytes: i64p(4_000_000_000), SVGOutputsJSON: string(rawSVGs), ConfigSnapshotJSON: llamaCfg, EnvSnapshotJSON: envJSON},
		"contract-qwen3-8b-q4",
	)
	if len(pelican.SVGOutputs) != 1 || pelican.SVGOutputs[0].CaseID != "svg-pelican-cdata" {
		t.Fatalf("expected precheck to keep only svg-pelican-cdata, got %+v", pelican.SVGOutputs)
	}

	errCat1, errCat2 := "invalid_json", "bridge_error"
	agentRejectedDir := filepath.Join(t.TempDir(), "agent-proto-err")
	writeContractAgentRunDir(t, agentRejectedDir, "contract-agent-err", 1610612735, 8589934591,
		[]proxy.TurnRecord{
			{TurnIndex: 0, PrimaryIndex: 0, Role: proxy.TurnRolePrimary, APIEndpoint: "/v1/responses", ProtocolMode: proxy.ProtocolModeResponsesToChatBridge, HTTPStatus: 200, TTFTMS: f64p(9000.0), TotalMS: f64p(14000.0), PromptTokens: i64p(136000), CompletionTokens: i64p(200), ClientDecodeTPS: f64p(36.0), ErrorCategory: &errCat1},
			{TurnIndex: 1, PrimaryIndex: 1, Role: proxy.TurnRolePrimary, APIEndpoint: "/v1/responses", ProtocolMode: proxy.ProtocolModeResponsesToChatBridge, HTTPStatus: 200, TTFTMS: f64p(420.0), TotalMS: f64p(5100.0), PromptTokens: i64p(160000), CachedTokens: i64p(136000), CompletionTokens: i64p(150), ClientDecodeTPS: f64p(34.0), CommonPrefixRatio: f64p(0.92), ErrorCategory: &errCat2},
		},
		agentbench.VerificationResult{Passed: false, PassedCount: 0, TotalCount: 12, Score: 0},
	)
	agentOpts := ProjectOptions{Visibility: "public", ArtifactID: "contract-qwen3-coder-30b-q4", ModelsDir: modelsDir, Backend: "metal", HardwareLabel: "Apple M4 Max · 64GB"}
	if _, err := ProjectRunDir(agentRejectedDir, agentOpts); err == nil || !strings.Contains(err.Error(), "ineligible_agent_outcome") {
		t.Fatalf("expected tool_protocol_error run to be rejected, got err=%v", err)
	}

	agentDir1 := filepath.Join(t.TempDir(), "agent-partial")
	writeContractAgentRunDir(t, agentDir1, "contract-agent-1", 1610612735, 8589934591,
		[]proxy.TurnRecord{
			{TurnIndex: 0, PrimaryIndex: 0, Role: proxy.TurnRolePrimary, APIEndpoint: "/v1/responses", ProtocolMode: proxy.ProtocolModeResponsesToChatBridge, HTTPStatus: 200, TTFTMS: f64p(9000.0), TotalMS: f64p(14000.0), PromptTokens: i64p(136000), CompletionTokens: i64p(200), ClientDecodeTPS: f64p(36.0), ToolCallsCount: 1, ToolCallsValidJSON: 1},
			{TurnIndex: 1, PrimaryIndex: 1, Role: proxy.TurnRolePrimary, APIEndpoint: "/v1/responses", ProtocolMode: proxy.ProtocolModeResponsesToChatBridge, HTTPStatus: 200, TTFTMS: f64p(420.0), TotalMS: f64p(5100.0), PromptTokens: i64p(160000), CachedTokens: i64p(136000), CompletionTokens: i64p(150), ClientDecodeTPS: f64p(34.0), CommonPrefixRatio: f64p(0.92), ToolCallsCount: 1, ToolCallsValidJSON: 1},
		},
		agentbench.VerificationResult{Passed: false, PassedCount: 10, TotalCount: 12, Score: 10.0 / 12.0},
	)
	agentPartial, err := ProjectRunDir(agentDir1, agentOpts)
	if err != nil {
		t.Fatalf("ProjectRunDir(agent-partial): %v", err)
	}
	if agentPartial.AgentMetrics == nil || agentPartial.AgentMetrics.CompletionStatus != agentbench.CompletionStatusTaskFailed ||
		agentPartial.Passed == nil || *agentPartial.Passed != 10 || agentPartial.Total == nil || *agentPartial.Total != 12 {
		t.Fatalf("unexpected agentPartial projection: passed=%v total=%v metrics=%+v", agentPartial.Passed, agentPartial.Total, agentPartial.AgentMetrics)
	}

	agentDir2 := filepath.Join(t.TempDir(), "agent-ok")
	writeContractAgentRunDir(t, agentDir2, "contract-agent-2", 1610612736, 8589934592,
		[]proxy.TurnRecord{
			{TurnIndex: 0, PrimaryIndex: 0, Role: proxy.TurnRolePrimary, APIEndpoint: "/v1/responses", ProtocolMode: proxy.ProtocolModeNativeResponses, HTTPStatus: 200, TTFTMS: f64p(8000.0), TotalMS: f64p(13000.0), PromptTokens: i64p(136000), CompletionTokens: i64p(260), ClientDecodeTPS: f64p(42.0), ToolCallsCount: 1, ToolCallsValidJSON: 1},
			{TurnIndex: 1, PrimaryIndex: 1, Role: proxy.TurnRolePrimary, APIEndpoint: "/v1/responses", ProtocolMode: proxy.ProtocolModeNativeResponses, HTTPStatus: 200, TTFTMS: f64p(240.0), TotalMS: f64p(4800.0), PromptTokens: i64p(160000), CachedTokens: i64p(136000), CompletionTokens: i64p(220), ClientDecodeTPS: f64p(40.0), CommonPrefixRatio: f64p(0.96), ToolCallsCount: 1, ToolCallsValidJSON: 1},
		},
		agentbench.VerificationResult{Passed: true, PassedCount: 12, TotalCount: 12, Score: 1},
	)
	agentCompleted, err := ProjectRunDir(agentDir2, agentOpts)
	if err != nil {
		t.Fatalf("ProjectRunDir(agent-ok): %v", err)
	}

	payloads := []SubmissionPayload{core1, core2, vision, osOps, pelican, agentPartial, agentCompleted}
	outBytes, err := json.MarshalIndent(payloads, "", "  ")
	if err != nil {
		t.Fatalf("marshal emitted payloads: %v", err)
	}
	if err := os.WriteFile(outPath, outBytes, 0o600); err != nil {
		t.Fatalf("write %s: %v", outPath, err)
	}
}

func writeContractAgentRunDir(t *testing.T, runDir, runID string, rssBytes, vramBytes int64, turns []proxy.TurnRecord, verif agentbench.VerificationResult) {
	t.Helper()
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", runDir, err)
	}
	writeJSON := func(name string, v any) {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal %s: %v", name, err)
		}
		if err := os.WriteFile(filepath.Join(runDir, name), raw, 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	writeJSON("run.json", map[string]any{
		"schema_version": agentbench.SchemaVersion, "run_id": runID, "suite": agentbench.SuiteID, "profile": agentbench.ProfileID,
		"started_at": "2026-12-30T00:00:00Z", "finished_at": "2026-12-30T00:02:00Z", "wall_time_s": 120.0,
		"model":       map[string]any{"display_name": "Qwen3-Coder-30B-Q4_K_M", "served_model": "qwen3-coder-30b"},
		"engine":      map[string]any{"adapter": "llama-cpp", "release": "b5000", "base_url": "http://127.0.0.1:18080/v1"},
		"agent":       map[string]any{"id": "dima", "display_name": "Dima", "version": "0.4.2", "protocol_mode": "native_responses"},
		"scenario":    map[string]any{"id": agentbench.ScenarioIDRadixKVv2, "version": "2.0.0", "context_tier": agentbench.Tier200K, "target_start_tokens": 131072, "target_max_tokens": 196608, "sweet_spot_min_peak_tokens": 155648},
		"calibration": map[string]any{"source": agentbench.CalibrationSourceTokenize, "sample_bytes": 4096, "sample_tokens": 1024, "bytes_per_token": 4.0, "driver_base_overhead_bytes": 1024, "seed_prompt_bytes": 524288},
		"execution":   map[string]any{"driver_exit_code": 0, "timed_out": false, "cancelled": false},
	})
	var tb bytes.Buffer
	for _, tr := range turns {
		line, _ := json.Marshal(tr)
		tb.Write(line)
		tb.WriteByte('\n')
	}
	_ = os.WriteFile(filepath.Join(runDir, "turns.jsonl"), tb.Bytes(), 0o600)
	writeJSON("verification.json", verif)
	_ = os.WriteFile(filepath.Join(runDir, "telemetry.jsonl"), []byte(fmt.Sprintf("{\"metric_name\":\"service_rss\",\"value\":%d}\n{\"metric_name\":\"service_gpu_memory\",\"value\":%d}\n", rssBytes, vramBytes)), 0o600)

	files := map[string]map[string]any{}
	for _, name := range []string{"run.json", "turns.jsonl", "verification.json", "telemetry.jsonl"} {
		sha, sz, err := evidence.SHA256File(filepath.Join(runDir, name))
		if err != nil {
			t.Fatalf("hash %s: %v", name, err)
		}
		files[name] = map[string]any{"sha256": sha, "bytes": sz}
	}
	writeJSON("manifest.json", map[string]any{"schema_version": agentbench.SchemaVersion, "evidence_layout_version": 1, "kind": agentbench.ManifestKind, "run_id": runID, "sealed": true, "sealed_at": "2026-12-30T00:02:01Z", "files": files})
}

func runContractBridgeVerifyAggregates(t *testing.T) {
	t.Helper()
	raw, err := os.ReadFile(strings.TrimSpace(os.Getenv("INFERYARD_CONTRACT_IN")))
	if err != nil {
		t.Fatalf("read verify-aggregates input: %v", err)
	}
	var input contractAggregateVerifyInput
	if err := json.Unmarshal(raw, &input); err != nil {
		t.Fatalf("parse verify-aggregates input: %v", err)
	}
	if !bytes.Contains(input.RawAggregates, []byte(".5")) {
		t.Fatalf("expected raw Postgres aggregates JSON to contain .5 fractional medians: %s", string(input.RawAggregates))
	}

	var entries []AggregateEntry
	if err := json.Unmarshal(input.RawAggregates, &entries); err != nil {
		t.Fatalf("unmarshal Postgres AggregateEntry[]: %v", err)
	}
	for _, exp := range input.Expectations {
		idx := slices.IndexFunc(entries, func(e AggregateEntry) bool {
			return e.ArtifactID == exp.ArtifactID && e.Suite == exp.Suite && e.AgentID == exp.AgentID && e.ContextTier == exp.ContextTier && (exp.ScenarioID == "" || e.ScenarioID == exp.ScenarioID)
		})
		if idx < 0 {
			t.Fatalf("missing expected aggregate %+v in %+v", exp, entries)
		}
		got := entries[idx]
		if got.SampleCount != exp.ExpectedSampleCount ||
			got.MedianPeakMemBytes == nil || *got.MedianPeakMemBytes != exp.ExpectedMedianPeakMem ||
			got.MedianPeakGPUMemBytes == nil || *got.MedianPeakGPUMemBytes != exp.ExpectedMedianPeakGPUMem {
			t.Fatalf("%s/%s mismatch: sample=%d mem=%v gpu=%v want (%d,%d,%d)", exp.Suite, exp.ArtifactID, got.SampleCount, got.MedianPeakMemBytes, got.MedianPeakGPUMemBytes, exp.ExpectedSampleCount, exp.ExpectedMedianPeakMem, exp.ExpectedMedianPeakGPUMem)
		}
		if exp.RequireLaunchConfig && got.RecommendedLaunchConfig == nil {
			t.Fatalf("%s/%s missing recommended_launch_config", exp.Suite, exp.ArtifactID)
		}
		if exp.RequireCategoryPassRates && len(got.MedianCategoryPassRates) == 0 {
			t.Fatalf("%s/%s missing median_category_pass_rates", exp.Suite, exp.ArtifactID)
		}
		if exp.RequireMedianAgentMetrics && (got.MedianAgentMetrics == nil || got.MedianAgentMetrics.AgentID != exp.AgentID || int(got.MedianAgentMetrics.ContextTier) != exp.ContextTier || (exp.ScenarioID != "" && got.MedianAgentMetrics.ScenarioID != exp.ScenarioID)) {
			t.Fatalf("%s/%s invalid median_agent_metrics: %+v", exp.Suite, exp.ArtifactID, got.MedianAgentMetrics)
		}
	}

	reencoded, err := json.Marshal(entries)
	if err != nil {
		t.Fatalf("marshal verified aggregates: %v", err)
	}
	var roundtripped []AggregateEntry
	if err := json.Unmarshal(reencoded, &roundtripped); err != nil {
		t.Fatalf("unmarshal reencoded aggregates: %v", err)
	}
	if len(roundtripped) != len(entries) {
		t.Fatalf("roundtripped count=%d want %d", len(roundtripped), len(entries))
	}
	for i := range entries {
		if roundtripped[i].ScenarioID != entries[i].ScenarioID {
			t.Fatalf("roundtripped[%d].ScenarioID=%q want %q", i, roundtripped[i].ScenarioID, entries[i].ScenarioID)
		}
	}
}

func runContractBridgeVerifyDeepLinks(t *testing.T) {
	t.Helper()
	raw, err := os.ReadFile(strings.TrimSpace(os.Getenv("INFERYARD_CONTRACT_IN")))
	if err != nil {
		t.Fatalf("read verify-deeplinks input: %v", err)
	}
	var cases []contractDeepLinkCase
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("parse verify-deeplinks input: len=%d err=%v", len(cases), err)
	}
	for i, tc := range cases {
		got, err := ParseLaunchDeepLink(tc.URL)
		if err != nil {
			t.Fatalf("case[%d] ParseLaunchDeepLink(%q): %v", i, tc.URL, err)
		}
		exp := tc.Expected
		if got.ArtifactID != exp.ArtifactID || got.Title != exp.Title || got.Engine != exp.Engine ||
			got.ContextSize != exp.ContextSize || got.Formal != exp.Formal ||
			!intPtrEqual(got.GPULayers, exp.GPULayers) || !intPtrEqual(got.Threads, exp.Threads) ||
			!slices.Equal(got.ExtraArgs, exp.ExtraArgs) || !stringMapEqual(got.Env, exp.Env) ||
			!scalarMapEqual(got.RequestParams, exp.RequestParams) {
			t.Fatalf("case[%d] mismatch:\n got=%+v\nwant=%+v", i, got, exp)
		}
		if (got.Tuning == nil) != (exp.Tuning == nil) ||
			(got.Tuning != nil && (got.Tuning.Source != exp.Tuning.Source || got.Tuning.AnswerClass != exp.Tuning.AnswerClass || got.Tuning.Mode != exp.Tuning.Mode)) {
			t.Fatalf("case[%d] tuning=%+v want %+v", i, got.Tuning, exp.Tuning)
		}
	}
}

func intPtrEqual(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func stringMapEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

func scalarMapEqual(a, b map[string]any) bool {
	if len(a) != len(b) {
		return false
	}
	for k, av := range a {
		bv, ok := b[k]
		if !ok || !deepLinkScalarEqual(av, bv) {
			return false
		}
	}
	return true
}

func deepLinkScalarEqual(a, b any) bool {
	af, aNum := toFiniteFloat64(a)
	bf, bNum := toFiniteFloat64(b)
	if aNum && bNum {
		return math.Abs(af-bf) <= 1e-9
	}
	return a == b
}

func toFiniteFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case float64:
		return n, !math.IsNaN(n) && !math.IsInf(n, 0)
	default:
		return 0, false
	}
}
