package pages

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
	"pgregory.net/rapid"
)

func formatInstantWithOffset(t time.Time, offsetHours int, withNano bool) string {
	loc := time.FixedZone(fmt.Sprintf("UTC%+d", offsetHours), offsetHours*3600)
	if offsetHours == 0 {
		loc = time.UTC
	}
	inLoc := t.In(loc)
	if withNano {
		return inLoc.Format(time.RFC3339Nano)
	}
	return inLoc.Truncate(time.Second).Format(time.RFC3339)
}

// INF-696-studio-pages-03: feedback timestamps and visibleRemoteDownloads compare by chronological instant regardless of timezone offset or fractional digits.
func TestPropFeedbackAndRemoteDownloadTimestampsCompareByInstant(t *testing.T) {
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	rapid.Check(t, func(rt *rapid.T) {
		secA := rapid.IntRange(0, 7200).Draw(rt, "secA")
		nsA := rapid.SampledFrom([]int{0, 123000000, 500000000, 999000000}).Draw(rt, "nsA")
		offA := rapid.IntRange(-12, 14).Draw(rt, "offA")
		secB := rapid.IntRange(0, 7200).Draw(rt, "secB")
		nsB := rapid.SampledFrom([]int{0, 123000000, 500000000, 999000000}).Draw(rt, "nsB")
		offB := rapid.IntRange(-12, 14).Draw(rt, "offB")

		tA := base.Add(time.Duration(secA)*time.Second + time.Duration(nsA))
		tB := base.Add(time.Duration(secB)*time.Second + time.Duration(nsB))
		sA := formatInstantWithOffset(tA, offA, nsA != 0)
		sB := formatInstantWithOffset(tB, offB, nsB != 0)

		pa, okA := parseFeedbackTimestamp(sA)
		pb, okB := parseFeedbackTimestamp(sB)
		if !okA || !okB || !pa.Equal(tA) || !pb.Equal(tB) {
			rt.Fatalf("parseFeedbackTimestamp failed: (%v,%v) vs (%v,%v)", pa, okA, pb, okB)
		}
		if got, want := compareFeedbackTimestamps(sA, sB), tA.Compare(tB); got != want {
			rt.Fatalf("compareFeedbackTimestamps(%q, %q)=%d want=%d", sA, sB, got, want)
		}

		// pickNewerFeedbackError chooses chronologically maximum instant regardless of input order when distinct.
		if !tA.Equal(tB) {
			errA := recentFeedbackError{headline: "A"}
			errB := recentFeedbackError{headline: "B"}
			got1, ok1 := pickNewerFeedbackError(errA, sA, true, errB, sB, true)
			got2, ok2 := pickNewerFeedbackError(errB, sB, true, errA, sA, true)
			wantHL := pick(tA.After(tB), "A", "B")
			if !ok1 || !ok2 || got1.headline != wantHL || got2.headline != wantHL {
				rt.Fatalf("pickNewerFeedbackError order-dependent or wrong: (%q,%q) want %q", got1.headline, got2.headline, wantHL)
			}
		}

		// visibleRemoteDownloads picks chronologically newest failed entry for duplicate dedup key regardless of slice order.
		if !tA.Equal(tB) {
			wantID := pick(tA.After(tB), "rd-a", "rd-b")
			d1 := core.RemoteDownloadTask{TaskID: "rd-a", Kind: "model", Title: "m", SourceURL: "https://ex/m", State: "failed", StartedAt: sA}
			d2 := core.RemoteDownloadTask{TaskID: "rd-b", Kind: "model", Title: "m", SourceURL: "https://ex/m", State: "failed", StartedAt: sB}
			vis1 := visibleRemoteDownloads([]core.RemoteDownloadTask{d1, d2}, map[string]string{})
			vis2 := visibleRemoteDownloads([]core.RemoteDownloadTask{d2, d1}, map[string]string{})
			if len(vis1) != 1 || len(vis2) != 1 || vis1[0].TaskID != wantID || vis2[0].TaskID != wantID {
				rt.Fatalf("visibleRemoteDownloads wrong: vis1=%+v vis2=%+v want=%q", vis1, vis2, wantID)
			}
		}
	})
}

