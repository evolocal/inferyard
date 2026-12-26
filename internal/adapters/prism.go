package adapters

import (
	"context"
	"errors"
	"math"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/redaction"
)

// PrismAdapter implements the verified llama-server adapter for Prism builds.
type PrismAdapter struct {
	client            *LoopbackClient
	redactor          *redaction.Redactor
	buildInfo         string
	verifiedBuildInfo string
	expectedSlots     int64
	lastState         *ResponseState
	captureArrivals   bool
	cacheProtocol     string
	templateIdentity  map[string]any
	clock             ClockFunc
}

// NewPrismAdapter creates a PrismAdapter pinned to a validated loopback origin.
func NewPrismAdapter(origin string, opts Options) (*PrismAdapter, error) {
	client, err := NewLoopbackClient(origin, LoopbackClientOptions{
		Secret: opts.Secret, Transport: opts.Transport, LookupHost: opts.LookupHost,
	})
	if err != nil {
		return nil, err
	}
	return &PrismAdapter{
		client: client, redactor: redaction.NewRedactor(opts.Secret),
		buildInfo: PrismBuild, expectedSlots: 1, clock: resolveClock(opts.Clock),
	}, nil
}

func (a *PrismAdapter) AdapterID() string                                        { return PrismAdapterID }
func (a *PrismAdapter) Origin() string                                           { return a.client.Origin }
func (a *PrismAdapter) IdleSource() string                                       { return "/slots:is_processing" }
func (a *PrismAdapter) ObservationMode() string                                  { return "" }
func (a *PrismAdapter) LocalProfile() bool                                       { return false }
func (a *PrismAdapter) HaltOnFailed() bool                                       { return false }
func (a *PrismAdapter) QueueReady() bool                                         { return false }
func (a *PrismAdapter) NativeUncertain() bool                                    { return false }
func (a *PrismAdapter) Redactor() *redaction.Redactor                            { return a.redactor }
func (a *PrismAdapter) LastState() *ResponseState                                { return a.lastState }
func (a *PrismAdapter) CapabilityEvidence() map[string]any                       { return nil }
func (a *PrismAdapter) TemplateIdentity() map[string]any                         { return a.templateIdentity }
func (a *PrismAdapter) SetCaptureArrivals(enabled bool)                          { a.captureArrivals = enabled }
func (a *PrismAdapter) SetCacheProtocol(protocol string)                         { a.cacheProtocol = protocol }
func (a *PrismAdapter) SeedVerifiedBinding(_, _ map[string]any)                  {}
func (a *PrismAdapter) VerifyService(_ context.Context, _ time.Duration) error   { return nil }
func (a *PrismAdapter) PrepareRequest(body map[string]any) (map[string]any, error) { return body, nil }
func (a *PrismAdapter) Close() error                                             { return a.client.Close() }

