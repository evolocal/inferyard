package analysis

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

type tuningTrialFixtureSpec struct {
	runID         string
	cfg           map[string]any
	runtimeDoc    map[string]any
	bindingDoc    map[string]any
	caseIDs       []string           // optional subset of bundle cases to select/execute
	caseDecodeTPS map[string]float64 // optional per-case L07 decode speed override
	decodeTPS     float64            // <= 0 omits engine_timings to test output_tokens_per_second fallback
	outputTPS     float64
	passMap       map[string]bool // case_id -> pass/fail; defaults true
	rssBytes      int64
	swapEnd       int64 // > 0 triggers system_swap_activity (noisy)
	unstableEnv   bool  // changes governor at end
	highExtCPU    bool  // >= 50% external CPU (with unstableEnv -> paused)
	startupObs    map[string]any
}

type frozenTuningFixtureEnv struct {
	frozen     *config.FrozenTuningPlan
	bundle     map[string]any
	planFile   string
	runtimeDoc map[string]any
	bindingA   map[string]any
	bindingB   map[string]any
}

func makeTuningTestBundle() map[string]any {
	cases := make([]any, 0, 5)
	for i := 1; i <= 5; i++ {
		cid := fmt.Sprintf("case-%02d", i)
		cases = append(cases, map[string]any{
			"case_id":          cid,
			"category":         "qa",
			"prompt":           fmt.Sprintf("Question %d?", i),
			"reference_answer": fmt.Sprintf("ANSWER_%d", i),
			"rules": map[string]any{
				"answers": []any{fmt.Sprintf("ANSWER_%d", i)},
			},
		})
	}
	return map[string]any{
		"schema_version": int64(evidence.SchemaVersion),
		"bundle_id":      "tuning-unit-qa",
		"version":        "unit-v1",
		"task_protocol":  "quality",
		"answer_policy": map[string]any{
			"normalize_whitespace": true,
			"case_sensitive":       false,
		},
		"cases": cases,
	}
}

func canonicalArgvHash(exe string, args []string) string {
	var buf bytes.Buffer
	buf.WriteString(exe)
	buf.WriteByte(0)
	for _, a := range args {
		buf.WriteString(a)
		buf.WriteByte(0)
	}
	return evidence.SHA256Bytes(buf.Bytes())
}

