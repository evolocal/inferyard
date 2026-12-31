package bundles

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	embeddedbenchmarks "inferyard/internal/embedded/benchmarks"
)

var (
	builtinHashesOnce   sync.Once
	builtinContentHashM map[string]string
)

func builtinContentHashes() map[string]string {
	builtinHashesOnce.Do(func() {
		builtinContentHashM = map[string]string{}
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
			bid, _ := doc["bundle_id"].(string)
			if bid == "" {
				continue
			}
			if dig, err := ContentHash(doc); err == nil && dig != "" {
				builtinContentHashM[bid] = dig
			}
		}
	})
	return builtinContentHashM
}

func isFrozenBuiltinBundle(doc map[string]any) bool {
	if doc == nil {
		return false
	}
	bid, _ := doc["bundle_id"].(string)
	if bid == "" {
		return false
	}
	wantHash, ok := builtinContentHashes()[bid]
	if !ok || wantHash == "" {
		return false
	}
	gotHash, err := ContentHash(doc)
	return err == nil && gotHash == wantHash
}

func ValidateStandaloneBundleBytes(raw []byte) (map[string]any, error) {
	doc, err := ValidateBundleBytes(raw)
	if err != nil {
		return nil, err
	}
	if err := ValidateStandaloneWorkload(doc); err != nil {
		return nil, err
	}
	return doc, nil
}

func ValidateStandaloneWorkload(doc map[string]any) error {
	if doc == nil {
		return &ContractError{Field: "bundle", Reason: "bundle must be a JSON object"}
	}
	if inline, ok := doc["metadata"].(map[string]any); ok && hasNonEmptyLocalizedText(inline["predicts_workload"]) {
		return nil
	}
	if isFrozenBuiltinBundle(doc) {
		if entry := matchingCatalogEntry(doc, ""); entry != nil && hasNonEmptyLocalizedText(entry["predicts_workload"]) {
			return nil
		}
	}
	return &ContractError{Field: "bundle.metadata.predicts_workload", Reason: "required field missing"}
}

func List() (map[string]any, error) {
	_, entries, err := loadCatalogOnce()
	if err != nil {
		return nil, err
	}
	items := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		name, _ := e["name"].(string)
		rel, _ := e["file"].(string)
		raw, err := readEmbeddedResource(rel)
		if err != nil {
			return nil, err
		}
		item, err := verifyOne(name, raw, rel, e, nil)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	defaults, err := DefaultBundles()
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"schema_version":  1,
		"default_bundles": defaults,
		"items":           items,
	}, nil
}

func Verify(targetPath string) (map[string]any, error) {
	if targetPath != "" {
		return verifyTarget(targetPath)
	}
	_, entries, err := loadCatalogOnce()
	if err != nil {
		return nil, err
	}
	registered := make(map[string]struct{}, len(entries))
	items := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		name, _ := e["name"].(string)
		rel, _ := e["file"].(string)
		registered[rel] = struct{}{}
		raw, err := readEmbeddedResource(rel)
		if err != nil {
			return nil, err
		}
		item, err := verifyOne(name, raw, rel, e, nil)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if err := checkUnregisteredEmbedded(registered); err != nil {
		return nil, err
	}
	if localDir := findLocalBenchmarksBundlesDir(); localDir != "" {
		if err := checkUnregisteredDiskDir(localDir, registered); err != nil {
			return nil, err
		}
	}
	defaults, err := DefaultBundles()
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"verified":        true,
		"default_bundles": defaults,
		"items":           items,
	}, nil
}

func verifyTarget(targetPath string) (map[string]any, error) {
	resolved, info, err := resolveLocalPath(targetPath)
	if err != nil {
		return nil, err
	}
	if info.Mode().IsRegular() {
		item, err := verifyLocalBundle(resolved)
		if err != nil {
			return nil, err
		}
		return map[string]any{"verified": true, "items": []map[string]any{item}}, nil
	}
	if info.IsDir() {
		dirEntries, err := os.ReadDir(resolved)
		if err != nil {
			return nil, err
		}
		var jsonPaths []string
		for _, de := range dirEntries {
			if strings.HasSuffix(de.Name(), ".json") {
				jsonPaths = append(jsonPaths, filepath.Join(resolved, de.Name()))
			}
		}
		sort.Strings(jsonPaths)
		if len(jsonPaths) == 0 {
			return nil, &ContractError{Field: "bundles.verify", Reason: "no bundle JSON files found"}
		}
		items := make([]map[string]any, 0, len(jsonPaths))
		for _, p := range jsonPaths {
			item, err := verifyLocalBundle(p)
			if err != nil {
				return nil, err
			}
			items = append(items, item)
		}
		return map[string]any{"verified": true, "items": items}, nil
	}
	return nil, &ContractError{Field: "bundles.verify", Reason: "target must be a file or directory"}
}

func verifyLocalBundle(resolved string) (map[string]any, error) {
	raw, err := os.ReadFile(resolved)
	if err != nil {
		return nil, err
	}
	stem := pathStem(resolved)
	doc, err := parseStrictObject(raw, "bundle."+stem)
	if err != nil {
		return nil, err
	}
	if err := validateBundleSchema(doc); err != nil {
		return nil, err
	}
	name, err := deriveLocalName(resolved, doc)
	if err != nil {
		return nil, err
	}
	if err := validateBundleSemantics(doc); err != nil {
		return nil, err
	}
	if err := ValidateStandaloneWorkload(doc); err != nil {
		return nil, err
	}
	return verifyOne(name, raw, resolved, nil, doc)
}

