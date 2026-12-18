package pages

import (
	"context"
	"errors"
	"strings"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/analysis"
	"inferyard/internal/community"
	"inferyard/studio/internal/core"
)

// The same evidence can be opened from history, completion, or several reports.
type shareKey struct {
	project, userID, manifest string
}

type shareState struct {
	visibility, note   string
	noteOpen, busy     bool
	problem, authStamp string
	result             community.SubmitResult
}

type shareSource struct {
	dir, runID, manifest string
	reportRun            *core.ReportRun
	service              *core.Service
	svg                  bool
	svgCount             int
}

type reportShareCacheKey struct {
	ref string
	run *core.ReportRun
}

func (s *viewState) resolveShareDigest(dir, runID string) string {
	if strings.TrimSpace(dir) == "" {
		return ""
	}
	if s.service != nil {
		hash, _ := s.service.ResolveRunShareDigest(s.ctx, dir, runID)
		return hash
	}
	hash, _ := community.ResolveRunShareDigest(s.ctx, nil, dir, runID)
	return hash
}

func (s *viewState) renderReportCommunityShare(host ui.Element, ref string, run *core.ReportRun) {
	src := pageWindowState(reportShareCacheKey{ref: ref, run: run}, func() shareSource {
		dir := s.resolveLocalRunDirForReport(ref, *run)
		hash := s.resolveShareDigest(dir, run.Source.RunID)
		src := shareSource{dir: dir, runID: run.Source.RunID, manifest: hash, reportRun: run, service: s.service}
		if hash != "" && community.SharesSVG(run.Facets.BundleLabel) {
			src.svg, src.svgCount = true, shareableSVGCount(*run)
		}
		return src
	})
	s.renderCommunityShare(src)
}

func (s *viewState) renderRunCommunityShare(host ui.Element, run core.RunSummary) {
	if s.remoteView() || !run.Sealed || run.Path == "" || (run.Status != "complete" && run.Status != "completed") ||
		emptyText(run.StopReason) == "diagnostic_run_not_formal" {
		return
	}
	src := pageWindowState("share-"+run.Path, func() shareSource {
		hash := s.resolveShareDigest(run.Path, run.RunId)
		return shareSource{dir: run.Path, runID: run.RunId, manifest: hash, service: s.service, svg: community.SharesSVG(emptyText(run.Bundle))}
	})
	s.renderCommunityShare(src)
}

func shareableSVGCount(run core.ReportRun) int {
	outputs := make([]analysis.SVGRequestOutput, 0, len(run.SVGOutputs))
	for _, item := range run.SVGOutputs {
		outputs = append(outputs, analysis.SVGRequestOutput{CaseID: item.CaseID, Status: item.Status, SVG: item.SVG, Bytes: int(item.Bytes)})
	}
	return community.ShareableSVGCount(run.Facets.BundleLabel, outputs)
}

func (src *shareSource) project(visibility, note string) (community.SubmissionPayload, error) {
	if src.reportRun == nil {
		opts := community.ProjectOptions{Visibility: visibility, Note: note, RunID: src.runID}
		if src.service != nil {
			return src.service.ProjectRunForCommunity(context.Background(), src.dir, src.runID, opts)
		}
		return community.ProjectRunDir(src.dir, opts)
	}
	return buildSubmissionFromReportRunWithService(src.service, src.dir, *src.reportRun, visibility, note)
}

func (s *viewState) submitCommunityShare(src *shareSource, key shareKey, share *shareState) {
	if share.busy || share.result.Outcome != "" || key.userID == "" || community.NoteUnits(share.note) > community.MaxNoteUnits {
		return
	}
	share.busy, share.problem, share.authStamp = true, "", s.community.authStamp
	s.notify()
	visibility, note := share.visibility, share.note
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		// Verification hashes every evidence file. Keep it off the UI thread.
		result, problem := src.submit(ctx, key, visibility, note)
		s.updateViewIfActive(func() {
			share.busy, share.problem = false, problem
			if problem == "" {
				share.result = result
				share.note, share.noteOpen = "", false
				s.invalidateSpaceCache(key.userID)
			}
		})
	}()
}

func (src *shareSource) submit(ctx context.Context, key shareKey, visibility, note string) (community.SubmitResult, string) {
	payload, err := src.project(visibility, note)
	if err != nil {
		if strings.HasPrefix(err.Error(), "unsupported_suite_or_bundle_version") {
			return community.SubmitResult{}, "reports.community.error_suite"
		}
		return community.SubmitResult{}, "reports.community.error_evidence"
	}
	if payload.SourceManifestSHA256 != key.manifest || (len(payload.SVGOutputs) > 0 && !src.svg) {
		return community.SubmitResult{}, "reports.community.error_changed"
	}
	if key.project != community.SupabaseURL() {
		return community.SubmitResult{}, "reports.community.error_auth"
	}
	res, err := community.SubmitPayloadForUser(ctx, key.userID, payload, nil)
	if err == nil {
		return res, ""
	}
	return community.SubmitResult{}, shareProblem(res.Error, err)
}

func shareProblem(code string, err error) string {
	switch code {
	case "unsupported_suite_or_bundle_version", "unsupported_scorer_version":
		return "reports.community.error_suite"
	case "payload_too_large":
		return "reports.community.error_size"
	case "rate_limit_exceeded":
		return "reports.community.error_limit"
	case "already_withdrawn":
		return "reports.community.error_withdrawn"
	case "account_blocked", "profile_unavailable":
		return "reports.community.error_account"
	case "invalid_or_expired_token", "github_identity_required":
		return "reports.community.error_auth"
	}
	switch {
	case errors.Is(err, community.ErrInvalidSubmissionResponse):
		return "reports.community.error_response"
	case strings.HasPrefix(err.Error(), "token_refresh_failed"), err.Error() == "not_authenticated",
		err.Error() == "account_changed_reconfirm", err.Error() == "invalid_refresh_response":
		return "reports.community.error_auth"
	case strings.HasPrefix(err.Error(), "submit_failed (4"):
		return "reports.community.error_rejected"
	default:
		return "reports.community.error_network"
	}
}
