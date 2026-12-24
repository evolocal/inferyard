package adapters

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engine"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
)

// LocalEngineAdapter implements the formal local_openai_v1 adapter for all 6 local families
// (llama-cpp, mlx-lm, vllm, omlx, polystrata, strata).
type LocalEngineAdapter struct {
	*LabAdapter
	verifyBinding       BindingVerifierFunc
	startTicks          StartTicksFunc
	serviceBinding      map[string]any
	config              map[string]any
	properties          map[string]any
	queueReady          bool
	verified            bool
	seededFromPreflight bool
}

// NewLocalEngineAdapter creates a LocalEngineAdapter pinned to a validated loopback origin.
func NewLocalEngineAdapter(origin string, opts Options) (*LocalEngineAdapter, error) {
	base, err := NewLabAdapter(LocalOpenAIAdapterID, origin, opts)
	if err != nil {
		return nil, err
	}
	base.observationMode = "native"
	verifier := opts.BindingVerifier
	if verifier == nil {
		verifier = func(ctx context.Context, cfg map[string]any) (map[string]any, error) {
			return VerifyBoundLocalService(ctx, cfg, nil)
		}
	}
	ticksFn := opts.StartTicks
	if ticksFn == nil {
		ticksFn = platforms.ProcessStartTicks
	}
	return &LocalEngineAdapter{LabAdapter: base, verifyBinding: verifier, startTicks: ticksFn}, nil
}

func (a *LocalEngineAdapter) LocalProfile() bool       { return true }
func (a *LocalEngineAdapter) QueueReady() bool         { return a.queueReady }
func (a *LocalEngineAdapter) SetQueueReady(ready bool) { a.queueReady = ready }

// LocalRequestBody constructs the per-family OpenAI request body.
func LocalRequestBody(cfg map[string]any, prompt string, stream bool) map[string]any {
	eng, _ := asMap(cfg["engine"])
	gen, _ := asMap(cfg["generation"])
	body := map[string]any{
		"model":       eng["served_model"],
		"messages":    []any{map[string]any{"role": "user", "content": prompt}},
		"temperature": gen["temperature"],
		"max_tokens":  gen["max_tokens"],
		"stream":      stream,
	}
	if stream {
		body["stream_options"] = map[string]any{"include_usage": true}
	}
	if evidence.PromptCacheDisabled(cfg) {
		body["cache_prompt"] = false
	}
	family := stringVal(eng["family"])
	if cond, ok := asMap(cfg["conditions"]); ok && cond["cache_policy"] == "disabled" {
		if caps, okC := engine.CapabilitiesOf(family); okC && caps.UsesLocalContextSpeed {
			for _, k := range []string{"top_p", "top_k", "min_p", "presence_penalty", "repeat_penalty", "seed"} {
				if v, exists := gen[k]; exists && v != nil {
					body[k] = v
				}
			}
		}
	}
	if proto, ok := engine.ProtocolOf(family); ok && proto.Reasoning == engine.ReasoningStyleReasoningEffort {
		if mode, exists := gen["reasoning_mode"]; exists && mode != nil {
			if mode == "on" {
				model, _ := asMap(cfg["model"])
				ident := strings.ToLower(strings.Join([]string{
					stringVal(eng["served_model"]), stringVal(model["display_name"]), stringVal(model["local_path"]),
				}, " "))
				if strings.Contains(ident, "qwen4-35b-a3b") {
					body["reasoning_effort"] = "high"
				} else {
					body["reasoning_effort"] = "medium"
				}
			} else {
				body["reasoning_effort"] = "none"
			}
		}
	} else if mode, exists := gen["reasoning_mode"]; exists {
		body["chat_template_kwargs"] = map[string]any{"enable_thinking": mode == "on"}
	}
	return body
}

func (a *LocalEngineAdapter) RequestBody(cfg map[string]any, prompt string, stream bool) map[string]any {
	return LocalRequestBody(cfg, prompt, stream)
}

func (a *LocalEngineAdapter) SeedVerifiedBinding(cfg, serviceBinding map[string]any) {
	a.config = deepCopyMap(cfg)
	a.serviceBinding = deepCopyMap(serviceBinding)
	a.verified = true
	a.seededFromPreflight = true
}

func (a *LocalEngineAdapter) VerifyService(ctx context.Context, timeout time.Duration) error {
	_, err := a.bound(ctx, time.Now().Add(timeout))
	return err
}

