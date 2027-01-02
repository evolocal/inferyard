package pages

import (
	"cmp"
	"math"
	"strings"

	"inferyard/internal/community"
	"inferyard/internal/modelguard"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
)

func isSmokeSuite(raw string) bool {
	low := strings.ToLower(strings.TrimSpace(raw))
	return low == "zh-smoke" || inferyard.CanonicalBundleName(low) == "zh-smoke"
}

func isVisionSuite(raw string) bool {
	low := strings.ToLower(strings.TrimSpace(raw))
	return low == inferyard.DefaultBundleVision || inferyard.CanonicalBundleName(low) == inferyard.DefaultBundleVision
}

func isAgentInteractionSuite(raw string) bool {
	low := strings.ToLower(strings.TrimSpace(raw))
	return low == community.AgentInteractionSuite || inferyard.CanonicalBundleName(low) == community.AgentInteractionSuite
}

func isLeaderboardRowBlockedBySecurity(r leaderboardRow) bool {
	for _, ref := range []string{strings.TrimSpace(r.SourceURL), strings.TrimSpace(r.ArtifactID)} {
		if ref == "" {
			continue
		}
		if rep := core.CheckCatalogModelSecurity(ref, r.ModelTitle); rep != nil && rep.Blocked() {
			return true
		}
	}
	pub := cmp.Or(strings.TrimSpace(r.ArtifactPublisher), strings.TrimSpace(r.Publisher))
	id := modelguard.SourceIdentity{
		SourceURL: strings.TrimSpace(r.SourceURL),
		Publisher: pub,
		ModelName: strings.TrimSpace(r.ModelTitle),
	}
	if strings.Contains(r.ArtifactID, "/") && !strings.Contains(r.ArtifactID, "://") {
		id.Repo = strings.TrimSpace(r.ArtifactID)
	}
	for _, f := range modelguard.MatchAdvisory(id, modelguard.ActivePolicy()) {
		if f.Severity == modelguard.VerdictBlock {
			return true
		}
	}
	return false
}

func filterLeaderboardSecurityRows(rows []leaderboardRow) []leaderboardRow {
	return retainSlice(rows, func(r leaderboardRow) bool {
		return !isLeaderboardRowBlockedBySecurity(r)
	})
}

func leaderboardRowPassesSuiteFilter(r leaderboardRow, f leaderboardFilters) bool {
	if f.Suite != "" {
		return r.Suite == f.Suite
	}
	return f.IncludeSmoke || !isSmokeSuite(r.Suite)
}

func filterLeaderboardRows(rows []leaderboardRow, f leaderboardFilters) []leaderboardRow {
	q := lbLow(f.Query)
	return retainSlice(rows, func(r leaderboardRow) bool {
		return !isLeaderboardRowBlockedBySecurity(r) &&
			leaderboardRowPassesSuiteFilter(r, f) &&
			(f.Reasoning == "" || f.Reasoning == leaderboardReasonAll || r.ReasoningMode == f.Reasoning) &&
			(f.Hardware == "" || r.HardwareKey == f.Hardware) &&
			(f.Engine == "" || r.Engine == f.Engine) &&
			(f.Quant == "" || r.Quantization == f.Quant) &&
			(q == "" || matchesHandleOrFields(r.Submitter, q, r.ModelTitle, r.ArtifactID, r.Quantization, r.Publisher, r.ArtifactPublisher, r.BaseModel, r.HardwareLabel, r.HardwareKey, r.Engine, r.Backend, r.Suite, r.AgentID))
	})
}

func leaderboardRowAgentMetricsSummary(r leaderboardRow) string {
	var parts []string
	ctxTier := r.ContextTier
	if ctxTier <= 0 && r.AgentMetrics != nil && r.AgentMetrics.ContextTier > 0 {
		ctxTier = int(r.AgentMetrics.ContextTier)
	}
	if ctxTier > 0 {
		parts = append(parts, agentContextLabel(ctxTier))
	}
	if m := r.AgentMetrics; m != nil {
		if m.TotalToolCalls > 0 {
			if m.ValidToolCallRate != nil {
				pct := int(math.Round(*m.ValidToolCallRate * 100))
				parts = append(parts, trf("community.leaderboard.agent.calls_valid", "calls", m.TotalToolCalls, "rate", pct))
			} else {
				parts = append(parts, trf("community.leaderboard.agent.calls", "calls", m.TotalToolCalls))
			}
		}
		if m.CacheHitRate != nil && *m.CacheHitRate > 0 {
			parts = append(parts, lbFmt("%.0f%% KV", *m.CacheHitRate*100))
		}
	}
	return strings.Join(parts, " · ")
}

func (s *viewState) renderLeaderboardTrackBadges(row leaderboardRow) {
	isVision := isVisionSuite(row.Suite)
	isAgent := isAgentInteractionSuite(row.Suite) || strings.TrimSpace(row.AgentID) != "" || row.AgentMetrics != nil
	if !isVision && !isAgent {
		return
	}
	t := lbTok()
	hWrapCenter(t.Space.Rel.Atomic, func() {
		if isVision {
			lbSoft(tr("community.leaderboard.badge.vision"), lbSAct)
		}
		if isAgent {
			lbSoft(tr("community.leaderboard.badge.agent"), lbSInfo)
			agentID := strings.TrimSpace(row.AgentID)
			if agentID == "" && row.AgentMetrics != nil {
				agentID = strings.TrimSpace(row.AgentMetrics.AgentID)
			}
			if agentID != "" {
				lbMuted1("· " + agentDriverLabel(agentID)).Style(lbTnum)
			}
			if summary := leaderboardRowAgentMetricsSummary(row); summary != "" {
				lbMuted1("· " + summary).Style(lbTnum)
			}
		}
	})
}
