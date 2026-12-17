package preparation

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/evidence"
)

type contextSpeedOptionGroup struct {
	canonical string
	names     []string
}

type parsedContextSpeedArg struct {
	group    *contextSpeedOptionGroup
	flag     string
	value    string
	hasValue bool
}

var (
	contextSpeedFixedVariantOptions = map[string]bool{
		"-m": true, "--model": true,
		"-c": true, "--ctx-size": true,
		"-np": true, "--parallel": true,
		"--reasoning": true,
		"--host":      true, "-H": true,
		"--port": true, "-p": true,
		"--cache-ram": true, "-cram": true,
		"--chat-template-kwargs": true,
		"--alias":                true, "-a": true,
	}

	contextSpeedTunableValuedGroups = []contextSpeedOptionGroup{
		{canonical: "-ngl", names: []string{"-ngl", "--gpu-layers", "--n-gpu-layers"}},
		{canonical: "-t", names: []string{"-t", "--threads"}},
		{canonical: "-tb", names: []string{"-tb", "--threads-batch"}},
		{canonical: "-b", names: []string{"-b", "--batch-size"}},
		{canonical: "-ub", names: []string{"-ub", "--ubatch-size"}},
		{canonical: "-fa", names: []string{"-fa", "--flash-attn"}},
		{canonical: "-ctk", names: []string{"-ctk", "--cache-type-k"}},
		{canonical: "-ctv", names: []string{"-ctv", "--cache-type-v"}},
		{canonical: "--device", names: []string{"--device"}},
		{canonical: "--log-verbosity", names: []string{"--log-verbosity"}},
		{canonical: "--ple", names: []string{"--ple"}},
	}

	contextSpeedTunableBoolFlags = map[string]bool{
		"--no-webui":            true,
		"--jinja":               true,
		"--no-cache-prompt":     true,
		"--no-cache-idle-slots": true,
		"--slots":               true,
		"--no-mmap":             true,
		"--mlock":               true,
		"--no-warmup":           true,
		"--no-context-shift":    true,
		"--metrics":             true,
	}

	csBundleOnce sync.Once
	csBundleDoc  map[string]any
	csBundleErr  error
)

func embeddedContextSpeedBundle() (map[string]any, error) {
	csBundleOnce.Do(func() {
		_, _, csBundleDoc, csBundleErr = candResolveRegisteredBundle(bundles.ContextSpeedBundleID)
	})
	return csBundleDoc, csBundleErr
}

func lookupContextSpeedValuedGroup(opt string) *contextSpeedOptionGroup {
	for i := range contextSpeedTunableValuedGroups {
		if slices.Contains(contextSpeedTunableValuedGroups[i].names, opt) {
			return &contextSpeedTunableValuedGroups[i]
		}
	}
	return nil
}

func isContextSpeedKnownOption(tok string) bool {
	opt, _, _ := strings.Cut(tok, "=")
	return contextSpeedFixedVariantOptions[opt] ||
		lookupContextSpeedValuedGroup(opt) != nil ||
		contextSpeedTunableBoolFlags[opt]
}