// PrismRequestBody builds the frozen Prism / llama.cpp chat-completion request body.
func PrismRequestBody(cfg map[string]any, prompt string, stream bool) map[string]any {
	gen, _ := asMap(cfg["generation"])
	model, _ := asMap(cfg["model"])
	cond, _ := asMap(cfg["conditions"])
	body := map[string]any{
		"model":                model["display_name"],
		"messages":             []any{map[string]any{"role": "user", "content": prompt}},
		"n":                    int64(1),
		"stream":               stream,
		"cache_prompt":         cond["cache_policy"] == "enabled",
		"chat_template_kwargs": map[string]any{"enable_thinking": stringVal(gen["reasoning_mode"]) == "on"},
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

func (a *PrismAdapter) RequestBody(cfg map[string]any, prompt string, stream bool) map[string]any {
	return PrismRequestBody(cfg, prompt, stream)
}

// Management performs a GET (when body is nil) or POST JSON management call.
func (a *PrismAdapter) Management(ctx context.Context, path string, body map[string]any, timeout time.Duration) (any, error) {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	raw, err := a.client.ReadEndpoint(reqCtx, path, body, nil, 0, "management_unavailable", "management_http_error", "")
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(raw) {
		return nil, &evidence.PreflightError{Code: "management_unavailable"}
	}
	parsed, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return nil, &evidence.PreflightError{Code: "management_unavailable"}
	}
	return parsed, nil
}

// Slots queries /slots and verifies the single-slot schema (id == 0, bool is_processing).
func (a *PrismAdapter) Slots(ctx context.Context) ([]map[string]any, error) {
	raw, err := a.Management(ctx, "/slots", nil, 5*time.Second)
	if err != nil {
		return nil, err
	}
	items, ok := asSlice(raw)
	if !ok || len(items) != 1 {
		return nil, &evidence.PreflightError{Code: "unverified_slot_schema"}
	}
	slot, ok := asMap(items[0])
	if !ok {
		return nil, &evidence.PreflightError{Code: "unverified_slot_schema"}
	}
	_, procBool := slot["is_processing"].(bool)
	slotID, idOK := asStrictInt64(slot["id"])
	if !procBool || !idOK || slotID != 0 {
		return nil, &evidence.PreflightError{Code: "unverified_slot_schema"}
	}
	return []map[string]any{slot}, nil
}

// WaitIdle polls /slots with bounded backoff until slot 0 reports is_processing == false.
func (a *PrismAdapter) WaitIdle(ctx context.Context, timeout time.Duration, observe ObserveFunc) (bool, error) {
	deadline := time.Now().Add(timeout)
	backoffs := []time.Duration{10 * time.Millisecond, 20 * time.Millisecond, 50 * time.Millisecond, 100 * time.Millisecond, 250 * time.Millisecond}
	for attempt := 0; ; attempt++ {
		if ctx != nil && ctx.Err() != nil {
			return false, ctx.Err()
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return false, nil
		}
		slotCtx, cancel := context.WithTimeout(ctx, remaining)
		slots, err := a.Slots(slotCtx)
		cancel()
		if err == nil {
			idle := slots[0]["is_processing"] == false
			if observe != nil {
				st := "busy"
				if idle {
					st = "idle"
				}
				observe(st, slots)
			}
			if idle {
				return true, nil
			}
		} else {
			if ctx != nil && errors.Is(ctx.Err(), context.Canceled) {
				return false, ctx.Err()
			}
			if observe != nil {
				observe("unknown", nil)
			}
		}
		wait := min(backoffs[min(attempt, len(backoffs)-1)], time.Until(deadline))
		if err := sleepContext(ctx, wait); err != nil {
			return false, err
		}
	}
}

func (a *PrismAdapter) WaitReady(ctx context.Context, timeout time.Duration, observe ObserveFunc) (bool, error) {
	return a.WaitIdle(ctx, timeout, observe)
}

// Generate sends one /v1/chat/completions request (streaming or ordinary) and returns the terminal map.
func (a *PrismAdapter) Generate(
	ctx context.Context,
	body map[string]any,
	timeout time.Duration,
	emit EmitFunc,
	beforeSend BeforeSendFunc,
) (map[string]any, error) {
	a.lastState = nil
	sendNS := a.clock()
	if beforeSend != nil && !beforeSend(sendNS) {
		return nil, nil
	}
	stream, _ := body["stream"].(bool)
	state := &ResponseState{TSendNS: sendNS, AllowToolCalls: BodyHasTools(body)}
	if a.captureArrivals && stream {
		state.BlockIntervals = evidence.NewBlockIntervalCollector()
	}
	a.lastState = state
	runner := newChatStreamRunner(chatStreamConfig{
		mode: chatModePrism, client: a.client, state: state, redactor: a.redactor,
		emit: emit, captureArrivals: a.captureArrivals, streaming: stream, clock: a.clock,
	})
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	terminalTime, err := runner.run(reqCtx, body)
	var errCategory string
	if err != nil {
		var fatalErr error
		errCategory, fatalErr = classifyChatError(ctx, reqCtx, err, true)
		if fatalErr != nil {
			_ = runner.flush(a.clock())
			return nil, fatalErr
		}
	}
	now := a.clock()
	if errCategory == "" && terminalTime > 0 {
		now = terminalTime
	}
	if err := runner.flush(now); err != nil {
		return nil, err
	}
	return state.Terminal(now, errCategory, ""), nil
}

// CheckGPUOffload validates GPU offload flags for CUDA/Metal or CPU pinning (-ngl 0).
func CheckGPUOffload(backend string, gpuLayers *string) error {
	if backend == "cuda" || backend == "metal" {
		if gpuLayers == nil {
			return &evidence.PreflightError{Code: backend + "_offload_not_requested"}
		}
		if *gpuLayers == "auto" || *gpuLayers == "all" {
			return nil
		}
		if n, err := strconv.Atoi(*gpuLayers); err != nil || n <= 0 {
			return &evidence.PreflightError{Code: backend + "_offload_not_requested"}
		}
		return nil
	}
	if gpuLayers == nil || *gpuLayers != "0" {
		return &evidence.PreflightError{Code: "required_startup_option_unverified"}
	}
	return nil
}

func cliOption(args []string, names ...string) *string {
	var val *string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		for _, name := range names {
			if arg == name {
				if i+1 < len(args) {
					v := args[i+1]
					val = &v
					i++
				} else {
					val = nil
				}
				break
			}
			if strings.HasPrefix(arg, name+"=") {
				v := arg[len(name)+1:]
				val = &v
				break
			}
		}
	}
	return val
}

