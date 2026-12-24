package engine

import (
	"slices"
	"testing"
)

func TestSplashDriverContractAndManifestExport(t *testing.T) {
	drv, ok := Lookup("splash")
	if !ok {
		t.Fatal("splash driver not registered")
	}
	for _, alias := range []string{"splash-cli", "incoai-splash", "SPLASH"} {
		if CanonicalID(alias) != "splash" {
			t.Fatalf("CanonicalID(%q) = %q, want splash", alias, CanonicalID(alias))
		}
	}
	if fam, ok := InferFamilyFromBinary("/opt/homebrew/bin/splash"); !ok || fam != "splash" {
		t.Fatalf("InferFamilyFromBinary(splash) = (%q, %v)", fam, ok)
	}

	meta := drv.Meta()
	if meta.DisplayName != "Splash" || meta.PrimaryFormat != ModelFormatGGUF ||
		!slices.Equal(meta.ModelFormats, []ModelFormat{ModelFormatGGUF, ModelFormatDirectory}) ||
		meta.CatalogSortOrder != 45 || !meta.SupportsWizard {
		t.Fatalf("unexpected splash Meta: %+v", meta)
	}

	caps := drv.Capabilities()
	if caps.DirectoryModel || caps.RequiresRuntimeConfig || !caps.SupportsLiveQueue ||
		!caps.SupportsFormalBenchmark || !caps.SupportsParamTuning || !caps.SupportsNativeAutoTune || !caps.SupportsWebUI || !caps.OfflineHubEnv {
		t.Fatalf("unexpected splash Capabilities: %+v", caps)
	}

	proto := drv.Protocol()
	if proto.DefaultAdapterID != "local_openai_v1" || proto.Health.Path != "/ready" ||
		proto.Health.StatusEndpoint != "/status" || proto.VersionPath != "/status" ||
		proto.Queue.LoadedGaugeName != "splash_ready" || proto.Reasoning != ReasoningStyleReasoningEffort ||
		proto.TimingContract != "splash.server.timings.v1" || proto.ServeBinaryHint != "splash" {
		t.Fatalf("unexpected splash Protocol: %+v", proto)
	}

	hw, ok := HardwareOf("splash")
	if !ok || !hw.AppleSiliconOnly || hw.MinMacOSVersion != "26.4" || hw.MinAppleSiliconGen != 3 || hw.DefaultBackend != "metal" {
		t.Fatalf("unexpected splash HardwareSpec: %+v ok=%v", hw, ok)
	}

	upd, ok := UpdateSpecOf("splash")
	if !ok || upd.Strategy != UpdateStrategyDirectBinary || upd.VersionTagPrefix != "" || !upd.RequiresInUseGuard ||
		!slices.Equal(upd.GitHubRepos, []string{"incoai/splash"}) || !slices.Equal(upd.UpgradePlatforms, []string{"darwin/arm64"}) {
		t.Fatalf("unexpected splash UpdateSpec: %+v ok=%v", upd, ok)
	}

	tun, ok := TuningSpecOf("splash")
	if !ok || !tun.Supported || tun.SectionTitleKey != "services.params.tuning.splash_title" || len(tun.KVQuantRules) != 1 {
		t.Fatalf("unexpected splash TuningSpec: %+v ok=%v", tun, ok)
	}
	if !slices.Equal(tun.KVQuantRules[0].Flags, []string{"--kv-format"}) || !slices.Contains(tun.KVQuantRules[0].LosslessValues, "bf16") {
		t.Fatalf("unexpected splash KVQuantRule: %+v", tun.KVQuantRules[0])
	}

	autoSpec, ok := AutoTuneSpecOf("splash")
	wantAuto := AutoTuneSpec{
		Supported:               true,
		SourceID:                "splash_auto",
		UsesOverlayConfig:       false,
		SupportsAllowSmallDiffs: true,
		SupportsAllowLossy:      true,
		DefaultPresetName:       "splash-tuned",
	}
	if !ok || autoSpec != wantAuto {
		t.Fatalf("AutoTuneSpecOf(splash) = (%+v, %v), want (%+v, true)", autoSpec, ok, wantAuto)
	}
	if aliasSpec, aliasOK := AutoTuneSpecOf("splash-cli"); !aliasOK || aliasSpec != wantAuto {
		t.Fatalf("AutoTuneSpecOf(splash-cli) = (%+v, %v), want (%+v, true)", aliasSpec, aliasOK, wantAuto)
	}

	// Verify ExportManifest surfaces min_macos_version and min_apple_silicon_gen.
	var splashManifest *DriverManifest
	for _, m := range ExportManifest() {
		if m.ID == "splash" {
			cp := m
			splashManifest = &cp
			break
		}
	}
	if splashManifest == nil {
		t.Fatal("splash missing from ExportManifest()")
	}
	if splashManifest.MinMacOSVersion != "26.4" || splashManifest.MinAppleSiliconGen != 3 {
		t.Fatalf("ExportManifest hardware gates = (%q, %d), want (26.4, 3)",
			splashManifest.MinMacOSVersion, splashManifest.MinAppleSiliconGen)
	}
}