func (a *LocalEngineAdapter) bound(ctx context.Context, deadline time.Time) (map[string]any, error) {
	a.verified = false
	bindCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	value, err := a.verifyBinding(bindCtx, a.config)
	if err != nil {
		return nil, err
	}
	if a.serviceBinding != nil && !evidence.ValuesEqual(value, a.serviceBinding) {
		return nil, &evidence.PreflightError{Code: "local_engine_bound_service_changed"}
	}
	a.serviceBinding = deepCopyMap(value)
	a.verified = true
	return value, nil
}

func (a *LocalEngineAdapter) sameIncarnation() error {
	svc := a.serviceBinding
	if svc == nil {
		return &evidence.PreflightError{Code: "local_engine_bound_service_changed"}
	}
	rows := []map[string]any{svc}
	if workers, ok := asSlice(svc["workers"]); ok {
		for _, item := range workers {
			if w, wOK := asMap(item); wOK {
				rows = append(rows, w)
			}
		}
	}
	for _, r := range rows {
		pid64, pOK := asStrictInt64(r["pid"])
		expTicks, tOK := asStrictInt64(r["start_ticks"])
		if !pOK || !tOK {
			return &evidence.PreflightError{Code: "local_engine_bound_service_changed"}
		}
		if actual, err := a.startTicks(int(pid64)); err != nil || actual != expTicks {
			return &evidence.PreflightError{Code: "local_engine_bound_service_changed"}
		}
	}
	return nil
}

func (a *LocalEngineAdapter) confirmBound(ctx context.Context, deadline time.Time) (map[string]any, error) {
	if a.verified {
		if err := a.sameIncarnation(); err != nil {
			return nil, err
		}
		return a.serviceBinding, nil
	}
	return a.bound(ctx, deadline)
}

func (a *LocalEngineAdapter) VerifyProperties(ctx context.Context, cfg map[string]any) (map[string]any, error) {
	eng, _ := asMap(cfg["engine"])
	if eng["adapter"] != LocalOpenAIAdapterID {
		return nil, &evidence.PreflightError{Code: "local_engine_adapter_mismatch"}
	}
	if a.config != nil && !evidence.ValuesEqual(cfg, a.config) {
		return nil, &evidence.PreflightError{Code: "local_engine_configuration_changed"}
	}
	execCfg, _ := asMap(cfg["execution"])
	idleWait := floatSeconds(execCfg["idle_wait_seconds"], 5)
	a.drainSeconds = idleWait
	if a.capabilityEvidence == nil {
		if _, err := a.Discover(ctx, cfg); err != nil {
			return nil, err
		}
	} else if _, err := a.bound(ctx, time.Now().Add(durationFromSeconds(idleWait))); err != nil {
		return nil, err
	}
	return map[string]any{"service": a.properties, "observation": a.capabilityEvidence}, nil
}

func (a *LocalEngineAdapter) TokenBudget(_ context.Context, cfg map[string]any, _ string) (map[string]any, error) {
	return a.NativeBudget(cfg), nil
}

func (a *LocalEngineAdapter) TokenBudgets(_ context.Context, cfg map[string]any, prompts []string) ([]map[string]any, error) {
	out := make([]map[string]any, len(prompts))
	for i := range prompts {
		out[i] = a.NativeBudget(cfg)
	}
	return out, nil
}

func (a *LocalEngineAdapter) VerifyEffective(_ context.Context, cfg map[string]any, _ *int64, _ *ResponseState) (map[string]any, error) {
	return a.NativeParameters(cfg), nil
}

func (a *LocalEngineAdapter) Generate(
	ctx context.Context,
	body map[string]any,
	timeout time.Duration,
	emit EmitFunc,
	beforeSend BeforeSendFunc,
) (map[string]any, error) {
	if !a.queueReady || a.nativeUncertain {
		return nil, &evidence.PreflightError{Code: "local_engine_queue_admission_required"}
	}
	a.queueReady = false
	result, err := a.LabAdapter.Generate(ctx, body, timeout, emit, beforeSend)
	if err != nil {
		a.nativeUncertain = true
		return nil, err
	}
	if result != nil && result["execution_state"] != "completed" {
		a.nativeUncertain = true
	}
	return result, nil
}

func defaultQueueSource(family string) string {
	if proto, ok := engine.ProtocolOf(family); ok {
		if proto.Queue.UsesJSONStatus && proto.Queue.StatusFallback != "" {
			return proto.Queue.StatusFallback
		}
		if proto.Queue.PrometheusPath != "" {
			return proto.Queue.PrometheusPath
		}
	}
	return "/metrics"
}

