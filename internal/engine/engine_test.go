package engine

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
)

func TestBuiltinDriversConformance(t *testing.T) {
	drivers := All()
	wantIDs := []string{"llama-cpp", "mlx-lm", "ninfer", "omlx", "polystrata", "strata", "vllm"}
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

			assertLaunchAndEvidenceRoundTrip(t, id, drv, builder, parser)
		})
	}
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
