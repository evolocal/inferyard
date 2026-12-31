package pages

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/tuning"
	"inferyard/studio/internal/l10n"
)

const (
	autoTuneDefaultDraftMissingPrefix = "no draft model configured (default "
	autoTuneDefaultDraftMissingSuffix = " snapshot not found in local hugging face hub cache)"
)

var (
	autoTuneSkipReasonKeys = map[string]string{
		"quick mode budget (select thorough to test)":            "sweep.strata.skip.quick_budget",
		"increases prefill scratch memory (goal is save ram)":    "sweep.strata.skip.prefill_scratch_ram",
		"gpu prefill micro-batch optimization":                   "sweep.strata.skip.gpu_prefill_ubatch",
		"few cpu cores":                                          "sweep.strata.skip.few_cpu_cores",
		"preloads full model into ram (goal is save ram)":        "sweep.strata.skip.preload_ram_goal",
		"insufficient ram to preload full model":                 "sweep.strata.skip.insufficient_preload_ram",
		"requires allow quantized tuning":                        "sweep.strata.skip.requires_allow_lossy",
		"requires allow small differences":                       "sweep.strata.skip.requires_allow_small_diffs",
		"requires allow-small-differences":                       "sweep.strata.skip.requires_allow_small_diffs",
		"requires allow_small_differences":                       "sweep.strata.skip.requires_allow_small_diffs",
		"requires --allow-small-differences":                     "sweep.strata.skip.requires_allow_small_diffs",
		"recurrent/hybrid cache does not support --kv-bits":      "sweep.strata.skip.mlx_hybrid_kv_bits",
		"cpu backend does not use gpu kv utilization":            "sweep.strata.skip.cpu_no_gpu_kv",
		"increases reserved gpu memory (goal is save ram)":       "sweep.strata.skip.reserved_gpu_mem_goal",
		"low vram cap (goal is speed)":                           "sweep.strata.skip.low_vram_speed_goal",
		"model exceeds 30% gpu vram budget":                      "sweep.strata.skip.exceeds_30pct_vram",
		"cuda backend optimization":                              "sweep.strata.skip.cuda_only_opt",
		"increases prefill activation memory (goal is save ram)": "sweep.strata.skip.prefill_act_mem_goal",
		"requires cuda gpu":                                      "sweep.strata.skip.requires_cuda",
		"increases kv memory (goal is save ram)":                 "sweep.strata.skip.kv_mem_goal",
		"model has no ple table":                                 "sweep.strata.skip.no_ple_table",
		"loads full ple table into ram (goal is save ram)":       "sweep.strata.skip.ple_ram_goal",
		"insufficient unified memory for full ple table":         "sweep.strata.skip.insufficient_ple_mem",
		"dense model (no routed experts)":                        "sweep.strata.skip.dense_no_experts",
		"pins all experts in ram (goal is save ram)":             "sweep.strata.skip.experts_ram_goal",
		"insufficient unified memory to pin all experts":         "sweep.strata.skip.insufficient_experts_mem",
		"conflicts with --mmproj":                                "sweep.strata.skip.conflicts_mmproj",
		"text-only model (no vision tower)":                      "sweep.strata.skip.text_only_model",
		"no draft model configured":                              "sweep.strata.skip.no_draft_model",
		"already model default (bf16)":                           "sweep.strata.skip.already_default_bf16",
		"already model default (auto)":                           "sweep.strata.skip.already_default_auto",
		"requires apple silicon m5+":                             "sweep.strata.skip.requires_m5",
		"moe model (ane prefill only applies to dense ffn)":      "sweep.strata.skip.moe_no_ane",
		"pure attention model (no recurrent state)":              "sweep.strata.skip.no_recurrent_state",
		"qwen4-35b-a3b only":                                     "sweep.strata.skip.qwen4_only",
		"muse glimmer only":                                      "sweep.strata.skip.muse_glimmer_only",
	}

	autoTuneProgressExactKeys = map[string]string{
		"measuring baseline performance":                       "sweep.strata.progress.measuring_baseline",
		"measuring baseline":                                   "sweep.strata.progress.measuring_baseline",
		"arm skipped (probe failed)":                           "sweep.strata.progress.arm_probe_failed",
		"arm skipped (invalid throughput)":                     "sweep.strata.progress.arm_invalid_throughput",
		"combination failed; keeping best single arm":          "sweep.strata.progress.combination_failed",
		"running paired abba confirmation":                     "sweep.strata.progress.confirming_abba",
		"default settings already performed best":              "sweep.strata.result.default_confirmed",
		"time budget exhausted before paired abba confirmation": "sweep.strata.progress.budget_exhausted_confirm",
		"abba confirmation failed":                                 "sweep.strata.progress.abba_failed",
		"abba confirmation did not confirm improvement":            "sweep.strata.progress.abba_no_gain",
		"abba baseline drift exceeded limit; downgraded to leaning": "sweep.strata.progress.abba_baseline_drift",
		"waiting for thermal washout between abba blocks":          "sweep.strata.progress.abba_washout",
		"abba thermal carryover or throttling exceeded limit; downgraded to leaning": "sweep.strata.progress.abba_thermal_carryover",
		"abba confirmation downgraded result to leaning":           "sweep.strata.progress.abba_leaning",
	}

	autoTuneProgressPhaseKeys = map[string]string{
		"baseline":   "sweep.strata.progress.phase_baseline",
		"evaluating": "sweep.strata.progress.phase_evaluating",
		"combining":  "sweep.strata.progress.phase_combining",
		"confirming": "sweep.strata.progress.phase_confirming",
		"done":       "sweep.strata.progress.phase_done",
	}

	reAutoTuneBaselineSpeed = regexp.MustCompile(`(?i)^baseline ([0-9]+(?:\.[0-9]+)?) tok/s$`)
	reAutoTuneTestingCombo  = regexp.MustCompile(`(?i)^testing combination of ([0-9]+) winning arms$`)
	reAutoTuneTestingArm    = regexp.MustCompile(`(?i)^testing ([a-zA-Z0-9_.-]+)$`)
	reAutoTuneComboResult   = regexp.MustCompile(`(?i)^combination: ([0-9]+(?:\.[0-9]+)?) tok/s \(([+-][0-9]+(?:\.[0-9]+)?%)\)$`)
	reAutoTuneArmResult     = regexp.MustCompile(`(?i)^([a-zA-Z0-9_.-]+): ([0-9]+(?:\.[0-9]+)?) tok/s \(([+-][0-9]+(?:\.[0-9]+)?%)\)$`)
	reAutoTuneTunedSummary  = regexp.MustCompile(`(?i)^tuned ([+-][0-9]+(?:\.[0-9]+)?%) \(([0-9]+(?:\.[0-9]+)?) -> ([0-9]+(?:\.[0-9]+)?) tok/s\)$`)
)

