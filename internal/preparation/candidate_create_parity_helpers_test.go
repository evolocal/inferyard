package preparation

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
)

type candDirSnapshot struct {
	files   map[string][]byte
	hasOMLX bool
}

func candSnapshotDir(t *testing.T, dir string) candDirSnapshot {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir %s: %v", dir, err)
	}
	snap := candDirSnapshot{files: map[string][]byte{}}
	for _, ent := range entries {
		name := ent.Name()
		full := filepath.Join(dir, name)
		if ent.IsDir() {
			if name == "omlx-base" {
				snap.hasOMLX = true
			}
			continue
		}
		raw, err := os.ReadFile(full)
		if err != nil {
			t.Fatalf("read %s: %v", full, err)
		}
		snap.files[name] = raw
	}
	return snap
}

func candExtractMLXScriptArg(tomlBytes []byte) string {
	for _, line := range strings.Split(string(tomlBytes), "\n") {
		if !strings.HasPrefix(line, "startup_args = ") {
			continue
		}
		if idx := strings.Index(line, `mlx_server.py"`); idx > 0 {
			start := strings.LastIndex(line[:idx], `"`)
			if start >= 0 {
				return line[start+1 : idx+len("mlx_server.py")]
			}
		}
	}
	return ""
}

func candVerifyCreateContract(t *testing.T, label string, opts CreateCandidateOptions, isMLX bool) map[string]any {
	t.Helper()
	outs := opts.Outs
	if len(outs) == 0 && opts.Out != "" {
		outs = []string{opts.Out}
	}

	goRes, err := CreateCandidate(context.Background(), opts)
	if err != nil {
		t.Fatalf("%s: Go CreateCandidate failed: %v", label, err)
	}
	if _, err := canonicaljson.MarshalCompact(goRes); err != nil {
		t.Fatalf("%s: marshal Go result: %v", label, err)
	}

	for i, dir := range outs {
		snap := candSnapshotDir(t, dir)
		tomlRaw, ok := snap.files["candidate.toml"]
		if !ok {
			t.Fatalf("%s[%d]: missing candidate.toml in %s", label, i, dir)
		}
		parsed, err := config.ParseTOML(tomlRaw, "config", "invalid")
		if err != nil {
			t.Fatalf("%s[%d]: candidate.toml parse err: %v", label, i, err)
		}
		if _, err := config.LoadConfigWithBundle(filepath.Join(dir, "candidate.toml")); err != nil {
			t.Fatalf("%s[%d]: LoadConfigWithBundle failed: %v", label, i, err)
		}
		if _, isLocal := parsed["definition"]; !isLocal {
			if outSec, ok := parsed["output"].(map[string]any); ok {
				if mem, okM := strictInt(outSec["min_available_memory_bytes"]); okM {
					const minFloor = int64(256 << 20)
					const gib = int64(1 << 30)
					if mem < minFloor || mem > 8*gib {
						t.Fatalf("%s[%d]: min_available_memory_bytes=%d out of [256MiB,8GiB]", label, i, mem)
					}
				}
			}
		} else if outSec, ok := parsed["output"].(map[string]any); ok {
			if mem, okM := strictInt(outSec["min_available_memory_bytes"]); okM && mem != int64(256<<20) {
				t.Fatalf("%s[%d]: local min_available_memory_bytes=%d, want 256MiB (%d)", label, i, mem, int64(256<<20))
			}
		}
		if prepRaw, ok := snap.files["preparation.json"]; !ok {
			t.Fatalf("%s[%d]: missing preparation.json in %s", label, i, dir)
		} else if _, err := canonicaljson.ParseStrict(prepRaw); err != nil {
			t.Fatalf("%s[%d]: parse preparation.json: %v", label, i, err)
		}
		if shaRaw, ok := snap.files["engine-sha256.json"]; ok {
			if _, err := canonicaljson.ParseStrict(shaRaw); err != nil {
				t.Fatalf("%s[%d]: parse engine-sha256.json: %v", label, i, err)
			}
		}
		if isMLX && i == 0 {
			mlxPath := candExtractMLXScriptArg(tomlRaw)
			if mlxPath == "" {
				t.Fatalf("%s: expected mlx_server.py in startup_args", label)
			}
			if _, err := os.Stat(mlxPath); err != nil {
				t.Fatalf("%s: materialized MLX script missing: %v", label, err)
			}
		}
		if strings.Contains(label, "omlx") && !snap.hasOMLX {
			t.Fatalf("%s[%d]: expected omlx-base directory in %s", label, i, dir)
		}
	}
	return goRes
}
