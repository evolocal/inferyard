package runtime

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"inferyard/internal/analysis"
	"inferyard/internal/config"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
	"inferyard/internal/store"
)

// INF-696-runtime-04: trial_classify_error_sets_unsupported_format_code_and_reason
func TestPropTrialClassifyErrorSetsUnsupportedFormatCodeAndReason(t *testing.T) {
	artifacts := []string{"bundle", "plan", "config", "experiment", "trial"}
	safetyReasons := []string{"", "thermal_limit", "memory_floor"}

	rapid.Check(t, func(rt *rapid.T) {
		var err error = &evidence.UnsupportedFormatError{
			Artifact:          rapid.SampledFrom(artifacts).Draw(rt, "artifact"),
			SavedVersion:      rapid.IntRange(0, 99).Draw(rt, "savedVer"),
			SupportedVersions: []int{3},
		}
		depth := rapid.IntRange(0, 5).Draw(rt, "wrapDepth")
		for i := 0; i < depth; i++ {
			if rapid.Bool().Draw(rt, fmt.Sprintf("useJoin_%d", i)) {
				err = errors.Join(errors.New("sibling"), err)
			} else {
				err = fmt.Errorf("layer-%d: %w", i, err)
			}
		}

		ctx := context.Background()
		if rapid.Bool().Draw(rt, "cancelCtx") {
			cCtx, cancel := context.WithCancel(ctx)
			cancel()
			ctx = cCtx
		}
		dl := NewTrialDeadline(time.Now(), 10.0, nil)
		if rapid.Bool().Draw(rt, "expireDeadline") {
			dl.Expire()
		}
		tr := &trialRun{
			safetyReason: rapid.SampledFrom(safetyReasons).Draw(rt, "safetyReason"),
			deadline:     dl,
		}

		rethrow, outErr := tr.classifyError(ctx, err)
		if !rethrow || !errors.Is(outErr, err) {
			rt.Fatalf("classifyError(UnsupportedFormatError depth=%d) = (%v, %v), want (true, err)", depth, rethrow, outErr)
		}
		if tr.code != 2 || tr.reason != "unsupported_format" {
			rt.Fatalf("classifyError did not set code=2 reason=unsupported_format: got code=%d reason=%q", tr.code, tr.reason)
		}
	})
}

