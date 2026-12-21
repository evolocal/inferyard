package pages

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	_ "golang.org/x/image/webp"

	"inferyard/internal/community"
	"inferyard/internal/redaction"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

const (
	maxFeedbackBreadcrumbs, maxFeedbackBreadcrumbScopes, maxFeedbackContextItems = 40, 16, 5
	feedbackThumbMaxSide, feedbackCaptureRecedeSettle                            = 240, 260 * time.Millisecond
	spaceAttachmentCacheMax, spaceAttachmentAutoLoadTicketLimit                  = 60, 6
	spaceAttachmentMaxConcurrent, spaceAttachmentMaxManualTickets                = 4, 13
)

type (
	feedbackDraftAttachment struct {
		id     uint64
		upload community.FeedbackAttachmentUpload
		thumb  *ui.Bitmap
	}
	spaceAttachmentCacheEntry struct {
		loading, queued, failed bool
		data                    []byte
		thumb                   *ui.Bitmap
		lastUsed                uint64
	}
	imageLightboxItem struct {
		Key, Filename, StoragePath string
		SizeBytes                  int64
		Width, Height              int
		Data                       []byte
		Bitmap                     *ui.Bitmap
	}
	imageLightboxState struct {
		open, fromDraft bool
		items           []imageLightboxItem
		index           int
	}
	feedbackBreadcrumbRing struct {
		mu         sync.Mutex
		byNode     map[string][]string
		lastByNode map[string]string
		nodeOrder  []string
	}
	recentFeedbackError struct {
		targetNodeID, headline, pendingLogKey string
		err                                   *core.ApiError
	}
	feedbackDialogState struct {
		open, inferredError, includeDiagnostics, dragOver, capturingWindow, submitting     bool
		category, title, description, errorCode, diagnosticsJSON, baseDiagnosticsJSON      string
		pendingLogKey, pendingTargetNodeID, pendingHeadline, attachErr, problem, authStamp string
		attachSeq, captureSeq, submitSeq                                                   uint64
		diagnostics, baseDiagnostics                                                       *community.FeedbackDiagnostics
		pendingErr                                                                         *core.ApiError
		attachments                                                                        []feedbackDraftAttachment
		result                                                                             community.FeedbackSubmitResult
	}
)

func putNonEmpty(m map[string]any, kv ...string) {
	for i := 0; i+1 < len(kv); i += 2 {
		if v := strings.TrimSpace(kv[i+1]); v != "" {
			m[kv[i]] = v
		}
	}
}
func guardClick(disabled bool, fn func()) func() {
	return func() {
		if !disabled {
			fn()
		}
	}
}
func apiErrCode(e *core.ApiError) string {
	if e != nil {
		return e.Code
	}
	return ""
}

// --- Feedback Dialog State, Diagnostics & Submit ---

func (s *viewState) nextFeedbackDialogBase() feedbackDialogState {
	if s.imageLightbox.open && s.imageLightbox.fromDraft {
		s.closeImageLightbox()
	}
	return feedbackDialogState{attachSeq: s.feedbackDialog.attachSeq, captureSeq: s.feedbackDialog.captureSeq + 1, submitSeq: s.feedbackDialog.submitSeq + 1}
}
func (s *viewState) initFeedbackDialog(diag, baseDiag *community.FeedbackDiagnostics, diagJSON, baseJSON, errCode, title string, inferred bool) {
	st := s.nextFeedbackDialogBase()
	st.open, st.category, st.errorCode, st.title, st.inferredError, st.includeDiagnostics = true, community.FeedbackCategoryBug, errCode, title, inferred, true
	st.diagnostics, st.diagnosticsJSON, st.baseDiagnostics, st.baseDiagnosticsJSON = diag, diagJSON, baseDiag, baseJSON
	s.feedbackDialog = st
}
func (s *viewState) openFeedbackDialogGeneral() {
	baseDiag := s.buildStudioFeedbackDiagnostics("", nil, "")
	baseJSON := formatFeedbackDiagnosticsJSON(baseDiag)
	if recent, ok := s.recentFeedbackErrorForGeneral(); ok && recent.err != nil {
		diag := s.buildStudioFeedbackDiagnostics(recent.targetNodeID, recent.err, recent.headline)
		s.initFeedbackDialog(diag, baseDiag, formatFeedbackDiagnosticsJSON(diag), baseJSON, strings.TrimSpace(recent.err.Code), "", true)
		s.attachPendingFeedbackLog(recent.pendingLogKey, recent.targetNodeID, recent.err, recent.headline)
		return
	}
	s.initFeedbackDialog(baseDiag, baseDiag, baseJSON, baseJSON, "", "", false)
}
func (s *viewState) openFeedbackDialogFromErrorForNode(targetNodeID string, e *core.ApiError, customHeadline string) {
	errCode, headline := strings.TrimSpace(apiErrCode(e)), strings.TrimSpace(customHeadline)
	if headline == "" && e != nil {
		headline = strings.TrimSpace(resolveErrorHeadlineText(e))
	}
	headline = cmp.Or(headline, errCode)
	diag := s.buildStudioFeedbackDiagnostics(targetNodeID, e, headline)
	s.initFeedbackDialog(diag, nil, formatFeedbackDiagnosticsJSON(diag), "", errCode, redaction.SanitizeFeedbackText(headline, community.MaxFeedbackTitleRunes, true), false)
}
func (s *viewState) attachPendingFeedbackLog(pendingLogKey, targetNodeID string, e *core.ApiError, headline string) {
	if pendingLogKey == "" || e == nil || !s.feedbackDialog.open {
		return
	}
	errCopy := *e
	s.feedbackDialog.pendingLogKey, s.feedbackDialog.pendingTargetNodeID, s.feedbackDialog.pendingErr, s.feedbackDialog.pendingHeadline = pendingLogKey, targetNodeID, &errCopy, headline
	if tail, loaded := s.peekLoadedLogTail(pendingLogKey); loaded {
		s.backfillFeedbackLogTail(pendingLogKey, tail)
	}
}
func (s *viewState) backfillFeedbackLogTail(key, tail string) {
	st := &s.feedbackDialog
	if !st.open || st.submitting || st.result.TicketID > 0 || key == "" || st.pendingLogKey != key || st.pendingErr == nil || strings.TrimSpace(tail) == "" {
		return
	}
	targetNodeID, headline := st.pendingTargetNodeID, st.pendingHeadline
	if enriched := enrichDownloadFeedbackError(st.pendingErr, tail); enriched != nil && strings.TrimSpace(stringDetail(enriched.Details, "log_tail")) != "" {
		st.pendingLogKey, st.pendingTargetNodeID, st.pendingErr, st.pendingHeadline = "", "", nil, ""
		st.diagnostics = s.buildStudioFeedbackDiagnostics(targetNodeID, enriched, headline)
		st.diagnosticsJSON = formatFeedbackDiagnosticsJSON(st.diagnostics)
	}
}
func (s *viewState) resetFeedbackForAuthChange() {
	s.feedbackDialog = s.nextFeedbackDialogBase()
	s.closeImageLightbox()
}
func (s *viewState) closeFeedbackDialog() { s.feedbackDialog = s.nextFeedbackDialogBase() }
func (s *viewState) feedbackTargetNode(targetNodeID string) (core.NodeSnapshot, bool) {
	node := s.activeNode()
	if id := strings.TrimSpace(targetNodeID); id != "" {
		var ok bool
		if node, ok = s.findNode(id); !ok {
			return core.NodeSnapshot{Record: core.NodeRecord{NodeID: id}}, id == core.LocalNodeID
		}
	}
	isLocal := node.Record.NodeID == "" || node.Record.NodeID == core.LocalNodeID
	if isLocal {
		node.Record.NodeID = core.LocalNodeID
	}
	return node, isLocal
}

