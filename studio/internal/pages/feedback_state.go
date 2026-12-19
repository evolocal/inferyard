package pages

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"inferyard/internal/community"
	"inferyard/internal/redaction"
	"inferyard/studio/internal/core"
)

type feedbackDialogState struct {
	open                bool
	category            string
	title               string
	description         string
	errorCode           string
	inferredError       bool
	includeDiagnostics  bool
	diagnostics         *community.FeedbackDiagnostics
	diagnosticsJSON     string
	baseDiagnostics     *community.FeedbackDiagnostics
	baseDiagnosticsJSON string
	pendingLogKey       string
	pendingTargetNodeID string
	pendingErr          *core.ApiError
	pendingHeadline     string
	attachments         []feedbackDraftAttachment
	attachSeq           uint64
	attachErr           string
	dragOver            bool
	capturingWindow     bool
	captureSeq          uint64
	submitting          bool
	submitSeq           uint64
	problem             string
	authStamp           string
	result              community.FeedbackSubmitResult
}

func (s *viewState) openFeedbackDialogGeneral() {
	baseDiag := s.buildStudioFeedbackDiagnostics("", nil, "")
	baseJSON := formatFeedbackDiagnosticsJSON(baseDiag)
	diag, diagJSON, errCode, inferred := baseDiag, baseJSON, "", false
	if recent, ok := s.recentFeedbackErrorForGeneral(); ok && recent.err != nil {
		diag = s.buildStudioFeedbackDiagnostics(recent.targetNodeID, recent.err, recent.headline)
		diagJSON = formatFeedbackDiagnosticsJSON(diag)
		errCode = strings.TrimSpace(recent.err.Code)
		inferred = true
		prev := s.feedbackDialog
		s.feedbackDialog = feedbackDialogState{
			open:                true,
			category:            community.FeedbackCategoryBug,
			errorCode:           errCode,
			inferredError:       inferred,
			includeDiagnostics:  true,
			diagnostics:         diag,
			diagnosticsJSON:     diagJSON,
			baseDiagnostics:     baseDiag,
			baseDiagnosticsJSON: baseJSON,
			attachSeq:           prev.attachSeq,
			captureSeq:          prev.captureSeq + 1,
			submitSeq:           prev.submitSeq + 1,
		}
		s.attachPendingFeedbackLog(recent.pendingLogKey, recent.targetNodeID, recent.err, recent.headline)
		if s.imageLightbox.open && s.imageLightbox.fromDraft {
			s.closeImageLightbox()
		}
		return
	}
	prev := s.feedbackDialog
	s.feedbackDialog = feedbackDialogState{
		open:                true,
		category:            community.FeedbackCategoryBug,
		errorCode:           errCode,
		inferredError:       inferred,
		includeDiagnostics:  true,
		diagnostics:         diag,
		diagnosticsJSON:     diagJSON,
		baseDiagnostics:     baseDiag,
		baseDiagnosticsJSON: baseJSON,
		attachSeq:           prev.attachSeq,
		captureSeq:          prev.captureSeq + 1,
		submitSeq:           prev.submitSeq + 1,
	}
	if s.imageLightbox.open && s.imageLightbox.fromDraft {
		s.closeImageLightbox()
	}
}

func (s *viewState) attachPendingFeedbackLog(pendingLogKey, targetNodeID string, e *core.ApiError, headline string) {
	if pendingLogKey == "" || e == nil || !s.feedbackDialog.open {
		return
	}
	errCopy := *e
	s.feedbackDialog.pendingLogKey = pendingLogKey
	s.feedbackDialog.pendingTargetNodeID = targetNodeID
	s.feedbackDialog.pendingErr = &errCopy
	s.feedbackDialog.pendingHeadline = headline
	if tail, loaded := s.peekLoadedLogTail(pendingLogKey); loaded {
		s.backfillFeedbackLogTail(pendingLogKey, tail)
	}
}

