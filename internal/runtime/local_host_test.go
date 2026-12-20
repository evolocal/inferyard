package runtime

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
)

func writeTempRegularFile(t *testing.T, dir, name, content string) (string, string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	res, err := evidence.ResolvePath(p)
	if err != nil {
		t.Fatal(err)
	}
	return res, evidence.SHA256Bytes([]byte(content))
}

func makeNonLocalPreflightFixture(t *testing.T) (map[string]any, PreflightOptions, string) {
	t.Helper()
	dir := t.TempDir()
	modelPath, _ := writeTempRegularFile(t, dir, "model.gguf", "gguf-fixture-bytes")
	binPath, binSHA := writeTempRegularFile(t, dir, "bin/llama-server", "#!/bin/sh\necho hi\n")
	_, libSHA := writeTempRegularFile(t, dir, "bin/libggml.so", "lib-bytes")
	tmplPath, tmplSHA := writeTempRegularFile(t, dir, "template.jinja", "{{ prompt }}")

	manifestPath := filepath.Join(dir, "engine-sha256.json")
	manifestRaw, err := canonicaljson.MarshalCompact(map[string]any{
		"llama-server": binSHA,
		"libggml.so":   libSHA,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, manifestRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(dir, "out")
	cfg := map[string]any{
		"schema_version": int64(3),
		"endpoint": map[string]any{
			"url":                 "http://127.0.0.1:8080",
			"server_pid":          int64(4242),
			"process_start_ticks": int64(123456),
		},
		"model": map[string]any{
			"local_path":      modelPath,
			"template_path":   tmplPath,
			"template_sha256": tmplSHA,
		},
		"engine": map[string]any{
			"adapter":                  llamaCppSlotsDebugAdapter,
			"backend":                  "cpu",
			"binary_path":              binPath,
			"binary_sha256":            binSHA,
			"runtime_library_manifest": manifestPath,
			"slots_debug":              true,
			"startup_args":             []any{"-m", modelPath, "--host", "127.0.0.1", "--port", "8080"},
		},
		"conditions": map[string]any{
			"ac_online": true, "governor": "powersave",
			"profile": "balanced", "epp": "balance_performance",
		},
		"output": map[string]any{
			"root":                       outDir,
			"min_disk_bytes":             int64(1024),
			"min_available_memory_bytes": int64(1024),
		},
	}
	opts := PreflightOptions{
		PlatformSystem:    "Linux",
		ProcessStartTicks: func(int) (int64, error) { return 123456, nil },
		InspectLiveProcess: func(int) (platforms.LiveProcessSnapshot, error) {
			return platforms.LiveProcessSnapshot{
				PID:        4242,
				StartTicks: 123456,
				Executable: binPath,
				Argv:       []string{binPath, "-m", modelPath, "--api-key", "secret123", "--host", "127.0.0.1", "--port", "8080"},
				CWD:        dir,
				SameUser:   true,
			}, nil
		},
		VerifyListener: func(host string, port, rootPID int, _ bool) (int, string, error) {
			return rootPID, fmt.Sprintf("tcp://%s:%d/pid:%d", host, port, rootPID), nil
		},
		ReadProcessEnvVar: func(_ int, key string) (string, bool, error) {
			if key == "LLAMA_SERVER_SLOTS_DEBUG" {
				return "1", true, nil
			}
			return "", false, nil
		},
		EnvironmentFn: func(context.Context, map[string]any) (map[string]any, error) {
			return map[string]any{
				"platform": "Linux", "ac_online": true, "governor": "powersave",
				"profile": "balanced", "epp": "balance_performance",
				"mem_available_bytes": int64(4 * 1024 * 1024),
			}, nil
		},
		DiskFreeFn: func(string) (int64, error) { return 4 * 1024 * 1024, nil },
	}
	return cfg, opts, dir
}

func TestStaticPreflightNonLocalAndFailureModes(t *testing.T) {
	cfg, opts, dir := makeNonLocalPreflightFixture(t)
	res, err := StaticPreflight(context.Background(), cfg, opts)
	if err != nil {
		t.Fatalf("StaticPreflight happy path: %v", err)
	}
	if res.Process["slots_debug_environment_verified"] != true || res.Identity["verification"] != "verified" {
		t.Fatalf("unexpected preflight result: %#v", res.Identity)
	}
	if len(res.RuntimeLibraryHashes) != 2 {
		t.Fatalf("expected 2 library hashes, got %#v", res.RuntimeLibraryHashes)
	}

	// Windows runtime-receipt.json envelope manifest works too.
	receiptPath := filepath.Join(dir, "runtime-receipt.json")
	receiptRaw, _ := canonicaljson.MarshalCompact(map[string]any{
		"engine_binary":            "bin/llama-server",
		"runtime_library_manifest": "bin/engine-sha256.json",
		"libraries":                res.RuntimeLibraryHashes,
	})
	if err := os.WriteFile(receiptPath, receiptRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	cfgWin, _ := deepCopyAny(cfg).(map[string]any)
	asMap(cfgWin["engine"])["runtime_library_manifest"] = receiptPath
	optsWin := opts
	optsWin.PlatformSystem = "Windows"
	if _, err := StaticPreflight(context.Background(), cfgWin, optsWin); err != nil {
		t.Fatalf("Windows runtime-receipt manifest preflight failed: %v", err)
	}

	badEnv := opts
	badEnv.ReadProcessEnvVar = func(int, string) (string, bool, error) { return "0", true, nil }
	_, err = StaticPreflight(context.Background(), cfg, badEnv)
	assertPreflightCode(t, err, "service_slots_debug_environment_mismatch")

	badTicks := opts
	badTicks.ProcessStartTicks = func(int) (int64, error) { return 999, nil }
	_, err = StaticPreflight(context.Background(), cfg, badTicks)
	assertPreflightCode(t, err, "service_process_identity_changed")

	badArgv := opts
	badArgv.InspectLiveProcess = func(int) (platforms.LiveProcessSnapshot, error) {
		snap, _ := opts.InspectLiveProcess(4242)
		snap.Argv = append(snap.Argv, "--extra-flag")
		return snap, nil
	}
	_, err = StaticPreflight(context.Background(), cfg, badArgv)
	assertPreflightCode(t, err, "service_startup_arguments_mismatch")

	badListener := opts
	badListener.VerifyListener = func(string, int, int, bool) (int, string, error) {
		return 0, "", &evidence.PreflightError{Code: "local_engine_listener_mismatch"}
	}
	_, err = StaticPreflight(context.Background(), cfg, badListener)
	assertPreflightCode(t, err, "endpoint_pid_mismatch")

	lowDisk := opts
	lowDisk.DiskFreeFn = func(string) (int64, error) { return 512, nil }
	_, err = StaticPreflight(context.Background(), cfg, lowDisk)
	assertPreflightCode(t, err, "insufficient_output_disk")

	badCond := opts
	badCond.EnvironmentFn = func(context.Context, map[string]any) (map[string]any, error) {
		return map[string]any{
			"platform": "Linux", "ac_online": false, "governor": "powersave",
			"profile": "balanced", "epp": "balance_performance",
			"mem_available_bytes": int64(4 * 1024 * 1024),
		}, nil
	}
	_, err = StaticPreflight(context.Background(), cfg, badCond)
	assertPreflightCode(t, err, "frozen_environment_mismatch")
	badCond.Diagnostic = true
	if _, err := StaticPreflight(context.Background(), cfg, badCond); err != nil {
		t.Fatalf("Diagnostic=true should admit environment mismatch: %v", err)
	}
}

func TestRequireTransitionRerunValidation(t *testing.T) {
	planDir := writeTestFrozenPlan(t, 1, false, false)
	outRoot := filepath.Join(t.TempDir(), "batch-for-single")
	state, err := OpenOrCreateBatchState(planDir, outRoot, "")
	if err != nil {
		t.Fatal(err)
	}
	loaded := state.Workloads["wl-a"]
	singlePlan, err := config.CompileSinglePlan(loaded.Config, loaded.Bundle, "")
	if err != nil {
		t.Fatalf("CompileSinglePlan: %v", err)
	}
	trial := asMapSlice(singlePlan["trials"])[0]
	exp := asMap(singlePlan["experiment"])
	cfgCopy, _ := deepCopyAny(loaded.Config).(map[string]any)
	bndCopy, _ := deepCopyAny(loaded.Bundle).(map[string]any)
	cfgSHA, _ := canonicaljson.Digest(cfgCopy, true)
	bndSHA, _ := canonicaljson.Digest(bndCopy, true)

	j, err := evidence.OpenTrialJournal(evidence.TrialJournalOptions{
		SkipSyncForTesting: true,
		OutputRoot: t.TempDir(),
		RunID:      "run-single-parent",
		RunMeta: map[string]any{
			"schema_version": evidence.SchemaVersion, "run_id": "run-single-parent", "kind": "run",
			"execution_mode": "single", "origin": "measured",
			"experiment_id": exp["experiment_id"], "trial_id": trial["trial_id"],
			"plan_sha256": singlePlan["plan_sha256"], "parent_run_id": nil, "relation": "initial",
			"tool_version": "0.0.50", "tool_source_sha256": state.SourceID,
			"definition_versions": exp["definition_versions"], "resumed_case_ids": []any{},
			"diagnostic": false,
		},
		Plan: singlePlan,
		Selection: map[string]any{
			"schema_version": evidence.SchemaVersion, "run_id": "run-single-parent", "trial_id": trial["trial_id"],
			"case_ids": toStringSlice(trial["case_order"]), "scorer_sha256": strings.Repeat("b", 64),
			"config_sha256": cfgSHA, "bundle_sha256": bndSHA, "parent_events_sha256": nil,
		},
		Config: cfgCopy,
		Bundle: bndCopy,
	})
	if err != nil {
		t.Fatalf("OpenTrialJournal single: %v", err)
	}
	parentDir := j.Dir()

	newCfg, _ := deepCopyAny(cfgCopy).(map[string]any)
	asMap(newCfg["endpoint"])["server_pid"] = int64(99999)
	asMap(newCfg["endpoint"])["process_start_ticks"] = int64(777777)
	_, err = RequireTransition(parentDir, newCfg, PreflightResult{
		ProcessStartTicksFn: func(int) (int64, error) { return 0, os.ErrNotExist },
	})
	assertPreflightCode(t, err, "rerun_requires_sealed_source")

	if err := j.AppendEvent(map[string]any{
		"event_type": "run_stopped", "phase": "finalizing", "request_id": nil,
		"data": map[string]any{"reason": "plan_finished"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := j.Seal(evidence.TrialSealOptions{}); err != nil {
		t.Fatalf("Seal: %v", err)
	}
	_ = j.Close()

	_, err = RequireTransition(parentDir, cfgCopy, PreflightResult{
		ProcessStartTicksFn: func(int) (int64, error) { return 0, os.ErrNotExist },
	})
	assertPreflightCode(t, err, "rerun_requires_new_service")

	oldPID, _ := strictInt64(asMap(cfgCopy["endpoint"])["server_pid"])
	oldTicks, _ := strictInt64(asMap(cfgCopy["endpoint"])["process_start_ticks"])
	_, err = RequireTransition(parentDir, newCfg, PreflightResult{
		ProcessStartTicksFn: func(pid int) (int64, error) {
			if int64(pid) == oldPID {
				return oldTicks, nil
			}
			return 0, os.ErrNotExist
		},
	})
	assertPreflightCode(t, err, "previous_service_still_alive")

	parentObs, err := RequireTransition(parentDir, newCfg, PreflightResult{
		ProcessStartTicksFn: func(int) (int64, error) { return 0, os.ErrNotExist },
	})
	if err != nil {
		t.Fatalf("RequireTransition valid: %v", err)
	}
	if parentObs["run_id"] != "run-single-parent" || parentObs["path"] != parentDir ||
		!isHex64String(asString(parentObs["manifest_sha256"])) || !isHex64String(asString(parentObs["events_sha256"])) {
		t.Fatalf("unexpected parent observation: %#v", parentObs)
	}
}
