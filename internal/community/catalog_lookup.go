package community

import (
	"os"
	"strings"

	"inferyard/internal/bundles"
	"inferyard/internal/catalog"
)

func isRegularFile(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

var suiteAliases = map[string]string{
	"zh-core-v3":            "zh-core",
	"zh-smoke-v3":           "zh-smoke",
	"zh-svg-pelican-v1":     "zh-svg-pelican",
	"zh-os-ops-v1":          "zh-os-ops",
	"zh-context-speed-2026": "zh-context-speed",
}

func parseBundleLabelParts(label string) (string, string) {
	raw := strings.TrimSpace(label)
	if suite, ver, ok := strings.Cut(raw, "·"); ok {
		return strings.TrimSpace(suite), strings.TrimSpace(ver)
	}
	if suite, ver, ok := strings.Cut(raw, "@"); ok {
		return strings.TrimSpace(suite), strings.TrimSpace(ver)
	}
	return raw, ""
}

func supportedSuiteMajorsMap() map[string]string {
	return catalog.SupportedSuiteMajors()
}

func normalizeSuiteName(raw string) string {
	base := strings.TrimSpace(raw)
	if base == "" {
		return ""
	}
	if _, ok := supportedSuiteMajorsMap()[base]; ok {
		return base
	}
	if mapped, ok := suiteAliases[base]; ok {
		return mapped
	}
	if entry := bundles.CatalogEntry(base); entry != nil {
		if name, _ := entry["name"].(string); strings.TrimSpace(name) != "" {
			return strings.TrimSpace(name)
		}
	}
	return base
}

func loadLookupCatalog(modelsDir string) (*catalog.RawCatalog, error) {
	if trimmed := strings.TrimSpace(modelsDir); trimmed != "" {
		doc, _, err := catalog.LoadFromDir(trimmed)
		return doc, err
	}
	doc, _, _, err := catalog.LoadBestCatalog()
	return doc, err
}

func portableBase(raw string) string {
	norm := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/"), "/")
	if idx := strings.LastIndexByte(norm, '/'); idx >= 0 {
		return norm[idx+1:]
	}
	return norm
}

func portableStem(raw string) string {
	base := portableBase(raw)
	if !strings.HasPrefix(base, ".") {
		if idx := strings.LastIndexByte(base, '.'); idx >= 0 {
			return base[:idx]
		}
	}
	return base
}

func safeModelSourceRef(candidates []string) string {
	for _, raw := range candidates {
		text := strings.TrimSpace(raw)
		if text == "" || strings.EqualFold(text, "local") {
			continue
		}
		if strings.ContainsAny(text, `/\`) {
			return truncateRunes(portableBase(text), 320)
		}
		return truncateRunes(text, 320)
	}
	return "local-model"
}

func buildUniqueBasenameIndex(doc *catalog.RawCatalog) (map[string]bool, map[string]string) {
	known := map[string]bool{}
	byBase := map[string]string{}
	ambiguous := map[string]bool{}
	if doc == nil {
		return known, byBase
	}
	for _, fam := range doc.Models {
		for _, art := range fam.Artifacts {
			if art.ID == "" {
				continue
			}
			known[art.ID] = true
			for _, src := range []*catalog.RawSource{art.Sources.HF, art.Sources.ModelScope} {
				if src == nil || src.Path == "" {
					continue
				}
				key := strings.ToLower(portableBase(src.Path))
				if prev, exists := byBase[key]; !exists {
					byBase[key] = art.ID
				} else if prev != art.ID {
					ambiguous[key] = true
				}
			}
		}
	}
	for k := range ambiguous {
		delete(byBase, k)
	}
	return known, byBase
}

// ResolveCatalogBinding maps model candidates (or an explicit artifact ID) to a catalog artifact ID
// and binding confidence ("catalog_matched" or "unmatched_local").
func ResolveCatalogBinding(candidates []string, explicitArtifactID, modelsDir string) (string, string, error) {
	return resolveCatalogBinding(candidates, explicitArtifactID, modelsDir)
}

func resolveCatalogBinding(candidates []string, explicitArtifactID, modelsDir string) (string, string, error) {
	doc, err := loadLookupCatalog(modelsDir)
	if err != nil && strings.TrimSpace(modelsDir) != "" {
		return "", "", err
	}
	known, byBase := buildUniqueBasenameIndex(doc)
	if aid := strings.TrimSpace(explicitArtifactID); aid != "" {
		if known[aid] {
			return aid, "catalog_matched", nil
		}
		return aid, "unmatched_local", nil
	}
	for _, cand := range candidates {
		text := strings.TrimSpace(cand)
		if text == "" || strings.EqualFold(text, "local") {
			continue
		}
		if known[text] {
			return text, "catalog_matched", nil
		}
		if aid, ok := byBase[strings.ToLower(portableBase(text))]; ok {
			return aid, "catalog_matched", nil
		}
	}
	fallback := safeModelSourceRef(candidates)
	stem := portableStem(fallback)
	if stem == "" {
		stem = fallback
	}
	if stem == "" {
		stem = "local-model"
	}
	return truncateRunes(stem, 160), "unmatched_local", nil
}
