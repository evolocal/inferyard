package preparation

import (
	"bytes"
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
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
)

func writeTestGGUFWithTensors(t *testing.T, p string, kvs []ggufKV, tensorNames []string) string {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString("GGUF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(3))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(len(tensorNames)))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(len(kvs)))
	for _, kv := range kvs {
		appendGGUFString(&buf, kv.key)
		switch v := kv.val.(type) {
		case string:
			_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
			appendGGUFString(&buf, v)
		case uint16:
			_ = binary.Write(&buf, binary.LittleEndian, uint32(2))
			_ = binary.Write(&buf, binary.LittleEndian, v)
		case uint32:
			_ = binary.Write(&buf, binary.LittleEndian, uint32(4))
			_ = binary.Write(&buf, binary.LittleEndian, v)
		case int32:
			_ = binary.Write(&buf, binary.LittleEndian, uint32(5))
			_ = binary.Write(&buf, binary.LittleEndian, v)
		default:
			t.Fatalf("unsupported gguf test value type %T", v)
		}
	}
	for i, name := range tensorNames {
		appendGGUFString(&buf, name)
		_ = binary.Write(&buf, binary.LittleEndian, uint32(1))
		_ = binary.Write(&buf, binary.LittleEndian, uint64(4096))
		_ = binary.Write(&buf, binary.LittleEndian, uint32(12))
		_ = binary.Write(&buf, binary.LittleEndian, uint64(i*4096))
	}
	return writeBytes(t, p, buf.Bytes(), 0o644)
}

type strataQ4TestEnv struct {
	inst     map[string]any
	instFile string
	rootReal string
	termReal string
	dataReal string
	callsLog string
}

func makeStrataQ4LiteTestEnv(t *testing.T, tmp, system string) strataQ4TestEnv {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell script python stub requires POSIX /bin/sh")
	}
	strataRoot := filepath.Join(tmp, "strata-v0.2.26")
	dataDir := filepath.Join(tmp, "Strata-data")
	_ = os.MkdirAll(dataDir, 0o755)
	termDir := filepath.Join(strataRoot, "terminal", "0.2.26")
	writeBytes(t, filepath.Join(termDir, "serve", "server.py"), []byte("# server\n"), 0o644)
	writeBytes(t, filepath.Join(termDir, "setup.py"), []byte("# setup\n"), 0o644)
	writeBytes(t, filepath.Join(termDir, "tools", "qwen4_split_gguf.py"), []byte("# split\n"), 0o644)
	writeBytes(t, filepath.Join(termDir, "tools", "iq_pack.py"), []byte("# pack\n"), 0o644)
	writeBytes(t, filepath.Join(strataRoot, ".venv", "pyvenv.cfg"), []byte("home = /usr/bin\n"), 0o644)

	engSub := "0.2.26-macos-arm64-metal"
	if system == "Linux" {
		engSub = "0.2.26-linux-x64-cuda"
	}
	q4Dir := filepath.Join(strataRoot, "components", "shapes", "q4_lite", "engine", engSub)
	writeBytes(t, filepath.Join(q4Dir, "strata"), []byte("#!/bin/sh\nexit 0\n"), 0o755)

	trunkTensors := make([]string, 48)
	for i := range trunkTensors {
		trunkTensors[i] = fmt.Sprintf("blk.%d.attn_q.weight", i)
	}
	trunkFixture := writeTestGGUFWithTensors(t, filepath.Join(tmp, "fixture-trunk40.gguf"), []ggufKV{
		{"general.name", "Qwen4-35B-A3B"}, {"general.architecture", "qwen4exp"},
		{"qwen4exp.block_count", uint32(40)}, {"qwen4exp.expert_count", uint32(256)},
		{"qwen4exp.context_length", uint32(131072)},
		{"tokenizer.chat_template", "{% for m in messages %}{{ m.content }}{% endfor %}"},
	}, trunkTensors)

	callsLog := filepath.Join(tmp, "stub-calls.log")
	stubScript := fmt.Sprintf(`#!/bin/sh
set -eu
script="$1"; shift; out=""; has_iq1s=0; has_bf16=0
while [ $# -gt 0 ]; do
  case "$1" in
    --out) out="$2"; shift 2 ;;
    --iq1s-as-iq1m) has_iq1s=1; shift ;;
    --compat-bf16) has_bf16=1; shift ;;
    *) shift ;;
  esac
done
case ":${PYTHONPATH:-}:" in *":$(pwd):"*) ;; *) exit 9 ;; esac
case ":${PYTHONPATH:-}:" in *":$(pwd)/tools:"*) ;; *) exit 10 ;; esac
case "$(basename "$script")" in
  qwen4_split_gguf.py) [ "$has_iq1s" -eq 1 ] || exit 11; echo split >> %q; cp %q "$out" ;;
  iq_pack.py) [ "$has_bf16" -eq 1 ] || exit 12; echo pack >> %q; mkdir -p "$out/tokenizer"; printf '0\n' > "$out/native_experts.txt"; printf '{}\n' > "$out/tokenizer/vocab.json" ;;
  *) exit 13 ;;
esac
`, callsLog, trunkFixture, callsLog)
	pyExe := writeBytes(t, filepath.Join(strataRoot, ".venv", "bin", "python"), []byte(stubScript), 0o755)

	rootReal, _ := evidence.ResolvePathStrict(strataRoot)
	termReal, _ := evidence.ResolvePathStrict(termDir)
	dataReal, _ := evidence.ResolvePathStrict(dataDir)
	q4DirReal, _ := evidence.ResolvePathStrict(q4Dir)
	pyReal, _ := evidence.ResolvePathStrict(pyExe)
	roots := []string{q4DirReal, filepath.Join(termReal, "serve")}
	inst := map[string]any{
		"family": "strata", "executable": pyReal, "working_directory": rootReal,
		"data_dir": dataReal, "runtime_roots": roots, "environment": map[string]any{},
	}
	instFile := writeTestInstallation(t, filepath.Join(strataRoot, "installation.json"), "strata", pyReal, rootReal, roots, dataReal, nil)
	return strataQ4TestEnv{inst: inst, instFile: instFile, rootReal: rootReal, termReal: termReal, dataReal: dataReal, callsLog: callsLog}
}

