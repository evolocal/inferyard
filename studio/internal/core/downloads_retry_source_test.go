package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"inferyard/internal/catalog"
	"inferyard/internal/provisioning"
)

func findDualMirrorCatalogModel(t *testing.T) CatalogEntry {
	t.Helper()
	for _, e := range Catalog() {
		if e.Kind == CatalogModel && strings.TrimSpace(e.URL) != "" && strings.TrimSpace(e.MirrorURL) != "" && e.URL != e.MirrorURL {
			return e
		}
	}
	t.Fatal("expected at least one catalog model with both HuggingFace URL and ModelScope MirrorURL")
	return CatalogEntry{}
}

func TestRetryDownloadSwitchesSourceClearsCrossPlatformTokenAndPreservesSameSourceToken(t *testing.T) {
	entry := findDualMirrorCatalogModel(t)
	s := newTestService(t, initTestWorkspace(t))

	type attemptRec struct {
		source   string
		tokenEnv string
	}
	var mu sync.Mutex
	var attempts []attemptRec
	t.Cleanup(SetTestAcquireModel(func(_ context.Context, opts provisioning.ModelAcquireOptions) (map[string]any, error) {
		mu.Lock()
		attempts = append(attempts, attemptRec{source: opts.Source, tokenEnv: opts.TokenEnv})
		n := len(attempts)
		mu.Unlock()
		if n <= 2 {
			return nil, &provisioning.PreparationError{Code: 4, Reason: "download_failed"}
		}
		mustWriteFile(t, filepath.Join(opts.OutDir, "model.gguf"), []byte("GGUF"), 0o600)
		return map[string]any{"bytes": int64(4), "sha256": strings.Repeat("d", 64)}, nil
	}))

	t1, apiErr := s.CreateModelDownload(CreateDownloadRequest{SourceUrl: entry.URL, OutName: "catalog-switch-test"}, "HF_TOKEN")
	if apiErr != nil {
		t.Fatalf("CreateModelDownload: %+v", apiErr)
	}
	pollUntilCond(t, 5*time.Second, func() bool {
		for _, d := range s.Downloads() {
			if d.TaskId == t1.TaskId && d.State == "failed" {
				return true
			}
		}
		return false
	})

	t2, apiErr := s.RetryDownload(t1.TaskId)
	if apiErr != nil {
		t.Fatalf("same-source RetryDownload: %+v", apiErr)
	}
	pollUntilCond(t, 5*time.Second, func() bool {
		for _, d := range s.Downloads() {
			if d.TaskId == t2.TaskId && d.State == "failed" {
				return true
			}
		}
		return false
	})

	if _, apiErr := s.UpdateSettings(map[string]json.RawMessage{
		"download_source": json.RawMessage(`"modelscope"`),
	}); apiErr != nil {
		t.Fatalf("UpdateSettings(download_source=modelscope): %+v", apiErr)
	}

	t3, apiErr := s.RetryDownload(t2.TaskId)
	if apiErr != nil {
		t.Fatalf("mirror-switched RetryDownload: %+v", apiErr)
	}
	pollUntilCond(t, 5*time.Second, func() bool {
		for _, d := range s.Downloads() {
			if d.TaskId == t3.TaskId && d.State == "done" {
				return true
			}
		}
		return false
	})

	mu.Lock()
	defer mu.Unlock()
	if len(attempts) != 3 {
		t.Fatalf("expected 3 attempts, got %+v", attempts)
	}
	if attempts[1].source != entry.URL || attempts[1].tokenEnv != "HF_TOKEN" {
		t.Fatalf("same-source retry must preserve source and tokenEnv, got %+v", attempts[1])
	}
	if attempts[2].source != entry.MirrorURL {
		t.Fatalf("mirror-switched retry got source %q, want %q", attempts[2].source, entry.MirrorURL)
	}
	if attempts[2].tokenEnv != "" {
		t.Fatalf("mirror-switched retry leaked cross-platform tokenEnv=%q", attempts[2].tokenEnv)
	}
}

