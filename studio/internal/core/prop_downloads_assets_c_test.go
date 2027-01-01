package core

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"inferyard/internal/platforms"

	"pgregory.net/rapid"
)

func TestPropWorkspaceCleanupDirectChildAndActiveEngineLogs(t *testing.T) {
	t.Run("safe_workspace_direct_child_dir", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			base := t.TempDir()
			ws := filepath.Join(base, "ws")
			outside := filepath.Join(base, "outside-dir")
			cat := rapid.SampledFrom([]string{"candidates", "bound", "agent-bench-operations"}).Draw(rt, "cat")
			childName := "child-" + rapid.StringMatching(`[a-z0-9]{2,6}`).Draw(rt, "childName")

			catDir := filepath.Join(ws, cat)
			directChild := filepath.Join(catDir, childName)
			grandChild := filepath.Join(directChild, "nested")
			propDAMkdir(t, grandChild, outside)

			got, ok := safeWorkspaceDirectChildDir(ws, cat, directChild)
			if !ok || !sameFileOrPath(got, directChild) {
				rt.Fatalf("valid direct child rejected: got=(%q, %v)", got, ok)
			}

			regFile := filepath.Join(catDir, "file.txt")
			mustWriteFile(t, regFile, []byte("x"), 0o600)
			symChild := filepath.Join(catDir, "sym-child")
			if err := os.Symlink(outside, symChild); err != nil {
				rt.Fatalf("symlink child: %v", err)
			}
			symWS := filepath.Join(base, "ws-sym")
			if err := os.Symlink(ws, symWS); err != nil {
				rt.Fatalf("symlink ws: %v", err)
			}
			symCat := filepath.Join(ws, "sym-cat")
			if err := os.Symlink(outside, symCat); err != nil {
				rt.Fatalf("symlink cat: %v", err)
			}

			badTarget := rapid.SampledFrom([]string{
				"",
				catDir,
				grandChild,
				outside,
				filepath.Join(catDir, "..", "outside-dir"),
				directChild + "\x00",
				regFile,
				symChild,
			}).Draw(rt, "badTarget")
			if p, ok := safeWorkspaceDirectChildDir(ws, cat, badTarget); ok {
				rt.Fatalf("safeWorkspaceDirectChildDir accepted bad target %q -> %q", badTarget, p)
			}
			if p, ok := safeWorkspaceDirectChildDir(symWS, cat, filepath.Join(symWS, cat, childName)); ok {
				rt.Fatalf("safeWorkspaceDirectChildDir accepted symlinked workspace -> %q", p)
			}
			if p, ok := safeWorkspaceDirectChildDir(ws, "sym-cat", filepath.Join(symCat, "sub")); ok {
				rt.Fatalf("safeWorkspaceDirectChildDir accepted symlinked category -> %q", p)
			}
		})
	})

	t.Run("clean_workspace_artifacts_logs_boundary", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			base := t.TempDir()
			ws := filepath.Join(base, "ws")
			logsDir := filepath.Join(ws, "logs")
			outside := filepath.Join(base, "outside")
			hostDir := filepath.Join(base, "host")
			propDAMkdir(t, logsDir, outside, hostDir)
			mustWriteFile(t, filepath.Join(ws, "preparation.json"), []byte(`{"kind":"community_init.v1","schema_version":1}`), 0o600)

			ticksByPID := map[int64]int64{}
			s := &Service{
				Bus:           NewEventBus(),
				settingsPath:  filepath.Join(base, "cfg", "settings.json"),
				hostStatePath: filepath.Join(hostDir, "host-state.json"),
				settings:      UserSettings{WorkspaceRoot: ptr(ws)},
				identityReader: func(pid int64) (int64, error) {
					if tk, ok := ticksByPID[pid]; ok {
						return tk, nil
					}
					return 0, os.ErrNotExist
				},
			}
			defer s.closeWorkspaceDBMode(true)

			numLogs := rapid.IntRange(1, 5).Draw(rt, "numLogs")
			activePaths := map[string]bool{}
			inactivePaths := map[string]bool{}

			for i := 0; i < numLogs; i++ {
				name := fmt.Sprintf("engine-%d.log", i)
				p := filepath.Join(logsDir, name)
				mustWriteFile(t, p, []byte("log"), 0o600)
				if rapid.Bool().Draw(rt, fmt.Sprintf("active_%d", i)) {
					pid := int64(2000 + i)
					ticks := int64(500 + i)
					ticksByPID[pid] = ticks
					owner := engineOwner{
						ServiceID:  fmt.Sprintf("svc-%d", i),
						PID:        pid,
						StartTicks: ticks,
						LogFile:    name,
					}
					if err := s.writeEngineOwnerRef(serviceOwnerRef(ws, owner.ServiceID), owner); err != nil {
						rt.Fatalf("writeEngineOwnerRef: %v", err)
					}
					activePaths[p] = true
				} else {
					inactivePaths[p] = true
				}
			}
			otherNames := []string{"engine-.log", "studio.log", "engine-1.txt", "notes.log"}
			for _, name := range otherNames {
				mustWriteFile(t, filepath.Join(logsDir, name), []byte("keep"), 0o600)
			}

			injectSymlinkLog := rapid.Bool().Draw(rt, "injectSymlinkLog")
			extLog := filepath.Join(outside, "ext.log")
			if injectSymlinkLog {
				mustWriteFile(t, extLog, []byte("secret"), 0o600)
				if err := os.Symlink(extLog, filepath.Join(logsDir, "engine-evil.log")); err != nil {
					rt.Fatalf("symlink log: %v", err)
				}
			}

			_, apiErr := s.CleanWorkspaceArtifacts()
			if injectSymlinkLog {
				if apiErr == nil || apiErr.Code != "io_error" {
					rt.Fatalf("symlinked engine-*.log should fail closed with io_error, got %+v", apiErr)
				}
				if _, err := os.Stat(extLog); err != nil {
					rt.Fatalf("symlinked log target outside workspace was deleted")
				}
				return
			}
			if apiErr != nil {
				rt.Fatalf("CleanWorkspaceArtifacts unexpected error: %+v", apiErr)
			}
			for p := range activePaths {
				if _, err := os.Stat(p); err != nil {
					rt.Fatalf("active engine log %s was deleted", p)
				}
			}
			for p := range inactivePaths {
				if _, err := os.Stat(p); !os.IsNotExist(err) {
					rt.Fatalf("inactive engine log %s was not deleted (err=%v)", p, err)
				}
			}
			for _, name := range otherNames {
				if _, err := os.Stat(filepath.Join(logsDir, name)); err != nil {
					rt.Fatalf("non-engine log %s was deleted", name)
				}
			}

			ws2 := filepath.Join(base, "ws2")
			hostDir2 := filepath.Join(base, "host2")
			propDAMkdir(t, ws2, hostDir2)
			mustWriteFile(t, filepath.Join(ws2, "preparation.json"), []byte(`{"kind":"community_init.v1","schema_version":1}`), 0o600)
			if err := os.Symlink(outside, filepath.Join(ws2, "logs")); err != nil {
				rt.Fatalf("symlink logs dir: %v", err)
			}
			s2 := &Service{
				Bus:           NewEventBus(),
				settingsPath:  filepath.Join(base, "cfg2", "settings.json"),
				hostStatePath: filepath.Join(hostDir2, "host-state.json"),
				settings:      UserSettings{WorkspaceRoot: ptr(ws2)},
			}
			defer s2.closeWorkspaceDBMode(true)
			if _, err2 := s2.CleanWorkspaceArtifacts(); err2 == nil || err2.Code != "io_error" {
				rt.Fatalf("symlinked logs/ dir returned %+v, want io_error", err2)
			}
		})
	})
}

