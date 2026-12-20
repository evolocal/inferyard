package core

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"inferyard/internal/provisioning"
	"inferyard/studio/internal/inferyard"
)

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
