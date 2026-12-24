package config

import (
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"inferyard/internal/engine"
	"inferyard/internal/evidence"
)

var (
	urlAuthorityRe     = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://([^\s/?#"]+)`)
	envNameRe          = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	secretKeyRe        = regexp.MustCompile(`(?:PASSWORD|PASSWD|SECRET|API_?KEY|ACCESS_KEY|PRIVATE_KEY|AUTH_KEY|BEARER|MYSQL_PWD)|(?:^|_)TOKEN(?:$|_)`)
	credentialFlags    = wordSet("--api-key --api-key-file --password --token -hft --hf-token")
	powerPolicySources = wordSet("macos.iokit.power-policy.v1 macos.pmset.power-policy.v1")
	llamaTuningKeys      = wordSet("flash_attention batch_size ubatch_size kv_cache_type_k kv_cache_type_v gpu_layers")
	tuningProvenanceKeys = wordSet("source answer_class mode gain_pct base_tps tuned_tps changed_args changed_env changed_request_params")
	tuningSources        = wordSet("strata_auto splash_auto llama_cpp_auto mlx_lm_auto vllm_auto inferyard_sweep manual")
	tuningAnswerClasses  = wordSet("exact placement nonrepeatable quality")
	tuningModes          = wordSet("quick thorough")
	llamaOptKey        = map[string]string{
		"-fa": "flash_attention", "--flash-attn": "flash_attention", "-b": "batch_size", "--batch-size": "batch_size",
		"-ub": "ubatch_size", "--ubatch-size": "ubatch_size", "-ctk": "kv_cache_type_k", "--cache-type-k": "kv_cache_type_k",
		"-ctv": "kv_cache_type_v", "--cache-type-v": "kv_cache_type_v", "-ngl": "gpu_layers", "--gpu-layers": "gpu_layers", "--n-gpu-layers": "gpu_layers",
	}
)

type contractCheck struct {
	ok            bool
	field, reason string
}

func runChecks(checks []contractCheck) error {
	for _, c := range checks {
		if !c.ok {
			return planContractErr(c.field, c.reason)
		}
	}
	return nil
}

func hasEmbeddedURLCredentials(v string) bool {
	return slices.ContainsFunc(urlAuthorityRe.FindAllStringSubmatch(v, -1), func(m []string) bool { return strings.Contains(m[1], "@") })
}

func ValidateEndpoint(rawURL string) error {
	bad := planContractErr("config.endpoint.url", "requires a loopback origin without credentials")
	if rawURL == "" || strings.ContainsAny(rawURL, "?#") || strings.IndexFunc(rawURL, unicode.IsSpace) >= 0 {
		return bad
	}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil ||
		u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") || strings.Contains(u.Host, "@") || u.Hostname() == "" {
		return bad
	}
	if idx := strings.LastIndex(u.Host, ":"); idx >= 0 && !strings.HasSuffix(u.Host, "]") {
		if p := u.Host[idx+1:]; p != "" {
			if port, err := strconv.Atoi(p); err != nil || port < 1 || port > 65535 || strings.TrimLeft(p, "0123456789") != "" {
				return bad
			}
		}
	}
	if host := u.Hostname(); !strings.EqualFold(host, "localhost") {
		if addr, err := netip.ParseAddr(host); err != nil || addr.Zone() != "" || !addr.Unmap().IsLoopback() {
			return bad
		}
	}
	return nil
}

func ValidateRuntimeConfig(cfg map[string]any) error {
	if err := requireInput(cfg, "config"); err != nil {
		return err
	}
	if err := firstErr(validateConfigDocument("config", cfg), ValidateEndpoint(strAt(mapAt(cfg, "endpoint"), "url"))); err != nil {
		return err
	}
	args, _ := stringSlice(mapAt(cfg, "engine")["startup_args"])
	for idx, arg := range args {
		opt, val, _ := strings.Cut(arg, "=")
		low := strings.ToLower(strings.TrimSpace(opt))
		if credentialFlags[low] || strings.HasPrefix(low, "sk-") || strings.HasPrefix(strings.ToLower(strings.TrimSpace(val)), "sk-") || hasEmbeddedURLCredentials(arg) {
			return planContractErr(fmt.Sprintf("config.engine.startup_args[%d]", idx), "credential arguments are not allowed; use a reference")
		}
	}
	if intAt(mapAt(cfg, "generation"), "max_tokens") > intAt(mapAt(cfg, "conditions"), "context_size") {
		return planContractErr("config.generation.max_tokens", "exceeds total context size")
	}
	return nil
}

