package community

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/modelguard"
	"pgregory.net/rapid"
)

func TestPropLaunchSanitizePathsHostCredsAndTokenizer(t *testing.T) {
	credPrefixes := []string{"sk-", "hf_", "ghp_", "gho_", "sb_publishable_", "sb_secret_", "tskey-"}
	rapid.Check(t, func(t *rapid.T) {
		leaf := rapid.StringMatching(`[a-z][a-z0-9_-]{2,10}`).Draw(t, "leaf")
		relPrefix := rapid.SampledFrom([]string{"./", "../"}).Draw(t, "relPrefix")
		relPath := relPrefix + leaf
		if !looksLikeLocalPath(relPath) {
			t.Fatalf("looksLikeLocalPath(%q) = false, want true", relPath)
		}

		hostIP := fmt.Sprintf("127.0.0.%d", rapid.IntRange(1, 254).Draw(t, "octet"))
		inlineFlag := "--" + rapid.StringMatching(`[a-z]{3,8}`).Filter(func(s string) bool {
			return !isSecretLaunchKey(s)
		}).Draw(t, "inlineFlag")
		cmdIn := []string{"/opt/bin/llama-server", "-h", hostIP, inlineFlag + "=" + relPath, "--flash-attn"}
		cmdOut := SanitizeLaunchCommand(cmdIn)
		for _, tok := range cmdOut {
			if tok == "-h" || tok == hostIP || strings.Contains(tok, relPath) {
				t.Fatalf("SanitizeLaunchCommand leaked host/inline-path in %v", cmdOut)
			}
		}
		if !slices.Contains(cmdOut, "--flash-attn") {
			t.Fatalf("SanitizeLaunchCommand dropped benign flag from %v", cmdOut)
		}
		if credOut := SanitizeLaunchCommand([]string{"/opt/bin/llama-server", "-h", hostIP, "--key=" + relPath, "--flash-attn"}); credOut != nil {
			t.Fatalf("SanitizeLaunchCommand accepted credential inline flag --key: %v", credOut)
		}

		tokEnvKey := rapid.SampledFrom([]string{"TOKENIZER_THREADS", "HF_TOKENIZER_MODE", "FAST_TOKENIZER_CACHE"}).Draw(t, "tokEnvKey")
		if isSecretLaunchKey(tokEnvKey) {
			t.Fatalf("isSecretLaunchKey(%q) = true, want false for TOKENIZER key", tokEnvKey)
		}
		secretKey := rapid.SampledFrom([]string{"HF_TOKEN", "API_KEY", "AUTH_SECRET", "MY_PASSWORD"}).Draw(t, "secretKey")
		if !isSecretLaunchKey(secretKey) {
			t.Fatalf("isSecretLaunchKey(%q) = false, want true", secretKey)
		}

		credKind := rapid.IntRange(0, 2).Draw(t, "credKind")
		var credVal string
		switch credKind {
		case 0:
			credPfx := rapid.SampledFrom(credPrefixes).Draw(t, "credPfx")
			credVal = credPfx + rapid.StringMatching(`[A-Za-z0-9_-]{10,20}`).Draw(t, "credBody")
		case 1:
			credVal = "AKIA" + rapid.StringMatching(`[0-9A-Z]{16}`).Draw(t, "awsBody")
		default:
			credVal = "eyJ" + rapid.StringMatching(`[A-Za-z0-9_-]{6,10}`).Draw(t, "jwt1") + "." +
				rapid.StringMatching(`[A-Za-z0-9_-]{6,10}`).Draw(t, "jwt2") + "." +
				rapid.StringMatching(`[A-Za-z0-9_-]{6,10}`).Draw(t, "jwt3")
		}
		if isSafeLaunchEnvPair("SAFE_OPT", credVal) {
			t.Fatalf("isSafeLaunchEnvPair accepted credential value %q", credVal)
		}
		if _, ok := sanitizeLaunchReqValue(credVal); ok {
			t.Fatalf("sanitizeLaunchReqValue accepted credential value %q", credVal)
		}

		sanCfg := SanitizeLaunchConfig(&LaunchConfig{
			StartupArgs: []string{inlineFlag + "=" + relPath, "--flash-attn", "-h", hostIP},
			Env: map[string]string{
				tokEnvKey:  "4",
				"SAFE_OPT": credVal,
				secretKey:  "plain",
			},
			RequestParams: map[string]any{
				"tokenizer_mode": "auto",
				"extra_val":      credVal,
			},
		})
		if sanCfg == nil {
			t.Fatalf("SanitizeLaunchConfig unexpectedly returned nil")
		}
		if sanCfg.Env[tokEnvKey] != "4" {
			t.Fatalf("TOKENIZER env key %q dropped: %+v", tokEnvKey, sanCfg.Env)
		}
		if _, leaked := sanCfg.Env["SAFE_OPT"]; leaked {
			t.Fatalf("credential env value leaked: %+v", sanCfg.Env)
		}
		if _, leaked := sanCfg.RequestParams["extra_val"]; leaked {
			t.Fatalf("credential request param leaked: %+v", sanCfg.RequestParams)
		}
		if sanCfg.RequestParams["tokenizer_mode"] != "auto" {
			t.Fatalf("tokenizer_mode request param dropped: %+v", sanCfg.RequestParams)
		}
		for _, a := range sanCfg.StartupArgs {
			if a == "-h" || a == hostIP || strings.Contains(a, relPath) {
				t.Fatalf("StartupArgs leaked host or inline relative path: %v", sanCfg.StartupArgs)
			}
		}
	})
}

