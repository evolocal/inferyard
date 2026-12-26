package adapters

import (
	"math"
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
	llamaBuildRe  = regexp.MustCompile(`^b[0-9]{1,12}-(?:[a-fA-F0-9]{7,40}|unknown)$`)
	semverRe      = regexp.MustCompile(`^[0-9][A-Za-z0-9.+_-]{0,127}$`)
	omlxVerRe     = regexp.MustCompile(`^v?[0-9][A-Za-z0-9.+_-]{0,127}$`)
	strataVerRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.+_/\- ]{0,127}$`)
	winAbsDriveRe = regexp.MustCompile(`^[A-Za-z]:[\\/]`)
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

// ValidateLocalModels validates /v1/models against servedModel (allowing alias_of entries for Strata
// and OpenAI root alias entries for /status protocol engines).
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
		return validateLocalModelsWithAliasKey(items, servedModel, "alias_of")
	}
	if proto, ok := engine.ProtocolOf(family); ok && proto.VersionPath == "/status" {
		return validateLocalModelsWithAliasKey(items, servedModel, "root")
	}
	if len(items) != 1 || items[0]["id"] != servedModel {
		return &FitTransportError{Reason: "served_model_unverified"}
	}
	return nil
}

func validateLocalModelsWithAliasKey(items []map[string]any, servedModel, aliasKey string) error {
	var primary, aliases []map[string]any
	for _, item := range items {
		if _, hasAlias := item[aliasKey]; hasAlias {
			aliases = append(aliases, item)
		} else {
			primary = append(primary, item)
		}
	}
	if len(primary) != 1 || primary[0]["id"] != servedModel {
		return &FitTransportError{Reason: "served_model_unverified"}
	}
	for _, a := range aliases {
		if id, ok := a["id"].(string); !ok || strings.TrimSpace(id) == "" || a[aliasKey] != servedModel {
			return &FitTransportError{Reason: "served_model_unverified"}
		}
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

func SanitizeStatusQueueSnapshot(rawBody string) (map[string]any, error) {
	payload, err := ParseLocalJSONBody(rawBody)
	if err != nil {
		return nil, err
	}
	ready, rOK := payload["ready"].(bool)
	frontend, fOK := asMap(payload["frontend"])
	scheduler, sOK := asMap(payload["scheduler"])
	if !rOK || !fOK || !sOK {
		return nil, &FitTransportError{Reason: "local_status_invalid"}
	}
	active, aOK := asNonNegInt(frontend["active"])
	waiting, wOK := asNonNegInt(frontend["waiting"])
	queued, qOK := asNonNegInt(scheduler["queued"])
	prefilling, pOK := asNonNegInt(scheduler["prefilling"])
	decoding, dOK := asNonNegInt(scheduler["decoding"])
	if !aOK || !wOK || !qOK || !pOK || !dOK {
		return nil, &FitTransportError{Reason: "local_status_invalid"}
	}
	return map[string]any{
		"ready": ready,
		"frontend": map[string]any{
			"active":  active,
			"waiting": waiting,
		},
		"scheduler": map[string]any{
			"queued":     queued,
			"prefilling": prefilling,
			"decoding":   decoding,
		},
	}, nil
}

func resolveStatusServiceVersion(payload, cfg map[string]any) string {
	for _, cand := range []any{
		payload["version"],
		func() any {
			if c, ok := asMap(payload["config"]); ok {
				if e, ok := asMap(c["engine"]); ok {
					return e["version"]
				}
			}
			return nil
		}(),
		func() any {
			if e, ok := asMap(cfg["engine"]); ok {
				return e["version"]
			}
			return nil
		}(),
	} {
		if s, ok := cand.(string); ok {
			trimmed := strings.TrimSpace(s)
			if trimmed != "" && (omlxVerRe.MatchString(trimmed) || strataVerRe.MatchString(trimmed)) {
				return trimmed
			}
		}
	}
	if sv, exists := payload["schema_version"]; exists && sv != nil {
		if n, ok := asPosInt(sv); ok {
			return "status-v" + strconv.FormatInt(n, 10)
		}
		if s, ok := sv.(string); ok {
			if trimmed := strings.TrimPrefix(strings.TrimSpace(s), "v"); trimmed != "" && strataVerRe.MatchString(trimmed) {
				return "status-v" + trimmed
			}
		}
	}
	return ""
}

func isPromMetricStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_' || b == ':'
}

func isPromMetricChar(b byte) bool {
	return isPromMetricStart(b) || (b >= '0' && b <= '9')
}

func isPromLabelStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isPromLabelChar(b byte) bool {
	return isPromLabelStart(b) || (b >= '0' && b <= '9')
}

// parsePromSampleLine parses a trimmed Prometheus exposition sample line with
// quote-aware label scanning so '}' inside quoted label values is preserved.
func parsePromSampleLine(s string) (metricName, rawVal string, ok bool) {
	if len(s) == 0 || !isPromMetricStart(s[0]) {
		return "", "", false
	}
	i := 1
	for i < len(s) && isPromMetricChar(s[i]) {
		i++
	}
	metricName = s[:i]
	if i >= len(s) {
		return metricName, "", false
	}
	wsBeforeBrace := i
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	if i < len(s) && s[i] == '{' {
		i++
		for {
			for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
				i++
			}
			if i >= len(s) {
				return metricName, "", false
			}
			if s[i] == '}' {
				i++
				break
			}
			if !isPromLabelStart(s[i]) {
				return metricName, "", false
			}
			i++
			for i < len(s) && isPromLabelChar(s[i]) {
				i++
			}
			for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
				i++
			}
			if i >= len(s) || s[i] != '=' {
				return metricName, "", false
			}
			i++
			for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
				i++
			}
			if i >= len(s) || s[i] != '"' {
				return metricName, "", false
			}
			i++
			closed := false
			for i < len(s) {
				if s[i] == '\\' {
					if i+1 >= len(s) {
						return metricName, "", false
					}
					i += 2
					continue
				}
				if s[i] == '"' {
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return metricName, "", false
			}
			for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
				i++
			}
			if i >= len(s) {
				return metricName, "", false
			}
			if s[i] == ',' {
				i++
				continue
			}
			if s[i] == '}' {
				i++
				break
			}
			return metricName, "", false
		}
	} else {
		i = wsBeforeBrace
	}
	if i >= len(s) || (s[i] != ' ' && s[i] != '\t') {
		return metricName, "", false
	}
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	valStart := i
	for i < len(s) && s[i] != ' ' && s[i] != '\t' {
		i++
	}
	if i == valStart {
		return metricName, "", false
	}
	rawVal = s[valStart:i]
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	if i < len(s) {
		tsStart := i
		for i < len(s) && s[i] != ' ' && s[i] != '\t' {
			i++
		}
		ts, err := strconv.ParseFloat(s[tsStart:i], 64)
		if err != nil || math.IsNaN(ts) || math.IsInf(ts, 0) {
			return metricName, "", false
		}
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i < len(s) {
			return metricName, "", false
		}
	}
	return metricName, rawVal, true
}

func checkLoadedGaugeMetric(rawMetrics, gaugeName string) (present, loaded, valid bool) {
	valid = true
	loaded = true
	if gaugeName == "" {
		return false, true, true
	}
	for _, line := range strings.Split(rawMetrics, "\n") {
		s := strings.TrimSpace(line)
		if s == "" || s[0] == '#' {
			continue
		}
		name, rawVal, ok := parsePromSampleLine(s)
		if name != gaugeName {
			continue
		}
		if !ok {
			return true, false, false
		}
		v, err := strconv.ParseFloat(rawVal, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return true, false, false
		}
		present = true
		if v != 1.0 {
			loaded = false
		}
	}
	return present, loaded, valid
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
	case proto.VersionPath == "/status":
		if payload["ready"] != true {
			return nil, &FitTransportError{Reason: "local_service_not_ready"}
		}
		if expectedPID != nil {
			inst, _ := asMap(payload["instance"])
			if pid, ok := asStrictInt64(inst["pid"]); !ok || pid != *expectedPID {
				return nil, &FitTransportError{Reason: "local_service_unverified"}
			}
		}
		var reportedCtx int64
		if capsMap, ok := asMap(payload["capabilities"]); ok {
			if rawCtx, exists := capsMap["max_context_tokens"]; exists && rawCtx != nil {
				n, ok := asPosInt(rawCtx)
				if !ok || (expectedCtx > 0 && n != expectedCtx) {
					return nil, &FitTransportError{Reason: "local_service_context_mismatch"}
				}
				reportedCtx = n
			}
		}
		ver := resolveStatusServiceVersion(payload, cfg)
		if ver == "" {
			return nil, &FitTransportError{Reason: "engine_version_unverified"}
		}
		out := map[string]any{"engine": family, "version": ver, "served_model": served, "version_source": verPath}
		if reportedCtx > 0 {
			out["max_context"] = reportedCtx
		}
		return out, nil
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
	if rawMetrics != nil {
		if proto.Queue.LoadedGaugeName != "" {
			present, loaded, valid := checkLoadedGaugeMetric(*rawMetrics, proto.Queue.LoadedGaugeName)
			if !valid {
				return nil, &FitTransportError{Reason: "invalid_metrics_value"}
			}
			if present && !loaded {
				if IsStrataFamily(family) {
					return nil, &FitTransportError{Reason: "polystrata_model_not_loaded"}
				}
				return nil, &FitTransportError{Reason: "local_service_not_ready"}
			}
		}
		return parseIdleMetrics(family, *rawMetrics)
	}
	if IsStrataFamily(family) {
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
	if proto.Queue.StatusFallback == "/status" && observation != nil {
		if observation["ready"] != true {
			return nil, &FitTransportError{Reason: "local_service_not_ready"}
		}
		frontend, fOK := asMap(observation["frontend"])
		scheduler, sOK := asMap(observation["scheduler"])
		if !fOK || !sOK {
			return nil, &FitTransportError{Reason: "local_status_invalid"}
		}
		active, aOK := asNonNegInt(frontend["active"])
		waiting, wOK := asNonNegInt(frontend["waiting"])
		queued, qOK := asNonNegInt(scheduler["queued"])
		prefilling, pOK := asNonNegInt(scheduler["prefilling"])
		decoding, dOK := asNonNegInt(scheduler["decoding"])
		if !aOK || !wOK || !qOK || !pOK || !dOK {
			return nil, &FitTransportError{Reason: "local_status_invalid"}
		}
		idle := active == 0 && waiting == 0 && queued == 0 && prefilling == 0 && decoding == 0
		return map[string]any{
			"idle":                 idle,
			"frontend_active":      active,
			"frontend_waiting":     waiting,
			"scheduler_queued":     queued,
			"scheduler_prefilling": prefilling,
			"scheduler_decoding":   decoding,
		}, nil
	}
	return nil, &FitTransportError{Reason: "missing_idle_metrics"}
}

func parseIdleMetrics(family, text string) (map[string]any, error) {
	parsed, err := evidence.ParseLocalIdleMetrics(family, text)
	if err != nil {
		return nil, &FitTransportError{Reason: "invalid_idle_metrics"}
	}
	return parsed, nil
}
