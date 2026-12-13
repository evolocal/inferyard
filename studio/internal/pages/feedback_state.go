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
	open               bool
	category           string
	title              string
	description        string
	errorCode          string
	includeDiagnostics bool
	diagnostics        *community.FeedbackDiagnostics
	diagnosticsJSON    string
	submitting         bool
	submitSeq          uint64
	problem            string
	authStamp          string
	result             community.FeedbackSubmitResult
}

func (s *viewState) openFeedbackDialogGeneral() {
	diag := s.buildStudioFeedbackDiagnostics(nil, "")
	s.feedbackDialog = feedbackDialogState{
		open:               true,
		category:           community.FeedbackCategoryBug,
		includeDiagnostics: true,
		diagnostics:        diag,
		diagnosticsJSON:    formatFeedbackDiagnosticsJSON(diag),
		submitSeq:          s.feedbackDialog.submitSeq + 1,
	}
}

func (s *viewState) openFeedbackDialogFromError(e *core.ApiError, customHeadline string) {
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
	diag := s.buildStudioFeedbackDiagnostics(e, headline)
	s.feedbackDialog = feedbackDialogState{
		open:               true,
		category:           community.FeedbackCategoryBug,
		title:              prefillTitle,
		errorCode:          errCode,
		includeDiagnostics: true,
		diagnostics:        diag,
		diagnosticsJSON:    formatFeedbackDiagnosticsJSON(diag),
		submitSeq:          s.feedbackDialog.submitSeq + 1,
	}
}

func (s *viewState) closeFeedbackDialog() {
	s.feedbackDialog.open = false
	s.feedbackDialog.submitting = false
	s.feedbackDialog.submitSeq++
}

func (s *viewState) activeFeedbackDeviceSnapshotRaw() json.RawMessage {
	if s.remoteView() {
		if snap := s.activeNode().DeviceSnapshot.Snapshot; len(snap) > 0 {
			return snap
		}
	}
	return s.device.Snapshot
}

func (s *viewState) buildStudioFeedbackDiagnostics(e *core.ApiError, customHeadline string) *community.FeedbackDiagnostics {
	info := s.aboutBuildInfo()
	studioVer := strings.TrimPrefix(strings.TrimSpace(info.Version), "v")
	cliVer := strings.TrimPrefix(strings.TrimSpace(emptyText(s.ready.CLI.Version)), "v")
	commit := formatAboutCommit(info.GitCommit, info.Dirty)

	var hw community.FeedbackHardwareSummary
	if snapObj, err := parseDeviceSnapshot(s.activeFeedbackDeviceSnapshotRaw()); err == nil && len(snapObj) > 0 {
		hw = community.ExtractFeedbackHardware(map[string]any(snapObj))
	}

	in := community.FeedbackDiagnosticsInput{
		Client:        community.FeedbackSourceStudio,
		StudioVersion: studioVer,
		CLIVersion:    cliVer,
		GitCommit:     commit,
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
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

func (st *feedbackDialogState) buildPayload() community.FeedbackPayload {
	cat := strings.TrimSpace(st.category)
	if !community.IsValidFeedbackCategory(cat) {
		cat = community.FeedbackCategoryBug
	}
	p := community.FeedbackPayload{
		SchemaVersion: community.FeedbackSchemaVersion,
		Source:        community.FeedbackSourceStudio,
		Category:      cat,
		Title:         strings.TrimSpace(st.title),
		Description:   strings.TrimSpace(st.description),
		ErrorCode:     strings.TrimSpace(st.errorCode),
	}
	if st.includeDiagnostics && st.diagnostics != nil {
		diag := cloneFeedbackDiagnostics(st.diagnostics)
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
	if st.submitting || !signedIn || st.result.TicketID > 0 {
		return false
	}
	titleRunes := utf8.RuneCountInString(strings.TrimSpace(st.title))
	descRunes := utf8.RuneCountInString(strings.TrimSpace(st.description))
	return titleRunes >= 1 && titleRunes <= community.MaxFeedbackTitleRunes && descRunes <= community.MaxFeedbackDescriptionRunes
}

func (s *viewState) submitFeedbackDialog(auth community.AuthStatus) {
	st := &s.feedbackDialog
	if st.submitting || !st.open || auth.UserID == "" {
		return
	}
	payload := st.buildPayload()
	if err := community.ValidateFeedbackPayload(&payload); err != nil {
		st.problem = feedbackProblemKey(err)
		return
	}
	st.submitting = true
	st.problem = ""
	st.authStamp = s.community.authStamp
	st.submitSeq++
	seq := st.submitSeq
	expectedUserID := auth.UserID

	baseCtx := s.ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	go func() {
		reqCtx, cancel := context.WithTimeout(baseCtx, 30*time.Second)
		defer cancel()
		res, err := community.SubmitFeedback(reqCtx, payload, community.SubmitFeedbackOptions{
			ExpectedUserID: expectedUserID,
		})
		s.updateViewIfActive(func() {
			if s.feedbackDialog.submitSeq != seq {
				return
			}
			s.feedbackDialog.submitting = false
			if err != nil {
				s.feedbackDialog.problem = feedbackProblemKey(err)
				return
			}
			s.feedbackDialog.result = res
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
