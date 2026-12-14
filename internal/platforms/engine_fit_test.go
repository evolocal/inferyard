package platforms

import (
	"bytes"
	"encoding/binary"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"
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
