package adapters

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/redaction"
)

// NativeObservationPaths lists endpoints probed during bounded native capability discovery.
var NativeObservationPaths = []string{
	"/lab/v1/identity", "/lab/v1/lifecycle", "/health", "/v1/models", "/slots", "/metrics", "/props",
}

// LabConditionKeys lists frozen condition keys verified by /lab/v1/requests/{id}/parameters.
var LabConditionKeys = []string{"context_size", "threads", "threads_batch", "slots", "cache_policy"}

var labGenerationKeys = []string{
	"temperature", "top_p", "top_k", "min_p", "presence_penalty", "repeat_penalty",
	"seed", "seed_support", "max_tokens", "reasoning_mode", "stop",
}

var labCancelErrorCodes = []string{
	"instance_mismatch", "duplicate_request_id", "request_not_found", "request_expired", "request_registry_full",
}

// LabAdapter implements the formal serial text adapter with discovered lab_observation.v1
// or native observation capabilities (shared by ninfer, kvmem, and embedded in LocalEngineAdapter).
type LabAdapter struct {
	engineID           string
	client             *LoopbackClient
	redactor           *redaction.Redactor
	observationMode    string
	timingDefinition   string
	binding            map[string]any
	tracker            *evidence.LabObservationTracker
	lastState          *ResponseState
	pendingRequest     string
	captureArrivals    bool
	nativeUncertain    bool
	nativeCancellation map[string]any
	drainSeconds       float64
	observations       []map[string]any
	capabilityEvidence map[string]any
	nextRequestID      string
	cacheProtocol      string
	clock              ClockFunc
}

// NewLabAdapter creates a LabAdapter for engineID pinned to a validated loopback origin.
func NewLabAdapter(engineID, origin string, opts Options) (*LabAdapter, error) {
	client, err := NewLoopbackClient(origin, LoopbackClientOptions{
		Secret: opts.Secret, Transport: opts.Transport, LookupHost: opts.LookupHost,
	})
	if err != nil {
		return nil, err
	}
	return &LabAdapter{
		engineID: engineID, client: client, redactor: redaction.NewRedactor(opts.Secret),
		drainSeconds: 5, clock: resolveClock(opts.Clock),
	}, nil
}

func (a *LabAdapter) AdapterID() string                                      { return a.engineID }
func (a *LabAdapter) Origin() string                                         { return a.client.Origin }
func (a *LabAdapter) IdleSource() string                                     { return "/lab/v1/lifecycle" }
func (a *LabAdapter) ObservationMode() string                                { return a.observationMode }
func (a *LabAdapter) LocalProfile() bool                                     { return false }
func (a *LabAdapter) HaltOnFailed() bool                                     { return true }
func (a *LabAdapter) QueueReady() bool                                       { return false }
func (a *LabAdapter) NativeUncertain() bool                                  { return a.nativeUncertain }
func (a *LabAdapter) Redactor() *redaction.Redactor                          { return a.redactor }
func (a *LabAdapter) LastState() *ResponseState                              { return a.lastState }
func (a *LabAdapter) CapabilityEvidence() map[string]any                     { return a.capabilityEvidence }
func (a *LabAdapter) TemplateIdentity() map[string]any                       { return nil }
func (a *LabAdapter) SetCaptureArrivals(enabled bool)                        { a.captureArrivals = enabled }
func (a *LabAdapter) SetCacheProtocol(protocol string)                       { a.cacheProtocol = protocol }
func (a *LabAdapter) SeedVerifiedBinding(_, _ map[string]any)                {}
func (a *LabAdapter) VerifyService(_ context.Context, _ time.Duration) error { return nil }
func (a *LabAdapter) Close() error                                           { return a.client.Close() }

// LabRequestBody constructs the frozen lab chat-completion request body.
func LabRequestBody(cfg map[string]any, prompt string, stream bool) map[string]any {
	model, _ := asMap(cfg["model"])
	gen, _ := asMap(cfg["generation"])
	body := map[string]any{
		"model":    model["display_name"],
		"messages": []any{map[string]any{"role": "user", "content": prompt}},
		"n":        int64(1),
		"stream":   stream,
	}
	for k, v := range gen {
		if k != "seed_support" && k != "reasoning_mode" {
			body[k] = deepCopyValue(v)
		}
	}
	if stream {
		body["stream_options"] = map[string]any{"include_usage": true}
	}
	return body
}

func (a *LabAdapter) RequestBody(cfg map[string]any, prompt string, stream bool) map[string]any {
	return LabRequestBody(cfg, prompt, stream)
}

