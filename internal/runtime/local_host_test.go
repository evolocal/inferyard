package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
	manifestRaw, _ := canonicaljson.MarshalCompact(map[string]any{"llama-server": binSHA, "libggml.so": libSHA})
	_ = os.WriteFile(manifestPath, manifestRaw, 0o644)

	cfg := map[string]any{
		"schema_version": int64(3),
		"endpoint":       map[string]any{"url": "http://127.0.0.1:8080", "server_pid": int64(4242), "process_start_ticks": int64(123456)},
		"model":          map[string]any{"local_path": modelPath, "template_path": tmplPath, "template_sha256": tmplSHA},
		"engine": map[string]any{
			"adapter": llamaCppSlotsDebugAdapter, "backend": "cpu", "binary_path": binPath, "binary_sha256": binSHA,
			"runtime_library_manifest": manifestPath, "slots_debug": true,
			"startup_args": []any{"-m", modelPath, "--host", "127.0.0.1", "--port", "8080"},
		},
		"conditions": map[string]any{"ac_online": true, "governor": "powersave", "profile": "balanced", "epp": "balance_performance"},
		"output":     map[string]any{"root": filepath.Join(dir, "out"), "min_disk_bytes": int64(1024), "min_available_memory_bytes": int64(1024)},
	}
	opts := PreflightOptions{
		PlatformSystem:    "Linux",
		ProcessStartTicks: func(int) (int64, error) { return 123456, nil },
		InspectLiveProcess: func(int) (platforms.LiveProcessSnapshot, error) {
			return platforms.LiveProcessSnapshot{
				PID: 4242, StartTicks: 123456, Executable: binPath, CWD: dir, SameUser: true,
				Argv: []string{binPath, "-m", modelPath, "--api-key", "secret123", "--host", "127.0.0.1", "--port", "8080"},
			}, nil
		},
		VerifyListener: func(host string, port, rootPID int, _ bool) (int, string, error) {
			return rootPID, fmt.Sprintf("tcp://%s:%d/pid:%d", host, port, rootPID), nil
		},
		ReadProcessEnvVar: func(_ int, key string) (string, bool, error) {
			return "1", key == "LLAMA_SERVER_SLOTS_DEBUG", nil
		},
		EnvironmentFn: func(context.Context, map[string]any) (map[string]any, error) {
			return map[string]any{
				"platform": "Linux", "ac_online": true, "governor": "powersave",
				"profile": "balanced", "epp": "balance_performance", "mem_available_bytes": int64(4 * 1024 * 1024),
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
	if res.Process["slots_debug_environment_verified"] != true || res.Identity["verification"] != "verified" || len(res.RuntimeLibraryHashes) != 2 {
		t.Fatalf("unexpected preflight result: %#v", res.Identity)
	}

	// Windows runtime-receipt.json envelope manifest works too.
	receiptPath := filepath.Join(dir, "runtime-receipt.json")
	receiptRaw, _ := canonicaljson.MarshalCompact(map[string]any{
		"engine_binary": "bin/llama-server", "runtime_library_manifest": "bin/engine-sha256.json", "libraries": res.RuntimeLibraryHashes,
	})
	_ = os.WriteFile(receiptPath, receiptRaw, 0o644)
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
			"profile": "balanced", "epp": "balance_performance", "mem_available_bytes": int64(4 * 1024 * 1024),
		}, nil
	}
	_, err = StaticPreflight(context.Background(), cfg, badCond)
	assertPreflightCode(t, err, "frozen_environment_mismatch")
	badCond.Diagnostic = true
	if _, err := StaticPreflight(context.Background(), cfg, badCond); err != nil {
		t.Fatalf("Diagnostic=true should admit environment mismatch: %v", err)
	}
}

