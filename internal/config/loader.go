package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"unicode/utf8"

	"github.com/BurntSushi/toml"

	"inferyard/internal/bundles"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
)

const (
	DefaultTOMLComment = "Unbound candidate; bind an externally started service."
	BoundTOMLComment   = "Bound to an external service; run performs current probes."
)

var (
	legacyPathFields = [][2]string{{"model", "local_path"}, {"model", "template_path"}, {"engine", "binary_path"}, {"engine", "runtime_library_manifest"}, {"bundle", "path"}, {"output", "root"}}
	localPathFields  = [][2]string{{"model", "local_path"}, {"model", "template_path"}, {"engine", "installation_path"}, {"engine", "working_directory"}, {"engine", "polystrata_config_path"}, {"endpoint", "binding_path"}, {"bundle", "path"}, {"output", "root"}}
)

func ConfigDefaults() map[string]map[string]any {
	return map[string]map[string]any{
		"execution": {"concurrency": int64(1), "repeats": int64(1), "order": "fixed", "timeout_seconds": int64(180), "warmup_count": int64(0), "warmup_prompt": "请只回答：准备就绪", "probe_prompt": "请只用中文回答：中国的首都是哪里？只回答城市名。", "idle_wait_seconds": int64(5)},
		"telemetry": {"interval_ms": int64(500), "baseline_seconds": int64(0), "system_memory_required": true, "service_rss_required": false, "window_definition": "v1"},
		"evidence":  {"parameter_evidence": []any{}, "service_evidence": []any{}},
		"output":    {"min_disk_bytes": int64(5 << 30), "min_available_memory_bytes": int64(8 << 30)},
	}
}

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

func ParseTOML(raw []byte, errField, errReason string) (map[string]any, error) {
	var doc map[string]any
	if _, err := toml.Decode(string(raw), &doc); !utf8.Valid(raw) || err != nil {
		return nil, planContractErr(errField, errReason)
	}
	if doc == nil {
		return map[string]any{}, nil
	}
	return copyValue(doc, true).(map[string]any), nil
}

func ParseJSONObject(raw []byte, errField string) (map[string]any, error) {
	if !utf8.Valid(raw) {
		return nil, planContractErr(errField, "invalid UTF-8")
	}
	parsed, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return nil, planContractErr(errField, sanitizeJSONReason(err))
	}
	if obj, ok := parsed.(map[string]any); ok {
		return obj, nil
	}
	return nil, planContractErr(errField, "invalid type or non-finite number")
}

func parseAndValidateBundle(raw []byte, errField string, rawCore bool) (map[string]any, error) {
	parsed, err := ParseJSONObject(raw, errField)
	if err != nil {
		return nil, err
	}
	if rawCore {
		err = evidence.RequireCore(parsed, "bundle")
	} else {
		err = requireInput(parsed, "bundle")
	}
	if err != nil {
		return nil, err
	}
	return bundles.ValidateBundleBytes(raw)
}

func sanitizeJSONReason(err error) string {
	switch msg := err.Error(); {
	case strings.Contains(msg, "duplicate JSON object key"):
		return "duplicate JSON key"
	case strings.Contains(msg, "non-finite JSON"):
		return "non-finite JSON number"
	default:
		return "invalid JSON syntax or nesting"
	}
}

func NormalizeConfig(raw map[string]any, baseDir string) (map[string]any, error) {
	return normalizeConfigDict(raw, baseDir, true, false)
}

