package preparation

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
	"inferyard/internal/tuning"
)

func TestPropPrepIsCredentialArgExtendedTokens(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		kind := rapid.SampledFrom([]string{
			"hf_underscore", "hf_tok", "ghp", "sb_pub", "sb_sec", "tskey", "aws", "jwt", "bearer", "gh_pat",
		}).Draw(rt, "kind")
		tail := rapid.StringMatching(`[A-Za-z0-9]{10,18}`).Draw(rt, "tail")

		var arg string
		switch kind {
		case "hf_underscore":
			arg = "--hf_token=" + tail
		case "hf_tok":
			arg = "hf_" + tail
		case "ghp":
			arg = "ghp_" + tail
		case "sb_pub":
			arg = "sb_publishable_" + tail
		case "sb_sec":
			arg = "--opt=sb_secret_" + tail
		case "tskey":
			arg = "tskey-auth-" + tail
		case "aws":
			arg = "AKIA" + rapid.StringMatching(`[A-Z0-9]{16}`).Draw(rt, "aws")
		case "jwt":
			s1 := rapid.StringMatching(`[A-Za-z0-9_-]{8,14}`).Draw(rt, "j1")
			s2 := rapid.StringMatching(`[A-Za-z0-9_-]{8,14}`).Draw(rt, "j2")
			s3 := rapid.StringMatching(`[A-Za-z0-9_-]{8,14}`).Draw(rt, "j3")
			arg = "eyJ" + s1 + ".eyJ" + s2 + "." + s3
		case "bearer":
			arg = "--hdr=Bearer " + tail
		case "gh_pat":
			arg = "github_pat_" + tail
		}

		isCred, err := isCredentialArg(arg)
		if err != nil || !isCred {
			rt.Fatalf("isCredentialArg(%q [%s]) = (%v, %v), want (true, nil)", arg, kind, isCred, err)
		}
		if _, sErr := SanitizeExtraArgs([]string{arg}); sErr == nil || sErr.Error() != "engine_credentials_forbidden" {
			rt.Fatalf("SanitizeExtraArgs(%q) = %v, want engine_credentials_forbidden", arg, sErr)
		}
		safeArg := rapid.SampledFrom([]string{"--threads", "8", "eyJhbGciOiJIUzI1NiJ9", "--temp=0.7"}).Draw(rt, "safeArg")
		if bad, err := isCredentialArg(safeArg); err != nil || bad {
			rt.Fatalf("isCredentialArg(%q) = (%v, %v), want (false, nil)", safeArg, bad, err)
		}
	})
}

