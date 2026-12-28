package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"inferyard/internal/modelguard"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/inferyard"
)

const testURLEvalRevision = "0123456789abcdef0123456789abcdef01234567"

func testURLEvalPinnedURL() string {
	return "https://huggingface.co/Qwen/Qwen3-0.6B-GGUF/blob/" + testURLEvalRevision + "/qwen3.gguf"
}

func testInspectResult(sec modelguard.Report) inferyard.ModelInspectResult {
	pinned := testURLEvalPinnedURL()
	return inferyard.ModelInspectResult{
		Definition: provisioning.ModelInspectDefinition, Platform: "huggingface", Repository: "Qwen/Qwen3-0.6B-GGUF",
		Revision: testURLEvalRevision, Kind: "gguf", SourceURL: "https://huggingface.co/Qwen/Qwen3-0.6B-GGUF",
		PinnedURL: pinned, DownloadURL: "https://huggingface.co/Qwen/Qwen3-0.6B-GGUF/resolve/" + testURLEvalRevision + "/qwen3.gguf",
		Filename: "qwen3.gguf", RecommendedVariant: "qwen3", Security: sec,
		Suites: provisioning.ModelInspectSuites{Default: provisioning.DefaultEvalSuite, Selected: []string{provisioning.DefaultEvalSuite}, Available: []string{"zh-core"}},
		Variants: []inferyard.ModelInspectVariant{{
			ID: "qwen3", Label: "qwen3.gguf", Kind: "gguf", Filename: "qwen3.gguf", Path: "qwen3.gguf",
			PinnedURL: pinned, DownloadURL: "https://huggingface.co/Qwen/Qwen3-0.6B-GGUF/resolve/" + testURLEvalRevision + "/qwen3.gguf",
			Bytes: 4, DiskOK: true, Recommended: true, EngineFamily: "llama-cpp",
		}},
	}
}

func stubURLEvalInspect(t *testing.T, build func(provisioning.ModelInspectOptions) (inferyard.ModelInspectResult, error)) *[]provisioning.ModelInspectOptions {
	t.Helper()
	var seen []provisioning.ModelInspectOptions
	t.Cleanup(swapHook(&inspectModelSource, func(_ context.Context, opts provisioning.ModelInspectOptions) (inferyard.ModelInspectResult, error) {
		seen = append(seen, opts)
		return build(opts)
	}))
	return &seen
}

type urlEvalRecorder struct {
	s      *Service
	cursor uint64
	events []map[string]any
}

func newURLEvalRecorder(t *testing.T, s *Service) *urlEvalRecorder {
	t.Helper()
	_, unsub, cursor := s.Bus.Subscribe()
	t.Cleanup(unsub)
	return &urlEvalRecorder{s: s, cursor: cursor}
}

func (r *urlEvalRecorder) drain() []map[string]any {
	events, _, next := r.s.Bus.After(r.cursor)
	r.cursor = next
	for _, e := range events {
		if e.Type != urlEvalEventKind {
			continue
		}
		var payload map[string]any
		if json.Unmarshal(e.Data, &payload) == nil {
			r.events = append(r.events, payload)
		}
	}
	return r.events
}

func (r *urlEvalRecorder) waitStage(t *testing.T, stage string) []map[string]any {
	t.Helper()
	pollUntilCond(t, 8*time.Second, func() bool {
		r.drain()
		for _, ev := range r.events {
			if s, _ := ev["stage"].(string); s == stage {
				return true
			}
		}
		return false
	})
	return r.events
}

