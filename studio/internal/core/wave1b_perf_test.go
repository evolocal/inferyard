package core

import (
	"context"
	"encoding/json"
	"fmt"
	"inferyard/internal/analysis"
	"inferyard/internal/tuning"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRunExclusivityTrackerPollNonBlocking(t *testing.T) {
	ws := t.TempDir()
	s := newTestService(t, Options{SettingsPath: filepath.Join(ws, "settings.json")})
	prevProbe := probePortFunc
	var calls atomic.Int32
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	probePortFunc = func(ctx context.Context, port int, excludePIDs []int) ExternalConnProbe {
		calls.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-release:
			return ExternalConnProbe{Status: ExclusivityExclusive}
		case <-ctx.Done():
			return ExternalConnProbe{Status: ExclusivityUnknown}
		}
	}
	t.Cleanup(func() { probePortFunc = prevProbe })

	pollCtx, pollCancel := context.WithCancel(context.Background())
	tr := &runExclusivityTracker{
		service:     s,
		port:        48857,
		excludePIDs: []int{os.Getpid()},
		pollCtx:     pollCtx,
		pollCancel:  pollCancel,
	}
	entry := &runEntry{Task: RunTask{TaskId: "t-nonblock", State: "running"}}
	t0 := time.Now()
	tr.poll(context.Background(), entry)
	if elapsed := time.Since(t0); elapsed > 50*time.Millisecond {
		t.Fatalf("tr.poll blocked caller for %v", elapsed)
	}
	<-started
	// A second poll while in flight must be a single-flight no-op.
	tr.poll(context.Background(), entry)
	if calls.Load() != 1 {
		t.Fatalf("expected single-flight probe (1 call), got %d", calls.Load())
	}
	close(release)
	deadline := time.Now().Add(2 * time.Second)
	for {
		tr.mu.Lock()
		st := tr.status
		tr.mu.Unlock()
		if st == ExclusivityExclusive {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for async probe result, status=%q", st)
		}
		time.Sleep(5 * time.Millisecond)
	}
	tr.finish(entry)
}

func TestEventBusCoalescesHighFreqEventsAndClearsTail(t *testing.T) {
	bus := NewEventBus()
	_, off, cursor := bus.Subscribe()
	defer off()

	// Publish 3000 high-frequency run.progress events interleaved with run.state.
	// Coalescing keeps ring well under ReplayCapacity so replay never triggers false reset.
	bus.Publish("run.state", map[string]any{"task": map[string]any{"state": "running"}})
	for i := range 3000 {
		bus.Publish("run.progress", map[string]any{"task_id": "t1", "done": i + 1})
		bus.Publish("services.memory", map[string]any{"services": []any{}})
	}
	bus.Publish("run.state", map[string]any{"task": map[string]any{"state": "done"}})

	events, reset, _ := bus.After(cursor)
	if reset {
		t.Fatalf("expected coalesced high-frequency events not to trigger replay reset")
	}
	if len(events) > 10 {
		t.Fatalf("expected coalesced ring events <= 10, got %d", len(events))
	}
	var lastDone int
	stateCount := 0
	for _, ev := range events {
		switch ev.Type {
		case "run.state":
			stateCount++
		case "run.progress":
			var p struct {
				Done int `json:"done"`
			}
			_ = json.Unmarshal(ev.Data, &p)
			lastDone = p.Done
		}
	}
	if stateCount != 2 || lastDone != 3000 {
		t.Fatalf("expected 2 run.state events and latest done=3000, got stateCount=%d lastDone=%d", stateCount, lastDone)
	}

	// Overflow with non-coalesced events and verify dropped tail slots are zeroed.
	bus2 := NewEventBus()
	for i := range ReplayCapacity + 200 {
		bus2.Publish("run.state", map[string]any{"seq": i})
	}
	bus2.mu.Lock()
	full := bus2.ring[:cap(bus2.ring)]
	for i := len(bus2.ring); i < len(full); i++ {
		if full[i].ID != 0 || full[i].Type != "" || full[i].Data != nil {
			bus2.mu.Unlock()
			t.Fatalf("expected dropped ring tail slot %d to be zeroed, got %+v", i, full[i])
		}
	}
	bus2.mu.Unlock()
}

