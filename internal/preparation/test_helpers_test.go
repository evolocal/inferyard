package preparation

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"inferyard/internal/embedded"
	"inferyard/internal/evidence"
)

func writeBytes(t *testing.T, p string, data []byte, mode os.FileMode) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(p), err)
	}
	if err := os.WriteFile(p, data, mode); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
	return p
}

func writeJSONFixture(t *testing.T, p string, val any) string {
	t.Helper()
	raw, err := json.MarshalIndent(val, "", "  ")
	if err != nil {
		t.Fatalf("marshal %s: %v", p, err)
	}
	return writeBytes(t, p, append(raw, '\n'), 0o644)
}

func appendGGUFString(buf *bytes.Buffer, s string) {
	_ = binary.Write(buf, binary.LittleEndian, uint64(len(s)))
	buf.WriteString(s)
}

type ggufKV struct {
	key string
	val any
}

func writeTestGGUF(t *testing.T, p string, tensors uint64, kvs ...ggufKV) string {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString("GGUF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(3))
	_ = binary.Write(&buf, binary.LittleEndian, tensors)
	_ = binary.Write(&buf, binary.LittleEndian, uint64(len(kvs)))
	for _, kv := range kvs {
		appendGGUFString(&buf, kv.key)
		switch v := kv.val.(type) {
		case string:
			_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
			appendGGUFString(&buf, v)
		case uint16:
			_ = binary.Write(&buf, binary.LittleEndian, uint32(2))
			_ = binary.Write(&buf, binary.LittleEndian, v)
		case uint32:
			_ = binary.Write(&buf, binary.LittleEndian, uint32(4))
			_ = binary.Write(&buf, binary.LittleEndian, v)
		case int32:
			_ = binary.Write(&buf, binary.LittleEndian, uint32(5))
			_ = binary.Write(&buf, binary.LittleEndian, v)
		case int64:
			_ = binary.Write(&buf, binary.LittleEndian, uint32(11))
			_ = binary.Write(&buf, binary.LittleEndian, v)
		default:
			t.Fatalf("unsupported gguf test value type %T", v)
		}
	}
	return writeBytes(t, p, buf.Bytes(), 0o644)
}

func writeTestNinfer(t *testing.T, p, name string, ctxLen int, hasMTP bool) string {
	t.Helper()
	components := map[string]any{
		"text": map[string]any{
			"config": map[string]any{
				"model_type":              "qwen3",
				"max_position_embeddings": ctxLen,
			},
		},
	}
	if hasMTP {
		components["mtp"] = map[string]any{"enabled": true}
	}
	dirDoc := map[string]any{
		"metadata":      map[string]any{"name": name},
		"components":    components,
		"chat_template": "{% for m in messages %}{{ m.content }}{% endfor %}",
	}
	dirBytes, err := json.Marshal(dirDoc)
	if err != nil {
		t.Fatalf("marshal ninfer dir: %v", err)
	}
	var buf bytes.Buffer
	buf.WriteString("NINFER\x00")
	buf.WriteByte(2)
	_ = binary.Write(&buf, binary.LittleEndian, uint64(len(dirBytes)))
	buf.Write(dirBytes)
	return writeBytes(t, p, buf.Bytes(), 0o644)
}

func writeTestDirModel(t *testing.T, dir string, cfg map[string]any, files map[string][]byte) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	if cfg != nil {
		writeJSONFixture(t, filepath.Join(dir, "config.json"), cfg)
	}
	writeJSONFixture(t, filepath.Join(dir, "tokenizer_config.json"), map[string]any{
		"chat_template": "{% for m in messages %}{{ m.content }}{% endfor %}",
	})
	if len(files) == 0 {
		writeBytes(t, filepath.Join(dir, "model.safetensors"), []byte("st"), 0o644)
	} else {
		for name, data := range files {
			writeBytes(t, filepath.Join(dir, name), data, 0o644)
		}
	}
	return dir
}

func writeTestInstallation(t *testing.T, instFile, family, exe, cwd string, roots []string, dataDir string, env map[string]string) string {
	t.Helper()
	if env == nil {
		env = map[string]string{}
	}
	doc := map[string]any{
		"schema_version":    3,
		"definition":        "local-engine-installation.v1",
		"family":            family,
		"executable":        exe,
		"working_directory": cwd,
		"environment":       env,
	}
	if roots != nil {
		doc["runtime_roots"] = roots
	}
	if dataDir != "" {
		doc["data_dir"] = dataDir
	}
	return writeJSONFixture(t, instFile, doc)
}

func hostTestSystem() string {
	switch runtime.GOOS {
	case "windows":
		return "Windows"
	case "linux":
		return "Linux"
	}
	return "Darwin"
}

func testExeName(system, name string) string {
	if system == "Windows" {
		return name + ".exe"
	}
	return name
}

