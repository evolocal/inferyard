package preparation

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/tuning"
)

func TestApplyStrataTuneOverlayDeterministicMergeAndRemoval(t *testing.T) {
	gain := 18.4
	base := map[string]any{
		"exe":        "/opt/strata/strata",
		"args":       []any{"--pack", "/data/pack", "--prefill", "4096", "--kv", "f16", "--trim-stage-weights", "--vram-reserve-mib", "512", "--max-context", "16384"},
		"env":        map[string]any{"EXISTING_OPT": "0"},
		"sampling":   map[string]any{"temperature": 0.7},
		"model_name": "Qwen4-35B-A3B",
	}
	overlay := tuning.StrataTuneOverlay{
		Source:      "strata_auto",
		AnswerClass: "placement",
		Mode:        "quick",
		Use:         "chat",
		Goal:        "speed",
		GainPct:     &gain,
		Args: map[string]any{
			"--prefill":            8192,
			"--kv-grow":            true,
			"--trim-stage-weights": false,
			"--vram-reserve-mib":   nil,
			"--adapt-every":        4,
		},
		Env:        map[string]string{"STRATA_CUDA_GRAPHS": "1"},
		PerRequest: map[string]any{"draft_len": 4, "fast_path": true},
	}

	got, err := ApplyStrataTuneOverlay(base, overlay)
	if err != nil {
		t.Fatalf("ApplyStrataTuneOverlay: %v", err)
	}
	args, ok := got["args"].([]string)
	if !ok {
		t.Fatalf("args type = %T, want []string", got["args"])
	}
	wantArgs := []string{"--pack", "/data/pack", "--prefill", "8192", "--kv", "f16", "--max-context", "16384", "--adapt-every", "4", "--kv-grow"}
	if !slices.Equal(args, wantArgs) {
		t.Fatalf("args = %v, want %v", args, wantArgs)
	}
	envMap, _ := got["env"].(map[string]any)
	if envMap["EXISTING_OPT"] != "0" || envMap["STRATA_CUDA_GRAPHS"] != "1" {
		t.Fatalf("unexpected env: %+v", envMap)
	}
	sampling, _ := got["sampling"].(map[string]any)
	st, _ := sampling["strata_tune"].(map[string]any)
	if sampling["temperature"] != 0.7 || st["draft_len"] != int64(4) || st["fast_path"] != true {
		t.Fatalf("unexpected sampling: %+v", sampling)
	}
	prov, _ := got["inferyard_tuning"].(map[string]any)
	if prov["source"] != "strata_auto" || prov["answer_class"] != "placement" || prov["gain_pct"] != 18.4 {
		t.Fatalf("unexpected provenance: %+v", prov)
	}
	// Verify canonicaljson digest compatibility.
	if _, err := canonicaljson.Digest(got, true); err != nil {
		t.Fatalf("canonicaljson.Digest failed: %v", err)
	}
	// Verify secret rejection.
	if _, err := ApplyStrataTuneOverlay(base, tuning.StrataTuneOverlay{Env: map[string]string{"HF_TOKEN": "hf_secret"}}); err == nil {
		t.Fatal("expected secret env to be rejected")
	}
}