// INF-696-studio-pages-07: remoteView never suppresses local engine-ineligible or download notifications.
func TestPropRemoteViewNeverSuppressesLocalNotifications(t *testing.T) {
	pages := []string{"overview", "engines", "models", "benchmarks", "reports"}
	dlKinds := []string{"model", "engine"}
	dlStates := []string{"done", "failed"}

	rapid.Check(t, func(rt *rapid.T) {
		isRemote := rapid.Bool().Draw(rt, "isRemote")
		page := rapid.SampledFrom(pages).Draw(rt, "page")
		dlKind := rapid.SampledFrom(dlKinds).Draw(rt, "dlKind")
		dlState := rapid.SampledFrom(dlStates).Draw(rt, "dlState")

		s, _ := newRemoteTargetTestState()
		s.selected = page
		s.engine = "llama-cpp"
		if isRemote {
			s.nodes.activeID = "node-a"
		} else {
			s.nodes.activeID = core.LocalNodeID
		}

		// 1. Local engine.check ineligible notification.
		s.ingestCoreEvent(core.Event{
			Type: "engine.check",
			Data: json.RawMessage(`{"engine":"llama-cpp","eligibility":{"state":"ineligible","reason":"missing_dep"}}`),
		})
		engNotifCount := len(s.notifications().items)
		wantEngSuppressed := !isRemote && page == "engines"
		if wantEngSuppressed && engNotifCount != 0 {
			rt.Fatalf("expected local engine.check suppressed on local engines page, got %d", engNotifCount)
		}
		if !wantEngSuppressed && engNotifCount == 0 {
			rt.Fatalf("local engine.check wrongly suppressed (remote=%v page=%q)", isRemote, page)
		}

		// 2. Local download.state notification.
		s.notifs = nil
		s.ingestDownloadStateEvent(core.DownloadTask{TaskId: "dl-p", Kind: dlKind, State: dlState, DisplayName: "item"})
		dlNotifCount := len(s.notifications().items)
		isEngine := core.IsEngineDownloadKind(dlKind)
		failed := dlState == "failed"
		wantDLSuppressed := !isRemote && ((isEngine && page == "engines") || (!isEngine && page == "models") || (!failed && page == "overview"))
		if wantDLSuppressed && dlNotifCount != 0 {
			rt.Fatalf("expected download notif suppressed locally (page=%q kind=%q state=%q), got %d", page, dlKind, dlState, dlNotifCount)
		}
		if !wantDLSuppressed && dlNotifCount == 0 {
			rt.Fatalf("download notif wrongly suppressed (remote=%v page=%q kind=%q state=%q)", isRemote, page, dlKind, dlState)
		}
	})
}

