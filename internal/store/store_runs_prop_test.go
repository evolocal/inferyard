package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// TestPropComputeRunDigestCanonicalizesAndRejectsMalformed covers INF-696-store-04.
func TestPropComputeRunDigestCanonicalizesAndRejectsMalformed(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		k1 := "a_" + rapid.StringMatching(`[a-z0-9]{1,5}`).Draw(rt, "k1")
		k2 := "z_" + rapid.StringMatching(`[a-z0-9]{1,5}`).Draw(rt, "k2")
		v1 := rapid.IntRange(-1000, 1000).Draw(rt, "v1")
		v2 := rapid.StringMatching(`[a-z0-9]{1,8}`).Draw(rt, "v2")
		lim1 := rapid.StringMatching(`[a-z_]{2,10}`).Draw(rt, "lim1")
		lim2 := rapid.StringMatching(`[a-z_]{2,10}`).Draw(rt, "lim2")
		useEmptyDefaults := rapid.Bool().Draw(rt, "use_empty_defaults")

		var objA, objB, arrA, arrB string
		if useEmptyDefaults {
			objA = ""
			objB = " \n { \t } \n "
			arrA = ""
			arrB = " [ \t\n ] "
		} else {
			objA = fmt.Sprintf(`{%q:%d,%q:%q}`, k1, v1, k2, v2)
			objB = fmt.Sprintf("{\n  %q : %q ,\n  %q : %d\n}", k2, v2, k1, v1)
			arrA = fmt.Sprintf(`[%q,%q]`, lim1, lim2)
			arrB = fmt.Sprintf(" [ %q , \n %q ] ", lim1, lim2)
		}

		base := RunRecord{
			RunID:              "run-" + rapid.StringMatching(`[a-z0-9]{4,8}`).Draw(rt, "run_id"),
			ModelName:          "model-a",
			EngineName:         "llama-cpp",
			ContextSize:        4096,
			StartupParamsJSON:  objA,
			ConfigSnapshotJSON: objA,
			EnvSnapshotJSON:    objA,
			L05StatsJSON:       objA,
			LimitationsJSON:    arrA,
		}
		variant := base
		variant.StartupParamsJSON = objB
		variant.ConfigSnapshotJSON = objB
		variant.EnvSnapshotJSON = objB
		variant.L05StatsJSON = objB
		variant.LimitationsJSON = arrB

		cases := []RunCaseRecord{
			{RunID: base.RunID, Ord: 1, CaseID: "c1", ExecutionState: "completed", ResponseText: "ok-1"},
			{RunID: base.RunID, Ord: 0, CaseID: "c0", ExecutionState: "completed", ResponseText: "ok-0"},
		}
		casesReversed := []RunCaseRecord{cases[1], cases[0]}

		d1, err := ComputeRunDigest(base, cases)
		if err != nil || !IsValidHexSHA256(d1) {
			rt.Fatalf("ComputeRunDigest(base) = (%q, %v), want valid 64-hex", d1, err)
		}
		d2, err := ComputeRunDigest(variant, casesReversed)
		if err != nil || d1 != d2 {
			rt.Fatalf("ComputeRunDigest variant mismatch: d1=%q d2=%q err=%v", d1, d2, err)
		}

		// Malformed JSON or duplicate keys in ANY of the 5 snapshot fields must fail.
		badField := rapid.IntRange(0, 4).Draw(rt, "bad_field")
		badJSON := rapid.SampledFrom([]string{
			"{unclosed",
			`{"a":1,"a":2}`,
			`{"a":1} trailing`,
			`{"nan":NaN}`,
			`[1,2,]`,
		}).Draw(rt, "bad_json")

		corrupt := base
		switch badField {
		case 0:
			corrupt.StartupParamsJSON = badJSON
		case 1:
			corrupt.ConfigSnapshotJSON = badJSON
		case 2:
			corrupt.EnvSnapshotJSON = badJSON
		case 3:
			corrupt.L05StatsJSON = badJSON
		default:
			corrupt.LimitationsJSON = badJSON
		}
		if got, err := ComputeRunDigest(corrupt, cases); err == nil {
			rt.Fatalf("ComputeRunDigest accepted malformed JSON %q in field %d, got digest %q", badJSON, badField, got)
		}
	})
}