func TestPropPrepDeclaredMMProjMatching(t *testing.T) {
	tmp := t.TempDir()
	polyRoot := filepath.Join(tmp, "polystrata")
	pyExe, _, _ := makePolystrataLayout(t, polyRoot, "Darwin", true)
	polyRootReal, _ := evidence.ResolvePathStrict(polyRoot)
	inst := map[string]any{
		"family": "polystrata", "executable": pyExe, "working_directory": polyRootReal,
		"runtime_roots": []string{filepath.Join(polyRootReal, "terminal", "engine-poly")},
		"environment":   map[string]any{},
	}

	rapid.Check(t, func(rt *rapid.T) {
		caseDir := t.TempDir()
		tag := rapid.StringMatching(`[a-z0-9]{3,8}`).Draw(rt, "tag")
		declaredName := "gemma4-declared-" + tag + ".gguf"
		siblingName := "gemma4-sibling-" + tag + ".gguf"
		mmprojName := "mmproj-" + tag + ".gguf"

		declaredPath := writeTestGGUF(t, filepath.Join(caseDir, declaredName), 12,
			ggufKV{"general.name", "Gemma4-Declared"}, ggufKV{"general.architecture", "gemma4"},
			ggufKV{"gemma4.context_length", uint32(16384)}, ggufKV{"gemma4.block_count", uint32(4)},
		)
		siblingPath := writeTestGGUF(t, filepath.Join(caseDir, siblingName), 12,
			ggufKV{"general.name", "Gemma4-Sibling"}, ggufKV{"general.architecture", "gemma4"},
			ggufKV{"gemma4.context_length", uint32(16384)}, ggufKV{"gemma4.block_count", uint32(4)},
		)
		mmprojPath := writeBytes(t, filepath.Join(caseDir, mmprojName), []byte("mmproj-data"), 0o644)
		mmprojReal, _ := evidence.ResolvePathStrict(mmprojPath)
		writeJSONFixture(t, filepath.Join(caseDir, "source.json"), map[string]any{
			"definition": "remote_model_source.v3", "kind": "gguf", "path": declaredName,
			"companions": []map[string]any{{"role": "mmproj", "path": mmprojName}},
		})
		outDir := filepath.Join(caseDir, "out")
		_ = os.MkdirAll(outDir, 0o755)

		resDecl, err := ResolvePolystrataModel(PolystrataResolveOptions{
			Installation: inst, ModelInput: declaredPath, OutDir: outDir, ContextSize: IntPtr(2048), System: "Darwin", Port: 48857,
		})
		if err != nil {
			rt.Fatalf("ResolvePolystrataModel(declared): %v", err)
		}
		if visCfg, _ := resDecl.DerivedConfig["vision"].(map[string]any); visCfg == nil || strVal(visCfg["mmproj"]) != mmprojReal {
			rt.Fatalf("declared model missing expected mmproj %q: %#v", mmprojReal, visCfg)
		}
		resSib, err := ResolvePolystrataModel(PolystrataResolveOptions{
			Installation: inst, ModelInput: siblingPath, OutDir: outDir, ContextSize: IntPtr(2048), System: "Darwin", Port: 48857,
		})
		if err != nil || resSib.DerivedConfig["vision"] != nil {
			rt.Fatalf("mismatched sibling model attached foreign mmproj: %#v err=%v", resSib.DerivedConfig["vision"], err)
		}
		if !slices.Contains(appendLlamaCompanionFlags([]string{"llama-server", "-m", declaredPath}, declaredPath), "--mmproj") {
			rt.Fatal("declared model missing --mmproj in llama argv")
		}
		if slices.Contains(appendLlamaCompanionFlags([]string{"llama-server", "-m", siblingPath}, siblingPath), "--mmproj") {
			rt.Fatal("sibling model leaked --mmproj in llama argv")
		}
		hasAtt := rapid.Bool().Draw(rt, "hasAtt")
		cases := []any{map[string]any{"id": "c1"}}
		if hasAtt {
			cases = append(cases, map[string]any{"id": "c2", "attachments": []any{map[string]any{"kind": "image"}}})
		}
		if got := candBundleHasVision(map[string]any{"cases": cases}); got != hasAtt {
			rt.Fatalf("candBundleHasVision = %v, want %v", got, hasAtt)
		}
	})
}