func TestStaticPreflightParallelIOAndDeterministicErrors(t *testing.T) {
	cfg, opts, _ := makeNonLocalPreflightFixture(t)
	cfg["engine"].(map[string]any)["backend"] = "cuda"

	var arrived atomic.Int32
	allArrived := make(chan struct{})
	barrier := func(name string) error {
		if arrived.Add(1) == 4 {
			close(allArrived)
		}
		select {
		case <-allArrived:
			return nil
		case <-time.After(3 * time.Second):
			return fmt.Errorf("branch %s did not run concurrently (arrived=%d/4)", name, arrived.Load())
		}
	}
	origInspect, origEnv, origDisk := opts.InspectLiveProcess, opts.EnvironmentFn, opts.DiskFreeFn
	opts.InspectLiveProcess = func(pid int) (platforms.LiveProcessSnapshot, error) {
		if err := barrier("inspect"); err != nil {
			return platforms.LiveProcessSnapshot{}, err
		}
		return origInspect(pid)
	}
	opts.EnvironmentFn = func(ctx context.Context, consts map[string]any) (map[string]any, error) {
		if err := barrier("env"); err != nil {
			return nil, err
		}
		return origEnv(ctx, consts)
	}
	opts.DiskFreeFn = func(path string) (int64, error) {
		if err := barrier("disk"); err != nil {
			return 0, err
		}
		return origDisk(path)
	}
	opts.BackendGPUFn = func(context.Context, string, string) (map[string]any, error) {
		if err := barrier("gpu"); err != nil {
			return nil, err
		}
		return map[string]any{"gpu_probe_marker": "cuda-ok"}, nil
	}
	res, err := StaticPreflight(context.Background(), cfg, opts)
	if err != nil || res.Environment["gpu_probe_marker"] != "cuda-ok" {
		t.Fatalf("parallel StaticPreflight failed: err=%v env=%+v", err, res.Environment)
	}

	// Deterministic precedence: procErr beats envErr/gpuErr/diskErr.
	cfg2, opts2, _ := makeNonLocalPreflightFixture(t)
	cfg2["engine"].(map[string]any)["backend"] = "cuda"
	opts2.InspectLiveProcess = func(int) (platforms.LiveProcessSnapshot, error) {
		return platforms.LiveProcessSnapshot{}, &evidence.PreflightError{Code: "proc_first"}
	}
	opts2.EnvironmentFn = func(context.Context, map[string]any) (map[string]any, error) {
		return nil, &evidence.PreflightError{Code: "env_second"}
	}
	opts2.BackendGPUFn = func(context.Context, string, string) (map[string]any, error) {
		return nil, &evidence.PreflightError{Code: "gpu_third"}
	}
	opts2.DiskFreeFn = func(string) (int64, error) { return 0, &evidence.PreflightError{Code: "disk_fourth"} }
	var pfe *evidence.PreflightError
	if _, err := StaticPreflight(context.Background(), cfg2, opts2); !errors.As(err, &pfe) || pfe.Code != "proc_first" {
		t.Fatalf("error precedence err = %v, want proc_first", err)
	}
}

