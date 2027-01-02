package pages

import (
	"cmp"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"inferyard/internal/agentbench"
	"inferyard/internal/community"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
)

func isBenchmarkDeepLinkURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || !strings.EqualFold(u.Scheme, "inferyard") {
		return false
	}
	action := strings.ToLower(strings.Trim(strings.TrimSpace(u.Host)+strings.TrimSpace(u.Path), "/"))
	return action == "benchmark"
}

func (s *viewState) handleBenchmarkDeepLink(rawURL string) {
	target, err := community.ParseBenchmarkDeepLink(rawURL)
	if err != nil {
		s.enqueueStatusToast(tr("community.leaderboard.launch.invalid_link"))
		return
	}
	s.applyBenchmarkDeepLinkTarget(target)
}

func (s *viewState) applyBenchmarkDeepLinkTarget(target community.DeepLinkBenchmarkTarget) {
	modelAsset, found := s.resolveInstalledModelForRecipe(target.ArtifactID, target.Title)
	secTarget := community.DeepLinkLaunchTarget{ArtifactID: target.ArtifactID, Title: target.Title}
	if s.checkLaunchRecipeSecurity(secTarget, pick(found, &modelAsset, (*core.ModelAsset)(nil))) {
		s.community.pendingLaunchRecipe = nil
		s.pendingBenchmarkRecipe = nil
		s.pendingDeepLinkNodeID = ""
		return
	}
	if !found {
		query := cmp.Or(strings.TrimSpace(target.Title), strings.TrimSpace(target.ArtifactID))
		cp := target
		s.community.pendingLaunchRecipe = nil
		s.pendingBenchmarkRecipe = &cp
		s.pendingDeepLinkNodeID = s.activeNodeID()
		s.browseModels("all", "")
		if query != "" {
			s.modelLibrary.catalogQuery = query
		}
		s.enqueueStatusToast(trf("community.benchmark.deeplink.missing_model", "model", cmp.Or(query, "model")))
		return
	}
	s.community.pendingLaunchRecipe = nil
	s.pendingBenchmarkRecipe = nil
	s.pendingDeepLinkNodeID = ""
	engineName := ""
	if strings.TrimSpace(target.Engine) != "" {
		if engAsset, ok := s.resolveInstalledEngineAssetForRecipe(target.Engine); ok && s.compatibleBenchmarkEngineForView(modelAsset, engAsset) {
			engineName = engAsset.Name
		}
	}
	if engineName == "" {
		engineName = s.resolveCompatibleEngineForModel(modelAsset.Name)
	}

	s.closeSweep()
	s.benchmarksTab = benchmarksTabTasks
	s.benchFlowOpen = true
	s.detailID = ""
	if !s.roundWorkActive() && s.running() == nil {
		s.task.stage = "prepare_candidate"
	}
	if engineName != "" {
		s.engine = engineName
	}
	s.model = modelAsset.Name
	s.recordCandidateSelection()

	if target.ReasoningMode == "on" || target.ReasoningMode == "off" {
		s.reasoningMode = core.NormalizeReasoningMode(target.ReasoningMode)
	}

	suite := inferyard.CanonicalBundleName(strings.ToLower(strings.TrimSpace(target.Suite)))
	if suite == agentbench.SuiteID {
		w := s.ensureAgentBenchWorkspace()
		w.selected, w.sweep, w.typeTab, w.typeTabSeen = true, false, 1, 1
		if target.ContextSize > 0 && inferyard.ValidAgentContextTier(int(target.ContextSize)) {
			w.context = int(target.ContextSize)
		}
	} else {
		if s.agentBench != nil {
			s.agentBench.selected, s.agentBench.sweep, s.agentBench.typeTab, s.agentBench.typeTabSeen = false, false, 0, 0
		}
		if suite != "" {
			s.selectBenchmarkBundleFromDeepLink(suite)
		}
	}

	if target.MemoryOverride {
		ctxSz := s.benchmarkDefaultContextForBundles(s.checkedBundles(), modelAsset, true, defaultBenchmarkContextSize)
		s.benchForceMemoryKey = s.activeNodeID() + "\x00" + s.model + "\x00" + s.engine + "\x00" + strconv.FormatInt(ctxSz, 10)
		s.benchForceMemoryOverride = true
	}

	s.navigateTo("benchmarks", "")
	s.enqueueStatusToast(trf("community.benchmark.deeplink.applied", "model", modelAsset.Name))
}

func (s *viewState) selectBenchmarkBundleFromDeepLink(suite string) {
	selected := map[string]bool{}
	matched := false
	if s.progress != nil && len(s.progress.Bundles) > 0 {
		for _, b := range s.progress.Bundles {
			hit := strings.EqualFold(b.Bundle, suite) || inferyard.CanonicalBundleName(b.Bundle) == suite
			selected[b.Bundle] = hit
			matched = matched || hit
		}
	}
	if !matched {
		selected[suite] = true
	}
	s.selectedBundles = selected
}

func (s *viewState) consumePendingBenchmarkDeepLinkIfReady() bool {
	if s.pendingBenchmarkRecipe == nil {
		return false
	}
	target := *s.pendingBenchmarkRecipe
	if _, found := s.resolveInstalledModelForRecipe(target.ArtifactID, target.Title); !found {
		return false
	}
	s.applyBenchmarkDeepLinkTarget(target)
	return true
}

func (s *viewState) noticeUnappliedLaunchParams(target community.DeepLinkLaunchTarget, usedStrataOverlay bool) {
	if usedStrataOverlay || (len(target.Env) == 0 && len(target.RequestParams) == 0) {
		return
	}
	keys := make([]string, 0, len(target.Env)+len(target.RequestParams))
	for k := range target.Env {
		keys = append(keys, k)
	}
	for k := range target.RequestParams {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	if len(keys) == 0 {
		return
	}
	s.enqueueStatusToast(trf("community.leaderboard.launch.unapplied_params", "keys", strings.Join(keys, ", ")))
}
