package progress

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"pgregory.net/rapid"

	"inferyard/internal/analysis"
)

// INF-696-progress-01: progress_is_group_complete_checks_latest_attempt_only
func TestPropProgressIsGroupCompleteChecksLatestAttemptOnly(t *testing.T) {
	completenessVals := []string{"complete", "incomplete", "partial"}
	const planSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	rapid.Check(t, func(rt *rapid.T) {
		nTrials := rapid.IntRange(1, 6).Draw(rt, "nTrials")
		planTrials := make([]string, nTrials)
		planTrialsAny := make([]any, nTrials)
		for i := 0; i < nTrials; i++ {
			tid := fmt.Sprintf("trial-%d", i)
			planTrials[i] = tid
			planTrialsAny[i] = map[string]any{"trial_id": tid}
		}

		// Generate 0..5 chronological attempts per trial; guarantee at least 1 attempt total.
		attemptsByTrial := make([][]string, nTrials)
		totalAttempts := 0
		for i := 0; i < nTrials; i++ {
			k := rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("attempts_%d", i))
			att := make([]string, k)
			for j := 0; j < k; j++ {
				att[j] = rapid.SampledFrom(completenessVals).Draw(rt, fmt.Sprintf("comp_%d_%d", i, j))
			}
			attemptsByTrial[i] = att
			totalAttempts += k
		}
		if totalAttempts == 0 {
			// Ensure group is non-empty; give trial 0 one attempt.
			attemptsByTrial[0] = []string{rapid.SampledFrom(completenessVals).Draw(rt, "fallbackComp")}
			totalAttempts = 1
		}

		// Interleave attempts across trials while preserving per-trial chronological order.
		cursors := make([]int, nTrials)
		planDoc := map[string]any{
			"plan_sha256": planSHA,
			"trials":      planTrialsAny,
		}
		dbGroup := make([]runRecord, 0, totalAttempts)
		tdGroup := make([]runRecord, 0, totalAttempts)

		seq := 0
		for seq < totalAttempts {
			var ready []int
			for i := 0; i < nTrials; i++ {
				if cursors[i] < len(attemptsByTrial[i]) {
					ready = append(ready, i)
				}
			}
			pick := rapid.SampledFrom(ready).Draw(rt, fmt.Sprintf("pick_%d", seq))
			comp := attemptsByTrial[pick][cursors[pick]]
			cursors[pick]++
			seq++
			rid := fmt.Sprintf("run-%04d", seq)
			tid := planTrials[pick]

			dbGroup = append(dbGroup, runRecord{
				runID:        rid,
				trialID:      tid,
				planSHA256:   planSHA,
				completeness: comp,
				planTrials:   planTrials,
			})
			tdGroup = append(tdGroup, runRecord{
				runID:        rid,
				trialID:      tid,
				planSHA256:   planSHA,
				completeness: comp,
				planTrials:   planTrials,
				data: &analysis.TrialData{
					Plan: planDoc,
					Run: map[string]any{
						"run_id":      rid,
						"trial_id":    tid,
						"plan_sha256": planSHA,
						"relation":    "initial",
					},
					Summary: map[string]any{
						"completeness": comp,
						"counts":       map[string]any{},
					},
				},
			})
		}

		// Oracle: every trial has >=1 attempt AND its chronologically latest attempt is "complete".
		wantComplete := true
		for i := 0; i < nTrials; i++ {
			att := attemptsByTrial[i]
			if len(att) == 0 || att[len(att)-1] != "complete" {
				wantComplete = false
				break
			}
		}

		gotDB, errDB := isGroupComplete(dbGroup)
		if errDB != nil {
			rt.Fatalf("isGroupComplete(dbGroup) err=%v", errDB)
		}
		if gotDB != wantComplete {
			rt.Fatalf("isGroupComplete(dbGroup)=%v, want %v (attempts=%v)", gotDB, wantComplete, attemptsByTrial)
		}

		gotTD, errTD := isGroupComplete(tdGroup)
		if errTD != nil {
			rt.Fatalf("isGroupComplete(tdGroup) err=%v", errTD)
		}
		if gotTD != wantComplete {
			rt.Fatalf("isGroupComplete(tdGroup)=%v, want %v (attempts=%v)", gotTD, wantComplete, attemptsByTrial)
		}
	})
}

