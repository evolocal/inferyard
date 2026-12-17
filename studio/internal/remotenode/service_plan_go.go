package remotenode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"

	"inferyard/internal/evidence"
	"inferyard/internal/preparation"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/remote"
)

type servicePlanOverrides struct {
	lanAccess bool
	formal    bool
	gpuLayers *int
	threads   *int
	extraArgs []string
}

var servicePlanStringKeys = []string{
	"installation",
	"runtime_receipt",
	"engine_path",
	"engine",
	"model_path",
	"model",
	"engine_family",
}

func prepareServicePlanDirect(
	ctx context.Context, params map[string]any, serviceDir string, port int,
) (servicePlanResult, *remote.RPCError) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return servicePlanResult{}, cancelledRPCError()
	}
	overrides, rpcErr := parseServicePlanOverrides(params, port)
	if rpcErr != nil {
		return servicePlanResult{}, rpcErr
	}
	plan, err := preparation.PrepareServicePlan(ctx, params, serviceDir, port)
	if err != nil {
		return servicePlanResult{}, mapServicePlanError(ctx, err, "operation_failed")
	}
	if rpcErr := validatePreparedPlan(plan, port); rpcErr != nil {
		return servicePlanResult{}, rpcErr
	}
	fam := firstNonEmptyString(plan["family"], params["engine_family"])
	applied, err := preparation.ApplyServiceParams(plan, serviceDir, preparation.ServiceApplyParams{
		Family:    fam,
		Formal:    overrides.formal,
		LANAccess: overrides.lanAccess,
		GPULayers: overrides.gpuLayers,
		Threads:   overrides.threads,
		ExtraArgs: overrides.extraArgs,
		Port:      port,
	})
	if err != nil {
		return servicePlanResult{}, mapServicePlanError(ctx, err, "invalid_params")
	}
	effectiveExtra := overrides.extraArgs
	if overrides.formal && strings.EqualFold(fam, "mlx-lm") {
		effectiveExtra = preparation.StripFormalMLXStandaloneArgs(overrides.extraArgs)
	}
	return buildServicePlanResult(applied, params, effectiveExtra)
}

func parseServicePlanOverrides(params map[string]any, port int) (servicePlanOverrides, *remote.RPCError) {
	if params == nil {
		return servicePlanOverrides{}, &remote.RPCError{Code: "invalid_params", Message: "params must be an object"}
	}
	if port < 1 || port > 65535 {
		return servicePlanOverrides{}, &remote.RPCError{Code: "invalid_params", Message: "invalid service port"}
	}
	out := servicePlanOverrides{}
	if rawLan, exists := params["lan_access"]; exists && rawLan != nil {
		b, ok := rawLan.(bool)
		if !ok {
			return out, &remote.RPCError{Code: "invalid_params", Message: "invalid_lan_access"}
		}
		out.lanAccess = b
	}
	if rawFormal, exists := params["formal"]; exists && rawFormal != nil {
		b, ok := rawFormal.(bool)
		if !ok {
			return out, &remote.RPCError{Code: "invalid_params", Message: "invalid_formal"}
		}
		out.formal = b
	}
	var rpcErr *remote.RPCError
	if out.extraArgs, rpcErr = extractAndSanitizeExtraArgs(params, out.lanAccess); rpcErr != nil {
		return out, rpcErr
	}
	if out.gpuLayers, rpcErr = parseStrictBoundedInt(params, "gpu_layers", -1, "invalid_gpu_layers"); rpcErr != nil {
		return out, rpcErr
	}
	if out.threads, rpcErr = parseStrictBoundedInt(params, "threads", 1, "invalid_threads"); rpcErr != nil {
		return out, rpcErr
	}
	if rpcErr = validateServicePlanStringParams(params); rpcErr != nil {
		return out, rpcErr
	}
	return out, nil
}

