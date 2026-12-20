package core

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/provisioning"
)

func failRetryProvisioning[T any](context.Context, T) (map[string]any, error) {
	return nil, errors.New("simulated transfer failure")
}

func TestRetryDownloadReplacesTerminalTask(t *testing.T) {
	t.Cleanup(SetTestPrepareEngine(failRetryProvisioning[provisioning.EnginePrepareOptions]))
	t.Cleanup(SetTestAcquireModel(failRetryProvisioning[provisioning.ModelAcquireOptions]))
	t.Cleanup(SetTestPrepareStrata(failRetryProvisioning[provisioning.StrataPrepareOptions]))
	t.Cleanup(SetTestPreparePolystrata(failRetryProvisioning[provisioning.PolystrataPrepareOptions]))
	t.Cleanup(SetTestAcquirePolystrataModel(failRetryProvisioning[provisioning.PolystrataModelAcquireOptions]))
	const source = "https://example.org/runtime.zip"
	for _, tc := range []struct {
		name string
		old  downloadEntry
		want string
	}{
		{"engine", downloadEntry{Task: DownloadTask{Kind: "engine", SourceUrl: source}}, "engine"},
		{"model", downloadEntry{Task: DownloadTask{Kind: "model", State: "cancelled", SourceUrl: "https://huggingface.co/org/repo/blob/" + strings.Repeat("a", 40) + "/model.gguf"}}, "model"},
		{"strata", downloadEntry{Task: DownloadTask{Kind: ManagedStrataInstallMode}, strata: &StrataSetupRequest{TerminalURL: source, TerminalSHA256: strings.Repeat("b", 64)}}, ManagedStrataInstallMode},
		{"polystrata", downloadEntry{Task: DownloadTask{Kind: "polystrata"}, polystrata: &PolystrataSetupRequest{EngineOnly: true, PrebuiltSource: source, PrebuiltSHA256: strings.Repeat("a", 64)}}, "polystrata"},
		{"polystrata_model", downloadEntry{Task: DownloadTask{Kind: "polystrata_model"}, polystrataModel: &PolystrataModelRequest{Family: "qwen", Model: "4b", Installation: filepath.Join(t.TempDir(), "installation.json")}}, "polystrata_model"},
		{"via_setup", downloadEntry{Task: DownloadTask{Kind: "polystrata_model"}, polystrataModel: &PolystrataModelRequest{Family: "qwen", Model: "4b", Backend: "metal"}}, "polystrata"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newNoCLIW3aService(t, t.TempDir())
			oldID := "original"
			tc.old.Task.TaskId = oldID
			if tc.old.Task.State == "" {
				tc.old.Task.State = "failed"
			}
			s.downloads = []*downloadEntry{&tc.old}
			for range 2 {
				next, err := s.RetryDownload(oldID)
				if err != nil {
					t.Fatalf("retry %s: %+v", oldID, err)
				}
				if got := s.Downloads(); len(got) != 1 || got[0].TaskId != next.TaskId || next.TaskId == oldID || next.Kind != tc.want {
					t.Fatalf("retry %s: %+v", oldID, got)
				}
				wait(t, func() bool { return s.Downloads()[0].State == "failed" })
				oldID = next.TaskId
			}
		})
	}
}

func TestRetryDownloadPreservesRejectedTask(t *testing.T) {
	s := newNoCLIW3aService(t, t.TempDir())
	old := &downloadEntry{Task: DownloadTask{Kind: "polystrata_model", TaskId: "original", State: "failed"}}
	s.downloads = []*downloadEntry{old}
	check := func(code, reason string) {
		t.Helper()
		if _, err := s.RetryDownload("original"); err == nil || err.Code != code || (reason != "" && err.Details["reason"] != reason) {
			t.Fatalf("want %s, got %+v", code, err)
		}
		if got := s.Downloads(); len(got) == 0 || got[len(got)-1].TaskId != "original" || got[len(got)-1].State != "failed" {
			t.Fatalf("lost original: %+v", got)
		}
	}
	check("invalid_request", "")
	old.polystrataModel = &PolystrataModelRequest{Family: "qwen", Model: "4b", Installation: filepath.Join(t.TempDir(), "installation.json")}
	s.updateApplying = true
	check("conflict", "update_applying")
	s.updateApplying = false
	s.downloads = append(s.downloads, &downloadEntry{Task: DownloadTask{Kind: "polystrata", TaskId: "active", State: "downloading"}})
	check("conflict", "polystrata_setup_active")
	s.downloads = s.downloads[:1]
}

func TestRetryDownloadConcurrent(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(SetTestPrepareEngine(func(ctx context.Context, opts provisioning.EnginePrepareOptions) (map[string]any, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return failRetryProvisioning(ctx, opts)
	}))
	s := newNoCLIW3aService(t, t.TempDir())
	s.downloads = []*downloadEntry{{Task: DownloadTask{Kind: "engine", TaskId: "original", State: "failed", SourceUrl: "https://example.org/runtime.zip"}}}
	stale, retry, err := s.prepareRetryEntry("original")
	if err != nil {
		t.Fatal(err)
	}
	const n = 8
	results := make(chan string, n)
	for range n {
		go func() {
			task, failure := s.RetryDownload("original")
			if failure != nil {
				t.Errorf("retry: %+v", failure)
			}
			results <- task.TaskId
		}()
	}
	id := <-results
	for range n - 1 {
		if got := <-results; got != id {
			t.Errorf("got %q, want %q", got, id)
		}
	}
	close(release)
	wait(t, func() bool { return s.Downloads()[0].State == "failed" })
	if _, failure := s.dispatchRetryDownload(stale, retry); failure == nil {
		t.Error("stale snapshot started another download")
	}
	if got := s.Downloads(); len(got) != 1 || got[0].TaskId != id {
		t.Fatalf("unexpected downloads: %+v", got)
	}
}

func TestRetryDownloadManagedEngine(t *testing.T) {
	originalFind, originalDownload := managedEngineFindUV, managedEngineDownloadUV
	managedEngineFindUV = func(context.Context, string) (string, bool) { return "", false }
	managedEngineDownloadUV = func(context.Context, string) (string, *ApiError) { return "", Err("internal_error") }
	t.Cleanup(func() { managedEngineFindUV, managedEngineDownloadUV = originalFind, originalDownload })
	platform := CurrentPlatform()
	for _, family := range DefaultEngineCatalog().Families() {
		for _, release := range family.ReleasesForPlatform(platform, false) {
			for _, build := range release.Builds {
				if !build.CanManagedVenvInstallOn(platform) {
					continue
				}
				s := newNoCLIW3aService(t, t.TempDir())
				identity := family.ID + ":" + release.ID + ":" + build.ID
				s.downloads = []*downloadEntry{{Task: DownloadTask{TaskId: "old", Kind: "engine", State: "failed", RequestedSourceUrl: identity}}}
				next, err := s.RetryDownload("old")
				if err != nil {
					t.Fatal(err)
				}
				wait(t, func() bool { return s.Downloads()[0].State == "failed" })
				if got := s.Downloads(); len(got) != 1 || got[0].TaskId != next.TaskId || next.TaskId == "old" || next.RequestedSourceUrl != identity {
					t.Fatalf("unexpected downloads: %+v", got)
				}
				return
			}
		}
	}
	t.Skip("no managed engine build for " + platform)
}