// INF-696-runtime-05: workspace_store_case_persist_and_sync_decode_tps_reconciliation
func TestPropWorkspaceStoreCasePersistAndSyncDecodeTPSReconciliation(t *testing.T) {
	ws := t.TempDir()
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	closedDB, err := store.OpenWorkspaceDBAt(filepath.Join(ws, "closed.db"), store.OpenOptions{AllowDeleteFallback: true})
	if err != nil {
		t.Fatalf("OpenWorkspaceDBAt closed: %v", err)
	}
	_ = closedDB.Close()

	defs := []string{timing.Definition, timing.ServerDefinition, timing.StrataDefinition, timing.OMLXDefinition}
	iter := 0

	rapid.Check(t, func(rt *rapid.T) {
		iter++
		runID := fmt.Sprintf("20261220T010000Z-%032x", iter)
		def := rapid.SampledFrom(defs).Draw(rt, "timingDef")
		predN := rapid.Int64Range(2, 500).Draw(rt, "predN")
		predMS := rapid.Float64Range(1.0, 5000.0).Draw(rt, "predMS")
		telCount := rapid.IntRange(0, 4).Draw(rt, "telCount")
		useClosedDB := rapid.Bool().Draw(rt, "useClosedDB")
		ebv := rapid.Bool().Draw(rt, "engineBuildVerified")

		timingRec := map[string]any{
			"definition":     def,
			"final":          true,
			"speculative":    false,
			"missing_reason": nil,
			"cache_n":        int64(0),
			"prompt_n":       int64(16),
			"predicted_n":    predN,
			"prompt_ms":      10.0,
			"predicted_ms":   predMS,
		}
		if def == timing.StrataDefinition || def == timing.OMLXDefinition {
			timingRec["predicted_per_second"] = float64(predN) / (predMS / 1000.0)
		}
		timings := []map[string]any{timingRec}

		zeroHash := strings.Repeat("a", 64)
		j, err := evidence.OpenTrialJournal(evidence.TrialJournalOptions{
			SkipSyncForTesting: true,
			OutputRoot:         filepath.Join(ws, "runs"),
			RunID:              runID,
			RunMeta: map[string]any{
				"schema_version": evidence.SchemaVersion, "run_id": runID, "experiment_id": "exp",
				"trial_id": "t1", "kind": "run", "execution_mode": "single", "origin": "measured",
			},
			Plan: map[string]any{
				"schema_version": evidence.SchemaVersion, "plan_sha256": zeroHash,
				"experiment": map[string]any{"experiment_id": "exp"},
			},
			Selection: map[string]any{
				"schema_version": evidence.SchemaVersion, "run_id": runID, "trial_id": "t1",
				"case_ids": []string{"c1"}, "scorer_sha256": zeroHash,
			},
			Config: map[string]any{
				"schema_version": evidence.SchemaVersion,
				"engine":         map[string]any{"adapter": "prism_llama_server_v1"},
				"model":          map[string]any{"display_name": "m"},
				"generation":     map[string]any{"max_tokens": int64(16), "temperature": 0.0},
			},
			Bundle: map[string]any{"schema_version": evidence.SchemaVersion, "cases": []any{map[string]any{"case_id": "c1"}}},
		})
		if err != nil {
			rt.Fatalf("OpenTrialJournal: %v", err)
		}
		defer func() { _ = j.Close() }()

		buf := newTelemetryBuffer(runID)
		for i := 0; i < telCount; i++ {
			buf.appendRow(map[string]any{"monotonic_ns": int64(1000 + i), "rss_bytes": int64(4096)})
		}

		activeDB := wdb
		if useClosedDB {
			activeDB = closedDB
		} else {
			if err := wdb.BeginRun(context.Background(), store.RunRecord{
				RunID: runID, RunPath: j.Dir(), Status: "running",
			}); err != nil {
				rt.Fatalf("BeginRun: %v", err)
			}
		}

		rq := &TrialRequests{Store: j, WorkspaceDB: activeDB, TelemetryBuffer: buf}
		rq.persistCaseToWorkspaceDB(
			map[string]any{"case_id": "c1", "category": "math"},
			map[string]any{"execution_state": "completed", "t_send_ns": int64(100), "t_terminal_ns": int64(1000), "completion_tokens": predN},
			nil, "req-1", 0, false, timings,
		)

		if useClosedDB {
			// Must mark write failure regardless of whether telemetry buffer was empty or non-empty.
			if !buf.hadWriteFailure() {
				rt.Fatalf("persistCaseToWorkspaceDB failed on closed DB (telCount=%d) without calling markWriteFailed()", telCount)
			}
			return
		}
		if buf.hadWriteFailure() {
			rt.Fatalf("healthy persistCaseToWorkspaceDB unexpectedly marked writeFailed")
		}

		casesBefore, err := wdb.ListRunCases(context.Background(), runID, store.Budget{})
		if err != nil || len(casesBefore) != 1 {
			rt.Fatalf("ListRunCases before sync got len=%d err=%v", len(casesBefore), err)
		}
		// Build-verified-only prism timing.Definition MUST NOT have DecodeTPS computed during unverified live execution.
		if def == timing.Definition && casesBefore[0].DecodeTPS != nil {
			rt.Fatalf("persistCaseToWorkspaceDB prematurely computed DecodeTPS=%v for unverified definition %q", *casesBefore[0].DecodeTPS, def)
		}

		// Sync post-trial with engine_build_verified = ebv.
		tr := &trialRun{store: j}
		td := &analysis.TrialData{
			Requests: []map[string]any{{
				"case_id":               "c1",
				"request_id":            "req-1",
				"category":              "math",
				"execution_state":       "completed",
				"engine_build_verified": ebv,
				"engine_timings":        []any{timingRec},
			}},
		}
		tr.syncMissingCasesFromTrialData(context.Background(), wdb, td)

		casesAfter, err := wdb.ListRunCases(context.Background(), runID, store.Budget{})
		if err != nil || len(casesAfter) != 1 {
			rt.Fatalf("ListRunCases after sync got len=%d err=%v", len(casesAfter), err)
		}
		wantPositiveL07 := ebv || def != timing.Definition
		gotTPS := casesAfter[0].DecodeTPS
		if wantPositiveL07 {
			if gotTPS == nil || math.IsNaN(*gotTPS) || math.IsInf(*gotTPS, 0) || *gotTPS <= 0 {
				rt.Fatalf("syncMissingCasesFromTrialData(def=%q, ebv=%v) got DecodeTPS=%v, want positive finite", def, ebv, gotTPS)
			}
		} else if gotTPS != nil {
			rt.Fatalf("syncMissingCasesFromTrialData(def=%q, ebv=false) unexpectedly set DecodeTPS=%v", def, *gotTPS)
		}
	})
}

