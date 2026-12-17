package core

import (
	"cmp"
	"slices"
	"strings"
)

const (
	SweepMaxItems                                  = 24
	SweepDefaultComboContext                       = 8192
	SweepMLXMaxContextSize           int64         = 32768
	SweepAxisContextSize             RunParamField = "context_size"
	SweepItemPending                               = "pending"
	SweepItemExcluded                              = "excluded"
	SweepExcludeInvalidCombo                       = "invalid_combo"
	SweepExcludeIncompatible                       = "format_incompatible"
	SweepExcludeContextLimit                       = "context_exceeds_model"
	SweepExcludeMemoryExceeded                     = "memory_exceeded"
	SweepExcludePlatform                           = "engine_platform_unsupported"
	SweepExcludeUBatchExceedsBatch                 = "ubatch_exceeds_batch"
	SweepExcludeMLXContextLimit                    = "mlx_context_limit"
	SweepExcludeMLXKVRequiresBits                  = "mlx_kv_requires_bits"
	SweepExcludeMLXKVMaxConflict                   = "mlx_kv_max_conflict"
)

type SweepAxis struct {
	Field  RunParamField `json:"field"`
	Values []string      `json:"values"`
}

type SweepPlanRequest struct {
	Base StandaloneStartRequest `json:"base"`
	Axes []SweepAxis            `json:"axes"`
}

type SweepPlanItem struct {
	Index       int                      `json:"index"`
	Family      string                   `json:"family,omitempty"`
	Values      map[RunParamField]string `json:"values"`
	Params      RunParams                `json:"params"`
	Request     StandaloneStartRequest   `json:"request"`
	Status      string                   `json:"status"`
	Reason      string                   `json:"reason,omitempty"`
	EstimatedGB *float64                 `json:"estimated_gb,omitempty"`
	AvailableGB *float64                 `json:"available_gb,omitempty"`
}

type SweepPlan struct {
	Family string          `json:"family"`
	Items  []SweepPlanItem `json:"items"`
}

type SweepComboRequest struct {
	Engines     []string          `json:"engines"`
	Models      []string          `json:"models"`
	ContextSize int64             `json:"context_size,omitempty"`
	PromoteK    int               `json:"promote_k,omitempty"`
	Round2Axes  []SweepFamilyAxes `json:"round2_axes,omitempty"`
}

type SweepComboPlan struct {
	Items     []SweepPlanItem `json:"items"`
	Round2Max int             `json:"round2_max"`
}

func BuildSweepItems(family string, base StandaloneStartRequest, axes []SweepAxis, contextLimit *int64) ([]SweepPlanItem, *ApiError) {
	if apiErr := validateStandaloneStartRequest(base); apiErr != nil {
		return nil, apiErr
	}
	if HasForbiddenStandaloneExtraArgs(base.ExtraArgs) {
		return nil, Err("invalid_input")
	}
	total, apiErr := validateSweepAxes(family, axes)
	if apiErr != nil {
		return nil, apiErr
	}
	base.PresetName, base.Port, base.LANAccess, base.Formal = "", 0, false, family == "mlx-lm"
	base.ExtraArgs, _ = sanitizeExtraArgs(base.ExtraArgs)
	baseParams := ParseRunParams(family, base)
	var changed []RunParamField
	for _, axis := range axes {
		if axis.Field != SweepAxisContextSize {
			changed = append(changed, axis.Field)
		}
	}
	items := make([]SweepPlanItem, 0, total)
	for i := range total {
		values, p, rest := map[RunParamField]string{}, baseParams, i
		for a := len(axes) - 1; a >= 0; a-- {
			v := axes[a].Values[rest%len(axes[a].Values)]
			rest /= len(axes[a].Values)
			values[axes[a].Field] = v
			setSweepValue(&p, axes[a].Field, v)
		}
		p = p.DropShadowedFlags(family, changed...)
		if isLlamaFamily(family) {
			syncLeftoverGPULayers(&p)
		}
		item := SweepPlanItem{Index: i, Values: values, Params: p, Request: p.Apply(family, base), Status: SweepItemPending}
		if apiErr := validateStandaloneStartRequest(item.Request); apiErr != nil {
			return nil, apiErr
		}
		if reason := sweepItemExcludeReason(family, p, item.Request.ExtraArgs, contextLimit); reason != "" {
			item.Status, item.Reason = SweepItemExcluded, reason
		}
		items = append(items, item)
	}
	return items, nil
}

func (s *Service) PlanSweep(req SweepPlanRequest) (SweepPlan, *ApiError) {
	return s.PlanSweepOn(LocalNodeID, req)
}

func (s *Service) PlanSweepOn(nodeID string, req SweepPlanRequest) (SweepPlan, *ApiError) {
	src, apiErr := s.sweepPlanSourceFor(nodeID)
	if apiErr != nil {
		return SweepPlan{}, apiErr
	}
	engine, ok := src.engine(req.Base.Engine)
	if !ok {
		return SweepPlan{}, Err("not_found")
	}
	model, ok := src.model(req.Base.Model)
	if !ok {
		return SweepPlan{}, Err("not_found")
	}
	items, apiErr := BuildSweepItems(engine.Family, req.Base, req.Axes, model.ContextLength)
	if apiErr != nil {
		return SweepPlan{}, apiErr
	}
	if !CompatibleStandaloneEngine(model, engine) {
		for i := range items {
			if items[i].Status == SweepItemPending {
				items[i].Status, items[i].Reason = SweepItemExcluded, SweepExcludeIncompatible
			}
		}
	}
	excludeUnrunnable(items, src.platform, func(SweepPlanItem) string { return engine.Family })
	excludeOverBudget(items, src.budget)
	return SweepPlan{Family: engine.Family, Items: items}, nil
}

