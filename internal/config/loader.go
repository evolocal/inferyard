package config

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf8"

	"github.com/BurntSushi/toml"

	"inferyard/internal/bundles"
	"inferyard/internal/contracts/canonicaljson"
)

var (
	legacyPathFields = [][2]string{
		{"model", "local_path"}, {"model", "template_path"}, {"engine", "binary_path"},
		{"engine", "runtime_library_manifest"}, {"bundle", "path"}, {"output", "root"},
	}
	localPathFields = [][2]string{
		{"model", "local_path"}, {"model", "template_path"}, {"engine", "installation_path"},
		{"engine", "working_directory"}, {"engine", "polystrata_config_path"},
		{"endpoint", "binding_path"}, {"bundle", "path"}, {"output", "root"},
	}
)

// ConfigDefaults returns a fresh copy of CONFIG_DEFAULTS matching contracts/schemas_config.py.
func ConfigDefaults() map[string]map[string]any {
	return map[string]map[string]any{
		"execution": {
			"concurrency": int64(1), "repeats": int64(1), "order": "fixed",
			"timeout_seconds": int64(180), "warmup_count": int64(0),
			"warmup_prompt": "请只回答：准备就绪",
			"probe_prompt":  "请只用中文回答：中国的首都是哪里？只回答城市名。",
			"idle_wait_seconds": int64(5),
		},
		"telemetry": {
			"interval_ms": int64(500), "baseline_seconds": int64(0),
			"system_memory_required": true, "service_rss_required": false, "window_definition": "v1",
		},
		"evidence": {"parameter_evidence": []any{}, "service_evidence": []any{}},
		"output": {
			"min_disk_bytes":             int64(5 * 1024 * 1024 * 1024),
			"min_available_memory_bytes": int64(8 * 1024 * 1024 * 1024),
		},
	}
}

// ReadDocument reads at most MaxDocumentBytes from path.
func ReadDocument(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, MaxDocumentBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > MaxDocumentBytes {
		return nil, planContractErr("document", "exceeds size limit")
	}
	return raw, nil
}

// ParseTOML strictly validates UTF-8 and decodes a TOML document into map[string]any.
func ParseTOML(raw []byte, errField, errReason string) (map[string]any, error) {
	if !utf8.Valid(raw) {
		return nil, planContractErr(errField, errReason)
	}
	var doc map[string]any
	if _, err := toml.Decode(string(raw), &doc); err != nil {
		return nil, planContractErr(errField, errReason)
	}
	if doc == nil {
		doc = map[string]any{}
	}
	return normalizeTOMLValue(doc).(map[string]any), nil
}

func normalizeTOMLValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			out[k] = normalizeTOMLValue(item)
		}
		return out
	case []map[string]any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = normalizeTOMLValue(item)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = normalizeTOMLValue(item)
		}
		return out
	}
	return v
}

// ParseJSONObject parses strict UTF-8 JSON and requires a top-level JSON object.
func ParseJSONObject(raw []byte, errField string) (map[string]any, error) {
	if !utf8.Valid(raw) {
		return nil, planContractErr(errField, "invalid UTF-8")
	}
	parsed, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return nil, planContractErr(errField, sanitizeJSONReason(err))
	}
	obj, ok := parsed.(map[string]any)
	if !ok {
		return nil, planContractErr(errField, "invalid type or non-finite number")
	}
	return obj, nil
}

func sanitizeJSONReason(err error) string {
	msg := err.Error()
	if strings.Contains(msg, "duplicate JSON object key") {
		return "duplicate JSON key"
	}
	if strings.Contains(msg, "non-finite JSON") {
		return "non-finite JSON number"
	}
	return "invalid JSON syntax or nesting"
}

// NormalizeConfig applies CONFIG_DEFAULTS, validates runtime semantics, and resolves paths.
func NormalizeConfig(raw map[string]any, baseDir string) (map[string]any, error) {
	return normalizeConfigDict(raw, baseDir, true, false)
}

