package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"inferyard/internal/platforms"

	"pgregory.net/rapid"
)

func TestPropPolystrataModelDedupSplitShardsAndMetadata(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "ps-data")
		outsideDir := filepath.Join(root, "outside")
		propDAMkdir(t, dataDir, outsideDir)
		canonDataDir, _ := canonical(dataDir)
		canonOutside, _ := canonical(outsideDir)

		coveredGGUF := filepath.Join(canonDataDir, "covered.gguf")
		uncoveredInside := filepath.Join(canonDataDir, "other.gguf")
		outsideGGUF := filepath.Join(canonOutside, "ext.gguf")
		packCfg := filepath.Join(canonDataDir, "strata-a.json")

		scope := polystrataDedupeScope{
			dataDirs:     []string{canonDataDir},
			coveredFiles: map[string]bool{coveredGGUF: true},
		}
		entries := []registryEntry{
			{path: coveredGGUF, model: ModelAsset{Format: "gguf"}},
			{path: uncoveredInside, model: ModelAsset{Format: "gguf"}},
			{path: outsideGGUF, model: ModelAsset{Format: "gguf"}},
			{path: packCfg, model: ModelAsset{Format: "strata_pack"}},
		}
		dedupe := func(in []registryEntry) []registryEntry {
			return slices.DeleteFunc(slices.Clone(in), func(e registryEntry) bool {
				return e.model.Format == "gguf" && scope.covers(e.path)
			})
		}
		perm := rapid.Permutation(entries).Draw(rt, "entriesPerm")
		once := dedupe(perm)
		twice := dedupe(once)
		if !reflect.DeepEqual(once, twice) {
			rt.Fatalf("polystrata dedupe is not idempotent")
		}
		for _, e := range once {
			if e.path == coveredGGUF {
				rt.Fatalf("covered GGUF %s was not deduplicated", coveredGGUF)
			}
		}
		if len(once) != 3 {
			rt.Fatalf("expected 3 surviving entries, got %d", len(once))
		}

		splitDir := filepath.Join(root, "shards")
		propDAMkdir(t, splitDir)
		mode := rapid.SampledFrom([]string{"complete", "missing", "symlink", "over256"}).Draw(rt, "shardMode")
		if mode == "over256" {
			p := filepath.Join(splitDir, "big-00001-of-00257.gguf")
			mustWriteFile(t, p, []byte("x"), 0o600)
			if _, ok := expandSplitGGUFShardsMode(p, true); ok {
				rt.Fatalf("expandSplitGGUFShardsMode accepted total=257 > 256")
			}
		} else {
			tot := rapid.IntRange(2, 5).Draw(rt, "tot")
			defectIdx := rapid.IntRange(1, tot).Draw(rt, "defectIdx")
			var expectedTotal int64
			for i := 1; i <= tot; i++ {
				sp := filepath.Join(splitDir, fmt.Sprintf("m-%05d-of-%05d.gguf", i, tot))
				if mode == "missing" && i == defectIdx && i != 1 {
					continue
				}
				if mode == "symlink" && i == defectIdx {
					target := filepath.Join(root, "real.gguf")
					mustWriteFile(t, target, []byte("sym"), 0o600)
					if err := os.Symlink(target, sp); err != nil {
						rt.Fatalf("symlink shard: %v", err)
					}
					continue
				}
				sz := int64(10 + i*7)
				mustWriteFile(t, sp, make([]byte, sz), 0o600)
				expectedTotal += sz
			}
			primary := filepath.Join(splitDir, fmt.Sprintf("m-00001-of-%05d.gguf", tot))
			if mode == "missing" && defectIdx == 1 {
				_ = os.Remove(primary)
			}
			gotShards, ok := expandSplitGGUFShardsMode(primary, true)
			if mode == "complete" {
				if !ok || len(gotShards) != tot {
					rt.Fatalf("complete split shards failed: len=%d ok=%v", len(gotShards), ok)
				}
				var sum int64
				for _, sh := range gotShards {
					sum += sh.size
				}
				if sum != expectedTotal {
					rt.Fatalf("shard byte sum = %d, want %d", sum, expectedTotal)
				}
			} else if ok {
				rt.Fatalf("expandSplitGGUFShardsMode(%s) unexpectedly returned ok=true", mode)
			}
		}

		argCtx := rapid.SampledFrom([]string{"", "0", "-4096", "abc", "8192", "32768"}).Draw(rt, "argCtx")
		useEq := rapid.Bool().Draw(rt, "useEq")
		weightFile := filepath.Join(canonDataDir, "w.gguf")
		mustWriteFile(t, weightFile, []byte("weights"), 0o600)
		args := []string{"--model", weightFile}
		if argCtx != "" {
			if useEq {
				args = append(args, "--max-context="+argCtx)
			} else {
				args = append(args, "--max-context", argCtx)
			}
		}
		var cfgCtx *int64
		if rapid.Bool().Draw(rt, "hasCfgCtx") {
			v := rapid.SampledFrom([]int64{-1, 0, 4096, 16384}).Draw(rt, "cfgCtxVal")
			cfgCtx = &v
		}
		dnIn := rapid.SampledFrom([]string{"", "  ", "  My   Model \t 4B  "}).Draw(rt, "dn")
		mnIn := rapid.SampledFrom([]string{"", " ", "fallback-model"}).Draw(rt, "mn")
		doc := map[string]any{
			"exe":          "/usr/bin/strata-poly",
			"args":         args,
			"display_name": dnIn,
			"model_name":   mnIn,
		}
		if cfgCtx != nil {
			doc["context"] = *cfgCtx
		}
		propDAWriteJSON(t, filepath.Join(canonDataDir, "strata-demo.json"), doc)
		scanned, _ := scanPolystrataModelConfigs(nil, []string{canonDataDir})
		if len(scanned) != 1 {
			rt.Fatalf("scanPolystrataModelConfigs returned %d entries, want 1", len(scanned))
		}
		gotCtx := scanned[0].model.ContextLength
		if gotCtx != nil && *gotCtx <= 0 {
			rt.Fatalf("scanned ContextLength returned non-positive %d", *gotCtx)
		}
		if argCtx == "8192" || argCtx == "32768" {
			want := int64(8192)
			if argCtx == "32768" {
				want = 32768
			}
			if gotCtx == nil || *gotCtx != want {
				rt.Fatalf("expected arg --max-context=%d to take precedence, got %v", want, gotCtx)
			}
		} else if cfgCtx != nil && *cfgCtx > 0 {
			if gotCtx == nil || *gotCtx != *cfgCtx {
				rt.Fatalf("expected cfgContext=%d fallback, got %v", *cfgCtx, gotCtx)
			}
		} else if gotCtx != nil {
			rt.Fatalf("expected nil context length, got %d", *gotCtx)
		}

		dn := scanned[0].model.Name
		if strings.TrimSpace(dn) == "" || strings.Contains(dn, "  ") {
			rt.Fatalf("scanned displayName returned invalid %q", dn)
		}
	})
}

