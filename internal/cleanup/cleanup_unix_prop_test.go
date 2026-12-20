//go:build !windows

package cleanup

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/store"

	"pgregory.net/rapid"
)

// TestPropCanonicalExistingDirRefusesSymlinksWithTrailingSlashes covers INF-696-cleanup-01.
func TestPropCanonicalExistingDirRefusesSymlinksWithTrailingSlashes(t *testing.T) {
	base := t.TempDir()

	rapid.Check(t, func(rt *rapid.T) {
		dir, err := os.MkdirTemp(base, "sym-trail-*")
		if err != nil {
			rt.Fatal(err)
		}
		rt.Cleanup(func() { _ = os.RemoveAll(dir) })

		realDir := filepath.Join(dir, "real-dir")
		if err := os.MkdirAll(realDir, 0o755); err != nil {
			rt.Fatal(err)
		}
		symDir := filepath.Join(dir, "sym-dir")
		if err := os.Symlink(realDir, symDir); err != nil {
			rt.Fatal(err)
		}

		sep := string(filepath.Separator)
		nSeps := rapid.IntRange(1, 5).Draw(rt, "trailing_seps")
		nDots := rapid.IntRange(0, 3).Draw(rt, "dot_suffixes")
		tail := strings.Repeat(sep, nSeps)
		for i := 0; i < nDots; i++ {
			if i > 0 {
				tail += strings.Repeat(sep, rapid.IntRange(1, 3).Draw(rt, fmt.Sprintf("dot_sep_%d", i)))
			}
			tail += "."
		}
		if nDots > 0 {
			tail += strings.Repeat(sep, rapid.IntRange(0, 3).Draw(rt, "after_dot_seps"))
		}

		// Symlink with any trailing separator or "/." decoration must be refused.
		decoratedSym := symDir + tail
		got, err := canonicalExistingDir(decoratedSym)
		if be, ok := IsBlocked(err); !ok || be.Code != "symlink_refused" {
			rt.Fatalf("canonicalExistingDir(%q) = (%q, %v), want BlockedError(symlink_refused)", decoratedSym, got, err)
		}
		if got != "" {
			rt.Fatalf("canonicalExistingDir(%q) returned non-empty path %q on symlink refusal", decoratedSym, got)
		}

		// Real directory with the same trailing decoration must succeed and resolve cleanly.
		decoratedReal := realDir + tail
		gotReal, err := canonicalExistingDir(decoratedReal)
		if err != nil {
			rt.Fatalf("canonicalExistingDir(%q) on real dir failed: %v", decoratedReal, err)
		}
		wantReal, err := filepath.EvalSymlinks(realDir)
		if err != nil {
			rt.Fatal(err)
		}
		wantReal, err = filepath.Abs(wantReal)
		if err != nil {
			rt.Fatal(err)
		}
		if gotReal != filepath.Clean(wantReal) {
			rt.Fatalf("canonicalExistingDir(%q) = %q, want %q", decoratedReal, gotReal, filepath.Clean(wantReal))
		}
	})
}

