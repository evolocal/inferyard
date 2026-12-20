package config

import (
	"sort"
	"strings"

	"inferyard/internal/evidence"
)

var (
	llamaOptions = map[string][]string{
		"flash_attention": {"-fa", "--flash-attn"},
		"batch_size":      {"-b", "--batch-size"},
		"ubatch_size":     {"-ub", "--ubatch-size"},
		"kv_cache_type_k": {"-ctk", "--cache-type-k"},
		"kv_cache_type_v": {"-ctv", "--cache-type-v"},
		"gpu_layers":      {"-ngl", "--gpu-layers", "--n-gpu-layers"},
	}

	observableTuning = map[string]map[string]bool{
		"llama-cpp": {
			"flash_attention": true,
			"batch_size":      true,
			"ubatch_size":     true,
			"kv_cache_type_k": true,
			"kv_cache_type_v": true,
			"gpu_layers":      true,
		},
	}
)

func validateEnvMap(raw any) error {
	env, ok := asMap(raw)
	if !ok {
		return &evidence.ContractError{Field: "installation.environment", Reason: "invalid declared process environment"}
	}
	for k, vRaw := range env {
		v, ok := vRaw.(string)
		if !envNameRe.MatchString(k) || !ok || strings.ContainsRune(v, '\x00') {
			return &evidence.ContractError{Field: "installation.environment", Reason: "invalid declared process environment"}
		}
		if (secretKeyRe.MatchString(strings.ToUpper(k)) && strings.TrimSpace(v) != "") || hasEmbeddedURLCredentials(v) {
			return &evidence.ContractError{Field: "installation.environment", Reason: "plaintext credentials are not allowed in declared process environment"}
		}
	}
	if pmRaw, exists := env["PROMETHEUS_MULTIPROC_DIR"]; exists {
		pm, _ := pmRaw.(string)
		if !isAbsolutePath(pm) {
			return &evidence.ContractError{Field: "installation.environment", Reason: "invalid declared process environment"}
		}
	}
	return nil
}

func validateInstallationEnvironment(decl map[string]any) (map[string]any, error) {
	if err := validateEnvMap(decl["environment"]); err != nil {
		return nil, err
	}
	rootEnv, _ := asMap(decl["environment"])
	if wRaw, exists := decl["worker_environment"]; exists {
		if err := validateEnvMap(wRaw); err != nil {
			return nil, err
		}
		wEnv, _ := asMap(wRaw)
		return wEnv, nil
	}
	return rootEnv, nil
}