func TestSplashBuildLaunchArgsRepoIDSanitizationAndFormalFlags(t *testing.T) {
	builder, ok := drvAsLaunchArgBuilder("splash")
	if !ok {
		t.Fatal("splash does not implement LaunchArgBuilder")
	}

	// 1. Valid HF-style owner/repo:variant — passed directly without alias flags.
	args, err := builder.BuildLaunchArgs(LaunchArgRequest{
		ModelPath:   "/models/qwen3-8b.gguf",
		ServedModel: "Qwen/Qwen3-8B:Q4_K_M",
		ContextSize: 16384,
		NetworkArgs: []string{"--host", "127.0.0.1", "--port", "8080"},
		Standalone:  true,
	})
	if err != nil {
		t.Fatalf("BuildLaunchArgs(valid repo id): %v", err)
	}
	wantValid := []string{
		"serve", "--model", "Qwen/Qwen3-8B:Q4_K_M", "--model-dir", "/models/qwen3-8b.gguf",
		"--max-context", "16384", "--host", "127.0.0.1", "--port", "8080",
	}
	if !slices.Equal(args, wantValid) {
		t.Fatalf("BuildLaunchArgs(valid) = %v, want %v", args, wantValid)
	}

	// 2. Non-slash served_model (formal mode) — wrapped in local/<sanitized> + alias flags + formal flags.
	argsFormal, err := builder.BuildLaunchArgs(LaunchArgRequest{
		ModelPath:   "/models/mlx/smollm2",
		ServedModel: "smollm2-gate",
		ContextSize: 8192,
		NetworkArgs: []string{"--host", "127.0.0.1", "--port", "48857"},
		Standalone:  false,
	})
	if err != nil {
		t.Fatalf("BuildLaunchArgs(formal): %v", err)
	}
	wantFormal := []string{
		"serve", "--model", "local/smollm2-gate", "--model-dir", "/models/mlx/smollm2",
		"--served-model-name", "smollm2-gate", "--announce-served-name",
		"--max-context", "8192", "--no-webui", "--max-concurrent-requests", "1",
		"--host", "127.0.0.1", "--port", "48857",
	}
	if !slices.Equal(argsFormal, wantFormal) {
		t.Fatalf("BuildLaunchArgs(formal) = %v, want %v", argsFormal, wantFormal)
	}

	// 3. Pathological names containing "--", "..", ".git", or spaces must produce valid Splash REPO_IDs.
	for _, raw := range []string{"qwen4--35b..a3b.git", "owner/bad--repo", "owner/repo.git", "my model (Q4)", "a/b/c", "..."} {
		modelID, needAlias := resolveSplashModelArgs(raw)
		if !needAlias || !isValidSplashModelID(modelID) {
			t.Fatalf("resolveSplashModelArgs(%q) = (%q, %v), want valid sanitized repo ID with alias", raw, modelID, needAlias)
		}
	}

	// 4. GGUF names with whitespace or URL delimiters must use a Splash-valid alias.
	argsSpaced, err := builder.BuildLaunchArgs(LaunchArgRequest{
		ModelPath:   "/models/Qwen4-35B-A3B-GSQ-RCO-Q2_K_XL.gguf",
		ServedModel: "Qwen4 35B A3B GSQ-RCO",
		ContextSize: 8192,
		NetworkArgs: []string{"--host", "127.0.0.1", "--port", "8000"},
		Standalone:  true,
	})
	if err != nil {
		t.Fatalf("BuildLaunchArgs(spaced): %v", err)
	}
	wantSpaced := []string{
		"serve", "--model", "local/Qwen4-35B-A3B-GSQ-RCO",
		"--model-dir", "/models/Qwen4-35B-A3B-GSQ-RCO-Q2_K_XL.gguf",
		"--served-model-name", "Qwen4-35B-A3B-GSQ-RCO", "--announce-served-name",
		"--max-context", "8192", "--host", "127.0.0.1", "--port", "8000",
	}
	if !slices.Equal(argsSpaced, wantSpaced) {
		t.Fatalf("BuildLaunchArgs(spaced) = %v, want %v", argsSpaced, wantSpaced)
	}

	argsDelimited, err := builder.BuildLaunchArgs(LaunchArgRequest{
		ModelPath:   "/models/demo.gguf",
		ServedModel: "Qwen4 35B\\A3B%GSQ?RCO#Q2",
		ContextSize: 4096,
		Standalone:  true,
	})
	if err != nil {
		t.Fatalf("BuildLaunchArgs(delimited): %v", err)
	}
	wantDelimited := []string{
		"serve", "--model", "local/Qwen4-35B-A3B-GSQ-RCO-Q2",
		"--model-dir", "/models/demo.gguf",
		"--served-model-name", "Qwen4-35B-A3B-GSQ-RCO-Q2", "--announce-served-name",
		"--max-context", "4096",
	}
	if !slices.Equal(argsDelimited, wantDelimited) {
		t.Fatalf("BuildLaunchArgs(delimited) = %v, want %v", argsDelimited, wantDelimited)
	}

	// 5. Valid aliases stay unchanged; invalid ones are sanitized per Splash's parser contract.
	for _, tc := range []struct{ raw, want string }{
		{"smollm2-gate", "smollm2-gate"},
		{"Qwen3-8B-Q4_K_M", "Qwen3-8B-Q4_K_M"},
		{"org/custom-qwen", "org/custom-qwen"},
		{"Qwen4 35B A3B GSQ-RCO", "Qwen4-35B-A3B-GSQ-RCO"},
		{"Qwen4\t35B\\A3B%GSQ?RCO#Q2", "Qwen4-35B-A3B-GSQ-RCO-Q2"},
		{"#Qwen4 35B", "-Qwen4-35B"},
		{"-Qwen4-35B", "-Qwen4-35B"},
		{"a//b", "a/b"},
		{"a/../b", "a/b"},
		{" / ", "model"},
	} {
		got := SanitizeSplashServedModelName(tc.raw)
		if got != tc.want || !isValidSplashServedModelName(got) {
			t.Fatalf("SanitizeSplashServedModelName(%q) = %q (valid=%v), want %q", tc.raw, got, isValidSplashServedModelName(got), tc.want)
		}
	}

	// 6. Aliases starting with '-' use the attached flag form so argparse cannot treat them as options.
	argsLeadingDelimiter, err := builder.BuildLaunchArgs(LaunchArgRequest{
		ModelPath:   "/models/Qwen4.gguf",
		ServedModel: "#Qwen4 35B",
		ContextSize: 8192,
		Standalone:  true,
	})
	if err != nil {
		t.Fatalf("BuildLaunchArgs(leading delimiter): %v", err)
	}
	wantLeadingDelimiter := []string{
		"serve", "--model", "local/Qwen4-35B", "--model-dir", "/models/Qwen4.gguf",
		"--served-model-name=-Qwen4-35B", "--announce-served-name", "--max-context", "8192",
	}
	if !slices.Equal(argsLeadingDelimiter, wantLeadingDelimiter) {
		t.Fatalf("BuildLaunchArgs(leading delimiter) = %v, want %v", argsLeadingDelimiter, wantLeadingDelimiter)
	}
	if got := SplashServedModelNameArgs("-Qwen4-35B"); !slices.Equal(got, []string{"--served-model-name=-Qwen4-35B"}) {
		t.Fatalf("SplashServedModelNameArgs(-Qwen4-35B) = %v", got)
	}
	if got := SplashServedModelNameArgs("Qwen3-8B-Q4_K_M"); !slices.Equal(got, []string{"--served-model-name", "Qwen3-8B-Q4_K_M"}) {
		t.Fatalf("SplashServedModelNameArgs(Qwen3-8B-Q4_K_M) = %v", got)
	}
}

