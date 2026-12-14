package config

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func sampleLocalCandidateDoc() map[string]any {
	h := strings.Repeat("a", 64)
	return map[string]any{
		"schema_version": int64(3), "definition": LocalConfigDefinition,
		"device": map[string]any{"id": "LAB-MACOS-001", "client_position": "same_host_native"},
		"bundle": map[string]any{"path": "/tmp/core.json", "version": "2026.04"},
		"model":  map[string]any{"display_name": "Qwen3-8B", "local_path": "/tmp/m.gguf", "template_sha256": h},
		"engine": map[string]any{
			"adapter": LocalAdapter, "family": "llama-cpp", "backend": "metal",
			"installation_path": "/tmp/inst.json", "installation_sha256": h,
			"startup_args": []any{"-m", "/tmp/m.gguf", "-c", "8192", "--jinja"},
			"environment":  map[string]any{}, "tuning": map[string]any{"prompt_cache": "disabled"},
		},
		"endpoint":   map[string]any{"url": "http://127.0.0.1:48857", "server_pid": int64(1), "process_start_ticks": int64(1)},
		"generation": map[string]any{"temperature": int64(0), "max_tokens": int64(1024), "reasoning_mode": "off"},
		"conditions": map[string]any{
			"context_size": int64(8192), "ac_online": true,
			"macos_power_policy": map[string]any{"source": "macos.iokit.power-policy.v1", "low_power_mode": int64(0), "power_mode": "unsupported", "power_mode_supported": false},
		},
		"safety":    map[string]any{"interval_seconds": int64(1), "check_environment": false},
		"execution": map[string]any{"timeout_seconds": int64(180), "warmup_prompt": "请只回答：准备就绪"},
		"evidence":  map[string]any{"parameter_evidence": []any{}, "service_evidence": []any{}},
		"output":    map[string]any{"root": "/tmp/r", "min_disk_bytes": int64(5368709120)},
	}
}

func TestTOMLWriterWriteVerifiedAtomicityAndSafety(t *testing.T) {
	dir := t.TempDir()
	doc := sampleLocalCandidateDoc()
	target := filepath.Join(dir, "candidate.toml")
	if err := WriteVerifiedTOML(target, doc); err != nil {
		t.Fatalf("WriteVerifiedTOML: %v", err)
	}
	raw, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	want, err := RenderTOML(doc)
	if err != nil || string(raw) != want {
		t.Fatalf("written mismatch (err=%v)", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatalf("leftover files: %v (%v)", entries, err)
	}
	if err := WriteVerifiedTOML(target, map[string]any{"schema_version": int64(3)}); !errors.Is(err, os.ErrExist) {
		t.Fatalf("overwrite err = %v", err)
	}
	if after, _ := os.ReadFile(target); string(after) != want {
		t.Fatal("existing file modified")
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Lstat(target); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("mode = %v (%v)", info.Mode().Perm(), err)
		}
		realDst, liveLink := filepath.Join(dir, "out.txt"), filepath.Join(dir, "live.toml")
		dangling, danglingDst := filepath.Join(dir, "dangling.toml"), filepath.Join(dir, "never.toml")
		_ = os.WriteFile(realDst, []byte("keep"), 0o600)
		_ = os.Symlink(realDst, liveLink)
		_ = os.Symlink(danglingDst, dangling)
		if !errors.Is(WriteVerifiedTOML(liveLink, doc), os.ErrExist) || !errors.Is(WriteVerifiedTOML(dangling, doc), os.ErrExist) {
			t.Fatal("symlink write should fail with os.ErrExist")
		}
		if _, err := os.Lstat(danglingDst); !os.IsNotExist(err) {
			t.Fatal("dangling target created")
		}
	}
	badDst := filepath.Join(dir, "nope.toml")
	if WriteVerifiedTOML(badDst, map[string]any{"x": math.NaN()}) == nil {
		t.Fatal("NaN write should fail")
	}
	if _, err := os.Lstat(badDst); !os.IsNotExist(err) {
		t.Fatal("file created on error")
	}
	if WriteVerifiedTOML("", doc) == nil || WriteVerifiedTOML(filepath.Join(dir, "missing", "c.toml"), doc) == nil {
		t.Fatal("invalid paths should fail")
	}
}
