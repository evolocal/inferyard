package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"inferyard/internal/enginecatalog"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/inferyard"
)

func TestStrataSetupUsesPromotedReleaseDefaults(t *testing.T) {
	_, embedded := enginecatalog.Embedded().MustTrack("strata")
	const promoted = "v9.2.40"
	platform := CurrentPlatform()
	build, ok := embedded.FindBuild(platform, "")
	if !ok {
		t.Skipf("Strata build unavailable for %s", platform)
	}
	original, ok := build.PrimaryArtifact()
	if !ok {
		t.Fatal("missing embedded Strata archive")
	}
	wantURL := strings.Replace(original.URL, "/"+embedded.Version+"/", "/"+promoted+"/", 1)
	wantSHA := strings.Repeat("e", 64)
	raw := mutateEmbeddedVerifiedJSON(t, func(doc map[string]any) {
		setReleaseField(t, doc, "strata", "strata", func(rel map[string]any) {
			rel["version"] = promoted
			for _, value := range rel["builds"].([]any) {
				build := value.(map[string]any)
				if build["platform"] == platform {
					archive := build["artifacts"].([]any)[0].(map[string]any)
					archive["url"], archive["sha256"] = wantURL, wantSHA
				}
			}
		})
	})
	live, err := enginecatalog.Parse(raw)
	must(t, err)
	enginecatalog.SetLive(live)
	t.Cleanup(func() { enginecatalog.SetLive(nil) })

	captured := make(chan provisioning.StrataPrepareOptions, 1)
	t.Cleanup(swapHook(&prepareStrata, func(_ context.Context, opts provisioning.StrataPrepareOptions) (map[string]any, error) {
		captured <- opts
		return nil, errors.New("stop after capturing Strata options")
	}))
	s := newTestService(t, initTestWorkspace(t))
	if _, apiErr := s.CreateStrataSetup(StrataSetupRequest{}, nil); apiErr != nil {
		t.Fatalf("CreateStrataSetup: %+v", apiErr)
	}
	select {
	case got := <-captured:
		if got.TerminalSource != wantURL || got.ExpectedSHA256 != wantSHA || got.ReleaseVersion != promoted {
			t.Fatalf("installer received %q, %q, %q; want %q, %q, %q", got.TerminalSource, got.ExpectedSHA256, got.ReleaseVersion, wantURL, wantSHA, promoted)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("installer did not receive Strata options")
	}
}

func TestDownloadURLValidationAndProgressMerging(t *testing.T) {
	rev := strings.Repeat("a", 40)
	goodFile := "https://huggingface.co/Qwen/Qwen3-0.6B-GGUF/blob/" + rev + "/qwen3.gguf"
	goodDir := "https://huggingface.co/mlx-community/Qwen3-4B-4bit/tree/" + rev
	if !validSource(goodFile) || validSource(goodDir) || !validDirectorySource(goodDir) || PinnedSourceRevision(goodFile) != rev {
		t.Fatal("pinned source validation mismatch")
	}
	if validSource("https://evil.example/a/b/blob/"+rev+"/m.gguf") || validSource("https://huggingface.co/a/b/blob/"+rev+"/../m.gguf") {
		t.Fatal("unsafe source URL should be rejected")
	}
	if !IsResolvableModelURL("https://huggingface.co/Qwen/Qwen3-0.6B-GGUF/resolve/main/qwen3.gguf?download=true") ||
		!IsResolvableModelURL("https://modelscope.cn/models/Qwen/Qwen3/tree/master") ||
		IsResolvableModelURL("https://huggingface.co/Qwen/Qwen3/blob/main/file.txt") {
		t.Fatal("IsResolvableModelURL mismatch")
	}
	if !ValidateDownloadProxy("http://127.0.0.1:7890") || ValidateDownloadProxy("http://user:pass@127.0.0.1:7890") {
		t.Fatal("proxy validation mismatch")
	}
	if got := SuggestDownloadSlug("engine", "https://github.com/ggml-org/llama.cpp/releases/download/b12973/llama-b12973-bin-macos-arm64.tar.gz"); got != "llama-b12973" {
		t.Fatalf("unexpected engine slug: %q", got)
	}

	// Multi-phase progress monotonicity.
	task := DownloadTask{Kind: "polystrata", State: "downloading", Stage: "preflight", Step: ptr(1), StepTotal: ptr(4)}
	advanceDownloadProgress(&task, task)
	first := *task.OverallPercent
	prev := task
	task.Stage, task.Step, task.Percent = "setup_engine", ptr(3), ptr(50.0)
	advanceDownloadProgress(&task, prev)
	if task.OverallPercent == nil || *task.OverallPercent <= first {
		t.Fatalf("expected monotonic overall progress > %.2f, got %v", first, task.OverallPercent)
	}
}

func TestModelDownloadLifecycleRetryAndHFMirrorProbe(t *testing.T) {
	ws := initTestWorkspace(t)
	s := newTestService(t, ws)

	// Stub HF mirror probe.
	t.Cleanup(SetTestProbeHFMirror(func(_ context.Context, opts provisioning.HFMirrorProbeOptions) provisioning.HFMirrorProbeResult {
		return provisioning.HFMirrorProbeResult{Endpoint: opts.Endpoint, Status: "ok", HTTPStatus: 200}
	}))
	probe, apiErr := s.ProbeHFMirror(t.Context())
	if apiErr != nil || probe.Status != "ok" || probe.EffectiveHFEndpoint != HFMirrorEndpoint {
		t.Fatalf("unexpected HF mirror probe: %+v err=%+v", probe, apiErr)
	}

	// Stub AcquireModel: first fail, then succeed on RetryDownload.
	attempts := 0
	t.Cleanup(SetTestAcquireModel(func(_ context.Context, opts provisioning.ModelAcquireOptions) (map[string]any, error) {
		attempts++
		if attempts == 1 {
			return nil, &provisioning.PreparationError{Code: 4, Reason: "download_failed"}
		}
		mustWriteFile(t, filepath.Join(opts.OutDir, "qwen3.gguf"), []byte("GGUF"), 0o600)
		return map[string]any{"bytes": int64(4), "sha256": strings.Repeat("b", 64)}, nil
	}))
	src := "https://huggingface.co/Qwen/Qwen3-0.6B-GGUF/blob/" + strings.Repeat("c", 40) + "/qwen3.gguf"
	task, apiErr := s.CreateModelDownload(CreateDownloadRequest{SourceUrl: src, OutName: "qwen3-test"}, "")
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
}

func TestAssetDeleteSafetyAndPolystrataGuards(t *testing.T) {
	ws := initTestWorkspace(t)
	modelsDir := filepath.Join(ws, "models")

	// Symlink inside tree must fail safety verification.
	unsafeDir := filepath.Join(modelsDir, "unsafe-dir")
	mustWriteFile(t, filepath.Join(unsafeDir, "model.gguf"), []byte("x"), 0o600)
	outside := filepath.Join(t.TempDir(), "secret.txt")
	mustWriteFile(t, outside, []byte("secret"), 0o600)
	requireSymlink(t, outside, filepath.Join(unsafeDir, "escape.gguf"))
	if err := verifyAssetTreeSafe(unsafeDir, true); err == nil {
		t.Fatal("expected symlink in asset tree rejected")
	}

	// Sealed evidence marker inside dir must fail safety verification.
	sealedDir := filepath.Join(modelsDir, "sealed-dir")
	mustWriteFile(t, filepath.Join(sealedDir, "manifest.json"), []byte(`{}`), 0o600)
	if err := verifyAssetTreeSafe(sealedDir, true); err == nil {
		t.Fatal("expected sealed evidence marker rejected")
	}

	// Split GGUF shard expansion.
	shardDir := filepath.Join(modelsDir, "split")
	p1 := filepath.Join(shardDir, "m-00001-of-00002.gguf")
	p2 := filepath.Join(shardDir, "m-00002-of-00002.gguf")
	mustWriteFile(t, p1, []byte("1111"), 0o600)
	mustWriteFile(t, p2, []byte("2222"), 0o600)
	shards, ok := expandSplitGGUFShardsMode(p1, true)
	if !ok || len(shards) != 2 {
		t.Fatalf("expected 2 shards, got ok=%v len=%d", ok, len(shards))
	}

	// Managed model inspect & delete removes file cleanly.
	s := newTestService(t, ws)
	// Wait for the initial background refresh spawned by New() to settle before
	// seeding the synthetic asset scan so it cannot overwrite s.assets.Parsed.
	pollUntilCond(t, 5*time.Second, func() bool { return !s.Assets().AssetsRefreshing })
	ggufDir := filepath.Join(modelsDir, "clean-model")
	ggufPath := filepath.Join(ggufDir, "tiny.gguf")
	mustWriteFile(t, ggufPath, []byte("GGUFDATA"), 0o600)
	s.mu.Lock()
	s.assets.Parsed = &inferyard.AssetScan{
		Models: []inferyard.ScannedModel{{
			Path: ggufPath, Name: "tiny", Format: "gguf", SizeBytes: ptr(int64(8)), Available: true,
		}},
	}
	s.mu.Unlock()
	reg := s.Registry()
	if len(reg.Models) != 1 || !reg.Models[0].Deletable {
		t.Fatalf("expected 1 deletable model in registry, got %+v", reg.Models)
	}
	preview, apiErr := s.InspectDeleteAsset("model", reg.Models[0].Name)
	if apiErr != nil || preview.TargetPath == "" || preview.ReclaimableBytes == nil || *preview.ReclaimableBytes <= 0 {
		t.Fatalf("InspectDeleteAsset: %+v err=%+v", preview, apiErr)
	}
	if apiErr := s.DeleteManagedAssetVerified("model", reg.Models[0].Name, preview.TargetPath, preview.Fingerprint); apiErr != nil {
		t.Fatalf("DeleteManagedAssetVerified: %+v", apiErr)
	}
	if _, err := os.Stat(ggufPath); !os.IsNotExist(err) {
		t.Fatalf("expected deleted model gone, stat err=%v", err)
	}

	// PolyStrata/Strata prebuilt asset matching.
	if _, ok := defaultPolystrataPrebuilt("darwin/arm64"); !ok {
		t.Fatal("expected darwin/arm64 polystrata prebuilt")
	}
	if _, ok := strataTerminalArtifact("linux/amd64"); !ok {
		t.Fatal("expected linux/amd64 strata terminal artifact")
	}
}

func TestStrataSetupRetryReusesOutDirWithoutSuffixAccumulation(t *testing.T) {
	ws := initTestWorkspace(t)
	s := newTestService(t, ws)

	req := StrataSetupRequest{
		DisplayVersion: "v0.2.26",
		TerminalURL:    "https://github.com/Niko1221/Strata/releases/download/v0.2.26/strata-control-0.1.74-macos-arm64.tar.gz",
		TerminalSHA256: strings.Repeat("d", 64),
		FeedURL:        "https://github.com/Niko1221/Strata/releases/download/v0.2.26",
	}

	var calls []provisioning.StrataPrepareOptions
	t.Cleanup(swapHook(&prepareStrata, func(_ context.Context, opts provisioning.StrataPrepareOptions) (map[string]any, error) {
		calls = append(calls, opts)
		switch len(calls) {
		case 1:
			// Simulate feed anti-replay failure during runtime stage (no leftover empty dir).
			return nil, provisioning.NewPrepError("strata_feed_replayed", 2, provisioning.FailureDetails("downloading_runtime", "strata_feed_replayed"))
		case 2:
			// Simulate runtime staged & receipt written, then engine component failure.
			mustWriteFile(t, filepath.Join(opts.OutDir, "terminal", "0.1.74", "serve", "server.py"), []byte("# serve"), 0o644)
			receipt := `{"definition":"strata-runtime.v1","source":"` + req.TerminalURL + `","archive_sha256":"` + req.TerminalSHA256 + `","feed":"` + req.FeedURL + `","release_version":"v0.2.26","terminal_version":"0.1.74"}`
			mustWriteFile(t, filepath.Join(opts.OutDir, ".inferyard-runtime.json"), []byte(receipt), 0o600)
			return nil, provisioning.NewPrepError("strata_engine_install_failed", 2, provisioning.FailureDetails("setup_engine", "strata_engine_install_failed"))
		default:
			return nil, provisioning.NewPrepError("strata_engine_install_failed", 2, provisioning.FailureDetails("setup_engine", "strata_engine_install_failed"))
		}
	}))

	waitFailed := func(taskID string) DownloadTask {
		t.Helper()
		var got DownloadTask
		pollUntilCond(t, 5*time.Second, func() bool {
			for _, d := range s.Downloads() {
				if d.TaskId == taskID && d.State == "failed" {
					got = d
					return true
				}
			}
			return false
		})
		return got
	}

	t1, apiErr := s.CreateStrataSetup(req, nil)
	if apiErr != nil {
		t.Fatalf("CreateStrataSetup: %+v", apiErr)
	}
	f1 := waitFailed(t1.TaskId)
	if f1.OutName != "strata-v0.2.26" || f1.Error == nil || len(f1.Error.Limitations) == 0 || f1.Error.Limitations[0] != "strata_feed_replayed" || f1.Error.Details["failure_stage"] != "downloading_runtime" {
		t.Fatalf("unexpected first failure: %+v err=%+v", f1, f1.Error)
	}

	// Retry 1: directory was cleaned up -> must reuse strata-v0.2.26 (no -2).
	t2, apiErr := s.RetryDownload(t1.TaskId)
	if apiErr != nil {
		t.Fatalf("RetryDownload #1: %+v", apiErr)
	}
	f2 := waitFailed(t2.TaskId)
	if f2.OutName != "strata-v0.2.26" || f2.OutDir != f1.OutDir {
		t.Fatalf("expected retry #1 to reuse %s (%s), got %s (%s)", f1.OutName, f1.OutDir, f2.OutName, f2.OutDir)
	}

	// Retry 2: runtime receipt + terminal staged from attempt #2 -> must still reuse strata-v0.2.26 with Resume=true (no -2/-3).
	t3, apiErr := s.RetryDownload(t2.TaskId)
	if apiErr != nil {
		t.Fatalf("RetryDownload #2: %+v", apiErr)
	}
	f3 := waitFailed(t3.TaskId)
	if f3.OutName != "strata-v0.2.26" || f3.OutDir != f1.OutDir {
		t.Fatalf("expected retry #2 to reuse %s (%s), got %s (%s)", f1.OutName, f1.OutDir, f3.OutName, f3.OutDir)
	}
	if len(calls) != 3 || !calls[1].Resume || !calls[2].Resume {
		t.Fatalf("expected 3 prepareStrata calls with Resume=true on retries, got %+v", calls)
	}
}