func validateServicePlanStringParams(params map[string]any) *remote.RPCError {
	for _, key := range servicePlanStringKeys {
		raw, exists := params[key]
		if !exists || raw == nil {
			continue
		}
		if _, ok := raw.(string); !ok {
			return &remote.RPCError{Code: "invalid_params", Message: key + " must be a string"}
		}
	}
	modelPath, _ := params["model_path"].(string)
	rawModel, hasModel := params["model"]
	if modelPath == "" && (!hasModel || rawModel == nil) {
		return &remote.RPCError{Code: "invalid_params", Message: "model_path is required"}
	}
	return nil
}

func extractAndSanitizeExtraArgs(params map[string]any, lanAccess bool) ([]string, *remote.RPCError) {
	raw, exists := params["extra_args"]
	if !exists || raw == nil {
		return []string{}, nil
	}
	list, ok := extractStringSlice(raw)
	if !ok {
		return nil, &remote.RPCError{Code: "invalid_params", Message: "invalid_extra_args"}
	}
	cleaned, err := preparation.SanitizeExtraArgsWithLAN(list, lanAccess)
	if err != nil {
		return nil, &remote.RPCError{
			Code:    "invalid_params",
			Message: sanitizeOrFallback(err.Error(), "invalid_extra_args"),
		}
	}
	return cleaned, nil
}

func parseStrictBoundedInt(params map[string]any, key string, minVal int, errMsg string) (*int, *remote.RPCError) {
	raw, exists := params[key]
	if !exists || raw == nil {
		return nil, nil
	}
	val := extractOptionalInt(raw)
	if val == nil || *val < minVal {
		return nil, &remote.RPCError{Code: "invalid_params", Message: errMsg}
	}
	return val, nil
}

func validatePreparedPlan(plan map[string]any, port int) *remote.RPCError {
	argv, ok := extractStringSlice(plan["argv"])
	if !ok || len(argv) == 0 {
		return &remote.RPCError{Code: "invalid_params", Message: "serve plan has invalid argv"}
	}
	if ep := firstNonEmptyString(plan["endpoint"]); ep != "" {
		u, err := url.Parse(ep)
		if err != nil {
			return &remote.RPCError{Code: "invalid_params", Message: "serve plan port mismatch"}
		}
		if rawPort := u.Port(); rawPort != "" {
			parsedPort, err := strconv.Atoi(rawPort)
			if err != nil || parsedPort != port {
				return &remote.RPCError{Code: "invalid_params", Message: "serve plan port mismatch"}
			}
		}
	}
	return nil
}

func buildServicePlanResult(
	plan, params map[string]any, extraArgs []string,
) (servicePlanResult, *remote.RPCError) {
	argv, ok := extractStringSlice(plan["argv"])
	if !ok || len(argv) == 0 {
		return servicePlanResult{}, &remote.RPCError{Code: "operation_failed", Message: "invalid serve plan response"}
	}
	engine := firstNonEmptyString(plan["family"], params["engine"], params["engine_path"])
	enginePath := firstNonEmptyString(
		params["installation"],
		params["runtime_receipt"],
		params["engine_path"],
		params["engine"],
		argv[0],
	)
	ctxSize := extractOptionalInt(plan["context_size"])
	if ctxSize == nil {
		ctxSize = extractOptionalInt(params["context_size"])
	}
	copiedExtra := make([]string, len(extraArgs))
	copy(copiedExtra, extraArgs)
	return servicePlanResult{
		Argv:             argv,
		EndpointURL:      firstNonEmptyString(plan["endpoint"]),
		WorkingDirectory: firstNonEmptyString(plan["working_directory"]),
		Environment:      extractStringMap(plan["environment"]),
		Family:           firstNonEmptyString(plan["family"], engine),
		Adapter:          firstNonEmptyString(plan["adapter"]),
		ModelPath:        firstNonEmptyString(plan["model_path"], params["model_path"], params["model"]),
		ContextSize:      ctxSize,
		ExtraArgs:        copiedExtra,
		Command:          encodeDisplayCommand(argv),
		Engine:           engine,
		EnginePath:       enginePath,
	}, nil
}

