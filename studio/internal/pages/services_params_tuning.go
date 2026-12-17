package pages

import (
	"cmp"
	"inferyard/studio/internal/design"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
)

const (
	serviceParamsTierBalanced   = core.RunParamsTierBalanced
	serviceParamsTierMemory     = core.RunParamsTierMemory
	serviceParamsTierThroughput = core.RunParamsTierThroughput
	serviceParamsTierCustom     = core.RunParamsTierCustom

	gpuOffloadDefault = "default"
	gpuOffloadAll     = "all"
	gpuOffloadCPU     = "cpu"
	gpuOffloadCustom  = "custom"
)

func (s *viewState) serviceParamsEngineFamily(engineName string) string {
	target := strings.TrimSpace(engineName)
	if target == "" {
		return "llama-cpp"
	}
	for _, eng := range s.activeRegistry().Engines {
		if eng.Name == target {
			return cmp.Or(strings.TrimSpace(eng.Family), "llama-cpp")
		}
	}
	lower := strings.ToLower(target)
	switch {
	case strings.Contains(lower, "vllm"):
		return "vllm"
	case strings.Contains(lower, "omlx"):
		return "omlx"
	case strings.Contains(lower, "mlx"):
		return "mlx-lm"
	case strings.Contains(lower, "polystrata"):
		return "polystrata"
	case strings.Contains(lower, "strata"):
		return "strata"
	case strings.Contains(lower, "ninfer"):
		return "ninfer"
	default:
		return "llama-cpp"
	}
}

func serviceParamsFormatKeyForFamily(family string) string {
	switch strings.TrimSpace(family) {
	case "mlx-lm", "omlx":
		return "services.params.format.mlx"
	case "vllm":
		return "services.params.format.hf"
	case "polystrata":
		return "services.params.format.polystrata"
	case "strata":
		return "services.params.format.strata"
	case "ninfer":
		return "services.params.format.ninfer"
	default:
		return "services.params.format.gguf"
	}
}

func (s *viewState) isStandaloneEngineUsable(eng core.EngineAsset) bool {
	return s.remoteView() || s.eligibility(eng.Name).State == core.EngineCheckEligible
}

func (s *viewState) availableStandaloneEngineOptions() []design.NativeSelectOption[string] {
	var opts []design.NativeSelectOption[string]
	for _, eng := range orderEnginesWithinTracks(s.activeRegistry().Engines) {
		if s.isStandaloneEngineUsable(eng) {
			opts = append(opts, design.NativeSelectOption[string]{Value: eng.Name, Label: eng.Name})
		}
	}
	return opts
}

func (s *viewState) compatibleModelsForStandaloneEngine(engineName string) []core.ModelAsset {
	eng, hasEng := s.findEngineAsset(engineName)
	var out []core.ModelAsset
	for _, m := range s.activeRegistry().Models {
		if m.Available && (!hasEng || s.compatibleStandaloneEngine(m, eng)) {
			out = append(out, m)
		}
	}
	return out
}

func (s *viewState) compatibleModelSelectOptions(engineName string) []design.NativeSelectOption[string] {
	models := s.compatibleModelsForStandaloneEngine(engineName)
	opts := make([]design.NativeSelectOption[string], 0, len(models))
	for _, m := range models {
		opts = append(opts, design.NativeSelectOption[string]{Value: m.Name, Label: modelLabel(m)})
	}
	return opts
}

func standaloneEngineFamilyPriority(family string) int {
	switch strings.TrimSpace(family) {
	case "", "llama-cpp":
		return 0
	case "mlx-lm", "omlx":
		return 1
	case "vllm":
		return 2
	case "ninfer":
		return 3
	case "polystrata":
		return 4
	case "strata":
		return 5
	default:
		return 6
	}
}

