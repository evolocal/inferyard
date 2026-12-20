package pages

import (
	"cmp"
	"path/filepath"
	"slices"
	"strings"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
)

func (s *viewState) switchToLocalNode() {
	if !s.remoteView() {
		return
	}
	if s.nodes.setActiveNodeFn != nil || s.service != nil {
		s.selectViewNode(core.LocalNodeID)
		return
	}
	s.nodes.activeID = core.LocalNodeID
	s.resetTargetTransientSelections()
}

func (s *viewState) localCompatibleBenchmarkEngine(model core.ModelAsset, eng core.EngineAsset) bool {
	return compatibleBenchmarkEngine(model, s.localEngineAssetForCompat(eng))
}

func (s *viewState) isLocalBenchmarkEngineUsable(engName string) bool {
	if s == nil || engName == "" {
		return false
	}
	if !slices.ContainsFunc(s.registry.Engines, func(e core.EngineAsset) bool { return e.Name == engName }) {
		return false
	}
	el := s.eligibility(engName)
	return pick(s.checks.Supported, el.State == core.EngineCheckEligible, el.State != core.EngineCheckIneligible)
}

func (s *viewState) localEnginesRoot() string {
	if s.service != nil && s.service.BoundPaths() != nil {
		return cleanMatchPath(s.service.BoundPaths().Engines)
	}
	if ws := strings.TrimSpace(emptyText(s.settings.Effective.WorkspaceRoot)); ws != "" {
		return cleanMatchPath(filepath.Join(ws, "engines"))
	}
	return ""
}

func (s *viewState) localModelsRoot() string {
	return cleanMatchPath(emptyText(s.settings.Effective.ModelsRoot))
}

func (s *viewState) matchRegisteredEngineForTask(task core.DownloadTask) (core.EngineAsset, bool) {
	wantInst := cleanMatchPath(emptyText(task.InstallationPath))
	wantEng := cleanMatchPath(emptyText(task.EnginePath))
	if wantInst != "" || wantEng != "" {
		for _, eng := range s.registry.Engines {
			p := cleanMatchPath(eng.Path)
			if p != "" && ((wantInst != "" && p == wantInst) || (wantEng != "" && p == wantEng)) {
				return s.localEngineAssetForCompat(eng), true
			}
		}
	}
	if outDir := cleanMatchPath(task.OutDir); outDir != "" && outDir != s.localEnginesRoot() {
		for _, eng := range s.registry.Engines {
			if pathEqualsOrContains(outDir, cleanMatchPath(eng.Path)) {
				return s.localEngineAssetForCompat(eng), true
			}
		}
	}
	outName, dispName := strings.TrimSpace(task.OutName), strings.TrimSpace(task.DisplayName)
	if outName != "" || dispName != "" {
		for _, eng := range s.registry.Engines {
			if (outName != "" && eng.Name == outName) || (dispName != "" && eng.Name == dispName) {
				return s.localEngineAssetForCompat(eng), true
			}
		}
	}
	return core.EngineAsset{}, false
}

func (s *viewState) inferEngineAssetForTask(task core.DownloadTask) core.EngineAsset {
	var eng core.EngineAsset
	if synth, ok := catalogEngineAssetForTask(s.engineCatalogRegistry().Families(), task.RequestedSourceUrl, task.SourceUrl); ok {
		eng = synth
		eng.Name = cmp.Or(strings.TrimSpace(task.DisplayName), strings.TrimSpace(task.OutName), synth.Name)
		eng.Path = cmp.Or(cleanMatchPath(emptyText(task.EnginePath)), cleanMatchPath(emptyText(task.InstallationPath)), task.SourceUrl)
	} else {
		sourceHint := strings.TrimSpace(task.SourceUrl + " " + task.RequestedSourceUrl)
		eng = inferEngineAssetFromText(task.Kind, cmp.Or(strings.TrimSpace(task.DisplayName), strings.TrimSpace(task.OutName)), sourceHint)
		if p := cmp.Or(cleanMatchPath(emptyText(task.EnginePath)), cleanMatchPath(emptyText(task.InstallationPath))); p != "" {
			eng.Path = p
		}
	}
	if fam := normalizeCatalogEngineFamily(core.EngineFamilyKey(eng.Family, eng.Name)); fam != "" {
		eng.Family = fam
	}
	if eng.Backend == "" && eng.Family != "" {
		eng.Backend = core.DetectEngineBackend(core.EngineBackendQuery{
			Family: eng.Family, EnginePath: eng.Path, Name: eng.Name, Distribution: eng.Distribution,
			Platform: s.downloadsHostPlatform(),
		})
	}
	return eng
}

