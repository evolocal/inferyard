package pages

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/modelguard"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func copySealedRunFixture(t *testing.T, dst string) {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	src := filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", "..", "internal", "reporting", "testdata", "sealed_run"))
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dst, err)
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatalf("readdir %s: %v", src, err)
	}
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(src, ent.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", ent.Name(), err)
		}
		writeTestFile(t, filepath.Join(dst, ent.Name()), raw)
	}
}

func TestWriteFlowsURLEvalDrawerValidationSubmitAndError(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	var mu sync.Mutex
	var inspectCalls, startCalls int
	var lastStart core.URLEvalRequest
	failInspect, failStart := true, true

	urlEvalStub(t, func(rawURL, _ string, _ []string) (inferyard.ModelInspectResult, *core.ApiError) {
		mu.Lock()
		inspectCalls++
		shouldFail := failInspect
		mu.Unlock()
		if shouldFail {
			return inferyard.ModelInspectResult{}, &core.ApiError{Code: "upstream_http_error", Message: "HTTP 429 rate limited"}
		}
		return urlEvalTestInspect(modelguard.Report{Verdict: modelguard.VerdictPass, CanOverride: true}), nil
	}, func(req core.URLEvalRequest) (core.URLEvalResult, *core.ApiError) {
		mu.Lock()
		startCalls++
		lastStart = req
		shouldFail := failStart
		mu.Unlock()
		if shouldFail {
			return core.URLEvalResult{}, &core.ApiError{Code: "insufficient_disk_space", Message: "not enough disk space"}
		}
		return core.URLEvalResult{
			NodeID: core.LocalNodeID, Mode: req.Mode, Suites: req.Suites,
			DownloadTask: core.DownloadTask{TaskId: "wf-url-eval-1", Kind: "model", State: "downloading"},
		}, nil
	})

	s := urlEvalTestState(t, "models")
	s.markModelsTabManual(modelsTabInstalled)
	updates, tt := t2BindRefresh(s, nil), urlEvalRenderShell(s, 1440, 900)
	defer tt.Close()

	overlayClickSettle(t, tt, tr("downloads.url_eval.entry.run"))
	t2Assert(t, s.ensureDownloadsUI().urlEvalDrawer.open, "url eval drawer should open")
	requireTexts(t, tt, tr("downloads.url_eval.drawer.title_run"), tr("downloads.url_eval.preflight_action"))

	replaceTextBoxInput(t, tt, tr("downloads.models.custom_url_label"), "http://insecure.example/model.gguf", true)
	requireTexts(t, tt, tr("downloads.validation.https_url"))
	t2Assert(t, requireRole(t, tt, ui.RoleButton, tr("downloads.url_eval.preflight_action")).Disabled, "preflight must stay disabled on invalid URL")

	replaceTextBoxInput(t, tt, tr("downloads.models.custom_url_label"), "https://hf.co/unsloth/Qwen3-8B-GGUF", true)
	requireNoTexts(t, tt, tr("downloads.validation.https_url"))
	t2Assert(t, !requireRole(t, tt, ui.RoleButton, tr("downloads.url_eval.preflight_action")).Disabled, "preflight must enable on valid HF URL")
	overlayClickSettle(t, tt, tr("downloads.url_eval.preflight_action"))
	drainNodeUpdates(t, updates, "url eval inspect error", func() bool {
		tt.Frame()
		return !s.ensureDownloadsUI().customModelResolve.resolving && s.ensureDownloadsUI().customModelResolve.errText != ""
	})
	settleFrames(tt)
	requireTexts(t, tt, "HTTP 429 rate limited")

	mu.Lock()
	failInspect = false
	mu.Unlock()
	overlayClickSettle(t, tt, tr("downloads.url_eval.preflight_action"))
	drainNodeUpdates(t, updates, "url eval inspect pass", func() bool {
		tt.Frame()
		return s.ensureDownloadsUI().urlEval.inspect != nil
	})
	settleFrames(tt)
	requireTexts(t, tt, tr("downloads.url_eval.security.pass"))

	overlayClickSettle(t, tt, tr("downloads.url_eval.mode_tab.eval"))
	settleFrames(tt)
	overlayClickSettle(t, tt, tr("downloads.url_eval.action.one_click_eval"))
	drainNodeUpdates(t, updates, "url eval submit failure", func() bool {
		tt.Frame()
		return !s.ensureDownloadsUI().urlEval.starting && s.ensureDownloadsUI().urlEval.note != ""
	})
	settleFrames(tt)
	requireTexts(t, tt, "not enough disk space")

	mu.Lock()
	failStart = false
	mu.Unlock()
	overlayClickSettle(t, tt, tr("downloads.url_eval.action.one_click_eval"))
	drainNodeUpdates(t, updates, "url eval submit success", func() bool {
		tt.Frame()
		mu.Lock()
		defer mu.Unlock()
		return startCalls == 2 && !s.ensureDownloadsUI().urlEval.starting
	})
	settleFrames(tt)
	mu.Lock()
	gotInspects, gotStarts, req := inspectCalls, startCalls, lastStart
	mu.Unlock()
	t2Assert(t, gotInspects == 2 && gotStarts == 2 && req.Mode == "eval" && req.SourceURL == "https://hf.co/unsloth/Qwen3-8B-GGUF",
		"url eval calls mismatch: inspects=%d starts=%d req=%+v", gotInspects, gotStarts, req)
}