func (s *viewState) defaultServiceEngineChoice() string {
	opts := s.availableStandaloneEngineOptions()
	if len(opts) == 0 {
		return ""
	}
	if s.engine != "" && hasSelectOption(opts, s.engine) && len(s.compatibleModelsForStandaloneEngine(s.engine)) > 0 {
		return s.engine
	}
	bestName, bestRank := "", 999
	for _, opt := range opts {
		if len(s.compatibleModelsForStandaloneEngine(opt.Value)) == 0 {
			continue
		}
		if rank := standaloneEngineFamilyPriority(s.serviceParamsEngineFamily(opt.Value)); rank < bestRank {
			bestName, bestRank = opt.Value, rank
		}
	}
	if bestName != "" {
		return bestName
	}
	if s.engine != "" && hasSelectOption(opts, s.engine) {
		return s.engine
	}
	return opts[0].Value
}

func (s *viewState) defaultServiceModelForEngine(engineName string) string {
	compat := s.compatibleModelsForStandaloneEngine(engineName)
	if len(compat) == 0 {
		return ""
	}
	if s.model != "" {
		for _, m := range compat {
			if m.Name == s.model {
				return m.Name
			}
		}
	}
	return compat[0].Name
}

func gpuOffloadPresetFromText(raw string) string {
	switch strings.TrimSpace(raw) {
	case "":
		return gpuOffloadDefault
	case "-1":
		return gpuOffloadAll
	case "0":
		return gpuOffloadCPU
	default:
		return gpuOffloadCustom
	}
}

func drawerRunParams(st *serviceParamsDrawerState, userExtra []string) core.RunParams {
	return core.RunParams{
		FlashAttn: pick(st.flashAttn, "on", ""), KVCacheType: st.kvCacheType, ParallelSlots: st.parallelSlots,
		GPUMemoryUtil: st.vllmMemUtil, TensorParallel: st.vllmTP, KVCacheDtype: st.vllmKVDtype, MaxNumSeqs: st.vllmMaxSeqs,
		MaxTokens: st.mlxMaxTokens, OMLXMaxConc: st.omlxMaxConc, OMLXMemGuard: st.omlxMemGuard,
		OMLXHotCache: st.omlxHotCache, OMLXSSDCache: st.omlxSSDCache, OMLXNoCache: pick(st.omlxNoCache, "on", ""),
		ExtraArgs: userExtra,
	}
}

func setDrawerTuning(st *serviceParamsDrawerState, p core.RunParams) {
	st.flashAttn, st.kvCacheType, st.parallelSlots = p.FlashAttn == "on", p.KVCacheType, p.ParallelSlots
	st.vllmMemUtil, st.vllmTP, st.vllmKVDtype, st.vllmMaxSeqs = p.GPUMemoryUtil, p.TensorParallel, p.KVCacheDtype, p.MaxNumSeqs
	st.mlxMaxTokens = p.MaxTokens
	st.omlxMaxConc, st.omlxMemGuard, st.omlxHotCache, st.omlxSSDCache, st.omlxNoCache = p.OMLXMaxConc, p.OMLXMemGuard, p.OMLXHotCache, p.OMLXSSDCache, p.OMLXNoCache == "on"
}

func extractStructuredTuningFromExtraArgs(st *serviceParamsDrawerState, family string, extra []string) string {
	p := core.ParseDrawerRunParams(family, core.StandaloneStartRequest{ExtraArgs: extra})
	setDrawerTuning(st, p)
	return joinExtraArgs(p.ExtraArgs)
}

func composeStructuredExtraArgs(st *serviceParamsDrawerState, family string, userExtra []string) []string {
	return drawerRunParams(st, userExtra).ComposeExtraArgs(family)
}

func (s *viewState) clampTierContext(model core.ModelAsset, hasModel bool, target int64) int64 {
	if hasModel && model.ContextLength != nil && *model.ContextLength > 0 && target > *model.ContextLength {
		target = *model.ContextLength
	}
	return defaultServiceContextSize(target)
}

func (s *viewState) setServiceContextValue(model core.ModelAsset, hasModel bool, ctxVal int64) {
	st := &s.serviceParams
	st.contextPreset = standaloneCustomContext
	for _, v := range standaloneContextPresets {
		if v == ctxVal && (!hasModel || model.ContextLength == nil || *model.ContextLength <= 0 || v <= *model.ContextLength) {
			st.contextPreset = strconv.FormatInt(v, 10)
			break
		}
	}
	st.customContext = strconv.FormatInt(ctxVal, 10)
}