func prismTemplateSource(source string) string {
	norm := strings.ReplaceAll(strings.ReplaceAll(source, "\r\n", "\n"), "\r", "\n")
	if strings.HasSuffix(source, "\n") && len(norm) > 0 {
		return norm[:len(norm)-1]
	}
	return norm
}

// MatchesTemplate verifies chat_template against model.template_sha256 and optional Prism binding.
func MatchesTemplate(model, props, binding map[string]any) bool {
	serviceTpl, ok := props["chat_template"].(string)
	if !ok {
		return false
	}
	expectedSHA := stringVal(model["template_sha256"])
	if binding == nil {
		return evidence.SHA256Bytes([]byte(serviceTpl)) == expectedSHA
	}
	buildInfo, bOK := props["build_info"].(string)
	src, sOK := binding["source"].(string)
	if !hasExactKeys(binding, []string{"profile", "source"}) ||
		binding["profile"] != PrismTemplateProfile || !bOK || buildInfo == "" || !sOK ||
		evidence.SHA256Bytes([]byte(src)) != expectedSHA {
		return false
	}
	return prismTemplateSource(src) == serviceTpl || (buildInfo != PrismBuild && src == serviceTpl)
}

func (a *PrismAdapter) CountTemplate(ctx context.Context, cfg map[string]any, prompt string) (map[string]any, error) {
	body := a.RequestBody(cfg, prompt, false)
	tplVal, err := a.Management(ctx, "/apply-template", map[string]any{
		"messages": body["messages"], "add_generation_prompt": true,
		"chat_template_kwargs": body["chat_template_kwargs"],
	}, 5*time.Second)
	if err != nil {
		return nil, err
	}
	tplMap, ok := asMap(tplVal)
	rendered, rOK := tplMap["prompt"].(string)
	if !ok || !rOK {
		return nil, &evidence.PreflightError{Code: "template_render_unverified"}
	}
	tokVal, err := a.Management(ctx, "/tokenize", map[string]any{
		"content": rendered, "add_special": true, "parse_special": true,
	}, 5*time.Second)
	if err != nil {
		return nil, err
	}
	tokMap, ok := asMap(tokVal)
	ids, idsOK := asSlice(tokMap["tokens"])
	if !ok || !idsOK {
		return nil, &evidence.PreflightError{Code: "token_count_unverified"}
	}
	for _, id := range ids {
		if _, nOK := asNonNegInt(id); !nOK {
			return nil, &evidence.PreflightError{Code: "token_count_unverified"}
		}
	}
	gen, _ := asMap(cfg["generation"])
	return map[string]any{
		"input_tokens": int64(len(ids)), "output_budget": normalizeScalar(gen["max_tokens"]),
		"template_prompt_sha256": evidence.SHA256Bytes([]byte(rendered)),
		"source": "apply-template+tokenize:add_special,parse_special", "verification": "verified",
	}, nil
}

