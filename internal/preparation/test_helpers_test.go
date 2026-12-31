package preparation

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/provisioning"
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

func writeCanonicalJSONFixture(t *testing.T, p string, doc any) (string, string) {
	t.Helper()
	raw, err := canonicaljson.MarshalCompact(doc)
	if err != nil {
		t.Fatalf("marshal canonical %s: %v", p, err)
	}
	return writeBytes(t, p, raw, 0o644), evidence.SHA256Bytes(raw)
}

func assertPrepReason(t *testing.T, err error, want string) {
	t.Helper()
	var pe *provisioning.PreparationError
	if !errors.As(err, &pe) || pe.Reason != want {
		t.Fatalf("got %T (%v), want PreparationError(%q)", err, err, want)
	}
}

func assertPreflightErr(t *testing.T, err error, wantCode string) {
	t.Helper()
	var pf *evidence.PreflightError
	if !errors.As(err, &pf) || pf.Code != wantCode {
		t.Fatalf("got %T (%v), want PreflightError(%q)", err, err, wantCode)
	}
}

type ggufKV struct {
	key string
	val any
}

func appendGGUFStr(buf *bytes.Buffer, s string) {
	_ = binary.Write(buf, binary.LittleEndian, uint64(len(s)))
	buf.WriteString(s)
}

func writeTestGGUFWithTensors(t *testing.T, p string, kvs []ggufKV, tensorNames []string) string {
	t.Helper()
	return writeGGUFRaw(t, p, uint64(len(tensorNames)), kvs, tensorNames)
}

func writeTestGGUF(t *testing.T, p string, tensorCount uint64, kvs ...ggufKV) string {
	t.Helper()
	return writeGGUFRaw(t, p, tensorCount, kvs, nil)
}

