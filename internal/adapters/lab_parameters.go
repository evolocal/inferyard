package adapters

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"slices"
	"time"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

// LabConditionKeys lists the frozen condition keys verified by /lab/v1/requests/{id}/parameters.
var LabConditionKeys = []string{
	"context_size",
	"threads",
	"threads_batch",
	"slots",
	"cache_policy",
}

var labGenerationKeys = []string{
	"temperature",
	"top_p",
	"top_k",
	"min_p",
	"presence_penalty",
	"repeat_penalty",
	"seed",
	"seed_support",
	"max_tokens",
	"reasoning_mode",
	"stop",
}

// ParseLabParameterResponse validates a lab parameter or token-budget envelope response.
func ParseLabParameterResponse(raw []byte, binding map[string]any, keys []string, requestID string) (map[string]any, error) {
	return evidence.ParseLabParameterResponse(raw, binding, keys, requestID)
}

// ValidateLabBudget verifies a /lab/v1/token-budget payload against frozen config.
func ValidateLabBudget(val, cfg map[string]any) error {
	return evidence.ValidateLabBudget(val, cfg)
}

// EffectiveLabEvidence constructs the canonical effective_parameters observation payload.
func EffectiveLabEvidence(val, cfg map[string]any) map[string]any {
	return evidence.EffectiveLabEvidence(val, cfg)
}

// ValidateLabParameters verifies /lab/v1/requests/{id}/parameters schema and exact match against config.
func ValidateLabParameters(val, cfg map[string]any) error {
	genMap, genOK := asMap(val["generation"])
	condMap, condOK := asMap(val["conditions"])
	if !genOK || !condOK || !validLabGenerationSchema(genMap) || !validLabConditionsSchema(condMap) {
		return &evidence.PreflightError{Code: "lab_effective_parameter_invalid"}
	}
	cfgCond, _ := asMap(cfg["conditions"])
	expectedCond := make(map[string]any, len(LabConditionKeys))
	for _, k := range LabConditionKeys {
		expectedCond[k] = cfgCond[k]
	}
	expectedAux := map[string]any{"vision": false, "speculative": false, "ngram": false}
	if !evidence.ValuesEqual(val["generation"], cfg["generation"]) ||
		!evidence.ValuesEqual(val["conditions"], expectedCond) ||
		!evidence.ValuesEqual(val["auxiliary_routes"], expectedAux) {
		return &evidence.PreflightError{Code: "lab_effective_parameter_mismatch"}
	}
	return nil
}

func validLabGenerationSchema(gen map[string]any) bool {
	if !hasExactKeys(gen, labGenerationKeys) {
		return false
	}
	temp, ok := asStrictFloat64(gen["temperature"])
	if !ok || temp < 0 {
		return false
	}
	topP, ok := asStrictFloat64(gen["top_p"])
	if !ok || topP <= 0 || topP > 1 {
		return false
	}
	if _, ok := asNonNegInt(gen["top_k"]); !ok {
		return false
	}
	minP, ok := asStrictFloat64(gen["min_p"])
	if !ok || minP < 0 || minP > 1 {
		return false
	}
	if _, ok := asStrictFloat64(gen["presence_penalty"]); !ok {
		return false
	}
	rep, ok := asStrictFloat64(gen["repeat_penalty"])
	if !ok || rep <= 0 {
		return false
	}
	if _, ok := asStrictInt64(gen["seed"]); !ok {
		return false
	}
	ss, ok := gen["seed_support"].(string)
	if !ok || (ss != "supported" && ss != "unsupported" && ss != "unknown") {
		return false
	}
	if _, ok := asPosInt(gen["max_tokens"]); !ok {
		return false
	}
	rm, ok := gen["reasoning_mode"].(string)
	if !ok || (rm != "off" && rm != "on") {
		return false
	}
	stops, ok := asSlice(gen["stop"])
	if !ok {
		return false
	}
	for _, item := range stops {
		s, isStr := item.(string)
		if !isStr || s == "" {
			return false
		}
	}
	return true
}

func validLabConditionsSchema(cond map[string]any) bool {
	if !hasExactKeys(cond, LabConditionKeys) {
		return false
	}
	for _, k := range []string{"context_size", "threads", "threads_batch"} {
		if _, ok := asPosInt(cond[k]); !ok {
			return false
		}
	}
	if slots, ok := asStrictInt64(cond["slots"]); !ok || slots != 1 {
		return false
	}
	cp, ok := cond["cache_policy"].(string)
	return ok && (cp == "disabled" || cp == "enabled" || cp == "unknown")
}