func TestPropVenvEngineUpdateProgressMonotonic(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		task := DownloadTask{Kind: "engine_update", State: "downloading", Stage: "preparing_uv"}
		w := downloadPhaseWeights(task)
		if len(w) == 0 {
			rt.Fatalf("downloadPhaseWeights returned empty slice for engine_update")
		}
		var sum float64
		for _, v := range w {
			if v <= 0 {
				rt.Fatalf("non-positive phase weight %v", v)
			}
			sum += v
		}
		if math.Abs(sum-100) > 1e-9 {
			rt.Fatalf("engine_update phase weights sum = %v, want 100", sum)
		}

		for _, st := range append(slices.Clone(VenvEngineUpdateStages), "upgrading", "", "unknown") {
			idx := downloadPhaseIndex(DownloadTask{Kind: "engine_update", Stage: st}, len(w))
			if idx < 0 || idx >= len(w) {
				rt.Fatalf("phase index %d out of range [0,%d) for stage %q", idx, len(w), st)
			}
			if (st == "installing_packages" || st == "upgrading") && idx != 1 {
				rt.Fatalf("stage %q mapped to %d, want 1", st, idx)
			}
			if st == "verifying_installation" && idx != 2 {
				rt.Fatalf("stage %q mapped to %d, want 2", st, idx)
			}
		}

		stageSeq := []string{"preparing_uv", "installing_packages", "upgrading", "verifying_installation"}
		steps := rapid.IntRange(2, 12).Draw(rt, "steps")
		curStageIdx := 0
		prevOverall := -1.0
		for i := 0; i < steps; i++ {
			prev := task
			if curStageIdx < len(stageSeq)-1 && rapid.Bool().Draw(rt, fmt.Sprintf("advance_%d", i)) {
				curStageIdx++
			}
			task.Stage = stageSeq[curStageIdx]
			if rapid.Bool().Draw(rt, fmt.Sprintf("setStep_%d", i)) {
				stepNum := downloadPhaseIndex(DownloadTask{Kind: "engine_update", Stage: task.Stage}, len(w)) + 1
				task.Step = ptr(stepNum)
				task.StepTotal = ptr(len(w))
			} else {
				task.Step = nil
				task.StepTotal = nil
			}
			task.Percent = ptr(rapid.Float64Range(0, 100).Draw(rt, fmt.Sprintf("pct_%d", i)))
			advanceDownloadProgress(&task, prev)

			if task.OverallPercent == nil {
				rt.Fatalf("OverallPercent nil during downloading")
			}
			ov := *task.OverallPercent
			if ov < 0 || ov > overallProgressCap || ov >= 100 {
				rt.Fatalf("downloading OverallPercent = %v outside [0, %v]", ov, overallProgressCap)
			}
			if ov < prevOverall {
				rt.Fatalf("OverallPercent regressed from %v to %v", prevOverall, ov)
			}
			prevOverall = ov
		}

		term := rapid.SampledFrom([]string{"done", "failed", "cancelled"}).Draw(rt, "term")
		prev := task
		task.State = term
		advanceDownloadProgress(&task, prev)
		if term == "done" {
			if task.OverallPercent == nil || *task.OverallPercent != 100.0 {
				rt.Fatalf("done OverallPercent = %v, want 100", task.OverallPercent)
			}
		} else {
			if task.OverallPercent != nil && *task.OverallPercent >= 100.0 {
				rt.Fatalf("non-done terminal (%s) reached OverallPercent=%v", term, *task.OverallPercent)
			}
		}
	})
}

