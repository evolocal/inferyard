package pages

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func TestLiveLocaleErrorResolutionAndRemoteRPCMessageDetail(t *testing.T) {
	restoreEn := l10n.SetTestLocale(l10n.LanguageEn)
	frozenCoreErr := core.Err("cli_blocked")
	restoreEn()

	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	if headline, lines := resolveErrorBannerCopy(frozenCoreErr); headline != l10n.T(l10n.LanguageZhHans, "err.cli_blocked") || len(lines) != 0 {
		t.Fatalf("frozen core.Err resolved to headline=%q lines=%v", headline, lines)
	}

	rpcErr := &core.ApiError{Code: "local_engine_startup_mismatch", Message: "reuse_service_id flag -ngl mismatch: expected 99, got 0"}
	wantZh := l10n.T(l10n.LanguageZhHans, "err.local.startup_mismatch")
	if h, lines := resolveErrorBannerCopy(rpcErr); h != wantZh || !slices.Equal(lines, []string{rpcErr.Message}) {
		t.Fatalf("zh RPC banner = (%q, %v), want (%q, [%q])", h, lines, wantZh, rpcErr.Message)
	}
	if dlText := remoteDownloadErrorText(rpcErr); !strings.Contains(dlText, wantZh) || !strings.Contains(dlText, rpcErr.Message) {
		t.Fatalf("remoteDownloadErrorText = %q", dlText)
	}

	restoreSwitchEn := l10n.SetTestLocale(l10n.LanguageEn)
	enHead, enLines := resolveErrorBannerCopy(rpcErr)
	restoreSwitchEn()
	if enHead != l10n.T(l10n.LanguageEn, "err.local.startup_mismatch") || !slices.Equal(enLines, []string{rpcErr.Message}) {
		t.Fatalf("en RPC banner = (%q, %v)", enHead, enLines)
	}
}

func TestNewlyMappedErrorCodesContextLimitsAndConflictSubreasons(t *testing.T) {
	codes := []string{
		"local_engine_startup_mismatch", "local_engine_model_argument_mismatch", "local_engine_context_argument_mismatch",
		"local_engine_observation_unavailable", "local_engine_executable_mismatch", "local_engine_discovery_failed",
		"model_context_unsupported", "initial_service_not_idle", "service_not_idle", "protocol_probe_failed",
		"warmup_failed", "service_stop_unconfirmed", "preflight_blocked", "evidence_error", "tool_internal_error",
		"sampler_failed", "adapter_cleanup_failed", "report_export_failed", "verify_requires_artifact_directory",
		"invalid_verify_artifact", "unreadable_verify_artifact", "conflicting_verify_artifacts", "context_budget_exceeded",
		"unsupported_engine_build", "service_properties_mismatch", "experiment_wall_budget_exhausted", "operation_failed",
		"invalid_params", "unauthorized", "host_key_changed", "tunnel_port_exhausted", "task_record_write_failed",
		"output_root_outside_workspace", "run_identity_mismatch", "cli_forced_or_unfinished_exit", "batch_not_created",
		"context_speed_invalid_response", "batch_identity_mismatch", "plan_identity_mismatch", "trial_identity_mismatch",
		"context_speed_unreadable", "model_unavailable", "engine_init_invalid_response", "context_speed_report_forbidden",
	}
	conflicts := []string{"refresh_in_progress", "queue_duplicate", "output_root_outside_results", "cli_binding_failed", "request_rejected", "node_upgrade_not_needed"}

	for _, loc := range []string{l10n.LanguageZhHans, l10n.LanguageEn} {
		t.Run(loc, func(t *testing.T) {
			t.Cleanup(l10n.SetTestLocale(loc))
			for _, code := range codes {
				if msg, ok := humanKnown(code); !ok || strings.TrimSpace(msg) == "" || strings.Contains(msg, code) {
					t.Fatalf("expected known localized copy for %q, got ok=%v msg=%q", code, ok, msg)
				}
			}
			ctxErr := &core.ApiError{
				Code: "model_context_unsupported", Message: "requested context exceeds model max",
				Details: map[string]any{"requested_context_size": json.Number("131072"), "max_context_size": int64(32768)},
			}
			ctxHead, ctxLines := resolveErrorBannerCopy(ctxErr)
			if ctxHead != l10n.T(loc, "err.model_context_unsupported") || !slices.ContainsFunc(ctxLines, func(l string) bool { return strings.Contains(l, "131072") && strings.Contains(l, "32768") }) {
				t.Fatalf("unexpected context limit banner: head=%q lines=%v", ctxHead, ctxLines)
			}
			for _, reason := range conflicts {
				gotHead, _ := resolveErrorBannerCopy(core.Conflict(reason))
				if want := conflictReasonLabel(reason); want == "" || gotHead != want {
					t.Fatalf("conflict(%q) headline = %q, want %q", reason, gotHead, want)
				}
			}
			speedText := formatSpeedErrorText(&core.ApiError{Code: "context_speed_invalid_response", Message: "unexpected token at byte 42"})
			if !strings.Contains(speedText, l10n.T(loc, "err.context_speed_invalid_response")) || !strings.Contains(speedText, "unexpected token at byte 42") {
				t.Fatalf("unexpected formatSpeedErrorText: %q", speedText)
			}
		})
	}
}