func buildLocalFixtureConfigAndBinding(
	t *testing.T,
	workDir, exePath, exeSHA, modelPath, tmplPath, tmplSHA, instPath, instSHA, bindPath, bundlePath string,
	startupArgs []string,
	ctxSize int64,
) (map[string]any, map[string]any) {
	t.Helper()
	svcDoc := map[string]any{
		"pid":               int64(4242),
		"start_ticks":       int64(99999),
		"origin":            "http://127.0.0.1:18080",
		"address":           "127.0.0.1",
		"port":              int64(18080),
		"executable_sha256": exeSHA,
		"argv_sha256":       canonicalArgvHash(exePath, startupArgs),
		"cwd_sha256":        evidence.SHA256Bytes([]byte(workDir)),
		"listener_inode":    nil,
		"listener_identity": "tcp://127.0.0.1:18080/pid:4242",
		"listener_source":   "lsof:TCP:LISTEN:pid",
		"model_binding": map[string]any{
			"engine": "llama-cpp",
			"path":   modelPath,
			"device": int64(1),
			"inode":  int64(2),
			"source": "verified_startup_file_identity",
		},
		"workers": []any{},
	}
	bindDoc := map[string]any{
		"schema_version":      int64(evidence.SchemaVersion),
		"definition":          "local-engine-binding.v1",
		"installation_sha256": instSHA,
		"service":             svcDoc,
	}
	bindBytes, err := canonicaljson.MarshalCompact(bindDoc)
	if err != nil {
		t.Fatal(err)
	}
	bindSHA := evidence.SHA256Bytes(bindBytes)

	args := make([]any, len(startupArgs))
	for i, a := range startupArgs {
		args[i] = a
	}
	cfg := map[string]any{
		"schema_version": int64(evidence.SchemaVersion),
		"definition":     config.LocalConfigDefinition,
		"device":         map[string]any{"id": "dev-unit", "client_position": "same_host_native"},
		"model": map[string]any{
			"display_name":    "Qwen4-35B-Unit",
			"repo":            "Qwen/Qwen4-35B-Unit",
			"revision":        "v1",
			"kind":            "gguf",
			"local_path":      modelPath,
			"packing":         "Q4_K_M",
			"template_path":   tmplPath,
			"template_sha256": tmplSHA,
		},
		"engine": map[string]any{
			"adapter":             config.LocalAdapter,
			"family":              "llama-cpp",
			"backend":             "metal",
			"installation_path":   instPath,
			"installation_sha256": instSHA,
			"startup_args":        args,
			"working_directory":   workDir,
			"environment":         map[string]any{},
			"served_model":        "qwen4-unit",
		},
		"endpoint": map[string]any{
			"url":                 "http://127.0.0.1:18080",
			"server_pid":          int64(4242),
			"process_start_ticks": int64(99999),
			"binding_path":        bindPath,
			"binding_sha256":      bindSHA,
		},
		"bundle": map[string]any{
			"path":    bundlePath,
			"version": "unit-v1",
		},
		"generation": map[string]any{
			"temperature":    int64(0),
			"max_tokens":     int64(256),
			"reasoning_mode": "off",
		},
		"execution": map[string]any{
			"timeout_seconds":       int64(60),
			"require_fresh_process": true,
		},
		"telemetry": map[string]any{"interval_ms": int64(1000)},
		"conditions": map[string]any{
			"context_size":    ctxSize,
			"cache_policy":    "unknown",
			"ac_online":       true,
			"profile":         "balanced",
			"governor":        "powersave",
			"epp":             "balance_performance",
			"model_loaded":    true,
			"background_load": "idle",
		},
		"safety": map[string]any{"interval_seconds": 1.0, "check_environment": true},
		"output": map[string]any{
			"root":                       "results",
			"min_disk_bytes":             int64(1024),
			"min_available_memory_bytes": int64(1024),
		},
	}
	return cfg, bindDoc
}