func TestPropPolystrataMemoryArgsProbeAndAuxGGUF(t *testing.T) {
	var payloadBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(payloadBody)
	}))
	defer srv.Close()

	rapid.Check(t, func(rt *rapid.T) {
		root := t.TempDir()
		mainFile := filepath.Join(root, "weights.gguf")
		pleFile := filepath.Join(root, "qwen-ple-q4.gguf")
		mtpDir := filepath.Join(root, "mtp")
		mtpRT := filepath.Join(mtpDir, "rt")
		propDAMkdir(t, mtpRT)
		mustWriteFile(t, filepath.Join(mtpDir, "mtp-manifest.json"), []byte("{}"), 0o600)
		mtpGGUF := filepath.Join(mtpDir, "mtp-head.gguf")

		mainSz := rapid.Int64Range(100, 10000).Draw(rt, "mainSz")
		pleSz := rapid.Int64Range(100, 10000).Draw(rt, "pleSz")
		mtpSz := rapid.Int64Range(100, 10000).Draw(rt, "mtpSz")
		mustWriteFile(t, mainFile, make([]byte, mainSz), 0o600)
		mustWriteFile(t, pleFile, make([]byte, pleSz), 0o600)
		mustWriteFile(t, mtpGGUF, make([]byte, mtpSz), 0o600)

		canonMain, canonPLE := cleanOrCanonical(mainFile), cleanOrCanonical(pleFile)
		canonRT, canonMTPDir := cleanOrCanonical(mtpRT), cleanOrCanonical(mtpDir)

		_, _, resBase, okBase := resolveStrataConfigAssets([]string{"--model", canonMain}, nil, "", root, root, root, true)
		_, dirsAux, resAux, okAux := resolveStrataConfigAssets([]string{"--model", canonMain, "--ple-gguf", canonPLE, "--mtp", canonRT}, nil, "", root, root, root, true)
		if !okBase || !okAux {
			rt.Fatalf("resolveStrataConfigAssets failed: okBase=%v okAux=%v", okBase, okAux)
		}
		if !slices.Contains(dirsAux, canonMTPDir) {
			rt.Fatalf("expected expanded mtp dir %q in %v", canonMTPDir, dirsAux)
		}
		if resBase < 0 || resBase > mainSz || resAux < 0 || resAux > mainSz+pleSz+mtpSz || resAux > resBase+2 {
			rt.Fatalf("resident bytes invariant violated: base=%d aux=%d main=%d", resBase, resAux, mainSz)
		}
		if !platforms.IsPolystrataAuxiliaryGGUF(mtpGGUF) ||
			!platforms.IsPolystrataAuxiliaryGGUF(filepath.Join(root, "polystrata-data", "packs", "ple.gguf")) ||
			!platforms.IsPolystrataAuxiliaryGGUF(filepath.Join(root, "polystrata-data", "mtp-v2", "draft.gguf")) ||
			platforms.IsPolystrataAuxiliaryGGUF(mainFile) {
			rt.Fatalf("IsPolystrataAuxiliaryGGUF misclassified auxiliary vs primary GGUF")
		}
		ma := ModelAsset{SizeBytes: ptr(mainSz + pleSz), ResidentBytes: ptr(resAux)}
		if eff := ma.EffectiveMemoryBytes(); eff == nil || *eff != resAux {
			rt.Fatalf("EffectiveMemoryBytes = %v, want %d", eff, resAux)
		}

		family := rapid.SampledFrom([]string{"", "llama-cpp", "polystrata", "strata", "vllm", "mlx-lm", "omlx"}).Draw(rt, "family")
		gpuLayers := rapid.IntRange(0, 99).Draw(rt, "gpuLayers")
		threads := rapid.IntRange(1, 32).Draw(rt, "threads")
		out := applyStandaloneArgs(Startup{Family: family, Args: []string{"--port", "8080"}}, StandaloneStartRequest{
			Engine: "e", Model: "m", GPULayers: &gpuLayers, Threads: &threads,
		})
		hasLlamaFlag := slices.ContainsFunc(out.Args, func(a string) bool {
			return a == "--n-gpu-layers" || a == "-ngl" || a == "--threads" || a == "-t"
		})
		if isLlamaFamily(family) != hasLlamaFlag {
			rt.Fatalf("family=%q isLlamaFamily=%v but hasLlamaFlag=%v (args=%v)", family, isLlamaFamily(family), hasLlamaFlag, out.Args)
		}

		genText := func(label string) string {
			kind := rapid.IntRange(0, 3).Draw(rt, label)
			switch kind {
			case 0:
				return ""
			case 1:
				return "   "
			case 2:
				return strings.Repeat("中", rapid.IntRange(1, 10).Draw(rt, label+"_short"))
			default:
				return strings.Repeat("🚀", rapid.IntRange(161, 240).Draw(rt, label+"_long"))
			}
		}
		content := genText("content")
		textField := genText("text")
		reasoningContent := genText("reasoningContent")
		reasoning := genText("reasoning")

		payloadBody, _ = json.Marshal(map[string]any{
			"choices": []map[string]any{{
				"text": textField,
				"message": map[string]any{
					"content":           content,
					"reasoning_content": reasoningContent,
					"reasoning":         reasoning,
				},
			}},
		})
		res := TestServiceEndpoint(context.Background(), srv.URL, "m")
		if !res.OK {
			rt.Fatalf("TestServiceEndpoint failed: %+v", res)
		}
		reply := res.Reply
		if !utf8.ValidString(reply) {
			rt.Fatalf("TestServiceEndpoint produced invalid UTF-8")
		}
		if rc := utf8.RuneCountInString(reply); rc > 161 {
			rt.Fatalf("TestServiceEndpoint rune count %d > 161", rc)
		}
		var wantSrc string
		for _, cand := range []string{content, textField, reasoningContent, reasoning} {
			if tr := strings.TrimSpace(cand); tr != "" {
				wantSrc = tr
				break
			}
		}
		if wantSrc == "" {
			if reply != "" {
				rt.Fatalf("expected empty reply, got %q", reply)
			}
		} else if runes := []rune(wantSrc); len(runes) > 160 {
			want := string(runes[:160]) + "…"
			if reply != want {
				rt.Fatalf("truncated reply mismatch: got len=%d want len=%d", utf8.RuneCountInString(reply), utf8.RuneCountInString(want))
			}
		} else if reply != wantSrc {
			rt.Fatalf("reply = %q, want %q", reply, wantSrc)
		}
	})
}