func TestPropPrepMergeExtraServiceFlagsToggleDedup(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		baseFA := rapid.SampledFrom([][]string{{"-fa", "on"}, {"-fa", "off"}, {"--flash-attn", "on"}, {"--flash-attn=off"}, {}}).Draw(rt, "baseFA")
		baseJinja := rapid.SampledFrom([][]string{{"--jinja"}, {"--no-jinja"}, {}}).Draw(rt, "baseJinja")
		argv := append(append([]string{"/bin/llama-server", "-m", "/m/a.gguf"}, baseFA...), baseJinja...)

		overrideJinja := rapid.SampledFrom([]string{"--jinja", "--no-jinja"}).Draw(rt, "overrideJinja")
		overrideFAKind := rapid.SampledFrom([]string{"bare_fa", "bare_long", "val_off", "eq_on"}).Draw(rt, "overrideFAKind")
		extra := []string{overrideJinja}
		wantFAVal := "on"
		switch overrideFAKind {
		case "bare_fa":
			extra = append(extra, "-fa")
		case "bare_long":
			extra = append(extra, "--flash-attn")
		case "val_off":
			extra, wantFAVal = append(extra, "--flash-attn", "off"), "off"
		case "eq_on":
			extra = append(extra, "--flash-attn=on")
		}

		merged := MergeExtraServiceFlags("llama-cpp", argv, extra)
		if len(merged) == 0 || merged[0] != "/bin/llama-server" {
			rt.Fatalf("argv[0] corrupted: %v", merged)
		}
		jinjaCount, faCount, gotJinja, gotFA := 0, 0, "", ""
		for i := 1; i < len(merged); i++ {
			tok := merged[i]
			if tok == "--jinja" || tok == "--no-jinja" {
				jinjaCount, gotJinja = jinjaCount+1, tok
			}
			if tok == "-fa" || tok == "--flash-attn" || strings.HasPrefix(tok, "-fa=") || strings.HasPrefix(tok, "--flash-attn=") {
				faCount++
				if _, v, ok := strings.Cut(tok, "="); ok {
					gotFA = v
				} else if i+1 < len(merged) {
					gotFA = merged[i+1]
				}
			}
		}
		if jinjaCount != 1 || gotJinja != overrideJinja {
			rt.Fatalf("jinja dedup failed: count=%d got=%q want=%q merged=%v", jinjaCount, gotJinja, overrideJinja, merged)
		}
		if faCount != 1 || gotFA != wantFAVal {
			rt.Fatalf("flash-attn dedup failed: count=%d got=%q want=%q merged=%v", faCount, gotFA, wantFAVal, merged)
		}
		vllmOverride := rapid.SampledFrom([]string{"--enable-auto-tool-choice", "--disable-auto-tool-choice"}).Draw(rt, "vllmOverride")
		vllmMerged := MergeExtraServiceFlags("vllm", []string{"vllm", "serve", "--enable-auto-tool-choice"}, []string{vllmOverride})
		toolCount, gotTool := 0, ""
		for _, tok := range vllmMerged[1:] {
			if tok == "--enable-auto-tool-choice" || tok == "--disable-auto-tool-choice" {
				toolCount, gotTool = toolCount+1, tok
			}
		}
		if toolCount != 1 || gotTool != vllmOverride {
			rt.Fatalf("vllm tool toggle dedup failed: count=%d got=%q want=%q merged=%v", toolCount, gotTool, vllmOverride, vllmMerged)
		}
	})
}

func TestPropPrepSplashPreflightPLEAndDraftWiring(t *testing.T) {
	tmp := t.TempDir()
	emptyHF := filepath.Join(tmp, "empty-hf")
	t.Setenv("HF_HOME", emptyHF)
	t.Setenv("HF_HUB_CACHE", filepath.Join(emptyHF, "hub"))
	t.Setenv("HF_HUB_OFFLINE", "1")
	splashExe := writeBytes(t, filepath.Join(tmp, "splash"), []byte("#!/bin/sh\n"), 0o755)

	rapid.Check(t, func(rt *rapid.T) {
		caseDir := t.TempDir()
		tag := rapid.StringMatching(`[a-z0-9]{3,8}`).Draw(rt, "tag")
		hasPLE := rapid.Bool().Draw(rt, "hasPLE")
		draftForm := rapid.SampledFrom([]string{"none", "space", "eq"}).Draw(rt, "draftForm")

		tensors := []string{"token_embd.weight"}
		if hasPLE {
			tensors = append(tensors, "per_layer_token_embd.weight")
		}
		modelPath := writeTestGGUFWithTensors(t, filepath.Join(caseDir, "Qwen4-"+tag+".gguf"), []ggufKV{
			{"general.name", "Qwen4-" + tag}, {"general.architecture", "qwen4exp"}, {"qwen4exp.context_length", uint32(16384)},
		}, tensors)

		var extra []string
		if draftForm == "space" {
			extra = []string{"--draft-model", "/models/draft-" + tag + ".gguf"}
		} else if draftForm == "eq" {
			extra = []string{"--draft-model=/models/draft-" + tag + ".gguf"}
		}
		_, err := PrepareServePlanTyped(context.Background(), ServePrepareOptions{
			ModelPath: modelPath, EnginePath: splashExe, ContextSize: 4096, Port: IntPtr(48940),
			OutDir: filepath.Join(caseDir, "out"), System: "Darwin", DarwinNoMetal: BoolPtr(false), ExtraArgs: extra,
		})
		switch {
		case !hasPLE:
			assertPrepReason(t, err, "splash_ple_embedded_missing")
		case draftForm == "none":
			assertPrepReason(t, err, "splash_draft_snapshot_missing")
		default:
			if err != nil {
				rt.Fatalf("embedded PLE + explicit draft (%s) failed: %v", draftForm, err)
			}
		}
	})
}

