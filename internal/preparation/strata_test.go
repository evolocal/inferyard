package preparation

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
)

func TestResolvePolystrataAndStrataIsolation(t *testing.T) {
	tmp := t.TempDir()
	polyRoot := filepath.Join(tmp, "polystrata-v0.2.20")
	pyExe, polyExe, _ := makePolystrataLayout(t, polyRoot, "Darwin", true)
	polyRootReal, _ := evidence.ResolvePathStrict(polyRoot)
	polyExeReal, _ := evidence.ResolvePathStrict(polyExe)
	inst := map[string]any{
		"family": "polystrata", "executable": pyExe, "working_directory": polyRootReal,
		"runtime_roots": []string{filepath.Join(polyRootReal, "terminal", "engine-poly"), filepath.Join(polyRootReal, "terminal", "engine")},
		"environment":   map[string]any{},
	}

	gguf := writeTestGGUF(t, filepath.Join(tmp, "models", "gemma4-q4.gguf"), 12,
		ggufKV{"general.name", "Gemma4-Test"}, ggufKV{"general.architecture", "gemma4"},
		ggufKV{"gemma4.context_length", uint32(16384)}, ggufKV{"gemma4.block_count", uint32(8)},
	)
	tokDir := filepath.Join(tmp, "models", "tokenizer")
	writeBytes(t, filepath.Join(tokDir, "vocab.json"), []byte("{}"), 0o644)
	tokDirReal, _ := evidence.ResolvePathStrict(tokDir)
	outDir := filepath.Join(tmp, "out-direct")
	_ = os.MkdirAll(outDir, 0o755)
	res, err := ResolvePolystrataModel(PolystrataResolveOptions{
		Installation: inst, ModelInput: gguf, OutDir: outDir, ContextSize: IntPtr(4096),
		System: "Darwin", Port: 48857, ManagedLogPath: filepath.Join(outDir, "strata-engine.log"),
	})
	if err != nil || res.Backend != "metal" || res.ServedModel != "Gemma4-Test" || res.FallbackTokenizer != tokDirReal || res.DerivedConfig["exe"] != polyExeReal {
		t.Fatalf("direct gguf resolution failed: %+v err=%v", res, err)
	}
	// Direct GGUF with sibling mmproj companion wires strata-vision automatically unless IncludeVision=false.
	vlDir := filepath.Join(tmp, "models-vl")
	vlGGUF := writeTestGGUF(t, filepath.Join(vlDir, "gemma4-vl.gguf"), 12,
		ggufKV{"general.name", "Gemma4-VL"}, ggufKV{"general.architecture", "gemma4"},
		ggufKV{"gemma4.context_length", uint32(16384)}, ggufKV{"gemma4.block_count", uint32(4)},
	)
	vlMMProj := writeBytes(t, filepath.Join(vlDir, "mmproj-BF16.gguf"), []byte("mmproj"), 0o644)
	vlMMProjReal, _ := evidence.ResolvePathStrict(vlMMProj)
	writeJSONFixture(t, filepath.Join(vlDir, "source.json"), map[string]any{
		"definition": "remote_model_source.v3",
		"kind":       "gguf",
		"path":       "gemma4-vl.gguf",
		"companions": []map[string]any{{"role": "mmproj", "path": "mmproj-BF16.gguf"}},
	})
	resVL, err := ResolvePolystrataModel(PolystrataResolveOptions{
		Installation: inst, ModelInput: vlGGUF, OutDir: outDir, ContextSize: IntPtr(2048), System: "Darwin", Port: 48857,
	})
	if err != nil {
		t.Fatalf("direct VL gguf resolution failed: %v", err)
	}
	visCfg, _ := resVL.DerivedConfig["vision"].(map[string]any)
	if visCfg == nil || !strings.HasPrefix(strVal(visCfg["exe"]), polyRootReal) || strVal(visCfg["mmproj"]) != vlMMProjReal || strVal(visCfg["model"]) != vlGGUF {
		t.Fatalf("direct VL gguf vision config = %+v, want strata-vision + %s + %s", visCfg, vlMMProjReal, vlGGUF)
	}
	resVLNoVis, err := ResolvePolystrataModel(PolystrataResolveOptions{
		Installation: inst, ModelInput: vlGGUF, OutDir: outDir, ContextSize: IntPtr(2048), System: "Darwin", Port: 48857, IncludeVision: BoolPtr(false),
	})
	if err != nil || resVLNoVis.DerivedConfig["vision"] != nil {
		t.Fatalf("direct VL gguf IncludeVision=false = %+v err=%v", resVLNoVis.DerivedConfig, err)
	}
	buildVisDir := filepath.Join(polyRootReal, "build-vision")
	buildVisExe := writeBytes(t, filepath.Join(buildVisDir, "strata-vision"), []byte("vis-split"), 0o755)
	buildVisExeReal, _ := evidence.ResolvePathStrict(buildVisExe)
	extVis := writeBytes(t, filepath.Join(tmp, "outside", "strata-vision"), []byte("ext"), 0o755)
	polyVisLink := filepath.Join(polyRootReal, "terminal", "engine-poly", "strata-vision")
	_ = os.Remove(polyVisLink)
	_ = os.Symlink(extVis, polyVisLink)
	instNoBuildVis := map[string]any{
		"family": "polystrata", "executable": pyExe, "working_directory": polyRootReal,
		"runtime_roots": []string{filepath.Join(polyRootReal, "terminal", "engine-poly")},
	}
	resExt, err := ResolvePolystrataModel(PolystrataResolveOptions{
		Installation: instNoBuildVis, ModelInput: vlGGUF, OutDir: outDir, ContextSize: IntPtr(2048), System: "Darwin", Port: 48857,
	})
	if err != nil || resExt.DerivedConfig["vision"] != nil {
		t.Fatalf("symlinked outside strata-vision must not be selected: %+v err=%v", resExt.DerivedConfig, err)
	}
	instWithBuildVis := map[string]any{
		"family": "polystrata", "executable": pyExe, "working_directory": polyRootReal,
		"runtime_roots": []string{filepath.Join(polyRootReal, "terminal", "engine-poly"), buildVisDir},
	}
	resSplitVis, err := ResolvePolystrataModel(PolystrataResolveOptions{
		Installation: instWithBuildVis, ModelInput: vlGGUF, OutDir: outDir, ContextSize: IntPtr(2048), System: "Darwin", Port: 48857,
	})
	splitCfg, _ := resSplitVis.DerivedConfig["vision"].(map[string]any)
	if err != nil || splitCfg == nil || strVal(splitCfg["exe"]) != buildVisExeReal {
		t.Fatalf("declared build-vision strata-vision not selected: %+v err=%v", splitCfg, err)
	}
	_ = os.Remove(polyVisLink)
	writeBytes(t, polyVisLink, []byte("vis"), 0o755)
	badGGUF := writeTestGGUF(t, filepath.Join(tmp, "models", "llama.gguf"), 12, ggufKV{"general.architecture", "llama"}, ggufKV{"llama.context_length", uint32(8192)})
	_, err = ResolvePolystrataModel(PolystrataResolveOptions{Installation: inst, ModelInput: badGGUF, OutDir: outDir, ContextSize: IntPtr(4096), System: "Darwin"})
	assertPrepReason(t, err, "polystrata_gguf_architecture_unsupported")

	oldRoot := filepath.Join(tmp, "old-polystrata")
	oldExe := writeBytes(t, filepath.Join(oldRoot, "terminal", "engine-poly", "strata-poly"), []byte("old"), 0o755)
	oldVis := writeBytes(t, filepath.Join(oldRoot, "terminal", "engine-poly", "strata-vision"), []byte("oldv"), 0o755)
	cfgPath := writeJSONFixture(t, filepath.Join(tmp, "pack", "strata-gemma4.json"), map[string]any{
		"engine": "strata-poly", "exe": oldExe, "cwd": oldRoot, "model_name": "Gemma4-Pack",
		"args": []string{"--model", gguf, "--max-context", "8192", "--vision"}, "vision": map[string]any{"exe": oldVis},
	})
	resVis, err := ResolvePolystrataModel(PolystrataResolveOptions{Installation: inst, ModelInput: cfgPath, OutDir: outDir, ContextSize: IntPtr(4096), System: "Darwin", IncludeVision: BoolPtr(true)})
	if err != nil || resVis.DerivedConfig["exe"] != polyExeReal || !strings.HasPrefix(strVal(resVis.DerivedConfig["vision"].(map[string]any)["exe"]), polyRootReal) {
		t.Fatalf("rebind with vision failed: %+v err=%v", resVis.DerivedConfig, err)
	}
	resNoVis, err := ResolvePolystrataModel(PolystrataResolveOptions{Installation: inst, ModelInput: cfgPath, OutDir: outDir, ContextSize: IntPtr(4096), System: "Darwin", IncludeVision: BoolPtr(false)})
	if err != nil || resNoVis.DerivedConfig["vision"] != nil || slices.Contains(resNoVis.DerivedConfig["args"].([]string), "--vision") {
		t.Fatalf("include_vision=false failed to strip vision: %+v err=%v", resNoVis.DerivedConfig, err)
	}
	credCfg := writeJSONFixture(t, filepath.Join(tmp, "pack-cred", "strata-cred.json"), map[string]any{
		"engine": "strata-poly", "exe": polyExeReal, "api_key": "sk-secret", "args": []string{"--model", gguf, "--max-context", "4096"},
	})
	_, err = ResolvePolystrataModel(PolystrataResolveOptions{Installation: inst, ModelInput: credCfg, OutDir: outDir, ContextSize: IntPtr(4096), System: "Darwin"})
	assertPrepReason(t, err, "polystrata_plaintext_credential_rejected")

	strataRoot := filepath.Join(tmp, "strata-v0.2.26")
	strataPy, strataExe, termDir := makeStrataVersionedLayout(t, strataRoot, "Darwin")
	strataRootReal, _ := evidence.ResolvePathStrict(strataRoot)
	strataExeReal, _ := evidence.ResolvePathStrict(strataExe)
	termDirReal, _ := evidence.ResolvePathStrict(termDir)
	strataInst := writeTestInstallation(t, filepath.Join(strataRoot, "installation.json"), "strata", strataPy, strataRootReal,
		[]string{filepath.Join(strataRootReal, "terminal", "engine"), filepath.Join(termDirReal, "serve")}, "", nil)
	packDir := filepath.Join(tmp, "pack-dir")
	writeJSONFixture(t, filepath.Join(packDir, "config.json"), map[string]any{"max_position_embeddings": 16384})
	writeJSONFixture(t, filepath.Join(packDir, "tokenizer_config.json"), map[string]any{"chat_template": "ok"})
	strataCfg := writeJSONFixture(t, filepath.Join(packDir, "strata-model.json"), map[string]any{
		"exe": strataExeReal, "cwd": strataRootReal, "model_name": "Strata-Pack", "args": []string{"--pack", packDir, "--max-context", "8192"},
	})
	plan, err := PrepareServePlanTyped(context.Background(), ServePrepareOptions{ModelPath: strataCfg, InstallationPath: strataInst, ContextSize: 4096, OutDir: filepath.Join(tmp, "out-strata"), System: "Darwin"})
	if err != nil || plan.Family != "strata" || plan.ModelKind != "strata_pack" {
		t.Fatalf("PrepareServePlan strata: %+v err=%v", plan, err)
	}
	derivedPath := plan.Argv[slices.Index(plan.Argv, "--config")+1]
	raw, _ := os.ReadFile(derivedPath)
	parsed, _ := canonicaljson.ParseStrict(raw)
	digest, _ := canonicaljson.Digest(parsed, true)
	if filepath.Base(derivedPath) != "strata-serve-"+digest[:12]+".json" {
		t.Fatalf("derived config name = %s, want strata-serve-%s.json", filepath.Base(derivedPath), digest[:12])
	}
	_, err = PrepareServePlanTyped(context.Background(), ServePrepareOptions{ModelPath: strataCfg, InstallationPath: strataInst, ContextSize: 12000, OutDir: filepath.Join(tmp, "out-strata-cap"), System: "Darwin"})
	assertPrepReason(t, err, "model_context_unsupported")
	polyCfg := writeJSONFixture(t, filepath.Join(tmp, "poly-only", "strata-poly.json"), map[string]any{"engine": "strata-poly", "exe": strataExeReal, "cwd": strataRootReal, "args": []string{"--pack", packDir, "--max-context", "4096"}})
	_, err = PrepareServePlanTyped(context.Background(), ServePrepareOptions{ModelPath: polyCfg, InstallationPath: strataInst, ContextSize: 4096, OutDir: filepath.Join(tmp, "out-strata-bad"), System: "Darwin"})
	assertPrepReason(t, err, "polystrata_model_unsupported")
}

