package evidence

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
)

var (
	localVersionPaths = map[string]string{
		"llama-cpp":  "/props",
		"mlx-lm":     "/version",
		"vllm":       "/version",
		"omlx":       "/api/status",
		"polystrata": "/v1/status",
		"strata":     "/v1/status",
	}
	llamaBuildRe = regexp.MustCompile(`^b[0-9]{1,12}-(?:[a-fA-F0-9]{7,40}|unknown)$`)
	semverRe     = regexp.MustCompile(`^[0-9][A-Za-z0-9.+_-]{0,127}$`)
	omlxVerRe    = regexp.MustCompile(`^v?[0-9][A-Za-z0-9.+_-]{0,127}$`)
	strataVerRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.+_/\- ]{0,127}$`)
)

func parseLocalJSONBody(text string) (map[string]any, error) {
	if !utf8.ValidString(text) {
		return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
	}
	val, err := canonicaljson.ParseStrict([]byte(text))
	if err != nil {
		return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
	}
	m, ok := asMap(val)
	if !ok {
		return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
	}
	if _, hasErr := m["error"]; hasErr {
		return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
	}
	return m, nil
}

func verifyLocalModelsBody(raw, servedModel, family string) error {
	body, err := parseLocalJSONBody(raw)
	if err != nil {
		return err
	}
	listing, ok := asSlice(body["data"])
	if !ok || len(listing) == 0 {
		return NewEvidenceError("local_engine_queue_evidence_invalid")
	}
	items := make([]map[string]any, len(listing))
	for i, rawItem := range listing {
		m, mOk := asMap(rawItem)
		if !mOk {
			return NewEvidenceError("local_engine_queue_evidence_invalid")
		}
		items[i] = m
	}
	if isEvidenceRuntimeConfigFamily(family) {
		var primary, aliases []map[string]any
		for _, item := range items {
			if _, hasAlias := item["alias_of"]; hasAlias {
				aliases = append(aliases, item)
			} else {
				primary = append(primary, item)
			}
		}
		if len(primary) != 1 || primary[0]["id"] != servedModel {
			return NewEvidenceError("local_engine_queue_evidence_invalid")
		}
		for _, a := range aliases {
			id, ok := a["id"].(string)
			if !ok || strings.TrimSpace(id) == "" || a["alias_of"] != servedModel {
				return NewEvidenceError("local_engine_queue_evidence_invalid")
			}
		}
		return nil
	}
	if len(items) != 1 || items[0]["id"] != servedModel {
		return NewEvidenceError("local_engine_queue_evidence_invalid")
	}
	return nil
}

func verifyOMLXModelsStatus(raw, servedModel, expectedModelPath string) error {
	body, err := parseLocalJSONBody(raw)
	if err != nil {
		return err
	}
	entries, ok := asSlice(body["models"])
	if !ok || len(entries) != 1 {
		return NewEvidenceError("local_engine_queue_evidence_invalid")
	}
	entry, ok := asMap(entries[0])
	if !ok {
		return NewEvidenceError("local_engine_queue_evidence_invalid")
	}
	mp, mpOk := entry["model_path"].(string)
	if entry["id"] != servedModel || !mpOk || strings.TrimSpace(mp) == "" || !sameAbsolutePath(mp, expectedModelPath) {
		return NewEvidenceError("local_engine_queue_evidence_invalid")
	}
	return nil
}

func strataReportedContext(payload map[string]any) (int64, bool) {
	ctxMap, _ := asMap(payload["context"])
	for _, c := range []any{payload["max_context"], payload["cache_max_tokens"], ctxMap["max_positions"], ctxMap["native"]} {
		if n, ok := asPosInt(c); ok {
			return n, true
		}
	}
	return 0, false
}

// ParseLocalService reconstructs the verified service summary for a local engine family.
func ParseLocalService(family string, payload, config, health map[string]any, expectedPID *int64) (map[string]any, error) {
	eng, _ := asMap(config["engine"])
	cond, _ := asMap(config["conditions"])
	served, _ := eng["served_model"].(string)
	expectedCtx, _ := asInt64(cond["context_size"])
	if isEvidenceRuntimeConfigFamily(family) {
		if health == nil || health["service"] != "strata" || health["loaded"] != true {
			return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
		}
		if hm, ok := health["model"]; ok && hm != served {
			return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
		}
		if hc, ok := health["max_context"]; ok && hc != nil {
			if n, nOk := asInt64(hc); !nOk || n != expectedCtx {
				return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
			}
		}
		if payload["service"] != "strata" || payload["model"] != served {
			return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
		}
		if loaded, ok := payload["loaded"]; ok && loaded != true {
			return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
		}
		reportedCtx, ctxOk := strataReportedContext(payload)
		ver, verOk := payload["engine"].(string)
		if !ctxOk || reportedCtx != expectedCtx || !verOk || !strataVerRe.MatchString(strings.TrimSpace(ver)) {
			return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
		}
		return map[string]any{
			"engine": family, "version": strings.TrimSpace(ver),
			"served_model": served, "max_context": reportedCtx, "version_source": localVersionPaths[family],
		}, nil
	}
	if family == "omlx" {
		if health == nil || health["status"] != "healthy" || payload["status"] != "ok" {
			return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
		}
		if expectedPID != nil {
			if pid, ok := asInt64(health["pid"]); !ok || pid != *expectedPID {
				return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
			}
		}
		ver, verOk := payload["version"].(string)
		if !verOk || !omlxVerRe.MatchString(strings.TrimSpace(ver)) {
			return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
		}
		return map[string]any{"engine": "omlx", "version": strings.TrimSpace(ver), "served_model": served, "version_source": localVersionPaths["omlx"]}, nil
	}
	if family == "llama-cpp" {
		ver, ok := payload["build_info"].(string)
		if !ok || !llamaBuildRe.MatchString(ver) {
			return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
		}
		return map[string]any{"engine": family, "version": ver, "served_model": served, "version_source": "/props"}, nil
	}
	if family == "mlx-lm" {
		ml, mlOk := asInt64(payload["max_model_len"])
		if payload["local_engine_protocol"] != "mlx-lm-formal.v1" || payload["synthetic"] != false || !mlOk || ml != expectedCtx {
			return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
		}
	}
	ver, ok := payload["version"].(string)
	if !ok || !semverRe.MatchString(ver) {
		return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
	}
	return map[string]any{"engine": family, "version": ver, "served_model": served, "version_source": localVersionPaths[family]}, nil
}
