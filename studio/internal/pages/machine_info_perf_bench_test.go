package pages

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"inferyard/internal/platforms"
	"inferyard/studio/internal/core"
)

func writeBenchLargeGGUF(tb testing.TB, path string, vocab int) {
	tb.Helper()
	f, err := os.Create(path)
	if err != nil {
		tb.Fatal(err)
	}
	defer f.Close()
	writeStr := func(s string) {
		_ = binary.Write(f, binary.LittleEndian, uint64(len(s)))
		_, _ = f.WriteString(s)
	}
	_, _ = f.WriteString("GGUF")
	_ = binary.Write(f, binary.LittleEndian, uint32(3))
	_ = binary.Write(f, binary.LittleEndian, uint64(10))
	_ = binary.Write(f, binary.LittleEndian, uint64(6))
	writeStr("general.name")
	_ = binary.Write(f, binary.LittleEndian, uint32(8))
	writeStr("Qwen3-32B-Q4_K_M")
	writeStr("general.architecture")
	_ = binary.Write(f, binary.LittleEndian, uint32(8))
	writeStr("qwen3")
	writeStr("qwen3.context_length")
	_ = binary.Write(f, binary.LittleEndian, uint32(4))
	_ = binary.Write(f, binary.LittleEndian, uint32(32768))
	writeStr("general.file_type")
	_ = binary.Write(f, binary.LittleEndian, uint32(4))
	_ = binary.Write(f, binary.LittleEndian, uint32(15))
	writeStr("tokenizer.ggml.tokens")
	_ = binary.Write(f, binary.LittleEndian, uint32(9))
	_ = binary.Write(f, binary.LittleEndian, uint32(8))
	_ = binary.Write(f, binary.LittleEndian, uint64(vocab))
	for i := range vocab {
		writeStr(fmt.Sprintf("tok_%06d", i))
	}
	writeStr("tokenizer.chat_template")
	_ = binary.Write(f, binary.LittleEndian, uint32(8))
	writeStr("{% for m in messages %}{{ m.content }}{% endfor %}")
}

func assertValidDeviceSnapshot(tb testing.TB, raw []byte) {
	tb.Helper()
	snap, err := parseDeviceSnapshot(raw)
	if err != nil || snap == nil {
		tb.Fatalf("invalid device snapshot: err=%v len=%d", err, len(raw))
	}
	hw := snap.object("hardware")
	if hw["platform"] == nil || hw["memory_total_bytes"] == nil {
		tb.Fatalf("incomplete hardware object: %+v", hw)
	}
	if pi := snap.object("process_interference"); pi["status"] == nil {
		tb.Fatalf("missing process_interference status: %+v", pi)
	}
	if _, ok := core.ParseStarterRecommendation(raw); !ok {
		tb.Fatalf("missing valid starter_recommendation in snapshot")
	}
}

func assertAvailableModelsCount(tb testing.TB, raw []byte, want int) {
	tb.Helper()
	snap, err := parseDeviceSnapshot(raw)
	if err != nil || snap == nil {
		tb.Fatalf("invalid device snapshot: err=%v", err)
	}
	models := snap.list("models")
	avail := 0
	for _, entry := range models {
		if m, ok := entry.(map[string]any); ok && m["status"] == "available" {
			avail++
		}
	}
	if len(models) != want || avail != want {
		tb.Fatalf("models=%d available=%d, want %d/%d", len(models), avail, want, want)
	}
}

func waitStudioDeviceInUI(tb testing.TB, ctx context.Context, s *viewState, wake <-chan struct{}, cursor uint64) uint64 {
	tb.Helper()
	deadline := time.After(5 * time.Second)
	for len(s.device.Snapshot) == 0 || s.device.Refreshing {
		select {
		case <-wake:
			var ok bool
			cursor, ok = s.handleEventBusWake(ctx, cursor)
			if !ok {
				tb.Fatal("event bus closed before device snapshot arrived")
			}
		case <-deadline:
			tb.Fatalf("timed out waiting for UI device snapshot (len=%d refreshing=%v)", len(s.device.Snapshot), s.device.Refreshing)
		}
	}
	return cursor
}

func BenchmarkMachineInfoInspectDeviceNoModels(b *testing.B) {
	diskDir := b.TempDir()
	ctx := context.Background()
	b.ResetTimer()
	for b.Loop() {
		execRes, err := platforms.InspectDevice(ctx, platforms.InspectDeviceOptions{
			NoModelsRoots: true,
			DiskPath:      diskDir,
		})
		if err != nil || execRes == nil || execRes.Details == nil {
			b.Fatalf("InspectDevice failed: err=%v res=%+v", err, execRes)
		}
	}
}

func BenchmarkMachineInfoInspectDeviceMultiGGUF(b *testing.B) {
	dir := b.TempDir()
	modelsDir := filepath.Join(dir, "models")
	if err := os.MkdirAll(modelsDir, 0o755); err != nil {
		b.Fatal(err)
	}
	for i := range 8 {
		writeBenchLargeGGUF(b, filepath.Join(modelsDir, fmt.Sprintf("model-%02d.gguf", i)), 150_000)
	}
	ctx := context.Background()
	b.ResetTimer()
	for b.Loop() {
		execRes, err := platforms.InspectDevice(ctx, platforms.InspectDeviceOptions{
			ModelsRoots: []string{modelsDir},
			DiskPath:    dir,
		})
		if err != nil || execRes == nil || execRes.Details == nil {
			b.Fatalf("InspectDevice(multi-gguf) failed: err=%v", err)
		}
	}
}