type runModel struct {
	runID            string
	runPath          string
	sealed           bool
	digest           string
	telemetryIndexed bool
	status           string
	modelName        string
	cases            map[int]RunCaseRecord
	lastSeal         RunSealParams
}

type sealedRunStateMachine struct {
	ctx    context.Context
	wdb    *WorkspaceDB
	runs   map[string]*runModel
	runIDs []string
	paths  []string
}

func (m *sealedRunStateMachine) init(rt *rapid.T, wdb *WorkspaceDB, dir string) {
	m.ctx = context.Background()
	m.wdb = wdb
	if _, err := wdb.DB().Writer.ExecContext(m.ctx, `DELETE FROM runs;`); err != nil {
		rt.Fatalf("reset runs table: %v", err)
	}
	m.runs = map[string]*runModel{}
	m.runIDs = []string{"r0", "r1", "r2"}
	m.paths = []string{
		filepath.Join(dir, "results", "p0"),
		filepath.Join(dir, "results", "p1"),
		filepath.Join(dir, "results", "p2"),
	}
}

func (m *sealedRunStateMachine) runAtPath(p, excludeID string) *runModel {
	for id, rm := range m.runs {
		if id != excludeID && rm.runPath == p {
			return rm
		}
	}
	return nil
}

func (m *sealedRunStateMachine) UpsertUnsealedOrNew(rt *rapid.T) {
	id := rapid.SampledFrom(m.runIDs).Draw(rt, "run_id")
	path := rapid.SampledFrom(m.paths).Draw(rt, "run_path")
	status := rapid.SampledFrom([]string{"running", "finalizing"}).Draw(rt, "status")
	modelName := rapid.SampledFrom([]string{"Qwen3-4B", "Llama-8B"}).Draw(rt, "model")
	telIdx := rapid.Bool().Draw(rt, "telemetry_indexed")

	rec := RunRecord{
		RunID:            id,
		RunPath:          path,
		ModelName:        modelName,
		EngineName:       "llama-cpp",
		Status:           status,
		Completeness:     "incomplete",
		TelemetryIndexed: telIdx,
		StartedAt:        "2026-04-01T10:00:00Z",
	}

	err := m.wdb.UpsertRun(m.ctx, rec)
	conflict := m.runAtPath(path, id)
	existing := m.runs[id]

	if conflict != nil && conflict.sealed {
		if !errors.Is(err, errRunSealed) {
			rt.Fatalf("UpsertRun(%s) colliding sealed %s at %s = %v, want errRunSealed", id, conflict.runID, path, err)
		}
		return
	}
	if existing != nil && existing.sealed {
		if !errors.Is(err, errRunSealed) {
			rt.Fatalf("UpsertRun unseal/overwrite sealed %s = %v, want errRunSealed", id, err)
		}
		return
	}
	if err != nil {
		rt.Fatalf("UpsertRun(%s) failed unexpectedly: %v", id, err)
	}
	if conflict != nil {
		delete(m.runs, conflict.runID)
	}
	if existing == nil {
		m.runs[id] = &runModel{
			runID:            id,
			runPath:          path,
			telemetryIndexed: telIdx,
			status:           status,
			modelName:        modelName,
			cases:            map[int]RunCaseRecord{},
		}
	} else {
		existing.runPath = path
		existing.status = status
		existing.modelName = modelName
		if telIdx {
			existing.telemetryIndexed = true
		}
	}
}

func (m *sealedRunStateMachine) UpsertCase(rt *rapid.T) {
	id := rapid.SampledFrom(m.runIDs).Draw(rt, "case_run_id")
	rm := m.runs[id]
	if rm == nil || rm.sealed {
		return
	}
	ord := rapid.IntRange(0, 3).Draw(rt, "ord")
	c := RunCaseRecord{
		RunID:          id,
		Ord:            ord,
		CaseID:         fmt.Sprintf("case-%d", ord),
		ExecutionState: "completed",
		ResponseText:   fmt.Sprintf("resp-%d-%d", ord, rapid.IntRange(0, 99).Draw(rt, "resp_v")),
	}
	if err := m.wdb.UpsertRunCaseWithTelemetry(m.ctx, c, nil); err != nil {
		rt.Fatalf("UpsertRunCaseWithTelemetry(%s, %d): %v", id, ord, err)
	}
	rm.cases[ord] = c
}

