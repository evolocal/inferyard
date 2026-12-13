package reporting

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve caller path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func assertCanonicalValid(t *testing.T, label string, val any) {
	t.Helper()
	if _, err := canonicaljson.MarshalCompact(val); err != nil {
		t.Fatalf("%s: canonicaljson.MarshalCompact failed: %v", label, err)
	}
}

func assertCanonicalEqual(t *testing.T, label string, gotVal any, wantBytes []byte) {
	t.Helper()
	gotBytes, err := canonicaljson.MarshalCompact(gotVal)
	if err != nil {
		t.Fatalf("%s: marshal value: %v", label, err)
	}
	if bytes.Equal(gotBytes, wantBytes) {
		return
	}
	var gotPretty, wantPretty bytes.Buffer
	_ = json.Indent(&gotPretty, gotBytes, "", "  ")
	_ = json.Indent(&wantPretty, wantBytes, "", "  ")
	t.Fatalf("%s: canonical JSON mismatch\n--- GOT ---\n%s\n--- WANT ---\n%s", label, gotPretty.String(), wantPretty.String())
}

func cloneAnyTest(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = cloneAnyTest(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = cloneAnyTest(val)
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

func loadValidReportingConfig(t *testing.T, bundlePath, bundleVersion string) (map[string]any, []byte) {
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
	return cfg, []byte(text)
}

func writeCanonicalFile(t *testing.T, path string, value any) []byte {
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
	return raw
}

func copyDirTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.Create(target)
		if err != nil {
			return err
		}
		defer out.Close()
		_, err = io.Copy(out, in)
		return err
	})
	if err != nil {
		t.Fatalf("copyDirTree(%s -> %s): %v", src, dst, err)
	}
}

func copyDirForMutation(t *testing.T, src string) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), filepath.Base(src))
	err := filepath.Walk(src, func(p string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, raw, 0o600)
	})
	if err != nil {
		t.Fatalf("copyDirForMutation(%s): %v", src, err)
	}
	return dst
}