// INF-696-runtime-06: build_seal_params_nil_trial_data_marks_unsealed_status
func TestPropBuildSealParamsNilTrialDataMarksUnsealedStatus(t *testing.T) {
	ws := t.TempDir()
	runID := "20261220T020000Z-" + strings.Repeat("e", 32)
	zeroHash := strings.Repeat("a", 64)
	j, err := evidence.OpenTrialJournal(evidence.TrialJournalOptions{
		SkipSyncForTesting: true,
		OutputRoot:         ws,
		RunID:              runID,
		RunMeta: map[string]any{
			"schema_version": evidence.SchemaVersion, "run_id": runID, "experiment_id": "exp",
			"trial_id": "t1", "kind": "run", "execution_mode": "single", "origin": "measured",
		},
		Plan: map[string]any{
			"schema_version": evidence.SchemaVersion, "plan_sha256": zeroHash,
			"experiment": map[string]any{"experiment_id": "exp"},
		},
		Selection: map[string]any{
			"schema_version": evidence.SchemaVersion, "run_id": runID, "trial_id": "t1",
			"case_ids": []string{"c1"}, "scorer_sha256": zeroHash,
		},
		Config: map[string]any{
			"schema_version": evidence.SchemaVersion,
			"engine":         map[string]any{"adapter": "prism_llama_server_v1"},
			"model":          map[string]any{"display_name": "m"},
			"generation":     map[string]any{"max_tokens": int64(16), "temperature": 0.0},
		},
		Bundle: map[string]any{"schema_version": evidence.SchemaVersion, "cases": []any{map[string]any{"case_id": "c1"}}},
	})
	if err != nil {
		t.Fatalf("OpenTrialJournal: %v", err)
	}
	defer func() { _ = j.Close() }()

	reasons := []string{"", "plan_finished", "user_cancelled", "timeout", "error", "trial_wall_budget_exhausted", "safety_tripped"}
	rapid.Check(t, func(rt *rapid.T) {
		reason := rapid.SampledFrom(reasons).Draw(rt, "stopReason")
		tr := &trialRun{
			store:    j,
			reason:   reason,
			cfg:      map[string]any{},
			bundle:   map[string]any{"version": "1.0.0"},
			selected: []string{"c1"},
		}
		p := buildSealParamsFromTrial(tr, nil)
		if p.Completeness != "incomplete" {
			rt.Fatalf("reason=%q: Completeness=%q, want incomplete", reason, p.Completeness)
		}
		wantStatus := evidence.RunStatus(false, "incomplete", reason, false)
		if p.Status != wantStatus {
			rt.Fatalf("reason=%q: Status=%q, want %q", reason, p.Status, wantStatus)
		}
		if p.Status == "complete" {
			rt.Fatalf("td==nil must never yield Status=='complete' (reason=%q)", reason)
		}
		if reason == "user_cancelled" && p.Status != "cancelled" {
			rt.Fatalf("reason=user_cancelled expected status='cancelled', got %q", p.Status)
		}
		if reason != "user_cancelled" && p.Status != "partial" {
			rt.Fatalf("reason=%q expected status='partial', got %q", reason, p.Status)
		}
	})
}