func TestWriteFlowsModelGuardModalAdvisoryVsHeuristicOverride(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	s := newSecurityTestBaseState()
	inv := s.modelEngineInventory(s.registry.Engines)
	pending := &pendingAssetDelete{}
	view := func() {
		defer s.bindFrameViewState()()
		tok := design.TokensOf()
		ui.Column().Style(style.Width(style.Percent(100)), style.Height(style.Percent(100)), style.Background(tok.Color.Canvas), style.Padding(24), style.Gap(12)).Children(func() {
			heading(tr("models.section.installed_models"), 2)
			for _, m := range s.registry.Models {
				s.renderInstalledModelCardUnified(false, core.NodeSnapshot{}, inv, m, pending)
			}
		})
		s.renderModelSecurityModal()
	}
	tt := renderSecurityThemed(t, false, view, 1024, 800)

	t3ClickCheck(t, tt, tr("models.security.modal.action.inspect")+" · hf.co/AmbreAi/Qwen4-35B-A3B-Uncensored-GGUF:Q4_K_M", func() bool {
		return s.securityModal.open
	})
	requireTexts(t, tt, tr("models.security.modal.title.block"), "EVO-SEC-2026-0001", tr("models.security.modal.override_locked"))
	t3Assert(t, !slices.Contains(tt.Texts(), tr("models.security.modal.override_heading")), "advisory modal must not expose override controls")
	t3Assert(t, s.securityModal.report.HasAdvisoryBlock() && !s.securityModal.report.CanOverride, "advisory modal state mismatch")

	clickMatchedRole(t, tt, ui.RoleButton, tr("common.close"), true)
	settleFrames(tt)
	t3Assert(t, !s.securityModal.open, "close must dismiss advisory modal")

	overrideLaunched := false
	pyRep := testHeuristicPythonRCEReport()
	s.openModelSecurityModal(modelSecurityModalState{
		report:           pyRep,
		modelName:        "Qwen4-35B-A3B-Experimental-MLX-4bit",
		modelPath:        "/models/exp-mlx",
		sourceKind:       core.ModelSourceManaged,
		deletable:        true,
		onOverrideLaunch: func() { overrideLaunched = true },
	})
	bumpTestTester(tt)
	settleFrames(tt)
	requireTexts(t, tt, tr("models.security.modal.title.block"), tr("models.security.modal.override_heading"), "tokenization_qwen4.py")
	overlayClickSettle(t, tt, tr("models.security.modal.override_heading"))
	requireTexts(t, tt, tr("models.security.modal.override_checkbox"), tr("models.security.modal.override_confirm"))
	t3Assert(t, requireRole(t, tt, ui.RoleButton, tr("models.security.modal.override_confirm")).Disabled, "override confirm must start disabled")
	overlayClickSettle(t, tt, tr("models.security.modal.override_checkbox"))
	t3Assert(t, !requireRole(t, tt, ui.RoleButton, tr("models.security.modal.override_confirm")).Disabled, "override confirm must enable after checkbox")
	overlayClickSettle(t, tt, tr("models.security.modal.override_confirm"))
	t3Assert(t, overrideLaunched && !s.securityModal.open, "heuristic override confirm must invoke launch callback and close modal")
}