func inferServiceParamsTier(st *serviceParamsDrawerState, family string) string {
	if strings.TrimSpace(st.extraArgsText) != "" {
		return serviceParamsTierCustom
	}
	return core.InferRunParamsTier(family, drawerRunParams(st, nil))
}

func (s *viewState) applyServiceParamsTier(tier string) {
	st := &s.serviceParams
	if tier != serviceParamsTierMemory && tier != serviceParamsTierThroughput {
		tier = serviceParamsTierBalanced
	}
	st.tier = tier
	family := s.serviceParamsEngineFamily(st.engine)
	st.extraArgsText = stripTierManagedExtraArgs(family, tier, st.extraArgsText)
	model, hasModel := s.findModelAsset(st.model)
	rec := int64(8192)
	if hasModel {
		rec = s.recommendedStandaloneContext(model)
	}
	s.setServiceContextValue(model, hasModel, s.clampTierContext(model, hasModel, max(rec, core.RunParamsTierMinContext(tier))))
	setDrawerTuning(st, drawerRunParams(st, nil).WithTier(family, tier))
}

func (s *viewState) resetServiceParamsToDefault() {
	st := &s.serviceParams
	st.portText, st.lanAccess, st.formal = "", false, false
	st.gpuLayersText, st.gpuOffloadMode, st.threadsText, st.extraArgsText = "", gpuOffloadDefault, "", ""
	st.savingNamedPreset, st.namedPresetDraft, st.saveError = false, "", ""
	if st.mode != serviceParamsModePreset {
		st.presetChoice = ""
	}
	s.applyServiceParamsTier(serviceParamsTierBalanced)
}

func (s *viewState) serviceParamsKVFactor() float64 {
	st := &s.serviceParams
	family := s.serviceParamsEngineFamily(st.engine)
	userExtra, _ := splitExtraArgs(st.extraArgsText)
	return core.ExtraArgsKVFactor(family, composeStructuredExtraArgs(st, family, userExtra))
}

func renderVllmTuningFields(st *serviceParamsDrawerState, defOpt string) {
	t := tokens()
	markCustom := func(string) { st.tier = serviceParamsTierCustom }
	bindSignal(&st.vllmMemUtil, true, markCustom)
	bindSignal(&st.vllmTP, true, markCustom)
	bindSignal(&st.vllmKVDtype, true, markCustom)
	bindSignal(&st.vllmMaxSeqs, true, markCustom)
	vStack(t.Space.Rel.Tight, func() {
		segmentedField(tr("services.params.vllm_mem_label"), "", &st.vllmMemUtil, []design.NativeSelectOption[string]{
			{Value: "", Label: defOpt}, {Value: "0.85", Label: "85%"}, {Value: "0.90", Label: "90%"}, {Value: "0.95", Label: "95%"},
		})
		segmentedField(tr("services.params.vllm_tp_label"), "", &st.vllmTP, []design.NativeSelectOption[string]{
			{Value: "", Label: tr("services.params.vllm_tp_1")}, {Value: "2", Label: tr("services.params.vllm_tp_2")}, {Value: "4", Label: tr("services.params.vllm_tp_4")},
		})
		segmentedField(tr("services.params.kv_cache_label"), "", &st.vllmKVDtype, []design.NativeSelectOption[string]{
			{Value: "", Label: defOpt}, {Value: "fp8", Label: tr("services.params.kv_fp8")},
		})
		segmentedField(tr("common.max_concurrency"), "", &st.vllmMaxSeqs, []design.NativeSelectOption[string]{
			{Value: "", Label: defOpt}, {Value: "16", Label: "16"}, {Value: "64", Label: "64"}, {Value: "256", Label: "256"},
		})
	})
}

func applyLlamaOffloadChange(st *serviceParamsDrawerState, offloadMode string) {
	st.tier, st.gpuOffloadMode = serviceParamsTierCustom, offloadMode
	switch offloadMode {
	case gpuOffloadDefault:
		st.gpuLayersText = ""
	case gpuOffloadAll:
		st.gpuLayersText = "-1"
	case gpuOffloadCPU:
		st.gpuLayersText = "0"
	case gpuOffloadCustom:
		if st.gpuLayersText == "" || st.gpuLayersText == "-1" || st.gpuLayersText == "0" {
			st.gpuLayersText = "32"
		}
	}
}