func TestToastDangerAndWarningStylesInsteadOfSuccessCheckmark(t *testing.T) {
	s := readyState("services")
	s.enqueueErrorToast("Failed to copy endpoint")
	if len(s.pendingToasts) != 1 || s.pendingToasts[0].Kind != toastKindDanger || s.pendingToasts[0].Duration != 5*time.Second {
		t.Fatalf("unexpected danger toast: %+v", s.pendingToasts)
	}
	s.enqueueSimpleToast("studio-warning-toast", toastKindWarning, "Near memory limit", 4500*time.Millisecond)
	if last := s.pendingToasts[len(s.pendingToasts)-1]; last.Kind != toastKindWarning || last.Duration != 4500*time.Millisecond {
		t.Fatalf("unexpected warning toast: %+v", last)
	}

	var dangerBg, statusBg ui.Color
	var dangerGlyphPtr, checkGlyphPtr uintptr
	testUI(func(c *ui.Context) {
		tok := tokens(c)
		dbg, dfg, dIcon := toastIconColorsAndGlyph(tok, toastKindDanger)
		sbg, _, sIcon := toastIconColorsAndGlyph(tok, toastKindStatus)
		wbg, wfg, wIcon := toastIconColorsAndGlyph(tok, toastKindWarning)
		dangerBg, statusBg = dbg, sbg
		dangerGlyphPtr, checkGlyphPtr = reflect.ValueOf(dIcon).Pointer(), reflect.ValueOf(sIcon).Pointer()
		if dbg != tok.Color.Danger.SubtleBg || dfg != tok.Color.Danger.Fg {
			t.Fatalf("danger toast colors = (%v, %v)", dbg, dfg)
		}
		if wbg != tok.Color.Warning.SubtleBg || wfg != tok.Color.Warning.Fg || reflect.ValueOf(wIcon).Pointer() != reflect.ValueOf(remixicon.TriangleAlert).Pointer() {
			t.Fatal("unexpected warning toast style")
		}
		s.consumeFeedback(c)
		studioToasts(c)
	}, 900, 600).Frame()
	if dangerBg == statusBg || dangerGlyphPtr != reflect.ValueOf(remixicon.CircleAlert).Pointer() || dangerGlyphPtr == checkGlyphPtr {
		t.Fatal("danger toast must differ from status toast and use CircleAlert")
	}
}