func asBudgetInt64(v any) (int64, bool) {
	if n, ok := asStrictInt64(v); ok {
		return n, n >= 0
	}
	switch f := v.(type) {
	case float64:
		if math.IsNaN(f) || math.IsInf(f, 0) || f < 0 || math.Trunc(f) != f || f >= float64(1<<63) {
			return 0, false
		}
		return int64(f), true
	case float32:
		d := float64(f)
		if math.IsNaN(d) || math.IsInf(d, 0) || d < 0 || math.Trunc(d) != d || d >= float64(1<<63) {
			return 0, false
		}
		return int64(d), true
	default:
		return 0, false
	}
}

func verifyContextTokenBudget(inRaw, maxRaw, ctxRaw any) error {
	inTok, inOK := asBudgetInt64(inRaw)
	maxTok, maxOK := asBudgetInt64(maxRaw)
	ctxSize, ctxOK := asBudgetInt64(ctxRaw)
	if !inOK || !maxOK || !ctxOK || ctxSize <= 0 {
		return &evidence.PreflightError{Code: "context_budget_invalid"}
	}
	if inTok > ctxSize || maxTok > ctxSize-inTok {
		return &evidence.PreflightError{Code: "context_budget_exceeded"}
	}
	return nil
}

func (a *PrismAdapter) TokenBudget(ctx context.Context, cfg map[string]any, prompt string) (map[string]any, error) {
	record, err := a.CountTemplate(ctx, cfg, prompt)
	if err != nil {
		return nil, err
	}
	gen, _ := asMap(cfg["generation"])
	cond, _ := asMap(cfg["conditions"])
	if err := verifyContextTokenBudget(record["input_tokens"], gen["max_tokens"], cond["context_size"]); err != nil {
		return nil, err
	}
	return record, nil
}

func (a *PrismAdapter) TokenBudgets(ctx context.Context, cfg map[string]any, prompts []string) ([]map[string]any, error) {
	return fetchParallelBudgets(ctx, prompts, func(c context.Context, p string) (map[string]any, error) {
		return a.TokenBudget(c, cfg, p)
	})
}