func normalizeConfigDict(incoming map[string]any, baseDir string, applyDefaults, skipWinAbsOnWindows bool) (map[string]any, error) {
	if incoming == nil {
		return nil, planContractErr("config", "invalid schema version")
	}
	normalized := deepCopyMap(incoming)
	if applyDefaults {
		if err := requireInput(normalized, "config"); err != nil {
			return nil, err
		}
		if err := validateConfigDocument("config_input", normalized); err != nil {
			return nil, err
		}
		for section, defaults := range ConfigDefaults() {
			target, ok := asMap(normalized[section])
			if !ok {
				target = map[string]any{}
				normalized[section] = target
			}
			for key, val := range defaults {
				if _, exists := target[key]; !exists {
					target[key] = deepCopyValue(val)
				}
			}
		}
	}
	if err := ValidateRuntimeConfig(normalized); err != nil {
		return nil, err
	}
	isLab := isLabAdapter(stringVal(asMapOrEmpty(normalized["engine"])["adapter"]))
	skipWinAbs := isLab && (skipWinAbsOnWindows || runtime.GOOS != "windows")

	fields := legacyPathFields
	if IsLocalConfig(normalized) {
		fields = localPathFields
	}
	for _, pair := range fields {
		sec, ok := asMap(normalized[pair[0]])
		if !ok {
			continue
		}
		rawPath, exists := sec[pair[1]]
		if !exists {
			continue
		}
		s := stringVal(rawPath)
		if skipWinAbs && isWindowsAbsPath(s) {
			continue
		}
		resolved, err := resolveFrom(baseDir, s)
		if err != nil {
			return nil, err
		}
		sec[pair[1]] = resolved
	}
	if modelCfg, ok := asMap(normalized["model"]); ok && !isLab {
		if s, ok := modelCfg["component_ledger_path"].(string); ok {
			resolved, err := resolveFrom(baseDir, s)
			if err != nil {
				return nil, err
			}
			modelCfg["component_ledger_path"] = resolved
		}
	}
	evCfg := asMapOrEmpty(normalized["evidence"])
	for _, key := range []string{"parameter_evidence", "service_evidence"} {
		items, _ := stringSlice(evCfg[key])
		resolved := make([]any, len(items))
		for i, item := range items {
			p, err := resolveFrom(baseDir, item)
			if err != nil {
				return nil, err
			}
			resolved[i] = p
		}
		evCfg[key] = resolved
	}
	return normalized, nil
}

// LoadConfigWithBundle loads, normalizes, and validates a .toml or .json config and its bundle.
func LoadConfigWithBundle(configPath string) (*LoadedConfig, error) {
	source, err := resolvePath(configPath)
	if err != nil {
		return nil, err
	}
	raw, err := ReadDocument(source)
	if err != nil {
		return nil, err
	}
	var incoming map[string]any
	mediaType := "application/toml"
	if strings.EqualFold(filepath.Ext(source), ".json") {
		mediaType = "application/json"
		incoming, err = ParseJSONObject(raw, "config")
	} else {
		incoming, err = ParseTOML(raw, "config", "invalid UTF-8 TOML syntax")
	}
	if err != nil {
		return nil, err
	}
	normalized, err := NormalizeConfig(incoming, filepath.Dir(source))
	if err != nil {
		return nil, err
	}
	bundleCfg := asMapOrEmpty(normalized["bundle"])
	bndRaw, err := ReadDocument(stringVal(bundleCfg["path"]))
	if err != nil {
		return nil, err
	}
	parsedBnd, err := ParseJSONObject(bndRaw, "bundle")
	if err != nil {
		return nil, err
	}
	if err := requireInput(parsedBnd, "bundle"); err != nil {
		return nil, err
	}
	bundleDoc, err := bundles.ValidateBundleBytes(bndRaw)
	if err != nil {
		return nil, err
	}
	if stringVal(bundleDoc["version"]) != stringVal(bundleCfg["version"]) {
		return nil, planContractErr("config.bundle.version", "does not match corpus version")
	}
	return &LoadedConfig{Source: source, Config: normalized, Bundle: bundleDoc, SourceData: raw, SourceMediaType: mediaType}, nil
}

// LoadConfig loads, normalizes, and validates a .toml or .json config file.
func LoadConfig(path string) (map[string]any, error) {
	loaded, err := LoadConfigWithBundle(path)
	if err != nil {
		return nil, err
	}
	return loaded.Config, nil
}