func TestPropPrepSplashHasExplicitDraftFlag(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		val := rapid.StringMatching(`[a-z0-9/_.-]{3,16}`).Draw(rt, "val")
		pad := rapid.SampledFrom([]string{"", " ", "\t"}).Draw(rt, "pad")
		if !splashHasExplicitDraftFlag([]string{"--threads", "4", pad + "--draft-model" + pad, val}) {
			rt.Fatal("space form --draft-model not detected")
		}
		if !splashHasExplicitDraftFlag([]string{"--threads", "4", pad + "--draft-model=" + val}) {
			rt.Fatal("equals form --draft-model= not detected")
		}
		if splashHasExplicitDraftFlag([]string{"--threads", "4", "--draft-model-extra=" + val, "--other"}) {
			rt.Fatal("unrelated prefix flag false-matched --draft-model")
		}
	})
}

func TestPropPrepBindServiceRechecksRootAfterWorkerObservation(t *testing.T) {
	exeResolved, err := evidence.ResolvePathStrict(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	origInspect, origWorkers := bindInspectLiveFn, bindObserveWorkersFn
	t.Cleanup(func() { bindInspectLiveFn, bindObserveWorkersFn = origInspect, origWorkers })

	tmp := t.TempDir()
	port := bindTestFreePort(t)
	fix := bindTestBuildFixture(t, filepath.Join(tmp, "fixture"), exeResolved, port, []string{
		"-test.run=^TestBindServiceHelperProcess$", "--", "-m", "$MODEL", "-c", "4096", "-ngl", "99", "--host", "127.0.0.1", "--port", "$PORT",
	}, true)
	cmd, _, _ := bindTestStartHelper(t, "listen", fix.workDir,
		"-test.run=^TestBindServiceHelperProcess$", "--", "-m", fix.modelPath, "-c", "4096", "-ngl", "99", "--host", "127.0.0.1", "--port", strconv.Itoa(port),
	)
	baseSnap, err := origInspect(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}

	rapid.Check(t, func(rt *rapid.T) {
		mutKind := rapid.SampledFrom([]string{"cwd", "start_ticks", "executable", "argv"}).Draw(rt, "mutKind")
		suffix := rapid.StringMatching(`[a-z0-9]{2,8}`).Draw(rt, "suffix")
		delta := rapid.Int64Range(1, 500).Draw(rt, "delta")

		mutated := baseSnap
		mutated.Argv = append([]string(nil), baseSnap.Argv...)
		wantCode := "local_engine_service_changed"
		switch mutKind {
		case "cwd":
			mutated.CWD = baseSnap.CWD + "-" + suffix
		case "start_ticks":
			mutated.StartTicks, wantCode = baseSnap.StartTicks+delta, "local_engine_pid_reused"
		case "executable":
			mutated.Executable = baseSnap.Executable + "-" + suffix
		case "argv":
			mutated.Argv = append(mutated.Argv, "--extra-"+suffix)
		}

		changed := false
		bindInspectLiveFn = func(int) (platforms.LiveProcessSnapshot, error) {
			if changed {
				return mutated, nil
			}
			return baseSnap, nil
		}
		bindObserveWorkersFn = func(int) ([]map[string]any, error) {
			changed = true
			return nil, nil
		}

		_, bindErr := BindService(context.Background(), BindServiceOptions{
			CandidatePath: fix.candidatePath, PID: cmd.Process.Pid,
			Endpoint: "http://127.0.0.1:" + strconv.Itoa(port), OutDir: filepath.Join(t.TempDir(), "bound"),
		})
		var pf *evidence.PreflightError
		if !errors.As(bindErr, &pf) || pf.Code != wantCode || !changed {
			rt.Fatalf("mutation=%s: err=%v changed=%v, want PreflightError(%s)", mutKind, bindErr, changed, wantCode)
		}
	})
}

func TestPropPrepApplyStrataTuneOverlayDeterministicAndSafe(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		prefill := rapid.SampledFrom([]int{1024, 2048, 4096, 8192}).Draw(rt, "prefill")
		kvGrow := rapid.Bool().Draw(rt, "kvGrow")
		src := rapid.SampledFrom([]string{"strata_auto", "manual", "inferyard_sweep"}).Draw(rt, "src")
		basePayload := map[string]any{
			"exe":  "/opt/strata/bin/strata",
			"args": []any{"--pack", "/models/pack", "--prefill", "512", "--kv-grow"},
			"env":  map[string]any{"EXISTING_OPT": "keep"},
		}
		origJSON, _ := json.Marshal(basePayload)

		overlay := tuning.StrataTuneOverlay{
			Source: src,
			Args:   map[string]any{"--prefill": prefill, "--kv-grow": kvGrow},
			Env:    map[string]string{"STRATA_TEST_FLAG": rapid.SampledFrom([]string{"1", "0", "auto"}).Draw(rt, "envVal")},
		}
		first, err := ApplyStrataTuneOverlay(basePayload, overlay)
		if err != nil {
			rt.Fatalf("ApplyStrataTuneOverlay valid overlay failed: %v", err)
		}
		if afterJSON, _ := json.Marshal(basePayload); string(origJSON) != string(afterJSON) {
			rt.Fatalf("ApplyStrataTuneOverlay mutated caller payload: %s -> %s", origJSON, afterJSON)
		}
		second, err := ApplyStrataTuneOverlay(first, overlay)
		if err != nil {
			rt.Fatalf("second ApplyStrataTuneOverlay failed: %v", err)
		}
		j1, _ := json.Marshal(first)
		j2, _ := json.Marshal(second)
		if string(j1) != string(j2) {
			rt.Fatalf("ApplyStrataTuneOverlay not idempotent:\n1=%s\n2=%s", j1, j2)
		}
		gotArgs := extractStrataStringArgs(first["args"])
		if slices.Contains(gotArgs, "--kv-grow") != kvGrow {
			rt.Fatalf("kvGrow=%v but gotArgs=%v", kvGrow, gotArgs)
		}
		if idx := slices.Index(gotArgs, "--prefill"); idx < 0 || idx+1 >= len(gotArgs) || gotArgs[idx+1] != strconv.Itoa(prefill) {
			rt.Fatalf("--prefill=%d not applied cleanly: %v", prefill, gotArgs)
		}
		secTok := "sk-" + rapid.StringMatching(`[a-z0-9]{12,20}`).Draw(rt, "sec")
		secretOverlay := tuning.StrataTuneOverlay{
			Env: map[string]string{"STRATA_API_TOKEN": secTok},
		}
		if _, err := ApplyStrataTuneOverlay(basePayload, secretOverlay); err == nil {
			rt.Fatal("secret env overlay should be rejected")
		}
		taintedBase := map[string]any{"exe": "/opt/strata/bin/strata", "api_key": secTok, "args": []any{"--pack", "/models/pack"}}
		if _, err := ApplyStrataTuneOverlay(taintedBase, overlay); err == nil {
			rt.Fatal("base payload with plaintext credential should be rejected")
		}
	})
}

