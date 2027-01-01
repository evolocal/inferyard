package config

import (
	"os"
	"path/filepath"
	"strings"

	"inferyard/internal/fileio"
)

func resolvePayloadCwd(cwd string, bases []string, rejectSymlink bool) string {
	if cwd == "" {
		return ""
	}
	if filepath.IsAbs(cwd) {
		if fileio.IsDir(cwd) && (!rejectSymlink || !fileio.IsLinkedPath(cwd)) {
			return cwd
		}
		return ""
	}
	for _, b := range bases {
		if b == "" {
			continue
		}
		cand := filepath.Join(b, cwd)
		if fileio.IsDir(cand) && (!rejectSymlink || !fileio.IsLinkedPath(cand)) {
			return cand
		}
	}
	return ""
}

func optionalQwen4AssetRef(raw any) (string, bool, bool) {
	if raw == nil {
		return "", false, true
	}
	if b, ok := raw.(bool); ok {
		return "", false, !b
	}
	s, ok := raw.(string)
	if !ok {
		return "", false, false
	}
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return "", false, true
	}
	return trimmed, true, true
}

func hasRegularNonEmptyFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}

func hasValidQwen4MTPDir(resolved string, payload map[string]any) bool {
	cands := []string{
		filepath.Join(resolved, "dense.bin"),
		filepath.Join(resolved, "mtp-manifest.json"),
	}
	if qwen4Tier(payload) != "" {
		cands = append(cands, filepath.Join(filepath.Dir(resolved), "mtp-q2_0.gguf"))
	}
	for _, p := range cands {
		if hasRegularNonEmptyFile(p) {
			return true
		}
	}
	for _, dir := range []string{resolved, filepath.Dir(resolved)} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			low := strings.ToLower(ent.Name())
			if !ent.IsDir() && strings.HasPrefix(low, "mtp-") && strings.HasSuffix(low, ".gguf") && hasRegularNonEmptyFile(filepath.Join(dir, ent.Name())) {
				return true
			}
		}
	}
	return false
}