func TestWorkAsBindsFailurePageToOriginAndNotificationsClearNeedsDecision(t *testing.T) {
	s := readyState("services")
	drain := withWindowUpdates(s, 2)
	proceed := make(chan struct{})
	s.workAs("slow-service-op", func() (string, *core.ApiError) {
		<-proceed
		return "", &core.ApiError{Code: "engine_port_in_use", Message: "port 8080 busy"}
	})
	s.selected = "reports"
	close(proceed)
	drain(t, 1)
	if s.failurePage != "services" {
		t.Fatalf("failurePage = %q, want services", s.failurePage)
	}
	tt := testUI(s.view, 1120, 800)
	tt.Frame()
	if _, ok := tt.Find(human("engine_port_in_use")); ok {
		t.Fatal("origin-bound 'services' error banner rendered on 'reports'")
	}

	s.engineState = core.EngineState{State: "failed", Origin: core.EngineOriginStandalone}
	rawEvt, _ := json.Marshal(map[string]any{"engine": map[string]any{"state": "failed", "origin": core.EngineOriginStandalone}})
	s.ingestCoreEvents([]core.Event{{Type: "engine.state", Data: rawEvt}})
	s.pushNotification(studioNotification{Key: "dl:failed:1", Title: "Model download failed", Body: "Network timeout", Kind: stateDanger, NeedsDecision: true})

	nc := s.notifications()
	if nc.unreadCount() != 2 {
		t.Fatalf("unreadCount = %d, want 2", nc.unreadCount())
	}
	var engineNotif *studioNotification
	for _, it := range nc.items {
		if it.Key == "engine:failed" {
			engineNotif = it
			break
		}
	}
	if engineNotif == nil || engineNotif.Primary == nil {
		t.Fatal("expected engine:failed notification with primary action")
	}
	engineNotif.Primary.OnClick()
	if s.selected != "services" {
		t.Fatalf("standalone engine failure notification routed to %q, want services", s.selected)
	}

	nc.bellOpen = true
	tt.Frame()
	settleMotion(tt)
	click(t, tt, l10n.TRf("notif.dismiss_title", "title", "Model download failed"))
	tt.Frame()
	if nc.unreadCount() != 1 {
		t.Fatalf("unreadCount after dismiss = %d, want 1", nc.unreadCount())
	}
	click(t, tt, l10n.TR("notif.mark_all_read"))
	tt.Frame()
	if nc.unreadCount() != 0 || len(nc.inboxItems()) != 0 {
		t.Fatalf("markAllNotificationsRead left unread=%d inbox=%d", nc.unreadCount(), len(nc.inboxItems()))
	}
}

func TestBannerDiagnosticsStandaloneCardErrorNodeErrorAndDownloadDismiss(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	diag := formatErrorDiagnostics(&core.ApiError{
		Code: "cli_blocked", Limitations: []string{"ac_power_required"},
		Details: map[string]any{"detail": "stderr line 1", "log_tail": "llama-server exited with code 1"},
	}, "")
	for _, want := range []string{"code: cli_blocked", "limitations: ac_power_required", "stderr line 1", "llama-server exited with code 1"} {
		if !strings.Contains(diag, want) {
			t.Fatalf("formatErrorDiagnostics missing %q in:\n%s", want, diag)
		}
	}

	s := readyState("models")
	s.modelsTab = modelsTabInstalled
	s.registry = core.Registry{Models: []core.ModelAsset{{Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Path: "/models/Qwen3-8B-Q4_K_M.gguf", Available: true}}}
	s.standalone.setLastError("Qwen3-8B-Q4_K_M.gguf", &core.ApiError{Code: "engine_port_in_use"})
	s.downloads = []core.DownloadTask{{
		TaskId: "upd-1", Kind: "engine_update", OutName: "vllm", DisplayName: "vLLM", State: "failed",
		Error: &core.ApiError{Code: "engine_install_failed", Details: map[string]any{"output_tail": "uv pip install failed: No matching distribution"}},
	}}

	tt := testUI(s.view, 1280, 960)
	tt.Frame()
	settleMotion(tt)
	requireFind(t, tt, human("engine_port_in_use"))
	click(t, tt, l10n.TR("models.serve.action.dismiss_error")+" · Qwen3-8B-Q4_K_M.gguf")
	tt.Frame()
	if s.standalone.lastErrors["Qwen3-8B-Q4_K_M.gguf"] != nil {
		t.Fatal("dismiss did not clear standalone.lastErrors")
	}

	// Engine tasks stay off the Models page and surface on the Engines page.
	if _, ok := tt.Find("uv pip install failed: No matching distribution"); ok {
		t.Fatal("engine_update task leaked onto the Models page")
	}
	s.selected = "engines"
	tt.Frame()
	settleMotion(tt)
	requireFind(t, tt, "uv pip install failed: No matching distribution")
	if _, ok := tt.Find("output_tail"); ok {
		t.Fatal("raw English key 'output_tail' leaked via kvview")
	}
	click(t, tt, l10n.TR("downloads.action.dismiss")+" · vLLM")
	tt.Frame()
	if len(s.orderedDownloads()) != 0 || len(s.activeDownloads()) != 0 {
		t.Fatal("dismiss did not hide failed engine_update task")
	}

	s.nodes.snapshots = twoNodeSnapshots("Mac", "node-ssh", "SSH Box", false)
	s.nodes.snapshots[1].Record.Platform = "linux/amd64"
	s.nodes.snapshots[1].LastProbeErr = &core.ApiError{Code: "host_key_changed", Message: "REMOTE HOST IDENTIFICATION HAS CHANGED"}
	s.openNodeConfig("node-ssh")
	tt.Frame()
	settleMotion(tt)
	requireFind(t, tt, human("host_key_changed"))
}

