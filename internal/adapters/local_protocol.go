package adapters

import (
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engine"
)

// LocalVersionPaths maps each local engine family to its version/status discovery endpoint.
var LocalVersionPaths = map[string]string{
	"llama-cpp":  "/props",
	"mlx-lm":     "/version",
	"vllm":       "/version",
	"omlx":       "/api/status",
	"polystrata": "/v1/status",
	"strata":     "/v1/status",
}

var (
	llamaBuildRe  = regexp.MustCompile(`^b[0-9]{1,12}-(?:[a-fA-F0-9]{7,40}|unknown)$`)
	semverRe      = regexp.MustCompile(`^[0-9][A-Za-z0-9.+_-]{0,127}$`)
	omlxVerRe     = regexp.MustCompile(`^v?[0-9][A-Za-z0-9.+_-]{0,127}$`)
	strataVerRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.+_/\- ]{0,127}$`)
	winAbsDriveRe = regexp.MustCompile(`^[A-Za-z]:[\\/]`)
)

// IsStrataFamily reports whether family declares a Strata-style runtime-config
// server contract via its registered engine driver.
func IsStrataFamily(family string) bool {
	if caps, ok := engine.CapabilitiesOf(family); ok {
		return caps.RequiresRuntimeConfig
	}
	return family == "polystrata" || family == "strata"
}

func usesReasoningEffort(family string) bool {
	if proto, ok := engine.ProtocolOf(family); ok {
		return proto.Reasoning == engine.ReasoningStyleReasoningEffort
	}
	return IsStrataFamily(family)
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
			id, idOK := a["id"].(string)
			if !idOK || strings.TrimSpace(id) == "" || a["alias_of"] != servedModel {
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

// SanitizePolystrataStatus validates and keeps only typed queue-admission fields from /status.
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

// SanitizeOMLXStatus validates and keeps only typed status/queue fields from oMLX /api/status.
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
	out := map[string]any{
		"status":           "ok",
		"active_requests":  active,
		"waiting_requests": waiting,
		"models_loading":   loading,
	}
	if rawVer, hasVer := payload["version"]; hasVer {
		ver, vOK := rawVer.(string)
		if !vOK || strings.TrimSpace(ver) == "" {
			return nil, &FitTransportError{Reason: "omlx_status_invalid"}
		}
		out["version"] = strings.TrimSpace(ver)
	}
	return out, nil
}

// ValidateOMLXModelsStatus validates oMLX /v1/models/status exposes the single expected model id and path.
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
	if !resolveLocal || !sameResolvedLocalPath(modelPath, expectedModelPath) {
		return &FitTransportError{Reason: "served_model_unverified"}
	}
	return nil
}

func parsePureAbsPath(raw string) (string, bool, bool) {
	if raw == "" {
		return "", false, false
	}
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
		drive := strings.ToLower(norm[:2])
		tail := strings.TrimRight(norm[2:], `\`)
		if tail == "" {
			tail = `\`
		}
		return drive + strings.ToLower(tail), true, true
	}
	return "", false, false
}

func sameResolvedLocalPath(a, b string) bool {
	if !filepath.IsAbs(a) || !filepath.IsAbs(b) {
		return false
	}
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	if errA != nil || errB != nil {
		return false
	}
	return filepath.Clean(ra) == filepath.Clean(rb)
}

// ValidateLocalService validates the version/status/health payloads for any local engine family.
func ValidateLocalService(
	family string,
	payload, cfg, health map[string]any,
	expectedPID *int64,
) (map[string]any, error) {
	eng, _ := asMap(cfg["engine"])
	cond, _ := asMap(cfg["conditions"])
	served := stringVal(eng["served_model"])
	expectedCtx, _ := asStrictInt64(cond["context_size"])
	if IsStrataFamily(family) {
		return validateStrataService(family, payload, served, expectedCtx, health)
	}
	if family == "omlx" {
		return validateOMLXService(payload, served, health, expectedPID)
	}
	if family == "llama-cpp" {
		ver, ok := payload["build_info"].(string)
		if !ok || !llamaBuildRe.MatchString(ver) {
			return nil, &FitTransportError{Reason: "engine_version_unverified"}
		}
		return map[string]any{"engine": family, "version": ver, "served_model": served, "version_source": "/props"}, nil
	}
	if family == "mlx-lm" {
		// MLX /version contract (protocol.py:209-221): verify protocol, synthetic=false,
		// max_model_len==context_size, and semver on version only (no source hashes).
		ml, mlOK := asStrictInt64(payload["max_model_len"])
		if payload["local_engine_protocol"] != "mlx-lm-formal.v1" ||
			payload["synthetic"] != false ||
			!mlOK || ml != expectedCtx {
			return nil, &FitTransportError{Reason: "mlx_service_protocol_unverified"}
		}
	}
	ver, ok := payload["version"].(string)
	if !ok || !semverRe.MatchString(ver) {
		return nil, &FitTransportError{Reason: "engine_version_unverified"}
	}
	return map[string]any{
		"engine":         family,
		"version":        ver,
		"served_model":   served,
		"version_source": LocalVersionPaths[family],
	}, nil
}

func validateStrataService(
	family string,
	payload map[string]any,
	served string,
	expectedCtx int64,
	health map[string]any,
) (map[string]any, error) {
	if health == nil || health["service"] != "strata" {
		return nil, &FitTransportError{Reason: "polystrata_service_unverified"}
	}
	if health["loaded"] != true {
		return nil, &FitTransportError{Reason: "polystrata_model_not_loaded"}
	}
	if hm, has := health["model"]; has && hm != served {
		return nil, &FitTransportError{Reason: "served_model_unverified"}
	}
	if hc, has := health["max_context"]; has && hc != nil {
		if n, ok := asStrictInt64(hc); !ok || n != expectedCtx {
			return nil, &FitTransportError{Reason: "polystrata_context_mismatch"}
		}
	}
	if payload["service"] != "strata" {
		return nil, &FitTransportError{Reason: "polystrata_service_unverified"}
	}
	if loaded, has := payload["loaded"]; has && loaded != true {
		return nil, &FitTransportError{Reason: "polystrata_model_not_loaded"}
	}
	if payload["model"] != served {
		return nil, &FitTransportError{Reason: "served_model_unverified"}
	}
	reportedCtx, ctxOK := strataContext(payload)
	if !ctxOK || reportedCtx != expectedCtx {
		return nil, &FitTransportError{Reason: "polystrata_context_mismatch"}
	}
	ver, verOK := payload["engine"].(string)
	if !verOK || !strataVerRe.MatchString(strings.TrimSpace(ver)) {
		return nil, &FitTransportError{Reason: "engine_version_unverified"}
	}
	return map[string]any{
		"engine":         family,
		"version":        strings.TrimSpace(ver),
		"served_model":   served,
		"max_context":    reportedCtx,
		"version_source": LocalVersionPaths[family],
	}, nil
}

func strataContext(payload map[string]any) (int64, bool) {
	ctxMap, _ := asMap(payload["context"])
	for _, c := range []any{payload["max_context"], payload["cache_max_tokens"], ctxMap["max_positions"], ctxMap["native"]} {
		if n, ok := asPosInt(c); ok {
			return n, true
		}
	}
	return 0, false
}

func validateOMLXService(
	payload map[string]any,
	served string,
	health map[string]any,
	expectedPID *int64,
) (map[string]any, error) {
	if health == nil || health["status"] != "healthy" {
		return nil, &FitTransportError{Reason: "omlx_service_unverified"}
	}
	if expectedPID != nil {
		pid, ok := asStrictInt64(health["pid"])
		if !ok || pid != *expectedPID {
			return nil, &FitTransportError{Reason: "omlx_service_unverified"}
		}
	}
	if payload["status"] != "ok" {
		return nil, &FitTransportError{Reason: "omlx_service_unverified"}
	}
	ver, ok := payload["version"].(string)
	if !ok || !omlxVerRe.MatchString(strings.TrimSpace(ver)) {
		return nil, &FitTransportError{Reason: "engine_version_unverified"}
	}
	return map[string]any{
		"engine":         "omlx",
		"version":        strings.TrimSpace(ver),
		"served_model":   served,
		"version_source": LocalVersionPaths["omlx"],
	}, nil
}