func countStubCalls(t *testing.T, logPath string) int {
	t.Helper()
	raw, err := os.ReadFile(logPath)
	if os.IsNotExist(err) || strings.TrimSpace(string(raw)) == "" {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return len(strings.Split(strings.TrimSpace(string(raw)), "\n"))
}

func assertFlagVal(t *testing.T, args []string, flag, want string) {
	t.Helper()
	idx := slices.Index(args, flag)
	if idx < 0 || idx+1 >= len(args) || args[idx+1] != want {
		t.Fatalf("flag %s = %v, want %q in %v", flag, idx, want, args)
	}
}

func assertInspectDerived(t *testing.T, inst map[string]any, res PolystrataResolvedModel, wantCtx int64) {
	t.Helper()
	asset, ctxVal, _, tok, err := config.InspectPolystrataPayload(res.DerivedConfig, polystrataBases(inst, res.ConfigPath), true)
	if err != nil {
		t.Fatalf("InspectPolystrataPayload: %v", err)
	}
	if asset != res.ModelAsset || ctxVal == nil || *ctxVal != wantCtx || tok != res.FallbackTokenizer {
		t.Fatalf("InspectPolystrataPayload mismatch: asset=%q want=%q ctx=%v tok=%q", asset, res.ModelAsset, ctxVal, tok)
	}
}

func TestResolveStrataQwen4GGUFAllThreePLELayoutsAndInspect(t *testing.T) {
	tmp := t.TempDir()
	env := makeStrataQ4LiteTestEnv(t, tmp, "Darwin")
	outDir := filepath.Join(tmp, "out")
	_ = os.MkdirAll(outDir, 0o755)

	// Layout 1: Split 2-shard Qwen4 GGUF (PLE tensor in shard 2).
	splitDir := filepath.Join(tmp, "models", "qwen4-split")
	shard1 := writeTestGGUFWithTensors(t, filepath.Join(splitDir, "Qwen4-35B-A3B-IQ3_S-00001-of-00002.gguf"), []ggufKV{
		{"general.name", "Qwen4-35B-A3B-Split"}, {"general.architecture", "qwen4exp"},
		{"qwen4exp.block_count", uint32(41)}, {"qwen4exp.nextn_predict_layers", uint32(1)},
		{"qwen4exp.expert_count", uint32(256)}, {"qwen4exp.context_length", uint32(131072)},
		{"split.no", uint16(0)}, {"split.count", uint16(2)},
	}, []string{"token_embd.weight", "blk.0.attn_q.weight"})
	shard2 := writeTestGGUFWithTensors(t, filepath.Join(splitDir, "Qwen4-35B-A3B-IQ3_S-00002-of-00002.gguf"), []ggufKV{
		{"split.no", uint16(1)}, {"split.count", uint16(2)},
	}, []string{"per_layer_token_embd.weight"})
	shard2Real, _ := evidence.ResolvePathStrict(shard2)

	resSplit, err := ResolvePolystrataModel(PolystrataResolveOptions{
		Ctx: context.Background(), Installation: env.inst, ModelInput: shard1, OutDir: outDir,
		ContextSize: IntPtr(8192), System: "Darwin", Port: 48857, ManagedLogPath: filepath.Join(outDir, "strata-engine.log"),
	})
	if err != nil {
		t.Fatalf("split layout: %v", err)
	}
	if resSplit.Backend != "metal" || resSplit.ServedModel != "Qwen4-35B-A3B-Split" {
		t.Fatalf("unexpected split result: %+v", resSplit)
	}
	if !strings.HasPrefix(resSplit.ModelAsset, filepath.Join(env.dataReal, "packs", "inferyard-gguf")) || !platforms.IsPolystrataAuxiliaryGGUF(resSplit.ModelAsset) {
		t.Fatalf("unexpected cache path: %q", resSplit.ModelAsset)
	}
	argsSplit := resSplit.DerivedConfig["args"].([]string)
	assertFlagVal(t, argsSplit, "--ple-gguf", shard2Real)
	assertFlagVal(t, argsSplit, "--native", resSplit.ModelAsset)
	assertFlagVal(t, argsSplit, "--native-dense-gguf", resSplit.ModelAsset)
	assertFlagVal(t, argsSplit, "--expert-cache", "auto")
	assertFlagVal(t, argsSplit, "--prefill", "4096")
	assertFlagVal(t, argsSplit, "--vram-reserve-mib", "512")
	assertFlagVal(t, argsSplit, "--spec", "2")
	assertFlagVal(t, argsSplit, "--max-context", "8192")
	if resSplit.DerivedConfig["exe"] != "component:strata-q4-lite" || resSplit.DerivedConfig["arch"] != "qwen4exp_q4_lite" ||
		resSplit.DerivedConfig["cwd"] != env.termReal || resSplit.DerivedConfig["drafting"] != "off" ||
		resSplit.DerivedConfig["effort"] != "off" || resSplit.DerivedConfig["thinking"] != "off" {
		t.Fatalf("unexpected derived fields: %+v", resSplit.DerivedConfig)
	}
	assertInspectDerived(t, env.inst, resSplit, 8192)

	if err := os.Remove(shard2); err != nil {
		t.Fatal(err)
	}
	_, err = ResolvePolystrataModel(PolystrataResolveOptions{
		Ctx: context.Background(), Installation: env.inst, ModelInput: shard1, OutDir: outDir, ContextSize: IntPtr(8192), System: "Darwin",
	})
	assertPrepReason(t, err, "split_gguf_incomplete")

	// Layout 2: External companion PLE via source.json (Fable-5 layout).
	fableDir := filepath.Join(tmp, "models", "fable-5")
	fableMain := writeTestGGUFWithTensors(t, filepath.Join(fableDir, "Fable-5-Q4_K_M.gguf"), []ggufKV{
		{"general.name", "Fable-5-Coding"}, {"general.architecture", "qwen4exp"},
		{"qwen4exp.block_count", uint32(41)}, {"qwen4exp.nextn_predict_layers", uint32(1)},
		{"qwen4exp.expert_count", uint32(256)}, {"qwen4exp.context_length", uint32(131072)},
	}, []string{"token_embd.weight"})
	fablePLE := writeTestGGUFWithTensors(t, filepath.Join(fableDir, "Qwen4-PLE-Q8_0.gguf"), []ggufKV{
		{"general.architecture", "qwen4exp"},
	}, []string{"per_layer_token_embd.weight"})
	fablePLEReal, _ := evidence.ResolvePathStrict(fablePLE)
	writeJSONFixture(t, filepath.Join(fableDir, "source.json"), map[string]any{
		"definition": "remote_model_source.v3", "path": "Fable-5-Q4_K_M.gguf",
		"companions": []map[string]any{{"role": "ple", "path": "Qwen4-PLE-Q8_0.gguf"}},
	})

	resFable, err := ResolvePolystrataModel(PolystrataResolveOptions{
		Ctx: context.Background(), Installation: env.inst, ModelInput: fableMain, OutDir: outDir, ContextSize: IntPtr(16384), System: "Darwin",
	})
	if err != nil {
		t.Fatalf("external PLE layout: %v", err)
	}
	assertFlagVal(t, resFable.DerivedConfig["args"].([]string), "--ple-gguf", fablePLEReal)
	assertInspectDerived(t, env.inst, resFable, 16384)

	if err := os.Remove(fablePLE); err != nil {
		t.Fatal(err)
	}
	_, err = ResolvePolystrataModel(PolystrataResolveOptions{
		Ctx: context.Background(), Installation: env.inst, ModelInput: fableMain, OutDir: outDir, ContextSize: IntPtr(8192), System: "Darwin",
	})
	assertPrepReason(t, err, "ple_companion_missing")

	// Layout 3: Single-file Qwen4 GGUF with embedded PLE (+ PrepareServePlan end-to-end).
	singlePath := writeTestGGUFWithTensors(t, filepath.Join(tmp, "models", "Uncensored-AD-Q4_K_M.gguf"), []ggufKV{
		{"general.name", "Qwen4-Uncensored"}, {"general.architecture", "qwen4exp"},
		{"qwen4exp.block_count", uint32(40)}, {"qwen4exp.expert_count", uint32(256)},
		{"qwen4exp.context_length", uint32(131072)},
	}, []string{"token_embd.weight", "per_layer_token_embd.weight"})
	singleReal, _ := evidence.ResolvePathStrict(singlePath)

	resSingle, err := ResolvePolystrataModel(PolystrataResolveOptions{
		Ctx: context.Background(), Installation: env.inst, ModelInput: singlePath, OutDir: outDir, ContextSize: IntPtr(8192), System: "Darwin",
	})
	if err != nil {
		t.Fatalf("single-file embedded PLE: %v", err)
	}
	assertFlagVal(t, resSingle.DerivedConfig["args"].([]string), "--ple-gguf", singleReal)
	assertInspectDerived(t, env.inst, resSingle, 8192)

	plan, err := PrepareServePlan(context.Background(), ServePrepareOptions{
		ModelPath: singlePath, InstallationPath: env.instFile, ContextSize: 8192,
		OutDir: filepath.Join(tmp, "out-serve-e2e"), System: "Darwin",
	})
	if err != nil || plan["family"] != "strata" || plan["model_kind"] != "gguf" {
		t.Fatalf("PrepareServePlan direct strata qwen4 gguf: plan=%+v err=%v", plan, err)
	}

	// Single-file without PLE tensor and without companion returns ple_companion_missing.
	noPLEPath := writeTestGGUFWithTensors(t, filepath.Join(tmp, "models", "NoPLE.gguf"), []ggufKV{
		{"general.architecture", "qwen4exp"}, {"qwen4exp.block_count", uint32(40)}, {"qwen4exp.expert_count", uint32(256)},
	}, []string{"token_embd.weight"})
	_, err = ResolvePolystrataModel(PolystrataResolveOptions{
		Ctx: context.Background(), Installation: env.inst, ModelInput: noPLEPath, OutDir: outDir, ContextSize: IntPtr(8192), System: "Darwin",
	})
	assertPrepReason(t, err, "ple_companion_missing")
}

func TestResolveStrataQwen4GGUFCacheAndProfile(t *testing.T) {
	tmp := t.TempDir()
	env := makeStrataQ4LiteTestEnv(t, tmp, "Darwin")
	modelPath := writeTestGGUFWithTensors(t, filepath.Join(tmp, "models", "Qwen4-Cache.gguf"), []ggufKV{
		{"general.name", "Qwen4-Cache"}, {"general.architecture", "qwen4exp"},
		{"qwen4exp.block_count", uint32(40)}, {"qwen4exp.expert_count", uint32(256)},
		{"qwen4exp.context_length", uint32(131072)},
	}, []string{"token_embd.weight", "per_layer_token_embd.weight"})

	outDir := filepath.Join(tmp, "out-cache")
	_ = os.MkdirAll(outDir, 0o755)
	opts := PolystrataResolveOptions{
		Ctx: context.Background(), Installation: env.inst, ModelInput: modelPath,
		OutDir: outDir, ContextSize: IntPtr(8192), System: "Darwin",
	}

	res1, err := ResolvePolystrataModel(opts)
	if err != nil || countStubCalls(t, env.callsLog) != 2 {
		t.Fatalf("1st run err=%v calls=%d (want 2)", err, countStubCalls(t, env.callsLog))
	}

	// Verify STRP profile binary (81944 bytes, header + sample entries in both tables) & stamp.
	prepDir := filepath.Dir(res1.ModelAsset)
	profBytes, err := os.ReadFile(filepath.Join(prepDir, "expert-profile-40x256.bin"))
	if err != nil || len(profBytes) != 81944 || string(profBytes[:4]) != "STRP" {
		t.Fatalf("profile err=%v len=%d", err, len(profBytes))
	}
	for i, want := range []uint32{1, 40, 256, 10240, 10240} {
		if got := binary.LittleEndian.Uint32(profBytes[4+i*4 : 8+i*4]); got != want {
			t.Fatalf("profile header[%d] = %d, want %d", i, got, want)
		}
	}
	u32At := func(idx int) uint32 { return binary.LittleEndian.Uint32(profBytes[24+idx*4 : 28+idx*4]) }
	if u32At(0) != 0 || u32At(1) != 1 || u32At(40) != (1<<16)|0 || u32At(10239) != (255<<16)|39 ||
		u32At(10240) != 0 || u32At(10241) != 40 || u32At(10240+256) != 1 || u32At(20479) != 10239 {
		t.Fatal("unexpected STRP profile entries")
	}
	var stamp strataQwen4PrepStamp
	if raw, err := os.ReadFile(filepath.Join(prepDir, strataQwen4PrepStampName)); err != nil || json.Unmarshal(raw, &stamp) != nil ||
		stamp.Version != 1 || len(stamp.SourceDigest) != 64 || stamp.SourceSize <= 0 {
		t.Fatalf("invalid stamp: %+v err=%v", stamp, err)
	}

	// 2nd run: cache hit (stub NOT re-invoked).
	res2, err := ResolvePolystrataModel(opts)
	if err != nil || countStubCalls(t, env.callsLog) != 2 || res2.ModelAsset != res1.ModelAsset {
		t.Fatalf("cache hit failed: err=%v calls=%d asset=%q", err, countStubCalls(t, env.callsLog), res2.ModelAsset)
	}

	// Source modified -> cache invalidated -> stub re-invoked.
	writeTestGGUFWithTensors(t, modelPath, []ggufKV{
		{"general.name", "Qwen4-Cache-Updated"}, {"general.architecture", "qwen4exp"},
		{"qwen4exp.block_count", uint32(40)}, {"qwen4exp.expert_count", uint32(256)},
		{"qwen4exp.context_length", uint32(131072)},
	}, []string{"token_embd.weight", "per_layer_token_embd.weight"})
	res3, err := ResolvePolystrataModel(opts)
	if err != nil || countStubCalls(t, env.callsLog) != 4 || res3.ModelAsset == res1.ModelAsset {
		t.Fatalf("cache invalidation failed: err=%v calls=%d asset=%q", err, countStubCalls(t, env.callsLog), res3.ModelAsset)
	}
}

func TestResolveStrataQwen4GGUFRejections(t *testing.T) {
	tmp := t.TempDir()
	env := makeStrataQ4LiteTestEnv(t, tmp, "Darwin")
	outDir := filepath.Join(tmp, "out")
	_ = os.MkdirAll(outDir, 0o755)
	run := func(inst map[string]any, model string) error {
		_, err := ResolvePolystrataModel(PolystrataResolveOptions{
			Ctx: context.Background(), Installation: inst, ModelInput: model, OutDir: outDir, ContextSize: IntPtr(8192), System: "Darwin",
		})
		return err
	}

	// REAP (expert_count != 256), wrong trunk block count, and non-qwen4exp on Strata.
	reap := writeTestGGUFWithTensors(t, filepath.Join(tmp, "m", "reap.gguf"), []ggufKV{
		{"general.architecture", "qwen4exp"}, {"qwen4exp.block_count", uint32(40)}, {"qwen4exp.expert_count", uint32(192)},
	}, []string{"token_embd.weight", "per_layer_token_embd.weight"})
	assertPrepReason(t, run(env.inst, reap), "polystrata_gguf_architecture_unsupported")

	wrongBlocks := writeTestGGUFWithTensors(t, filepath.Join(tmp, "m", "32l.gguf"), []ggufKV{
		{"general.architecture", "qwen4exp"}, {"qwen4exp.block_count", uint32(32)}, {"qwen4exp.expert_count", uint32(256)},
	}, []string{"token_embd.weight", "per_layer_token_embd.weight"})
	assertPrepReason(t, run(env.inst, wrongBlocks), "polystrata_gguf_architecture_unsupported")

	gemma := writeTestGGUFWithTensors(t, filepath.Join(tmp, "m", "gemma4.gguf"), []ggufKV{
		{"general.architecture", "gemma4"}, {"gemma4.block_count", uint32(40)},
	}, []string{"token_embd.weight"})
	assertPrepReason(t, run(env.inst, gemma), "polystrata_gguf_architecture_unsupported")

	// qwen4exp on PolyStrata still requires config.
	polyRoot := filepath.Join(tmp, "polystrata-v0.2.20")
	polyPy, _, _ := makePolystrataLayout(t, polyRoot, "Darwin", false)
	polyRootReal, _ := evidence.ResolvePathStrict(polyRoot)
	polyInst := map[string]any{"family": "polystrata", "executable": polyPy, "working_directory": polyRootReal}
	validQwen4 := writeTestGGUFWithTensors(t, filepath.Join(tmp, "m", "qwen4-ok.gguf"), []ggufKV{
		{"general.architecture", "qwen4exp"}, {"qwen4exp.block_count", uint32(40)}, {"qwen4exp.expert_count", uint32(256)},
	}, []string{"token_embd.weight", "per_layer_token_embd.weight"})
	assertPrepReason(t, run(polyInst, validQwen4), "polystrata_config_required")

	// Missing q4_lite engine binary or missing prep tools return local_engine_polystrata_engine_missing.
	noQ4Root := filepath.Join(tmp, "strata-no-q4")
	pyNoQ4, _, termNoQ4 := makeStrataVersionedLayout(t, noQ4Root, "Darwin")
	writeBytes(t, filepath.Join(termNoQ4, "tools", "qwen4_split_gguf.py"), []byte("# split\n"), 0o644)
	writeBytes(t, filepath.Join(termNoQ4, "tools", "iq_pack.py"), []byte("# pack\n"), 0o644)
	noQ4Real, _ := evidence.ResolvePathStrict(noQ4Root)
	assertPrepReason(t, run(map[string]any{"family": "strata", "executable": pyNoQ4, "working_directory": noQ4Real}, validQwen4),
		"local_engine_polystrata_engine_missing")

	if err := os.Remove(filepath.Join(env.termReal, "tools", "iq_pack.py")); err != nil {
		t.Fatal(err)
	}
	assertPrepReason(t, run(env.inst, validQwen4), "local_engine_polystrata_engine_missing")
}

func TestMatchesStrataQwen4PrepTrunk(t *testing.T) {
	tmp := t.TempDir()
	env := makeStrataQ4LiteTestEnv(t, tmp, "Darwin")
	outDir := filepath.Join(tmp, "out")
	_ = os.MkdirAll(outDir, 0o755)
	srcA := writeTestGGUFWithTensors(t, filepath.Join(tmp, "models", "qwen4-a.gguf"), []ggufKV{
		{"general.architecture", "qwen4exp"}, {"qwen4exp.block_count", uint32(41)},
		{"qwen4exp.nextn_predict_layers", uint32(1)}, {"qwen4exp.expert_count", uint32(256)},
	}, []string{"token_embd.weight", "per_layer_token_embd.weight"})
	srcB := writeTestGGUFWithTensors(t, filepath.Join(tmp, "models", "qwen4-b.gguf"), []ggufKV{
		{"general.architecture", "qwen4exp"}, {"qwen4exp.block_count", uint32(41)},
		{"qwen4exp.nextn_predict_layers", uint32(1)}, {"qwen4exp.expert_count", uint32(256)},
	}, []string{"token_embd.weight", "per_layer_token_embd.weight"})

	resolved, err := ResolvePolystrataModel(PolystrataResolveOptions{
		Ctx: context.Background(), Installation: env.inst, ModelInput: srcA, OutDir: outDir, ContextSize: IntPtr(8192), System: "Darwin",
	})
	if err != nil {
		t.Fatalf("ResolvePolystrataModel: %v", err)
	}
	if !MatchesStrataQwen4PrepTrunk(srcA, resolved.ModelAsset) {
		t.Fatalf("expected MatchesStrataQwen4PrepTrunk(%q, %q) = true", srcA, resolved.ModelAsset)
	}
	if MatchesStrataQwen4PrepTrunk(srcB, resolved.ModelAsset) {
		t.Fatal("MatchesStrataQwen4PrepTrunk must reject a different source GGUF")
	}
	if MatchesStrataQwen4PrepTrunk(srcA, srcB) {
		t.Fatal("MatchesStrataQwen4PrepTrunk must reject an arbitrary non-trunk GGUF")
	}
	stampPath := filepath.Join(filepath.Dir(resolved.ModelAsset), strataQwen4PrepStampName)
	writeBytes(t, stampPath, []byte(`{"version":1,"source_digest":"deadbeef","source_size":1}`), 0o644)
	if MatchesStrataQwen4PrepTrunk(srcA, resolved.ModelAsset) {
		t.Fatal("MatchesStrataQwen4PrepTrunk must reject a tampered prep stamp")
	}
}
