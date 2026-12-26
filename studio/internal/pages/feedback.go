package pages

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	st "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	_ "golang.org/x/image/webp"

	"inferyard/internal/community"
	"inferyard/internal/redaction"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

const (
	maxFeedbackBreadcrumbs, maxFeedbackBreadcrumbScopes, maxFeedbackContextItems, feedbackThumbMaxSide                         = 40, 16, 5, 240
	spaceAttachmentCacheMax, spaceAttachmentAutoLoadTicketLimit, spaceAttachmentMaxConcurrent, spaceAttachmentMaxManualTickets = 60, 6, 4, 13
)

type (
	fbMap                   = map[string]any
	fbErr                   = core.ApiError
	fbUp                    = community.FeedbackAttachmentUpload
	fbRes                   = community.FeedbackSubmitResult
	fbAttEnt                = spaceAttachmentCacheEntry
	feedbackDraftAttachment struct {
		id     uint64
		upload fbUp
		thumb  *ui.Bitmap
	}
	spaceAttachmentCacheEntry struct {
		loading, queued, failed bool
		data                    []byte
		thumb                   *ui.Bitmap
		lastUsed                uint64
	}
	fbLB struct {
		Key, Filename, StoragePath string
		SizeBytes                  int64
		Width, Height              int
		Data                       []byte
		Bitmap                     *ui.Bitmap
	}
	imageLightboxState struct {
		open, fromDraft bool
		items           []fbLB
		index           int
	}
	feedbackBreadcrumbRing struct {
		mu         sync.Mutex
		byNode     map[string][]string
		lastByNode map[string]string
		nodeOrder  []string
	}
	fbRec struct {
		targetNodeID, headline, pendingLogKey string
		err                                   *fbErr
	}
	feedbackDialogState struct {
		open, inferredError, includeDiagnostics, dragOver, capturingWindow, submitting     bool
		category, title, description, errorCode, diagnosticsJSON, baseDiagnosticsJSON      string
		pendingLogKey, pendingTargetNodeID, pendingHeadline, attachErr, problem, authStamp string
		attachSeq, captureSeq, submitSeq                                                   uint64
		diagnostics, baseDiagnostics                                                       *community.FeedbackDiagnostics
		pendingErr                                                                         *fbErr
		attachments                                                                        []feedbackDraftAttachment
		result                                                                             fbRes
	}
	fbEvItem struct {
		Family, Kind, State, Stage string
		AgentBench                 *struct{ Stage string } `json:"agent_bench"`
		Error                      *fbErr
	}
	fbEvDoc struct {
		NodeID string `json:"node_id"`
		fbEvItem
		Engine, Task, Job *fbEvItem
		Notice            *struct {
			Hint      string
			ExitCode  *int `json:"exit_code"`
			WhileAway bool `json:"while_away"`
		}
	}
	fbProb struct {
		err error
		key string
	}
)

var feedbackProblemTable = []fbProb{{community.ErrNotAuthenticated, "feedback.error.auth"}, {community.ErrAuthExpired, "feedback.error.auth"}, {community.ErrAccountChanged, "feedback.error.auth"}, {community.ErrAccountBlocked, "feedback.error.account_blocked"}, {community.ErrRateLimited, "feedback.error.rate_limit"}, {community.ErrTooManyScreenshots, "feedback.error.too_many_screenshots"}, {community.ErrScreenshotTooLarge, "feedback.error.screenshot_too_large"}, {community.ErrInvalidScreenshot, "feedback.error.invalid_screenshot"}, {community.ErrScreenshotUploadFailed, "feedback.error.screenshot_upload_failed"}, {community.ErrScreenshotUploadIncomplete, "feedback.error.upload_incomplete"}, {community.ErrPayloadTooLarge, "feedback.error.payload_too_large"}, {community.ErrInvalidFeedbackPayload, "feedback.error.invalid_payload"}, {community.ErrInvalidFeedbackResponse, "feedback.error.invalid_response"}}

