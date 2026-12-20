package pages

import (
	"context"
	"encoding/json"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
	"pgregory.net/rapid"
)

// INF-696-studio-pages-02: download completion routing never clobbers active run selection or remote view.
func TestPropCompletionRoutingNeverClobbersActiveRunOrRemoteView(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		initEng := rapid.SampledFrom([]string{"llama-cpp", "mlx-lm", "vllm"}).Draw(rt, "initEng")
		initMod := rapid.SampledFrom([]string{"qwen3-8b", "gemma-3", "deepseek-r1"}).Draw(rt, "initMod")
		dlKind := rapid.SampledFrom([]string{"model", "engine", "polystrata"}).Draw(rt, "dlKind")
		selKind := rapid.SampledFrom([]taskSelectionKind{taskSelectionKindEngine, taskSelectionKindModel}).Draw(rt, "selKind")
		isRunning := rapid.Bool().Draw(rt, "isRunning")
		isRoundActive := rapid.Bool().Draw(rt, "isRoundActive")
		isRemote := rapid.Bool().Draw(rt, "isRemote")

		s := readyState("models")
		s.engine, s.model = initEng, initMod
		if isRunning {
			s.tasks = []core.RunTask{{TaskId: "run-active", State: "running"}}
		}
		if isRoundActive {
			s.engineState = core.EngineState{State: "starting"}
		}
		if isRemote {
			s.nodes.activeID = "node-remote"
			s.nodes.snapshots = []core.NodeSnapshot{{Record: core.NodeRecord{NodeID: "node-remote"}, Online: true}}
		}
		task := core.DownloadTask{TaskId: "dl-1", Kind: dlKind, OutName: "new-item"}
		s.pendingTaskSelection = &pendingTaskBenchmarkSelection{
			task: task, kind: selKind, initialEngine: initEng, initialModel: initMod,
		}

		// When running() != nil: applyTaskBenchmarkSelection and applyPendingTaskBenchmarkSelection return false without modifying engine/model.
		if isRunning {
			if applied, done := s.applyTaskBenchmarkSelection(task, selKind); applied || done {
				rt.Fatalf("applyTaskBenchmarkSelection applied=%v done=%v during active run", applied, done)
			}
			if s.applyPendingTaskBenchmarkSelection(initEng, initMod, "", "") {
				rt.Fatalf("applyPendingTaskBenchmarkSelection returned true during active run")
			}
			if s.engine != initEng || s.model != initMod {
				rt.Fatalf("active run selection clobbered: (%q,%q) want (%q,%q)", s.engine, s.model, initEng, initMod)
			}
		}

		// When remoteView() == true: applyPendingTaskBenchmarkSelection returns false without modifying engine/model.
		if isRemote {
			if s.applyPendingTaskBenchmarkSelection(initEng, initMod, "", "") {
				rt.Fatalf("applyPendingTaskBenchmarkSelection returned true in remoteView")
			}
			if s.engine != initEng || s.model != initMod {
				rt.Fatalf("remoteView selection clobbered: (%q,%q) want (%q,%q)", s.engine, s.model, initEng, initMod)
			}
		}

		// openLocalBenchmarkForTask during active run or roundWorkActive navigates to benchmarks tasks without resetting selection.
		if isRunning || isRoundActive {
			s.selected = "models"
			s.benchmarksTab = benchmarksTabHistory
			s.openLocalBenchmarkForTask(task, selKind)
			if s.engine != initEng || s.model != initMod {
				rt.Fatalf("openLocalBenchmarkForTask clobbered selection during active work: (%q,%q)", s.engine, s.model)
			}
			if canonicalPageID(s.selected) != "benchmarks" || s.benchmarksTab != benchmarksTabTasks {
				rt.Fatalf("openLocalBenchmarkForTask did not navigate to benchmarks/tasks: page=%q tab=%d", s.selected, s.benchmarksTab)
			}
		}
	})
}

