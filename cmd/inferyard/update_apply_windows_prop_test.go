//go:build windows

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"pgregory.net/rapid"
)

// INF-696-cli-04: windows_apply_self_update_preserves_stale_backups_when_target_absent
func TestPropWindowsApplySelfUpdatePreservesStaleBackupsWhenTargetAbsent(t *testing.T) {
	curPID := strconv.Itoa(os.Getpid())
	staleIDGen := rapid.StringMatching(`[a-z0-9]{1,8}`).Filter(func(s string) bool {
		return s != curPID
	})

	rapid.Check(t, func(rt *rapid.T) {
		dir := t.TempDir()
		staleIDs := rapid.SliceOfN(staleIDGen, 0, 5).Draw(rt, "staleIDs")
		targetExists := rapid.Bool().Draw(rt, "targetExists")
		targetIsDir := !targetExists && rapid.IntRange(0, 4).Draw(rt, "dirCase") == 0
		payload := rapid.SliceOfN(rapid.Byte(), 1, 4096).Draw(rt, "payload")
		existingBytes := rapid.SliceOfN(rapid.Byte(), 1, 4096).Draw(rt, "existingBytes")

		stalePaths := make(map[string][]byte, len(staleIDs))
		for _, id := range staleIDs {
			p := filepath.Join(dir, ".inferyard-old-"+id+".exe")
			content := []byte("stale-" + id)
			if err := os.WriteFile(p, content, 0o644); err != nil {
				rt.Fatalf("write stale backup %s: %v", p, err)
			}
			stalePaths[p] = content
		}

		targetPath := filepath.Join(dir, "inferyard.exe")
		if targetIsDir {
			if err := os.MkdirAll(targetPath, 0o755); err != nil {
				rt.Fatalf("mkdir target dir: %v", err)
			}
			sentinel := filepath.Join(targetPath, "keep.txt")
			if err := os.WriteFile(sentinel, []byte("untouched"), 0o644); err != nil {
				rt.Fatalf("write sentinel: %v", err)
			}
			if err := applySelfUpdateBinary(targetPath, payload); err == nil {
				rt.Fatalf("expected error when targetPath %s is a directory", targetPath)
			}
			gotSentinel, err := os.ReadFile(sentinel)
			if err != nil || string(gotSentinel) != "untouched" {
				rt.Fatalf("directory target contents modified: err=%v got=%q", err, gotSentinel)
			}
			for p, want := range stalePaths {
				got, err := os.ReadFile(p)
				if err != nil || !bytes.Equal(got, want) {
					rt.Fatalf("stale backup %s altered on directory error: err=%v", p, err)
				}
			}
			return
		}

		if targetExists {
			if err := os.WriteFile(targetPath, existingBytes, 0o755); err != nil {
				rt.Fatalf("write existing target: %v", err)
			}
		}

		if err := applySelfUpdateBinary(targetPath, payload); err != nil {
			rt.Fatalf("applySelfUpdateBinary(targetExists=%v): %v", targetExists, err)
		}

		gotPayload, err := os.ReadFile(targetPath)
		if err != nil {
			rt.Fatalf("read promoted target: %v", err)
		}
		if !bytes.Equal(gotPayload, payload) {
			rt.Fatalf("promoted payload mismatch: got %d bytes, want %d bytes", len(gotPayload), len(payload))
		}

		for p, want := range stalePaths {
			got, readErr := os.ReadFile(p)
			if targetExists {
				if !os.IsNotExist(readErr) {
					rt.Fatalf("expected stale backup %s removed when target existed, err=%v", p, readErr)
				}
			} else {
				if readErr != nil || !bytes.Equal(got, want) {
					rt.Fatalf("expected stale backup %s preserved when target absent, err=%v", p, readErr)
				}
			}
		}
	})
}