func TestBoundedMemoryRunsDownloadsResourcesAndReportCache(t *testing.T) {
	ws := t.TempDir()
	s := newTestService(t, Options{SettingsPath: filepath.Join(ws, "settings.json")})

	// 1. Terminal runs retain full text for newest 8, trim older payloads.
	bigText := strings.Repeat("x", 4096)
	s.mu.Lock()
	for i := range 12 {
		id := fmt.Sprintf("run-%02d", i)
		s.runs = append(s.runs, &runEntry{
			Task: RunTask{TaskId: id, State: "done"},
			Progress: &RunProgress{
				Cases: []CaseProgress{{
					CaseId: "c1", State: "completed",
					Prompt: ptr(bigText), Response: ptr(bigText), ReferenceAnswer: ptr(bigText),
				}},
			},
			Resources: []ResourceSample{{Seq: 1}},
		})
	}
	s.pruneTerminalRunsLocked()
	for i, r := range s.runs {
		trimmed := r.Progress.Cases[0].Response == nil && r.Progress.Cases[0].Prompt == nil && len(r.Resources) == 0
		if i < 4 && !trimmed {
			t.Fatalf("expected older terminal run %d to have large payloads trimmed", i)
		}
		if i >= 4 && trimmed {
			t.Fatalf("expected recent terminal run %d to keep full details", i)
		}
	}

	// 2. Terminal downloads capped at 50 while active downloads are preserved.
	s.downloads = append(s.downloads, &downloadEntry{Task: DownloadTask{TaskId: "active-1", State: "downloading"}})
	for i := range 60 {
		s.downloads = append(s.downloads, &downloadEntry{Task: DownloadTask{TaskId: fmt.Sprintf("dl-%02d", i), State: "done"}})
	}
	s.pruneTerminalDownloadsLocked()
	active, term := 0, 0
	for _, d := range s.downloads {
		if terminal(d.Task.State) {
			term++
		} else {
			active++
		}
	}
	s.mu.Unlock()
	if active != 1 || term != maxTerminalDownloads {
		t.Fatalf("downloads after prune = active:%d terminal:%d, want 1 and %d", active, term, maxTerminalDownloads)
	}

	// 3. Cross-source resourceWindow cap <= maxTotalResourceSamples (1200).
	var samples []ResourceSample
	for i := range 500 {
		batch := make([]ResourceSample, 0, 5)
		for _, src := range []string{"a", "b", "c", "d", "e"} {
			batch = append(batch, ResourceSample{Source: ResourceSource{Metric: src}, Seq: int64(i)})
		}
		samples = appendResources(samples, batch)
	}
	if len(samples) > maxTotalResourceSamples {
		t.Fatalf("expected total resource samples <= %d, got %d", maxTotalResourceSamples, len(samples))
	}

	// 4. Report cache bounds full StudioReport bodies to maxCachedFullReports while retaining metas.
	reportsDir := filepath.Join(ws, "reports")
	for i := range 10 {
		dir := filepath.Join(reportsDir, fmt.Sprintf("rep-%02d", i))
		writeMutatedStudioReport(t, dir, func(_, run map[string]any) {
			if src, ok := run["source"].(map[string]any); ok {
				src["run_id"] = fmt.Sprintf("rid-%02d", i)
			}
		})
		studioPath := filepath.Join(dir, "studio.json")
		if _, _, err := s.loadStudioReport(studioPath); err != nil {
			t.Fatalf("loadStudioReport(%d): %v", i, err)
		}
	}
	s.caches.mu.Lock()
	fullCount := len(s.caches.reports)
	metaCount := len(s.caches.reportMetas)
	s.caches.mu.Unlock()
	if fullCount > maxCachedFullReports {
		t.Fatalf("expected full report cache <= %d, got %d", maxCachedFullReports, fullCount)
	}
	if metaCount != 10 {
		t.Fatalf("expected all 10 report metas retained, got %d", metaCount)
	}
}

