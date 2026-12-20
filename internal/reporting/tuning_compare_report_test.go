package reporting

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/analysis"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/tuning"
)

func buildReportingTuningScenario(t *testing.T, schedule string, extraB []string, speeds []float64) (planPath, batchDir string) {
	t.Helper()
	root := t.TempDir()
	planDir := filepath.Join(root, "tuning-plan")
	batchDir = filepath.Join(root, "batch")
	runsDir := filepath.Join(batchDir, "runs")
	if err := os.MkdirAll(planDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(runsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	workDir := "/engines/llama-cpp"
	exePath := "/engines/llama-cpp/llama-server"
	exeSHA := strings.Repeat("e", 64)
	modelPath := "/models/qwen4-rep.gguf"
	tmplPath := "/models/chat.jinja"
	tmplSHA := strings.Repeat("a", 64)
	instPath := "/engines/llama-cpp/installation.json"

	runtimeDoc := map[string]any{
		"schema_version": int64(evidence.SchemaVersion),
		"definition":     "local-engine-runtime.v1",
		"installation": map[string]any{
			"schema_version": int64(evidence.SchemaVersion), "definition": "local-engine-installation.v1",
			"family": "llama-cpp", "executable": exePath, "working_directory": workDir, "environment": map[string]any{},
		},
		"python": nil,
		"roots": []any{map[string]any{
			"path":    workDir,
			"entries": []any{map[string]any{"path": "llama-server", "sha256": exeSHA, "size": int64(64), "symlink": nil}},
		}},
		"unresolved_libraries": []any{},
	}
	rtBytes, _ := canonicaljson.MarshalCompact(runtimeDoc)
	instSHA := evidence.SHA256Bytes(rtBytes)

	bundle := map[string]any{
		"schema_version": int64(evidence.SchemaVersion),
		"bundle_id":      "rep-qa", "version": "rep-v1", "task_protocol": "quality",
		"answer_policy": map[string]any{"normalize_whitespace": true, "case_sensitive": false},
		"cases": []any{
			map[string]any{"case_id": "c1", "category": "qa", "prompt": "Q1?", "reference_answer": "A1", "rules": map[string]any{"answers": []any{"A1"}}},
			map[string]any{"case_id": "c2", "category": "qa", "prompt": "Q2?", "reference_answer": "A2", "rules": map[string]any{"answers": []any{"A2"}}},
			map[string]any{"case_id": "c3", "category": "qa", "prompt": "Q3?", "reference_answer": "A3", "rules": map[string]any{"answers": []any{"A3"}}},
		},
	}
	bndBytes, _ := canonicaljson.MarshalCompact(bundle)
	bndPath := "bundle-rep-qa.json"
	bndSHA := evidence.SHA256Bytes(bndBytes)
	_ = os.WriteFile(filepath.Join(planDir, bndPath), bndBytes, 0o644)

	makeSide := func(bindPath string, extra []string) (map[string]any, map[string]any, string) {
		args := append([]string{"-m", modelPath, "-c", "16384", "--host", "127.0.0.1", "--port", "18080"}, extra...)
		var buf bytes.Buffer
		buf.WriteString(exePath)
		buf.WriteByte(0)
		for _, a := range args {
			buf.WriteString(a)
			buf.WriteByte(0)
		}
		svc := map[string]any{
			"pid": int64(7777), "start_ticks": int64(88888),
			"origin": "http://127.0.0.1:18080", "address": "127.0.0.1", "port": int64(18080),
			"executable_sha256": exeSHA, "argv_sha256": evidence.SHA256Bytes(buf.Bytes()),
			"cwd_sha256": evidence.SHA256Bytes([]byte(workDir)), "listener_inode": nil,
			"listener_identity": "tcp://127.0.0.1:18080/pid:7777", "listener_source": "lsof:TCP:LISTEN:pid",
			"model_binding": map[string]any{"engine": "llama-cpp", "path": modelPath, "device": int64(1), "inode": int64(2), "source": "verified_startup_file_identity"},
			"workers":       []any{},
		}
		bind := map[string]any{"schema_version": int64(evidence.SchemaVersion), "definition": "local-engine-binding.v1", "installation_sha256": instSHA, "service": svc}
		bindBytes, _ := canonicaljson.MarshalCompact(bind)
		argsAny := make([]any, len(args))
		for i, a := range args {
			argsAny[i] = a
		}
		cfg := map[string]any{
			"schema_version": int64(evidence.SchemaVersion), "definition": config.LocalConfigDefinition,
			"device": map[string]any{"id": "dev-rep", "client_position": "same_host_native"},
			"model":  map[string]any{"display_name": "RepModel", "repo": "org/rep", "revision": "v1", "kind": "gguf", "local_path": modelPath, "packing": "Q4_K_M", "template_path": tmplPath, "template_sha256": tmplSHA},
			"engine": map[string]any{"adapter": config.LocalAdapter, "family": "llama-cpp", "backend": "metal", "installation_path": instPath, "installation_sha256": instSHA, "startup_args": argsAny, "working_directory": workDir, "environment": map[string]any{}, "served_model": "rep-model"},
			"endpoint": map[string]any{"url": "http://127.0.0.1:18080", "server_pid": int64(7777), "process_start_ticks": int64(88888), "binding_path": bindPath, "binding_sha256": evidence.SHA256Bytes(bindBytes)},
			"bundle": map[string]any{"path": bndPath, "version": "rep-v1"},
			"generation": map[string]any{"temperature": int64(0), "max_tokens": int64(128), "reasoning_mode": "off"},
			"execution": map[string]any{"timeout_seconds": int64(60), "require_fresh_process": true},
			"telemetry": map[string]any{"interval_ms": int64(1000)},
			"conditions": map[string]any{"context_size": int64(16384), "cache_policy": "unknown", "ac_online": true, "profile": "balanced", "governor": "powersave", "epp": "balance_performance", "model_loaded": true, "background_load": "idle"},
			"safety": map[string]any{"interval_seconds": 1.0, "check_environment": true},
			"output": map[string]any{"root": "results", "min_disk_bytes": int64(1024), "min_available_memory_bytes": int64(1024)},
		}
		raw, _ := canonicaljson.MarshalCompact(cfg)
		return cfg, bind, evidence.SHA256Bytes(raw)
	}

	cfgA, bindA, shaA := makeSide("/engines/llama-cpp/bind-a.json", nil)
	cfgB, bindB, shaB := makeSide("/engines/llama-cpp/bind-b.json", extraB)
	rawA, _ := canonicaljson.MarshalCompact(cfgA)
	rawB, _ := canonicaljson.MarshalCompact(cfgB)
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
			"block": int64(i + 1), "side": side, "bundle_key": "rep-qa",
			"workload_id": config.ComparisonSlotID(i+1, side, "rep-qa"),
			"config_path": cp, "config_sha256": cs, "bundle_path": bndPath, "bundle_sha256": bndSHA,
		})
	}
	planDoc := map[string]any{
		"schema_version": int64(evidence.SchemaVersion), "definition": config.TuningComparisonPlanDefinition,
		"plan_sha256": strings.Repeat("0", 64), "experiment_id": "rep-tuning-" + normSched,
		"mode": "tuning", "schedule": normSched, "engine_family": "llama-cpp",
		"model":  map[string]any{"display_name": "RepModel", "local_path": modelPath, "repo": "org/rep"},
		"bundle": map[string]any{"key": "rep-qa", "bundle_id": "rep-qa", "version": "rep-v1", "path": bndPath, "sha256": bndSHA},
		"sides": map[string]any{
			"a": map[string]any{"role": "baseline", "config_path": "config-a.json", "config_sha256": shaA, "context_size": int64(16384), "startup_args": asMap(cfgA["engine"])["startup_args"]},
			"b": map[string]any{"role": "candidate", "config_path": "config-b.json", "config_sha256": shaB, "context_size": int64(16384), "startup_args": asMap(cfgB["engine"])["startup_args"]},
		},
		"slots": slots, "limitations": []any{"same_engine_interleaved_tuning_plan"},
	}
	digest, _ := config.PlanHash(planDoc)
	planDoc["plan_sha256"] = digest
	planBytes, _ := canonicaljson.MarshalCompact(planDoc)
	planPath = filepath.Join(planDir, "plan.json")
	_ = os.WriteFile(planPath, planBytes, 0o644)

	for i, side := range sides {
		cfg, bind := cfgA, bindA
		if side == "b" {
			cfg, bind = cfgB, bindB
		}
		wid := config.ComparisonSlotID(i+1, side, "rep-qa")
		sealReportingTuningBlock(t, runsDir, wid, cfg, runtimeDoc, bind, bundle, speeds[i])
	}
	return planPath, batchDir
}