func parseContextSpeedVariantArgs(raw []string) ([]parsedContextSpeedArg, error) {
	cleaned, err := SanitizeExtraArgsWithLAN(raw, false)
	if err != nil {
		return nil, err
	}
	parsed := make([]parsedContextSpeedArg, 0, len(cleaned))
	seenValued := make(map[string]bool)
	seenBool := make(map[string]bool)

	for i := 0; i < len(cleaned); i++ {
		tok := cleaned[i]
		opt, inline, hasEq := strings.Cut(tok, "=")
		if contextSpeedFixedVariantOptions[opt] {
			return nil, fmt.Errorf("context_speed_startup_option_forbidden: %s", opt)
		}
		if group := lookupContextSpeedValuedGroup(opt); group != nil {
			var val string
			if hasEq {
				val = inline
			} else {
				if i+1 >= len(cleaned) {
					return nil, fmt.Errorf("startup_value_missing: %s", opt)
				}
				i++
				val = cleaned[i]
			}
			if val == "" || strings.HasPrefix(val, "--") || isContextSpeedKnownOption(val) || !isValueToken(val) {
				return nil, fmt.Errorf("startup_value_missing: %s", opt)
			}
			if seenValued[group.canonical] {
				return nil, fmt.Errorf("startup_option_ambiguous: %s", group.canonical)
			}
			if err := validateContextSpeedValuedArg(group.canonical, val); err != nil {
				return nil, err
			}
			seenValued[group.canonical] = true
			parsed = append(parsed, parsedContextSpeedArg{
				group:    group,
				flag:     group.canonical,
				value:    val,
				hasValue: true,
			})
			continue
		}
		if contextSpeedTunableBoolFlags[opt] {
			if hasEq {
				return nil, fmt.Errorf("startup_option_unsupported: %s", tok)
			}
			if seenBool[opt] {
				return nil, fmt.Errorf("startup_option_ambiguous: %s", opt)
			}
			seenBool[opt] = true
			parsed = append(parsed, parsedContextSpeedArg{flag: opt})
			continue
		}
		return nil, fmt.Errorf("startup_option_unsupported: %s", tok)
	}
	return parsed, nil
}

func validateContextSpeedValuedArg(canonical, val string) error {
	switch canonical {
	case "--log-verbosity":
		if val != "4" {
			return errors.New("startup_recipe_mismatch")
		}
	case "-t", "-tb":
		n, err := strconv.Atoi(val)
		if err != nil || n <= 0 {
			return fmt.Errorf("startup_recipe_mismatch: %s", canonical)
		}
	case "-ngl":
		if val != "auto" && val != "all" {
			n, err := strconv.Atoi(val)
			if err != nil || n < 0 {
				return fmt.Errorf("startup_recipe_mismatch: %s", canonical)
			}
		}
	}
	return nil
}

// replaceOrAppendStartupOption replaces all occurrences of any option in names
// inside startup_args (starting from index 0, unlike argv[1:]) with a single
// canonical+value pair, or appends it when absent.
func replaceOrAppendStartupOption(args []string, names []string, canonical, value string) []string {
	out := make([]string, 0, len(args)+2)
	replaced := false
	for i := 0; i < len(args); {
		tok := args[i]
		key, _, hasEq := strings.Cut(tok, "=")
		if slices.Contains(names, tok) {
			if !replaced {
				out = append(out, canonical, value)
				replaced = true
			}
			if i+1 < len(args) {
				i += 2
			} else {
				i++
			}
			continue
		}
		if hasEq && slices.Contains(names, key) {
			if !replaced {
				out = append(out, canonical, value)
				replaced = true
			}
			i++
			continue
		}
		out = append(out, tok)
		i++
	}
	if !replaced {
		out = append(out, canonical, value)
	}
	return out
}

func removeStartupOption(args []string, names []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); {
		tok := args[i]
		key, _, hasEq := strings.Cut(tok, "=")
		if slices.Contains(names, tok) {
			if i+1 < len(args) {
				i += 2
			} else {
				i++
			}
			continue
		}
		if hasEq && slices.Contains(names, key) {
			i++
			continue
		}
		out = append(out, tok)
		i++
	}
	return out
}

func startupOptionValue(args []string, names []string) (string, bool) {
	for i := 0; i < len(args); i++ {
		opt, inline, hasEq := strings.Cut(args[i], "=")
		if !slices.Contains(names, opt) {
			continue
		}
		if hasEq {
			return inline, true
		}
		if i+1 < len(args) {
			return args[i+1], true
		}
		return "", false
	}
	return "", false
}

// MergeContextSpeedStartupArgs merges group gpuLayers and variant extraArgs into
// baseArgs in place without duplicating any option or alias.
func MergeContextSpeedStartupArgs(baseArgs []string, gpuLayers *int, extraArgs []string) ([]string, error) {
	updated := append([]string(nil), baseArgs...)
	nglGroup := lookupContextSpeedValuedGroup("-ngl")
	if gpuLayers != nil {
		if *gpuLayers < -1 {
			return nil, errors.New("invalid_gpu_layers")
		}
		nglVal := strconv.Itoa(*gpuLayers)
		if *gpuLayers == -1 {
			nglVal = "999"
		}
		updated = replaceOrAppendStartupOption(updated, nglGroup.names, nglGroup.canonical, nglVal)
	}

	parsed, err := parseContextSpeedVariantArgs(extraArgs)
	if err != nil {
		return nil, err
	}
	for _, item := range parsed {
		if item.hasValue {
			updated = replaceOrAppendStartupOption(updated, item.group.names, item.group.canonical, item.value)
		} else if !slices.Contains(updated, item.flag) {
			updated = append(updated, item.flag)
		}
	}
	return updated, nil
}