// VerifyProperties discovers lab/native capabilities and validates lab identity against config.
func (a *LabAdapter) VerifyProperties(ctx context.Context, cfg map[string]any) (map[string]any, error) {
	eng, _ := asMap(cfg["engine"])
	if eng["adapter"] != a.engineID {
		return nil, &evidence.PreflightError{Code: "lab_engine_mismatch"}
	}
	if a.cacheProtocol != "" {
		return nil, &evidence.PreflightError{Code: "lab_cache_protocol_unsupported"}
	}
	execCfg, _ := asMap(cfg["execution"])
	a.drainSeconds = floatSeconds(execCfg["idle_wait_seconds"], 5)
	if a.observationMode == "" {
		if _, err := a.Discover(ctx, cfg); err != nil {
			return nil, err
		}
	}
	if a.observationMode == "native" && a.binding == nil {
		return map[string]any{"observation": a.capabilityEvidence}, nil
	}
	val, err := a.Identity(ctx, time.Now().Add(5*time.Second))
	if err != nil {
		return nil, err
	}
	modelCfg, _ := asMap(cfg["model"])
	valModel, _ := asMap(val["model"])
	if val["build_id"] != eng["release"] ||
		!evidence.ValuesEqual(valModel["kind"], modelCfg["kind"]) ||
		!evidence.ValuesEqual(valModel["sha256"], modelCfg["sha256"]) ||
		!evidence.ValuesEqual(valModel["bytes"], modelCfg["bytes"]) ||
		val["template_sha256"] != modelCfg["template_sha256"] {
		return nil, &evidence.PreflightError{Code: "lab_service_properties_mismatch"}
	}
	return val, nil
}

// CountTemplate queries /lab/v1/token-budget (or returns NativeBudget in native mode),
// bracketing the request with /lab/v1/identity checks.
func (a *LabAdapter) CountTemplate(ctx context.Context, cfg map[string]any, prompt string) (map[string]any, error) {
	return a.countTemplate(ctx, cfg, prompt, true)
}

func (a *LabAdapter) countTemplate(ctx context.Context, cfg map[string]any, prompt string, verifyIdentity bool) (map[string]any, error) {
	deadline := time.Now().Add(5 * time.Second)
	if a.observationMode == "" {
		if _, err := a.VerifyProperties(ctx, cfg); err != nil {
			return nil, err
		}
	}
	if a.observationMode == "native" || !bindingHasCapability(a.binding, "token_budget") {
		return a.NativeBudget(cfg), nil
	}
	if a.binding == nil {
		if _, err := a.VerifyProperties(ctx, cfg); err != nil {
			return nil, err
		}
	}
	if verifyIdentity {
		if _, err := a.Identity(ctx, deadline); err != nil {
			return nil, err
		}
	}
	raw, err := a.Read(ctx, "/lab/v1/token-budget", LabRequestBody(cfg, prompt, false), deadline, a.Headers(""))
	if err != nil {
		return nil, err
	}
	val, err := ParseLabParameterResponse(
		raw,
		a.binding,
		[]string{"input_tokens", "context_size", "template_sha256", "template_prompt_sha256"},
		"",
	)
	if err != nil {
		return nil, err
	}
	if err := ValidateLabBudget(val, cfg); err != nil {
		return nil, err
	}
	if verifyIdentity {
		if _, err := a.Identity(ctx, deadline); err != nil {
			return nil, err
		}
	}
	gen, _ := asMap(cfg["generation"])
	return map[string]any{
		"input_tokens":           normalizeScalar(val["input_tokens"]),
		"output_budget":          normalizeScalar(gen["max_tokens"]),
		"template_prompt_sha256": val["template_prompt_sha256"],
		"source":                 "/lab/v1/token-budget",
		"verification":           "verified",
		"lab_token_budget":       val,
	}, nil
}

// BeginTokenBudgetBatch initializes lab capabilities if needed and verifies /lab/v1/identity once
// before a batch of TokenBudgetInBatch calls. Returns true when lab batch bracketing is active.
func (a *LabAdapter) BeginTokenBudgetBatch(ctx context.Context, cfg map[string]any) (bool, error) {
	if a.observationMode == "" {
		if _, err := a.VerifyProperties(ctx, cfg); err != nil {
			return false, err
		}
	}
	if a.observationMode == "native" || !bindingHasCapability(a.binding, "token_budget") {
		return false, nil
	}
	if a.binding == nil {
		if _, err := a.VerifyProperties(ctx, cfg); err != nil {
			return false, err
		}
	}
	if _, err := a.Identity(ctx, time.Now().Add(5*time.Second)); err != nil {
		return false, err
	}
	return true, nil
}

// TokenBudgetInBatch computes a single prompt's token budget assuming the caller bracketed the batch
// with BeginTokenBudgetBatch and EndTokenBudgetBatch.
func (a *LabAdapter) TokenBudgetInBatch(ctx context.Context, cfg map[string]any, prompt string) (map[string]any, error) {
	return a.tokenBudgetWithIdentity(ctx, cfg, prompt, false)
}

// EndTokenBudgetBatch verifies /lab/v1/identity once after a batch of TokenBudgetInBatch calls.
func (a *LabAdapter) EndTokenBudgetBatch(ctx context.Context) error {
	_, err := a.Identity(ctx, time.Now().Add(5*time.Second))
	return err
}