// TestPropCleanupBlocksSymlinkAncestorsAndPreservesPartialResult covers INF-696-cleanup-02.
func TestPropCleanupBlocksSymlinkAncestorsAndPreservesPartialResult(t *testing.T) {
	base := t.TempDir()

	rapid.Check(t, func(rt *rapid.T) {
		dir, err := os.MkdirTemp(base, "anc-*")
		if err != nil {
			rt.Fatal(err)
		}
		rt.Cleanup(func() { _ = os.RemoveAll(dir) })

		root := filepath.Join(dir, "root")
		outside := filepath.Join(dir, "outside")
		if err := os.MkdirAll(root, 0o755); err != nil {
			rt.Fatal(err)
		}
		if err := os.MkdirAll(outside, 0o755); err != nil {
			rt.Fatal(err)
		}
		victimFile := filepath.Join(outside, "victim.txt")
		if err := os.WriteFile(victimFile, []byte("untouched"), 0o600); err != nil {
			rt.Fatal(err)
		}

		depth := rapid.IntRange(1, 5).Draw(rt, "depth")
		// mode: 0=root symlink, 1=intermediate ancestor symlink, 2=leaf symlink, 3=out-of-root target
		mode := rapid.IntRange(0, 3).Draw(rt, "mode")

		var checkRoot, blockedTarget, wantCode string
		switch mode {
		case 0: // symlink root
			symRoot := filepath.Join(dir, "sym-root")
			if err := os.Symlink(outside, symRoot); err != nil {
				rt.Fatal(err)
			}
			checkRoot = symRoot
			blockedTarget = filepath.Join(symRoot, "victim.txt")
			wantCode = "symlink_refused"
		case 1: // intermediate ancestor symlink
			checkRoot = root
			symIdx := 0
			if depth > 1 {
				symIdx = rapid.IntRange(0, depth-2).Draw(rt, "sym_idx")
			}
			cur := root
			for i := 0; i < symIdx; i++ {
				cur = filepath.Join(cur, fmt.Sprintf("z-d%d", i))
				if err := os.MkdirAll(cur, 0o755); err != nil {
					rt.Fatal(err)
				}
			}
			// Place symlink at symIdx pointing to outside (with nested subdirs created in outside if needed).
			symLinkPath := filepath.Join(cur, fmt.Sprintf("z-d%d", symIdx))
			if err := os.Symlink(outside, symLinkPath); err != nil {
				rt.Fatal(err)
			}
			outCur := outside
			targetCur := symLinkPath
			for i := symIdx + 1; i < depth; i++ {
				seg := fmt.Sprintf("sub%d", i)
				outCur = filepath.Join(outCur, seg)
				targetCur = filepath.Join(targetCur, seg)
			}
			if err := os.MkdirAll(outCur, 0o755); err != nil {
				rt.Fatal(err)
			}
			victimFile = filepath.Join(outCur, "leaf.txt")
			if err := os.WriteFile(victimFile, []byte("untouched"), 0o600); err != nil {
				rt.Fatal(err)
			}
			blockedTarget = filepath.Join(targetCur, "leaf.txt")
			wantCode = "symlink_refused"
		case 2: // leaf symlink
			checkRoot = root
			cur := root
			for i := 0; i < depth; i++ {
				cur = filepath.Join(cur, fmt.Sprintf("z-d%d", i))
			}
			if err := os.MkdirAll(cur, 0o755); err != nil {
				rt.Fatal(err)
			}
			blockedTarget = filepath.Join(cur, "leaf.txt")
			if err := os.Symlink(victimFile, blockedTarget); err != nil {
				rt.Fatal(err)
			}
			wantCode = "symlink_refused"
		default: // out-of-root path
			checkRoot = root
			blockedTarget = victimFile
			wantCode = "protected_path"
		}

		// verifyNoSymlinkAncestors must reject with the exact expected BlockedError code.
		vErr := verifyNoSymlinkAncestors(checkRoot, blockedTarget)
		if be, ok := IsBlocked(vErr); !ok || be.Code != wantCode {
			rt.Fatalf("mode=%d verifyNoSymlinkAncestors(%q, %q) = %v, want BlockedError(%s)", mode, checkRoot, blockedTarget, vErr, wantCode)
		}

		// finalizePlannedResult partial accounting check (skip mode==0 since root itself is symlink so no valid items precede it).
		if mode != 0 {
			nValid := rapid.IntRange(1, 4).Draw(rt, "n_valid")
			planned := make([]plannedTarget, 0, nValid+1)
			var wantBytes int64
			wantRemoved := make([]string, 0, nValid)
			for i := 0; i < nValid; i++ {
				// Prefix "00-" ensures these sort strictly before "z-..." (and outside path check uses sorted order).
				p := filepath.Join(root, fmt.Sprintf("00-valid-%d.bin", i))
				sz := rapid.IntRange(1, 64).Draw(rt, fmt.Sprintf("sz_%d", i))
				if err := os.WriteFile(p, make([]byte, sz), 0o600); err != nil {
					rt.Fatal(err)
				}
				planned = append(planned, plannedTarget{path: p, isDir: false, bytes: int64(sz)})
			}
			// Only valid items sorting strictly before blockedTarget will be deleted prior to failure.
			planned = append(planned, plannedTarget{path: blockedTarget, isDir: false, bytes: 9})
			for _, item := range planned[:nValid] {
				if item.path < blockedTarget {
					wantRemoved = append(wantRemoved, item.path)
					wantBytes += item.bytes
				}
			}

			res, fErr := finalizePlannedResult(ModeWorkspace, checkRoot, ScopeIntermediates, false, planned)
			if be, ok := IsBlocked(fErr); !ok || be.Code != wantCode {
				rt.Fatalf("mode=%d finalizePlannedResult err = %v, want BlockedError(%s)", mode, fErr, wantCode)
			}
			if res.TargetCount != len(planned) {
				rt.Fatalf("TargetCount = %d, want %d", res.TargetCount, len(planned))
			}
			if res.RemovedCount != len(res.Removed) || res.RemovedCount != len(wantRemoved) {
				rt.Fatalf("RemovedCount=%d len(Removed)=%d want=%d (removed=%v)", res.RemovedCount, len(res.Removed), len(wantRemoved), res.Removed)
			}
			if res.ReclaimedBytes != wantBytes {
				rt.Fatalf("ReclaimedBytes = %d, want %d", res.ReclaimedBytes, wantBytes)
			}
			// Outside victim file must NEVER be deleted.
			if _, statErr := os.Stat(victimFile); statErr != nil {
				rt.Fatalf("outside victim file was deleted or damaged: %v", statErr)
			}
		}
	})
}

