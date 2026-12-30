package tuning

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

type propGGUFKV struct {
	key  string
	kind uint32
	val  any
}

func buildPropGGUFBytes(kvs []propGGUFKV, tensorNames []string) []byte {
	var buf bytes.Buffer
	buf.WriteString("GGUF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(3))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(len(tensorNames)))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(len(kvs)))
	writeStr := func(s string) {
		_ = binary.Write(&buf, binary.LittleEndian, uint64(len(s)))
		buf.WriteString(s)
	}
	for _, kv := range kvs {
		writeStr(kv.key)
		_ = binary.Write(&buf, binary.LittleEndian, kv.kind)
		switch kv.kind {
		case 4:
			_ = binary.Write(&buf, binary.LittleEndian, kv.val.(uint32))
		case 8:
			writeStr(kv.val.(string))
		}
	}
	for i, name := range tensorNames {
		writeStr(name)
		_ = binary.Write(&buf, binary.LittleEndian, uint32(1))
		_ = binary.Write(&buf, binary.LittleEndian, uint64(4))
		_ = binary.Write(&buf, binary.LittleEndian, uint32(0))
		_ = binary.Write(&buf, binary.LittleEndian, uint64(i*16))
	}
	return buf.Bytes()
}

func TestPropB84548StrataDecodeSkipsLeadingLogJSONAndRejectsNonResult(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		nLeading := rapid.IntRange(1, 4).Draw(t, "n_leading")
		nTrailing := rapid.IntRange(0, 2).Draw(t, "n_trailing")
		var out bytes.Buffer
		for i := range nLeading {
			if rapid.Bool().Draw(t, "broken_prefix") {
				out.WriteString("{broken log " + strconv.Itoa(i) + "\n")
			}
			rawLog, _ := json.Marshal(map[string]any{
				"level": "info", "step": i,
				"msg": rapid.StringMatching(`[a-z0-9 _-]{1,20}`).Draw(t, "log_msg"),
			})
			out.Write(rawLog)
			out.WriteByte('\n')
		}

		gain := rapid.Float64Range(1.0, 45.0).Draw(t, "gain")
		primaryKind := rapid.IntRange(0, 2).Draw(t, "primary_kind")
		var primary map[string]any
		switch primaryKind {
		case 0:
			primary = map[string]any{"ok": true, "result": map[string]any{"outcome": "improved", "gain_pct": gain}}
		case 1:
			primary = map[string]any{"ok": false, "error": map[string]any{"code": "unsupported", "message": "needs no tuning"}}
		default:
			primary = map[string]any{"plan": map[string]any{"supported": true, "try": []any{}}}
		}
		rawPrimary, _ := json.Marshal(primary)
		out.Write(rawPrimary)
		out.WriteByte('\n')
		for i := range nTrailing {
			tailLog, _ := json.Marshal(map[string]any{"tail": i, "notice": "cleanup"})
			out.Write(tailLog)
			out.WriteByte('\n')
		}

		got, err := decodeFirstJSONObject(out.Bytes())
		if err != nil {
			t.Fatalf("decodeFirstJSONObject failed: %v", err)
		}
		switch primaryKind {
		case 0:
			okVal, _ := got["ok"].(bool)
			_, hasRes := got["result"].(map[string]any)
			if !okVal || !hasRes {
				t.Fatalf("expected primary ok=true result object, got %#v", got)
			}
		case 1:
			if _, ok := got["error"].(map[string]any); !ok {
				t.Fatalf("expected primary error object, got %#v", got)
			}
		default:
			if _, ok := got["plan"].(map[string]any); !ok {
				t.Fatalf("expected primary plan object, got %#v", got)
			}
		}

		nonResult := map[string]any{
			"level":     "debug",
			"timestamp": rapid.IntRange(1, 999999).Draw(t, "ts"),
			"extra_key": rapid.StringMatching(`[a-z]{3,12}`).Draw(t, "extra_val"),
		}
		res, parseErr := parseStrataTuneResultObj(nonResult, StrataTuneOptions{Mode: "quick", Goal: "speed", Use: "chat"}, 0)
		if parseErr == nil || res.Outcome != "failed" || res.ErrorCode == "" {
			t.Fatalf("parseStrataTuneResultObj must fail closed on non-result JSON %#v, got res=%+v err=%v", nonResult, res, parseErr)
		}
	})
}

