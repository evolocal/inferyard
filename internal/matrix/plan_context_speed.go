package matrix

import (
	"fmt"
	"strings"

	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/engine"
	"inferyard/internal/evidence"
	"inferyard/internal/preparation"
)

func isContextSpeedSuite(suite string) bool {
	trimmed := strings.TrimSpace(suite)
	if trimmed == "" {
		return false
	}
	return bundles.IsContextSpeedBundle(nil, trimmed)
}

func isContextSpeedTrialParams(params map[string]any) bool {
	suiteList, ok := asStringSlice(params["bundles"])
	if !ok || len(suiteList) == 0 {
		return false
	}
	for _, s := range suiteList {
		if isContextSpeedSuite(s) {
			return true
		}
	}
	return false
}

func effectiveReasoningMode(plan map[string]any) string {
	if r := asString(plan["reasoning_mode"]); r != "" {
		return r
	}
	if isContextSpeedSuite(asString(plan["suite"])) {
		return "off"
	}
	return "on"
}

func validateContextSpeedPlan(plan map[string]any, groups []map[string]any) error {
	if asString(plan["reasoning_mode"]) == "on" {
		return &evidence.ContractError{
			Field:  "matrix_plan.reasoning_mode",
			Reason: "context_speed_requires_reasoning_off",
		}
	}
	allowedCtx := config.ContextSpeedCases()
	for gi, group := range groups {
		engines, _ := asSliceOfMaps(group["engines"])
		for ei, eng := range engines {
			fam := strings.TrimSpace(asString(eng["family"]))
			caps, ok := engine.CapabilitiesOf(fam)
			if !ok || !caps.SupportsContextSpeed {
				return &evidence.ContractError{
					Field:  fmt.Sprintf("matrix_plan.groups[%d].engines[%d].family", gi, ei),
					Reason: "context_speed_requires_llama_cpp",
				}
			}
		}
		contexts, err := extractIntSlice(group["context_sizes"], fmt.Sprintf("matrix_plan.groups[%d].context_sizes", gi))
		if err != nil {
			return err
		}
		for ci, ctxSize := range contexts {
			if _, ok := allowedCtx[ctxSize]; !ok {
				return &evidence.ContractError{
					Field:  fmt.Sprintf("matrix_plan.groups[%d].context_sizes[%d]", gi, ci),
					Reason: "context_unsupported",
				}
			}
		}
		variants, hasVariants := asSliceOfMaps(group["variants"])
		if !hasVariants {
			continue
		}
		for _, variant := range variants {
			args, ok := asStringSlice(variant["args"])
			if !ok {
				return &evidence.ContractError{
					Field:  "matrix_plan.groups.variants.args",
					Reason: "invalid_extra_args",
				}
			}
			if err := preparation.ValidateContextSpeedVariantArgs(args); err != nil {
				return &evidence.ContractError{
					Field:  "matrix_plan.groups.variants.args",
					Reason: err.Error(),
				}
			}
		}
	}
	return nil
}