func TestPropPrepMLXVLMStandaloneAPCEnvDefaults(t *testing.T) {
	tmp, sys := t.TempDir(), "Darwin"
	qwen4Dir := writeTestDirModel(t, filepath.Join(tmp, "qwen4"), map[string]any{
		"model_type":   "qwen4_moe",
		"text_config":  map[string]any{"model_type": "qwen4_moe", "max_position_embeddings": 16384},
		"quantization": map[string]any{"bits": 4, "group_size": 64},
	}, nil)
	instDir := filepath.Join(tmp, "inst")
	py := makeTestMLXVenv(t, filepath.Join(instDir, "venv"), sys, "0.8.4")
	instBlank := writeTestInstallation(t, filepath.Join(instDir, "installation.json"), "mlx-lm", py, instDir, []string{instDir}, "", nil)

	rapid.Check(t, func(rt *rapid.T) {
		mode := rapid.SampledFrom([]string{"defaults", "inst_override", "host_override", "formal"}).Draw(rt, "mode")
		overrideAPC := rapid.SampledFrom([]string{"0", "1", "custom"}).Draw(rt, "overrideAPC")
		overrideDisk := rapid.SampledFrom([]string{"0", "1"}).Draw(rt, "overrideDisk")

		t.Setenv("APC_ENABLED", "")
		t.Setenv("APC_DISK_ENABLED", "")
		caseDir := t.TempDir()

		switch mode {
		case "defaults":
			plan, err := PrepareServePlanTyped(context.Background(), ServePrepareOptions{
				ModelPath: qwen4Dir, InstallationPath: instBlank, ContextSize: 4096, Port: IntPtr(48920), OutDir: filepath.Join(caseDir, "out"), System: sys,
			})
			if err != nil || plan.Environment["APC_ENABLED"] != "1" || plan.Environment["APC_DISK_ENABLED"] != "0" {
				rt.Fatalf("defaults failed: err=%v env=%v", err, plan.Environment)
			}
		case "inst_override":
			oInst := writeTestInstallation(t, filepath.Join(caseDir, "installation.json"), "mlx-lm", py, instDir, []string{instDir}, "", map[string]string{
				"APC_ENABLED": overrideAPC, "APC_DISK_ENABLED": overrideDisk,
			})
			plan, err := PrepareServePlanTyped(context.Background(), ServePrepareOptions{
				ModelPath: qwen4Dir, InstallationPath: oInst, ContextSize: 4096, Port: IntPtr(48921), OutDir: filepath.Join(caseDir, "out"), System: sys,
			})
			if err != nil || plan.Environment["APC_ENABLED"] != overrideAPC || plan.Environment["APC_DISK_ENABLED"] != overrideDisk {
				rt.Fatalf("inst override clobbered: err=%v env=%v", err, plan.Environment)
			}
		case "host_override":
			t.Setenv("APC_ENABLED", overrideAPC)
			t.Setenv("APC_DISK_ENABLED", overrideDisk)
			plan, err := PrepareServePlanTyped(context.Background(), ServePrepareOptions{
				ModelPath: qwen4Dir, InstallationPath: instBlank, ContextSize: 4096, Port: IntPtr(48922), OutDir: filepath.Join(caseDir, "out"), System: sys,
			})
			if _, has1 := plan.Environment["APC_ENABLED"]; err != nil || has1 {
				rt.Fatalf("host APC_ENABLED overwritten: err=%v env=%v", err, plan.Environment)
			}
			if _, has2 := plan.Environment["APC_DISK_ENABLED"]; has2 {
				rt.Fatalf("host APC_DISK_ENABLED overwritten: env=%v", plan.Environment)
			}
		case "formal":
			plan, err := PrepareServePlanTyped(context.Background(), ServePrepareOptions{
				ModelPath: qwen4Dir, InstallationPath: instBlank, ContextSize: 4096, Port: IntPtr(48923), OutDir: filepath.Join(caseDir, "out"), StateDir: filepath.Join(caseDir, "state"), System: sys, Formal: true,
			})
			if _, has := plan.Environment["APC_ENABLED"]; err != nil || has {
				rt.Fatalf("formal mode leaked APC defaults: err=%v env=%v", err, plan.Environment)
			}
		}
	})
}

func TestPropPrepApplyMLXVLMDefaultsNoMutation(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		t.Setenv("APC_ENABLED", "")
		t.Setenv("APC_DISK_ENABLED", "")
		k := "CUSTOM_" + rapid.StringMatching(`[A-Z]{2,6}`).Draw(rt, "k")
		v := rapid.StringMatching(`[a-z0-9]{2,8}`).Draw(rt, "v")
		in := map[string]string{k: v}
		snap := maps.Clone(in)
		out := applyMLXVLMStandaloneEnvDefaults(in)
		if !maps.Equal(in, snap) || out["APC_ENABLED"] != "1" || out["APC_DISK_ENABLED"] != "0" || out[k] != v {
			rt.Fatalf("unexpected defaults or mutation: in=%v snap=%v out=%v", in, snap, out)
		}
	})
}