func (m *sealedRunStateMachine) SealOrReseal(rt *rapid.T) {
	id := rapid.SampledFrom(m.runIDs).Draw(rt, "seal_run_id")
	rm := m.runs[id]
	if rm == nil {
		return
	}
	if !rm.sealed {
		telIdx := rapid.Bool().Draw(rt, "seal_tel")
		params := RunSealParams{
			RunID:            id,
			Status:           "complete",
			Completeness:     "complete",
			StopReason:       "plan_finished",
			TotalCases:       int64(len(rm.cases)),
			FinishedAt:       "2026-04-01T10:05:00Z",
			TelemetryIndexed: telIdx,
		}
		digest, err := m.wdb.SealRun(m.ctx, params)
		if err != nil || !IsValidHexSHA256(digest) {
			rt.Fatalf("SealRun(%s) = (%q, %v), want valid digest", id, digest, err)
		}
		rm.sealed = true
		rm.digest = digest
		rm.status = "complete"
		if telIdx {
			rm.telemetryIndexed = true
		}
		rm.lastSeal = params
		return
	}

	// Already sealed: exercise identical reseal, telemetry upgrade/non-downgrade, or mutating reseal.
	mode := rapid.IntRange(0, 4).Draw(rt, "reseal_mode")
	p := rm.lastSeal
	switch mode {
	case 0: // identical re-seal
		d, err := m.wdb.SealRun(m.ctx, p)
		if err != nil || d != rm.digest {
			rt.Fatalf("identical SealRun(%s) = (%q, %v), want (%q, nil)", id, d, err, rm.digest)
		}
	case 1: // telemetry_indexed false->true upgrade (or already true)
		p.TelemetryIndexed = true
		d, err := m.wdb.SealRun(m.ctx, p)
		if err != nil || d != rm.digest {
			rt.Fatalf("telemetry upgrade SealRun(%s) = (%q, %v), want (%q, nil)", id, d, err, rm.digest)
		}
		rm.telemetryIndexed = true
	case 2: // telemetry_indexed=false must NEVER downgrade true -> false
		p.TelemetryIndexed = false
		d, err := m.wdb.SealRun(m.ctx, p)
		if err != nil || d != rm.digest {
			rt.Fatalf("non-downgrade SealRun(%s) = (%q, %v), want (%q, nil)", id, d, err, rm.digest)
		}
	case 3: // mutating re-seal (status changed) must fail with errRunSealed
		p.Status = "failed"
		if _, err := m.wdb.SealRun(m.ctx, p); !errors.Is(err, errRunSealed) {
			rt.Fatalf("mutating SealRun(status) = %v, want errRunSealed", err)
		}
	default: // mutating re-seal (digest changed) must fail with errRunSealed
		p.RunDigest = strings.Repeat("f", 64)
		if p.RunDigest == rm.digest {
			p.RunDigest = strings.Repeat("e", 64)
		}
		if _, err := m.wdb.SealRun(m.ctx, p); !errors.Is(err, errRunSealed) {
			rt.Fatalf("mutating SealRun(digest) = %v, want errRunSealed", err)
		}
	}
}

