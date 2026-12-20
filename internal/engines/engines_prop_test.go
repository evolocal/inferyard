package engines

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
)

// Bug ID: INF-CORE-2bccaff2-01
// Property: extra_path_windows_binary_detection_and_path_resolution
func TestPropExtraPathWindowsBinaryDetectionAndPathResolution(t *testing.T) {
	baseTmp := t.TempDir()
	seq := 0

	rapid.Check(t, func(rt *rapid.T) {
		seq++
		root := filepath.Join(baseTmp, "case_"+strconv.Itoa(seq))
		if err := os.MkdirAll(filepath.Join(root, "bin"), 0o755); err != nil {
			rt.Fatalf("mkdir: %v", err)
		}

		// Sub-property 1: collectExtraFile & collectExtraDirStandalone detect both
		// llama-server and llama-server.exe (and omlx/omlx-cli) in root and bin/.
		type spec struct {
			name    string
			isLlama bool
		}
		candidates := []spec{
			{"llama-server", true},
			{"llama-server.exe", true},
			{"omlx", false},
			{"omlx-cli", false},
		}

		var wantLlama, wantOMLX []string
		for _, c := range candidates {
			inRoot := rapid.Bool().Draw(rt, "inRoot_"+c.name)
			inBin := rapid.Bool().Draw(rt, "inBin_"+c.name)
			mode := os.FileMode(0o644)
			if rapid.Bool().Draw(rt, "exec_"+c.name) {
				mode = 0o755
			}
			for _, pair := range []struct {
				create bool
				dir    string
			}{
				{inRoot, root},
				{inBin, filepath.Join(root, "bin")},
			} {
				if !pair.create {
					continue
				}
				p := filepath.Join(pair.dir, c.name)
				if err := os.WriteFile(p, []byte("stub"), mode); err != nil {
					rt.Fatalf("write %s: %v", p, err)
				}
				if c.isLlama {
					wantLlama = append(wantLlama, p)
				} else {
					wantOMLX = append(wantOMLX, p)
				}

				// Direct file collection must classify into the matching bucket.
				var fLlama, fOMLX []string
				var fVenv []venvTarget
				collectExtraFile(p, &fLlama, &fOMLX, &fVenv)
				if c.isLlama {
					if len(fLlama) != 1 || len(fOMLX) != 0 {
						rt.Fatalf("collectExtraFile(%q) got llama=%v omlx=%v, want 1 llama", p, fLlama, fOMLX)
					}
				} else {
					if len(fOMLX) != 1 || len(fLlama) != 0 {
						rt.Fatalf("collectExtraFile(%q) got llama=%v omlx=%v, want 1 omlx", p, fLlama, fOMLX)
					}
				}
			}
		}

		var gotLlama, gotOMLX []string
		ok := collectExtraDirStandalone(context.Background(), root, &gotLlama, &gotOMLX)
		if !ok {
			rt.Fatalf("collectExtraDirStandalone returned false on active context")
		}
		if !slices.Equal(gotLlama, wantLlama) {
			rt.Fatalf("llama paths mismatch: got %v, want %v", gotLlama, wantLlama)
		}
		if !slices.Equal(gotOMLX, wantOMLX) {
			rt.Fatalf("omlx paths mismatch: got %v, want %v", gotOMLX, wantOMLX)
		}

		// Sub-property 2: isUsableBinary on regular files, directories, and missing paths.
		fileMode := rapid.SampledFrom([]os.FileMode{0o644, 0o444, 0o755, 0o700, 0o600}).Draw(rt, "fileMode")
		sys := rapid.SampledFrom([]string{"Windows", "Linux", "Darwin"}).Draw(rt, "system")
		probeFile := filepath.Join(root, "probe_bin")
		if err := os.WriteFile(probeFile, []byte("bin"), fileMode); err != nil {
			rt.Fatalf("write probe: %v", err)
		}
		// Ensure exact permission bits regardless of umask.
		if err := os.Chmod(probeFile, fileMode); err != nil {
			rt.Fatalf("chmod probe: %v", err)
		}

		gotUsable := isUsableBinary(probeFile, sys)
		wantUsable := sys == "Windows" || runtime.GOOS == "windows" || (fileMode&0o111 != 0)
		if gotUsable != wantUsable {
			rt.Fatalf("isUsableBinary(mode=%#o, sys=%q) = %v, want %v", fileMode, sys, gotUsable, wantUsable)
		}
		if isUsableBinary(root, sys) {
			rt.Fatalf("isUsableBinary(dir, %q) = true, want false", sys)
		}
		if isUsableBinary(filepath.Join(root, "does-not-exist"), sys) {
			rt.Fatalf("isUsableBinary(missing, %q) = true, want false", sys)
		}

		// Sub-property 3: evidence.ResolvePath agrees with filepath.EvalSymlinks
		// on existing files and directories.
		subName := rapid.StringMatching(`[a-z0-9]{1,8}`).Draw(rt, "subName")
		nestedDir := filepath.Join(root, "nested", subName)
		if err := os.MkdirAll(nestedDir, 0o755); err != nil {
			rt.Fatalf("mkdir nested: %v", err)
		}
		nestedFile := filepath.Join(nestedDir, "target.bin")
		if err := os.WriteFile(nestedFile, []byte("x"), 0o644); err != nil {
			rt.Fatalf("write nested: %v", err)
		}
		for _, target := range []string{nestedDir, nestedFile} {
			gotRes, err := evidence.ResolvePath(target)
			if err != nil {
				rt.Fatalf("evidence.ResolvePath(%q) err: %v", target, err)
			}
			wantRes, err := filepath.EvalSymlinks(target)
			if err != nil {
				rt.Fatalf("filepath.EvalSymlinks(%q) err: %v", target, err)
			}
			if !sameResolvedPath(gotRes, wantRes) {
				rt.Fatalf("ResolvePath(%q) = %q, EvalSymlinks = %q", target, gotRes, wantRes)
			}
		}
	})
}

