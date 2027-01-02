package pages

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"inferyard/internal/catalog"
	"inferyard/internal/community"
	"inferyard/internal/engine"
	"inferyard/internal/preparation"
	"inferyard/internal/tuning"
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
	if cfg.MemoryOverride {
		chips = append(chips, tr("reports.detail.memory_override_badge"))
	}
	if cfg.Tuning != nil && cfg.Tuning.AnswerClass != "" {
		if lbl, _ := strataAnswerClassMeta(cfg.Tuning.AnswerClass); lbl != "" {
			chips = append(chips, lbl)
		}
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

func parseDeepLinkStrataScalar(raw string) any {
	t := strings.TrimSpace(raw)
	if strings.HasPrefix(t, "str:") {
		return strings.TrimPrefix(t, "str:")
	}
	switch t {
	case "true":
		return true
	case "false":
		return false
	}
	if i, err := strconv.ParseInt(t, 10, 64); err == nil {
		return i
	}
	if f, err := strconv.ParseFloat(t, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
		return f
	}
	return t
}

func buildStrataOverlayFromDeepLink(target community.DeepLinkLaunchTarget) *tuning.StrataTuneOverlay {
	if len(target.ExtraArgs) == 0 && len(target.Env) == 0 && len(target.RequestParams) == 0 && target.Tuning == nil {
		return nil
	}
	var ov tuning.StrataTuneOverlay
	if target.Tuning != nil {
		ov.Source = strings.TrimSpace(target.Tuning.Source)
		ov.AnswerClass = strings.TrimSpace(target.Tuning.AnswerClass)
		ov.Mode = strings.TrimSpace(target.Tuning.Mode)
		if target.Tuning.GainPct != nil {
			v := *target.Tuning.GainPct
			ov.GainPct = &v
		}
	}
	if len(target.ExtraArgs) > 0 {
		argsMap := make(map[string]any, len(target.ExtraArgs))
		for i := 0; i < len(target.ExtraArgs); i++ {
			tok := strings.TrimSpace(target.ExtraArgs[i])
			if !strings.HasPrefix(tok, "--") {
				continue
			}
			if k, v, hasEq := strings.Cut(tok, "="); hasEq {
				argsMap[k] = parseDeepLinkStrataScalar(v)
				continue
			}
			if i+1 < len(target.ExtraArgs) && !strings.HasPrefix(strings.TrimSpace(target.ExtraArgs[i+1]), "-") {
				argsMap[tok] = parseDeepLinkStrataScalar(target.ExtraArgs[i+1])
				i++
			} else {
				argsMap[tok] = true
			}
		}
		if len(argsMap) > 0 {
			ov.Args = argsMap
		}
	}
	if len(target.Env) > 0 {
		ov.Env = maps.Clone(target.Env)
	}
	if len(target.RequestParams) > 0 {
		ov.PerRequest = maps.Clone(target.RequestParams)
	}
	sanitized, err := tuning.SanitizeStrataTuneOverlay(ov)
	if err != nil || sanitized.IsEmpty() {
		return nil
	}
	return &sanitized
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

func catalogArtifactFileNames(art *catalog.RawArtifact) []string {
	if art == nil {
		return nil
	}
	var fileNames []string
	addSrc := func(src *catalog.RawSource) {
		if src == nil {
			return
		}
		if p := strings.TrimSpace(src.Path); p != "" {
			if base := strings.TrimSpace(path.Base(p)); base != "" && base != "." && base != "/" {
				fileNames = append(fileNames, base)
			}
			return
		}
		if repo := strings.TrimSpace(src.Repo); repo != "" {
			if base := strings.TrimSpace(path.Base(repo)); base != "" && base != "." && base != "/" {
				fileNames = append(fileNames, base)
			}
		}
	}
	addSrc(art.Sources.HF)
	addSrc(art.Sources.ModelScope)
	return fileNames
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

	if _, art := findCatalogArtifactByID(artifactID); art != nil {
		if entry, ok := core.CatalogEntryByID(artifactID); ok {
			for _, dl := range s.downloads {
				if dl.State != "done" || strings.TrimSpace(dl.OutDir) == "" || !modelTaskMatchesEntry(dl, entry) {
					continue
				}
				for _, m := range reg.Models {
					if modelMatchesArtifactFormat(m, art.Format) && modelAssetMatchesOutDir(m.Path, dl.OutDir) {
						return m, true
					}
				}
			}
		}
		for _, fn := range catalogArtifactFileNames(art) {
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

func stripPlaceholderProjectorArgs(args []string) []string {
	if len(args) == 0 {
		return args
	}
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		tok := strings.TrimSpace(args[i])
		if strings.EqualFold(tok, "--mmproj") {
			if i+1 < len(args) && strings.TrimSpace(args[i+1]) == "<mmproj>" {
				i++
				continue
			}
			if i+1 >= len(args) {
				continue
			}
		}
		if key, val, hasEq := strings.Cut(tok, "="); hasEq && strings.EqualFold(strings.TrimSpace(key), "--mmproj") && strings.TrimSpace(val) == "<mmproj>" {
			continue
		}
		out = append(out, args[i])
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (s *viewState) launchCommunityRecipeWithMode(target community.DeepLinkLaunchTarget, directStart bool) {
	modelAsset, found := s.resolveInstalledModelForRecipe(target.ArtifactID, target.Title)
	if s.checkLaunchRecipeSecurity(target, pick(found, &modelAsset, (*core.ModelAsset)(nil))) {
		s.community.pendingLaunchRecipe = nil
		s.pendingBenchmarkRecipe = nil
		s.pendingDeepLinkNodeID = ""
		return
	}
	if !found {
		query := cmp.Or(strings.TrimSpace(target.Title), strings.TrimSpace(target.ArtifactID))
		cp := target
		s.community.pendingLaunchRecipe = &cp
		s.pendingBenchmarkRecipe = nil
		s.pendingDeepLinkNodeID = s.activeNodeID()
		s.browseModels("all", "")
		if query != "" {
			s.modelLibrary.catalogQuery = query
		}
		s.enqueueStatusToast(trf("community.leaderboard.launch.missing_model", "model", cmp.Or(query, "model")))
		return
	}
	s.community.pendingLaunchRecipe = nil
	s.pendingBenchmarkRecipe = nil
	s.pendingDeepLinkNodeID = ""
	engAsset, engFound := s.resolveInstalledEngineAssetForRecipe(target.Engine)
	engineName := cmp.Or(engAsset.Name, target.Engine)
	family := cmp.Or(engAsset.Family, s.serviceParamsEngineFamily(engineName))
	preset, req := s.buildLaunchRecipePresetAndRequest(modelAsset, engineName, family, target)
	s.noticeUnappliedLaunchParams(target, preset.StrataTuning != nil)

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

func (s *viewState) buildLaunchRecipePresetAndRequest(modelAsset core.ModelAsset, engineName, family string, target community.DeepLinkLaunchTarget) (core.ServicePreset, core.StandaloneStartRequest) {
	formal := target.Formal && (family == "" || engineSupportsFormalMode(family))
	extraArgs := stripPlaceholderProjectorArgs(slices.Clone(target.ExtraArgs))
	if cleaned, err := preparation.SanitizeExtraArgs(extraArgs); err == nil {
		extraArgs = cleaned
	} else {
		extraArgs = nil
	}
	if formal {
		extraArgs = preparation.StripFormalMLXStandaloneArgs(extraArgs)
	}
	var strataTuning *tuning.StrataTuneOverlay
	if spec, ok := engine.AutoTuneSpecOf(family); ok && spec.Supported && spec.UsesOverlayConfig {
		if ov := buildStrataOverlayFromDeepLink(target); ov != nil {
			strataTuning = ov
			extraArgs = nil
		}
	}
	ctxSize := target.ContextSize
	if ctxSize <= 0 {
		ctxSize = cmp.Or(s.recommendedStandaloneContextFor(modelAsset, engineName), core.DefaultStandaloneContext)
	}
	preset := core.ServicePreset{
		Model:        modelAsset.Name,
		Engine:       engineName,
		ContextSize:  ctxSize,
		GPULayers:    cloneIntPtrUI(target.GPULayers),
		Threads:      cloneIntPtrUI(target.Threads),
		ExtraArgs:    extraArgs,
		Formal:       formal,
		StrataTuning: cloneStrataOverlayUI(strataTuning),
	}
	req := core.StandaloneStartRequest{
		Model:               preset.Model,
		Engine:              preset.Engine,
		ContextSize:         preset.ContextSize,
		GPULayers:           cloneIntPtrUI(preset.GPULayers),
		Threads:             cloneIntPtrUI(preset.Threads),
		ExtraArgs:           slices.Clone(preset.ExtraArgs),
		Formal:              preset.Formal,
		ForceMemoryOverride: target.MemoryOverride,
		StrataTuning:        cloneStrataOverlayUI(strataTuning),
	}
	return preset, req
}

func (s *viewState) consumePendingDeepLinkRecipeIfReady() bool {
	if s.pendingDeepLinkNodeID != "" && s.pendingDeepLinkNodeID != s.activeNodeID() {
		return false
	}
	if s.community.pendingLaunchRecipe == nil {
		return s.consumePendingBenchmarkDeepLinkIfReady()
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
		target.MemoryOverride = cfg.MemoryOverride
		if len(cfg.Env) > 0 {
			target.Env = maps.Clone(cfg.Env)
		}
		if len(cfg.RequestParams) > 0 {
			target.RequestParams = maps.Clone(cfg.RequestParams)
		}
		if cfg.Tuning != nil {
			tcp := *cfg.Tuning
			target.Tuning = &tcp
		}
	}
	s.launchCommunityRecipeWithMode(target, true)
}

func (s *viewState) handleLaunchDeepLink(rawURL string) {
	if strings.TrimSpace(rawURL) == "" {
		return
	}
	if isBenchmarkDeepLinkURL(rawURL) {
		s.handleBenchmarkDeepLink(rawURL)
		return
	}
	target, err := community.ParseLaunchDeepLink(rawURL)
	if err != nil {
		s.enqueueStatusToast(tr("community.leaderboard.launch.invalid_link"))
		return
	}
	s.launchCommunityRecipeWithMode(target, false)
}
