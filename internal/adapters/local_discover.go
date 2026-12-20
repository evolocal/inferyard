package adapters

import (
	"context"
	"errors"
	"sync"
	"time"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/engine"
	"inferyard/internal/evidence"
)

func recordLocalBody(path string, record map[string]any, matrix map[string]any) (string, error) {
	matrix[path] = record
	if record["available"] != true {
		return "", &evidence.PreflightError{Code: "local_engine_observation_unavailable"}
	}
	return stringVal(record["body"]), nil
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

func (a *LocalEngineAdapter) polystrataStatus(ctx context.Context, deadline time.Time, store map[string]any) (map[string]any, error) {
	record := a.InspectEndpoint(ctx, "/status", deadline)
	if record["available"] != true {
		copied := deepCopyMap(record)
		copied["body"] = nil
		store["/status"] = copied
		return nil, &evidence.PreflightError{Code: "local_engine_observation_unavailable"}
	}
	observed, err := SanitizePolystrataStatus(stringVal(record["body"]))
	if err != nil {
		copied := deepCopyMap(record)
		copied["available"] = nil
		copied["missing_reason"] = "polystrata_status_invalid"
		copied["body"] = nil
		store["/status"] = copied
		return nil, err
	}
	encoded, _ := canonicaljson.MarshalDisplay(observed)
	copied := deepCopyMap(record)
	copied["body"] = encoded
	store["/status"] = copied
	return observed, nil
}

func (a *LocalEngineAdapter) recordOMLXStatus(record map[string]any, store map[string]any) (map[string]any, error) {
	if record["available"] != true {
		copied := deepCopyMap(record)
		copied["body"] = nil
		store["/api/status"] = copied
		return nil, &evidence.PreflightError{Code: "local_engine_observation_unavailable"}
	}
	observed, err := SanitizeOMLXStatus(stringVal(record["body"]))
	if err != nil {
		copied := deepCopyMap(record)
		copied["available"] = nil
		copied["missing_reason"] = "omlx_status_invalid"
		copied["body"] = nil
		store["/api/status"] = copied
		return nil, err
	}
	encoded, _ := canonicaljson.MarshalDisplay(observed)
	copied := deepCopyMap(record)
	copied["body"] = encoded
	store["/api/status"] = copied
	return observed, nil
}

func (a *LocalEngineAdapter) discoverOMLX(
	ctx context.Context,
	cfg map[string]any,
	deadline time.Time,
	matrix map[string]any,
	expectedPID int64,
) (map[string]any, error) {
	eng, _ := asMap(cfg["engine"])
	modelCfg, _ := asMap(cfg["model"])
	served := stringVal(eng["served_model"])
	recs := a.inspectParallel(ctx, []string{"/v1/models", "/health", "/api/status", "/v1/models/status"}, deadline)
	modelsBody, err := recordLocalBody("/v1/models", recs[0], matrix)
	if err != nil {
		return nil, err
	}
	if err := ValidateLocalModels(modelsBody, served, "omlx"); err != nil {
		return nil, err
	}
	msBody, err := recordLocalBody("/v1/models/status", recs[3], matrix)
	if err != nil {
		return nil, err
	}
	if err := ValidateOMLXModelsStatus(msBody, served, stringVal(modelCfg["local_path"]), true); err != nil {
		return nil, err
	}
	healthBody, err := recordLocalBody("/health", recs[1], matrix)
	if err != nil {
		return nil, err
	}
	health, err := ParseLocalJSONBody(healthBody)
	if err != nil {
		return nil, err
	}
	statusObs, err := a.recordOMLXStatus(recs[2], matrix)
	if err != nil {
		return nil, err
	}
	props, err := ValidateLocalService("omlx", statusObs, cfg, health, &expectedPID)
	if err != nil {
		return nil, err
	}
	if _, err := ValidateLocalQueue("omlx", served, nil, statusObs); err != nil {
		return nil, err
	}
	return props, nil
}

func (a *LocalEngineAdapter) discoverStrata(
	ctx context.Context,
	cfg map[string]any,
	deadline time.Time,
	matrix map[string]any,
) (map[string]any, error) {
	eng, _ := asMap(cfg["engine"])
	family, served := stringVal(eng["family"]), stringVal(eng["served_model"])
	verPath := LocalVersionPaths[family]
	recs := a.inspectParallel(ctx, []string{"/v1/models", "/health", verPath, "/metrics/prometheus"}, deadline)
	modelsBody, err := recordLocalBody("/v1/models", recs[0], matrix)
	if err != nil {
		return nil, err
	}
	if err := ValidateLocalModels(modelsBody, served, family); err != nil {
		return nil, err
	}
	healthBody, err := recordLocalBody("/health", recs[1], matrix)
	if err != nil {
		return nil, err
	}
	health, err := ParseLocalJSONBody(healthBody)
	if err != nil {
		return nil, err
	}
	verBody, err := recordLocalBody(verPath, recs[2], matrix)
	if err != nil {
		return nil, err
	}
	verPayload, err := ParseLocalJSONBody(verBody)
	if err != nil {
		return nil, err
	}
	props, err := ValidateLocalService(family, verPayload, cfg, health, nil)
	if err != nil {
		return nil, err
	}
	matrix["/metrics/prometheus"] = recs[3]
	if recs[3]["available"] != true {
		statusObs, err := a.polystrataStatus(ctx, deadline, matrix)
		if err != nil {
			return nil, err
		}
		if _, err := ValidateLocalQueue(family, served, nil, statusObs); err != nil {
			return nil, err
		}
	}
	return props, nil
}

func (a *LocalEngineAdapter) discoverStandard(
	ctx context.Context,
	cfg map[string]any,
	deadline time.Time,
	matrix map[string]any,
) (map[string]any, error) {
	eng, _ := asMap(cfg["engine"])
	family, served := stringVal(eng["family"]), stringVal(eng["served_model"])
	verPath := LocalVersionPaths[family]
	recs := a.inspectParallel(ctx, []string{"/v1/models", verPath, "/metrics"}, deadline)
	modelsBody, err := recordLocalBody("/v1/models", recs[0], matrix)
	if err != nil {
		return nil, err
	}
	if err := ValidateLocalModels(modelsBody, served, family); err != nil {
		return nil, err
	}
	verBody, err := recordLocalBody(verPath, recs[1], matrix)
	if err != nil {
		return nil, err
	}
	verPayload, err := ParseLocalJSONBody(verBody)
	if err != nil {
		return nil, err
	}
	props, err := ValidateLocalService(family, verPayload, cfg, nil, nil)
	if err != nil {
		return nil, err
	}
	if _, err := recordLocalBody("/metrics", recs[2], matrix); err != nil {
		return nil, err
	}
	return props, nil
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
	if proto, ok := engine.ProtocolOf(family); ok {
		a.timingDefinition = proto.TimingContract
	} else {
		switch family {
		case "llama-cpp":
			a.timingDefinition = timing.ServerDefinition
		case "polystrata", "strata":
			a.timingDefinition = timing.StrataDefinition
		case "omlx":
			a.timingDefinition = timing.OMLXDefinition
		default:
			a.timingDefinition = ""
		}
	}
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
	case family == "omlx":
		pid, _ := asStrictInt64(boundSvc["pid"])
		props, err = a.discoverOMLX(ctx, cfg, deadline, matrix, pid)
	case IsStrataFamily(family):
		props, err = a.discoverStrata(ctx, cfg, deadline, matrix)
	default:
		props, err = a.discoverStandard(ctx, cfg, deadline, matrix)
	}
	if err != nil {
		return nil, wrapDiscoveryErr(err)
	}
	if _, err := verifyStep(ctx, deadline); err != nil {
		return nil, wrapDiscoveryErr(err)
	}
	a.capabilityEvidence = map[string]any{
		"definition":       evidence.LocalObservationDefinition,
		"mode":             "native",
		"engine":           LocalOpenAIAdapterID,
		"family":           family,
		"generation":       "/v1/chat/completions",
		"endpoints":        matrix,
		"request_id_scope": "client_only",
		"native_cancel": map[string]any{
			"value":          nil,
			"missing_reason": "request_cancel_endpoint_not_discovered",
		},
		"process_evidence": "bound_local_process_and_assets_not_engine_drain",
	}
	a.properties = props
	return a.capabilityEvidence, nil
}

func wrapDiscoveryErr(err error) error {
	var fitErr *FitTransportError
	if errors.As(err, &fitErr) || errors.Is(err, context.DeadlineExceeded) {
		return &evidence.PreflightError{Code: "local_engine_discovery_failed:" + err.Error()}
	}
	return err
}
