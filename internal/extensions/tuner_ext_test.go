package extensions

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"inferyard/internal/tuning"
)

const (
	tunerHelperEnvKey     = "INFERYARD_TUNER_HELPER_PROCESS"
	tunerHelperModeEnvKey = "INFERYARD_TUNER_HELPER_MODE"
	tunerHelperIDEnvKey   = "INFERYARD_TUNER_HELPER_ID"
	tunerHelperLogEnvKey  = "INFERYARD_TUNER_HELPER_LOG"
)

func TestTunerHelperProcess(_ *testing.T) {
	if os.Getenv(tunerHelperEnvKey) != "1" {
		return
	}
	defer os.Exit(0)

	mode := os.Getenv(tunerHelperModeEnvKey)
	helperID := os.Getenv(tunerHelperIDEnvKey)
	logPath := os.Getenv(tunerHelperLogEnvKey)
	reader, encoder := bufio.NewReader(os.Stdin), json.NewEncoder(os.Stdout)
	replyOK := func(id int64, res any) { _ = encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": res}) }
	replyErr := func(id int64, code int, msg string) {
		_ = encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": msg}})
	}

	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				return
			}
			_, _ = fmt.Fprintf(os.Stderr, "tuner helper read error: %v\n", err)
			os.Exit(2)
		}
		var req struct {
			ID     int64           `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(line, &req); err != nil {
			os.Exit(2)
		}
		if logPath != "" {
			if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
				_, _ = fmt.Fprintf(f, "%d:%s\n", os.Getpid(), req.Method)
				_ = f.Close()
			}
		}
		switch mode {
		case "hang":
			time.Sleep(30 * time.Second)
			return
		case "rpc_error":
			replyErr(req.ID, -32001, "remote tuner boom")
			continue
		}

		switch req.Method {
		case "manifest":
			id := helperID
			if mode == "id_mismatch" {
				id = "unexpected-other-id"
			}
			replyOK(req.ID, map[string]any{"id": id, "version": "1.0.0"})

		case "plan":
			if err := tunerHelperValidatePlanKeys(req.Params); err != nil {
				replyErr(req.ID, -32602, err.Error())
				continue
			}
			var arms []map[string]any
			if mode != "adaptive" {
				arms = []map[string]any{
					{"plan": map[string]any{"name": "batch_512", "knob": "--batch", "value": 512, "answer_class": "exact"}, "args": map[string]any{"--batch": 512}},
					{"plan": map[string]any{"name": "kv_fp8", "knob": "--kv-dtype", "value": "fp8", "answer_class": "quality"}, "args": map[string]any{"--kv-dtype": "fp8"}},
				}
			}
			replyOK(req.ID, map[string]any{"plan": map[string]any{"supported": true}, "arms": arms})

		case "suggest_next_arm":
			if mode == "null_arm" {
				replyOK(req.ID, map[string]any{"done": false, "arm": nil})
				continue
			}
			if err := tunerHelperValidatePlanKeys(req.Params); err != nil {
				replyErr(req.ID, -32602, err.Error())
				continue
			}
			var p struct {
				History []tuning.ExternalTuneObservation `json:"history"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				replyErr(req.ID, -32602, err.Error())
				continue
			}
			switch len(p.History) {
			case 1:
				if p.History[0].ArmName != "baseline" || p.History[0].PeakMemBytes != 2048*1024*1024 {
					replyErr(req.ID, -32003, fmt.Sprintf("unexpected baseline obs: %+v", p.History[0]))
					continue
				}
				replyOK(req.ID, map[string]any{"done": false, "arm": map[string]any{
					"plan": map[string]any{"name": "iter_1", "knob": "--threads", "value": 4, "answer_class": "exact"},
					"args": map[string]any{"--threads": 4},
				}})
			case 2:
				if !strings.Contains(p.History[1].Error, "probe boom") {
					replyErr(req.ID, -32004, fmt.Sprintf("expected iter_1 error, got %+v", p.History[1]))
					continue
				}
				replyOK(req.ID, map[string]any{"done": false, "arm": map[string]any{
					"plan": map[string]any{"name": "iter_2", "knob": "--threads", "value": 8, "answer_class": "exact"},
					"args": map[string]any{"--threads": 8},
				}})
			default:
				if len(p.History) < 3 || p.History[2].ThroughputTPS != 54.0 {
					replyErr(req.ID, -32005, fmt.Sprintf("expected iter_2 throughput 54.0, got %+v", p.History))
					continue
				}
				replyOK(req.ID, map[string]any{"done": true, "arm": nil})
			}

		case "sanitize_overlay":
			var p struct {
				Overlay tuning.AutoTuneOverlay `json:"overlay"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				replyErr(req.ID, -32602, err.Error())
				continue
			}
			if _, forbidden := p.Overlay.Args["--api-key"]; forbidden {
				replyErr(req.ID, -32010, "forbidden flag --api-key")
				continue
			}
			out := p.Overlay
			if mode == "blank_source" {
				out.Source = ""
			}
			replyOK(req.ID, map[string]any{"overlay": out})

		default:
			replyErr(req.ID, -32601, "method not found")
		}
	}
}

func tunerHelperValidatePlanKeys(raw json.RawMessage) error {
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	for _, k := range []string{"family", "model_path", "served_model", "context_size", "backend", "system", "goal"} {
		if _, ok := fields[k]; !ok {
			return fmt.Errorf("missing required field %q", k)
		}
	}
	return nil
}

func tunerTestNewExtension(t *testing.T, id, sourceID string, engines []string, adaptive bool, mode, logPath string) *TunerExtension {
	t.Helper()
	env := map[string]string{tunerHelperEnvKey: "1", tunerHelperModeEnvKey: mode, tunerHelperIDEnvKey: id}
	if logPath != "" {
		env[tunerHelperLogEnvKey] = logPath
	}
	ext, err := NewTunerExtension(t.TempDir(), &TunerManifest{
		SchemaVersion: TunerManifestSchemaVersion, ID: id, SourceID: sourceID, Version: "1.0.0",
		DisplayName: "Test Tuner " + id, Engines: engines, Command: os.Args[0],
		Args: []string{"-test.run=^TestTunerHelperProcess$"}, Adaptive: adaptive, Env: env,
	})
	if err != nil {
		t.Fatalf("NewTunerExtension failed: %v", err)
	}
	return ext
}

func tunerTestAssertCallLog(t *testing.T, path string, wantMethods []string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read call log %q: %v", path, err)
	}
	var pids, methods []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		pid, method, ok := strings.Cut(line, ":")
		if !ok {
			t.Fatalf("malformed call log line %q", line)
		}
		pids, methods = append(pids, pid), append(methods, method)
	}
	if !slices.Equal(methods, wantMethods) {
		t.Fatalf("RPC call sequence = %v, want %v", methods, wantMethods)
	}
	seen := map[string]bool{}
	for _, pid := range pids {
		if seen[pid] {
			t.Fatalf("expected short-lived subprocess per RPC call, repeated pid %s in %v", pid, pids)
		}
		seen[pid] = true
	}
}

func TestTunerParseManifestValid(t *testing.T) {
	raw := []byte(`{
		"schema_version": 1, "id": "acme-tuner", "source_id": "  acme_auto  ",
		"version": " 1.2.3 ", "display_name": " Acme Auto Tuner ", "description": " Adaptive tuner ",
		"engines": [" ACME-Engine ", "acme-engine", "beta_rt"],
		"command": " /usr/local/bin/acme-tuner ", "args": ["--rpc"], "adaptive": true,
		"env": {"ACME_MODE": "fast", "_DEBUG": "0"}
	}`)
	m, err := ParseTunerManifest(raw)
	if err != nil {
		t.Fatalf("ParseTunerManifest failed: %v", err)
	}
	if m.ID != "acme-tuner" || m.SourceID != "acme_auto" || m.Version != "1.2.3" || m.DisplayName != "Acme Auto Tuner" ||
		m.Description != "Adaptive tuner" || m.Command != "/usr/local/bin/acme-tuner" || !m.Adaptive {
		t.Fatalf("unexpected manifest fields: %+v", m)
	}
	if want := []string{"acme-engine", "beta_rt"}; !slices.Equal(m.Engines, want) {
		t.Fatalf("m.Engines = %v, want %v", m.Engines, want)
	}
}

func TestTunerParseManifestInvalid(t *testing.T) {
	validBase := func() map[string]any {
		return map[string]any{
			"schema_version": 1, "id": "acme-tuner", "source_id": "acme_auto",
			"version": "1.0.0", "display_name": "Acme Tuner",
			"engines": []string{"acme-engine"}, "command": "acme-tuner",
		}
	}
	with := func(mutate func(map[string]any)) []byte {
		m := validBase()
		mutate(m)
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		return b
	}

	cases := []struct {
		name string
		raw  []byte
	}{
		{"empty", []byte("   \n\t  ")},
		{"malformed_json", []byte("{bad")},
		{"unknown_field", with(func(m map[string]any) { m["extra"] = true })},
		{"trailing_object", append(with(func(map[string]any) {}), []byte(`{"x":1}`)...)},
		{"trailing_garbage", append(with(func(map[string]any) {}), []byte(" trailing")...)},
		{"bad_schema_version", with(func(m map[string]any) { m["schema_version"] = 2 })},
		{"invalid_id_uppercase", with(func(m map[string]any) { m["id"] = "Acme-Tuner" })},
		{"invalid_id_slash", with(func(m map[string]any) { m["id"] = "acme/tuner" })},
		{"invalid_id_dash_prefix", with(func(m map[string]any) { m["id"] = "-acme" })},
		{"empty_source_id", with(func(m map[string]any) { m["source_id"] = "  " })},
		{"empty_version", with(func(m map[string]any) { m["version"] = "" })},
		{"empty_display_name", with(func(m map[string]any) { m["display_name"] = "" })},
		{"empty_command", with(func(m map[string]any) { m["command"] = "  " })},
		{"empty_engines", with(func(m map[string]any) { m["engines"] = []string{} })},
		{"invalid_engine_id", with(func(m map[string]any) { m["engines"] = []string{"good-rt", "bad/rt"} })},
		{"invalid_env_key_digit", with(func(m map[string]any) { m["env"] = map[string]string{"1BAD": "x"} })},
		{"invalid_env_key_dash", with(func(m map[string]any) { m["env"] = map[string]string{"BAD-KEY": "x"} })},
		{"invalid_env_key_empty", with(func(m map[string]any) { m["env"] = map[string]string{"": "x"} })},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if m, err := ParseTunerManifest(tc.raw); err == nil {
				t.Fatalf("expected error for %s, got manifest %+v", tc.name, m)
			}
		})
	}
}

func TestTunerExtensionAccessorsAndDefensiveCopies(t *testing.T) {
	if _, err := NewTunerExtension("", nil); err == nil {
		t.Fatal("expected error for nil manifest")
	}
	if _, err := NewTunerExtension("", &TunerManifest{SchemaVersion: 1}); err == nil {
		t.Fatal("expected validation error for incomplete manifest")
	}

	in := &TunerManifest{
		SchemaVersion: TunerManifestSchemaVersion, ID: "copy-tuner", SourceID: "copy_src",
		Version: "1.0.0", DisplayName: "Copy Tuner", Engines: []string{" ACME-RT ", "acme-rt"},
		Command: "echo", Args: []string{"--flag"}, Env: map[string]string{"SAFE_VAR": "1"},
	}
	ext, err := NewTunerExtension(" /tmp/ext-dir ", in)
	if err != nil {
		t.Fatalf("NewTunerExtension failed: %v", err)
	}
	in.Engines[0], in.Args[0], in.Env["SAFE_VAR"] = "mutated", "mutated", "mutated"

	if ext.Dir() != "/tmp/ext-dir" || ext.SourceID() != "copy_src" {
		t.Fatalf("unexpected Dir=%q SourceID=%q", ext.Dir(), ext.SourceID())
	}
	got := ext.Manifest()
	if !slices.Equal(got.Engines, []string{"acme-rt"}) || got.Args[0] != "--flag" || got.Env["SAFE_VAR"] != "1" {
		t.Fatalf("input mutation leaked into extension: %+v", got)
	}
	got.Engines[0], got.Env["SAFE_VAR"] = "tampered", "tampered"
	ext.Engines()[0] = "tampered"
	if !slices.Equal(ext.Engines(), []string{"acme-rt"}) || ext.Manifest().Env["SAFE_VAR"] != "1" {
		t.Fatal("output mutation leaked back into extension")
	}
}

func TestTunerExtensionStrategyCapabilities(t *testing.T) {
	staticExt := tunerTestNewExtension(t, "static-tuner", "static_src", []string{"acme-static"}, false, "normal", "")
	if _, ok := staticExt.Strategy().(tuning.ExternalTuneStrategy); !ok {
		t.Fatal("static strategy must implement tuning.ExternalTuneStrategy")
	}
	if _, ok := staticExt.Strategy().(tuning.AdaptiveTuneStrategy); ok {
		t.Fatal("non-adaptive strategy must NOT implement tuning.AdaptiveTuneStrategy")
	}

	adaptiveExt := tunerTestNewExtension(t, "adaptive-tuner", "adaptive_src", []string{"acme-adaptive"}, true, "adaptive", "")
	if _, ok := adaptiveExt.Strategy().(tuning.ExternalTuneStrategy); !ok {
		t.Fatal("adaptive strategy must implement tuning.ExternalTuneStrategy")
	}
	if _, ok := adaptiveExt.Strategy().(tuning.AdaptiveTuneStrategy); !ok {
		t.Fatal("adaptive strategy must implement tuning.AdaptiveTuneStrategy")
	}
}

func TestTunerExtensionCheck(t *testing.T) {
	okExt := tunerTestNewExtension(t, "check-ok", "check_src", []string{"acme-check"}, false, "normal", "")
	if err := okExt.Check(context.Background()); err != nil {
		t.Fatalf("Check(ok) failed: %v", err)
	}
	mismatchExt := tunerTestNewExtension(t, "check-mismatch", "check_src", []string{"acme-check"}, false, "id_mismatch", "")
	if err := mismatchExt.Check(context.Background()); err == nil || !strings.Contains(err.Error(), "id mismatch") {
		t.Fatalf("expected id mismatch error, got %v", err)
	}
	rpcErrExt := tunerTestNewExtension(t, "check-rpc-err", "check_src", []string{"acme-check"}, false, "rpc_error", "")
	var rpcErr *RPCError
	if err := rpcErrExt.Check(context.Background()); !errors.As(err, &rpcErr) || rpcErr.Code != -32001 {
		t.Fatalf("expected wrapped *RPCError(-32001), got %v", err)
	}
	hangExt := tunerTestNewExtension(t, "check-hang", "check_src", []string{"acme-check"}, false, "hang", "")
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if err := hangExt.Check(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
}

func TestTunerExtensionEndToEndStatic(t *testing.T) {
	t.Cleanup(func() { tuning.SetExternalTuneStrategies(nil) })

	logPath := filepath.Join(t.TempDir(), "calls.log")
	ext := tunerTestNewExtension(t, "acme-static-ext", "acme_static_v1", []string{"acme-static-eng"}, false, "blank_source", logPath)
	if errs := tuning.SetExternalTuneStrategies([]tuning.ExternalTuneStrategy{ext.Strategy()}); len(errs) != 0 {
		t.Fatalf("SetExternalTuneStrategies: %v", errs)
	}

	req := tuning.CLITuneRequest{
		Family: "acme-static-eng", ModelPath: "/models/demo-7b.gguf", ServedModel: "demo-7b",
		ContextSize: 8192, Backend: "metal", System: "Darwin",
		Options: tuning.AutoTuneOptions{Mode: "quick", Goal: "speed", Use: "chat"},
	}
	plan, err := tuning.PlanCLITune(context.Background(), req)
	if err != nil {
		t.Fatalf("PlanCLITune failed: %v", err)
	}
	if !plan.Supported || plan.Model != "demo-7b" || plan.Goal != "speed" ||
		plan.RawPlan["family"] != "acme-static-eng" || plan.RawPlan["source"] != "acme_static_v1" ||
		len(plan.Try) != 2 || plan.Try[0].Name != "batch_512" || plan.Try[1].Name != "kv_fp8" {
		t.Fatalf("unexpected plan: %+v", plan)
	}

	clean, err := tuning.SanitizeCLITuneOverlay("acme-static-eng", tuning.AutoTuneOverlay{Args: map[string]any{"--batch": 512}})
	if err != nil || clean.Source != "acme_static_v1" || clean.Args["--batch"] != float64(512) {
		t.Fatalf("unexpected sanitized overlay: %+v err=%v", clean, err)
	}
	if _, err := tuning.SanitizeCLITuneOverlay("acme-static-eng", tuning.AutoTuneOverlay{Args: map[string]any{"--api-key": "secret"}}); err == nil {
		t.Fatal("expected forbidden flag error from sanitize_overlay RPC")
	}

	req.ProbeFn = func(_ context.Context, _ tuning.CLITuneRequest, armName string, armArgs map[string]any, _ int) (tuning.CLITuneProbeResult, error) {
		switch armName {
		case "baseline", "abba_base_1", "abba_base_2":
			return tuning.CLITuneProbeResult{DecodeTokS: 50.0, PeakMemoryMiB: 4096}, nil
		case "batch_512":
			return tuning.CLITuneProbeResult{DecodeTokS: 56.0, PeakMemoryMiB: 4096}, nil
		case "kv_fp8":
			return tuning.CLITuneProbeResult{DecodeTokS: 63.0, PeakMemoryMiB: 3200}, nil
		case "abba_cand_1", "abba_cand_2":
			if armArgs["--kv-dtype"] == "fp8" {
				return tuning.CLITuneProbeResult{DecodeTokS: 63.0, PeakMemoryMiB: 3200}, nil
			}
			return tuning.CLITuneProbeResult{DecodeTokS: 50.0, PeakMemoryMiB: 4096}, nil
		default:
			return tuning.CLITuneProbeResult{}, fmt.Errorf("unexpected arm %q", armName)
		}
	}
	res, err := tuning.RunCLITune(context.Background(), req, nil)
	if err != nil || res.Outcome != "tuned" || res.Overlay.Source != "acme_static_v1" || res.Overlay.Args["--kv-dtype"] != "fp8" {
		t.Fatalf("unexpected RunCLITune result: %+v err=%v", res, err)
	}
	tunerTestAssertCallLog(t, logPath, []string{"plan", "sanitize_overlay", "sanitize_overlay", "plan", "sanitize_overlay"})
}

func TestTunerExtensionEndToEndAdaptive(t *testing.T) {
	t.Cleanup(func() { tuning.SetExternalTuneStrategies(nil) })

	logPath := filepath.Join(t.TempDir(), "adaptive_calls.log")
	ext := tunerTestNewExtension(t, "bayes-ext", "bayes_rpc_v1", []string{"bayes-rpc-eng"}, true, "adaptive", logPath)
	if errs := tuning.SetExternalTuneStrategies([]tuning.ExternalTuneStrategy{ext.Strategy()}); len(errs) != 0 {
		t.Fatalf("SetExternalTuneStrategies: %v", errs)
	}

	res, err := tuning.RunCLITune(context.Background(), tuning.CLITuneRequest{
		Family: "bayes-rpc-eng", ModelPath: "/models/bayes-7b.gguf", ServedModel: "bayes-7b",
		ContextSize: 4096, Backend: "metal", System: "Darwin",
		Options: tuning.AutoTuneOptions{Mode: "quick", Goal: "speed", Use: "chat"},
		ProbeFn: func(_ context.Context, _ tuning.CLITuneRequest, armName string, armArgs map[string]any, _ int) (tuning.CLITuneProbeResult, error) {
			switch armName {
			case "baseline", "abba_base_1", "abba_base_2":
				return tuning.CLITuneProbeResult{DecodeTokS: 40.0, PeakMemoryMiB: 2048}, nil
			case "iter_1":
				if armArgs["--threads"] != float64(4) {
					return tuning.CLITuneProbeResult{}, fmt.Errorf("unexpected iter_1 args: %+v", armArgs)
				}
				return tuning.CLITuneProbeResult{}, errors.New("probe boom")
			case "iter_2":
				if armArgs["--threads"] != float64(8) {
					return tuning.CLITuneProbeResult{}, fmt.Errorf("unexpected iter_2 args: %+v", armArgs)
				}
				return tuning.CLITuneProbeResult{DecodeTokS: 54.0, PeakMemoryMiB: 2048}, nil
			case "abba_cand_1", "abba_cand_2":
				if armArgs["--threads"] == float64(8) {
					return tuning.CLITuneProbeResult{DecodeTokS: 54.0, PeakMemoryMiB: 2048}, nil
				}
				return tuning.CLITuneProbeResult{DecodeTokS: 40.0, PeakMemoryMiB: 2048}, nil
			default:
				return tuning.CLITuneProbeResult{}, fmt.Errorf("unexpected arm %q", armName)
			}
		},
	}, nil)
	if err != nil || res.Outcome != "tuned" || res.Overlay.Source != "bayes_rpc_v1" || res.Overlay.Args["--threads"] != float64(8) {
		t.Fatalf("unexpected adaptive RunCLITune result: %+v err=%v", res, err)
	}
	tunerTestAssertCallLog(t, logPath, []string{"plan", "suggest_next_arm", "suggest_next_arm", "suggest_next_arm", "sanitize_overlay"})
}

func TestTunerExtensionSanitizeTimeoutAndNullArm(t *testing.T) {
	orig := tunerSanitizeTimeout
	tunerSanitizeTimeout = 150 * time.Millisecond
	t.Cleanup(func() { tunerSanitizeTimeout = orig })

	hangExt := tunerTestNewExtension(t, "hang-sanitize", "hang_src", []string{"acme-hang"}, false, "hang", "")
	if _, err := hangExt.SanitizeOverlay(tuning.AutoTuneOverlay{Args: map[string]any{"--k": 1}}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded on hanging sanitize_overlay, got %v", err)
	}

	nullArmExt := tunerTestNewExtension(t, "null-arm", "null_src", []string{"acme-null"}, true, "null_arm", "")
	adaptive, ok := nullArmExt.Strategy().(tuning.AdaptiveTuneStrategy)
	if !ok {
		t.Fatal("expected AdaptiveTuneStrategy")
	}
	if arm, more, err := adaptive.SuggestNextArm(context.Background(), tuning.CLITuneRequest{Family: "acme-null"}, nil); err != nil || more || arm != nil {
		t.Fatalf("expected (nil, false, nil) on null arm, got (%+v, %v, %v)", arm, more, err)
	}
}