func writeGGUFRaw(t *testing.T, p string, tensorCount uint64, kvs []ggufKV, tensorNames []string) string {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString("GGUF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(3))
	_ = binary.Write(&buf, binary.LittleEndian, tensorCount)
	_ = binary.Write(&buf, binary.LittleEndian, uint64(len(kvs)))
	for _, kv := range kvs {
		appendGGUFStr(&buf, kv.key)
		switch v := kv.val.(type) {
		case string:
			_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
			appendGGUFStr(&buf, v)
		case uint16:
			_ = binary.Write(&buf, binary.LittleEndian, uint32(2))
			_ = binary.Write(&buf, binary.LittleEndian, v)
		case uint32:
			_ = binary.Write(&buf, binary.LittleEndian, uint32(4))
			_ = binary.Write(&buf, binary.LittleEndian, v)
		case int32:
			_ = binary.Write(&buf, binary.LittleEndian, uint32(5))
			_ = binary.Write(&buf, binary.LittleEndian, v)
		default:
			t.Fatalf("unsupported gguf kv type %T", v)
		}
	}
	for i, name := range tensorNames {
		appendGGUFStr(&buf, name)
		_ = binary.Write(&buf, binary.LittleEndian, uint32(1))
		_ = binary.Write(&buf, binary.LittleEndian, uint64(4096))
		_ = binary.Write(&buf, binary.LittleEndian, uint32(12))
		_ = binary.Write(&buf, binary.LittleEndian, uint64(i*4096))
	}
	return writeBytes(t, p, buf.Bytes(), 0o644)
}

func candTestGGUFWithTemplate(t *testing.T, p, name string, ctxLen uint32) string {
	t.Helper()
	return writeTestGGUF(t, p, 12,
		ggufKV{"general.name", name}, ggufKV{"general.architecture", "qwen3"},
		ggufKV{"general.file_type", uint32(15)}, ggufKV{"qwen3.context_length", ctxLen},
		ggufKV{"qwen3.block_count", uint32(8)},
		ggufKV{"tokenizer.chat_template", "{% for m in messages %}{{ m.content }}{% endfor %}"},
	)
}

func writeTestNinfer(t *testing.T, p, modelName string, ctxLen int, hasMTP bool) string {
	t.Helper()
	comps := map[string]any{"text": map[string]any{"config": map[string]any{"model_type": "qwen3", "max_position_embeddings": ctxLen}}}
	if hasMTP {
		comps["mtp"] = map[string]any{"present": true}
	}
	rawMeta, _ := json.Marshal(map[string]any{
		"metadata": map[string]any{"name": modelName}, "components": comps,
		"chat_template": "{% for m in messages %}{{ m.content }}{% endfor %}",
	})
	var buf bytes.Buffer
	buf.WriteString("NINFER\x00")
	buf.WriteByte(2)
	_ = binary.Write(&buf, binary.LittleEndian, uint64(len(rawMeta)))
	buf.Write(rawMeta)
	return writeBytes(t, p, buf.Bytes(), 0o644)
}

func writeTestDirModel(t *testing.T, dir string, cfg map[string]any, extraFiles map[string][]byte) string {
	t.Helper()
	writeJSONFixture(t, filepath.Join(dir, "config.json"), cfg)
	writeJSONFixture(t, filepath.Join(dir, "tokenizer_config.json"), map[string]any{"chat_template": "{% for m in messages %}{{ m.content }}{% endfor %}"})
	if len(extraFiles) == 0 {
		writeBytes(t, filepath.Join(dir, "model.safetensors"), []byte("st"), 0o644)
	}
	for rel, data := range extraFiles {
		writeBytes(t, filepath.Join(dir, rel), data, 0o644)
	}
	return dir
}

func writeTestInstallation(t *testing.T, p, family, exe, cwd string, roots []string, dataDir string, env map[string]string) string {
	t.Helper()
	if env == nil {
		env = map[string]string{}
	}
	if roots == nil {
		roots = []string{cwd}
	}
	doc := map[string]any{
		"schema_version": 3, "definition": "local-engine-installation.v1", "family": family,
		"executable": exe, "working_directory": cwd, "runtime_roots": roots, "environment": env,
	}
	if dataDir != "" {
		doc["data_dir"] = dataDir
	}
	return writeJSONFixture(t, p, doc)
}

func hostTestSystem() string {
	switch runtime.GOOS {
	case "darwin":
		return "Darwin"
	case "windows":
		return "Windows"
	default:
		return "Linux"
	}
}

func testExeName(system, base string) string {
	if system == "Windows" {
		return base + ".exe"
	}
	return base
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
	pyExe = writeBytes(t, testVenvPython(system, filepath.Join(root, ".venv")), []byte("#!/bin/sh\n"), 0o755)
	writeBytes(t, filepath.Join(root, ".venv", "pyvenv.cfg"), []byte("home = /usr/bin\n"), 0o644)
	termDir = filepath.Join(root, "terminal", "0.2.26")
	writeBytes(t, filepath.Join(termDir, "serve", "server.py"), []byte("# server\n"), 0o644)
	writeBytes(t, filepath.Join(termDir, "setup.py"), []byte("# setup\n"), 0o644)
	strataExe = writeBytes(t, filepath.Join(root, "terminal", "engine", testExeName(system, "strata")), []byte("bin"), 0o755)
	return pyExe, strataExe, termDir
}

func makeTestMLXVenv(t *testing.T, venvDir, system, mlxVLMVer string) string {
	t.Helper()
	pyExe := writeBytes(t, testVenvPython(system, venvDir), []byte("#!/bin/sh\n"), 0o755)
	writeBytes(t, filepath.Join(venvDir, "pyvenv.cfg"), []byte("home = /usr/bin\n"), 0o644)
	site := filepath.Join(venvDir, "lib", "python3.12", "site-packages")
	if system == "Windows" {
		site = filepath.Join(venvDir, "Lib", "site-packages")
	}
	writeBytes(t, filepath.Join(site, "mlx_lm", "__init__.py"), []byte(""), 0o644)
	writeBytes(t, filepath.Join(site, "mlx_lm", "models", "qwen3.py"), []byte(""), 0o644)
	if mlxVLMVer != "" {
		writeBytes(t, filepath.Join(site, "mlx_vlm", "__init__.py"), []byte(""), 0o644)
		writeBytes(t, filepath.Join(site, "mlx_vlm-"+mlxVLMVer+".dist-info", "METADATA"),
			[]byte("Metadata-Version: 2.1\nName: mlx-vlm\nVersion: "+mlxVLMVer+"\n"), 0o644)
	}
	return pyExe
}

func makeTestRuntimeReceipt(t *testing.T, dir, profileName string) string {
	t.Helper()
	profObj, digest, err := loadEmbeddedReceiptProfile(profileName)
	if err != nil {
		t.Fatalf("loadEmbeddedReceiptProfile %s: %v", profileName, err)
	}
	for rel, sz := range profObj.outputSizes {
		fp := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(fp), 0o755); err != nil {
			t.Fatal(err)
		}
		f, err := os.Create(fp)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(sz); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		_ = f.Close()
	}
	prof := profObj.raw
	writeJSONFixture(t, filepath.Join(dir, filepath.FromSlash(profObj.manifestRel)), prof["libraries"])
	libs := prof["libraries"].(map[string]any)
	return writeJSONFixture(t, filepath.Join(dir, "runtime-receipt.json"), map[string]any{
		"kind": "community_runtime_receipt.v1", "schema_version": 3, "profile": prof["profile"], "profile_sha256": digest,
		"platform": prof["platform"], "architecture": prof["architecture"], "mode": prof["mode"],
		"engine_release": prof["engine_release"], "archives": prof["archives"], "engine_binary": prof["engine_binary"],
		"runtime_library_manifest": prof["runtime_library_manifest"], "engine_sha256": libs["llama-server.exe"], "libraries": prof["libraries"],
		"version":             map[string]any{"argv": []string{"--version"}, "returncode": 0, "stdout": "version: 10743 (adfffbe41)\n", "stderr": ""},
		"model_requests_sent": 0, "ready_to_run": false,
	})
}