// TokenBudget computes template budget and verifies input_tokens + output_budget <= context_size.
func (a *LabAdapter) TokenBudget(ctx context.Context, cfg map[string]any, prompt string) (map[string]any, error) {
	return a.tokenBudgetWithIdentity(ctx, cfg, prompt, true)
}

func (a *LabAdapter) tokenBudgetWithIdentity(ctx context.Context, cfg map[string]any, prompt string, verifyIdentity bool) (map[string]any, error) {
	val, err := a.countTemplate(ctx, cfg, prompt, verifyIdentity)
	if err != nil {
		return nil, err
	}
	if val["input_tokens"] != nil {
		inTok, _ := asStrictInt64(val["input_tokens"])
		outBudget, _ := asStrictInt64(val["output_budget"])
		cond, _ := asMap(cfg["conditions"])
		ctxSize, _ := asStrictInt64(cond["context_size"])
		if inTok+outBudget > ctxSize {
			return nil, &evidence.PreflightError{Code: "context_budget_exceeded"}
		}
	}
	return val, nil
}

// VerifyEffective validates /lab/v1/requests/{id}/parameters or returns NativeParameters in native mode.
func (a *LabAdapter) VerifyEffective(
	ctx context.Context,
	cfg map[string]any,
	expectedInputTokens *int64,
	state *ResponseState,
) (map[string]any, error) {
	if a.observationMode == "native" || !bindingHasCapability(a.binding, "effective_parameters") {
		return a.NativeParameters(cfg), nil
	}
	deadline := time.Now().Add(5 * time.Second)
	if _, err := a.Identity(ctx, deadline); err != nil {
		return nil, err
	}
	reqID := ""
	if state != nil {
		reqID = state.RequestID
	}
	raw, err := a.Read(ctx, "/lab/v1/requests/"+reqID+"/parameters", nil, deadline, a.Headers(""))
	if err != nil {
		return nil, err
	}
	val, err := ParseLabParameterResponse(
		raw,
		a.binding,
		[]string{"request_id", "generation", "conditions", "auxiliary_routes"},
		reqID,
	)
	if err != nil {
		return nil, err
	}
	if err := ValidateLabParameters(val, cfg); err != nil {
		return nil, err
	}
	if state == nil || !sameOptInt64(state.PromptTokens, expectedInputTokens) {
		return nil, &evidence.PreflightError{Code: "template_token_count_mismatch"}
	}
	if _, err := a.Identity(ctx, deadline); err != nil {
		return nil, err
	}
	state.ParameterEvidence = val
	return EffectiveLabEvidence(val, cfg), nil
}

func bindingHasCapability(binding map[string]any, key string) bool {
	if binding == nil {
		return false
	}
	caps, ok := asMap(binding["capabilities"])
	return ok && caps[key] == true
}

var labCancelErrorCodes = []string{
	"instance_mismatch",
	"duplicate_request_id",
	"request_not_found",
	"request_expired",
	"request_registry_full",
}

func parseStrictLabObject(raw []byte, reason string) (map[string]any, error) {
	if len(raw) > MaxLabResponseBytes || !utf8.Valid(raw) {
		return nil, &evidence.LabProtocolError{Reason: reason}
	}
	parsed, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return nil, &evidence.LabProtocolError{Reason: reason}
	}
	obj, ok := asMap(parsed)
	if !ok {
		return nil, &evidence.LabProtocolError{Reason: reason}
	}
	return obj, nil
}

func parseLabCancel(raw []byte, expectedInstance, expectedRequest string) (map[string]any, error) {
	data, err := parseStrictLabObject(raw, "lab_invalid_cancel")
	if err != nil {
		return nil, err
	}
	if hasExactKeys(data, []string{"protocol", "error"}) {
		code, _ := data["error"].(string)
		if data["protocol"] != evidence.LabProtocolVersion || !slices.Contains(labCancelErrorCodes, code) {
			return nil, &evidence.LabProtocolError{Reason: "lab_invalid_cancel"}
		}
		return data, nil
	}
	if !hasExactKeys(data, []string{"protocol", "server_instance_id", "request_id", "disposition"}) {
		return nil, &evidence.LabProtocolError{Reason: "lab_invalid_cancel"}
	}
	if data["protocol"] != evidence.LabProtocolVersion || !isHex(data["server_instance_id"], 32) || !isHex(data["request_id"], 32) {
		return nil, &evidence.LabProtocolError{Reason: "lab_invalid_cancel"}
	}
	if expectedInstance != "" && data["server_instance_id"] != expectedInstance {
		return nil, &evidence.LabProtocolError{Reason: "lab_instance_mismatch"}
	}
	if expectedRequest != "" && data["request_id"] != expectedRequest {
		return nil, &evidence.LabProtocolError{Reason: "lab_request_mismatch"}
	}
	disp, _ := data["disposition"].(string)
	if disp != "accepted" && disp != "already_released" {
		return nil, &evidence.LabProtocolError{Reason: "lab_invalid_cancel"}
	}
	return data, nil
}

func newUUID4Hex() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return hex.EncodeToString(b[:])
}