func drvAsLaunchArgBuilder(id string) (LaunchArgBuilder, bool) {
	drv, ok := Lookup(id)
	if !ok {
		return nil, false
	}
	b, ok := drv.(LaunchArgBuilder)
	return b, ok
}

func TestSplashStartupEvidenceParsing(t *testing.T) {
	drv, ok := Lookup("splash")
	if !ok {
		t.Fatal("splash not found")
	}
	parser, ok := drv.(StartupEvidenceParser)
	if !ok {
		t.Fatal("splash does not implement StartupEvidenceParser")
	}

	// 1. Requested CLI params.
	req := parser.ExtractRequestedParams(RequestedParamsInput{
		Args: []string{
			"serve", "--model", "local/qwen", "--model-dir", "/models/qwen.gguf",
			"--max-context", "32768",
			"--max-memory", "24g",
			"--kv-format", "Q8_0",
			"--state-format", "BF16",
			"--cached-states", "4",
			"--activations", "FP16",
			"--weights", "AUTO",
			"--verify-rows", "16",
			"--max-concurrent-requests", "2",
			"--disable-ane",
			"--language-only",
			"--draft-model", "/models/dflash2-draft.gguf",
			"--mmproj", "/models/mmproj-f16.gguf",
			"--reasoning-effort", "HIGH",
			"--default-reasoning-effort", "MEDIUM",
			"--gpu-share", "0.8",
			"--idle-release", "300",
			"--max-cache-disk", "8g",
			"--persistent-cache",
			"--ple-memory", "2g",
			"--expert-memory", "6g",
		},
		ExpectedCtx: 16384,
		HasCtx:      true,
	})
	wantReq := map[string]string{
		"context_size":             "32768",
		"max_memory":               "24g",
		"kv_format":                "q8_0",
		"state_format":             "bf16",
		"cached_states":            "4",
		"activations":              "fp16",
		"weights":                  "auto",
		"verify_rows":              "16",
		"max_concurrent_requests":  "2",
		"disable_ane":              "on",
		"language_only":            "on",
		"draft_model":              "dflash2-draft.gguf",
		"mmproj":                   "mmproj-f16.gguf",
		"reasoning_effort":         "high",
		"default_reasoning_effort": "medium",
		"gpu_share":                "0.8",
		"idle_release":             "300",
		"max_cache_disk":           "8g",
		"persistent_cache":         "on",
		"ple_memory":               "2g",
		"expert_memory":            "6g",
	}
	for k, want := range wantReq {
		if got := req[k]; got != want {
			t.Errorf("ExtractRequestedParams[%q] = %q, want %q", k, got, want)
		}
	}

	// 2. HTTP /status observed params.
	statusJSON := []byte(`{
		"ready": true,
		"schema_version": 1,
		"capabilities": {"max_context_tokens": 32768},
		"identity": {
			"kv": {"format": "BF16"},
			"cache": {"cached_states": 4, "activations": "FP16"}
		},
		"memory_plan": {"budget": {"concurrent_requests": 2}}
	}`)
	httpObs := parser.ExtractHTTPObservedParams(HTTPObservedInput{
		Endpoints: map[string]any{
			"/status": map[string]any{
				"available": true,
				"body":      string(statusJSON),
			},
		},
	})
	for k, want := range map[string]string{
		"context_size":            "32768",
		"kv_format":               "bf16",
		"cached_states":           "4",
		"activations":             "fp16",
		"max_concurrent_requests": "2",
	} {
		got, ok := httpObs[k]
		if !ok || got.Value != want || got.Source != "http_status" {
			t.Errorf("ExtractHTTPObservedParams[%q] = %+v, want {%q, http_status}", k, got, want)
		}
	}

	// 3. Log observed params (uses last matching Runtime precision line).
	logObs := parser.ExtractLogObservedParams(LogObservedInput{
		RawLog: "info: Runtime precision on GPU family Apple9: activations=bf16 kv=q8_0 state=fp16 weights=original verify_rows=8\n" +
			"info: Runtime precision on GPU family Apple9: activations=fp16 kv_format=bf16 state_format=bf16 weights=auto verify_rows=16\n",
	})
	for k, want := range map[string]string{
		"activations":  "fp16",
		"kv_format":    "bf16",
		"state_format": "bf16",
		"weights":      "auto",
		"verify_rows":  "16",
	} {
		got, ok := logObs[k]
		if !ok || got.Value != want || got.Source != "startup_log" {
			t.Errorf("ExtractLogObservedParams[%q] = %+v, want {%q, startup_log}", k, got, want)
		}
	}

	// 4. Real Splash 1.9.1 space-separated Runtime precision startup log line (Apple M5 Pro).
	realSplashLine := "18:31:11 Runtime precision on GPU family 10 with 16 cores: weights original, as their files store them (--weights), KV cache int8 (--kv-format), cached states int8 (--cached-states), activations bf16 (--activations).\n"
	realObs := parser.ExtractLogObservedParams(LogObservedInput{RawLog: realSplashLine})
	wantReal := map[string]string{
		"weights":       "original",
		"kv_format":     "int8",
		"cached_states": "int8",
		"activations":   "bf16",
	}
	if len(realObs) != len(wantReal) {
		t.Fatalf("ExtractLogObservedParams(real Splash 1.9.1) returned %d keys (%+v), want %d", len(realObs), realObs, len(wantReal))
	}
	for k, want := range wantReal {
		got, ok := realObs[k]
		if !ok || got.Value != want || got.Source != "startup_log" {
			t.Errorf("ExtractLogObservedParams(real Splash 1.9.1)[%q] = %+v, want {%q, startup_log}", k, got, want)
		}
	}

	// 5. Colon-separated key: val format and trailing period handling.
	colonObs := parser.ExtractLogObservedParams(LogObservedInput{
		RawLog: "info: Runtime precision on GPU family 10: weights: original, kv_format: int8, cached_states: int8, state_format: fp16, activations: bf16, verify_rows: 16.\n",
	})
	for k, want := range map[string]string{
		"weights":       "original",
		"kv_format":     "int8",
		"cached_states": "int8",
		"state_format":  "fp16",
		"activations":   "bf16",
		"verify_rows":   "16",
	} {
		got, ok := colonObs[k]
		if !ok || got.Value != want || got.Source != "startup_log" {
			t.Errorf("ExtractLogObservedParams(colon)[%q] = %+v, want {%q, startup_log}", k, got, want)
		}
	}
}

