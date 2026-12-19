package pages

import (
	"strings"

	"inferyard/studio/internal/core"
)

const maxFeedbackContextItems = 5

func (s *viewState) feedbackMatchesActiveNode(node core.NodeSnapshot, isLocal bool) bool {
	activeNode, activeIsLocal := s.feedbackTargetNode("")
	if isLocal || activeIsLocal {
		return isLocal && activeIsLocal
	}
	return node.Record.NodeID != "" && node.Record.NodeID == activeNode.Record.NodeID
}

func (s *viewState) buildStudioFeedbackContext(node core.NodeSnapshot, isLocal bool) map[string]any {
	ctx := map[string]any{
		"target_node": pick(isLocal, "local", "remote"),
	}
	matchesActive := s.feedbackMatchesActiveNode(node, isLocal)
	if matchesActive {
		page := canonicalPageID(s.selected)
		ctx["page"] = page
		if subtab := s.feedbackPageSubtab(page); subtab != "" {
			ctx["subtab"] = subtab
		}
		s.populateFeedbackNetworkContext(ctx)
	}
	if isLocal {
		if matchesActive {
			s.populateLocalSelectionAndSpeedContext(ctx)
		}
		s.populateLocalRuntimeContext(ctx)
		return ctx
	}
	ctx["remote_online"] = node.Online
	if transport := strings.TrimSpace(node.Record.Transport); transport != "" {
		ctx["remote_transport"] = transport
	}
	if matchesActive && canonicalPageID(s.selected) == "benchmarks" && s.speed != nil && s.speed.selected {
		if s.speed.context > 0 {
			ctx["speed_context_tier"] = s.speed.context
		}
		if cur := s.activeSpeedCurrent(); cur != nil {
			populateSpeedTaskContext(ctx, cur)
		}
	}
	s.populateRemoteRuntimeContext(ctx, node)
	return ctx
}

func (s *viewState) feedbackPageSubtab(page string) string {
	switch page {
	case "models":
		switch s.modelsTab {
		case modelsTabInstalled:
			return "installed"
		case modelsTabDownloadable:
			return "downloadable"
		default:
			return "recommended"
		}
	case "benchmarks":
		if s.speed != nil && s.speed.sweep {
			return "sweep"
		}
		if s.speed != nil && s.speed.selected {
			return "context_speed"
		}
		return "standard"
	case "reports":
		switch s.reportsTab {
		case reportsTabSpeed:
			return "context_speed"
		case reportsTabSweeps:
			return "sweeps"
		default:
			return "standard"
		}
	case "settings":
		if s.settingsTab == settingsTabAbout {
			return "about"
		}
		return "general"
	default:
		return ""
	}
}

func (s *viewState) populateFeedbackNetworkContext(ctx map[string]any) {
	if src := strings.TrimSpace(s.settings.Effective.DownloadSource); src != "" {
		ctx["download_source"] = src
	}
	if strings.TrimSpace(emptyText(s.settings.Effective.DownloadProxy)) != "" {
		ctx["proxy_configured"] = true
	}
	switch effectiveHFMirrorMode(s.settings) {
	case hfMirrorBySetting:
		ctx["hf_mirror_mode"] = "setting"
	case hfMirrorByEnv:
		ctx["hf_mirror_mode"] = "env"
	default:
		ctx["hf_mirror_mode"] = "off"
	}
}

func (s *viewState) populateLocalSelectionAndSpeedContext(ctx map[string]any) {
	if s.engine != "" {
		if eng, ok := s.findEngineAsset(s.engine); ok {
			if eng.Family != "" {
				ctx["selected_engine_family"] = eng.Family
			}
			if eng.Kind != "" {
				ctx["selected_engine_kind"] = eng.Kind
			}
			if eng.InstallMode != "" {
				ctx["selected_engine_install_mode"] = eng.InstallMode
			}
			if eng.Version != "" {
				ctx["selected_engine_version"] = eng.Version
			}
		}
	}
	if s.model != "" {
		if model, ok := s.findModelAsset(s.model); ok {
			if model.Format != "" {
				ctx["selected_model_format"] = model.Format
			}
			if model.ContextLength != nil && *model.ContextLength > 0 {
				ctx["selected_model_context_length"] = *model.ContextLength
			}
			ctx["selected_model_available"] = model.Available
		}
	}
	if canonicalPageID(s.selected) == "benchmarks" && s.speed != nil && s.speed.selected {
		if s.speed.context > 0 {
			ctx["speed_context_tier"] = s.speed.context
		}
		if reason := strings.TrimSpace(s.speedStartBlockReason()); reason != "" {
			ctx["speed_block_reason"] = reason
		}
		if cur := s.localSpeedCurrent(); cur != nil {
			populateSpeedTaskContext(ctx, cur)
		}
	}
}