func TestLabPreflightNInferComponentLedgerAndPositionalArg(t *testing.T) {
	dir := t.TempDir()
	artID := bytes.Repeat([]byte{0xab}, 16)
	components := map[string]any{"text": map[string]any{"config": map[string]any{"max_context": int64(4096)}}}
	payload := bytes.Repeat([]byte("N"), 4096)
	dirRaw, _ := canonicaljson.MarshalCompact(map[string]any{
		"components": components,
		"objects":    []any{map[string]any{"id": "weights-0", "offset": int64(0), "bytes": int64(len(payload))}},
		"bindings":   map[string]any{"text": "weights-0"}, "uses": []any{"weights-0"},
		"files": []any{map[string]any{"path": nil, "payload_bytes": int64(len(payload))}},
	})
	var buf bytes.Buffer
	buf.WriteString("NINFER\x00\x03")
	_ = binary.Write(&buf, binary.LittleEndian, uint64(len(dirRaw)))
	buf.Write(artID)
	buf.Write(dirRaw)
	if pad := ((32+len(dirRaw)+4095)/4096)*4096 - buf.Len(); pad > 0 {
		buf.Write(make([]byte, pad))
	}
	buf.Write(payload)
	modelPath := filepath.Join(dir, "model.ninfer")
	_ = os.WriteFile(modelPath, buf.Bytes(), 0o600)
	sum := sha256.Sum256(buf.Bytes())
	modelSHA, modelBytes := hex.EncodeToString(sum[:]), int64(buf.Len())

	compRaw, _ := canonicaljson.MarshalCompact(components)
	ledgerRaw, _ := canonicaljson.MarshalCompact(map[string]any{
		"artifact_id": hex.EncodeToString(artID), "model_sha256": modelSHA, "components_sha256": evidence.SHA256Bytes(compRaw),
	})
	ledgerPath := filepath.Join(dir, "component-ledger.json")
	_ = os.WriteFile(ledgerPath, ledgerRaw, 0o600)
	ledgerSHA := evidence.SHA256Bytes(ledgerRaw)

	writeFile := func(name, content string) (string, string, int64) {
		p := filepath.Join(dir, name)
		_ = os.WriteFile(p, []byte(content), 0o755)
		return p, evidence.SHA256Bytes([]byte(content)), int64(len(content))
	}
	enginePath, engSHA, engBytes := writeFile("ninfer-serve.exe", "ninfer-bin")
	tmplPath, tmplSHA, tmplBytes := writeFile("chat.jinja", "{{ messages }}")
	libPath, libSHA, libBytes := writeFile("cudart64.dll", "cuda-dll")
	libManifestPath := filepath.Join(dir, "engine-sha256.json")
	libManifestRaw, _ := canonicaljson.MarshalCompact(map[string]any{"cudart64.dll": libSHA})
	_ = os.WriteFile(libManifestPath, libManifestRaw, 0o600)

	makeCfg := func(args []string) map[string]any {
		argsAny := make([]any, len(args))
		for i, a := range args {
			argsAny[i] = a
		}
		return map[string]any{
			"schema_version": int64(3),
			"endpoint":       map[string]any{"url": "http://127.0.0.1:48991", "server_pid": int64(7100), "process_start_ticks": int64(990001)},
			"engine": map[string]any{
				"adapter": "ninfer", "backend": "cpu", "binary_path": enginePath, "binary_sha256": engSHA,
				"working_directory": dir, "runtime_library_manifest": libManifestPath, "startup_args": argsAny,
				"asset_manifest": []any{
					map[string]any{"role": "model", "path": modelPath, "sha256": modelSHA, "bytes": modelBytes},
					map[string]any{"role": "engine", "path": enginePath, "sha256": engSHA, "bytes": engBytes},
					map[string]any{"role": "template", "path": tmplPath, "sha256": tmplSHA, "bytes": tmplBytes},
					map[string]any{"role": "component_ledger", "path": ledgerPath, "sha256": ledgerSHA, "bytes": int64(len(ledgerRaw))},
					map[string]any{"role": "library", "path": libPath, "sha256": libSHA, "bytes": libBytes},
				},
			},
			"model":      map[string]any{"kind": "ninfer", "local_path": modelPath, "sha256": modelSHA, "bytes": modelBytes, "component_ledger_path": ledgerPath, "template_path": tmplPath, "template_sha256": tmplSHA},
			"conditions": map[string]any{"context_size": int64(4096), "allow_unknown_environment": true, "ac_online": true},
			"output":     map[string]any{"root": filepath.Join(dir, "out"), "min_disk_bytes": int64(1024), "min_available_memory_bytes": int64(1024)},
		}
	}
	makeOpts := func(args []string) PreflightOptions {
		return PreflightOptions{
			PlatformSystem: "Windows", ProcessStartTicks: func(int) (int64, error) { return 990001, nil },
			InspectLiveProcess: func(pid int) (platforms.LiveProcessSnapshot, error) {
				return platforms.LiveProcessSnapshot{PID: pid, StartTicks: 990001, Executable: enginePath, Argv: append([]string{enginePath}, args...), CWD: dir, SameUser: true}, nil
			},
			VerifyListener: func(h string, p, rp int, _ bool) (int, string, error) { return rp, fmt.Sprintf("tcp://%s:%d/pid:%d", h, p, rp), nil },
			EnvironmentFn:  func(context.Context, map[string]any) (map[string]any, error) { return map[string]any{"platform": "Windows", "ac_online": true, "mem_available_bytes": int64(4 * 1024 * 1024)}, nil },
			DiskFreeFn:     func(string) (int64, error) { return 4 * 1024 * 1024, nil },
		}
	}

	posArgs := []string{modelPath, "--host", "127.0.0.1", "--port", "48991"}
	res, err := StaticPreflight(context.Background(), makeCfg(posArgs), makeOpts(posArgs))
	if err != nil || res.Process["model_binding"] != "verified_startup_native_file_identity" {
		t.Fatalf("NInfer positional preflight failed: err=%v proc=%+v", err, res.Process)
	}
	flagArgs := []string{"--model", modelPath, "--host", "127.0.0.1", "--port", "48991"}
	if _, err := StaticPreflight(context.Background(), makeCfg(flagArgs), makeOpts(flagArgs)); err != nil {
		t.Fatalf("NInfer --model preflight failed: %v", err)
	}
	dualArgs := []string{modelPath, "--model", modelPath, "--port", "48991"}
	_, err = StaticPreflight(context.Background(), makeCfg(dualArgs), makeOpts(dualArgs))
	assertPreflightCode(t, err, "service_model_mapping_unverified")

	badLedger := `{"artifact_id":"00000000000000000000000000000000","model_sha256":"` + modelSHA + `","components_sha256":"` + strings.Repeat("0", 64) + `"}`
	badLP, badLSHA, badLBytes := writeFile("bad-ledger.json", badLedger)
	badCfg := makeCfg(posArgs)
	badCfg["model"].(map[string]any)["component_ledger_path"] = badLP
	badCfg["engine"].(map[string]any)["asset_manifest"].([]any)[3] = map[string]any{"role": "component_ledger", "path": badLP, "sha256": badLSHA, "bytes": badLBytes}
	_, err = StaticPreflight(context.Background(), badCfg, makeOpts(posArgs))
	assertPreflightCode(t, err, "lab_component_ledger_mismatch")

	badLibManifest := filepath.Join(dir, "bad-libs.json")
	_ = os.WriteFile(badLibManifest, []byte(`{"other.dll":"`+libSHA+`"}`), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "other.dll"), []byte("other"), 0o600)
	libCfg := makeCfg(posArgs)
	libCfg["engine"].(map[string]any)["runtime_library_manifest"] = badLibManifest
	_, err = StaticPreflight(context.Background(), libCfg, makeOpts(posArgs))
	assertPreflightCode(t, err, "lab_library_manifest_mismatch")

	wrongCWDCfg := makeCfg(posArgs)
	wrongCWDCfg["engine"].(map[string]any)["working_directory"] = filepath.Join(dir, "other-cwd")
	_, err = StaticPreflight(context.Background(), wrongCWDCfg, makeOpts(posArgs))
	assertPreflightCode(t, err, "lab_windows_hash_mismatch")
}