func TestWriteTuningComparisonAndLedgerAppend(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	planPath, batchDir := buildReportingTuningScenario(t, config.TuningScheduleABBA, []string{"-ctk", "q8_0"}, []float64{50.0, 62.0, 63.0, 50.5})
	outDir := filepath.Join(t.TempDir(), "tuning-out")
	ledgerPath := filepath.Join(t.TempDir(), "ledger", "tuning-ledger.jsonl")

	doc, err := WriteTuningComparison(context.Background(), TuningComparisonReportOptions{
		PlanPath:   planPath,
		BatchRoot:  batchDir,
		OutDir:     outDir,
		LedgerPath: ledgerPath,
	})
	if err != nil {
		t.Fatalf("WriteTuningComparison: %v", err)
	}
	if doc["definition"] != analysis.TuningComparisonDefinition {
		t.Fatalf("definition = %v, want %s", doc["definition"], analysis.TuningComparisonDefinition)
	}
	if doc["verdict"] != tuning.VerdictPassed {
		t.Fatalf("verdict = %v (reasons=%v), want passed", doc["verdict"], doc["reasons"])
	}

	jsonRaw, err := os.ReadFile(filepath.Join(outDir, tuningComparisonResultFile))
	if err != nil {
		t.Fatalf("read tuning-comparison.json: %v", err)
	}
	if !strings.Contains(string(jsonRaw), `"tuning-comparison.v1"`) {
		t.Fatalf("unexpected tuning-comparison.json: %s", string(jsonRaw))
	}
	mdRaw, err := os.ReadFile(filepath.Join(outDir, tuningComparisonMarkdownFile))
	if err != nil {
		t.Fatalf("read report.md: %v", err)
	}
	mdText := string(mdRaw)
	for _, snippet := range []string{"# Tuning Comparison Report", "**Verdict**: **PASSED**", "decode_tokens_per_second", "Adjacent Paired Deltas"} {
		if !strings.Contains(mdText, snippet) {
			t.Fatalf("report.md missing %q:\n%s", snippet, mdText)
		}
	}

	entries, err := tuning.ReadLedger(ledgerPath)
	if err != nil {
		t.Fatalf("ReadLedger: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("len(entries) = %d, want 1", len(entries))
	}
	e := entries[0]
	if e.Source != "tuning-compare" || e.Verdict != tuning.VerdictPassed || !e.Lossy || e.SpeedMetric != "decode_tokens_per_second" {
		t.Fatalf("unexpected ledger entry: %+v", e)
	}
	if e.SpeedTPS == nil || *e.SpeedTPS < 60.0 || e.PeakMemoryBytes == nil || *e.PeakMemoryBytes != int64(5)<<30 {
		t.Fatalf("unexpected ledger measurements: %+v", e)
	}
}