// INF-696-progress-02: progress_typed_map_decoding_accepts_context_speed_enums_rejects_unknown
func TestPropProgressTypedMapDecodingContextSpeedEnums(t *testing.T) {
	validWSActions := []string{
		"device_check", "prepare_candidate", "bind", "freeze_plan",
		"run", "speed_results", "report", "done",
	}
	validPhases := []string{
		"preflight_missing", "candidate_missing", "bound_missing", "plan_missing",
		"run_missing", "run_incomplete", "run_complete", "results_available",
	}
	validBundleActions := []string{
		"device_check", "prepare_candidate", "bind", "freeze_plan",
		"run", "resume", "speed_results", "none",
	}

	unknownGen := func(valid []string) *rapid.Generator[string] {
		return rapid.OneOf(
			rapid.SampledFrom([]string{"", "unknown_enum", "plan_ready", "speed_pending", "freeze", "PLAN_MISSING"}),
			rapid.StringMatching(`[a-z_]{3,14}`),
		).Filter(func(s string) bool {
			return !slices.Contains(valid, s)
		})
	}

	rapid.Check(t, func(rt *rapid.T) {
		// 1. Test bundleProgressFromMap directly.
		validPhase := rapid.Bool().Draw(rt, "validPhase")
		var phase string
		if validPhase {
			phase = rapid.SampledFrom(validPhases).Draw(rt, "phase")
		} else {
			phase = unknownGen(validPhases).Draw(rt, "badPhase")
		}

		validBAct := rapid.Bool().Draw(rt, "validBAct")
		var bAct string
		if validBAct {
			bAct = rapid.SampledFrom(validBundleActions).Draw(rt, "bAct")
		} else {
			bAct = unknownGen(validBundleActions).Draw(rt, "badBAct")
		}

		bundleName := rapid.SampledFrom([]string{"zh-core", "zh-context-speed", "zh-smoke"}).Draw(rt, "bundleName")
		var candPath any
		if rapid.Bool().Draw(rt, "hasCand") {
			candPath = "/ws/candidates/c1/candidate.toml"
		}
		var boundPath any
		if rapid.Bool().Draw(rt, "hasBound") {
			boundPath = "/ws/bound/b1/config.json"
		}
		var bNextCmd any
		if rapid.Bool().Draw(rt, "hasBNextCmd") {
			bNextCmd = "inferyard run --plan /ws/plan.json"
		}
		var blockedReason any
		if rapid.Bool().Draw(rt, "hasBlocked") {
			blockedReason = "batch_plan_not_finished"
		}
		runCount := rapid.IntRange(0, 3).Draw(rt, "runCount")
		rawRuns := make([]map[string]any, runCount)
		for i := 0; i < runCount; i++ {
			rawRuns[i] = map[string]any{
				"path":     fmt.Sprintf("/ws/results/run-%d", i),
				"complete": rapid.Bool().Draw(rt, fmt.Sprintf("rComp_%d", i)),
				"sealed":   rapid.Bool().Draw(rt, fmt.Sprintf("rSeal_%d", i)),
			}
		}

		bMap := map[string]any{
			"bundle":         bundleName,
			"phase":          phase,
			"candidate_path": candPath,
			"bound_path":     boundPath,
			"runs":           rawRuns,
			"next_action":    bAct,
			"next_command":   bNextCmd,
			"blocked_reason": blockedReason,
		}
		bp, bErr := bundleProgressFromMap(bMap)
		wantBOK := validPhase && validBAct
		if (bErr == nil) != wantBOK {
			rt.Fatalf("bundleProgressFromMap(phase=%q, action=%q) err=%v, wantOK=%v", phase, bAct, bErr, wantBOK)
		}
		if bErr == nil {
			if bp.Bundle != bundleName || bp.Phase != phase || bp.NextAction != bAct || len(bp.Runs) != runCount {
				rt.Fatalf("bundleProgressFromMap field mismatch: got %+v", bp)
			}
		}

		// 2. Test workspaceProgressFromMap with valid vs unknown next_action.
		validWSAct := rapid.Bool().Draw(rt, "validWSAct")
		var wsAct string
		if validWSAct {
			wsAct = rapid.SampledFrom(validWSActions).Draw(rt, "wsAct")
		} else {
			wsAct = unknownGen(validWSActions).Draw(rt, "badWSAct")
		}

		repStatus := "missing"
		var repPath any
		repRuns := []string{}
		var wsNextCmd any = "inferyard next"
		defComplete := false
		if wsAct == "done" {
			repStatus = "present"
			repPath = "/ws/report/studio.json"
			repRuns = []string{"/ws/results/r1"}
			wsNextCmd = nil
			defComplete = true
		}

		validBundle := map[string]any{
			"bundle":         "zh-context-speed",
			"phase":          rapid.SampledFrom(validPhases).Draw(rt, "wsBundlePhase"),
			"candidate_path": nil,
			"bound_path":     nil,
			"runs":           []map[string]any{},
			"next_action":    rapid.SampledFrom(validBundleActions).Draw(rt, "wsBundleAct"),
			"next_command":   nil,
			"blocked_reason": nil,
		}
		wsDoc := map[string]any{
			"kind":                   "progress",
			"progress_version":       ProgressVersion,
			"workspace":              "/tmp/ws",
			"device_preflight":       map[string]any{"status": "ok", "path": "/tmp/ws/preflight/device-preflight.json"},
			"bundles":                []map[string]any{validBundle},
			"report":                 map[string]any{"status": repStatus, "path": repPath, "runs": repRuns},
			"next_action":            wsAct,
			"next_command":           wsNextCmd,
			"default_scope_complete": defComplete,
		}

		wp, wsErr := workspaceProgressFromMap(wsDoc)
		if (wsErr == nil) != validWSAct {
			rt.Fatalf("workspaceProgressFromMap(next_action=%q) err=%v, wantOK=%v", wsAct, wsErr, validWSAct)
		}
		if wsErr == nil {
			if wp.NextAction != wsAct || wp.Workspace != "/tmp/ws" || len(wp.Bundles) != 1 || wp.DefaultScopeComplete != defComplete {
				rt.Fatalf("workspaceProgressFromMap field mismatch: got %+v", wp)
			}
		}
	})
}