func TestInstallDownloadSourceMirrorInjectionAndUVCacheAndPinnedSHA256(t *testing.T) {
	stubInstall(t)

	// 1. ModelScope injects Aliyun PyPI mirror; HuggingFace and explicit proxy do not.
	ctxCN := withInstallDownloadSource(context.Background(), DownloadSourceModelScope)
	envCN := buildVenvUpgradeEnv(ctxCN, []string{"PATH=/usr/bin"}, "", "")
	if !slices.Contains(envCN, "UV_INDEX="+cnPyPIDefaultIndex) || !slices.Contains(envCN, "UV_INDEX_STRATEGY="+cnPyPIIndexStrategy) {
		t.Fatalf("expected ModelScope venv upgrade env to include CN PyPI mirror, got %v", envCN)
	}
	envProxy := buildVenvUpgradeEnv(ctxCN, []string{"PATH=/usr/bin"}, "", "http://127.0.0.1:7890")
	if slices.Contains(envProxy, "UV_INDEX="+cnPyPIDefaultIndex) {
		t.Fatalf("expected explicit proxy to skip CN PyPI mirror, got %v", envProxy)
	}
	ctxHF := withInstallDownloadSource(context.Background(), DownloadSourceHuggingFace)
	envHF := buildVenvUpgradeEnv(ctxHF, []string{"PATH=/usr/bin"}, "", "")
	if slices.Contains(envHF, "UV_INDEX="+cnPyPIDefaultIndex) {
		t.Fatalf("expected HuggingFace source to skip CN PyPI mirror, got %v", envHF)
	}

	// 2. probeUVVersion caches by (path, size, mtime) and invalidates when binary changes.
	fakeUV := filepath.Join(t.TempDir(), "uv")
	mustWriteFile(t, fakeUV, []byte("#!/bin/sh\n"), 0o755)
	var probeCalls atomic.Int32
	installCommandOutput = func(_ context.Context, _ string, _ ...string) ([]byte, error) {
		probeCalls.Add(1)
		return []byte("uv 0.13.6\n"), nil
	}
	if _, ok := probeUVVersion(context.Background(), fakeUV); !ok {
		t.Fatal("first probeUVVersion failed")
	}
	if _, ok := probeUVVersion(context.Background(), fakeUV); !ok {
		t.Fatal("second probeUVVersion failed")
	}
	if probeCalls.Load() != 1 {
		t.Fatalf("expected cached probeUVVersion to spawn once, got %d", probeCalls.Load())
	}
	mustWriteFile(t, fakeUV, []byte("#!/bin/sh\n# updated size\n"), 0o755)
	if _, ok := probeUVVersion(context.Background(), fakeUV); !ok {
		t.Fatal("third probeUVVersion failed")
	}
	if probeCalls.Load() != 2 {
		t.Fatalf("expected probeUVVersion to re-probe after binary change, got %d", probeCalls.Load())
	}

	// 3. Pinned uv 0.13.6 SHA-256 skips remote .sha256 fetch; unpinned release falls back to HTTP.
	var shaFetches atomic.Int32
	installHTTPDo = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		shaFetches.Add(1)
		return httpBody(200, strings.Repeat("a", 64)+"  uv.tar.gz\n"), nil
	}).Do
	asset, apiErr := uvAsset()
	if apiErr != nil {
		t.Fatalf("uvAsset: %+v", apiErr)
	}
	gotPinned, apiErr := expectedUVAssetSHA256(context.Background(), "https://example.invalid/", uvRelease, asset)
	if apiErr != nil || gotPinned == "" {
		t.Fatalf("expected pinned sha256 for %s/%s, got %q err=%+v", uvRelease, asset, gotPinned, apiErr)
	}
	if shaFetches.Load() != 0 {
		t.Fatalf("expected 0 HTTP requests for pinned uv SHA-256, got %d", shaFetches.Load())
	}
	gotFallback, apiErr := expectedUVAssetSHA256(context.Background(), "https://example.invalid/", "0.99.99", asset)
	if apiErr != nil || gotFallback != strings.Repeat("a", 64) || shaFetches.Load() != 1 {
		t.Fatalf("expected HTTP fallback for unpinned release, got hash=%q fetches=%d err=%+v", gotFallback, shaFetches.Load(), apiErr)
	}
}