func (s *viewState) buildStudioFeedbackDiagnostics(targetNodeID string, e *core.ApiError, customHeadline string) *community.FeedbackDiagnostics {
	info := s.aboutBuildInfo()
	node, isLocal := s.feedbackTargetNode(targetNodeID)
	osName, archName := strings.TrimSpace(node.Record.OS), strings.TrimSpace(node.Record.Arch)
	if pOS, pArch, ok := strings.Cut(nodeTargetPlatform(node), "/"); (osName == "" || archName == "") && ok {
		osName, archName = cmp.Or(osName, strings.TrimSpace(pOS)), cmp.Or(archName, strings.TrimSpace(pArch))
	}
	if isLocal {
		osName, archName = cmp.Or(osName, runtime.GOOS), cmp.Or(archName, runtime.GOARCH)
	}
	var hw community.FeedbackHardwareSummary
	for _, cand := range [3]json.RawMessage{node.DeviceSnapshot.Snapshot, node.Record.CachedDeviceSnapshot, pick(isLocal, s.device.Snapshot, json.RawMessage(nil))} {
		if len(cand) > 0 {
			if snapObj, err := parseDeviceSnapshot(cand); err == nil && len(snapObj) > 0 {
				hw = community.ExtractFeedbackHardware(map[string]any(snapObj))
			}
			break
		}
	}
	in := community.FeedbackDiagnosticsInput{
		Client: community.FeedbackSourceStudio, StudioVersion: strings.TrimPrefix(strings.TrimSpace(info.Version), "v"),
		CLIVersion: s.nodeCLIVersion(node), GitCommit: formatAboutCommit(info.GitCommit, info.Dirty),
		OS: osName, Arch: archName, OSVersion: hw.OSVersion, HardwareLabel: hw.HardwareLabel, HardwareClass: hw.HardwareClass,
		CPU: hw.CPU, MemoryGB: hw.MemoryGB, GPUs: hw.GPUs, Context: s.buildStudioFeedbackContext(node, isLocal),
	}
	if s.feedbackMatchesActiveNode(node, isLocal) {
		in.RecentEvents = s.feedbackEvents.snapshot(node.Record.NodeID)
	}
	if e != nil {
		headline, _, detailText, logTailText := resolveErrorBannerParts(e)
		rest := filterErrorRestDetails(e.Details)
		if detailText != "" {
			setMap(&rest, "detail", any(detailText))
		}
		in.ErrorCode, in.ErrorHeadline, in.Limitations, in.ErrorDetails = strings.TrimSpace(e.Code), cmp.Or(strings.TrimSpace(customHeadline), headline), slices.Clone(e.Limitations), rest
		in.LogTail = cmp.Or(logTailText, strings.TrimSpace(stringDetail(e.Details, "output_tail")))
	}
	return community.BuildFeedbackDiagnostics(in)
}

func formatFeedbackDiagnosticsJSON(diag *community.FeedbackDiagnostics) string {
	if diag == nil {
		return ""
	}
	raw, _ := json.MarshalIndent(diag, "", "  ")
	return string(raw)
}
func (st *feedbackDialogState) activeDiagnostics() (*community.FeedbackDiagnostics, string, string) {
	if st.inferredError && (!st.includeDiagnostics || st.category != community.FeedbackCategoryBug) {
		return st.baseDiagnostics, st.baseDiagnosticsJSON, ""
	}
	return st.diagnostics, st.diagnosticsJSON, st.errorCode
}
func (st *feedbackDialogState) buildPayload() community.FeedbackPayload {
	cat := strings.TrimSpace(st.category)
	if !community.IsValidFeedbackCategory(cat) {
		cat = community.FeedbackCategoryBug
	}
	activeDiag, _, activeErrCode := st.activeDiagnostics()
	p := community.FeedbackPayload{
		SchemaVersion: community.FeedbackSchemaVersion, Source: community.FeedbackSourceStudio, Category: cat,
		Title: strings.TrimSpace(st.title), Description: strings.TrimSpace(st.description), ErrorCode: strings.TrimSpace(activeErrCode),
	}
	if st.includeDiagnostics && activeDiag != nil {
		cp := *activeDiag
		cp.GPUs, cp.Limitations, cp.RecentEvents = slices.Clone(activeDiag.GPUs), slices.Clone(activeDiag.Limitations), slices.Clone(activeDiag.RecentEvents)
		cp.ErrorDetails, cp.Context = maps.Clone(activeDiag.ErrorDetails), maps.Clone(activeDiag.Context)
		p.AppVersion, p.HardwareLabel, p.HardwareClass, p.Diagnostics = cp.StudioVersion, cp.HardwareLabel, cp.HardwareClass, &cp
		if cp.OS != "" && cp.Arch != "" {
			p.OSPlatform = cp.OS + "/" + cp.Arch
		}
		community.FitFeedbackPayload(&p)
	}
	return p
}
func (st *feedbackDialogState) canSubmit(signedIn bool) bool {
	return st.canSubmitWith(signedIn, st.title, st.description)
}
func (st *feedbackDialogState) canSubmitWith(signedIn bool, title, description string) bool {
	tRunes, dRunes := utf8.RuneCountInString(strings.TrimSpace(title)), utf8.RuneCountInString(strings.TrimSpace(description))
	return signedIn && !st.submitting && !st.capturingWindow && st.result.TicketID == 0 && tRunes >= 1 && tRunes <= community.MaxFeedbackTitleRunes && dRunes <= community.MaxFeedbackDescriptionRunes
}

func (s *viewState) submitFeedbackDialog(auth community.AuthStatus) {
	st := &s.feedbackDialog
	if st.submitting || st.capturingWindow || !st.open || auth.UserID == "" {
		return
	}
	payload := st.buildPayload()
	if err := community.ValidateFeedbackPayload(&payload); err != nil {
		st.problem = feedbackProblemKey(err)
		return
	}
	uploads := make([]community.FeedbackAttachmentUpload, len(st.attachments))
	for i, att := range st.attachments {
		uploads[i] = att.upload
	}
	st.submitting, st.problem, st.attachErr, st.authStamp, st.submitSeq = true, "", "", s.community.authStamp, st.submitSeq+1
	seq, uid := st.submitSeq, auth.UserID
	goAsync(s, func(baseCtx context.Context) (community.FeedbackSubmitResult, error) {
		reqCtx, cancel := context.WithTimeout(baseCtx, pick(len(uploads) > 0, 60*time.Second, 30*time.Second))
		defer cancel()
		return community.SubmitFeedback(reqCtx, payload, community.SubmitFeedbackOptions{ExpectedUserID: uid, Attachments: uploads})
	}, func(res community.FeedbackSubmitResult, err error) {
		if cur := &s.feedbackDialog; cur.submitSeq == seq {
			cur.submitting = false
			if err != nil {
				cur.problem = feedbackProblemKey(err)
				if errors.Is(err, community.ErrScreenshotUploadIncomplete) {
					s.invalidateSpaceCache(uid)
				}
				return
			}
			cur.result, cur.attachments, cur.pendingLogKey, cur.pendingTargetNodeID, cur.pendingErr, cur.pendingHeadline = res, nil, "", "", nil, ""
			s.invalidateSpaceCache(uid)
		}
	})
}

var feedbackProblemTable = []struct {
	err error
	key string
}{
	{community.ErrNotAuthenticated, "feedback.error.auth"}, {community.ErrAuthExpired, "feedback.error.auth"}, {community.ErrAccountChanged, "feedback.error.auth"},
	{community.ErrAccountBlocked, "feedback.error.account_blocked"}, {community.ErrRateLimited, "feedback.error.rate_limit"},
	{community.ErrTooManyScreenshots, "feedback.error.too_many_screenshots"}, {community.ErrScreenshotTooLarge, "feedback.error.screenshot_too_large"},
	{community.ErrInvalidScreenshot, "feedback.error.invalid_screenshot"}, {community.ErrScreenshotUploadFailed, "feedback.error.screenshot_upload_failed"},
	{community.ErrScreenshotUploadIncomplete, "feedback.error.upload_incomplete"}, {community.ErrPayloadTooLarge, "feedback.error.payload_too_large"},
	{community.ErrInvalidFeedbackPayload, "feedback.error.invalid_payload"}, {community.ErrInvalidFeedbackResponse, "feedback.error.invalid_response"},
}

func feedbackProblemKey(err error) string {
	for _, e := range feedbackProblemTable {
		if errors.Is(err, e.err) {
			return e.key
		}
	}
	return pick(err == nil, "", "feedback.error.network")
}

// --- Breadcrumbs & Scene Context ---