func (a *LabAdapter) Headers(requestID string) map[string]string {
	if a.observationMode == "native" || a.binding == nil {
		return nil
	}
	hdrs := map[string]string{"X-Lab-Instance-ID": stringVal(a.binding["server_instance_id"])}
	if requestID != "" {
		hdrs["X-Lab-Request-ID"] = requestID
	}
	return hdrs
}

func (a *LabAdapter) Read(ctx context.Context, path string, body map[string]any, deadline time.Time, headers map[string]string) ([]byte, error) {
	reqCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	return a.client.ReadEndpoint(reqCtx, path, body, headers, MaxLabResponseBytes,
		"lab_contract_unavailable", "lab_contract_http_error", "lab_contract_response_too_large")
}

func (a *LabAdapter) Identity(ctx context.Context, deadline time.Time) (map[string]any, error) {
	raw, err := a.Read(ctx, "/lab/v1/identity", nil, deadline, nil)
	if err != nil {
		return nil, err
	}
	value, err := evidence.ParseLabIdentity(raw, a.engineID)
	if err != nil {
		return nil, &evidence.PreflightError{Code: err.Error()}
	}
	if a.binding != nil && !evidence.ValuesEqual(value, a.binding) {
		return nil, &evidence.PreflightError{Code: "lab_identity_changed"}
	}
	if a.binding == nil {
		if !allCapabilitiesTrue(value) {
			return nil, &evidence.PreflightError{Code: "lab_required_capability_missing"}
		}
		tracker, err := evidence.NewLabObservationTracker(stringVal(value["server_instance_id"]))
		if err != nil {
			return nil, &evidence.PreflightError{Code: err.Error()}
		}
		a.binding, a.tracker = value, tracker
	}
	if !time.Now().Before(deadline) {
		return nil, &evidence.PreflightError{Code: "lab_contract_deadline_exceeded"}
	}
	return value, nil
}

func (a *LabAdapter) Lifecycle(ctx context.Context, deadline time.Time) (map[string]any, error) {
	raw, err := a.Read(ctx, "/lab/v1/lifecycle", nil, deadline, a.Headers(""))
	if err != nil {
		return nil, err
	}
	obj, err := parseStrictLabObject(raw, "lab_invalid_lifecycle")
	if err != nil {
		return nil, &evidence.PreflightError{Code: err.Error()}
	}
	if err := a.tracker.AcceptLifecycle(obj); err != nil {
		return nil, &evidence.PreflightError{Code: err.Error()}
	}
	return obj, nil
}

func (a *LabAdapter) RequestStatus(ctx context.Context, requestID string, deadline time.Time) (map[string]any, error) {
	raw, err := a.Read(ctx, "/lab/v1/requests/"+requestID, nil, deadline, a.Headers(""))
	if err != nil {
		return nil, err
	}
	obj, err := parseStrictLabObject(raw, "lab_invalid_request")
	if err != nil {
		return nil, &evidence.PreflightError{Code: err.Error()}
	}
	probe, err := evidence.NewLabObservationTracker(stringVal(a.binding["server_instance_id"]))
	if err != nil {
		return nil, &evidence.PreflightError{Code: err.Error()}
	}
	if err := probe.AcceptRequest(obj); err != nil {
		return nil, &evidence.PreflightError{Code: err.Error()}
	}
	if obj["request_id"] != requestID {
		return nil, &evidence.PreflightError{Code: "lab_request_mismatch"}
	}
	if err := a.tracker.AcceptRequest(obj); err != nil {
		return nil, &evidence.PreflightError{Code: err.Error()}
	}
	return obj, nil
}

func (a *LabAdapter) PrepareRequest(body map[string]any) (map[string]any, error) {
	out := deepCopyMap(body)
	if a.observationMode == "native" {
		a.nextRequestID = newUUID4Hex()
		return out, nil
	}
	if a.binding == nil {
		return nil, &evidence.PreflightError{Code: "lab_identity_not_bound"}
	}
	out["lab_request_id"] = newUUID4Hex()
	out["lab_server_instance_id"] = a.binding["server_instance_id"]
	return out, nil
}

