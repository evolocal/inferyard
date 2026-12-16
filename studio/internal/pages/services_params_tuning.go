package pages

import (
	"cmp"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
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

func (s *viewState) availableStandaloneEngineOptions() []components.NativeSelectOption[string] {
	var opts []components.NativeSelectOption[string]
	for _, eng := range orderEnginesWithinTracks(s.activeRegistry().Engines) {
		if s.isStandaloneEngineUsable(eng) {
			opts = append(opts, components.NativeSelectOption[string]{Value: eng.Name, Label: eng.Name})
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

func (s *viewState) compatibleModelSelectOptions(engineName string) []components.NativeSelectOption[string] {
	models := s.compatibleModelsForStandaloneEngine(engineName)
	opts := make([]components.NativeSelectOption[string], 0, len(models))
	for _, m := range models {
		opts = append(opts, components.NativeSelectOption[string]{Value: m.Name, Label: modelLabel(m)})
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
	st.portText, st.lanAccess = "", false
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

func renderVllmTuningFields(c *ui.Context, st *serviceParamsDrawerState, defOpt string) {
	t := tokens(c)
	vStack(c, t.Space.Rel.Tight, func() {
		prevMem, prevTP, prevKV, prevSeq := st.vllmMemUtil, st.vllmTP, st.vllmKVDtype, st.vllmMaxSeqs
		segmentedField(c, tr(c, "services.params.vllm_mem_label"), "", &st.vllmMemUtil, []components.NativeSelectOption[string]{
			{Value: "", Label: defOpt}, {Value: "0.85", Label: "85%"}, {Value: "0.90", Label: "90%"}, {Value: "0.95", Label: "95%"},
		})
		segmentedField(c, tr(c, "services.params.vllm_tp_label"), "", &st.vllmTP, []components.NativeSelectOption[string]{
			{Value: "", Label: tr(c, "services.params.vllm_tp_1")}, {Value: "2", Label: tr(c, "services.params.vllm_tp_2")}, {Value: "4", Label: tr(c, "services.params.vllm_tp_4")},
		})
		segmentedField(c, tr(c, "services.params.kv_cache_label"), "", &st.vllmKVDtype, []components.NativeSelectOption[string]{
			{Value: "", Label: defOpt}, {Value: "fp8", Label: tr(c, "services.params.kv_fp8")},
		})
		segmentedField(c, tr(c, "common.max_concurrency"), "", &st.vllmMaxSeqs, []components.NativeSelectOption[string]{
			{Value: "", Label: defOpt}, {Value: "16", Label: "16"}, {Value: "64", Label: "64"}, {Value: "256", Label: "256"},
		})
		if st.vllmMemUtil != prevMem || st.vllmTP != prevTP || st.vllmKVDtype != prevKV || st.vllmMaxSeqs != prevSeq {
			st.tier = serviceParamsTierCustom
		}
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

func renderLlamaTuningFields(c *ui.Context, st *serviceParamsDrawerState, defOpt string) {
	t := tokens(c)
	prevOffload := gpuOffloadPresetFromText(st.gpuLayersText)
	if st.gpuOffloadMode == gpuOffloadCustom && prevOffload == gpuOffloadDefault {
		prevOffload = gpuOffloadCustom
	}
	offloadMode := prevOffload
	prevKV, prevPar, prevFA := st.kvCacheType, st.parallelSlots, st.flashAttn
	ui.Grid(c).Columns(pick(compactLayout(c), 1, 2)).Gap(t.Space.Rel.Tight).Children(func() {
		selectField(c, tr(c, "services.params.kv_cache_label"), "", &st.kvCacheType, []components.NativeSelectOption[string]{
			{Value: pick(st.kvCacheType == "f16", "f16", ""), Label: tr(c, "services.params.kv_f16")},
			{Value: "q8_0", Label: tr(c, "services.params.kv_q8")},
			{Value: "q4_0", Label: tr(c, "services.params.kv_q4")},
		})
		selectField(c, tr(c, "services.params.gpu_layers_label"), "", &offloadMode, []components.NativeSelectOption[string]{
			{Value: gpuOffloadDefault, Label: defOpt}, {Value: gpuOffloadAll, Label: tr(c, "services.params.gpu_all")},
			{Value: gpuOffloadCPU, Label: tr(c, "services.params.gpu_cpu")}, {Value: gpuOffloadCustom, Label: tr(c, "services.params.gpu_custom")},
		})
		selectField(c, tr(c, "common.max_concurrency"), "", &st.parallelSlots, []components.NativeSelectOption[string]{
			{Value: "", Label: tr(c, "services.params.parallel_1")}, {Value: "2", Label: "2"}, {Value: "4", Label: tr(c, "services.params.parallel_4")},
		})
	})
	labeledCheckboxRow(c, tr(c, "common.flash_attn"), tr(c, "services.params.flash_attn_desc"), &st.flashAttn)
	if st.kvCacheType != prevKV || st.parallelSlots != prevPar || st.flashAttn != prevFA {
		st.tier = serviceParamsTierCustom
	}
	if offloadMode != prevOffload {
		applyLlamaOffloadChange(st, offloadMode)
	}
	collapseReveal(c, "service-params-gpu-custom", offloadMode == gpuOffloadCustom, t.Space.Rel.Atomic, func() {
		field(c, tr(c, "services.params.gpu_custom_layers_label"), &st.gpuLayersText).Description(tr(c, "services.params.gpu_layers_desc"))
	})
}

func renderOMLXTuningFields(c *ui.Context, st *serviceParamsDrawerState, defOpt string) {
	t := tokens(c)
	vStack(c, t.Space.Rel.Tight, func() {
		prevConc, prevGuard, prevHot, prevSSD, prevNoCache := st.omlxMaxConc, st.omlxMemGuard, st.omlxHotCache, st.omlxSSDCache, st.omlxNoCache
		segmentedField(c, tr(c, "common.max_concurrency"), "", &st.omlxMaxConc, []components.NativeSelectOption[string]{
			{Value: "", Label: defOpt}, {Value: "1", Label: "1"}, {Value: "4", Label: "4"}, {Value: "8", Label: "8"}, {Value: "16", Label: "16"},
		})
		segmentedField(c, tr(c, "services.params.omlx_mem_guard_label"), "", &st.omlxMemGuard, []components.NativeSelectOption[string]{
			{Value: "", Label: defOpt},
			{Value: "safe", Label: tr(c, "services.params.omlx_mem_guard_safe")},
			{Value: "balanced", Label: tr(c, "services.params.omlx_mem_guard_balanced")},
			{Value: "aggressive", Label: tr(c, "services.params.omlx_mem_guard_aggressive")},
		})
		segmentedField(c, tr(c, "services.params.omlx_hot_cache_label"), "", &st.omlxHotCache, []components.NativeSelectOption[string]{
			{Value: "", Label: defOpt}, {Value: "2GB", Label: "2GB"}, {Value: "4GB", Label: "4GB"}, {Value: "8GB", Label: "8GB"}, {Value: "16GB", Label: "16GB"},
		})
		segmentedField(c, tr(c, "services.params.omlx_ssd_cache_label"), "", &st.omlxSSDCache, []components.NativeSelectOption[string]{
			{Value: "", Label: defOpt}, {Value: "0", Label: tr(c, "services.params.omlx_ssd_cache_off")}, {Value: "10GB", Label: "10GB"}, {Value: "20GB", Label: "20GB"}, {Value: "50GB", Label: "50GB"},
		})
		labeledCheckboxRow(c, tr(c, "services.params.omlx_no_cache_label"), tr(c, "services.params.omlx_no_cache_desc"), &st.omlxNoCache)
		if st.omlxMaxConc != prevConc || st.omlxMemGuard != prevGuard || st.omlxHotCache != prevHot || st.omlxSSDCache != prevSSD || st.omlxNoCache != prevNoCache {
			st.tier = serviceParamsTierCustom
		}
	})
}

func (s *viewState) renderServiceEngineTuningSection(c *ui.Context) {
	t, st := tokens(c), &s.serviceParams
	family := s.serviceParamsEngineFamily(st.engine)
	collapseReveal(c, "service-engine-tuning", !inferyard.IsStrataServerFamily(family) && family != "ninfer", t.Space.Rel.Tight, func() {
		sectionTitleKey := "services.params.tuning.llama_title"
		switch family {
		case "vllm":
			sectionTitleKey = "services.params.tuning.vllm_title"
		case "mlx-lm":
			sectionTitleKey = "services.params.tuning.mlx_title"
		case "omlx":
			sectionTitleKey = "services.params.tuning.omlx_title"
		}
		ui.Column(c.Key("service-engine-tuning-card")).FillWidth().
			Padding(t.Space.Inset.NestedX).Radius(t.Radius.Inset).Gap(t.Space.Rel.Tight).
			Border(1, t.Color.BorderSubtle).Transition(sizeHeightTransition(c)).Children(func() {
			balancedText(c, tr(c, sectionTitleKey)).Bold().FontSize(t.Type.Caption).TextColor(t.Color.FgPrimary)
			defOpt := tr(c, "services.params.opt.engine_default")
			switch family {
			case "vllm":
				renderVllmTuningFields(c, st, defOpt)
			case "omlx":
				renderOMLXTuningFields(c, st, defOpt)
			case "mlx-lm":
				prevTok := st.mlxMaxTokens
				segmentedField(c, tr(c, "services.params.mlx_max_tokens_label"), "", &st.mlxMaxTokens, []components.NativeSelectOption[string]{
					{Value: "", Label: defOpt}, {Value: "4096", Label: "4K"}, {Value: "8192", Label: "8K"}, {Value: "16384", Label: "16K"},
				})
				if st.mlxMaxTokens != prevTok {
					st.tier = serviceParamsTierCustom
				}
			default:
				renderLlamaTuningFields(c, st, defOpt)
			}
		})
	})
}

func (s *viewState) renderServiceCommandPreviewBox(c *ui.Context, modelAsset core.ModelAsset, hasModel bool, req core.StandaloneStartRequest) {
	t := tokens(c)
	cmdLine := s.buildServiceParamsCommandPreview(modelAsset, hasModel, req)
	sunkenColumn(c.Key("service-params-cmd-preview"), t.Space.Inset.NestedY, t.Space.Inset.NestedY, t.Space.Rel.Atomic, func() {
		hRow(c, t.Space.Rel.Tight, func() {
			balancedText(c, tr(c, "services.params.cmd_preview_label")).Bold().FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary).Grow(1).MinWidth(0)
			iconButton(c, remixicon.Copy, tr(c, "services.params.cmd_copy"), components.IconButtonCompact).
				OnClick(func() { s.copyUsageText(c, cmdLine) })
		})
		ui.Scroll(c.Key("service-params-cmd-scroll")).FillWidth().MinWidth(0).MinHeight(64).MaxHeight(104).
			Padding(0, scrollbarGutter, 0, 0).Transition(sizeHeightTransition(c)).Children(func() {
			ui.Column(c).FillWidth().MinWidth(0).Children(func() {
				ui.Text(c, cmdLine).Font("monospace").FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(t.Color.FgPrimary).MinWidth(0).Selectable()
			})
		})
	})
}