func TestDarwinHardwareGateHelpers(t *testing.T) {
	if cmp, ok := CompareDotVersion("26.4", "26.4.0"); !ok || cmp != 0 {
		t.Fatalf("CompareDotVersion(26.4, 26.4.0) = (%d, %v)", cmp, ok)
	}
	if cmp, ok := CompareDotVersion("26.3.9", "26.4"); !ok || cmp >= 0 {
		t.Fatalf("CompareDotVersion(26.3.9, 26.4) = (%d, %v)", cmp, ok)
	}
	if cmp, ok := CompareDotVersion("27.2.1", "26.4"); !ok || cmp <= 0 {
		t.Fatalf("CompareDotVersion(27.2.1, 26.4) = (%d, %v)", cmp, ok)
	}
	for _, tc := range []struct {
		brand string
		gen   int
		ok    bool
	}{
		{"Apple M1 Max", 1, true},
		{"Apple M2", 2, true},
		{"Apple M3 Ultra", 3, true},
		{"Apple M5 Pro", 5, true},
		{"Intel Core i9", 0, false},
		{"", 0, false},
	} {
		if gen, ok := ParseAppleSiliconGen(tc.brand); gen != tc.gen || ok != tc.ok {
			t.Errorf("ParseAppleSiliconGen(%q) = (%d, %v), want (%d, %v)", tc.brand, gen, ok, tc.gen, tc.ok)
		}
	}

	spec, _ := HardwareOf("splash")
	for _, tc := range []struct {
		osVer, brand string
		strict       bool
		wantReason   string
	}{
		{"26.4", "Apple M3", true, ""},
		{"27.2.1", "Apple M5 Pro", true, ""},
		{"26.4", "Apple M2 Max", true, "apple_silicon_gen_unsupported"},
		{"26.4", "Apple M1", false, "apple_silicon_gen_unsupported"},
		{"26.3", "Apple M3 Max", true, "macos_version_unsupported"},
		{"15.4", "Apple M4", false, "macos_version_unsupported"},
		{"", "", false, ""},
		{"", "", true, "apple_silicon_gen_unsupported"},
	} {
		reason, _ := spec.DarwinHardwareIncompatReason(tc.osVer, tc.brand, tc.strict)
		if reason != tc.wantReason {
			t.Errorf("DarwinHardwareIncompatReason(%q, %q, %v) = %q, want %q",
				tc.osVer, tc.brand, tc.strict, reason, tc.wantReason)
		}
	}
}
