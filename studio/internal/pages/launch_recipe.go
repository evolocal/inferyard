package pages

import (
	"cmp"
	"fmt"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"inferyard/internal/catalog"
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

func findCatalogArtifactByID(artifactID string) (*catalog.RawModel, *catalog.RawArtifact) {
	id := strings.TrimSpace(artifactID)
	if id == "" {
		return nil, nil
	}
	doc, _ := core.BundledCatalogData()
	if doc == nil {
		return nil, nil
	}
	for i := range doc.Models {
		for j := range doc.Models[i].Artifacts {
			if strings.EqualFold(strings.TrimSpace(doc.Models[i].Artifacts[j].ID), id) {
				return &doc.Models[i], &doc.Models[i].Artifacts[j]
			}
		}
	}
	return nil, nil
}

func catalogArtifactHints(art *catalog.RawArtifact) (repos []string, fileNames []string) {
	if art == nil {
		return nil, nil
	}
	addSrc := func(src *catalog.RawSource) {
		if src == nil {
			return
		}
		if repo := strings.TrimSpace(src.Repo); repo != "" {
			repos = append(repos, repo)
			if base := strings.TrimSpace(path.Base(repo)); base != "" && base != "." && base != "/" {
				fileNames = append(fileNames, base)
			}
		}
		if p := strings.TrimSpace(src.Path); p != "" {
			if base := strings.TrimSpace(path.Base(p)); base != "" && base != "." && base != "/" {
				fileNames = append(fileNames, base)
			}
		}
	}
	addSrc(art.Sources.HF)
	addSrc(art.Sources.ModelScope)
	return repos, fileNames
}

func modelMatchesArtifactFormat(m core.ModelAsset, artFormat string) bool {
	want := strings.ToLower(strings.TrimSpace(artFormat))
	if want == "" {
		return true
	}
	got := strings.ToLower(strings.TrimSpace(m.Format))
	if got == "" {
		if strings.HasSuffix(strings.ToLower(m.Path), ".gguf") || strings.HasSuffix(strings.ToLower(m.Name), ".gguf") {
			got = "gguf"
		}
	}
	return got == "" || got == want
}

func (s *viewState) resolveInstalledModelForRecipe(artifactID, title string) (core.ModelAsset, bool) {
	reg := s.activeRegistry()
	if len(reg.Models) == 0 {
		return core.ModelAsset{}, false
	}

	// 1. Catalog-aware exact match by artifact_id (download receipt -> source repo/filename -> format-checked tokens).
	if _, art := findCatalogArtifactByID(artifactID); art != nil {
		repos, fileNames := catalogArtifactHints(art)
		// Match completed download tasks whose source URL contains this artifact's repo/filename.
		for _, dl := range s.downloads {
			if dl.State != "done" || strings.TrimSpace(dl.OutDir) == "" {
				continue
			}
			dlURL := strings.ToLower(strings.TrimSpace(dl.SourceUrl))
			if dlURL == "" {
				continue
			}
			urlMatch := slices.ContainsFunc(repos, func(r string) bool { return strings.Contains(dlURL, strings.ToLower(r)) })
			if !urlMatch {
				continue
			}
			for _, m := range reg.Models {
				if modelMatchesArtifactFormat(m, art.Format) && modelAssetMatchesOutDir(m.Path, dl.OutDir) {
					return m, true
				}
			}
		}
		// Match by exact filename from artifact source path or repo basename.
		for _, fn := range fileNames {
			wantFN := normalizeRecipeMatchToken(fn)
			for _, m := range reg.Models {
				if !modelMatchesArtifactFormat(m, art.Format) {
					continue
				}
				if strings.EqualFold(filepath.Base(m.Path), fn) || strings.EqualFold(m.Name, fn) ||
					(wantFN != "" && (normalizeRecipeMatchToken(filepath.Base(m.Path)) == wantFN || normalizeRecipeMatchToken(m.Name) == wantFN)) {
					return m, true
				}
			}
		}
		// Do NOT fall back to loose family-title substring matching when artifact_id is known in catalog.
		wantID := normalizeRecipeMatchToken(artifactID)
		for _, m := range reg.Models {
			if !modelMatchesArtifactFormat(m, art.Format) {
				continue
			}
			if wantID != "" && (normalizeRecipeMatchToken(m.Name) == wantID || normalizeRecipeMatchToken(filepath.Base(m.Path)) == wantID) {
				return m, true
			}
		}
		return core.ModelAsset{}, false
	}

	// 2. Fallback for local/unmatched artifacts without catalog metadata.
	wantID := normalizeRecipeMatchToken(artifactID)
	wantTitle := normalizeRecipeMatchToken(title)
	for _, m := range reg.Models {
		if wantID != "" {
			if normalizeRecipeMatchToken(m.Name) == wantID || normalizeRecipeMatchToken(filepath.Base(m.Path)) == wantID {
				return m, true
			}
		}
	}
	if wantID == "" && wantTitle != "" {
		for _, m := range reg.Models {
			cand := normalizeRecipeMatchToken(m.Name)
			if cand != "" && (strings.Contains(cand, wantTitle) || strings.Contains(wantTitle, cand)) {
				return m, true
			}
		}
	}
	return core.ModelAsset{}, false
}

func (s *viewState) resolveInstalledEngineAssetForRecipe(wanted string) (core.EngineAsset, bool) {
	reg := s.activeRegistry()
	normWant := strings.ToLower(strings.TrimSpace(wanted))
	if normWant == "" {
		if len(reg.Engines) > 0 {
			return reg.Engines[0], true
		}
		return core.EngineAsset{}, false
	}
	canonical := strings.ReplaceAll(normWant, ".", "-")
	for _, e := range reg.Engines {
		fam := strings.ToLower(strings.TrimSpace(e.Family))
		name := strings.ToLower(strings.TrimSpace(e.Name))
		if name == normWant || fam == normWant || fam == canonical || strings.ReplaceAll(fam, ".", "-") == canonical {
			return e, true
		}
	}
	return core.EngineAsset{}, false
}

func (s *viewState) launchFromCommunityRecipe(target community.DeepLinkLaunchTarget) {
	s.launchCommunityRecipeWithMode(target, false)
}

func (s *viewState) launchCommunityRecipeWithMode(target community.DeepLinkLaunchTarget, directStart bool) {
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
	engAsset, engFound := s.resolveInstalledEngineAssetForRecipe(target.Engine)
	engineName := cmp.Or(engAsset.Name, target.Engine)
	family := cmp.Or(engAsset.Family, s.serviceParamsEngineFamily(engineName))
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
	preset := core.ServicePreset{
		Model:       modelAsset.Name,
		Engine:      engineName,
		ContextSize: ctxSize,
		GPULayers:   cloneIntPtrUI(target.GPULayers),
		Threads:     cloneIntPtrUI(target.Threads),
		ExtraArgs:   extraArgs,
		Formal:      formal,
	}
	req := core.StandaloneStartRequest{
		Model:       preset.Model,
		Engine:      preset.Engine,
		ContextSize: preset.ContextSize,
		GPULayers:   cloneIntPtrUI(preset.GPULayers),
		Threads:     cloneIntPtrUI(preset.Threads),
		ExtraArgs:   slices.Clone(preset.ExtraArgs),
		Formal:      preset.Formal,
	}

	s.navigateTo("services", "")
	if directStart && engFound && !s.busy {
		if s.isModelEngineServiceRunning(modelAsset.Name, engAsset.Name) {
			return
		}
		if s.startFitsMemoryBudget(req, modelAsset) {
			s.launchOrRestartService(req, "")
			return
		}
	}
	s.openServiceParamsDrawerForPreset(preset)
}

func (s *viewState) consumePendingDeepLinkRecipeIfReady() bool {
	if s.community.pendingLaunchRecipe == nil {
		return false
	}
	target := *s.community.pendingLaunchRecipe
	if _, found := s.resolveInstalledModelForRecipe(target.ArtifactID, target.Title); !found {
		return false
	}
	s.launchCommunityRecipeWithMode(target, false)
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
	s.launchCommunityRecipeWithMode(target, true)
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
	s.launchCommunityRecipeWithMode(target, false)
}
