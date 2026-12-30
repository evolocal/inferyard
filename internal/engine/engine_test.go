package engine

import (
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
)

func TestBuiltinDriversConformance(t *testing.T) {
	drivers := All()
	wantIDs := []string{"llama-cpp", "mlx-lm", "ninfer", "omlx", "polystrata", "splash", "strata", "vllm"}
	if got := IDs(); !slices.Equal(got, wantIDs) {
		t.Fatalf("IDs() = %v, want %v", got, wantIDs)
	}
	if len(drivers) != len(wantIDs) {
		t.Fatalf("All() count = %d, want %d", len(drivers), len(wantIDs))
	}

	seenIDs := map[string]bool{}
	seenAliases := map[string]string{}
	seenEnvRoots := map[string]string{}

	for _, drv := range drivers {
		id := drv.ID()
		t.Run(id, func(t *testing.T) {
			if err := ValidateDriver(drv); err != nil {
				t.Fatalf("ValidateDriver(%q) failed: %v", id, err)
			}
			if seenIDs[id] {
				t.Fatalf("duplicate canonical driver ID %q", id)
			}
			seenIDs[id] = true

			if !Has(id) || !Has(NormalizeID(" " + id + " ")) {
				t.Fatalf("Has(%q) = false", id)
			}
			for _, alias := range drv.Aliases() {
				if prev, dup := seenAliases[alias]; dup {
					t.Fatalf("alias %q claimed by both %q and %q", alias, prev, id)
				}
				seenAliases[alias] = id
				if Has(alias) {
					t.Fatalf("Has must match canonical IDs only, not alias %q", alias)
				}
				if got, ok := Lookup(alias); !ok || got.ID() != id {
					t.Fatalf("Lookup(%q) = (%v, %v), want %q", alias, got, ok, id)
				}
			}

			meta := drv.Meta()
			if meta.EnvRootVar != "" {
				if prev, dup := seenEnvRoots[meta.EnvRootVar]; dup {
					t.Fatalf("EnvRootVar %q shared between %q and %q", meta.EnvRootVar, prev, id)
				}
				seenEnvRoots[meta.EnvRootVar] = id
			}

			parser, ok := drv.(StartupEvidenceParser)
			if !ok {
				t.Fatalf("driver %q must implement StartupEvidenceParser", id)
			}
			builder, ok := drv.(LaunchArgBuilder)
			if !ok {
				t.Fatalf("driver %q must implement LaunchArgBuilder", id)
			}
			updater, ok := drv.(UpdateStrategyProvider)
			if !ok {
				t.Fatalf("driver %q must implement UpdateStrategyProvider", id)
			}
			tuner, ok := drv.(TuningSpecProvider)
			if !ok {
				t.Fatalf("driver %q must implement TuningSpecProvider", id)
			}
			detector, ok := drv.(DetectionSpecProvider)
			if !ok {
				t.Fatalf("driver %q must implement DetectionSpecProvider", id)
			}
			if _, ok := drv.(HardwareSpecProvider); !ok {
				t.Fatalf("driver %q must implement HardwareSpecProvider", id)
			}
			det := detector.DetectionSpec()
			if len(det.CommandPreviewPrefix) == 0 {
				t.Fatalf("driver %q DetectionSpec.CommandPreviewPrefix must be non-empty", id)
			}
			if meta.CatalogSortOrder <= 0 {
				t.Fatalf("driver %q Meta.CatalogSortOrder must be > 0", id)
			}

			upd := updater.UpdateSpec()
			if upd.Strategy == "" || len(upd.UpgradePlatforms) == 0 || (len(upd.GitHubRepos) == 0 && upd.PyPIPackage == "") {
				t.Fatalf("driver %q UpdateSpec incomplete: %+v", id, upd)
			}
			tuning := tuner.TuningSpec()
			if tuning.Supported != drv.Capabilities().SupportsParamTuning {
				t.Fatalf("driver %q TuningSpec.Supported (%v) != Capabilities.SupportsParamTuning (%v)",
					id, tuning.Supported, drv.Capabilities().SupportsParamTuning)
			}
			if tuning.Supported && tuning.SectionTitleKey == "" {
				t.Fatalf("driver %q supports param tuning but TuningSpec.SectionTitleKey is empty", id)
			}
			autoSpec, _ := AutoTuneSpecOf(id)
			if autoSpec.Supported != drv.Capabilities().SupportsNativeAutoTune {
				t.Fatalf("driver %q AutoTuneSpec.Supported (%v) != Capabilities.SupportsNativeAutoTune (%v)",
					id, autoSpec.Supported, drv.Capabilities().SupportsNativeAutoTune)
			}
			if autoSpec.Supported && (autoSpec.SourceID == "" || autoSpec.DefaultPresetName == "") {
				t.Fatalf("driver %q AutoTuneSpec missing SourceID or DefaultPresetName: %+v", id, autoSpec)
			}

			assertLaunchAndEvidenceRoundTrip(t, id, drv, builder, parser)
		})
	}
	assertAllDriversPlatformConformance(t, drivers)
}

