package pages

import (
	"cmp"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/catalog"
	"inferyard/internal/config"
	"inferyard/internal/engines"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
)

type visionPreflightBlockKind uint8

const (
	visionBlockNone visionPreflightBlockKind = iota
	visionBlockMissingMMProj
	visionBlockTextOnly
	visionBlockMLXVLMRequired
	visionBlockSplashLanguageOnly
)

type visionPreflightIssue struct {
	Kind                 visionPreflightBlockKind
	Message              string
	RepairEngine         core.EngineAsset
	CanRepairMLXVLM      bool
	CanStripLanguageOnly bool
	NeedsOpenServices    bool
}

var (
	visionNameSubstrings = []string{
		"clip", "vision", "multimodal", "llava", "pixtral", "internvl", "minicpmv",
		"qwen4", "qwen-4", "qwen3.5", "qwen3_5", "qwen35", "gemma4", "gemma-4", "gemma_4",
	}
	visionNameTokens = []string{"vl", "vlm", "mmproj", "omni"}
	textOnlyArchSet  = map[string]bool{
		"llama": true, "qwen2": true, "qwen3": true, "qwen3moe": true, "qwen3_moe": true,
		"smollm": true, "smollm2": true, "phi3": true, "mistral": true,
		"deepseek2": true, "gpt-oss": true, "gptoss": true,
	}
)

func hasVisionMarkerInText(raw string) bool {
	low := strings.ToLower(strings.TrimSpace(raw))
	if low == "" {
		return false
	}
	for _, pat := range visionNameSubstrings {
		if strings.Contains(low, pat) {
			return true
		}
	}
	fields := strings.FieldsFunc(low, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	})
	for _, tok := range fields {
		if slices.Contains(visionNameTokens, tok) {
			return true
		}
	}
	return false
}

func hasSiblingMMProjFile(modelPath string) bool {
	if strings.TrimSpace(modelPath) == "" {
		return false
	}
	entries, err := os.ReadDir(filepath.Dir(modelPath))
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		low := strings.ToLower(e.Name())
		if strings.Contains(low, "mmproj") && strings.HasSuffix(low, ".gguf") {
			return true
		}
	}
	return false
}

func directoryConfigVisionState(dirPath string) (known bool, hasVision bool) {
	if strings.TrimSpace(dirPath) == "" {
		return false, false
	}
	raw, err := os.ReadFile(filepath.Join(dirPath, "config.json"))
	if err != nil {
		return false, false
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return false, false
	}
	if vc, ok := cfg["vision_config"].(map[string]any); ok && len(vc) > 0 {
		return true, true
	}
	if vis, ok := cfg["visual"].(map[string]any); ok && len(vis) > 0 {
		return true, true
	}
	for _, key := range []string{"mm_projector_type", "vision_tower", "image_token_index", "image_token_id"} {
		if v, ok := cfg[key]; ok && v != nil && v != "" {
			return true, true
		}
	}
	mt, _ := cfg["model_type"].(string)
	if hasVisionMarkerInText(mt) {
		return true, true
	}
	if strings.TrimSpace(mt) != "" || cfg["architectures"] != nil {
		return true, false
	}
	return false, false
}

func strataPackVisionState(configPath string) (known bool, hasVision bool) {
	if strings.TrimSpace(configPath) == "" {
		return false, false
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return false, false
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return false, false
	}
	if vis, ok := doc["vision"].(map[string]any); ok && len(vis) > 0 {
		return true, true
	}
	return true, false
}

func matchBundledCatalogModelForAsset(m core.ModelAsset) *catalog.RawModel {
	doc, _ := core.BundledCatalogData()
	if doc == nil {
		return nil
	}
	if src := strings.TrimSpace(m.SourceURL); src != "" {
		if entry, ok := core.CatalogEntryByURL(src); ok {
			if rm, _ := findCatalogArtifactByID(entry.ID); rm != nil {
				return rm
			}
		}
	}
	wantName := normalizeRecipeMatchToken(m.Name)
	wantBase := normalizeRecipeMatchToken(filepath.Base(m.Path))
	for i := range doc.Models {
		rm := &doc.Models[i]
		for j := range rm.Artifacts {
			art := &rm.Artifacts[j]
			if !modelMatchesArtifactFormat(m, art.Format) {
				continue
			}
			for _, fn := range catalogArtifactFileNames(art) {
				tok := normalizeRecipeMatchToken(fn)
				if tok != "" && (tok == wantName || tok == wantBase) {
					return rm
				}
			}
		}
	}
	return nil
}

func modelMissingMMProjForVision(m core.ModelAsset) bool {
	if strings.EqualFold(strings.TrimSpace(m.Reason), "mmproj_companion_missing") {
		return true
	}
	if strings.TrimSpace(m.Path) == "" {
		return false
	}
	comp := config.ResolveModelCompanions(m.Path)
	if comp.HasMissingMMProj() {
		return true
	}
	if m.Format == "gguf" && len(comp.MMProjPaths) == 0 {
		if info, err := os.Stat(m.Path); err == nil && !info.IsDir() {
			if !hasSiblingMMProjFile(m.Path) && hasVisionMarkerInText(m.Name+" "+m.Architecture+" "+filepath.Base(m.Path)) {
				return true
			}
		}
	}
	return false
}