func llamaArguments(args []string) (map[string]string, error) {
	observed := map[string]string{}
	for idx, arg := range args {
		name, inline, hasEq := strings.Cut(arg, "=")
		for key, spellings := range llamaOptions {
			matched := false
			for _, sp := range spellings {
				if name == sp {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
			if hasEq && inline != "" {
				observed[key] = inline
			} else if !hasEq && idx+1 < len(args) {
				observed[key] = args[idx+1]
			} else {
				return nil, &evidence.ContractError{Field: "config.engine.startup_args", Reason: key + " without value"}
			}
		}
	}
	return observed, nil
}

func validateTuning(engine map[string]any) error {
	rawTuning, exists := engine["tuning"]
	if !exists || rawTuning == nil {
		return nil
	}
	tuning, ok := asMap(rawTuning)
	if !ok {
		return &evidence.ContractError{Field: "config.engine.tuning", Reason: "invalid type or non-finite number"}
	}
	family, _ := engine["family"].(string)
	allowed := observableTuning[family]
	for k := range tuning {
		if k == "prompt_cache" {
			continue
		}
		if allowed == nil || !allowed[k] {
			return &evidence.ContractError{Field: "config.engine.tuning", Reason: "tuning not observable for " + family}
		}
	}
	if _, hasPC := tuning["prompt_cache"]; hasPC && family != "llama-cpp" {
		return &evidence.ContractError{Field: "config.engine.tuning.prompt_cache", Reason: "not controllable for " + family}
	}
	if family == "llama-cpp" {
		args, _ := stringSlice(engine["startup_args"])
		observed, err := llamaArguments(args)
		if err != nil {
			return err
		}
		keys := make([]string, 0, len(tuning))
		for k := range tuning {
			if k != "prompt_cache" {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			val, _ := tuning[k].(string)
			if observed[k] != val {
				return &evidence.ContractError{Field: "config.engine.tuning." + k, Reason: "differs from startup_args"}
			}
		}
	}
	return nil
}

func validateLocalConfig(cfg map[string]any) error {
	eng, _ := asMap(cfg["engine"])
	model, _ := asMap(cfg["model"])
	ep, _ := asMap(cfg["endpoint"])
	cond, _ := asMap(cfg["conditions"])
	gen, _ := asMap(cfg["generation"])

	family, _ := eng["family"].(string)
	kind, _ := model["kind"].(string)
	localPath, _ := model["local_path"].(string)
	isStrata := isStrataFamily(family)

	allowedKind := false
	switch {
	case isDirectoryFamily(family):
		allowedKind = kind == "directory"
	case isStrata:
		allowedKind = kind == "gguf" || kind == "directory" || kind == "strata"
	case family == "ninfer":
		allowedKind = kind == "ninfer"
	default:
		allowedKind = kind == "gguf"
	}

	_, hasPSPath := eng["polystrata_config_path"]
	_, hasPSSHA := eng["polystrata_config_sha256"]
	_, hasBindPath := ep["binding_path"]
	_, hasBindSHA := ep["binding_sha256"]
	backend, _ := eng["backend"].(string)

	backendAllowed := isStrata || family == "llama-cpp" || backend == "metal" ||
		((family == "vllm" || family == "ninfer") && (backend == "cuda" || backend == "cpu"))
	backendReason := "non-polystrata local profiles require metal backend"
	if family == "vllm" || family == "ninfer" {
		backendReason = family + " local profiles require metal, cuda, or cpu backend"
	}

	checks := []struct {
		ok     bool
		field  string
		reason string
	}{
		{cfg["definition"] == LocalConfigDefinition, "config.definition", "unsupported definition"},
		{eng["adapter"] == LocalAdapter, "config.engine.adapter", "profile mismatch"},
		{allowedKind, "config.model.kind", "engine/model kind mismatch"},
		{kind != "gguf" || pathSuffixLower(localPath, false) == ".gguf", "config.model.local_path", "single GGUF required"},
		{kind != "strata" || pathSuffixLower(localPath, false) == ".strata", "config.model.local_path", "single Strata model required"},
		{kind != "ninfer" || pathSuffixLower(localPath, false) == ".ninfer", "config.model.local_path", "single NInfer container required"},
		{isStrata == hasPSPath, "config.engine.polystrata_config_path", "polystrata_config_path is required for polystrata and strata only"},
		{isStrata == hasPSSHA, "config.engine.polystrata_config_sha256", "polystrata_config_sha256 is required for polystrata and strata only"},
		{!hasPSPath || isAbsolutePath(stringVal(eng["polystrata_config_path"])), "config.engine.polystrata_config_path", "absolute path required"},
		{backendAllowed, "config.engine.backend", backendReason},
		{hasBindPath == hasBindSHA, "config.endpoint", "binding path and hash must occur together"},
	}
	for _, c := range checks {
		if !c.ok {
			return &evidence.ContractError{Field: c.field, Reason: c.reason}
		}
	}
	if err := validateTuning(eng); err != nil {
		return err
	}
	if err := validateEnvMap(eng["environment"]); err != nil {
		return err
	}
	if loaded, ok := cond["model_loaded"].(bool); !ok || !loaded {
		return &evidence.ContractError{Field: "config.conditions.model_loaded", Reason: "formal binding requires a loaded local model"}
	}
	maxTok, _ := asInt64(gen["max_tokens"])
	ctxSize, _ := asInt64(cond["context_size"])
	if maxTok > ctxSize {
		return &evidence.ContractError{Field: "config.generation.max_tokens", Reason: "exceeds total context size"}
	}
	return nil
}

func stringVal(v any) string {
	s, _ := v.(string)
	return s
}

func fixedOutputEnabled(workload map[string]any) bool {
	return workload["output_mode"] == FixedOutputMode
}

func validateFixedOutput(workload, cfg, bundle map[string]any) error {
	if !fixedOutputEnabled(workload) {
		return nil
	}
	eng, _ := asMap(cfg["engine"])
	if isLabAdapter(stringVal(eng["adapter"])) {
		return &evidence.ContractError{Field: "output_mode", Reason: "lab adapters support natural serial text only"}
	}
	proto, _ := asMap(workload["protocol"])
	if workload["purpose"] != "performance" || proto["kind"] != "fixed" {
		return &evidence.ContractError{Field: "output_mode", Reason: "strict output requires fixed performance workload"}
	}
	gen, _ := asMap(cfg["generation"])
	if stop, ok := asSlice(gen["stop"]); ok && len(stop) > 0 {
		return &evidence.ContractError{Field: "output_mode", Reason: "strict output requires empty explicit stop sequences"}
	}
	caseIDs, _ := stringSlice(proto["case_ids"])
	selected := make(map[string]bool, len(caseIDs))
	for _, id := range caseIDs {
		selected[id] = true
	}
	budget, _ := asInt64(workload["output_budget_tokens"])
	cases, _ := asSlice(bundle["cases"])
	for _, rc := range cases {
		cm, ok := asMap(rc)
		if !ok || !selected[stringVal(cm["case_id"])] {
			continue
		}
		if cm["category"] != "performance" {
			return &evidence.ContractError{Field: "output_mode", Reason: "requires performance cases with consistent target"}
		}
		rules, _ := asMap(cm["rules"])
		if target, exists := rules["output_target_tokens"]; exists && target != nil {
			tVal, ok := asInt64(target)
			if !ok || tVal != budget {
				return &evidence.ContractError{Field: "output_mode", Reason: "requires performance cases with consistent target"}
			}
		}
	}
	return nil
}