func estimateStages(events []map[string]any) []string {
	out := make([]string, 0, len(events))
	for _, ev := range events {
		if s, _ := ev["stage"].(string); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func waitDownloadDone(t *testing.T, s *Service, taskID string) DownloadTask {
	t.Helper()
	var final DownloadTask
	pollUntilCond(t, 8*time.Second, func() bool {
		for _, d := range s.Downloads() {
			if d.TaskId == taskID && terminal(d.State) {
				final = d
				return true
			}
		}
		return false
	})
	return final
}

func stubAcquireModelWrite(t *testing.T, captured *provisioning.ModelAcquireOptions) {
	t.Helper()
	t.Cleanup(SetTestAcquireModel(func(_ context.Context, opts provisioning.ModelAcquireOptions) (map[string]any, error) {
		if captured != nil {
			*captured = opts
		}
		must(t, os.MkdirAll(opts.OutDir, 0o755))
		mustWriteFile(t, filepath.Join(opts.OutDir, "qwen3.gguf"), []byte("GGUF"), 0o600)
		return map[string]any{"bytes": int64(4), "sha256": strings.Repeat("b", 64)}, nil
	}))
}

func TestModelURLHelpersMatchProvisioning(t *testing.T) {
	rev := testURLEvalRevision
	pinnedFile := "https://huggingface.co/org/repo/blob/" + rev + "/model.gguf"
	pinnedDir := "https://modelscope.cn/org/repo/tree/" + rev
	for _, raw := range []string{
		"https://hf.co/org/repo",
		"https://www.huggingface.co/org/repo",
		"https://www.huggingface.co/org/repo/",
		"https://modelscope.cn/models/org/repo",
		"https://www.modelscope.cn/models/org/repo/files",
		"https://hf.co/org/repo/blob/main/model.gguf",
	} {
		if !IsResolvableModelURL(raw) || !IsSupportedModelURL(raw) {
			t.Fatalf("expected resolvable/supported URL accepted: %s", raw)
		}
	}
	for _, raw := range []string{
		"http://huggingface.co/org/repo",
		"https://evil.example/org/repo",
		"https://huggingface.co/org/repo/blob/main/file.txt",
		"https://huggingface.co/org/repo/blob/" + rev + "/../m.gguf",
		"javascript:alert(1)",
	} {
		if IsSupportedModelURL(raw) || IsResolvableModelURL(raw) {
			t.Fatalf("expected invalid URL rejected: %s", raw)
		}
	}
	if !validSource(pinnedFile) || validSource(pinnedDir) || !validDirectorySource(pinnedDir) || validDirectorySource(pinnedFile) {
		t.Fatal("pinned source wrappers must delegate to provisioning")
	}
	if validSource("https://hf.co/org/repo/blob/" + rev + "/model.gguf") {
		t.Fatal("pinned source wrappers must keep strict canonical host validation")
	}
	if PinnedSourceRevision(pinnedFile) != rev || PinnedSourceRevision(pinnedDir) != rev ||
		PinnedSourceRevision("https://huggingface.co/org/repo/blob/"+strings.ToUpper(rev)+"/model.gguf") != rev ||
		PinnedSourceRevision("https://huggingface.co/org/repo/blob/main/model.gguf") != "" {
		t.Fatal("PinnedSourceRevision mismatch")
	}

	s := newTestService(t, initTestWorkspace(t))
	t.Cleanup(SetTestResolveModelURL(func(_ context.Context, _ provisioning.ModelResolveOptions) (provisioning.ModelResolve, error) {
		return provisioning.ModelResolve{
			Definition: provisioning.ModelResolveDefinition, Kind: "gguf", Platform: "huggingface", Repository: "org/repo",
			Revision: rev, Path: "model.gguf", PinnedURL: pinnedFile,
			DownloadURL: "https://huggingface.co/org/repo/resolve/" + rev + "/model.gguf", Filename: "model.gguf",
		}, nil
	}))
	for _, raw := range []string{"https://hf.co/org/repo", "https://www.huggingface.co/org/repo", "https://huggingface.co/org/repo"} {
		res, apiErr := s.ResolveModelURL(t.Context(), raw, "")
		if apiErr != nil || res.PinnedURL != pinnedFile {
			t.Fatalf("ResolveModelURL(%q) = %+v, %+v", raw, res, apiErr)
		}
	}
}

func TestInspectModelURLDelegatesAndValidates(t *testing.T) {
	s := newTestService(t, initTestWorkspace(t))
	seen := stubURLEvalInspect(t, func(opts provisioning.ModelInspectOptions) (inferyard.ModelInspectResult, error) {
		return testInspectResult(modelguard.Report{Verdict: modelguard.VerdictPass, CanOverride: true}), nil
	})
	for _, tc := range []struct{ url, token string }{
		{"https://evil.example/org/repo", ""},
		{"https://huggingface.co/org/repo", "BAD-NAME"},
		{"", ""},
	} {
		if _, apiErr := s.InspectModelURL(t.Context(), tc.url, tc.token, nil); apiErr == nil || apiErr.Code != "invalid_request" {
			t.Fatalf("InspectModelURL(%q,%q) err = %+v, want invalid_request", tc.url, tc.token, apiErr)
		}
	}
	url := "https://huggingface.co/org/repo/tree/main"
	res, apiErr := s.InspectModelURL(t.Context(), url, "", []string{"zh-smoke", " zh-smoke "})
	if apiErr != nil || len(res.Variants) != 1 {
		t.Fatalf("InspectModelURL = %+v, %+v", res, apiErr)
	}
	if len(*seen) != 1 {
		t.Fatalf("inspect stub calls = %d, want 1", len(*seen))
	}
	got := (*seen)[0]
	roots := s.modelsRoot(s.userSettings())
	if roots == nil || got.DiskPath != *roots || got.Kind != "directory" || !slices.Equal(got.Suites, []string{"zh-smoke", " zh-smoke "}) {
		t.Fatalf("inspect options = %+v, want disk=%v kind=directory suites forwarded", got, roots)
	}

	seen2 := stubURLEvalInspect(t, func(provisioning.ModelInspectOptions) (inferyard.ModelInspectResult, error) {
		return inferyard.ModelInspectResult{}, &provisioning.PreparationError{Code: 4, Reason: "download_failed", Err: errors.New("boom")}
	})
	if _, apiErr = s.InspectModelURL(t.Context(), "https://huggingface.co/org/repo", "", nil); apiErr == nil || apiErr.Code == "" {
		t.Fatalf("expected mapped inspection error, got %+v", apiErr)
	}
	if len(*seen2) != 1 {
		t.Fatalf("second inspect stub calls = %d, want 1", len(*seen2))
	}
}

func TestStartURLEvalSecurityGate(t *testing.T) {
	s := newTestService(t, initTestWorkspace(t))
	calls := 0
	var captured provisioning.ModelAcquireOptions
	t.Cleanup(SetTestAcquireModel(func(_ context.Context, opts provisioning.ModelAcquireOptions) (map[string]any, error) {
		calls++
		captured = opts
		must(t, os.MkdirAll(opts.OutDir, 0o755))
		mustWriteFile(t, filepath.Join(opts.OutDir, "qwen3.gguf"), []byte("GGUF"), 0o600)
		return map[string]any{"bytes": int64(4), "sha256": strings.Repeat("c", 64)}, nil
	}))

	advisory := modelguard.Report{Verdict: modelguard.VerdictBlock, CanOverride: false, Findings: []modelguard.Finding{{Code: "advisory_blocked_repo", Severity: modelguard.VerdictBlock, AdvisoryID: "ADV-1", Title: "advisory block"}}}
	override := modelguard.Report{Verdict: modelguard.VerdictBlock, CanOverride: true, Findings: []modelguard.Finding{{Code: "chat_template_injection", Severity: modelguard.VerdictBlock, Title: "heuristic block"}}}

	stubURLEvalInspect(t, func(provisioning.ModelInspectOptions) (inferyard.ModelInspectResult, error) {
		return testInspectResult(advisory), nil
	})
	_, apiErr := s.StartURLEval(t.Context(), URLEvalRequest{SourceURL: "https://huggingface.co/Qwen/Qwen3-0.6B-GGUF", Mode: "download", AllowUnsafeModel: true})
	assertBlockedSecurityError(t, apiErr)
	if calls != 0 {
		t.Fatalf("advisory block must never start download, calls=%d", calls)
	}

	stubURLEvalInspect(t, func(provisioning.ModelInspectOptions) (inferyard.ModelInspectResult, error) {
		return testInspectResult(override), nil
	})
	_, apiErr = s.StartURLEval(t.Context(), URLEvalRequest{SourceURL: "https://huggingface.co/Qwen/Qwen3-0.6B-GGUF", Mode: "download"})
	assertBlockedSecurityError(t, apiErr)
	if calls != 0 {
		t.Fatalf("overridable block without allow_unsafe_model must not download, calls=%d", calls)
	}

	res, apiErr := s.StartURLEval(t.Context(), URLEvalRequest{SourceURL: "https://huggingface.co/Qwen/Qwen3-0.6B-GGUF", Mode: "download", OutName: "unsafe-ok", AllowUnsafeModel: true})
	if apiErr != nil {
		t.Fatalf("override download: %+v", apiErr)
	}
	if final := waitDownloadDone(t, s, res.DownloadTask.TaskId); final.State != "done" {
		t.Fatalf("override download state = %s", final.State)
	}
	if calls != 1 || !captured.AllowUnsafeModel {
		t.Fatalf("acquire calls=%d allow_unsafe=%v, want 1/true", calls, captured.AllowUnsafeModel)
	}
}

func assertBlockedSecurityError(t *testing.T, apiErr *ApiError) {
	t.Helper()
	if apiErr == nil || apiErr.Code != "model_security_blocked" {
		t.Fatalf("err = %+v, want model_security_blocked", apiErr)
	}
	if _, ok := apiErr.Details["security_report"]; !ok {
		t.Fatalf("missing security_report details: %+v", apiErr.Details)
	}
}

func TestStartURLEvalRejectsInsufficientDisk(t *testing.T) {
	s := newTestService(t, initTestWorkspace(t))
	stubURLEvalInspect(t, func(provisioning.ModelInspectOptions) (inferyard.ModelInspectResult, error) {
		res := testInspectResult(modelguard.Report{Verdict: modelguard.VerdictPass, CanOverride: true})
		res.Variants[0].DiskOK = false
		return res, nil
	})
	_, apiErr := s.StartURLEval(t.Context(), URLEvalRequest{SourceURL: "https://huggingface.co/Qwen/Qwen3-0.6B-GGUF", Mode: "download"})
	if apiErr == nil || apiErr.Code != "insufficient_disk_space" {
		t.Fatalf("err = %+v, want insufficient_disk_space", apiErr)
	}
}

func TestStartURLEvalDownloadOnly(t *testing.T) {
	s := newTestService(t, initTestWorkspace(t))
	rec := newURLEvalRecorder(t, s)
	seen := stubURLEvalInspect(t, func(provisioning.ModelInspectOptions) (inferyard.ModelInspectResult, error) {
		return testInspectResult(modelguard.Report{Verdict: modelguard.VerdictPass, CanOverride: true}), nil
	})
	var captured provisioning.ModelAcquireOptions
	stubAcquireModelWrite(t, &captured)

	if _, apiErr := s.StartURLEval(t.Context(), URLEvalRequest{SourceURL: "https://huggingface.co/Qwen/Qwen3-0.6B-GGUF", Mode: "legacy"}); apiErr == nil || apiErr.Code != "invalid_request" {
		t.Fatalf("invalid mode err = %+v", apiErr)
	}
	res, apiErr := s.StartURLEval(t.Context(), URLEvalRequest{SourceURL: "https://huggingface.co/Qwen/Qwen3-0.6B-GGUF", Mode: "download", OutName: "dl-only"})
	if apiErr != nil {
		t.Fatalf("StartURLEval download: %+v", apiErr)
	}
	if res.Mode != "download" || res.FollowUpPending || !slices.Equal(res.Suites, []string{"zh-core"}) || res.SelectedVariant.ID != "qwen3" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(*seen) == 0 || !slices.Equal((*seen)[0].Suites, []string{"zh-core"}) {
		t.Fatalf("inspect suites = %+v, want [zh-core]", *seen)
	}
	if res.DownloadTask.SourceUrl != testURLEvalPinnedURL() {
		t.Fatalf("download source = %q, want pinned URL", res.DownloadTask.SourceUrl)
	}
	if final := waitDownloadDone(t, s, res.DownloadTask.TaskId); final.State != "done" {
		t.Fatalf("download state = %s", final.State)
	}
	time.Sleep(100 * time.Millisecond)
	if events := rec.drain(); len(events) != 0 {
		t.Fatalf("download-only mode must not emit url_eval.state events: %v", estimateStages(events))
	}
}

func TestStartURLEvalEvalDefaultsAndFollowUpFailure(t *testing.T) {
	s := newTestService(t, initTestWorkspace(t))
	rec := newURLEvalRecorder(t, s)
	seen := stubURLEvalInspect(t, func(provisioning.ModelInspectOptions) (inferyard.ModelInspectResult, error) {
		return testInspectResult(modelguard.Report{Verdict: modelguard.VerdictPass, CanOverride: true}), nil
	})
	stubAcquireModelWrite(t, nil)

	res, apiErr := s.StartURLEval(t.Context(), URLEvalRequest{
		SourceURL: "https://huggingface.co/Qwen/Qwen3-0.6B-GGUF", Mode: "eval", Engine: "missing-engine", OutName: "eval-default",
	})
	if apiErr != nil {
		t.Fatalf("StartURLEval eval: %+v", apiErr)
	}
	if !slices.Equal(res.Suites, []string{"zh-core"}) || !res.FollowUpPending || res.Mode != "eval" {
		t.Fatalf("unexpected eval result: %+v", res)
	}
	if len(*seen) == 0 || !slices.Equal((*seen)[0].Suites, []string{"zh-core"}) {
		t.Fatalf("inspect suites = %+v, want default [zh-core]", *seen)
	}
	events := rec.waitStage(t, "failed")
	stages := estimateStages(events)
	if !slices.Contains(stages, "downloading") || !slices.Contains(stages, "failed") {
		t.Fatalf("expected downloading then failed stages, got %v", stages)
	}
	for _, banned := range []string{"starting_service", "benchmark_started"} {
		if slices.Contains(stages, banned) {
			t.Fatalf("follow-up failure must not emit %q: %v", banned, stages)
		}
	}
	if len(s.RunTasks()) != 0 {
		t.Fatalf("no benchmark run expected, got %d", len(s.RunTasks()))
	}
}

func TestStartURLEvalDownloadFailureSkipsFollowUp(t *testing.T) {
	s := newTestService(t, initTestWorkspace(t))
	rec := newURLEvalRecorder(t, s)
	stubURLEvalInspect(t, func(provisioning.ModelInspectOptions) (inferyard.ModelInspectResult, error) {
		return testInspectResult(modelguard.Report{Verdict: modelguard.VerdictPass, CanOverride: true}), nil
	})
	t.Cleanup(SetTestAcquireModel(func(context.Context, provisioning.ModelAcquireOptions) (map[string]any, error) {
		return nil, &provisioning.PreparationError{Code: 4, Reason: "download_failed"}
	}))
	res, apiErr := s.StartURLEval(t.Context(), URLEvalRequest{SourceURL: "https://huggingface.co/Qwen/Qwen3-0.6B-GGUF", Mode: "eval", OutName: "dl-fail"})
	if apiErr != nil {
		t.Fatalf("StartURLEval: %+v", apiErr)
	}
	stages := estimateStages(rec.waitStage(t, "failed"))
	if !slices.Contains(stages, "downloading") || slices.Contains(stages, "benchmark_started") || slices.Contains(stages, "starting_service") {
		t.Fatalf("unexpected stages after download failure: %v", stages)
	}
	if final := waitDownloadDone(t, s, res.DownloadTask.TaskId); final.State != "failed" {
		t.Fatalf("download state = %s, want failed", final.State)
	}
	if len(s.RunTasks()) != 0 {
		t.Fatalf("no benchmark run expected, got %d", len(s.RunTasks()))
	}
}

func TestStartURLEvalCancelDownloadSkipsFollowUp(t *testing.T) {
	s := newTestService(t, initTestWorkspace(t))
	rec := newURLEvalRecorder(t, s)
	stubURLEvalInspect(t, func(provisioning.ModelInspectOptions) (inferyard.ModelInspectResult, error) {
		return testInspectResult(modelguard.Report{Verdict: modelguard.VerdictPass, CanOverride: true}), nil
	})
	started := make(chan struct{}, 1)
	t.Cleanup(SetTestAcquireModel(func(ctx context.Context, _ provisioning.ModelAcquireOptions) (map[string]any, error) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}))
	res, apiErr := s.StartURLEval(t.Context(), URLEvalRequest{SourceURL: "https://huggingface.co/Qwen/Qwen3-0.6B-GGUF", Mode: "eval", OutName: "dl-cancel"})
	if apiErr != nil {
		t.Fatalf("StartURLEval: %+v", apiErr)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("download did not start")
	}
	if _, apiErr := s.CancelDownload(res.DownloadTask.TaskId); apiErr != nil {
		t.Fatalf("CancelDownload: %+v", apiErr)
	}
	stages := estimateStages(rec.waitStage(t, "cancelled"))
	if slices.Contains(stages, "starting_service") || slices.Contains(stages, "benchmark_started") {
		t.Fatalf("cancelled download must not trigger follow-up: %v", stages)
	}
	if len(s.RunTasks()) != 0 {
		t.Fatalf("no benchmark run expected, got %d", len(s.RunTasks()))
	}
}

func TestResolveURLEvalModelWaitsForStableNameWithDuplicateFilename(t *testing.T) {
	ws := initTestWorkspace(t)
	firstDir := filepath.Join(ws, "models", "qwen3")
	secondDir := filepath.Join(ws, "models", "qwen3-2")
	must(t, os.MkdirAll(firstDir, 0o755))
	mustWriteFile(t, filepath.Join(firstDir, "qwen3.gguf"), buildCoreTestGGUF("qwen3"), 0o600)
	s := newTestService(t, ws)
	pollUntilCond(t, 8*time.Second, func() bool {
		reg := s.Registry()
		_, ok := matchModelAssetPath(reg.Models, firstDir)
		return !reg.Refreshing && ok
	})
	must(t, os.MkdirAll(secondDir, 0o755))
	mustWriteFile(t, filepath.Join(secondDir, "qwen3.gguf"), buildCoreTestGGUF("qwen3"), 0o600)
	s.mu.Lock()
	s.downloads = append(s.downloads, &downloadEntry{Task: DownloadTask{
		Kind: "model", TaskId: "dup-test", State: "done", OutDir: secondDir, OutName: "qwen3-2",
	}})
	s.mu.Unlock()
	transientName, _ := matchModelAssetPath(s.Registry().Models, secondDir)
	name, ok := s.resolveURLEvalModel(t.Context(), secondDir)
	if !ok {
		t.Fatal("resolveURLEvalModel failed to find second duplicate-filename model")
	}
	if transientName != "" && transientName == name {
		t.Fatalf("expected post-refresh stable name distinct from transient download name %q", transientName)
	}
	gotPath, apiErr := s.resourcePath(name, false)
	if apiErr != nil {
		t.Fatalf("resourcePath(%q) failed after refresh: %+v", name, apiErr)
	}
	if !modelPathUnderOutDir(gotPath, secondDir) {
		t.Fatalf("resourcePath(%q) = %q, want under %q", name, gotPath, secondDir)
	}
	if fam, rel, build, ok := pickURLEvalEngineBuild("llama-cpp", CurrentPlatform()); !ok || fam.ID != "llama-cpp" || rel.ID == "" || build.ID == "" {
		t.Fatalf("pickURLEvalEngineBuild(llama-cpp, %s) failed: ok=%v fam=%s rel=%s build=%s", CurrentPlatform(), ok, fam.ID, rel.ID, build.ID)
	}
}
