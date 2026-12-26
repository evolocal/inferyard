package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"inferyard/internal/analysis"
	"inferyard/internal/bundles"
	"inferyard/internal/catalog"
	"inferyard/internal/engine"
	"inferyard/internal/store"
	"inferyard/internal/tuning"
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
	sweepSchemaVersion, SweepBundle, SweepSmokeBundle                                                       = 1, "zh-core", "zh-smoke"
	SweepDefaultSpeedFloorTPS, SweepDefaultSmokeMinPassRate, SweepMemoryNoiseBandPct                        = catalog.DefaultSpeedFloorTPS, 0.75, 1.0
	SweepTieQuestions, SweepDefaultPromoteK, SweepMaxItems                                                  = catalog.TieQuestions, 3, 24
	SweepDefaultComboContext, SweepMLXMaxContextSize                                                        = int64(8192), int64(32768)
	sweepComboRound, sweepParamRound, sweepNearestCount                                                     = 1, 2, 3
	sweepStopTimeout, sweepShutdownStopTimeout, sweepHardwareTimeout                                        = 60 * time.Second, 6 * time.Second, 2 * time.Minute
	sweepRecentDeviceMaxAge, remoteSweepPoll                                                                = 10 * time.Second, 500 * time.Millisecond
	remoteSweepListGrace, remoteSweepReportGrace                                                            = 30 * time.Second, 60 * time.Second
	SweepAxisContextSize                                                                      RunParamField = "context_size"
	SweepStateRunning, SweepStateInterrupted, SweepStateCompleted, SweepStateCancelled                      = "running", "interrupted", "completed", "cancelled"
	SweepItemPending, SweepItemExcluded, SweepItemRunning, SweepItemDone                                    = "pending", "excluded", "running", "done"
	SweepItemFailed, SweepItemSkipped, SweepItemSmokeBlocked, SweepModeCombo                                = "failed", "skipped", "smoke_blocked", "combo"
	SweepExcludeInvalidCombo, SweepExcludeIncompatible, SweepExcludeContextLimit                            = "invalid_combo", "format_incompatible", "context_exceeds_model"
	SweepExcludeMemoryExceeded, SweepExcludePlatform, SweepExcludeUBatchExceedsBatch                        = "memory_exceeded", "engine_platform_unsupported", "ubatch_exceeds_batch"
	SweepExcludeMLXContextLimit, SweepExcludeMLXKVRequiresBits, SweepExcludeMLXKVMaxConflict                = "mlx_context_limit", "mlx_kv_requires_bits", "mlx_kv_max_conflict"
	SweepSmokeReasonRunFailed, SweepSmokeReasonQualityMissing, SweepSmokeReasonBelowThreshold               = "smoke_run_failed", "smoke_quality_missing", "smoke_below_threshold"
	SweepReasonOnlyQualified, SweepReasonBestQuality, SweepReasonTieFaster                                  = "only_qualified", "best_quality", "tie_faster"
	SweepReasonTieLowerMemory, SweepReasonTieWithinNoise, SweepReasonLosslessPreferred                      = "tie_lower_memory", "tie_within_noise", "lossless_preferred"
	SweepSpeedDecode, SweepSpeedOutput                                                                      = CompareSpeedDecode, CompareSpeedOutput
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
	LogTail              []string               `json:"log_tail,omitempty"`
	StartedAt            string                 `json:"started_at,omitempty"`
	FinishedAt           string                 `json:"finished_at,omitempty"`
	LiveProgress         *SweepItemLiveProgress `json:"live_progress,omitempty"`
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
	return strings.EqualFold(strings.TrimSpace(rec.ReasoningMode), catalog.RecommendationReasoningMode)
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

var sweepFamilyAxesTable = map[string][]RunParamField{
	"llama-cpp": {SweepAxisContextSize, RunParamGPULayers, RunParamThreads, RunParamFlashAttn, RunParamKVCacheType, RunParamBatchSize, RunParamUBatchSize, RunParamSpecDraftMax},
	"vllm":      {SweepAxisContextSize, RunParamGPUMemoryUtil, RunParamKVCacheDtype},
	"mlx-lm":    {SweepAxisContextSize, RunParamMLXKVBits, RunParamMLXKVGroupSize, RunParamMLXQuantizedKVStart, RunParamMLXPrefillStepSize, RunParamMLXMaxKVSize},
	"omlx":      {SweepAxisContextSize, RunParamOMLXMaxConc, RunParamOMLXMemGuard},
	"splash":    {SweepAxisContextSize, RunParamSplashKVFormat, RunParamSplashStateFormat, RunParamSplashWeights, RunParamSplashActivations, RunParamSplashVerifyRows, RunParamSplashMaxConc, RunParamSplashDisableANE},
}

