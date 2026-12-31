package bundles

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
	embeddedbenchmarks "inferyard/internal/embedded/benchmarks"
)

const benchmarksPrefix = "benchmarks"

var (
	catalogOnce    sync.Once
	cachedCatalog  map[string]any
	cachedEntries  []map[string]any
	cachedCatalogE error

	bundleIDOnce  sync.Once
	bundleIDIndex map[string]map[string]any

	suiteMajorOnce   sync.Once
	cachedSuiteMajor map[string]int
)

func packageResourceErr() error {
	return errors.New("package_resource_invalid")
}

func safeRelPath(rel string) (string, error) {
	if rel == "" || strings.Contains(rel, `\`) || strings.ContainsRune(rel, '\x00') {
		return "", packageResourceErr()
	}
	if strings.HasPrefix(rel, "/") {
		return "", packageResourceErr()
	}
	if path.Clean(rel) != rel {
		return "", packageResourceErr()
	}
	parts := strings.Split(rel, "/")
	if len(parts) == 0 {
		return "", packageResourceErr()
	}
	for _, p := range parts {
		if p == "" || p == "." || p == ".." || strings.ContainsRune(p, ':') {
			return "", packageResourceErr()
		}
	}
	return rel, nil
}

func readEmbeddedResource(relPath string) ([]byte, error) {
	clean, err := safeRelPath(relPath)
	if err != nil {
		return nil, err
	}
	raw, err := fs.ReadFile(embeddedbenchmarks.FS(), benchmarksPrefix+"/"+clean)
	if err != nil {
		return nil, packageResourceErr()
	}
	return raw, nil
}

func loadCatalogOnce() (map[string]any, []map[string]any, error) {
	catalogOnce.Do(func() {
		raw, err := readEmbeddedResource("catalog.json")
		if err != nil || !utf8.Valid(raw) {
			cachedCatalogE = packageResourceErr()
			return
		}
		parsed, err := canonicaljson.ParseStrict(raw)
		if err != nil {
			cachedCatalogE = packageResourceErr()
			return
		}
		doc, ok := parsed.(map[string]any)
		if !ok {
			cachedCatalogE = packageResourceErr()
			return
		}
		sv, ok := doc["schema_version"]
		if !ok || !isStrictInt(sv) {
			cachedCatalogE = packageResourceErr()
			return
		}
		if iv, ok := asInt64(sv); !ok || iv != 1 {
			cachedCatalogE = packageResourceErr()
			return
		}
		rawEntries, ok := doc["bundles"].([]any)
		if !ok || len(rawEntries) == 0 {
			cachedCatalogE = packageResourceErr()
			return
		}
		entries := make([]map[string]any, 0, len(rawEntries))
		seen := make(map[string]struct{}, len(rawEntries))
		for _, item := range rawEntries {
			entry, ok := item.(map[string]any)
			if !ok {
				cachedCatalogE = packageResourceErr()
				return
			}
			name, okName := entry["name"].(string)
			rel, okFile := entry["file"].(string)
			if !okName || !validNameRe.MatchString(name) || !okFile {
				cachedCatalogE = packageResourceErr()
				return
			}
			if _, dup := seen[name]; dup {
				cachedCatalogE = packageResourceErr()
				return
			}
			cleanRel, err := safeRelPath(rel)
			if err != nil {
				cachedCatalogE = packageResourceErr()
				return
			}
			parts := strings.Split(cleanRel, "/")
			if len(parts) != 2 || parts[0] != "bundles" || !strings.HasSuffix(parts[1], ".json") {
				cachedCatalogE = packageResourceErr()
				return
			}
			if !hasBilingualLocalizedText(entry["predicts_workload"]) {
				cachedCatalogE = packageResourceErr()
				return
			}
			if hints, exists := entry["execution_hints"]; exists {
				if err := validateExecutionHints(hints, "catalog.execution_hints"); err != nil {
					cachedCatalogE = packageResourceErr()
					return
				}
			}
			seen[name] = struct{}{}
			entries = append(entries, entry)
		}
		cachedCatalog = doc
		cachedEntries = entries
	})
	return cachedCatalog, cachedEntries, cachedCatalogE
}

func Catalog() (map[string]any, error) {
	doc, _, err := loadCatalogOnce()
	if err != nil {
		return nil, err
	}
	return deepCopyMap(doc), nil
}

func Entries() ([]map[string]any, error) {
	_, entries, err := loadCatalogOnce()
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, len(entries))
	for i, e := range entries {
		out[i] = deepCopyMap(e)
	}
	return out, nil
}

func BundleNames() ([]string, error) {
	_, entries, err := loadCatalogOnce()
	if err != nil {
		return nil, err
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i], _ = e["name"].(string)
	}
	return names, nil
}

func DefaultBundles() ([]string, error) {
	_, entries, err := loadCatalogOnce()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if def, ok := e["default"].(bool); ok && def {
			name, _ := e["name"].(string)
			out = append(out, name)
		}
	}
	if len(out) == 0 && len(entries) > 0 {
		name, _ := entries[0]["name"].(string)
		out = append(out, name)
	}
	return out, nil
}

func isWorkspaceBundleEntry(e map[string]any) bool {
	if def, _ := e["default"].(bool); def {
		return true
	}
	tags, _ := optionalStringSlice(e, "tags", "catalog.tags")
	if slices.Contains(tags, "smoke") || slices.Contains(tags, "performance") {
		return false
	}
	return slices.Contains(tags, "visual") || slices.Contains(tags, "agent") || slices.Contains(tags, "quality")
}

func WorkspaceBundles() ([]string, error) {
	_, entries, err := loadCatalogOnce()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if isWorkspaceBundleEntry(e) {
			name, _ := e["name"].(string)
			out = append(out, name)
		}
	}
	if len(out) == 0 {
		return DefaultBundles()
	}
	return out, nil
}

var historicalWorkspaceBundleSets = [][]string{
	{"zh-core", "zh-svg-pelican"},
	{"zh-core", "zh-svg-pelican", "zh-os-ops"},
}

func IsStandardWorkspaceBundleSet(names []string) bool {
	ws, err := WorkspaceBundles()
	if err != nil {
		return false
	}
	if slices.Equal(names, ws) {
		return true
	}
	for _, prev := range historicalWorkspaceBundleSets {
		if slices.Equal(names, prev) {
			return true
		}
	}
	return false
}

func loadBundleIDIndex() map[string]map[string]any {
	bundleIDOnce.Do(func() {
		bundleIDIndex = map[string]map[string]any{}
		_, entries, err := loadCatalogOnce()
		if err != nil {
			return
		}
		for _, entry := range entries {
			rel, _ := entry["file"].(string)
			raw, err := readEmbeddedResource(rel)
			if err != nil {
				continue
			}
			doc, err := parseStrictObject(raw, "document")
			if err != nil {
				continue
			}
			if bid, ok := doc["bundle_id"].(string); ok && bid != "" {
				if _, exists := bundleIDIndex[bid]; !exists {
					bundleIDIndex[bid] = entry
				}
			}
		}
	})
	return bundleIDIndex
}

func CatalogEntry(nameOrID string) map[string]any {
	if nameOrID == "" {
		return nil
	}
	_, entries, err := loadCatalogOnce()
	if err != nil {
		return nil
	}
	for _, entry := range entries {
		if name, _ := entry["name"].(string); name == nameOrID {
			return deepCopyMap(entry)
		}
	}
	if entry, ok := loadBundleIDIndex()[nameOrID]; ok {
		return deepCopyMap(entry)
	}
	return nil
}

func BundleBytes(name string) ([]byte, error) {
	if !validNameRe.MatchString(name) {
		return nil, packageResourceErr()
	}
	_, entries, err := loadCatalogOnce()
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if n, _ := entry["name"].(string); n == name {
			rel, _ := entry["file"].(string)
			raw, err := readEmbeddedResource(rel)
			if err != nil {
				return nil, err
			}
			return append([]byte(nil), raw...), nil
		}
	}
	return nil, packageResourceErr()
}

func ResolveSpec(spec string) (string, []byte, map[string]any, error) {
	if strings.TrimSpace(spec) == "" {
		return "", nil, nil, &ContractError{Field: "bundle.spec", Reason: "invalid_input"}
	}
	if entry := CatalogEntry(spec); entry != nil {
		name, _ := entry["name"].(string)
		raw, err := BundleBytes(name)
		if err != nil {
			return "", nil, nil, err
		}
		doc, err := validateBundleBytesWithName(raw, name)
		if err != nil {
			return "", nil, nil, err
		}
		return name, raw, doc, nil
	}
	resolved, info, err := resolveLocalPath(spec)
	if err != nil || !info.Mode().IsRegular() {
		return "", nil, nil, &ContractError{Field: "bundle.spec", Reason: "invalid_input"}
	}
	raw, err := os.ReadFile(resolved)
	if err != nil {
		return "", nil, nil, &ContractError{Field: "bundle.spec", Reason: "invalid_input"}
	}
	doc, err := ValidateStandaloneBundleBytes(raw)
	if err != nil {
		return "", nil, nil, err
	}
	name, err := deriveLocalName(resolved, doc)
	if err != nil {
		return "", nil, nil, err
	}
	return name, raw, doc, nil
}

func matchingCatalogEntry(bundle map[string]any, name string) map[string]any {
	if bundle != nil {
		if bid, ok := bundle["bundle_id"].(string); ok {
			return CatalogEntry(bid)
		}
	}
	if name != "" {
		return CatalogEntry(name)
	}
	return nil
}

func EffectiveExecutionHints(bundle map[string]any, name string) map[string]any {
	hints := map[string]any{}
	if entry := matchingCatalogEntry(bundle, name); entry != nil {
		if catHints, ok := entry["execution_hints"].(map[string]any); ok {
			for k, v := range catHints {
				hints[k] = deepCopyValue(v)
			}
		}
	}
	if bundle != nil {
		if inline, ok := bundle["execution_hints"].(map[string]any); ok {
			for k, v := range inline {
				hints[k] = deepCopyValue(v)
			}
		}
	}
	return hints
}

func RecommendedContextSize(bundle map[string]any, name string) int {
	hints := EffectiveExecutionHints(bundle, name)
	if prof, _ := hints["profile"].(string); prof == "os-ops.v1" {
		return 32768
	}
	target := 0
	for _, key := range []string{"default_max_tokens", "reasoning_max_tokens"} {
		if n, ok := asInt64(hints[key]); ok && int(n) > target {
			target = int(n)
		}
	}
	switch {
	case target >= 32768:
		return 32768
	case target >= 8192:
		return 16384
	default:
		return 8192
	}
}

func hasBilingualLocalizedText(v any) bool {
	m, ok := v.(map[string]any)
	if !ok {
		return false
	}
	en, okEn := m["en"].(string)
	zh, okZh := m["zh-Hans"].(string)
	return okEn && okZh && strings.TrimSpace(en) != "" && strings.TrimSpace(zh) != ""
}

func hasNonEmptyLocalizedText(v any) bool {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s) != ""
	}
	m, ok := v.(map[string]any)
	if !ok || len(m) == 0 {
		return false
	}
	for _, raw := range m {
		if s, ok := raw.(string); ok && strings.TrimSpace(s) != "" {
			return true
		}
	}
	return false
}

func EffectiveMetadata(bundle map[string]any, name string) map[string]any {
	meta := map[string]any{}
	if entry := matchingCatalogEntry(bundle, name); entry != nil && (bundle == nil || isFrozenBuiltinBundle(bundle)) {
		for _, k := range []string{"display_name", "description", "predicts_workload", "tags"} {
			if v, exists := entry[k]; exists {
				meta[k] = deepCopyValue(v)
			}
		}
	}
	if bundle != nil {
		if inline, ok := bundle["metadata"].(map[string]any); ok {
			for k, v := range inline {
				meta[k] = deepCopyValue(v)
			}
		}
	}
	return meta
}

func SuiteMajorVersions() map[string]int {
	suiteMajorOnce.Do(func() {
		cachedSuiteMajor = map[string]int{}
		names, err := BundleNames()
		if err != nil {
			return
		}
		for _, name := range names {
			raw, err := BundleBytes(name)
			if err != nil {
				continue
			}
			doc, err := parseStrictObject(raw, "document")
			if err != nil {
				continue
			}
			ver, _ := doc["version"].(string)
			majorStr, _, _ := strings.Cut(ver, ".")
			if major, err := strconv.Atoi(majorStr); err == nil {
				cachedSuiteMajor[name] = major
			}
		}
	})
	out := make(map[string]int, len(cachedSuiteMajor))
	for k, v := range cachedSuiteMajor {
		out[k] = v
	}
	return out
}