func TestPropSupabaseHeadersNewAPIKeyNoBearer(t *testing.T) {
	origKey, hadOrig := os.LookupEnv("INFERYARD_SUPABASE_PUBLISHABLE_KEY")
	t.Cleanup(func() {
		if hadOrig {
			_ = os.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", origKey)
		} else {
			_ = os.Unsetenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY")
		}
	})

	rapid.Check(t, func(t *rapid.T) {
		pfx := rapid.SampledFrom([]string{"sb_publishable_", "sb_secret_"}).Draw(t, "newPrefix")
		newKey := pfx + rapid.StringMatching(`[A-Za-z0-9_-]{12,24}`).Draw(t, "newBody")
		_ = os.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", newKey)

		hdrNoTok := supabaseHeaders("", "test-ua", nil)
		if hdrNoTok["apikey"] != newKey {
			t.Fatalf("apikey = %q, want %q", hdrNoTok["apikey"], newKey)
		}
		if auth, exists := hdrNoTok["Authorization"]; exists {
			t.Fatalf("new Supabase API key %q must not emit Authorization header, got %q", newKey, auth)
		}

		userTok := "jwt-" + rapid.StringMatching(`[A-Za-z0-9._-]{10,24}`).Draw(t, "userTok")
		hdrWithTok := supabaseHeaders(userTok, "test-ua", nil)
		if hdrWithTok["Authorization"] != "Bearer "+userTok {
			t.Fatalf("Authorization with user token = %q, want Bearer %s", hdrWithTok["Authorization"], userTok)
		}

		legacyKey := "eyJhbGciOiJIUzI1NiJ9." + rapid.StringMatching(`[A-Za-z0-9_-]{10,20}`).Draw(t, "legacyBody")
		_ = os.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", legacyKey)
		hdrLegacy := supabaseHeaders("", "test-ua", nil)
		if hdrLegacy["Authorization"] != "Bearer "+legacyKey {
			t.Fatalf("legacy key Authorization = %q, want Bearer %s", hdrLegacy["Authorization"], legacyKey)
		}
	})
}

func TestPropCommunityStripDanglingLocalPathFlags(t *testing.T) {
	dropFlags := []string{
		"--serve-record", "-md", "--model-draft", "--draft-model",
		"--ple", "--ple-gguf", "--chat-template", "--chat-template-file",
	}
	rapid.Check(t, func(t *rapid.T) {
		flag := rapid.SampledFrom(dropFlags).Draw(t, "flag")
		useEq := rapid.Bool().Draw(t, "useEq")
		tag := "leak_" + rapid.StringMatching(`[a-z0-9]{4,10}`).Draw(t, "tag")
		pathVal := "/var/tmp/" + tag + ".gguf"

		argv := []string{"/usr/local/bin/llama-server", "--flash-attn"}
		if useEq {
			argv = append(argv, flag+"="+pathVal)
		} else {
			argv = append(argv, flag, pathVal)
		}
		argv = append(argv, "-ngl", "99")

		cmdOut := SanitizeLaunchCommand(argv)
		cfgOut := SanitizeLaunchConfig(&LaunchConfig{Command: argv, StartupArgs: argv[1:]})
		if cfgOut == nil {
			t.Fatalf("SanitizeLaunchConfig returned nil")
		}
		for _, toks := range [][]string{cmdOut, cfgOut.Command, cfgOut.StartupArgs} {
			for _, tok := range toks {
				key, _, _ := strings.Cut(tok, "=")
				if strings.EqualFold(key, flag) || strings.Contains(tok, tag) {
					t.Fatalf("dangling flag %q or value leaked into %v", flag, toks)
				}
			}
			if !slices.Contains(toks, "--flash-attn") {
				t.Fatalf("benign --flash-attn stripped from %v", toks)
			}
		}
	})
}

