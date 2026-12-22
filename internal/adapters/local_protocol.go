package adapters

import (
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engine"
	"inferyard/internal/evidence"
)

var (
	llamaBuildRe   = regexp.MustCompile(`^b[0-9]{1,12}-(?:[a-fA-F0-9]{7,40}|unknown)$`)
	semverRe       = regexp.MustCompile(`^[0-9][A-Za-z0-9.+_-]{0,127}$`)
	omlxVerRe      = regexp.MustCompile(`^v?[0-9][A-Za-z0-9.+_-]{0,127}$`)
	strataVerRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.+_/\- ]{0,127}$`)
	winAbsDriveRe  = regexp.MustCompile(`^[A-Za-z]:[\\/]`)
	strataLoadedRe = regexp.MustCompile(`^strata:model_loaded(?:\{[^}]*\})?\s+(\S+)(?:\s+\S+)?$`)
)

// IsStrataFamily reports whether family declares a Strata-style runtime-config server contract.
func IsStrataFamily(family string) bool {
	caps, ok := engine.CapabilitiesOf(family)
	return ok && caps.RequiresRuntimeConfig
}

func localVersionPath(family string) string {
	if proto, ok := engine.ProtocolOf(family); ok {
		return proto.VersionPath
	}
	return ""
}

// ParseLocalJSONBody parses strict UTF-8 JSON object text and rejects any object with an "error" key.
func ParseLocalJSONBody(text string) (map[string]any, error) {
	if !utf8.ValidString(text) {
		return nil, &FitTransportError{Reason: "invalid_json"}
	}
	parsed, err := canonicaljson.ParseStrict([]byte(text))
	if err != nil {
		return nil, &FitTransportError{Reason: "invalid_json"}
	}
	obj, ok := asMap(parsed)
	if !ok {
		return nil, &FitTransportError{Reason: "invalid_json_object"}
	}
	if _, hasErr := obj["error"]; hasErr {
		return nil, &FitTransportError{Reason: "service_error"}
	}
	return obj, nil
}

// ValidateLocalModels validates /v1/models against servedModel (allowing alias_of entries for Strata).
func ValidateLocalModels(raw, servedModel, family string) error {
	body, err := ParseLocalJSONBody(raw)
	if err != nil {
		return err
	}
	listing, ok := asSlice(body["data"])
	if !ok || len(listing) == 0 {
		return &FitTransportError{Reason: "served_model_unverified"}
	}
	items := make([]map[string]any, len(listing))
	for i, item := range listing {
		m, mOK := asMap(item)
		if !mOK {
			return &FitTransportError{Reason: "served_model_unverified"}
		}
		items[i] = m
	}
	if IsStrataFamily(family) {
		var primary, aliases []map[string]any
		for _, item := range items {
			if _, hasAlias := item["alias_of"]; hasAlias {
				aliases = append(aliases, item)
			} else {
				primary = append(primary, item)
			}
		}
		if len(primary) != 1 || primary[0]["id"] != servedModel {
			return &FitTransportError{Reason: "served_model_unverified"}
		}
		for _, a := range aliases {
			if id, ok := a["id"].(string); !ok || strings.TrimSpace(id) == "" || a["alias_of"] != servedModel {
				return &FitTransportError{Reason: "served_model_unverified"}
			}
		}
		return nil
	}
	if len(items) != 1 || items[0]["id"] != servedModel {
		return &FitTransportError{Reason: "served_model_unverified"}
	}
	return nil
}

func SanitizePolystrataStatus(rawBody string) (map[string]any, error) {
	payload, err := ParseLocalJSONBody(rawBody)
	if err != nil {
		return nil, err
	}
	busy, bOK := payload["busy"].(bool)
	queued, qOK := asNonNegInt(payload["queued"])
	if !bOK || !qOK {
		return nil, &FitTransportError{Reason: "polystrata_status_invalid"}
	}
	out := map[string]any{"busy": busy, "queued": queued}
	if loadedRaw, hasLoaded := payload["loaded"]; hasLoaded {
		loaded, lOK := loadedRaw.(bool)
		if !lOK {
			return nil, &FitTransportError{Reason: "polystrata_status_invalid"}
		}
		out["loaded"] = loaded
	}
	return out, nil
}

func SanitizeOMLXStatus(rawBody string) (map[string]any, error) {
	payload, err := ParseLocalJSONBody(rawBody)
	if err != nil {
		return nil, err
	}
	active, aOK := asNonNegInt(payload["active_requests"])
	waiting, wOK := asNonNegInt(payload["waiting_requests"])
	loading, lOK := asNonNegInt(payload["models_loading"])
	if payload["status"] != "ok" || !aOK || !wOK || !lOK {
		return nil, &FitTransportError{Reason: "omlx_status_invalid"}
	}
	out := map[string]any{"status": "ok", "active_requests": active, "waiting_requests": waiting, "models_loading": loading}
	if rawVer, hasVer := payload["version"]; hasVer {
		ver, vOK := rawVer.(string)
		if !vOK || strings.TrimSpace(ver) == "" {
			return nil, &FitTransportError{Reason: "omlx_status_invalid"}
		}
		out["version"] = strings.TrimSpace(ver)
	}
	return out, nil
}

func ValidateOMLXModelsStatus(raw, servedModel, expectedModelPath string, resolveLocal bool) error {
	body, err := ParseLocalJSONBody(raw)
	if err != nil {
		return err
	}
	entries, ok := asSlice(body["models"])
	if !ok || len(entries) != 1 {
		return &FitTransportError{Reason: "served_model_unverified"}
	}
	entry, ok := asMap(entries[0])
	if !ok {
		return &FitTransportError{Reason: "served_model_unverified"}
	}
	modelPath, mpOK := entry["model_path"].(string)
	if entry["id"] != servedModel || !mpOK || strings.TrimSpace(modelPath) == "" {
		return &FitTransportError{Reason: "served_model_unverified"}
	}
	na, wa, okA := parsePureAbsPath(modelPath)
	nb, wb, okB := parsePureAbsPath(expectedModelPath)
	if !okA || !okB || wa != wb {
		return &FitTransportError{Reason: "served_model_unverified"}
	}
	if na == nb {
		return nil
	}
	if resolveLocal && filepath.IsAbs(modelPath) && filepath.IsAbs(expectedModelPath) {
		if ra, eA := filepath.EvalSymlinks(modelPath); eA == nil {
			if rb, eB := filepath.EvalSymlinks(expectedModelPath); eB == nil && filepath.Clean(ra) == filepath.Clean(rb) {
				return nil
			}
		}
	}
	return &FitTransportError{Reason: "served_model_unverified"}
}

func parsePureAbsPath(raw string) (string, bool, bool) {
	if strings.HasPrefix(raw, "/") {
		cleaned := path.Clean(raw)
		if cleaned != raw || strings.Contains("/"+raw+"/", "/../") {
			return "", false, false
		}
		return cleaned, false, true
	}
	if winAbsDriveRe.MatchString(raw) {
		norm := strings.ReplaceAll(raw, "/", `\`)
		for _, seg := range strings.Split(norm[2:], `\`) {
			if seg == ".." {
				return "", true, false
			}
		}
		tail := strings.TrimRight(norm[2:], `\`)
		if tail == "" {
			tail = `\`
		}
		return strings.ToLower(norm[:2] + tail), true, true
	}
	return "", false, false
}

// ValidateLocalService validates version/status/health payloads for any local engine family.
func ValidateLocalService(family string, payload, cfg, health map[string]any, expectedPID *int64) (map[string]any, error) {
	eng, _ := asMap(cfg["engine"])
	cond, _ := asMap(cfg["conditions"])
	served := stringVal(eng["served_model"])
	expectedCtx, _ := asStrictInt64(cond["context_size"])
	verPath := localVersionPath(family)
	proto, _ := engine.ProtocolOf(family)
	caps, _ := engine.CapabilitiesOf(family)
	switch {
	case caps.RequiresRuntimeConfig:
		expectedSvc := proto.Health.RequireJSONFields["service"]
		if health == nil || health["service"] != expectedSvc || payload["service"] != expectedSvc {
			return nil, &FitTransportError{Reason: "polystrata_service_unverified"}
		}
		if health["loaded"] != true || (payload["loaded"] != nil && payload["loaded"] != true) {
			return nil, &FitTransportError{Reason: "polystrata_model_not_loaded"}
		}
		if (health["model"] != nil && health["model"] != served) || payload["model"] != served {
			return nil, &FitTransportError{Reason: "served_model_unverified"}
		}
		if hc := health["max_context"]; hc != nil {
			if n, ok := asStrictInt64(hc); !ok || n != expectedCtx {
				return nil, &FitTransportError{Reason: "polystrata_context_mismatch"}
			}
		}
		ctxMap, _ := asMap(payload["context"])
		var reportedCtx int64
		var ctxOK bool
		for _, c := range []any{payload["max_context"], payload["cache_max_tokens"], ctxMap["max_positions"], ctxMap["native"]} {
			if n, ok := asPosInt(c); ok {
				reportedCtx, ctxOK = n, true
				break
			}
		}
		if !ctxOK || reportedCtx != expectedCtx {
			return nil, &FitTransportError{Reason: "polystrata_context_mismatch"}
		}
		ver, ok := payload["engine"].(string)
		if !ok || !strataVerRe.MatchString(strings.TrimSpace(ver)) {
			return nil, &FitTransportError{Reason: "engine_version_unverified"}
		}
		return map[string]any{"engine": family, "version": strings.TrimSpace(ver), "served_model": served, "max_context": reportedCtx, "version_source": verPath}, nil
	case proto.Queue.UsesJSONStatus:
		if health == nil || health["status"] != "healthy" || payload["status"] != "ok" {
			return nil, &FitTransportError{Reason: "omlx_service_unverified"}
		}
		if expectedPID != nil {
			if pid, ok := asStrictInt64(health["pid"]); !ok || pid != *expectedPID {
				return nil, &FitTransportError{Reason: "omlx_service_unverified"}
			}
		}
		ver, ok := payload["version"].(string)
		if !ok || !omlxVerRe.MatchString(strings.TrimSpace(ver)) {
			return nil, &FitTransportError{Reason: "engine_version_unverified"}
		}
		return map[string]any{"engine": family, "version": strings.TrimSpace(ver), "served_model": served, "version_source": verPath}, nil
	case proto.VersionPath == "/props":
		ver, ok := payload["build_info"].(string)
		if !ok || !llamaBuildRe.MatchString(ver) {
			return nil, &FitTransportError{Reason: "engine_version_unverified"}
		}
		return map[string]any{"engine": family, "version": ver, "served_model": served, "version_source": verPath}, nil
	default:
		if caps.SupportsFormalMode {
			ml, mlOK := asStrictInt64(payload["max_model_len"])
			if payload["local_engine_protocol"] != "mlx-lm-formal.v1" || payload["synthetic"] != false || !mlOK || ml != expectedCtx {
				return nil, &FitTransportError{Reason: "mlx_service_protocol_unverified"}
			}
		}
		ver, ok := payload["version"].(string)
		if !ok || !semverRe.MatchString(ver) {
			return nil, &FitTransportError{Reason: "engine_version_unverified"}
		}
		return map[string]any{"engine": family, "version": ver, "served_model": served, "version_source": verPath}, nil
	}
}

// ValidateLocalQueue validates a queue sample and computes idle status for any local engine family.
func ValidateLocalQueue(family, _ string, rawMetrics *string, observation map[string]any) (map[string]any, error) {
	proto, _ := engine.ProtocolOf(family)
	if proto.Queue.UsesJSONStatus {
		if rawMetrics != nil || observation == nil {
			return nil, &FitTransportError{Reason: "omlx_status_invalid"}
		}
		active, aOK := asNonNegInt(observation["active_requests"])
		waiting, wOK := asNonNegInt(observation["waiting_requests"])
		loading, lOK := asNonNegInt(observation["models_loading"])
		if observation["status"] != "ok" || !aOK || !wOK || !lOK {
			return nil, &FitTransportError{Reason: "omlx_status_invalid"}
		}
		return map[string]any{"idle": active == 0 && waiting == 0 && loading == 0, "active_requests": active, "waiting_requests": waiting, "models_loading": loading}, nil
	}
	if IsStrataFamily(family) {
		if rawMetrics != nil {
			for _, line := range strings.Split(*rawMetrics, "\n") {
				s := strings.TrimSpace(line)
				if m := strataLoadedRe.FindStringSubmatch(s); m != nil {
					v, err := strconv.ParseFloat(m[1], 64)
					if err != nil {
						return nil, &FitTransportError{Reason: "invalid_metrics_value"}
					}
					if v != 1.0 {
						return nil, &FitTransportError{Reason: "polystrata_model_not_loaded"}
					}
				}
			}
			return parseIdleMetrics(family, *rawMetrics)
		}
		if observation == nil {
			return nil, &FitTransportError{Reason: "polystrata_status_invalid"}
		}
		busy, bOK := observation["busy"].(bool)
		if !bOK {
			return nil, &FitTransportError{Reason: "polystrata_status_invalid"}
		}
		if loaded, has := observation["loaded"]; has && loaded != true {
			return nil, &FitTransportError{Reason: "polystrata_model_not_loaded"}
		}
		queued, qOK := asNonNegInt(observation["queued"])
		if !qOK {
			return nil, &FitTransportError{Reason: "polystrata_status_invalid"}
		}
		return map[string]any{"idle": !busy && queued == 0, "busy": busy, "queued": queued}, nil
	}
	if rawMetrics == nil {
		return nil, &FitTransportError{Reason: "missing_idle_metrics"}
	}
	return parseIdleMetrics(family, *rawMetrics)
}

func parseIdleMetrics(family, text string) (map[string]any, error) {
	parsed, err := evidence.ParseLocalIdleMetrics(family, text)
	if err != nil {
		return nil, &FitTransportError{Reason: "invalid_idle_metrics"}
	}
	return parsed, nil
}