func TestMetalLibraryFileIdentitySymlinksNotClone(t *testing.T) {
	dir := t.TempDir()
	payload := []byte("metal-library-payload-bytes")
	realLib := filepath.Join(dir, "libggml-metal.0.dylib")
	cloneLib := filepath.Join(dir, "clone-libggml-metal.dylib")
	_ = os.WriteFile(realLib, payload, 0o644)
	_ = os.WriteFile(cloneLib, payload, 0o644)
	alias1 := filepath.Join(dir, "alias.dylib")
	alias2 := filepath.Join(dir, "libggml-metal.dylib")
	_ = os.Symlink("libggml-metal.0.dylib", alias1)
	_ = os.Symlink("alias.dylib", alias2)
	_ = os.MkdirAll(filepath.Join(dir, "sub"), 0o755)
	lexicalAlias := filepath.Join(dir, "sub", "..", "libggml-metal.dylib")

	dev, ino, _ := platforms.FileDeviceInode(realLib)
	st, _ := os.Stat(realLib)
	expectedID := config.FileIdentity{
		Path: realLib, SHA256: evidence.SHA256Bytes(payload),
		Size: st.Size(), MtimeNS: st.ModTime().UnixNano(), Device: dev, Inode: ino,
	}
	for _, a := range []string{alias1, alias2, lexicalAlias} {
		if !fileMatchesIdentity(a, expectedID) {
			t.Fatalf("fileMatchesIdentity(%q, %q) = false", a, realLib)
		}
	}
	if fileMatchesIdentity(cloneLib, expectedID) {
		t.Fatalf("fileMatchesIdentity falsely matched distinct-inode clone %q", cloneLib)
	}

	cfg := map[string]any{"engine": map[string]any{"startup_args": []any{"-ngl", "32"}}}
	engineID := config.FileIdentity{Path: filepath.Join(dir, "llama-server")}
	mapped := false
	res, err := verifyDarwinMetalBinding(cfg, engineID, 4242, []config.FileIdentity{expectedID}, func(_ int, d uint32, i uint64) (bool, error) {
		mapped = true
		return d == uint32(expectedID.Device) && i == expectedID.Inode, nil
	})
	if err != nil || (expectedID.Inode != 0 && (!mapped || res["source"] != "lsof:txt:file_identity" || res["loaded_library"] != expectedID.Path)) {
		t.Fatalf("verifyDarwinMetalBinding failed: err=%v mapped=%v res=%+v", err, mapped, res)
	}

	cloneDev, cloneIno, _ := platforms.FileDeviceInode(cloneLib)
	cloneID := config.FileIdentity{Path: cloneLib, SHA256: expectedID.SHA256, Device: cloneDev, Inode: cloneIno}
	resClone, err := verifyDarwinMetalBinding(cfg, engineID, 4242, []config.FileIdentity{cloneID}, func(int, uint32, uint64) (bool, error) { return true, nil })
	if err != nil || resClone["source"] == "lsof:txt:file_identity" || resClone["loaded_library"] != nil {
		t.Fatalf("distinct-inode clone falsely bound as metal library: err=%v res=%+v", err, resClone)
	}
}

