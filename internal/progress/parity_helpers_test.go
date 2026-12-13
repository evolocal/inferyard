package progress

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/provisioning"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve caller path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func initTestWorkspace(t *testing.T, ws string, bundleNames ...string) map[string]any {
	t.Helper()
	details, err := provisioning.InitWorkspace(t.Context(), provisioning.InitWorkspaceOptions{
		OutDir:  ws,
		Bundles: bundleNames,
	})
	if err != nil {
		t.Fatalf("InitWorkspace(%s, %v): %v", ws, bundleNames, err)
	}
	return details
}

func inspectWorkspaceOK(t *testing.T, label string, opts InspectOptions) map[string]any {
	t.Helper()
	goDoc, err := InspectWorkspace(t.Context(), opts)
	if err != nil {
		t.Fatalf("%s: InspectWorkspace failed: %v", label, err)
	}
	if _, err := canonicaljson.MarshalCompact(goDoc); err != nil {
		t.Fatalf("%s: marshal InspectWorkspace output: %v", label, err)
	}
	return goDoc
}

func writeJSONFile(t *testing.T, path string, value any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	raw, err := canonicaljson.MarshalCompact(value)
	if err != nil {
		t.Fatalf("marshal %s: %v", path, err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func writeTextFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func cloneAny(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = cloneAny(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = cloneAny(val)
		}
		return out
	case []string:
		out := make([]string, len(x))
		copy(out, x)
		return out
	default:
		return v
	}
}

func loadValidProgressConfig(t *testing.T, bundlePath, bundleVersion string) map[string]any {
	t.Helper()
	src := filepath.Join(repoRoot(t), "internal", "config", "testdata", "valid.toml")
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read valid.toml: %v", err)
	}
	text := strings.Replace(string(raw), `path = "../contracts/bundle.valid.json"`, `path = "`+filepath.ToSlash(bundlePath)+`"`, 1)
	text = strings.Replace(text, `version = "fixture-v1"`, `version = "`+bundleVersion+`"`, 1)
	staged := filepath.Join(t.TempDir(), "valid.toml")
	if err := os.WriteFile(staged, []byte(text), 0o600); err != nil {
		t.Fatalf("write staged valid.toml: %v", err)
	}
	cfg, err := config.LoadConfig(staged)
	if err != nil {
		t.Fatalf("LoadConfig(staged valid.toml): %v", err)
	}
	return cfg
}