func (s *viewState) backfillFeedbackLogTail(key, tail string) {
	st := &s.feedbackDialog
	if !st.open || st.submitting || st.result.TicketID > 0 || key == "" || st.pendingLogKey != key || st.pendingErr == nil {
		return
	}
	targetNodeID, headline := st.pendingTargetNodeID, st.pendingHeadline
	enriched := enrichDownloadFeedbackError(st.pendingErr, tail)
	st.pendingLogKey = ""
	st.pendingTargetNodeID = ""
	st.pendingErr = nil
	st.pendingHeadline = ""
	if enriched == nil || strings.TrimSpace(stringDetail(enriched.Details, "log_tail")) == "" {
		return
	}
	diag := s.buildStudioFeedbackDiagnostics(targetNodeID, enriched, headline)
	st.diagnostics = diag
	st.diagnosticsJSON = formatFeedbackDiagnosticsJSON(diag)
}

func (s *viewState) openFeedbackDialogFromErrorForNode(targetNodeID string, e *core.ApiError, customHeadline string) {
	headline := strings.TrimSpace(customHeadline)
	if headline == "" && e != nil {
		headline = strings.TrimSpace(resolveErrorHeadlineText(e))
	}
	if headline == "" && e != nil {
		headline = strings.TrimSpace(e.Code)
	}
	prefillTitle := redaction.SanitizeFeedbackText(headline, community.MaxFeedbackTitleRunes, true)
	errCode := ""
	if e != nil {
		errCode = strings.TrimSpace(e.Code)
	}
	diag := s.buildStudioFeedbackDiagnostics(targetNodeID, e, headline)
	prev := s.feedbackDialog
	s.feedbackDialog = feedbackDialogState{
		open:               true,
		category:           community.FeedbackCategoryBug,
		title:              prefillTitle,
		errorCode:          errCode,
		includeDiagnostics: true,
		diagnostics:        diag,
		diagnosticsJSON:    formatFeedbackDiagnosticsJSON(diag),
		attachSeq:          prev.attachSeq,
		captureSeq:         prev.captureSeq + 1,
		submitSeq:          prev.submitSeq + 1,
	}
	if s.imageLightbox.open && s.imageLightbox.fromDraft {
		s.closeImageLightbox()
	}
}

func (s *viewState) resetFeedbackForAuthChange() {
	prev := s.feedbackDialog
	s.feedbackDialog = feedbackDialogState{
		attachSeq:  prev.attachSeq,
		captureSeq: prev.captureSeq + 1,
		submitSeq:  prev.submitSeq + 1,
	}
	s.closeImageLightbox()
}

func (s *viewState) closeFeedbackDialog() {
	s.feedbackDialog.open = false
	s.feedbackDialog.submitting = false
	s.feedbackDialog.capturingWindow = false
	s.feedbackDialog.dragOver = false
	s.feedbackDialog.pendingLogKey = ""
	s.feedbackDialog.pendingTargetNodeID = ""
	s.feedbackDialog.pendingErr = nil
	s.feedbackDialog.pendingHeadline = ""
	s.feedbackDialog.attachments = nil
	s.feedbackDialog.attachErr = ""
	s.feedbackDialog.captureSeq++
	s.feedbackDialog.submitSeq++
	if s.imageLightbox.open && s.imageLightbox.fromDraft {
		s.closeImageLightbox()
	}
}

func (s *viewState) feedbackTargetNode(targetNodeID string) (core.NodeSnapshot, bool) {
	if id := strings.TrimSpace(targetNodeID); id != "" {
		if node, ok := s.findNode(id); ok {
			isLocal := node.Record.NodeID == "" || node.Record.NodeID == core.LocalNodeID
			if isLocal && node.Record.NodeID == "" {
				node.Record.NodeID = core.LocalNodeID
			}
			return node, isLocal
		}
		return core.NodeSnapshot{Record: core.NodeRecord{NodeID: id}}, id == core.LocalNodeID
	}
	node := s.activeNode()
	isLocal := node.Record.NodeID == "" || node.Record.NodeID == core.LocalNodeID
	if isLocal && node.Record.NodeID == "" {
		node.Record.NodeID = core.LocalNodeID
	}
	return node, isLocal
}