func mapServicePlanError(ctx context.Context, err error, defaultCode string) *remote.RPCError {
	if (ctx != nil && ctx.Err() != nil) || errors.Is(err, context.Canceled) {
		return cancelledRPCError()
	}
	if prep, ok := errors.AsType[*provisioning.PreparationError](err); ok {
		return mapPrepRPCError(prep)
	}
	if contractErr, ok := errors.AsType[*evidence.ContractError](err); ok {
		return &remote.RPCError{
			Code:    "invalid_params",
			Message: sanitizeOrFallback(contractErr.Error(), "invalid RPC parameters"),
		}
	}
	if isOSError(err) {
		return &remote.RPCError{
			Code:    "operation_failed",
			Message: sanitizeOrFallback(err.Error(), "operation_failed"),
		}
	}
	code := defaultCode
	if code == "" {
		code = "operation_failed"
	}
	return &remote.RPCError{
		Code:    code,
		Message: sanitizeOrFallback(err.Error(), code),
	}
}

func mapPrepRPCError(prep *provisioning.PreparationError) *remote.RPCError {
	reason := prep.Reason
	if reason == "" {
		reason = "operation_failed"
	}
	rpcErr := &remote.RPCError{Code: reason, Message: reason}
	if len(prep.Details) > 0 {
		rpcErr.Details = cloneMapShallow(prep.Details)
	}
	return rpcErr
}

func isOSError(err error) bool {
	if _, ok := errors.AsType[*os.PathError](err); ok {
		return true
	}
	if _, ok := errors.AsType[*os.LinkError](err); ok {
		return true
	}
	_, ok := errors.AsType[*os.SyscallError](err)
	return ok
}

func cancelledRPCError() *remote.RPCError {
	return &remote.RPCError{Code: "cancelled", Message: "request cancelled"}
}

func sanitizeOrFallback(raw, fallback string) string {
	if cleaned := sanitizeDiagnosticLine(raw, 512); cleaned != "" {
		return cleaned
	}
	return fallback
}

func encodeDisplayCommand(argv []string) json.RawMessage {
	display := preparation.DisplayCommand(argv)
	if display == nil {
		return json.RawMessage("null")
	}
	raw, err := json.Marshal(display)
	if err != nil {
		return json.RawMessage("null")
	}
	return json.RawMessage(raw)
}

func extractStringSlice(raw any) ([]string, bool) {
	switch items := raw.(type) {
	case []string:
		out := make([]string, len(items))
		copy(out, items)
		return out, true
	case []any:
		out := make([]string, 0, len(items))
		for _, item := range items {
			s, ok := item.(string)
			if !ok {
				return nil, false
			}
			out = append(out, s)
		}
		return out, true
	default:
		return nil, false
	}
}

func extractStringMap(raw any) map[string]string {
	out := make(map[string]string)
	switch m := raw.(type) {
	case map[string]string:
		for k, v := range m {
			out[k] = v
		}
	case map[string]any:
		for k, v := range m {
			if s, ok := v.(string); ok {
				out[k] = s
			} else if v != nil {
				out[k] = fmt.Sprint(v)
			}
		}
	}
	return out
}

func extractOptionalInt(raw any) *int {
	if raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case int:
		out := v
		return &out
	case int64:
		out := int(v)
		return &out
	case int32:
		out := int(v)
		return &out
	case json.Number:
		if strings.ContainsAny(v.String(), ".eE") {
			return nil
		}
		if n, err := v.Int64(); err == nil {
			out := int(n)
			return &out
		}
	}
	return nil
}

func firstNonEmptyString(values ...any) string {
	for _, val := range values {
		if s, ok := val.(string); ok && s != "" {
			return s
		}
	}
	return ""
}