func candTestLlamaBin(t *testing.T, dir string) string {
	t.Helper()
	exe := writeBytes(t, filepath.Join(dir, "llama-server"), []byte("#!/bin/sh\necho 'version: 10743 (adfffbe41)'\n"), 0o755)
	writeBytes(t, filepath.Join(dir, "libggml-base.dylib"), []byte("dylib-base"), 0o644)
	writeBytes(t, filepath.Join(dir, "libggml-metal.dylib"), []byte("dylib-metal"), 0o644)
	return exe
}

func candStubEnv(_ context.Context) (map[string]any, error) {
	return map[string]any{"ac_online": true, "profile": "macos-low-power:0", "governor": nil, "epp": nil}, nil
}

func mockDarwinHW(availBytes int64) func(context.Context, string) (map[string]any, error) {
	return func(_ context.Context, diskPath string) (map[string]any, error) {
		return map[string]any{
			"platform": "Darwin", "apple_silicon": true, "logical_cpus": int64(8),
			"memory_total_bytes": int64(64) << 30, "memory_available_bytes": availBytes,
			"disk_free_bytes": int64(200) << 30, "disk_path": diskPath,
			"gpu": map[string]any{"devices": []any{map[string]any{"name": "Apple M3", "metal_supported": true}}},
		}, nil
	}
}

func mockLlamaVer(_ context.Context, _ string, _ time.Duration) (string, string, error) {
	return "version: 10743 (adfffbe41)\n", "", nil
}

type bindTestFixture struct {
	candidatePath, modelPath, workDir string
}

func bindTestFreePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func bindTestWriteBundle(t *testing.T, dir string) string {
	t.Helper()
	p, _ := writeCanonicalJSONFixture(t, filepath.Join(dir, "bundle.json"), map[string]any{
		"schema_version": 3, "bundle_id": "bind-fixture", "version": "fixture-v1", "language": "zh-CN",
		"license_note": "Synthetic.", "review_records": []any{}, "task_protocol": "quality",
		"metadata": map[string]any{"predicts_workload": map[string]any{"en": "Unit test fixture workload", "zh-Hans": "单元测试夹具工作负载"}},
		"answer_policy": map[string]any{
			"instruction_newlines": "crlf_to_lf", "strip_line_edges": true, "ignore_empty_lines": true,
			"unicode_normalization": "none", "reasoning": "separate_channel_excluded_content_unchanged",
		},
		"cases": []any{map[string]any{
			"case_id": "case-01", "category": "instruction", "prompt": "Respond with OK.", "reference_answer": "OK",
			"rules": map[string]any{"literal_contains": []any{"OK"}, "literal_forbidden": []any{}, "nonempty_line_count": 1},
		}},
	})
	return p
}