func makeFrozenTuningPlanFixture(
	t *testing.T,
	schedule string,
	extraArgsA, extraArgsB []string,
	ctxA, ctxB int64,
) frozenTuningFixtureEnv {
	t.Helper()
	rootDir := t.TempDir()
	planDir := filepath.Join(rootDir, "tuning-plan")
	if err := os.MkdirAll(planDir, 0o755); err != nil {
		t.Fatal(err)
	}
	workDir := "/engines/llama-cpp"
	exePath := "/engines/llama-cpp/llama-server"
	exeSHA := strings.Repeat("e", 64)
	modelPath := "/models/qwen4-unit.gguf"
	tmplPath := "/models/chat.jinja"
	tmplSHA := strings.Repeat("a", 64)
	instPath := "/engines/llama-cpp/installation.json"
	bindAPath := "/engines/llama-cpp/binding-a.json"
	bindBPath := "/engines/llama-cpp/binding-b.json"

	runtimeDoc := map[string]any{
		"schema_version": int64(evidence.SchemaVersion),
		"definition":     "local-engine-runtime.v1",
		"installation": map[string]any{
			"schema_version":    int64(evidence.SchemaVersion),
			"definition":        "local-engine-installation.v1",
			"family":            "llama-cpp",
			"executable":        exePath,
			"working_directory": workDir,
			"environment":       map[string]any{},
		},
		"python": nil,
		"roots": []any{map[string]any{
			"path": workDir,
			"entries": []any{map[string]any{
				"path": "llama-server", "sha256": exeSHA, "size": int64(128), "symlink": nil,
			}},
		}},
		"unresolved_libraries": []any{},
	}
	instBytes, err := canonicaljson.MarshalCompact(runtimeDoc)
	if err != nil {
		t.Fatal(err)
	}
	instSHA := evidence.SHA256Bytes(instBytes)

	bundle := makeTuningTestBundle()
	bndBytes, err := canonicaljson.MarshalCompact(bundle)
	if err != nil {
		t.Fatal(err)
	}
	bndPath := "bundle-tuning-unit-qa.json"
	bndSHA := evidence.SHA256Bytes(bndBytes)
	if err := os.WriteFile(filepath.Join(planDir, bndPath), bndBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	fullArgsA := append([]string{"-m", modelPath, "-c", fmt.Sprintf("%d", ctxA), "--host", "127.0.0.1", "--port", "18080"}, extraArgsA...)
	fullArgsB := append([]string{"-m", modelPath, "-c", fmt.Sprintf("%d", ctxB), "--host", "127.0.0.1", "--port", "18080"}, extraArgsB...)
	cfgA, bindA := buildLocalFixtureConfigAndBinding(t, workDir, exePath, exeSHA, modelPath, tmplPath, tmplSHA, instPath, instSHA, bindAPath, bndPath, fullArgsA, ctxA)
	cfgB, bindB := buildLocalFixtureConfigAndBinding(t, workDir, exePath, exeSHA, modelPath, tmplPath, tmplSHA, instPath, instSHA, bindBPath, bndPath, fullArgsB, ctxB)

	rawA, _ := canonicaljson.MarshalCompact(cfgA)
	rawB, _ := canonicaljson.MarshalCompact(cfgB)
	shaA, shaB := evidence.SHA256Bytes(rawA), evidence.SHA256Bytes(rawB)
	_ = os.WriteFile(filepath.Join(planDir, "config-a.json"), rawA, 0o644)
	_ = os.WriteFile(filepath.Join(planDir, "config-b.json"), rawB, 0o644)

	normSched, sides, err := config.NormalizeTuningSchedule(schedule)
	if err != nil {
		t.Fatal(err)
	}
	slots := make([]any, 0, len(sides))
	for i, side := range sides {
		cp, cs := "config-a.json", shaA
		if side == "b" {
			cp, cs = "config-b.json", shaB
		}
		slots = append(slots, map[string]any{
			"block": int64(i + 1), "side": side, "bundle_key": "tuning-unit-qa",
			"workload_id": config.ComparisonSlotID(i+1, side, "tuning-unit-qa"),
			"config_path": cp, "config_sha256": cs, "bundle_path": bndPath, "bundle_sha256": bndSHA,
		})
	}
	planDoc := map[string]any{
		"schema_version": int64(evidence.SchemaVersion),
		"definition":     config.TuningComparisonPlanDefinition,
		"plan_sha256":    strings.Repeat("0", 64),
		"experiment_id":  "tuning-unit-" + normSched,
		"mode":           "tuning",
		"schedule":       normSched,
		"engine_family":  "llama-cpp",
		"model":          map[string]any{"display_name": "Qwen4-35B-Unit", "local_path": modelPath, "repo": "Qwen/Qwen4-35B-Unit"},
		"bundle":         map[string]any{"key": "tuning-unit-qa", "bundle_id": "tuning-unit-qa", "version": "unit-v1", "path": bndPath, "sha256": bndSHA},
		"sides": map[string]any{
			"a": map[string]any{"role": "baseline", "config_path": "config-a.json", "config_sha256": shaA, "context_size": ctxA, "startup_args": fullArgsA},
			"b": map[string]any{"role": "candidate", "config_path": "config-b.json", "config_sha256": shaB, "context_size": ctxB, "startup_args": fullArgsB},
		},
		"slots":       slots,
		"limitations": []any{"same_engine_interleaved_tuning_plan"},
	}
	digest, err := config.PlanHash(planDoc)
	if err != nil {
		t.Fatal(err)
	}
	planDoc["plan_sha256"] = digest
	planBytes, _ := canonicaljson.MarshalCompact(planDoc)
	planFile := filepath.Join(planDir, "plan.json")
	_ = os.WriteFile(planFile, planBytes, 0o644)

	frozen, err := config.ReadFrozenTuningPlan(planFile)
	if err != nil {
		t.Fatalf("ReadFrozenTuningPlan: %v", err)
	}
	return frozenTuningFixtureEnv{
		frozen: frozen, bundle: bundle, planFile: planFile,
		runtimeDoc: runtimeDoc, bindingA: bindA, bindingB: bindB,
	}
}