// INF-SUI1-148bdedf-01: recentFeedbackError routing, speedReadErrForNode isolation, non-mutating enrichDownloadFeedbackError, and backfillFeedbackLogTail arming.
func TestPropFeedbackRecentErrorRoutingAndLogBackfill(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// 1. speedReadErrForNode strict node isolation.
		isLocal := rapid.Bool().Draw(rt, "isLocal")
		activeNode := pick(isLocal, "", "node-a")
		openedNode := rapid.SampledFrom([]string{"", "node-a", "node-b"}).Draw(rt, "openedNode")

		s := readyState("reports")
		s.ensureSpeedWorkspace().opened = &speedTask{id: "sp-1", nodeID: openedNode}
		s.speed.readErr = core.Err("read_failed")
		s.speed.readError = "failed to read"
		gotSpeed, okSpeed := s.speedReadErrForNode(isLocal, activeNode)
		wantSpeed := (isLocal && openedNode == "") || (!isLocal && openedNode == activeNode)
		if okSpeed != wantSpeed {
			rt.Fatalf("speedReadErrForNode(local=%v active=%q opened=%q)=%v want=%v", isLocal, activeNode, openedNode, okSpeed, wantSpeed)
		}
		if okSpeed && gotSpeed.err != s.speed.readErr {
			rt.Fatalf("speedReadErrForNode returned wrong error pointer")
		}

		// 2. pickNewerFeedbackError never drops a lone error.
		a := recentFeedbackError{headline: "dl"}
		b := recentFeedbackError{headline: "run"}
		if got, ok := pickNewerFeedbackError(a, "2026-12-20T01:00:00Z", true, b, "", false); !ok || got.headline != "dl" {
			rt.Fatalf("lone A dropped: (%+v, %v)", got, ok)
		}
		if got, ok := pickNewerFeedbackError(a, "", false, b, "2026-12-20T01:00:00Z", true); !ok || got.headline != "run" {
			rt.Fatalf("lone B dropped: (%+v, %v)", got, ok)
		}

		// 3. enrichDownloadFeedbackError never mutates input *core.ApiError, preserves existing log_tail/output_tail, and is idempotent.
		hasLog := rapid.Bool().Draw(rt, "hasLog")
		hasOut := rapid.Bool().Draw(rt, "hasOut")
		snippet := rapid.SampledFrom([]string{"", "   ", "stderr: timeout"}).Draw(rt, "snippet")
		origDetails := map[string]any{"existing": "keep"}
		if hasLog {
			origDetails["log_tail"] = "orig-log"
		}
		if hasOut {
			origDetails["output_tail"] = "orig-out"
		}
		origSnapshot := maps.Clone(origDetails)
		origErr := &core.ApiError{Code: "dl_fail", Details: origDetails}
		enriched := enrichDownloadFeedbackError(origErr, snippet)
		if !maps.Equal(origErr.Details, origSnapshot) {
			rt.Fatalf("enrichDownloadFeedbackError mutated input Details: %+v vs %+v", origErr.Details, origSnapshot)
		}
		enriched2 := enrichDownloadFeedbackError(enriched, snippet)
		if !maps.Equal(enriched.Details, enriched2.Details) {
			rt.Fatalf("enrichDownloadFeedbackError not idempotent: %+v vs %+v", enriched.Details, enriched2.Details)
		}
		if hasLog && enriched.Details["log_tail"] != "orig-log" {
			rt.Fatalf("overwrote existing log_tail: %v", enriched.Details["log_tail"])
		}
		if hasOut && enriched.Details["output_tail"] != "orig-out" {
			rt.Fatalf("overwrote existing output_tail: %v", enriched.Details["output_tail"])
		}

		// 4. backfillFeedbackLogTail stays armed on empty/whitespace or mismatched key, disarms & injects on matching non-empty tail.
		fb := readyState("models")
		fb.feedbackDialog.open = true
		fb.feedbackDialog.pendingLogKey = "dl-log-1"
		fb.feedbackDialog.pendingErr = &core.ApiError{Code: "download_failed"}

		noiseEvents := rapid.SliceOfN(rapid.SampledFrom([]struct{ key, tail string }{
			{"dl-log-1", ""},
			{"dl-log-1", "  \n\t "},
			{"other-key", "non-empty tail"},
		}), 0, 5).Draw(rt, "noiseEvents")
		for _, ev := range noiseEvents {
			fb.backfillFeedbackLogTail(ev.key, ev.tail)
			if fb.feedbackDialog.pendingLogKey != "dl-log-1" {
				rt.Fatalf("backfillFeedbackLogTail disarmed prematurely on (%q, %q)", ev.key, ev.tail)
			}
		}
		fb.backfillFeedbackLogTail("dl-log-1", "real error line")
		if fb.feedbackDialog.pendingLogKey != "" || fb.feedbackDialog.pendingErr != nil {
			rt.Fatalf("backfillFeedbackLogTail failed to disarm after valid match")
		}
		if !strings.Contains(fb.feedbackDialog.diagnosticsJSON, "real error line") {
			rt.Fatalf("backfillFeedbackLogTail did not inject log_tail into diagnosticsJSON")
		}
	})
}