// TestPropValidateWorkspaceDBSidecars covers INF-696-cleanup-05.
func TestPropValidateWorkspaceDBSidecars(t *testing.T) {
	base := t.TempDir()
	kinds := []string{"absent", "regular", "symlink", "dir"}

	rapid.Check(t, func(rt *rapid.T) {
		dir, err := os.MkdirTemp(base, "wsdb-*")
		if err != nil {
			rt.Fatal(err)
		}
		rt.Cleanup(func() { _ = os.RemoveAll(dir) })

		ws := filepath.Join(dir, "ws")
		if err := os.MkdirAll(ws, 0o755); err != nil {
			rt.Fatal(err)
		}
		outside := filepath.Join(dir, "outside.bin")
		if err := os.WriteFile(outside, []byte("x"), 0o600); err != nil {
			rt.Fatal(err)
		}

		names := []string{
			store.WorkspaceDBFileName,
			store.WorkspaceDBFileName + "-wal",
			store.WorkspaceDBFileName + "-shm",
		}
		wantCode := ""
		for _, name := range names {
			k := rapid.SampledFrom(kinds).Draw(rt, name)
			p := filepath.Join(ws, name)
			switch k {
			case "absent":
			case "regular":
				if err := os.WriteFile(p, []byte("ok"), 0o600); err != nil {
					rt.Fatal(err)
				}
			case "symlink":
				if err := os.Symlink(outside, p); err != nil {
					rt.Fatal(err)
				}
				if wantCode == "" {
					wantCode = "symlink_refused"
				}
			case "dir":
				if err := os.Mkdir(p, 0o755); err != nil {
					rt.Fatal(err)
				}
				if wantCode == "" {
					wantCode = "invalid_input"
				}
			}
		}

		err = validateWorkspaceDBForCleanup(ws)
		if wantCode == "" {
			if err != nil {
				rt.Fatalf("validateWorkspaceDBForCleanup returned unexpected error: %v", err)
			}
		} else {
			if be, ok := IsBlocked(err); !ok || be.Code != wantCode {
				rt.Fatalf("validateWorkspaceDBForCleanup = %v, want BlockedError(%s)", err, wantCode)
			}
		}
	})
}

// TestPropWorkspaceOwnerSymlinksFailClosed supplements INF-696-cleanup-06 for Unix symlinks.
func TestPropWorkspaceOwnerSymlinksFailClosed(t *testing.T) {
	base := t.TempDir()

	rapid.Check(t, func(rt *rapid.T) {
		dir, err := os.MkdirTemp(base, "ownsym-*")
		if err != nil {
			rt.Fatal(err)
		}
		rt.Cleanup(func() { _ = os.RemoveAll(dir) })

		ws := filepath.Join(dir, "ws")
		outside := filepath.Join(dir, "outside")
		if err := os.MkdirAll(filepath.Join(ws, "logs"), 0o755); err != nil {
			rt.Fatal(err)
		}
		if err := os.MkdirAll(outside, 0o755); err != nil {
			rt.Fatal(err)
		}
		outFile := filepath.Join(outside, "owner.json")
		if err := os.WriteFile(outFile, []byte(`{"pid":1,"start_ticks":1,"log_file":"engine-a.log"}`), 0o600); err != nil {
			rt.Fatal(err)
		}

		scenario := rapid.IntRange(0, 2).Draw(rt, "scenario")
		switch scenario {
		case 0: // symlink engine-owner.json
			if err := os.Symlink(outFile, filepath.Join(ws, "logs", "engine-owner.json")); err != nil {
				rt.Fatal(err)
			}
		case 1: // symlink engine-owners directory
			if err := os.Symlink(outside, filepath.Join(ws, "engine-owners")); err != nil {
				rt.Fatal(err)
			}
		default: // symlink file inside engine-owners directory
			if err := os.MkdirAll(filepath.Join(ws, "engine-owners"), 0o755); err != nil {
				rt.Fatal(err)
			}
			if err := os.Symlink(outFile, filepath.Join(ws, "engine-owners", "svc.json")); err != nil {
				rt.Fatal(err)
			}
		}

		_, err = activeWorkspaceEngineLogs(ws, func(int) (int64, error) { return 0, os.ErrNotExist })
		if be, ok := IsBlocked(err); !ok || be.Code != "symlink_refused" {
			rt.Fatalf("scenario=%d activeWorkspaceEngineLogs = %v, want BlockedError(symlink_refused)", scenario, err)
		}
	})
}
