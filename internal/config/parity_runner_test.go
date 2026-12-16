package config

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"inferyard/internal/bundles"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve caller path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

// validFixturePath stages internal/config/testdata/valid.toml alongside a matching
// ../contracts/bundle.valid.json in t.TempDir() so relative bundle paths resolve cleanly.
func validFixturePath(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	cfgDir := filepath.Join(base, "config")
	contractsDir := filepath.Join(base, "contracts")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(contractsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, bndRaw := writeTestBundle(t, contractsDir)
	if err := os.WriteFile(filepath.Join(contractsDir, "bundle.valid.json"), bndRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	srcTOML := filepath.Join(repoRoot(t), "internal", "config", "testdata", "valid.toml")
	rawTOML, err := os.ReadFile(srcTOML)
	if err != nil {
		t.Fatalf("read testdata valid.toml: %v", err)
	}
	dstTOML := filepath.Join(cfgDir, "valid.toml")
	if err := os.WriteFile(dstTOML, rawTOML, 0o644); err != nil {
		t.Fatal(err)
	}
	return dstTOML
}

func writeTestBundle(t *testing.T, dir string) (string, []byte) {
	t.Helper()
	smokeBytes, err := bundles.BundleBytes("zh-smoke")
	if err != nil {
		t.Fatalf("BundleBytes(zh-smoke): %v", err)
	}
	doc, err := bundles.ValidateBundleBytes(smokeBytes)
	if err != nil {
		t.Fatalf("ValidateBundleBytes(zh-smoke): %v", err)
	}
	doc["bundle_id"] = "fixture-bundle-v1"
	doc["version"] = "fixture-v1"
	delete(doc, "review_records")
	if cases, ok := doc["cases"].([]any); ok && len(cases) > 4 {
		doc["cases"] = cases[:4]
	}
	h, err := bundles.ContentHash(doc)
	if err != nil {
		t.Fatalf("ContentHash: %v", err)
	}
	doc["review_records"] = []any{
		map[string]any{
			"reviewer":       "fixture",
			"reviewed_at":    "2026-12-08",
			"content_sha256": h,
			"conclusion":     "approved",
		},
	}
	raw, err := canonicaljson.MarshalCompact(doc)
	if err != nil {
		t.Fatalf("marshal fixture bundle: %v", err)
	}
	dst := filepath.Join(dir, "bundle.json")
	if err := os.WriteFile(dst, raw, 0o644); err != nil {
		t.Fatalf("write bundle: %v", err)
	}
	return dst, raw
}

func writeCanonicalJSONFile(t *testing.T, dst string, val any) (string, string) {
	t.Helper()
	raw, err := canonicaljson.MarshalCompact(val)
	if err != nil {
		t.Fatalf("marshal %s: %v", dst, err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dst, err)
	}
	if err := os.WriteFile(dst, raw, 0o644); err != nil {
		t.Fatalf("write %s: %v", dst, err)
	}
	return dst, evidence.SHA256Bytes(raw)
}

type ggufKV struct {
	key  string
	kind uint32
	val  any
}

func buildSyntheticGGUF(t *testing.T, version uint32, tensors uint64, kvs []ggufKV) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString("GGUF")
	_ = binary.Write(&buf, binary.LittleEndian, version)
	_ = binary.Write(&buf, binary.LittleEndian, tensors)
	_ = binary.Write(&buf, binary.LittleEndian, uint64(len(kvs)))
	writeStr := func(s string) {
		_ = binary.Write(&buf, binary.LittleEndian, uint64(len(s)))
		buf.WriteString(s)
	}
	for _, kv := range kvs {
		writeStr(kv.key)
		_ = binary.Write(&buf, binary.LittleEndian, kv.kind)
		switch kv.kind {
		case 0:
			buf.WriteByte(kv.val.(uint8))
		case 2:
			_ = binary.Write(&buf, binary.LittleEndian, kv.val.(uint16))
		case 4:
			_ = binary.Write(&buf, binary.LittleEndian, kv.val.(uint32))
		case 5:
			_ = binary.Write(&buf, binary.LittleEndian, kv.val.(int32))
		case 6:
			_ = binary.Write(&buf, binary.LittleEndian, kv.val.(float32))
		case 7:
			if kv.val.(bool) {
				buf.WriteByte(1)
			} else {
				buf.WriteByte(0)
			}
		case 8:
			writeStr(kv.val.(string))
		case 9:
			items := kv.val.([]string)
			_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
			_ = binary.Write(&buf, binary.LittleEndian, uint64(len(items)))
			for _, item := range items {
				writeStr(item)
			}
		case 10:
			_ = binary.Write(&buf, binary.LittleEndian, kv.val.(uint64))
		default:
			t.Fatalf("unsupported test gguf kind %d", kv.kind)
		}
	}
	return buf.Bytes()
}

func makeExecutable(t *testing.T, p string, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", p, err)
	}
	if err := os.WriteFile(p, []byte(content), 0o755); err != nil {
		t.Fatalf("write exe %s: %v", p, err)
	}
	res, err := resolvePath(p)
	if err != nil {
		t.Fatalf("resolve %s: %v", p, err)
	}
	return res
}

func requireDarwinArm64(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		t.Skip("mlx-lm local engine tests require darwin/arm64")
	}
}

func quoteTOML(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func stringsJoinTOML(items []string) string {
	parts := make([]string, len(items))
	for i, s := range items {
		parts[i] = quoteTOML(s)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}