func (r *feedbackBreadcrumbRing) record(nodeID, kind, detail string) {
	if r == nil || strings.TrimSpace(kind) == "" {
		return
	}
	scope, detail := core.CanonicalNodeID(nodeID), strings.TrimSpace(strings.NewReplacer("\r", " ", "\n", " ").Replace(detail))
	body := strings.TrimSpace(kind) + pick(detail != "", ": "+detail, "")
	stamp := time.Now().UTC().Format("15:04:05Z") + " " + body
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.byNode == nil {
		r.byNode, r.lastByNode = map[string][]string{}, map[string]string{}
	}
	if r.lastByNode[scope] == body {
		return
	}
	if _, exists := r.byNode[scope]; !exists {
		for r.nodeOrder = append(r.nodeOrder, scope); len(r.nodeOrder) > maxFeedbackBreadcrumbScopes; r.nodeOrder = r.nodeOrder[1:] {
			delete(r.byNode, r.nodeOrder[0])
			delete(r.lastByNode, r.nodeOrder[0])
		}
	}
	r.lastByNode[scope] = body
	items := append(r.byNode[scope], stamp)
	if len(items) > maxFeedbackBreadcrumbs {
		items = slices.Clone(items[len(items)-maxFeedbackBreadcrumbs:])
	}
	r.byNode[scope] = items
}
func (r *feedbackBreadcrumbRing) snapshot(nodeID string) []string {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.byNode[core.CanonicalNodeID(nodeID)])
}
func (s *viewState) recordFeedbackEventForNode(nodeID, kind, detail string) {
	if s != nil {
		s.feedbackEvents.record(nodeID, kind, detail)
	}
}
func (s *viewState) recordBusEventsForFeedback(events []core.Event) {
	for _, ev := range events {
		if nodeID, kind, detail, ok := summarizeCoreEventForFeedback(ev); ok {
			s.recordFeedbackEventForNode(nodeID, kind, detail)
		}
	}
}

type fbEvEng struct {
	Family, State string
	Error         *core.ApiError
}

func summarizeCoreEventForFeedback(ev core.Event) (string, string, string, bool) {
	if ev.Type == "settings.updated" || ev.Type == "assets.updated" || ev.Type == "engine.updates" {
		return core.LocalNodeID, ev.Type, "", true
	}
	var doc struct {
		NodeID string `json:"node_id"`
		fbEvEng
		Engine    *fbEvEng
		Task, Job *struct {
			Kind, State, Stage string
			ContextSpeed       *struct{ Stage string } `json:"context_speed"`
			Error              *core.ApiError
		}
		Notice *struct {
			Hint      string
			ExitCode  *int `json:"exit_code"`
			WhileAway bool `json:"while_away"`
		}
	}
	isNode := ev.Type == "node.job.updated" || ev.Type == "node.service.exited"
	if (ev.Type == "node.job.updated" && nodeJobEventProgressOnly(ev.Data)) || (json.Unmarshal(ev.Data, &doc) != nil && ev.Type != "service.exited") || (isNode && strings.TrimSpace(doc.NodeID) == "") {
		return "", "", "", false
	}
	nodeID, errStr := pick(isNode, core.CanonicalNodeID(doc.NodeID), core.LocalNodeID), func(e *core.ApiError) string {
		if code := strings.TrimSpace(apiErrCode(e)); code != "" {
			return "err=" + code
		}
		return ""
	}
	switch ev.Type {
	case "download.state", "run.state", "node.job.updated":
		t := pick(isNode, doc.Job, doc.Task)
		if t == nil {
			return "", "", "", false
		}
		cs := ""
		if t.ContextSpeed != nil {
			cs = t.ContextSpeed.Stage
		}
		d := strings.Join(appendNonEmpty(nil, t.Kind, t.State, pick(ev.Type == "download.state", t.Stage, ""), cs, errStr(t.Error)), " ")
		return nodeID, map[string]string{"download.state": "download", "run.state": "run", "node.job.updated": "node.job"}[ev.Type], d, d != ""
	case "engine.state":
		e := pick(doc.Engine != nil, doc.Engine, &doc.fbEvEng)
		d := strings.Join(appendNonEmpty(nil, e.Family, e.State, errStr(e.Error)), " ")
		return core.LocalNodeID, "engine", d, d != ""
	case "service.exited", "node.service.exited":
		d := ""
		if n := doc.Notice; n != nil {
			code := ""
			if n.ExitCode != nil {
				code = fmt.Sprintf("exit=%d", *n.ExitCode)
			}
			d = strings.Join(appendNonEmpty(nil, n.Hint, code, pick(n.WhileAway, "while_away", "")), " ")
		}
		return nodeID, ev.Type, d, true
	}
	return "", "", "", false
}

func (s *viewState) feedbackMatchesActiveNode(node core.NodeSnapshot, isLocal bool) bool {
	activeNode, activeIsLocal := s.feedbackTargetNode("")
	return pick(isLocal || activeIsLocal, isLocal && activeIsLocal, node.Record.NodeID != "" && node.Record.NodeID == activeNode.Record.NodeID)
}

func (s *viewState) buildStudioFeedbackContext(node core.NodeSnapshot, isLocal bool) map[string]any {
	ctx := map[string]any{"target_node": pick(isLocal, "local", "remote")}
	if s.feedbackMatchesActiveNode(node, isLocal) {
		page := canonicalPageID(s.selected)
		ctx["page"], ctx["hf_mirror_mode"] = page, cmp.Or(map[hfMirrorMode]string{hfMirrorBySetting: "setting", hfMirrorByEnv: "env"}[effectiveHFMirrorMode(s.settings)], "off")
		putNonEmpty(ctx, "subtab", s.feedbackPageSubtab(page), "download_source", s.settings.Effective.DownloadSource)
		if strings.TrimSpace(emptyText(s.settings.Effective.DownloadProxy)) != "" {
			ctx["proxy_configured"] = true
		}
		if eng, ok := s.findEngineAsset(s.engine); s.engine != "" && ok {
			putNonEmpty(ctx, "selected_engine_family", eng.Family, "selected_engine_kind", eng.Kind, "selected_engine_install_mode", eng.InstallMode, "selected_engine_version", eng.Version)
		}
		selModel, hasModel := s.findModelAsset(s.model)
		if hasModel = hasModel && s.model != ""; hasModel {
			putNonEmpty(ctx, "selected_model_format", selModel.Format)
			if selModel.ContextLength != nil && *selModel.ContextLength > 0 {
				ctx["selected_model_context_length"] = *selModel.ContextLength
			}
			ctx["selected_model_available"] = selModel.Available
		}
		if page == "benchmarks" && s.speed != nil && s.speed.selected {
			if s.speed.context > 0 {
				ctx["speed_context_tier"] = s.speed.context
			}
			if isLocal {
				putNonEmpty(ctx, "speed_block_reason", s.speedStartBlockReason())
			} else {
				putNonEmpty(ctx, "speed_block_reason", s.remoteSpeedBlockReason(node, selModel, hasModel))
			}
			if cur := s.activeSpeedCurrent(); cur != nil {
				if int(cur.stage) >= 0 && int(cur.stage) < len(speedStageWireNames) {
					ctx["speed_task_stage"] = speedStageWireNames[cur.stage]
				}
				ctx["speed_task_completed"] = cur.completed
			}
		}
	}
	dlItem := func(kind, state, stage string, apiErr *core.ApiError) map[string]any {
		m := map[string]any{"kind": kind, "state": state}
		putNonEmpty(m, "stage", stage, "error_code", apiErrCode(apiErr))
		return m
	}
	runItem := func(t core.RunTask) map[string]any {
		m := map[string]any{"kind": t.Kind, "state": t.State}
		if t.ContextSpeed != nil {
			putNonEmpty(m, "stage", t.ContextSpeed.Stage)
			if t.ContextSpeed.Context > 0 {
				m["context"] = t.ContextSpeed.Context
			}
		}
		putNonEmpty(m, "error_code", apiErrCode(t.Error))
		return m
	}
	if isLocal {
		if strings.TrimSpace(s.engineState.State) != "" {
			putNonEmpty(ctx, "engine_service_state", s.engineState.State, "engine_service_family", s.engineState.Family)
		}
		putCappedList(ctx, "downloads", s.downloads, func(t core.DownloadTask) map[string]any { return dlItem(t.Kind, t.State, t.Stage, t.Error) })
		putCappedList(ctx, "tasks", s.tasks, runItem)
		return ctx
	}
	ctx["remote_online"] = node.Online
	putNonEmpty(ctx, "remote_transport", node.Record.Transport)
	putCappedList(ctx, "downloads", visibleRemoteDownloads(node.Downloads, s.nodes.engineUpdateTargets[node.Record.NodeID]), func(t core.RemoteDownloadTask) map[string]any { return dlItem(t.Kind, t.State, t.Stage, t.Error) })
	putCappedList(ctx, "tasks", node.Jobs, func(j core.RemoteNodeJob) map[string]any { return runItem(j.Task) })
	putCappedList(ctx, "services", node.Services, func(svc core.EngineState) map[string]any {
		m := map[string]any{"state": svc.State}
		putNonEmpty(m, "engine_family", svc.Family, "error_code", apiErrCode(svc.Error))
		return m
	})
	return ctx
}
func (s *viewState) feedbackPageSubtab(page string) string {
	switch page {
	case "models":
		return cmp.Or(map[int]string{modelsTabInstalled: "installed", modelsTabDownloadable: "downloadable"}[s.modelsTab], "recommended")
	case "benchmarks":
		return pick(s.speed != nil && s.speed.sweep, "sweep", pick(s.speed != nil && s.speed.selected, "context_speed", "standard"))
	case "reports":
		return cmp.Or(map[int]string{reportsTabSpeed: "context_speed", reportsTabSweeps: "sweeps"}[s.reportsTab], "standard")
	case "settings":
		return pick(s.settingsTab == settingsTabAbout, "about", "general")
	}
	return ""
}
func putCappedList[T any](dst map[string]any, key string, items []T, fn func(T) map[string]any) {
	if n := min(len(items), maxFeedbackContextItems); n > 0 {
		out := make([]any, n)
		for i := range out {
			out[i] = fn(items[i])
		}
		dst[key] = out
	}
}