func excludeOverBudget(items []SweepPlanItem, budgetFor func(StandaloneStartRequest) ServiceMemoryBudget) {
	for i := range items {
		if items[i].Status != SweepItemPending {
			continue
		}
		budget := budgetFor(items[i].Request)
		if !budget.Known {
			continue
		}
		est, avail := budget.EstimatedGB, budget.AvailableGB
		items[i].EstimatedGB, items[i].AvailableGB = &est, &avail
		if est > avail+1e-6 {
			items[i].Status, items[i].Reason = SweepItemExcluded, SweepExcludeMemoryExceeded
		}
	}
}

func findRegistryEntry(entries []registryEntry, name string) (registryEntry, bool) {
	if name == "" {
		return registryEntry{}, false
	}
	for _, e := range entries {
		if e.model.Name == name || e.engine.Name == name {
			return e, true
		}
	}
	return registryEntry{}, false
}

func uniqueNames(names []string) bool {
	seen := map[string]bool{}
	for _, n := range names {
		if strings.TrimSpace(n) == "" || seen[n] {
			return false
		}
		seen[n] = true
	}
	return len(names) > 0
}

func NormalizeSweepComboRequest(req SweepComboRequest) (SweepComboRequest, *ApiError) {
	req = clone(req)
	if !uniqueNames(req.Engines) || !uniqueNames(req.Models) || req.ContextSize < 0 || req.PromoteK < 0 || req.PromoteK > SweepMaxItems {
		return req, Err("invalid_input")
	}
	if len(req.Engines)*len(req.Models) > SweepMaxItems {
		return req, Err("sweep_too_large")
	}
	req.ContextSize = cmp.Or(req.ContextSize, SweepDefaultComboContext)
	req.PromoteK = cmp.Or(req.PromoteK, SweepDefaultPromoteK)
	seen := map[string]bool{}
	for _, fa := range req.Round2Axes {
		if seen[fa.Family] {
			return req, Err("invalid_input")
		}
		seen[fa.Family] = true
		if _, apiErr := validateSweepAxes(fa.Family, fa.Axes); apiErr != nil {
			return req, apiErr
		}
	}
	return req, nil
}

func sweepGridSize(axes []SweepAxis) int {
	if len(axes) == 0 {
		return 0
	}
	n := 1
	for _, a := range axes {
		n *= len(a.Values)
	}
	return n
}

func BuildSweepCombos(req SweepComboRequest, engines []EngineAsset, models []ModelAsset) SweepComboPlan {
	items := make([]SweepPlanItem, 0, len(engines)*len(models))
	for _, eng := range engines {
		for _, m := range models {
			ctx := req.ContextSize
			if m.ContextLength != nil && *m.ContextLength > 0 {
				ctx = min(ctx, *m.ContextLength)
			}
			fam := cmp.Or(eng.Family, "llama-cpp")
			it := SweepPlanItem{Index: len(items), Family: fam, Status: SweepItemPending,
				Request: StandaloneStartRequest{Model: m.Name, Engine: eng.Name, ContextSize: ctx, Formal: fam == "mlx-lm"}}
			if !CompatibleStandaloneEngine(m, eng) {
				it.Status, it.Reason = SweepItemExcluded, SweepExcludeIncompatible
			} else if fam == "mlx-lm" && ctx > SweepMLXMaxContextSize {
				it.Status, it.Reason = SweepItemExcluded, SweepExcludeMLXContextLimit
			}
			items = append(items, it)
		}
	}
	return SweepComboPlan{Items: items}
}

func FinishSweepComboPlan(req SweepComboRequest, plan *SweepComboPlan) *ApiError {
	var sizes []int
	c := SweepCombo{Round2Axes: req.Round2Axes}
	for _, it := range plan.Items {
		if it.Status == SweepItemPending {
			sizes = append(sizes, sweepGridSize(c.round2Axes(it.Family)))
		}
	}
	slices.SortFunc(sizes, func(a, b int) int { return b - a })
	plan.Round2Max = 0
	for _, n := range sizes[:min(req.PromoteK, len(sizes))] {
		plan.Round2Max += n
	}
	if len(sizes) == 0 {
		return Err("sweep_nothing_to_run")
	}
	if plan.Round2Max > SweepMaxItems {
		return Err("sweep_too_large")
	}
	return nil
}

func (s *Service) PlanSweepCombosOn(nodeID string, req SweepComboRequest) (SweepComboPlan, *ApiError) {
	req, apiErr := NormalizeSweepComboRequest(req)
	if apiErr != nil {
		return SweepComboPlan{}, apiErr
	}
	src, apiErr := s.sweepPlanSourceFor(nodeID)
	if apiErr != nil {
		return SweepComboPlan{}, apiErr
	}
	engines := make([]EngineAsset, 0, len(req.Engines))
	for _, name := range req.Engines {
		e, ok := src.engine(name)
		if !ok {
			return SweepComboPlan{}, Err("not_found")
		}
		engines = append(engines, e)
	}
	models := make([]ModelAsset, 0, len(req.Models))
	for _, name := range req.Models {
		m, ok := src.model(name)
		if !ok {
			return SweepComboPlan{}, Err("not_found")
		}
		models = append(models, m)
	}
	plan := BuildSweepCombos(req, engines, models)
	excludeUnrunnable(plan.Items, src.platform, func(it SweepPlanItem) string { return it.Family })
	excludeOverBudget(plan.Items, src.budget)
	return plan, FinishSweepComboPlan(req, &plan)
}