func assertLaunchAndEvidenceRoundTrip(
	t *testing.T,
	id string,
	drv Driver,
	builder LaunchArgBuilder,
	parser StartupEvidenceParser,
) {
	t.Helper()
	tmpDir := t.TempDir()
	cfgPath := ""
	if drv.Capabilities().RequiresRuntimeConfig {
		cfgPath = filepath.Join(tmpDir, "strata-model.json")
		raw := `{"exe":"/opt/bin/strata","args":["--max-context","16384","--parallel","2"],"backend":"metal","context":16384}`
		if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	req := LaunchArgRequest{
		Executable:       "/opt/engines/" + id + "/bin/server",
		WorkingDirectory: tmpDir,
		ModelPath:        filepath.Join(tmpDir, "model.gguf"),
		ServedModel:      "test-model",
		ContextSize:      16384,
		NetworkArgs:      []string{"--host", "127.0.0.1", "--port", "48857"},
		System:           "Darwin",
		Backend:          "metal",
		Standalone:       true,
		RuntimeConfig:    cfgPath,
		ServerScriptPath: filepath.Join(tmpDir, "serve", "server.py"),
	}
	args, err := builder.BuildLaunchArgs(req)
	if err != nil {
		t.Fatalf("driver %q BuildLaunchArgs(standalone) error: %v", id, err)
	}
	if !slices.Contains(args, "--host") || !slices.Contains(args, "48857") {
		t.Fatalf("driver %q BuildLaunchArgs missing network args: %v", id, args)
	}

	requested := parser.ExtractRequestedParams(RequestedParamsInput{
		EngineConfig: map[string]any{"family": id, "polystrata_config_path": cfgPath},
		Args:         args,
		ExpectedCtx:  16384,
		HasCtx:       true,
	})
	if id != "omlx" && requested["context_size"] != "16384" {
		t.Fatalf("driver %q ExtractRequestedParams context_size = %q, want 16384 (all=%+v)", id, requested["context_size"], requested)
	}
	if got := parser.ExtractHTTPObservedParams(HTTPObservedInput{}); got == nil {
		t.Fatalf("driver %q ExtractHTTPObservedParams returned nil", id)
	}
	if got := parser.ExtractLogObservedParams(LogObservedInput{}); got == nil {
		t.Fatalf("driver %q ExtractLogObservedParams returned nil", id)
	}
}

func TestStrataAndPolystrataIndependenceAndCapabilities(t *testing.T) {
	strataDrv, ok1 := Lookup("strata")
	polyDrv, ok2 := Lookup("polystrata")
	if !ok1 || !ok2 {
		t.Fatalf("expected both strata and polystrata: strata=%v polystrata=%v", ok1, ok2)
	}
	sm, pm := strataDrv.Meta(), polyDrv.Meta()
	if sm.DisplayName == pm.DisplayName || sm.HomepageURL == pm.HomepageURL || sm.ReleasesURL == pm.ReleasesURL {
		t.Fatalf("strata and polystrata metadata must be distinct: %+v vs %+v", sm, pm)
	}
	if sm.EnvRootVar != "STRATA_ROOT" || pm.EnvRootVar != "POLYSTRATA_ROOT" {
		t.Fatalf("unexpected EnvRootVar: strata=%q poly=%q", sm.EnvRootVar, pm.EnvRootVar)
	}
	if slices.Equal(strataDrv.(UpdateStrategyProvider).UpdateSpec().GitHubRepos, polyDrv.(UpdateStrategyProvider).UpdateSpec().GitHubRepos) {
		t.Fatal("strata and polystrata must track separate GitHub repos")
	}
	if _, ok := As[GracefulUnloader](strataDrv); !ok {
		t.Fatal("strata must implement GracefulUnloader")
	}
	if _, ok := As[GracefulUnloader](polyDrv); !ok {
		t.Fatal("polystrata must implement GracefulUnloader")
	}
	if llama, _ := Get("llama-cpp"); llama != nil {
		if _, ok := As[GracefulUnloader](llama); ok {
			t.Fatal("llama-cpp must not implement GracefulUnloader")
		}
	}
	if !strataDrv.Capabilities().SupportsNativeAutoTune || polyDrv.Capabilities().SupportsNativeAutoTune {
		t.Fatalf("unexpected SupportsNativeAutoTune: strata=%v poly=%v",
			strataDrv.Capabilities().SupportsNativeAutoTune, polyDrv.Capabilities().SupportsNativeAutoTune)
	}
	for _, d := range []Driver{strataDrv, polyDrv} {
		envHook, ok := As[EnvHookProvider](d)
		if !ok {
			t.Fatalf("%s must implement EnvHookProvider", d.ID())
		}
		env := envHook.DefaultLaunchEnv()
		if env["STRATA_NO_PRESET"] != "1" || env["HF_HUB_OFFLINE"] != "1" {
			t.Fatalf("%s DefaultLaunchEnv = %+v, want STRATA_NO_PRESET=1 and offline hub env", d.ID(), env)
		}
		ts := d.(TuningSpecProvider).TuningSpec()
		if ts.Supported || len(ts.KVQuantRules) != 1 || !slices.Equal(ts.KVQuantRules[0].Flags, []string{"--kv"}) {
			t.Fatalf("%s TuningSpec = %+v", d.ID(), ts)
		}
	}

	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "strata-tuned.json")
	cfgJSON := `{
		"exe": "/opt/bin/strata",
		"args": [
			"--max-context", "32768", "--kv", "Q8_0", "--kv-resident", "16", "--prefill", "8192",
			"--spec", "4", "--adapt-every", "8", "--adapt-swaps", "2", "--adapt-decay", "0.9",
			"--adapt-async", "1", "--pcie-frac", "0.75", "--pool-workers", "6", "--hybrid-rows", "12",
			"--host-core", "2", "--kv-grow", "--trim-stage-weights", "--vram-reserve-mib", "768",
			"--expert-cache", "24576"
		],
		"env": {
			"STRATA_CUDA_GRAPHS": "1",
			"OPENAI_API_KEY": "sk-secret",
			"HF_TOKEN": "hf_secret"
		},
		"sampling": {
			"strata_tune": {"draft_len": 4, "fast_path": true}
		},
		"inferyard_tuning": {
			"source": "strata_auto",
			"answer_class": "placement"
		}
	}`
	if err := os.WriteFile(cfgPath, []byte(cfgJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	parser := strataDrv.(StartupEvidenceParser)
	got := parser.ExtractRequestedParams(RequestedParamsInput{
		EngineConfig: map[string]any{"polystrata_config_path": cfgPath},
		Args:         []string{"serve/server.py", "--engine", "strata", "--config", cfgPath},
	})
	want := map[string]string{
		"context_size":          "32768",
		"kv_cache":              "q8_0",
		"kv_resident":           "16",
		"prefill":               "8192",
		"spec":                  "4",
		"adapt_every":           "8",
		"adapt_swaps":           "2",
		"adapt_decay":           "0.9",
		"adapt_async":           "1",
		"pcie_frac":             "0.75",
		"pool_workers":          "6",
		"hybrid_rows":           "12",
		"host_core":             "2",
		"kv_grow":               "on",
		"trim_stage_weights":    "on",
		"vram_reserve_mib":      "768",
		"expert_cache":          "24576",
		"env.STRATA_CUDA_GRAPHS": "1",
		"per_request.draft_len": "4",
		"per_request.fast_path": "true",
		"tuning_source":         "strata_auto",
		"tuning_answer_class":   "placement",
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("ExtractRequestedParams[%q] = %q, want %q (all=%+v)", k, got[k], w, got)
		}
	}
	if _, leaked := got["env.OPENAI_API_KEY"]; leaked {
		t.Fatalf("secret env leaked: %+v", got)
	}
	if _, leaked := got["env.HF_TOKEN"]; leaked {
		t.Fatalf("secret token env leaked: %+v", got)
	}
}

func TestFlagParseAndLoopbackHelpers(t *testing.T) {
	out := map[string]string{}
	extractFlagTable(
		[]string{"-c", "16384", "-fa", "-md=/tmp/models/draft.gguf", "--no-cache"},
		map[string][]string{
			"context_size":    {"-c", "--ctx-size"},
			"flash_attention": {"-fa"},
			"draft_model":     {"-md"},
			"no_cache":        {"--no-cache"},
		},
		map[string]bool{"-fa": true},
		map[string]bool{"--no-cache": true},
		out,
	)
	if out["context_size"] != "16384" || out["flash_attention"] != "on" || out["no_cache"] != "on" {
		t.Fatalf("unexpected extracted flags: %+v", out)
	}
	if got := pathBasename(`C:\models\draft.gguf`); got != "draft.gguf" {
		t.Fatalf("pathBasename = %q, want draft.gguf", got)
	}
	if v, ok := parsePositiveIntString(" 4096 "); !ok || v != "4096" {
		t.Fatalf("parsePositiveIntString failed: %q %v", v, ok)
	}
	re := regexp.MustCompile(`max_ctx=(\d+)`)
	if got := lastSubmatch(re, "max_ctx=1024\nmax_ctx=8192"); got != "8192" {
		t.Fatalf("lastSubmatch = %q, want 8192", got)
	}
	if got := LoopbackEndpoint("http://0.0.0.0:8080/v1"); got != "http://127.0.0.1:8080/v1" {
		t.Fatalf("LoopbackEndpoint = %q", got)
	}
}

func TestParseByteSizeAndAsInt64RejectOverflowAndNonFinite(t *testing.T) {
	for _, raw := range []string{"", "   ", "-1GB", "NaN", "Inf", "1e300TB", "1e20TB", "1e300", "9223372036854775808B"} {
		if b, ok := parseByteSize(raw); ok || b != 0 {
			t.Fatalf("parseByteSize(%q) = (%v, %v), want (0, false)", raw, b, ok)
		}
	}
	for raw, want := range map[string]float64{
		"0B":    0,
		"1024":  1024,
		"16GB":  16 * 1024 * 1024 * 1024,
		"2.5TB": 2.5 * 1024 * 1024 * 1024 * 1024,
	} {
		if b, ok := parseByteSize(raw); !ok || b != want {
			t.Fatalf("parseByteSize(%q) = (%v, %v), want (%v, true)", raw, b, ok, want)
		}
	}

	drv, found := Lookup("omlx")
	if !found {
		t.Fatal("omlx driver missing")
	}
	obs := drv.(StartupEvidenceParser).ExtractHTTPObservedParams(HTTPObservedInput{
		Endpoints: map[string]any{
			"/api/status": map[string]any{
				"available": true,
				"body":      `{"model_memory_max_formatted": "1e300TB"}`,
			},
		},
	})
	if len(obs) != 0 {
		t.Fatalf("omlx ExtractHTTPObservedParams(1e300TB) = %+v, want empty", obs)
	}

	for name, val := range map[string]any{
		"NaN":        math.NaN(),
		"+Inf":       math.Inf(1),
		"-Inf":       math.Inf(-1),
		"MaxInt64F":  float64(math.MaxInt64),
		"Fractional": 12.5,
	} {
		if n, ok := asInt64(val); ok || n != 0 {
			t.Fatalf("asInt64(%s) = (%d, %v), want (0, false)", name, n, ok)
		}
	}
	if n, ok := asInt64(float64(4096)); !ok || n != 4096 {
		t.Fatalf("asInt64(4096.0) = (%d, %v), want (4096, true)", n, ok)
	}
	if n, ok := asInt64(float64(math.MinInt64)); !ok || n != math.MinInt64 {
		t.Fatalf("asInt64(MinInt64) = (%d, %v), want (%d, true)", n, ok, int64(math.MinInt64))
	}
}
