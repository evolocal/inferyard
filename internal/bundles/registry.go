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

// Catalog returns a copy of the validated embedded benchmarks/catalog.json document.
func Catalog() (map[string]any, error) {
	doc, _, err := loadCatalogOnce()
	if err != nil {
		return nil, err
	}
	return deepCopyMap(doc), nil
}

// Entries returns deep copies of all catalog bundle entries in declared order.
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

// BundleNames returns all registered benchmark bundle names in catalog order.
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

// DefaultBundles returns catalog entries marked default=true, or the first registered bundle.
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
	if slices.Contains(tags, "smoke") || slices.Contains(tags, "performance") || slices.Contains(tags, "context-speed") {
		return false
	}
	return slices.Contains(tags, "visual") || slices.Contains(tags, "agent") || slices.Contains(tags, "quality")
}

// WorkspaceBundles returns default plus optional standard benchmark bundles
// (quality, visual, and agent — excluding smoke and dedicated performance suites)
// staged into a new or managed workspace.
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
}

// IsStandardWorkspaceBundleSet reports whether names matches either the current
// WorkspaceBundles() set or a previously released standard workspace bundle set.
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

// CatalogEntry looks up a catalog entry by registered bundle name or bundle_id.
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

// BundleBytes returns the raw embedded JSON bytes for a registered bundle name.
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

// ResolveSpec resolves a builtin name, builtin bundle_id, or local bundle JSON file path.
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
	doc, err := ValidateBundleBytes(raw)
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

// EffectiveExecutionHints merges catalog execution_hints with inline bundle overrides.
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

// EffectiveMetadata merges catalog display_name/description/tags with inline bundle metadata.
func EffectiveMetadata(bundle map[string]any, name string) map[string]any {
	meta := map[string]any{}
	if entry := matchingCatalogEntry(bundle, name); entry != nil {
		for _, k := range []string{"display_name", "description", "tags"} {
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

// IsContextSpeedBundle reports whether bundle declares or contains the frozen context-speed.v1 suite.
func IsContextSpeedBundle(bundle map[string]any, name string) bool {
	if profile, _ := EffectiveExecutionHints(bundle, name)["profile"].(string); profile == ContextSpeedProfile {
		return true
	}
	if bundle == nil {
		return false
	}
	cases, ok := asSlice(bundle["cases"])
	if !ok {
		return false
	}
	for _, rawCase := range cases {
		cm, ok := rawCase.(map[string]any)
		if !ok {
			continue
		}
		if cid, ok := cm["case_id"].(string); ok {
			if _, hit := contextSpeedCaseIDs[cid]; hit {
				return true
			}
		}
	}
	return false
}

// SuiteMajorVersions returns a map of registered bundle name -> parsed integer major version.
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