// INF-CORE-4ed4b2a5-01: metal_library_file_identity_matches_across_symlinks_not_content
func TestPropMetalLibraryFileIdentityMatchesAcrossSymlinksNotContent(t *testing.T) {
	tmp := t.TempDir()
	iter := 0

	rapid.Check(t, func(rt *rapid.T) {
		iter++
		dir := filepath.Join(tmp, fmt.Sprintf("metal-%d", iter))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			rt.Fatalf("mkdir: %v", err)
		}
		payload := rapid.SliceOfN(rapid.Byte(), 16, 256).Draw(rt, "payload")

		versionedName := fmt.Sprintf("libggml-metal.%d.dylib", rapid.IntRange(0, 9).Draw(rt, "verNum"))
		realLib := filepath.Join(dir, versionedName)
		if err := os.WriteFile(realLib, payload, 0o644); err != nil {
			rt.Fatalf("write realLib: %v", err)
		}
		// Distinct file with byte-identical content on a different inode.
		cloneLib := filepath.Join(dir, "clone-libggml-metal.dylib")
		if err := os.WriteFile(cloneLib, payload, 0o644); err != nil {
			rt.Fatalf("write cloneLib: %v", err)
		}

		// Create chain of 1..3 symlink aliases terminating at libggml-metal.dylib.
		chainLen := rapid.IntRange(1, 3).Draw(rt, "chainLen")
		prevTarget := versionedName
		aliases := make([]string, 0, chainLen+1)
		for i := 0; i < chainLen; i++ {
			name := fmt.Sprintf("alias-%d.dylib", i)
			if i == chainLen-1 {
				name = "libggml-metal.dylib"
			}
			linkPath := filepath.Join(dir, name)
			if err := os.Symlink(prevTarget, linkPath); err != nil {
				rt.Fatalf("symlink %s -> %s: %v", linkPath, prevTarget, err)
			}
			aliases = append(aliases, linkPath)
			prevTarget = name
		}
		// Add a lexical spelling variant with "." / "..".
		subDir := filepath.Join(dir, "sub")
		if err := os.MkdirAll(subDir, 0o755); err != nil {
			rt.Fatalf("mkdir sub: %v", err)
		}
		aliases = append(aliases, filepath.Join(subDir, "..", "libggml-metal.dylib"))

		dev, ino, _ := platforms.FileDeviceInode(realLib)
		st, err := os.Stat(realLib)
		if err != nil {
			rt.Fatalf("stat realLib: %v", err)
		}
		expectedID := config.FileIdentity{
			Path:    realLib,
			SHA256:  evidence.SHA256Bytes(payload),
			Size:    st.Size(),
			MtimeNS: st.ModTime().UnixNano(),
			Device:  dev,
			Inode:   ino,
		}

		for _, alias := range aliases {
			if !fileMatchesIdentity(alias, expectedID) {
				rt.Fatalf("fileMatchesIdentity(%q, %q) = false, want true", alias, realLib)
			}
		}
		if fileMatchesIdentity(cloneLib, expectedID) {
			rt.Fatalf("fileMatchesIdentity matched distinct byte-identical file %q against %q", cloneLib, realLib)
		}

		// Verify verifyDarwinMetalBinding resolves libggml-metal.dylib symlink via file identity.
		nglFlag := rapid.SampledFrom([]string{"-ngl", "--gpu-layers", "--n-gpu-layers"}).Draw(rt, "nglFlag")
		nglVal := strconv.Itoa(rapid.IntRange(1, 99).Draw(rt, "nglVal"))
		cfg := map[string]any{
			"engine": map[string]any{"startup_args": []any{nglFlag, nglVal}},
		}
		engineID := config.FileIdentity{Path: filepath.Join(dir, "llama-server")}
		mappedCalled := false
		res, bErr := verifyDarwinMetalBinding(cfg, engineID, 4242, []config.FileIdentity{expectedID}, func(_ int, d uint32, i uint64) (bool, error) {
			mappedCalled = true
			return d == uint32(expectedID.Device) && i == expectedID.Inode, nil
		})
		if bErr != nil {
			rt.Fatalf("verifyDarwinMetalBinding failed: %v", bErr)
		}
		if expectedID.Inode != 0 {
			if !mappedCalled || res["source"] != "lsof:txt:file_identity" || res["loaded_library"] != expectedID.Path {
				rt.Fatalf("expected lsof:txt:file_identity binding to %q, got mapped=%v res=%+v", expectedID.Path, mappedCalled, res)
			}
		}

		// When boundFiles only contains the distinct byte-identical clone, it must NOT bind as loaded_library.
		cloneDev, cloneIno, _ := platforms.FileDeviceInode(cloneLib)
		cloneID := config.FileIdentity{
			Path: cloneLib, SHA256: expectedID.SHA256, Device: cloneDev, Inode: cloneIno,
		}
		resClone, cErr := verifyDarwinMetalBinding(cfg, engineID, 4242, []config.FileIdentity{cloneID}, func(int, uint32, uint64) (bool, error) {
			return true, nil
		})
		if cErr != nil {
			rt.Fatalf("verifyDarwinMetalBinding(clone) unexpected err=%v", cErr)
		}
		if resClone["source"] == "lsof:txt:file_identity" || resClone["loaded_library"] != nil {
			rt.Fatalf("distinct-inode clone falsely matched metal library identity: %+v", resClone)
		}
	})
}

