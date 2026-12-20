package adapters

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"inferyard/internal/engine"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
)

// LocalEngineAdapter implements the formal local_openai_v1 adapter for all 6 local families
// (llama-cpp, mlx-lm, vllm, omlx, polystrata, strata), matching local_engines/adapter.py.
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
	return &LocalEngineAdapter{
		LabAdapter:    base,
		verifyBinding: verifier,
		startTicks:    ticksFn,
	}, nil
}

func (a *LocalEngineAdapter) LocalProfile() bool       { return true }
func (a *LocalEngineAdapter) QueueReady() bool         { return a.queueReady }
func (a *LocalEngineAdapter) SetQueueReady(ready bool) { a.queueReady = ready }

// LocalRequestBody constructs the per-family OpenAI request body matching local_engines/adapter.py:51-68.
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
	if usesReasoningEffort(family) {
		model, _ := asMap(cfg["model"])
		ident := strings.ToLower(strings.Join([]string{
			stringVal(eng["served_model"]),
			stringVal(model["display_name"]),
			stringVal(model["local_path"]),
		}, " "))
		if mode, exists := gen["reasoning_mode"]; exists && mode != nil {
			if mode == "on" {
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

// RequestBody constructs the per-family OpenAI request body.
func (a *LocalEngineAdapter) RequestBody(cfg map[string]any, prompt string, stream bool) map[string]any {
	return LocalRequestBody(cfg, prompt, stream)
}

// SeedVerifiedBinding seeds a binding already verified during static preflight to allow fast-path checks.
func (a *LocalEngineAdapter) SeedVerifiedBinding(cfg, serviceBinding map[string]any) {
	a.config = deepCopyMap(cfg)
	a.serviceBinding = deepCopyMap(serviceBinding)
	a.verified = true
	a.seededFromPreflight = true
}

// VerifyService runs a full bound-service verification within timeout.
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
		actual, err := a.startTicks(int(pid64))
		if err != nil || actual != expTicks {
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

// VerifyProperties validates local adapter identity, runs Discover if needed, and returns service+observation.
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
	} else {
		if _, err := a.bound(ctx, time.Now().Add(durationFromSeconds(idleWait))); err != nil {
			return nil, err
		}
	}
	return map[string]any{"service": a.properties, "observation": a.capabilityEvidence}, nil
}

func (a *LocalEngineAdapter) TokenBudget(_ context.Context, cfg map[string]any, _ string) (map[string]any, error) {
	return a.NativeBudget(cfg), nil
}

// BeginTokenBudgetBatch disables LabAdapter batch identity checks for native local-engine adapters.
func (a *LocalEngineAdapter) BeginTokenBudgetBatch(_ context.Context, _ map[string]any) (bool, error) {
	return false, nil
}

func (a *LocalEngineAdapter) VerifyEffective(
	_ context.Context,
	cfg map[string]any,
	_ *int64,
	_ *ResponseState,
) (map[string]any, error) {
	return a.NativeParameters(cfg), nil
}

// Generate enforces prior queue admission (queueReady && !nativeUncertain) before dispatching generation.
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
	if family == "omlx" {
		return "/api/status"
	}
	if IsStrataFamily(family) {
		return "/metrics/prometheus"
	}
	return "/metrics"
}

func (a *LocalEngineAdapter) readQueueSample(
	ctx context.Context,
	family string,
	deadline time.Time,
	signals map[string]any,
) (string, *string, map[string]any, error) {
	if family == "omlx" {
		obs, err := a.recordOMLXStatus(a.InspectEndpoint(ctx, "/api/status", deadline), signals)
		return "/api/status", nil, obs, err
	}
	if proto, ok := engine.ProtocolOf(family); ok && proto.Queue.PrometheusPath != "" && proto.Queue.StatusFallback != "" {
		promPath := proto.Queue.PrometheusPath
		prom := a.InspectEndpoint(ctx, promPath, deadline)
		signals[promPath] = prom
		if prom["available"] == true {
			body := stringVal(prom["body"])
			return promPath, &body, nil, nil
		}
		obs, err := a.polystrataStatus(ctx, deadline, signals)
		return proto.Queue.StatusFallback, nil, obs, err
	}
	if IsStrataFamily(family) {
		prom := a.InspectEndpoint(ctx, "/metrics/prometheus", deadline)
		signals["/metrics/prometheus"] = prom
		if prom["available"] == true {
			body := stringVal(prom["body"])
			return "/metrics/prometheus", &body, nil, nil
		}
		obs, err := a.polystrataStatus(ctx, deadline, signals)
		return "/status", nil, obs, err
	}
	body, err := recordLocalBody("/metrics", a.InspectEndpoint(ctx, "/metrics", deadline), signals)
	if err != nil {
		return "/metrics", nil, nil, err
	}
	return "/metrics", &body, nil, nil
}

func (a *LocalEngineAdapter) pollQueueOnce(
	ctx context.Context,
	family, served string,
	deadline time.Time,
) (map[string]any, error) {
	signals := map[string]any{}
	snapshot := map[string]any{
		"definition":       "local-engine-queue.v1",
		"family":           family,
		"served_model":     served,
		"binding":          deepCopyMap(a.serviceBinding),
		"source":           defaultQueueSource(family),
		"raw_metrics":      nil,
		"observation":      nil,
		"client_uncertain": a.nativeUncertain,
		"missing_reason":   nil,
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

// WaitReady polls the family queue endpoint until idle and incarnation are confirmed, or timeout/uncertainty.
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
				"signals":        signals,
				"scope":          "native_endpoints",
				"missing_reason": "native_lifecycle_unavailable",
				"cancellation":   cancelVal,
			})
		}
		if a.queueReady {
			return true, nil
		}
		if a.nativeUncertain || !time.Now().Before(deadline) {
			return false, nil
		}
		wait := 20 * time.Millisecond
		if rem := time.Until(deadline); wait > rem {
			wait = rem
		}
		if err := sleepContext(ctx, wait); err != nil {
			a.nativeUncertain = true
			return false, err
		}
		if !time.Now().Before(deadline) {
			return false, nil
		}
	}
}