func TestPropCommunityMemoryOverrideAndSecurityOverride(t *testing.T) {
	t.Cleanup(modelguard.ClearRuntimePolicy)

	rapid.Check(t, func(t *rapid.T) {
		if (&LaunchConfig{MemoryOverride: true}).IsZero() {
			t.Fatalf("LaunchConfig{MemoryOverride: true}.IsZero() = true, want false")
		}
		if !(&LaunchConfig{}).IsZero() {
			t.Fatalf("empty LaunchConfig.IsZero() = false")
		}
		san := SanitizeLaunchConfig(&LaunchConfig{MemoryOverride: true})
		if san == nil || !san.MemoryOverride {
			t.Fatalf("SanitizeLaunchConfig dropped MemoryOverride-only config: %+v", san)
		}
		if SanitizeLaunchConfig(&LaunchConfig{MemoryOverride: false}) != nil {
			t.Fatalf("SanitizeLaunchConfig kept zero MemoryOverride=false config")
		}

		orig := &LaunchConfig{Formal: true}
		applied := applyMemoryOverrideToLaunchConfig(orig, true)
		if orig.MemoryOverride || applied == nil || !applied.MemoryOverride || !applied.Formal {
			t.Fatalf("applyMemoryOverrideToLaunchConfig mutated orig=%+v or failed applied=%+v", orig, applied)
		}
		if unchanged := applyMemoryOverrideToLaunchConfig(orig, false); unchanged != orig || unchanged.MemoryOverride {
			t.Fatalf("applyMemoryOverrideToLaunchConfig(false) altered config: %+v", unchanged)
		}

		nest := rapid.SampledFrom([]string{"top", "model", "config", "candidate", "launch_config", "documents"}).Draw(t, "nest")
		moFlag := rapid.Bool().Draw(t, "moFlag")
		makeNested := func(field string, val any) []byte {
			var doc map[string]any
			switch nest {
			case "top":
				doc = map[string]any{field: val}
			case "documents":
				doc = map[string]any{"documents": map[string]any{"config": map[string]any{"payload": map[string]any{field: val}}}}
			default:
				doc = map[string]any{nest: map[string]any{field: val}}
			}
			raw, _ := json.Marshal(doc)
			return raw
		}
		if got := detectMemoryOverrideFromJSON(makeNested("memory_override", moFlag)); got != moFlag {
			t.Fatalf("detectMemoryOverrideFromJSON(nest=%s, val=%v) = %v", nest, moFlag, got)
		}
		if detectMemoryOverrideFromJSON(makeNested("memory_override", "true")) {
			t.Fatalf("detectMemoryOverrideFromJSON accepted string \"true\"")
		}

		if nest != "launch_config" {
			soFlag := rapid.Bool().Draw(t, "soFlag")
			if got := detectSecurityOverrideFromJSON(makeNested("security_override", soFlag)); got != soFlag {
				t.Fatalf("detectSecurityOverrideFromJSON(nest=%s, val=%v) = %v", nest, soFlag, got)
			}
		}

		if err := validateSubmissionSecurity(SubmissionPayload{SecurityOverride: true}, ""); err == nil || err.Error() != ErrorCodeSecurityOverrideNotAllowed {
			t.Fatalf("validateSubmissionSecurity allowed SecurityOverride=true: err=%v", err)
		}

		owner := rapid.StringMatching(`[A-Za-z][A-Za-z0-9]{2,8}`).Draw(t, "advOwner")
		repo := owner + "/" + rapid.StringMatching(`[A-Za-z][A-Za-z0-9-]{2,10}`).Draw(t, "advRepo")
		advID := "EVO-SEC-COMM-" + rapid.StringMatching(`[0-9]{4}`).Draw(t, "advID")
		pol := modelguard.Policy{
			SchemaVersion: modelguard.PolicySchemaVersion,
			Definition:    modelguard.PolicyDefinition,
			Advisories: []modelguard.Advisory{{
				ID: advID, Status: "active", Severity: modelguard.VerdictBlock,
				Scope: "repo", Platform: "huggingface", Repo: repo, Summary: "blocked", AddedAt: "2026-12-26",
			}},
		}
		modelguard.SetRuntimePolicy(pol)
		p := SubmissionPayload{ModelSourceRef: "https://huggingface.co/" + repo, ModelPublisher: owner}
		if err := validateSubmissionSecurity(p, ""); err == nil || !strings.Contains(err.Error(), modelguard.ErrorCodeBlocked) {
			t.Fatalf("active block advisory allowed submission: %v", err)
		}
		pol.Advisories[0].Status = "revoked"
		modelguard.SetRuntimePolicy(pol)
		if err := validateSubmissionSecurity(p, ""); err != nil {
			t.Fatalf("revoked advisory blocked submission: %v", err)
		}
		modelguard.ClearRuntimePolicy()
	})
}

