package pages

import (
	"path/filepath"
	"slices"
	"strings"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
)

func isGGUFLikeModel(model core.ModelAsset) bool {
	return model.Format != "directory" && model.Format != "strata_pack" && model.Format != "ninfer"
}

func compatibleBenchmarkEngine(model core.ModelAsset, eng core.EngineAsset) bool {
	if core.IsPrismOnlyGGUF(model) {
		return isGGUFLikeModel(model) && (eng.Family == "" || eng.Family == "llama-cpp") && !core.IsNonPrismLlamaEngine(eng)
	}
	if core.IsQwen4GGUF(model) {
		if eng.Family == inferyard.StrataFamily {
			return core.CompatibleStrataQwen4GGUF(model, eng)
		}
		return isGGUFLikeModel(model) && (eng == (core.EngineAsset{}) || core.SupportsQwen4LlamaEngine(eng))
	}
	if eng.Kind != "local_installation" && eng.Family == "" {
		return isGGUFLikeModel(model)
	}
	switch eng.Family {
	case "", "llama-cpp":
		return isGGUFLikeModel(model)
	case "ninfer":
		return false
	default:
		return core.CompatibleStandaloneEngine(model, eng)
	}
}

func (s *viewState) findEngineAsset(name string) (core.EngineAsset, bool) {
	if s == nil || name == "" {
		return core.EngineAsset{}, false
	}
	for _, eng := range s.activeRegistry().Engines {
		if eng.Name == name {
			return eng, true
		}
	}
	return core.EngineAsset{}, false
}

func (s *viewState) isBenchmarkEngineUsable(engName string) bool {
	if s == nil || engName == "" {
		return false
	}
	if s.remoteView() {
		_, ok := s.findEngineAsset(engName)
		return ok
	}
	el := s.eligibility(engName)
	return pick(s.checks.Supported, el.State == core.EngineCheckEligible, el.State != core.EngineCheckIneligible)
}

func (s *viewState) engineAssetForCompat(eng core.EngineAsset) core.EngineAsset {
	if s == nil || s.remoteView() || eng.Name == "" {
		return eng
	}
	el := s.eligibility(eng.Name)
	if el.State == core.EngineCheckEligible {
		if eng.Family == "" {
			eng.Family = el.Family
		}
		if backend := core.BackendFromEligibility(el); backend != "" {
			eng.Backend = backend
		}
	}
	return core.EngineWithVerifiedVersion(eng, el)
}

func (s *viewState) compatibleStandaloneEngine(model core.ModelAsset, eng core.EngineAsset) bool {
	return core.CompatibleStandaloneEngine(model, s.engineAssetForCompat(eng))
}

func (s *viewState) compatibleBenchmarkEngineForView(model core.ModelAsset, eng core.EngineAsset) bool {
	return compatibleBenchmarkEngine(model, s.engineAssetForCompat(eng))
}

func (s *viewState) hasSelectedUsableEngine() bool {
	if s == nil || s.engine == "" {
		return false
	}
	_, ok := s.findEngineAsset(s.engine)
	return ok && s.isBenchmarkEngineUsable(s.engine)
}

func (s *viewState) compatibleModelsForSelectedEngine() []core.ModelAsset {
	if !s.hasSelectedUsableEngine() {
		return nil
	}
	reg := s.activeRegistry()
	models := make([]core.ModelAsset, 0, len(reg.Models))
	for _, m := range reg.Models {
		if m.Available && s.compatibleModel(m) {
			models = append(models, m)
		}
	}
	return models
}

func (s *viewState) resolveCompatibleEngineForModel(modelName string) string {
	if s == nil || modelName == "" {
		return ""
	}
	model, ok := s.findModelAsset(modelName)
	if !ok || !model.Available {
		return ""
	}
	if s.engine != "" {
		if eng, exists := s.findEngineAsset(s.engine); exists && s.isBenchmarkEngineUsable(eng.Name) && s.compatibleBenchmarkEngineForView(model, eng) {
			return eng.Name
		}
	}
	for _, eng := range orderEnginesWithinTracks(s.activeRegistry().Engines) {
		if s.isBenchmarkEngineUsable(eng.Name) && s.compatibleBenchmarkEngineForView(model, eng) {
			return eng.Name
		}
	}
	return ""
}

