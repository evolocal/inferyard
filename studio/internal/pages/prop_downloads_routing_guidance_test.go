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

func propRemoteDownloadsState() (*viewState, chan func()) {
	s := readyState("models")
	s.ctx = context.Background()
	s.nodes.snapshots = []core.NodeSnapshot{
		{Record: core.NodeRecord{NodeID: "node-a", DisplayName: "Node A"}, Online: true},
		{Record: core.NodeRecord{NodeID: "node-b", DisplayName: "Node B"}, Online: true},
	}
	updates := make(chan func(), 16)
	s.updateWindow = func(fn func()) { updates <- fn }
	return s, updates
}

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

		if isRemote {
			if s.applyPendingTaskBenchmarkSelection(initEng, initMod, "", "") {
				rt.Fatalf("applyPendingTaskBenchmarkSelection returned true in remoteView")
			}
			if s.engine != initEng || s.model != initMod {
				rt.Fatalf("remoteView selection clobbered: (%q,%q) want (%q,%q)", s.engine, s.model, initEng, initMod)
			}
		}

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

func TestPropPairedDownloadAbortsModelWhenEngineFails(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		engFails := rapid.Bool().Draw(rt, "engFails")
		errCode := rapid.SampledFrom([]string{"disk_full", "network_error", "checksum_mismatch", "cli_blocked"}).Draw(rt, "errCode")
		acqMode := rapid.SampledFrom([]core.EngineAcquireMode{
			core.EngineAcquireDirect,
			core.EngineAcquireManagedVenv,
			core.EngineAcquireManagedSetup,
		}).Draw(rt, "acqMode")
		famID := rapid.SampledFrom([]string{"llama-cpp", "mlx-lm", "strata", "polystrata"}).Draw(rt, "famID")

		s1 := readyState("models")
		s1.ctx = context.Background()
		updates1 := make(chan func(), 8)
		s1.updateWindow = func(fn func()) { updates1 <- fn }
		var modelCalls1 atomic.Int32
		s1.ensureDownloadsUI().execHooks = &modelDownloadExecHooks{
			createEngineDownload: func(_, _ string) (core.DownloadTask, *core.ApiError) {
				if engFails {
					return core.DownloadTask{}, core.Err(errCode)
				}
				return core.DownloadTask{TaskId: "e-direct"}, nil
			},
			createManagedEngine: func(_ context.Context, _ core.ManagedEngineInstallRequest) (core.DownloadTask, *core.ApiError) {
				if engFails {
					return core.DownloadTask{}, core.Err(errCode)
				}
				return core.DownloadTask{TaskId: "e-venv"}, nil
			},
			createStrataSetup: func(_ core.StrataSetupRequest) (core.DownloadTask, *core.ApiError) {
				if engFails {
					return core.DownloadTask{}, core.Err(errCode)
				}
				return core.DownloadTask{TaskId: "e-strata"}, nil
			},
			createPolystrataSetup: func(_ core.PolystrataSetupRequest) (core.DownloadTask, *core.ApiError) {
				if engFails {
					return core.DownloadTask{}, core.Err(errCode)
				}
				return core.DownloadTask{TaskId: "e-poly"}, nil
			},
			createModelDownload: func(_ context.Context, _ core.CreateDownloadRequest, _ string) (core.DownloadTask, *core.ApiError) {
				modelCalls1.Add(1)
				return core.DownloadTask{TaskId: "m-1"}, nil
			},
		}
		plan := modelDownloadPlan{
			Kind:   modelDownloadInstallEngine,
			Family: core.EngineFamilyCatalog{ID: famID},
			Build:  core.EnginePlatformBuild{AcquireMode: acqMode, Artifacts: []core.EngineArtifact{{URL: "https://example.com/eng.tar.gz"}}},
		}
		s1.executeModelDownloadPlan(modelDownloadIntent{SourceURL: "https://example.com/model.gguf"}, plan, true)
		for s1.busy {
			select {
			case fn := <-updates1:
				fn()
			case <-time.After(2 * time.Second):
				rt.Fatal("timed out draining local executeModelDownloadPlan")
			}
		}
		if engFails {
			if modelCalls1.Load() != 0 {
				rt.Fatalf("local paired download called model download %d times after engine failure", modelCalls1.Load())
			}
			if s1.failure == nil || s1.failure.Code != errCode {
				rt.Fatalf("expected failure %q, got %+v", errCode, s1.failure)
			}
		} else if modelCalls1.Load() != 1 {
			rt.Fatalf("expected 1 model download when engine succeeded, got %d", modelCalls1.Load())
		}

		s2, updates2 := propRemoteDownloadsState()
		var remoteCalls atomic.Int32
		s2.nodes.startDownloadFn = func(_ context.Context, _ string, req core.NodeDownloadStartRequest) (core.RemoteDownloadTask, *core.ApiError) {
			n := remoteCalls.Add(1)
			if n == 1 && engFails {
				return core.RemoteDownloadTask{}, core.Err(errCode)
			}
			return core.RemoteDownloadTask{TaskID: req.Kind + "-ok", State: "downloading"}, nil
		}
		remoteIntent := modelDownloadIntent{
			Remote:    true,
			Node:      s2.nodes.snapshots[0],
			RemoteReq: core.NodeDownloadStartRequest{Kind: "model", SourceURL: "https://example.com/m.gguf"},
		}
		s2.executeModelDownloadPlan(remoteIntent, plan, true)
		for s2.busy {
			select {
			case fn := <-updates2:
				fn()
			case <-time.After(2 * time.Second):
				rt.Fatal("timed out draining remote executeModelDownloadPlan")
			}
		}
		if engFails && remoteCalls.Load() != 1 {
			rt.Fatalf("remote executeModelDownloadPlan invoked startDownloadFn %d times after engine error, want 1", remoteCalls.Load())
		}
		if !engFails && remoteCalls.Load() != 2 {
			rt.Fatalf("remote executeModelDownloadPlan invoked startDownloadFn %d times on success, want 2", remoteCalls.Load())
		}
	})
}