func TestPropDeriveHardwareSpecAndTrackURL(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		vram := rapid.SampledFrom([]int{8, 12, 16, 24, 32, 48, 80}).Draw(t, "vram")
		ram := rapid.SampledFrom([]int{32, 64, 96, 128, 192, 256}).Draw(t, "ram")
		nvModel := rapid.SampledFrom([]string{"RTX 4090", "RTX 5090", "RTX 4080 SUPER"}).Draw(t, "nvModel")
		nvLabel := fmt.Sprintf("NVIDIA %s %dGB · %dGB", nvModel, vram, ram)
		nvSpec := DeriveHardwareSpec(nvLabel, "")
		if nvSpec == nil || nvSpec.Vendor != "nvidia" || nvSpec.Accelerator != "gpu" ||
			nvSpec.VRAMGB == nil || *nvSpec.VRAMGB != float64(vram) ||
			nvSpec.RAMGB == nil || *nvSpec.RAMGB != float64(ram) {
			t.Fatalf("DeriveHardwareSpec(%q) = %+v, want nvidia gpu vram=%d ram=%d", nvLabel, nvSpec, vram, ram)
		}

		apuLabel := rapid.SampledFrom([]string{
			fmt.Sprintf("AMD Ryzen AI Max+ 395 %dGB Radeon 8060S", ram),
			fmt.Sprintf("Strix Halo %dGB Radeon", ram),
		}).Draw(t, "apuLabel")
		apuSpec := DeriveHardwareSpec(apuLabel, "")
		if apuSpec == nil || apuSpec.Vendor != "amd" || apuSpec.Accelerator != "unified" || apuSpec.RAMGB == nil || *apuSpec.RAMGB != float64(ram) {
			t.Fatalf("DeriveHardwareSpec(%q) = %+v, want amd unified ram=%d", apuLabel, apuSpec, ram)
		}

		rxModel := rapid.SampledFrom([]string{"RX 9070 XT", "RX 7900 XTX", "RX 6800"}).Draw(t, "rxModel")
		rxLabel := fmt.Sprintf("AMD Radeon %s %dGB · %dGB", rxModel, vram, ram)
		rxSpec := DeriveHardwareSpec(rxLabel, "")
		if rxSpec == nil || rxSpec.Vendor != "amd" || rxSpec.Accelerator != "gpu" ||
			!strings.Contains(rxSpec.ChipFamily, strings.ToUpper(rxModel)) ||
			rxSpec.VRAMGB == nil || *rxSpec.VRAMGB != float64(vram) ||
			rxSpec.RAMGB == nil || *rxSpec.RAMGB != float64(ram) {
			t.Fatalf("DeriveHardwareSpec(%q) = %+v", rxLabel, rxSpec)
		}

		arcModel := rapid.SampledFrom([]string{"Arc B580", "Arc A770"}).Draw(t, "arcModel")
		arcLabel := fmt.Sprintf("Intel %s %dGB · %dGB", arcModel, vram, ram)
		arcSpec := DeriveHardwareSpec(arcLabel, "")
		if arcSpec == nil || arcSpec.Vendor != "intel" || arcSpec.Accelerator != "gpu" ||
			!strings.Contains(arcSpec.ChipFamily, strings.ToUpper(arcModel)) ||
			arcSpec.VRAMGB == nil || *arcSpec.VRAMGB != float64(vram) ||
			arcSpec.RAMGB == nil || *arcSpec.RAMGB != float64(ram) {
			t.Fatalf("DeriveHardwareSpec(%q) = %+v", arcLabel, arcSpec)
		}

		unk := rapid.SampledFrom([]string{"", "unknown", "unknown-hardware"}).Draw(t, "unk")
		if DeriveHardwareSpec(unk, unk) != nil {
			t.Fatalf("DeriveHardwareSpec(%q, %q) != nil", unk, unk)
		}

		suite := rapid.SampledFrom([]string{"zh-core", "zh-vision", "zh-os-ops", "agent-interaction", "zh-svg-pelican", "other"}).Draw(t, "suite")
		hwCls := rapid.SampledFrom([]string{"", "all", "unknown", "Apple M4 Max 64GB", "RTX 5090 32GB"}).Draw(t, "hwCls")
		trackURL := BenchmarksTrackWebURL(suite, hwCls)
		parsed, err := url.Parse(trackURL)
		if err != nil || !strings.HasPrefix(trackURL, WebsiteURL()+"/benchmarks") {
			t.Fatalf("BenchmarksTrackWebURL(%q, %q) = %q err=%v", suite, hwCls, trackURL, err)
		}
		if suite == "zh-svg-pelican" && parsed.RawQuery != "" {
			t.Fatalf("pelican track URL unexpectedly carried query: %q", trackURL)
		}
	})
}