// INF-SUI2-332a6e03-07: shared_results_root_workspace_isolation
func TestPropSharedResultsRootWorkspaceIsolation(t *testing.T) {
	rawTmp := t.TempDir()
	root, err := resolveNonStrict(rawTmp)
	if err != nil {
		t.Fatalf("resolveNonStrict: %v", err)
	}
	iter := 0

	rapid.Check(t, func(rt *rapid.T) {
		iter++
		baseName := rapid.StringMatching(`[a-z]{2,8}`).Draw(rt, "baseName")
		collisionSuffix := rapid.SampledFrom([]string{"2", "-copy", "_ext", ".alt", "prod"}).Draw(rt, "suffix")

		iterDir := filepath.Join(root, fmt.Sprintf("i%d", iter))
		ws := filepath.Join(iterDir, baseName)
		sibling := ws + collisionSuffix
		other := filepath.Join(iterDir, "other-"+baseName)
		for _, d := range []string{
			filepath.Join(ws, "bundles"),
			filepath.Join(ws, "bound", "c1"),
			filepath.Join(sibling, "bundles"),
			filepath.Join(sibling, "bound", "c1"),
			filepath.Join(other, "bound"),
		} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				rt.Fatalf("mkdir %s: %v", d, err)
			}
		}

		wsBundle := filepath.Join(ws, "bundles", "zh-core.json")
		siblingBundle := filepath.Join(sibling, "bundles", "zh-core.json")
		subseg := rapid.StringMatching(`[a-z0-9_-]{1,8}`).Draw(rt, "subseg")

		type pathChoice struct {
			path    string
			inWS    bool
			label   string
		}
		choices := []pathChoice{
			{path: ws, inWS: true, label: "ws_root"},
			{path: filepath.Join(ws, "bound", subseg), inWS: true, label: "ws_nested"},
			{path: wsBundle, inWS: true, label: "ws_bundle"},
			{path: sibling, inWS: false, label: "sibling_prefix_collision"},
			{path: filepath.Join(sibling, "bound", subseg), inWS: false, label: "sibling_nested"},
			{path: siblingBundle, inWS: false, label: "sibling_bundle"},
			{path: filepath.Join(other, subseg), inWS: false, label: "other_dir"},
			{path: filepath.Join("bound", subseg), inWS: false, label: "relative_sub"},
			{path: filepath.Join("..", baseName, "bound"), inWS: false, label: "relative_dotdot"},
			{path: "", inWS: false, label: "empty"},
		}

		nBindings := rapid.IntRange(0, 3).Draw(rt, "nBindings")
		rawBindings := make([]any, 0, nBindings)
		metaBindings := make([]string, 0, nBindings)
		anyBindingInWS := false
		for i := 0; i < nBindings; i++ {
			ch := rapid.SampledFrom(choices).Draw(rt, fmt.Sprintf("bind_%d", i))
			if ch.inWS {
				anyBindingInWS = true
			}
			rawBindings = append(rawBindings, map[string]any{"source_directory": ch.path})
			if ch.path != "" {
				metaBindings = append(metaBindings, ch.path)
			}
		}

		plan := map[string]any{"runtime_bindings": rawBindings}
		if got := planBelongsToWorkspace(ws, plan); got != anyBindingInWS {
			rt.Fatalf("planBelongsToWorkspace(ws=%q, bindings=%v)=%v, want %v", ws, metaBindings, got, anyBindingInWS)
		}

		cfgBundleChoice := rapid.SampledFrom(choices).Draw(rt, "cfgBundle")
		cfg := map[string]any{
			"bundle": map[string]any{"path": cfgBundleChoice.path},
		}
		wantRunInWS := anyBindingInWS || cfgBundleChoice.inWS

		gotRun := runBelongsToWorkspace(ws, wsBundle, plan, cfg)
		gotMeta := runMetaBelongsToWorkspace(ws, wsBundle, metaBindings, cfgBundleChoice.path)

		if gotRun != wantRunInWS {
			rt.Fatalf("runBelongsToWorkspace(ws=%q, bindings=%v, cfgBundle=%q[%s])=%v, want %v",
				ws, metaBindings, cfgBundleChoice.path, cfgBundleChoice.label, gotRun, wantRunInWS)
		}
		if gotMeta != wantRunInWS {
			rt.Fatalf("runMetaBelongsToWorkspace(ws=%q, bindings=%v, cfgBundle=%q[%s])=%v, want %v",
				ws, metaBindings, cfgBundleChoice.path, cfgBundleChoice.label, gotMeta, wantRunInWS)
		}
		if gotRun != gotMeta {
			rt.Fatalf("runBelongsToWorkspace (%v) != runMetaBelongsToWorkspace (%v)", gotRun, gotMeta)
		}
	})
}