func makeStrataQ4TestEnv(t *testing.T, tmp string) (inst map[string]any, instFile, dataReal, termReal, callsLog string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell python stub requires POSIX /bin/sh")
	}
	strataRoot := filepath.Join(tmp, "strata-v0.2.26")
	dataDir := filepath.Join(tmp, "Strata-data")
	_ = os.MkdirAll(dataDir, 0o755)
	termDir := filepath.Join(strataRoot, "terminal", "0.2.26")
	for _, rel := range []string{"serve/server.py", "setup.py", "tools/qwen4_split_gguf.py", "tools/iq_pack.py"} {
		writeBytes(t, filepath.Join(termDir, filepath.FromSlash(rel)), []byte("# stub\n"), 0o644)
	}
	writeBytes(t, filepath.Join(strataRoot, ".venv", "pyvenv.cfg"), []byte("home = /usr/bin\n"), 0o644)
	q4Dir := filepath.Join(strataRoot, "components", "shapes", "q4_lite", "engine", "0.2.26-macos-arm64-metal")
	writeBytes(t, filepath.Join(q4Dir, "strata"), []byte("#!/bin/sh\nexit 0\n"), 0o755)

	trunkTensors := make([]string, 48)
	for i := range trunkTensors {
		trunkTensors[i] = fmt.Sprintf("blk.%d.attn_q.weight", i)
	}
	trunkFixture := writeTestGGUFWithTensors(t, filepath.Join(tmp, "fixture-trunk40.gguf"), []ggufKV{
		{"general.name", "Qwen4-35B-A3B"}, {"general.architecture", "qwen4exp"},
		{"qwen4exp.block_count", uint32(40)}, {"qwen4exp.expert_count", uint32(256)},
		{"qwen4exp.context_length", uint32(131072)}, {"tokenizer.chat_template", "{{ messages }}"},
	}, trunkTensors)
	callsLog = filepath.Join(tmp, "stub-calls.log")
	stub := fmt.Sprintf(`#!/bin/sh
set -eu
script="$1"; shift; out=""; has_iq1s=0; has_bf16=0
while [ $# -gt 0 ]; do
  case "$1" in --out) out="$2"; shift 2 ;; --iq1s-as-iq1m) has_iq1s=1; shift ;; --compat-bf16) has_bf16=1; shift ;; *) shift ;; esac
done
case ":${PYTHONPATH:-}:" in *":$(pwd):"*) ;; *) exit 9 ;; esac
case ":${PYTHONPATH:-}:" in *":$(pwd)/tools:"*) ;; *) exit 10 ;; esac
case "$(basename "$script")" in
  qwen4_split_gguf.py) [ "$has_iq1s" -eq 1 ] || exit 11; echo split >> %q; cp %q "$out" ;;
  iq_pack.py) [ "$has_bf16" -eq 1 ] || exit 12; echo pack >> %q; mkdir -p "$out/tokenizer"; printf '0\n' > "$out/native_experts.txt"; printf '{}\n' > "$out/tokenizer/vocab.json" ;;
  *) exit 13 ;;
esac
`, callsLog, trunkFixture, callsLog)
	pyExe := writeBytes(t, filepath.Join(strataRoot, ".venv", "bin", "python"), []byte(stub), 0o755)
	rootReal, _ := evidence.ResolvePathStrict(strataRoot)
	termReal, _ = evidence.ResolvePathStrict(termDir)
	dataReal, _ = evidence.ResolvePathStrict(dataDir)
	q4DirReal, _ := evidence.ResolvePathStrict(q4Dir)
	pyReal, _ := evidence.ResolvePathStrict(pyExe)
	roots := []string{q4DirReal, filepath.Join(termReal, "serve")}
	inst = map[string]any{"family": "strata", "executable": pyReal, "working_directory": rootReal, "data_dir": dataReal, "runtime_roots": roots, "environment": map[string]any{}}
	instFile = writeTestInstallation(t, filepath.Join(strataRoot, "installation.json"), "strata", pyReal, rootReal, roots, dataReal, nil)
	return inst, instFile, dataReal, termReal, callsLog
}