func TestPropG63SplashMissingPLETensorNeverOverriddenByTraits(t *testing.T) {
	prevDetect := detectSplashHostHardware
	detectSplashHostHardware = func() (int, int64) { return 5, 64 * 1024 * 1024 * 1024 }
	defer func() { detectSplashHostHardware = prevDetect }()

	baseTmp := t.TempDir()
	trialIdx := 0

	rapid.Check(t, func(t *rapid.T) {
		trialIdx++
		dir := filepath.Join(baseTmp, strconv.Itoa(trialIdx))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(dir)

		modelName := rapid.SampledFrom([]string{
			"Qwen4-35B-A3B", "Qwen4-35B-A3B-Fable-5", "Qwen4-35B-A3B-UD-IQ4_XS", "qwen4-a3b-exp",
		}).Draw(t, "model_name")
		split := rapid.Bool().Draw(t, "split")
		hasPLE := rapid.Bool().Draw(t, "has_ple")
		extraTensor := rapid.StringMatching(`blk\.[0-9]{1,2}\.[a-z_]{3,10}\.weight`).Draw(t, "extra_tensor")

		const pleTensorName = "per_layer_token_embd.weight"
		var modelPath string
		baseKVs := []propGGUFKV{
			{"general.name", 8, modelName},
			{"general.architecture", 8, "qwen4exp"},
			{"qwen4exp.expert_count", 4, uint32(256)},
			{"qwen4exp.ple.embedding_length", 4, uint32(256)},
		}
		if split {
			shard1 := filepath.Join(dir, modelName+"-00001-of-00002.gguf")
			shard2 := filepath.Join(dir, modelName+"-00002-of-00002.gguf")
			raw1 := buildPropGGUFBytes(append(baseKVs, propGGUFKV{"split.no", 4, uint32(0)}, propGGUFKV{"split.count", 4, uint32(2)}), []string{"token_embd.weight", extraTensor})
			s2Tensors := []string{"output.weight"}
			if hasPLE {
				s2Tensors = append(s2Tensors, pleTensorName)
			}
			raw2 := buildPropGGUFBytes([]propGGUFKV{
				{"general.architecture", 8, "qwen4exp"},
				{"split.no", 4, uint32(1)},
				{"split.count", 4, uint32(2)},
			}, s2Tensors)
			if err := os.WriteFile(shard1, raw1, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(shard2, raw2, 0o644); err != nil {
				t.Fatal(err)
			}
			modelPath = shard1
		} else {
			modelPath = filepath.Join(dir, modelName+".gguf")
			tensors := []string{"token_embd.weight", extraTensor}
			if hasPLE {
				tensors = append(tensors, pleTensorName)
			}
			if err := os.WriteFile(modelPath, buildPropGGUFBytes(baseKVs, tensors), 0o644); err != nil {
				t.Fatal(err)
			}
		}

		facts, err := InspectSplashModelFacts(modelPath, nil)
		if err != nil {
			t.Fatalf("InspectSplashModelFacts: %v", err)
		}
		if !facts.IsQwen4 || facts.HasPLETable != hasPLE {
			t.Fatalf("IsQwen4=%v HasPLETable=%v want HasPLETable=%v for model=%s split=%v", facts.IsQwen4, facts.HasPLETable, hasPLE, modelName, split)
		}

		plan, planErr := PlanSplashTune(context.Background(), SplashTuneRequest{
			ModelPath: modelPath, FactsOverride: &facts,
			Options: AutoTuneOptions{Mode: "thorough", Goal: "speed", Use: "chat"},
		})
		if !hasPLE {
			if planErr == nil || !strings.Contains(planErr.Error(), pleTensorName) {
				t.Fatalf("missing PLE qwen4exp must fail PlanSplashTune with %s error, got err=%v plan=%+v", pleTensorName, planErr, plan)
			}
		} else if planErr != nil || !slices.ContainsFunc(plan.Try, func(a AutoTunePlanArm) bool { return a.Name == "ple_file_cache_on" }) {
			t.Fatalf("embedded PLE qwen4exp plan failed: err=%v try=%+v", planErr, plan.Try)
		}
	})
}

func TestPropG63SplashDefaultDraftCacheAndHexDigestValidation(t *testing.T) {
	prevDetect := detectSplashHostHardware
	detectSplashHostHardware = func() (int, int64) { return 5, 64 * 1024 * 1024 * 1024 }
	defer func() { detectSplashHostHardware = prevDetect }()

	envKeys := []string{"HF_HUB_CACHE", "HUGGINGFACE_HUB_CACHE", "HF_HOME", "XDG_CACHE_HOME"}
	for _, k := range envKeys {
		t.Setenv(k, "")
	}

	baseTmp := t.TempDir()
	ggufPath := filepath.Join(baseTmp, "Qwen4-35B-A3B.gguf")
	rawGGUF := buildPropGGUFBytes([]propGGUFKV{
		{"general.name", 8, "Qwen4-35B-A3B"},
		{"general.architecture", 8, "qwen4exp"},
		{"qwen4exp.expert_count", 4, uint32(256)},
	}, []string{"token_embd.weight", "per_layer_token_embd.weight"})
	if err := os.WriteFile(ggufPath, rawGGUF, 0o644); err != nil {
		t.Fatal(err)
	}

	trialIdx := 0
	rapid.Check(t, func(t *rapid.T) {
		trialIdx++
		cacheBase := filepath.Join(baseTmp, "cache-"+strconv.Itoa(trialIdx))
		defer os.RemoveAll(cacheBase)
		for _, k := range envKeys {
			_ = os.Unsetenv(k)
		}

		envKey := rapid.SampledFrom(envKeys).Draw(t, "env_key")
		hubRoot := filepath.Join(cacheBase, "hub")
		switch envKey {
		case "HF_HUB_CACHE", "HUGGINGFACE_HUB_CACHE":
			_ = os.Setenv(envKey, hubRoot)
		case "HF_HOME":
			_ = os.Setenv(envKey, cacheBase)
		case "XDG_CACHE_HOME":
			_ = os.Setenv(envKey, cacheBase)
			hubRoot = filepath.Join(cacheBase, "huggingface", "hub")
		}

		scenario := rapid.IntRange(0, 5).Draw(t, "scenario")
		repo := rapid.SampledFrom([]string{"incoai/Qwen4-35B-A3B-DFlash2", "RadixArk/Qwen4-35B-A3B-Dflash2"}).Draw(t, "repo")
		rawRef := rapid.StringMatching(`[0-9a-fA-F]{40}`).Draw(t, "hex40")
		cfgState, wtState, explicitMode := 2, 3, 0
		switch scenario {
		case 1:
			rawRef = rapid.OneOf(
				rapid.StringMatching(`[0-9a-f]{39}`),
				rapid.StringMatching(`[0-9a-f]{41}`),
				rapid.StringMatching(`[0-9a-f]{20}[g-z][0-9a-f]{19}`),
			).Draw(t, "bad_ref")
		case 2:
			cfgState = rapid.IntRange(0, 1).Draw(t, "bad_cfg")
		case 3:
			wtState = rapid.IntRange(0, 2).Draw(t, "bad_wt")
		case 4:
			repo = "other/Not-A-Splash-Draft"
		case 5:
			cfgState, wtState = 0, 0
			explicitMode = rapid.IntRange(1, 2).Draw(t, "explicit_mode")
		}

		repoDir := filepath.Join(hubRoot, "models--"+strings.ReplaceAll(repo, "/", "--"))
		snapDir := filepath.Join(repoDir, "snapshots", strings.ToLower(strings.TrimSpace(rawRef)))
		_ = os.MkdirAll(filepath.Join(repoDir, "refs"), 0o755)
		_ = os.MkdirAll(snapDir, 0o755)
		_ = os.WriteFile(filepath.Join(repoDir, "refs", "main"), []byte(" "+rawRef+"\n"), 0o644)
		if cfgState == 1 {
			_ = os.WriteFile(filepath.Join(snapDir, "config.json"), nil, 0o644)
		} else if cfgState == 2 {
			_ = os.WriteFile(filepath.Join(snapDir, "config.json"), []byte(`{"model_type":"dflash"}`), 0o644)
		}
		if wtState == 1 {
			_ = os.WriteFile(filepath.Join(snapDir, "model.safetensors"), nil, 0o644)
		} else if wtState == 2 {
			_ = os.WriteFile(filepath.Join(snapDir, "model.bin"), []byte("weights"), 0o644)
		} else if wtState == 3 {
			_ = os.WriteFile(filepath.Join(snapDir, "model.safetensors"), []byte("safetensors-data"), 0o644)
		}

		var extraArgs []string
		if explicitMode == 1 {
			extraArgs = []string{"--draft-model", "/tmp/explicit-draft"}
		} else if explicitMode == 2 {
			extraArgs = []string{"--draft-model=/tmp/explicit-draft"}
		}

		facts, err := InspectSplashModelFacts(ggufPath, extraArgs)
		if err != nil {
			t.Fatalf("InspectSplashModelFacts: %v", err)
		}
		wantDraft := scenario == 0 || scenario == 5
		if facts.HasDraftModel != wantDraft {
			t.Fatalf("HasDraftModel=%v want %v (scenario=%d env=%s repo=%s ref=%q cfg=%d wt=%d explicit=%d)", facts.HasDraftModel, wantDraft, scenario, envKey, repo, rawRef, cfgState, wtState, explicitMode)
		}
		plan, err := PlanSplashTune(context.Background(), SplashTuneRequest{
			ModelPath: ggufPath, BaseExtraArgs: extraArgs, FactsOverride: &facts,
			Options: AutoTuneOptions{Mode: "thorough", Goal: "speed", Use: "chat"},
		})
		if err != nil {
			t.Fatalf("PlanSplashTune: %v", err)
		}
		if slices.ContainsFunc(plan.Try, func(a AutoTunePlanArm) bool { return a.Name == "verify_rows_all" }) != wantDraft {
			t.Fatalf("verify_rows_all mismatch for wantDraft=%v", wantDraft)
		}
	})
}

func TestPropG68MergeCLIFlagsAliasesAndNegativeNumbers(t *testing.T) {
	aliasGroups := [][]string{{"-ngl", "--gpu-layers", "--n-gpu-layers"}, {"-fa", "--flash-attn"}, {"--no-mmap"}}
	boolFlags := map[string]bool{"--no-mmap": true}

	rapid.Check(t, func(t *rapid.T) {
		nglBase := rapid.IntRange(-99, 99).Draw(t, "ngl_base")
		nglExtra := rapid.IntRange(-99, -1).Draw(t, "ngl_extra")
		nglArm := rapid.IntRange(-99, -1).Draw(t, "ngl_arm")
		baseAlias := rapid.SampledFrom(aliasGroups[0]).Draw(t, "base_alias")
		extraAlias := rapid.SampledFrom(aliasGroups[0]).Draw(t, "extra_alias")
		armAlias := rapid.SampledFrom(aliasGroups[0]).Draw(t, "arm_alias")

		base := []string{"-m", "model.gguf", baseAlias, strconv.Itoa(nglBase), "-fa", "off"}
		var extra []string
		if rapid.Bool().Draw(t, "inline_eq") {
			extra = append(extra, extraAlias+"="+strconv.Itoa(nglExtra))
		} else {
			extra = append(extra, extraAlias, strconv.Itoa(nglExtra))
		}
		if rapid.Bool().Draw(t, "extra_bool") {
			extra = append(extra, "--no-mmap")
		}

		armMode := rapid.IntRange(0, 2).Draw(t, "arm_mode")
		setNoMmap := rapid.Bool().Draw(t, "set_no_mmap")
		armArgs := map[string]any{"--no-mmap": setNoMmap}
		wantVal, wantPresent := strconv.Itoa(nglExtra), true
		if armMode == 0 {
			armArgs[armAlias] = nglArm
			wantVal = strconv.Itoa(nglArm)
		} else if armMode == 1 {
			armArgs[armAlias] = nil
			wantPresent = false
		}

		merged := mergeCLIFlags(base, extra, armArgs, boolFlags, aliasGroups)
		nglCount, gotVal, noMmapCount := 0, "", 0
		for i, tok := range merged {
			if slices.Contains(aliasGroups[0], tok) {
				nglCount++
				if i+1 < len(merged) {
					gotVal = merged[i+1]
				}
			}
			if tok == "--no-mmap" {
				noMmapCount++
			}
		}
		if wantPresent && (nglCount != 1 || gotVal != wantVal) {
			t.Fatalf("merged=%v: nglCount=%d gotVal=%q wantVal=%q", merged, nglCount, gotVal, wantVal)
		}
		if !wantPresent && nglCount != 0 {
			t.Fatalf("merged=%v: expected nil override to remove ngl aliases, found %d", merged, nglCount)
		}
		wantBool := 0
		if setNoMmap {
			wantBool = 1
		}
		if noMmapCount != wantBool {
			t.Fatalf("merged=%v: --no-mmap count=%d want %d", merged, noMmapCount, wantBool)
		}
		wantLen := 4 + wantBool
		if wantPresent {
			wantLen += 2
		}
		if len(merged) != wantLen {
			t.Fatalf("merged=%v: len=%d want %d (orphaned token from negative value or alias leak)", merged, len(merged), wantLen)
		}
	})
}

func TestPropG68SSEProbeStreamCompletionAndErrorFailClosed(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		nChunks := rapid.IntRange(1, 6).Draw(t, "n_chunks")
		predTPS := rapid.Float64Range(5.0, 400.0).Draw(t, "pred_tps")
		var buf bytes.Buffer
		for i := range nChunks {
			field := rapid.SampledFrom([]string{"content", "reasoning_content", "reasoning"}).Draw(t, "delta_field")
			frame, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"delta": map[string]any{field: fmt.Sprintf("tok%d", i)}}}})
			buf.WriteString("data: ")
			buf.Write(frame)
			buf.WriteString("\n\n")
		}
		timingFrame, _ := json.Marshal(map[string]any{
			"usage":   map[string]any{"prompt_tokens": 32, "completion_tokens": nChunks},
			"timings": map[string]any{"predicted_per_second": predTPS, "prompt_per_second": predTPS * 2.0},
		})
		buf.WriteString("data: ")
		buf.Write(timingFrame)
		buf.WriteString("\n\n")

		mode := rapid.IntRange(0, 2).Draw(t, "stream_mode")
		if mode == 0 {
			buf.WriteString("data: [DONE]\n\n")
		} else if mode == 2 {
			errFrame, _ := json.Marshal(map[string]any{"error": map[string]any{"message": "upstream failure"}})
			buf.WriteString("data: ")
			buf.Write(errFrame)
			buf.WriteString("\n\ndata: [DONE]\n\n")
		}

		dec, _, err := parseSSEProbeStream(bytes.NewReader(buf.Bytes()), time.Now().Add(-50*time.Millisecond))
		if mode == 0 {
			if err != nil || !isFinite(dec) || dec <= 0 {
				t.Fatalf("valid SSE stream failed: dec=%g err=%v", dec, err)
			}
		} else if err == nil {
			t.Fatalf("invalid SSE mode=%d unexpectedly succeeded with dec=%g", mode, dec)
		}
	})
}

