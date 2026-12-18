package pages

import (
	"encoding/json"
	"fmt"
	"image"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/community"
	"inferyard/studio/internal/core"
	sidebar "inferyard/studio/internal/design/shell"
	"inferyard/studio/internal/l10n"
)

func setupFeedbackFixture(t *testing.T, page string) *viewState {
	t.Helper()
	t.Setenv("INFERYARD_AUTH_PATH", filepath.Join(t.TempDir(), "auth.json"))
	t.Setenv("INFERYARD_SUPABASE_URL", "http://127.0.0.1:1")
	t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "pk-test")

	s := readyState(page)
	s.ctx = t.Context()
	cliVer := "0.9.5"
	s.ready.CLI = core.InferyardProbe{Status: "ready", Version: &cliVer}
	s.buildInfo = func() core.BuildInfo {
		return core.BuildInfo{Version: "0.9.5", GitCommit: "abc1234def", Dirty: false}
	}
	s.device.Snapshot = json.RawMessage(`{
		"hardware": {
			"os_version": "15.3.1",
			"cpu_model": "Apple M4 Max",
			"memory_total_bytes": 68719476736,
			"gpu": { "devices": [{ "name": "Apple M4 Max" }] }
		}
	}`)
	return s
}

func TestFeedbackDialogOpensFromErrorBannerWithRedactedDiagnostics(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	s := setupFeedbackFixture(t, "services")
	signInSharer(t, "dev_alice")

	s.engineState = core.EngineState{
		State:   "failed",
		LogPath: "/Users/alice/logs/engine.log",
		Error: &core.ApiError{
			Code:        "engine_start_failed",
			Message:     "Failed loading /Users/alice/models/qwen.gguf with --api-key=secret123",
			Limitations: []string{"context_budget_exceeded"},
			Details: map[string]any{
				"log_tail": "error: open /Users/alice/.inferyard/model.gguf failed Bearer sk-abcdefgh1234",
			},
		},
	}

	tt := renderThemed(s.view, 1120, 820)
	settleFrames(tt)

	click(t, tt, l10n.TR("feedback.action.report_issue"))
	settleFrames(tt)

	if !s.feedbackDialog.open {
		t.Fatal("expected feedback dialog to open from errorRecoveryBanner")
	}
	if s.feedbackDialog.category != community.FeedbackCategoryBug || s.feedbackDialog.errorCode != "engine_start_failed" {
		t.Fatalf("unexpected prefilled feedback state: cat=%q code=%q", s.feedbackDialog.category, s.feedbackDialog.errorCode)
	}
	if s.feedbackDialog.title == "" || strings.Contains(s.feedbackDialog.title, "alice") || strings.Contains(s.feedbackDialog.title, "secret123") {
		t.Fatalf("expected non-empty redacted title, got %q", s.feedbackDialog.title)
	}
	requireTexts(t, tt, l10n.TR("feedback.dialog.title"), "@dev_alice", l10n.TR("feedback.field.include_diagnostics"))

	// Expand diagnostics preview and verify redacted JSON is displayed without raw user path or token.
	click(t, tt, l10n.TR("feedback.preview.toggle"))
	settleFrames(tt)
	if !strings.Contains(s.feedbackDialog.diagnosticsJSON, `"error_code": "engine_start_failed"`) ||
		!strings.Contains(s.feedbackDialog.diagnosticsJSON, "~/") ||
		strings.Contains(s.feedbackDialog.diagnosticsJSON, "alice") ||
		strings.Contains(s.feedbackDialog.diagnosticsJSON, "sk-abcdefgh1234") {
		t.Fatalf("unexpected diagnostics preview JSON:\n%s", s.feedbackDialog.diagnosticsJSON)
	}
	requireFind(t, tt, s.feedbackDialog.diagnosticsJSON)
}

