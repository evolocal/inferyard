package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

func buildCLITuningFixtures(t *testing.T) (leftCfgPath, rightCfgPath string, runtimeDoc, bindA, bindB, bundleDoc map[string]any) {
	t.Helper()
	root, err := evidence.ResolvePath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	workDir := filepath.Join(root, "engine")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	exePath := filepath.Join(workDir, "llama-server")
	exeBytes := []byte("#!/bin/sh\nexit 0\n")
	if err := os.WriteFile(exePath, exeBytes, 0o755); err != nil {
		t.Fatal(err)
	}
	exeSHA := evidence.SHA256Bytes(exeBytes)
	modelPath := filepath.Join(root, "model.gguf")
	if err := os.WriteFile(modelPath, []byte("gguf"), 0o644); err != nil {
		t.Fatal(err)
	}
	tmplPath := filepath.Join(root, "chat.jinja")
	tmplBytes := []byte("{{ messages }}")
	if err := os.WriteFile(tmplPath, tmplBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	tmplSHA := evidence.SHA256Bytes(tmplBytes)

	runtimeDoc = map[string]any{
		"schema_version": int64(evidence.SchemaVersion),
		"definition":     "local-engine-runtime.v1",
		"installation": map[string]any{
			"schema_version": int64(evidence.SchemaVersion), "definition": "local-engine-installation.v1",
			"family": "llama-cpp", "executable": exePath, "working_directory": workDir, "environment": map[string]any{},
		},
		"python": nil,
		"roots": []any{map[string]any{
			"path":    workDir,
			"entries": []any{map[string]any{"path": "llama-server", "sha256": exeSHA, "size": int64(len(exeBytes)), "symlink": nil}},
		}},
		"unresolved_libraries": []any{},
	}
	rtBytes, _ := canonicaljson.MarshalCompact(runtimeDoc)
	instPath := filepath.Join(root, "installation.json")
	if err := os.WriteFile(instPath, rtBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	instSHA := evidence.SHA256Bytes(rtBytes)

	bundleDoc = map[string]any{
		"schema_version": int64(evidence.SchemaVersion),
		"bundle_id":      "cli-tuning-qa",
		"version":        "cli-v1",
		"language":       "zh-CN",
		"task_protocol":  "quality",
		"license_note":   "synthetic",
		"answer_policy": map[string]any{
			"ignore_empty_lines": true, "instruction_newlines": "crlf_to_lf",
			"reasoning": "separate_channel_excluded_content_unchanged",
			"strip_line_edges": true, "unicode_normalization": "none",
		},
		"cases": []any{
			map[string]any{"case_id": "qa-01", "category": "qa", "prompt": "Q1?", "reference_answer": "A1", "rules": map[string]any{"answers": []any{"A1"}, "normalization": "nfkc_strip"}},
			map[string]any{"case_id": "qa-02", "category": "qa", "prompt": "Q2?", "reference_answer": "A2", "rules": map[string]any{"answers": []any{"A2"}, "normalization": "nfkc_strip"}},
			map[string]any{"case_id": "qa-03", "category": "qa", "prompt": "Q3?", "reference_answer": "A3", "rules": map[string]any{"answers": []any{"A3"}, "normalization": "nfkc_strip"}},
		},
	}
	bndBytes, _ := canonicaljson.MarshalCompact(bundleDoc)
	bundlePath := filepath.Join(root, "bundle.json")
	if err := os.WriteFile(bundlePath, bndBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	writeSide := func(name string, extra []string) (string, map[string]any) {
		args := append([]string{"-m", modelPath, "-c", "16384", "--host", "127.0.0.1", "--port", "18080"}, extra...)
		var buf bytes.Buffer
		buf.WriteString(exePath)
		buf.WriteByte(0)
		for _, a := range args {
			buf.WriteString(a)
			buf.WriteByte(0)
		}
		bind := map[string]any{
			"schema_version": int64(evidence.SchemaVersion), "definition": "local-engine-binding.v1",
			"installation_sha256": instSHA,
			"service": map[string]any{
				"pid": int64(5151), "start_ticks": int64(6161),
				"origin": "http://127.0.0.1:18080", "address": "127.0.0.1", "port": int64(18080),
				"executable_sha256": exeSHA, "argv_sha256": evidence.SHA256Bytes(buf.Bytes()),
				"cwd_sha256": evidence.SHA256Bytes([]byte(workDir)), "listener_inode": nil,
				"listener_identity": "tcp://127.0.0.1:18080/pid:5151", "listener_source": "lsof:TCP:LISTEN:pid",
				"model_binding": map[string]any{"engine": "llama-cpp", "path": modelPath, "device": int64(1), "inode": int64(2), "source": "verified_startup_file_identity"},
				"workers":       []any{},
			},
		}
		bindBytes, _ := canonicaljson.MarshalCompact(bind)
		bindPath := filepath.Join(root, name+"-binding.json")
		_ = os.WriteFile(bindPath, bindBytes, 0o644)

		argsAny := make([]any, len(args))
		for i, a := range args {
			argsAny[i] = a
		}
		cfg := map[string]any{
			"schema_version": int64(evidence.SchemaVersion), "definition": config.LocalConfigDefinition,
			"device": map[string]any{"id": "dev-cli", "client_position": "same_host_native"},
			"model":  map[string]any{"display_name": "CLITuningModel", "repo": "org/cli-model", "revision": "v1", "kind": "gguf", "local_path": modelPath, "packing": "Q4_K_M", "template_path": tmplPath, "template_sha256": tmplSHA},
			"engine": map[string]any{"adapter": config.LocalAdapter, "family": "llama-cpp", "backend": "metal", "installation_path": instPath, "installation_sha256": instSHA, "startup_args": argsAny, "working_directory": workDir, "environment": map[string]any{}, "served_model": "cli-model"},
			"endpoint": map[string]any{"url": "http://127.0.0.1:18080", "server_pid": int64(5151), "process_start_ticks": int64(6161), "binding_path": bindPath, "binding_sha256": evidence.SHA256Bytes(bindBytes)},
			"bundle": map[string]any{"path": bundlePath, "version": "cli-v1"},
			"generation": map[string]any{"temperature": int64(0), "max_tokens": int64(128), "reasoning_mode": "off"},
			"conditions": map[string]any{"context_size": int64(16384), "cache_policy": "unknown", "ac_online": true, "profile": "balanced", "governor": "powersave", "epp": "balance_performance", "model_loaded": true, "background_load": "idle"},
			"safety": map[string]any{"interval_seconds": 1.0, "check_environment": true},
			"output": map[string]any{"root": filepath.Join(root, "out")},
		}
		cfgBytes, _ := canonicaljson.MarshalCompact(cfg)
		cfgPath := filepath.Join(root, name+"-config.json")
		_ = os.WriteFile(cfgPath, cfgBytes, 0o644)
		return cfgPath, bind
	}

	leftCfgPath, bindA = writeSide("left", nil)
	rightCfgPath, bindB = writeSide("right", []string{"-fa", "on"})
	return leftCfgPath, rightCfgPath, runtimeDoc, bindA, bindB, bundleDoc
}

func TestCLIComparePlanTuning(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	bin := buildW4cCLI(t)
	leftCfg, rightCfg, _, _, _, _ := buildCLITuningFixtures(t)

	// Guard: --schedule rejected in default engine mode.
	code, _, stderr := runCLICmd(t, bin, nil,
		"compare-plan", "--left-config", leftCfg, "--right-config", rightCfg, "--schedule", "abba", "--dry-run",
	)
	if code != exitBlocked || !strings.Contains(stderr, "--schedule") {
		t.Fatalf("expected blocked --schedule in engine mode, code=%d stderr=%q", code, stderr)
	}

	// Freeze ABBA tuning plan via CLI.
	planDir := filepath.Join(t.TempDir(), "frozen-tuning-plan")
	code, stdout, stderr := runCLICmd(t, bin, nil,
		"compare-plan", "--mode", "tuning", "--schedule", "abba",
		"--left-config", leftCfg, "--right-config", rightCfg, "--out", planDir,
	)
	if code != exitOK {
		t.Fatalf("compare-plan --mode tuning failed: code=%d stderr=%q stdout=%q", code, stderr, stdout)
	}
	var planEnv map[string]any
	if err := json.Unmarshal([]byte(stdout), &planEnv); err != nil {
		t.Fatalf("decode compare-plan stdout: %v\n%s", err, stdout)
	}
	planDetails := planEnv["details"].(map[string]any)
	if planEnv["status"] != "frozen" || planDetails["definition"] != config.TuningComparisonPlanDefinition || planDetails["schedule"] != "abba" {
		t.Fatalf("unexpected compare-plan output: %+v", planEnv)
	}

	// Dry-run ABAB schedule preview works via CLI.
	code, stdout, stderr = runCLICmd(t, bin, nil,
		"compare-plan", "--mode", "tuning", "--schedule", "abab",
		"--left-config", leftCfg, "--right-config", rightCfg, "--dry-run",
	)
	if code != exitOK || !strings.Contains(stdout, `"schedule":"abab"`) {
		t.Fatalf("compare-plan --mode tuning --schedule abab --dry-run failed: code=%d stderr=%q stdout=%q", code, stderr, stdout)
	}
}