func TestPropStrataDownloadWorkspaceRootAndRetryExclusion(t *testing.T) {
	wsDir := t.TempDir()
	enginesDir := filepath.Join(wsDir, "engines")
	modelsDir := filepath.Join(wsDir, "models")
	outsideDir := t.TempDir()

	polyClass := []string{"polystrata", "polystrata_model"}
	allKinds := []string{"model", "engine", "polystrata", "polystrata_model", core.ManagedStrataInstallMode}

	rapid.Check(t, func(rt *rapid.T) {
		s := readyState("engines")
		s.settings.Effective.WorkspaceRoot = ptr(wsDir)
		s.settings.Effective.ModelsRoot = ptr(modelsDir)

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
		bothStrata := k1 == core.ManagedStrataInstallMode && k2 == core.ManagedStrataInstallMode
		crossStrataPoly := (slices.Contains(polyClass, k1) && k2 == core.ManagedStrataInstallMode) || (k1 == core.ManagedStrataInstallMode && slices.Contains(polyClass, k2))
		if otherState == "downloading" && (bothPoly || bothStrata) && !gotRetryActive {
			rt.Fatalf("downloadRetryActive=false when downloading %q coexists with failed %q", k2, k1)
		}
		if otherState == "downloading" && crossStrataPoly && gotRetryActive {
			rt.Fatalf("downloadRetryActive=true when downloading %q coexists with failed %q across isolated families", k2, k1)
		}
		if otherState != "downloading" && gotRetryActive {
			rt.Fatalf("downloadRetryActive=true when other task is terminal (%q)", otherState)
		}
	})
}