func (m *sealedRunStateMachine) UpsertSealedReplayOrMutate(rt *rapid.T) {
	id := rapid.SampledFrom(m.runIDs).Draw(rt, "replay_run_id")
	rm := m.runs[id]
	if rm == nil || !rm.sealed {
		return
	}
	cur, found, err := m.wdb.GetRun(m.ctx, id)
	if err != nil || !found {
		rt.Fatalf("GetRun(%s): found=%v err=%v", id, found, err)
	}
	action := rapid.IntRange(0, 3).Draw(rt, "sealed_upsert_act")
	switch action {
	case 0: // identical sealed re-upsert succeeds
		if err := m.wdb.UpsertRun(m.ctx, cur); err != nil {
			rt.Fatalf("identical sealed UpsertRun(%s): %v", id, err)
		}
	case 1: // unseal attempt fails
		bad := cur
		bad.Sealed = false
		if err := m.wdb.UpsertRun(m.ctx, bad); !errors.Is(err, errRunSealed) {
			rt.Fatalf("unseal UpsertRun(%s) = %v, want errRunSealed", id, err)
		}
	case 2: // content mutation attempt fails
		bad := cur
		bad.SummaryJSON = `{"tampered":true}`
		if err := m.wdb.UpsertRun(m.ctx, bad); !errors.Is(err, errRunSealed) {
			rt.Fatalf("mutate sealed UpsertRun(%s) = %v, want errRunSealed", id, err)
		}
	default: // telemetry_indexed 0->1 via UpsertRun on sealed row must fail; 1->0 is non-regressing no-op
		flipped := cur
		flipped.TelemetryIndexed = !cur.TelemetryIndexed
		err := m.wdb.UpsertRun(m.ctx, flipped)
		if cur.TelemetryIndexed {
			if err != nil {
				rt.Fatalf("non-regressing UpsertRun(TelemetryIndexed=false) failed: %v", err)
			}
		} else if !errors.Is(err, errRunSealed) {
			rt.Fatalf("UpsertRun flipping telemetry 0->1 on sealed row = %v, want errRunSealed", err)
		}
	}
}

func (m *sealedRunStateMachine) Check(rt *rapid.T) {
	for id, rm := range m.runs {
		got, found, err := m.wdb.GetRun(m.ctx, id)
		if err != nil || !found {
			rt.Fatalf("Check GetRun(%s): found=%v err=%v", id, found, err)
		}
		if got.Sealed != rm.sealed {
			rt.Fatalf("Check(%s): Sealed=%v want %v", id, got.Sealed, rm.sealed)
		}
		if got.TelemetryIndexed != rm.telemetryIndexed {
			rt.Fatalf("Check(%s): TelemetryIndexed=%v want %v", id, got.TelemetryIndexed, rm.telemetryIndexed)
		}
		if got.RunPath != rm.runPath {
			rt.Fatalf("Check(%s): RunPath=%q want %q", id, got.RunPath, rm.runPath)
		}
		if rm.sealed {
			if got.RunDigest != rm.digest {
				rt.Fatalf("Check(%s): sealed RunDigest mutated from %q to %q", id, rm.digest, got.RunDigest)
			}
			cases, err := m.wdb.ListRunCases(m.ctx, id, Budget{})
			if err != nil {
				rt.Fatalf("Check ListRunCases(%s): %v", id, err)
			}
			wantDigest, err := ComputeRunDigest(got, cases)
			if err != nil || wantDigest != got.RunDigest {
				rt.Fatalf("Check(%s): sealed digest %q != ComputeRunDigest %q (err=%v)", id, got.RunDigest, wantDigest, err)
			}
		}
	}
}

// TestPropSealedRunImmutabilityMonotonicTelemetryAndAtomicSeal covers INF-696-store-05.
func TestPropSealedRunImmutabilityMonotonicTelemetryAndAtomicSeal(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	wdb, err := OpenWorkspaceDB(dir, OpenOptions{RootDir: dir})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	t.Cleanup(func() { _ = wdb.Close() })

	rapid.Check(t, func(rt *rapid.T) {
		sm := &sealedRunStateMachine{}
		sm.init(rt, wdb, dir)
		rt.Repeat(rapid.StateMachineActions(sm))
	})
}

