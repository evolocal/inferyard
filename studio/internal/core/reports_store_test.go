package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestReportsIndexCompareAndRemoteReportFallback(t *testing.T) {
	ws := initTestWorkspace(t)
	repA := writeStudioReportFixture(t, filepath.Join(ws, "reports", "rep-a"), "run-a", "Qwen3-8B", "zh-core", 12, 20, 30.0, 4e9, nil)
	repB := writeStudioReportFixture(t, filepath.Join(ws, "reports", "rep-b"), "run-b", "Qwen3-8B", "zh-core", 18, 20, 60.0, 4e9, nil)

	// Seed a remote report on disk to exercise legacy read-only disk fallback.
	remDir := writeStudioReportFixture(t, filepath.Join(ws, "remote_reports", "node-1", "rep-r1"), "run-remote-1", "Qwen3-8B", "zh-core", 16, 20, 40.0, 4e9, nil)
	metaRaw, _ := json.Marshal(RemoteReportImportMeta{
		NodeID: "node-1", NodeName: "GPU Box", Platform: "linux/amd64", RemoteReportID: "rep-r1", ImportedAt: time.Now().UTC(),
	})
	mustWriteFile(t, filepath.Join(remDir, "import_meta.json"), metaRaw, 0o600)

	s := newTestService(t, ws)
	root, summaries, apiErr := s.Reports()
	if apiErr != nil || root == nil || len(summaries) != 2 {
		t.Fatalf("Reports: root=%v len=%d err=%+v", root, len(summaries), apiErr)
	}
	if remSums, apiErr := s.remoteReportSummaries(""); apiErr != nil || len(remSums) != 1 || remSums[0].NodeID != "node-1" {
		t.Fatalf("remoteReportSummaries: %+v err=%+v", remSums, apiErr)
	}

	idx, apiErr := s.ReportIndex(repA)
	if apiErr != nil || len(idx.Runs) != 1 || idx.Runs[0].Source.RunID != "run-a" {
		t.Fatalf("ReportIndex(repA): %+v err=%+v", idx, apiErr)
	}
	if cached, ok := s.CachedReportIndex(repA); !ok || cached == nil || len(cached.Runs) != 1 {
		t.Fatalf("CachedReportIndex miss: ok=%v cached=%+v", ok, cached)
	}

	cmpRes, apiErr := s.CompareReports(repA, repB)
	if apiErr != nil || cmpRes == nil || len(cmpRes.Runs) != 1 {
		t.Fatalf("CompareReports: %+v err=%+v", cmpRes, apiErr)
	}
	if cmpRes.Runs[0].SpeedupRatio == nil || *cmpRes.Runs[0].SpeedupRatio < 1.9 {
		t.Fatalf("expected ~2x speedup ratio, got %+v", cmpRes.Runs[0])
	}

	meta, apiErr := s.RemoteReportMetadata("node-1", "rep-r1")
	if apiErr != nil || meta.NodeName != "GPU Box" {
		t.Fatalf("RemoteReportMetadata: %+v err=%+v", meta, apiErr)
	}
	remIdx, apiErr := s.RemoteReportIndex("node-1", "rep-r1")
	if apiErr != nil || len(remIdx.Runs) != 1 || remIdx.Runs[0].Source.RunID != "run-remote-1" {
		t.Fatalf("RemoteReportIndex: %+v err=%+v", remIdx, apiErr)
	}
}

func TestWorkspaceCleanupBindingRedactionAndEventBus(t *testing.T) {
	ws := initTestWorkspace(t)
	s := newTestService(t, ws)

	// Workspace cleanup removes orphan staging artifacts without touching models or reports.
	staleFile := filepath.Join(ws, "downloads", "stale.part")
	keepModel := filepath.Join(ws, "models", "keep.gguf")
	mustWriteFile(t, staleFile, []byte("partial"), 0o600)
	mustWriteFile(t, keepModel, []byte("GGUF"), 0o600)
	res, apiErr := s.CleanWorkspaceArtifacts()
	if apiErr != nil {
		t.Fatalf("CleanWorkspaceArtifacts: %+v", apiErr)
	}
	if _, err := os.Stat(keepModel); err != nil {
		t.Fatalf("models must be preserved by cleanup: %v (res=%+v)", err, res)
	}

	// BindingAlive via BurntSushi/toml parses current process PID & rejects mismatched ticks.
	ticks, err := s.processTicks(int64(os.Getpid()))
	if err == nil && ticks > 0 {
		bindDir := filepath.Join(ws, "candidates", "b1")
		bindPath := filepath.Join(bindDir, "bound.toml")
		mustWriteFile(t, bindPath, []byte("[endpoint]\nserver_pid = "+strconv.Itoa(os.Getpid())+"\nprocess_start_ticks = "+strconv.FormatInt(ticks, 10)+"\n"), 0o600)
		alive, apiErr := s.BindingAlive(bindPath)
		if apiErr != nil || !alive {
			t.Fatalf("expected BindingAlive=true for current pid, got alive=%v err=%+v", alive, apiErr)
		}
		mustWriteFile(t, bindPath, []byte("[endpoint]\nserver_pid = "+strconv.Itoa(os.Getpid())+"\nprocess_start_ticks = "+strconv.FormatInt(ticks+999, 10)+"\n"), 0o600)
		alive, apiErr = s.BindingAlive(bindPath)
		if apiErr != nil || alive {
			t.Fatalf("expected BindingAlive=false on start_ticks mismatch, got alive=%v err=%+v", alive, apiErr)
		}
	}

	// Error redaction strips Bearer tokens, URL credentials, PEM blocks, and ANSI escapes, and truncates valid UTF-8.
	dirty := "\x1b[31mAuthorization: Bearer sk-secret-token https://user:pass@host.example/x -----BEGIN PRIVATE KEY-----\nabc\n-----END PRIVATE KEY-----\x1b[0m"
	clean := sanitizeErrorDetail(dirty)
	for _, secret := range []string{"sk-secret-token", "user:pass", "BEGIN PRIVATE KEY", "\x1b["} {
		if strings.Contains(clean, secret) {
			t.Fatalf("sanitizeErrorDetail leaked %q in %q", secret, clean)
		}
	}
	utf8Clip := truncateUTF8Bytes("你好世界abc", 7)
	if len(utf8Clip) > 7 || !utf8.ValidString(utf8Clip) {
		t.Fatalf("invalid utf8 truncation: %q", utf8Clip)
	}

	// EventBus delivers events in order and signals wake channel.
	bus := NewEventBus()
	wake, unsub, seq := bus.Subscribe()
	defer unsub()
	for i := range 3 {
		bus.Publish("test.evt", map[string]any{"n": i})
	}
	select {
	case <-wake:
	default:
		t.Fatal("expected wake channel signalled")
	}
	if evs, overflow, _ := bus.After(seq); overflow || len(evs) != 3 {
		t.Fatalf("expected 3 events after seq=%d, got len=%d overflow=%v", seq, len(evs), overflow)
	}
}