func normalizeConfigDict(incoming map[string]any, baseDir string, applyDefaults, skipWinAbsOnWindows bool) (map[string]any, error) {
	if incoming == nil {
		return nil, planContractErr("config", "invalid schema version")
	}
	normalized := deepCopyMap(incoming)
	if applyDefaults {
		if err := firstErr(requireInput(normalized, "config"), validateConfigDocument("config_input", normalized)); err != nil {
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
	isLab := isLabAdapter(strAt(mapAt(normalized, "engine"), "adapter"))
	skipWinAbs, fields := isLab && (skipWinAbsOnWindows || runtime.GOOS != "windows"), legacyPathFields
	if IsLocalConfig(normalized) {
		fields = localPathFields
	}
	if !isLab {
		fields = append(append([][2]string(nil), fields...), [2]string{"model", "component_ledger_path"})
	}
	for _, pair := range fields {
		sec, ok := asMap(normalized[pair[0]])
		rawPath, exists := sec[pair[1]]
		if !ok || !exists || (pair[1] == "component_ledger_path" && !isNonEmpty(rawPath) && rawPath != "") {
			continue
		}
		if s := stringVal(rawPath); !skipWinAbs || !isWindowsAbsPath(s) {
			if resolved, err := resolveFrom(baseDir, s); err != nil {
				return nil, err
			} else {
				sec[pair[1]] = resolved
			}
		}
	}
	evCfg := mapAt(normalized, "evidence")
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
	bundleCfg := mapAt(normalized, "bundle")
	bndRaw, err := ReadDocument(strAt(bundleCfg, "path"))
	var bundleDoc map[string]any
	if err == nil {
		bundleDoc, err = parseAndValidateBundle(bndRaw, "bundle", false)
	}
	if err != nil {
		return nil, err
	}
	if strAt(bundleDoc, "version") != strAt(bundleCfg, "version") {
		return nil, planContractErr("config.bundle.version", "does not match corpus version")
	}
	return &LoadedConfig{Source: source, Config: normalized, Bundle: bundleDoc, SourceData: raw, SourceMediaType: mediaType}, nil
}

func LoadConfig(path string) (map[string]any, error) {
	loaded, err := LoadConfigWithBundle(path)
	if err != nil {
		return nil, err
	}
	return loaded.Config, nil
}

func RenderTOML(doc map[string]any) (string, error) {
	return RenderTOMLWithComment(doc, DefaultTOMLComment)
}
func WriteVerifiedTOML(path string, doc map[string]any) error {
	return WriteVerifiedTOMLWithComment(path, doc, DefaultTOMLComment)
}

func RenderTOMLWithComment(doc map[string]any, comment string) (string, error) {
	if !utf8.ValidString(comment) || strings.ContainsFunc(comment, func(r rune) bool { return r == 0x7f || (r < 0x20 && r != '\t') }) {
		return "", errors.New("invalid TOML header comment")
	}
	norm, err := normalizeTOMLInput(doc, "$")
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	buf.WriteString("# " + comment + "\n")
	enc := toml.NewEncoder(&buf)
	enc.Indent = ""
	if err := enc.Encode(norm); err != nil {
		return "", fmt.Errorf("encode TOML: %w", err)
	}
	rendered := buf.String()
	if err := verifyTOMLRoundTripNormalized(rendered, norm.(map[string]any)); err != nil {
		return "", fmt.Errorf("configuration serialization mismatch: %w", err)
	}
	return rendered, nil
}

func VerifyTOMLRoundTrip(rendered string, expected map[string]any) error {
	norm, err := normalizeTOMLInput(expected, "$")
	if err != nil {
		return err
	}
	return verifyTOMLRoundTripNormalized(rendered, norm.(map[string]any))
}

func WriteVerifiedTOMLWithComment(path string, doc map[string]any, comment string) error {
	if path == "" || strings.ContainsRune(path, 0) {
		return errors.New("invalid TOML output path")
	}
	rendered, err := RenderTOMLWithComment(doc, comment)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("refusing to overwrite existing path %q: %w", path, os.ErrExist)
	} else if !os.IsNotExist(err) {
		return err
	}
	if !fileio.IsDir(filepath.Dir(path)) {
		return fmt.Errorf("parent path %q is not a directory", filepath.Dir(path))
	}
	if err := evidence.AtomicBytesWithOverwrite(path, []byte(rendered), false); err != nil {
		if fileio.ExistsLstat(path) {
			return fmt.Errorf("refusing to overwrite %q: %w", path, os.ErrExist)
		}
		return err
	}
	return nil
}

func verifyTOMLRoundTripNormalized(rendered string, expected map[string]any) error {
	decoded, err := ParseTOML([]byte(rendered), "toml", "decode rendered TOML")
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(decoded, expected) {
		return errors.New("decoded TOML does not match expected document")
	}
	return nil
}

func normalizeTOMLInput(v any, loc string) (any, error) {
	switch x := v.(type) {
	case nil:
		return nil, fmt.Errorf("%s: nil value is not supported in TOML", loc)
	case bool:
		return x, nil
	case string:
		if !utf8.ValidString(x) {
			return nil, fmt.Errorf("%s: invalid UTF-8 string", loc)
		}
		return x, nil
	case float64, float32:
		if f, ok := asFloat64(x); ok {
			return f, nil
		}
		return nil, fmt.Errorf("%s: non-finite float is not supported in TOML", loc)
	case json.Number:
		s := strings.TrimSpace(string(x))
		if strings.ContainsAny(s, ".eE") {
			if f, ok := asFloat64(json.Number(s)); ok {
				return f, nil
			}
			return nil, fmt.Errorf("%s: invalid or non-finite float %q", loc, s)
		}
		if iv, ok := asInt64(json.Number(s)); ok {
			return iv, nil
		}
		return nil, fmt.Errorf("%s: invalid TOML integer %q", loc, s)
	}
	if isStrictInt(v) {
		if iv, ok := asInt64(v); ok {
			return iv, nil
		}
		return nil, fmt.Errorf("%s: integer out of TOML int64 range", loc)
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Map:
		if rv.Type().Key().Kind() == reflect.String {
			if rv.IsNil() {
				return nil, fmt.Errorf("%s: nil map is not supported in TOML", loc)
			}
			out := make(map[string]any, rv.Len())
			for it := rv.MapRange(); it.Next(); {
				k := it.Key().String()
				if !utf8.ValidString(k) {
					return nil, fmt.Errorf("%s: invalid UTF-8 key", loc)
				}
				val, err := normalizeTOMLInput(it.Value().Interface(), loc+"."+k)
				if err != nil {
					return nil, err
				}
				out[k] = val
			}
			return out, nil
		}
	case reflect.Slice:
		if rv.IsNil() {
			return nil, fmt.Errorf("%s: nil slice is not supported in TOML", loc)
		}
		out := make([]any, rv.Len())
		for i := range out {
			val, err := normalizeTOMLInput(rv.Index(i).Interface(), fmt.Sprintf("%s[%d]", loc, i))
			if err != nil {
				return nil, err
			}
			out[i] = val
		}
		return out, nil
	}
	return nil, fmt.Errorf("%s: unsupported TOML value type %T", loc, v)
}