func autoTuneScalarText(raw any) string {
	switch v := raw.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(v)
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return ""
		}
		if i := int64(v); float64(i) == v && !math.Signbit(v) {
			return strconv.FormatInt(i, 10)
		}
		return strconv.FormatFloat(v, 'f', -1, 64)
	case float32:
		return autoTuneScalarText(float64(v))
	case json.Number:
		return strings.TrimSpace(v.String())
	default:
		return strings.TrimSpace(fmt.Sprint(v))
	}
}

func lookupAutoTuneArmLabel(name string) (string, bool) {
	trimmed := strings.ToLower(strings.TrimSpace(name))
	if trimmed == "" || trimmed == "threads_perf_val" || strings.ContainsAny(trimmed, ". /:") {
		return "", false
	}
	key := "sweep.strata.arm." + trimmed
	if !l10n.HasMessage(l10n.LanguageEn, key) {
		return "", false
	}
	return tr(key), true
}

func localizedAutoTuneArmName(raw string) string {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "—"
	}
	if lbl, ok := lookupAutoTuneArmLabel(name); ok {
		return lbl
	}
	return name
}

func localizedAutoTuneArmLabel(arm tuning.StrataTunePlanArm) string {
	name := strings.TrimSpace(arm.Name)
	if name == "threads_perf" {
		if val := autoTuneScalarText(arm.Value); val != "" {
			return trf("sweep.strata.arm.threads_perf_val", "threads", val)
		}
		return tr("sweep.strata.arm.threads_perf")
	}
	if lbl, ok := lookupAutoTuneArmLabel(name); ok {
		return lbl
	}
	return cmp.Or(strings.TrimSpace(arm.Description), name, strings.TrimSpace(arm.Knob))
}