// INF-696-studio-pages-04: paired engine+model downloads abort model download whenever engine step fails.
func TestPropPairedDownloadAbortsModelWhenEngineFails(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		engFails := rapid.Bool().Draw(rt, "engFails")
		errCode := rapid.SampledFrom([]string{"disk_full", "network_error", "checksum_mismatch", "cli_blocked"}).Draw(rt, "errCode")
		modelURL := rapid.SampledFrom([]string{"", "https://example.com/m.gguf"}).Draw(rt, "modelURL")
		acqMode := rapid.SampledFrom([]core.EngineAcquireMode{core.EngineAcquireDirect, core.EngineAcquireManagedVenv}).Draw(rt, "acqMode")

		// 1. runStarterManagedVenvBundle (synchronous).
		s1 := readyState("models")
		var modelCalls1 atomic.Int32
		s1.ensureDownloadsUI().execHooks = &modelDownloadExecHooks{
			createManagedEngine: func(_ context.Context, _ core.ManagedEngineInstallRequest) (core.DownloadTask, *core.ApiError) {
				if engFails {
					return core.DownloadTask{}, core.Err(errCode)
				}
				return core.DownloadTask{TaskId: "eng-1"}, nil
			},
			createModelDownload: func(_ context.Context, _ core.CreateDownloadRequest, _ string) (core.DownloadTask, *core.ApiError) {
				modelCalls1.Add(1)
				return core.DownloadTask{TaskId: "mod-1"}, nil
			},
		}
		_, gotErr := s1.runStarterManagedVenvBundle("", &core.ManagedEngineInstallRequest{Family: "mlx-lm"}, modelURL)
		if engFails {
			if modelCalls1.Load() != 0 {
				rt.Fatalf("runStarterManagedVenvBundle called model download %d times after engine failure", modelCalls1.Load())
			}
			if gotErr == nil || gotErr.Code != errCode {
				rt.Fatalf("expected engine error %q, got %+v", errCode, gotErr)
			}
		} else {
			wantModelCalls := int32(0)
			if modelURL != "" {
				wantModelCalls = 1
			}
			if modelCalls1.Load() != wantModelCalls || gotErr != nil {
				rt.Fatalf("engine succeeded: modelCalls=%d want=%d err=%+v", modelCalls1.Load(), wantModelCalls, gotErr)
			}
		}

		// 2. executeLocalModelDownload (async workDownload).
		s2 := readyState("models")
		s2.ctx = context.Background()
		updates2 := make(chan func(), 8)
		s2.updateWindow = func(fn func()) { updates2 <- fn }
		var modelCalls2 atomic.Int32
		s2.ensureDownloadsUI().execHooks = &modelDownloadExecHooks{
			createEngineDownload: func(_, _ string) (core.DownloadTask, *core.ApiError) {
				if engFails {
					return core.DownloadTask{}, core.Err(errCode)
				}
				return core.DownloadTask{TaskId: "e-2"}, nil
			},
			createManagedEngine: func(_ context.Context, _ core.ManagedEngineInstallRequest) (core.DownloadTask, *core.ApiError) {
				if engFails {
					return core.DownloadTask{}, core.Err(errCode)
				}
				return core.DownloadTask{TaskId: "e-2"}, nil
			},
			createModelDownload: func(_ context.Context, _ core.CreateDownloadRequest, _ string) (core.DownloadTask, *core.ApiError) {
				modelCalls2.Add(1)
				return core.DownloadTask{TaskId: "m-2"}, nil
			},
		}
		plan := modelDownloadPlan{
			Kind:   modelDownloadInstallEngine,
			Family: core.EngineFamilyCatalog{ID: "llama-cpp"},
			Build:  core.EnginePlatformBuild{AcquireMode: acqMode, Artifacts: []core.EngineArtifact{{URL: "https://example.com/eng.tar.gz"}}},
		}
		s2.executeLocalModelDownload(modelDownloadIntent{SourceURL: "https://example.com/model.gguf"}, plan, true)
		for s2.busy {
			select {
			case fn := <-updates2:
				fn()
			case <-time.After(2 * time.Second):
				rt.Fatal("timed out draining executeLocalModelDownload")
			}
		}
		if engFails {
			if modelCalls2.Load() != 0 {
				rt.Fatalf("executeLocalModelDownload called model download %d times after engine error", modelCalls2.Load())
			}
			if s2.failure == nil || s2.failure.Code != errCode {
				rt.Fatalf("expected failure %q, got %+v", errCode, s2.failure)
			}
		} else if modelCalls2.Load() != 1 {
			rt.Fatalf("expected 1 model download when engine succeeded, got %d", modelCalls2.Load())
		}

		// 3. executeRemoteModelDownload (paired remote startDownloadFn).
		s3, updates3 := newRemoteTargetTestState()
		var remoteCalls atomic.Int32
		s3.nodes.startDownloadFn = func(_ context.Context, _ string, req core.NodeDownloadStartRequest) (core.RemoteDownloadTask, *core.ApiError) {
			n := remoteCalls.Add(1)
			if n == 1 && engFails {
				return core.RemoteDownloadTask{}, core.Err(errCode)
			}
			return core.RemoteDownloadTask{TaskID: req.Kind + "-ok", State: "downloading"}, nil
		}
		remoteIntent := modelDownloadIntent{
			Remote:    true,
			Node:      s3.nodes.snapshots[0],
			RemoteReq: core.NodeDownloadStartRequest{Kind: "model", SourceURL: "https://example.com/m.gguf"},
		}
		s3.executeRemoteModelDownload(remoteIntent, plan, true)
		for s3.busy {
			select {
			case fn := <-updates3:
				fn()
			case <-time.After(2 * time.Second):
				rt.Fatal("timed out draining executeRemoteModelDownload")
			}
		}
		if engFails && remoteCalls.Load() != 1 {
			rt.Fatalf("executeRemoteModelDownload invoked startDownloadFn %d times after engine error, want 1", remoteCalls.Load())
		}
		if !engFails && remoteCalls.Load() != 2 {
			rt.Fatalf("executeRemoteModelDownload invoked startDownloadFn %d times on success, want 2", remoteCalls.Load())
		}
	})
}