// ValidateContextSpeedStartupArgs validates a complete prism_llama_server_v1
// startup_args slice against the authoritative config context-speed.v1 contract.
func ValidateContextSpeedStartupArgs(args []string, contextSize int, backend string) error {
	caseID, supported := config.ContextSpeedCases()[contextSize]
	if !supported {
		return &evidence.ContractError{Field: "context_speed.profile", Reason: "context_unsupported"}
	}
	for _, tok := range args {
		opt, _, _ := strings.Cut(tok, "=")
		if opt == "--alias" || opt == "-a" {
			return &evidence.ContractError{Field: "context_speed.profile", Reason: "startup_option_unsupported"}
		}
	}
	bundleDoc, err := embeddedContextSpeedBundle()
	if err != nil {
		return err
	}
	effBackend := strings.TrimSpace(backend)
	if effBackend == "" {
		if _, hasDev := startupOptionValue(args, []string{"--device"}); hasDev {
			effBackend = "cuda"
		} else {
			effBackend = "cpu"
		}
	}
	argsAny := make([]any, len(args))
	for i, a := range args {
		argsAny[i] = a
	}
	gen := config.ContextSpeedGeneration()
	cfg := map[string]any{
		"bundle": map[string]any{"version": config.ContextSpeedBundleVersion},
		"engine": map[string]any{
			"adapter":      PrismLlamaServerAdapter,
			"backend":      effBackend,
			"startup_args": argsAny,
		},
		"conditions": map[string]any{
			"context_size": int64(contextSize),
			"slots":        int64(1),
			"cache_policy": "disabled",
		},
		"generation": gen,
		"execution": map[string]any{
			"repeats":               int64(1),
			"concurrency":           int64(1),
			"warmup_count":          int64(0),
			"order":                 "fixed",
			"require_fresh_process": false,
		},
	}
	workload := map[string]any{
		"workload_id":          "context-speed",
		"purpose":              "performance",
		"repeats":              int64(5),
		"output_mode":          config.FixedOutputMode,
		"protocol":             map[string]any{"kind": "fixed", "case_ids": []any{caseID}},
		"input_target_tokens":  nil,
		"output_budget_tokens": gen["max_tokens"],
	}
	_, err = config.ClassifyWorkloadInputs(workload, cfg, bundleDoc, config.ContextSpeedProfile)
	return err
}

// ValidateContextSpeedVariantArgs statically verifies that matrix variant args
// are compatible with the context-speed.v1 whitelist and fixed startup recipe.
func ValidateContextSpeedVariantArgs(args []string) error {
	baseArgs := []string{
		"-m", "/synthetic/model.gguf",
		"-ngl", "99",
		"-t", "4",
		"-tb", "4",
		"-c", "65536",
		"-np", "1",
		"--host", "127.0.0.1",
		"--port", "8080",
		"--reasoning", "off",
		"--jinja",
		"--chat-template-kwargs", `{"enable_thinking":false}`,
		"--no-cache-prompt",
		"--no-cache-idle-slots",
		"--cache-ram", "0",
		"--slots",
	}
	merged, err := MergeContextSpeedStartupArgs(baseArgs, nil, args)
	if err != nil {
		return err
	}
	backend := "metal"
	if ngl, ok := startupOptionValue(merged, []string{"-ngl", "--gpu-layers", "--n-gpu-layers"}); ok && ngl == "0" {
		backend = "cpu"
	} else if _, hasDev := startupOptionValue(merged, []string{"--device"}); hasDev {
		backend = "cuda"
	}
	return ValidateContextSpeedStartupArgs(merged, 65536, backend)
}