func TestResolveStrataQwen4GGUFLayoutsCacheProfileAndRejections(t *testing.T) {
	tmp := t.TempDir()
	inst, instFile, dataReal, termReal, callsLog := makeStrataQ4TestEnv(t, tmp)
	outDir := filepath.Join(tmp, "out")
	_ = os.MkdirAll(outDir, 0o755)
	countCalls := func() int {
		raw, err := os.ReadFile(callsLog)
		if err != nil || strings.TrimSpace(string(raw)) == "" {
			return 0
		}
		return len(strings.Split(strings.TrimSpace(string(raw)), "\n"))
	}

	splitDir := filepath.Join(tmp, "m", "split")
	shard1 := writeTestGGUFWithTensors(t, filepath.Join(splitDir, "Qwen4-00001-of-00002.gguf"), []ggufKV{
		{"general.name", "Qwen4-Split"}, {"general.architecture", "qwen4exp"},
		{"qwen4exp.block_count", uint32(41)}, {"qwen4exp.nextn_predict_layers", uint32(1)},
		{"qwen4exp.expert_count", uint32(256)}, {"qwen4exp.context_length", uint32(131072)},
		{"split.no", uint16(0)}, {"split.count", uint16(2)},
	}, []string{"token_embd.weight"})
	shard2 := writeTestGGUFWithTensors(t, filepath.Join(splitDir, "Qwen4-00002-of-00002.gguf"), []ggufKV{{"split.no", uint16(1)}, {"split.count", uint16(2)}}, []string{"per_layer_token_embd.weight"})
	shard2Real, _ := evidence.ResolvePathStrict(shard2)
	resSplit, err := ResolvePolystrataModel(PolystrataResolveOptions{Ctx: context.Background(), Installation: inst, ModelInput: shard1, OutDir: outDir, ContextSize: IntPtr(8192), System: "Darwin", Port: 48857})
	if err != nil || resSplit.Backend != "metal" || !strings.HasPrefix(resSplit.ModelAsset, filepath.Join(dataReal, "packs", "inferyard-gguf")) || !platforms.IsPolystrataAuxiliaryGGUF(resSplit.ModelAsset) {
		t.Fatalf("split Qwen4 failed: %+v err=%v", resSplit, err)
	}
	if v, _ := startupOptionValue(resSplit.DerivedConfig["args"].([]string), []string{"--ple-gguf"}); v != shard2Real {
		t.Fatalf("--ple-gguf = %q, want %q", v, shard2Real)
	}
	if _, ctxVal, _, _, err := config.InspectStrataPayload(resSplit.DerivedConfig, polystrataBases(inst, resSplit.ConfigPath), true); err != nil || ctxVal == nil || *ctxVal != 8192 {
		t.Fatalf("InspectStrataPayload failed: ctx=%v err=%v", ctxVal, err)
	}
	prepDir := filepath.Dir(resSplit.ModelAsset)
	profBytes, err := os.ReadFile(filepath.Join(prepDir, "expert-profile-40x256.bin"))
	if err != nil || len(profBytes) != 81944 || string(profBytes[:4]) != "STRP" || binary.LittleEndian.Uint32(profBytes[8:12]) != 40 || binary.LittleEndian.Uint32(profBytes[12:16]) != 256 {
		t.Fatalf("invalid STRP profile: len=%d err=%v", len(profBytes), err)
	}
	var stamp struct {
		Version      int    `json:"version"`
		SourceDigest string `json:"source_digest"`
	}
	if rawS, err := os.ReadFile(filepath.Join(prepDir, strataQwen4PrepStampName)); err != nil || json.Unmarshal(rawS, &stamp) != nil || stamp.Version != 1 || len(stamp.SourceDigest) != 64 {
		t.Fatalf("invalid stamp: %+v err=%v", stamp, err)
	}
	callsBefore := countCalls()
	if _, err := ResolvePolystrataModel(PolystrataResolveOptions{Ctx: context.Background(), Installation: inst, ModelInput: shard1, OutDir: outDir, ContextSize: IntPtr(8192), System: "Darwin"}); err != nil || countCalls() != callsBefore {
		t.Fatalf("expected cache hit (calls=%d -> %d) err=%v", callsBefore, countCalls(), err)
	}
	if !MatchesStrataQwen4PrepTrunk(shard1, resSplit.ModelAsset) {
		t.Fatal("MatchesStrataQwen4PrepTrunk expected true")
	}
	_ = os.Remove(shard2)
	_, err = ResolvePolystrataModel(PolystrataResolveOptions{Ctx: context.Background(), Installation: inst, ModelInput: shard1, OutDir: outDir, ContextSize: IntPtr(8192), System: "Darwin"})
	assertPrepReason(t, err, "split_gguf_incomplete")

	fableDir := filepath.Join(tmp, "m", "fable")
	fableMain := writeTestGGUFWithTensors(t, filepath.Join(fableDir, "Fable.gguf"), []ggufKV{
		{"general.name", "Fable"}, {"general.architecture", "qwen4exp"}, {"qwen4exp.block_count", uint32(41)}, {"qwen4exp.nextn_predict_layers", uint32(1)}, {"qwen4exp.expert_count", uint32(256)}, {"qwen4exp.context_length", uint32(131072)},
	}, []string{"token_embd.weight"})
	fablePLE := writeTestGGUFWithTensors(t, filepath.Join(fableDir, "PLE.gguf"), []ggufKV{{"general.architecture", "qwen4exp"}}, []string{"per_layer_token_embd.weight"})
	fablePLEReal, _ := evidence.ResolvePathStrict(fablePLE)
	writeJSONFixture(t, filepath.Join(fableDir, "source.json"), map[string]any{"definition": "remote_model_source.v3", "path": "Fable.gguf", "companions": []map[string]any{{"role": "ple", "path": "PLE.gguf"}}})
	resFable, err := ResolvePolystrataModel(PolystrataResolveOptions{Ctx: context.Background(), Installation: inst, ModelInput: fableMain, OutDir: outDir, ContextSize: IntPtr(16384), System: "Darwin"})
	if err != nil {
		t.Fatalf("external PLE layout: %v", err)
	}
	if v, _ := startupOptionValue(resFable.DerivedConfig["args"].([]string), []string{"--ple-gguf"}); v != fablePLEReal {
		t.Fatalf("--ple-gguf = %q, want %q", v, fablePLEReal)
	}
	if MatchesStrataQwen4PrepTrunk(fableMain, resSplit.ModelAsset) {
		t.Fatal("MatchesStrataQwen4PrepTrunk must reject different source")
	}

	single := writeTestGGUFWithTensors(t, filepath.Join(tmp, "m", "single.gguf"), []ggufKV{
		{"general.name", "Qwen4-Single"}, {"general.architecture", "qwen4exp"}, {"qwen4exp.block_count", uint32(40)}, {"qwen4exp.expert_count", uint32(256)}, {"qwen4exp.context_length", uint32(131072)},
	}, []string{"token_embd.weight", "per_layer_token_embd.weight"})
	if plan, err := PrepareServePlanTyped(context.Background(), ServePrepareOptions{ModelPath: single, InstallationPath: instFile, ContextSize: 8192, OutDir: filepath.Join(tmp, "out-e2e"), System: "Darwin"}); err != nil || plan.Family != "strata" || plan.ModelKind != "gguf" {
		t.Fatalf("PrepareServePlan direct Qwen4 GGUF: %+v err=%v", plan, err)
	}
	for _, tc := range []struct {
		name   string
		kvs    []ggufKV
		tensor []string
		reason string
	}{
		{"reap", []ggufKV{{"general.architecture", "qwen4exp"}, {"qwen4exp.block_count", uint32(40)}, {"qwen4exp.expert_count", uint32(192)}}, []string{"per_layer_token_embd.weight"}, "polystrata_gguf_architecture_unsupported"},
		{"32l", []ggufKV{{"general.architecture", "qwen4exp"}, {"qwen4exp.block_count", uint32(32)}, {"qwen4exp.expert_count", uint32(256)}}, []string{"per_layer_token_embd.weight"}, "polystrata_gguf_architecture_unsupported"},
		{"gemma", []ggufKV{{"general.architecture", "gemma4"}, {"gemma4.block_count", uint32(40)}}, []string{"token_embd.weight"}, "polystrata_gguf_architecture_unsupported"},
		{"no_ple", []ggufKV{{"general.architecture", "qwen4exp"}, {"qwen4exp.block_count", uint32(40)}, {"qwen4exp.expert_count", uint32(256)}}, []string{"token_embd.weight"}, "ple_companion_missing"},
	} {
		p := writeTestGGUFWithTensors(t, filepath.Join(tmp, "m", tc.name+".gguf"), tc.kvs, tc.tensor)
		_, err := ResolvePolystrataModel(PolystrataResolveOptions{Ctx: context.Background(), Installation: inst, ModelInput: p, OutDir: outDir, ContextSize: IntPtr(8192), System: "Darwin"})
		assertPrepReason(t, err, tc.reason)
	}
	_ = os.Remove(filepath.Join(termReal, "tools", "iq_pack.py"))
	_, err = ResolvePolystrataModel(PolystrataResolveOptions{Ctx: context.Background(), Installation: inst, ModelInput: single, OutDir: outDir, ContextSize: IntPtr(8192), System: "Darwin"})
	assertPrepReason(t, err, "local_engine_polystrata_engine_missing")
}