func (a *LabAdapter) Generate(
	ctx context.Context,
	body map[string]any,
	timeout time.Duration,
	emit EmitFunc,
	beforeSend BeforeSendFunc,
) (map[string]any, error) {
	a.lastState = nil
	native := a.observationMode == "native"
	if a.binding == nil && !native {
		return nil, &evidence.PreflightError{Code: "lab_identity_not_bound"}
	}
	if !native {
		if _, hasRID := body["lab_request_id"]; !hasRID {
			var err error
			body, err = a.PrepareRequest(body)
			if err != nil {
				return nil, err
			}
		}
	}
	requestID := stringVal(body["lab_request_id"])
	if native {
		if a.nextRequestID != "" {
			requestID = a.nextRequestID
		} else {
			requestID = newUUID4Hex()
		}
	}
	a.nextRequestID = ""
	instanceID := strings.Repeat("0", 32)
	if !native {
		instanceID = stringVal(a.binding["server_instance_id"])
		if body["lab_server_instance_id"] != instanceID {
			return nil, &evidence.PreflightError{Code: "lab_instance_mismatch"}
		}
		if !isHex(requestID, 32) || !isHex(instanceID, 32) {
			return nil, &evidence.LabProtocolError{Reason: "lab_generation_id"}
		}
	}
	sendNS := a.clock()
	if beforeSend != nil && !beforeSend(sendNS) {
		return nil, nil
	}
	stream, _ := body["stream"].(bool)
	state := &ResponseState{TSendNS: sendNS, RequestID: requestID, AllowToolCalls: BodyHasTools(body)}
	if a.captureArrivals && stream {
		state.BlockIntervals = evidence.NewBlockIntervalCollector()
	}
	a.lastState = state
	a.pendingRequest = requestID
	if native {
		a.nativeUncertain = true
	}
	mode := chatModeLab
	if native {
		mode = chatModeNative
	}
	runner := newChatStreamRunner(chatStreamConfig{
		mode: mode, client: a.client, headers: a.Headers(requestID), state: state,
		redactor: a.redactor, emit: emit, captureArrivals: a.captureArrivals,
		streaming: stream, requestID: requestID, instanceID: instanceID,
		timingDef: a.timingDefinition, clock: a.clock,
	})
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	terminalNS, runErr := runner.run(reqCtx, body)
	if runErr == nil {
		if native {
			a.nativeUncertain = false
			a.pendingRequest = ""
		}
		return state.Terminal(terminalNS, "", ""), nil
	}
	errCategory, fatalErr := classifyChatError(ctx, reqCtx, runErr, false)
	if fatalErr != nil {
		_ = runner.flush(a.clock())
		_, _ = a.Cancel(context.Background(), requestID)
		return nil, fatalErr
	}
	if err := runner.flush(a.clock()); err != nil {
		_, _ = a.Cancel(context.Background(), requestID)
		return nil, err
	}
	if _, cErr := a.Cancel(context.Background(), requestID); cErr != nil {
		var pf *evidence.PreflightError
		if errors.As(cErr, &pf) {
			errCategory += "_cancel_unconfirmed"
		}
	}
	return state.Terminal(a.clock(), errCategory, ""), nil
}

func (a *LabAdapter) WaitIdle(ctx context.Context, timeout time.Duration, observe ObserveFunc) (bool, error) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if ctx != nil && ctx.Err() != nil {
			return false, ctx.Err()
		}
		if _, err := a.Identity(ctx, deadline); err != nil {
			return false, err
		}
		var req map[string]any
		if a.pendingRequest != "" {
			var err error
			req, err = a.RequestStatus(ctx, a.pendingRequest, deadline)
			if err != nil {
				return false, err
			}
		}
		snapshot, err := a.Lifecycle(ctx, deadline)
		if err != nil {
			return false, err
		}
		if _, err := a.Identity(ctx, deadline); err != nil {
			return false, err
		}
		at, _ := asNonNegInt(snapshot["active_total"])
		idle := at == 0 && snapshot["poisoned"] == false && (req == nil || req["phase"] == "released")
		if observe != nil {
			var cancelObs, reqVal any
			if len(a.observations) > 0 {
				cancelObs = a.observations[len(a.observations)-1]
			}
			if req != nil {
				reqVal = req
			}
			st := "busy"
			if idle {
				st = "idle"
			}
			observe(st, map[string]any{"lifecycle": snapshot, "request": reqVal, "cancellation": cancelObs})
		}
		if idle {
			a.pendingRequest, a.observations = "", nil
			return true, nil
		}
		if err := sleepContext(ctx, min(20*time.Millisecond, time.Until(deadline))); err != nil {
			return false, err
		}
	}
	return false, nil
}