// --- Recent Error Capture ---

func compareFeedbackTimestamps(a, b string) int {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	if ta, errA := time.Parse(time.RFC3339Nano, a); errA == nil {
		if tb, errB := time.Parse(time.RFC3339Nano, b); errB == nil {
			return ta.Compare(tb)
		}
	}
	return strings.Compare(a, b)
}
func newestIdx[T any](items []T, tsOf func(int, T) (string, bool)) int {
	best, bestTS := -1, ""
	for i, item := range items {
		if ts, ok := tsOf(i, item); ok && (best == -1 || compareFeedbackTimestamps(ts, bestTS) > 0) {
			best, bestTS = i, ts
		}
	}
	return best
}

func (s *viewState) recentFeedbackErrorForGeneral() (recentFeedbackError, bool) {
	node, isLocal := s.feedbackTargetNode("")
	targetID := pick(isLocal, "", node.Record.NodeID)
	mk := func(e *core.ApiError, hl, logKey string) (recentFeedbackError, bool) {
		return recentFeedbackError{targetNodeID: targetID, err: e, headline: hl, pendingLogKey: logKey}, e != nil
	}
	tsOf := func(fin *string, start string) string { return strings.TrimSpace(cmp.Or(emptyText(fin), start)) }
	speedErr := func(withActive bool) (recentFeedbackError, bool) {
		if s.speed != nil {
			if withActive && s.speed.current != nil && s.speed.current.apiErr != nil && s.speed.current.nodeID == targetID {
				return mk(s.speed.current.apiErr, s.speed.current.reason, "")
			}
			if s.speed.readErr != nil && s.speed.opened != nil && s.speed.opened.nodeID == targetID {
				return mk(s.speed.readErr, s.speed.readError, "")
			}
		}
		return recentFeedbackError{}, false
	}
	svcErr := func() (recentFeedbackError, bool) {
		if isLocal {
			return mk(s.engineState.Error, "", "")
		}
		if i := slices.IndexFunc(node.Services, func(svc core.EngineState) bool { return svc.State == "failed" && svc.Error != nil }); i >= 0 {
			return mk(node.Services[i].Error, "", "")
		}
		return recentFeedbackError{}, false
	}
	latestDL := func() (recentFeedbackError, string, bool) {
		if isLocal {
			if idx := newestIdx(s.downloads, func(i int, t core.DownloadTask) (string, bool) {
				return tsOf(t.FinishedAt, t.StartedAt), t.State == "failed" && t.Error != nil && !s.downloadResolved(t, i)
			}); idx >= 0 {
				task := s.downloads[idx]
				err, pendingKey := s.downloadErrorForTask(task)
				fromHF, _, _ := modelDownloadSourceState(task)
				blockers := extractPreflightBlockers(err.Details)
				codes, _ := buildPreflightBlockerIndex(blockers)
				hl, _ := resolveDownloadErrorHeadline(err, blockers, codes, strings.TrimSpace(stringDetail(err.Details, "failure_stage")), task.Kind == "model" && fromHF && effectiveHFMirrorMode(s.settings) != hfMirrorOff)
				return recentFeedbackError{err: err, headline: hl, pendingLogKey: pendingKey}, tsOf(task.FinishedAt, task.StartedAt), true
			}
		} else if visible := visibleRemoteDownloads(node.Downloads, s.nodes.engineUpdateTargets[node.Record.NodeID]); len(visible) > 0 {
			if idx := newestIdx(visible, func(_ int, dl core.RemoteDownloadTask) (string, bool) {
				return tsOf(dl.FinishedAt, dl.StartedAt), dl.State == "failed" && dl.Error != nil
			}); idx >= 0 {
				dl := visible[idx]
				directMirror := dl.Kind == "model" && (dl.Source == core.DownloadSourceHuggingFace || isHuggingFaceURL(dl.SourceURL)) && effectiveHFMirrorMode(s.settings) == hfMirrorBySetting
				return recentFeedbackError{targetNodeID: targetID, err: dl.Error, headline: remoteDownloadErrorText(dl.Error, directMirror)}, tsOf(dl.FinishedAt, dl.StartedAt), true
			}
		}
		return recentFeedbackError{}, "", false
	}
	latestRun := func() (recentFeedbackError, string, bool) {
		var best *core.RunTask
		if isLocal {
			if i := newestIdx(s.tasks, func(_ int, t core.RunTask) (string, bool) { return tsOf(t.FinishedAt, emptyText(t.StartedAt)), true }); i >= 0 {
				best = &s.tasks[i]
			}
		} else if i := newestIdx(node.Jobs, func(_ int, j core.RemoteNodeJob) (string, bool) {
			return tsOf(j.Task.FinishedAt, emptyText(j.Task.StartedAt)), true
		}); i >= 0 {
			best = &node.Jobs[i].Task
		}
		if best != nil && best.State == "failed" && best.Error != nil {
			return recentFeedbackError{targetNodeID: targetID, err: best.Error, headline: pick(best.Kind == "context_speed", formatSpeedErrorText(best.Error), "")}, tsOf(best.FinishedAt, emptyText(best.StartedAt)), true
		}
		return recentFeedbackError{}, "", false
	}
	switch canonicalPageID(s.selected) {
	case "downloads", "models", "engines":
		if r, _, ok := latestDL(); ok {
			return r, true
		}
	case "benchmarks":
		if s.speed != nil && (s.speed.selected || (s.benchFlowOpen && s.activeSpeedCurrent() != nil)) {
			if r, ok := speedErr(true); ok {
				return r, true
			}
		}
		if r, _, ok := latestRun(); ok {
			return r, true
		}
	case "services":
		if r, ok := svcErr(); ok {
			return r, true
		}
	case "reports":
		if r, ok := speedErr(false); ok {
			return r, true
		}
		if r, ok := mk(cmp.Or(s.reportsError, s.sweepsError, s.detailError), "", ""); ok {
			return r, true
		}
	}
	if r, ok := mk(s.failure, "", ""); ok {
		return r, true
	}
	dl, dlTS, hasDL := latestDL()
	if run, runTS, hasRun := latestRun(); hasDL && (!hasRun || compareFeedbackTimestamps(dlTS, runTS) >= 0) {
		return dl, true
	} else if hasRun {
		return run, true
	}
	if r, ok := speedErr(true); ok {
		return r, true
	}
	if r, ok := svcErr(); ok {
		return r, true
	}
	return mk(pick(isLocal, cmp.Or(s.refreshFailure, s.reportsError, s.sweepsError, s.detailError), cmp.Or(node.LastProbeErr, node.EngineUpdateErr, node.CLIUpgrade.Error)), "", "")
}

// --- Unified Attachment Loader, Thumbnail, Cache & Strip Pipeline ---