func TestWriteTunedStrataConfigAndExtractLaunchArtifacts(t *testing.T) {
	tmp := t.TempDir()
	basePath := writeJSONFixture(t, filepath.Join(tmp, "strata-base.json"), map[string]any{
		"exe": "/opt/strata/strata",
		"args": []string{
			"--pack", "/Users/alice/pack",
			"--native", "/Users/alice/trunk40.gguf",
			"--native-dense-gguf", "/Users/alice/trunk40.gguf",
			"--ple-gguf", "/Users/alice/ple.gguf",
			"--expert-profile", "/Users/alice/prof.bin",
			"--mtp", "/Users/alice/mtp.gguf",
			"--max-context", "32768",
			"--prefill", "4096",
			"--spec", "2",
		},
	})
	gain := 22.5
	outPath := filepath.Join(tmp, "nested", "strata-tuned.json")
	written, err := WriteTunedStrataConfig(context.Background(), basePath, outPath, tuning.StrataTuneOverlay{
		Source:      "strata_auto",
		AnswerClass: "exact",
		Mode:        "thorough",
		GainPct:     &gain,
		Args:        map[string]any{"--kv-grow": true, "--prefill": 8192, "--kv": "q8_0"},
		Env:         map[string]string{"STRATA_CUDA_GRAPHS": "1"},
		PerRequest:  map[string]any{"draft_len": 4},
	})
	if err != nil {
		t.Fatalf("WriteTunedStrataConfig: %v", err)
	}
	raw, err := os.ReadFile(written)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		t.Fatalf("written JSON not strict: %v", err)
	}
	payload := parsed.(map[string]any)
	engineArgs, env, reqParams, tune := ExtractStrataLaunchArtifacts(payload)
	wantArgs := []string{"--prefill", "8192", "--spec", "2", "--kv", "q8_0", "--kv-grow"}
	if !slices.Equal(engineArgs, wantArgs) {
		t.Fatalf("engineArgs = %v, want %v", engineArgs, wantArgs)
	}
	if env["STRATA_CUDA_GRAPHS"] != "1" || reqParams["draft_len"] != int64(4) {
		t.Fatalf("unexpected env/reqParams: env=%+v req=%+v", env, reqParams)
	}
	if tune == nil || tune.Source != "strata_auto" || tune.AnswerClass != "exact" || tune.Mode != "thorough" || *tune.GainPct != 22.5 {
		t.Fatalf("unexpected tune provenance: %+v", tune)
	}

	plainOut, err := WriteTunedStrataConfig(context.Background(), basePath, filepath.Join(tmp, "plain.json"), tuning.StrataTuneOverlay{
		Args: map[string]any{"--prefill": 8192},
	})
	if err != nil {
		t.Fatalf("WriteTunedStrataConfig plain: %v", err)
	}
	plainRaw, err := os.ReadFile(plainOut)
	if err != nil {
		t.Fatal(err)
	}
	plainParsed, err := canonicaljson.ParseStrict(plainRaw)
	if err != nil {
		t.Fatal(err)
	}
	plainArgs, _, _, plainTune := ExtractStrataLaunchArtifacts(plainParsed.(map[string]any))
	if !slices.Contains(plainArgs, "8192") || plainTune != nil {
		t.Fatalf("expected plain overlay to preserve args with nil provenance, got args=%v tune=%+v", plainArgs, plainTune)
	}
}

func TestResolveStrataModelAppliesStrataTuneOverlay(t *testing.T) {
	tmp := t.TempDir()
	strataRoot := filepath.Join(tmp, "strata-v0.2.30")
	strataPy, strataExe, termDir := makeStrataVersionedLayout(t, strataRoot, "Darwin")
	strataRootReal, _ := evidence.ResolvePathStrict(strataRoot)
	strataExeReal, _ := evidence.ResolvePathStrict(strataExe)
	termDirReal, _ := evidence.ResolvePathStrict(termDir)
	inst := map[string]any{
		"family": "strata", "executable": strataPy, "working_directory": strataRootReal,
		"runtime_roots": []string{filepath.Join(strataRootReal, "terminal", "engine"), filepath.Join(termDirReal, "serve")},
		"environment":   map[string]any{},
	}
	packDir := filepath.Join(tmp, "pack-dir")
	writeJSONFixture(t, filepath.Join(packDir, "config.json"), map[string]any{"max_position_embeddings": 16384})
	writeJSONFixture(t, filepath.Join(packDir, "tokenizer_config.json"), map[string]any{"chat_template": "ok"})
	cfgPath := writeJSONFixture(t, filepath.Join(packDir, "strata-model.json"), map[string]any{
		"exe": strataExeReal, "cwd": strataRootReal, "model_name": "Strata-Pack",
		"args": []string{"--pack", packDir, "--max-context", "8192", "--prefill", "4096"},
	})
	outDir := filepath.Join(tmp, "out")
	_ = os.MkdirAll(outDir, 0o755)
	gain := 9.5
	res, err := ResolveStrataModel(PolystrataResolveOptions{
		Installation: inst, ModelInput: cfgPath, OutDir: outDir, System: "Darwin",
		StrataTune: &tuning.StrataTuneOverlay{
			Source:      "strata_auto",
			AnswerClass: "exact",
			GainPct:     &gain,
			Args:        map[string]any{"--kv-grow": true, "--prefill": 8192},
			Env:         map[string]string{"STRATA_CUDA_GRAPHS": "1"},
		},
	})
	if err != nil {
		t.Fatalf("ResolveStrataModel with overlay: %v", err)
	}
	if res.DerivedConfig == nil {
		t.Fatal("expected DerivedConfig when StrataTune overlay is provided")
	}
	if !slices.Contains(res.DerivedConfig["args"].([]string), "--kv-grow") {
		t.Fatalf("missing --kv-grow in derived args: %v", res.DerivedConfig["args"])
	}
	if prov, ok := res.DerivedConfig["inferyard_tuning"].(map[string]any); !ok || prov["source"] != "strata_auto" {
		t.Fatalf("missing inferyard_tuning provenance: %+v", res.DerivedConfig["inferyard_tuning"])
	}
}