func TestFailedManagedCardSweepDetailAndDismissibleBanners(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	svcState := readyState("services")
	svcState.engineState = core.EngineState{State: "failed", Error: &core.ApiError{Code: "engine_start_failed", Message: "CUDA error: out of memory"}}
	ttSvc := testUI(svcState.view, 1120, 800)
	ttSvc.Frame()
	requireFind(t, ttSvc, l10n.TR("services.failed.title"))
	requireFind(t, ttSvc, human("engine_start_failed"))
	requireFind(t, ttSvc, "CUDA error: out of memory")
	requireRole(t, ttSvc, ui.RoleButton, l10n.TR("common.error.copy_diagnostics"))

	svcState.engineState = core.EngineState{State: "stopped"}
	svcState.failure, svcState.failurePage = &core.ApiError{Code: "cli_error", Details: map[string]any{"detail": "stderr: invalid config"}}, "services"
	ttSvc.Frame()
	settleMotion(ttSvc)
	requireFind(t, ttSvc, "stderr: invalid config")
	click(t, ttSvc, l10n.TR("dashboard.feedback.close"))
	ttSvc.Frame()
	if svcState.failure != nil {
		t.Fatal("clicking × did not clear s.failure")
	}

	spdState := readyState("reports")
	spdState.speed = &speedWorkspace{
		opened:    &speedTask{id: "spd-1", model: "Qwen3-8B", engine: "llama-cpp", stage: speedFailed},
		readError: "corrupt result",
		readErr:   &core.ApiError{Code: "context_speed_unreadable", Message: "truncated json"},
	}
	ttSpd := testUI(spdState.view, 1120, 800)
	ttSpd.Frame()
	requireRole(t, ttSpd, ui.RoleButton, l10n.TR("speed.action.retry_read"))
	click(t, ttSpd, l10n.TR("dashboard.feedback.close"))
	ttSpd.Frame()
	if spdState.speed.readError != "" || spdState.speed.readErr != nil {
		t.Fatal("clicking × did not clear speed readError and readErr")
	}

	swpState := readyState("benchmarks")
	rec := core.SweepRecord{
		ID: "swp-test-1", State: core.SweepStateCompleted, Bundle: "zh-core", SpeedFloorTPS: 10,
		Axes: []core.SweepAxis{{Field: "context_size"}},
		Items: []core.SweepItem{{
			SweepPlanItem: core.SweepPlanItem{Index: 0, Status: core.SweepItemFailed, Values: map[core.RunParamField]string{"context_size": "32768"}},
			Error: &core.ApiError{
				Code: "conflict", Limitations: []string{"ac_power_required"},
				Details: map[string]any{"reason": "cli_binding_failed", "detail": "bind check failed on port 8081", "log_tail": "server exited before ready"},
			},
		}},
	}
	swpState.sweeps = []core.SweepRecord{rec}
	swpState.sweepResultUI().openedID = rec.ID
	ttSwp := testUI(func(c *ui.Context) { swpState.sweepResultView(c) }, 1120, 800)
	ttSwp.Frame()
	for _, want := range []string{conflictReasonLabel("cli_binding_failed"), human("ac_power_required"), "bind check failed on port 8081", "server exited before ready"} {
		requireFind(t, ttSwp, want)
	}
}
