package platforms

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"inferyard/internal/catalog"
	"inferyard/internal/config"
)

func TestPropPlatformsMemoryCheckNoPersonalToolsProtected(t *testing.T) {
	removedApps := []string{"lody", "kimi", "kimicu", "grok bot", "uuremote", "magpie", "clash verge"}
	removedWinNames := []string{"lody.exe", "kimi.exe", "kimicu.exe", "grokbot.exe", "dimagent.exe", "uuremote.exe"}
	coreProtectedApps := []string{"cursor", "visual studio code", "terminal", "iterm2", "lm studio", "omlx", "rustdesk"}
	coreProtectedBins := []string{"codex", "claude", "llama-server", "ollama", "sshd", "ssh"}

	rapid.Check(t, func(rt *rapid.T) {
		uid := rapid.IntRange(501, 2000).Draw(rt, "uid")
		pid := rapid.IntRange(100, 99999).Draw(rt, "pid")
		app := rapid.SampledFrom(removedApps).Draw(rt, "removedApp")
		if rapid.Bool().Draw(rt, "upperApp") {
			app = strings.ToUpper(app)
		}
		if memProtectedApps[strings.ToLower(app)] {
			rt.Fatalf("removed personal app %q still present in memProtectedApps", app)
		}
		if memProtectedBinaries["lody"] {
			rt.Fatal("removed personal binary lody still present in memProtectedBinaries")
		}
		if memWindowsProtectedParts[".lody"] {
			rt.Fatal("removed personal path part .lody still present in memWindowsProtectedParts")
		}

		sub := rapid.StringMatching(`[a-z0-9_-]{2,8}`).Draw(rt, "sub")
		lodyPath := "/Users/alice/.lody/" + sub + "/helper"
		lodyBinPath := "/Users/alice/bin/lody"
		rowMacLody := &memRawRow{PID: pid, UID: &uid, Executable: &lodyPath}
		if reason := memMacOSProtectedReason(rowMacLody, uid); reason != "" {
			rt.Fatalf("memMacOSProtectedReason(%q) = %q, want empty", lodyPath, reason)
		}
		rowMacBin := &memRawRow{PID: pid, UID: &uid, Executable: &lodyBinPath}
		if reason := memMacOSProtectedReason(rowMacBin, uid); reason != "" {
			rt.Fatalf("memMacOSProtectedReason(%q) = %q, want empty", lodyBinPath, reason)
		}
		rowMacBundle := &memRawRow{PID: pid, UID: &uid, Bundle: &memBundleInfo{Name: app}}
		if reason := memMacOSProtectedReason(rowMacBundle, uid); reason != "" {
			rt.Fatalf("memMacOSProtectedReason(bundle=%q) = %q, want empty", app, reason)
		}

		winName := rapid.SampledFrom(removedWinNames).Draw(rt, "winName")
		if memWindowsProtectedNames[winName] {
			rt.Fatalf("removed Windows binary %q still present in memWindowsProtectedNames", winName)
		}
		owner := "DOMAIN\\alice"
		sess := 1
		winExe := `C:\Users\alice\.lody\` + sub + `\` + winName
		snap := &memSnapshot{CallerOwner: &owner, CallerSession: &sess}
		rowWin := &memRawRow{PID: pid, Name: winName, Owner: &owner, Session: &sess, Executable: &winExe}
		if reason := memWinProtectedReason(rowWin, snap); reason != "" {
			rt.Fatalf("memWinProtectedReason(%q, %q) = %q, want empty", winName, winExe, reason)
		}

		keepApp := rapid.SampledFrom(coreProtectedApps).Draw(rt, "keepApp")
		if reason := memMacOSProtectedReason(&memRawRow{PID: pid, UID: &uid, Bundle: &memBundleInfo{Name: keepApp}}, uid); reason == "" {
			rt.Fatalf("core protected app %q lost protection", keepApp)
		}
		keepBin := rapid.SampledFrom(coreProtectedBins).Draw(rt, "keepBin")
		keepPath := "/usr/local/bin/" + keepBin
		if reason := memMacOSProtectedReason(&memRawRow{PID: pid, UID: &uid, Executable: &keepPath}, uid); reason == "" {
			rt.Fatalf("core protected binary %q lost protection", keepBin)
		}
	})
}

func TestPropPlatformsShardedGGUFMMProjCompanionResolution(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		tmp := t.TempDir()
		stem := "Model-" + rapid.StringMatching(`[A-Za-z0-9]{3,8}`).Draw(rt, "stem")
		shardCount := rapid.IntRange(2, 5).Draw(rt, "shardCount")
		mmprojPresent := rapid.Bool().Draw(rt, "mmprojPresent")
		pleMissing := rapid.Bool().Draw(rt, "pleMissing")
		splitIncomplete := rapid.Bool().Draw(rt, "splitIncomplete")

		shard1Name := fmt.Sprintf("%s-00001-of-%05d.gguf", stem, shardCount)
		mmprojName := "mmproj-" + rapid.StringMatching(`[A-Za-z0-9]{3,6}`).Draw(rt, "mmTag") + ".gguf"
		pleName := "ple-" + rapid.StringMatching(`[A-Za-z0-9]{3,6}`).Draw(rt, "pleTag") + ".gguf"

		var files []ggufFileSize
		var baseTotal int64
		for i := 1; i <= shardCount; i++ {
			name := fmt.Sprintf("%s-%05d-of-%05d.gguf", stem, i, shardCount)
			sz := rapid.IntRange(16, 128).Draw(rt, fmt.Sprintf("shardSz_%d", i))
			p := filepath.Join(tmp, name)
			if err := os.WriteFile(p, make([]byte, sz), 0o600); err != nil {
				rt.Fatalf("write shard: %v", err)
			}
			res := safeResolveText(p)
			files = append(files, ggufFileSize{path: res, size: int64(sz)})
			baseTotal += int64(sz)
		}

		mmprojSize := int64(rapid.IntRange(32, 256).Draw(rt, "mmprojSz"))
		if mmprojPresent {
			if err := os.WriteFile(filepath.Join(tmp, mmprojName), make([]byte, mmprojSize), 0o600); err != nil {
				rt.Fatalf("write mmproj: %v", err)
			}
		}

		companions := []map[string]any{{"role": "mmproj", "path": mmprojName}}
		if pleMissing {
			companions = append(companions, map[string]any{"role": "ple", "path": pleName})
		}
		srcDoc := map[string]any{
			"definition": "remote_model_source.v3",
			"kind":       "gguf",
			"path":       shard1Name,
			"companions": companions,
		}
		rawSrc, _ := json.Marshal(srcDoc)
		if err := os.WriteFile(filepath.Join(tmp, "source.json"), rawSrc, 0o600); err != nil {
			rt.Fatalf("write source.json: %v", err)
		}

		shard1Path := filepath.Join(tmp, shard1Name)
		comp := config.ResolveModelCompanions(shard1Path)
		info := map[string]any{
			"status":                  "available",
			"size_bytes":              baseTotal,
			"chat_template_available": true,
		}
		if splitIncomplete {
			info["status"] = "unavailable"
			info["reason"] = "split_gguf_incomplete"
		}

		outFiles := applyCompanionsToGGUFEntry(info, files, comp)

		switch {
		case splitIncomplete:
			if info["reason"] != "split_gguf_incomplete" {
				rt.Fatalf("split_gguf_incomplete reason overwritten: %#v", info)
			}
		case pleMissing:
			if info["status"] != "unavailable" || info["reason"] != "ple_companion_missing" {
				rt.Fatalf("missing PLE priority broken: %#v", info)
			}
			if _, has := info["chat_template_available"]; has {
				rt.Fatalf("chat_template_available should be deleted on missing companion: %#v", info)
			}
		case !mmprojPresent:
			if info["status"] != "unavailable" || info["reason"] != "mmproj_companion_missing" {
				rt.Fatalf("missing mmproj should mark unavailable/mmproj_companion_missing: %#v", info)
			}
			if _, has := info["chat_template_available"]; has {
				rt.Fatalf("chat_template_available should be deleted on missing mmproj: %#v", info)
			}
		default:
			if info["status"] != "available" {
				rt.Fatalf("present mmproj should stay available: %#v", info)
			}
			if gotSize := asInt64Default(info["size_bytes"], 0); gotSize != baseTotal+mmprojSize {
				rt.Fatalf("size_bytes = %d, want %d (base %d + mmproj %d)", gotSize, baseTotal+mmprojSize, baseTotal, mmprojSize)
			}
			if len(outFiles) != shardCount+1 {
				rt.Fatalf("outFiles len = %d, want %d", len(outFiles), shardCount+1)
			}
			outAgain := applyCompanionsToGGUFEntry(info, outFiles, comp)
			if len(outAgain) != len(outFiles) || asInt64Default(info["size_bytes"], 0) != baseTotal+mmprojSize {
				rt.Fatalf("re-applying companions duplicated files/size: len=%d size=%v", len(outAgain), info["size_bytes"])
			}
		}
	})
}

func TestPropPlatformsRecommendWithContextUnloadedHeadroom(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		availMiB := rapid.Int64Range(6*1024, 32*1024).Draw(rt, "availMiB")
		avail := availMiB * MIB
		total := avail + 4*GIB
		modelMiB := rapid.Int64Range(512, 4*1024).Draw(rt, "modelMiB")
		modelSize := modelMiB * MIB

		hw := map[string]any{
			"platform":               "Darwin",
			"logical_cpus":           int64(8),
			"memory_total_bytes":     total,
			"memory_available_bytes": avail,
			"disk_free_bytes":        int64(50 * GIB),
			"gpus": []map[string]any{
				{"vendor": "apple", "name": "Apple M-series", "unified_memory": true, "memory_total_bytes": total},
			},
		}
		models := []map[string]any{
			{
				"path":                    "/models/demo.gguf",
				"name":                    "demo",
				"status":                  "available",
				"size_bytes":              modelSize,
				"chat_template_available": true,
			},
		}

		unloaded := RecommendWithContext(hw, models, false, 0)
		loaded := RecommendWithContext(hw, models, true, 0)

		uCands := asMapSlice(unloaded["candidates"])
		lCands := asMapSlice(loaded["candidates"])
		if len(uCands) != 1 || len(lCands) != 1 {
			rt.Fatalf("expected 1 candidate each, got unloaded=%d loaded=%d", len(uCands), len(lCands))
		}

		uCtx := asInt64Default(uCands[0]["context_size"], 0)
		startup := max(modelSize, 256*MIB)
		if _, _, totalGB, ok := catalog.EstimateModelMemoryWithArch(modelSize, uCtx, 1.0, catalog.ModelKVArch{}); ok {
			startup = max(modelSize, int64(totalGB*float64(GIB)))
		}

		wantUnloadedHeadroom := max(int64(GIB/2), min(int64(2*GIB), avail/3))
		wantUnloadedReserve := max(MinAvailableMemoryBytes, min(8*GIB, avail-startup-wantUnloadedHeadroom))
		wantLoadedReserve := max(MinAvailableMemoryBytes, min(8*GIB, avail-startup-GIB/2))

		gotUnloadedReserve := asInt64Default(uCands[0]["min_available_memory_bytes"], -1)
		gotLoadedReserve := asInt64Default(lCands[0]["min_available_memory_bytes"], -1)

		if gotUnloadedReserve != wantUnloadedReserve {
			rt.Fatalf("unloaded reserve (avail=%dMiB, model=%dMiB, startup=%d) = %d, want %d", availMiB, modelMiB, startup, gotUnloadedReserve, wantUnloadedReserve)
		}
		if gotLoadedReserve != wantLoadedReserve {
			rt.Fatalf("loaded reserve (avail=%dMiB, model=%dMiB, startup=%d) = %d, want %d", availMiB, modelMiB, startup, gotLoadedReserve, wantLoadedReserve)
		}
		if gotUnloadedReserve > gotLoadedReserve {
			rt.Fatalf("unloaded reserve %d exceeded loaded reserve %d", gotUnloadedReserve, gotLoadedReserve)
		}
	})
}