func TestRequireTransitionRerunValidation(t *testing.T) {
	planDir := writeTestFrozenPlan(t, 1, false, false)
	state, err := OpenOrCreateBatchState(planDir, filepath.Join(t.TempDir(), "batch-for-single"), "")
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
		SkipSyncForTesting: true, OutputRoot: t.TempDir(), RunID: "run-single-parent",
		RunMeta: map[string]any{
			"schema_version": evidence.SchemaVersion, "run_id": "run-single-parent", "kind": "run",
			"execution_mode": "single", "origin": "measured", "experiment_id": exp["experiment_id"],
			"trial_id": trial["trial_id"], "plan_sha256": singlePlan["plan_sha256"], "parent_run_id": nil,
			"relation": "initial", "tool_version": "0.0.50", "tool_source_sha256": state.SourceID,
			"definition_versions": exp["definition_versions"], "resumed_case_ids": []any{}, "diagnostic": false,
		},
		Plan: singlePlan,
		Selection: map[string]any{
			"schema_version": evidence.SchemaVersion, "run_id": "run-single-parent", "trial_id": trial["trial_id"],
			"case_ids": toStringSlice(trial["case_order"]), "scorer_sha256": strings.Repeat("b", 64),
			"config_sha256": cfgSHA, "bundle_sha256": bndSHA, "parent_events_sha256": nil,
		},
		Config: cfgCopy, Bundle: bndCopy,
	})
	if err != nil {
		t.Fatalf("OpenTrialJournal single: %v", err)
	}
	parentDir := j.Dir()

	newCfg, _ := deepCopyAny(cfgCopy).(map[string]any)
	asMap(newCfg["endpoint"])["server_pid"] = int64(99999)
	asMap(newCfg["endpoint"])["process_start_ticks"] = int64(777777)
	_, err = RequireTransition(parentDir, newCfg, PreflightResult{ProcessStartTicksFn: func(int) (int64, error) { return 0, os.ErrNotExist }})
	assertPreflightCode(t, err, "rerun_requires_sealed_source")

	_ = j.AppendEvent(map[string]any{"event_type": "run_stopped", "phase": "finalizing", "request_id": nil, "data": map[string]any{"reason": "plan_finished"}})
	if _, err := j.Seal(evidence.TrialSealOptions{}); err != nil {
		t.Fatalf("Seal: %v", err)
	}
	_ = j.Close()

	_, err = RequireTransition(parentDir, cfgCopy, PreflightResult{ProcessStartTicksFn: func(int) (int64, error) { return 0, os.ErrNotExist }})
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

	parentObs, err := RequireTransition(parentDir, newCfg, PreflightResult{ProcessStartTicksFn: func(int) (int64, error) { return 0, os.ErrNotExist }})
	if err != nil || parentObs["run_id"] != "run-single-parent" || parentObs["path"] != parentDir ||
		!isHex64String(asString(parentObs["manifest_sha256"])) || !isHex64String(asString(parentObs["events_sha256"])) {
		t.Fatalf("unexpected parent observation: %#v err=%v", parentObs, err)
	}
}