func TestSweepTuningAvoidsDoubleReadTrialAndON2StudioJSONReads(t *testing.T) {
	env := newSweepStoreEnv(t, "", 1, 0)

	// 1. Reusing sweepReport tuning snapshot skips analysis.ReadTrial completely.
	prevReadTrial := sweepReadTrialFunc
	var readTrialCalls atomic.Int32
	sweepReadTrialFunc = func(root string, opts analysis.ReadTrialOptions) (*analysis.TrialData, error) {
		readTrialCalls.Add(1)
		return prevReadTrial(root, opts)
	}
	t.Cleanup(func() { sweepReadTrialFunc = prevReadTrial })

	rec := sweepFixture("no-double-read", "2026-12-17T08:00:00Z")
	item := doneSweepItem(0, 100, 45.0, 8.0, func(it *SweepItem) {
		it.RunPath = t.TempDir()
		it.Request.ExtraArgs = []string{"-ctk", "f16"}
	})
	rep := &sweepReport{
		HasTuningSnapshot: true,
		StartupObs: map[string]any{
			"parameters": map[string]any{
				"kv_cache_type_k": map[string]any{"requested": "f16", "observed": "q8_0", "status": "mismatch"},
			},
			"summary": map[string]any{"mismatch_count": 1, "unverified_count": 0},
		},
		MeasurementContext: map[string]any{
			"environment":  map[string]any{"stable_observed_environment": true, "reasons": []string{"system_swap_activity"}},
			"external_cpu": map[string]any{"observed_max_percent": 30.0},
		},
	}
	env.s.collectSweepItemTuningWithReport(&rec, &item, rep)
	if readTrialCalls.Load() != 0 {
		t.Fatalf("expected 0 ReadTrial calls when report tuning snapshot is present, got %d", readTrialCalls.Load())
	}
	if item.ParamMismatchCount != 1 || item.NoiseStatus != tuning.NoiseNoisy || !item.Lossy {
		t.Fatalf("unexpected tuning output from reused snapshot: %+v", item)
	}

	// 2. Repeated refreshSweepPairedFlips across 5 items reads each studio.json at most once (O(N), not O(N^2)).
	prevReadFallback := sweepReadFileFallback
	var fallbackReads atomic.Int32
	sweepReadFileFallback = func(name string) ([]byte, error) {
		fallbackReads.Add(1)
		return os.ReadFile(name)
	}
	t.Cleanup(func() { sweepReadFileFallback = prevReadFallback })

	sw := sweepFixture("cached-flips", "2026-12-17T08:00:00Z")
	sw.Items = nil
	for i := range 5 {
		repDir := filepath.Join(env.ws, "reports", fmt.Sprintf("flip-%d", i))
		q1 := "pass"
		if i%2 == 1 {
			q1 = "fail"
		}
		writeCaseQualityStudioReport(t, repDir, fmt.Sprintf("run-%d", i), map[string]string{"c1": q1, "c2": "pass"})
		sw.Items = append(sw.Items, doneSweepItem(i, 2, 40.0, 8.0, func(it *SweepItem) {
			it.RunID = fmt.Sprintf("run-%d", i)
			it.ReportPath = repDir
			if i > 0 {
				it.Request.ExtraArgs = []string{"-ctk", fmt.Sprintf("q%d", i)}
			}
		}))
		env.s.refreshSweepPairedFlips(&sw)
	}
	if got := fallbackReads.Load(); got != 5 {
		t.Fatalf("expected O(N)=5 studio.json reads across 5 incremental refreshes (not O(N^2)=15), got %d", got)
	}
	if sw.Items[1].PairedFlips == nil || sw.Items[1].PairedFlips.NewFail != 1 {
		t.Fatalf("unexpected paired flips on item 1: %+v", sw.Items[1].PairedFlips)
	}
}