func (s *viewState) resolveLocalEngineForTask(task core.DownloadTask) (core.EngineAsset, bool) {
	if eng, ok := s.matchRegisteredEngineForTask(task); ok {
		return eng, true
	}
	return s.inferEngineAssetForTask(task), false
}

func (s *viewState) localCompatibleModelsForEngine(eng core.EngineAsset) []core.ModelAsset {
	var compat []core.ModelAsset
	for _, m := range s.registry.Models {
		if m.Available && s.localCompatibleBenchmarkEngine(m, eng) {
			compat = append(compat, m)
		}
	}
	return compat
}

func (s *viewState) matchRegisteredModelForTask(task core.DownloadTask) (core.ModelAsset, bool) {
	wantCfg := cleanMatchPath(emptyText(task.ModelConfigPath))
	if wantCfg != "" {
		for _, m := range s.registry.Models {
			if m.Available && cleanMatchPath(m.Path) == wantCfg {
				return m, true
			}
		}
	}
	srcURL, reqURL := strings.TrimSpace(task.SourceUrl), strings.TrimSpace(task.RequestedSourceUrl)
	if srcURL != "" || reqURL != "" {
		for _, m := range s.registry.Models {
			if m.Available && m.SourceURL != "" && ((srcURL != "" && m.SourceURL == srcURL) || (reqURL != "" && m.SourceURL == reqURL)) {
				return m, true
			}
		}
	}
	outDir := cleanMatchPath(task.OutDir)
	fileName := strings.TrimSpace(emptyText(task.FileName))
	if outDir != "" && fileName != "" {
		wantFile := cleanMatchPath(filepath.Join(outDir, fileName))
		for _, m := range s.registry.Models {
			if m.Available && cleanMatchPath(m.Path) == wantFile {
				return m, true
			}
		}
	}
	if outDir != "" && outDir != s.localModelsRoot() {
		for _, m := range s.registry.Models {
			if !m.Available {
				continue
			}
			p := cleanMatchPath(m.Path)
			if p == outDir || (pathEqualsOrContains(outDir, p) && (fileName == "" || filepath.Base(p) == fileName)) {
				return m, true
			}
		}
	}
	outName := strings.TrimSpace(task.OutName)
	if outName != "" || fileName != "" {
		for _, m := range s.registry.Models {
			if !m.Available {
				continue
			}
			if (outName != "" && m.Name == outName) || (fileName != "" && (m.Name == fileName || filepath.Base(m.Path) == fileName)) {
				return m, true
			}
		}
	}
	return core.ModelAsset{}, false
}

func normalizeInferredGGUFArch(arch string) string {
	switch strings.ToLower(strings.TrimSpace(arch)) {
	case "gemma4-moe":
		return "gemma4"
	case "qwen3.5-moe", "qwen3.6-moe":
		return "qwen35moe"
	case "qwen4-moe":
		return "qwen4exp"
	case "lfm2-moe", "lfm2.5-moe":
		return "lfm2moe"
	case "flint-moe":
		return "flint"
	default:
		return strings.ToLower(strings.TrimSpace(arch))
	}
}

func inferredDirectoryQuantFormat(entry core.CatalogEntry) string {
	quant := strings.ToLower(strings.TrimSpace(entry.Quantization))
	switch {
	case quant == "pytorch_bin":
		return "pytorch_bin"
	case quant == "hf_quant" || strings.Contains(quant, "awq") || strings.Contains(quant, "gptq"):
		return "hf_quant"
	case entry.Family == "mlx-lm" || entry.Family == "omlx" || entry.Publisher == "mlx-community" || quant == "mlx":
		return "mlx"
	default:
		return catalogEntryQuantFormat(entry, entry.Format)
	}
}