func (s *viewState) addFeedbackAttachmentBytes(filename string, raw []byte) bool {
	return s.ingestDraftAttachments(filename, raw, nil)
}
func (s *viewState) ingestDraftAttachments(filename string, raw []byte, paths []string) bool {
	st, added, firstErr, useBytes := &s.feedbackDialog, 0, "", len(raw) > 0 || len(paths) == 0
	if useBytes && strings.HasSuffix(filename, "-") {
		st.attachSeq++
		filename = fmt.Sprintf("%s%d.png", filename, st.attachSeq)
	}
	for i := range pick(useBytes, 1, len(paths)) {
		if len(st.attachments) >= community.MaxFeedbackAttachments {
			firstErr = cmp.Or(firstErr, trf("feedback.attachments.error.limit", "max", community.MaxFeedbackAttachments))
			break
		}
		up, err := community.FeedbackAttachmentUpload{}, error(nil)
		if useBytes {
			up, err = community.ValidateFeedbackAttachment(filename, raw)
		} else {
			up, err = community.LoadFeedbackAttachmentFile(paths[i])
		}
		if err == nil {
			if thumb, decErr := ui.DecodeBitmapScaled(up.Data, feedbackThumbMaxSide); decErr == nil && thumb != nil {
				st.attachSeq++
				st.attachments, added = append(st.attachments, feedbackDraftAttachment{st.attachSeq, up, thumb}), added+1
				continue
			}
		}
		firstErr = cmp.Or(firstErr, tr(pick(errors.Is(err, community.ErrScreenshotTooLarge), "feedback.attachments.error.too_large", pick(err == nil || errors.Is(err, community.ErrInvalidScreenshot), "feedback.attachments.error.invalid", "feedback.attachments.error.read_failed"))))
	}
	st.attachErr = firstErr
	return added > 0
}
func (s *viewState) runAttachmentFetch(capture bool) {
	st, submitSeq, hook, win, open, ctx := &s.feedbackDialog, s.feedbackDialog.submitSeq, s.captureWindow, s.win, s.openDialog, s.bgCtx()
	if !capture && open == nil {
		if win == nil {
			return
		}
		open = mygo.Dialog.Open
	}
	if capture {
		st.capturingWindow, st.attachErr, st.dragOver, st.captureSeq = true, "", false, st.captureSeq+1
		s.notify()
	}
	capSeq, opts := st.captureSeq, mygo.OpenDialogOptions{Parent: win, Title: tr("feedback.attachments.pick_title"), Multiple: true, Filters: []mygo.FileFilter{{Name: tr("feedback.attachments.filter_name"), Extensions: []string{"png", "jpg", "jpeg", "webp"}}}}
	s.dispatchUI(func() func() {
		raw, paths, err := []byte(nil), []string(nil), error(nil)
		if !capture {
			paths, err = open(opts)
		} else if hook != nil {
			raw, err = hook()
		} else {
			select {
			case <-time.After(feedbackCaptureRecedeSettle):
				raw, err = win.CapturePage()
			case <-ctx.Done():
				return nil
			}
		}
		return func() {
			if cur := &s.feedbackDialog; cur.open && cur.submitSeq == submitSeq && (!capture || cur.captureSeq == capSeq) {
				cur.capturingWindow = cur.capturingWindow && !capture
				if err != nil || (capture && len(raw) == 0) {
					cur.attachErr = tr(pick(capture, "feedback.attachments.error.capture_failed", "feedback.attachments.error.read_failed"))
				} else if len(raw) > 0 || len(paths) > 0 {
					s.ingestDraftAttachments(pick(capture, "studio-window-", ""), raw, paths)
				}
			}
		}
	})
}
func (s *viewState) ingestFeedbackClipboard(c *ui.Context, fromToolbar bool) bool {
	st := &s.feedbackDialog
	if !st.open || st.submitting || st.capturingWindow || (!fromToolbar && (st.result.TicketID > 0 || s.imageLightbox.open)) || (fromToolbar && len(st.attachments) >= community.MaxFeedbackAttachments) {
		return false
	}
	img, paths := []byte(nil), []string(nil)
	if s.readClipboardImage != nil {
		img, paths = s.readClipboardImage()
	} else if c != nil {
		cb, fmts := c.Clipboard(), c.Clipboard().Formats()
		for _, f := range [3]transfer.Format{transfer.PNG, "image/jpeg", "image/webp"} {
			if len(img) == 0 && slices.Contains(fmts, f) {
				img, _ = cb.Data(f).Read(f)
			}
		}
		if len(img) == 0 && (slices.Contains(fmts, transfer.FileList) || slices.Contains(fmts, transfer.URIList)) {
			paths, _ = cb.Data(transfer.FileList, transfer.URIList).Files()
		}
	} else if s.win != nil {
		if img = mygo.Clipboard.ReadImage(); len(img) == 0 {
			paths, _ = mygo.Clipboard.ReadFiles()
		}
	}
	if len(img) == 0 && !fromToolbar {
		paths = slices.DeleteFunc(slices.Clone(paths), func(p string) bool {
			return !slices.Contains([]string{".png", ".jpg", ".jpeg", ".webp"}, strings.ToLower(filepath.Ext(strings.TrimSpace(p))))
		})
	}
	if len(img) == 0 && len(paths) == 0 {
		if fromToolbar {
			st.attachErr = tr("feedback.attachments.error.clipboard_empty")
			s.notify()
		}
		return false
	}
	s.ingestDraftAttachments("clipboard-", img, paths)
	s.notify()
	return true
}
func (s *viewState) bindFeedbackDropHandlers(panel ui.Element) {
	ui.Shortcut(ui.Cmd, ui.KeyV, func() { s.ingestFeedbackClipboard(safeCurrentContext(), false) })
	setDrag := func(over bool) {
		if s.feedbackDialog.dragOver != over {
			s.feedbackDialog.dragOver = over
			s.notify()
		}
	}
	drop := func(raw []byte, paths []string) {
		s.feedbackDialog.dragOver = false
		if len(raw) > 0 || len(paths) > 0 {
			s.ingestDraftAttachments("dropped-", raw, paths)
		}
		s.notify()
	}
	panel.OnFileDragOver(setDrag).OnFileDrop(func(f []string) { drop(nil, f) }).OnDataDragOver(func(_ transfer.Offer, over bool) { setDrag(over) }).OnDataDrop(transfer.DropOptions{Formats: []transfer.Format{transfer.PNG, transfer.FileList, transfer.URIList}, Operations: transfer.Copy}, func(d transfer.Drop) {
		raw, _ := d.Data.Read(transfer.PNG)
		paths, _ := d.Data.Files()
		drop(raw, paths)
	})
}
func (s *viewState) loadSpaceAttachment(storagePath string, retry bool) *spaceAttachmentCacheEntry {
	key, sp := strings.TrimSpace(storagePath), &s.community.space
	if ent := sp.attachmentCache[key]; key == "" || (ent != nil && (!retry || ent.loading)) {
		if ent != nil && !retry {
			sp.attachmentUseSeq, ent.lastUsed = sp.attachmentUseSeq+1, sp.attachmentUseSeq+1
		}
		return ent
	}
	if retry {
		deleteSpaceAttachmentCacheKey(sp, key)
	}
	auth := s.ensureCommunityAuthLoaded()
	if s.communityNetworkDisabled() || !auth.Authenticated || auth.UserID == "" || !pruneSpaceAttachmentCache(sp) {
		return nil
	}
	sp.attachmentUseSeq++
	ent := &spaceAttachmentCacheEntry{loading: true, queued: true, lastUsed: sp.attachmentUseSeq}
	setMap(&sp.attachmentCache, key, ent)
	sp.attachmentCacheOrder, sp.attachmentQueue = append(sp.attachmentCacheOrder, key), append(sp.attachmentQueue, key)
	s.drainSpaceAttachmentQueue(auth.UserID, sp.epoch)
	return ent
}
func (s *viewState) drainSpaceAttachmentQueue(uid string, epoch uint64) {
	for sp := &s.community.space; sp.attachmentInFlight < spaceAttachmentMaxConcurrent && len(sp.attachmentQueue) > 0; {
		key := sp.attachmentQueue[0]
		sp.attachmentQueue = sp.attachmentQueue[1:]
		if ent := sp.attachmentCache[key]; ent != nil && ent.loading && ent.queued {
			ent.queued, sp.attachmentInFlight = false, sp.attachmentInFlight+1
			goAsync(s, func(baseCtx context.Context) (spaceAttachmentCacheEntry, error) {
				reqCtx, cancel := context.WithTimeout(baseCtx, 30*time.Second)
				defer cancel()
				if raw, _, err := community.FetchMyFeedbackAttachment(reqCtx, key, community.SpaceRequestOptions{ExpectedUserID: uid}); err == nil && len(raw) > 0 {
					if thumb, decErr := ui.DecodeBitmapScaled(raw, feedbackThumbMaxSide); decErr == nil && thumb != nil {
						return spaceAttachmentCacheEntry{data: raw, thumb: thumb}, nil
					}
				}
				return spaceAttachmentCacheEntry{failed: true}, nil
			}, func(res spaceAttachmentCacheEntry, _ error) {
				if cur := &s.community.space; s.spaceStateMatches(uid, epoch) {
					cur.attachmentInFlight = max(0, cur.attachmentInFlight-1)
					if e := cur.attachmentCache[key]; e != nil {
						e.loading, e.failed, e.data, e.thumb = false, res.failed, res.data, res.thumb
					}
					s.drainSpaceAttachmentQueue(uid, epoch)
				}
			})
		}
	}
}
func markSpaceTicketAttachmentsLoaded(sp *spaceUIState, ticketID int64) {
	if sp.loadedAttachments[ticketID] {
		return
	}
	setMap(&sp.loadedAttachments, ticketID, true)
	for sp.loadedAttachmentsOrder = append(sp.loadedAttachmentsOrder, ticketID); len(sp.loadedAttachments) > spaceAttachmentMaxManualTickets && len(sp.loadedAttachmentsOrder) > 0; sp.loadedAttachmentsOrder = sp.loadedAttachmentsOrder[1:] {
		oldest := sp.loadedAttachmentsOrder[0]
		delete(sp.loadedAttachments, oldest)
		if idx := slices.IndexFunc(sp.tickets, func(t community.MyFeedbackTicket) bool { return t.ID == oldest }); idx >= 0 {
			for _, att := range sp.tickets[idx].Attachments {
				if ent := sp.attachmentCache[att.Path]; ent != nil && ent.queued {
					deleteSpaceAttachmentCacheKey(sp, att.Path)
				}
			}
		}
	}
}
func pruneSpaceAttachmentCache(sp *spaceUIState) bool {
	sp.attachmentCacheOrder = slices.DeleteFunc(sp.attachmentCacheOrder, func(k string) bool { return sp.attachmentCache[k] == nil })
	for len(sp.attachmentCache) >= spaceAttachmentCacheMax {
		evictIdx := -1
		for i, k := range sp.attachmentCacheOrder {
			if ent := sp.attachmentCache[k]; ent != nil && !ent.loading && (evictIdx < 0 || ent.lastUsed < sp.attachmentCache[sp.attachmentCacheOrder[evictIdx]].lastUsed) {
				evictIdx = i
			}
		}
		if evictIdx < 0 {
			return false
		}
		delete(sp.attachmentCache, sp.attachmentCacheOrder[evictIdx])
		sp.attachmentCacheOrder = slices.Delete(sp.attachmentCacheOrder, evictIdx, evictIdx+1)
	}
	return true
}
func deleteSpaceAttachmentCacheKey(sp *spaceUIState, key string) {
	delete(sp.attachmentCache, key)
	eq := func(k string) bool { return k == key }
	sp.attachmentCacheOrder, sp.attachmentQueue = slices.DeleteFunc(sp.attachmentCacheOrder, eq), slices.DeleteFunc(sp.attachmentQueue, eq)
}
func renderAttachmentThumbTile(key string, tileW, previewH float32, filename, subtitle string, bmp *ui.Bitmap, failed bool, onPreview, onRetry, onRemove func(), removeDisabled bool) {
	t := design.TokensOf()
	base := []style.Attr{style.Width(style.Fill), style.Height(previewH), style.Radius(t.Radius.SM), style.Background(t.Color.Canvas)}
	ui.Column().Key(key).Style(style.Width(tileW), style.Padding(t.Space.Scale.S1), style.Gap(t.Space.Rel.Atomic), style.Radius(t.Radius.Control), style.Background(t.Color.Sunken), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle)).Children(func() {
		if bmp != nil {
			ui.ButtonBase().Key(key + "-btn").Style(append(base, style.Overflow(style.Clip), style.Cursor(style.CursorZoomIn))...).Label(trf("feedback.attachments.preview_aria", "name", filename)).OnClick(onPreview).Draw(func(p *ui.Painter, r ui.Rect) { p.Image(bmp, r, ui.Contain) })
		} else {
			ui.Box().Key(key + pick(failed, "-failed", "-loading")).Style(append(base, style.Align(style.Center), style.Justify(style.Center))...).Children(pick(failed, func() { inlineButton(design.ButtonGhost, tr("common.retry")).Key(key + "-retry").OnClick(onRetry) }, func() { design.DotLoader(dots.PatternOrbit, 14, t.Color.Accent, tr("feedback.attachments.loading")) }))
		}
		hRow(t.Space.Rel.Atomic, func() {
			vGrow(0, func() {
				ui.Text(filename).Style(style.FontSize(t.Type.ShellDetail), style.FontWeight(pick(onRemove != nil, 500, 400)), style.TextColor(pick(onRemove != nil, t.Color.FgPrimary, t.Color.FgSecondary)), style.SingleLine(true))
				if subtitle != "" {
					ui.Text(subtitle).Style(style.FontSize(t.Type.ShellDetail), style.FontFeatures("tnum"), style.TextColor(t.Color.FgTertiary), style.SingleLine(true))
				}
			})
			if onRemove != nil {
				cardGhostIconButton(remixicon.X, trf("feedback.attachments.remove_aria", "name", filename)).Key(key + "-remove").Disabled(removeDisabled).OnClick(guardClick(removeDisabled, onRemove))
			}
		})
	})
}
func (s *viewState) renderFeedbackAttachmentsSection(st *feedbackDialogState) {
	c, t, busy, atLimit := ui.Current(), design.TokensOf(), st.submitting || st.capturingWindow, len(st.attachments) >= community.MaxFeedbackAttachments
	toolBtn := func(key string, icon func() *ui.SVG, lblKey string, disabled bool, fn func()) {
		sizedIconLabelButton(design.ButtonSecondary, design.SizeSM, buttonIconLeading, icon, tr(lblKey)).Key(key).Disabled(disabled).OnClick(guardClick(disabled, fn))
	}
	vStack(t.Space.Rel.Tight, func() {
		toolbarRow(func() {
			hCenter(t.Space.Rel.Atomic, func() {
				secondaryCaption(tr("feedback.attachments.label")).Style(style.FontWeight(600), style.SingleLine(true))
				captionNum(fmt.Sprintf("%d / %d", len(st.attachments), community.MaxFeedbackAttachments)).Style(style.NoShrink(true))
			})
			ui.Spacer()
			hWrapCenter(t.Space.Rel.Atomic, func() {
				toolBtn("feedback-attach-add", remixicon.Plus, "feedback.attachments.add", busy || atLimit || !s.canBrowse(), func() { s.runAttachmentFetch(false) })
				toolBtn("feedback-attach-paste", remixicon.Copy, "feedback.attachments.paste", busy || atLimit, func() { s.ingestFeedbackClipboard(c, true) })
				toolBtn("feedback-attach-capture", remixicon.Monitor, pick(st.capturingWindow, "feedback.attachments.capturing", "feedback.attachments.capture"), busy || atLimit || (s.win == nil && s.captureWindow == nil), func() { s.runAttachmentFetch(true) })
			})
		})
		if len(st.attachments) == 0 {
			ui.Box().Key("feedback-attach-dropzone").Style(style.Width(style.Fill), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Radius(t.Radius.Control), style.Background(pick(st.dragOver, t.Color.AccentSelection, t.Color.Sunken)), style.BorderWidth(1), style.BorderColor(pick(st.dragOver, t.Color.Accent, t.Color.BorderSubtle)), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				ui.Text(tr(pick(st.dragOver, "feedback.attachments.drop_hint", "feedback.attachments.empty_hint"))).Style(style.FontSize(t.Type.Caption), style.TextColor(pick(st.dragOver, t.Color.Accent, t.Color.FgTertiary)), style.SingleLine(true))
			})
		} else {
			ui.Row().Key("feedback-attach-strip").Style(style.Width(style.Fill), style.Wrap(true), style.Gap(t.Space.Rel.Tight), style.Radius(t.Radius.Control), style.Padding(pick(st.dragOver, t.Space.Scale.S1, float32(0))), style.Background(pick(st.dragOver, t.Color.AccentSelection, style.Transparent)), style.BorderWidth(pick(st.dragOver, float32(1), float32(0))), style.BorderColor(t.Color.Accent)).Children(func() {
				for i, att := range st.attachments {
					id, idx := att.id, i
					renderAttachmentThumbTile(fmt.Sprintf("feedback-attach-item-%d", id), 148, 80, att.upload.Filename, formatAttachmentSize(int64(len(att.upload.Data))), att.thumb, false, func() { s.openDraftAttachmentLightbox(idx); s.notify() }, nil, func() {
						st.attachments = slices.DeleteFunc(st.attachments, func(a feedbackDraftAttachment) bool { return a.id == id })
						st.attachErr = pick(len(st.attachments) < community.MaxFeedbackAttachments, "", st.attachErr)
						s.notify()
					}, busy)
				}
			})
		}
		if st.attachErr != "" {
			compactNotice(design.StateDanger, st.attachErr)
		}
	})
}
func (s *viewState) renderSpaceFeedbackAttachments(cardKey string, attachments []community.FeedbackAttachment) {
	ui.Row().Key(cardKey+"-attachments").Style(style.Width(style.Fill), style.Wrap(true), style.Gap(design.TokensOf().Space.Rel.Tight)).Children(func() {
		for i, att := range attachments {
			ent, idx, path, bmp := s.loadSpaceAttachment(att.Path, false), i, att.Path, (*ui.Bitmap)(nil)
			if ent != nil {
				bmp = ent.thumb
			}
			renderAttachmentThumbTile(fmt.Sprintf("%s-att-%d", cardKey, idx), 120, 72, att.Filename, "", bmp, ent != nil && ent.failed, func() { s.openSpaceAttachmentLightbox(attachments, idx); s.notify() }, func() { s.loadSpaceAttachment(path, true); s.notify() }, nil, false)
		}
	})
}