// INF-SUI1-c463f1cb-35: nodeUpgradeUnsupportedError distinguishes legacy_agent without mutating input ApiError.
func TestPropNodeUpgradeUnsupportedLegacyAgentClassification(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		reason := rapid.SampledFrom([]string{"legacy_agent", "", "non_uv_tool", "other"}).Draw(rt, "reason")
		unknownDir := rapid.Bool().Draw(rt, "unknownDir")
		manualCmd := rapid.SampledFrom([]string{"", "uv tool upgrade inferyard"}).Draw(rt, "manualCmd")
		extraKey := rapid.SampledFrom([]string{"node_id", "version"}).Draw(rt, "extraKey")

		details := map[string]any{
			"reason":            reason,
			"state_dir_unknown": unknownDir,
			"manual_command":    manualCmd,
			extraKey:            "val-1",
		}
		origCopy := maps.Clone(details)
		inErr := &core.ApiError{Code: "node_upgrade_unsupported", Message: "raw", Details: details}

		got := nodeUpgradeUnsupportedError(inErr)
		if !maps.Equal(inErr.Details, origCopy) || inErr.Message != "raw" {
			rt.Fatalf("nodeUpgradeUnsupportedError mutated input *core.ApiError in place")
		}
		if got.Details[extraKey] != "val-1" {
			rt.Fatalf("extra detail key %q dropped", extraKey)
		}
		if reason == "legacy_agent" {
			cmd := strings.TrimSpace(stringDetail(got.Details, "manual_command"))
			if cmd == "" {
				rt.Fatalf("legacy_agent missing non-empty manual_command")
			}
			if u, _ := got.Details["state_dir_unknown"].(bool); !u {
				rt.Fatalf("legacy_agent did not set state_dir_unknown=true")
			}
			wantMsg := l10n.TRf("nodes.upgrade.err.unsupported_legacy_agent", "command", cmd)
			if got.Message != wantMsg {
				rt.Fatalf("legacy_agent message=%q want=%q", got.Message, wantMsg)
			}
			// Must be distinct from non-legacy path with same command.
			nonLegacy := nodeUpgradeUnsupportedError(&core.ApiError{
				Code: "node_upgrade_unsupported",
				Details: map[string]any{
					"reason":            "",
					"state_dir_unknown": true,
					"manual_command":    cmd,
				},
			})
			if got.Message == nonLegacy.Message {
				rt.Fatalf("legacy_agent message collided with non-legacy unknownDir message: %q", got.Message)
			}
		}
	})
}

// INF-SUI1-d66efe8f-76: resolveErrorBannerParts deduplication, boilerplate suppression, and formatErrorDiagnostics invariants.
func TestPropErrorBannerResolutionDedupAndBoilerplateSuppression(t *testing.T) {
	codes := []string{"", "checksum_mismatch", "run_incomplete", "model_context_unsupported", "conflict", "custom_unknown_code"}

	rapid.Check(t, func(rt *rapid.T) {
		if got := formatErrorDiagnostics(nil, ""); got != "" {
			rt.Fatalf("formatErrorDiagnostics(nil)=%q want empty", got)
		}
		code := rapid.SampledFrom(codes).Draw(rt, "code")
		msgKind := rapid.SampledFrom([]int{0, 1, 2, 3}).Draw(rt, "msgKind")
		var msg string
		switch msgKind {
		case 0:
			msg = ""
		case 1:
			msg = code
		case 2:
			if known, ok := humanKnown(code); ok {
				msg = known
			} else {
				msg = code
			}
		case 3:
			msg = "unique diagnostic context detail"
		}
		lims := rapid.SliceOfN(rapid.SampledFrom([]string{"", code, "insufficient_disk_space", "xcode_clt_missing", "model_context_unsupported"}), 0, 5).Draw(rt, "lims")
		details := map[string]any{}
		if rapid.Bool().Draw(rt, "withCtx") {
			details["requested_context_size"] = 32768
			details["max_context_size"] = 8192
		}
		if rapid.Bool().Draw(rt, "withStop") {
			details["stop_reason"] = "memory_limit"
		}
		if rapid.Bool().Draw(rt, "withDetail") {
			details["detail"] = "explicit stderr line"
		}

		e := &core.ApiError{Code: code, Message: msg, Limitations: lims, Details: details}
		hl, extra, detailText, _ := resolveErrorBannerParts(e)
		_, matchedKnown := resolveErrorHeadline(e)

		if (code != "" || msg != "") && hl == "" {
			rt.Fatalf("empty headline for non-empty error %+v", e)
		}
		seen := map[string]bool{hl: true}
		for _, line := range extra {
			if seen[line] {
				rt.Fatalf("duplicate or headline-colliding extraLine %q (headline=%q extra=%v)", line, hl, extra)
			}
			seen[line] = true
		}
		if matchedKnown && strings.TrimSpace(stringDetail(details, "detail")) == "" {
			if isBoilerplateErrorMessage(code, msg, details) && detailText != "" {
				rt.Fatalf("boilerplate message leaked into detailText=%q for code=%q msg=%q", detailText, code, msg)
			}
			if detailText != "" && seen[detailText] {
				rt.Fatalf("detailText %q duplicated headline/extraLines", detailText)
			}
		}

		diag := formatErrorDiagnostics(e, "")
		if code != "" && !strings.Contains(diag, "code: "+code) {
			rt.Fatalf("formatErrorDiagnostics missing code %q in %q", code, diag)
		}
	})
}

