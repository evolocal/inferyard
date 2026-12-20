package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"inferyard/internal/analysis"
	"inferyard/internal/catalog"
	"inferyard/internal/store"
	"inferyard/internal/tuning"
	"log"
	"math"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	sweepSchemaVersion                 = 1
	SweepBundle                        = "zh-core"
	SweepSmokeBundle                   = "zh-smoke"
	SweepDefaultSpeedFloorTPS          = catalog.DefaultSpeedFloorTPS
	SweepDefaultSmokeMinPassRate       = 0.75
	SweepTieQuestions                  = catalog.TieQuestions
	SweepDefaultPromoteK               = 3
	SweepMaxItems                      = 24
	SweepDefaultComboContext           = 8192
	SweepMLXMaxContextSize       int64 = 32768
	sweepComboRound                    = 1
	sweepParamRound                    = 2
	sweepNearestCount                  = 3
	sweepStopTimeout                   = 60 * time.Second
	sweepShutdownStopTimeout           = 6 * time.Second
	sweepHardwareTimeout               = 2 * time.Minute
	sweepRecentDeviceMaxAge            = 10 * time.Second
	remoteSweepPoll                    = 500 * time.Millisecond
	remoteSweepListGrace               = 30 * time.Second
	remoteSweepReportGrace             = 60 * time.Second

	SweepAxisContextSize RunParamField = "context_size"

	SweepStateRunning     = "running"
	SweepStateInterrupted = "interrupted"
	SweepStateCompleted   = "completed"
	SweepStateCancelled   = "cancelled"
	SweepItemPending      = "pending"
	SweepItemExcluded     = "excluded"
	SweepItemRunning      = "running"
	SweepItemDone         = "done"
	SweepItemFailed       = "failed"
	SweepItemSkipped      = "skipped"
	SweepItemSmokeBlocked = "smoke_blocked"
	SweepModeCombo        = "combo"

	SweepExcludeInvalidCombo       = "invalid_combo"
	SweepExcludeIncompatible       = "format_incompatible"
	SweepExcludeContextLimit       = "context_exceeds_model"
	SweepExcludeMemoryExceeded     = "memory_exceeded"
	SweepExcludePlatform           = "engine_platform_unsupported"
	SweepExcludeUBatchExceedsBatch = "ubatch_exceeds_batch"
	SweepExcludeMLXContextLimit    = "mlx_context_limit"
	SweepExcludeMLXKVRequiresBits  = "mlx_kv_requires_bits"
	SweepExcludeMLXKVMaxConflict   = "mlx_kv_max_conflict"

	SweepSmokeReasonRunFailed      = "smoke_run_failed"
	SweepSmokeReasonQualityMissing = "smoke_quality_missing"
	SweepSmokeReasonBelowThreshold = "smoke_below_threshold"

	SweepReasonOnlyQualified     = "only_qualified"
	SweepReasonBestQuality       = "best_quality"
	SweepReasonTieFaster         = "tie_faster"
	SweepReasonTieLowerMemory    = "tie_lower_memory"
	SweepReasonTieWithinNoise    = "tie_within_noise"
	SweepReasonLosslessPreferred = "lossless_preferred"

	SweepSpeedDecode = CompareSpeedDecode
	SweepSpeedOutput = CompareSpeedOutput
)