func TestPropModelDeleteSymlinkGuardAndSplitGGUFBoundary(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(rt *rapid.T) {
		base := t.TempDir()
		ws := filepath.Join(base, "ws")
		modelsRoot := filepath.Join(ws, "models")
		resultsRoot := filepath.Join(ws, "results")
		outsideRoot := filepath.Join(base, "outside")
		propDAMkdir(t, modelsRoot, resultsRoot, outsideRoot)

		splitDir := filepath.Join(modelsRoot, "split-set")
		propDAMkdir(t, splitDir)
		totalShards := rapid.IntRange(2, 5).Draw(rt, "totalShards")
		outsideShard := filepath.Join(outsideRoot, "secret-outside.gguf")
		mustWriteFile(t, outsideShard, []byte("secret-payload"), 0o600)
		insideTarget := filepath.Join(modelsRoot, "shared-target.gguf")
		mustWriteFile(t, insideTarget, []byte("shared-inside"), 0o600)

		escapeIdx := rapid.IntRange(2, totalShards).Draw(rt, "escapeIdx")
		for i := 1; i <= totalShards; i++ {
			sp := filepath.Join(splitDir, fmt.Sprintf("m-%05d-of-%05d.gguf", i, totalShards))
			switch {
			case i == escapeIdx:
				if err := os.Symlink(outsideShard, sp); err != nil {
					rt.Fatalf("symlink outside shard: %v", err)
				}
			case i == 2 && i != escapeIdx && rapid.Bool().Draw(rt, "insideSymlink"):
				if err := os.Symlink(insideTarget, sp); err != nil {
					rt.Fatalf("symlink inside shard: %v", err)
				}
			default:
				mustWriteFile(t, sp, []byte(fmt.Sprintf("shard-%d", i)), 0o600)
			}
		}
		primaryPath := filepath.Join(splitDir, fmt.Sprintf("m-00001-of-%05d.gguf", totalShards))
		allowedRoots := platforms.AllowedModelFileRoots(splitDir, []string{modelsRoot})
		shards, _ := expandSplitGGUFShards(primaryPath, false, true, []string{modelsRoot})
		canonOutside, _ := canonical(outsideShard)
		for _, sh := range shards {
			if sameFileOrPath(sh.path, canonOutside) || !anyDirContains(allowedRoots, sh.path) {
				rt.Fatalf("expandSplitGGUFShards escaped allowed roots: %s", sh.path)
			}
		}

		protectedShard := filepath.Join(splitDir, fmt.Sprintf("m-%05d-of-%05d.gguf", totalShards, totalShards))
		if totalShards == escapeIdx {
			protectedShard = primaryPath
		}
		aliasLink := filepath.Join(modelsRoot, "alias-to-shard.gguf")
		if err := os.Symlink(protectedShard, aliasLink); err != nil {
			rt.Fatalf("symlink alias: %v", err)
		}
		refs := collectModelSymlinkRefs([]string{modelsRoot})
		canonProtected := cleanOrCanonical(protectedShard)
		if !isTargetReferencedByOtherModelSymlink(canonProtected, canonProtected, false, refs) {
			rt.Fatalf("expected %s to be marked referenced by sibling symlink %s", canonProtected, aliasLink)
		}
		if isTargetReferencedByOtherModelSymlink(aliasLink, aliasLink, false, refs) {
			rt.Fatalf("deleting the symlink itself %s should not be blocked", aliasLink)
		}

		addUnrelated := rapid.Bool().Draw(rt, "addUnrelated")
		if addUnrelated {
			mustWriteFile(t, filepath.Join(splitDir, "readme.txt"), []byte("keep-me"), 0o600)
		}
		u := UserSettings{WorkspaceRoot: ptr(ws)}
		plan, ok := planSplitGGUFDelete(u, nil, primaryPath)
		if !ok {
			rt.Fatalf("planSplitGGUFDelete failed")
		}
		if protectedShard != primaryPath {
			for _, f := range plan.regularFiles {
				if sameFileOrPath(f, canonProtected) {
					rt.Fatalf("planSplitGGUFDelete included symlink-referenced sibling %s", f)
				}
			}
		}
		if (addUnrelated || protectedShard != primaryPath) && plan.removeParentDir != "" {
			rt.Fatalf("planSplitGGUFDelete scheduled parent dir removal %s despite remaining files", plan.removeParentDir)
		}

		dataDir := filepath.Join(modelsRoot, "polystrata-data")
		packDir := filepath.Join(dataDir, "models", "qwen")
		propDAMkdir(t, packDir)
		weightFile := filepath.Join(packDir, "weights.gguf")
		mustWriteFile(t, weightFile, []byte("weights-data"), 0o600)
		if err := os.Symlink(weightFile, filepath.Join(modelsRoot, "ext-link-to-ps.gguf")); err != nil {
			rt.Fatalf("symlink ps weight: %v", err)
		}
		cfgPath := filepath.Join(packDir, "strata-qwen.json")
		propDAWriteJSON(t, cfgPath, map[string]any{
			"exe":  "/usr/bin/strata",
			"args": []string{"--model", weightFile},
		})
		psPlan, psErr := planPolystrataModelDelete(u, nil, filepath.Join(ws, "engines"), polystrataModelDeleteInput{
			rawCfgPath:   cfgPath,
			canonCfgPath: cleanOrCanonical(cfgPath),
		})
		if psErr != nil {
			rt.Fatalf("planPolystrataModelDelete unexpected error: %+v", psErr)
		}
		if !psPlan.preservedShared {
			rt.Fatalf("expected planPolystrataModelDelete to mark symlink-referenced weight preservedShared")
		}
		for _, f := range psPlan.files {
			if sameFileOrPath(f, weightFile) {
				rt.Fatalf("planPolystrataModelDelete scheduled symlink-referenced weight %s for deletion", f)
			}
		}
	})
}

