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

func validFixturePath(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve caller path")
	}
	base := t.TempDir()
	cfgDir, contractsDir := filepath.Join(base, "config"), filepath.Join(base, "contracts")
	_ = os.MkdirAll(cfgDir, 0o755)
	_ = os.MkdirAll(contractsDir, 0o755)
	_, bndRaw := writeTestBundle(t, contractsDir)
	_ = os.WriteFile(filepath.Join(contractsDir, "bundle.valid.json"), bndRaw, 0o644)
	rawTOML, err := os.ReadFile(filepath.Join(filepath.Dir(file), "testdata", "valid.toml"))
	if err != nil {
		t.Fatalf("read valid.toml: %v", err)
	}
	dst := filepath.Join(cfgDir, "valid.toml")
	if err := os.WriteFile(dst, rawTOML, 0o644); err != nil {
		t.Fatal(err)
	}
	return dst
}

func writeTestBundle(t *testing.T, dir string) (string, []byte) {
	t.Helper()
	smokeBytes, err := bundles.BundleBytes("zh-smoke")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := bundles.ValidateBundleBytes(smokeBytes)
	if err != nil {
		t.Fatal(err)
	}
	doc["bundle_id"], doc["version"] = "fixture-bundle-v1", "fixture-v1"
	delete(doc, "review_records")
	if cases, ok := doc["cases"].([]any); ok && len(cases) > 4 {
		doc["cases"] = cases[:4]
	}
	h, err := bundles.ContentHash(doc)
	if err != nil {
		t.Fatal(err)
	}
	doc["review_records"] = []any{map[string]any{"reviewer": "fixture", "reviewed_at": "2026-12-08", "content_sha256": h, "conclusion": "approved"}}
	raw, err := canonicaljson.MarshalCompact(doc)
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "bundle.json")
	if err := os.WriteFile(dst, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return dst, raw
}

func writeCanonicalJSONFile(t *testing.T, dst string, val any) (string, string) {
	t.Helper()
	raw, err := canonicaljson.MarshalCompact(val)
	if err != nil {
		t.Fatalf("marshal %s: %v", dst, err)
	}
	_ = os.MkdirAll(filepath.Dir(dst), 0o755)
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
			switch arr := kv.val.(type) {
			case []string:
				_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
				_ = binary.Write(&buf, binary.LittleEndian, uint64(len(arr)))
				for _, item := range arr {
					writeStr(item)
				}
			case []uint32:
				_ = binary.Write(&buf, binary.LittleEndian, uint32(4))
				_ = binary.Write(&buf, binary.LittleEndian, uint64(len(arr)))
				for _, x := range arr {
					_ = binary.Write(&buf, binary.LittleEndian, x)
				}
			default:
				t.Fatalf("unsupported array %T", kv.val)
			}
		case 10:
			_ = binary.Write(&buf, binary.LittleEndian, kv.val.(uint64))
		default:
			t.Fatalf("unsupported gguf kind %d", kv.kind)
		}
	}
	return buf.Bytes()
}

func makeExecutable(t *testing.T, p, content string) string {
	t.Helper()
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	res, err := resolvePath(p)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func requireDarwinArm64(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		t.Skip("mlx-lm local engine tests require darwin/arm64")
	}
}

func quoteTOML(s string) string { b, _ := json.Marshal(s); return string(b) }
func stringsJoinTOML(items []string) string {
	parts := make([]string, len(items))
	for i, s := range items {
		parts[i] = quoteTOML(s)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}