type SweepAxis struct {
	Field  RunParamField `json:"field"`
	Values []string      `json:"values"`
}
type SweepFamilyAxes struct {
	Family string      `json:"family"`
	Axes   []SweepAxis `json:"axes"`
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
type SweepHardware struct {
	Hardware       json.RawMessage   `json:"hardware"`
	CapturedAt     string            `json:"captured_at"`
	OS             string            `json:"os"`
	Arch           string            `json:"arch"`
	EngineVersion  string            `json:"engine_version,omitempty"`
	EngineVersions map[string]string `json:"engine_versions,omitempty"`
}
type SweepRecommendation struct {
	Index       *int   `json:"index,omitempty"`
	Reason      string `json:"reason,omitempty"`
	Nearest     []int  `json:"nearest,omitempty"`
	SpeedMetric string `json:"speed_metric,omitempty"`
	Lossy       bool   `json:"lossy,omitempty"`
}
type SweepRanking struct {
	Qualified  []int `json:"qualified"`
	BelowFloor []int `json:"below_floor"`
	Unranked   []int `json:"unranked"`
}
type SweepItem struct {
	SweepPlanItem
	Command              []string              `json:"command,omitempty"`
	Round                int                   `json:"round"`
	Parent               *int                  `json:"parent,omitempty"`
	ServiceID            string                `json:"service_id,omitempty"`
	TaskID               string                `json:"task_id,omitempty"`
	RunID                string                `json:"run_id,omitempty"`
	RunPath              string                `json:"run_path,omitempty"`
	PriorTaskIDs         []string              `json:"prior_task_ids,omitempty"`
	PriorRunIDs          []string              `json:"prior_run_ids,omitempty"`
	PriorRunPaths        []string              `json:"prior_run_paths,omitempty"`
	ReportPath           string                `json:"report_path,omitempty"`
	Metrics              *ReportCompareMetrics `json:"metrics,omitempty"`
	SmokeTaskID          string                `json:"smoke_task_id,omitempty"`
	SmokeRunID           string                `json:"smoke_run_id,omitempty"`
	SmokeRunPath         string                `json:"smoke_run_path,omitempty"`
	SmokeReportPath      string                `json:"smoke_report_path,omitempty"`
	SmokeMetrics         *ReportCompareMetrics `json:"smoke_metrics,omitempty"`
	SmokePassed          bool                  `json:"smoke_passed,omitempty"`
	SmokeReason          string                `json:"smoke_reason,omitempty"`
	Exclusivity          string                `json:"exclusivity,omitempty"`
	Lossy                bool                  `json:"lossy,omitempty"`
	LossyReasons         []string              `json:"lossy_reasons,omitempty"`
	ParamMismatchCount   int                   `json:"param_mismatch_count,omitempty"`
	ParamUnverifiedCount int                   `json:"param_unverified_count,omitempty"`
	NoiseStatus          string                `json:"noise_status,omitempty"`
	NoiseReasons         []string              `json:"noise_reasons,omitempty"`
	PairedFlips          *tuning.PairedFlips   `json:"paired_flips,omitempty"`
	Error                *ApiError             `json:"error,omitempty"`
	LogTail              []string              `json:"log_tail,omitempty"`
	StartedAt            string                `json:"started_at,omitempty"`
	FinishedAt           string                `json:"finished_at,omitempty"`
}
type SweepCombo struct {
	Engines             []string          `json:"engines"`
	Models              []string          `json:"models"`
	ContextSize         int64             `json:"context_size"`
	PromoteK            int               `json:"promote_k"`
	TieQuestions        int               `json:"tie_questions"`
	Round2Axes          []SweepFamilyAxes `json:"round2_axes,omitempty"`
	Promoted            []int             `json:"promoted,omitempty"`
	PromotedAt          string            `json:"promoted_at,omitempty"`
	PromotedSpeedMetric string            `json:"promoted_speed_metric,omitempty"`
}
type SweepRecord struct {
	SchemaVersion    int                    `json:"schema_version"`
	ID               string                 `json:"id"`
	NodeID           string                 `json:"node_id"`
	State            string                 `json:"state"`
	CreatedAt        string                 `json:"created_at"`
	UpdatedAt        string                 `json:"updated_at"`
	Family           string                 `json:"family"`
	Base             StandaloneStartRequest `json:"base"`
	Axes             []SweepAxis            `json:"axes"`
	Bundle           string                 `json:"bundle"`
	ReasoningMode    string                 `json:"reasoning_mode,omitempty"`
	SpeedFloorTPS    float64                `json:"speed_floor_tps"`
	SmokeEnabled     bool                   `json:"smoke_enabled,omitempty"`
	SmokeMinPassRate float64                `json:"smoke_min_pass_rate,omitempty"`
	Hardware         SweepHardware          `json:"hardware"`
	Items            []SweepItem            `json:"items"`
	Mode             string                 `json:"mode,omitempty"`
	Combo            *SweepCombo            `json:"combo,omitempty"`
	Recommendation   *SweepRecommendation   `json:"recommendation,omitempty"`
}
type SweepStartRequest struct {
	Base                  StandaloneStartRequest `json:"base"`
	Axes                  []SweepAxis            `json:"axes"`
	Combo                 *SweepComboRequest     `json:"combo,omitempty"`
	NodeID                string                 `json:"node_id,omitempty"`
	ReasoningMode         string                 `json:"reasoning_mode,omitempty"`
	SpeedFloorTPS         float64                `json:"speed_floor_tps"`
	SmokeEnabled          bool                   `json:"smoke_enabled,omitempty"`
	SmokeMinPassRate      float64                `json:"smoke_min_pass_rate,omitempty"`
	StopRunningServices   bool                   `json:"stop_running_services"`
	ConfirmedStopServices []string               `json:"confirmed_stop_services,omitempty"`
}

func (rec SweepRecord) IsCombo() bool { return rec.Mode == SweepModeCombo && rec.Combo != nil }
func (rec SweepRecord) CanRecommend() bool {
	return rec.ReasoningMode == catalog.RecommendationReasoningMode
}
func (rec SweepRecord) awaitingPromotion() bool {
	return rec.IsCombo() && rec.CanRecommend() && rec.Combo.PromotedAt == ""
}
func (rec SweepRecord) ItemByIndex(idx int) (SweepItem, bool) {
	if i := slices.IndexFunc(rec.Items, func(it SweepItem) bool { return it.Index == idx }); i >= 0 {
		return rec.Items[i], true
	}
	return SweepItem{}, false
}
func (c *SweepCombo) round2Axes(family string) []SweepAxis {
	if i := slices.IndexFunc(c.Round2Axes, func(fa SweepFamilyAxes) bool { return fa.Family == family }); i >= 0 {
		return c.Round2Axes[i].Axes
	}
	return nil
}

// --- Axes, Validation & Planning ---

func SweepAxesForFamily(family string) []RunParamField {
	switch {
	case isLlamaFamily(family):
		return []RunParamField{SweepAxisContextSize, RunParamGPULayers, RunParamThreads, RunParamFlashAttn, RunParamKVCacheType, RunParamBatchSize, RunParamUBatchSize, RunParamSpecDraftMax}
	case family == "vllm":
		return []RunParamField{SweepAxisContextSize, RunParamGPUMemoryUtil, RunParamKVCacheDtype}
	case family == "mlx-lm":
		return []RunParamField{SweepAxisContextSize, RunParamMLXKVBits, RunParamMLXKVGroupSize, RunParamMLXQuantizedKVStart, RunParamMLXPrefillStepSize, RunParamMLXMaxKVSize}
	case family == "omlx":
		return []RunParamField{SweepAxisContextSize, RunParamOMLXMaxConc, RunParamOMLXMemGuard}
	}
	return nil
}

func SweepValueKey(field RunParamField, v string) string {
	if field == RunParamGPUMemoryUtil {
		f, _ := strconv.ParseFloat(v, 64)
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		return strconv.FormatInt(n, 10)
	}
	return v
}

func ValidSweepValue(field RunParamField, v string) bool {
	intRange := func(lo, hi int) bool { n, err := strconv.Atoi(v); return err == nil && n >= lo && n <= hi }
	switch field {
	case SweepAxisContextSize:
		n, err := strconv.ParseInt(v, 10, 64)
		return err == nil && n > 0
	case RunParamGPULayers:
		return intRange(-1, math.MaxInt)
	case RunParamThreads, RunParamBatchSize, RunParamUBatchSize, RunParamSpecDraftMax, RunParamMLXKVGroupSize, RunParamMLXPrefillStepSize, RunParamMLXMaxKVSize:
		return intRange(1, math.MaxInt)
	case RunParamMLXQuantizedKVStart:
		return intRange(0, math.MaxInt)
	case RunParamOMLXMaxConc:
		return intRange(1, 128)
	case RunParamFlashAttn:
		return v == "on" || v == "off"
	case RunParamKVCacheType:
		return v == "f16" || v == "q8_0" || v == "q4_0"
	case RunParamGPUMemoryUtil:
		f, err := strconv.ParseFloat(v, 64)
		return v != "" && strings.TrimSpace(v) == v && !strings.ContainsFunc(v, func(r rune) bool { return !strings.ContainsRune("0123456789.+-eE", r) }) &&
			err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && f > 0 && f <= 1
	case RunParamKVCacheDtype:
		return v == "auto" || catalog.IsFP8CacheDtype(v)
	case RunParamMLXKVBits:
		return v == "off" || v == "8" || v == "4"
	case RunParamOMLXMemGuard:
		return v == "safe" || v == "balanced" || v == "aggressive"
	}
	return false
}

func validateSweepAxes(family string, axes []SweepAxis) (int, *ApiError) {
	allowed := SweepAxesForFamily(family)
	if len(allowed) == 0 {
		return 0, Err("sweep_engine_unsupported")
	}
	if len(axes) == 0 {
		return 0, Err("invalid_input")
	}
	total, seen := 1, map[RunParamField]bool{}
	for _, axis := range axes {
		if !slices.Contains(allowed, axis.Field) || seen[axis.Field] || len(axis.Values) == 0 {
			return 0, Err("invalid_input")
		}
		seen[axis.Field] = true
		uniq := map[string]bool{}
		for _, v := range axis.Values {
			key := SweepValueKey(axis.Field, v)
			if !ValidSweepValue(axis.Field, v) || uniq[key] {
				return 0, Err("invalid_input")
			}
			uniq[key] = true
		}
		if total *= len(axis.Values); total > SweepMaxItems {
			return 0, Err("sweep_too_large")
		}
	}
	return total, nil
}

func setSweepValue(p *RunParams, field RunParamField, v string) {
	switch field {
	case SweepAxisContextSize:
		p.ContextSize, _ = strconv.ParseInt(v, 10, 64)
	case RunParamGPULayers:
		n, _ := strconv.Atoi(v)
		p.GPULayers = &n
	case RunParamThreads:
		n, _ := strconv.Atoi(v)
		p.Threads = &n
	case RunParamMLXKVBits:
		p.MLXKVBits = pickStr(v == "off", "", v)
	default:
		if dst := map[RunParamField]*string{
			RunParamFlashAttn: &p.FlashAttn, RunParamKVCacheType: &p.KVCacheType, RunParamBatchSize: &p.BatchSize,
			RunParamUBatchSize: &p.UBatchSize, RunParamSpecDraftMax: &p.SpecDraftMax, RunParamGPUMemoryUtil: &p.GPUMemoryUtil,
			RunParamKVCacheDtype: &p.KVCacheDtype, RunParamMLXKVGroupSize: &p.MLXKVGroupSize, RunParamMLXQuantizedKVStart: &p.MLXQuantizedKVStart,
			RunParamMLXPrefillStepSize: &p.MLXPrefillStepSize, RunParamMLXMaxKVSize: &p.MLXMaxKVSize, RunParamOMLXMaxConc: &p.OMLXMaxConc, RunParamOMLXMemGuard: &p.OMLXMemGuard,
		}[field]; dst != nil {
			*dst = v
		}
	}
}

func lastFlagValue(args []string, spec runParamSpec) (string, bool) {
	return effectiveRunParamValue(collectRunParamSpans(args, []runParamSpec{spec})[spec.key])
}

func BuildSweepItems(family string, base StandaloneStartRequest, axes []SweepAxis, contextLimit *int64) ([]SweepPlanItem, *ApiError) {
	if err := validateStandaloneStartRequest(base); err != nil {
		return nil, err
	}
	if HasForbiddenStandaloneExtraArgs(base.ExtraArgs) {
		return nil, Err("invalid_input")
	}
	total, err := validateSweepAxes(family, axes)
	if err != nil {
		return nil, err
	}
	base.PresetName, base.Port, base.LANAccess, base.Formal = "", 0, false, family == "mlx-lm"
	base.ExtraArgs, _ = SanitizeExtraArgs(base.ExtraArgs)
	baseParams := ParseRunParams(family, base)
	var changed []RunParamField
	for _, a := range axes {
		if a.Field != SweepAxisContextSize {
			changed = append(changed, a.Field)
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
			spans := collectRunParamSpans(p.ExtraArgs, []runParamSpec{gpuLayerSpec})[gpuLayerSpec.key]
			for j := len(spans) - 1; j >= 0; j-- {
				if spans[j].valid {
					if n, err := strconv.Atoi(spans[j].val); err == nil && n >= -1 {
						p.GPULayers = &n
					} else {
						p.GPULayers = nil
					}
					break
				}
			}
		}
		item := SweepPlanItem{Index: i, Values: values, Params: p, Request: p.Apply(family, base), Status: SweepItemPending}
		if err := validateStandaloneStartRequest(item.Request); err != nil {
			return nil, err
		}
		var reason string
		switch {
		case isLlamaFamily(family):
			cv, _ := lastFlagValue(item.Request.ExtraArgs, cacheVSpec)
			fl, _ := lastFlagValue(item.Request.ExtraArgs, flashAttnSpec)
			if cv != "" && cv != "f32" && cv != "f16" && cv != "bf16" && fl == "off" {
				reason = SweepExcludeInvalidCombo
			} else if bR, ok1 := lastFlagValue(item.Request.ExtraArgs, batchSizeSpec); ok1 {
				if uR, ok2 := lastFlagValue(item.Request.ExtraArgs, ubatchSizeSpec); ok2 {
					b, eb := strconv.Atoi(bR)
					u, eu := strconv.Atoi(uR)
					if eb == nil && eu == nil && b > 0 && u > b {
						reason = SweepExcludeUBatchExceedsBatch
					}
				}
			}
		case family == "mlx-lm":
			_, hasBits := lastFlagValue(item.Request.ExtraArgs, mlxKVBitsSpec)
			_, hasGrp := lastFlagValue(item.Request.ExtraArgs, mlxKVGroupSizeSpec)
			_, hasStart := lastFlagValue(item.Request.ExtraArgs, mlxQuantizedKVStartSpec)
			_, hasMax := lastFlagValue(item.Request.ExtraArgs, mlxMaxKVSizeSpec)
			if (hasGrp || hasStart) && !hasBits {
				reason = SweepExcludeMLXKVRequiresBits
			} else if hasBits && hasMax {
				reason = SweepExcludeMLXKVMaxConflict
			}
		}
		if reason == "" {
			if contextLimit != nil && *contextLimit > 0 && p.ContextSize > *contextLimit {
				reason = SweepExcludeContextLimit
			} else if family == "mlx-lm" && p.ContextSize > SweepMLXMaxContextSize {
				reason = SweepExcludeMLXContextLimit
			}
		}
		if reason != "" {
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
	src, err := s.sweepPlanSourceFor(nodeID)
	if err != nil {
		return SweepPlan{}, err
	}
	eng, ok1 := src.engine(req.Base.Engine)
	mod, ok2 := src.model(req.Base.Model)
	if !ok1 || !ok2 {
		return SweepPlan{}, Err("not_found")
	}
	items, err := BuildSweepItems(eng.Family, req.Base, req.Axes, mod.ContextLength)
	if err != nil {
		return SweepPlan{}, err
	}
	if !CompatibleStandaloneEngine(mod, eng) {
		for i := range items {
			if items[i].Status == SweepItemPending {
				items[i].Status, items[i].Reason = SweepItemExcluded, SweepExcludeIncompatible
			}
		}
	}
	excludeSweepItems(items, src.platform, func(SweepPlanItem) string { return eng.Family }, src.budget)
	return SweepPlan{Family: eng.Family, Items: items}, nil
}

func excludeSweepItems(items []SweepPlanItem, platform string, famOf func(SweepPlanItem) string, budgetFor func(StandaloneStartRequest) ServiceMemoryBudget) {
	for i := range items {
		if items[i].Status != SweepItemPending {
			continue
		}
		fam := cmp.Or(famOf(items[i]), "llama-cpp")
		runnable := platform == "" || platform == "darwin/arm64" ||
			((fam == "llama-cpp" || fam == "polystrata") && (platform == "linux/amd64" || platform == "windows/amd64")) ||
			(fam == "vllm" && platform == "linux/amd64")
		if !runnable {
			items[i].Status, items[i].Reason = SweepItemExcluded, SweepExcludePlatform
			continue
		}
		if b := budgetFor(items[i].Request); b.Known {
			est, avail := b.EstimatedGB, b.AvailableGB
			items[i].EstimatedGB, items[i].AvailableGB = &est, &avail
			if est > avail+1e-6 {
				items[i].Status, items[i].Reason = SweepItemExcluded, SweepExcludeMemoryExceeded
			}
		}
	}
}

func NormalizeSweepComboRequest(req SweepComboRequest) (SweepComboRequest, *ApiError) {
	req = clone(req)
	uniq := func(names []string) bool {
		seen := map[string]bool{}
		for _, n := range names {
			if strings.TrimSpace(n) == "" || seen[n] {
				return false
			}
			seen[n] = true
		}
		return len(names) > 0
	}
	if !uniq(req.Engines) || !uniq(req.Models) || req.ContextSize < 0 || req.PromoteK < 0 || req.PromoteK > SweepMaxItems {
		return req, Err("invalid_input")
	}
	if len(req.Engines)*len(req.Models) > SweepMaxItems {
		return req, Err("sweep_too_large")
	}
	req.ContextSize, req.PromoteK = cmp.Or(req.ContextSize, SweepDefaultComboContext), cmp.Or(req.PromoteK, SweepDefaultPromoteK)
	seen := map[string]bool{}
	for _, fa := range req.Round2Axes {
		if seen[fa.Family] {
			return req, Err("invalid_input")
		}
		seen[fa.Family] = true
		if _, err := validateSweepAxes(fa.Family, fa.Axes); err != nil {
			return req, err
		}
	}
	return req, nil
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
			it := SweepPlanItem{Index: len(items), Family: fam, Status: SweepItemPending, Request: StandaloneStartRequest{Model: m.Name, Engine: eng.Name, ContextSize: ctx, Formal: fam == "mlx-lm"}}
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
			n := 0
			if axes := c.round2Axes(it.Family); len(axes) > 0 {
				n = 1
				for _, a := range axes {
					n *= len(a.Values)
				}
			}
			sizes = append(sizes, n)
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
	req, err := NormalizeSweepComboRequest(req)
	if err != nil {
		return SweepComboPlan{}, err
	}
	src, err := s.sweepPlanSourceFor(nodeID)
	if err != nil {
		return SweepComboPlan{}, err
	}
	engines, models := make([]EngineAsset, 0, len(req.Engines)), make([]ModelAsset, 0, len(req.Models))
	for _, n := range req.Engines {
		e, ok := src.engine(n)
		if !ok {
			return SweepComboPlan{}, Err("not_found")
		}
		engines = append(engines, e)
	}
	for _, n := range req.Models {
		m, ok := src.model(n)
		if !ok {
			return SweepComboPlan{}, Err("not_found")
		}
		models = append(models, m)
	}
	plan := BuildSweepCombos(req, engines, models)
	excludeSweepItems(plan.Items, src.platform, func(it SweepPlanItem) string { return it.Family }, src.budget)
	return plan, FinishSweepComboPlan(req, &plan)
}

func findRegistryEntry(entries []registryEntry, name string) (registryEntry, bool) {
	if i := slices.IndexFunc(entries, func(e registryEntry) bool { return e.model.Name == name || e.engine.Name == name }); i >= 0 && name != "" {
		return entries[i], true
	}
	return registryEntry{}, false
}

// --- Ranking, Recommendation & Hardware Staleness ---

func SweepSpeedTPS(m *ReportCompareMetrics, metric string) *float64 { return CompareSpeed(m, metric) }

func SweepSpeedMetricFor(items []SweepItem) string {
	seen := false
	for _, it := range items {
		if it.Status == SweepItemDone && it.Metrics != nil {
			if it.Metrics.DecodeTokensPerSecond == nil {
				return SweepSpeedOutput
			}
			seen = true
		}
	}
	return pickStr(seen, SweepSpeedDecode, SweepSpeedOutput)
}

func SweepDisplayMetric(rec SweepRecord) string {
	if rec.Recommendation != nil {
		return cmp.Or(rec.Recommendation.SpeedMetric, SweepSpeedOutput)
	}
	return SweepSpeedMetricFor(rec.Items)
}

type sweepRankEntry struct {
	index         int
	passed        int64
	speed, memory float64
	lossy         bool
}

func sweepEntry(it SweepItem, metric string) (sweepRankEntry, bool) {
	if it.ParamMismatchCount > 0 || it.NoiseStatus == tuning.NoisePaused || it.Metrics == nil || it.Metrics.Passed == nil || (it.Metrics.QualityComplete != nil && !*it.Metrics.QualityComplete) {
		return sweepRankEntry{}, false
	}
	speed := SweepSpeedTPS(it.Metrics, metric)
	if speed == nil || math.IsNaN(*speed) || it.Metrics.PeakMemoryBytes == nil {
		return sweepRankEntry{}, false
	}
	return sweepRankEntry{it.Index, *it.Metrics.Passed, *speed, *it.Metrics.PeakMemoryBytes, it.Lossy}, true
}

func SweepUnranked(it SweepItem, metric string) bool {
	_, ok := sweepEntry(it, metric)
	return it.Status == SweepItemDone && !ok
}

func pickFastestEntry(es []sweepRankEntry) (int, int, bool) {
	maxSpeed := es[0].speed
	for _, e := range es[1:] {
		maxSpeed = max(maxSpeed, e.speed)
	}
	best, tied, allSame := -1, 0, true
	for i, e := range es {
		if e.speed != maxSpeed && !tuning.SpeedWithinNoiseBand(e.speed, maxSpeed, tuning.DefaultNoiseBandPct) {
			continue
		}
		tied++
		if e.speed != maxSpeed {
			allSame = false
		}
		if best < 0 || e.memory < es[best].memory || (e.memory == es[best].memory && e.index < es[best].index) {
			best = i
		}
	}
	return best, tied, allSame
}

func pickBestEntry(es []sweepRankEntry) (int, string) {
	maxPassed := es[0].passed
	for _, e := range es[1:] {
		maxPassed = max(maxPassed, e.passed)
	}
	var qIdx []int
	var qTied []sweepRankEntry
	for i, e := range es {
		if e.passed >= maxPassed-SweepTieQuestions {
			qIdx, qTied = append(qIdx, i), append(qTied, e)
		}
	}
	bestLocal, speedTied, allSame := pickFastestEntry(qTied)
	best := qIdx[bestLocal]
	switch {
	case len(es) == 1:
		return best, SweepReasonOnlyQualified
	case len(qTied) == 1:
		return best, SweepReasonBestQuality
	case speedTied == 1:
		return best, SweepReasonTieFaster
	case !allSame:
		return best, SweepReasonTieWithinNoise
	default:
		return best, SweepReasonTieLowerMemory
	}
}

func RankSweepItems(items []SweepItem, floor float64, include func(SweepItem) bool) SweepRanking {
	return RankSweepItemsBy(items, floor, SweepSpeedMetricFor(items), include)
}

func RankSweepItemsBy(items []SweepItem, floor float64, metric string, include func(SweepItem) bool) SweepRanking {
	r := SweepRanking{Qualified: []int{}, BelowFloor: []int{}, Unranked: []int{}}
	var lossless, lossy, below []sweepRankEntry
	for _, it := range items {
		if it.Status != SweepItemDone || (include != nil && !include(it)) {
			continue
		}
		e, ok := sweepEntry(it, metric)
		switch {
		case !ok:
			r.Unranked = append(r.Unranked, it.Index)
		case e.speed >= floor && !e.lossy:
			lossless = append(lossless, e)
		case e.speed >= floor:
			lossy = append(lossy, e)
		default:
			below = append(below, e)
		}
	}
	for _, list := range []*[]sweepRankEntry{&lossless, &lossy} {
		for len(*list) > 0 {
			i, _ := pickBestEntry(*list)
			r.Qualified = append(r.Qualified, (*list)[i].index)
			*list = slices.Delete(*list, i, i+1)
		}
	}
	for len(below) > 0 {
		i, _, _ := pickFastestEntry(below)
		r.BelowFloor = append(r.BelowFloor, below[i].index)
		below = slices.Delete(below, i, i+1)
	}
	return r
}

func (rec SweepRecord) EffectiveRecommendation() *SweepRecommendation {
	if !rec.CanRecommend() {
		return nil
	}
	if rec.Recommendation != nil {
		return rec.Recommendation
	}
	if rec.State != SweepStateCompleted || len(rec.Items) == 0 {
		return nil
	}
	metric := SweepSpeedMetricFor(rec.Items)
	var qualified, lossless, lossy []sweepRankEntry
	for _, it := range rec.Items {
		if it.Status == SweepItemDone {
			if e, ok := sweepEntry(it, metric); ok && e.speed >= rec.SpeedFloorTPS {
				qualified = append(qualified, e)
				if e.lossy {
					lossy = append(lossy, e)
				} else {
					lossless = append(lossless, e)
				}
			}
		}
	}
	if len(qualified) > 0 {
		if len(lossless) == 0 {
			i, reason := pickBestEntry(lossy)
			return &SweepRecommendation{Index: ptr(lossy[i].index), Reason: reason, SpeedMetric: metric, Lossy: true}
		}
		i, reason := pickBestEntry(lossless)
		win := lossless[i]
		if len(lossy) > 0 {
			allBest, allReason := pickBestEntry(qualified)
			if qualified[allBest].lossy || reason == SweepReasonOnlyQualified {
				reason = SweepReasonLosslessPreferred
			} else if qualified[allBest].index == win.index {
				reason = allReason
			}
		}
		return &SweepRecommendation{Index: ptr(win.index), Reason: reason, SpeedMetric: metric}
	}
	below := RankSweepItems(rec.Items, rec.SpeedFloorTPS, nil).BelowFloor
	return &SweepRecommendation{Nearest: slices.Clone(below[:min(sweepNearestCount, len(below))]), SpeedMetric: metric}
}

func SweepHardwareStale(rec SweepRecord, currentDevice json.RawMessage, engineVersions map[string]string) bool {
	cur := extractHardware(currentDevice)
	if cur == nil {
		return false
	}
	parseKey := func(raw json.RawMessage) (int64, []string, bool) {
		var doc struct {
			MemoryTotalBytes int64 `json:"memory_total_bytes"`
			GPU              struct {
				Devices []struct {
					Name             string `json:"name"`
					MemoryTotalBytes int64  `json:"memory_total_bytes"`
				} `json:"devices"`
			} `json:"gpu"`
		}
		if json.Unmarshal(raw, &doc) != nil {
			return 0, nil, false
		}
		gpus := make([]string, 0, len(doc.GPU.Devices))
		for _, d := range doc.GPU.Devices {
			gpus = append(gpus, fmt.Sprintf("%s|%d", strings.TrimSpace(d.Name), d.MemoryTotalBytes))
		}
		slices.Sort(gpus)
		return doc.MemoryTotalBytes, gpus, true
	}
	m1, g1, ok1 := parseKey(rec.Hardware.Hardware)
	m2, g2, ok2 := parseKey(cur)
	if !ok1 || !ok2 {
		return false
	}
	if m1 != m2 || !slices.Equal(g1, g2) {
		return true
	}
	want := rec.Hardware.EngineVersions
	if rec.Hardware.EngineVersion != "" {
		want = map[string]string{rec.Base.Engine: rec.Hardware.EngineVersion}
	}
	for name, v := range want {
		if got, ok := engineVersions[name]; !ok || got != v {
			return true
		}
	}
	return false
}

func (s *Service) SweepHardwareStale(rec SweepRecord) bool {
	var dev json.RawMessage
	var engs []EngineAsset
	if isLocalNode(rec.NodeID) {
		dev, engs = s.Device().Snapshot, s.Registry().Engines
	} else {
		snap, err := s.Node(rec.NodeID)
		if err != nil {
			return false
		}
		reg, _, _ := projectNodeRegistry(snap)
		dev, engs = snap.DeviceSnapshot.Snapshot, reg.Engines
	}
	vers := make(map[string]string, len(engs))
	for _, e := range engs {
		vers[e.Name] = e.Version
	}
	return SweepHardwareStale(rec, dev, vers)
}

// --- SQLite Store & Validation ---

func validSweepID(id string) bool {
	return id != "" && strings.Trim(id, "abcdefghijklmnopqrstuvwxyz0123456789_-") == ""
}

func validSweepItem(it SweepItem) bool {
	if !slices.Contains([]string{SweepItemPending, SweepItemExcluded, SweepItemRunning, SweepItemDone, SweepItemFailed, SweepItemSkipped, SweepItemSmokeBlocked}, it.Status) {
		return false
	}
	r := it.Request
	return !r.LANAccess && r.Port == 0 && r.PresetName == "" && validateStoredSweepRequest(r) == nil &&
		validateEngineArgsCredentials(it.Params.ExtraArgs) == nil && validateEngineArgsCredentials(it.Command) == nil
}

func validSweepRecord(rec SweepRecord, id string) bool {
	if !slices.Contains([]string{SweepStateRunning, SweepStateInterrupted, SweepStateCompleted, SweepStateCancelled}, rec.State) ||
		math.IsNaN(rec.SmokeMinPassRate) || math.IsInf(rec.SmokeMinPassRate, 0) || rec.SmokeMinPassRate < 0 || rec.SmokeMinPassRate > 1 || (!rec.SmokeEnabled && rec.SmokeMinPassRate != 0) {
		return false
	}
	_, createdErr := time.Parse(time.RFC3339Nano, rec.CreatedAt)
	hw := bytes.TrimSpace(rec.Hardware.Hardware)
	if rec.SchemaVersion != sweepSchemaVersion || rec.ID != id || createdErr != nil || len(rec.Items) == 0 ||
		validateStoredSweepRequest(rec.Base) != nil || len(hw) == 0 || hw[0] != '{' || !json.Valid(hw) {
		return false
	}
	if rec.Mode != "" && (rec.Mode != SweepModeCombo || rec.Combo == nil || len(rec.Combo.Engines) == 0 || len(rec.Combo.Models) == 0 || rec.Combo.PromoteK <= 0) {
		return false
	}
	if slices.ContainsFunc(rec.Items, func(it SweepItem) bool { return !validSweepItem(it) }) {
		return false
	}
	if r := rec.Recommendation; r != nil && r.Index != nil {
		if _, ok := rec.ItemByIndex(*r.Index); !ok {
			return false
		}
	}
	return true
}

func extractHardware(snapshot json.RawMessage) json.RawMessage {
	var doc struct {
		Hardware json.RawMessage `json:"hardware"`
	}
	if json.Unmarshal(snapshot, &doc) != nil || len(bytes.TrimSpace(doc.Hardware)) == 0 || bytes.Equal(bytes.TrimSpace(doc.Hardware), []byte("null")) {
		return nil
	}
	return doc.Hardware
}

func (s *Service) sweepsRootDir() (string, string, *ApiError) {
	root := workspaceRoot(s.userSettings())
	if root == nil || *root == "" {
		return "", "", Conflict("settings_incomplete")
	}
	canonWs, err := canonical(*root)
	if err != nil {
		return "", "", Err("invalid_input")
	}
	dir := filepath.Join(canonWs, "sweeps")
	if info, err := os.Lstat(dir); err == nil && (info.Mode()&os.ModeSymlink != 0 || !info.IsDir()) {
		return "", "", Err("invalid_input")
	}
	return canonWs, dir, nil
}

func (s *Service) withSweepDB(create bool, fn func(context.Context, *store.WorkspaceDB) error) (bool, error) {
	s.sweepIOMu.Lock()
	defer s.sweepIOMu.Unlock()
	return s.withWorkspaceDB("", create, fn)
}

func decodeSweepRows(hdr store.SweepRow, itemRows []store.SweepItemRow) (SweepRecord, *ApiError) {
	var rec SweepRecord
	if json.Unmarshal([]byte(hdr.HeaderJSON), &rec) != nil {
		return SweepRecord{}, Err("sweep_corrupt")
	}
	rec.Items = make([]SweepItem, 0, len(itemRows))
	for _, row := range itemRows {
		var it SweepItem
		if json.Unmarshal([]byte(row.ItemJSON), &it) != nil {
			return SweepRecord{}, Err("sweep_corrupt")
		}
		rec.Items = append(rec.Items, it)
	}
	if !validSweepRecord(rec, hdr.SweepID) {
		return SweepRecord{}, Err("sweep_corrupt")
	}
	if !rec.CanRecommend() {
		rec.Recommendation = nil
	}
	return rec, nil
}

func (s *Service) saveSweep(rec *SweepRecord) *ApiError {
	if rec == nil || !validSweepID(rec.ID) {
		return Err("invalid_input")
	}
	next := *rec
	next.SchemaVersion, next.UpdatedAt = sweepSchemaVersion, now()
	if !validSweepRecord(next, next.ID) {
		return Err("invalid_input")
	}
	if _, _, err := s.sweepsRootDir(); err != nil {
		return err
	}
	hdrCopy := next
	hdrCopy.Items = nil
	hdrRaw, err := json.Marshal(hdrCopy)
	if err != nil {
		return Err("internal_error")
	}
	hdrRow := store.SweepRow{SweepID: next.ID, SchemaVersion: next.SchemaVersion, NodeID: next.NodeID, State: next.State, Mode: next.Mode, Family: next.Family, Bundle: next.Bundle, CreatedAt: next.CreatedAt, UpdatedAt: next.UpdatedAt, HeaderJSON: string(hdrRaw)}
	itemRows := make([]store.SweepItemRow, len(next.Items))
	for i, it := range next.Items {
		raw, err := json.Marshal(it)
		if err != nil {
			return Err("internal_error")
		}
		itemRows[i] = store.SweepItemRow{SweepID: next.ID, ItemIndex: it.Index, Round: it.Round, Status: it.Status, RunID: it.RunID, ItemJSON: string(raw), UpdatedAt: next.UpdatedAt}
	}
	if ok, dbErr := s.withSweepDB(true, func(ctx context.Context, wdb *store.WorkspaceDB) error { return wdb.SaveSweep(ctx, hdrRow, itemRows) }); !ok || dbErr != nil {
		return Err("io_error")
	}
	*rec = next
	if next.State == SweepStateCompleted {
		s.appendSweepLedger(next)
	}
	return nil
}

func (s *Service) saveSweepItem(rec *SweepRecord, it *SweepItem) *ApiError {
	if rec == nil || it == nil || !validSweepID(rec.ID) || !validSweepItem(*it) {
		return Err("invalid_input")
	}
	if _, _, err := s.sweepsRootDir(); err != nil {
		return err
	}
	raw, err := json.Marshal(*it)
	if err != nil {
		return Err("internal_error")
	}
	updatedAt, found := now(), false
	row := store.SweepItemRow{SweepID: rec.ID, ItemIndex: it.Index, Round: it.Round, Status: it.Status, RunID: it.RunID, ItemJSON: string(raw), UpdatedAt: updatedAt}
	ok, dbErr := s.withSweepDB(true, func(ctx context.Context, wdb *store.WorkspaceDB) error {
		var uerr error
		found, uerr = wdb.UpsertSweepItem(ctx, rec.ID, updatedAt, row)
		return uerr
	})
	if !ok || dbErr != nil {
		return Err("io_error")
	}
	if !found {
		return s.saveSweep(rec)
	}
	rec.UpdatedAt = updatedAt
	return nil
}

func (s *Service) readSweepByID(id string) (SweepRecord, *ApiError) {
	var hdr store.SweepRow
	var items []store.SweepItemRow
	var found bool
	ok, dbErr := s.withSweepDB(false, func(ctx context.Context, wdb *store.WorkspaceDB) error {
		var qerr error
		hdr, items, found, qerr = wdb.GetSweep(ctx, id)
		return qerr
	})
	if ok && dbErr != nil {
		return SweepRecord{}, Err("io_error")
	}
	if ok && found {
		return decodeSweepRows(hdr, items)
	}
	if _, dir, rerr := s.sweepsRootDir(); rerr == nil {
		if raw, err := os.ReadFile(filepath.Join(dir, id, "sweep.json")); err == nil {
			var rec SweepRecord
			if json.Unmarshal(raw, &rec) == nil && rec.ID == id {
				return rec, nil
			}
			return SweepRecord{}, Err("io_error")
		}
	}
	return SweepRecord{}, Err("not_found")
}

func (s *Service) LoadSweep(id string) (SweepRecord, *ApiError) {
	if !validSweepID(id) {
		return SweepRecord{}, Err("invalid_input")
	}
	if _, _, err := s.sweepsRootDir(); err != nil {
		return SweepRecord{}, err
	}
	wasActive := s.ActiveSweepID() == id
	rec, err := s.readSweepByID(id)
	if err != nil {
		return SweepRecord{}, err
	}
	if rec.State == SweepStateRunning && s.ActiveSweepID() != id {
		if wasActive {
			if reread, rerr := s.readSweepByID(id); rerr == nil {
				rec = reread
			}
		}
		if rec.State == SweepStateRunning && s.ActiveSweepID() != id {
			rec.State = SweepStateInterrupted
		}
	}
	for i := range rec.Items {
		it := &rec.Items[i]
		if it.Metrics == nil || it.Metrics.QualityComplete != nil || strings.TrimSpace(it.ReportPath) == "" {
			continue
		}
		meta, merr := s.reportMeta(it.ReportPath)
		if merr != nil || len(meta.evidenceRuns) == 0 {
			continue
		}
		var matched *ReportRun
		if rid := strings.TrimSpace(it.RunID); rid != "" {
			if j := slices.IndexFunc(meta.evidenceRuns, func(r ReportRun) bool { return r.Source.RunID == rid }); j >= 0 {
				matched = &meta.evidenceRuns[j]
			}
		} else if len(meta.evidenceRuns) == 1 {
			matched = &meta.evidenceRuns[0]
		}
		if matched != nil {
			complete := matched.Dashboard.Quality.Complete
			it.Metrics.QualityComplete = &complete
			if !complete {
				it.Metrics.Rate = nil
			} else if it.Metrics.Rate == nil && it.Metrics.Passed != nil && it.Metrics.Valid != nil && *it.Metrics.Valid > 0 {
				it.Metrics.Rate = ptr(float64(*it.Metrics.Passed) / float64(*it.Metrics.Valid))
			}
		}
	}
	return rec, nil
}

func (s *Service) ListSweepsStatus() ([]SweepRecord, int, *ApiError) {
	_, root, err := s.sweepsRootDir()
	if err != nil {
		return nil, 0, err
	}
	var rows []store.SweepWithItems
	ok, dbErr := s.withSweepDB(false, func(ctx context.Context, wdb *store.WorkspaceDB) error {
		var qerr error
		rows, qerr = wdb.ListSweeps(ctx, store.Budget{MaxRows: 10000})
		return qerr
	})
	if ok && dbErr != nil {
		return nil, 0, Err("io_error")
	}
	type item struct {
		rec     SweepRecord
		created time.Time
	}
	var listed []item
	seen, skipped := map[string]bool{}, 0
	addRec := func(rec SweepRecord) {
		if seen[rec.ID] {
			return
		}
		seen[rec.ID] = true
		if rec.State == SweepStateRunning && s.ActiveSweepID() != rec.ID {
			rec.State = SweepStateInterrupted
		}
		t, _ := time.Parse(time.RFC3339Nano, rec.CreatedAt)
		listed = append(listed, item{rec, t})
	}
	for _, row := range rows {
		if rec, derr := decodeSweepRows(row.Header, row.Items); derr != nil {
			skipped++
		} else {
			addRec(rec)
		}
	}
	if entries, rerr := os.ReadDir(root); rerr == nil {
		for _, ent := range entries {
			if !ent.IsDir() || !validSweepID(ent.Name()) || seen[ent.Name()] {
				continue
			}
			if raw, err := os.ReadFile(filepath.Join(root, ent.Name(), "sweep.json")); err == nil {
				var rec SweepRecord
				if json.Unmarshal(raw, &rec) == nil && rec.ID == ent.Name() {
					addRec(rec)
				} else {
					skipped++
				}
			}
		}
	}
	sort.SliceStable(listed, func(i, j int) bool { return listed[i].created.After(listed[j].created) })
	out := make([]SweepRecord, len(listed))
	for i, it := range listed {
		out[i] = it.rec
	}
	return out, skipped, nil
}

// --- Runner, Smoke Gate & Combo Promotion ---

type sweepItemOutcome int

const (
	sweepItemNext sweepItemOutcome = iota
	sweepItemCancelled
	sweepItemAbort
)

func (s *Service) ActiveSweepID() string { s.mu.Lock(); defer s.mu.Unlock(); return s.activeSweep }

func (s *Service) CancelSweep(id string) *ApiError {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activeSweep != id || s.sweepCancel == nil {
		return Err("not_found")
	}
	s.sweepUserCancelled = true
	s.sweepCancel()
	return nil
}

func (s *Service) publishSweepUpdate(rec *SweepRecord) {
	payload := map[string]any{"id": rec.ID, "state": rec.State}
	if rec.Combo != nil && len(rec.Combo.Models) == 1 && strings.TrimSpace(rec.Combo.Models[0]) != "" {
		payload["label"] = strings.TrimSpace(rec.Combo.Models[0])
	} else if rec.Combo == nil && strings.TrimSpace(rec.Base.Model) != "" {
		payload["label"] = strings.TrimSpace(rec.Base.Model)
	}
	_ = s.Bus.Publish("sweep.updated", payload)
}

func (s *Service) persistSweep(rec *SweepRecord) bool {
	if err := s.saveSweep(rec); err != nil {
		log.Printf("sweep %s: save failed: %s", rec.ID, err.Code)
		return false
	}
	s.publishSweepUpdate(rec)
	return true
}

func (s *Service) persistSweepItem(rec *SweepRecord, it *SweepItem) bool {
	if err := s.saveSweepItem(rec, it); err != nil {
		log.Printf("sweep %s: save item %d failed: %s", rec.ID, it.Index, err.Code)
		return false
	}
	s.publishSweepUpdate(rec)
	return true
}

func (s *Service) launchSweep(claim *sweepClaim, rec *SweepRecord) SweepRecord {
	out := clone(*rec)
	go func() {
		defer close(claim.done)
		defer claim.cancel()
		defer s.releaseSweep(rec.ID)
		s.runSweep(claim.ctx, rec)
	}()
	return out
}

func (s *Service) StartSweep(ctx context.Context, req SweepStartRequest) (SweepRecord, *ApiError) {
	if ctx.Err() != nil {
		return SweepRecord{}, Err("cancelled")
	}
	if math.IsNaN(req.SpeedFloorTPS) || math.IsInf(req.SpeedFloorTPS, 0) || req.SpeedFloorTPS < 0 {
		return SweepRecord{}, Err("invalid_input")
	}
	req = clone(req)
	req.SpeedFloorTPS = cmp.Or(req.SpeedFloorTPS, SweepDefaultSpeedFloorTPS)
	if req.SmokeEnabled {
		if math.IsNaN(req.SmokeMinPassRate) || math.IsInf(req.SmokeMinPassRate, 0) || req.SmokeMinPassRate < 0 || req.SmokeMinPassRate > 1 {
			return SweepRecord{}, Err("invalid_input")
		}
		req.SmokeMinPassRate = cmp.Or(req.SmokeMinPassRate, SweepDefaultSmokeMinPassRate)
	} else {
		req.SmokeMinPassRate = 0
	}
	mode := s.ReasoningMode()
	if rawMode := strings.TrimSpace(req.ReasoningMode); rawMode != "" {
		var ok bool
		if mode, ok = ParseReasoningMode(rawMode); !ok {
			return SweepRecord{}, Err("invalid_input")
		}
	}
	if _, _, err := s.sweepsRootDir(); err != nil {
		return SweepRecord{}, err
	}
	nodeID := cmp.Or(strings.TrimSpace(req.NodeID), LocalNodeID)
	if !isLocalNode(nodeID) {
		if _, err := s.onlineNode(nodeID); err != nil {
			return SweepRecord{}, err
		}
	}
	rec := SweepRecord{
		ID: uuid(), NodeID: nodeID, State: SweepStateRunning, CreatedAt: now(), Base: req.Base, Axes: req.Axes,
		Bundle: SweepBundle, ReasoningMode: mode, SpeedFloorTPS: req.SpeedFloorTPS, SmokeEnabled: req.SmokeEnabled, SmokeMinPassRate: req.SmokeMinPassRate,
	}
	var engines []string
	var planFn func() (string, []SweepItem, *ApiError)
	if req.Combo == nil {
		engines = []string{req.Base.Engine}
		planFn = func() (string, []SweepItem, *ApiError) {
			plan, err := s.PlanSweepOn(rec.NodeID, SweepPlanRequest{Base: req.Base, Axes: req.Axes})
			if err != nil {
				return "", nil, err
			}
			items, pending := make([]SweepItem, 0, len(plan.Items)), 0
			for _, it := range plan.Items {
				si := SweepItem{SweepPlanItem: it, Round: sweepParamRound}
				annotateSweepItemArgs(plan.Family, &si)
				items = append(items, si)
				if it.Status == SweepItemPending {
					pending++
				}
			}
			if pending == 0 {
				return "", nil, Err("sweep_nothing_to_run")
			}
			return plan.Family, items, nil
		}
	} else {
		combo, err := NormalizeSweepComboRequest(*req.Combo)
		if err != nil {
			return SweepRecord{}, err
		}
		rec.Mode, rec.Axes = SweepModeCombo, nil
		rec.Combo = &SweepCombo{Engines: combo.Engines, Models: combo.Models, ContextSize: combo.ContextSize, PromoteK: combo.PromoteK, TieQuestions: SweepTieQuestions, Round2Axes: combo.Round2Axes}
		engines = combo.Engines
		planFn = func() (string, []SweepItem, *ApiError) {
			plan, err := s.PlanSweepCombosOn(rec.NodeID, combo)
			if err != nil {
				return "", nil, err
			}
			items := make([]SweepItem, 0, len(plan.Items))
			for _, it := range plan.Items {
				si := SweepItem{SweepPlanItem: it, Round: sweepComboRound}
				annotateSweepItemArgs(it.Family, &si)
				items = append(items, si)
			}
			return "", items, nil
		}
	}
	claim, err := s.claimSweepOn(rec.ID, nodeID, req.StopRunningServices, req.ConfirmedStopServices...)
	if err != nil {
		return SweepRecord{}, err
	}
	abort := func(e *ApiError) (SweepRecord, *ApiError) { s.abortClaim(claim); return SweepRecord{}, e }
	prepCtx, stopPrep := claim.prepareContext(ctx)
	defer stopPrep()
	family, items, firstErr := planFn()
	if firstErr != nil && firstErr.Code != "sweep_nothing_to_run" && firstErr.Code != "sweep_too_large" {
		return abort(firstErr)
	}
	hwCtx, hwCancel := context.WithTimeout(prepCtx, 2*sweepHardwareTimeout)
	defer hwCancel()
	firstHW, hwRefreshed, err := SweepHardware{}, true, (*ApiError)(nil)
	if firstErr == nil {
		firstHW, hwRefreshed, err = s.captureSweepHardwareRecentOn(hwCtx, rec.NodeID, engines)
	} else {
		firstHW, err = s.captureSweepHardwareOn(hwCtx, rec.NodeID, engines, time.Now())
	}
	if err != nil {
		return abort(err)
	}
	if firstErr != nil || hwRefreshed {
		if family, items, err = planFn(); err != nil {
			return abort(err)
		}
	}
	stoppedAt := time.Now()
	stoppedAny, err := s.clearNodeForSweepChangedOn(prepCtx, rec.NodeID, claim.id, req.StopRunningServices, req.ConfirmedStopServices)
	if err != nil {
		return abort(err)
	}
	if stoppedAny {
		if rec.Hardware, err = s.captureSweepHardwareOn(hwCtx, rec.NodeID, engines, stoppedAt); err != nil {
			return abort(err)
		}
		if family, items, err = planFn(); err != nil {
			return abort(err)
		}
	} else {
		rec.Hardware = firstHW
	}
	rec.Family, rec.Items = family, items
	if rec.IsCombo() {
		rec.Base = rec.Items[0].Request
	}
	if prepCtx.Err() != nil {
		skipOpenSweepItems(&rec, 0, false, false)
		rec.State = SweepStateCancelled
		s.persistSweep(&rec)
		return abort(Err("cancelled"))
	}
	if err := s.saveSweep(&rec); err != nil {
		return abort(err)
	}
	return s.launchSweep(claim, &rec), nil
}

func (s *Service) ContinueSweep(ctx context.Context, id string, stopRunning bool, confirmedStop ...string) (SweepRecord, *ApiError) {
	if ctx.Err() != nil {
		return SweepRecord{}, Err("cancelled")
	}
	rec, err := s.LoadSweep(id)
	if err != nil {
		return SweepRecord{}, err
	}
	if rec.State != SweepStateInterrupted {
		return SweepRecord{}, Conflict("sweep_not_interrupted")
	}
	target := s.sweepTargetFor(rec.NodeID)
	for _, it := range rec.Items {
		if ctx.Err() != nil {
			return SweepRecord{}, Err("cancelled")
		}
		if it.Status != SweepItemPending && it.Status != SweepItemRunning {
			continue
		}
		if it.Status == SweepItemRunning && it.RunPath != "" {
			if complete, cerr := target.RunComplete(it.RunPath); cerr == nil && complete {
				continue
			}
		}
		if err := validateStandaloneStartRequest(it.Request); err != nil {
			return SweepRecord{}, err
		}
		if HasForbiddenStandaloneExtraArgs(it.Request.ExtraArgs) {
			return SweepRecord{}, Err("invalid_input")
		}
		if err := target.PreflightItem(it.Request); err != nil {
			return SweepRecord{}, err
		}
	}
	if s.Closing() {
		return SweepRecord{}, Err("service_closing")
	}
	if s.ActiveSweepID() != "" {
		return SweepRecord{}, Conflict("sweep_active")
	}
	if !isLocalNode(rec.NodeID) {
		for _, it := range rec.Items {
			for _, id := range append([]string{it.TaskID, it.SmokeTaskID}, it.PriorTaskIDs...) {
				if task, ok := target.RunTask(id); id != "" && ok && !terminal(task.State) {
					target.CancelRun(id)
					s.awaitSweepRunTerminal(target, id)
				}
			}
		}
	}
	claim, err := s.claimSweepOn(id, rec.NodeID, stopRunning, confirmedStop...)
	if err != nil {
		return SweepRecord{}, err
	}
	prepCtx, stopPrep := claim.prepareContext(ctx)
	defer stopPrep()
	fresh, err := s.LoadSweep(id)
	if err != nil || (fresh.State != SweepStateInterrupted && fresh.State != SweepStateRunning) {
		s.abortClaim(claim)
		return SweepRecord{}, cmp.Or(err, Conflict("sweep_not_interrupted"))
	}
	rec = fresh
	cancelPrep := func(savedRunning bool) (SweepRecord, *ApiError) {
		s.mu.Lock()
		userCancel := s.sweepUserCancelled
		s.mu.Unlock()
		if userCancel || (ctx.Err() != nil && s.ctx.Err() == nil) {
			skipOpenSweepItems(&rec, 0, true, true)
			rec.State = SweepStateCancelled
			s.persistSweep(&rec)
		} else if savedRunning {
			rec.State = SweepStateInterrupted
			s.persistSweep(&rec)
		}
		s.abortClaim(claim)
		return SweepRecord{}, Err("cancelled")
	}
	if _, err := s.clearNodeForSweepChangedOn(prepCtx, rec.NodeID, id, stopRunning, confirmedStop); err != nil {
		if err.Code == "cancelled" || prepCtx.Err() != nil {
			return cancelPrep(false)
		}
		s.abortClaim(claim)
		return SweepRecord{}, err
	}
	if prepCtx.Err() != nil {
		return cancelPrep(false)
	}
	rec.State = SweepStateRunning
	if err := s.saveSweep(&rec); err != nil {
		s.abortClaim(claim)
		return SweepRecord{}, err
	}
	if prepCtx.Err() != nil {
		return cancelPrep(true)
	}
	return s.launchSweep(claim, &rec), nil
}

func skipOpenSweepItems(rec *SweepRecord, from int, includeRunning, setFinished bool) {
	for j := from; j < len(rec.Items); j++ {
		if it := &rec.Items[j]; it.Status == SweepItemPending || (includeRunning && it.Status == SweepItemRunning) {
			it.Status = SweepItemSkipped
			if setFinished {
				it.FinishedAt = now()
			}
		}
	}
}

func (s *Service) runSweep(ctx context.Context, rec *SweepRecord) {
	target := s.sweepTargetFor(rec.NodeID)
	for i := 0; ; i++ {
		if ctx.Err() != nil {
			s.finishCancelledSweep(rec, i)
			return
		}
		if i == len(rec.Items) && !s.promoteSweep(target, rec) {
			break
		}
		if rec.Items[i].Status != SweepItemPending && rec.Items[i].Status != SweepItemRunning {
			continue
		}
		outcome := s.runSweepItem(ctx, target, rec, i)
		if outcome != sweepItemCancelled && rec.Items[i].Status == SweepItemFailed {
			if !target.Online() {
				rec.Items[i].Error, outcome = Err("node_offline"), sweepItemAbort
			} else if rec.Items[i].Error != nil && rec.Items[i].Error.Code == "dirty_service_requires_bound_recovery" {
				rec.Items[i].Status, rec.Items[i].Error = SweepItemPending, nil
				outcome = sweepItemAbort
				if ctx.Err() != nil {
					outcome = sweepItemCancelled
				}
			}
		}
		if outcome == sweepItemAbort {
			rec.State = SweepStateInterrupted
			s.persistSweep(rec)
			return
		}
		if outcome == sweepItemCancelled {
			s.finishCancelledSweep(rec, i)
			return
		}
	}
	s.refreshSweepPairedFlips(rec)
	rec.State = SweepStateCompleted
	rec.Recommendation = rec.EffectiveRecommendation()
	s.persistSweep(rec)
}

func (s *Service) finishCancelledSweep(rec *SweepRecord, from int) {
	s.mu.Lock()
	userCancel := s.sweepUserCancelled
	s.mu.Unlock()
	if !userCancel {
		if !rec.awaitingPromotion() && !slices.ContainsFunc(rec.Items, func(it SweepItem) bool { return it.Status == SweepItemPending || it.Status == SweepItemRunning }) {
			s.refreshSweepPairedFlips(rec)
			rec.State = SweepStateCompleted
			rec.Recommendation = rec.EffectiveRecommendation()
		}
		s.persistSweep(rec)
		return
	}
	skipOpenSweepItems(rec, from, true, true)
	rec.State = SweepStateCancelled
	s.persistSweep(rec)
}

func (s *Service) promoteSweep(t sweepTarget, rec *SweepRecord) bool {
	if !rec.awaitingPromotion() {
		return false
	}
	c := rec.Combo
	c.PromotedSpeedMetric = SweepSpeedMetricFor(rec.Items)
	ranking := RankSweepItemsBy(rec.Items, rec.SpeedFloorTPS, c.PromotedSpeedMetric, func(it SweepItem) bool { return it.Round == sweepComboRound })
	all := append(slices.Clone(ranking.Qualified), ranking.BelowFloor...)
	c.Promoted, c.PromotedAt = all[:min(c.PromoteK, len(all))], now()
	next, added := 0, false
	for _, it := range rec.Items {
		next = max(next, it.Index+1)
	}
	eqInt := func(x, y *int) bool { return (x == nil) == (y == nil) && (x == nil || *x == *y) }
	for _, idx := range c.Promoted {
		parent, ok := rec.ItemByIndex(idx)
		axes := c.round2Axes(parent.Family)
		if !ok || len(axes) == 0 {
			continue
		}
		items, err := t.PlanItems(parent.Request, axes)
		if err != nil {
			continue
		}
		for _, pi := range items {
			a, b := pi.Request, parent.Request
			if a.Model == b.Model && a.Engine == b.Engine && a.ContextSize == b.ContextSize && eqInt(a.GPULayers, b.GPULayers) && eqInt(a.Threads, b.Threads) && slices.Equal(a.ExtraArgs, b.ExtraArgs) {
				continue
			}
			pi.Index, pi.Family = next, parent.Family
			next++
			si := SweepItem{SweepPlanItem: pi, Round: sweepParamRound, Parent: ptr(idx)}
			annotateSweepItemArgs(pi.Family, &si)
			rec.Items, added = append(rec.Items, si), true
		}
	}
	s.persistSweep(rec)
	return added
}

func appendUniqueStr(dst []string, val string) []string {
	if val != "" && !slices.Contains(dst, val) {
		return append(dst, val)
	}
	return dst
}

func resetSweepItemFullRun(it *SweepItem) {
	it.PriorTaskIDs, it.PriorRunIDs, it.PriorRunPaths = appendUniqueStr(it.PriorTaskIDs, it.TaskID), appendUniqueStr(it.PriorRunIDs, it.RunID), appendUniqueStr(it.PriorRunPaths, it.RunPath)
	it.Error, it.LogTail, it.Metrics, it.Command, it.PairedFlips, it.NoiseReasons = nil, nil, nil, nil, nil, nil
	it.ServiceID, it.TaskID, it.RunID, it.RunPath, it.ReportPath, it.Exclusivity, it.NoiseStatus = "", "", "", "", "", "", ""
	it.ParamMismatchCount, it.ParamUnverifiedCount = 0, 0
}

func (s *Service) execSweepRunStage(ctx context.Context, t sweepTarget, rec *SweepRecord, it *SweepItem, ready EngineState, bundle string, smoke bool) (RunTask, *ApiError, sweepItemOutcome) {
	taskIDDst, runIDDst, runPathDst := &it.TaskID, &it.RunID, &it.RunPath
	if smoke {
		taskIDDst, runIDDst, runPathDst = &it.SmokeTaskID, &it.SmokeRunID, &it.SmokeRunPath
	}
	taskID, err := t.StartRun(ctx, rec.ID, ready, it.Request, bundle, rec.ReasoningMode)
	if err != nil {
		if ctx.Err() != nil {
			return RunTask{}, nil, sweepItemCancelled
		}
		return RunTask{}, err, sweepItemNext
	}
	*taskIDDst = taskID
	persisted := s.persistSweepItem(rec, it)
	if smoke {
		persisted = s.persistSweep(rec)
	}
	if !persisted {
		t.CancelRun(taskID)
		final, _ := s.awaitSweepRunTerminal(t, taskID)
		s.noteSweepRun(rec, it, runIDDst, runPathDst, final)
		return final, nil, sweepItemAbort
	}
	task, res := s.waitSweepRun(ctx, t, rec, it, taskID, runIDDst, runPathDst)
	if res != sweepItemNext {
		return task, nil, res
	}
	if task.State != "done" || task.Error != nil || task.Exit == nil || task.Exit.ExitCode != 0 || str(task.Exit.Completeness) != "complete" || *runPathDst == "" {
		return task, cmp.Or(task.Error, IncompleteRunError(task)), sweepItemNext
	}
	return task, nil, sweepItemNext
}

func (s *Service) runSweepItem(ctx context.Context, t sweepTarget, rec *SweepRecord, i int) (outcome sweepItemOutcome) {
	it := &rec.Items[i]
	fail := func(err *ApiError) sweepItemOutcome {
		it.Status, it.Error, it.FinishedAt = SweepItemFailed, err, now()
		if !s.persistSweepItem(rec, it) {
			return sweepItemAbort
		}
		return sweepItemNext
	}
	if done, out := s.prepareSweepItemResume(ctx, t, rec, it); done {
		return out
	}
	it.Status, it.StartedAt = SweepItemRunning, cmp.Or(it.StartedAt, now())
	if !s.persistSweepItem(rec, it) {
		return sweepItemAbort
	}
	svc, command, err := t.StartService(ctx, rec.ID, it.Request)
	if err != nil {
		if ctx.Err() != nil {
			return sweepItemCancelled
		}
		return fail(err)
	}
	it.Command, it.ServiceID = command, svc.ServiceID
	defer func() {
		if !s.stopSweepService(t, rec, it, svc.ServiceID) {
			outcome = sweepItemAbort
		}
	}()
	if ctx.Err() != nil {
		return sweepItemCancelled
	}
	if !s.persistSweepItem(rec, it) {
		return sweepItemAbort
	}
	ready, err := t.WaitReady(ctx, svc.ServiceID)
	if ctx.Err() != nil {
		return sweepItemCancelled
	}
	if err != nil {
		lines := t.LogTail(svc.ServiceID)
		it.LogTail = extractCleanTailLines(strings.Join(lines, "\n"), len(lines))
		return fail(err)
	}
	if rec.SmokeEnabled && !it.SmokePassed {
		if _, stageErr, res := s.execSweepRunStage(ctx, t, rec, it, ready, SweepSmokeBundle, true); res != sweepItemNext {
			return res
		} else if stageErr != nil {
			lines := t.LogTail(ready.ServiceID)
			it.LogTail = extractCleanTailLines(strings.Join(lines, "\n"), len(lines))
			return s.failOrBlockSmoke(t, rec, it, SweepSmokeReasonRunFailed, stageErr)
		}
		if passed, out := s.finishSweepSmokeReport(ctx, t, rec, it); !passed {
			return out
		}
	}
	if _, stageErr, res := s.execSweepRunStage(ctx, t, rec, it, ready, cmp.Or(strings.TrimSpace(rec.Bundle), SweepBundle), false); res != sweepItemNext {
		return res
	} else if stageErr != nil {
		lines := t.LogTail(svc.ServiceID)
		it.LogTail = extractCleanTailLines(strings.Join(lines, "\n"), len(lines))
		return fail(stageErr)
	}
	return s.finishSweepReport(ctx, t, rec, it)
}

func (s *Service) failOrBlockSmoke(t sweepTarget, rec *SweepRecord, it *SweepItem, reason string, err *ApiError) sweepItemOutcome {
	if !t.Online() || (err != nil && err.Code == "dirty_service_requires_bound_recovery") {
		it.Status, it.Error, it.FinishedAt = SweepItemFailed, err, now()
	} else {
		it.Status, it.SmokePassed, it.SmokeReason, it.Error, it.FinishedAt = SweepItemSmokeBlocked, false, reason, err, now()
	}
	if !s.persistSweep(rec) {
		return sweepItemAbort
	}
	return sweepItemNext
}

func (s *Service) prepareSweepItemResume(ctx context.Context, t sweepTarget, rec *SweepRecord, it *SweepItem) (bool, sweepItemOutcome) {
	checkComplete := func(runPath string) (bool, sweepItemOutcome, bool) {
		complete, err := t.RunComplete(runPath)
		if ctx.Err() != nil {
			return true, sweepItemCancelled, false
		}
		if err != nil {
			return true, sweepItemAbort, false
		}
		return false, sweepItemNext, complete
	}
	if it.Status == SweepItemRunning && (!rec.SmokeEnabled || it.SmokePassed) {
		if it.RunPath != "" {
			if done, out, ok := checkComplete(it.RunPath); done {
				return true, out
			} else if ok {
				return true, s.finishSweepReport(ctx, t, rec, it)
			}
		}
		resetSweepItemFullRun(it)
		return false, sweepItemNext
	}
	if rec.SmokeEnabled && it.Status == SweepItemRunning && !it.SmokePassed && it.SmokeRunPath != "" {
		if done, out, ok := checkComplete(it.SmokeRunPath); done {
			return true, out
		} else if ok {
			if passed, out := s.finishSweepSmokeReport(ctx, t, rec, it); !passed {
				return true, out
			}
			resetSweepItemFullRun(it)
			if !s.persistSweep(rec) {
				return true, sweepItemAbort
			}
			return false, sweepItemNext
		}
	}
	if rec.SmokeEnabled {
		it.PriorTaskIDs, it.PriorRunIDs, it.PriorRunPaths = appendUniqueStr(it.PriorTaskIDs, it.SmokeTaskID), appendUniqueStr(it.PriorRunIDs, it.SmokeRunID), appendUniqueStr(it.PriorRunPaths, it.SmokeRunPath)
		it.SmokeTaskID, it.SmokeRunID, it.SmokeRunPath, it.SmokeReportPath, it.SmokeMetrics, it.SmokePassed, it.SmokeReason = "", "", "", "", nil, false, ""
	}
	resetSweepItemFullRun(it)
	return false, sweepItemNext
}

func (s *Service) finishSweepReport(ctx context.Context, t sweepTarget, rec *SweepRecord, it *SweepItem) sweepItemOutcome {
	res, err := t.Report(ctx, it.RunPath)
	if ctx.Err() != nil {
		return sweepItemCancelled
	}
	it.ReportPath, it.RunID = res.ReportPath, cmp.Or(it.RunID, res.RunID)
	it.Exclusivity = mergeExclusivity(it.Exclusivity, res.Exclusivity)
	if err != nil {
		it.Status, it.Error, it.FinishedAt = SweepItemFailed, err, now()
	} else {
		m := res.Metrics
		it.Metrics, it.Status, it.FinishedAt = &m, SweepItemDone, now()
		s.collectSweepItemTuningWithReport(rec, it, &res)
		s.refreshSweepPairedFlips(rec)
	}
	if !s.persistSweep(rec) {
		return sweepItemAbort
	}
	return sweepItemNext
}

func (s *Service) finishSweepSmokeReport(ctx context.Context, t sweepTarget, rec *SweepRecord, it *SweepItem) (bool, sweepItemOutcome) {
	res, err := t.Report(ctx, it.SmokeRunPath)
	if ctx.Err() != nil {
		return false, sweepItemCancelled
	}
	it.SmokeReportPath, it.SmokeRunID = res.ReportPath, cmp.Or(it.SmokeRunID, res.RunID)
	it.Exclusivity = mergeExclusivity(it.Exclusivity, res.Exclusivity)
	if err != nil {
		return false, s.failOrBlockSmoke(t, rec, it, SweepSmokeReasonQualityMissing, err)
	}
	m := res.Metrics
	it.SmokeMetrics = &m
	minRate := cmp.Or(rec.SmokeMinPassRate, SweepDefaultSmokeMinPassRate)
	reason := ""
	if m.Passed == nil || m.Valid == nil || *m.Valid <= 0 || (m.QualityComplete != nil && !*m.QualityComplete) {
		reason = SweepSmokeReasonQualityMissing
	} else if float64(*m.Passed)/float64(*m.Valid) < minRate {
		reason = SweepSmokeReasonBelowThreshold
	}
	if reason != "" {
		it.Status, it.SmokePassed, it.SmokeReason, it.FinishedAt = SweepItemSmokeBlocked, false, reason, now()
		if !s.persistSweep(rec) {
			return false, sweepItemAbort
		}
		return false, sweepItemNext
	}
	it.SmokePassed, it.SmokeReason = true, ""
	if !s.persistSweep(rec) {
		return false, sweepItemAbort
	}
	return true, sweepItemNext
}

func mergeExclusivity(cur, next string) string {
	if next == "" {
		return cur
	}
	if cur == "" {
		return next
	}
	return mergeExclusivityStatus(cur, next)
}

func (s *Service) pollUntil(ctx context.Context, interval time.Duration, check func() bool) bool {
	wake, unsub := s.subscribeBusWake()
	defer unsub()
	tk := time.NewTicker(interval)
	defer tk.Stop()
	for {
		if check() {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-wake:
		case <-tk.C:
		}
	}
}

func (s *Service) noteSweepRun(rec *SweepRecord, it *SweepItem, runID, runPath *string, task RunTask) bool {
	if id := str(task.RunId); id != "" && runID != nil {
		*runID = id
	}
	it.Exclusivity = mergeExclusivity(it.Exclusivity, task.Exclusivity)
	if p := str(task.RunPath); p != "" && runPath != nil && p != *runPath {
		*runPath = p
		return s.persistSweepItem(rec, it)
	}
	return true
}

func (s *Service) waitSweepRun(ctx context.Context, t sweepTarget, rec *SweepRecord, it *SweepItem, taskID string, runID, runPath *string) (RunTask, sweepItemOutcome) {
	var outTask RunTask
	var outRes sweepItemOutcome
	done := s.pollUntil(ctx, 50*time.Millisecond, func() bool {
		task, ok := t.RunTask(taskID)
		if !ok {
			outTask, outRes = RunTask{State: "failed", Error: Err("run_incomplete")}, sweepItemNext
			return true
		}
		if !s.noteSweepRun(rec, it, runID, runPath, task) {
			t.CancelRun(taskID)
			s.awaitSweepRunTerminal(t, taskID)
			outTask, outRes = task, sweepItemAbort
			return true
		}
		if terminal(task.State) {
			outTask, outRes = task, sweepItemNext
			if ctx.Err() != nil && task.State == "cancelled" {
				outRes = sweepItemCancelled
			}
			return true
		}
		return false
	})
	if done {
		return outTask, outRes
	}
	t.CancelRun(taskID)
	final, stopped := s.awaitSweepRunTerminal(t, taskID)
	s.noteSweepRun(rec, it, runID, runPath, final)
	if !stopped {
		it.Status, it.Error, it.FinishedAt = SweepItemFailed, Err("run_stop_timeout"), now()
		s.persistSweepItem(rec, it)
		return final, sweepItemAbort
	}
	return final, sweepItemCancelled
}

func (s *Service) awaitSweepRunTerminal(t sweepTarget, taskID string) (RunTask, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), sweepStopTimeout)
	defer cancel()
	var out RunTask
	ok := s.pollUntil(ctx, 25*time.Millisecond, func() bool {
		task, found := t.RunTask(taskID)
		if !found || terminal(task.State) {
			out = task
			return true
		}
		return false
	})
	return out, ok
}

func (s *Service) stopSweepService(t sweepTarget, rec *SweepRecord, it *SweepItem, serviceID string) bool {
	closing := s.Closing()
	stopCtx, cancel := context.WithTimeout(context.Background(), pick(closing, sweepShutdownStopTimeout, sweepStopTimeout))
	defer cancel()
	if !closing && s.ctx != nil {
		var mu sync.Mutex
		var timer *time.Timer
		stopWatch := context.AfterFunc(s.ctx, func() {
			mu.Lock()
			if stopCtx.Err() == nil {
				timer = time.AfterFunc(sweepShutdownStopTimeout, cancel)
			}
			mu.Unlock()
		})
		defer func() {
			stopWatch()
			mu.Lock()
			if timer != nil {
				timer.Stop()
			}
			mu.Unlock()
		}()
	}
	if err := t.StopService(stopCtx, rec.ID, serviceID); err != nil {
		if it.Status != SweepItemFailed {
			it.Status, it.Error, it.FinishedAt = SweepItemFailed, err, now()
		}
		s.persistSweepItem(rec, it)
		return false
	}
	return true
}

// --- Targets, Node Coordination & Hardware Capture ---

type sweepCallerKey struct{}

type sweepClaim struct {
	id     string
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
}

type sweepPlanSource struct {
	platform string
	engines  []EngineAsset
	models   []ModelAsset
	budget   func(StandaloneStartRequest) ServiceMemoryBudget
}

type sweepReport struct {
	ReportPath, RunID, Exclusivity string
	Metrics                        ReportCompareMetrics
	HasTuningSnapshot              bool
	StartupObs, MeasurementContext map[string]any
}

type sweepTarget interface {
	Online() bool
	PreflightItem(req StandaloneStartRequest) *ApiError
	PlanItems(base StandaloneStartRequest, axes []SweepAxis) ([]SweepPlanItem, *ApiError)
	StartService(ctx context.Context, sweepID string, req StandaloneStartRequest) (EngineState, []string, *ApiError)
	WaitReady(ctx context.Context, serviceID string) (EngineState, *ApiError)
	LogTail(serviceID string) []string
	StartRun(ctx context.Context, sweepID string, svc EngineState, req StandaloneStartRequest, bundle, reasoning string) (string, *ApiError)
	RunTask(taskID string) (RunTask, bool)
	CancelRun(taskID string)
	RunComplete(runPath string) (bool, *ApiError)
	Report(ctx context.Context, runPath string) (sweepReport, *ApiError)
	StopService(ctx context.Context, sweepID, serviceID string) *ApiError
}

func withSweepCaller(ctx context.Context, sweepID string) context.Context {
	return context.WithValue(ctx, sweepCallerKey{}, sweepID)
}
func isLocalNode(nodeID string) bool { return nodeID == "" || nodeID == LocalNodeID }

func (s *Service) subscribeBusWake() (<-chan struct{}, func()) {
	if s != nil && s.Bus != nil {
		w, u, _ := s.Bus.Subscribe()
		return w, u
	}
	return nil, func() {}
}

func (s *Service) nodeSweepGuard(ctx context.Context, nodeID string) *ApiError {
	caller, _ := ctx.Value(sweepCallerKey{}).(string)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activeSweep != "" && s.activeSweepNode == nodeID && caller != s.activeSweep {
		return Conflict("sweep_active")
	}
	return nil
}

func (s *Service) sweepTargetFor(nodeID string) sweepTarget {
	if s.sweepTarget != nil {
		return s.sweepTarget
	}
	if isLocalNode(nodeID) {
		return localSweepTarget{s: s}
	}
	return remoteSweepTarget{s: s, nodeID: nodeID}
}

func (s *Service) onlineNode(nodeID string) (NodeSnapshot, *ApiError) {
	snap, err := s.Node(nodeID)
	if err != nil {
		return NodeSnapshot{}, err
	}
	if !snap.Online {
		return snap, Err("node_offline")
	}
	return snap, nil
}

func (src sweepPlanSource) engine(name string) (EngineAsset, bool) {
	if i := slices.IndexFunc(src.engines, func(e EngineAsset) bool { return e.Name == name }); i >= 0 && name != "" {
		return src.engines[i], true
	}
	return EngineAsset{}, false
}

func (src sweepPlanSource) model(name string) (ModelAsset, bool) {
	if i := slices.IndexFunc(src.models, func(m ModelAsset) bool { return m.Name == name }); i >= 0 && name != "" {
		return src.models[i], true
	}
	return ModelAsset{}, false
}

func serviceLabel(st EngineState) string {
	return cmp.Or(st.ServiceID, ServiceIDFor(cmp.Or(st.ModelName, filepath.Base(st.Model)), cmp.Or(st.EngineName, st.Executable, st.Family, st.Candidate)))
}

func (s *Service) sweepBusyServicesLocked() []string {
	var busy []string
	for id, e := range s.services {
		if e != nil && isActiveServiceState(e.state.State) {
			busy = append(busy, pickStr(id == primaryEngineServiceKey, serviceLabel(e.state), id))
		}
	}
	for id := range s.preparingServices {
		busy = append(busy, id)
	}
	slices.Sort(busy)
	return slices.Compact(busy)
}

func remoteSweepBusy(snap NodeSnapshot) ([]string, bool) {
	var busy []string
	for _, svc := range snap.Services {
		if isActiveServiceState(svc.State) {
			busy = append(busy, serviceLabel(svc))
		}
	}
	slices.Sort(busy)
	return slices.Compact(busy), slices.ContainsFunc(snap.Jobs, func(j RemoteNodeJob) bool { return !terminal(j.Task.State) })
}

func sweepServicesRunningErr(busy []string) *ApiError {
	e := Conflict("sweep_services_running")
	e.Details["services"] = busy
	return e
}

func (s *Service) claimSweepOn(id, nodeID string, stopRunning bool, confirmedStop ...string) (*sweepClaim, *ApiError) {
	local := isLocalNode(nodeID)
	var remoteBusy []string
	var remoteRuns bool
	if !local {
		snap, err := s.onlineNode(nodeID)
		if err != nil {
			return nil, err
		}
		remoteBusy, remoteRuns = remoteSweepBusy(snap)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.closing:
		return nil, Err("service_closing")
	case s.activeSweep != "":
		return nil, Conflict("sweep_active")
	case local && s.runsActiveLocked(), remoteRuns:
		return nil, Err("run_active")
	case local && (s.orphan != nil || len(s.orphanedServices) > 0):
		return nil, Err("engine_orphaned")
	}
	busy := remoteBusy
	if local {
		busy = s.sweepBusyServicesLocked()
	}
	if len(busy) > 0 && (!stopRunning || slices.ContainsFunc(busy, func(b string) bool { return !slices.Contains(confirmedStop, b) })) {
		return nil, sweepServicesRunningErr(busy)
	}
	ctx, cancel := context.WithCancel(s.ctx)
	c := &sweepClaim{id: id, ctx: ctx, cancel: cancel, done: make(chan struct{})}
	s.activeSweep, s.activeSweepNode, s.sweepCancel, s.sweepDone, s.sweepUserCancelled = id, cmp.Or(nodeID, LocalNodeID), cancel, c.done, false
	return c, nil
}

func (s *Service) releaseSweep(id string) {
	s.mu.Lock()
	if s.activeSweep == id {
		s.activeSweep, s.activeSweepNode, s.sweepCancel, s.sweepUserCancelled = "", "", nil, false
	}
	s.mu.Unlock()
}

func (s *Service) abortClaim(c *sweepClaim) { s.releaseSweep(c.id); c.cancel(); close(c.done) }

func (c *sweepClaim) prepareContext(caller context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(c.ctx)
	unreg := context.AfterFunc(caller, cancel)
	return ctx, func() { unreg(); cancel() }
}

func (s *Service) clearNodeForSweepChangedOn(ctx context.Context, nodeID, sweepID string, stopRunning bool, confirmedStop []string) (bool, *ApiError) {
	busyOf := func() ([]string, *ApiError) {
		if isLocalNode(nodeID) {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.sweepBusyServicesLocked(), nil
		}
		snap, err := s.onlineNode(nodeID)
		if err != nil {
			return nil, err
		}
		b, _ := remoteSweepBusy(snap)
		return b, nil
	}
	stoppedAny := false
	if stopRunning {
		busy, err := busyOf()
		if err != nil {
			return false, err
		}
		if slices.ContainsFunc(busy, func(b string) bool { return !slices.Contains(confirmedStop, b) }) {
			return false, sweepServicesRunningErr(busy)
		}
		if len(busy) > 0 {
			if isLocalNode(nodeID) {
				err = s.stopActiveServicesAndWait(ctx, sweepID)
			} else {
				err = s.stopRemoteServicesForSweep(ctx, nodeID, sweepID)
			}
			if err != nil {
				return false, err
			}
			stoppedAny = true
		}
	}
	if busy, err := busyOf(); err != nil {
		return false, err
	} else if len(busy) > 0 {
		return false, sweepServicesRunningErr(busy)
	}
	return stoppedAny, nil
}

func (s *Service) sweepPlanSourceFor(nodeID string) (sweepPlanSource, *ApiError) {
	if isLocalNode(nodeID) {
		reg := s.registry()
		src := sweepPlanSource{platform: CurrentPlatform(), budget: func(r StandaloneStartRequest) ServiceMemoryBudget {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.checkServiceMemoryBudgetWithArgsLocked(r.Model, r.Engine, r.ContextSize, r.GPULayers, r.ExtraArgs, reg)
		}}
		for _, e := range reg.engines {
			a := e.publicEngine()
			a.Family = s.resolveEngineFamilyFast(&e)
			src.engines = append(src.engines, a)
		}
		for _, m := range reg.models {
			src.models = append(src.models, m.publicModel())
		}
		return src, nil
	}
	snap, err := s.onlineNode(nodeID)
	if err != nil {
		return sweepPlanSource{}, err
	}
	reg, _, _ := projectNodeRegistry(snap)
	src := sweepPlanSource{platform: snap.Record.Platform, engines: reg.Engines, models: reg.Models}
	src.budget = func(r StandaloneStartRequest) ServiceMemoryBudget {
		m, okM := src.model(r.Model)
		e, _ := src.engine(r.Engine)
		hw := parseHardwareMemoryBudget(snap.DeviceSnapshot.Snapshot, isCPUOnlyGPULayers(r.GPULayers) || ComputeBackendClass(e.Backend) == "cpu")
		poolAvail := func(h catalog.MemoryPool) float64 {
			var freed float64
			for _, svc := range snap.Services {
				if (h.Unified || h.UsingHostPool) && isActiveServiceState(svc.State) && serviceUsesMemoryPool(h, svc.GPULayers) {
					gb, _, _ := ServiceMemoryUsage(svc)
					freed += gb
				}
			}
			return effectiveAvailableMemoryGB(h, freed, 0)
		}
		avail := poolAvail(hw)
		pinsGL := false
		for _, sp := range collectRunParamSpans(r.ExtraArgs, []runParamSpec{gpuLayerSpec})[gpuLayerSpec.key] {
			if sp.valid {
				pinsGL = !strings.EqualFold(sp.val, "auto")
			}
		}
		if hw.Known && !hw.Unified && !hw.UsingHostPool && r.GPULayers == nil && isLlamaFamily(e.Family) && !pinsGL {
			if host := parseHardwareMemoryBudget(snap.DeviceSnapshot.Snapshot, true); host.Known {
				avail = roundMemoryGB(avail + poolAvail(host))
			}
		}
		out := ServiceMemoryBudget{TotalGB: hw.TotalGB, AvailableGB: avail, RemainingGB: roundMemoryGB(avail), Enough: true}
		if okM && hw.Known {
			if sz := m.EffectiveMemoryBytes(); sz != nil && *sz > 0 {
				_, _, est, ok := EstimateModelWeightsAndKVGBWithArch(*sz, r.ContextSize, ExtraArgsKVFactor(cmp.Or(e.Family, "llama-cpp"), r.ExtraArgs), m.KVArch())
				out.EstimatedGB, out.Known, out.Enough = est, ok, !ok || est <= avail+1e-6
			}
		}
		return out
	}
	return src, nil
}

func sweepContextError(ctx context.Context) *ApiError {
	return Err(pickStr(errors.Is(ctx.Err(), context.DeadlineExceeded), "device_check_timeout", "cancelled"))
}

func buildSweepHardware(dev DeviceResponse, minTime time.Time, osName, arch string, names []string, vers map[string]string) (SweepHardware, bool) {
	if dev.Refreshing || dev.LastError != nil || dev.CapturedAt == nil {
		return SweepHardware{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, *dev.CapturedAt)
	if err != nil || at.Before(minTime) {
		return SweepHardware{}, false
	}
	hw := extractHardware(dev.Snapshot)
	if hw == nil {
		return SweepHardware{}, false
	}
	out := SweepHardware{Hardware: hw, CapturedAt: *dev.CapturedAt, OS: osName, Arch: arch}
	if len(names) == 1 {
		out.EngineVersion = vers[names[0]]
	} else {
		out.EngineVersions = vers
	}
	return out, true
}

func (s *Service) sweepNodePlatformVersions(nodeID string, names []string) (osName, arch string, vers map[string]string, ok bool) {
	if len(names) == 0 {
		return "", "", nil, false
	}
	var engines []EngineAsset
	if isLocalNode(nodeID) {
		osName, arch, engines = goruntime.GOOS, goruntime.GOARCH, s.Registry().Engines
	} else {
		snap, err := s.Node(nodeID)
		if err != nil {
			return "", "", nil, false
		}
		reg, _, _ := projectNodeRegistry(snap)
		osName, arch, _ = strings.Cut(snap.Record.Platform, "/")
		engines = reg.Engines
	}
	vers = make(map[string]string, len(names))
	for _, n := range names {
		i := slices.IndexFunc(engines, func(e EngineAsset) bool { return e.Name == n })
		if i < 0 {
			return "", "", nil, false
		}
		vers[n] = engines[i].Version
	}
	return osName, arch, vers, true
}

func (s *Service) captureSweepHardwareRecentOn(ctx context.Context, nodeID string, names []string) (SweepHardware, bool, *ApiError) {
	if ctx.Err() != nil {
		return SweepHardware{}, false, sweepContextError(ctx)
	}
	cutoff := time.Now().Add(-sweepRecentDeviceMaxAge)
	if isLocalNode(nodeID) {
		osName, arch, vers, ok := s.sweepNodePlatformVersions(nodeID, names)
		if !ok {
			return SweepHardware{}, false, Err("not_found")
		}
		s.mu.Lock()
		noBusy := len(s.sweepBusyServicesLocked()) == 0
		s.mu.Unlock()
		if noBusy {
			if out, ok := buildSweepHardware(s.Device(), cutoff, osName, arch, names, vers); ok {
				return out, false, nil
			}
		}
	} else if snap, err := s.onlineNode(nodeID); err == nil {
		if busy, _ := remoteSweepBusy(snap); len(busy) == 0 {
			if osName, arch, vers, ok := s.sweepNodePlatformVersions(nodeID, names); ok {
				if out, ok := buildSweepHardware(snap.DeviceSnapshot, cutoff, osName, arch, names, vers); ok {
					return out, false, nil
				}
			}
		}
	}
	hw, err := s.captureSweepHardwareOn(ctx, nodeID, names, time.Now())
	return hw, true, err
}

func (s *Service) captureSweepHardwareOn(ctx context.Context, nodeID string, names []string, after time.Time) (SweepHardware, *ApiError) {
	if ctx.Err() != nil {
		return SweepHardware{}, sweepContextError(ctx)
	}
	isRef := func(e *ApiError) bool {
		return e != nil && e.Code == "conflict" && e.Details["reason"] == "refresh_in_progress"
	}
	var dev DeviceResponse
	if isLocalNode(nodeID) {
		if _, _, _, ok := s.sweepNodePlatformVersions(nodeID, names); !ok {
			return SweepHardware{}, Err("not_found")
		}
		await := func() *ApiError {
			if !s.pollUntil(ctx, 100*time.Millisecond, func() bool { dev = s.Device(); return !dev.Refreshing }) {
				return sweepContextError(ctx)
			}
			return nil
		}
		if err := await(); err != nil {
			return SweepHardware{}, err
		}
		if err := s.RefreshDevice(); err != nil && !isRef(err) {
			return SweepHardware{}, err
		}
		if err := cmp.Or(await(), dev.LastError); err != nil {
			return SweepHardware{}, err
		}
	} else {
		var err *ApiError
		if !s.pollUntil(ctx, 200*time.Millisecond, func() bool { dev, err = s.RefreshNodeDevice(ctx, nodeID); return !isRef(err) }) {
			return SweepHardware{}, sweepContextError(ctx)
		}
		if err != nil {
			return SweepHardware{}, err
		}
		after = after.Add(-time.Second)
	}
	osName, arch, vers, ok := s.sweepNodePlatformVersions(nodeID, names)
	if !ok {
		return SweepHardware{}, Err("not_found")
	}
	out, ok := buildSweepHardware(dev, after, osName, arch, names, vers)
	if !ok {
		return SweepHardware{}, Err("device_check_unavailable")
	}
	return out, nil
}

func populateSweepReportFromIndex(out sweepReport, idx *ReportIndex, err *ApiError) (sweepReport, *ApiError) {
	if err != nil {
		return out, err
	}
	if idx == nil || len(idx.Runs) != 1 {
		return out, reportUnreadable()
	}
	out.RunID, out.Metrics = idx.Runs[0].Source.RunID, metricsForReportRun(idx.Runs[0])
	return out, nil
}

type localSweepTarget struct{ s *Service }

func (localSweepTarget) Online() bool { return true }
func (t localSweepTarget) PlanItems(base StandaloneStartRequest, axes []SweepAxis) ([]SweepPlanItem, *ApiError) {
	p, err := t.s.PlanSweep(SweepPlanRequest{Base: base, Axes: axes})
	return p.Items, err
}
func (t localSweepTarget) LogTail(serviceID string) []string {
	l, _ := t.s.ServiceLogTail(serviceID, 40)
	return l
}
func (t localSweepTarget) CancelRun(taskID string) { _, _ = t.s.CancelRun(taskID) }
func (t localSweepTarget) StopService(ctx context.Context, sweepID, serviceID string) *ApiError {
	return t.s.stopManagedServiceAndWait(ctx, serviceID, sweepID)
}

func (t localSweepTarget) PreflightItem(req StandaloneStartRequest) *ApiError {
	if _, _, err := t.s.sweepsRootDir(); err != nil {
		return err
	}
	statOK := func(p string) bool { _, err := os.Stat(p); return p != "" && err == nil }
	reg := t.s.registry()
	eng, ok := findRegistryEntry(reg.engines, req.Engine)
	if !ok || (cmp.Or(eng.path, eng.engine.Path) != "" && !statOK(cmp.Or(eng.path, eng.engine.Path))) {
		return Err("not_found")
	}
	if eng.installation != "" {
		exe, ok := expectedEngineExecutable(eng)
		if !ok || !statOK(eng.installation) || !statOK(exe) {
			return Err("not_found")
		}
	}
	mod, ok := findRegistryEntry(reg.models, req.Model)
	if !ok || !mod.model.Available || !statOK(cmp.Or(mod.path, mod.model.Path)) {
		return Err("not_found")
	}
	return nil
}

func (t localSweepTarget) StartService(ctx context.Context, sweepID string, req StandaloneStartRequest) (EngineState, []string, *ApiError) {
	st, startup, err := t.s.startStandalone(ctx, req, sweepID)
	if err != nil {
		return st, nil, err
	}
	if startup.Path == "" {
		return st, nil, Err("engine_candidate_mismatch")
	}
	return st, append([]string{startup.Path}, startup.Args...), nil
}

func (t localSweepTarget) WaitReady(ctx context.Context, serviceID string) (EngineState, *ApiError) {
	var out EngineState
	var outErr *ApiError
	if !t.s.pollUntil(ctx, 200*time.Millisecond, func() bool {
		st, ok := t.s.ManagedService(serviceID)
		if !ok {
			out, outErr = EngineState{}, Err("engine_start_failed")
			return true
		}
		if st.State == "running" {
			out, outErr = st, nil
			return true
		}
		if st.State != "starting" {
			out, outErr = st, cmp.Or(st.Error, Err("engine_start_failed"))
			return true
		}
		return false
	}) {
		return out, Err("cancelled")
	}
	return out, outErr
}

func (t localSweepTarget) StartRun(ctx context.Context, sweepID string, svc EngineState, req StandaloneStartRequest, bundle, reasoning string) (string, *ApiError) {
	cands, err := t.s.PrepareLocalCandidates(ctx, LocalCandidateRequest{
		ModelName: req.Model, EngineName: req.Engine, Bundles: []string{cmp.Or(strings.TrimSpace(bundle), SweepBundle)},
		ServicePID: svc.Pid, Endpoint: svc.Endpoint, ReasoningMode: reasoning,
	})
	if err != nil {
		return "", err
	}
	ex := svc
	tasks, err := t.s.StartCandidateRuns(CandidateRunsRequest{Candidates: cands, AllowSingleBundle: true, ExistingService: &ex, SweepID: sweepID})
	if err != nil {
		return "", err
	}
	if len(tasks) != 1 {
		return "", Err("candidate_mismatch")
	}
	return tasks[0].TaskId, nil
}

func (t localSweepTarget) RunTask(taskID string) (RunTask, bool) {
	tasks := t.s.RunTasks()
	if i := slices.IndexFunc(tasks, func(rt RunTask) bool { return rt.TaskId == taskID }); i >= 0 {
		return tasks[i], true
	}
	return RunTask{}, false
}

func (t localSweepTarget) RunComplete(runPath string) (bool, *ApiError) {
	h, err := t.s.scan(t.s.userSettings())
	if err != nil {
		return false, err
	}
	runs := h.StandaloneRuns
	for _, b := range h.Batches {
		runs = append(runs, b.Runs...)
	}
	for _, r := range runs {
		if r.Path == runPath {
			return r.Sealed && r.Status == "complete" && str(r.Completeness) == "complete", nil
		}
	}
	if _, serr := os.Lstat(runPath); !os.IsNotExist(serr) {
		return false, Err("run_unreadable")
	}
	return false, nil
}

func (t localSweepTarget) Report(ctx context.Context, runPath string) (sweepReport, *ApiError) {
	sum, res, err := t.s.createReportDetailed(ctx, CreateReportRequest{RunPaths: []string{runPath}}, ReportEventSourceSweep)
	if err != nil {
		return sweepReport{}, err
	}
	out := sweepReport{ReportPath: sum.Path, Exclusivity: t.s.ReportExclusivity(sum.Path)}
	if len(res.TrialTuning) > 0 {
		out.HasTuningSnapshot, out.StartupObs, out.MeasurementContext = true, res.TrialTuning[0].StartupParameters, res.TrialTuning[0].MeasurementContext
	}
	idx, err := t.s.ReportIndex(sum.Path)
	return populateSweepReportFromIndex(out, idx, err)
}

type remoteSweepTarget struct {
	s      *Service
	nodeID string
}

func (t remoteSweepTarget) Online() bool {
	snap, err := t.s.Node(t.nodeID)
	return err == nil && snap.Online
}
func (t remoteSweepTarget) PlanItems(base StandaloneStartRequest, axes []SweepAxis) ([]SweepPlanItem, *ApiError) {
	p, err := t.s.PlanSweepOn(t.nodeID, SweepPlanRequest{Base: base, Axes: axes})
	return p.Items, err
}

func (t remoteSweepTarget) PreflightItem(req StandaloneStartRequest) *ApiError {
	if _, _, err := t.s.sweepsRootDir(); err != nil {
		return err
	}
	snap, err := t.s.onlineNode(t.nodeID)
	if err != nil {
		return err
	}
	_, _, _, _, _, _, _, err = resolveRemoteServiceAssets(snap, req)
	return err
}

func (t remoteSweepTarget) StartService(ctx context.Context, sweepID string, req StandaloneStartRequest) (EngineState, []string, *ApiError) {
	st, err := t.s.startRemoteService(withSweepCaller(ctx, sweepID), t.nodeID, req, false)
	if err != nil || len(st.Command) == 0 || validateEngineArgsCredentials(st.Command) != nil {
		return st, nil, err
	}
	return st, slices.Clone(st.Command), nil
}

func (t remoteSweepTarget) WaitReady(ctx context.Context, serviceID string) (EngineState, *ApiError) {
	var out EngineState
	var outErr *ApiError
	missingSince := time.Now()
	if !t.s.pollUntil(ctx, remoteSweepPoll, func() bool {
		snap, err := t.s.onlineNode(t.nodeID)
		if err != nil {
			out, outErr = EngineState{}, err
			return true
		}
		idx := slices.IndexFunc(snap.Services, func(s EngineState) bool { return s.ServiceID == serviceID })
		if idx < 0 {
			if time.Since(missingSince) > remoteSweepListGrace {
				out, outErr = EngineState{}, Err("engine_start_failed")
				return true
			}
			return false
		}
		st := snap.Services[idx]
		if st.State == "running" {
			out, outErr = st, nil
			return true
		}
		if st.State != "starting" {
			out, outErr = st, cmp.Or(st.Error, Err("engine_start_failed"))
			return true
		}
		missingSince = time.Now()
		return false
	}) {
		return EngineState{}, Err("cancelled")
	}
	return out, outErr
}

func (t remoteSweepTarget) LogTail(serviceID string) []string {
	ctx, cancel := context.WithTimeout(cmp.Or[context.Context](t.s.ctx, context.Background()), 10*time.Second)
	defer cancel()
	if text, err := t.s.GetNodeServiceLogs(ctx, t.nodeID, serviceID, 40); err == nil && strings.TrimSpace(text) != "" {
		return strings.Split(strings.TrimRight(text, "\n"), "\n")
	}
	return nil
}

func (t remoteSweepTarget) StartRun(ctx context.Context, sweepID string, svc EngineState, req StandaloneStartRequest, bundle, reasoning string) (string, *ApiError) {
	task, err := t.s.StartNodeCandidateBenchmark(withSweepCaller(ctx, sweepID), t.nodeID, RemoteCandidateBenchmarkRequest{
		ModelName: req.Model, EngineName: req.Engine, Bundles: []string{cmp.Or(strings.TrimSpace(bundle), SweepBundle)},
		ContextSize: req.ContextSize, ReasoningMode: reasoning, ReuseServiceID: svc.ServiceID,
	})
	return task.TaskId, err
}

func (t remoteSweepTarget) findJob(match func(RemoteNodeJob) bool) (RemoteNodeJob, bool, *ApiError) {
	snap, err := t.s.onlineNode(t.nodeID)
	if err != nil {
		return RemoteNodeJob{}, false, err
	}
	if i := slices.IndexFunc(snap.Jobs, match); i >= 0 {
		return snap.Jobs[i], true, nil
	}
	return RemoteNodeJob{}, false, nil
}

func withRemoteExit(j RemoteNodeJob) RunTask {
	task := j.Task
	if task.State == "done" && task.Exit == nil {
		if comp := cmp.Or(j.Completeness, pickStr(j.RemoteReportID != "", "complete", "")); comp != "" {
			task.Exit = &RunExit{ExitCode: 0, Completeness: &comp}
		}
	}
	return task
}

func (t remoteSweepTarget) RunTask(taskID string) (RunTask, bool) {
	j, ok, err := t.findJob(func(j RemoteNodeJob) bool { return j.Task.TaskId == taskID })
	return withRemoteExit(j), ok && err == nil
}

func (t remoteSweepTarget) CancelRun(taskID string) {
	ctx, cancel := context.WithTimeout(cmp.Or[context.Context](t.s.ctx, context.Background()), 10*time.Second)
	defer cancel()
	_, _ = t.s.CancelNodeBenchmark(ctx, t.nodeID, taskID)
}

func (t remoteSweepTarget) RunComplete(runPath string) (bool, *ApiError) {
	j, ok, err := t.findJob(func(j RemoteNodeJob) bool { return runPath != "" && str(j.Task.RunPath) == runPath })
	if err != nil {
		return false, err
	}
	task := withRemoteExit(j)
	return ok && task.State == "done" && task.Exit != nil && task.Exit.ExitCode == 0 && str(task.Exit.Completeness) == "complete" && j.RemoteReportID != "", nil
}

func (t remoteSweepTarget) Report(ctx context.Context, runPath string) (sweepReport, *ApiError) {
	var j RemoteNodeJob
	var outErr *ApiError
	deadline := time.Now().Add(remoteSweepReportGrace)
	if !t.s.pollUntil(ctx, remoteSweepPoll, func() bool {
		found, ok, err := t.findJob(func(j RemoteNodeJob) bool { return runPath != "" && str(j.Task.RunPath) == runPath })
		if err != nil {
			outErr = err
			return true
		}
		if ok && found.RemoteReportID != "" {
			j = found
			return true
		}
		if time.Now().After(deadline) {
			outErr = reportUnreadable()
			return true
		}
		return false
	}) {
		return sweepReport{}, Err("cancelled")
	}
	if outErr != nil {
		return sweepReport{}, outErr
	}
	out := sweepReport{ReportPath: RemoteReportReference(t.nodeID, j.RemoteReportID), Exclusivity: j.Task.Exclusivity}
	if !t.s.hasCachedRemoteReport(t.nodeID, j.RemoteReportID) {
		if _, err := t.s.SyncNodeReport(ctx, t.nodeID, j.RemoteReportID); err != nil {
			return out, err
		}
	}
	idx, err := t.s.RemoteReportIndex(t.nodeID, j.RemoteReportID)
	return populateSweepReportFromIndex(out, idx, err)
}

func (t remoteSweepTarget) StopService(ctx context.Context, sweepID, serviceID string) *ApiError {
	if _, err := t.s.StopNodeService(withSweepCaller(ctx, sweepID), t.nodeID, serviceID); err != nil && err.Code != "not_found" {
		return err
	}
	var outErr *ApiError
	if !t.s.pollUntil(ctx, remoteSweepPoll, func() bool {
		snap, err := t.s.onlineNode(t.nodeID)
		if err != nil {
			outErr = err
			return true
		}
		idx := slices.IndexFunc(snap.Services, func(s EngineState) bool { return s.ServiceID == serviceID })
		return idx < 0 || !isActiveServiceState(snap.Services[idx].State)
	}) {
		return Err("engine_stop_failed")
	}
	return outErr
}

func (s *Service) stopRemoteServicesForSweep(ctx context.Context, nodeID, sweepID string) *ApiError {
	snap, err := s.onlineNode(nodeID)
	if err != nil {
		return err
	}
	var ids []string
	for _, svc := range snap.Services {
		if isActiveServiceState(svc.State) {
			ids = append(ids, svc.ServiceID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	t, errs := remoteSweepTarget{s: s, nodeID: nodeID}, make([]*ApiError, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Go(func() { errs[i] = t.StopService(ctx, sweepID, id) })
	}
	wg.Wait()
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

// --- Tuning Classification, Paired Flips & SQLite Ledger ---

func sweepItemFamily(rec SweepRecord, it SweepItem) string {
	return cmp.Or(strings.TrimSpace(it.Family), strings.TrimSpace(rec.Family))
}

func annotateSweepItemArgs(family string, it *SweepItem) {
	if it != nil {
		cls := tuning.ClassifyArgs(family, it.Request.ExtraArgs)
		it.Lossy, it.LossyReasons = cls.Lossy, cls.Reasons
	}
}

func (s *Service) collectSweepItemTuningWithReport(rec *SweepRecord, it *SweepItem, rep *sweepReport) {
	if rec == nil || it == nil {
		return
	}
	fam := sweepItemFamily(*rec, *it)
	annotateSweepItemArgs(fam, it)
	it.ParamMismatchCount, it.ParamUnverifiedCount, it.NoiseStatus, it.NoiseReasons = 0, 0, "", nil
	portInt := it.Exclusivity == ExclusivityExternal
	var startupObs, mc map[string]any
	if isLocalNode(rec.NodeID) {
		if rep != nil && rep.HasTuningSnapshot {
			startupObs, mc = rep.StartupObs, rep.MeasurementContext
		} else if rp := strings.TrimSpace(it.RunPath); rp != "" {
			if st, serr := os.Stat(rp); serr == nil && st.IsDir() {
				if td, err := analysis.ReadTrial(rp, analysis.ReadTrialOptions{AllowUnsealed: true}); err == nil && td != nil {
					if td.Evidence != nil {
						startupObs, _ = td.Evidence.Observation("startup_parameters", "pre_idle", "")
					}
					if td.Summary != nil {
						mc, _ = td.Summary["measurement_context"].(map[string]any)
					}
				}
			}
		}
		if len(startupObs) > 0 {
			it.ParamMismatchCount, it.ParamUnverifiedCount = startupParamCounts(startupObs)
			cls := tuning.ClassifyObserved(fam, it.Request.ExtraArgs, startupObs)
			it.Lossy, it.LossyReasons = cls.Lossy, cls.Reasons
		}
	}
	if len(mc) > 0 || portInt {
		assessor := tuning.AssessNoise
		if s != nil && s.noiseAssessor != nil {
			assessor = s.noiseAssessor
		}
		sig := tuning.NoiseSignalsFromMeasurementContext(mc)
		sig.PortInterfered = portInt
		a := assessor(sig)
		it.NoiseStatus, it.NoiseReasons = a.Status, a.Reasons
	}
}

func startupParamCounts(obs map[string]any) (mismatch, unverified int) {
	if sum, ok := obs["summary"].(map[string]any); ok {
		if m, u := integer(sum["mismatch_count"]), integer(sum["unverified_count"]); m != nil || u != nil {
			if m != nil {
				mismatch = max(int(*m), 0)
			}
			if u != nil {
				unverified = max(int(*u), 0)
			}
			return mismatch, unverified
		}
	}
	if params, ok := obs["parameters"].(map[string]any); ok {
		for _, raw := range params {
			if e, ok := raw.(map[string]any); ok {
				if e["status"] == "mismatch" {
					mismatch++
				} else if e["status"] == "unverified" {
					unverified++
				}
			}
		}
	}
	return mismatch, unverified
}

func sweepBaselineIndex(rec SweepRecord, target SweepItem, usable func(SweepItem) bool) (int, bool) {
	if !rec.IsCombo() {
		noArgsIdx, zeroIdx := -1, -1
		for _, it := range rec.Items {
			if !usable(it) {
				continue
			}
			if it.Index == 0 && len(it.Request.ExtraArgs) == 0 {
				return 0, true
			}
			if len(it.Request.ExtraArgs) == 0 && (noArgsIdx < 0 || it.Index < noArgsIdx) {
				noArgsIdx = it.Index
			}
			if it.Index == 0 {
				zeroIdx = 0
			}
		}
		if noArgsIdx >= 0 {
			return noArgsIdx, true
		}
		return zeroIdx, zeroIdx >= 0
	}
	sameCombo := func(it SweepItem) bool {
		return it.Request.Engine == target.Request.Engine && it.Request.Model == target.Request.Model
	}
	if target.Parent != nil {
		if i := slices.IndexFunc(rec.Items, func(it SweepItem) bool {
			return it.Index == *target.Parent && it.Index != target.Index && sameCombo(it) && usable(it)
		}); i >= 0 {
			return rec.Items[i].Index, true
		}
	}
	if target.Round == sweepComboRound {
		return 0, false
	}
	bestR1, bestNoArgs := -1, -1
	for _, it := range rec.Items {
		if it.Index == target.Index || !sameCombo(it) || !usable(it) {
			continue
		}
		if it.Round == sweepComboRound && (bestR1 < 0 || it.Index < bestR1) {
			bestR1 = it.Index
		}
		if len(it.Request.ExtraArgs) == 0 && (bestNoArgs < 0 || it.Index < bestNoArgs) {
			bestNoArgs = it.Index
		}
	}
	return pick(bestR1 >= 0, bestR1, bestNoArgs), bestR1 >= 0 || bestNoArgs >= 0
}

func (s *Service) refreshSweepPairedFlips(rec *SweepRecord) {
	if rec == nil || len(rec.Items) == 0 {
		return
	}
	selectQ := func(runIDs []string, quals []map[string]string, rid string) map[string]string {
		if len(quals) == 0 {
			return nil
		}
		idx := 0
		if want := strings.TrimSpace(rid); want != "" {
			if i := slices.IndexFunc(runIDs, func(id string) bool { return strings.TrimSpace(id) == want }); i >= 0 {
				idx = i
			}
		}
		if idx < len(quals) {
			return quals[idx]
		}
		return nil
	}
	casesByIdx := make(map[int]map[string]string, len(rec.Items))
	for _, it := range rec.Items {
		ref := strings.TrimSpace(it.ReportPath)
		if it.Status != SweepItemDone || ref == "" || s == nil {
			continue
		}
		var q map[string]string
		if strings.HasPrefix(ref, remoteReportRefPrefix) {
			if parts := strings.Split(strings.TrimPrefix(ref, remoteReportRefPrefix), "/"); len(parts) == 2 {
				if idx, err := s.RemoteReportIndex(parts[0], parts[1]); err == nil && idx != nil {
					meta := buildStudioReportMeta(*idx)
					q = selectQ(meta.runIDs, meta.caseQualities, it.RunID)
				}
			}
		} else {
			sp, _ := s.resolveReportStudioJSON(ref)
			if sp == "" {
				if info, err := os.Stat(ref); err == nil {
					if info.IsDir() {
						sp = filepath.Join(ref, "studio.json")
					} else if strings.HasSuffix(strings.ToLower(ref), ".json") {
						sp = ref
					}
				}
			}
			if sp != "" {
				if st, err := os.Stat(sp); err == nil && st.Mode().IsRegular() {
					if meta, _, err := s.loadStudioReportMeta(reportCacheKey(sp), st, true, false); err == nil {
						q = selectQ(meta.runIDs, meta.caseQualities, it.RunID)
					}
				}
			}
		}
		if len(q) > 0 {
			casesByIdx[it.Index] = q
		}
	}
	usable := func(it SweepItem) bool { return it.Status == SweepItemDone && len(casesByIdx[it.Index]) > 0 }
	for i := range rec.Items {
		if it := &rec.Items[i]; it.Status == SweepItemDone {
			if baseIdx, ok := sweepBaselineIndex(*rec, *it, usable); ok && it.Index != baseIdx {
				it.PairedFlips = tuning.ComputePairedFlips(casesByIdx[baseIdx], casesByIdx[it.Index])
			} else {
				it.PairedFlips = nil
			}
		}
	}
}

func (s *Service) appendSweepLedger(rec SweepRecord) {
	if s == nil || rec.ID == "" || rec.State != SweepStateCompleted {
		return
	}
	metric := SweepDisplayMetric(rec)
	metricName := cmp.Or(map[string]string{SweepSpeedDecode: "decode_tokens_per_second", SweepSpeedOutput: "output_tokens_per_second"}[metric], metric)
	itemByIdx := make(map[int]SweepItem, len(rec.Items))
	for _, it := range rec.Items {
		itemByIdx[it.Index] = it
	}
	usable := func(it SweepItem) bool { return it.Status == SweepItemDone && it.Metrics != nil }
	var rows []store.TuningLedgerRow
	for _, it := range rec.Items {
		if it.Status != SweepItemDone {
			continue
		}
		variant := fmt.Sprintf("#%d", it.Index+1)
		if len(it.Values) > 0 {
			parts := make([]string, 0, len(it.Values))
			for k, v := range it.Values {
				parts = append(parts, string(k)+"="+v)
			}
			sort.Strings(parts)
			variant += ":" + strings.Join(parts, ",")
		}
		e := tuning.LedgerEntry{
			Definition: tuning.LedgerDefinition, RecordedAt: it.FinishedAt, Source: "sweep", RunID: rec.ID,
			Engine: it.Request.Engine, Family: sweepItemFamily(rec, it), Model: it.Request.Model, Variant: variant,
			ExtraArgs: slices.Clone(it.Request.ExtraArgs), Lossy: it.Lossy, LossyReasons: slices.Clone(it.LossyReasons),
			NoiseStatus: it.NoiseStatus, NoiseReasons: slices.Clone(it.NoiseReasons), SpeedMetric: metricName, PairedFlips: it.PairedFlips,
		}
		if it.Request.ContextSize > 0 {
			e.ContextSize = ptr(it.Request.ContextSize)
		}
		if it.ParamMismatchCount > 0 {
			e.ParamStatus, e.ParamMismatchCount = "mismatch", ptr(int64(it.ParamMismatchCount))
		} else if it.ParamUnverifiedCount > 0 {
			e.ParamStatus, e.ParamMismatchCount = "unverified", ptr(int64(0))
		}
		if sp := SweepSpeedTPS(it.Metrics, metric); sp != nil && !math.IsNaN(*sp) && !math.IsInf(*sp, 0) {
			e.SpeedTPS = ptr(*sp)
		}
		if it.Metrics != nil {
			e.Passed, e.Total = cloneValPtr(it.Metrics.Passed), cloneValPtr(it.Metrics.Valid)
			if p := it.Metrics.PeakMemoryBytes; p != nil && !math.IsNaN(*p) && !math.IsInf(*p, 0) {
				e.PeakMemoryBytes = ptr(int64(math.Round(*p)))
			}
		}
		if baseIdx, ok := sweepBaselineIndex(rec, it, usable); ok && it.Index != baseIdx {
			base := itemByIdx[baseIdx]
			var bp *int64
			if base.Metrics != nil {
				bp = cloneValPtr(base.Metrics.Passed)
			}
			tv := tuning.EvaluateTrialVerdict(tuning.TrialVerdictInput{
				BaseSpeed: SweepSpeedTPS(base.Metrics, metric), CandSpeed: e.SpeedTPS, BasePassed: bp, CandPassed: e.Passed,
				QualityTieTolerance: SweepTieQuestions, NoiseBandPct: tuning.DefaultNoiseBandPct,
				NoiseStatus: tuning.CombineNoiseStatus(base.NoiseStatus, it.NoiseStatus), ParamMismatchCount: base.ParamMismatchCount + it.ParamMismatchCount,
				Lossy: it.Lossy, Flips: it.PairedFlips,
			})
			e.SpeedDeltaPct, e.Verdict, e.VerdictReasons = tv.SpeedDeltaPct, tv.Verdict, tv.Reasons
		} else if it.ParamMismatchCount > 0 {
			e.Verdict, e.VerdictReasons = tuning.VerdictBlocked, []string{"startup_parameter_mismatch"}
		} else if it.NoiseStatus == tuning.NoisePaused {
			e.Verdict, e.VerdictReasons = tuning.VerdictBlocked, []string{"noise_paused"}
		}
		if raw, err := json.Marshal(e); err == nil {
			rows = append(rows, store.TuningLedgerRow{Source: e.Source, RunID: e.RunID, Variant: e.Variant, RecordedAt: e.RecordedAt, Engine: e.Engine, Family: e.Family, Model: e.Model, Verdict: e.Verdict, EntryJSON: string(raw)})
		}
	}
	if len(rows) == 0 {
		return
	}
	_, _ = s.withSweepDB(true, func(ctx context.Context, wdb *store.WorkspaceDB) error {
		if has, err := wdb.HasTuningLedgerRun(ctx, "sweep", rec.ID); err == nil && !has {
			if _, err := wdb.AppendTuningLedgerRows(ctx, rows); err != nil {
				log.Printf("sweep %s: append tuning ledger failed: %v", rec.ID, err)
			}
		}
		return nil
	})
}