func TestWriteFlowsChatStopRegenerateDropAndRecover(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	var mode atomic.Int32
	partialReady := make(chan struct{})
	var partialOnce sync.Once

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		switch mode.Load() {
		case 1:
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Mid-stream partial output\"}}]}\n\n")
			if fl != nil {
				fl.Flush()
			}
			partialOnce.Do(func() { close(partialReady) })
			<-r.Context().Done()
		case 2:
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Regenerated full answer\"}}]}\n\n")
			_, _ = fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":8}}\n\n")
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			if fl != nil {
				fl.Flush()
			}
		case 3:
			hj, ok := w.(http.Hijacker)
			if !ok {
				http.Error(w, `{"error":{"message":"stream dropped"}}`, http.StatusBadGateway)
				return
			}
			conn, buf, err := hj.Hijack()
			if err != nil {
				return
			}
			_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n\r\ndata: {\"choices\":[{\"delta\":{\"content\":\"cut off\"}}]}\n\n")
			_ = buf.Flush()
			_ = conn.Close()
		default:
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Recovered after disconnect\"}}]}\n\n")
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			if fl != nil {
				fl.Flush()
			}
		}
	}))
	defer srv.Close()

	s, svc := t1ChatState(t, nil)
	s.managedServices = []core.EngineState{t1ChatLocalSvc("wf-chat-1", "Qwen3-8B-Q4_K_M", "qwen3-8b", srv.URL, 16384)}
	tt := testUI(s.view, 1280, 900)
	defer tt.Close()
	tt.Frame()

	mode.Store(1)
	click(t, tt, tr("chat.starter.code_title"))
	t1WaitCh(t, partialReady, "partial SSE chunk")
	t1WaitMsg(t, svc, s, tt, "streaming partial content", 2, core.ChatStatusStreaming, "Mid-stream partial output", true)
	requireRole(t, tt, ui.RoleButton, tr("chat.action.stop"))

	click(t, tt, tr("chat.action.stop"))
	t1WaitMsg(t, svc, s, tt, "chat stopped", 2, core.ChatStatusStopped, "Mid-stream partial output", false)
	t1Must(t, !s.chatIsStreaming(), "chat must stop streaming after StopChatStream")

	mode.Store(2)
	click(t, tt, tr("chat.action.regenerate"))
	t1WaitMsg(t, svc, s, tt, "regenerated reply", 2, core.ChatStatusDone, "Regenerated full answer", false)
	requireTexts(t, tt, "Regenerated full answer")

	mode.Store(3)
	s.chatSendPrompt("trigger disconnect")
	t1WaitMsg(t, svc, s, tt, "abrupt drop error", 4, core.ChatStatusError, "", false)
	requireRole(t, tt, ui.RoleButton, tr("chat.action.retry"))
	t1Must(t, strings.TrimSpace(s.activeChatSession().Messages[3].ErrorText) != "", "expected error text on abrupt disconnect")

	mode.Store(4)
	click(t, tt, tr("chat.action.retry"))
	t1WaitMsg(t, svc, s, tt, "recovered after disconnect", 4, core.ChatStatusDone, "Recovered after disconnect", false)
	requireTexts(t, tt, "Recovered after disconnect")
}

func TestWriteFlowsReportCreateFromHistory(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	ws := t.TempDir()
	runPath := filepath.Join(ws, "results", "sealed_run")
	copySealedRunFixture(t, runPath)

	svc, _ := newTestService(t, core.UserSettings{WorkspaceRoot: &ws})
	h, apiErr := svc.History()
	t3Assert(t, apiErr == nil && len(h.StandaloneRuns) == 1, "expected 1 seeded run in history: %+v err=%+v", h, apiErr)

	s := readyState("reports")
	s.ctx, s.service, s.settings, s.history = t.Context(), svc, svc.Settings(), h
	updates := t2BindRefresh(s, svc)
	tt := t3Render(t, s.view, 1280, 960)

	t3ClickCheck(t, tt, tr("reports.action.create_from_history"), func() bool { return s.reportDialogOpen })
	t3Assert(t, requireRole(t, tt, ui.RoleButton, tr("reports.dialog.create")).Disabled, "create report must be disabled with 0 runs selected")

	clickMatchedRolePrefix(t, tt, ui.RoleCheckBox, displayValue(historyModel(h.StandaloneRuns[0])), false)
	settleFrames(tt)
	t3Assert(t, s.reportChoices.Len() == 1 && !requireRole(t, tt, ui.RoleButton, tr("reports.dialog.create")).Disabled, "create report must enable after selecting 1 run")

	overlayClickSettle(t, tt, tr("reports.dialog.create"))
	drainNodeUpdates(t, updates, "create manual report", func() bool {
		tt.Frame()
		return !s.busy && !s.reportDialogOpen && s.lastManualReportID != ""
	})
	settleFrames(tt)
	t3Assert(t, s.failure == nil && s.lastManualReportID != "", "manual report creation failed: id=%q err=%+v", s.lastManualReportID, s.failure)

	repFile := filepath.Join(ws, "reports", s.lastManualReportID, "studio.json")
	rawRep, err := os.ReadFile(repFile)
	t3Assert(t, err == nil, "expected created studio.json at %s: %v", repFile, err)
	var doc map[string]any
	t3Assert(t, json.Unmarshal(rawRep, &doc) == nil && doc["kind"] == inferyard.StudioReportKind, "invalid studio.json: %s", string(rawRep))

	_, reps, rErr := svc.Reports()
	t3Assert(t, rErr == nil && slices.ContainsFunc(reps, func(r core.ReportSummary) bool { return r.ReportId == s.lastManualReportID }),
		"new report %q missing from svc.Reports(): %+v err=%+v", s.lastManualReportID, reps, rErr)
}