func inferModelAssetFromTask(task core.DownloadTask) core.ModelAsset {
	fileName := strings.TrimSpace(emptyText(task.FileName))
	baseName := cmp.Or(fileName, strings.TrimSpace(task.OutName), strings.TrimSpace(task.DisplayName))
	model := core.ModelAsset{
		Name:      baseName,
		Path:      cmp.Or(cleanMatchPath(emptyText(task.ModelConfigPath)), cleanMatchPath(task.OutDir)),
		SourceURL: cmp.Or(strings.TrimSpace(task.SourceUrl), strings.TrimSpace(task.RequestedSourceUrl)),
		Available: true,
	}
	if task.Kind == "polystrata_model" {
		model.Format, model.PackFamily = "strata_pack", inferyard.PolystrataFamily
		return model
	}
	for _, u := range []string{strings.TrimSpace(task.SourceUrl), strings.TrimSpace(task.RequestedSourceUrl)} {
		if entry, ok := core.CatalogEntryByURL(u); ok && entry.Kind == core.CatalogModel {
			model.Format = entry.Format
			model.Name = strings.Join(nonEmptyStrings(entry.ID, entry.Title, entry.Quantization, baseName), " ")
			switch entry.Format {
			case "strata_pack":
				model.PackFamily = cmp.Or(entry.Family, inferyard.PolystrataFamily)
			case "directory":
				model.QuantFormat = inferredDirectoryQuantFormat(entry)
			case "gguf":
				model.Architecture = normalizeInferredGGUFArch(entry.Architecture)
			}
			return model
		}
	}
	hay := strings.ToLower(strings.Join(nonEmptyStrings(fileName, task.OutName, task.DisplayName, task.SourceUrl, task.RequestedSourceUrl), " "))
	urlHay := strings.ToLower(task.SourceUrl + " " + task.RequestedSourceUrl)
	switch {
	case strings.Contains(hay, ".gguf"):
		model.Format = "gguf"
	case strings.Contains(hay, ".ninfer"):
		model.Format = "ninfer"
	case strings.Contains(urlHay, "/tree/") || strings.Contains(urlHay, "/files/") || strings.Contains(hay, "mlx") || strings.Contains(hay, "safetensors"):
		model.Format = "directory"
		if strings.Contains(hay, "awq") || strings.Contains(hay, "gptq") {
			model.QuantFormat = "hf_quant"
		} else if strings.Contains(hay, "mlx") {
			model.QuantFormat = "mlx"
		}
	default:
		model.Format = "gguf"
	}
	return model
}

func (s *viewState) resolveLocalModelForTask(task core.DownloadTask) (core.ModelAsset, bool) {
	if m, ok := s.matchRegisteredModelForTask(task); ok {
		return m, true
	}
	return inferModelAssetFromTask(task), false
}

func (s *viewState) resolveLocalCompatibleEngineForModelTask(task core.DownloadTask, model core.ModelAsset) (core.EngineAsset, bool) {
	if task.Kind == "polystrata_model" {
		if wantInst := cleanMatchPath(emptyText(task.InstallationPath)); wantInst != "" {
			for _, eng := range s.registry.Engines {
				if cleanMatchPath(eng.Path) == wantInst && s.isLocalBenchmarkEngineUsable(eng.Name) && s.localCompatibleBenchmarkEngine(model, eng) {
					return eng, true
				}
			}
		}
	}
	if s.engine != "" {
		for _, eng := range s.registry.Engines {
			if eng.Name == s.engine && s.isLocalBenchmarkEngineUsable(eng.Name) && s.localCompatibleBenchmarkEngine(model, eng) {
				return eng, true
			}
		}
	}
	for _, eng := range orderEnginesWithinTracks(s.registry.Engines) {
		if s.isLocalBenchmarkEngineUsable(eng.Name) && s.localCompatibleBenchmarkEngine(model, eng) {
			return eng, true
		}
	}
	return core.EngineAsset{}, false
}