func TestFeedbackDialogSubmitToggleDiagnosticsAndReceipt(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	s := setupFeedbackFixture(t, "overview")

	var gotUA, gotAuth, gotAPIKey string
	requests := make(chan community.FeedbackPayload, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/functions/v1/inferyard-feedback" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		gotUA = r.Header.Get("User-Agent")
		gotAuth = r.Header.Get("Authorization")
		gotAPIKey = r.Header.Get("apikey")
		var body community.FeedbackPayload
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
		}
		requests <- body
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"outcome":"created","ticket_id":42,"status":"open","workspace_url":"https://evolocal.ai/me#feedback-42"}`))
	}))
	defer srv.Close()
	t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
	signInSharer(t, "alex-lab")

	pending := shareUpdates(s)
	tt := renderThemed(s.view, 1120, 820)
	settleFrames(tt)

	// Open general feedback dialog and verify toggle off omits diagnostics on buildPayload.
	s.openFeedbackDialogGeneral()
	settleFrames(tt)

	click(t, tt, l10n.TR("feedback.category.feature"))
	settleFrames(tt)
	if s.feedbackDialog.category != community.FeedbackCategoryFeature {
		t.Fatalf("expected category feature, got %q", s.feedbackDialog.category)
	}

	// Uncheck diagnostics and confirm buildPayload omits diagnostics.
	click(t, tt, l10n.TR("feedback.field.include_diagnostics"))
	settleFrames(tt)
	if s.feedbackDialog.includeDiagnostics {
		t.Fatal("expected checkbox toggle to disable diagnostics")
	}
	if pNoDiag := s.feedbackDialog.buildPayload(); pNoDiag.Diagnostics != nil {
		t.Fatalf("expected nil diagnostics when unchecked, got %+v", pNoDiag.Diagnostics)
	}

	// Re-enable diagnostics, fill title/description, and submit.
	click(t, tt, l10n.TR("feedback.field.include_diagnostics"))
	settleFrames(tt)
	s.feedbackDialog.title = "Support Qwen3.6 preset"
	s.feedbackDialog.description = "Add default 32K context preset for Apple Silicon"
	settleFrames(tt)

	click(t, tt, l10n.TR("feedback.action.submit"))
	waitShareUpdate(t, pending)
	settleFrames(tt)

	requireTexts(t, tt, l10n.TR("feedback.receipt.title"), "#42", l10n.TR("feedback.receipt.open_space"))
	if len(requests) != 1 {
		t.Fatalf("expected 1 request, got %d", len(requests))
	}
	p := <-requests
	if p.SchemaVersion != community.FeedbackSchemaVersion || p.Source != community.FeedbackSourceStudio ||
		p.Category != community.FeedbackCategoryFeature || p.Title != "Support Qwen3.6 preset" ||
		p.HardwareLabel != "Apple M4 Max · 64GB" || p.HardwareClass != "apple-m4-max-64gb" ||
		p.Diagnostics == nil || p.Diagnostics.StudioVersion != "0.9.5" || p.Diagnostics.CLIVersion != "0.9.5" {
		t.Fatalf("unexpected feedback payload sent to server: %+v", p)
	}
	if gotUA != "InferYard-Studio/1" || gotAuth != "Bearer test-alex-lab" || gotAPIKey != "pk-test" {
		t.Fatalf("unexpected headers: ua=%q auth=%q apikey=%q", gotUA, gotAuth, gotAPIKey)
	}
}

func setupRemoteFeedbackNodesFixture(t *testing.T) *viewState {
	t.Helper()
	s := setupFeedbackFixture(t, "overview")
	localNode := core.NodeSnapshot{
		Record: core.NodeRecord{
			NodeID: core.LocalNodeID, DisplayName: "Mac M4 Max",
			OS: "darwin", Arch: "arm64", Platform: "darwin/arm64",
			CLIVersion: "0.9.5", Transport: core.NodeTransportLocal,
		},
		Online:         true,
		DeviceSnapshot: s.device,
	}
	winNode := core.NodeSnapshot{
		Record: core.NodeRecord{
			NodeID: testWinNodeID, DisplayName: "Win-RTX4090", Hostname: "DESKTOP-RTX4090",
			OS: "windows", Arch: "amd64", Platform: "windows/amd64",
			CLIVersion: "0.9.2", Transport: core.NodeTransportMTLS,
		},
		Online: true,
		DeviceSnapshot: core.DeviceResponse{
			Snapshot: testNodeDeviceJSON("windows", "amd64", "AMD Ryzen 9 7950X", 64, "NVIDIA GeForce RTX 4090", 24, 1),
		},
	}
	linuxH100Node := core.NodeSnapshot{
		Record: core.NodeRecord{
			NodeID: testCloudNodeID, DisplayName: "Lab-H100", Hostname: "gpu-node-h100",
			OS: "linux", Arch: "amd64", Platform: "linux/amd64",
			CLIVersion: "0.9.1", Transport: core.NodeTransportMTLS,
		},
		Online: false,
		LastProbeErr: &core.ApiError{
			Code:    "remote_probe_failed",
			Message: "Failed reaching Linux H100 agent",
		},
		DeviceSnapshot: core.DeviceResponse{
			Snapshot: testNodeDeviceJSON("linux", "amd64", "AMD EPYC 9354", 256, "NVIDIA H100 PCIe", 80, 2),
		},
	}
	unknownRemoteNode := core.NodeSnapshot{
		Record: core.NodeRecord{
			NodeID: "node-remote-unknown", DisplayName: "Unprobed-Node",
			Transport: core.NodeTransportMTLS,
		},
		Online: false,
		LastProbeErr: &core.ApiError{
			Code:    "remote_unreachable",
			Message: "Agent handshake timed out",
		},
	}
	s.nodes.snapshots = []core.NodeSnapshot{localNode, winNode, linuxH100Node, unknownRemoteNode}
	s.nodes.activeID = testWinNodeID
	return s
}

func TestFeedbackDialogFromNodeConfigDrawerStacksOnTopAndAttributesDrawerNode(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	s := setupRemoteFeedbackNodesFixture(t)
	signInSharer(t, "dev_remote")

	// Active view is Windows RTX 4090, while config drawer inspects Linux H100.
	s.openNodeConfig(testCloudNodeID)
	tt := renderThemed(s.view, 1120, 820)
	settleFrames(tt)

	click(t, tt, l10n.TR("feedback.action.report_issue"))
	settleFrames(tt)

	if !s.feedbackDialog.open || s.feedbackDialog.diagnostics == nil {
		t.Fatal("expected feedback dialog to open from node config drawer error banner")
	}
	p := s.feedbackDialog.buildPayload()
	if p.OSPlatform != "linux/amd64" {
		t.Fatalf("OSPlatform = %q, want linux/amd64", p.OSPlatform)
	}
	if p.Diagnostics == nil || p.Diagnostics.OS != "linux" || p.Diagnostics.Arch != "amd64" || p.Diagnostics.CLIVersion != "0.9.1" {
		t.Fatalf("expected drawer Linux node platform/CLI, got %+v", p.Diagnostics)
	}
	if !strings.Contains(p.HardwareLabel, "NVIDIA H100 PCIe") ||
		len(p.Diagnostics.GPUs) != 1 || p.Diagnostics.GPUs[0] != "NVIDIA H100 PCIe" {
		t.Fatalf("expected drawer Linux H100 hardware, got label=%q gpus=%v", p.HardwareLabel, p.Diagnostics.GPUs)
	}
	if strings.Contains(s.feedbackDialog.diagnosticsJSON, "RTX 4090") ||
		strings.Contains(s.feedbackDialog.diagnosticsJSON, "Apple M4 Max") ||
		strings.Contains(s.feedbackDialog.diagnosticsJSON, `"windows"`) ||
		strings.Contains(s.feedbackDialog.diagnosticsJSON, `"darwin"`) {
		t.Fatalf("drawer diagnostics mixed active Windows or local host metadata:\n%s", s.feedbackDialog.diagnosticsJSON)
	}

	// Feedback modal must stack above the open node config drawer and receive pointer clicks.
	if !s.feedbackDialog.includeDiagnostics {
		t.Fatal("expected includeDiagnostics initially true")
	}
	click(t, tt, l10n.TR("feedback.field.include_diagnostics"))
	settleFrames(tt)
	if s.feedbackDialog.includeDiagnostics {
		t.Fatal("expected clicking diagnostics toggle on feedback modal above node config drawer to set includeDiagnostics=false")
	}
	click(t, tt, l10n.TR("common.cancel"))
	settleFrames(tt)
	if s.feedbackDialog.open {
		t.Fatal("expected clicking Cancel on feedback modal above node config drawer to close dialog")
	}

	// When a remote node lacks platform/hardware snapshots, omit them instead of falling back to local or active node.
	s.openNodeConfig("node-remote-unknown")
	settleFrames(tt)
	click(t, tt, l10n.TR("feedback.action.report_issue"))
	settleFrames(tt)
	if !s.feedbackDialog.open || s.feedbackDialog.diagnostics == nil {
		t.Fatal("expected feedback dialog to open for unprobed remote node")
	}
	pUnknown := s.feedbackDialog.buildPayload()
	if pUnknown.OSPlatform != "" || pUnknown.HardwareLabel != "" || pUnknown.HardwareClass != "" {
		t.Fatalf("expected missing remote platform/hardware omitted, got platform=%q label=%q class=%q",
			pUnknown.OSPlatform, pUnknown.HardwareLabel, pUnknown.HardwareClass)
	}
	if d := pUnknown.Diagnostics; d == nil || d.OS != "" || d.Arch != "" || d.OSVersion != "" ||
		d.CPU != "" || d.MemoryGB != 0 || len(d.GPUs) != 0 || d.CLIVersion != "" {
		t.Fatalf("expected unprobed remote node diagnostics to omit platform/hardware/CLI, got %+v", d)
	}
}

func feedbackDialogHeadingInk(im *image.RGBA, r ui.Rect) int {
	x0 := max(0, int(r.X))
	y0 := max(0, int(r.Y))
	x1 := min(im.Bounds().Max.X, int(r.X+r.W))
	y1 := min(im.Bounds().Max.Y, int(r.Y+r.H))
	if x1 <= x0 || y1 <= y0 {
		return 0
	}
	bg := im.RGBAAt(x0, y0)
	n := 0
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			c := im.RGBAAt(x, y)
			dr := int(c.R) - int(bg.R)
			dg := int(c.G) - int(bg.G)
			db := int(c.B) - int(bg.B)
			if dr < -40 || dr > 40 || dg < -40 || dg > 40 || db < -40 || db > 40 {
				n++
			}
		}
	}
	return n
}

func TestFeedbackDialogTypingAndBackgroundRefreshDoNotReplayPopupOrStealFocus(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	s := setupFeedbackFixture(t, "overview")
	signInSharer(t, "dev_alice")

	var view func()
	s.shell, view = sidebar.NewHeadless(s.shellOptions("Studio"))
	tt := ui.NewTester(func() {
		c := ui.Current()
		s.updateWindow = func(f func()) { c.Post(f) }
		view()
	}, 1120, 820)
	defer tt.Close()

	tt.Frame()
	tt.Advance(time.Second)

	s.updateView(func() { s.openFeedbackDialogGeneral() })
	tt.Frame()
	tt.Advance(time.Second)
	tt.Frame()

	titleLabel := l10n.TR("feedback.field.title")
	descLabel := l10n.TR("feedback.field.description")
	headingRect, ok := tt.Find(l10n.TR("feedback.dialog.title"))
	if !ok {
		t.Fatal("expected feedback dialog title to render")
	}
	beforeInk := feedbackDialogHeadingInk(tt.Image(), headingRect)
	if beforeInk == 0 {
		t.Fatalf("expected non-zero settled heading ink inside %+v", headingRect)
	}
	// Underlying sidebar content must remain visible through the translucent backdrop.
	if sidebarInk := feedbackDialogHeadingInk(tt.Image(), ui.Rect{X: 12, Y: 70, W: 180, H: 400}); sidebarInk == 0 {
		t.Fatal("expected underlying sidebar content to remain visible through feedback dialog backdrop")
	}

	// Typing character-by-character in Title must not bump uiRev, replay the
	// entrance animation, or drop focus from the title textbox.
	clickTextField(t, tt, titleLabel)
	tt.Frame()
	revBeforeType := s.revSig().Peek()
	for i, ch := range []string{"C", "r", "a", "s", "h"} {
		tt.Type(ch)
		tt.Frame()
		if !tt.Focused(titleLabel) {
			t.Fatalf("step %d (%q): title input lost focus after typing", i, ch)
		}
		if gotRev := s.revSig().Peek(); gotRev != revBeforeType {
			t.Fatalf("step %d (%q): typing in title triggered full view rebuild (rev %d -> %d)", i, ch, revBeforeType, gotRev)
		}
		if ink := feedbackDialogHeadingInk(tt.Image(), headingRect); ink < beforeInk/2 {
			t.Fatalf("step %d (%q): feedback dialog flashed/re-popped on title input (before=%d after=%d)", i, ch, beforeInk, ink)
		}
		wantCounter := fmt.Sprintf("%d / %d", i+1, community.MaxFeedbackTitleRunes)
		if _, found := tt.Find(wantCounter); !found {
			t.Fatalf("step %d (%q): expected live title counter %q", i, ch, wantCounter)
		}
	}
	if s.feedbackDialog.title != "Crash" {
		t.Fatalf("title = %q, want %q", s.feedbackDialog.title, "Crash")
	}

	// Typing character-by-character in Description must also stay fine-grained
	// with zero dialog re-popup or focus loss.
	clickTextField(t, tt, descLabel)
	tt.Frame()
	revBeforeDesc := s.revSig().Peek()
	for i, ch := range []string{"S", "t", "e", "p", "s"} {
		tt.Type(ch)
		tt.Frame()
		if !tt.Focused(descLabel) {
			t.Fatalf("step %d (%q): description input lost focus after typing", i, ch)
		}
		if gotRev := s.revSig().Peek(); gotRev != revBeforeDesc {
			t.Fatalf("step %d (%q): typing in description triggered full view rebuild (rev %d -> %d)", i, ch, revBeforeDesc, gotRev)
		}
		if ink := feedbackDialogHeadingInk(tt.Image(), headingRect); ink < beforeInk/2 {
			t.Fatalf("step %d (%q): feedback dialog flashed/re-popped on description input (before=%d after=%d)", i, ch, beforeInk, ink)
		}
	}
	if _, found := tt.Find(fmt.Sprintf("5 / %d", community.MaxFeedbackDescriptionRunes)); !found {
		t.Fatal("expected live description counter 5 / 4000")
	}

	// Background refresh (e.g. device.memory / notifyAsync) while typing must
	// neither replay the popup entrance nor steal focus out of the description box.
	s.updateView(func() { s.refreshing = true })
	tt.Frame()
	if ink := feedbackDialogHeadingInk(tt.Image(), headingRect); ink < beforeInk/2 {
		t.Fatalf("feedback dialog flashed/re-popped on background refresh (before=%d after=%d)", beforeInk, ink)
	}
	tt.Type(" ok")
	tt.Frame()
	if s.feedbackDialog.description != "Steps ok" {
		t.Fatalf("description after background refresh + typing = %q, want %q", s.feedbackDialog.description, "Steps ok")
	}

	// Clicking category or diagnostics checkbox inside the dialog must also
	// update in-place without replaying the popup entrance.
	click(t, tt, l10n.TR("feedback.category.feature"))
	tt.Frame()
	if ink := feedbackDialogHeadingInk(tt.Image(), headingRect); ink < beforeInk/2 {
		t.Fatalf("feedback dialog flashed/re-popped on category click (before=%d after=%d)", beforeInk, ink)
	}
	if s.feedbackDialog.category != community.FeedbackCategoryFeature {
		t.Fatalf("category = %q, want %q", s.feedbackDialog.category, community.FeedbackCategoryFeature)
	}

	click(t, tt, l10n.TR("feedback.field.include_diagnostics"))
	tt.Frame()
	if ink := feedbackDialogHeadingInk(tt.Image(), headingRect); ink < beforeInk/2 {
		t.Fatalf("feedback dialog flashed/re-popped on diagnostics toggle (before=%d after=%d)", beforeInk, ink)
	}
	if s.feedbackDialog.includeDiagnostics {
		t.Fatal("expected diagnostics toggle to become false")
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Fatalf("unexpected OwnedWrites during feedback dialog interaction: %v", w)
	}
}