func TestWriteFlowsCommunitySpaceWithdrawDeleteSubAndCloseDeleteTicket(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	srv, st := t4MockCommunityServer(t, nil)
	s, pending := t4CommunityEnv(t, "space", srv.URL, 32)
	t4SignInSharer(t, "alice")

	tt := renderThemed(s.view, 1240, 920)
	defer tt.Close()
	settleFrames(tt)
	t4Wait(t, tt, pending, "", func() bool {
		return s.community.space.loadedForUserID == "id-alice" && !s.community.space.loading
	})
	requireTexts(t, tt, "Alice Dev", tr("community.space.submissions.withdraw"))

	overlayClickSettle(t, tt, tr("community.space.submissions.withdraw"))
	requireTexts(t, tt, tr("community.space.confirm.withdraw_title"))
	clickMatchedRole(t, tt, ui.RoleButton, tr("community.space.submissions.withdraw"), true)
	t4Wait(t, tt, pending, "", func() bool {
		return s.community.space.busySubID == 0 && len(s.community.space.submissions) == 1 && s.community.space.submissions[0].Status == "withdrawn"
	})
	requireTexts(t, tt, tr("community.space.submissions.status_withdrawn"), tr("community.space.submissions.delete"))

	overlayClickSettle(t, tt, tr("community.space.submissions.delete"))
	requireTexts(t, tt, tr("community.space.confirm.delete_sub_title"))
	clickMatchedRole(t, tt, ui.RoleButton, tr("community.space.submissions.delete"), true)
	t4Wait(t, tt, pending, "", func() bool {
		return s.community.space.busySubID == 0 && len(s.community.space.submissions) == 0
	})
	requireTexts(t, tt, tr("community.space.submissions.empty_title"))

	overlayClickSettle(t, tt, trf("community.space.tab.feedback", "count", 1))
	requireTexts(t, tt, "Built-in leaderboard request", tr("community.space.feedback.close"))

	t4Wait(t, tt, pending, tr("community.space.feedback.close"), func() bool {
		return s.community.space.busyTicketID == 0 && len(s.community.space.tickets) == 1 && s.community.space.tickets[0].Status == "closed"
	})
	requireTexts(t, tt, tr("community.space.feedback.status.closed"))
	requireNoRole(t, tt, ui.RoleButton, tr("community.space.feedback.close"))

	overlayClickSettle(t, tt, tr("community.space.feedback.delete"))
	requireTexts(t, tt, tr("community.space.confirm.delete_fb_title"))
	clickMatchedRole(t, tt, ui.RoleButton, tr("community.space.feedback.delete"), true)
	t4Wait(t, tt, pending, "", func() bool {
		return s.community.space.busyTicketID == 0 && len(s.community.space.tickets) == 0
	})
	requireTexts(t, tt, tr("community.space.feedback.empty_title"))

	st.mu.Lock()
	ok := st.subStatus == "withdrawn" && st.subDeleted && st.fbStatus == "closed" && st.fbDeleted
	st.mu.Unlock()
	t3Assert(t, ok, "mock community server mutations incomplete: subStatus=%q subDel=%v fbStatus=%q fbDel=%v", st.subStatus, st.subDeleted, st.fbStatus, st.fbDeleted)
}