// INF-CORE-6bb7a3bb-01: trial_deadline_nil_profile_safety_and_monotonic_expiry
func TestPropTrialDeadlineNilProfileSafetyAndMonotonicExpiry(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		useNilProfile := rapid.Bool().Draw(rt, "useNilProfile")
		allowed := rapid.Float64Range(0.001, 1000.0).Draw(rt, "allowedSeconds")
		startedAt := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
		curNow := startedAt
		clock := func() time.Time { return curNow }

		var prof *SingleProfile
		wantReason := "trial_wall_budget_exhausted"
		if !useNilProfile {
			prof = &SingleProfile{Now: clock}
			wantReason = "single_wall_budget_exhausted"
		}

		// Also verify untouched NewTrialDeadline(..., nil) works without panicking using wall clock.
		if useNilProfile {
			liveDL := NewTrialDeadline(time.Now().Add(time.Hour), allowed, nil)
			if liveDL.Reason() != wantReason || liveDL.Expired() {
				rt.Fatalf("untouched nil-profile deadline unexpected initial state: reason=%q expired=%v", liveDL.Reason(), liveDL.Expired())
			}
			if err := liveDL.Check(); err != nil {
				rt.Fatalf("untouched nil-profile future deadline Check()=%v, want nil", err)
			}
		}

		d := NewTrialDeadline(startedAt, allowed, prof)
		if useNilProfile {
			// Inject deterministic clock for exact boundary verification after confirming nil-profile safety.
			d.nowFn = clock
		}
		if d.Reason() != wantReason {
			rt.Fatalf("Reason()=%q, want %q", d.Reason(), wantReason)
		}

		// Verify Start() does not panic on nil profile even with small allowedSeconds.
		startDL := NewTrialDeadline(startedAt, max(allowed, 60.0), prof)
		if useNilProfile {
			startDL.nowFn = clock
		}
		trialCtx, stop := startDL.Start(context.Background())
		defer stop()

		// Generate monotonic clock advances spanning before and after allowedSeconds.
		nSteps := rapid.IntRange(2, 10).Draw(rt, "nSteps")
		wasExpired := false
		for i := 0; i < nSteps; i++ {
			var dt float64
			if i == nSteps-1 {
				// Ensure final step pushes past allowedSeconds.
				dt = allowed + 1.0
			} else {
				dt = rapid.Float64Range(0.0, allowed*0.75).Draw(rt, fmt.Sprintf("dt_%d", i))
			}
			curNow = curNow.Add(time.Duration(dt * float64(time.Second)))
			elapsed := curNow.Sub(startedAt).Seconds()
			err := d.Check()
			wantExpiredNow := elapsed >= allowed

			if wantExpiredNow {
				if !errors.Is(err, context.Canceled) {
					rt.Fatalf("step %d elapsed=%.6f >= allowed=%.6f: Check()=%v, want context.Canceled", i, elapsed, allowed, err)
				}
				if !d.Expired() {
					rt.Fatalf("step %d elapsed=%.6f >= allowed=%.6f: Expired()=false, want true", i, elapsed, allowed)
				}
				wasExpired = true
				startDL.Expire()
				select {
				case <-trialCtx.Done():
				case <-time.After(100 * time.Millisecond):
					rt.Fatalf("step %d: trialCtx not cancelled after deadline expiry", i)
				}
			} else {
				if err != nil {
					rt.Fatalf("step %d elapsed=%.6f < allowed=%.6f: Check()=%v, want nil", i, elapsed, allowed, err)
				}
				if d.Expired() {
					rt.Fatalf("step %d elapsed=%.6f < allowed=%.6f: Expired()=true unexpectedly", i, elapsed, allowed)
				}
				if wasExpired && !d.Expired() {
					rt.Fatalf("Expired() flipped from true back to false")
				}
			}
		}
		// Calling Expire() repeatedly stays monotonically expired without panicking.
		d.Expire()
		if !d.Expired() {
			rt.Fatalf("Expired() false after Expire()")
		}
	})
}