// --- Shared Image Lightbox ---

func formatAttachmentSize(n int64) string {
	return pick(n >= 1<<20, fmt.Sprintf("%.1f MB", float64(n)/(1<<20)), pick(n >= 1<<10, fmt.Sprintf("%d KB", (n+512)>>10), fmt.Sprintf("%d B", n)))
}
func (s *viewState) closeImageLightbox() { s.imageLightbox = imageLightboxState{} }
func (s *viewState) openLightboxItems(items []imageLightboxItem, index int, fromDraft bool) {
	if len(items) > 0 {
		s.imageLightbox = imageLightboxState{open: true, fromDraft: fromDraft, items: items, index: pick(index >= 0 && index < len(items), index, 0)}
	}
}
func (s *viewState) openDraftAttachmentLightbox(index int) {
	items := make([]imageLightboxItem, len(s.feedbackDialog.attachments))
	for i := range s.feedbackDialog.attachments {
		a := &s.feedbackDialog.attachments[i]
		items[i] = imageLightboxItem{Key: fmt.Sprintf("draft-%d", a.id), Filename: a.upload.Filename, SizeBytes: int64(len(a.upload.Data)), Width: a.upload.Width, Height: a.upload.Height, Data: a.upload.Data}
	}
	s.openLightboxItems(items, index, true)
}
func (s *viewState) openSpaceAttachmentLightbox(attachments []community.FeedbackAttachment, index int) {
	items := make([]imageLightboxItem, len(attachments))
	for i, a := range attachments {
		w, h := 0, 0
		if a.Width != nil {
			w = *a.Width
		}
		if a.Height != nil {
			h = *a.Height
		}
		items[i] = imageLightboxItem{Key: a.Path, Filename: a.Filename, SizeBytes: a.SizeBytes, Width: w, Height: h, StoragePath: a.Path}
	}
	s.openLightboxItems(items, index, false)
}