func feedbackNodePlatform(node core.NodeSnapshot, isLocal bool) (string, string) {
	osName := strings.TrimSpace(node.Record.OS)
	archName := strings.TrimSpace(node.Record.Arch)
	if osName == "" || archName == "" {
		if pOS, pArch, ok := strings.Cut(nodeTargetPlatform(node), "/"); ok {
			osName = cmp.Or(osName, strings.TrimSpace(pOS))
			archName = cmp.Or(archName, strings.TrimSpace(pArch))
		}
	}
	if isLocal {
		osName = cmp.Or(osName, runtime.GOOS)
		archName = cmp.Or(archName, runtime.GOARCH)
	}
	return osName, archName
}

func (s *viewState) feedbackNodeDeviceSnapshotRaw(node core.NodeSnapshot, isLocal bool) json.RawMessage {
	if len(node.DeviceSnapshot.Snapshot) > 0 {
		return node.DeviceSnapshot.Snapshot
	}
	if len(node.Record.CachedDeviceSnapshot) > 0 {
		return node.Record.CachedDeviceSnapshot
	}
	if isLocal {
		return s.device.Snapshot
	}
	return nil
}

func (s *viewState) buildStudioFeedbackDiagnostics(targetNodeID string, e *core.ApiError, customHeadline string) *community.FeedbackDiagnostics {
	info := s.aboutBuildInfo()
	studioVer := strings.TrimPrefix(strings.TrimSpace(info.Version), "v")
	commit := formatAboutCommit(info.GitCommit, info.Dirty)

	node, isLocal := s.feedbackTargetNode(targetNodeID)
	cliVer := s.nodeCLIVersion(node)
	osName, archName := feedbackNodePlatform(node, isLocal)

	var hw community.FeedbackHardwareSummary
	if snapObj, err := parseDeviceSnapshot(s.feedbackNodeDeviceSnapshotRaw(node, isLocal)); err == nil && len(snapObj) > 0 {
		hw = community.ExtractFeedbackHardware(map[string]any(snapObj))
	}

	in := community.FeedbackDiagnosticsInput{
		Client:        community.FeedbackSourceStudio,
		StudioVersion: studioVer,
		CLIVersion:    cliVer,
		GitCommit:     commit,
		OS:            osName,
		Arch:          archName,
		OSVersion:     hw.OSVersion,
		HardwareLabel: hw.HardwareLabel,
		HardwareClass: hw.HardwareClass,
		CPU:           hw.CPU,
		MemoryGB:      hw.MemoryGB,
		GPUs:          hw.GPUs,
	}
	if e != nil {
		headline, _, detailText, logTailText := resolveErrorBannerParts(e)
		headline = cmp.Or(strings.TrimSpace(customHeadline), headline)
		if logTailText == "" {
			logTailText = strings.TrimSpace(stringDetail(e.Details, "output_tail"))
		}
		rest := filterErrorRestDetails(e.Details)
		if detailText != "" {
			if rest == nil {
				rest = map[string]any{}
			}
			rest["detail"] = detailText
		}
		in.ErrorCode = strings.TrimSpace(e.Code)
		in.ErrorHeadline = headline
		in.Limitations = append([]string(nil), e.Limitations...)
		in.ErrorDetails = rest
		in.LogTail = logTailText
	}
	return community.BuildFeedbackDiagnostics(in)
}

func cloneFeedbackDiagnostics(src *community.FeedbackDiagnostics) *community.FeedbackDiagnostics {
	if src == nil {
		return nil
	}
	cp := *src
	if len(src.GPUs) > 0 {
		cp.GPUs = append([]string(nil), src.GPUs...)
	}
	if len(src.Limitations) > 0 {
		cp.Limitations = append([]string(nil), src.Limitations...)
	}
	if len(src.ErrorDetails) > 0 {
		cp.ErrorDetails = maps.Clone(src.ErrorDetails)
	}
	return &cp
}

func formatFeedbackDiagnosticsJSON(diag *community.FeedbackDiagnostics) string {
	if diag == nil {
		return ""
	}
	raw, err := json.MarshalIndent(diag, "", "  ")
	if err != nil {
		return ""
	}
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
		SchemaVersion: community.FeedbackSchemaVersion,
		Source:        community.FeedbackSourceStudio,
		Category:      cat,
		Title:         strings.TrimSpace(st.title),
		Description:   strings.TrimSpace(st.description),
		ErrorCode:     strings.TrimSpace(activeErrCode),
	}
	if st.includeDiagnostics && activeDiag != nil {
		diag := cloneFeedbackDiagnostics(activeDiag)
		p.AppVersion = diag.StudioVersion
		if diag.OS != "" && diag.Arch != "" {
			p.OSPlatform = diag.OS + "/" + diag.Arch
		}
		p.HardwareLabel = diag.HardwareLabel
		p.HardwareClass = diag.HardwareClass
		p.Diagnostics = diag
		community.FitFeedbackPayload(&p)
	}
	return p
}

