package core

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"inferyard/internal/catalog"
	"inferyard/internal/modelguard"
	"inferyard/internal/preparation"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/inferyard"
)

func TestStartURLEvalBlocksWontFitBeforeDownloadAndAllowsOverrideOrDownloadOnly(t *testing.T) {
	s := newTestService(t, initTestWorkspace(t))
	s.withLock(func() {
		s.deviceGeneration++
		s.device.Snapshot = testMacSnapshotGB(16, 12)
	})
	t.Cleanup(SetTestLocalDiskFreeBytes(func(string) *int64 { return ptr(int64(500 * catalog.GiB)) }))

	acquireCalls := 0
	t.Cleanup(SetTestAcquireModel(func(_ context.Context, opts provisioning.ModelAcquireOptions) (map[string]any, error) {
		acquireCalls++
		must(t, os.MkdirAll(opts.OutDir, 0o755))
		mustWriteFile(t, filepath.Join(opts.OutDir, "huge.gguf"), []byte("GGUF"), 0o600)
		return map[string]any{"bytes": int64(4), "sha256": strings.Repeat("a", 64)}, nil
	}))

	stubURLEvalInspect(t, func(provisioning.ModelInspectOptions) (inferyard.ModelInspectResult, error) {
		ins := testInspectResult(modelguard.Report{Verdict: modelguard.VerdictPass, CanOverride: true})
		ins.RecommendedVariant = "q8-huge"
		ins.Variants = []inferyard.ModelInspectVariant{
			{
				ID: "q8-huge", Label: "Q8_0", Quantization: "Q8_0", Kind: "gguf", Filename: "huge.gguf", Path: "huge.gguf",
				PinnedURL: testURLEvalPinnedURL(), Bytes: 40 * catalog.GiB, DiskOK: true, Recommended: true, Fit: "wont_fit", EngineFamily: "llama-cpp",
			},
			{
				ID: "q4-small", Label: "Q4_K_M", Quantization: "Q4_K_M", Kind: "gguf", Filename: "small.gguf", Path: "small.gguf",
				PinnedURL: testURLEvalPinnedURL(), Bytes: 4 * catalog.GiB, DiskOK: true, Fit: "optimal", EngineFamily: "llama-cpp",
			},
		}
		return ins, nil
	})

	_, apiErr := s.StartURLEval(t.Context(), URLEvalRequest{
		SourceURL: "https://huggingface.co/Qwen/Qwen3-0.6B-GGUF", Mode: "eval",
	})
	if apiErr == nil || apiErr.Code != "insufficient_memory" {
		t.Fatalf("expected insufficient_memory before download, got %+v", apiErr)
	}
	if acquireCalls != 0 {
		t.Fatalf("blocked wont_fit eval must not start download, acquireCalls=%d", acquireCalls)
	}
	if apiErr.Details["estimated_gb"] == nil || apiErr.Details["cap_gb"] == nil || apiErr.Details["alternatives"] == nil {
		t.Fatalf("expected estimated_gb, cap_gb, alternatives in details, got %+v", apiErr.Details)
	}

	dlRes, dlErr := s.StartURLEval(t.Context(), URLEvalRequest{
		SourceURL: "https://huggingface.co/Qwen/Qwen3-0.6B-GGUF", Mode: "download", OutName: "dl-only-huge",
	})
	if dlErr != nil {
		t.Fatalf("mode=download must allow weights-only download even if memory wont_fit, got %+v", dlErr)
	}
	if final := waitDownloadDone(t, s, dlRes.DownloadTask.TaskId); final.State != "done" {
		t.Fatalf("download-only state = %s, want done", final.State)
	}

	ovRes, ovErr := s.StartURLEval(t.Context(), URLEvalRequest{
		SourceURL: "https://huggingface.co/Qwen/Qwen3-0.6B-GGUF", Mode: "eval", Engine: "missing-engine",
		OutName: "eval-override-huge", ForceMemoryOverride: true,
	})
	if ovErr != nil {
		t.Fatalf("ForceMemoryOverride=true must bypass memory soft block, got %+v", ovErr)
	}
	pollUntilCond(t, 8*time.Second, func() bool {
		job, ok := s.URLEvalJob(ovRes.DownloadTask.TaskId)
		return ok && job.Stage == "failed" && job.MemoryOverride
	})
	jobs := s.URLEvalJobs()
	if len(jobs) == 0 || jobs[0].TaskID != ovRes.DownloadTask.TaskId || !jobs[0].MemoryOverride {
		t.Fatalf("expected persisted URLEvalJob with MemoryOverride=true, got %+v", jobs)
	}
	s.DismissURLEvalJob(ovRes.DownloadTask.TaskId)
	if _, ok := s.URLEvalJob(ovRes.DownloadTask.TaskId); ok {
		t.Fatal("expected DismissURLEvalJob to remove job")
	}
}

