package pages

import (
	"cmp"
	"strings"
	"time"

	"inferyard/studio/internal/core"
)

type recentFeedbackError struct {
	targetNodeID  string
	err           *core.ApiError
	headline      string
	pendingLogKey string
}

func (s *viewState) recentFeedbackErrorForGeneral() (recentFeedbackError, bool) {
	node, isLocal := s.feedbackTargetNode("")
	targetNodeID := ""
	if !isLocal {
		targetNodeID = node.Record.NodeID
	}
	page := canonicalPageID(s.selected)

	if found, ok := s.recentPageFeedbackError(page, node, isLocal, targetNodeID); ok {
		return found, true
	}
	if s.failure != nil {
		return recentFeedbackError{targetNodeID: targetNodeID, err: s.failure}, true
	}
	return s.recentFallbackFeedbackError(node, isLocal, targetNodeID)
}

func (s *viewState) recentPageFeedbackError(page string, node core.NodeSnapshot, isLocal bool, targetNodeID string) (recentFeedbackError, bool) {
	switch page {
	case "downloads", "models", "engines":
		if isLocal {
			return s.latestLocalDownloadError()
		}
		return s.latestRemoteDownloadError(node, targetNodeID)
	case "benchmarks":
		if s.speed != nil && (s.speed.selected || (s.benchFlowOpen && s.activeSpeedCurrent() != nil)) {
			if found, ok := s.activeSpeedFeedbackError(isLocal, targetNodeID); ok {
				return found, true
			}
		}
		if isLocal {
			if found, ok := s.latestLocalRunError(""); ok {
				return found, true
			}
		} else if found, ok := s.latestRemoteJobError(node, targetNodeID); ok {
			return found, true
		}
	case "services":
		if isLocal {
			if s.engineState.Error != nil {
				return recentFeedbackError{err: s.engineState.Error}, true
			}
		} else if found, ok := latestRemoteServiceError(node, targetNodeID); ok {
			return found, true
		}
	case "reports":
		if found, ok := s.speedReadErrForNode(isLocal, targetNodeID); ok {
			return found, true
		}
		for _, err := range []*core.ApiError{s.reportsError, s.sweepsError, s.detailError} {
			if err != nil {
				return recentFeedbackError{targetNodeID: targetNodeID, err: err}, true
			}
		}
	}
	return recentFeedbackError{}, false
}

func (s *viewState) speedReadErrForNode(isLocal bool, targetNodeID string) (recentFeedbackError, bool) {
	if s.speed == nil || s.speed.readErr == nil || s.speed.opened == nil {
		return recentFeedbackError{}, false
	}
	matchesNode := (isLocal && s.speed.opened.nodeID == "") || (!isLocal && s.speed.opened.nodeID == targetNodeID)
	if !matchesNode {
		return recentFeedbackError{}, false
	}
	return recentFeedbackError{targetNodeID: targetNodeID, err: s.speed.readErr, headline: s.speed.readError}, true
}

func (s *viewState) activeSpeedFeedbackError(isLocal bool, targetNodeID string) (recentFeedbackError, bool) {
	if s.speed == nil {
		return recentFeedbackError{}, false
	}
	if cur := s.speed.current; cur != nil && cur.apiErr != nil {
		matchesNode := (isLocal && cur.nodeID == "") || (!isLocal && cur.nodeID == targetNodeID)
		if matchesNode {
			return recentFeedbackError{targetNodeID: targetNodeID, err: cur.apiErr, headline: cur.reason}, true
		}
	}
	return s.speedReadErrForNode(isLocal, targetNodeID)
}

func parseFeedbackTimestamp(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t, true
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t, true
	}
	return time.Time{}, false
}

func compareFeedbackTimestamps(a, b string) int {
	ta, okA := parseFeedbackTimestamp(a)
	tb, okB := parseFeedbackTimestamp(b)
	if okA && okB {
		return ta.Compare(tb)
	}
	return strings.Compare(strings.TrimSpace(a), strings.TrimSpace(b))
}