func SweepAxesForFamily(family string) []RunParamField {
	return slices.Clone(sweepFamilyAxesTable[pickStr(isLlamaFamily(family), "llama-cpp", family)])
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
	inRange := func(lo, hi int64) bool {
		n, err := strconv.ParseInt(v, 10, 64)
		return err == nil && n >= lo && n <= hi
	}
	switch field {
	case SweepAxisContextSize:
		return inRange(1, math.MaxInt64)
	case RunParamGPULayers:
		return inRange(-1, math.MaxInt)
	case RunParamThreads, RunParamBatchSize, RunParamUBatchSize, RunParamSpecDraftMax, RunParamMLXKVGroupSize, RunParamMLXPrefillStepSize, RunParamMLXMaxKVSize:
		return inRange(1, math.MaxInt)
	case RunParamMLXQuantizedKVStart:
		return inRange(0, math.MaxInt)
	case RunParamOMLXMaxConc:
		return inRange(1, 128)
	case RunParamSplashMaxConc:
		return inRange(1, 64)
	case RunParamFlashAttn, RunParamSplashDisableANE:
		return v == "on" || v == "off"
	case RunParamKVCacheType:
		return v == "f16" || v == "q8_0" || v == "q4_0"
	case RunParamSplashKVFormat:
		return slices.Contains([]string{"int8", "bf16", "nvfp4", "q4_gs32_zpf16"}, v)
	case RunParamSplashStateFormat:
		return slices.Contains([]string{"fp32", "bf16"}, v)
	case RunParamSplashWeights:
		return slices.Contains([]string{"original", "auto"}, v)
	case RunParamSplashActivations:
		return slices.Contains([]string{"auto", "bf16"}, v)
	case RunParamSplashVerifyRows:
		return slices.Contains([]string{"auto", "all"}, v)
	case RunParamGPUMemoryUtil:
		f, err := strconv.ParseFloat(v, 64)
		return v != "" && strings.TrimSpace(v) == v && !strings.ContainsFunc(v, func(r rune) bool { return !strings.ContainsRune("0123456789.+-eE", r) }) && err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && f > 0 && f <= 1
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
	switch {
	case len(allowed) == 0:
		return 0, Err("sweep_engine_unsupported")
	case len(axes) == 0:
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
			if key := SweepValueKey(axis.Field, v); !ValidSweepValue(axis.Field, v) || uniq[key] {
				return 0, Err("invalid_input")
			} else {
				uniq[key] = true
			}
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
			RunParamSplashKVFormat: &p.SplashKVFormat, RunParamSplashStateFormat: &p.SplashStateFormat, RunParamSplashWeights: &p.SplashWeights,
			RunParamSplashActivations: &p.SplashActivations, RunParamSplashVerifyRows: &p.SplashVerifyRows, RunParamSplashMaxConc: &p.SplashMaxConc,
			RunParamSplashMaxMemory: &p.SplashMaxMemory, RunParamSplashDisableANE: &p.SplashDisableANE, RunParamSplashLanguageOnly: &p.SplashLanguageOnly,
		}[field]; dst != nil {
			*dst = v
		}
	}
}
func lastFlagValue(args []string, spec runParamSpec) (string, bool) {
	return effectiveRunParamValue(collectRunParamSpans(args, []runParamSpec{spec})[spec.key])
}
func BuildSweepItems(family string, base StandaloneStartRequest, axes []SweepAxis, contextLimit *int64) ([]SweepPlanItem, *ApiError) {
	if err := cmp.Or(validateStandaloneStartRequest(base), pick(HasForbiddenStandaloneExtraArgs(base.ExtraArgs), Err("invalid_input"), (*ApiError)(nil))); err != nil {
		return nil, err
	}
	total, err := validateSweepAxes(family, axes)
	if err != nil {
		return nil, err
	}
	caps, _ := engine.CapabilitiesOf(family)
	base.PresetName, base.Port, base.LANAccess, base.Formal = "", 0, false, caps.SupportsFormalMode
	base.ExtraArgs, _ = SanitizeExtraArgs(base.ExtraArgs)
	baseParams := ParseRunParams(family, base)
	var changed []RunParamField
	for _, a := range axes {
		if a.Field != SweepAxisContextSize {
			changed = append(changed, a.Field)
		}
	}
	nglSpecs := selectSpecsByKeys(llamaSpecs, "-ngl")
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
			if raw, ok := effectiveRunParamValue(collectRunParamSpans(p.ExtraArgs, nglSpecs)["-ngl"]); ok {
				if n, err := strconv.Atoi(raw); err == nil && n >= -1 {
					p.GPULayers = &n
				} else {
					p.GPULayers = nil
				}
			}
		}
		item := SweepPlanItem{Index: i, Values: values, Params: p, Request: p.Apply(family, base), Status: SweepItemPending}
		if err := validateStandaloneStartRequest(item.Request); err != nil {
			return nil, err
		}
		if reason := sweepItemStaticExclusion(family, item.Request.ExtraArgs, p.ContextSize, contextLimit); reason != "" {
			item.Status, item.Reason = SweepItemExcluded, reason
		}
		items = append(items, item)
	}
	return items, nil
}
func sweepItemStaticExclusion(family string, extraArgs []string, ctxSize int64, contextLimit *int64) string {
	spans := collectRunParamSpans(extraArgs, runParamSpecsForFamily(family))
	valOf := func(k string) (string, bool) { return effectiveRunParamValue(spans[k]) }
	switch {
	case isLlamaFamily(family):
		cv, _ := valOf("-ctv")
		fl, _ := valOf("-fa")
		if cv != "" && cv != "f32" && cv != "f16" && cv != "bf16" && fl == "off" {
			return SweepExcludeInvalidCombo
		}
		bR, ok1 := valOf("-b")
		uR, ok2 := valOf("-ub")
		if b, eb := strconv.Atoi(bR); ok1 && ok2 && eb == nil && b > 0 {
			if u, eu := strconv.Atoi(uR); eu == nil && u > b {
				return SweepExcludeUBatchExceedsBatch
			}
		}
	case family == "mlx-lm":
		_, hasBits := valOf("--kv-bits")
		_, hasGrp := valOf("--kv-group-size")
		_, hasStart := valOf("--quantized-kv-start")
		_, hasMax := valOf("--max-kv-size")
		switch {
		case (hasGrp || hasStart) && !hasBits:
			return SweepExcludeMLXKVRequiresBits
		case hasBits && hasMax:
			return SweepExcludeMLXKVMaxConflict
		}
	}
	maxCtx := int64(0)
	if spec, ok := engine.TuningSpecOf(family); ok {
		maxCtx = spec.SweepMaxContextSize
	}
	switch {
	case contextLimit != nil && *contextLimit > 0 && ctxSize > *contextLimit:
		return SweepExcludeContextLimit
	case maxCtx > 0 && ctxSize > maxCtx:
		return SweepExcludeMLXContextLimit
	}
	return ""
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
		upd, okUpd := engine.UpdateSpecOf(fam)
		if platform != "" && platform != "darwin/arm64" && (!okUpd || !slices.Contains(upd.UpgradePlatforms, platform)) {
			items[i].Status, items[i].Reason = SweepItemExcluded, SweepExcludePlatform
			continue
		}
		if platform == "darwin/arm64" && platform == CurrentPlatform() {
			if code, _ := HostEngineHardwareIncompatReason(fam); code != "" {
				items[i].Status, items[i].Reason = SweepItemExcluded, SweepExcludePlatform
				continue
			}
		}
		if b := budgetFor(items[i].Request); b.Known {
			items[i].EstimatedGB, items[i].AvailableGB = ptr(b.EstimatedGB), ptr(b.AvailableGB)
			if b.EstimatedGB > b.AvailableGB+1e-6 {
				items[i].Status, items[i].Reason = SweepItemExcluded, SweepExcludeMemoryExceeded
			}
		}
	}
}
func NormalizeSweepComboRequest(req SweepComboRequest) (SweepComboRequest, *ApiError) {
	req = clone(req)
	validUnique := func(names []string) bool {
		seen := make(map[string]bool, len(names))
		for _, n := range names {
			if strings.TrimSpace(n) == "" || seen[n] {
				return false
			}
			seen[n] = true
		}
		return len(names) > 0
	}
	switch {
	case !validUnique(req.Engines) || !validUnique(req.Models) || req.ContextSize < 0 || req.PromoteK < 0 || req.PromoteK > SweepMaxItems:
		return req, Err("invalid_input")
	case len(req.Engines)*len(req.Models) > SweepMaxItems:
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
			caps, _ := engine.CapabilitiesOf(fam)
			maxCtx := int64(0)
			if spec, ok := engine.TuningSpecOf(fam); ok {
				maxCtx = spec.SweepMaxContextSize
			}
			it := SweepPlanItem{Index: len(items), Family: fam, Status: SweepItemPending, Request: StandaloneStartRequest{Model: m.Name, Engine: eng.Name, ContextSize: ctx, Formal: caps.SupportsFormalMode}}
			switch {
			case !CompatibleStandaloneEngine(m, eng):
				it.Status, it.Reason = SweepItemExcluded, SweepExcludeIncompatible
			case maxCtx > 0 && ctx > maxCtx:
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
		if it.Status != SweepItemPending {
			continue
		}
		n := 0
		if axes := c.round2Axes(it.Family); len(axes) > 0 {
			n = 1
			for _, a := range axes {
				n *= len(a.Values)
			}
		}
		sizes = append(sizes, n)
	}
	slices.SortFunc(sizes, func(a, b int) int { return b - a })
	plan.Round2Max = 0
	for _, n := range sizes[:min(req.PromoteK, len(sizes))] {
		plan.Round2Max += n
	}
	switch {
	case len(sizes) == 0:
		return Err("sweep_nothing_to_run")
	case plan.Round2Max > SweepMaxItems:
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
	contextSize   int64
	speed, memory float64
	lossy         bool
}

func sweepEntry(it SweepItem, metric string) (sweepRankEntry, bool) {
	if it.ParamMismatchCount > 0 || it.NoiseStatus == tuning.NoisePaused || it.Metrics == nil || it.Metrics.Passed == nil || (it.Metrics.QualityComplete != nil && !*it.Metrics.QualityComplete) || it.Metrics.PeakMemoryBytes == nil {
		return sweepRankEntry{}, false
	}
	mem := *it.Metrics.PeakMemoryBytes
	if math.IsNaN(mem) || math.IsInf(mem, 0) || mem < 0 {
		return sweepRankEntry{}, false
	}
	sp := SweepSpeedTPS(it.Metrics, metric)
	if sp == nil || math.IsNaN(*sp) || math.IsInf(*sp, 0) {
		return sweepRankEntry{}, false
	}
	ctxSize := cmp.Or(it.Request.ContextSize, it.Params.ContextSize)
	return sweepRankEntry{it.Index, *it.Metrics.Passed, ctxSize, *sp, mem, it.Lossy}, true
}
func SweepUnranked(it SweepItem, metric string) bool {
	_, ok := sweepEntry(it, metric)
	return it.Status == SweepItemDone && !ok
}
func partitionSweepEntries(items []SweepItem, floor float64, metric string, include func(SweepItem) bool) (lossless, lossy, below []sweepRankEntry, unranked []int) {
	unranked = []int{}
	for _, it := range items {
		if it.Status != SweepItemDone || (include != nil && !include(it)) {
			continue
		}
		switch e, ok := sweepEntry(it, metric); {
		case !ok:
			unranked = append(unranked, it.Index)
		case e.speed >= floor && !e.lossy:
			lossless = append(lossless, e)
		case e.speed >= floor:
			lossy = append(lossy, e)
		default:
			below = append(below, e)
		}
	}
	return lossless, lossy, below, unranked
}
func memoryWithinNoiseBand(a, b, bandPct float64) bool {
	if math.IsNaN(a) || math.IsInf(a, 0) || math.IsNaN(b) || math.IsInf(b, 0) || a < 0 || b < 0 {
		return false
	}
	if a == b {
		return true
	}
	m := max(a, b)
	return m > 0 && math.Abs(a-b)/m*100.0 < bandPct
}
func pickFastestEntry(es []sweepRankEntry) (int, int, bool, int) {
	maxSpeed := es[0].speed
	for _, e := range es[1:] {
		maxSpeed = max(maxSpeed, e.speed)
	}
	var speedBand []int
	allSameSpeed := true
	for i, e := range es {
		if e.speed != maxSpeed && !tuning.SpeedWithinNoiseBand(e.speed, maxSpeed, tuning.DefaultNoiseBandPct) {
			continue
		}
		speedBand = append(speedBand, i)
		if e.speed != maxSpeed {
			allSameSpeed = false
		}
	}
	minMem := es[speedBand[0]].memory
	for _, idx := range speedBand[1:] {
		minMem = min(minMem, es[idx].memory)
	}
	best, memTied := -1, 0
	for _, idx := range speedBand {
		e := es[idx]
		if !memoryWithinNoiseBand(e.memory, minMem, SweepMemoryNoiseBandPct) {
			continue
		}
		memTied++
		if best < 0 || e.index < es[best].index {
			best = idx
		}
	}
	return best, len(speedBand), allSameSpeed, memTied
}
func drainFastestEntries(es []sweepRankEntry, limit int) []int {
	out := []int{}
	for len(es) > 0 && (limit <= 0 || len(out) < limit) {
		i, _, _, _ := pickFastestEntry(es)
		out, es = append(out, es[i].index), slices.Delete(es, i, i+1)
	}
	return out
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
	bestLocal, speedTied, allSameSpeed, memTied := pickFastestEntry(qTied)
	switch {
	case len(es) == 1:
		return qIdx[bestLocal], SweepReasonOnlyQualified
	case len(qTied) == 1:
		return qIdx[bestLocal], SweepReasonBestQuality
	case speedTied == 1:
		return qIdx[bestLocal], SweepReasonTieFaster
	case !allSameSpeed || memTied > 1:
		return qIdx[bestLocal], SweepReasonTieWithinNoise
	default:
		return qIdx[bestLocal], SweepReasonTieLowerMemory
	}
}
func RankSweepItems(items []SweepItem, floor float64, inc func(SweepItem) bool) SweepRanking {
	return RankSweepItemsBy(items, floor, SweepSpeedMetricFor(items), inc)
}
func RankSweepItemsBy(items []SweepItem, floor float64, metric string, include func(SweepItem) bool) SweepRanking {
	lossless, lossy, below, unranked := partitionSweepEntries(items, floor, metric, include)
	r := SweepRanking{Qualified: []int{}, BelowFloor: drainFastestEntries(below, 0), Unranked: unranked}
	for _, list := range []*[]sweepRankEntry{&lossless, &lossy} {
		for len(*list) > 0 {
			i, _ := pickBestEntry(*list)
			r.Qualified, *list = append(r.Qualified, (*list)[i].index), slices.Delete(*list, i, i+1)
		}
	}
	return r
}
func (rec SweepRecord) EffectiveRecommendation() *SweepRecommendation {
	switch {
	case !rec.CanRecommend():
		return nil
	case rec.Recommendation != nil:
		return rec.Recommendation
	case rec.State != SweepStateCompleted || len(rec.Items) == 0:
		return nil
	}
	metric := SweepSpeedMetricFor(rec.Items)
	lossless, lossy, below, _ := partitionSweepEntries(rec.Items, rec.SpeedFloorTPS, metric, nil)
	if len(lossless) == 0 && len(lossy) == 0 {
		return &SweepRecommendation{Nearest: drainFastestEntries(below, sweepNearestCount), SpeedMetric: metric}
	}
	if len(lossless) == 0 {
		i, reason := pickBestEntry(lossy)
		return &SweepRecommendation{Index: ptr(lossy[i].index), Reason: reason, SpeedMetric: metric, Lossy: true}
	}
	i, reason := pickBestEntry(lossless)
	win := lossless[i]
	if len(lossy) > 0 {
		qualified := append(slices.Clone(lossless), lossy...)
		if allBest, allReason := pickBestEntry(qualified); qualified[allBest].lossy || reason == SweepReasonOnlyQualified {
			reason = SweepReasonLosslessPreferred
		} else if qualified[allBest].index == win.index {
			reason = allReason
		}
	}
	return &SweepRecommendation{Index: ptr(win.index), Reason: reason, SpeedMetric: metric}
}
func SweepHardwareStale(rec SweepRecord, currentDevice json.RawMessage, engineVersions map[string]string) bool {
	cur := extractHardware(currentDevice)
	if cur == nil {
		return false
	}
	parseKey := func(raw json.RawMessage) (int64, []string, bool) {
		doc, ok := unjson[struct {
			MemoryTotalBytes int64 `json:"memory_total_bytes"`
			GPU              struct {
				Devices []struct {
					Name             string `json:"name"`
					MemoryTotalBytes int64  `json:"memory_total_bytes"`
				} `json:"devices"`
			} `json:"gpu"`
		}](raw)
		if !ok {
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
	nd, err := s.sweepNodeData(rec.NodeID, false)
	if err != nil {
		return false
	}
	vers := make(map[string]string, len(nd.engines))
	for _, e := range nd.engines {
		vers[e.Name] = e.Version
	}
	return SweepHardwareStale(rec, nd.dev.Snapshot, vers)
}

func validSweepID(id string) bool {
	return id != "" && strings.Trim(id, "abcdefghijklmnopqrstuvwxyz0123456789_-") == ""
}
func validSweepItem(it SweepItem) bool {
	r := it.Request
	return slices.Contains([]string{SweepItemPending, SweepItemExcluded, SweepItemRunning, SweepItemDone, SweepItemFailed, SweepItemSkipped, SweepItemSmokeBlocked}, it.Status) &&
		!r.LANAccess && r.Port == 0 && r.PresetName == "" && validateStoredSweepRequest(r) == nil &&
		validateEngineArgsCredentials(it.Params.ExtraArgs) == nil && validateEngineArgsCredentials(it.Command) == nil
}
func validSweepRecord(rec SweepRecord, id string) bool {
	_, createdErr := time.Parse(time.RFC3339Nano, rec.CreatedAt)
	hw := bytes.TrimSpace(rec.Hardware.Hardware)
	if !slices.Contains([]string{SweepStateRunning, SweepStateInterrupted, SweepStateCompleted, SweepStateCancelled}, rec.State) ||
		math.IsNaN(rec.SmokeMinPassRate) || math.IsInf(rec.SmokeMinPassRate, 0) || rec.SmokeMinPassRate < 0 || rec.SmokeMinPassRate > 1 || (!rec.SmokeEnabled && rec.SmokeMinPassRate != 0) ||
		rec.SchemaVersion != sweepSchemaVersion || rec.ID != id || createdErr != nil || len(rec.Items) == 0 ||
		validateStoredSweepRequest(rec.Base) != nil || len(hw) == 0 || hw[0] != '{' || !json.Valid(hw) ||
		(rec.Mode != "" && (rec.Mode != SweepModeCombo || rec.Combo == nil || len(rec.Combo.Engines) == 0 || len(rec.Combo.Models) == 0 || rec.Combo.PromoteK <= 0)) ||
		slices.ContainsFunc(rec.Items, func(it SweepItem) bool { return !validSweepItem(it) }) {
		return false
	}
	if r := rec.Recommendation; r != nil && r.Index != nil {
		_, ok := rec.ItemByIndex(*r.Index)
		return ok
	}
	return true
}
func extractHardware(snapshot json.RawMessage) json.RawMessage {
	if doc, ok := unjson[struct{ Hardware json.RawMessage }](snapshot); ok {
		if h := bytes.TrimSpace(doc.Hardware); len(h) > 0 && !bytes.Equal(h, []byte("null")) {
			return doc.Hardware
		}
	}
	return nil
}
func (s *Service) sweepsRootDir() (string, *ApiError) {
	root := workspaceRoot(s.userSettings())
	if root == nil || *root == "" {
		return "", Conflict("settings_incomplete")
	}
	canonWs, err := canonical(*root)
	if err != nil {
		return "", Err("invalid_input")
	}
	dir := filepath.Join(canonWs, "sweeps")
	if info, err := os.Lstat(dir); err == nil && (info.Mode()&os.ModeSymlink != 0 || !info.IsDir()) {
		return "", Err("invalid_input")
	}
	return dir, nil
}
func (s *Service) withSweepDB(create bool, fn func(context.Context, *store.WorkspaceDB) error) (bool, error) {
	s.sweepIOMu.Lock()
	defer s.sweepIOMu.Unlock()
	return s.withWorkspaceDB("", create, fn)
}
func decodeSweepRows(hdr store.SweepRow, itemRows []store.SweepItemRow) (SweepRecord, *ApiError) {
	rec, ok := unjson[SweepRecord]([]byte(hdr.HeaderJSON))
	if !ok {
		return SweepRecord{}, Err("sweep_corrupt")
	}
	rec.Items = make([]SweepItem, 0, len(itemRows))
	for _, row := range itemRows {
		it, ok := unjson[SweepItem]([]byte(row.ItemJSON))
		if !ok {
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
func readSweepDiskFile(dir, id string) (SweepRecord, bool, bool) {
	raw, err := os.ReadFile(filepath.Join(dir, id, "sweep.json"))
	if err != nil {
		return SweepRecord{}, false, false
	}
	if rec, ok := unjson[SweepRecord](raw); ok && rec.ID == id {
		if !rec.CanRecommend() {
			rec.Recommendation = nil
		}
		return rec, true, false
	}
	return SweepRecord{}, true, true
}
func (s *Service) saveSweep(rec *SweepRecord) *ApiError {
	if rec == nil || !validSweepID(rec.ID) {
		return Err("invalid_input")
	}
	next := *rec
	next.SchemaVersion, next.UpdatedAt = sweepSchemaVersion, now()
	if !next.CanRecommend() {
		next.Recommendation = nil
	}
	if !validSweepRecord(next, next.ID) {
		return Err("invalid_input")
	}
	if _, err := s.sweepsRootDir(); err != nil {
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
		it.LiveProgress = nil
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
func (s *Service) readSweepByID(id string) (SweepRecord, *ApiError) {
	var hdr store.SweepRow
	var items []store.SweepItemRow
	var found bool
	ok, dbErr := s.withSweepDB(false, func(ctx context.Context, wdb *store.WorkspaceDB) (e error) {
		hdr, items, found, e = wdb.GetSweep(ctx, id)
		return e
	})
	switch {
	case ok && dbErr != nil:
		return SweepRecord{}, Err("io_error")
	case ok && found:
		return decodeSweepRows(hdr, items)
	}
	if dir, err := s.sweepsRootDir(); err == nil {
		if rec, exists, corrupt := readSweepDiskFile(dir, id); exists {
			return rec, pick(corrupt, Err("io_error"), (*ApiError)(nil))
		}
	}
	return SweepRecord{}, Err("not_found")
}
func (s *Service) LoadSweep(id string) (SweepRecord, *ApiError) {
	if !validSweepID(id) {
		return SweepRecord{}, Err("invalid_input")
	}
	if _, err := s.sweepsRootDir(); err != nil {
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
		idx := pick(len(meta.evidenceRuns) == 1, 0, -1)
		if rid := strings.TrimSpace(it.RunID); rid != "" {
			idx = slices.IndexFunc(meta.evidenceRuns, func(r ReportRun) bool { return r.Source.RunID == rid })
		}
		if idx >= 0 {
			complete := meta.evidenceRuns[idx].Dashboard.Quality.Complete
			it.Metrics.QualityComplete = &complete
			if !complete {
				it.Metrics.Rate = nil
			} else if it.Metrics.Rate == nil && it.Metrics.Passed != nil && it.Metrics.Valid != nil && *it.Metrics.Valid > 0 {
				it.Metrics.Rate = ptr(float64(*it.Metrics.Passed) / float64(*it.Metrics.Valid))
			}
		}
	}
	s.attachSweepLiveProgress(&rec)
	return rec, nil
}
func (s *Service) ListSweepsStatus() ([]SweepRecord, int, *ApiError) {
	root, err := s.sweepsRootDir()
	if err != nil {
		return nil, 0, err
	}
	var rows []store.SweepWithItems
	if ok, dbErr := s.withSweepDB(false, func(ctx context.Context, wdb *store.WorkspaceDB) (e error) {
		rows, e = wdb.ListSweeps(ctx, store.Budget{MaxRows: 10000})
		return e
	}); ok && dbErr != nil {
		return nil, 0, Err("io_error")
	}
	type entry struct {
		rec     SweepRecord
		created time.Time
	}
	var listed []entry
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
		listed = append(listed, entry{rec, t})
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
			if ent.IsDir() && validSweepID(ent.Name()) && !seen[ent.Name()] {
				if rec, exists, corrupt := readSweepDiskFile(root, ent.Name()); exists {
					if corrupt {
						skipped++
					} else {
						addRec(rec)
					}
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
func (s *Service) persistSweep(rec *SweepRecord) bool {
	if err := s.saveSweep(rec); err != nil {
		coreLog().Error("studio_sweep_save_failed", "sweep_id", rec.ID, "code", err.Code, "error", err)
		return false
	}
	payload := map[string]any{"id": rec.ID, "state": rec.State}
	if rec.Combo != nil && len(rec.Combo.Models) == 1 && strings.TrimSpace(rec.Combo.Models[0]) != "" {
		payload["label"] = strings.TrimSpace(rec.Combo.Models[0])
	} else if rec.Combo == nil && strings.TrimSpace(rec.Base.Model) != "" {
		payload["label"] = strings.TrimSpace(rec.Base.Model)
	}
	s.pub("sweep.updated", payload)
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
	switch {
	case ctx.Err() != nil:
		return SweepRecord{}, Err("cancelled")
	case math.IsNaN(req.SpeedFloorTPS) || math.IsInf(req.SpeedFloorTPS, 0) || req.SpeedFloorTPS < 0:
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
	if _, err := s.sweepsRootDir(); err != nil {
		return SweepRecord{}, err
	}
	nodeID := cmp.Or(strings.TrimSpace(req.NodeID), LocalNodeID)
	if !isLocalNode(nodeID) {
		if _, err := s.onlineNode(nodeID); err != nil {
			return SweepRecord{}, err
		}
	}
	rec := SweepRecord{ID: uuid(), NodeID: nodeID, State: SweepStateRunning, CreatedAt: now(), Base: req.Base, Axes: req.Axes, Bundle: SweepBundle, ReasoningMode: mode, SpeedFloorTPS: req.SpeedFloorTPS, SmokeEnabled: req.SmokeEnabled, SmokeMinPassRate: req.SmokeMinPassRate}
	engines := []string{req.Base.Engine}
	var comboReq SweepComboRequest
	if req.Combo != nil {
		var err *ApiError
		if comboReq, err = NormalizeSweepComboRequest(*req.Combo); err != nil {
			return SweepRecord{}, err
		}
		rec.Mode, rec.Axes, engines = SweepModeCombo, nil, comboReq.Engines
		rec.Combo = &SweepCombo{Engines: comboReq.Engines, Models: comboReq.Models, ContextSize: comboReq.ContextSize, PromoteK: comboReq.PromoteK, TieQuestions: SweepTieQuestions, Round2Axes: comboReq.Round2Axes}
	}
	planFn := func() (string, []SweepItem, *ApiError) {
		var fam string
		var planItems []SweepPlanItem
		round := sweepComboRound
		if req.Combo == nil {
			plan, err := s.PlanSweepOn(rec.NodeID, SweepPlanRequest{Base: req.Base, Axes: req.Axes})
			if err != nil {
				return "", nil, err
			}
			fam, planItems, round = plan.Family, plan.Items, sweepParamRound
		} else {
			plan, err := s.PlanSweepCombosOn(rec.NodeID, comboReq)
			if err != nil {
				return "", nil, err
			}
			planItems = plan.Items
		}
		items, pending := make([]SweepItem, 0, len(planItems)), 0
		for _, it := range planItems {
			si := SweepItem{SweepPlanItem: it, Round: round}
			annotateSweepItemArgs(cmp.Or(fam, it.Family), &si)
			items = append(items, si)
			if it.Status == SweepItemPending {
				pending++
			}
		}
		if req.Combo == nil && pending == 0 {
			return "", nil, Err("sweep_nothing_to_run")
		}
		return fam, items, nil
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
	firstHW, hwRefreshed, err := s.captureSweepHardware(hwCtx, rec.NodeID, engines, time.Now(), firstErr == nil)
	if err != nil {
		return abort(err)
	}
	if firstErr != nil || hwRefreshed {
		if family, items, err = planFn(); err != nil {
			return abort(err)
		}
	}
	stoppedAt := time.Now()
	stoppedAny, err := s.clearNodeForSweep(prepCtx, rec.NodeID, claim.id, req.StopRunningServices, req.ConfirmedStopServices)
	if err != nil {
		return abort(err)
	}
	if stoppedAny {
		if rec.Hardware, _, err = s.captureSweepHardware(hwCtx, rec.NodeID, engines, stoppedAt, false); err != nil {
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
		if err := cmp.Or(validateStandaloneStartRequest(it.Request), pick(HasForbiddenStandaloneExtraArgs(it.Request.ExtraArgs), Err("invalid_input"), (*ApiError)(nil)), target.PreflightItem(it.Request)); err != nil {
			return SweepRecord{}, err
		}
	}
	switch {
	case s.Closing():
		return SweepRecord{}, Err("service_closing")
	case s.ActiveSweepID() != "":
		return SweepRecord{}, Conflict("sweep_active")
	}
	if !isLocalNode(rec.NodeID) {
		for _, it := range rec.Items {
			for _, tid := range append([]string{it.TaskID, it.SmokeTaskID}, it.PriorTaskIDs...) {
				if task, ok := target.RunTask(tid); tid != "" && ok && !terminal(task.State) {
					target.CancelRun(tid)
					s.awaitSweepRunTerminal(target, tid)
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
		if withMu(&s.mu, func() bool { return s.sweepUserCancelled }) || (ctx.Err() != nil && s.ctx.Err() == nil) {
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
	if _, err := s.clearNodeForSweep(prepCtx, rec.NodeID, id, stopRunning, confirmedStop); err != nil {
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
				outcome = pick(ctx.Err() != nil, sweepItemCancelled, sweepItemAbort)
			}
		}
		switch outcome {
		case sweepItemAbort:
			rec.State = SweepStateInterrupted
			s.persistSweep(rec)
			return
		case sweepItemCancelled:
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
	if !withMu(&s.mu, func() bool { return s.sweepUserCancelled }) {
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
func cleanSweepLogTail(t sweepTarget, serviceID string) []string {
	lines := t.LogTail(serviceID)
	return extractCleanTailLines(strings.Join(lines, "\n"), len(lines))
}

const (
	sweepMemoryReclaimDefaultTimeout, sweepMemoryReclaimDefaultPoll = 30 * time.Second, 500 * time.Millisecond
)

var (
	sweepMemoryReclaimTimeout = sweepMemoryReclaimDefaultTimeout
	sweepMemoryReclaimPoll    = sweepMemoryReclaimDefaultPoll
	sweepMemoryReclaimNow     = time.Now
	sweepMemoryReclaimWait    = waitSweepMemoryReclaimPoll
)

func waitSweepMemoryReclaimPoll(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// sweepTargetIsLocal reports whether t runs against this Studio's workspace.
func sweepTargetIsLocal(t sweepTarget) bool {
	l, ok := t.(interface{ sweepTargetLocal() bool })
	return ok && l.sweepTargetLocal()
}

func (t nodeSweepTarget) sweepTargetLocal() bool { return t.local() }

// ensureSweepSmokeBundle lazily stages the embedded smoke bundle when a local
// sweep enables smoke. WorkspaceBundles intentionally excludes smoke bundles,
// and an existing user-managed file is preserved as-is.
func (s *Service) ensureSweepSmokeBundle() *ApiError {
	ws := workspaceRoot(s.userSettings())
	if ws == nil || strings.TrimSpace(*ws) == "" {
		return Conflict("settings_incomplete")
	}
	root, err := canonical(*ws)
	if err != nil {
		return Err("invalid_input")
	}
	bundlesDir := filepath.Join(root, "bundles")
	if info, statErr := os.Lstat(bundlesDir); statErr == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return Err("invalid_input")
		}
	} else if os.IsNotExist(statErr) {
		if os.MkdirAll(bundlesDir, 0o755) != nil {
			return Err("internal_error")
		}
	} else {
		return Err("internal_error")
	}
	target := filepath.Join(bundlesDir, SweepSmokeBundle+".json")
	if info, statErr := os.Lstat(target); statErr == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return Err("invalid_input")
		}
		return nil
	} else if !os.IsNotExist(statErr) {
		return Err("internal_error")
	}
	raw, err := bundles.BundleBytes(SweepSmokeBundle)
	if err != nil {
		return Err("internal_error")
	}
	if writeFileAtomic(bundlesDir, target, raw, 0o644) != nil {
		return Err("internal_error")
	}
	return nil
}

// startSweepServiceWithMemoryWait retries sweep candidate starts while the host
// reports insufficient_memory, giving the OS bounded time to reclaim memory
// after a previous candidate was stopped. Non-sweep starts still fail fast.
func (s *Service) startSweepServiceWithMemoryWait(ctx context.Context, t sweepTarget, sweepID string, req StandaloneStartRequest) (EngineState, []string, *ApiError) {
	deadline := sweepMemoryReclaimNow().Add(sweepMemoryReclaimTimeout)
	for {
		svc, command, err := t.StartService(ctx, sweepID, req)
		if err == nil || err.Code != "insufficient_memory" {
			return svc, command, err
		}
		if ctx.Err() != nil {
			return EngineState{}, nil, Err("cancelled")
		}
		current := sweepMemoryReclaimNow()
		if !current.Before(deadline) {
			return svc, command, err
		}
		wait := min(sweepMemoryReclaimPoll, deadline.Sub(current))
		if !sweepMemoryReclaimWait(ctx, wait) || ctx.Err() != nil {
			return EngineState{}, nil, Err("cancelled")
		}
	}
}

func (s *Service) execSweepRunStage(ctx context.Context, t sweepTarget, rec *SweepRecord, it *SweepItem, ready EngineState, bundle string, smoke bool) (RunTask, *ApiError, sweepItemOutcome) {
	taskIDDst, runIDDst, runPathDst := &it.TaskID, &it.RunID, &it.RunPath
	if smoke {
		taskIDDst, runIDDst, runPathDst = &it.SmokeTaskID, &it.SmokeRunID, &it.SmokeRunPath
	}
	taskID, err := t.StartRun(ctx, rec.ID, ready, it.Request, bundle, rec.ReasoningMode)
	if err != nil {
		return RunTask{}, pick(ctx.Err() != nil, (*ApiError)(nil), err), pick(ctx.Err() != nil, sweepItemCancelled, sweepItemNext)
	}
	*taskIDDst = taskID
	if !s.persistSweep(rec) {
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
		return pick(s.persistSweep(rec), sweepItemNext, sweepItemAbort)
	}
	if done, out := s.prepareSweepItemResume(ctx, t, rec, it); done {
		return out
	}
	it.Status, it.StartedAt = SweepItemRunning, cmp.Or(it.StartedAt, now())
	if !s.persistSweep(rec) {
		return sweepItemAbort
	}
	svc, command, err := s.startSweepServiceWithMemoryWait(ctx, t, rec.ID, it.Request)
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
	switch {
	case ctx.Err() != nil:
		return sweepItemCancelled
	case !s.persistSweep(rec):
		return sweepItemAbort
	}
	ready, err := t.WaitReady(ctx, svc.ServiceID)
	switch {
	case ctx.Err() != nil:
		return sweepItemCancelled
	case err != nil:
		it.LogTail = cleanSweepLogTail(t, svc.ServiceID)
		return fail(err)
	}
	if rec.SmokeEnabled && !it.SmokePassed {
		if sweepTargetIsLocal(t) {
			if ensureErr := s.ensureSweepSmokeBundle(); ensureErr != nil {
				it.LogTail = cleanSweepLogTail(t, ready.ServiceID)
				return fail(ensureErr)
			}
		}
		if _, stageErr, res := s.execSweepRunStage(ctx, t, rec, it, ready, SweepSmokeBundle, true); res != sweepItemNext {
			return res
		} else if stageErr != nil {
			it.LogTail = cleanSweepLogTail(t, ready.ServiceID)
			return s.failOrBlockSmoke(t, rec, it, SweepSmokeReasonRunFailed, stageErr)
		}
		if passed, out := s.finishSweepStageReport(ctx, t, rec, it, true); !passed {
			return out
		}
	}
	if _, stageErr, res := s.execSweepRunStage(ctx, t, rec, it, ready, cmp.Or(strings.TrimSpace(rec.Bundle), SweepBundle), false); res != sweepItemNext {
		return res
	} else if stageErr != nil {
		it.LogTail = cleanSweepLogTail(t, svc.ServiceID)
		return fail(stageErr)
	}
	_, out := s.finishSweepStageReport(ctx, t, rec, it, false)
	return out
}
func (s *Service) failOrBlockSmoke(t sweepTarget, rec *SweepRecord, it *SweepItem, reason string, err *ApiError) sweepItemOutcome {
	if !t.Online() || (err != nil && err.Code == "dirty_service_requires_bound_recovery") {
		it.Status, it.Error, it.FinishedAt = SweepItemFailed, err, now()
	} else {
		it.Status, it.SmokePassed, it.SmokeReason, it.Error, it.FinishedAt = SweepItemSmokeBlocked, false, reason, err, now()
	}
	return pick(s.persistSweep(rec), sweepItemNext, sweepItemAbort)
}
func (s *Service) prepareSweepItemResume(ctx context.Context, t sweepTarget, rec *SweepRecord, it *SweepItem) (bool, sweepItemOutcome) {
	checkComplete := func(runPath string) (bool, sweepItemOutcome, bool) {
		complete, err := t.RunComplete(runPath)
		if ctx.Err() != nil {
			return true, sweepItemCancelled, false
		}
		return err != nil, pick(err != nil, sweepItemAbort, sweepItemNext), complete
	}
	if it.Status == SweepItemRunning && (!rec.SmokeEnabled || it.SmokePassed) {
		if it.RunPath != "" {
			if done, out, ok := checkComplete(it.RunPath); done {
				return true, out
			} else if ok {
				_, out := s.finishSweepStageReport(ctx, t, rec, it, false)
				return true, out
			}
		}
		resetSweepItemFullRun(it)
		return false, sweepItemNext
	}
	if rec.SmokeEnabled && it.Status == SweepItemRunning && !it.SmokePassed && it.SmokeRunPath != "" {
		if done, out, ok := checkComplete(it.SmokeRunPath); done {
			return true, out
		} else if ok {
			if passed, out := s.finishSweepStageReport(ctx, t, rec, it, true); !passed {
				return true, out
			}
			resetSweepItemFullRun(it)
			return !s.persistSweep(rec), sweepItemAbort
		}
	}
	if rec.SmokeEnabled {
		it.PriorTaskIDs, it.PriorRunIDs, it.PriorRunPaths = appendUniqueStr(it.PriorTaskIDs, it.SmokeTaskID), appendUniqueStr(it.PriorRunIDs, it.SmokeRunID), appendUniqueStr(it.PriorRunPaths, it.SmokeRunPath)
		it.SmokeTaskID, it.SmokeRunID, it.SmokeRunPath, it.SmokeReportPath, it.SmokeMetrics, it.SmokePassed, it.SmokeReason = "", "", "", "", nil, false, ""
	}
	resetSweepItemFullRun(it)
	return false, sweepItemNext
}
func (s *Service) finishSweepStageReport(ctx context.Context, t sweepTarget, rec *SweepRecord, it *SweepItem, smoke bool) (bool, sweepItemOutcome) {
	res, err := t.Report(ctx, pickStr(smoke, it.SmokeRunPath, it.RunPath))
	if ctx.Err() != nil {
		return false, sweepItemCancelled
	}
	it.Exclusivity = mergeExclusivity(it.Exclusivity, res.Exclusivity)
	if smoke {
		it.SmokeReportPath, it.SmokeRunID = res.ReportPath, cmp.Or(it.SmokeRunID, res.RunID)
		if err != nil {
			return false, s.failOrBlockSmoke(t, rec, it, SweepSmokeReasonQualityMissing, err)
		}
		m, minRate, reason := res.Metrics, cmp.Or(rec.SmokeMinPassRate, SweepDefaultSmokeMinPassRate), ""
		it.SmokeMetrics = &m
		if m.Passed == nil || m.Valid == nil || *m.Valid <= 0 || (m.QualityComplete != nil && !*m.QualityComplete) {
			reason = SweepSmokeReasonQualityMissing
		} else if float64(*m.Passed)/float64(*m.Valid) < minRate {
			reason = SweepSmokeReasonBelowThreshold
		}
		if reason != "" {
			it.Status, it.SmokePassed, it.SmokeReason, it.FinishedAt = SweepItemSmokeBlocked, false, reason, now()
			return false, pick(s.persistSweep(rec), sweepItemNext, sweepItemAbort)
		}
		it.SmokePassed, it.SmokeReason = true, ""
		ok := s.persistSweep(rec)
		return ok, pick(ok, sweepItemNext, sweepItemAbort)
	}
	it.ReportPath, it.RunID = res.ReportPath, cmp.Or(it.RunID, res.RunID)
	if err != nil {
		it.Status, it.Error, it.FinishedAt = SweepItemFailed, err, now()
	} else {
		m := res.Metrics
		it.Metrics, it.Status, it.FinishedAt = &m, SweepItemDone, now()
		s.collectSweepItemTuningWithReport(rec, it, &res)
		s.refreshSweepPairedFlips(rec)
	}
	return err == nil, pick(s.persistSweep(rec), sweepItemNext, sweepItemAbort)
}
func mergeExclusivity(cur, next string) string {
	return pickStr(cur == "" || next == "", cmp.Or(next, cur), mergeExclusivityStatus(cur, next))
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
		return s.persistSweep(rec)
	}
	return true
}
func (s *Service) waitSweepRun(ctx context.Context, t sweepTarget, rec *SweepRecord, it *SweepItem, taskID string, runID, runPath *string) (RunTask, sweepItemOutcome) {
	var outTask RunTask
	var outRes sweepItemOutcome
	if s.pollUntil(ctx, 50*time.Millisecond, func() bool {
		task, ok := t.RunTask(taskID)
		switch {
		case !ok:
			outTask, outRes = RunTask{State: "failed", Error: Err("run_incomplete")}, sweepItemNext
		case !s.noteSweepRun(rec, it, runID, runPath, task):
			t.CancelRun(taskID)
			s.awaitSweepRunTerminal(t, taskID)
			outTask, outRes = task, sweepItemAbort
		case terminal(task.State):
			outTask, outRes = task, pick(ctx.Err() != nil && task.State == "cancelled", sweepItemCancelled, sweepItemNext)
		default:
			return false
		}
		return true
	}) {
		return outTask, outRes
	}
	t.CancelRun(taskID)
	final, stopped := s.awaitSweepRunTerminal(t, taskID)
	s.noteSweepRun(rec, it, runID, runPath, final)
	if !stopped {
		it.Status, it.Error, it.FinishedAt = SweepItemFailed, Err("run_stop_timeout"), now()
		s.persistSweep(rec)
		return final, sweepItemAbort
	}
	return final, sweepItemCancelled
}
func (s *Service) awaitSweepRunTerminal(t sweepTarget, taskID string) (RunTask, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), sweepStopTimeout)
	defer cancel()
	var out RunTask
	return out, s.pollUntil(ctx, 25*time.Millisecond, func() bool {
		task, found := t.RunTask(taskID)
		if !found || terminal(task.State) {
			out = task
			return true
		}
		return false
	})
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
		s.persistSweep(rec)
		return false
	}
	return true
}

type sweepCallerKey struct{}
type sweepClaim struct {
	id     string
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
}
type sweepNodeSnapshot struct {
	dev                    DeviceResponse
	platform, osName, arch string
	engines                []EngineAsset
	models                 []ModelAsset
	services               []EngineState
	jobs                   []RemoteNodeJob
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
	return withMu(&s.mu, func() *ApiError {
		return pick(s.activeSweep != "" && s.activeSweepNode == nodeID && caller != s.activeSweep, Conflict("sweep_active"), (*ApiError)(nil))
	})
}
func (s *Service) sweepTargetFor(nodeID string) sweepTarget {
	if s.sweepTarget != nil {
		return s.sweepTarget
	}
	return nodeSweepTarget{s: s, nodeID: cmp.Or(strings.TrimSpace(nodeID), LocalNodeID)}
}
func (s *Service) onlineNode(nodeID string) (NodeSnapshot, *ApiError) {
	snap, err := s.Node(nodeID)
	return snap, cmp.Or(err, pick(!snap.Online, Err("node_offline"), (*ApiError)(nil)))
}
func (s *Service) sweepNodeData(nodeID string, requireOnline bool) (sweepNodeSnapshot, *ApiError) {
	if isLocalNode(nodeID) {
		reg := s.Registry()
		return sweepNodeSnapshot{dev: s.Device(), platform: CurrentPlatform(), osName: goruntime.GOOS, arch: goruntime.GOARCH, engines: reg.Engines, models: reg.Models}, nil
	}
	snap, err := s.Node(nodeID)
	if err != nil || (requireOnline && !snap.Online) {
		return sweepNodeSnapshot{}, cmp.Or(err, Err("node_offline"))
	}
	reg, _, _ := projectNodeRegistry(snap)
	osName, arch, _ := strings.Cut(snap.Record.Platform, "/")
	return sweepNodeSnapshot{dev: snap.DeviceSnapshot, platform: snap.Record.Platform, osName: osName, arch: arch, engines: reg.Engines, models: reg.Models, services: snap.Services, jobs: snap.Jobs}, nil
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
func remoteSweepBusy(services []EngineState, jobs []RemoteNodeJob) ([]string, bool) {
	var busy []string
	for _, svc := range services {
		if isActiveServiceState(svc.State) {
			busy = append(busy, serviceLabel(svc))
		}
	}
	slices.Sort(busy)
	return slices.Compact(busy), slices.ContainsFunc(jobs, func(j RemoteNodeJob) bool { return !terminal(j.Task.State) })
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
		remoteBusy, remoteRuns = remoteSweepBusy(snap.Services, snap.Jobs)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.closing:
		return nil, Err("service_closing")
	case s.activeSweep != "" || (local && s.activeStrataTuneID != ""):
		return nil, Conflict("sweep_active")
	case local && s.runsActiveLocked(), remoteRuns:
		return nil, Err("run_active")
	case local && len(s.orphanedServices) > 0:
		return nil, Err("engine_orphaned")
	}
	busy := pick(local, s.sweepBusyServicesLocked(), remoteBusy)
	if len(busy) > 0 && (!stopRunning || slices.ContainsFunc(busy, func(b string) bool { return !slices.Contains(confirmedStop, b) })) {
		return nil, sweepServicesRunningErr(busy)
	}
	ctx, cancel := context.WithCancel(s.ctx)
	c := &sweepClaim{id, ctx, cancel, make(chan struct{})}
	s.activeSweep, s.activeSweepNode, s.sweepCancel, s.sweepDone, s.sweepUserCancelled = id, cmp.Or(nodeID, LocalNodeID), cancel, c.done, false
	return c, nil
}
func (s *Service) releaseSweep(id string) {
	s.withLock(func() {
		if s.activeSweep == id {
			s.activeSweep, s.activeSweepNode, s.sweepCancel, s.sweepUserCancelled = "", "", nil, false
		}
	})
}
func (s *Service) abortClaim(c *sweepClaim) { s.releaseSweep(c.id); c.cancel(); close(c.done) }
func (c *sweepClaim) prepareContext(caller context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(c.ctx)
	unreg := context.AfterFunc(caller, cancel)
	return ctx, func() { unreg(); cancel() }
}
func (s *Service) clearNodeForSweep(ctx context.Context, nodeID, sweepID string, stopRunning bool, confirmedStop []string) (bool, *ApiError) {
	busyOf := func() ([]string, []string, *ApiError) {
		if isLocalNode(nodeID) {
			return withMu(&s.mu, s.sweepBusyServicesLocked), nil, nil
		}
		snap, err := s.onlineNode(nodeID)
		if err != nil {
			return nil, nil, err
		}
		var ids []string
		for _, svc := range snap.Services {
			if isActiveServiceState(svc.State) {
				ids = append(ids, svc.ServiceID)
			}
		}
		b, _ := remoteSweepBusy(snap.Services, snap.Jobs)
		return b, ids, nil
	}
	stoppedAny := false
	if stopRunning {
		busy, remoteIDs, err := busyOf()
		if err != nil {
			return false, err
		}
		if slices.ContainsFunc(busy, func(b string) bool { return !slices.Contains(confirmedStop, b) }) {
			return false, sweepServicesRunningErr(busy)
		}
		if len(busy) > 0 {
			if isLocalNode(nodeID) {
				err = s.stopActiveServicesAndWait(ctx, sweepID)
			} else if len(remoteIDs) > 0 {
				t, errs := nodeSweepTarget{s, nodeID}, make([]*ApiError, len(remoteIDs))
				var wg sync.WaitGroup
				for i, id := range remoteIDs {
					wg.Go(func() { errs[i] = t.StopService(ctx, sweepID, id) })
				}
				wg.Wait()
				err = cmp.Or(errs...)
			}
			if err != nil {
				return false, err
			}
			stoppedAny = true
		}
	}
	if busy, _, err := busyOf(); err != nil {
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
			return withMu(&s.mu, func() ServiceMemoryBudget {
				return s.checkServiceMemoryBudgetWithArgsLocked(r.Model, r.Engine, r.ContextSize, r.GPULayers, r.ExtraArgs, reg)
			})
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
	nd, err := s.sweepNodeData(nodeID, true)
	if err != nil {
		return sweepPlanSource{}, err
	}
	nglSpecs := selectSpecsByKeys(llamaSpecs, "-ngl")
	src := sweepPlanSource{platform: nd.platform, engines: nd.engines, models: nd.models}
	src.budget = func(r StandaloneStartRequest) ServiceMemoryBudget {
		m, okM := src.model(r.Model)
		e, _ := src.engine(r.Engine)
		hw := parseHardwareMemoryBudget(nd.dev.Snapshot, isCPUOnlyGPULayers(r.GPULayers) || ComputeBackendClass(e.Backend) == "cpu")
		poolAvail := func(h catalog.MemoryPool) float64 {
			var freed float64
			for _, svc := range nd.services {
				if (h.Unified || h.UsingHostPool) && isActiveServiceState(svc.State) && serviceUsesMemoryPool(h, svc.GPULayers) {
					gb, _, _ := ServiceMemoryUsage(svc)
					freed += gb
				}
			}
			return effectiveAvailableMemoryGB(h, freed, 0)
		}
		avail, pinsGL := poolAvail(hw), false
		for _, sp := range collectRunParamSpans(r.ExtraArgs, nglSpecs)["-ngl"] {
			if sp.valid {
				pinsGL = !strings.EqualFold(sp.val, "auto")
			}
		}
		if hw.Known && !hw.Unified && !hw.UsingHostPool && r.GPULayers == nil && isLlamaFamily(e.Family) && !pinsGL {
			if host := parseHardwareMemoryBudget(nd.dev.Snapshot, true); host.Known {
				avail = roundMemoryGB(avail + poolAvail(host))
			}
		}
		out := ServiceMemoryBudget{TotalGB: hw.TotalGB, AvailableGB: avail, RemainingGB: roundMemoryGB(avail), Enough: true}
		if okM && hw.Known {
			if _, _, est, ok := EstimateModelAssetMemory(m, cmp.Or(e.Family, "llama-cpp"), r.ContextSize, ExtraArgsKVFactor(cmp.Or(e.Family, "llama-cpp"), r.ExtraArgs)); ok {
				out.EstimatedGB, out.Known, out.Enough = est, ok, est <= avail+1e-6
			}
		}
		return out
	}
	return src, nil
}
func sweepContextError(ctx context.Context) *ApiError {
	return Err(pickStr(errors.Is(ctx.Err(), context.DeadlineExceeded), "device_check_timeout", "cancelled"))
}
func buildSweepHardware(nd sweepNodeSnapshot, dev DeviceResponse, minTime time.Time, names []string) (SweepHardware, bool) {
	if len(names) == 0 || dev.Refreshing || dev.LastError != nil || dev.CapturedAt == nil {
		return SweepHardware{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, *dev.CapturedAt)
	hw := extractHardware(dev.Snapshot)
	if err != nil || at.Before(minTime) || hw == nil {
		return SweepHardware{}, false
	}
	vers := make(map[string]string, len(names))
	for _, n := range names {
		i := slices.IndexFunc(nd.engines, func(e EngineAsset) bool { return e.Name == n })
		if i < 0 {
			return SweepHardware{}, false
		}
		vers[n] = nd.engines[i].Version
	}
	out := SweepHardware{Hardware: hw, CapturedAt: *dev.CapturedAt, OS: nd.osName, Arch: nd.arch}
	if len(names) == 1 {
		out.EngineVersion = vers[names[0]]
	} else {
		out.EngineVersions = vers
	}
	return out, true
}
func (s *Service) captureSweepHardware(ctx context.Context, nodeID string, names []string, after time.Time, allowRecent bool) (SweepHardware, bool, *ApiError) {
	if ctx.Err() != nil {
		return SweepHardware{}, false, sweepContextError(ctx)
	}
	hasEngines := func(nd sweepNodeSnapshot) bool {
		return len(names) > 0 && !slices.ContainsFunc(names, func(n string) bool {
			return !slices.ContainsFunc(nd.engines, func(e EngineAsset) bool { return e.Name == n })
		})
	}
	if allowRecent {
		if nd, err := s.sweepNodeData(nodeID, true); err == nil {
			if isLocalNode(nodeID) && !hasEngines(nd) {
				return SweepHardware{}, false, Err("not_found")
			}
			noBusy := pick(isLocalNode(nodeID), func() bool { return len(withMu(&s.mu, s.sweepBusyServicesLocked)) == 0 }, func() bool { b, _ := remoteSweepBusy(nd.services, nd.jobs); return len(b) == 0 })()
			if noBusy {
				if out, ok := buildSweepHardware(nd, nd.dev, time.Now().Add(-sweepRecentDeviceMaxAge), names); ok {
					return out, false, nil
				}
			}
		}
	}
	isRef := func(e *ApiError) bool {
		return e != nil && e.Code == "conflict" && e.Details["reason"] == "refresh_in_progress"
	}
	var dev DeviceResponse
	if isLocalNode(nodeID) {
		if nd, err := s.sweepNodeData(nodeID, false); err != nil || !hasEngines(nd) {
			return SweepHardware{}, true, Err("not_found")
		}
		await := func() *ApiError {
			return pick(s.pollUntil(ctx, 100*time.Millisecond, func() bool { dev = s.Device(); return !dev.Refreshing }), (*ApiError)(nil), sweepContextError(ctx))
		}
		if err := await(); err != nil {
			return SweepHardware{}, true, err
		}
		if err := s.RefreshDevice(); err != nil && !isRef(err) {
			return SweepHardware{}, true, err
		}
		if err := cmp.Or(await(), dev.LastError); err != nil {
			return SweepHardware{}, true, err
		}
	} else {
		var err *ApiError
		if !s.pollUntil(ctx, 200*time.Millisecond, func() bool { dev, err = s.RefreshNodeDevice(ctx, nodeID); return !isRef(err) }) {
			return SweepHardware{}, true, sweepContextError(ctx)
		}
		if err != nil {
			return SweepHardware{}, true, err
		}
		after = after.Add(-time.Second)
	}
	nd, err := s.sweepNodeData(nodeID, false)
	if err != nil || !hasEngines(nd) {
		return SweepHardware{}, true, Err("not_found")
	}
	out, ok := buildSweepHardware(nd, dev, after, names)
	return out, true, pick(ok, (*ApiError)(nil), Err("device_check_unavailable"))
}

type nodeSweepTarget struct {
	s      *Service
	nodeID string
}

func (t nodeSweepTarget) local() bool { return isLocalNode(t.nodeID) }
func (t nodeSweepTarget) Online() bool {
	if t.local() {
		return true
	}
	snap, err := t.s.Node(t.nodeID)
	return err == nil && snap.Online
}
func (t nodeSweepTarget) PlanItems(base StandaloneStartRequest, axes []SweepAxis) ([]SweepPlanItem, *ApiError) {
	p, err := t.s.PlanSweepOn(t.nodeID, SweepPlanRequest{base, axes})
	return p.Items, err
}
func (t nodeSweepTarget) PreflightItem(req StandaloneStartRequest) *ApiError {
	if _, err := t.s.sweepsRootDir(); err != nil {
		return err
	}
	if !t.local() {
		snap, err := t.s.onlineNode(t.nodeID)
		if err != nil {
			return err
		}
		_, _, _, _, _, _, _, err = resolveRemoteServiceAssets(snap, req)
		return err
	}
	statOK := func(p string) bool { _, err := os.Stat(p); return p != "" && err == nil }
	reg := t.s.registry()
	eng, ok := findRegistryEntry(reg.engines, req.Engine)
	if !ok || (cmp.Or(eng.path, eng.engine.Path) != "" && !statOK(cmp.Or(eng.path, eng.engine.Path))) {
		return Err("not_found")
	}
	if eng.installation != "" {
		if exe, ok := expectedEngineExecutable(eng); !ok || !statOK(eng.installation) || !statOK(exe) {
			return Err("not_found")
		}
	}
	mod, ok := findRegistryEntry(reg.models, req.Model)
	return pick(!ok || !mod.model.Available || !statOK(cmp.Or(mod.path, mod.model.Path)), Err("not_found"), (*ApiError)(nil))
}
func (t nodeSweepTarget) StartService(ctx context.Context, sweepID string, req StandaloneStartRequest) (EngineState, []string, *ApiError) {
	if t.local() {
		st, startup, err := t.s.startStandalone(ctx, req, sweepID)
		if err != nil || startup.Path == "" {
			return st, nil, cmp.Or(err, Err("engine_candidate_mismatch"))
		}
		return st, append([]string{startup.Path}, startup.Args...), nil
	}
	st, err := t.s.startRemoteService(withSweepCaller(ctx, sweepID), t.nodeID, req, false)
	if err != nil || len(st.Command) == 0 || validateEngineArgsCredentials(st.Command) != nil {
		return st, nil, err
	}
	return st, slices.Clone(st.Command), nil
}
func (t nodeSweepTarget) WaitReady(ctx context.Context, serviceID string) (EngineState, *ApiError) {
	var out EngineState
	var outErr *ApiError
	missingSince := time.Now()
	if !t.s.pollUntil(ctx, pick(t.local(), 200*time.Millisecond, remoteSweepPoll), func() bool {
		var st EngineState
		var found bool
		if t.local() {
			st, found = t.s.ManagedService(serviceID)
		} else {
			snap, err := t.s.onlineNode(t.nodeID)
			if err != nil {
				out, outErr = EngineState{}, err
				return true
			}
			if idx := slices.IndexFunc(snap.Services, func(s EngineState) bool { return s.ServiceID == serviceID }); idx >= 0 {
				st, found = snap.Services[idx], true
			}
		}
		switch {
		case !found:
			if t.local() || time.Since(missingSince) > remoteSweepListGrace {
				out, outErr = EngineState{}, Err("engine_start_failed")
				return true
			}
		case st.State == "running":
			out, outErr = st, nil
			return true
		case st.State != "starting":
			out, outErr = st, cmp.Or(st.Error, Err("engine_start_failed"))
			return true
		default:
			missingSince = time.Now()
		}
		return false
	}) {
		return pick(t.local(), out, EngineState{}), Err("cancelled")
	}
	return out, outErr
}
func (t nodeSweepTarget) LogTail(serviceID string) []string {
	ctx, cancel := context.WithTimeout(cmp.Or[context.Context](t.s.ctx, context.Background()), 10*time.Second)
	defer cancel()
	if text, err := t.s.TargetServiceLogs(ctx, t.nodeID, serviceID, 40); err == nil && strings.TrimSpace(text) != "" {
		return strings.Split(strings.TrimRight(text, "\n"), "\n")
	}
	return nil
}
func (t nodeSweepTarget) StartRun(ctx context.Context, sweepID string, svc EngineState, req StandaloneStartRequest, bundle, reasoning string) (string, *ApiError) {
	b := cmp.Or(strings.TrimSpace(bundle), SweepBundle)
	if t.local() {
		cands, err := t.s.PrepareLocalCandidates(ctx, LocalCandidateRequest{
			ModelName: req.Model, EngineName: req.Engine, Bundles: []string{b},
			ServicePID: svc.Pid, Endpoint: svc.Endpoint, ReasoningMode: reasoning,
			ExtraArgs: slices.Clone(req.ExtraArgs), AutoTune: cloneStrataTuneOverlay(req.AutoTune),
		})
		if err != nil {
			return "", err
		}
		ex := svc
		tasks, err := t.s.StartCandidateRuns(CandidateRunsRequest{Candidates: cands, AllowSingleBundle: true, ExistingService: &ex, SweepID: sweepID})
		if err != nil || len(tasks) != 1 {
			return "", cmp.Or(err, Err("candidate_mismatch"))
		}
		return tasks[0].TaskId, nil
	}
	task, err := t.s.StartNodeCandidateBenchmark(withSweepCaller(ctx, sweepID), t.nodeID, RemoteCandidateBenchmarkRequest{ModelName: req.Model, EngineName: req.Engine, Bundles: []string{b}, ContextSize: req.ContextSize, ReasoningMode: reasoning, ReuseServiceID: svc.ServiceID})
	return task.TaskId, err
}
func (t nodeSweepTarget) findRemoteJob(match func(RemoteNodeJob) bool) (RemoteNodeJob, bool, *ApiError) {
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
func (t nodeSweepTarget) RunTask(taskID string) (RunTask, bool) {
	if t.local() {
		tasks := t.s.RunTasks()
		if i := slices.IndexFunc(tasks, func(rt RunTask) bool { return rt.TaskId == taskID }); i >= 0 {
			return tasks[i], true
		}
		return RunTask{}, false
	}
	j, ok, err := t.findRemoteJob(func(j RemoteNodeJob) bool { return j.Task.TaskId == taskID })
	return withRemoteExit(j), ok && err == nil
}
func (t nodeSweepTarget) CancelRun(taskID string) {
	if t.local() {
		_, _ = t.s.CancelRun(taskID)
		return
	}
	ctx, cancel := context.WithTimeout(cmp.Or[context.Context](t.s.ctx, context.Background()), 10*time.Second)
	defer cancel()
	_, _ = t.s.CancelNodeBenchmark(ctx, t.nodeID, taskID)
}
func (t nodeSweepTarget) RunComplete(runPath string) (bool, *ApiError) {
	if t.local() {
		h, err := t.s.scan(t.s.userSettings())
		if err != nil {
			return false, err
		}
		runs := h.StandaloneRuns
		for _, b := range h.Batches {
			runs = append(runs, b.Runs...)
		}
		if i := slices.IndexFunc(runs, func(r RunSummary) bool { return r.Path == runPath }); i >= 0 {
			r := runs[i]
			return r.Sealed && r.Status == "complete" && str(r.Completeness) == "complete", nil
		}
		_, serr := os.Lstat(runPath)
		return false, pick(!os.IsNotExist(serr), Err("run_unreadable"), (*ApiError)(nil))
	}
	j, ok, err := t.findRemoteJob(func(j RemoteNodeJob) bool { return runPath != "" && str(j.Task.RunPath) == runPath })
	if err != nil {
		return false, err
	}
	task := withRemoteExit(j)
	return ok && task.State == "done" && task.Exit != nil && task.Exit.ExitCode == 0 && str(task.Exit.Completeness) == "complete" && j.RemoteReportID != "", nil
}
func (t nodeSweepTarget) Report(ctx context.Context, runPath string) (sweepReport, *ApiError) {
	finish := func(out sweepReport, idx *ReportIndex, err *ApiError) (sweepReport, *ApiError) {
		if err != nil || idx == nil || len(idx.Runs) != 1 {
			return out, cmp.Or(err, reportUnreadable())
		}
		out.RunID, out.Metrics = idx.Runs[0].Source.RunID, metricsForReportRun(idx.Runs[0])
		return out, nil
	}
	if t.local() {
		sum, res, err := t.s.createReportDetailed(ctx, CreateReportRequest{RunPaths: []string{runPath}}, ReportEventSourceSweep)
		if err != nil {
			return sweepReport{}, err
		}
		out := sweepReport{ReportPath: sum.Path, Exclusivity: t.s.ReportExclusivity(sum.Path)}
		if len(res.TrialTuning) > 0 {
			out.HasTuningSnapshot, out.StartupObs, out.MeasurementContext = true, res.TrialTuning[0].StartupParameters, res.TrialTuning[0].MeasurementContext
		}
		idx, err := t.s.ReportIndex(sum.Path)
		return finish(out, idx, err)
	}
	var j RemoteNodeJob
	var outErr *ApiError
	deadline := time.Now().Add(remoteSweepReportGrace)
	if !t.s.pollUntil(ctx, remoteSweepPoll, func() bool {
		found, ok, err := t.findRemoteJob(func(j RemoteNodeJob) bool { return runPath != "" && str(j.Task.RunPath) == runPath })
		switch {
		case err != nil:
			outErr = err
		case ok && found.RemoteReportID != "":
			j = found
		case time.Now().After(deadline):
			outErr = reportUnreadable()
		default:
			return false
		}
		return true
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
	return finish(out, idx, err)
}
func (t nodeSweepTarget) StopService(ctx context.Context, sweepID, serviceID string) *ApiError {
	if t.local() {
		return t.s.stopManagedServiceAndWait(ctx, serviceID, sweepID)
	}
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
		assessor := pick(s != nil && s.noiseAssessor != nil, func() func(tuning.NoiseSignals) tuning.NoiseAssessment { return s.noiseAssessor }, func() func(tuning.NoiseSignals) tuning.NoiseAssessment { return tuning.AssessNoise })()
		sig := tuning.NoiseSignalsFromMeasurementContext(mc)
		sig.PortInterfered = portInt
		a := assessor(sig)
		it.NoiseStatus, it.NoiseReasons = a.Status, a.Reasons
	}
}
func startupParamCounts(obs map[string]any) (mismatch, unverified int) {
	if sum, ok := obs["summary"].(map[string]any); ok {
		if m, u := integer(sum["mismatch_count"]), integer(sum["unverified_count"]); m != nil || u != nil {
			return max(int(int64Val(m)), 0), max(int(int64Val(u)), 0)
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
		return pick(noArgsIdx >= 0, noArgsIdx, zeroIdx), noArgsIdx >= 0 || zeroIdx >= 0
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
	if rec == nil || len(rec.Items) == 0 || s == nil {
		return
	}
	loadQ := func(ref, rid string) map[string]string {
		var meta studioReportMeta
		if nodeRef, ok := strings.CutPrefix(ref, remoteReportRefPrefix); ok {
			parts := strings.Split(nodeRef, "/")
			if len(parts) != 2 {
				return nil
			}
			idx, err := s.RemoteReportIndex(parts[0], parts[1])
			if err != nil || idx == nil {
				return nil
			}
			meta = buildStudioReportMeta(*idx)
		} else {
			sp, _ := s.resolveReportStudioJSON(ref)
			if sp == "" {
				if info, err := os.Stat(ref); err == nil {
					sp = pickStr(info.IsDir(), filepath.Join(ref, "studio.json"), pickStr(strings.HasSuffix(strings.ToLower(ref), ".json"), ref, ""))
				}
			}
			st, err := os.Stat(sp)
			if sp == "" || err != nil || !st.Mode().IsRegular() {
				return nil
			}
			if meta, _, err = s.loadStudioReportMeta(reportCacheKey(sp), st, true, false); err != nil {
				return nil
			}
		}
		if len(meta.caseQualities) == 0 {
			return nil
		}
		idx := 0
		if want := strings.TrimSpace(rid); want != "" {
			if i := slices.IndexFunc(meta.runIDs, func(id string) bool { return strings.TrimSpace(id) == want }); i >= 0 {
				idx = i
			}
		}
		if idx < len(meta.caseQualities) {
			return meta.caseQualities[idx]
		}
		return nil
	}
	casesByIdx := make(map[int]map[string]string, len(rec.Items))
	for _, it := range rec.Items {
		if ref := strings.TrimSpace(it.ReportPath); it.Status == SweepItemDone && ref != "" {
			if q := loadQ(ref, it.RunID); len(q) > 0 {
				casesByIdx[it.Index] = q
			}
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
	metricName, itemByIdx := cmp.Or(map[string]string{SweepSpeedDecode: "decode_tokens_per_second", SweepSpeedOutput: "output_tokens_per_second"}[metric], metric), make(map[int]SweepItem, len(rec.Items))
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
				coreLog().Error("studio_sweep_ledger_append_failed", "sweep_id", rec.ID, "error", err)
			}
		}
		return nil
	})
}