// Bug ID: INF-CORE-0d81a47e-01
// Property: engine_check_rejects_symlinked_runtime_receipt
func TestPropEngineCheckRejectsSymlinkedRuntimeReceipt(t *testing.T) {
	if runtime.GOOS == "windows" {
		probeDir := t.TempDir()
		probeSrc := filepath.Join(probeDir, "src")
		if err := os.WriteFile(probeSrc, []byte("x"), 0o644); err != nil {
			t.Fatalf("write probe: %v", err)
		}
		if err := os.Symlink(probeSrc, filepath.Join(probeDir, "dst")); err != nil {
			t.Skipf("symlink unavailable on Windows host: %v", err)
		}
	}

	tmp := t.TempDir()
	baseEnv := defaultLegacyEnv()
	baseEnv.platformFn = func() (string, string) { return "Windows", "x64" }
	baseEnv.useVersionCache = false
	baseEnv.runVersion = func(context.Context, string, time.Duration) (versionOutput, error) {
		return versionOutput{stdout: "version: 10743 (adfffbe41)\n"}, nil
	}

	cpuProf, cpuDigest, err := loadProfile(Release+"-win-cpu-x64", baseEnv)
	if err != nil {
		t.Fatalf("loadProfile: %v", err)
	}
	rtRoot := filepath.Join(tmp, "win-runtime")
	_, manifestRel, _, expectedFiles, err := outputFiles(cpuProf.members)
	if err != nil {
		t.Fatalf("outputFiles: %v", err)
	}
	for rel, member := range expectedFiles {
		dst := filepath.Join(rtRoot, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dst, err)
		}
		f, err := os.Create(dst)
		if err != nil {
			t.Fatalf("create %s: %v", dst, err)
		}
		if err := f.Truncate(member.bytes); err != nil {
			_ = f.Close()
			t.Fatalf("truncate %s: %v", dst, err)
		}
		if err := f.Close(); err != nil {
			t.Fatalf("close %s: %v", dst, err)
		}
	}
	writeTestFile(t, filepath.Join(rtRoot, filepath.FromSlash(manifestRel)), mustMarshal(t, cpuProf.libraries), 0o644)

	receiptDoc := map[string]any{
		"kind": "community_runtime_receipt.v1", "schema_version": 3,
		"profile_sha256": cpuDigest, "model_requests_sent": 0, "ready_to_run": false,
		"engine_sha256": cpuProf.libraries["llama-server.exe"],
		"version":       map[string]any{"argv": []string{"--version"}, "returncode": 0, "stdout": "version: 10743 (adfffbe41)\n", "stderr": ""},
	}
	for _, k := range profileCopyKeys {
		receiptDoc[k] = cpuProf.raw[k]
	}
	realReceipt := writeTestFile(t, filepath.Join(rtRoot, "runtime-receipt.json"), mustMarshal(t, receiptDoc), 0o644)

	seq := 0
	rapid.Check(t, func(rt *rapid.T) {
		seq++
		kind := rapid.SampledFrom([]string{
			"direct",
			"symlink_1hop_in_root",
			"symlink_1hop_external",
			"symlink_2hop_external",
			"symlink_parent_dir",
		}).Draw(rt, "receiptPathKind")
		linkName := rapid.StringMatching(`[a-z][a-z0-9_-]{1,10}\.json`).Draw(rt, "linkName")

		var targetPath string
		var cleanupPaths []string
		defer func() {
			for i := len(cleanupPaths) - 1; i >= 0; i-- {
				_ = os.RemoveAll(cleanupPaths[i])
			}
		}()

		switch kind {
		case "direct":
			targetPath = realReceipt
		case "symlink_1hop_in_root":
			targetPath = filepath.Join(rtRoot, "sym_"+strconv.Itoa(seq)+"_"+linkName)
			if err := os.Symlink(realReceipt, targetPath); err != nil {
				rt.Fatalf("symlink 1hop in root: %v", err)
			}
			cleanupPaths = append(cleanupPaths, targetPath)
		case "symlink_1hop_external":
			extDir := filepath.Join(tmp, "ext_"+strconv.Itoa(seq))
			if err := os.MkdirAll(extDir, 0o755); err != nil {
				rt.Fatalf("mkdir ext: %v", err)
			}
			cleanupPaths = append(cleanupPaths, extDir)
			targetPath = filepath.Join(extDir, linkName)
			if err := os.Symlink(realReceipt, targetPath); err != nil {
				rt.Fatalf("symlink 1hop ext: %v", err)
			}
		case "symlink_2hop_external":
			extDir := filepath.Join(tmp, "ext2_"+strconv.Itoa(seq))
			if err := os.MkdirAll(extDir, 0o755); err != nil {
				rt.Fatalf("mkdir ext2: %v", err)
			}
			cleanupPaths = append(cleanupPaths, extDir)
			hop1 := filepath.Join(extDir, "hop1_"+linkName)
			if err := os.Symlink(realReceipt, hop1); err != nil {
				rt.Fatalf("symlink hop1: %v", err)
			}
			targetPath = filepath.Join(extDir, "hop2_"+linkName)
			if err := os.Symlink(hop1, targetPath); err != nil {
				rt.Fatalf("symlink hop2: %v", err)
			}
		case "symlink_parent_dir":
			symParent := filepath.Join(tmp, "symparent_"+strconv.Itoa(seq))
			if err := os.Symlink(rtRoot, symParent); err != nil {
				rt.Fatalf("symlink parent: %v", err)
			}
			cleanupPaths = append(cleanupPaths, symParent)
			targetPath = filepath.Join(symParent, "runtime-receipt.json")
		}

		_, _, vErr := verifyReceipt(targetPath, baseEnv)
		execRes, err := checkLegacyWithEnv(context.Background(), CheckOptions{RuntimeReceiptPath: targetPath}, baseEnv)
		if err != nil {
			rt.Fatalf("checkLegacyWithEnv unexpected err: %v", err)
		}

		switch kind {
		case "direct":
			if vErr != nil {
				rt.Fatalf("direct verifyReceipt failed: %v", vErr)
			}
			if execRes.ExitCode != 0 || execRes.Details["eligible"] != true {
				rt.Fatalf("direct checkLegacyWithEnv expected eligible=true, got %+v", execRes)
			}
		case "symlink_parent_dir":
			var pe *preparationError
			if !errors.As(vErr, &pe) || pe.reason != "runtime_asset_mismatch" || pe.code != 2 {
				rt.Fatalf("symlink_parent_dir verifyReceipt got %v, want runtime_asset_mismatch(code 2)", vErr)
			}
			if execRes.Details["eligible"] != false || execRes.Details["reason"] != "runtime_asset_mismatch" {
				rt.Fatalf("symlink_parent_dir checkLegacyWithEnv got %+v", execRes)
			}
		default:
			var pe *preparationError
			if !errors.As(vErr, &pe) || pe.reason != "runtime_receipt_invalid" || pe.code != 2 {
				rt.Fatalf("%s verifyReceipt got %v, want runtime_receipt_invalid(code 2)", kind, vErr)
			}
			if execRes.Details["eligible"] != false || execRes.Details["reason"] != "runtime_receipt_invalid" {
				rt.Fatalf("%s checkLegacyWithEnv got %+v, want ineligible runtime_receipt_invalid", kind, execRes)
			}
		}
	})
}