// INF-696-studio-pages-05: strata downloads check EnginesRoot containment and exclude concurrent polystrata/strata retries.
func TestPropStrataDownloadWorkspaceRootAndRetryExclusion(t *testing.T) {
	wsDir := t.TempDir()
	enginesDir := filepath.Join(wsDir, "engines")
	modelsDir := filepath.Join(wsDir, "models")
	outsideDir := t.TempDir()

	polyClass := []string{"polystrata", "polystrata_model", core.ManagedStrataInstallMode}
	allKinds := []string{"model", "engine", "polystrata", "polystrata_model", core.ManagedStrataInstallMode}

	rapid.Check(t, func(rt *rapid.T) {
		s := readyState("engines")
		s.settings.Effective.WorkspaceRoot = ptr(wsDir)
		s.settings.Effective.ModelsRoot = ptr(modelsDir)

		// 1. Workspace root containment for strata vs engine vs model.
		outChoice := rapid.SampledFrom([]string{
			filepath.Join(enginesDir, "sub"),
			filepath.Join(modelsDir, "sub"),
			filepath.Join(outsideDir, "sub"),
			"relative/dir",
			"",
		}).Draw(rt, "outDir")

		strataTask := core.DownloadTask{TaskId: "t-strata", Kind: core.ManagedStrataInstallMode, OutDir: outChoice}
		gotInWS := s.downloadTaskInCurrentWorkspace(strataTask)
		wantInWS := outChoice == "" || outChoice == filepath.Join(enginesDir, "sub")
		if gotInWS != wantInWS {
			rt.Fatalf("downloadTaskInCurrentWorkspace(strata, %q)=%v want=%v", outChoice, gotInWS, wantInWS)
		}

		// 2. Retry mutual exclusion across {polystrata, polystrata_model, strata}.
		k1 := rapid.SampledFrom(allKinds).Draw(rt, "k1")
		k2 := rapid.SampledFrom(allKinds).Draw(rt, "k2")
		otherState := rapid.SampledFrom([]string{"downloading", "done", "failed", "cancelled"}).Draw(rt, "otherState")
		sameURL := rapid.Bool().Draw(rt, "sameURL")
		url1 := "https://example.com/a"
		url2 := pick(sameURL, url1, "https://example.com/b")

		t1 := core.DownloadTask{TaskId: "dl-1", Kind: k1, SourceUrl: url1, State: "failed"}
		t2 := core.DownloadTask{TaskId: "dl-2", Kind: k2, SourceUrl: url2, State: otherState}
		s.downloads = []core.DownloadTask{t1, t2}

		gotRetryActive := s.downloadRetryActive(t1)
		bothPoly := slices.Contains(polyClass, k1) && slices.Contains(polyClass, k2)
		if otherState == "downloading" && bothPoly && !gotRetryActive {
			rt.Fatalf("downloadRetryActive=false when downloading %q coexists with failed %q", k2, k1)
		}
		if otherState != "downloading" && gotRetryActive {
			rt.Fatalf("downloadRetryActive=true when other task is terminal (%q)", otherState)
		}
	})
}

