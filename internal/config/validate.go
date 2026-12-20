package config

import (
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

var (
	urlAuthorityRe     = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://([^\s/?#"]+)`)
	envNameRe          = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	secretKeyRe        = regexp.MustCompile(`(?:PASSWORD|PASSWD|SECRET|API_?KEY|ACCESS_KEY|PRIVATE_KEY|AUTH_KEY|BEARER|MYSQL_PWD)|(?:^|_)TOKEN(?:$|_)`)
	credentialFlags    = map[string]bool{"--api-key": true, "--api-key-file": true, "--password": true, "--token": true, "-hft": true, "--hf-token": true}
	powerPolicySources = map[string]bool{"macos.iokit.power-policy.v1": true, "macos.pmset.power-policy.v1": true}
	llamaOptions       = map[string][]string{
		"flash_attention": {"-fa", "--flash-attn"}, "batch_size": {"-b", "--batch-size"},
		"ubatch_size": {"-ub", "--ubatch-size"}, "kv_cache_type_k": {"-ctk", "--cache-type-k"},
		"kv_cache_type_v": {"-ctv", "--cache-type-v"}, "gpu_layers": {"-ngl", "--gpu-layers", "--n-gpu-layers"},
	}
)

func hasEmbeddedURLCredentials(v string) bool {
	for _, m := range urlAuthorityRe.FindAllStringSubmatch(v, -1) {
		if strings.Contains(m[1], "@") {
			return true
		}
	}
	return false
}

// ValidateEndpoint rejects non-loopback hosts, embedded credentials, query/fragment,
// extra paths, whitespace, port 0, and non-http(s) schemes without echoing the URL.
func ValidateEndpoint(rawURL string) error {
	bad := planContractErr("config.endpoint.url", "requires a loopback origin without credentials")
	if rawURL == "" || strings.ContainsAny(rawURL, "?#") || strings.IndexFunc(rawURL, unicode.IsSpace) >= 0 {
		return bad
	}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil ||
		u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") || strings.Contains(u.Host, "@") {
		return bad
	}
	host := u.Hostname()
	if host == "" {
		return bad
	}
	if idx := strings.LastIndex(u.Host, ":"); idx >= 0 && !strings.HasSuffix(u.Host, "]") {
		if portStr := u.Host[idx+1:]; portStr != "" {
			if port, pErr := strconv.Atoi(portStr); pErr != nil || port < 1 || port > 65535 || strings.TrimLeft(portStr, "0123456789") != "" {
				return bad
			}
		}
	}
	if !strings.EqualFold(host, "localhost") {
		addr, err := netip.ParseAddr(host)
		if err != nil || addr.Zone() != "" {
			return bad
		}
		if addr.Is4In6() {
			addr = addr.Unmap()
		}
		if !addr.IsLoopback() {
			return bad
		}
	}
	return nil
}

// ValidateRuntimeConfig validates runtime config schema, loopback endpoint, credentials, and token budget.
func ValidateRuntimeConfig(cfg map[string]any) error {
	if err := requireInput(cfg, "config"); err != nil {
		return err
	}
	if err := validateConfigDocument("config", cfg); err != nil {
		return err
	}
	if err := ValidateEndpoint(stringVal(asMapOrEmpty(cfg["endpoint"])["url"])); err != nil {
		return err
	}
	args, _ := stringSlice(asMapOrEmpty(cfg["engine"])["startup_args"])
	for idx, arg := range args {
		opt, val, _ := strings.Cut(arg, "=")
		lowered := strings.ToLower(strings.TrimSpace(opt))
		if credentialFlags[lowered] || strings.HasPrefix(lowered, "sk-") ||
			strings.HasPrefix(strings.ToLower(strings.TrimSpace(val)), "sk-") || hasEmbeddedURLCredentials(arg) {
			return planContractErr(fmt.Sprintf("config.engine.startup_args[%d]", idx), "credential arguments are not allowed; use a reference")
		}
	}
	maxTok, _ := asInt64(asMapOrEmpty(cfg["generation"])["max_tokens"])
	ctxSize, _ := asInt64(asMapOrEmpty(cfg["conditions"])["context_size"])
	if maxTok > ctxSize {
		return planContractErr("config.generation.max_tokens", "exceeds total context size")
	}
	return nil
}