func BenchmarkMachineInfoStudioColdStart(b *testing.B) {
	ws := buildPerfWorkspace(b)
	// Warm CA certificate once so timed loops reflect typical Studio launches with existing config dir.
	if initSvc, initCleanup := ws.newService(b); initSvc != nil {
		waitWarmServiceSettled(initSvc)
		initCleanup()
	}
	b.ResetTimer()
	for b.Loop() {
		svc, cleanup := ws.newService(b)
		ctx, cancel := context.WithCancel(context.Background())
		s := ws.newViewState(ctx, svc, "overview")
		wake, off, cursor := svc.Bus.Subscribe()
		s.bootstrap()
		s.refreshMask(refreshAll)
		_ = waitStudioDeviceInUI(b, ctx, s, wake, cursor)
		assertValidDeviceSnapshot(b, s.device.Snapshot)
		b.StopTimer()
		off()
		cancel()
		cleanup()
		b.StartTimer()
	}
}

// BenchmarkMachineInfoStudioColdStartMultiGGUF measures repeated Service rebuilds
// against a populated 8-GGUF models directory (same process; process-level GGUF
// metadata cache is warm after initial setup, while every iteration re-verifies
// live file readability and full device/UI refresh).
func BenchmarkMachineInfoStudioColdStartMultiGGUF(b *testing.B) {
	ws := buildPerfWorkspace(b)
	modelsDir := filepath.Join(ws.root, "models")
	for i := range 8 {
		writeBenchLargeGGUF(b, filepath.Join(modelsDir, fmt.Sprintf("model-%02d.gguf", i)), 150_000)
	}
	if initSvc, initCleanup := ws.newService(b); initSvc != nil {
		waitWarmServiceSettled(initSvc)
		initCleanup()
	}
	b.ResetTimer()
	for b.Loop() {
		svc, cleanup := ws.newService(b)
		ctx, cancel := context.WithCancel(context.Background())
		s := ws.newViewState(ctx, svc, "overview")
		wake, off, cursor := svc.Bus.Subscribe()
		s.bootstrap()
		s.refreshMask(refreshAll)
		_ = waitStudioDeviceInUI(b, ctx, s, wake, cursor)
		assertValidDeviceSnapshot(b, s.device.Snapshot)
		assertAvailableModelsCount(b, s.device.Snapshot, 8)
		b.StopTimer()
		off()
		cancel()
		cleanup()
		b.StartTimer()
	}
}

func BenchmarkMachineInfoStudioManualRefresh(b *testing.B) {
	ws := buildPerfWorkspace(b)
	svc, cleanup := ws.newService(b)
	defer cleanup()
	waitWarmServiceSettled(svc)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := ws.newViewState(ctx, svc, "overview")
	wake, off, cursor := svc.Bus.Subscribe()
	defer off()
	s.bootstrap()
	s.refreshMask(refreshAll)
	cursor = waitStudioDeviceInUI(b, ctx, s, wake, cursor)

	b.ResetTimer()
	for b.Loop() {
		prevCaptured := ""
		if s.device.CapturedAt != nil {
			prevCaptured = *s.device.CapturedAt
		}
		if err := svc.RefreshDevice(); err != nil {
			b.Fatalf("RefreshDevice: %+v", err)
		}
		deadline := time.After(5 * time.Second)
		for {
			select {
			case <-wake:
				var ok bool
				cursor, ok = s.handleEventBusWake(ctx, cursor)
				if !ok {
					b.Fatal("event bus closed")
				}
				curCaptured := ""
				if s.device.CapturedAt != nil {
					curCaptured = *s.device.CapturedAt
				}
				if !s.device.Refreshing && curCaptured != "" && curCaptured != prevCaptured {
					goto done
				}
			case <-deadline:
				b.Fatal("timed out waiting for manual device refresh")
			}
		}
	done:
		assertValidDeviceSnapshot(b, s.device.Snapshot)
	}
}

func BenchmarkMachineInfoUIHardwareQueries(b *testing.B) {
	ws := buildPerfWorkspace(b)
	svc, cleanup := ws.newService(b)
	defer cleanup()
	waitWarmServiceSettled(svc)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := ws.newViewState(ctx, svc, "overview")
	s.bootstrap()
	s.refreshMask(refreshAll)
	tt := renderThemed(s.view, 1280, 900)
	tt.Frame()
	localNode := s.activeNode()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		lbl := s.nodeHardwareLabel(nil, localNode)
		if lbl == "" {
			b.Fatal("empty nodeHardwareLabel")
		}
		rec := s.activeStarterRecommendation()
		if !rec.FromSnapshot {
			b.Fatal("expected starter recommendation from snapshot")
		}
		snap := s.modelCatalogSnapshotFor("local", s.device.Snapshot)
		if len(snap.Families) == 0 {
			b.Fatal("empty model catalog snapshot")
		}
	}
}