func (a *LabAdapter) Cancel(ctx context.Context, requestID string) (map[string]any, error) {
	if a.observationMode == "native" {
		a.nativeUncertain = true
		a.nativeCancellation = map[string]any{
			"client_action": "close_http_response_context", "native_cancel": nil,
			"missing_reason": "request_cancel_endpoint_not_discovered",
		}
		return a.nativeCancellation, nil
	}
	raw, err := a.Read(ctx, "/lab/v1/requests/"+requestID+"/cancel", map[string]any{}, time.Now().Add(durationFromSeconds(a.drainSeconds)), a.Headers(""))
	if err != nil {
		return nil, err
	}
	val, err := parseLabCancel(raw, stringVal(a.binding["server_instance_id"]), requestID)
	if err != nil {
		return nil, &evidence.PreflightError{Code: err.Error()}
	}
	if _, hasErr := val["error"]; hasErr {
		return nil, &evidence.PreflightError{Code: "lab_cancel_unconfirmed"}
	}
	a.observations = append(a.observations, val)
	return val, nil
}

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

func (a *LabAdapter) TokenBudget(ctx context.Context, cfg map[string]any, prompt string) (map[string]any, error) {
	return a.tokenBudget(ctx, cfg, prompt, true)
}

// TokenBudgets brackets parallel lab token-budget queries with a single pre/post /lab/v1/identity check.
func (a *LabAdapter) TokenBudgets(ctx context.Context, cfg map[string]any, prompts []string) ([]map[string]any, error) {
	if len(prompts) == 0 {
		return nil, nil
	}
	if a.observationMode == "" || (a.observationMode != "native" && a.binding == nil) {
		if _, err := a.VerifyProperties(ctx, cfg); err != nil {
			return nil, err
		}
	}
	if a.observationMode == "native" || !bindingHasCapability(a.binding, "token_budget") {
		out := make([]map[string]any, len(prompts))
		for i := range prompts {
			out[i] = a.NativeBudget(cfg)
		}
		return out, nil
	}
	if _, err := a.Identity(ctx, time.Now().Add(5*time.Second)); err != nil {
		return nil, err
	}
	out, err := fetchParallelBudgets(ctx, prompts, func(c context.Context, p string) (map[string]any, error) {
		return a.tokenBudget(c, cfg, p, false)
	})
	if err != nil {
		return nil, err
	}
	if _, err := a.Identity(ctx, time.Now().Add(5*time.Second)); err != nil {
		return nil, err
	}
	return out, nil
}

