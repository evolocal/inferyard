package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/adapters"
	"inferyard/internal/analysis"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
)

func mutatePrismStartupArgs(t *testing.T, cfgPath string, extra []string) {
	t.Helper()
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		t.Fatal(err)
	}
	cfg := parsed.(map[string]any)
	eng := asMap(cfg["engine"])
	args, _ := eng["startup_args"].([]any)
	for _, a := range extra {
		args = append(args, a)
	}
	eng["startup_args"] = args
	out, err := canonicaljson.MarshalCompact(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, out, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPrepareServicePrismStartupParametersAndContractIsolation(t *testing.T) {
	if adapters.ObservesBeforeIdle(adapters.PrismAdapterID) {
		t.Fatal("prism_llama_server_v1 must not be added to ObservesBeforeIdle")
	}

	cases := []struct {
		name           string
		logContent     string
		wantVerified   int64
		wantUnverified int64
		wantMismatch   int64
		wantStatusByK  map[string]string
		wantHasLog     bool
	}{
		{
			name: "verified_via_props_and_startup_log",
			logContent: strings.Join([]string{
				"llm_load_tensors: offloaded 0/32 layers to GPU",
				"llama_context: n_ctx = 4096",
				"llama_context: flash_attn = enabled",
				"llama_kv_cache: size = 512.00 MiB, K (q8_0): 256.00 MiB, V (q8_0): 256.00 MiB",
			}, "\n"),
			wantVerified:   6,
			wantUnverified: 0,
			wantMismatch:   0,
			wantHasLog:     true,
			wantStatusByK: map[string]string{
				"context_size":    "verified",
				"parallel":        "verified",
				"gpu_layers":      "verified",
				"flash_attention": "verified",
				"kv_cache_type_k": "verified",
				"kv_cache_type_v": "verified",
			},
		},
		{
			name: "partial_log_keeps_unverified_honest",
			logContent: strings.Join([]string{
				"llm_load_tensors: offloaded 0/32 layers to GPU",
				"llama_context: n_ctx = 4096",
				"llama_kv_cache: type_k = q8_0",
			}, "\n"),
			wantVerified:   4,
			wantUnverified: 2,
			wantMismatch:   0,
			wantHasLog:     true,
			wantStatusByK: map[string]string{
				"context_size":    "verified",
				"parallel":        "verified",
				"gpu_layers":      "verified",
				"kv_cache_type_k": "verified",
				"flash_attention": "unverified",
				"kv_cache_type_v": "unverified",
			},
		},
		{
			name: "mismatched_kv_cache_type_k_detected",
			logContent: strings.Join([]string{
				"llm_load_tensors: offloaded 0/32 layers to GPU",
				"llama_context: n_ctx = 4096",
				"llama_context: flash_attn = enabled",
				"llama_kv_cache: type_k = f16, type_v = q8_0",
			}, "\n"),
			wantVerified:   5,
			wantUnverified: 0,
			wantMismatch:   1,
			wantHasLog:     true,
			wantStatusByK: map[string]string{
				"kv_cache_type_k": "mismatch",
				"kv_cache_type_v": "verified",
				"flash_attention": "verified",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := setupPrismTestEnv(t, 0)
			mutatePrismStartupArgs(t, env.configPath, []string{"-np", "1", "-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0"})
			logPath := filepath.Join(env.dir, "engine.log")
			if err := os.WriteFile(logPath, []byte(tc.logContent), 0o600); err != nil {
				t.Fatal(err)
			}

			res := ExecuteSingleRun(context.Background(), SingleRunOptions{
				ConfigPath:     env.configPath,
				LockPath:       filepath.Join(env.lockDir, hostlock.LockFileName),
				StatePath:      filepath.Join(env.lockDir, hostlock.StateFileName),
				EngineLogPath:  logPath,
				PreflightFn:    env.mockPreflight(),
				SamplerFactory: mockMemorySampler,
				EnvironmentFn:  mockEnvSnapshot,
			})
			if res.ExitCode != 0 || res.Status != "finished" || res.EvidenceDir == nil {
				t.Fatalf("ExecuteSingleRun failed: %+v", res)
			}

			td, err := analysis.ReadTrial(*res.EvidenceDir, analysis.ReadTrialOptions{AllowUnsealed: false})
			if err != nil {
				t.Fatalf("ReadTrial: %v", err)
			}
			// Frozen config must remain unmutated (no synthetic family injected into saved config).
			if _, hasFamily := asMap(td.Config["engine"])["family"]; hasFamily {
				t.Fatalf("saved Prism config must not be mutated with engine.family: %#v", td.Config["engine"])
			}
			// Prism keeps service_properties at post_idle and never fabricates engine_capabilities.
			if props, err := td.Evidence.Observation("service_properties", "post_idle", ""); err != nil || len(props) == 0 {
				t.Fatalf("expected post_idle service_properties, got props=%#v err=%v", props, err)
			}
			if hasCaps, err := td.Evidence.HasObservation("engine_capabilities", "pre_idle", ""); err != nil || hasCaps {
				t.Fatalf("Prism must not observe local engine_capabilities, hasCaps=%v err=%v", hasCaps, err)
			}

			obs, err := td.Evidence.Observation("startup_parameters", "pre_idle", "")
			if err != nil || len(obs) == 0 {
				t.Fatalf("expected pre_idle startup_parameters, got obs=%#v err=%v", obs, err)
			}
			if asString(obs["family"]) != "llama-cpp" || asBool(obs["has_startup_log"]) != tc.wantHasLog {
				t.Fatalf("unexpected startup_parameters header: %#v", obs)
			}
			sum := asMap(obs["summary"])
			gotV, _ := strictInt64(sum["verified_count"])
			gotU, _ := strictInt64(sum["unverified_count"])
			gotM, _ := strictInt64(sum["mismatch_count"])
			if gotV != tc.wantVerified || gotU != tc.wantUnverified || gotM != tc.wantMismatch {
				t.Fatalf("summary counts = (v=%d, u=%d, m=%d), want (%d, %d, %d); params=%#v",
					gotV, gotU, gotM, tc.wantVerified, tc.wantUnverified, tc.wantMismatch, obs["parameters"])
			}
			params := asMap(obs["parameters"])
			for k, wantSt := range tc.wantStatusByK {
				entry := asMap(params[k])
				if asString(entry["status"]) != wantSt {
					t.Fatalf("param %s = %#v, want status=%q", k, entry, wantSt)
				}
			}
		})
	}
}

func TestExecuteBatchRunForwardsEngineLogPathToChildTrials(t *testing.T) {
	env := setupPrismTestEnv(t, 0)
	mutatePrismStartupArgs(t, env.configPath, []string{"-np", "1", "-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0"})

	logPath := filepath.Join(env.dir, "prism-batch.log")
	logText := strings.Join([]string{
		"llm_load_tensors: offloaded 0/32 layers to GPU",
		"llama_context: n_ctx = 4096",
		"llama_context: flash_attn = enabled",
		"llama_kv_cache: type_k = q8_0, type_v = q8_0",
	}, "\n")
	if err := os.WriteFile(logPath, []byte(logText), 0o600); err != nil {
		t.Fatal(err)
	}

	planDir := writeTestBatchPlanFromEnv(t, env, 2, false)

	batchOut := filepath.Join(env.dir, "batch-out")
	res := ExecuteBatchRun(context.Background(), BatchRunOptions{
		PlanDir:        planDir,
		OutputRoot:     batchOut,
		LockPath:       filepath.Join(env.lockDir, hostlock.LockFileName),
		StatePath:      filepath.Join(env.lockDir, hostlock.StateFileName),
		EngineLogPath:  logPath,
		PreflightFn:    env.mockPreflight(),
		SamplerFactory: mockMemorySampler,
		EnvironmentFn:  mockEnvSnapshot,
		ProcessStartTicksFn: func(pid int) (int64, error) {
			if pid == env.pid {
				return env.ticks, nil
			}
			return 0, os.ErrNotExist
		},
	})
	if res.ExitCode != 0 || res.Status != "finished" {
		t.Fatalf("ExecuteBatchRun failed: %+v", res)
	}

	rawRuns, _ := res.Details["runs"].([]string)
	if len(rawRuns) != 2 {
		t.Fatalf("expected 2 sealed child runs, got %d (%#v)", len(rawRuns), res.Details["runs"])
	}
	for i, runDir := range rawRuns {
		ev, err := evidence.LoadTrialEvidence(runDir, evidence.LoadOptions{AllowUnsealed: false})
		if err != nil {
			t.Fatalf("run[%d] LoadTrialEvidence: %v", i, err)
		}
		obs, err := ev.Observation("startup_parameters", "pre_idle", "")
		if err != nil || len(obs) == 0 {
			t.Fatalf("run[%d] missing startup_parameters observation: err=%v", i, err)
		}
		sum := asMap(obs["summary"])
		gotV, _ := strictInt64(sum["verified_count"])
		gotM, _ := strictInt64(sum["mismatch_count"])
		gotU, _ := strictInt64(sum["unverified_count"])
		if gotV != 6 || gotM != 0 || gotU != 0 {
			t.Fatalf("run[%d] startup_parameters counts = (v=%d, u=%d, m=%d), want (6, 0, 0)", i, gotV, gotU, gotM)
		}
	}
}
