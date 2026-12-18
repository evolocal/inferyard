package remotenode

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"

	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core/proctree"
	"inferyard/studio/internal/remote"
)

func resolveRerunEndpointAndBinding(
	ctx context.Context,
	jobDir, fromRun string,
	epOverride *jobServiceEndpoint,
	bindingPath string,
	services map[string]ServiceRecord,
) (*jobServiceEndpoint, string, *remote.RPCError) {
	ep := epOverride
	if ep == nil || ep.ServerPID == nil {
		ep = defaultRunningJobEndpoint(services)
		if ep == nil || ep.ServerPID == nil {
			return nil, "", &remote.RPCError{
				Code:    "invalid_params",
				Message: "running service is required for remote rerun",
			}
		}
	}
	if bindingPath == "" {
		bound, err := prepareRerunBinding(ctx, jobDir, fromRun, *ep)
		if err != nil {
			return nil, "", mapJobPrepareError(ctx, err)
		}
		bindingPath = bound
	}
	return ep, bindingPath, nil
}

func applyJobEndpointAndOutput(cfg map[string]any, epOverride *jobServiceEndpoint, outputRoot string) *remote.RPCError {
	if rawEP, ok := cfg["endpoint"].(map[string]any); ok {
		if epOverride != nil {
			rawEP["url"] = epOverride.URL
			if epOverride.ServerPID != nil {
				rawEP["server_pid"] = int64(*epOverride.ServerPID)
			}
			if epOverride.ProcessStartTicks != nil {
				rawEP["process_start_ticks"] = *epOverride.ProcessStartTicks
			}
		} else if rpcErr := validateJobLoopbackURL(stringField(rawEP, "url")); rpcErr != nil {
			return rpcErr
		}
	}
	outMap, _ := cfg["output"].(map[string]any)
	if outMap == nil {
		outMap = map[string]any{}
		cfg["output"] = outMap
	}
	outMap["root"] = outputRoot
	return nil
}

func validateJobLoopbackURL(rawURL string) *remote.RPCError {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Scheme != "http" || parsed.Hostname() != "127.0.0.1" {
		return &remote.RPCError{
			Code:    "invalid_params",
			Message: "remote jobs require a loopback endpoint",
		}
	}
	return nil
}

func validateJobFrozenPlan(planPath string, expected *jobServiceEndpoint) *remote.RPCError {
	frozen, err := config.ReadFrozenPlan(planPath)
	if err != nil {
		return mapJobPrepareError(context.Background(), err)
	}
	for _, loaded := range frozen.Workloads {
		ep, _ := loaded.Config["endpoint"].(map[string]any)
		rawURL := stringField(ep, "url")
		if rpcErr := validateJobLoopbackURL(rawURL); rpcErr != nil {
			return rpcErr
		}
		if expected == nil {
			continue
		}
		if rawURL != expected.URL || !endpointPIDMatches(ep["server_pid"], expected.ServerPID) {
			return &remote.RPCError{
				Code:    "invalid_params",
				Message: "frozen plan endpoint does not match expected service binding",
			}
		}
	}
	return nil
}

func endpointPIDMatches(raw any, expected *int) bool {
	actual := extractOptionalInt(raw)
	if actual == nil && expected == nil {
		return true
	}
	if actual == nil || expected == nil {
		return false
	}
	return *actual == *expected
}

func liveServiceRecordsMap(stateDir string) map[string]ServiceRecord {
	return liveServiceRecordsMapWithRef(nil, stateDir)
}

func liveServiceRecordsMapWithRef(ref *agentDBRef, stateDir string) map[string]ServiceRecord {
	store := NewReceiptStore(ReceiptStoreOptions{StateDir: stateDir, Ops: proctree.Ops{}, DBRef: ref})
	records := store.ListServices()
	out := make(map[string]ServiceRecord, len(records))
	for _, rec := range records {
		if rec.ServiceID != "" {
			out[rec.ServiceID] = rec
		}
	}
	return out
}

func resolveJobServiceEndpoint(services map[string]ServiceRecord, serviceID string) (*jobServiceEndpoint, *remote.RPCError) {
	rec, ok := services[serviceID]
	if !ok {
		return nil, &remote.RPCError{Code: "invalid_params", Message: "unknown service_id"}
	}
	if rec.Status != "running" {
		return nil, &remote.RPCError{Code: "invalid_params", Message: "service_not_running"}
	}
	pid := int(rec.PID)
	ticks := rec.StartTicks
	return &jobServiceEndpoint{
		URL:               fmt.Sprintf("http://127.0.0.1:%d", rec.Port),
		ServerPID:         &pid,
		ProcessStartTicks: &ticks,
		ServedModel:       rec.ServedModel,
	}, nil
}

func resolveJobEndpointOverride(services map[string]ServiceRecord, params map[string]any) (*jobServiceEndpoint, *remote.RPCError) {
	if sid := firstNonEmptyString(params["service_id"]); sid != "" {
		return resolveJobServiceEndpoint(services, sid)
	}
	if rawURL, exists := params["endpoint_url"]; exists && rawURL != nil {
		urlStr := fmt.Sprint(rawURL)
		if rpcErr := validateJobLoopbackURL(urlStr); rpcErr != nil {
			return nil, rpcErr
		}
		return &jobServiceEndpoint{
			URL:       urlStr,
			ServerPID: extractOptionalInt(params["server_pid"]),
		}, nil
	}
	return nil, nil
}

func defaultRunningJobEndpoint(services map[string]ServiceRecord) *jobServiceEndpoint {
	ids := make([]string, 0, len(services))
	for sid := range services {
		ids = append(ids, sid)
	}
	slices.Sort(ids)
	for _, sid := range ids {
		if services[sid].Status == "running" {
			if ep, rpcErr := resolveJobServiceEndpoint(services, sid); rpcErr == nil {
				return ep
			}
		}
	}
	return nil
}

func coerceAnyList(raw any) ([]any, bool) {
	switch list := raw.(type) {
	case []any:
		return list, true
	case []string:
		out := make([]any, len(list))
		for i, s := range list {
			out[i] = s
		}
		return out, true
	default:
		return nil, false
	}
}

func mapJobPrepareError(ctx context.Context, err error) *remote.RPCError {
	if (ctx != nil && ctx.Err() != nil) || errors.Is(err, context.Canceled) {
		return cancelledRPCError()
	}
	if prep, ok := errors.AsType[*provisioning.PreparationError](err); ok {
		return mapPrepRPCError(prep)
	}
	if _, ok := errors.AsType[*evidence.ContractError](err); ok {
		return &remote.RPCError{Code: "invalid_params", Message: sanitizeOrFallback(err.Error(), "invalid RPC parameters")}
	}
	if _, ok := errors.AsType[*bundles.ContractError](err); ok {
		return &remote.RPCError{Code: "invalid_params", Message: sanitizeOrFallback(err.Error(), "invalid RPC parameters")}
	}
	return &remote.RPCError{
		Code:    "operation_failed",
		Message: sanitizeOrFallback(err.Error(), "operation_failed"),
	}
}