func pickNewerFeedbackError(a recentFeedbackError, aTS string, hasA bool, b recentFeedbackError, bTS string, hasB bool) (recentFeedbackError, bool) {
	switch {
	case hasA && hasB:
		if compareFeedbackTimestamps(aTS, bTS) >= 0 {
			return a, true
		}
		return b, true
	case hasA:
		return a, true
	case hasB:
		return b, true
	default:
		return recentFeedbackError{}, false
	}
}

func (s *viewState) recentFallbackFeedbackError(node core.NodeSnapshot, isLocal bool, targetNodeID string) (recentFeedbackError, bool) {
	var (
		dl, run       recentFeedbackError
		dlTS, runTS   string
		hasDL, hasRun bool
	)
	if isLocal {
		dl, dlTS, hasDL = s.latestLocalDownloadErrorWithTime()
		run, runTS, hasRun = s.latestLocalRunErrorWithTime("")
	} else {
		dl, dlTS, hasDL = s.latestRemoteDownloadErrorWithTime(node, targetNodeID)
		run, runTS, hasRun = s.latestRemoteJobErrorWithTime(node, targetNodeID)
	}
	if newer, ok := pickNewerFeedbackError(dl, dlTS, hasDL, run, runTS, hasRun); ok {
		return newer, true
	}
	if found, ok := s.activeSpeedFeedbackError(isLocal, targetNodeID); ok {
		return found, true
	}
	if isLocal {
		if s.engineState.Error != nil {
			return recentFeedbackError{err: s.engineState.Error}, true
		}
		for _, err := range []*core.ApiError{s.refreshFailure, s.reportsError, s.sweepsError, s.detailError} {
			if err != nil {
				return recentFeedbackError{err: err}, true
			}
		}
		return recentFeedbackError{}, false
	}
	if found, ok := latestRemoteServiceError(node, targetNodeID); ok {
		return found, true
	}
	for _, err := range []*core.ApiError{node.LastProbeErr, node.EngineUpdateErr, node.CLIUpgrade.Error} {
		if err != nil {
			return recentFeedbackError{targetNodeID: targetNodeID, err: err}, true
		}
	}
	return recentFeedbackError{}, false
}

func taskTimestamp(finished *string, started string) string {
	return strings.TrimSpace(cmp.Or(emptyText(finished), started))
}

func (s *viewState) latestLocalDownloadError() (recentFeedbackError, bool) {
	found, _, ok := s.latestLocalDownloadErrorWithTime()
	return found, ok
}

func (s *viewState) latestLocalDownloadErrorWithTime() (recentFeedbackError, string, bool) {
	bestIdx := -1
	bestTS := ""
	for i, task := range s.downloads {
		if task.State != "failed" || task.Error == nil || s.downloadResolved(task, i) {
			continue
		}
		ts := taskTimestamp(task.FinishedAt, task.StartedAt)
		if bestIdx == -1 || compareFeedbackTimestamps(ts, bestTS) > 0 {
			bestIdx, bestTS = i, ts
		}
	}
	if bestIdx < 0 {
		return recentFeedbackError{}, "", false
	}
	task := s.downloads[bestIdx]
	err, pendingKey := s.downloadErrorForTask(task)
	fromHF, _, _ := modelDownloadSourceState(task)
	directMirror := task.Kind == "model" && fromHF && effectiveHFMirrorMode(s.settings) != hfMirrorOff
	blockers := extractPreflightBlockers(err.Details)
	blockerCodes, _ := buildPreflightBlockerIndex(blockers)
	failureStage := strings.TrimSpace(stringDetail(err.Details, "failure_stage"))
	headline, _ := resolveDownloadErrorHeadline(err, blockers, blockerCodes, failureStage, directMirror)
	return recentFeedbackError{err: err, headline: headline, pendingLogKey: pendingKey}, bestTS, true
}