// INF-SUI1-9e91a8bf-21: isHFOriginHost, effectiveHFMirrorMode, downloadErrorCauseCopy, and directMirror headline/lines.
func TestPropHFMirrorModeClassificationAndErrorGuidanceRouting(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// 1. isHFOriginHost accepts exact/subdomain huggingface.co & hf.co (case-insensitive, optional trailing dot), rejects lookalikes.
		hostCase := rapid.SampledFrom([]struct {
			host string
			want bool
		}{
			{"huggingface.co", true},
			{"HUGGINGFACE.CO.", true},
			{"cdn.huggingface.co", true},
			{"hf.co", true},
			{"xet.hf.co.", true},
			{"evilhuggingface.co", false},
			{"myhf.co", false},
			{"hf-mirror.com", false},
			{"modelscope.cn", false},
			{"", false},
		}).Draw(rt, "hostCase")
		if got := isHFOriginHost(hostCase.host); got != hostCase.want {
			rt.Fatalf("isHFOriginHost(%q)=%v want=%v", hostCase.host, got, hostCase.want)
		}

		// 2. effectiveHFMirrorMode resolution.
		useSetting := rapid.Bool().Draw(rt, "useSetting")
		useEffective := rapid.Bool().Draw(rt, "useEffective")
		source := rapid.SampledFrom([]string{
			"", core.HFEndpointSourceEnv, core.HFEndpointSourceMirrorSetting, core.HFEndpointSourceDefaultMirror,
		}).Draw(rt, "hfSource")
		endpoint := rapid.SampledFrom([]string{
			"", "https://huggingface.co", "https://hf.co", "https://hf-mirror.com", "https://mirror.internal.local:8443", "://bad",
		}).Draw(rt, "endpoint")

		sr := core.SettingsResponse{
			Settings: core.UserSettings{UseHFMirror: ptr(useSetting)},
			Effective: core.EffectiveSettings{
				UseHFMirror:         useEffective,
				HFEndpointSource:    source,
				EffectiveHFEndpoint: endpoint,
			},
		}
		gotMode := effectiveHFMirrorMode(sr)
		switch {
		case useSetting || useEffective || source == core.HFEndpointSourceMirrorSetting || source == core.HFEndpointSourceDefaultMirror:
			if gotMode != hfMirrorBySetting {
				rt.Fatalf("expected hfMirrorBySetting, got %v", gotMode)
			}
		case source == core.HFEndpointSourceEnv && (endpoint == "https://hf-mirror.com" || endpoint == "https://mirror.internal.local:8443"):
			if gotMode != hfMirrorByEnv {
				rt.Fatalf("expected hfMirrorByEnv for %q, got %v", endpoint, gotMode)
			}
		default:
			if gotMode != hfMirrorOff {
				rt.Fatalf("expected hfMirrorOff for source=%q endpoint=%q, got %v", source, endpoint, gotMode)
			}
		}

		// 3. directMirror routes connection_error to downloads.error.connection_error_direct & collectDownloadErrorLines deduplicates.
		directMirror := rapid.Bool().Draw(rt, "directMirror")
		copyText, ok := downloadErrorCauseCopy("connection_error", directMirror)
		if !ok || copyText == "" {
			rt.Fatalf("downloadErrorCauseCopy(connection_error) failed")
		}
		if directMirror && copyText != l10n.TR("downloads.error.connection_error_direct") {
			rt.Fatalf("directMirror=true did not route to direct copy: got %q", copyText)
		}
		e := &core.ApiError{
			Code:        "connection_error",
			Limitations: []string{"connection_error", "insufficient_disk_space", "insufficient_disk_space", ""},
			Details:     map[string]any{"failure_cause": "connection_error"},
		}
		hl, _ := resolveDownloadErrorHeadline(e, nil, nil, "", directMirror)
		lines := collectDownloadErrorLines(e, hl, map[string]bool{}, map[string]bool{}, directMirror)
		seen := map[string]bool{}
		for _, ln := range lines {
			if strings.TrimSpace(ln) == "" {
				rt.Fatalf("empty line returned by collectDownloadErrorLines")
			}
			if seen[ln] {
				rt.Fatalf("duplicate line %q in %v", ln, lines)
			}
			seen[ln] = true
		}
	})
}

