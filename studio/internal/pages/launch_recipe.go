package pages

import (
	"cmp"
	"fmt"
	"runtime"
	"slices"
	"strings"

	"inferyard/internal/community"
	"inferyard/internal/preparation"
	"inferyard/studio/internal/core"
)

func formatLaunchConfigCommand(cfg *community.LaunchConfig, engine string, ctxSize *int64) string {
	sanitized := community.SanitizeLaunchConfig(cfg)
	if sanitized == nil {
		if strings.TrimSpace(engine) == "" && ctxSize == nil {
			return ""
		}
		sanitized = community.BuildLaunchConfigFromStartupArgs(engine, nil, nil, ctxSize)
	}
	if sanitized == nil {
		return ""
	}
	if len(sanitized.Command) > 0 {
		return formatShellCommand(sanitized.Command, runtime.GOOS == "windows")
	}
	built := community.BuildLaunchConfigFromStartupArgs(engine, nil, sanitized.StartupArgs, cmp.Or(sanitized.ContextSize, ctxSize))
	if built == nil || len(built.Command) == 0 {
		return ""
	}
	return formatShellCommand(built.Command, runtime.GOOS == "windows")
}

func launchConfigSummaryChips(cfg *community.LaunchConfig, ctxSize *int64) []string {
	var chips []string
	effectiveCtx := ctxSize
	if cfg != nil && cfg.ContextSize != nil && *cfg.ContextSize > 0 {
		effectiveCtx = cfg.ContextSize
	}
	if effectiveCtx != nil && *effectiveCtx > 0 {
		if *effectiveCtx >= 1024 && *effectiveCtx%1024 == 0 {
			chips = append(chips, fmt.Sprintf("ctx %dK", *effectiveCtx/1024))
		} else {
			chips = append(chips, fmt.Sprintf("ctx %d", *effectiveCtx))
		}
	}
	if cfg == nil {
		return chips
	}
	if cfg.GPULayers != nil {
		chips = append(chips, fmt.Sprintf("ngl %d", *cfg.GPULayers))
	}
	if cfg.Threads != nil {
		chips = append(chips, fmt.Sprintf("threads %d", *cfg.Threads))
	}
	if cfg.Formal {
		chips = append(chips, "formal")
	}
	if len(cfg.StartupArgs) > 0 {
		summary := strings.Join(cfg.StartupArgs, " ")
		if len(summary) > 48 {
			summary = summary[:45] + "..."
		}
		chips = append(chips, summary)
	}
	return chips
}

