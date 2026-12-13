package platforms

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"inferyard/internal/evidence"
)

func efWriteMinimalGGUF(t *testing.T, p string, splitCount, splitNo *uint32) {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString("GGUF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(3))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(1))
	kvCount := uint64(1)
	if splitCount != nil {
		kvCount++
	}
	if splitNo != nil {
		kvCount++
	}
	_ = binary.Write(&buf, binary.LittleEndian, kvCount)
	writeKVStr := func(k, v string) {
		_ = binary.Write(&buf, binary.LittleEndian, uint64(len(k)))
		buf.WriteString(k)
		_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
		_ = binary.Write(&buf, binary.LittleEndian, uint64(len(v)))
		buf.WriteString(v)
	}
	writeKVU32 := func(k string, v uint32) {
		_ = binary.Write(&buf, binary.LittleEndian, uint64(len(k)))
		buf.WriteString(k)
		_ = binary.Write(&buf, binary.LittleEndian, uint32(4))
		_ = binary.Write(&buf, binary.LittleEndian, v)
	}
	writeKVStr("general.architecture", "llama")
	if splitCount != nil {
		writeKVU32("split.count", *splitCount)
	}
	if splitNo != nil {
		writeKVU32("split.no", *splitNo)
	}
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write gguf %s: %v", p, err)
	}
}

func TestEngineFitHostIdentity(t *testing.T) {
	id, err := EngineFitHostIdentity()
	if err != nil {
		t.Fatalf("EngineFitHostIdentity: %v", err)
	}
	if id["platform"] != PlatformName() || id["architecture"] != ArchitectureName() {
		t.Fatalf("unexpected platform/arch: %v", id)
	}
	sha, _ := id["sha256"].(string)
	if len(sha) != 64 {
		t.Fatalf("invalid host sha256: %q", sha)
	}
	id2, err := EngineFitHostIdentity()
	if err != nil {
		t.Fatalf("EngineFitHostIdentity repeat: %v", err)
	}
	if id2["sha256"] != id["sha256"] {
		t.Fatalf("non-deterministic host_identity sha256: %v vs %v", id, id2)
	}
}