func guardClick(dis bool, fn func()) func() { return func() { emitIf(!dis, fn) } }
func apiErrCode(e *fbErr) string            { return pick(e != nil, lbPtr(e).Code, "") }
func fbTS(fin *string, start string) string { return lbTrim(cmp.Or(emptyText(fin), start)) }
func putNonEmpty(m fbMap, kv ...string) {
	for i := 0; i+1 < len(kv); i += 2 {
		v := lbTrim(kv[i+1])
		emitIf(v != "", func() { m[kv[i]] = v })
	}
}
func (s *viewState) nextFeedbackDialogBase() feedbackDialogState {
	emitIf(s.imageLightbox.open && s.imageLightbox.fromDraft, s.closeImageLightbox)
	return feedbackDialogState{attachSeq: s.feedbackDialog.attachSeq, captureSeq: s.feedbackDialog.captureSeq + 1, submitSeq: s.feedbackDialog.submitSeq + 1}
}
func (s *viewState) initFeedbackDialog(diag, baseDiag *community.FeedbackDiagnostics, errCode, title string, inferred bool) {
	d, dj := s.nextFeedbackDialogBase(), formatFeedbackDiagnosticsJSON(diag)
	d.open, d.category, d.errorCode, d.title, d.inferredError, d.includeDiagnostics = true, community.FeedbackCategoryBug, errCode, title, inferred, true
	d.diagnostics, d.diagnosticsJSON, d.baseDiagnostics, d.baseDiagnosticsJSON = diag, dj, baseDiag, pick(baseDiag == diag, dj, formatFeedbackDiagnosticsJSON(baseDiag))
	s.feedbackDialog = d
}
func (s *viewState) openFeedbackDialogGeneral() {
	baseDiag := s.buildStudioFeedbackDiagnostics("", nil, "")
	if r, ok := s.recentFeedbackErrorForGeneral(); ok && r.err != nil {
		s.initFeedbackDialog(s.buildStudioFeedbackDiagnostics(r.targetNodeID, r.err, r.headline), baseDiag, lbTrim(r.err.Code), "", true)
		s.attachPendingFeedbackLog(r.pendingLogKey, r.targetNodeID, r.err, r.headline)
	} else {
		s.initFeedbackDialog(baseDiag, baseDiag, "", "", false)
	}
}
func (s *viewState) openFeedbackDialogFromErrorForNode(targetNodeID string, e *fbErr, customHeadline string) {
	code, hl := lbTrim(apiErrCode(e)), lbTrim(customHeadline)
	emitIf(hl == "" && e != nil, func() { hl = lbTrim(resolveErrorHeadlineText(e)) })
	hl = cmp.Or(hl, code)
	s.initFeedbackDialog(s.buildStudioFeedbackDiagnostics(targetNodeID, e, hl), nil, code, redaction.SanitizeFeedbackText(hl, community.MaxFeedbackTitleRunes, true), false)
}
func (s *viewState) attachPendingFeedbackLog(logKey, nodeID string, e *fbErr, hl string) {
	if logKey != "" && e != nil && s.feedbackDialog.open {
		cp := *e
		s.feedbackDialog.pendingLogKey, s.feedbackDialog.pendingTargetNodeID, s.feedbackDialog.pendingErr, s.feedbackDialog.pendingHeadline = logKey, nodeID, &cp, hl
		tail, ok := s.peekLoadedLogTail(logKey)
		emitIf(ok, func() { s.backfillFeedbackLogTail(logKey, tail) })
	}
}
func (s *viewState) backfillFeedbackLogTail(key, tail string) {
	if d := &s.feedbackDialog; d.open && !d.submitting && d.result.TicketID == 0 && key != "" && d.pendingLogKey == key && d.pendingErr != nil && lbTrim(tail) != "" {
		if enr := enrichDownloadFeedbackError(d.pendingErr, tail); enr != nil && lbTrim(stringDetail(enr.Details, "log_tail")) != "" {
			nid, hl := d.pendingTargetNodeID, d.pendingHeadline
			d.pendingLogKey, d.pendingTargetNodeID, d.pendingErr, d.pendingHeadline = "", "", nil, ""
			d.diagnostics = s.buildStudioFeedbackDiagnostics(nid, enr, hl)
			d.diagnosticsJSON = formatFeedbackDiagnosticsJSON(d.diagnostics)
		}
	}
}
func (s *viewState) resetFeedbackForAuthChange() { s.closeFeedbackDialog(); s.closeImageLightbox() }
func (s *viewState) closeFeedbackDialog()        { s.feedbackDialog = s.nextFeedbackDialogBase() }
func (s *viewState) feedbackTargetNode(targetNodeID string) (core.NodeSnapshot, bool) {
	node := s.activeNode()
	if id := lbTrim(targetNodeID); id != "" {
		var ok bool
		if node, ok = s.findNode(id); !ok {
			return core.NodeSnapshot{Record: core.NodeRecord{NodeID: id}}, id == core.LocalNodeID
		}
	}
	isLocal := node.Record.NodeID == "" || node.Record.NodeID == core.LocalNodeID
	emitIf(isLocal, func() { node.Record.NodeID = core.LocalNodeID })
	return node, isLocal
}
func (s *viewState) buildStudioFeedbackDiagnostics(targetNodeID string, e *fbErr, customHeadline string) *community.FeedbackDiagnostics {
	info := s.aboutBuildInfo()
	node, isLocal := s.feedbackTargetNode(targetNodeID)
	osName, archName := lbTrim(node.Record.OS), lbTrim(node.Record.Arch)
	pOS, pArch, pOK := strings.Cut(nodeTargetPlatform(node), "/")
	emitIf((osName == "" || archName == "") && pOK, func() { osName, archName = cmp.Or(osName, lbTrim(pOS)), cmp.Or(archName, lbTrim(pArch)) })
	emitIf(isLocal, func() { osName, archName = cmp.Or(osName, runtime.GOOS), cmp.Or(archName, runtime.GOARCH) })
	var hw community.FeedbackHardwareSummary
	cands := [3]json.RawMessage{node.DeviceSnapshot.Snapshot, node.Record.CachedDeviceSnapshot, pick(isLocal, s.device.Snapshot, json.RawMessage(nil))}
	if i := lbIdx(cands[:], func(b json.RawMessage) bool { return len(b) > 0 }); i >= 0 {
		obj, err := parseDeviceSnapshot(cands[i])
		emitIf(err == nil && len(obj) > 0, func() { hw = community.ExtractFeedbackHardware(fbMap(obj)) })
	}
	in := community.FeedbackDiagnosticsInput{Client: community.FeedbackSourceStudio, StudioVersion: strings.TrimPrefix(lbTrim(info.Version), "v"), CLIVersion: s.nodeCLIVersion(node), GitCommit: formatAboutCommit(info.GitCommit, info.Dirty), OS: osName, Arch: archName, OSVersion: hw.OSVersion, HardwareLabel: hw.HardwareLabel, HardwareClass: hw.HardwareClass, CPU: hw.CPU, MemoryGB: hw.MemoryGB, GPUs: hw.GPUs, Context: s.buildStudioFeedbackContext(node, isLocal)}
	emitIf(s.feedbackMatchesActiveNode(node, isLocal), func() { in.RecentEvents = s.feedbackEvents.snapshot(node.Record.NodeID) })
	if e != nil {
		hl, _, detailText, logTail := resolveErrorBannerParts(e)
		rest := filterErrorRestDetails(e.Details)
		emitIf(detailText != "", func() { setMap(&rest, "detail", any(detailText)) })
		in.ErrorCode, in.ErrorHeadline, in.Limitations, in.ErrorDetails, in.LogTail = lbTrim(e.Code), cmp.Or(lbTrim(customHeadline), hl), slices.Clone(e.Limitations), rest, cmp.Or(logTail, lbTrim(stringDetail(e.Details, "output_tail")))
	}
	return community.BuildFeedbackDiagnostics(in)
}
func formatFeedbackDiagnosticsJSON(diag *community.FeedbackDiagnostics) (out string) {
	emitIf(diag != nil, func() { raw, _ := json.MarshalIndent(diag, "", "  "); out = string(raw) })
	return
}
func (d *feedbackDialogState) activeDiagnostics() (*community.FeedbackDiagnostics, string, string) {
	b := d.inferredError && (!d.includeDiagnostics || d.category != community.FeedbackCategoryBug)
	return pick(b, d.baseDiagnostics, d.diagnostics), pick(b, d.baseDiagnosticsJSON, d.diagnosticsJSON), pick(b, "", d.errorCode)
}
func (d *feedbackDialogState) buildPayload() community.FeedbackPayload {
	cat := lbTrim(d.category)
	activeDiag, _, errCode := d.activeDiagnostics()
	p := community.FeedbackPayload{SchemaVersion: community.FeedbackSchemaVersion, Source: community.FeedbackSourceStudio, Category: pick(community.IsValidFeedbackCategory(cat), cat, community.FeedbackCategoryBug), Title: lbTrim(d.title), Description: lbTrim(d.description), ErrorCode: lbTrim(errCode)}
	if d.includeDiagnostics && activeDiag != nil {
		cp := *activeDiag
		cp.GPUs, cp.Limitations, cp.RecentEvents, cp.ErrorDetails, cp.Context = slices.Clone(activeDiag.GPUs), slices.Clone(activeDiag.Limitations), slices.Clone(activeDiag.RecentEvents), maps.Clone(activeDiag.ErrorDetails), maps.Clone(activeDiag.Context)
		p.AppVersion, p.HardwareLabel, p.HardwareClass, p.Diagnostics = cp.StudioVersion, cp.HardwareLabel, cp.HardwareClass, &cp
		emitIf(cp.OS != "" && cp.Arch != "", func() { p.OSPlatform = cp.OS + "/" + cp.Arch })
		community.FitFeedbackPayload(&p)
	}
	return p
}
func (d *feedbackDialogState) canSubmit(ok bool) bool { return d.fbCan(ok, d.title, d.description) }
func (d *feedbackDialogState) fbCan(signedIn bool, title, desc string) bool {
	tR, dR := lbRunes(title), lbRunes(desc)
	return signedIn && !d.submitting && !d.capturingWindow && d.result.TicketID == 0 && tR >= 1 && tR <= community.MaxFeedbackTitleRunes && dR <= community.MaxFeedbackDescriptionRunes
}
func (s *viewState) submitFeedbackDialog(auth community.AuthStatus) {
	if d := &s.feedbackDialog; !d.submitting && !d.capturingWindow && d.open && auth.UserID != "" {
		payload := d.buildPayload()
		if err := community.ValidateFeedbackPayload(&payload); err != nil {
			d.problem = feedbackProblemKey(err)
		} else {
			uploads, uid := lbMap(d.attachments, func(a feedbackDraftAttachment) fbUp { return a.upload }), auth.UserID
			d.submitting, d.problem, d.attachErr, d.authStamp, d.submitSeq = true, "", "", s.community.authStamp, d.submitSeq+1
			seq := d.submitSeq
			goAsync(s, func(baseCtx context.Context) (fbRes, error) {
				ctx, cancel := context.WithTimeout(baseCtx, pick(len(uploads) > 0, 60*time.Second, 30*time.Second))
				defer cancel()
				return community.SubmitFeedback(ctx, payload, community.SubmitFeedbackOptions{ExpectedUserID: uid, Attachments: uploads})
			}, func(res fbRes, err error) {
				if cur := &s.feedbackDialog; cur.submitSeq == seq {
					cur.submitting = false
					if err != nil {
						cur.problem = feedbackProblemKey(err)
						emitIf(errors.Is(err, community.ErrScreenshotUploadIncomplete), func() { s.invalidateSpaceCache(uid) })
						return
					}
					cur.result, cur.attachments, cur.pendingLogKey, cur.pendingTargetNodeID, cur.pendingErr, cur.pendingHeadline = res, nil, "", "", nil, ""
					s.invalidateSpaceCache(uid)
				}
			})
		}
	}
}
func feedbackProblemKey(err error) string {
	if i := lbIdx(feedbackProblemTable, func(p fbProb) bool { return errors.Is(err, p.err) }); i >= 0 {
		return feedbackProblemTable[i].key
	}
	return pick(err == nil, "", "feedback.error.network")
}
func (r *feedbackBreadcrumbRing) record(nodeID, kind, detail string) {
	if r != nil && lbTrim(kind) != "" {
		scope, det := core.CanonicalNodeID(nodeID), lbTrim(strings.NewReplacer("\r", " ", "\n", " ").Replace(detail))
		body := lbTrim(kind) + pick(det != "", ": "+det, "")
		stamp := time.Now().UTC().Format("15:04:05Z") + " " + body
		r.mu.Lock()
		defer r.mu.Unlock()
		emitIf(r.byNode == nil, func() { r.byNode, r.lastByNode = map[string][]string{}, map[string]string{} })
		if r.lastByNode[scope] != body {
			if _, ok := r.byNode[scope]; !ok {
				for r.nodeOrder = append(r.nodeOrder, scope); len(r.nodeOrder) > maxFeedbackBreadcrumbScopes; r.nodeOrder = r.nodeOrder[1:] {
					delete(r.byNode, r.nodeOrder[0])
					delete(r.lastByNode, r.nodeOrder[0])
				}
			}
			items := append(r.byNode[scope], stamp)
			emitIf(len(items) > maxFeedbackBreadcrumbs, func() { items = slices.Clone(items[len(items)-maxFeedbackBreadcrumbs:]) })
			r.lastByNode[scope], r.byNode[scope] = body, items
		}
	}
}
func (r *feedbackBreadcrumbRing) snapshot(nodeID string) []string {
	if r != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		return slices.Clone(r.byNode[core.CanonicalNodeID(nodeID)])
	}
	return nil
}
func (s *viewState) recordFeedbackEventForNode(nodeID, kind, detail string) {
	emitIf(s != nil, func() { s.feedbackEvents.record(nodeID, kind, detail) })
}
func (s *viewState) recordBusEventsForFeedback(events []core.Event) {
	for _, ev := range events {
		nid, k, d, ok := summarizeCoreEventForFeedback(ev)
		emitIf(ok, func() { s.recordFeedbackEventForNode(nid, k, d) })
	}
}
func summarizeCoreEventForFeedback(ev core.Event) (string, string, string, bool) {
	if ev.Type == "settings.updated" || ev.Type == "assets.updated" || ev.Type == "engine.updates" {
		return core.LocalNodeID, ev.Type, "", true
	}
	var doc fbEvDoc
	isNode := ev.Type == "node.job.updated" || ev.Type == "node.service.exited"
	if (ev.Type == "node.job.updated" && nodeJobEventProgressOnly(ev.Data)) || (json.Unmarshal(ev.Data, &doc) != nil && ev.Type != "service.exited") || (isNode && lbTrim(doc.NodeID) == "") {
		return "", "", "", false
	}
	nid, errStr := pick(isNode, core.CanonicalNodeID(doc.NodeID), core.LocalNodeID), func(e *fbErr) string { c := lbTrim(apiErrCode(e)); return pick(c != "", "err="+c, "") }
	switch ev.Type {
	case "download.state", "run.state", "node.job.updated":
		if t := pick(isNode, doc.Job, doc.Task); t != nil {
			d := strings.Join(appendNonEmpty(nil, t.Kind, t.State, pick(ev.Type == "download.state", t.Stage, ""), pick(t.AgentBench != nil, lbPtr(t.AgentBench).Stage, ""), errStr(t.Error)), " ")
			return nid, map[string]string{"download.state": "download", "run.state": "run", "node.job.updated": "node.job"}[ev.Type], d, d != ""
		}
	case "engine.state":
		e := pick(doc.Engine != nil, doc.Engine, &doc.fbEvItem)
		d := strings.Join(appendNonEmpty(nil, e.Family, e.State, errStr(e.Error)), " ")
		return core.LocalNodeID, "engine", d, d != ""
	case "service.exited", "node.service.exited":
		n := lbPtr(doc.Notice)
		return nid, ev.Type, pick(doc.Notice != nil, strings.Join(appendNonEmpty(nil, n.Hint, pick(n.ExitCode != nil, lbFmt("exit=%d", lbPtr(n.ExitCode)), ""), pick(n.WhileAway, "while_away", "")), " "), ""), true
	}
	return "", "", "", false
}
func (s *viewState) feedbackMatchesActiveNode(node core.NodeSnapshot, isLocal bool) bool {
	activeNode, activeIsLocal := s.feedbackTargetNode("")
	return pick(isLocal || activeIsLocal, isLocal && activeIsLocal, node.Record.NodeID != "" && node.Record.NodeID == activeNode.Record.NodeID)
}
func (s *viewState) buildStudioFeedbackContext(node core.NodeSnapshot, isLocal bool) fbMap {
	ctx := fbMap{"target_node": pick(isLocal, "local", "remote")}
	if s.feedbackMatchesActiveNode(node, isLocal) {
		page := canonicalPageID(s.selected)
		subtab := map[string]string{"services": pick(s.servicesTab == servicesTabClients, "clients", "services"), "models": cmp.Or(map[int]string{modelsTabInstalled: "installed", modelsTabDownloadable: "downloadable"}[s.modelsTab], "recommended"), "benchmarks": pick(s.agentBench != nil && s.agentBench.sweep, "sweep", pick(s.agentBench != nil && s.agentBench.selected, "agent_bench", "standard")), "reports": cmp.Or(map[int]string{reportsTabAgentBench: "agent_bench", reportsTabSweeps: "sweeps"}[s.reportsTab], "standard"), "settings": cmp.Or(map[int]string{settingsTabNetwork: "network", settingsTabDesktop: "desktop", settingsTabWorkspace: "workspace", settingsTabAbout: "about"}[s.settingsTab], "general")}[page]
		ctx["page"], ctx["hf_mirror_mode"] = page, cmp.Or(map[hfMirrorMode]string{hfMirrorBySetting: "setting", hfMirrorByEnv: "env"}[effectiveHFMirrorMode(s.settings)], "off")
		putNonEmpty(ctx, "subtab", subtab, "download_source", s.settings.Effective.DownloadSource)
		emitIf(lbTrim(emptyText(s.settings.Effective.DownloadProxy)) != "", func() { ctx["proxy_configured"] = true })
		if eng, ok := s.findEngineAsset(s.engine); s.engine != "" && ok {
			putNonEmpty(ctx, "selected_engine_family", eng.Family, "selected_engine_kind", eng.Kind, "selected_engine_install_mode", eng.InstallMode, "selected_engine_version", eng.Version)
		}
		selM, hasM := s.findModelAsset(s.model)
		if hasM = hasM && s.model != ""; hasM {
			putNonEmpty(ctx, "selected_model_format", selM.Format)
			emitIf(lbPtr(selM.ContextLength) > 0, func() { ctx["selected_model_context_length"] = *selM.ContextLength })
			ctx["selected_model_available"] = selM.Available
		}
		if page == "benchmarks" && s.agentBench != nil && s.agentBench.selected {
			emitIf(s.agentBench.context > 0, func() { ctx["agent_context_tier"] = s.agentBench.context })
			putNonEmpty(ctx, "agent_block_reason", pick(isLocal, s.agentBenchStartBlockReason, func() string { return s.remoteAgentBenchBlockReason(node, selM, hasM) })())
			if cur := s.activeAgentBenchCurrent(); cur != nil {
				emitIf(int(cur.stage) >= 0 && int(cur.stage) < len(agentStageWireNames), func() { ctx["agent_task_stage"] = agentStageWireNames[cur.stage] })
				ctx["agent_task_turns"] = cur.currentTurn
			}
		}
	}
	ec, mk := apiErrCode, func(st string, kv ...string) fbMap { m := fbMap{"state": st}; putNonEmpty(m, kv...); return m }
	dl := func(s, k, g string, e *fbErr) fbMap { return mk(s, "kind", k, "stage", g, "error_code", ec(e)) }
	runItem := func(t core.RunTask) fbMap {
		ab := lbPtr(t.AgentBench)
		m := dl(t.State, t.Kind, ab.Stage, t.Error)
		emitIf(ab.Context > 0, func() { m["context"] = ab.Context })
		return m
	}
	if isLocal {
		putNonEmpty(ctx, "engine_service_state", s.engineState.State, "engine_service_family", pick(lbTrim(s.engineState.State) != "", s.engineState.Family, ""))
		putCappedList(ctx, "downloads", s.downloads, func(t core.DownloadTask) fbMap { return dl(t.State, t.Kind, t.Stage, t.Error) })
		putCappedList(ctx, "tasks", s.tasks, runItem)
	} else {
		ctx["remote_online"] = node.Online
		putNonEmpty(ctx, "remote_transport", node.Record.Transport)
		putCappedList(ctx, "downloads", visibleRemoteDownloads(node.Downloads, s.nodes.engineUpdateTargets[node.Record.NodeID]), func(t core.RemoteDownloadTask) fbMap { return dl(t.State, t.Kind, t.Stage, t.Error) })
		putCappedList(ctx, "tasks", node.Jobs, func(j core.RemoteNodeJob) fbMap { return runItem(j.Task) })
		putCappedList(ctx, "services", node.Services, func(v core.EngineState) fbMap {
			return mk(v.State, "engine_family", v.Family, "error_code", ec(v.Error))
		})
	}
	return ctx
}
func putCappedList[T any](dst fbMap, key string, items []T, fn func(T) fbMap) {
	n := min(len(items), maxFeedbackContextItems)
	emitIf(n > 0, func() { dst[key] = lbMap(items[:n], func(v T) any { return fn(v) }) })
}
func compareFeedbackTimestamps(a, b string) int {
	a, b = lbTrim(a), lbTrim(b)
	ta, eA := time.Parse(time.RFC3339Nano, a)
	tb, eB := time.Parse(time.RFC3339Nano, b)
	return pick(eA == nil && eB == nil, ta.Compare(tb), strings.Compare(a, b))
}
func newestIdx[T any](items []T, tsOf func(int, T) (string, bool)) int {
	best, bestTS := -1, ""
	for i, item := range items {
		ts, ok := tsOf(i, item)
		emitIf(ok && (best == -1 || compareFeedbackTimestamps(ts, bestTS) > 0), func() { best, bestTS = i, ts })
	}
	return best
}
func (s *viewState) recentFeedbackErrorForGeneral() (fbRec, bool) {
	node, isLocal := s.feedbackTargetNode("")
	tid, out := pick(isLocal, "", node.Record.NodeID), fbRec{}
	mk := func(e *fbErr, h, k string) (fbRec, bool) { return fbRec{tid, h, k, e}, e != nil }
	hit, hit3 := func(r fbRec, ok bool) bool { emitIf(ok, func() { out = r }); return ok }, func(r fbRec, _ string, ok bool) bool { emitIf(ok, func() { out = r }); return ok }
	agentErr := func(act bool) (fbRec, bool) {
		if w := s.agentBench; w == nil {
			return fbRec{}, false
		} else if act && w.current != nil && w.current.apiErr != nil && w.current.nodeID == tid {
			return mk(w.current.apiErr, w.current.reason, "")
		} else {
			return mk(pick(w.readErr != nil && w.opened != nil && w.opened.nodeID == tid, w.readErr, (*fbErr)(nil)), w.readError, "")
		}
	}
	svcErr := func() (fbRec, bool) {
		if isLocal {
			return mk(s.engineState.Error, "", "")
		}
		i := lbIdx(node.Services, func(v core.EngineState) bool { return v.State == "failed" && v.Error != nil })
		return pick(i >= 0, func() (fbRec, bool) { return mk(node.Services[i].Error, "", "") }, func() (fbRec, bool) { return fbRec{}, false })()
	}
	latestDL := func() (fbRec, string, bool) {
		if isLocal {
			if idx := newestIdx(s.downloads, func(i int, t core.DownloadTask) (string, bool) {
				return fbTS(t.FinishedAt, t.StartedAt), t.State == "failed" && t.Error != nil && !s.downloadResolved(t, i)
			}); idx >= 0 {
				t := s.downloads[idx]
				err, pKey := s.downloadErrorForTask(t)
				fromHF, _, _ := modelDownloadSourceState(t)
				bl := extractPreflightBlockers(err.Details)
				codes, _ := buildPreflightBlockerIndex(bl)
				hl, _ := resolveDownloadErrorHeadline(err, bl, codes, lbTrim(stringDetail(err.Details, "failure_stage")), t.Kind == "model" && fromHF && effectiveHFMirrorMode(s.settings) != hfMirrorOff)
				return fbRec{"", hl, pKey, err}, fbTS(t.FinishedAt, t.StartedAt), true
			}
		} else if vis := visibleRemoteDownloads(node.Downloads, s.nodes.engineUpdateTargets[node.Record.NodeID]); len(vis) > 0 {
			if idx := newestIdx(vis, func(_ int, d core.RemoteDownloadTask) (string, bool) {
				return fbTS(d.FinishedAt, d.StartedAt), d.State == "failed" && d.Error != nil
			}); idx >= 0 {
				d := vis[idx]
				mir := d.Kind == "model" && (d.Source == core.DownloadSourceHuggingFace || isHuggingFaceURL(d.SourceURL)) && effectiveHFMirrorMode(s.settings) == hfMirrorBySetting
				return fbRec{tid, remoteDownloadErrorText(d.Error, mir), "", d.Error}, fbTS(d.FinishedAt, d.StartedAt), true
			}
		}
		return fbRec{}, "", false
	}
	latestRun := func() (fbRec, string, bool) {
		runs := pick(isLocal, s.tasks, lbMap(node.Jobs, func(j core.RemoteNodeJob) core.RunTask { return j.Task }))
		if i := newestIdx(runs, func(_ int, t core.RunTask) (string, bool) { return fbTS(t.FinishedAt, emptyText(t.StartedAt)), true }); i >= 0 && runs[i].State == "failed" && runs[i].Error != nil {
			b := runs[i]
			return fbRec{tid, pick(b.Kind == "agent_bench", formatAgentBenchErrorText(b.Error), ""), "", b.Error}, fbTS(b.FinishedAt, emptyText(b.StartedAt)), true
		}
		return fbRec{}, "", false
	}
	pg := canonicalPageID(s.selected)
	if (slices.Contains([]string{"downloads", "models", "engines"}, pg) && hit3(latestDL())) ||
		(pg == "benchmarks" && ((s.agentBench != nil && (s.agentBench.selected || (s.benchFlowOpen && s.activeAgentBenchCurrent() != nil)) && hit(agentErr(true))) || hit3(latestRun()))) ||
		(pg == "services" && hit(svcErr())) || (pg == "reports" && (hit(agentErr(false)) || hit(mk(cmp.Or(s.reportsError, s.sweepsError, s.detailError), "", "")))) || hit(mk(s.failure, "", "")) {
		return out, true
	}
	dl, dlTS, hasDL := latestDL()
	run, runTS, hasRun := latestRun()
	if hasDL || hasRun {
		return pick(hasDL && (!hasRun || compareFeedbackTimestamps(dlTS, runTS) >= 0), dl, run), true
	}
	if hit(agentErr(true)) || hit(svcErr()) {
		return out, true
	}
	return mk(pick(isLocal, cmp.Or(s.refreshFailure, s.reportsError, s.sweepsError, s.detailError), cmp.Or(node.LastProbeErr, node.EngineUpdateErr, node.CLIUpgrade.Error)), "", "")
}
func (s *viewState) addFeedbackAttachmentBytes(f string, b []byte) bool { return s.fbIngest(f, b, nil) }
func (s *viewState) fbIngest(filename string, raw []byte, paths []string) bool {
	d, added, firstErr, useBytes := &s.feedbackDialog, 0, "", len(raw) > 0 || len(paths) == 0
	emitIf(useBytes && strings.HasSuffix(filename, "-"), func() { d.attachSeq++; filename = lbFmt("%s%d.png", filename, d.attachSeq) })
	for i := range pick(useBytes, 1, len(paths)) {
		if len(d.attachments) >= community.MaxFeedbackAttachments {
			firstErr = cmp.Or(firstErr, trf("feedback.attachments.error.limit", "max", community.MaxFeedbackAttachments))
			break
		}
		up, err := pick(useBytes, func() (fbUp, error) { return community.ValidateFeedbackAttachment(filename, raw) }, func() (fbUp, error) { return community.LoadFeedbackAttachmentFile(paths[i]) })()
		if err == nil {
			if thumb, decErr := ui.DecodeBitmapScaled(up.Data, feedbackThumbMaxSide); decErr == nil && thumb != nil {
				d.attachSeq++
				d.attachments, added = append(d.attachments, feedbackDraftAttachment{d.attachSeq, up, thumb}), added+1
				continue
			}
		}
		firstErr = cmp.Or(firstErr, tr(pick(errors.Is(err, community.ErrScreenshotTooLarge), "feedback.attachments.error.too_large", pick(err == nil || errors.Is(err, community.ErrInvalidScreenshot), "feedback.attachments.error.invalid", "feedback.attachments.error.read_failed"))))
	}
	d.attachErr = firstErr
	return added > 0
}
func (s *viewState) runAttachmentFetch(capture bool) {
	if d, subSeq, hook, win, open, ctx := &s.feedbackDialog, s.feedbackDialog.submitSeq, s.captureWindow, s.win, s.openDialog, s.bgCtx(); capture || open != nil || win != nil {
		emitIf(!capture && open == nil, func() { open = mygo.Dialog.Open })
		if capture {
			d.capturingWindow, d.attachErr, d.dragOver, d.captureSeq = true, "", false, d.captureSeq+1
			s.notify()
		}
		capSeq, syncMode, opts := d.captureSeq, s.win == nil && s.updateWindow == nil, mygo.OpenDialogOptions{Parent: win, Title: tr("feedback.attachments.pick_title"), Multiple: true, Filters: []mygo.FileFilter{{Name: tr("feedback.attachments.filter_name"), Extensions: []string{"png", "jpg", "jpeg", "webp"}}}}
		settle := pick(design.MotionAnimated(), design.MotionPanel.Tokens().Exit+80*time.Millisecond, time.Duration(0))
		run := func() {
			raw, paths, err := []byte(nil), []string(nil), error(nil)
			if !capture {
				paths, err = open(opts)
			} else if hook != nil {
				raw, err = hook()
			} else {
				if settle > 0 {
					select {
					case <-time.After(settle):
					case <-ctx.Done():
						return
					}
				}
				if ctx.Err() != nil {
					return
				}
				raw, err = win.CapturePage()
			}
			apply := func() {
				if cur := &s.feedbackDialog; cur.open && cur.submitSeq == subSeq && (!capture || cur.captureSeq == capSeq) {
					cur.capturingWindow = cur.capturingWindow && !capture
					errK, pfx := pick(capture, "feedback.attachments.error.capture_failed", "feedback.attachments.error.read_failed"), pick(capture, "studio-window-", "")
					lbDo(err != nil || (capture && len(raw) == 0), func() { cur.attachErr = tr(errK) }, func() { emitIf(len(raw) > 0 || len(paths) > 0, func() { s.fbIngest(pfx, raw, paths) }) })
				}
			}
			lbDo(syncMode, func() { apply(); s.notify() }, func() { s.updateViewIfActive(apply) })
		}
		lbDo(syncMode, run, func() { go run() })
	}
}
func (s *viewState) ingestFeedbackClipboard(c *ui.Context, fromToolbar bool) bool {
	if d := &s.feedbackDialog; d.open && !d.submitting && !d.capturingWindow && (fromToolbar || (d.result.TicketID == 0 && !s.imageLightbox.open)) && (!fromToolbar || len(d.attachments) < community.MaxFeedbackAttachments) {
		img, paths := []byte(nil), []string(nil)
		if s.readClipboardImage != nil {
			img, paths = s.readClipboardImage()
		} else if c != nil {
			cb, fmts := c.Clipboard(), c.Clipboard().Formats()
			for _, f := range [3]transfer.Format{transfer.PNG, "image/jpeg", "image/webp"} {
				emitIf(len(img) == 0 && slices.Contains(fmts, f), func() { img, _ = cb.Data(f).Read(f) })
			}
			emitIf(len(img) == 0 && (slices.Contains(fmts, transfer.FileList) || slices.Contains(fmts, transfer.URIList)), func() { paths, _ = cb.Data(transfer.FileList, transfer.URIList).Files() })
		} else if s.win != nil {
			img = mygo.Clipboard.ReadImage()
			emitIf(len(img) == 0, func() { paths, _ = mygo.Clipboard.ReadFiles() })
		}
		if len(img) == 0 && !fromToolbar {
			exts := []string{".png", ".jpg", ".jpeg", ".webp"}
			paths = retainSlice(paths, func(p string) bool { return slices.Contains(exts, strings.ToLower(filepath.Ext(lbTrim(p)))) })
		}
		if len(img) > 0 || len(paths) > 0 {
			s.fbIngest("clipboard-", img, paths)
			s.notify()
			return true
		}
		emitIf(fromToolbar, s.lbN(func() { d.attachErr = tr("feedback.attachments.error.clipboard_empty") }))
	}
	return false
}
func (s *viewState) bindFeedbackDropHandlers(panel ui.Element) {
	ui.Shortcut(ui.Cmd, ui.KeyV, func() { s.ingestFeedbackClipboard(safeCurrentContext(), false) })
	d := &s.feedbackDialog
	setDrag := func(o bool) { emitIf(d.dragOver != o, s.lbN(func() { d.dragOver = o })) }
	drop := func(r []byte, p []string) {
		d.dragOver = false
		emitIf(len(r) > 0 || len(p) > 0, func() { s.fbIngest("dropped-", r, p) })
		s.notify()
	}
	panel.OnFileDragOver(setDrag).OnFileDrop(func(f []string) { drop(nil, f) }).OnDataDragOver(func(_ transfer.Offer, o bool) { setDrag(o) }).OnDataDrop(transfer.DropOptions{Formats: []transfer.Format{transfer.PNG, transfer.FileList, transfer.URIList}, Operations: transfer.Copy}, func(dr transfer.Drop) { r, _ := dr.Data.Read(transfer.PNG); p, _ := dr.Data.Files(); drop(r, p) })
}
func (s *viewState) loadSpaceAttachment(storagePath string, retry bool) *fbAttEnt {
	key, sp := lbTrim(storagePath), &s.community.space
	if ent := sp.attachmentCache[key]; key == "" || (ent != nil && (!retry || ent.loading)) {
		emitIf(ent != nil && !retry, func() { sp.attachmentUseSeq++; ent.lastUsed = sp.attachmentUseSeq })
		return ent
	}
	emitIf(retry, func() { deleteSpaceAttachmentCacheKey(sp, key) })
	if auth := s.ensureCommunityAuthLoaded(); !s.communityNetworkDisabled() && auth.Authenticated && auth.UserID != "" && pruneSpaceAttachmentCache(sp) {
		sp.attachmentUseSeq++
		ent := &fbAttEnt{loading: true, queued: true, lastUsed: sp.attachmentUseSeq}
		setMap(&sp.attachmentCache, key, ent)
		sp.attachmentCacheOrder, sp.attachmentQueue = append(sp.attachmentCacheOrder, key), append(sp.attachmentQueue, key)
		s.drainSpaceAttachmentQueue(auth.UserID, sp.epoch)
		return ent
	}
	return nil
}
func (s *viewState) drainSpaceAttachmentQueue(uid string, epoch uint64) {
	for sp := &s.community.space; sp.attachmentInFlight < spaceAttachmentMaxConcurrent && len(sp.attachmentQueue) > 0; {
		key := sp.attachmentQueue[0]
		sp.attachmentQueue = sp.attachmentQueue[1:]
		if ent := sp.attachmentCache[key]; ent != nil && ent.loading && ent.queued {
			ent.queued, sp.attachmentInFlight = false, sp.attachmentInFlight+1
			goAsync(s, func(baseCtx context.Context) (fbAttEnt, error) {
				ctx, cancel := context.WithTimeout(baseCtx, 30*time.Second)
				defer cancel()
				if raw, _, err := community.FetchMyFeedbackAttachment(ctx, key, community.SpaceRequestOptions{ExpectedUserID: uid}); err == nil && len(raw) > 0 {
					if thumb, decErr := ui.DecodeBitmapScaled(raw, feedbackThumbMaxSide); decErr == nil && thumb != nil {
						return fbAttEnt{data: raw, thumb: thumb}, nil
					}
				}
				return fbAttEnt{failed: true}, nil
			}, func(res fbAttEnt, _ error) {
				if cur := &s.community.space; s.spaceStateMatches(uid, epoch) {
					cur.attachmentInFlight = max(0, cur.attachmentInFlight-1)
					e := cur.attachmentCache[key]
					emitIf(e != nil, func() { e.loading, e.failed, e.data, e.thumb = false, res.failed, res.data, res.thumb })
					s.drainSpaceAttachmentQueue(uid, epoch)
				}
			})
		}
	}
}
func markSpaceTicketAttachmentsLoaded(sp *spaceUIState, ticketID int64) {
	if !sp.loadedAttachments[ticketID] {
		setMap(&sp.loadedAttachments, ticketID, true)
		for sp.loadedAttachmentsOrder = append(sp.loadedAttachmentsOrder, ticketID); len(sp.loadedAttachments) > spaceAttachmentMaxManualTickets && len(sp.loadedAttachmentsOrder) > 0; sp.loadedAttachmentsOrder = sp.loadedAttachmentsOrder[1:] {
			oldest := sp.loadedAttachmentsOrder[0]
			delete(sp.loadedAttachments, oldest)
			if idx := lbIdx(sp.tickets, func(t csTick) bool { return t.ID == oldest }); idx >= 0 {
				for _, att := range sp.tickets[idx].Attachments {
					emitIf(sp.attachmentCache[att.Path] != nil && sp.attachmentCache[att.Path].queued, func() { deleteSpaceAttachmentCacheKey(sp, att.Path) })
				}
			}
		}
	}
}
func pruneSpaceAttachmentCache(sp *spaceUIState) bool {
	sp.attachmentCacheOrder = slices.DeleteFunc(sp.attachmentCacheOrder, func(k string) bool { return sp.attachmentCache[k] == nil })
	for len(sp.attachmentCache) >= spaceAttachmentCacheMax {
		evict := -1
		for i, k := range sp.attachmentCacheOrder {
			e := sp.attachmentCache[k]
			emitIf(e != nil && !e.loading && (evict < 0 || e.lastUsed < sp.attachmentCache[sp.attachmentCacheOrder[evict]].lastUsed), func() { evict = i })
		}
		if evict < 0 {
			return false
		}
		delete(sp.attachmentCache, sp.attachmentCacheOrder[evict])
		sp.attachmentCacheOrder = slices.Delete(sp.attachmentCacheOrder, evict, evict+1)
	}
	return true
}
func deleteSpaceAttachmentCacheKey(sp *spaceUIState, key string) {
	delete(sp.attachmentCache, key)
	eq := func(k string) bool { return k == key }
	sp.attachmentCacheOrder, sp.attachmentQueue = slices.DeleteFunc(sp.attachmentCacheOrder, eq), slices.DeleteFunc(sp.attachmentQueue, eq)
}
func renderAttachmentThumbTile(k string, tileW, previewH float32, filename, subtitle string, bmp *ui.Bitmap, failed bool, onPreview, onRetry, onRemove func(), removeDis bool) {
	t := lbTok()
	thumbRad := design.ConcentricRadius(t.Radius.Control, t.Space.Inset.ControlY)
	sd, fg3, base := st.FontSize(t.Type.ShellDetail), st.TextColor(t.Color.FgTertiary), []st.Attr{lbFill, st.Height(previewH), st.Radius(thumbRad), st.Background(t.Color.Canvas)}
	lbCol(func() {
		if bmp != nil {
			ui.ButtonBase().Key(k + "-btn").Style(append(base, st.Overflow(st.Clip), st.Cursor(st.CursorZoomIn))...).Label(trf("feedback.attachments.preview_aria", "name", filename)).OnClick(onPreview).Draw(func(p *ui.Painter, r ui.Rect) { p.Image(bmp, r, ui.Contain) })
		} else {
			rLbl, lLbl := tr("common.retry"), tr("feedback.attachments.loading")
			lbBox(pick(failed, func() { ghostButton(rLbl).Key(k + "-retry").OnClick(onRetry) }, func() { lbSpin(14, lLbl) }), append(base, centerXY)...).Key(k + pick(failed, "-failed", "-loading"))
		}
		hRow(t.Space.Rel.Atomic, func() {
			vGrow(0, func() {
				lbT(filename, sd, st.FontWeight(pick(onRemove != nil, 500, 400)), st.TextColor(pick(onRemove != nil, t.Color.FgPrimary, t.Color.FgSecondary)), lb1Line)
				emitIf(subtitle != "", func() { lbT(subtitle, sd, lbTnum, fg3, lb1Line) })
			})
			rmL, rmK, onRm := trf("feedback.attachments.remove_aria", "name", filename), k+"-remove", guardClick(removeDis, onRemove)
			emitIf(onRemove != nil, func() { cardGhostIconButton(remixicon.X, rmL).Key(rmK).Disabled(removeDis).OnClick(onRm) })
		})
	}, st.Width(tileW), st.Padding(t.Space.Inset.ControlY), st.Gap(t.Space.Rel.Atomic), st.Radius(t.Radius.Control), st.Background(t.Color.Sunken), styleIf(currentPreferences().HighContrast, border1(t.Color.BorderStrong))).Key(k)
}
func (s *viewState) renderFeedbackAttachmentsSection(d *feedbackDialogState) {
	c, t, busy, atLimit := ui.Current(), lbTok(), d.submitting || d.capturingWindow, len(d.attachments) >= community.MaxFeedbackAttachments
	tb := func(k string, ic func() *ui.SVG, lK string, dis bool, fn func(), ex ...st.Attr) {
		sizedIconLabelButton(lbBGhost, design.SizeSM, buttonIconLeading, ic, tr(lK)).Key(k).Style(ex...).Disabled(dis).OnClick(guardClick(dis, fn))
	}
	vStack(t.Space.Rel.Tight, func() {
		toolbarRow(func() {
			aLbl, cnt := tr("feedback.attachments.label"), lbFmt("%d / %d", len(d.attachments), community.MaxFeedbackAttachments)
			hCenter(t.Space.Rel.Atomic, func() { secondaryCaption(aLbl).Style(st.FontWeight(600), lb1Line); captionNum(cnt).Style(lbNoShr) })
			ui.Spacer()
			hWrapCenter(t.Space.Rel.Atomic, func() {
				tb("feedback-attach-add", remixicon.Plus, "feedback.attachments.add", busy || atLimit || !s.canBrowse(), func() { s.runAttachmentFetch(false) })
				tb("feedback-attach-paste", remixicon.Copy, "feedback.attachments.paste", busy || atLimit, func() { s.ingestFeedbackClipboard(c, true) })
				tb("feedback-attach-capture", remixicon.Monitor, pick(d.capturingWindow, "feedback.attachments.capturing", "feedback.attachments.capture"), busy || atLimit || (s.win == nil && s.captureWindow == nil), func() { s.runAttachmentFetch(true) }, st.MarginEnd(-t.Space.Inset.ControlCompact))
			})
		})
		if len(d.attachments) == 0 {
			hint, hCol := tr(pick(d.dragOver, "feedback.attachments.drop_hint", "feedback.attachments.empty_hint")), pick(d.dragOver, t.Color.Accent, t.Color.FgTertiary)
			restBdr := pick(currentPreferences().HighContrast, t.Color.BorderStrong, t.Color.BorderSubtle.Alpha(0.5))
			lbBox(func() { capTxt(hint, hCol, lb1Line) }, lbFill, st.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), st.Radius(t.Radius.Control), st.Background(pick(d.dragOver, t.Color.AccentSelection, t.Color.Sunken)), border1(pick(d.dragOver, t.Color.Accent, restBdr)), centerXY).Key("feedback-attach-dropzone")
		} else {
			lbRow(func() {
				for i, att := range d.attachments {
					id, idx := att.id, i
					del := func(a feedbackDraftAttachment) bool { return a.id == id }
					onRm := s.lbN(func() {
						d.attachments = slices.DeleteFunc(d.attachments, del)
						d.attachErr = pick(len(d.attachments) < community.MaxFeedbackAttachments, "", d.attachErr)
					})
					renderAttachmentThumbTile(lbFmt("feedback-attach-item-%d", id), 148, 80, att.upload.Filename, formatAttachmentSize(int64(len(att.upload.Data))), att.thumb, false, s.lbN(func() { s.openDraftAttachmentLightbox(idx) }), nil, onRm, busy)
				}
			}, lbFill, st.Wrap(true), st.Gap(t.Space.Rel.Tight), st.Radius(t.Radius.Control), st.Padding(t.Space.Inset.ControlY), st.Background(pick(d.dragOver, t.Color.AccentSelection, st.Transparent)), border1(pick(d.dragOver, t.Color.Accent, st.Transparent))).Key("feedback-attach-strip")
		}
		csErrNotice("", d.attachErr)
	})
}
func (s *viewState) renderSpaceFeedbackAttachments(cardKey string, attachments []community.FeedbackAttachment) {
	lbRow(func() {
		for i, att := range attachments {
			ent, idx, path := lbPtr(s.loadSpaceAttachment(att.Path, false)), i, att.Path
			onPrev := s.lbN(func() {
				s.openLightboxItems(lbMap(attachments, func(a community.FeedbackAttachment) fbLB {
					return fbLB{Key: a.Path, Filename: a.Filename, SizeBytes: a.SizeBytes, Width: lbPtr(a.Width), Height: lbPtr(a.Height), StoragePath: a.Path}
				}), idx, false)
			})
			renderAttachmentThumbTile(lbFmt("%s-att-%d", cardKey, idx), 120, 72, att.Filename, "", ent.thumb, ent.failed, onPrev, s.lbN(func() { s.loadSpaceAttachment(path, true) }), nil, false)
		}
	}, lbFill, st.Wrap(true), st.Gap(lbTok().Space.Rel.Tight)).Key(cardKey + "-attachments")
}
func formatAttachmentSize(n int64) string {
	return pick(n >= 1<<20, lbFmt("%.1f MB", float64(n)/(1<<20)), pick(n >= 1<<10, lbFmt("%d KB", (n+512)>>10), lbFmt("%d B", n)))
}
func (s *viewState) closeImageLightbox() { s.imageLightbox = imageLightboxState{} }
func (s *viewState) openLightboxItems(items []fbLB, index int, fromDraft bool) {
	if len(items) > 0 {
		s.imageLightbox = imageLightboxState{true, fromDraft, items, pick(index >= 0 && index < len(items), index, 0)}
	}
}
func (s *viewState) openDraftAttachmentLightbox(index int) {
	s.openLightboxItems(lbMap(s.feedbackDialog.attachments, func(a feedbackDraftAttachment) fbLB {
		return fbLB{Key: lbFmt("draft-%d", a.id), Filename: a.upload.Filename, SizeBytes: int64(len(a.upload.Data)), Width: a.upload.Width, Height: a.upload.Height, Data: a.upload.Data}
	}), index, true)
}
func (s *viewState) renderImageLightboxDialog() {
	if lb := &s.imageLightbox; lb.open && len(lb.items) > 0 {
		n := len(lb.items)
		lb.index = pick(lb.index >= 0 && lb.index < n, lb.index, 0)
		item, t := &lb.items[lb.index], lbTok()
		modalW, stageH := lightboxModalBounds(520, 240)
		step, title := func(d int) { emitIf(n > 1, s.lbN(func() { lb.index = (lb.index + d + n) % n })) }, cmp.Or(item.Filename, tr("feedback.attachments.lightbox_title"))
		prev, next := func() { step(-1) }, func() { step(1) }
		onP := func(p ui.Element) {
			emitIf(n > 1, func() { p.OverlayShortcut(0, ui.KeyLeft, prev); p.OverlayShortcut(0, ui.KeyRight, next) })
		}
		s.renderLightboxDialog("image-lightbox", title, &lb.open, modalW, s.closeImageLightbox, onP, func(closeLB func()) {
			fillRow(t.Space.Rel.Tight, func() {
				truncText(title, t.Type.CardTitle, 600, t.Color.FgPrimary, false)
				emitIf(n > 1, func() { lbNeut(lbFmt("%d / %d", lb.index+1, n)) })
				meta := joinNonEmptyParts(pick(item.Width > 0 && item.Height > 0, lbFmt("%d × %d", item.Width, item.Height), ""), pick(item.SizeBytes > 0, formatAttachmentSize(item.SizeBytes), ""))
				emitIf(meta != "", func() { tertiaryCaption(meta).Style(lbTnum, lbNoShr, lb1Line) })
				ui.Spacer()
				outlineIconButton(remixicon.X, tr("common.close")).Key("image-lightbox-close-icon").OnClick(closeLB)
			})
		}, func() {
			raw, loading, failed, fallback := item.Data, false, false, (*ui.Bitmap)(nil)
			if item.StoragePath != "" {
				ent := s.loadSpaceAttachment(item.StoragePath, false)
				failed, loading = ent == nil || ent.failed, ent != nil && ent.loading
				emitIf(!failed && !loading, func() { raw, fallback = ent.data, ent.thumb })
			}
			emitIf(!loading && !failed && item.Bitmap == nil && len(raw) > 0, func() { item.Bitmap, _ = ui.DecodeBitmap(raw) })
			bmp := cmp.Or(item.Bitmap, fallback)
			design.ApplyMaterial(ui.Box().Key("image-lightbox-stage").Style(lbFill, st.Height(stageH), st.Radius(t.Radius.Control), centerXY, st.Padding(t.Space.Inset.NestedX), st.Gap(t.Space.Rel.Tight), st.Overflow(st.Clip)), design.MaterialSunken).Children(func() {
				if !loading && !failed && bmp != nil {
					ui.Box().Key("image-lightbox-canvas").Style(lbFill, st.Height(st.Fill)).Draw(func(p *ui.Painter, r ui.Rect) { p.Image(bmp, r, ui.Contain) })
				} else if loading {
					lLbl := tr("feedback.attachments.loading")
					hCenter(t.Space.Rel.Tight, func() { lbSpin(16, lLbl); secondaryCaption(lLbl) })
				} else {
					rLbl, onR, fLbl := tr("common.retry"), s.lbN(func() { s.loadSpaceAttachment(item.StoragePath, true) }), tr("feedback.attachments.load_failed")
					rBtn := func() { inlineButton(lbBSec, rLbl).Key("image-lightbox-retry").OnClick(onR) }
					vStack(t.Space.Rel.Tight, func() { secondaryCaption(fLbl); emitIf(item.StoragePath != "", rBtn) }).Style(st.Align(st.Center))
				}
			})
		}, func() {
			if n > 1 {
				leadingIconButton(lbBSec, remixicon.ArrowLeft, tr("feedback.attachments.prev")).Key("image-lightbox-prev").OnClick(prev)
				trailingIconButton(lbBSec, tr("feedback.attachments.next"), remixicon.ArrowRight).Key("image-lightbox-next").OnClick(next)
			}
		})
	}
}
func (s *viewState) renderFeedbackDialog() {
	if d := &s.feedbackDialog; !d.capturingWindow {
		emitIf(d.open, func() { s.ensureCommunityAuthLoaded() })
		title, block := tr("feedback.dialog.title"), d.submitting || s.imageLightbox.open
		openSig := bindSignal(&d.open, true, func(cur bool) { emitIf(!cur && !d.submitting, s.closeFeedbackDialog) })
		studioDialogSig(openSig, design.DialogOptions{Key: "feedback-dialog", Label: title, DisableBackdropClose: block, DisableEscapeClose: block}, currentTheme().Space(135), func(panel ui.Element) {
			if d.open {
				auth, t := s.ensureCommunityAuthLoaded(), lbTok()
				in, titleSig, descSig := auth.Authenticated && auth.UserID != "" && lbTrim(auth.GitHubLogin) != "", bindSignal(&d.title, false), bindSignal(&d.description, false)
				closeDlg, noTk := s.lbN(func() { openSig.Set(false); s.closeFeedbackDialog() }), in && d.result.TicketID == 0
				emitIf(d.problem == "feedback.error.auth" && d.authStamp != s.community.authStamp, func() { d.problem = "" })
				panel.Key("feedback-dialog").Style(st.MaxWidth(st.Percent(92)))
				emitIf(noTk && !d.submitting && !d.capturingWindow && !s.imageLightbox.open, func() { s.bindFeedbackDropHandlers(panel) })
				uFn := func() { secondaryCaption("@"+auth.GitHubLogin).Style(lbNoShr, lb1Line) }
				hdr := func() {
					hRow(t.Space.Rel.Tight, func() { heading(title, 2).Style(st.Grow(1), lbMin0); emitIf(noTk, uFn) })
				}
				design.DialogScrollScaffold("feedback-dialog-scroll", hdr, func() {
					w6, fmtDiag := st.FontWeight(600), formatFeedbackDiagnosticsJSON
					vStack(t.Space.Rel.Group, func() {
						if d.result.TicketID > 0 {
							rt, c, sz, fp, idS := tr("feedback.receipt.title"), design.StateScale(lbSSuc).Fg, st.FontSize(t.Type.CardTitle), st.TextColor(t.Color.FgPrimary), lbFmt("#%d", d.result.TicketID)
							hWrapCenter(t.Space.Rel.Tight, func() { svgGlyph(remixicon.CircleCheck, 16, c); lbT(rt, sz, w6, fp); lbSoft(idS, lbSSuc) })
							prettyText(trf("feedback.receipt.summary", "id", d.result.TicketID)).Style(st.FontSize(t.Type.Body), st.TextColor(t.Color.FgSecondary), lbTnum)
						} else if !in {
							lbPre(tr("feedback.auth.prompt"), t.Type.Body, t.Color.FgSecondary)
							hRow(t.Space.Rel.Tight, func() { s.renderCommunitySignInButton(false, "settings.community.sign_in", true) })
						} else {
							cLbl, cOpts := tr("feedback.category.label"), trNativeOpts(d.submitting, community.FeedbackCategoryBug, "feedback.category.bug", community.FeedbackCategoryFeature, "feedback.category.feature", community.FeedbackCategoryModelRequest, "feedback.category.model_request", community.FeedbackCategoryOther, "feedback.category.other")
							vStack(t.Space.Rel.Atomic, func() { secondaryCaption(cLbl).Style(w6, lb1Line); segmentedControl(cLbl, &d.category, cOpts) })
							s.renderFeedbackTextField("feedback-title", "feedback.field.title", "feedback.field.title_placeholder", &d.title, titleSig, community.MaxFeedbackTitleRunes, false, d.submitting)
							s.renderFeedbackTextField("feedback-description", "feedback.field.description", "feedback.field.description_placeholder", &d.description, descSig, community.MaxFeedbackDescriptionRunes, true, d.submitting)
							s.renderFeedbackAttachmentsSection(d)
							vStack(t.Space.Rel.Tight, func() {
								studioCheckbox(&d.includeDiagnostics, tr("feedback.field.include_diagnostics")).Key("feedback-include-diagnostics").Disabled(d.submitting)
								if activeDiag, basePreviewJSON, _ := d.activeDiagnostics(); d.includeDiagnostics && activeDiag != nil {
									ui.DynamicOn(func() int { return pick(len(descSig.Get()) > 16*1024, len(descSig.Get()), 0) }, func(overLen int) {
										preview := basePreviewJSON
										emitIf(overLen > 0, func() { d.description = descSig.Peek(); preview = fmtDiag(d.buildPayload().Diagnostics) })
										if preview != "" {
											design.FoldKeyedWith("feedback-diag-preview", tr("feedback.preview.toggle"), true, false, func() { diagnosticLogBlock("feedback-diag-json", "", preview, false) })
										}
									})
								}
							})
							if d.problem != "" {
								si := func() { s.renderCommunitySignInButton(true, "feedback.action.sign_in_again", true) }
								lbDo(d.problem == "feedback.error.auth", func() { lbNotice("feedback-auth-error", lbSDng, tr(d.problem), si) }, func() { compactNotice(lbSDng, tr(d.problem)) })
							}
						}
					})
				}, func() {
					if d.result.TicketID > 0 || !in {
						outlineButton(tr("common.close")).OnClick(closeDlg)
						oLbl, onO := tr("feedback.receipt.open_space"), s.lbN(func() { id := d.result.TicketID; closeDlg(); s.openMySpace(spaceTabFeedback, id) })
						emitIf(d.result.TicketID > 0, func() { primaryButton(oLbl).OnClick(onO) })
					} else {
						outlineButton(tr("common.cancel")).Disabled(d.submitting).OnClick(guardClick(d.submitting, closeDlg))
						lbl, doSub := tr(pick(d.submitting, "feedback.action.submitting", "feedback.action.submit")), s.lbN(func() { s.submitFeedbackDialog(auth) })
						ui.DynamicOn(func() bool { return d.fbCan(in, titleSig.Get(), descSig.Get()) }, func(canSub bool) {
							primaryActionButton(lbl, d.submitting).Disabled(!canSub).OnClick(func() { d.title, d.description = titleSig.Peek(), descSig.Peek(); emitIf(d.canSubmit(in), doSub) })
						})
					}
				})
			}
		})
	}
}
func (s *viewState) renderFeedbackTextField(k, lblKey, phKey string, val *string, sig *ui.Signal[string], maxR int, multi, dis bool) {
	t, lbl := lbTok(), tr(lblKey)
	normFg, errFg, runes := t.Color.FgSecondary, design.StateScale(lbSDng).Fg, func() int { return lbRunes(sig.Get()) }
	vStack(t.Space.Rel.Atomic, func() {
		hRow(t.Space.Rel.Tight, func() {
			secondaryCaption(lbl).Style(st.FontWeight(600), st.Grow(1), lb1Line)
			ui.Text(func() string { return lbFmt("%d / %d", runes(), maxR) }).Style(st.FontSize(t.Type.Caption), lbTnum, lbNoShr, st.TextColor(func() st.Color { return pick(runes() > maxR, errFg, normFg) }))
		})
		studioTextBox(val, design.TextBoxOptions{Multiline: multi, Placeholder: tr(phKey), OnPaste: func(string) bool { return s.ingestFeedbackClipboard(safeCurrentContext(), false) }}).Key(k).Label(lbl).Disabled(dis).Style(lbFill, styleIf(multi, st.MinHeight(96), st.MaxHeight(180)))
	})
}