func renderLlamaTuningFields(st *serviceParamsDrawerState, defOpt string) {
	t := tokens()
	offloadMode := gpuOffloadPresetFromText(st.gpuLayersText)
	if st.gpuOffloadMode == gpuOffloadCustom && offloadMode == gpuOffloadDefault {
		offloadMode = gpuOffloadCustom
	}
	st.gpuOffloadMode = offloadMode
	markCustomStr := func(string) { st.tier = serviceParamsTierCustom }
	bindSignal(&st.kvCacheType, true, markCustomStr)
	bindSignal(&st.parallelSlots, true, markCustomStr)
	bindSignal(&st.flashAttn, true, func(bool) { st.tier = serviceParamsTierCustom })
	bindSignal(&st.gpuOffloadMode, true, func(next string) { applyLlamaOffloadChange(st, next) })
	ui.Box().Style(style.Columns(style.Repeat(pick(compactLayout(), 1, 2), style.Fr(1))), style.Gap(t.Space.Rel.Tight)).Children(func() {
		selectField(tr("services.params.kv_cache_label"), "", &st.kvCacheType, []design.NativeSelectOption[string]{
			{Value: pick(st.kvCacheType == "f16", "f16", ""), Label: tr("services.params.kv_f16")},
			{Value: "q8_0", Label: tr("services.params.kv_q8")},
			{Value: "q4_0", Label: tr("services.params.kv_q4")},
		})
		selectField(tr("services.params.gpu_layers_label"), "", &st.gpuOffloadMode, []design.NativeSelectOption[string]{
			{Value: gpuOffloadDefault, Label: defOpt}, {Value: gpuOffloadAll, Label: tr("services.params.gpu_all")},
			{Value: gpuOffloadCPU, Label: tr("services.params.gpu_cpu")}, {Value: gpuOffloadCustom, Label: tr("services.params.gpu_custom")},
		})
		selectField(tr("common.max_concurrency"), "", &st.parallelSlots, []design.NativeSelectOption[string]{
			{Value: "", Label: tr("services.params.parallel_1")}, {Value: "2", Label: "2"}, {Value: "4", Label: tr("services.params.parallel_4")},
		})
	})
	labeledCheckboxRow(tr("common.flash_attn"), tr("services.params.flash_attn_desc"), &st.flashAttn)
	collapseReveal("service-params-gpu-custom", st.gpuOffloadMode == gpuOffloadCustom, t.Space.Rel.Atomic, func() {
		field(tr("services.params.gpu_custom_layers_label"), &st.gpuLayersText).Description(tr("services.params.gpu_layers_desc"))
	})
}

func renderOMLXTuningFields(st *serviceParamsDrawerState, defOpt string) {
	t := tokens()
	markCustomStr := func(string) { st.tier = serviceParamsTierCustom }
	bindSignal(&st.omlxMaxConc, true, markCustomStr)
	bindSignal(&st.omlxMemGuard, true, markCustomStr)
	bindSignal(&st.omlxHotCache, true, markCustomStr)
	bindSignal(&st.omlxSSDCache, true, markCustomStr)
	bindSignal(&st.omlxNoCache, true, func(bool) { st.tier = serviceParamsTierCustom })
	vStack(t.Space.Rel.Tight, func() {
		segmentedField(tr("common.max_concurrency"), "", &st.omlxMaxConc, []design.NativeSelectOption[string]{
			{Value: "", Label: defOpt}, {Value: "1", Label: "1"}, {Value: "4", Label: "4"}, {Value: "8", Label: "8"}, {Value: "16", Label: "16"},
		})
		segmentedField(tr("services.params.omlx_mem_guard_label"), "", &st.omlxMemGuard, []design.NativeSelectOption[string]{
			{Value: "", Label: defOpt},
			{Value: "safe", Label: tr("services.params.omlx_mem_guard_safe")},
			{Value: "balanced", Label: tr("services.params.omlx_mem_guard_balanced")},
			{Value: "aggressive", Label: tr("services.params.omlx_mem_guard_aggressive")},
		})
		segmentedField(tr("services.params.omlx_hot_cache_label"), "", &st.omlxHotCache, []design.NativeSelectOption[string]{
			{Value: "", Label: defOpt}, {Value: "2GB", Label: "2GB"}, {Value: "4GB", Label: "4GB"}, {Value: "8GB", Label: "8GB"}, {Value: "16GB", Label: "16GB"},
		})
		segmentedField(tr("services.params.omlx_ssd_cache_label"), "", &st.omlxSSDCache, []design.NativeSelectOption[string]{
			{Value: "", Label: defOpt}, {Value: "0", Label: tr("services.params.omlx_ssd_cache_off")}, {Value: "10GB", Label: "10GB"}, {Value: "20GB", Label: "20GB"}, {Value: "50GB", Label: "50GB"},
		})
		labeledCheckboxRow(tr("services.params.omlx_no_cache_label"), tr("services.params.omlx_no_cache_desc"), &st.omlxNoCache)
	})
}