func validateConfigDocument(kindName string, cfg map[string]any) error {
	if err := validateConfigSchema(kindName, cfg); err != nil {
		return err
	}
	fn := validateLabConfig
	if IsLocalConfig(cfg) {
		fn = validateLocalConfig
	}
	cond := mapAt(cfg, "conditions")
	if err := firstErr(fn(cfg), validateEnvironmentAdmission(cond, "config.conditions.environment_admission")); err != nil {
		return err
	}
	if policy, exists := cond["macos_power_policy"]; kindName == "config" && exists && !validPowerPolicy(policy) {
		return planContractErr("config.conditions.macos_power_policy", "inconsistent native policy")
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
	if !checkObj(v, fMap{
		"source": reqF(func(x any) bool { return powerPolicySources[stringVal(x)] }), "ac_online": reqBool,
		"low_power_mode": reqF(intIn(0, 1)), "power_mode_supported": reqBool, "power_mode": reqF(nil),
	}) {
		return false
	}
	m := v.(map[string]any)
	if m["power_mode_supported"].(bool) {
		pm, ok := asInt64(m["power_mode"])
		return ok && pm >= 0 && pm <= 2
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

func familySupportsTuningProvenance(family string) bool {
	if spec, ok := engine.AutoTuneSpecOf(family); ok && spec.Supported {
		return true
	}
	if spec, ok := engine.TuningSpecOf(family); ok && spec.Supported {
		return true
	}
	return false
}

func validateTuningProvenanceValue(key string, val any) error {
	switch key {
	case "source":
		if s, ok := val.(string); !ok || !tuningSources[s] {
			return planContractErr("config.engine.tuning.source", "unsupported enum value")
		}
	case "answer_class":
		if s, ok := val.(string); !ok || !tuningAnswerClasses[s] {
			return planContractErr("config.engine.tuning.answer_class", "unsupported enum value")
		}
	case "mode":
		if s, ok := val.(string); !ok || !tuningModes[s] {
			return planContractErr("config.engine.tuning.mode", "unsupported enum value")
		}
	case "gain_pct":
		f, ok := asFloat64(val)
		if !ok {
			return planContractErr("config.engine.tuning.gain_pct", "invalid type or non-finite number")
		}
		if f < -100 {
			return planContractErr("config.engine.tuning.gain_pct", "violates minimum")
		}
		if f > 10000 {
			return planContractErr("config.engine.tuning.gain_pct", "violates maximum")
		}
	case "base_tps", "tuned_tps":
		f, ok := asFloat64(val)
		if !ok {
			return planContractErr("config.engine.tuning."+key, "invalid type or non-finite number")
		}
		if f <= 0 {
			return planContractErr("config.engine.tuning."+key, "violates exclusiveMinimum")
		}
		if f > MaxTuningSpeedTPS {
			return planContractErr("config.engine.tuning."+key, "violates maximum")
		}
	case "changed_args":
		return validateTuningKeyList("config.engine.tuning.changed_args", val, MaxTuningChangedArgs, IsValidTuningChangedArg)
	case "changed_env":
		return validateTuningKeyList("config.engine.tuning.changed_env", val, MaxTuningChangedEnv, IsValidTuningChangedEnv)
	case "changed_request_params":
		return validateTuningKeyList("config.engine.tuning.changed_request_params", val, MaxTuningChangedRequestParams, IsValidTuningChangedRequestParam)
	}
	return nil
}

func validateTuningKeyList(field string, val any, maxItems int, valid func(string) bool) error {
	items, ok := stringSlice(val)
	if !ok {
		return planContractErr(field, "invalid type or non-finite number")
	}
	if len(items) > maxItems {
		return planContractErr(field, "too many items")
	}
	seen := make(map[string]struct{}, len(items))
	for i, item := range items {
		if item != strings.TrimSpace(item) || !valid(item) {
			return planContractErr(fmt.Sprintf("%s[%d]", field, i), "invalid tuning identifier")
		}
		if _, dup := seen[item]; dup {
			return planContractErr(field, "duplicate identifier")
		}
		seen[item] = struct{}{}
	}
	return nil
}

func validateTuning(eng map[string]any) error {
	rawTuning, exists := eng["tuning"]
	if !exists || rawTuning == nil {
		return nil
	}
	tuning, ok := asMap(rawTuning)
	if !ok {
		return planContractErr("config.engine.tuning", "invalid type or non-finite number")
	}
	family := strAt(eng, "family")
	for _, k := range sortedKeys(tuning) {
		switch {
		case k == "prompt_cache":
			if family != "llama-cpp" {
				return planContractErr("config.engine.tuning.prompt_cache", "not controllable for "+family)
			}
		case tuningProvenanceKeys[k]:
			if !familySupportsTuningProvenance(family) {
				return planContractErr("config.engine.tuning", "tuning not observable for "+family)
			}
			if err := validateTuningProvenanceValue(k, tuning[k]); err != nil {
				return err
			}
		case family != "llama-cpp" || !llamaTuningKeys[k]:
			return planContractErr("config.engine.tuning", "tuning not observable for "+family)
		}
	}
	if family != "llama-cpp" {
		return nil
	}
	args, _ := stringSlice(eng["startup_args"])
	observed := map[string]string{}
	for idx, arg := range args {
		name, inline, hasEq := strings.Cut(arg, "=")
		key := llamaOptKey[name]
		if key == "" {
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
	for _, k := range sortedKeys(tuning) {
		if llamaTuningKeys[k] && observed[k] != strAt(tuning, k) {
			return planContractErr("config.engine.tuning."+k, "differs from startup_args")
		}
	}
	return nil
}

func configKindToModelFormat(kind string) engine.ModelFormat {
	if kind == "strata" {
		return engine.ModelFormatStrataPack
	}
	return engine.ModelFormat(kind)
}

func familySupportsBackend(family, backend string) bool {
	d, ok := engine.Lookup(family)
	if !ok {
		return backend == "metal"
	}
	if d.Capabilities().RequiresRuntimeConfig {
		return true
	}
	b := strings.ToLower(strings.TrimSpace(backend))
	for _, backends := range d.Meta().Platforms {
		if slices.Contains(backends, b) {
			return true
		}
	}
	if b == "cpu" {
		if hw, hasHW := engine.HardwareOf(family); !hasHW || !hw.AppleSiliconOnly {
			return true
		}
	}
	return false
}

func validateLocalConfig(cfg map[string]any) error {
	eng, model, ep, cond, gen := mapAt(cfg, "engine"), mapAt(cfg, "model"), mapAt(cfg, "endpoint"), mapAt(cfg, "conditions"), mapAt(cfg, "generation")
	family, kind, localPath, backend := strAt(eng, "family"), strAt(model, "kind"), strAt(model, "local_path"), strAt(eng, "backend")
	isStrata := isStrataFamily(family)
	allowedKind := engine.SupportsFormat(family, configKindToModelFormat(kind)) || (isStrata && kind == "directory")
	_, hasPSPath := eng["polystrata_config_path"]
	_, hasPSSHA := eng["polystrata_config_sha256"]
	_, hasBindPath := ep["binding_path"]
	_, hasBindSHA := ep["binding_sha256"]
	backendAllowed := familySupportsBackend(family, backend)
	backendReason := family + " local profiles require a supported backend"
	if hw, ok := engine.HardwareOf(family); ok && hw.AppleSiliconOnly {
		backendReason = "non-polystrata local profiles require metal backend"
	}
	return firstErr(
		runChecks([]contractCheck{
			{cfg["definition"] == LocalConfigDefinition, "config.definition", "unsupported definition"},
			{eng["adapter"] == LocalAdapter, "config.engine.adapter", "profile mismatch"},
			{allowedKind, "config.model.kind", "engine/model kind mismatch"},
			{kind != "gguf" || IsGGUFPath(localPath), "config.model.local_path", "single GGUF required"},
			{kind != "strata" || pathSuffixLower(localPath, false) == ".strata", "config.model.local_path", "single Strata model required"},
			{kind != "ninfer" || pathSuffixLower(localPath, false) == ".ninfer", "config.model.local_path", "single NInfer container required"},
			{isStrata == hasPSPath, "config.engine.polystrata_config_path", "polystrata_config_path is required for polystrata and strata only"},
			{isStrata == hasPSSHA, "config.engine.polystrata_config_sha256", "polystrata_config_sha256 is required for polystrata and strata only"},
			{!hasPSPath || isAbsolutePath(strAt(eng, "polystrata_config_path")), "config.engine.polystrata_config_path", "absolute path required"},
			{backendAllowed, "config.engine.backend", backendReason},
			{hasBindPath == hasBindSHA, "config.endpoint", "binding path and hash must occur together"},
		}),
		validateTuning(eng),
		validateLocalContextSpeedFields(family, cond, gen),
		validateEnvMap(eng["environment"]),
		runChecks([]contractCheck{
			{cond["model_loaded"] == true, "config.conditions.model_loaded", "formal binding requires a loaded local model"},
			{intAt(gen, "max_tokens") <= intAt(cond, "context_size"), "config.generation.max_tokens", "exceeds total context size"},
		}),
	)
}

func validateLocalContextSpeedFields(family string, cond, gen map[string]any) error {
	extraKeys := []string{"top_p", "top_k", "min_p", "presence_penalty", "repeat_penalty", "seed", "seed_support", "stop"}
	_, hasSlots := cond["slots"]
	hasExtraGen := slices.ContainsFunc(extraKeys, func(k string) bool { _, ok := gen[k]; return ok })
	disabledCache := cond["cache_policy"] == "disabled"
	if !hasSlots && !hasExtraGen && !disabledCache {
		return nil
	}
	if caps, ok := engine.CapabilitiesOf(family); !ok || !caps.SupportsContextSpeed || !caps.UsesLocalContextSpeed {
		return planContractErr("config.generation", "context-speed sampling fields are only supported for local context-speed engines")
	}
	if !disabledCache || !hasSlots || intAt(cond, "slots") != 1 {
		return planContractErr("config.conditions", "context-speed sampling fields require slots=1 and cache_policy=disabled")
	}
	for k, want := range ContextSpeedGeneration() {
		if got, ok := gen[k]; !ok || !evidence.ValuesEqual(got, want) {
			return planContractErr("config.generation."+k, "does not match local context-speed recipe")
		}
	}
	return nil
}

func validateFixedOutput(workload, cfg, bundle map[string]any) error {
	if workload["output_mode"] != FixedOutputMode {
		return nil
	}
	proto := mapAt(workload, "protocol")
	stop, _ := asSlice(mapAt(cfg, "generation")["stop"])
	if err := runChecks([]contractCheck{
		{!isLabAdapter(strAt(mapAt(cfg, "engine"), "adapter")), "output_mode", "lab adapters support natural serial text only"},
		{workload["purpose"] == "performance" && proto["kind"] == "fixed", "output_mode", "strict output requires fixed performance workload"},
		{len(stop) == 0, "output_mode", "strict output requires empty explicit stop sequences"},
	}); err != nil {
		return err
	}
	caseIDs, _ := stringSlice(proto["case_ids"])
	budget := intAt(workload, "output_budget_tokens")
	cases, _ := asSlice(bundle["cases"])
	for _, rc := range cases {
		cm := asMapOrEmpty(rc)
		if !slices.Contains(caseIDs, strAt(cm, "case_id")) {
			continue
		}
		target, hasT := mapAt(cm, "rules")["output_target_tokens"]
		if tVal, ok := asInt64(target); cm["category"] != "performance" || (hasT && target != nil && (!ok || tVal != budget)) {
			return planContractErr("output_mode", "requires performance cases with consistent target")
		}
	}
	return nil
}