func validateConfigDocument(kindName string, cfg map[string]any) error {
	if err := validateConfigSchema(kindName, cfg); err != nil {
		return err
	}
	if IsLocalConfig(cfg) {
		if err := validateLocalConfig(cfg); err != nil {
			return err
		}
	} else if err := validateLabConfig(cfg); err != nil {
		return err
	}
	cond := asMapOrEmpty(cfg["conditions"])
	if err := validateEnvironmentAdmission(cond, "config.conditions.environment_admission"); err != nil {
		return err
	}
	if kindName == "config" {
		if policy, exists := cond["macos_power_policy"]; exists && !validPowerPolicy(policy) {
			return planContractErr("config.conditions.macos_power_policy", "inconsistent native policy")
		}
	}
	return nil
}

func validateEnvironmentAdmission(container map[string]any, field string) error {
	if adm, ok := asMap(asMapOrEmpty(container)["environment_admission"]); ok {
		if fields, ok := stringSlice(adm["required_fields"]); ok {
			return checkUniqueStrings(fields, field+".required_fields")
		}
	}
	return nil
}

func checkUniqueStrings(values []string, field string) error {
	seen := make(map[string]struct{}, len(values))
	for _, v := range values {
		if _, dup := seen[v]; dup {
			return planContractErr(field, "duplicate identifier")
		}
		seen[v] = struct{}{}
	}
	return nil
}

func validPowerPolicy(v any) bool {
	m, ok := asMap(v)
	if !ok || !hasExactKeys(m, []string{"source", "ac_online", "low_power_mode", "power_mode", "power_mode_supported"}) {
		return false
	}
	if !powerPolicySources[stringVal(m["source"])] {
		return false
	}
	if _, ok := m["ac_online"].(bool); !ok {
		return false
	}
	if lpm, ok := asInt64(m["low_power_mode"]); !ok || !isStrictInt(m["low_power_mode"]) || (lpm != 0 && lpm != 1) {
		return false
	}
	supported, ok := m["power_mode_supported"].(bool)
	if !ok {
		return false
	}
	if supported {
		pm, ok := asInt64(m["power_mode"])
		return ok && isStrictInt(m["power_mode"]) && (pm == 0 || pm == 1 || pm == 2)
	}
	return m["power_mode"] == "unsupported"
}

func validateEnvMap(raw any) error {
	env, ok := asMap(raw)
	if !ok {
		return planContractErr("installation.environment", "invalid declared process environment")
	}
	for k, vRaw := range env {
		v, ok := vRaw.(string)
		if !envNameRe.MatchString(k) || !ok || strings.ContainsRune(v, '\x00') {
			return planContractErr("installation.environment", "invalid declared process environment")
		}
		if (secretKeyRe.MatchString(strings.ToUpper(k)) && strings.TrimSpace(v) != "") || hasEmbeddedURLCredentials(v) {
			return planContractErr("installation.environment", "plaintext credentials are not allowed in declared process environment")
		}
	}
	if pmRaw, exists := env["PROMETHEUS_MULTIPROC_DIR"]; exists && !isAbsolutePath(stringVal(pmRaw)) {
		return planContractErr("installation.environment", "invalid declared process environment")
	}
	return nil
}

func validateInstallationEnvironment(decl map[string]any) (map[string]any, error) {
	if err := validateEnvMap(decl["environment"]); err != nil {
		return nil, err
	}
	if wRaw, exists := decl["worker_environment"]; exists {
		if err := validateEnvMap(wRaw); err != nil {
			return nil, err
		}
		return asMapOrEmpty(wRaw), nil
	}
	return asMapOrEmpty(decl["environment"]), nil
}