func (s *viewState) renderImageLightboxDialog() {
	lb := &s.imageLightbox
	if !lb.open || len(lb.items) == 0 {
		return
	}
	lb.index = pick(lb.index >= 0 && lb.index < len(lb.items), lb.index, 0)
	item, t := &lb.items[lb.index], design.TokensOf()
	modalW, stageH := lightboxModalBounds(520, 240)
	step := func(delta int) {
		if len(lb.items) > 1 {
			lb.index = (lb.index + delta + len(lb.items)) % len(lb.items)
			s.notify()
		}
	}
	title := cmp.Or(item.Filename, tr("feedback.attachments.lightbox_title"))
	s.renderLightboxDialog("image-lightbox", title, &lb.open, modalW, s.closeImageLightbox, func(panel ui.Element) {
		if len(lb.items) > 1 {
			panel.OverlayShortcut(0, ui.KeyLeft, func() { step(-1) })
			panel.OverlayShortcut(0, ui.KeyRight, func() { step(1) })
		}
	}, func(closeLB func()) {
		fillRow(t.Space.Rel.Tight, func() {
			truncText(title, t.Type.CardTitle, 600, t.Color.FgPrimary, false)
			if len(lb.items) > 1 {
				smBadge(fmt.Sprintf("%d / %d", lb.index+1, len(lb.items)), design.StateNeutral, badgeSoft)
			}
			if meta := strings.Join(appendNonEmpty(nil, pick(item.Width > 0 && item.Height > 0, fmt.Sprintf("%d × %d", item.Width, item.Height), ""), pick(item.SizeBytes > 0, formatAttachmentSize(item.SizeBytes), "")), " · "); meta != "" {
				tertiaryCaption(meta).Style(style.FontFeatures("tnum"), style.NoShrink(true), style.SingleLine(true))
			}
			ui.Spacer()
			outlineIconButton(remixicon.X, tr("common.close")).Key("image-lightbox-close-icon").OnClick(closeLB)
		})
	}, func() {
		raw, loading, failed, fallback := item.Data, false, false, (*ui.Bitmap)(nil)
		if item.StoragePath != "" {
			if ent := s.loadSpaceAttachment(item.StoragePath, false); ent == nil || ent.failed {
				failed = true
			} else if ent.loading {
				loading = true
			} else {
				raw, fallback = ent.data, ent.thumb
			}
		}
		if !loading && !failed && item.Bitmap == nil && len(raw) > 0 {
			item.Bitmap, _ = ui.DecodeBitmap(raw)
		}
		bmp := cmp.Or(item.Bitmap, fallback)
		design.ApplyMaterial(ui.Box().Key("image-lightbox-stage").Style(style.Width(style.Fill), style.Height(stageH), style.Radius(t.Radius.Control), style.Align(style.Center), style.Justify(style.Center), style.Padding(t.Space.Inset.NestedX), style.Gap(t.Space.Rel.Tight), style.Overflow(style.Clip)), design.MaterialSunken).Children(func() {
			if !loading && !failed && bmp != nil {
				ui.Box().Key("image-lightbox-canvas").Style(style.Width(style.Fill), style.Height(style.Fill)).Draw(func(p *ui.Painter, r ui.Rect) { p.Image(bmp, r, ui.Contain) })
			} else if loading {
				hCenter(t.Space.Rel.Tight, func() {
					design.DotLoader(dots.PatternOrbit, 16, t.Color.Accent, tr("feedback.attachments.loading"))
					secondaryCaption(tr("feedback.attachments.loading"))
				})
			} else {
				vStack(t.Space.Rel.Tight, func() {
					secondaryCaption(tr("feedback.attachments.load_failed"))
					if item.StoragePath != "" {
						inlineButton(design.ButtonSecondary, tr("common.retry")).Key("image-lightbox-retry").OnClick(func() { s.loadSpaceAttachment(item.StoragePath, true); s.notify() })
					}
				}).Style(style.Align(style.Center))
			}
		})
	}, func() {
		if len(lb.items) > 1 {
			leadingIconButton(design.ButtonSecondary, remixicon.ArrowLeft, tr("feedback.attachments.prev")).Key("image-lightbox-prev").OnClick(func() { step(-1) })
			trailingIconButton(design.ButtonSecondary, tr("feedback.attachments.next"), remixicon.ArrowRight).Key("image-lightbox-next").OnClick(func() { step(1) })
		}
	})
}