func localizedAutoTuneSkipReason(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	low := strings.ToLower(trimmed)
	if key, ok := autoTuneSkipReasonKeys[low]; ok {
		return tr(key)
	}
	if strings.HasPrefix(low, autoTuneDefaultDraftMissingPrefix) && strings.HasSuffix(low, autoTuneDefaultDraftMissingSuffix) {
		repo := strings.TrimSpace(trimmed[len(autoTuneDefaultDraftMissingPrefix) : len(trimmed)-len(autoTuneDefaultDraftMissingSuffix)])
		if repo != "" {
			return trf("sweep.strata.skip.no_draft_model_default_missing", "repo", repo)
		}
	}
	return trimmed
}

func renderAutoTuneSkippedRow(sk tuning.StrataTunePlanSkipped) {
	t, clr, _, rel := swpTok()
	name := localizedAutoTuneArmName(sk.Name)
	reason := localizedAutoTuneSkipReason(sk.Reason)
	if reason == "" {
		swpTxt(name, t.Type.Caption, 500, clr.FgPrimary, false)
		return
	}
	ui.Row().Style(fillMin0, s.Wrap(true), s.Align(s.Start), s.Gap(rel.Atomic)).Children(func() {
		swpTxt(name, t.Type.Caption, 500, clr.FgPrimary, false, swpNoShr)
		swpTxt("·", t.Type.Caption, 400, clr.FgTertiary, false, swpNoShr)
		swpTxt(reason, t.Type.Caption, 400, clr.FgSecondary, false, s.Grow(1), s.MinWidth(180))
	})
}

func localizedAutoTuneUnsupportedCodeReason(code, fallback string) string {
	switch c := strings.TrimSpace(code); c {
	case "":
	case "local_engine_platform_unsupported":
		return tr("err.local.family_unsupported")
	case "platform_unsupported":
		return tr("err.unsupported_platform")
	default:
		if msg, ok := humanKnown(c); ok {
			return msg
		}
	}
	return strings.TrimSpace(fallback)
}

func localizedAutoTuneUnsupportedReason(plan *tuning.StrataTunePlan) string {
	if plan == nil {
		return ""
	}
	return localizedAutoTuneUnsupportedCodeReason(plan.ErrorCode, plan.UnsupportedReason)
}

func localizedAutoTuneProgressDetail(prog tuning.StrataTuneProgress) string {
	if msg := strings.TrimSpace(prog.Message); msg != "" {
		if key, ok := autoTuneProgressExactKeys[strings.ToLower(msg)]; ok {
			return tr(key)
		}
		if m := reAutoTuneBaselineSpeed.FindStringSubmatch(msg); len(m) == 2 {
			return trf("sweep.strata.progress.baseline_speed", "speed", m[1])
		}
		if m := reAutoTuneTestingCombo.FindStringSubmatch(msg); len(m) == 2 {
			return trf("sweep.strata.progress.testing_combination", "count", m[1])
		}
		if m := reAutoTuneTestingArm.FindStringSubmatch(msg); len(m) == 2 {
			return trf("sweep.strata.progress.testing_arm", "arm", localizedAutoTuneArmName(m[1]))
		}
		if m := reAutoTuneComboResult.FindStringSubmatch(msg); len(m) == 3 {
			return trf("sweep.strata.progress.combination_result", "speed", m[1], "gain", m[2])
		}
		if m := reAutoTuneArmResult.FindStringSubmatch(msg); len(m) == 4 {
			return trf("sweep.strata.progress.arm_result", "arm", localizedAutoTuneArmName(m[1]), "speed", m[2], "gain", m[3])
		}
		if m := reAutoTuneTunedSummary.FindStringSubmatch(msg); len(m) == 4 {
			return trf("sweep.strata.progress.tuned_summary", "gain", m[1], "base", m[2], "tuned", m[3])
		}
		return msg
	}
	if arm := strings.TrimSpace(prog.CurrentArm); arm != "" {
		switch strings.ToLower(arm) {
		case "baseline":
			return tr("sweep.strata.progress.phase_baseline")
		case "combination":
			return tr("sweep.strata.progress.phase_combining")
		default:
			return localizedAutoTuneArmName(arm)
		}
	}
	if phase := strings.TrimSpace(prog.Phase); phase != "" {
		if key, ok := autoTuneProgressPhaseKeys[strings.ToLower(phase)]; ok {
			return tr(key)
		}
		return phase
	}
	return ""
}