func validateTuning(engine map[string]any) error {
	rawTuning, exists := engine["tuning"]
	if !exists || rawTuning == nil {
		return nil
	}
	tuning, ok := asMap(rawTuning)
	if !ok {
		return planContractErr("config.engine.tuning", "invalid type or non-finite number")
	}
	family := stringVal(engine["family"])
	for k := range tuning {
		if k == "prompt_cache" {
			if family != "llama-cpp" {
				return planContractErr("config.engine.tuning.prompt_cache", "not controllable for "+family)
			}
		} else if family != "llama-cpp" || llamaOptions[k] == nil {
			return planContractErr("config.engine.tuning", "tuning not observable for "+family)
		}
	}
	if family == "llama-cpp" {
		args, _ := stringSlice(engine["startup_args"])
		observed := map[string]string{}
		for idx, arg := range args {
			name, inline, hasEq := strings.Cut(arg, "=")
			for key, spellings := range llamaOptions {
				if !slices.Contains(spellings, name) {
					continue
				}
				if hasEq && inline != "" {
					observed[key] = inline
				} else if !hasEq && idx+1 < len(args) {
					observed[key] = args[idx+1]
				} else {
					return planContractErr("config.engine.startup_args", key+" without value")
				}
			}
		}
		keys := make([]string, 0, len(tuning))
		for k := range tuning {
			if k != "prompt_cache" {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			if observed[k] != stringVal(tuning[k]) {
				return planContractErr("config.engine.tuning."+k, "differs from startup_args")
			}
		}
	}
	return nil
}

func validateLocalConfig(cfg map[string]any) error {
	eng, model, ep, cond, gen := asMapOrEmpty(cfg["engine"]), asMapOrEmpty(cfg["model"]), asMapOrEmpty(cfg["endpoint"]), asMapOrEmpty(cfg["conditions"]), asMapOrEmpty(cfg["generation"])
	family, kind, localPath, backend := stringVal(eng["family"]), stringVal(model["kind"]), stringVal(model["local_path"]), stringVal(eng["backend"])
	isStrata := isStrataFamily(family)

	var allowedKind bool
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

	backendAllowed := isStrata || family == "llama-cpp" || backend == "metal" || ((family == "vllm" || family == "ninfer") && (backend == "cuda" || backend == "cpu"))
	backendReason := "non-polystrata local profiles require metal backend"
	if family == "vllm" || family == "ninfer" {
		backendReason = family + " local profiles require metal, cuda, or cpu backend"
	}
	for _, c := range []struct {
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
	} {
		if !c.ok {
			return planContractErr(c.field, c.reason)
		}
	}
	if err := validateTuning(eng); err != nil {
		return err
	}
	if err := validateEnvMap(eng["environment"]); err != nil {
		return err
	}
	if loaded, ok := cond["model_loaded"].(bool); !ok || !loaded {
		return planContractErr("config.conditions.model_loaded", "formal binding requires a loaded local model")
	}
	maxTok, _ := asInt64(gen["max_tokens"])
	ctxSize, _ := asInt64(cond["context_size"])
	if maxTok > ctxSize {
		return planContractErr("config.generation.max_tokens", "exceeds total context size")
	}
	return nil
}

func validateFixedOutput(workload, cfg, bundle map[string]any) error {
	if workload["output_mode"] != FixedOutputMode {
		return nil
	}
	if isLabAdapter(stringVal(asMapOrEmpty(cfg["engine"])["adapter"])) {
		return planContractErr("output_mode", "lab adapters support natural serial text only")
	}
	proto := asMapOrEmpty(workload["protocol"])
	if workload["purpose"] != "performance" || proto["kind"] != "fixed" {
		return planContractErr("output_mode", "strict output requires fixed performance workload")
	}
	if stop, ok := asSlice(asMapOrEmpty(cfg["generation"])["stop"]); ok && len(stop) > 0 {
		return planContractErr("output_mode", "strict output requires empty explicit stop sequences")
	}
	caseIDs, _ := stringSlice(proto["case_ids"])
	budget, _ := asInt64(workload["output_budget_tokens"])
	cases, _ := asSlice(bundle["cases"])
	for _, rc := range cases {
		cm := asMapOrEmpty(rc)
		if !slices.Contains(caseIDs, stringVal(cm["case_id"])) {
			continue
		}
		if cm["category"] != "performance" {
			return planContractErr("output_mode", "requires performance cases with consistent target")
		}
		if target, exists := asMapOrEmpty(cm["rules"])["output_target_tokens"]; exists && target != nil {
			if tVal, ok := asInt64(target); !ok || tVal != budget {
				return planContractErr("output_mode", "requires performance cases with consistent target")
			}
		}
	}
	return nil
}