// INF-SUI1-c8c1e1c3-34: isHuggingFaceOnlyCatalogEntry, buildPreflightBlockerIndex, and preflight cli_blocked headline routing.
func TestPropHFOnlyEntryDetectionAndPreflightBlockerDedup(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		kind := rapid.SampledFrom([]core.CatalogKind{core.CatalogModel, core.CatalogEngine}).Draw(rt, "kind")
		format := rapid.SampledFrom([]string{"gguf", "directory", "strata_pack"}).Draw(rt, "format")
		urlVal := rapid.SampledFrom([]string{
			"https://huggingface.co/org/model/resolve/main/m.gguf",
			"https://hf.co/org/model",
			"https://modelscope.cn/models/org/m",
			"https://example.com/model.gguf",
			"://invalid",
		}).Draw(rt, "url")
		mirror := rapid.SampledFrom([]string{"", "   ", "https://modelscope.cn/mirror/m.gguf"}).Draw(rt, "mirror")

		entry := core.CatalogEntry{Kind: kind, Format: format, URL: urlVal, MirrorURL: mirror}
		got := isHuggingFaceOnlyCatalogEntry(entry)
		want := kind == core.CatalogModel && format != "strata_pack" && strings.TrimSpace(mirror) == "" &&
			(strings.Contains(urlVal, "huggingface.co") || strings.Contains(urlVal, "hf.co"))
		if got != want {
			rt.Fatalf("isHuggingFaceOnlyCatalogEntry(%+v)=%v want=%v", entry, got, want)
		}

		// buildPreflightBlockerIndex + cli_blocked preflight headline.
		blockers := []preflightBlockerItem{
			{code: "insufficient_disk_space", message: "Low disk"},
			{code: "xcode_clt_missing", message: "Install Xcode CLT"},
		}
		codes, lines := buildPreflightBlockerIndex(blockers)
		for _, b := range blockers {
			if !codes[b.code] {
				rt.Fatalf("blocker code %q missing from index", b.code)
			}
			if base := strings.TrimSpace(preflightBlockerBaseText(b)); base != "" && !lines[base] {
				rt.Fatalf("blocker base %q missing from index", base)
			}
		}
		apiErr := &core.ApiError{Code: "cli_blocked", Limitations: []string{"insufficient_disk_space"}}
		hl, matched := resolveDownloadErrorHeadline(apiErr, blockers, codes, "preflight", false)
		if !matched || hl != human("polystrata_preflight_blocked") {
			rt.Fatalf("preflight cli_blocked headline=(%q,%v) want=%q", hl, matched, human("polystrata_preflight_blocked"))
		}
	})
}