func TestURLEvalLocalRunAutoAdjustsContextAndTracksJobState(t *testing.T) {
	ws, s := setupHelperLlamaWorkspace(t)
	bin, err := os.Executable()
	must(t, err)
	var seenPrepCtx int
	t.Cleanup(SetTestPrepareServePlan(func(_ context.Context, opts preparation.ServePrepareOptions) (preparation.ServePlan, error) {
		seenPrepCtx = opts.ContextSize
		p := freePort(t)
		if opts.Port != nil && *opts.Port > 0 {
			p = *opts.Port
		}
		must(t, os.MkdirAll(opts.OutDir, 0o755))
		portStr := strconv.Itoa(p)
		return preparation.ServePlan{
			SchemaVersion:    preparation.SchemaVersion,
			Argv:             []string{bin, "--host", "127.0.0.1", "--port", portStr},
			Endpoint:         "http://127.0.0.1:" + portStr,
			WorkingDirectory: opts.OutDir,
			Environment:      map[string]string{},
			Family:           "llama-cpp",
			Adapter:          "prism_llama_server_v1",
			Local:            true,
			ModelPath:        opts.ModelPath,
			ModelKind:        "gguf",
			ContextSize:      int64(opts.ContextSize),
		}, nil
	}))

	capAt := now()
	freeBytes := int64(72) * catalog.GiB / 10
	t.Cleanup(SetTestHostAvailableMemoryBytes(func() (int64, bool) { return freeBytes, true }))

	modelDir := filepath.Join(ws, "models", "auto-ctx-model")
	modelPath := filepath.Join(modelDir, "qwen3-8b.gguf")
	mustWriteFile(t, modelPath, buildCoreTestGGUF("qwen3"), 0o600)

	s.withLock(func() {
		s.deviceGeneration++
		s.assetsGen++
		s.device.Snapshot = testMacSnapshotGB(16, 7.2)
		s.device.CapturedAt = &capAt
		s.assets.Parsed = &inferyard.AssetScan{
			Models: []inferyard.ScannedModel{{
				Path: modelPath, Name: "qwen3-8b.gguf", Format: "gguf",
				SizeBytes: ptr(int64(5 * catalog.GiB)), ContextLength: ptr(int64(65536)),
				BlockCount: ptr(int64(32)), HeadCountKV: ptr(int64(8)), HeadDim: ptr(int64(128)), Available: true,
			}},
		}
	})

	engName := s.Registry().Engines[0].Name
	effCtx, adjusted, memErr := s.adjustLocalURLEvalRunContext("qwen3-8b.gguf", engName, 65536, false)
	if memErr != nil {
		t.Fatalf("expected auto context step-down to succeed, got err=%+v", memErr)
	}
	if adjusted <= 0 || effCtx >= 65536 || int64(adjusted) != effCtx {
		t.Fatalf("expected context stepped down below 65536, got effCtx=%d adjusted=%d", effCtx, adjusted)
	}

	if st, startErr := s.StartTargetService(t.Context(), LocalNodeID, StandaloneStartRequest{
		Model: "qwen3-8b.gguf", Engine: engName, ContextSize: effCtx,
	}); startErr != nil {
		t.Fatalf("StartTargetService with stepped-down context failed: %+v", startErr)
	} else if st.ServiceID != "" {
		t.Cleanup(func() { _ = s.StopTargetServiceAndWait(context.Background(), LocalNodeID, st.ServiceID) })
	}
	if seenPrepCtx != int(effCtx) {
		t.Fatalf("expected PrepareServePlan ContextSize=%d, got %d", effCtx, seenPrepCtx)
	}

	s.withLock(func() {
		s.deviceGeneration++
		s.device.Snapshot = testMacSnapshotGB(16, 1.0)
	})
	_, _, failErr := s.adjustLocalURLEvalRunContext("qwen3-8b.gguf", engName, 8192, false)
	if failErr == nil || failErr.Code != "insufficient_memory" || failErr.Details["model"] != "qwen3-8b.gguf" || failErr.Details["engine"] != engName {
		t.Fatalf("expected insufficient_memory with model/engine when min context still exceeds live budget, got %+v", failErr)
	}

	s.publishURLEvalState(LocalNodeID, "job-run-1", "downloading", modelDir, nil, map[string]any{"mode": "run", "model": "qwen3-8b.gguf", "context_size": int64(65536)})
	s.publishURLEvalState(LocalNodeID, "job-run-1", "starting_service", modelDir, nil, map[string]any{"engine": engName, "context_size": effCtx, "auto_adjusted_context": adjusted})
	s.publishURLEvalState(LocalNodeID, "job-run-1", "done", modelDir, nil, nil)
	got, ok := s.URLEvalJob("job-run-1")
	if !ok || got.Stage != "done" || got.AutoAdjustedContext != adjusted || got.ContextSize != effCtx || got.Model != "qwen3-8b.gguf" || got.Engine != engName {
		t.Fatalf("persisted URLEvalJob mismatch: ok=%v job=%+v", ok, got)
	}
}