func (s *viewState) renderServiceEngineTuningSection() {
	t, st := tokens(), &s.serviceParams
	family := s.serviceParamsEngineFamily(st.engine)
	collapseReveal("service-engine-tuning", !inferyard.IsStrataServerFamily(family) && family != "ninfer" && !(family == "mlx-lm" && st.formal), t.Space.Rel.Tight, func() {
		sectionTitleKey := "services.params.tuning.llama_title"
		switch family {
		case "vllm":
			sectionTitleKey = "services.params.tuning.vllm_title"
		case "mlx-lm":
			sectionTitleKey = "services.params.tuning.mlx_title"
		case "omlx":
			sectionTitleKey = "services.params.tuning.omlx_title"
		}
		ui.Column().Key("service-engine-tuning-card").Style(
			style.Width(style.Fill), style.Padding(t.Space.Inset.NestedX), style.Radius(t.Radius.Inset),
			style.Gap(t.Space.Rel.Tight), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle),
			sizeHeightTransition(),
		).Children(func() {
			balancedText(tr(sectionTitleKey)).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary))
			defOpt := tr("services.params.opt.engine_default")
			switch family {
			case "vllm":
				renderVllmTuningFields(st, defOpt)
			case "omlx":
				renderOMLXTuningFields(st, defOpt)
			case "mlx-lm":
				bindSignal(&st.mlxMaxTokens, true, func(string) { st.tier = serviceParamsTierCustom })
				segmentedField(tr("services.params.mlx_max_tokens_label"), "", &st.mlxMaxTokens, []design.NativeSelectOption[string]{
					{Value: "", Label: defOpt}, {Value: "4096", Label: "4K"}, {Value: "8192", Label: "8K"}, {Value: "16384", Label: "16K"},
				})
			default:
				renderLlamaTuningFields(st, defOpt)
			}
		})
	})
}

func (s *viewState) renderServiceCommandPreviewBox(modelAsset core.ModelAsset, hasModel bool, req core.StandaloneStartRequest) {
	t := tokens()
	cmdLine := s.buildServiceParamsCommandPreview(modelAsset, hasModel, req)
	sunkenColumn(t.Space.Inset.NestedY, t.Space.Inset.NestedY, t.Space.Rel.Atomic, func() {
		hRow(t.Space.Rel.Tight, func() {
			balancedText(tr("services.params.cmd_preview_label")).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary), style.Grow(1), style.MinWidth(0))
			iconButton(remixicon.Copy, tr("services.params.cmd_copy"), design.IconButtonCompact).
				OnClick(func() { s.copyUsageText(cmdLine) })
		})
		ui.ScrollView().Key("service-params-cmd-scroll").Style(
			style.Width(style.Fill), style.MinWidth(0), style.MinHeight(64), style.MaxHeight(104),
			style.Padding(0, scrollbarGutter, 0, 0), sizeHeightTransition(),
		).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.MinWidth(0)).Children(func() {
				ui.Text(cmdLine).Style(style.Font("monospace"), style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.MinWidth(0)).Selectable()
			})
		})
	}).Key("service-params-cmd-preview")
}