// --- Feedback Dialog UI ---

func (s *viewState) renderFeedbackDialog() {
	st := &s.feedbackDialog
	if st.capturingWindow {
		return
	}
	if st.open {
		s.ensureCommunityAuthLoaded()
	}
	title, blockDismiss := tr("feedback.dialog.title"), st.submitting || s.imageLightbox.open
	openSig := bindSignal(&st.open, true, func(cur bool) {
		if !cur && !st.submitting {
			s.closeFeedbackDialog()
		}
	})
	studioDialogSig(openSig, design.DialogOptions{Key: "feedback-dialog", Label: title, DisableBackdropClose: blockDismiss, DisableEscapeClose: blockDismiss}, currentTheme().Space(135), func(panel ui.Element) {
		if !st.open {
			return
		}
		auth := s.ensureCommunityAuthLoaded()
		signedIn := auth.Authenticated && auth.UserID != "" && strings.TrimSpace(auth.GitHubLogin) != ""
		if st.problem == "feedback.error.auth" && st.authStamp != s.community.authStamp {
			st.problem = ""
		}
		panel.Key("feedback-dialog").Style(style.MaxWidth(style.Percent(92)))
		if signedIn && st.result.TicketID == 0 && !st.submitting && !st.capturingWindow && !s.imageLightbox.open {
			s.bindFeedbackDropHandlers(panel)
		}
		titleSig, descSig := bindSignal(&st.title, false), bindSignal(&st.description, false)
		t, closeDialog := design.TokensOf(), func() { openSig.Set(false); s.closeFeedbackDialog(); s.notify() }
		design.DialogScrollScaffold("feedback-dialog-scroll", func() {
			hRow(t.Space.Rel.Tight, func() {
				heading(title, 2).Style(style.Grow(1), style.MinWidth(0))
				if signedIn && st.result.TicketID == 0 {
					secondaryCaption("@"+auth.GitHubLogin).Style(style.NoShrink(true), style.SingleLine(true))
				}
			})
		}, func() { s.renderFeedbackDialogBody(st, signedIn, titleSig, descSig) }, func() {
			if st.result.TicketID > 0 || !signedIn {
				outlineButton(tr("common.close")).OnClick(closeDialog)
				if st.result.TicketID > 0 {
					primaryButton(tr("feedback.receipt.open_space")).OnClick(func() {
						id := st.result.TicketID
						closeDialog()
						s.openMySpace(spaceTabFeedback, id)
						s.notify()
					})
				}
				return
			}
			outlineButton(tr("common.cancel")).Disabled(st.submitting).OnClick(guardClick(st.submitting, closeDialog))
			lbl := tr(pick(st.submitting, "feedback.action.submitting", "feedback.action.submit"))
			ui.DynamicOn(func() bool { return st.canSubmitWith(signedIn, titleSig.Get(), descSig.Get()) }, func(canSubmit bool) {
				primaryActionButton(lbl, st.submitting).Disabled(!canSubmit).OnClick(func() {
					st.title, st.description = titleSig.Peek(), descSig.Peek()
					if st.canSubmit(signedIn) {
						s.submitFeedbackDialog(auth)
						s.notify()
					}
				})
			})
		})
	})
}

func (s *viewState) renderFeedbackDialogBody(st *feedbackDialogState, signedIn bool, titleSig, descSig *ui.Signal[string]) {
	t := design.TokensOf()
	vStack(t.Space.Rel.Group, func() {
		if st.result.TicketID > 0 {
			hWrapCenter(t.Space.Rel.Tight, func() {
				design.Icon(remixicon.CircleCheck).Style(style.Width(18), style.Height(18), style.NoShrink(true), style.TextColor(design.StateScale(design.StateSuccess).Fg)).Role(ui.RoleNone)
				ui.Text(tr("feedback.receipt.title")).Style(style.FontSize(t.Type.CardTitle), style.FontWeight(600), style.TextColor(t.Color.FgPrimary))
				smBadge(fmt.Sprintf("#%d", st.result.TicketID), design.StateSuccess, badgeSoft)
			})
			prettyText(trf("feedback.receipt.summary", "id", st.result.TicketID)).Style(style.FontSize(t.Type.Body), style.TextColor(t.Color.FgSecondary))
			return
		}
		if !signedIn {
			prettyText(tr("feedback.auth.prompt")).Style(style.FontSize(t.Type.Body), style.TextColor(t.Color.FgSecondary))
			hRow(t.Space.Rel.Tight, func() { s.renderCommunitySignInButton(false, "settings.community.sign_in", true) })
			return
		}
		vStack(t.Space.Rel.Atomic, func() {
			secondaryCaption(tr("feedback.category.label")).Style(style.FontWeight(600), style.SingleLine(true))
			segmentedControl(tr("feedback.category.label"), &st.category, trNativeOpts(st.submitting, community.FeedbackCategoryBug, "feedback.category.bug", community.FeedbackCategoryFeature, "feedback.category.feature", community.FeedbackCategoryModelRequest, "feedback.category.model_request", community.FeedbackCategoryOther, "feedback.category.other"))
		})
		s.renderFeedbackTextField("feedback-title", "feedback.field.title", "feedback.field.title_placeholder", &st.title, titleSig, community.MaxFeedbackTitleRunes, false, st.submitting)
		s.renderFeedbackTextField("feedback-description", "feedback.field.description", "feedback.field.description_placeholder", &st.description, descSig, community.MaxFeedbackDescriptionRunes, true, st.submitting)
		s.renderFeedbackAttachmentsSection(st)
		vStack(t.Space.Rel.Tight, func() {
			studioCheckbox(&st.includeDiagnostics, tr("feedback.field.include_diagnostics")).Key("feedback-include-diagnostics").Disabled(st.submitting)
			if activeDiag, basePreviewJSON, _ := st.activeDiagnostics(); st.includeDiagnostics && activeDiag != nil {
				ui.DynamicOn(func() int { return pick(len(descSig.Get()) > 16*1024, len(descSig.Get()), 0) }, func(overLen int) {
					previewJSON := basePreviewJSON
					if overLen > 0 {
						st.description = descSig.Peek()
						previewJSON = formatFeedbackDiagnosticsJSON(st.buildPayload().Diagnostics)
					}
					if previewJSON != "" {
						design.FoldKeyedWith("feedback-diag-preview", tr("feedback.preview.toggle"), true, false, func() { diagnosticLogBlock("feedback-diag-json", "", previewJSON, false) })
					}
				})
			}
		})
		if st.problem == "feedback.error.auth" {
			noticeBanner(noticeBannerOptions{Key: "feedback-auth-error", Kind: design.StateDanger, Size: bannerCompact, Message: tr(st.problem), NoTransition: true, Actions: func() { s.renderCommunitySignInButton(true, "feedback.action.sign_in_again", true) }})
		} else if st.problem != "" {
			compactNotice(design.StateDanger, tr(st.problem))
		}
	})
}

func (s *viewState) renderFeedbackTextField(key, labelKey, placeholderKey string, val *string, sig *ui.Signal[string], maxRunes int, multiline, disabled bool) {
	t := design.TokensOf()
	normalFg, dangerFg, runes := t.Color.FgSecondary, design.StateScale(design.StateDanger).Fg, func() int { return utf8.RuneCountInString(strings.TrimSpace(sig.Get())) }
	vStack(t.Space.Rel.Atomic, func() {
		hRow(t.Space.Rel.Tight, func() {
			secondaryCaption(tr(labelKey)).Style(style.FontWeight(600), style.Grow(1), style.SingleLine(true))
			ui.Text(func() string { return fmt.Sprintf("%d / %d", runes(), maxRunes) }).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.NoShrink(true), style.TextColor(func() style.Color { return pick(runes() > maxRunes, dangerFg, normalFg) }))
		})
		box := studioTextBox(val, design.TextBoxOptions{Multiline: multiline, Placeholder: tr(placeholderKey), OnPaste: func(string) bool { return s.ingestFeedbackClipboard(safeCurrentContext(), false) }}).Key(key).Label(tr(labelKey)).Disabled(disabled).Style(style.Width(style.Fill))
		if multiline {
			box.Style(style.MinHeight(96), style.MaxHeight(180))
		}
	})
}