func TestRegistryEnginesCacheWithCustomRootsAndSingleEnginePrepareRead(t *testing.T) {
	ws := t.TempDir()
	rootA := filepath.Join(ws, "engines-a")
	rootB := filepath.Join(ws, "engines-b")
	must(t, os.MkdirAll(rootA, 0o755))
	must(t, os.MkdirAll(rootB, 0o755))

	s := newTestService(t, Options{SettingsPath: filepath.Join(ws, "settings.json")})
	curRoot := rootA
	s.setRegistryRoots(func(string) []string { return []string{curRoot} })

	_ = s.registryEngines()
	s.caches.mu.Lock()
	snap1 := s.caches.enginesSnap
	s.caches.mu.Unlock()
	if snap1 == nil {
		t.Fatal("expected enginesSnap cache to be populated even when customRoots is set")
	}
	_ = s.registryEngines()
	s.caches.mu.Lock()
	snap2 := s.caches.enginesSnap
	s.caches.mu.Unlock()
	if snap2 != snap1 {
		t.Fatal("expected second registryEngines() call with same customRoots to hit cache")
	}
	curRoot = rootB
	_ = s.registryEngines()
	s.caches.mu.Lock()
	snap3 := s.caches.enginesSnap
	s.caches.mu.Unlock()
	if snap3 == snap1 {
		t.Fatal("expected changing customRoots result to miss and refresh enginesSnap cache")
	}

	// Single disk read for engine-prepare.json across engineReadableName, readLlamaPrepareSourceVersion, and detectLlamaDistribution.
	engDir := filepath.Join(ws, "llama-prism")
	binPath := filepath.Join(engDir, "llama-server")
	mustWriteFile(t, binPath, []byte("#!/bin/sh\n"), 0o755)
	prepPath := filepath.Join(engDir, "engine-prepare.json")
	mustWriteFile(t, prepPath, []byte(`{"source_url":"https://github.com/PrismML-Eng/llama.cpp/releases/download/b1234/llama.zip","out":"`+filepath.ToSlash(engDir)+`"}`), 0o644)

	prevRead := enginePrepareReadFile
	var prepReads atomic.Int32
	enginePrepareReadFile = func(name string) ([]byte, error) {
		prepReads.Add(1)
		return os.ReadFile(name)
	}
	t.Cleanup(func() { enginePrepareReadFile = prevRead })
	enginePrepareMetaCacheMu.Lock()
	clear(enginePrepareMetaCache)
	enginePrepareMetaCacheMu.Unlock()

	entry := registryEntry{path: binPath, engine: EngineAsset{Family: "llama-cpp", Path: binPath}}
	_ = engineReadableName(binPath, "", "")
	if ver := readLlamaPrepareSourceVersion(entry); ver != "b1234" {
		t.Fatalf("readLlamaPrepareSourceVersion = %q, want b1234", ver)
	}
	if dist := detectLlamaDistribution(entry, "", ""); dist != "PrismML" {
		t.Fatalf("detectLlamaDistribution = %q, want PrismML", dist)
	}
	if got := prepReads.Load(); got != 1 {
		t.Fatalf("expected engine-prepare.json read once from disk, got %d", got)
	}
}