func bindTestBuildFixture(t *testing.T, root, exePath string, port int, startupArgs []string, local bool) bindTestFixture {
	t.Helper()
	_ = os.MkdirAll(root, 0o755)
	resRoot, _ := evidence.ResolvePathStrict(root)
	workDir := resRoot
	if local {
		workDir = filepath.Join(resRoot, "work")
		_ = os.MkdirAll(workDir, 0o755)
	}
	modelPath := writeBytes(t, filepath.Join(resRoot, "model.gguf"), []byte("GGUF-fake"), 0o644)
	tplBytes := []byte("{{ messages[0].content }}")
	tplPath := writeBytes(t, filepath.Join(resRoot, "chat.jinja"), tplBytes, 0o644)
	bundlePath := bindTestWriteBundle(t, resRoot)
	resolvedArgs := make([]string, len(startupArgs))
	for i, arg := range startupArgs {
		resolvedArgs[i] = strings.ReplaceAll(strings.ReplaceAll(arg, "$MODEL", modelPath), "$PORT", strconv.Itoa(port))
	}
	cfg := map[string]any{
		"schema_version": int64(3),
		"device":         map[string]any{"id": map[bool]string{true: "DEV-BIND-1", false: "LAB-BIND-001"}[local], "client_position": "same_host_native"},
		"model": map[string]any{
			"display_name": "Bind GGUF", "repo": "fixture/gguf", "revision": "v1",
			"local_path": modelPath, "packing": "Q4_K_M", "template_path": tplPath, "template_sha256": evidence.SHA256Bytes(tplBytes),
		},
		"endpoint": map[string]any{"url": "http://127.0.0.1:" + strconv.Itoa(port), "server_pid": int64(1), "process_start_ticks": int64(1)},
		"bundle":   map[string]any{"path": bundlePath, "version": "fixture-v1"},
		"output":   map[string]any{"root": "results"},
	}
	if local {
		exeResolved, _ := evidence.ResolvePathStrict(exePath)
		exeID, err := config.HashFile(context.Background(), exeResolved, "")
		if err != nil {
			t.Fatal(err)
		}
		rtPath, rtSHA := writeCanonicalJSONFixture(t, filepath.Join(resRoot, "runtime.json"), map[string]any{
			"schema_version": int64(3), "definition": config.LocalRuntimeDefinition,
			"installation": map[string]any{
				"schema_version": int64(3), "definition": config.LocalInstallationDefinition, "family": "llama-cpp",
				"executable": exePath, "working_directory": workDir, "runtime_roots": []any{workDir}, "environment": map[string]any{},
			},
			"python": nil, "unresolved_libraries": []any{},
			"roots": []any{map[string]any{"path": exeResolved, "entries": []any{map[string]any{"path": filepath.Base(exeResolved), "sha256": exeID.SHA256, "size": exeID.Size, "symlink": nil}}}},
		})
		cfg["definition"] = "local-engine-config.v1"
		cfg["model"].(map[string]any)["kind"] = "gguf"
		cfg["engine"] = map[string]any{
			"adapter": LocalAdapter, "family": "llama-cpp", "backend": "cpu", "installation_path": rtPath,
			"installation_sha256": rtSHA, "startup_args": stringsToAny(resolvedArgs), "working_directory": workDir,
			"served_model": "fixture-llama", "environment": map[string]any{}, "tuning": map[string]any{"gpu_layers": "99", "prompt_cache": "disabled"},
		}
		cfg["generation"] = map[string]any{"temperature": int64(0), "max_tokens": int64(256), "reasoning_mode": "off"}
		cfg["conditions"] = map[string]any{"context_size": int64(4096), "cache_policy": "unknown", "ac_online": true, "profile": "balanced", "governor": "unknown", "epp": "unknown", "model_loaded": true, "background_load": "idle"}
		cfg["safety"] = map[string]any{"interval_seconds": float64(1), "check_environment": false}
	} else {
		exe := writeBytes(t, filepath.Join(resRoot, "llama-server"), []byte("#!/bin/sh\n"), 0o755)
		libPath := writeBytes(t, filepath.Join(resRoot, "libs.json"), []byte("{}\n"), 0o644)
		cfg["endpoint"].(map[string]any)["api_key_env"] = "LAB_BIND_TOKEN"
		cfg["engine"] = map[string]any{
			"adapter": PrismLlamaServerAdapter, "release": "fixture", "binary_path": exe,
			"binary_sha256": evidence.SHA256Bytes([]byte("#!/bin/sh\n")), "runtime_library_manifest": libPath,
			"startup_args": stringsToAny(resolvedArgs), "backend": "cpu",
		}
		cfg["generation"] = map[string]any{
			"temperature": 0.7, "top_p": 0.8, "top_k": int64(20), "min_p": 0.0, "presence_penalty": 1.5,
			"repeat_penalty": 1.0, "seed": int64(42), "seed_support": "unknown", "max_tokens": int64(256), "reasoning_mode": "off", "stop": []any{},
		}
		cfg["conditions"] = map[string]any{
			"context_size": int64(4096), "threads": int64(4), "threads_batch": int64(4), "slots": int64(1),
			"cache_policy": "unknown", "ac_online": true, "profile": "balanced", "governor": "unknown", "epp": "unknown", "model_loaded": false, "background_load": "idle",
		}
	}
	candPath := filepath.Join(resRoot, "candidate.toml")
	if err := config.WriteVerifiedTOML(candPath, cfg); err != nil {
		t.Fatalf("WriteVerifiedTOML bind fixture: %v", err)
	}
	return bindTestFixture{candidatePath: candPath, modelPath: modelPath, workDir: workDir}
}

func bindTestStartHelper(t *testing.T, mode, dir string, args ...string) (*exec.Cmd, io.WriteCloser, string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], args...)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), "GO_BIND_HELPER_MODE="+mode)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = in.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	})
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	return cmd, in, strings.TrimSpace(line)
}