func TestRetryDownloadMirrorSwitchDoesNotDeleteActiveSiblingTaskPartFile(t *testing.T) {
	entry := findDualMirrorCatalogModel(t)
	ws := initTestWorkspace(t)
	s := newTestService(t, ws)

	sharedDir := filepath.Join(ws, "models", "shared-slot")
	if err := os.MkdirAll(sharedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	activePart := filepath.Join(sharedDir, "live.gguf.part")
	mustWriteFile(t, activePart, []byte("ACTIVE_PART_DATA"), 0o600)

	s.mu.Lock()
	s.downloads = append(s.downloads,
		&downloadEntry{
			Task: DownloadTask{
				TaskId:    "failed-old",
				Kind:      "model",
				State:     "failed",
				SourceUrl: entry.URL,
				OutName:   "shared-slot",
				OutDir:    sharedDir,
			},
		},
		&downloadEntry{
			Task: DownloadTask{
				TaskId:    "active-sibling",
				Kind:      "model",
				State:     "downloading",
				SourceUrl: "https://example.invalid/other",
				OutName:   "shared-slot",
				OutDir:    sharedDir,
			},
		},
	)
	s.mu.Unlock()

	if _, apiErr := s.UpdateSettings(map[string]json.RawMessage{
		"download_source": json.RawMessage(`"modelscope"`),
	}); apiErr != nil {
		t.Fatalf("UpdateSettings: %+v", apiErr)
	}

	t.Cleanup(SetTestAcquireModel(func(_ context.Context, opts provisioning.ModelAcquireOptions) (map[string]any, error) {
		mustWriteFile(t, filepath.Join(opts.OutDir, "model.gguf"), []byte("GGUF"), 0o600)
		return map[string]any{"bytes": int64(4), "sha256": strings.Repeat("e", 64)}, nil
	}))

	retried, apiErr := s.RetryDownload("failed-old")
	if apiErr != nil {
		t.Fatalf("RetryDownload: %+v", apiErr)
	}
	pollUntilCond(t, 5*time.Second, func() bool {
		for _, d := range s.Downloads() {
			if d.TaskId == retried.TaskId && d.State == "done" {
				return true
			}
		}
		return false
	})

	if _, err := os.Stat(activePart); err != nil {
		t.Fatalf("mirror-switched retry deleted active sibling task's .part file: %v", err)
	}
}

func TestRetryDownloadDiskPreflightDeductsPreservedPartBytesOnResume(t *testing.T) {
	ws := initTestWorkspace(t)
	s := newTestService(t, ws)
	const totalBytes = int64(10 * catalog.GiB)
	const partBytes = int64(8 * catalog.GiB)
	const freeBytes = int64(4 * catalog.GiB)

	t.Cleanup(SetTestLocalDiskFreeBytes(func(string) *int64 { return ptr(freeBytes) }))

	resumeDir := filepath.Join(ws, "models", "resume-budget-model")
	if err := os.MkdirAll(resumeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	partPath := filepath.Join(resumeDir, "model.gguf.part")
	f, err := os.Create(partPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(partBytes); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	src := "https://huggingface.co/org/repo/blob/" + strings.Repeat("f", 40) + "/model.gguf"
	s.mu.Lock()
	s.downloads = append(s.downloads, &downloadEntry{
		Task: DownloadTask{
			TaskId:     "failed-resume",
			Kind:       "model",
			State:      "failed",
			SourceUrl:  src,
			OutName:    "resume-budget-model",
			OutDir:     resumeDir,
			TotalBytes: ptr(totalBytes),
		},
	})
	s.mu.Unlock()

	t.Cleanup(SetTestAcquireModel(func(_ context.Context, opts provisioning.ModelAcquireOptions) (map[string]any, error) {
		if !opts.Resume {
			t.Errorf("expected Resume=true on same-source retry")
		}
		mustWriteFile(t, filepath.Join(opts.OutDir, "model.gguf"), []byte("GGUF"), 0o600)
		return map[string]any{"bytes": totalBytes, "sha256": strings.Repeat("a", 64)}, nil
	}))

	retried, apiErr := s.RetryDownload("failed-resume")
	if apiErr != nil {
		t.Fatalf("expected resume retry to pass disk preflight with 8 GiB preserved and 4 GiB free, got %+v", apiErr)
	}
	pollUntilCond(t, 5*time.Second, func() bool {
		for _, d := range s.Downloads() {
			if d.TaskId == retried.TaskId && d.State == "done" {
				return true
			}
		}
		return false
	})
}

func TestRetryDownloadMirrorSwitchReSamplesDiskAfterCleaningOldParts(t *testing.T) {
	entry := findDualMirrorCatalogModel(t)
	ws := initTestWorkspace(t)
	s := newTestService(t, ws)

	totalBytes := entry.Bytes
	if totalBytes <= 0 {
		totalBytes = 10 * catalog.GiB
	}
	requiredFull := catalog.DefaultMinDiskBytes(totalBytes)
	reclaimedBytes := int64(4 * catalog.GiB)
	baseFreeAfterClean := requiredFull + catalog.GiB

	oldDir := filepath.Join(ws, "models", "mirror-reclaim-model")
	if err := os.MkdirAll(oldDir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldPart := filepath.Join(oldDir, "stale.gguf.part")
	f, err := os.Create(oldPart)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(reclaimedBytes); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(SetTestLocalDiskFreeBytes(func(string) *int64 {
		used := int64(0)
		if info, sErr := os.Stat(oldPart); sErr == nil {
			used = info.Size()
		}
		return ptr(baseFreeAfterClean - used)
	}))

	s.mu.Lock()
	s.downloads = append(s.downloads, &downloadEntry{
		Task: DownloadTask{
			TaskId:     "failed-hf-mirror",
			Kind:       "model",
			State:      "failed",
			SourceUrl:  entry.URL,
			OutName:    "mirror-reclaim-model",
			OutDir:     oldDir,
			TotalBytes: ptr(totalBytes),
		},
	})
	s.mu.Unlock()

	if _, apiErr := s.UpdateSettings(map[string]json.RawMessage{
		"download_source": json.RawMessage(`"modelscope"`),
	}); apiErr != nil {
		t.Fatalf("UpdateSettings: %+v", apiErr)
	}

	t.Cleanup(SetTestAcquireModel(func(_ context.Context, opts provisioning.ModelAcquireOptions) (map[string]any, error) {
		if opts.Source != entry.MirrorURL {
			t.Errorf("got source %q, want %q", opts.Source, entry.MirrorURL)
		}
		mustWriteFile(t, filepath.Join(opts.OutDir, "model.gguf"), []byte("GGUF"), 0o600)
		return map[string]any{"bytes": totalBytes, "sha256": strings.Repeat("c", 64)}, nil
	}))

	retried, apiErr := s.RetryDownload("failed-hf-mirror")
	if apiErr != nil {
		t.Fatalf("expected mirror-switch retry to pass after reclaiming old .part bytes, got %+v", apiErr)
	}
	pollUntilCond(t, 5*time.Second, func() bool {
		for _, d := range s.Downloads() {
			if d.TaskId == retried.TaskId && d.State == "done" {
				return true
			}
		}
		return false
	})
}