func (a *LocalEngineAdapter) readQueueSample(ctx context.Context, family string, deadline time.Time, signals map[string]any) (string, *string, map[string]any, error) {
	proto, _ := engine.ProtocolOf(family)
	if proto.Queue.UsesJSONStatus {
		path := proto.Queue.StatusFallback
		obs, err := recordSanitizedStatus(path, a.InspectEndpoint(ctx, path, deadline), signals, SanitizeOMLXStatus, "omlx_status_invalid")
		return path, nil, obs, err
	}
	promPath := proto.Queue.PrometheusPath
	if promPath == "" {
		promPath = "/metrics"
	}
	if proto.Queue.StatusFallback != "" {
		prom := a.InspectEndpoint(ctx, promPath, deadline)
		signals[promPath] = prom
		if prom["available"] == true {
			body := stringVal(prom["body"])
			return promPath, &body, nil, nil
		}
		fb := proto.Queue.StatusFallback
		sanitize := SanitizeStatusQueueSnapshot
		invalidReason := "local_status_invalid"
		if IsStrataFamily(family) {
			sanitize = SanitizePolystrataStatus
			invalidReason = "polystrata_status_invalid"
		}
		obs, err := recordSanitizedStatus(fb, a.InspectEndpoint(ctx, fb, deadline), signals, sanitize, invalidReason)
		return fb, nil, obs, err
	}
	body, err := recordLocalBody(promPath, a.InspectEndpoint(ctx, promPath, deadline), signals)
	if err != nil {
		return promPath, nil, nil, err
	}
	return promPath, &body, nil, nil
}

func (a *LocalEngineAdapter) pollQueueOnce(ctx context.Context, family, served string, deadline time.Time) (map[string]any, error) {
	signals := map[string]any{}
	snapshot := map[string]any{
		"definition": "local-engine-queue.v1", "family": family, "served_model": served,
		"binding": deepCopyMap(a.serviceBinding), "source": defaultQueueSource(family),
		"raw_metrics": nil, "observation": nil, "client_uncertain": a.nativeUncertain, "missing_reason": nil,
	}
	src, rawMetrics, observed, err := a.readQueueSample(ctx, family, deadline, signals)
	if err == nil {
		snapshot["source"] = src
		if rawMetrics != nil {
			snapshot["raw_metrics"] = *rawMetrics
		}
		var obs map[string]any
		obs, err = ValidateLocalQueue(family, served, rawMetrics, observed)
		if err == nil {
			snapshot["observation"] = obs
			if obs["idle"] == true {
				_, err = a.confirmBound(ctx, deadline)
			}
		}
	}
	if err != nil {
		if ctx != nil && errors.Is(ctx.Err(), context.Canceled) {
			a.nativeUncertain = true
			return nil, ctx.Err()
		}
		snapshot["observation"] = nil
		snapshot["missing_reason"] = "local_engine_queue_unverified"
		a.nativeUncertain = true
		_, _ = fmt.Fprintf(os.Stderr, "local_engine_queue_unverified: %v\n", err)
	}
	snapshot["client_uncertain"] = a.nativeUncertain
	signals["queue_snapshot"] = snapshot
	obs, _ := asMap(snapshot["observation"])
	a.queueReady = obs != nil && obs["idle"] == true && !a.nativeUncertain
	return signals, nil
}

func (a *LocalEngineAdapter) WaitReady(ctx context.Context, timeout time.Duration, observe ObserveFunc) (bool, error) {
	a.queueReady = false
	if a.config == nil {
		return false, &evidence.PreflightError{Code: "local_engine_discovery_required"}
	}
	eng, _ := asMap(a.config["engine"])
	family, served := stringVal(eng["family"]), stringVal(eng["served_model"])
	deadline := time.Now().Add(timeout)
	for {
		signals, err := a.pollQueueOnce(ctx, family, served, deadline)
		if err != nil {
			return false, err
		}
		if observe != nil {
			var cancelVal any
			if a.nativeCancellation != nil {
				cancelVal = a.nativeCancellation
			}
			observe("unknown", map[string]any{
				"signals": signals, "scope": "native_endpoints",
				"missing_reason": "native_lifecycle_unavailable", "cancellation": cancelVal,
			})
		}
		if a.queueReady {
			return true, nil
		}
		if a.nativeUncertain || !time.Now().Before(deadline) {
			return false, nil
		}
		if err := sleepContext(ctx, min(20*time.Millisecond, time.Until(deadline))); err != nil {
			a.nativeUncertain = true
			return false, err
		}
		if !time.Now().Before(deadline) {
			return false, nil
		}
	}
}