func TestPropLaunchDeepLinkRoundTripAndRejection(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		gpu := rapid.IntRange(-1, 9999).Draw(t, "gpu")
		threads := rapid.IntRange(1, 4096).Draw(t, "threads")
		want := DeepLinkLaunchTarget{
			ArtifactID:  "art-" + rapid.StringMatching(`[a-z0-9-]{3,12}`).Draw(t, "artID"),
			Title:       "Model " + rapid.StringMatching(`[A-Za-z0-9]{3,10}`).Draw(t, "title"),
			Engine:      rapid.SampledFrom([]string{"llama-cpp", "mlx-lm", "vllm", "splash"}).Draw(t, "engine"),
			ContextSize: rapid.Int64Range(1, 10_000_000).Draw(t, "ctx"),
			GPULayers:   &gpu,
			Threads:     &threads,
			ExtraArgs:   []string{"--flash-attn", "--temp", "0.7"},
			Formal:      rapid.Bool().Draw(t, "formal"),
			Env:         map[string]string{"LLAMA_THREADS": "8", "TOKENIZER_MODE": "fast"},
			RequestParams: map[string]any{
				"temperature": 0.6,
				"top_k":       int64(40),
				"stream":      true,
				"mode":        "auto",
			},
			Tuning: &LaunchTuning{
				Source:      rapid.SampledFrom([]string{"strata_auto", "splash_auto", "llama_cpp_auto", "manual"}).Draw(t, "tuneSrc"),
				AnswerClass: rapid.SampledFrom([]string{"exact", "placement", "quality"}).Draw(t, "tuneCls"),
				Mode:        rapid.SampledFrom([]string{"quick", "thorough"}).Draw(t, "tuneMode"),
			},
		}

		raw := BuildLaunchDeepLink(want)
		got, err := ParseLaunchDeepLink(raw)
		if err != nil {
			t.Fatalf("ParseLaunchDeepLink(%q) failed: %v", raw, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("deep-link round-trip mismatch:\n got  %+v\n want %+v", got, want)
		}

		badURL := rapid.SampledFrom([]string{
			"https://launch?artifact_id=a",
			"http://launch?artifact_id=a",
			"https://example.com/launch?artifact_id=a",
			"javascript:alert(1)",
			"inferyard://delete?artifact_id=a",
			"inferyard://launch?engine=llama-cpp",
			"inferyard://launch?artifact_id=a&context_size=0",
			"inferyard://launch?artifact_id=a&context_size=99999999",
			"inferyard://launch?artifact_id=a&gpu_layers=-2",
			"inferyard://launch?artifact_id=a&threads=0",
			"inferyard://launch?artifact_id=a&env=API_KEY=sk-secret123456",
			"inferyard://launch?artifact_id=a&env=SAFE_OPT=hf_secret123456",
			"inferyard://launch?artifact_id=a&tune_source=bogus",
		}).Draw(t, "badURL")
		if _, err := ParseLaunchDeepLink(badURL); err == nil {
			t.Fatalf("ParseLaunchDeepLink accepted invalid URL %q", badURL)
		}
	})
}