func TestLocalModelDownloadDiskPreflightRejectsBeforeWrite(t *testing.T) {
	ws := initTestWorkspace(t)
	s := newTestService(t, ws)
	t.Cleanup(SetTestLocalDiskFreeBytes(func(string) *int64 { return ptr(int64(2 * catalog.GiB)) }))

	acquireCalls := 0
	t.Cleanup(SetTestAcquireModel(func(context.Context, provisioning.ModelAcquireOptions) (map[string]any, error) {
		acquireCalls++
		return nil, nil
	}))

	src := "https://huggingface.co/Qwen/Qwen3-0.6B-GGUF/blob/" + testURLEvalRevision + "/big.gguf"
	_, apiErr := s.CreateModelDownload(CreateDownloadRequest{
		SourceUrl: src, OutName: "too-big-disk", TotalBytes: 10 * catalog.GiB,
	}, "")
	if apiErr == nil || apiErr.Code != "insufficient_disk_space" {
		t.Fatalf("expected insufficient_disk_space, got %+v", apiErr)
	}
	if acquireCalls != 0 || len(s.Downloads()) != 0 {
		t.Fatalf("disk preflight rejection must not start download or create task: calls=%d tasks=%d", acquireCalls, len(s.Downloads()))
	}
	if _, statErr := os.Stat(filepath.Join(ws, "models", "too-big-disk")); !os.IsNotExist(statErr) {
		t.Fatalf("disk preflight rejection must not create output directory, statErr=%v", statErr)
	}

	t.Cleanup(SetTestResolveModelURL(func(context.Context, provisioning.ModelResolveOptions) (provisioning.ModelResolve, error) {
		pinned := testURLEvalPinnedURL()
		return provisioning.ModelResolve{
			Definition: provisioning.ModelResolveDefinition, Kind: "gguf", Platform: "huggingface", Repository: "Qwen/Qwen3-0.6B-GGUF",
			Revision: testURLEvalRevision, Path: "qwen3.gguf", PinnedURL: pinned,
			DownloadURL: "https://huggingface.co/Qwen/Qwen3-0.6B-GGUF/resolve/" + testURLEvalRevision + "/qwen3.gguf",
			Filename:    "qwen3.gguf", Bytes: ptr(int64(10 * catalog.GiB)),
		}, nil
	}))
	_, resErr := s.CreateOrResolveModelDownload(t.Context(), CreateDownloadRequest{SourceUrl: "https://huggingface.co/Qwen/Qwen3-0.6B-GGUF/blob/main/qwen3.gguf", OutName: "resolved-big"}, "")
	if resErr == nil || resErr.Code != "insufficient_disk_space" || len(s.Downloads()) != 0 {
		t.Fatalf("CreateOrResolveModelDownload must reject insufficient disk before task creation, err=%+v tasks=%d", resErr, len(s.Downloads()))
	}
}