func TestPropRegistryModelBytesDedup(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		root := t.TempDir()
		splitDir := filepath.Join(root, "split")
		propDAMkdir(t, splitDir)

		s1Size := rapid.Int64Range(10, 500).Draw(rt, "s1Size")
		s2Size := rapid.Int64Range(10, 500).Draw(rt, "s2Size")
		soloSize := rapid.Int64Range(10, 500).Draw(rt, "soloSize")
		p1 := filepath.Join(splitDir, "m-00001-of-00002.gguf")
		p2 := filepath.Join(splitDir, "m-00002-of-00002.gguf")
		solo := filepath.Join(root, "solo.gguf")
		mustWriteFile(t, p1, make([]byte, s1Size), 0o600)
		mustWriteFile(t, p2, make([]byte, s2Size), 0o600)
		mustWriteFile(t, solo, make([]byte, soloSize), 0o600)
		linkSolo := filepath.Join(root, "solo-alias.gguf")
		if err := os.Symlink(solo, linkSolo); err != nil {
			rt.Fatalf("symlink solo: %v", err)
		}

		canonP1, canonP2, canonSolo := cleanOrCanonical(p1), cleanOrCanonical(p2), cleanOrCanonical(solo)
		entries := []registryEntry{
			{path: p1, model: ModelAsset{Format: "gguf", SizeBytes: ptr(s1Size + s2Size)}},
			{path: p2, model: ModelAsset{Format: "gguf", SizeBytes: ptr(s2Size)}},
			{path: solo, model: ModelAsset{Format: "gguf", SizeBytes: ptr(soloSize)}},
			{path: linkSolo, model: ModelAsset{Format: "gguf", SizeBytes: ptr(soloSize)}},
			{
				path: filepath.Join(root, "strata-1.json"),
				assetFiles: []assetFileSize{
					{path: canonP1, size: s1Size},
					{path: canonSolo, size: soloSize},
				},
				model: ModelAsset{Format: "strata_pack", SizeBytes: ptr(s1Size + soloSize)},
			},
		}

		want := s1Size + s2Size + soloSize
		if got, _ := registryStorageMetrics(UserSettings{}, nil, []string{root}, entries, nil); got != want {
			rt.Fatalf("registryStorageMetrics = %d, want %d (canon=%s,%s,%s)", got, want, canonP1, canonP2, canonSolo)
		}

		perm := rapid.Permutation(entries).Draw(rt, "perm")
		if gotPerm, _ := registryStorageMetrics(UserSettings{}, nil, []string{root}, perm, nil); gotPerm != want {
			rt.Fatalf("permuted registryStorageMetrics = %d, want %d", gotPerm, want)
		}
	})
}