func (a *PrismAdapter) VerifyProperties(ctx context.Context, cfg map[string]any) (map[string]any, error) {
	raw, err := a.Management(ctx, "/props", nil, 5*time.Second)
	if err != nil {
		return nil, err
	}
	props, ok := asMap(raw)
	eng, _ := asMap(cfg["engine"])
	if !ok || !evidence.MatchesPrismBuild(stringVal(eng["release"]), props["build_info"]) {
		return nil, &evidence.PreflightError{Code: "unsupported_engine_build"}
	}
	a.verifiedBuildInfo = stringVal(props["build_info"])
	cond, _ := asMap(cfg["conditions"])
	model, _ := asMap(cfg["model"])
	defGen, _ := asMap(props["default_generation_settings"])
	totalSlots, tsOK := asStrictInt64(props["total_slots"])
	nCtx, nCtxOK := asStrictInt64(defGen["n_ctx"])
	expCtx, _ := asStrictInt64(cond["context_size"])
	if !tsOK || totalSlots != a.expectedSlots || !nCtxOK || nCtx != expCtx || props["model_path"] != model["local_path"] {
		return nil, &evidence.PreflightError{Code: "service_properties_mismatch"}
	}
	rawTpl, err := os.ReadFile(stringVal(model["template_path"]))
	if err != nil || !utf8.Valid(rawTpl) {
		return nil, &evidence.PreflightError{Code: "service_template_mismatch"}
	}
	binding := map[string]any{"profile": PrismTemplateProfile, "source": string(rawTpl)}
	if !MatchesTemplate(model, props, binding) {
		return nil, &evidence.PreflightError{Code: "service_template_mismatch"}
	}
	args, _ := stringSliceField(eng, "startup_args")
	if err := CheckGPUOffload(stringVal(eng["backend"]), cliOption(args, "-ngl", "--gpu-layers", "--n-gpu-layers")); err != nil {
		return nil, err
	}
	gen, _ := asMap(cfg["generation"])
	threads, _ := asStrictInt64(cond["threads"])
	threadsBatch, _ := asStrictInt64(cond["threads_batch"])
	for _, c := range []struct {
		actual   *string
		expected string
	}{
		{cliOption(args, "-t", "--threads"), strconv.FormatInt(threads, 10)},
		{cliOption(args, "-tb", "--threads-batch"), strconv.FormatInt(threadsBatch, 10)},
		{cliOption(args, "--reasoning"), stringVal(gen["reasoning_mode"])},
	} {
		if c.actual == nil || *c.actual != c.expected {
			return nil, &evidence.PreflightError{Code: "required_startup_option_unverified"}
		}
	}
	policy := stringVal(cond["cache_policy"])
	if (policy != "disabled" && (policy != "enabled" || a.cacheProtocol != CacheProtocolPrismPrefixReuse)) || !evidence.DisabledStartup(args) {
		return nil, &evidence.PreflightError{Code: "cache_policy_unverified"}
	}
	a.templateIdentity = binding
	return props, nil
}

func (a *PrismAdapter) VerifyEffective(ctx context.Context, cfg map[string]any, expectedInputTokens *int64, state *ResponseState) (map[string]any, error) {
	slots, err := a.Slots(ctx)
	if err != nil {
		return nil, err
	}
	gen, _ := asMap(cfg["generation"])
	cond, _ := asMap(cfg["conditions"])
	params, _ := asMap(slots[0]["params"])
	keys := append(append([]string(nil), GenerationNumericKeys...), "max_tokens")
	observed, err := VerifyNumericParams(params, gen, keys, "generation_parameter_unverified")
	if err != nil {
		return nil, err
	}
	if state == nil || !sameOptInt64(state.PromptTokens, expectedInputTokens) {
		return nil, &evidence.PreflightError{Code: "template_token_count_mismatch"}
	}
	if gen["seed_support"] != "supported" {
		return nil, &evidence.PreflightError{Code: "seed_support_not_frozen"}
	}
	paramMap := make(map[string]any, len(observed))
	for k, v := range observed {
		paramMap[k] = map[string]any{"requested": gen[k], "effective": v, "verification": "verified", "source": "slots.params"}
	}
	buildTag := a.verifiedBuildInfo
	if buildTag == "" {
		buildTag = a.buildInfo
	}
	cacheInfo := map[string]any{"value": "disabled", "source": "startup+cache_prompt=false"}
	if a.cacheProtocol == CacheProtocolPrismPrefixReuse {
		cacheInfo = map[string]any{"value": cond["cache_policy"], "source": "frozen_prefix_reuse_request_policy_not_hit_evidence"}
	}
	return map[string]any{
		"parameters": paramMap, "slots": slots, "template_count_matches_usage": true,
		"stop":      map[string]any{"value": gen["stop"], "source": buildTag + ":request_mapping"},
		"reasoning": map[string]any{"value": gen["reasoning_mode"], "source": "startup+template"},
		"cache":     cacheInfo,
	}, nil
}