func normalizeRecipeMatchToken(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func (s *viewState) resolveInstalledModelForRecipe(artifactID, title string) (core.ModelAsset, bool) {
	reg := s.activeRegistry()
	if len(reg.Models) == 0 {
		return core.ModelAsset{}, false
	}
	wantID := normalizeRecipeMatchToken(artifactID)
	wantTitle := normalizeRecipeMatchToken(title)
	for _, m := range reg.Models {
		if wantID != "" {
			if normalizeRecipeMatchToken(m.Name) == wantID || normalizeRecipeMatchToken(m.Path) == wantID {
				return m, true
			}
		}
	}
	for _, m := range reg.Models {
		cand := normalizeRecipeMatchToken(m.Name)
		if cand == "" {
			continue
		}
		if wantID != "" && (strings.Contains(cand, wantID) || strings.Contains(wantID, cand)) {
			return m, true
		}
		if wantTitle != "" && (strings.Contains(cand, wantTitle) || strings.Contains(wantTitle, cand)) {
			return m, true
		}
	}
	return core.ModelAsset{}, false
}

func (s *viewState) resolveInstalledEngineForRecipe(wanted string) string {
	reg := s.activeRegistry()
	normWant := strings.ToLower(strings.TrimSpace(wanted))
	if normWant == "" {
		if len(reg.Engines) > 0 {
			return reg.Engines[0].Name
		}
		return ""
	}
	canonical := strings.ReplaceAll(normWant, ".", "-")
	for _, e := range reg.Engines {
		fam := strings.ToLower(strings.TrimSpace(e.Family))
		name := strings.ToLower(strings.TrimSpace(e.Name))
		if name == normWant || fam == normWant || fam == canonical || strings.ReplaceAll(fam, ".", "-") == canonical {
			return e.Name
		}
	}
	if len(reg.Engines) > 0 {
		return reg.Engines[0].Name
	}
	return wanted
}

func (s *viewState) launchFromCommunityRecipe(target community.DeepLinkLaunchTarget) {
	modelAsset, found := s.resolveInstalledModelForRecipe(target.ArtifactID, target.Title)
	if !found {
		query := cmp.Or(strings.TrimSpace(target.Title), strings.TrimSpace(target.ArtifactID))
		cp := target
		s.community.pendingLaunchRecipe = &cp
		s.browseModels("all", "")
		if query != "" {
			s.modelLibrary.catalogQuery = query
			s.modelLibrary.catalogLastQuery = query
			s.modelLibrary.catalogPage = 0
		}
		s.enqueueStatusToast(trf("community.leaderboard.launch.missing_model", "model", cmp.Or(query, "model")))
		return
	}
	s.community.pendingLaunchRecipe = nil
	engineName := s.resolveInstalledEngineForRecipe(target.Engine)
	family := s.serviceParamsEngineFamily(engineName)
	formal := target.Formal && (family == "" || family == "mlx-lm")
	extraArgs := slices.Clone(target.ExtraArgs)
	if cleaned, err := preparation.SanitizeExtraArgs(extraArgs); err == nil {
		extraArgs = cleaned
	} else {
		extraArgs = nil
	}
	if formal {
		extraArgs = preparation.StripFormalMLXStandaloneArgs(extraArgs)
	}
	ctxSize := target.ContextSize
	if ctxSize <= 0 {
		ctxSize = cmp.Or(s.recommendedStandaloneContext(modelAsset), int64(8192))
	}
	s.navigateTo("services", "")
	s.openServiceParamsDrawerForPreset(core.ServicePreset{
		Model:       modelAsset.Name,
		Engine:      engineName,
		ContextSize: ctxSize,
		GPULayers:   cloneIntPtrUI(target.GPULayers),
		Threads:     cloneIntPtrUI(target.Threads),
		ExtraArgs:   extraArgs,
		Formal:      formal,
	})
}

func (s *viewState) consumePendingDeepLinkRecipeIfReady() bool {
	if s.community.pendingLaunchRecipe == nil {
		return false
	}
	target := *s.community.pendingLaunchRecipe
	if _, found := s.resolveInstalledModelForRecipe(target.ArtifactID, target.Title); !found {
		return false
	}
	s.launchFromCommunityRecipe(target)
	return true
}

func (s *viewState) launchFromLeaderboardRow(row leaderboardRow) {
	cfg := community.SanitizeLaunchConfig(row.LaunchConfig)
	target := community.DeepLinkLaunchTarget{
		ArtifactID: row.ArtifactID,
		Title:      row.ModelTitle,
		Engine:     row.Engine,
	}
	if row.ContextSize != nil && *row.ContextSize > 0 {
		target.ContextSize = *row.ContextSize
	}
	if cfg != nil {
		if cfg.ContextSize != nil && *cfg.ContextSize > 0 {
			target.ContextSize = *cfg.ContextSize
		}
		target.GPULayers = cloneIntPtrUI(cfg.GPULayers)
		target.Threads = cloneIntPtrUI(cfg.Threads)
		target.ExtraArgs = slices.Clone(cfg.StartupArgs)
		target.Formal = cfg.Formal
	}
	s.launchFromCommunityRecipe(target)
}

func (s *viewState) handleLaunchDeepLink(rawURL string) {
	if strings.TrimSpace(rawURL) == "" {
		return
	}
	target, err := community.ParseLaunchDeepLink(rawURL)
	if err != nil {
		s.enqueueStatusToast(tr("community.leaderboard.launch.invalid_link"))
		return
	}
	s.launchFromCommunityRecipe(target)
}