func isKnownTextOnlyModelForVision(m core.ModelAsset) bool {
	if m.Path != "" {
		comp := config.ResolveModelCompanions(m.Path)
		if len(comp.MMProjPaths) > 0 || comp.HasMissingMMProj() {
			return false
		}
		if m.Format == "gguf" && hasSiblingMMProjFile(m.Path) {
			return false
		}
	}
	if m.Format == "directory" {
		if known, hasVis := directoryConfigVisionState(m.Path); known {
			return !hasVis
		}
	}
	if m.Format == "strata_pack" {
		if known, hasVis := strataPackVisionState(m.Path); known {
			return !hasVis
		}
	}
	if hasVisionMarkerInText(m.Name + " " + m.Architecture) {
		return false
	}
	if rm := matchBundledCatalogModelForAsset(m); rm != nil && len(rm.Capabilities) > 0 {
		return !slices.Contains(rm.Capabilities, "vision")
	}
	if arch := strings.ToLower(strings.TrimSpace(m.Architecture)); arch != "" && textOnlyArchSet[arch] {
		return true
	}
	return false
}

func extraArgsContainLanguageOnly(args []string) bool {
	return slices.ContainsFunc(args, func(tok string) bool {
		return strings.EqualFold(strings.TrimSpace(tok), "--language-only")
	})
}

func stripLanguageOnlyArgs(args []string) ([]string, bool) {
	changed := false
	out := make([]string, 0, len(args))
	for _, tok := range args {
		if strings.EqualFold(strings.TrimSpace(tok), "--language-only") {
			changed = true
			continue
		}
		out = append(out, tok)
	}
	return out, changed
}

func (s *viewState) splashLanguageOnlySources(modelName, engineName string) (editable bool, runningService bool) {
	if s.serviceParams.model == modelName && s.serviceParams.engine == engineName {
		ux, _ := splitExtraArgs(s.serviceParams.extraArgsText)
		if s.serviceParams.splashLanguageOnly || extraArgsContainLanguageOnly(ux) {
			editable = true
		}
	}
	for _, p := range s.activeRecentServices() {
		if p.Model == modelName && p.Engine == engineName && extraArgsContainLanguageOnly(p.ExtraArgs) {
			editable = true
			break
		}
	}
	if svc, ok := s.reusableStandaloneService(modelName, engineName); ok && extraArgsContainLanguageOnly(svc.ExtraArgs) {
		runningService = true
	}
	return editable, runningService
}

func (s *viewState) removeSplashLanguageOnlyForBenchmark(modelName, engineName string) {
	if s.serviceParams.model == modelName && s.serviceParams.engine == engineName {
		s.serviceParams.splashLanguageOnly = false
		if ux, ok := splitExtraArgs(s.serviceParams.extraArgsText); ok {
			if stripped, changed := stripLanguageOnlyArgs(ux); changed {
				s.serviceParams.extraArgsText = strings.Join(stripped, " ")
			}
		}
	}
	for i := range s.recentServices {
		p := &s.recentServices[i]
		if p.Model == modelName && p.Engine == engineName {
			if stripped, changed := stripLanguageOnlyArgs(p.ExtraArgs); changed {
				p.ExtraArgs = stripped
				if s.service != nil {
					_ = s.service.SaveServicePreset(*p)
				}
			}
		}
	}
	if s.remoteView() && s.nodes.recentServices != nil {
		id := s.activeNodeID()
		list := s.nodes.recentServices[id]
		for i := range list {
			if list[i].Model == modelName && list[i].Engine == engineName {
				if stripped, changed := stripLanguageOnlyArgs(list[i].ExtraArgs); changed {
					list[i].ExtraArgs = stripped
				}
			}
		}
	}
}