func testVenvPython(system, venvDir string) string {
	if system == "Windows" {
		return filepath.Join(venvDir, "Scripts", "python.exe")
	}
	return filepath.Join(venvDir, "bin", "python")
}

func makePolystrataLayout(t *testing.T, root, system string, withVision bool) (pyExe, polyExe, strataExe string) {
	t.Helper()
	pyExe = writeBytes(t, testVenvPython(system, filepath.Join(root, ".venv")), []byte("#!/bin/sh\n"), 0o755)
	writeBytes(t, filepath.Join(root, ".venv", "pyvenv.cfg"), []byte("home = /usr/bin\n"), 0o644)
	writeBytes(t, filepath.Join(root, "terminal", "serve", "server.py"), []byte("# server\n"), 0o644)
	writeBytes(t, filepath.Join(root, "terminal", "setup.py"), []byte("# setup\n"), 0o644)
	polyExe = writeBytes(t, filepath.Join(root, "terminal", "engine-poly", testExeName(system, "strata-poly")), []byte("bin"), 0o755)
	strataExe = writeBytes(t, filepath.Join(root, "terminal", "engine", testExeName(system, "strata")), []byte("bin"), 0o755)
	if withVision {
		writeBytes(t, filepath.Join(root, "terminal", "engine-poly", testExeName(system, "strata-vision")), []byte("vis"), 0o755)
	}
	return pyExe, polyExe, strataExe
}

func makeStrataVersionedLayout(t *testing.T, root, system string) (pyExe, strataExe, termDir string) {
	t.Helper()
	termDir = filepath.Join(root, "terminal", "0.2.26")
	pyExe = writeBytes(t, testVenvPython(system, filepath.Join(root, ".venv")), []byte("#!/bin/sh\n"), 0o755)
	writeBytes(t, filepath.Join(root, ".venv", "pyvenv.cfg"), []byte("home = /usr/bin\n"), 0o644)
	writeBytes(t, filepath.Join(termDir, "serve", "server.py"), []byte("# server\n"), 0o644)
	writeBytes(t, filepath.Join(termDir, "setup.py"), []byte("# setup\n"), 0o644)
	strataExe = writeBytes(t, filepath.Join(root, "terminal", "engine", testExeName(system, "strata")), []byte("bin"), 0o755)
	return pyExe, strataExe, termDir
}

func makeTestRuntimeReceipt(t *testing.T, dir, profileName string) string {
	t.Helper()
	raw, err := fs.ReadFile(embedded.DataFS(), "community/profile/"+profileName+".json")
	if err != nil {
		t.Fatalf("read embedded profile %s: %v", profileName, err)
	}
	var prof map[string]any
	if err := json.Unmarshal(raw, &prof); err != nil {
		t.Fatalf("unmarshal profile: %v", err)
	}
	members := prof["members"].([]any)
	// Create sparse files of exact expected byte sizes so tests remain instant and tiny on disk.
	parsedMembers := make([]receiptMember, 0, len(members))
	for _, item := range members {
		m := item.(map[string]any)
		parsedMembers = append(parsedMembers, receiptMember{
			role:   m["role"].(string),
			path:   m["path"].(string),
			bytes:  int64(m["bytes"].(float64)),
			sha256: m["sha256"].(string),
		})
	}
	_, manifestRel, _, expected, err := computeOutputFiles(parsedMembers)
	if err != nil {
		t.Fatalf("computeOutputFiles: %v", err)
	}
	for rel, member := range expected {
		fp := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(fp), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", fp, err)
		}
		f, err := os.Create(fp)
		if err != nil {
			t.Fatalf("create %s: %v", fp, err)
		}
		if err := f.Truncate(member.bytes); err != nil {
			_ = f.Close()
			t.Fatalf("truncate %s: %v", fp, err)
		}
		_ = f.Close()
	}
	writeJSONFixture(t, filepath.Join(dir, filepath.FromSlash(manifestRel)), prof["libraries"])

	libs := prof["libraries"].(map[string]any)
	receipt := map[string]any{
		"kind":                     "community_runtime_receipt.v1",
		"schema_version":           3,
		"profile":                  prof["profile"],
		"profile_sha256":           evidence.SHA256Bytes(raw),
		"platform":                 prof["platform"],
		"architecture":             prof["architecture"],
		"mode":                     prof["mode"],
		"engine_release":           prof["engine_release"],
		"archives":                 prof["archives"],
		"engine_binary":            prof["engine_binary"],
		"runtime_library_manifest": prof["runtime_library_manifest"],
		"engine_sha256":            libs["llama-server.exe"],
		"libraries":                prof["libraries"],
		"version": map[string]any{
			"argv":       []string{"--version"},
			"returncode": 0,
			"stdout":     "version: 10743 (adfffbe41)\n",
			"stderr":     "",
		},
		"model_requests_sent": 0,
		"ready_to_run":        false,
	}
	return writeJSONFixture(t, filepath.Join(dir, "runtime-receipt.json"), receipt)
}
