package community

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/agentbench"
	"inferyard/internal/evidence"
	"inferyard/internal/store"
)

func writeWorkspaceWithAgentRun(t *testing.T) (wsDir, runDir string, wdb *store.WorkspaceDB) {
	t.Helper()
	wsDir = filepath.Join(t.TempDir(), "ws")
	runDir = filepath.Join(wsDir, "runs", "agent-comm-01")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsDir, "preparation.json"), []byte(`{"kind":"community_init.v1"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	writeAgentRunDirFixture(t, runDir)

	var err error
	wdb, err = store.OpenWorkspaceDB(wsDir, store.OpenOptions{RootDir: wsDir})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	t.Cleanup(func() { _ = wdb.Close() })

	manifestSHA, err := ManifestSHA256(runDir)
	if err != nil {
		t.Fatalf("ManifestSHA256: %v", err)
	}
	canonRunDir := canonicalDirPath(runDir)
	envJSON := `{"cpu_model":"Apple M4 Max","memory_total_bytes":68719476736,"gpu":{"status":"observed","devices":[{"name":"Apple M4 Max"}]}}`
	cfgJSON := `{"generation":{"reasoning_mode":"on"},"engine":{"family":"llama-cpp","backend":"metal","command":["/opt/bin/llama-server","-m","/Users/alice/qwen.gguf","--ctx-size","204800","--flash-attn","on"],"startup_args":["--flash-attn","on","-ngl","99"]}}`
	if err := wdb.BeginRun(context.Background(), store.RunRecord{
		RunID:              "agent-comm-01",
		RunPath:            canonRunDir,
		BundleID:           agentbench.SuiteID,
		BundleVersion:      "2.0.0",
		ModelName:          "Qwen3-32B-Q4_K_M",
		ServedModel:        "qwen3-32b",
		EngineName:         "llama-cpp",
		EngineFamily:       "llama-cpp",
		Backend:            "metal",
		ContextSize:        agentbench.Tier200K,
		ReasoningMode:      "on",
		Kind:               "agent_interaction",
		Relation:           "initial",
		ExecutionMode:      "agent",
		IsAgentBench:       true,
		AgentID:            "dima",
		EnvSnapshotJSON:    envJSON,
		ConfigSnapshotJSON: cfgJSON,
	}); err != nil {
		t.Fatalf("BeginRun: %v", err)
	}
	if _, err := wdb.SealRun(context.Background(), store.RunSealParams{
		RunID:              "agent-comm-01",
		Status:             "completed",
		Completeness:       "complete",
		StopReason:         agentbench.CompletionStatusCompleted,
		ScorerVersion:      "phase2.v3",
		BundleVersion:      "2.0.0",
		PassedCases:        3,
		ValidCases:         4,
		TotalCases:         4,
		AgentID:            "dima",
		RunDigest:          manifestSHA,
		EnvSnapshotJSON:    envJSON,
		ConfigSnapshotJSON: cfgJSON,
	}); err != nil {
		t.Fatalf("SealRun: %v", err)
	}
	return wsDir, runDir, wdb
}

func TestProjectAgentInteractionRunEnrichesFromSealedStore(t *testing.T) {
	_, runDir, _ := writeWorkspaceWithAgentRun(t)

	sub, err := ProjectRunDir(runDir, ProjectOptions{Visibility: "public"})
	if err != nil {
		t.Fatalf("ProjectRunDir: %v", err)
	}
	if sub.HardwareLabel == "Unknown Hardware" || !strings.Contains(sub.HardwareLabel, "Apple M4 Max") || !strings.Contains(sub.HardwareLabel, "64GB") {
		t.Fatalf("expected hardware backfilled from sealed store, got label=%q class=%q", sub.HardwareLabel, sub.HardwareClass)
	}
	if sub.HardwareClass == "unknown-hardware" {
		t.Fatalf("expected non-unknown hardware_class, got %q", sub.HardwareClass)
	}
	if sub.Backend != "metal" {
		t.Fatalf("expected backend=metal from sealed store, got %q", sub.Backend)
	}
	if sub.ReasoningMode != "on" {
		t.Fatalf("expected reasoning_mode=on from sealed store, got %q", sub.ReasoningMode)
	}
	if sub.LaunchConfig == nil || len(sub.LaunchConfig.Command) == 0 || sub.LaunchConfig.GPULayers == nil || *sub.LaunchConfig.GPULayers != 99 {
		t.Fatalf("expected sanitized LaunchConfig from sealed store, got %+v", sub.LaunchConfig)
	}
	for _, tok := range sub.LaunchConfig.Command {
		if strings.Contains(tok, "/Users/alice") {
			t.Fatalf("LaunchConfig leaked local path: %v", sub.LaunchConfig.Command)
		}
	}

	explicit, err := ProjectRunDir(runDir, ProjectOptions{
		Visibility:    "public",
		HardwareLabel: "NVIDIA RTX 4090 · 24GB",
		Backend:       "cuda",
		ReasoningMode: "off",
		Engine:        "vllm",
	})
	if err != nil {
		t.Fatalf("ProjectRunDir explicit opts: %v", err)
	}
	if explicit.HardwareLabel != "NVIDIA RTX 4090 · 24GB" || explicit.Backend != "cuda" || explicit.ReasoningMode != "off" || explicit.Engine != "vllm" {
		t.Fatalf("explicit ProjectOptions must take precedence, got hw=%q backend=%q reasoning=%q engine=%q",
			explicit.HardwareLabel, explicit.Backend, explicit.ReasoningMode, explicit.Engine)
	}
}

func TestProjectAgentInteractionRunEnrichesFromRunDirEvidenceFiles(t *testing.T) {
	runDir := filepath.Join(t.TempDir(), "standalone-agent-run")
	writeAgentRunDirFixture(t, runDir)

	hwSnap := map[string]any{
		"cpu_model":          "AMD Ryzen 9 9950X",
		"memory_total_bytes": int64(128) << 30,
		"gpu": map[string]any{
			"status":  "observed",
			"devices": []map[string]any{{"name": "NVIDIA GeForce RTX 5090"}},
		},
	}
	hwRaw, _ := json.Marshal(hwSnap)
	if err := os.WriteFile(filepath.Join(runDir, "hardware_snapshot.json"), hwRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	candTOML := `
[engine]
family = "llama-cpp"
backend = "cuda"
command = ["/usr/local/bin/llama-server", "-m", "/data/models/qwen.gguf", "--ctx-size", "204800", "--threads", "16", "--flash-attn", "on"]
startup_args = ["--threads", "16", "--flash-attn", "on"]

[generation]
reasoning_mode = "on"
`
	if err := os.WriteFile(filepath.Join(runDir, "candidate.toml"), []byte(candTOML), 0o600); err != nil {
		t.Fatal(err)
	}

	serveRec := map[string]any{
		"env":            map[string]string{"LLAMA_FLASH_ATTN": "1"},
		"request_params": map[string]any{"temperature": 0.6},
	}
	serveRaw, _ := json.Marshal(serveRec)
	if err := os.WriteFile(filepath.Join(runDir, "serve_record.json"), serveRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	mRaw, err := os.ReadFile(filepath.Join(runDir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var mDoc map[string]any
	if err := json.Unmarshal(mRaw, &mDoc); err != nil {
		t.Fatal(err)
	}
	mDoc["memory_override"] = true
	patchedM, _ := json.Marshal(mDoc)
	if err := os.WriteFile(filepath.Join(runDir, "manifest.json"), patchedM, 0o600); err != nil {
		t.Fatal(err)
	}

	sub, err := ProjectAgentInteractionRun(runDir, ProjectOptions{Visibility: "public"})
	if err != nil {
		t.Fatalf("ProjectAgentInteractionRun: %v", err)
	}
	if !strings.Contains(sub.HardwareLabel, "RTX 5090") || !strings.Contains(sub.HardwareLabel, "128GB") {
		t.Fatalf("expected hardware from hardware_snapshot.json, got %q", sub.HardwareLabel)
	}
	if sub.Backend != "cuda" {
		t.Fatalf("expected backend=cuda from candidate.toml, got %q", sub.Backend)
	}
	if sub.ReasoningMode != "on" {
		t.Fatalf("expected reasoning_mode=on from candidate.toml, got %q", sub.ReasoningMode)
	}
	if sub.LaunchConfig == nil || !sub.LaunchConfig.MemoryOverride || sub.LaunchConfig.Threads == nil || *sub.LaunchConfig.Threads != 16 {
		t.Fatalf("expected sanitized LaunchConfig with threads & memory_override, got %+v", sub.LaunchConfig)
	}
	if sub.LaunchConfig.Env["LLAMA_FLASH_ATTN"] != "1" {
		t.Fatalf("expected LaunchConfig.Env preserved, got %+v", sub.LaunchConfig.Env)
	}
	if sub.LaunchConfig.RequestParams["temperature"] != 0.6 {
		t.Fatalf("expected LaunchConfig.RequestParams preserved, got %+v", sub.LaunchConfig.RequestParams)
	}
	for _, tok := range sub.LaunchConfig.Command {
		if strings.Contains(tok, "/data/models") {
			t.Fatalf("LaunchConfig leaked model path: %v", sub.LaunchConfig.Command)
		}
	}

	bareDir := filepath.Join(t.TempDir(), "bare-agent-run")
	writeAgentRunDirFixture(t, bareDir)
	bareSub, err := ProjectAgentInteractionRun(bareDir, ProjectOptions{Visibility: "public"})
	if err != nil {
		t.Fatalf("bare ProjectAgentInteractionRun: %v", err)
	}
	if bareSub.HardwareLabel != "Unknown Hardware" || bareSub.HardwareClass != "unknown-hardware" || bareSub.Backend != "unknown" || bareSub.ReasoningMode != "off" || bareSub.LaunchConfig != nil {
		t.Fatalf("bare fallback mismatch: hw=%q class=%q backend=%q reasoning=%q launch=%+v",
			bareSub.HardwareLabel, bareSub.HardwareClass, bareSub.Backend, bareSub.ReasoningMode, bareSub.LaunchConfig)
	}
}

func TestProjectAgentInteractionRunEnrichesFromEnvironmentJSONAndAgentRunJSON(t *testing.T) {
	runDir := filepath.Join(t.TempDir(), "env-agent-run")
	writeAgentRunDirFixture(t, runDir)

	envDoc := map[string]any{
		"hardware": map[string]any{
			"cpu_model":          "Apple M3 Ultra",
			"memory_total_bytes": int64(192) << 30,
			"gpu":                map[string]any{"devices": []map[string]any{{"name": "Apple M3 Ultra"}}},
		},
	}
	envRaw, _ := json.Marshal(envDoc)
	if err := os.WriteFile(filepath.Join(runDir, "environment.json"), envRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	agentRunDoc := map[string]any{
		"backend":        "metal",
		"reasoning_mode": "off",
		"engine": map[string]any{
			"backend":      "metal",
			"startup_args": []string{"--cache-type-k", "q8_0"},
		},
	}
	agentRunRaw, _ := json.Marshal(agentRunDoc)
	if err := os.WriteFile(filepath.Join(runDir, "agent_run.json"), agentRunRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	sha, sz, _ := evidence.SHA256File(filepath.Join(runDir, "run.json"))
	if sha == "" || sz <= 0 || agentbench.SuiteID == "" {
		t.Fatal("sanity check")
	}

	sub, err := ProjectAgentInteractionRun(runDir, ProjectOptions{Visibility: "public"})
	if err != nil {
		t.Fatalf("ProjectAgentInteractionRun: %v", err)
	}
	if !strings.Contains(sub.HardwareLabel, "Apple M3 Ultra") || !strings.Contains(sub.HardwareLabel, "192GB") {
		t.Fatalf("expected hardware from environment.json, got %q", sub.HardwareLabel)
	}
	if sub.Backend != "metal" {
		t.Fatalf("expected backend=metal from agent_run.json, got %q", sub.Backend)
	}
	if sub.LaunchConfig == nil || len(sub.LaunchConfig.StartupArgs) == 0 {
		t.Fatalf("expected StartupArgs from agent_run.json, got %+v", sub.LaunchConfig)
	}
}