func (st *feedbackDialogState) canSubmit(signedIn bool) bool {
	return st.canSubmitWith(signedIn, st.title, st.description)
}

func (st *feedbackDialogState) canSubmitWith(signedIn bool, title, description string) bool {
	if st.submitting || st.capturingWindow || !signedIn || st.result.TicketID > 0 {
		return false
	}
	titleRunes := utf8.RuneCountInString(strings.TrimSpace(title))
	descRunes := utf8.RuneCountInString(strings.TrimSpace(description))
	return titleRunes >= 1 && titleRunes <= community.MaxFeedbackTitleRunes && descRunes <= community.MaxFeedbackDescriptionRunes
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
	uploads := make([]community.FeedbackAttachmentUpload, 0, len(st.attachments))
	for _, att := range st.attachments {
		uploads = append(uploads, att.upload)
	}
	st.submitting = true
	st.problem = ""
	st.attachErr = ""
	st.authStamp = s.community.authStamp
	st.submitSeq++
	seq := st.submitSeq
	expectedUserID := auth.UserID
	timeout := 30 * time.Second
	if len(uploads) > 0 {
		timeout = 60 * time.Second
	}

	baseCtx := s.ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	go func() {
		reqCtx, cancel := context.WithTimeout(baseCtx, timeout)
		defer cancel()
		res, err := community.SubmitFeedback(reqCtx, payload, community.SubmitFeedbackOptions{
			ExpectedUserID: expectedUserID,
			Attachments:    uploads,
		})
		s.updateViewIfActive(func() {
			if s.feedbackDialog.submitSeq != seq {
				return
			}
			s.feedbackDialog.submitting = false
			if err != nil {
				s.feedbackDialog.problem = feedbackProblemKey(err)
				if errors.Is(err, community.ErrScreenshotUploadIncomplete) {
					s.invalidateSpaceCache(expectedUserID)
				}
				return
			}
			s.feedbackDialog.result = res
			s.feedbackDialog.pendingLogKey = ""
			s.feedbackDialog.pendingTargetNodeID = ""
			s.feedbackDialog.pendingErr = nil
			s.feedbackDialog.pendingHeadline = ""
			s.feedbackDialog.attachments = nil
			s.invalidateSpaceCache(expectedUserID)
		})
	}()
}

func feedbackProblemKey(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, community.ErrNotAuthenticated),
		errors.Is(err, community.ErrAuthExpired),
		errors.Is(err, community.ErrAccountChanged):
		return "feedback.error.auth"
	case errors.Is(err, community.ErrAccountBlocked):
		return "feedback.error.account_blocked"
	case errors.Is(err, community.ErrRateLimited):
		return "feedback.error.rate_limit"
	case errors.Is(err, community.ErrTooManyScreenshots):
		return "feedback.error.too_many_screenshots"
	case errors.Is(err, community.ErrScreenshotTooLarge):
		return "feedback.error.screenshot_too_large"
	case errors.Is(err, community.ErrInvalidScreenshot):
		return "feedback.error.invalid_screenshot"
	case errors.Is(err, community.ErrScreenshotUploadFailed):
		return "feedback.error.screenshot_upload_failed"
	case errors.Is(err, community.ErrScreenshotUploadIncomplete):
		return "feedback.error.upload_incomplete"
	case errors.Is(err, community.ErrPayloadTooLarge):
		return "feedback.error.payload_too_large"
	case errors.Is(err, community.ErrInvalidFeedbackPayload):
		return "feedback.error.invalid_payload"
	case errors.Is(err, community.ErrInvalidFeedbackResponse):
		return "feedback.error.invalid_response"
	default:
		return "feedback.error.network"
	}
}