// Discover binds the service before and after probing family-specific discovery endpoints.
func (a *LocalEngineAdapter) Discover(ctx context.Context, cfg map[string]any) (map[string]any, error) {
	if a.config != nil && !evidence.ValuesEqual(cfg, a.config) {
		a.verified = false
		a.seededFromPreflight = false
	}
	a.config = deepCopyMap(cfg)
	eng, _ := asMap(cfg["engine"])
	execCfg, _ := asMap(cfg["execution"])
	family := stringVal(eng["family"])
	proto, _ := engine.ProtocolOf(family)
	a.timingDefinition = proto.TimingContract
	deadline := time.Now().Add(durationFromSeconds(floatSeconds(execCfg["idle_wait_seconds"], 5)))
	matrix := map[string]any{}
	verifyStep := a.bound
	if a.seededFromPreflight {
		verifyStep = a.confirmBound
	}
	boundSvc, err := verifyStep(ctx, deadline)
	if err != nil {
		return nil, wrapDiscoveryErr(err)
	}
	var props map[string]any
	switch {
	case proto.Queue.UsesJSONStatus:
		pid, _ := asStrictInt64(boundSvc["pid"])
		props, err = a.discoverOMLX(ctx, cfg, deadline, matrix, pid)
	case IsStrataFamily(family):
		props, err = a.discoverStrata(ctx, cfg, deadline, matrix)
	default:
		var expPID *int64
		if proto.VersionPath == "/status" {
			if pid, ok := asStrictInt64(boundSvc["pid"]); ok {
				expPID = &pid
			}
		}
		props, err = a.discoverStandard(ctx, cfg, deadline, matrix, expPID)
	}
	if err != nil {
		return nil, wrapDiscoveryErr(err)
	}
	if _, err := verifyStep(ctx, deadline); err != nil {
		return nil, wrapDiscoveryErr(err)
	}
	a.capabilityEvidence = map[string]any{
		"definition": evidence.LocalObservationDefinition, "mode": "native",
		"engine": LocalOpenAIAdapterID, "family": family, "generation": "/v1/chat/completions",
		"endpoints": matrix, "request_id_scope": "client_only",
		"native_cancel":    map[string]any{"value": nil, "missing_reason": "request_cancel_endpoint_not_discovered"},
		"process_evidence": "bound_local_process_and_assets_not_engine_drain",
	}
	a.properties = props
	return a.capabilityEvidence, nil
}

func recordLocalBody(path string, record, matrix map[string]any) (string, error) {
	matrix[path] = record
	if record["available"] != true {
		return "", &evidence.PreflightError{Code: "local_engine_observation_unavailable"}
	}
	return stringVal(record["body"]), nil
}

func recordSanitizedStatus(
	path string,
	record, store map[string]any,
	sanitize func(string) (map[string]any, error),
	invalidReason string,
) (map[string]any, error) {
	copied := deepCopyMap(record)
	if record["available"] != true {
		copied["body"] = nil
		store[path] = copied
		return nil, &evidence.PreflightError{Code: "local_engine_observation_unavailable"}
	}
	observed, err := sanitize(stringVal(record["body"]))
	if err != nil {
		copied["available"], copied["missing_reason"], copied["body"] = nil, invalidReason, nil
		store[path] = copied
		return nil, err
	}
	encoded, _ := canonicaljson.MarshalDisplay(observed)
	copied["body"] = encoded
	store[path] = copied
	return observed, nil
}

func (a *LocalEngineAdapter) inspectParallel(ctx context.Context, paths []string, deadline time.Time) []map[string]any {
	results := make([]map[string]any, len(paths))
	var wg sync.WaitGroup
	wg.Add(len(paths))
	for i, p := range paths {
		go func(idx int, ep string) {
			defer wg.Done()
			results[idx] = a.InspectEndpoint(ctx, ep, deadline)
		}(i, p)
	}
	wg.Wait()
	return results
}

func fetchLocalJSON(path string, rec, matrix map[string]any) (map[string]any, error) {
	body, err := recordLocalBody(path, rec, matrix)
	if err != nil {
		return nil, err
	}
	return ParseLocalJSONBody(body)
}