func populateSpeedTaskContext(ctx map[string]any, cur *speedTask) {
	if int(cur.stage) >= 0 && int(cur.stage) < len(speedStageWireNames) {
		ctx["speed_task_stage"] = speedStageWireNames[cur.stage]
	}
	ctx["speed_task_completed"] = cur.completed
	if strings.TrimSpace(cur.reason) != "" {
		ctx["speed_task_reason"] = cur.reason
	}
}

func (s *viewState) populateLocalRuntimeContext(ctx map[string]any) {
	if st := strings.TrimSpace(s.engineState.State); st != "" {
		ctx["engine_service_state"] = st
		if fam := strings.TrimSpace(s.engineState.Family); fam != "" {
			ctx["engine_service_family"] = fam
		}
	}
	if dls := summarizeLocalDownloadsForContext(s.downloads); len(dls) > 0 {
		ctx["downloads"] = dls
	}
	if runs := summarizeRunsForContext(s.tasks); len(runs) > 0 {
		ctx["tasks"] = runs
	}
}

func (s *viewState) populateRemoteRuntimeContext(ctx map[string]any, node core.NodeSnapshot) {
	visible := visibleRemoteDownloads(node.Downloads, s.nodes.engineUpdateTargets[node.Record.NodeID])
	if dls := summarizeRemoteDownloadsForContext(visible); len(dls) > 0 {
		ctx["downloads"] = dls
	}
	if jobs := summarizeRemoteJobsForContext(node.Jobs); len(jobs) > 0 {
		ctx["tasks"] = jobs
	}
	if svcs := summarizeRemoteServicesForContext(node.Services); len(svcs) > 0 {
		ctx["services"] = svcs
	}
}

func summarizeLocalDownloadsForContext(tasks []core.DownloadTask) []any {
	limit := min(len(tasks), maxFeedbackContextItems)
	if limit == 0 {
		return nil
	}
	out := make([]any, 0, limit)
	for i := range limit {
		t := tasks[i]
		item := map[string]any{"kind": t.Kind, "state": t.State}
		if t.Stage != "" {
			item["stage"] = t.Stage
		}
		if t.Error != nil && t.Error.Code != "" {
			item["error_code"] = t.Error.Code
		}
		out = append(out, item)
	}
	return out
}

func summarizeRemoteDownloadsForContext(tasks []core.RemoteDownloadTask) []any {
	limit := min(len(tasks), maxFeedbackContextItems)
	if limit == 0 {
		return nil
	}
	out := make([]any, 0, limit)
	for i := range limit {
		t := tasks[i]
		item := map[string]any{"kind": t.Kind, "state": t.State}
		if t.Stage != "" {
			item["stage"] = t.Stage
		}
		if t.Error != nil && t.Error.Code != "" {
			item["error_code"] = t.Error.Code
		}
		out = append(out, item)
	}
	return out
}

func summarizeRunsForContext(tasks []core.RunTask) []any {
	limit := min(len(tasks), maxFeedbackContextItems)
	if limit == 0 {
		return nil
	}
	out := make([]any, 0, limit)
	for i := range limit {
		out = append(out, summarizeSingleRunForContext(tasks[i]))
	}
	return out
}

func summarizeRemoteJobsForContext(jobs []core.RemoteNodeJob) []any {
	limit := min(len(jobs), maxFeedbackContextItems)
	if limit == 0 {
		return nil
	}
	out := make([]any, 0, limit)
	for i := range limit {
		out = append(out, summarizeSingleRunForContext(jobs[i].Task))
	}
	return out
}

func summarizeSingleRunForContext(t core.RunTask) map[string]any {
	item := map[string]any{"kind": t.Kind, "state": t.State}
	if t.ContextSpeed != nil {
		if t.ContextSpeed.Stage != "" {
			item["stage"] = t.ContextSpeed.Stage
		}
		if t.ContextSpeed.Context > 0 {
			item["context"] = t.ContextSpeed.Context
		}
	}
	if t.Error != nil && t.Error.Code != "" {
		item["error_code"] = t.Error.Code
	}
	return item
}

func summarizeRemoteServicesForContext(services []core.EngineState) []any {
	limit := min(len(services), maxFeedbackContextItems)
	if limit == 0 {
		return nil
	}
	out := make([]any, 0, limit)
	for i := range limit {
		svc := services[i]
		item := map[string]any{"state": svc.State}
		if svc.Family != "" {
			item["engine_family"] = svc.Family
		}
		if svc.Error != nil && svc.Error.Code != "" {
			item["error_code"] = svc.Error.Code
		}
		out = append(out, item)
	}
	return out
}