// TestPropUpdateRunScoresVerifiesCaseIDAndRollsBackAtomically covers INF-696-store-06.
func TestPropUpdateRunScoresVerifiesCaseIDAndRollsBackAtomically(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ws := t.TempDir()
	wdb, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	t.Cleanup(func() { _ = wdb.Close() })

	iter := 0
	rapid.Check(t, func(rt *rapid.T) {
		iter++
		runID := fmt.Sprintf("score-run-%d", iter)
		nCases := rapid.IntRange(1, 6).Draw(rt, "n_cases")

		if err := wdb.BeginRun(ctx, RunRecord{
			RunID:         runID,
			RunPath:       filepath.Join(ws, "results", runID),
			ScorerVersion: "v1",
			PassedCases:   0,
			ValidCases:    int64(nCases),
			TotalCases:    int64(nCases),
			StartedAt:     "2026-04-01T10:00:00Z",
		}); err != nil {
			rt.Fatalf("BeginRun: %v", err)
		}
		initPassed := false
		for ord := 0; ord < nCases; ord++ {
			if err := wdb.UpsertRunCaseWithTelemetry(ctx, RunCaseRecord{
				RunID:           runID,
				Ord:             ord,
				CaseID:          fmt.Sprintf("case-%d", ord),
				ExecutionState:  "completed",
				QualityState:    "fail",
				Passed:          &initPassed,
				ScoreDetailJSON: `{"old":true}`,
			}, nil); err != nil {
				rt.Fatalf("UpsertRunCaseWithTelemetry(%d): %v", ord, err)
			}
		}

		beforeRun, ok, err := wdb.GetRun(ctx, runID)
		if err != nil || !ok {
			rt.Fatalf("GetRun before: ok=%v err=%v", ok, err)
		}
		beforeCases, err := wdb.ListRunCases(ctx, runID, Budget{})
		if err != nil {
			rt.Fatalf("ListRunCases before: %v", err)
		}

		// faultMode: 0=all valid, 1=wrong case_id on one update, 2=non-existent ord on one update,
		// 3=missing runID, 4=empty runID
		faultMode := rapid.IntRange(0, 4).Draw(rt, "fault_mode")
		updates := make([]RunCaseScoreUpdate, nCases)
		newPassed := true
		for ord := 0; ord < nCases; ord++ {
			updates[ord] = RunCaseScoreUpdate{
				Ord:             ord,
				CaseID:          fmt.Sprintf("case-%d", ord),
				QualityState:    "pass",
				Passed:          &newPassed,
				ScoreDetailJSON: fmt.Sprintf(`{"v":2,"ord":%d}`, ord),
			}
		}

		targetRunID := runID
		switch faultMode {
		case 1:
			badIdx := rapid.IntRange(0, nCases-1).Draw(rt, "bad_case_idx")
			updates[badIdx].CaseID = "wrong-case-id"
		case 2:
			badIdx := rapid.IntRange(0, nCases-1).Draw(rt, "bad_ord_idx")
			updates[badIdx].Ord = nCases + rapid.IntRange(1, 10).Draw(rt, "bad_ord_off")
		case 3:
			targetRunID = "nonexistent-" + runID
		case 4:
			targetRunID = "   "
		}

		pr := 1.0
		updErr := wdb.UpdateRunScores(ctx, targetRunID, "v2", int64(nCases), int64(nCases), int64(nCases), &pr, `{"qa":1.0}`, `{"rescored":true}`, updates)

		afterRun, ok, err := wdb.GetRun(ctx, runID)
		if err != nil || !ok {
			rt.Fatalf("GetRun after: ok=%v err=%v", ok, err)
		}
		afterCases, err := wdb.ListRunCases(ctx, runID, Budget{})
		if err != nil {
			rt.Fatalf("ListRunCases after: %v", err)
		}

		if faultMode == 0 {
			if updErr != nil {
				rt.Fatalf("valid UpdateRunScores failed: %v", updErr)
			}
			if afterRun.ScorerVersion != "v2" || afterRun.PassedCases != int64(nCases) || afterRun.SummaryJSON != `{"rescored":true}` {
				rt.Fatalf("run summary not updated: %+v", afterRun)
			}
			for ord, c := range afterCases {
				if c.QualityState != "pass" || c.Passed == nil || !*c.Passed || c.ScoreDetailJSON != fmt.Sprintf(`{"v":2,"ord":%d}`, ord) {
					rt.Fatalf("case %d not updated: %+v", ord, c)
				}
			}
		} else {
			if updErr == nil {
				rt.Fatalf("faultMode=%d: expected UpdateRunScores error, got nil", faultMode)
			}
			// Atomic rollback: BOTH runs and EVERY run_cases row must be completely unchanged.
			if !reflect.DeepEqual(afterRun, beforeRun) {
				rt.Fatalf("faultMode=%d: runs row mutated despite error:\n  before=%+v\n  after =%+v", faultMode, beforeRun, afterRun)
			}
			if !reflect.DeepEqual(afterCases, beforeCases) {
				rt.Fatalf("faultMode=%d: run_cases rows mutated despite error:\n  before=%+v\n  after =%+v", faultMode, beforeCases, afterCases)
			}
		}
	})
}