func (s *viewState) clearIncompatibleModel() {
	if s.model != "" {
		if m, ok := s.findModelAsset(s.model); !ok || !m.Available || !s.compatibleModel(m) {
			s.model = ""
		}
	}
}

func (s *viewState) reconcileCandidateSelection() {
	if s == nil {
		return
	}
	if s.engine != "" {
		if _, ok := s.findEngineAsset(s.engine); !ok {
			s.engine = ""
		}
	}
	if !s.hasSelectedUsableEngine() {
		if s.engine == "" || s.eligibility(s.engine).State == core.EngineCheckIneligible {
			s.model = ""
		} else {
			s.clearIncompatibleModel()
		}
		return
	}
	if s.lastCandidateInit && s.engine != s.lastCandidateEngine {
		s.reconcileModelOnEngineChange(s.lastCandidateEngine)
		return
	}
	s.clearIncompatibleModel()
}

func (s *viewState) reconcileModelOnEngineChange(prevEngine string) {
	if s == nil || s.engine == prevEngine {
		return
	}
	if !s.hasSelectedUsableEngine() {
		if s.engine == "" || s.eligibility(s.engine).State == core.EngineCheckIneligible {
			s.model = ""
		}
		return
	}
	compat := s.compatibleModelsForSelectedEngine()
	if s.model != "" && !slices.ContainsFunc(compat, func(m core.ModelAsset) bool { return m.Name == s.model }) {
		s.model = ""
	}
	if s.model == "" && !s.skipAutoModelAdopt && len(compat) == 1 {
		s.model = compat[0].Name
	}
}

func historyEngineMatches(e core.EngineAsset, wantEngine string) bool {
	if e.Name == wantEngine || e.Family == wantEngine || (e.Path != "" && filepath.Base(e.Path) == filepath.Base(wantEngine)) {
		return true
	}
	return (wantEngine == "prism_llama_server_v1" || strings.HasPrefix(wantEngine, "llama_cpp_")) && (e.Family == "" || e.Family == "llama-cpp")
}

func pathEqualsOrContains(dirOrFile, target string) bool {
	return dirOrFile != "" && target != "" && (target == dirOrFile || strings.HasPrefix(target, dirOrFile+string(filepath.Separator)))
}

func (s *viewState) findHistoryModelByPath(wantPath string) *core.ModelAsset {
	for i := range s.registry.Models {
		if m := &s.registry.Models[i]; m.Available && m.Path != "" && cleanMatchPath(m.Path) == wantPath {
			return m
		}
	}
	return nil
}

func (s *viewState) findHistoryModelByName(wantModel, wantServed string) *core.ModelAsset {
	for i := range s.registry.Models {
		if m := &s.registry.Models[i]; m.Available && historyModelNameMatches(*m, wantModel, wantServed) {
			return m
		}
	}
	return nil
}

func (s *viewState) findHistoryModelByCoveredPath(wantPath string) *core.ModelAsset {
	for i := range s.registry.Models {
		m := &s.registry.Models[i]
		if m.Available && m.Format == "strata_pack" && slices.ContainsFunc(m.CoveredPaths, func(cp string) bool { return pathEqualsOrContains(wantPath, cleanMatchPath(cp)) }) {
			return m
		}
	}
	return nil
}