func TestStrataProvenanceBaseAndChosenDecodeSpeedRoundTrip(t *testing.T) {
	gain, baseTok, chosenTok := 25.0, 48.25, 60.31
	got, err := ApplyStrataTuneOverlay(map[string]any{
		"exe":  "/opt/strata/strata",
		"args": []any{"--pack", "/data/pack", "--prefill", "4096"},
	}, tuning.StrataTuneOverlay{
		Source:           "strata_auto",
		AnswerClass:      "exact",
		Mode:             "thorough",
		GainPct:          &gain,
		BaseDecodeTokS:   &baseTok,
		ChosenDecodeTokS: &chosenTok,
		Args:             map[string]any{"--kv-grow": true, "--prefill": 8192},
		Env:              map[string]string{"STRATA_CUDA_GRAPHS": "1"},
		PerRequest:       map[string]any{"draft_len": 4},
	})
	if err != nil {
		t.Fatalf("ApplyStrataTuneOverlay: %v", err)
	}
	prov, _ := got["inferyard_tuning"].(map[string]any)
	if prov["base_decode_tok_s"] != baseTok || prov["chosen_decode_tok_s"] != chosenTok {
		t.Fatalf("expected decode speeds in provenance, got %+v", prov)
	}

	_, _, _, parsed := ExtractStrataLaunchArtifacts(got)
	if parsed == nil || parsed.BaseDecodeTokS == nil || *parsed.BaseDecodeTokS != baseTok ||
		parsed.ChosenDecodeTokS == nil || *parsed.ChosenDecodeTokS != chosenTok {
		t.Fatalf("ExtractStrataLaunchArtifacts lost decode speeds: %+v", parsed)
	}

	// Compatible fallback reading base_tps / tuned_tps keys.
	compat := parseStrataProvenance(map[string]any{
		"source":    "strata_auto",
		"base_tps":  51.5,
		"tuned_tps": 64.25,
	})
	if compat == nil || compat.BaseDecodeTokS == nil || *compat.BaseDecodeTokS != 51.5 ||
		compat.ChosenDecodeTokS == nil || *compat.ChosenDecodeTokS != 64.25 {
		t.Fatalf("parseStrataProvenance base_tps/tuned_tps compat failed: %+v", compat)
	}

	// Out-of-range / zero speeds are omitted cleanly while preserving legacy fields.
	bad := parseStrataProvenance(map[string]any{
		"source":            "strata_auto",
		"base_decode_tok_s": 0.0,
		"chosen_decode_tok_s": 100001.0,
	})
	if bad == nil || bad.BaseDecodeTokS != nil || bad.ChosenDecodeTokS != nil {
		t.Fatalf("expected invalid speeds to be omitted, got %+v", bad)
	}
}