func (a *LabAdapter) tokenBudget(ctx context.Context, cfg map[string]any, prompt string, verifyIdentity bool) (map[string]any, error) {
	deadline := time.Now().Add(5 * time.Second)
	if a.observationMode == "" || (a.observationMode != "native" && a.binding == nil) {
		if _, err := a.VerifyProperties(ctx, cfg); err != nil {
			return nil, err
		}
	}
	if a.observationMode == "native" || !bindingHasCapability(a.binding, "token_budget") {
		return a.NativeBudget(cfg), nil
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
	val, err := evidence.ParseLabParameterResponse(raw, a.binding, []string{"input_tokens", "context_size", "template_sha256", "template_prompt_sha256"}, "")
	if err != nil {
		return nil, err
	}
	if err := evidence.ValidateLabBudget(val, cfg); err != nil {
		return nil, err
	}
	if verifyIdentity {
		if _, err := a.Identity(ctx, deadline); err != nil {
			return nil, err
		}
	}
	gen, _ := asMap(cfg["generation"])
	cond, _ := asMap(cfg["conditions"])
	inTok, _ := asStrictInt64(val["input_tokens"])
	outBudget, _ := asStrictInt64(gen["max_tokens"])
	ctxSize, _ := asStrictInt64(cond["context_size"])
	if inTok+outBudget > ctxSize {
		return nil, &evidence.PreflightError{Code: "context_budget_exceeded"}
	}
	return map[string]any{
		"input_tokens": normalizeScalar(val["input_tokens"]), "output_budget": normalizeScalar(gen["max_tokens"]),
		"template_prompt_sha256": val["template_prompt_sha256"], "source": "/lab/v1/token-budget",
		"verification": "verified", "lab_token_budget": val,
	}, nil
}

func (a *LabAdapter) VerifyEffective(ctx context.Context, cfg map[string]any, expectedInputTokens *int64, state *ResponseState) (map[string]any, error) {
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
	val, err := evidence.ParseLabParameterResponse(raw, a.binding, []string{"request_id", "generation", "conditions", "auxiliary_routes"}, reqID)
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
	return evidence.EffectiveLabEvidence(val, cfg), nil
}

func ValidateLabParameters(val, cfg map[string]any) error {
	genMap, genOK := asMap(val["generation"])
	condMap, condOK := asMap(val["conditions"])
	if !genOK || !condOK || !hasExactKeys(genMap, labGenerationKeys) || !hasExactKeys(condMap, LabConditionKeys) {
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

// InspectEndpoint performs a bounded read-only GET on path until deadline.
func (a *LabAdapter) InspectEndpoint(ctx context.Context, path string, deadline time.Time) map[string]any {
	out := map[string]any{"available": nil, "missing_reason": nil, "status_code": nil, "body": nil}
	reqCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	var hdrs map[string]string
	if a.binding != nil {
		hdrs = a.Headers("")
	}
	req, err := a.client.NewRequest(reqCtx, http.MethodGet, path, nil, hdrs)
	if err != nil {
		out["missing_reason"] = "native_observation_unavailable"
		return out
	}
	resp, err := a.client.Do(req)
	if err != nil {
		out["missing_reason"] = "native_observation_unavailable"
		return out
	}
	defer resp.Body.Close()
	out["status_code"] = int64(resp.StatusCode)
	raw, err := ReadBoundedBytes(reqCtx, resp.Body, MaxLabResponseBytes, &evidence.PreflightError{Code: "native_observation_size"})
	if err != nil {
		out["missing_reason"] = "native_observation_unavailable"
		return out
	}
	if resp.StatusCode != http.StatusOK {
		out["missing_reason"] = fmt.Sprintf("http_%d", resp.StatusCode)
		return out
	}
	if !utf8.Valid(raw) {
		out["missing_reason"] = "native_observation_unavailable"
		return out
	}
	out["available"] = true
	out["body"] = a.redactor.Text(string(raw))
	return out
}

// Discover probes lab and native endpoints to determine observation_mode ("lab" or "native").
func (a *LabAdapter) Discover(ctx context.Context, cfg map[string]any) (map[string]any, error) {
	matrix := make(map[string]any, len(NativeObservationPaths))
	var rawIdentity *string
	eng, _ := asMap(cfg["engine"])
	required := stringVal(eng["observation_mode"]) == "lab_required"
	for _, p := range NativeObservationPaths {
		if p == "/lab/v1/lifecycle" && a.binding == nil && required {
			return nil, &evidence.PreflightError{Code: "lab_contract_http_error: required_lab_observation_unavailable"}
		}
		record := a.InspectEndpoint(ctx, p, time.Now().Add(5*time.Second))
		if p == "/lab/v1/identity" && record["available"] == true {
			bodyStr := stringVal(record["body"])
			rawIdentity = &bodyStr
			if err := a.tryBindDiscoveredIdentity([]byte(bodyStr)); err != nil {
				var pf *evidence.PreflightError
				if errors.As(err, &pf) {
					return nil, err
				}
			}
		}
		matrix[p] = record
	}
	if rawIdentity != nil {
		value, err := evidence.ParseLabIdentity([]byte(*rawIdentity), a.engineID)
		if err != nil {
			if required {
				return nil, &evidence.PreflightError{Code: err.Error()}
			}
			idRec, _ := asMap(matrix["/lab/v1/identity"])
			idRec["available"], idRec["missing_reason"] = nil, err.Error()
		} else {
			tracker, tErr := evidence.NewLabObservationTracker(stringVal(value["server_instance_id"]))
			if tErr != nil {
				return nil, &evidence.PreflightError{Code: tErr.Error()}
			}
			a.binding, a.tracker = value, tracker
			lifeRec, _ := asMap(matrix["/lab/v1/lifecycle"])
			if allCapabilitiesTrue(value) && lifeRec["available"] == true {
				a.observationMode = "lab"
			} else {
				a.observationMode = "native"
			}
		}
	}
	if a.observationMode == "" {
		a.observationMode = "native"
	}
	if required && (a.observationMode != "lab" || a.binding == nil || !allCapabilitiesTrue(a.binding)) {
		return nil, &evidence.PreflightError{Code: "lab_required_capability_missing"}
	}
	reqIDScope := "client_only"
	if a.observationMode == "lab" {
		reqIDScope = "engine"
	}
	a.capabilityEvidence = map[string]any{
		"mode": a.observationMode, "engine": a.engineID, "generation": "/v1/chat/completions",
		"endpoints": matrix, "request_id_scope": reqIDScope,
		"native_cancel":    map[string]any{"value": nil, "missing_reason": "request_cancel_endpoint_not_discovered"},
		"process_evidence": "Windows PID/FILETIME/exe/argv/cwd/assets; not engine drain proof",
	}
	return a.capabilityEvidence, nil
}

func (a *LabAdapter) tryBindDiscoveredIdentity(raw []byte) error {
	if len(raw) <= MaxLabResponseBytes && utf8.Valid(raw) {
		if parsed, err := canonicaljson.ParseStrict(raw); err == nil {
			if claimed, ok := asMap(parsed); ok && claimed["protocol"] == evidence.LabProtocolVersion && claimed["engine"] != a.engineID {
				return &evidence.PreflightError{Code: "lab_engine_mismatch"}
			}
		}
	}
	value, err := evidence.ParseLabIdentity(raw, a.engineID)
	if err != nil {
		return err
	}
	tracker, err := evidence.NewLabObservationTracker(stringVal(value["server_instance_id"]))
	if err != nil {
		return err
	}
	a.binding, a.tracker = value, tracker
	return nil
}

func (a *LabAdapter) WaitReady(ctx context.Context, timeout time.Duration, observe ObserveFunc) (bool, error) {
	deadline := time.Now().Add(timeout)
	eps, _ := asMap(a.capabilityEvidence["endpoints"])
	snapshots := make(map[string]any)
	for _, p := range []string{"/health", "/v1/models", "/slots", "/metrics"} {
		if ep, ok := asMap(eps[p]); ok && ep["available"] == true {
			snapshots[p] = a.InspectEndpoint(ctx, p, deadline)
		}
	}
	if observe != nil {
		var cancelVal any
		if a.nativeCancellation != nil {
			cancelVal = a.nativeCancellation
		}
		observe("unknown", map[string]any{
			"signals": snapshots, "scope": "native_endpoints",
			"missing_reason": "native_lifecycle_unavailable", "cancellation": cancelVal,
		})
	}
	return !a.nativeUncertain, nil
}

func (a *LabAdapter) NativeBudget(cfg map[string]any) map[string]any {
	gen, _ := asMap(cfg["generation"])
	return map[string]any{
		"input_tokens": nil, "output_budget": normalizeScalar(gen["max_tokens"]),
		"template_prompt_sha256": nil, "source": nil,
		"verification": "not_observed", "missing_reason": "exact_template_budget_unavailable",
	}
}

func (a *LabAdapter) NativeParameters(cfg map[string]any) map[string]any {
	gen, _ := asMap(cfg["generation"])
	params := make(map[string]any, len(gen))
	for k, v := range gen {
		params[k] = map[string]any{
			"requested": v, "effective": nil, "source": nil,
			"verification": "not_observed", "missing_reason": "effective_parameter_unavailable",
		}
	}
	return map[string]any{
		"parameters": params, "template_count_matches_usage": nil,
		"missing_reason": "exact_template_budget_unavailable",
	}
}

func allCapabilitiesTrue(identity map[string]any) bool {
	caps, ok := asMap(identity["capabilities"])
	if !ok || len(caps) == 0 {
		return false
	}
	for _, v := range caps {
		if v != true {
			return false
		}
	}
	return true
}

func bindingHasCapability(binding map[string]any, key string) bool {
	caps, ok := asMap(binding["capabilities"])
	return ok && caps[key] == true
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
		if data["protocol"] != evidence.LabProtocolVersion || !slices.Contains(labCancelErrorCodes, stringVal(data["error"])) {
			return nil, &evidence.LabProtocolError{Reason: "lab_invalid_cancel"}
		}
		return data, nil
	}
	if !hasExactKeys(data, []string{"protocol", "server_instance_id", "request_id", "disposition"}) ||
		data["protocol"] != evidence.LabProtocolVersion || !isHex(data["server_instance_id"], 32) || !isHex(data["request_id"], 32) {
		return nil, &evidence.LabProtocolError{Reason: "lab_invalid_cancel"}
	}
	if expectedInstance != "" && data["server_instance_id"] != expectedInstance {
		return nil, &evidence.LabProtocolError{Reason: "lab_instance_mismatch"}
	}
	if expectedRequest != "" && data["request_id"] != expectedRequest {
		return nil, &evidence.LabProtocolError{Reason: "lab_request_mismatch"}
	}
	if d := stringVal(data["disposition"]); d != "accepted" && d != "already_released" {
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