func verifyOne(name string, raw []byte, source string, entry, doc map[string]any) (map[string]any, error) {
	if doc == nil {
		var err error
		doc, err = validateBundleBytesWithName(raw, name)
		if err != nil {
			return nil, err
		}
	}
	if err := VerifyBundleAssets(doc, source); err != nil {
		return nil, err
	}
	digest, err := ContentHash(doc)
	if err != nil {
		return nil, err
	}
	cases, _ := asSlice(doc["cases"])
	catSet := make(map[string]struct{})
	for _, rawCase := range cases {
		if cm, ok := rawCase.(map[string]any); ok {
			if cat, ok := cm["category"].(string); ok {
				catSet[cat] = struct{}{}
			}
		}
	}
	categories := make([]string, 0, len(catSet))
	for cat := range catSet {
		categories = append(categories, cat)
	}
	sort.Strings(categories)

	meta := EffectiveMetadata(doc, name)
	hints := EffectiveExecutionHints(doc, name)
	isDefault := false
	if entry != nil {
		isDefault, _ = entry["default"].(bool)
	}
	tags := meta["tags"]
	if tags == nil {
		tags = []any{}
	}
	return map[string]any{
		"name":              name,
		"bundle_id":         doc["bundle_id"],
		"version":           doc["version"],
		"language":          doc["language"],
		"task_protocol":     doc["task_protocol"],
		"case_count":        len(cases),
		"categories":        categories,
		"default":           isDefault,
		"display_name":      meta["display_name"],
		"description":       meta["description"],
		"predicts_workload": meta["predicts_workload"],
		"tags":              tags,
		"execution_hints":   hints,
		"content_sha256":    digest,
		"file_sha256":       sha256Hex(raw),
		"source":            source,
	}, nil
}

func checkUnregisteredEmbedded(registered map[string]struct{}) error {
	matches, err := fs.Glob(embeddedbenchmarks.FS(), benchmarksPrefix+"/bundles/*.json")
	if err != nil {
		return nil
	}
	var unregistered []string
	for _, m := range matches {
		rel := strings.TrimPrefix(m, benchmarksPrefix+"/")
		if _, ok := registered[rel]; !ok {
			unregistered = append(unregistered, rel)
		}
	}
	if len(unregistered) > 0 {
		sort.Strings(unregistered)
		return &ContractError{
			Field:  "bundles.catalog",
			Reason: fmt.Sprintf("unregistered bundle files in benchmarks/bundles: %s", strings.Join(unregistered, ", ")),
		}
	}
	return nil
}

func findLocalBenchmarksBundlesDir() string {
	cwd, err := os.Getwd()
	if err != nil {
		return ""
	}
	direct := filepath.Join(cwd, "benchmarks", "bundles")
	if info, err := os.Stat(direct); err == nil && info.IsDir() {
		return direct
	}
	dir := cwd
	for {
		catPath := filepath.Join(dir, "benchmarks", "catalog.json")
		bundlesDir := filepath.Join(dir, "benchmarks", "bundles")
		catInfo, err1 := os.Stat(catPath)
		dirInfo, err2 := os.Stat(bundlesDir)
		if err1 == nil && catInfo.Mode().IsRegular() && err2 == nil && dirInfo.IsDir() {
			return bundlesDir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func checkUnregisteredDiskDir(bundlesDir string, registered map[string]struct{}) error {
	entries, err := os.ReadDir(bundlesDir)
	if err != nil {
		return nil
	}
	var unregistered []string
	for _, de := range entries {
		if !strings.HasSuffix(de.Name(), ".json") {
			continue
		}
		rel := "bundles/" + de.Name()
		if _, ok := registered[rel]; !ok {
			unregistered = append(unregistered, rel)
		}
	}
	if len(unregistered) > 0 {
		sort.Strings(unregistered)
		return &ContractError{
			Field:  "bundles.catalog",
			Reason: fmt.Sprintf("unregistered bundle files in benchmarks/bundles: %s", strings.Join(unregistered, ", ")),
		}
	}
	return nil
}

func resolveLocalPath(rawPath string) (string, os.FileInfo, error) {
	expanded, err := expandUser(rawPath)
	if err != nil {
		return "", nil, err
	}
	abs, err := filepath.Abs(expanded)
	if err != nil {
		return "", nil, err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", nil, err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", nil, err
	}
	return resolved, info, nil
}

func expandUser(p string) (string, error) {
	if p == "~" {
		return os.UserHomeDir()
	}
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, p[2:]), nil
	}
	return p, nil
}

func pathStem(p string) string {
	base := filepath.Base(p)
	if base == "" || base == "." || base == string(filepath.Separator) {
		return ""
	}
	i := strings.LastIndexByte(base, '.')
	if i <= 0 || i == len(base)-1 {
		return base
	}
	if strings.Trim(base[:i], ".") == "" {
		return base
	}
	return base[:i]
}

func deriveLocalName(resolved string, doc map[string]any) (string, error) {
	if stem := pathStem(resolved); validNameRe.MatchString(stem) {
		return stem, nil
	}
	if bid, ok := doc["bundle_id"].(string); ok && validNameRe.MatchString(bid) {
		return bid, nil
	}
	return "", &ContractError{Field: "bundle.name", Reason: "invalid_input"}
}
