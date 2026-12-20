package all_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"inferyard/internal/engine"
	"inferyard/internal/engine/drivers/all"
)

func TestAllDriversConformance(t *testing.T) {
	drivers := all.Drivers()
	wantFamilies := []string{"llama-cpp", "mlx-lm", "vllm", "omlx", "ninfer", "strata", "polystrata"}
	if len(drivers) != len(wantFamilies) {
		t.Fatalf("all.Drivers() count = %d, want %d", len(drivers), len(wantFamilies))
	}

	seenIDs := map[string]bool{}
	seenAliases := map[string]string{}
	seenEnvRoots := map[string]string{}

	for _, drv := range drivers {
		id := drv.ID()
		t.Run(id, func(t *testing.T) {
			if err := engine.ValidateDriver(drv); err != nil {
				t.Fatalf("ValidateDriver(%q) failed: %v", id, err)
			}
			if seenIDs[id] {
				t.Fatalf("duplicate canonical driver ID %q", id)
			}
			seenIDs[id] = true

			for _, alias := range drv.Aliases() {
				if prev, dup := seenAliases[alias]; dup {
					t.Fatalf("alias %q claimed by both %q and %q", alias, prev, id)
				}
				seenAliases[alias] = id
			}

			meta := drv.Meta()
			if meta.EnvRootVar != "" {
				if prev, dup := seenEnvRoots[meta.EnvRootVar]; dup {
					t.Fatalf("EnvRootVar %q shared between %q and %q", meta.EnvRootVar, prev, id)
				}
				seenEnvRoots[meta.EnvRootVar] = id
			}

			parser, ok := drv.(engine.StartupEvidenceParser)
			if !ok {
				t.Fatalf("driver %q must implement engine.StartupEvidenceParser", id)
			}
			builder, ok := drv.(engine.LaunchArgBuilder)
			if !ok {
				t.Fatalf("driver %q must implement engine.LaunchArgBuilder", id)
			}
			updater, ok := drv.(engine.UpdateStrategyProvider)
			if !ok {
				t.Fatalf("driver %q must implement engine.UpdateStrategyProvider", id)
			}
			tuner, ok := drv.(engine.TuningSpecProvider)
			if !ok {
				t.Fatalf("driver %q must implement engine.TuningSpecProvider", id)
			}

			upd := updater.UpdateSpec()
			if upd.Strategy == "" || len(upd.UpgradePlatforms) == 0 {
				t.Fatalf("driver %q UpdateSpec incomplete: %+v", id, upd)
			}
			if len(upd.GitHubRepos) == 0 && upd.PyPIPackage == "" {
				t.Fatalf("driver %q UpdateSpec must declare GitHubRepos or PyPIPackage: %+v", id, upd)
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

	for _, fam := range wantFamilies {
		if !seenIDs[fam] {
			t.Errorf("expected canonical driver %q missing from all.Drivers()", fam)
		}
		if _, ok := engine.Lookup(fam); !ok {
			t.Errorf("engine.Lookup(%q) failed after importing drivers/all", fam)
		}
	}
}

func assertLaunchAndEvidenceRoundTrip(
	t *testing.T,
	id string,
	drv engine.Driver,
	builder engine.LaunchArgBuilder,
	parser engine.StartupEvidenceParser,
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

	req := engine.LaunchArgRequest{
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
	if len(args) == 0 {
		t.Fatalf("driver %q BuildLaunchArgs(standalone) returned empty args", id)
	}
	if !slices.Contains(args, "--host") || !slices.Contains(args, "48857") {
		t.Fatalf("driver %q BuildLaunchArgs missing network args: %v", id, args)
	}

	requested := parser.ExtractRequestedParams(engine.RequestedParamsInput{
		EngineConfig: map[string]any{"family": id, "polystrata_config_path": cfgPath},
		Args:         args,
		ExpectedCtx:  16384,
		HasCtx:       true,
	})
	if requested == nil {
		t.Fatalf("driver %q ExtractRequestedParams returned nil", id)
	}
	if id != "omlx" && requested["context_size"] != "16384" {
		t.Fatalf("driver %q ExtractRequestedParams context_size = %q, want 16384 (all=%+v)", id, requested["context_size"], requested)
	}

	// Nil/empty HTTP & log observation inputs must never panic.
	if got := parser.ExtractHTTPObservedParams(engine.HTTPObservedInput{}); got == nil {
		t.Fatalf("driver %q ExtractHTTPObservedParams returned nil", id)
	}
	if got := parser.ExtractLogObservedParams(engine.LogObservedInput{}); got == nil {
		t.Fatalf("driver %q ExtractLogObservedParams returned nil", id)
	}
}

func TestStrataAndPolystrataDriversAreFullyIndependent(t *testing.T) {
	strataDrv, ok1 := engine.Lookup("strata")
	polyDrv, ok2 := engine.Lookup("polystrata")
	if !ok1 || !ok2 {
		t.Fatalf("expected both strata and polystrata registered: strata=%v polystrata=%v", ok1, ok2)
	}
	if strataDrv.ID() == polyDrv.ID() {
		t.Fatal("strata and polystrata must have distinct IDs")
	}
	sm, pm := strataDrv.Meta(), polyDrv.Meta()
	if sm.DisplayName == pm.DisplayName || sm.HomepageURL == pm.HomepageURL || sm.ReleasesURL == pm.ReleasesURL {
		t.Fatalf("strata and polystrata metadata must be independent: strata=%+v poly=%+v", sm, pm)
	}
	if sm.EnvRootVar != "STRATA_ROOT" || pm.EnvRootVar != "POLYSTRATA_ROOT" {
		t.Fatalf("unexpected EnvRootVar: strata=%q poly=%q", sm.EnvRootVar, pm.EnvRootVar)
	}
	su := strataDrv.(engine.UpdateStrategyProvider).UpdateSpec()
	pu := polyDrv.(engine.UpdateStrategyProvider).UpdateSpec()
	if slices.Equal(su.GitHubRepos, pu.GitHubRepos) {
		t.Fatalf("strata and polystrata must track separate GitHub repos: %v vs %v", su.GitHubRepos, pu.GitHubRepos)
	}
}