func (s *viewState) matchHistoryRerunModel(r core.RunSummary) *core.ModelAsset {
	wantPath := cleanMatchPath(emptyText(r.ModelPath))
	if wantPath != "" {
		if m := s.findHistoryModelByPath(wantPath); m != nil {
			return m
		}
	}
	wantModel, wantServed := strings.TrimSpace(emptyText(r.ModelName)), strings.TrimSpace(emptyText(r.ServedModel))
	if wantModel != "" || wantServed != "" {
		if m := s.findHistoryModelByName(wantModel, wantServed); m != nil {
			return m
		}
	}
	if wantPath != "" {
		return s.findHistoryModelByCoveredPath(wantPath)
	}
	return nil
}

func historyModelNameMatches(m core.ModelAsset, wantModel, wantServed string) bool {
	if wantModel != "" && (m.Name == wantModel || (m.Path != "" && filepath.Base(m.Path) == wantModel)) {
		return true
	}
	return wantServed != "" && m.Name == wantServed
}

func firstDefaultEngine(list []core.EngineAsset) (core.EngineAsset, bool) {
	for _, e := range list {
		if e.IsDefault {
			return e, true
		}
	}
	return core.EngineAsset{}, false
}

func (s *viewState) matchHistoryFamilyEngine(ordered []core.EngineAsset, wantFamily string, matchedModel *core.ModelAsset) (core.EngineAsset, bool) {
	var familyMatches []core.EngineAsset
	for _, e := range ordered {
		if s.isBenchmarkEngineUsable(e.Name) && e.Family == wantFamily {
			familyMatches = append(familyMatches, e)
		}
	}
	if len(familyMatches) == 0 {
		return core.EngineAsset{}, false
	}
	if len(familyMatches) == 1 {
		return familyMatches[0], true
	}
	if matchedModel != nil {
		var compat []core.EngineAsset
		for _, e := range familyMatches {
			if s.compatibleBenchmarkEngineForView(*matchedModel, e) {
				compat = append(compat, e)
			}
		}
		if len(compat) > 0 {
			if eng, ok := firstDefaultEngine(compat); ok {
				return eng, true
			}
			return compat[0], true
		}
	}
	return firstDefaultEngine(familyMatches)
}

func (s *viewState) resolveHistoryRerunSelection(r core.RunSummary) (string, string) {
	if s == nil {
		return "", ""
	}
	matchedModel := s.matchHistoryRerunModel(r)
	pair := func(eng core.EngineAsset) (string, string) {
		if matchedModel != nil && s.compatibleBenchmarkEngineForView(*matchedModel, eng) {
			return eng.Name, matchedModel.Name
		}
		return eng.Name, ""
	}
	ordered := orderEnginesWithinTracks(s.registry.Engines)
	if wantFamily := strings.TrimSpace(emptyText(r.EngineFamily)); wantFamily != "" {
		if eng, ok := s.matchHistoryFamilyEngine(ordered, wantFamily, matchedModel); ok {
			return pair(eng)
		}
		return "", ""
	}
	if wantEngine := strings.TrimSpace(emptyText(r.Engine)); wantEngine != "" {
		for _, e := range ordered {
			if s.isBenchmarkEngineUsable(e.Name) && historyEngineMatches(e, wantEngine) {
				return pair(e)
			}
		}
	}
	if matchedModel == nil {
		return "", ""
	}
	return s.matchSingleOrDefaultCompatEngine(ordered, *matchedModel)
}

func (s *viewState) matchSingleOrDefaultCompatEngine(ordered []core.EngineAsset, model core.ModelAsset) (string, string) {
	var compat []core.EngineAsset
	for _, eng := range ordered {
		if s.isBenchmarkEngineUsable(eng.Name) && s.compatibleBenchmarkEngineForView(model, eng) {
			compat = append(compat, eng)
		}
	}
	if len(compat) == 1 {
		return compat[0].Name, model.Name
	}
	for _, eng := range compat {
		if eng.IsDefault {
			return eng.Name, model.Name
		}
	}
	return "", ""
}

func (s *viewState) recordCandidateSelection() {
	if s != nil {
		s.lastCandidateEngine, s.lastCandidateInit = s.engine, true
	}
}