func TestEngineFitModelManifestAndAssets(t *testing.T) {
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "model-dir")
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"model_type":"qwen2"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("ignored by v3"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "model.safetensors.index.json"),
		[]byte(`{"weight_map":{"w":"shard-custom.dat"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "shard-custom.dat"), []byte("weights"), 0o600); err != nil {
		t.Fatal(err)
	}

	modern, err := EngineFitModelAssetManifest(dir, "", false)
	if err != nil {
		t.Fatalf("EngineFitModelAssetManifest dir: %v", err)
	}
	if modern["kind"] != "directory" || modern["definition"] != EngineFitModelAssetsDefinition {
		t.Fatalf("unexpected modern manifest: %v", modern)
	}
	files := asMapSlice(modern["files"])
	gotNames := make([]string, len(files))
	for i, f := range files {
		gotNames[i] = asString(f["path"])
	}
	wantNames := []string{"config.json", "model.safetensors.index.json", "shard-custom.dat"}
	if strings.Join(gotNames, ",") != strings.Join(wantNames, ",") {
		t.Fatalf("v3 files = %v, want %v", gotNames, wantNames)
	}

	gguf := filepath.Join(tmp, "tiny.gguf")
	efWriteMinimalGGUF(t, gguf, nil, nil)
	gm, err := EngineFitModelAssetManifest(gguf, "", false)
	if err != nil {
		t.Fatalf("EngineFitModelAssetManifest gguf: %v", err)
	}
	if gm["kind"] != "gguf" || len(asMapSlice(gm["files"])) != 1 {
		t.Fatalf("unexpected gguf manifest: %v", gm)
	}
}

func TestEngineFitStableFileDigestSampled(t *testing.T) {
	tmp := t.TempDir()
	small := filepath.Join(tmp, "small.bin")
	smallBytes := []byte("hello engine-fit digest")
	if err := os.WriteFile(small, smallBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	got, sz, err := EngineFitStableFileDigest(small)
	if err != nil || sz != int64(len(smallBytes)) {
		t.Fatalf("small digest err=%v sz=%d", err, sz)
	}
	wantSmall := sha256.Sum256(smallBytes)
	if got != hex.EncodeToString(wantSmall[:]) {
		t.Fatalf("small digest = %s, want %x", got, wantSmall)
	}

	large := filepath.Join(tmp, "large.bin")
	largeData := make([]byte, 5*1024*1024)
	largeData[0] = 0x11
	largeData[len(largeData)/2] = 0x22
	largeData[len(largeData)-1] = 0x33
	if err := os.WriteFile(large, largeData, 0o600); err != nil {
		t.Fatal(err)
	}
	gotLarge, szLarge, err := EngineFitStableFileDigest(large)
	if err != nil || szLarge != int64(len(largeData)) {
		t.Fatalf("large digest err=%v sz=%d", err, szLarge)
	}
	h := sha256.New()
	h.Write([]byte("inferyard-sampled-sha256.v1\x00"))
	var sb [8]byte
	binary.LittleEndian.PutUint64(sb[:], uint64(len(largeData)))
	h.Write(sb[:])
	h.Write(largeData[0 : 1024*1024])
	mid := len(largeData)/2 - 512*1024
	h.Write(largeData[mid : mid+1024*1024])
	h.Write(largeData[len(largeData)-1024*1024:])
	if want := hex.EncodeToString(h.Sum(nil)); gotLarge != want {
		t.Fatalf("sampled digest = %s, want %s", gotLarge, want)
	}
}

func TestEngineFitEntrypointsAndCSV(t *testing.T) {
	tmp := t.TempDir()
	script := filepath.Join(tmp, "mlx_server.py")
	if err := os.WriteFile(script, []byte("# dummy\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, src, ext, err := EngineFitStartupBinding("llama-cpp", []string{"llama-server", "-m", "m.gguf", "--metrics"}, "/bin/llama-server", tmp)
	if err != nil || src != "verified_startup_file_identity" || len(ext) != 0 || !strings.HasSuffix(p, "m.gguf") {
		t.Fatalf("llama-cpp startup binding: p=%q src=%q ext=%v err=%v", p, src, ext, err)
	}
	_, src, ext, err = EngineFitStartupBinding("mlx-lm", []string{"python3", "-u", script, "--model", tmp}, "/usr/bin/python3", tmp)
	if err != nil || src != "verified_startup_directory_identity" || len(asString(ext["entrypoint_sha256"])) != 64 {
		t.Fatalf("mlx-lm startup binding: src=%q ext=%v err=%v", src, ext, err)
	}
	vlmPath, vlmSrc, vlmExt, err := EngineFitStartupBinding("mlx-lm", []string{"python3", "-u", "-m", "mlx_vlm.server", "--model", tmp}, "/usr/bin/python3", tmp)
	if err != nil || vlmSrc != "verified_startup_directory_identity" || len(vlmExt) != 0 || vlmPath != tmp {
		t.Fatalf("mlx-lm mlx_vlm.server startup binding: p=%q src=%q ext=%v err=%v", vlmPath, vlmSrc, vlmExt, err)
	}
	_, _, _, err = EngineFitStartupBinding("mlx-lm", []string{"python3", "-m", "mlx_vlm.other", "--model", tmp}, "/usr/bin/python3", tmp)
	var vlmPE *evidence.PreflightError
	if !errors.As(err, &vlmPE) || vlmPE.Code != "engine_fit_startup_entrypoint_unverified" {
		t.Fatalf("expected engine_fit_startup_entrypoint_unverified for mlx_vlm.other, got %v", err)
	}
	_, _, _, err = EngineFitStartupBinding("vllm", []string{"vllm", "serve", tmp, "--port", "8000"}, "/bin/vllm", tmp)
	if err != nil {
		t.Fatalf("vllm serve binding: %v", err)
	}
	_, _, _, err = EngineFitStartupBinding("llama-cpp", []string{"llama-server", "-m", "m.gguf", "--api-key", "secret"}, "/bin/llama-server", tmp)
	var pe *evidence.PreflightError
	if !errors.As(err, &pe) || pe.Code != "engine_credentials_forbidden" {
		t.Fatalf("expected engine_credentials_forbidden, got %v", err)
	}

	readings, err := efParseWindowsNvidiaTempCSV("0, 54\n1, N/A\n")
	if err != nil || len(readings) != 2 || readings[0].value != 54.0 || readings[1].reason != "nvidia_temperature_not_reported" {
		t.Fatalf("csv parse = %v err=%v", readings, err)
	}
	if _, err := efParseWindowsNvidiaTempCSV("0, 999\n"); err == nil {
		t.Fatal("expected out-of-range temperature failure")
	}
}

func TestEngineFitHelperListener(t *testing.T) {
	if os.Getenv("INFERYARD_EF_HELPER") != "1" {
		return
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		os.Exit(2)
	}
	defer ln.Close()
	_ = os.WriteFile(os.Getenv("INFERYARD_EF_ADDR_FILE"), []byte(ln.Addr().String()), 0o600)
	time.Sleep(15 * time.Second)
}

func TestEngineFitBindAndResourceSnapshotLive(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("helper uses unix sleep lifecycle")
	}
	tmp := t.TempDir()
	gguf := filepath.Join(tmp, "m.gguf")
	efWriteMinimalGGUF(t, gguf, nil, nil)
	addrFile := filepath.Join(tmp, "addr.txt")

	cmd := exec.Command(os.Args[0], "-test.run=^TestEngineFitHelperListener$", "--", "-m", gguf)
	cmd.Env = append(os.Environ(), "INFERYARD_EF_HELPER=1", "INFERYARD_EF_ADDR_FILE="+addrFile)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	}()

	var addr string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(addrFile); err == nil && len(bytes.TrimSpace(raw)) > 0 {
			addr = string(bytes.TrimSpace(raw))
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if addr == "" {
		t.Fatal("helper did not publish listener address")
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(portStr)
	origin := "http://" + host + ":" + strconv.Itoa(port)

	binding, err := EngineFitBindService("llama-cpp", gguf, cmd.Process.Pid, origin)
	if err != nil {
		t.Fatalf("EngineFitBindService: %v", err)
	}
	if err := EngineFitCheckService(binding); err != nil {
		t.Fatalf("EngineFitCheckService: %v", err)
	}
	snap := EngineFitResourceSnapshot(binding)
	if snap["process_count"] == nil || snap["process_tree_rss_bytes"] == nil {
		t.Fatalf("unexpected resource snapshot: %v", snap)
	}
}