func TestLocalURLEvalRunTracksServiceReadinessAndOOMExit(t *testing.T) {
	runCase := func(t *testing.T, crashOOM bool) {
		t.Helper()
		_, s := setupHelperLlamaWorkspace(t)
		t.Cleanup(func() { _ = s.StopActiveServicesAndWait(context.Background()) })
		t.Cleanup(SetTestLocalDiskFreeBytes(func(string) *int64 { return ptr(int64(500 * catalog.GiB)) }))
		t.Cleanup(SetTestHostAvailableMemoryBytes(func() (int64, bool) { return int64(32 * catalog.GiB), true }))
		s.withLock(func() {
			s.deviceGeneration++
			s.device.Snapshot = testMacSnapshotGB(64, 48)
		})
		bin, err := os.Executable()
		must(t, err)
		t.Cleanup(SetTestPrepareServePlan(func(_ context.Context, opts preparation.ServePrepareOptions) (preparation.ServePlan, error) {
			p := freePort(t)
			if opts.Port != nil && *opts.Port > 0 {
				p = *opts.Port
			}
			must(t, os.MkdirAll(opts.OutDir, 0o755))
			portStr := strconv.Itoa(p)
			env := map[string]string{"ENGINE_HELPER": "1"}
			if crashOOM {
				env["ENGINE_HELPER_EXIT"] = "1"
				env["ENGINE_HELPER_CRASH_LOG"] = "CUDA out of memory. Tried to allocate 8.00 GiB\n"
			}
			return preparation.ServePlan{
				SchemaVersion:    preparation.SchemaVersion,
				Argv:             []string{bin, "--host", "127.0.0.1", "--port", portStr},
				Endpoint:         "http://127.0.0.1:" + portStr,
				WorkingDirectory: opts.OutDir,
				Environment:      env,
				Family:           "llama-cpp",
				Adapter:          "prism_llama_server_v1",
				Local:            true,
				ModelPath:        opts.ModelPath,
				ModelKind:        "gguf",
				ContextSize:      int64(opts.ContextSize),
			}, nil
		}))
		stubURLEvalInspect(t, func(provisioning.ModelInspectOptions) (inferyard.ModelInspectResult, error) {
			return testInspectResult(modelguard.Report{Verdict: modelguard.VerdictPass, CanOverride: true}), nil
		})
		t.Cleanup(SetTestAcquireModel(func(_ context.Context, opts provisioning.ModelAcquireOptions) (map[string]any, error) {
			must(t, os.MkdirAll(opts.OutDir, 0o755))
			data := buildCoreTestGGUF("qwen3")
			mustWriteFile(t, filepath.Join(opts.OutDir, "qwen3.gguf"), data, 0o600)
			return map[string]any{"bytes": int64(len(data)), "sha256": strings.Repeat("e", 64)}, nil
		}))

		res, apiErr := s.StartURLEval(t.Context(), URLEvalRequest{
			SourceURL: "https://huggingface.co/Qwen/Qwen3-0.6B-GGUF", Mode: "run", OutName: "local-run-track",
		})
		if apiErr != nil {
			t.Fatalf("StartURLEval: %+v", apiErr)
		}
		id := res.DownloadTask.TaskId
		pollUntilCond(t, 10*time.Second, func() bool {
			j, ok := s.URLEvalJob(id)
			return ok && isTerminalURLEvalStage(j.Stage)
		})
		j, _ := s.URLEvalJob(id)
		if crashOOM {
			if j.Stage != "failed" || j.ServiceID == "" || j.Error == nil || j.Error.Code != "engine_oom" || j.Error.Details["exit_hint"] != ExitHintOOM {
				t.Fatalf("expected failed engine_oom job with service_id and exit_hint, got job=%+v err=%+v", j, j.Error)
			}
			return
		}
		if j.Stage != "done" || j.ServiceID == "" || j.Error != nil {
			t.Fatalf("expected done job after local service ready, got job=%+v err=%+v", j, j.Error)
		}
	}

	t.Run("oom_before_ready", func(t *testing.T) { runCase(t, true) })
	t.Run("ready_marks_done", func(t *testing.T) { runCase(t, false) })
}