func TestPropStrataMTPSidecarHidingAndRefFlags(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "ps-data")
		propDAMkdir(t, dataDir)
		canonDataDir, _ := canonical(dataDir)

		firstSeg := rapid.SampledFrom([]string{"packs", "PACKS", "models", "mtp", "MTP-v2", "weights"}).Draw(rt, "firstSeg")
		midSeg := rapid.SampledFrom([]string{"sub", "mtp", "MTP", "mtp-head", "MTP-draft", "layers"}).Draw(rt, "midSeg")
		leaf := rapid.SampledFrom([]string{"model.gguf", "sidecar.gguf", "mtp-head.gguf"}).Draw(rt, "leaf")

		fullPath := filepath.Join(canonDataDir, firstSeg, midSeg, leaf)
		isMTPDir := func(seg string) bool {
			lo := strings.ToLower(seg)
			return lo == "mtp" || strings.HasPrefix(lo, "mtp-")
		}
		wantAux := strings.EqualFold(firstSeg, "packs") || isMTPDir(firstSeg) || isMTPDir(midSeg)

		scope := polystrataDedupeScope{dataDirs: []string{canonDataDir}, coveredFiles: map[string]bool{}}
		if gotCovers := scope.covers(fullPath); gotCovers != wantAux {
			rt.Fatalf("polystrataDedupeScope.covers(%q) = %v, want %v", fullPath, gotCovers, wantAux)
		}

		cfgDir := filepath.Join(root, "cfg")
		propDAMkdir(t, cfgDir, filepath.Join(cfgDir, "packdir"), filepath.Join(cfgDir, "tokdir"), filepath.Join(cfgDir, "models", "mtp-dir"))
		mustWriteFile(t, filepath.Join(cfgDir, "a-00001-of-00002.gguf"), []byte("a1"), 0o600)
		mustWriteFile(t, filepath.Join(cfgDir, "a-00002-of-00002.gguf"), []byte("a2"), 0o600)
		mustWriteFile(t, filepath.Join(cfgDir, "b.gguf"), []byte("bb"), 0o600)
		mustWriteFile(t, filepath.Join(cfgDir, "c.gguf"), []byte("cc"), 0o600)
		mustWriteFile(t, filepath.Join(cfgDir, "ple-00001-of-00002.gguf"), []byte("p1"), 0o600)
		mustWriteFile(t, filepath.Join(cfgDir, "ple-00002-of-00002.gguf"), []byte("p2"), 0o600)
		mustWriteFile(t, filepath.Join(cfgDir, "embd.gguf"), []byte("ee"), 0o600)
		mustWriteFile(t, filepath.Join(cfgDir, "mm.gguf"), []byte("mm"), 0o600)
		mustWriteFile(t, filepath.Join(cfgDir, "packdir", "p.bin"), []byte("pb"), 0o600)
		mustWriteFile(t, filepath.Join(cfgDir, "tokdir", "tok.json"), []byte("{}"), 0o600)
		mustWriteFile(t, filepath.Join(cfgDir, "models", "mtp-dir", "head.bin"), []byte("hb"), 0o600)

		mtpNumeric := rapid.Bool().Draw(rt, "mtpNumeric")
		mtpVal := "models/mtp-dir"
		if mtpNumeric {
			mtpVal = fmt.Sprintf("%d", rapid.IntRange(0, 8).Draw(rt, "mtpInt"))
		}
		args := []string{
			"--model", "a-00001-of-00002.gguf",
			"--native", "b.gguf",
			"--draft-model", "c.gguf",
			"--ple-gguf", "ple-00001-of-00002.gguf",
			"--embd-gguf", "embd.gguf",
			"--mmproj", "mm.gguf",
			"--pack", "packdir",
			"--mtp", mtpVal,
		}
		rawMap := map[string]any{"tokenizer": "tokdir"}
		files, dirs, _, ok := resolveStrataConfigAssets(args, rawMap, "", cfgDir, cfgDir, cfgDir, true)
		if !ok {
			rt.Fatalf("resolveStrataConfigAssets failed for valid refs (mtpNumeric=%v)", mtpNumeric)
		}
		fileSet := map[string]bool{}
		for _, f := range files {
			fileSet[filepath.Base(f.path)] = true
		}
		if !fileSet["a-00001-of-00002.gguf"] || !fileSet["a-00002-of-00002.gguf"] {
			rt.Fatalf("--model failed to expand split shards: %v", fileSet)
		}
		if !fileSet["ple-00001-of-00002.gguf"] || fileSet["ple-00002-of-00002.gguf"] {
			rt.Fatalf("--ple-gguf should not expand split shards: %v", fileSet)
		}
		for _, reqFile := range []string{"b.gguf", "c.gguf", "embd.gguf", "mm.gguf"} {
			if !fileSet[reqFile] {
				rt.Fatalf("missing resolved file %q in %v", reqFile, fileSet)
			}
		}
		dirBases := map[string]bool{}
		for _, d := range dirs {
			dirBases[filepath.Base(d)] = true
		}
		if !dirBases["packdir"] || !dirBases["tokdir"] {
			rt.Fatalf("missing directory refs packdir/tokdir in %v", dirBases)
		}
		if mtpNumeric == dirBases["mtp-dir"] {
			rt.Fatalf("mtp-dir presence = %v, want %v (mtpNumeric=%v)", dirBases["mtp-dir"], !mtpNumeric, mtpNumeric)
		}
	})
}
