package core

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"inferyard/internal/provisioning"
)

func TestRetryDownloadUsesUpdatedModelScopeDefaultSourceForCatalogModel(t *testing.T) {
	var entry CatalogEntry
	found := false
	for _, e := range Catalog() {
		if e.Kind == CatalogModel && strings.TrimSpace(e.URL) != "" && strings.TrimSpace(e.MirrorURL) != "" && e.URL != e.MirrorURL {
			entry, found = e, true
			break
		}
	}
	if !found {
		t.Fatal("expected at least one catalog model with both HuggingFace URL and ModelScope MirrorURL")
	}

	s := newTestService(t, initTestWorkspace(t))
	var mu sync.Mutex
	var seenSources []string
	t.Cleanup(SetTestAcquireModel(func(_ context.Context, opts provisioning.ModelAcquireOptions) (map[string]any, error) {
		mu.Lock()
		seenSources = append(seenSources, opts.Source)
		attempt := len(seenSources)
		mu.Unlock()
		if attempt == 1 {
			return nil, &provisioning.PreparationError{Code: 4, Reason: "download_failed"}
		}
		mustWriteFile(t, filepath.Join(opts.OutDir, "model.gguf"), []byte("GGUF"), 0o600)
		return map[string]any{"bytes": int64(4), "sha256": strings.Repeat("d", 64)}, nil
	}))

	task, apiErr := s.CreateModelDownload(CreateDownloadRequest{SourceUrl: entry.URL, OutName: "catalog-switch-test"}, "")
	if apiErr != nil {
		t.Fatalf("CreateModelDownload: %+v", apiErr)
	}
	pollUntilCond(t, 5*time.Second, func() bool {
		for _, d := range s.Downloads() {
			if d.TaskId == task.TaskId && d.State == "failed" {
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

	retried, apiErr := s.RetryDownload(task.TaskId)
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

	mu.Lock()
	defer mu.Unlock()
	if len(seenSources) < 2 {
		t.Fatalf("expected 2 acquire attempts, got %v", seenSources)
	}
	if seenSources[1] != entry.MirrorURL {
		t.Fatalf("RetryDownload reused stale source %q, want updated ModelScope MirrorURL %q", seenSources[1], entry.MirrorURL)
	}
}