func TestPropG68OverlaySanitizerRejectsSecretsAndExemptsBatchedTokens(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		validOv := StrataTuneOverlay{
			Source: "vllm_auto",
			Mode:   rapid.SampledFrom([]string{"quick", "thorough"}).Draw(t, "mode"),
			Use:    rapid.SampledFrom([]string{"chat", "coding"}).Draw(t, "use"),
			Goal:   rapid.SampledFrom([]string{"speed", "room"}).Draw(t, "goal"),
			Args:   map[string]any{"--max-num-batched-tokens": rapid.Int64Range(128, 65536).Draw(t, "batched"), "--flash-attn": "on"},
			Env:    map[string]string{"STRATA_THREADS": strconv.Itoa(rapid.IntRange(1, 32).Draw(t, "threads"))},
		}
		first, err := SanitizeStrataTuneOverlay(validOv)
		if err != nil {
			t.Fatalf("SanitizeStrataTuneOverlay rejected valid overlay: %v", err)
		}
		second, err := SanitizeStrataTuneOverlay(first)
		if err != nil || !maps.Equal(first.Args, second.Args) || !maps.Equal(first.Env, second.Env) {
			t.Fatalf("SanitizeStrataTuneOverlay not idempotent: first=%+v second=%+v err=%v", first, second, err)
		}

		badFlag := rapid.SampledFrom([]string{
			"-m", "-c", "-md", "-np", "--api-key", "--hf-token", "--auth-token",
			"--custom-token", "--client-secret", "--password", "--bearer-header",
		}).Draw(t, "bad_flag")
		if _, err := SanitizeStrataTuneOverlay(StrataTuneOverlay{Args: map[string]any{badFlag: "val"}}); err == nil {
			t.Fatalf("accepted forbidden flag %q", badFlag)
		}
		badEnvKey := rapid.SampledFrom([]string{
			"DYLD_INSERT_LIBRARIES", "DYLD_FOO", "LD_PRELOAD", "HF_TOKEN", "OPENAI_API_KEY", "MY_SECRET", "USER_PASSWORD",
		}).Draw(t, "bad_env_key")
		if _, err := SanitizeStrataTuneOverlay(StrataTuneOverlay{Env: map[string]string{badEnvKey: "safeval"}}); err == nil {
			t.Fatalf("accepted forbidden env key %q", badEnvKey)
		}
		badEnvVal := rapid.SampledFrom([]string{"sk-secret1234567890", "https://user:pass@example.com/model", "line1\nline2"}).Draw(t, "bad_env_val")
		if _, err := SanitizeStrataTuneOverlay(StrataTuneOverlay{Env: map[string]string{"STRATA_OPT": badEnvVal}}); err == nil {
			t.Fatalf("accepted secret/control env value %q", badEnvVal)
		}
		badPathVal := rapid.SampledFrom([]string{"/etc/passwd", "~/secret", "../escape", `C:\models\x`}).Draw(t, "bad_path")
		if _, err := SanitizeSplashTuneOverlay(AutoTuneOverlay{Source: "splash_auto", Args: map[string]any{"--kv-format": badPathVal}}); err == nil {
			t.Fatalf("accepted splash path value %q", badPathVal)
		}
		badSplashFlag := rapid.SampledFrom([]string{"--model-dir", "--draft-model", "--served-model-name", "--ssl-key"}).Draw(t, "bad_splash_flag")
		if _, err := SanitizeSplashTuneOverlay(AutoTuneOverlay{Source: "splash_auto", Args: map[string]any{badSplashFlag: "plain"}}); err == nil {
			t.Fatalf("accepted forbidden splash flag %q", badSplashFlag)
		}
	})
}