func TestPropHFMirrorModeClassificationAndErrorGuidanceRouting(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		hostCase := rapid.SampledFrom([]struct {
			raw  string
			want bool
		}{
			{"https://huggingface.co/org/m", true},
			{"https://HUGGINGFACE.CO./org/m", true},
			{"https://cdn.huggingface.co/org/m", true},
			{"https://hf.co/org/m", true},
			{"https://xet.hf.co./org/m", true},
			{"https://evilhuggingface.co/org/m", false},
			{"https://myhf.co/org/m", false},
			{"https://hf-mirror.com/org/m", false},
			{"https://modelscope.cn/models/org/m", false},
			{"", false},
		}).Draw(rt, "hostCase")
		if got, _ := hfHostKind(hostCase.raw); got != hostCase.want {
			rt.Fatalf("hfHostKind(%q) orig=%v want=%v", hostCase.raw, got, hostCase.want)
		}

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

func TestPropHFOnlyEntryDetectionAndPreflightBlockerDedup(t *testing.T) {
	var catalogModels []core.CatalogEntry
	for _, entry := range core.Catalog() {
		if entry.Kind == core.CatalogModel && strings.TrimSpace(entry.URL) != "" {
			catalogModels = append(catalogModels, entry)
		}
	}

	rapid.Check(t, func(rt *rapid.T) {
		if len(catalogModels) > 0 {
			entry := rapid.SampledFrom(catalogModels).Draw(rt, "entry")
			taskKind := rapid.SampledFrom([]string{"model", "engine"}).Draw(rt, "taskKind")
			fromHF, hfOnly, hasMS := modelDownloadSourceState(core.DownloadTask{
				Kind:      taskKind,
				SourceUrl: entry.URL,
			})
			wantFromHF := taskKind == "model" && isHuggingFaceURL(entry.URL)
			if fromHF != wantFromHF {
				rt.Fatalf("modelDownloadSourceState(%q, %q) fromHF=%v want=%v", taskKind, entry.URL, fromHF, wantFromHF)
			}
			if wantFromHF {
				wantHasMS := entry.Format == "strata_pack" || strings.TrimSpace(entry.MirrorURL) != ""
				if hasMS != wantHasMS || hfOnly != !wantHasMS {
					rt.Fatalf("modelDownloadSourceState(%q) hfOnly=%v hasMS=%v wantHasMS=%v", entry.ID, hfOnly, hasMS, wantHasMS)
				}
			} else if hfOnly || hasMS {
				rt.Fatalf("non-HF/non-model task reported hfOnly=%v hasMS=%v", hfOnly, hasMS)
			}
		}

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

func TestPropPreflightErrorDedupAndSafeBlockerBytes(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		badInputs := []any{
			math.NaN(), math.Inf(1), math.Inf(-1), float64(-1), float64(math.MaxInt64) * 2,
			int(-5), int64(-1), json.Number("-10"), json.Number("notanumber"), "123", nil, struct{}{},
		}
		bad := rapid.SampledFrom(badInputs).Draw(rt, "badByteVal")
		if ptrVal := blockerBytesPtr(bad); ptrVal != nil {
			rt.Fatalf("blockerBytesPtr(%T %v)=%d want nil", bad, bad, *ptrVal)
		}
		goodN := rapid.Int64Range(0, 1<<50).Draw(rt, "goodN")
		for _, v := range []any{goodN, int(goodN), float64(goodN), json.Number(strings.TrimSpace(string(propMustMarshalJSON(goodN))))} {
			p := blockerBytesPtr(v)
			if p == nil || *p != goodN {
				rt.Fatalf("blockerBytesPtr(%T %v)=%v want %d", v, v, p, goodN)
			}
		}

		blockCode := rapid.SampledFrom([]string{"insufficient_disk_space", "xcode_clt_missing"}).Draw(rt, "blockCode")
		keepVal := rapid.SampledFrom([]string{"visible-alpha", "visible-beta"}).Draw(rt, "keepVal")
		withKeep := rapid.Bool().Draw(rt, "withKeep")
		details := map[string]any{
			"failure_stage": "preflight",
			"stage":         "preflight",
			"failure_cause": blockCode,
			"detail":        "raw stderr",
			"log_tail":      "tail",
			"blockers": []any{
				map[string]any{"code": blockCode, "message": "blocked", "required_bytes": float64(goodN)},
			},
		}
		if withKeep {
			details["keep_me"] = keepVal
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

		tt := renderThemed(func() {
			renderDownloadErrorSnippets(e, true, map[string]bool{})
		}, 600, 320)
		defer tt.Close()
		settleFrames(tt)

		foldTitle := tr("common.error.details")
		_, hasFold := tt.Find(foldTitle)
		if hasFold != withKeep {
			rt.Fatalf("details fold presence=%v want=%v (withKeep=%v)", hasFold, withKeep, withKeep)
		}
		if withKeep {
			if r, ok := tt.Find(foldTitle); ok {
				tt.ClickAt(r.Center())
				settleFrames(tt)
			}
			if !hasTextContaining(tt, "keep_me") || !hasTextContaining(tt, keepVal) {
				rt.Fatalf("expanded error details missing keep_me=%q: %v", keepVal, tt.Texts())
			}
			for _, forbidden := range []string{"failure_cause", "failure_stage", "blockers", "stage"} {
				if slices.Contains(tt.Texts(), forbidden) {
					rt.Fatalf("expanded error details leaked forbidden key %q: %v", forbidden, tt.Texts())
				}
			}
		}
	})
}

func propMustMarshalJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