func (s *viewState) latestLocalRunError(kindFilter string) (recentFeedbackError, bool) {
	found, _, ok := s.latestLocalRunErrorWithTime(kindFilter)
	return found, ok
}

func (s *viewState) latestLocalRunErrorWithTime(kindFilter string) (recentFeedbackError, string, bool) {
	var best *core.RunTask
	bestTS := ""
	for i := range s.tasks {
		task := &s.tasks[i]
		if kindFilter != "" && task.Kind != kindFilter {
			continue
		}
		ts := taskTimestamp(task.FinishedAt, emptyText(task.StartedAt))
		if best == nil || compareFeedbackTimestamps(ts, bestTS) > 0 {
			best, bestTS = task, ts
		}
	}
	if best == nil || best.State != "failed" || best.Error == nil {
		return recentFeedbackError{}, "", false
	}
	headline := ""
	if best.Kind == "context_speed" {
		headline = formatSpeedErrorText(best.Error)
	}
	return recentFeedbackError{err: best.Error, headline: headline}, bestTS, true
}

func (s *viewState) latestRemoteDownloadError(node core.NodeSnapshot, targetNodeID string) (recentFeedbackError, bool) {
	found, _, ok := s.latestRemoteDownloadErrorWithTime(node, targetNodeID)
	return found, ok
}

func (s *viewState) latestRemoteDownloadErrorWithTime(node core.NodeSnapshot, targetNodeID string) (recentFeedbackError, string, bool) {
	visible := visibleRemoteDownloads(node.Downloads, s.nodes.engineUpdateTargets[node.Record.NodeID])
	bestIdx := -1
	bestTS := ""
	for i, dl := range visible {
		if dl.State != "failed" || dl.Error == nil {
			continue
		}
		ts := taskTimestamp(dl.FinishedAt, dl.StartedAt)
		if bestIdx == -1 || compareFeedbackTimestamps(ts, bestTS) > 0 {
			bestIdx, bestTS = i, ts
		}
	}
	if bestIdx < 0 {
		return recentFeedbackError{}, "", false
	}
	dl := visible[bestIdx]
	directMirror := dl.Kind == "model" &&
		(dl.Source == core.DownloadSourceHuggingFace || isHuggingFaceURL(dl.SourceURL)) &&
		effectiveHFMirrorMode(s.settings) == hfMirrorBySetting
	headline := remoteDownloadErrorText(dl.Error, directMirror)
	return recentFeedbackError{targetNodeID: targetNodeID, err: dl.Error, headline: headline}, bestTS, true
}

func (s *viewState) latestRemoteJobError(node core.NodeSnapshot, targetNodeID string) (recentFeedbackError, bool) {
	found, _, ok := s.latestRemoteJobErrorWithTime(node, targetNodeID)
	return found, ok
}

func (s *viewState) latestRemoteJobErrorWithTime(node core.NodeSnapshot, targetNodeID string) (recentFeedbackError, string, bool) {
	var best *core.RunTask
	bestTS := ""
	for i := range node.Jobs {
		task := &node.Jobs[i].Task
		ts := taskTimestamp(task.FinishedAt, emptyText(task.StartedAt))
		if best == nil || compareFeedbackTimestamps(ts, bestTS) > 0 {
			best, bestTS = task, ts
		}
	}
	if best == nil || best.State != "failed" || best.Error == nil {
		return recentFeedbackError{}, "", false
	}
	headline := ""
	if best.Kind == "context_speed" {
		headline = formatSpeedErrorText(best.Error)
	}
	return recentFeedbackError{targetNodeID: targetNodeID, err: best.Error, headline: headline}, bestTS, true
}

func latestRemoteServiceError(node core.NodeSnapshot, targetNodeID string) (recentFeedbackError, bool) {
	for _, svc := range node.Services {
		if svc.State == "failed" && svc.Error != nil {
			return recentFeedbackError{targetNodeID: targetNodeID, err: svc.Error}, true
		}
	}
	return recentFeedbackError{}, false
}