func (s *viewState) evaluateBenchmarkVisionPreflight(checked []string) visionPreflightIssue {
	if s == nil || !slices.Contains(checked, inferyard.DefaultBundleVision) {
		return visionPreflightIssue{}
	}
	m := s.selectedModel()
	eng := s.selectedEngineAsset()
	if m == nil || eng == nil {
		return visionPreflightIssue{}
	}
	if modelMissingMMProjForVision(*m) {
		return visionPreflightIssue{
			Kind:    visionBlockMissingMMProj,
			Message: tr("dashboard.vision_preflight.missing_mmproj"),
		}
	}
	if isKnownTextOnlyModelForVision(*m) {
		return visionPreflightIssue{
			Kind:    visionBlockTextOnly,
			Message: trf("dashboard.vision_preflight.text_only", "model", m.Name),
		}
	}
	fam := cmp.Or(strings.TrimSpace(eng.Family), s.serviceParamsEngineFamily(eng.Name))
	if strings.EqualFold(fam, "mlx-lm") && !core.EngineHasMLXVLM(*eng) {
		return visionPreflightIssue{
			Kind:            visionBlockMLXVLMRequired,
			Message:         trf("dashboard.vision_preflight.mlx_vlm_required", "version", engines.MinMLXVLMVersion),
			RepairEngine:    *eng,
			CanRepairMLXVLM: s.isMLXLMRepairable(s.remoteView(), *eng),
		}
	}
	if strings.EqualFold(fam, "splash") {
		if editable, runningSvc := s.splashLanguageOnlySources(m.Name, eng.Name); editable || runningSvc {
			return visionPreflightIssue{
				Kind:                 visionBlockSplashLanguageOnly,
				Message:              tr("dashboard.vision_preflight.splash_language_only"),
				CanStripLanguageOnly: editable,
				NeedsOpenServices:    runningSvc,
			}
		}
	}
	return visionPreflightIssue{}
}

func (s *viewState) benchmarkVisionBlocked(checked []string) bool {
	return s.evaluateBenchmarkVisionPreflight(checked).Kind != visionBlockNone
}

func (s *viewState) uncheckVisionBundle() {
	if s.selectedBundles == nil && s.progress != nil {
		s.selectedBundles = defaultSelectedBundles(s.progress.Bundles)
	}
	if s.selectedBundles != nil {
		s.selectedBundles[inferyard.DefaultBundleVision] = false
	}
}

func (s *viewState) renderBenchmarkVisionPreflightBar(checked []string) {
	issue := s.evaluateBenchmarkVisionPreflight(checked)
	if issue.Kind == visionBlockNone {
		return
	}
	t := design.TokensOf()
	sc := design.StateScale(design.StateDanger)
	box := ui.Column().Key("dashboard-vision-preflight-bar").Style(
		fillMin0, sy.Gap(t.Space.Rel.Tight),
		sy.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX),
		sy.Radius(t.Radius.Control),
	)
	hcBorderOr(box, t.Radius.Control, sc.Solid, sc.SubtleBg, sc.Border)
	box.Children(func() {
		hCenter(t.Space.Rel.Tight, func() {
			svgGlyph(remixicon.CircleAlert, 14, semanticAccentColor(sc))
			capTxt(tr("dashboard.vision_preflight.title"), sc.Fg, sy.FontWeight(600), growMin0)
		}).Style(fillMin0)
		capTxt(issue.Message, t.Color.FgPrimary, sy.Pretty(true), sy.MinWidth(0))
		hWrapCenter(t.Space.Rel.Tight, func() {
			switch issue.Kind {
			case visionBlockMLXVLMRequired:
				if issue.CanRepairMLXVLM {
					eng := issue.RepairEngine
					sizedButton(design.ButtonPrimary, design.SizeSM, tr("dashboard.vision_preflight.action.repair_mlx_vlm")).
						Key("vision-preflight-repair-mlx-vlm").Disabled(s.busy).OnClick(s.withNotify(func() {
						tgt := standaloneRepairTarget{nodeID: s.activeNodeID(), model: s.model, engine: eng.Name}
						s.startMLXComponentRepair(tgt, eng, "mlx_vlm_required")
					}))
				} else {
					sizedButton(design.ButtonOutline, design.SizeSM, tr("library.hw.go_engines")).
						Key("vision-preflight-go-engines").OnClick(s.withNotify(func() { s.navigateTo("engines", "") }))
				}
			case visionBlockSplashLanguageOnly:
				if issue.CanStripLanguageOnly {
					mName, eName := s.model, s.engine
					sizedButton(design.ButtonPrimary, design.SizeSM, tr("dashboard.vision_preflight.action.remove_language_only")).
						Key("vision-preflight-remove-lang-only").Disabled(s.busy).OnClick(s.withNotify(func() {
						s.removeSplashLanguageOnlyForBenchmark(mName, eName)
					}))
				}
				if issue.NeedsOpenServices {
					sizedButton(design.ButtonOutline, design.SizeSM, tr("dashboard.vision_preflight.action.open_services")).
						Key("vision-preflight-open-services").OnClick(s.withNotify(func() { s.navigateTo("services", "") }))
				}
			case visionBlockMissingMMProj, visionBlockTextOnly:
				sizedButton(design.ButtonOutline, design.SizeSM, tr("dashboard.vision_preflight.action.browse_models")).
					Key("vision-preflight-browse-models").OnClick(s.withNotify(func() {
					s.markModelsTabManual(modelsTabRecommended)
					s.navigateTo("models", "")
				}))
			}
			sizedButton(design.ButtonOutline, design.SizeSM, tr("dashboard.vision_preflight.action.uncheck")).
				Key("vision-preflight-uncheck").OnClick(s.withNotify(s.uncheckVisionBundle))
		}).Style(fillMin0)
	})
}
