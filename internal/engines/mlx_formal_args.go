package engines

import (
	"strconv"
	"strings"

	"inferyard/internal/evidence"
)

type formalMLXArgRule struct {
	minVal      int
	allowedVals []int
}

var formalMLXAllowedFlags = map[string]formalMLXArgRule{
	"--kv-bits":            {allowedVals: []int{4, 8}},
	"--kv-group-size":      {minVal: 1},
	"--quantized-kv-start": {minVal: 0},
	"--prefill-step-size":  {minVal: 1},
	"--max-kv-size":        {minVal: 1},
}

// ValidateFormalMLXExtraArgs verifies that every flag in args belongs to the supported
// formal MLX tuning whitelist with a valid, non-duplicated integer value.
func ValidateFormalMLXExtraArgs(args []string) error {
	seen := make(map[string]bool, len(formalMLXAllowedFlags))
	for i := 0; i < len(args); i++ {
		raw := strings.TrimSpace(args[i])
		flag, val, hasEq := strings.Cut(raw, "=")
		rule, ok := formalMLXAllowedFlags[flag]
		if !ok {
			return &evidence.PreflightError{Code: "mlx_lm_extra_args_unsupported"}
		}
		if seen[flag] {
			return &evidence.PreflightError{Code: "mlx_lm_extra_args_unsupported"}
		}
		seen[flag] = true
		if !hasEq {
			i++
			if i >= len(args) {
				return &evidence.PreflightError{Code: "mlx_lm_extra_args_unsupported"}
			}
			val = strings.TrimSpace(args[i])
		}
		if !validFormalMLXIntValue(val, rule) {
			return &evidence.PreflightError{Code: "mlx_lm_extra_args_unsupported"}
		}
	}
	return nil
}

// ValidateFormalMLXStartupFlags checks any optional formal MLX tuning flags present in
// a full mlx-lm startup_args slice (ignoring unrelated entrypoint/model/network flags).
func ValidateFormalMLXStartupFlags(args []string) error {
	seen := make(map[string]bool, len(formalMLXAllowedFlags))
	for i := 0; i < len(args); i++ {
		raw := strings.TrimSpace(args[i])
		flag, val, hasEq := strings.Cut(raw, "=")
		rule, ok := formalMLXAllowedFlags[flag]
		if !ok {
			continue
		}
		if seen[flag] {
			return &evidence.PreflightError{Code: "mlx_lm_extra_args_unsupported"}
		}
		seen[flag] = true
		if !hasEq {
			i++
			if i >= len(args) {
				return &evidence.PreflightError{Code: "mlx_lm_extra_args_unsupported"}
			}
			val = strings.TrimSpace(args[i])
		}
		if !validFormalMLXIntValue(val, rule) {
			return &evidence.PreflightError{Code: "mlx_lm_extra_args_unsupported"}
		}
	}
	return nil
}

func validFormalMLXIntValue(raw string, rule formalMLXArgRule) bool {
	n, err := strconv.Atoi(raw)
	if err != nil {
		return false
	}
	if len(rule.allowedVals) > 0 {
		for _, allowed := range rule.allowedVals {
			if n == allowed {
				return true
			}
		}
		return false
	}
	return n >= rule.minVal
}