func (a *LocalEngineAdapter) discoverOMLX(ctx context.Context, cfg map[string]any, deadline time.Time, matrix map[string]any, expectedPID int64) (map[string]any, error) {
	eng, _ := asMap(cfg["engine"])
	modelCfg, _ := asMap(cfg["model"])
	family, served := stringVal(eng["family"]), stringVal(eng["served_model"])
	statusPath := localVersionPath(family)
	recs := a.inspectParallel(ctx, []string{"/v1/models", "/health", statusPath, "/v1/models/status"}, deadline)
	modelsBody, err := recordLocalBody("/v1/models", recs[0], matrix)
	if err != nil {
		return nil, err
	}
	if err := ValidateLocalModels(modelsBody, served, family); err != nil {
		return nil, err
	}
	msBody, err := recordLocalBody("/v1/models/status", recs[3], matrix)
	if err != nil {
		return nil, err
	}
	if err := ValidateOMLXModelsStatus(msBody, served, stringVal(modelCfg["local_path"]), true); err != nil {
		return nil, err
	}
	health, err := fetchLocalJSON("/health", recs[1], matrix)
	if err != nil {
		return nil, err
	}
	statusObs, err := recordSanitizedStatus(statusPath, recs[2], matrix, SanitizeOMLXStatus, "omlx_status_invalid")
	if err != nil {
		return nil, err
	}
	props, err := ValidateLocalService(family, statusObs, cfg, health, &expectedPID)
	if err != nil {
		return nil, err
	}
	if _, err := ValidateLocalQueue(family, served, nil, statusObs); err != nil {
		return nil, err
	}
	return props, nil
}

func (a *LocalEngineAdapter) discoverStrata(ctx context.Context, cfg map[string]any, deadline time.Time, matrix map[string]any) (map[string]any, error) {
	eng, _ := asMap(cfg["engine"])
	family, served := stringVal(eng["family"]), stringVal(eng["served_model"])
	verPath := localVersionPath(family)
	recs := a.inspectParallel(ctx, []string{"/v1/models", "/health", verPath, "/metrics/prometheus"}, deadline)
	modelsBody, err := recordLocalBody("/v1/models", recs[0], matrix)
	if err != nil {
		return nil, err
	}
	if err := ValidateLocalModels(modelsBody, served, family); err != nil {
		return nil, err
	}
	health, err := fetchLocalJSON("/health", recs[1], matrix)
	if err != nil {
		return nil, err
	}
	verPayload, err := fetchLocalJSON(verPath, recs[2], matrix)
	if err != nil {
		return nil, err
	}
	props, err := ValidateLocalService(family, verPayload, cfg, health, nil)
	if err != nil {
		return nil, err
	}
	matrix["/metrics/prometheus"] = recs[3]
	if recs[3]["available"] != true {
		statusObs, err := recordSanitizedStatus("/status", a.InspectEndpoint(ctx, "/status", deadline), matrix, SanitizePolystrataStatus, "polystrata_status_invalid")
		if err != nil {
			return nil, err
		}
		if _, err := ValidateLocalQueue(family, served, nil, statusObs); err != nil {
			return nil, err
		}
	}
	return props, nil
}

func (a *LocalEngineAdapter) discoverStandard(ctx context.Context, cfg map[string]any, deadline time.Time, matrix map[string]any, expectedPID *int64) (map[string]any, error) {
	eng, _ := asMap(cfg["engine"])
	family, served := stringVal(eng["family"]), stringVal(eng["served_model"])
	verPath := localVersionPath(family)
	recs := a.inspectParallel(ctx, []string{"/v1/models", verPath, "/metrics"}, deadline)
	modelsBody, err := recordLocalBody("/v1/models", recs[0], matrix)
	if err != nil {
		return nil, err
	}
	if err := ValidateLocalModels(modelsBody, served, family); err != nil {
		return nil, err
	}
	verPayload, err := fetchLocalJSON(verPath, recs[1], matrix)
	if err != nil {
		return nil, err
	}
	props, err := ValidateLocalService(family, verPayload, cfg, nil, expectedPID)
	if err != nil {
		return nil, err
	}
	if _, err := recordLocalBody("/metrics", recs[2], matrix); err != nil {
		return nil, err
	}
	return props, nil
}

func wrapDiscoveryErr(err error) error {
	var fitErr *FitTransportError
	if errors.As(err, &fitErr) || errors.Is(err, context.DeadlineExceeded) {
		return &evidence.PreflightError{Code: "local_engine_discovery_failed:" + err.Error()}
	}
	return err
}