// INF-SUI2-b5b63b0e-13: preflight error dedup, safe blockerBytesPtr bounds, and remainingDownloadErrorDetails filtering.
func TestPropPreflightErrorDedupAndSafeBlockerBytes(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// 1. blockerBytesPtr rejects NaN, +/-Inf, negative, >MaxInt64, non-numeric; accepts valid non-negative.
		badInputs := []any{
			math.NaN(), math.Inf(1), math.Inf(-1), float64(-1), float64(math.MaxInt64) * 2,
			int(-5), int64(-1), json.Number("-10"), json.Number("notanumber"), "123", nil, struct{}{},
		}
		bad := rapid.SampledFrom(badInputs).Draw(rt, "badByteVal")
		if ptrVal := blockerBytesPtr(bad); ptrVal != nil {
			rt.Fatalf("blockerBytesPtr(%T %v)=%d want nil", bad, bad, *ptrVal)
		}
		goodN := rapid.Int64Range(0, 1<<50).Draw(rt, "goodN")
		for _, v := range []any{goodN, int(goodN), float64(goodN), json.Number(strings.TrimSpace(string(mustMarshalJSON(goodN))))} {
			p := blockerBytesPtr(v)
			if p == nil || *p != goodN {
				rt.Fatalf("blockerBytesPtr(%T %v)=%v want %d", v, v, p, goodN)
			}
		}

		// 2. extractPreflightBlockers + collectDownloadErrorLines never duplicates blockerCodes/blockerLines.
		blockCode := rapid.SampledFrom([]string{"insufficient_disk_space", "xcode_clt_missing"}).Draw(rt, "blockCode")
		details := map[string]any{
			"failure_stage": "preflight",
			"stage":         "preflight",
			"failure_cause": blockCode,
			"detail":        "raw stderr",
			"log_tail":      "tail",
			"keep_me":       "visible",
			"blockers": []any{
				map[string]any{"code": blockCode, "message": "blocked", "required_bytes": float64(goodN)},
			},
		}
		blockers := extractPreflightBlockers(details)
		if len(blockers) != 1 || blockers[0].code != blockCode {
			rt.Fatalf("extractPreflightBlockers=%+v want 1 item with code %q", blockers, blockCode)
		}
		codes, lines := buildPreflightBlockerIndex(blockers)
		e := &core.ApiError{Code: "cli_blocked", Limitations: []string{blockCode}, Details: details}
		hl, _ := resolveDownloadErrorHeadline(e, blockers, codes, "preflight", false)
		outLines := collectDownloadErrorLines(e, hl, codes, lines, false)
		for _, ln := range outLines {
			if lines[ln] {
				rt.Fatalf("collectDownloadErrorLines duplicated blocker line %q", ln)
			}
		}

		// 3. remainingDownloadErrorDetails strips failure_cause, failure_stage, blockers, detail, log_tail, and redundant stage.
		rem := remainingDownloadErrorDetails(details)
		for _, forbidden := range []string{"failure_cause", "failure_stage", "blockers", "detail", "log_tail", "stage"} {
			if _, ok := rem[forbidden]; ok {
				rt.Fatalf("remainingDownloadErrorDetails retained %q: %+v", forbidden, rem)
			}
		}
		if rem["keep_me"] != "visible" {
			rt.Fatalf("remainingDownloadErrorDetails dropped unrelated key: %+v", rem)
		}
	})
}

func mustMarshalJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