// INF-SUI2-8e7dfa6f-33, INF-SUI2-e46e989f-36, INF-SUI2-6944442d-37:
// downloadResolved is clock-independent, strictly newest-first (i < failedIndex), and requires matching Kind/SourceUrl/DisplayName.
func TestPropDownloadResolvedClockIndependenceOrderAndSourceIdentity(t *testing.T) {
	kinds := []string{"model", "engine", "polystrata"}
	urls := []string{"https://example.com/a", "https://example.com/b"}
	names := []string{"Alpha", "Beta"}
	states := []string{"downloading", "done", "failed", "cancelled"}
	clocks := []string{"", "2020-01-01T00:00:00Z", "2026-12-20T12:00:00Z", "2099-01-01T00:00:00Z"}

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 7).Draw(rt, "n")
		failedIdx := rapid.IntRange(0, n-1).Draw(rt, "failedIdx")
		tasksA := make([]core.DownloadTask, n)
		tasksB := make([]core.DownloadTask, n)
		for i := range n {
			k := rapid.SampledFrom(kinds).Draw(rt, "k")
			u := rapid.SampledFrom(urls).Draw(rt, "u")
			nm := rapid.SampledFrom(names).Draw(rt, "nm")
			st := rapid.SampledFrom(states).Draw(rt, "st")
			if i == failedIdx {
				st = "failed"
			}
			ts1 := rapid.SampledFrom(clocks).Draw(rt, "ts1")
			ts2 := rapid.SampledFrom(clocks).Draw(rt, "ts2")
			tasksA[i] = core.DownloadTask{TaskId: string(rune('a' + i)), Kind: k, SourceUrl: u, DisplayName: nm, State: st, StartedAt: ts1}
			tasksB[i] = tasksA[i]
			tasksB[i].StartedAt = ts2
		}

		sA, sB := readyState("models"), readyState("models")
		sA.downloads, sB.downloads = tasksA, tasksB
		gotA := sA.downloadResolved(tasksA[failedIdx], failedIdx)
		gotB := sB.downloadResolved(tasksB[failedIdx], failedIdx)

		if gotA != gotB {
			rt.Fatalf("downloadResolved depended on StartedAt clock: %v vs %v", gotA, gotB)
		}

		failed := tasksA[failedIdx]
		want := false
		for i := 0; i < failedIdx; i++ {
			cand := tasksA[i]
			if cand.Kind != failed.Kind || cand.SourceUrl != failed.SourceUrl || cand.TaskId == failed.TaskId {
				continue
			}
			if failed.Kind == "polystrata" && failed.DisplayName != "" && cand.DisplayName != "" && cand.DisplayName != failed.DisplayName {
				continue
			}
			if cand.State == "downloading" || cand.State == "done" {
				want = true
				break
			}
		}
		if gotA != want {
			rt.Fatalf("downloadResolved=%v want=%v (failedIdx=%d tasks=%+v)", gotA, want, failedIdx, tasksA)
		}
	})
}