// Bug ID: INF-CORE-d2a18d10-01
// Property: startup_argument_parsing_and_spelling_preserving_replacement
func TestPropStartupArgumentParsingAndReplacement(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		safeFlags := []string{"--host", "--port", "-m", "--model", "--ctx-size", "--threads", "--batch-size"}
		sensitiveList := []string{"--api-key", "--api-key-file", "--password", "--token", "-hft", "--hf-token"}

		type flagEntry struct {
			flag   string
			val    string
			inline bool
		}

		nEntries := rapid.IntRange(0, 10).Draw(rt, "nEntries")
		var args []string
		entries := make([]flagEntry, 0, nEntries)
		for i := 0; i < nEntries; i++ {
			flag := rapid.SampledFrom(safeFlags).Draw(rt, "flag_"+strconv.Itoa(i))
			val := rapid.StringMatching(`[a-zA-Z0-9._:/]{1,12}`).Draw(rt, "val_"+strconv.Itoa(i))
			inline := rapid.Bool().Draw(rt, "inline_"+strconv.Itoa(i))
			entries = append(entries, flagEntry{flag: flag, val: val, inline: inline})
			if inline {
				args = append(args, flag+"="+val)
			} else {
				args = append(args, flag, val)
			}
		}

		origCopy := append([]string(nil), args...)

		// Build replacements for --host and/or --port (plus an absent flag --absent).
		replacements := map[string]string{
			"--absent": "should-never-appear",
		}
		hostRep := ""
		if rapid.Bool().Draw(rt, "replaceHost") {
			hostRep = rapid.SampledFrom([]string{"127.0.0.1", "localhost", "::1"}).Draw(rt, "hostRep")
			replacements["--host"] = hostRep
		}
		portRep := 0
		if rapid.Bool().Draw(rt, "replacePort") {
			portRep = rapid.IntRange(1024, 65535).Draw(rt, "portRep")
			replacements["--port"] = strconv.Itoa(portRep)
		}

		replaced := ReplaceStartupArguments(args, replacements)

		// 1. Input args must never be mutated; length and spelling must be preserved.
		if !slices.Equal(args, origCopy) {
			rt.Fatalf("ReplaceStartupArguments mutated input: got %v, want %v", args, origCopy)
		}
		if len(replaced) != len(args) {
			rt.Fatalf("ReplaceStartupArguments length changed: %d vs %d", len(replaced), len(args))
		}
		for _, tok := range replaced {
			if strings.HasPrefix(tok, "--absent") {
				rt.Fatalf("ReplaceStartupArguments injected absent flag: %v", replaced)
			}
		}
		cursor := 0
		for _, e := range entries {
			wantVal := e.val
			if rep, ok := replacements[e.flag]; ok {
				wantVal = rep
			}
			if e.inline {
				if replaced[cursor] != e.flag+"="+wantVal {
					rt.Fatalf("inline spelling mismatch at %d: got %q, want %q", cursor, replaced[cursor], e.flag+"="+wantVal)
				}
				cursor++
			} else {
				if replaced[cursor] != e.flag || replaced[cursor+1] != wantVal {
					rt.Fatalf("separate spelling mismatch at %d: got %q %q, want %q %q", cursor, replaced[cursor], replaced[cursor+1], e.flag, wantVal)
				}
				cursor += 2
			}
		}

		// 2. OptionalStartupArgValue handles 0, 1, or 2+ occurrences and dangling flags.
		targetNames := rapid.SampledFrom([][]string{
			{"-m", "--model"},
			{"--host"},
			{"--port"},
		}).Draw(rt, "targetNames")
		var matchingVals []string
		for _, e := range entries {
			if slices.Contains(targetNames, e.flag) {
				matchingVals = append(matchingVals, e.val)
			}
		}
		gotVal, gotFound, optErr := OptionalStartupArgValue(args, targetNames)
		switch len(matchingVals) {
		case 0:
			if optErr != nil || gotFound || gotVal != "" {
				rt.Fatalf("OptionalStartupArgValue(0 matches) = (%q, %v, %v)", gotVal, gotFound, optErr)
			}
		case 1:
			if optErr != nil || !gotFound || gotVal != matchingVals[0] {
				rt.Fatalf("OptionalStartupArgValue(1 match) = (%q, %v, %v), want %q", gotVal, gotFound, optErr, matchingVals[0])
			}
		default:
			if optErr == nil {
				rt.Fatalf("OptionalStartupArgValue(%d matches) expected error, got (%q, %v)", len(matchingVals), gotVal, gotFound)
			}
		}
		// Dangling flag without value at end must always fail.
		dangling := append(append([]string(nil), args...), targetNames[0])
		if _, _, dErr := OptionalStartupArgValue(dangling, targetNames); dErr == nil {
			rt.Fatalf("OptionalStartupArgValue on dangling %q expected error", targetNames[0])
		}

		// 3. MatchLegacyStartupArgs with SanitizedStartupArguments.
		if err := MatchLegacyStartupArgs(args, nil, hostRep, portRep); err == nil {
			rt.Fatalf("MatchLegacyStartupArgs on empty liveCommand must fail")
		} else {
			var pe *config.PreparationError
			if !errors.As(err, &pe) || pe.Reason != legacyArgMismatchReasonCode {
				rt.Fatalf("empty liveCommand error = %v, want %s", err, legacyArgMismatchReasonCode)
			}
		}

		// Inject a random sensitive flag into liveCommand[1:]; sanitization must strip it
		// so MatchLegacyStartupArgs still succeeds.
		expectedAfter := ReplaceStartupArguments(args, func() map[string]string {
			m := map[string]string{}
			if hostRep != "" {
				m["--host"] = hostRep
			}
			if portRep > 0 {
				m["--port"] = strconv.Itoa(portRep)
			}
			return m
		}())
		liveCmd := []string{"/usr/bin/llama-server"}
		insertAt := 0
		if len(expectedAfter) > 0 {
			insertAt = rapid.IntRange(0, len(expectedAfter)).Draw(rt, "sensInsertAt")
		}
		sensFlag := rapid.SampledFrom(sensitiveList).Draw(rt, "sensFlag")
		sensVal := rapid.StringMatching(`[a-zA-Z0-9]{4,10}`).Draw(rt, "sensVal")
		sensInline := rapid.Bool().Draw(rt, "sensInline")
		liveCmd = append(liveCmd, expectedAfter[:insertAt]...)
		if sensInline {
			liveCmd = append(liveCmd, sensFlag+"="+sensVal)
		} else {
			liveCmd = append(liveCmd, sensFlag, sensVal)
		}
		liveCmd = append(liveCmd, expectedAfter[insertAt:]...)

		if !slices.Equal(SanitizedStartupArguments(liveCmd[1:]), expectedAfter) {
			rt.Fatalf("SanitizedStartupArguments failed to strip %s: got %v, want %v", sensFlag, SanitizedStartupArguments(liveCmd[1:]), expectedAfter)
		}
		if err := MatchLegacyStartupArgs(args, liveCmd, hostRep, portRep); err != nil {
			rt.Fatalf("MatchLegacyStartupArgs failed on matching liveCmd: %v", err)
		}

		// Any extra non-sensitive token must break MatchLegacyStartupArgs.
		perturbed := append(append([]string(nil), liveCmd...), "--unexpected-flag")
		err := MatchLegacyStartupArgs(args, perturbed, hostRep, portRep)
		var pe *config.PreparationError
		if !errors.As(err, &pe) || pe.Reason != legacyArgMismatchReasonCode {
			rt.Fatalf("MatchLegacyStartupArgs on perturbed liveCmd = %v, want %s", err, legacyArgMismatchReasonCode)
		}
	})
}
