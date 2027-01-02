package community

import (
	"cmp"
	"regexp"
	"strings"
	"unicode"

	"inferyard/internal/catalog"
)

var (
	modelFileExts = []string{".gguf", ".strata", ".safetensors", ".bin", ".mlx", ".jinja", ".jinja2", ".j2", ".ninfer"}
	quantTokenRe  = regexp.MustCompile(`(?i)(?:^|[-_.\s/])((?:UD-)?I?Q\d+(?:_[A-Z0-9]+)*|MXFP4(?:-Q\d+)?|PT?Q\d+(?:_\d+)?|\d+-?bit|BF16|F16)(?:$|[-_.\s/])`)
	repoRefRe     = regexp.MustCompile(`^[A-Za-z0-9][\w.-]*/[\w.-]+$`)
)

func portableBase(raw string) string {
	norm := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/"), "/")
	return norm[strings.LastIndexByte(norm, '/')+1:]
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
		if text := strings.TrimSpace(raw); text != "" && !strings.EqualFold(text, "local") {
			if strings.ContainsAny(text, `/\`) {
				text = portableBase(text)
			}
			return truncateRunes(text, 320)
		}
	}
	return "local-model"
}

func buildCatalogBindingIndex(doc *catalog.RawCatalog) (map[string]bool, map[string]string, map[string]string) {
	known, byBase, ambiguous := map[string]bool{}, map[string]string{}, map[string]bool{}
	byRepo, ambiguousRepo := map[string]string{}, map[string]bool{}
	if doc == nil {
		return known, byBase, byRepo
	}
	addKey := func(target map[string]string, amb map[string]bool, raw, artID string) {
		if strings.TrimSpace(raw) == "" {
			return
		}
		key := strings.ToLower(portableBase(raw))
		if key == "" {
			return
		}
		if prev, ok := target[key]; !ok {
			target[key] = artID
		} else if prev != artID {
			amb[key] = true
		}
	}
	for _, fam := range doc.Models {
		for _, art := range fam.Artifacts {
			if art.ID == "" {
				continue
			}
			known[art.ID] = true
			for _, src := range []*catalog.RawSource{art.Sources.HF, art.Sources.ModelScope} {
				if src != nil {
					addKey(byBase, ambiguous, src.Path, art.ID)
					addKey(byRepo, ambiguousRepo, src.Repo, art.ID)
				}
			}
			if art.Sources.Polystrata != nil && art.Sources.Polystrata.GGUFSources != nil {
				g := art.Sources.Polystrata.GGUFSources
				addKey(byBase, ambiguous, g.Filename, art.ID)
				addKey(byRepo, ambiguousRepo, g.HuggingFaceRepo, art.ID)
				addKey(byRepo, ambiguousRepo, g.ModelScopeRepo, art.ID)
			}
		}
	}
	for k := range ambiguous {
		delete(byBase, k)
	}
	for k := range ambiguousRepo {
		delete(byRepo, k)
	}
	return known, byBase, byRepo
}

func ResolveCatalogBinding(candidates []string, explicitArtifactID, modelsDir string) (string, string, error) {
	var doc *catalog.RawCatalog
	if trimmed := strings.TrimSpace(modelsDir); trimmed != "" {
		var err error
		if doc, _, err = catalog.LoadFromDir(trimmed); err != nil {
			return "", "", err
		}
	} else {
		doc, _, _, _ = catalog.LoadBestCatalog()
	}
	known, byBase, byRepo := buildCatalogBindingIndex(doc)
	if aid := strings.TrimSpace(explicitArtifactID); aid != "" {
		if known[aid] {
			return aid, "catalog_matched", nil
		}
		return aid, "unmatched_local", nil
	}
	for _, cand := range candidates {
		if text := strings.TrimSpace(cand); text != "" && !strings.EqualFold(text, "local") {
			if known[text] {
				return text, "catalog_matched", nil
			}
			if aid, ok := byBase[strings.ToLower(portableBase(text))]; ok {
				return aid, "catalog_matched", nil
			}
		}
	}
	for _, cand := range candidates {
		if text := strings.TrimSpace(cand); text != "" && !strings.EqualFold(text, "local") {
			if aid, ok := byRepo[strings.ToLower(portableBase(text))]; ok {
				return aid, "catalog_matched", nil
			}
		}
	}
	fallback := safeModelSourceRef(candidates)
	return truncateRunes(cmp.Or(portableStem(fallback), fallback, "local-model"), 160), "unmatched_local", nil
}

type modelDescription struct{ title, quantization, publisher string }

func describeModel(candidates []string) modelDescription {
	trimExt := func(base string) string {
		for _, ext := range modelFileExts {
			if len(base) > len(ext) && strings.EqualFold(base[len(base)-len(ext):], ext) {
				return base[:len(base)-len(ext)]
			}
		}
		return base
	}
	hasDigit := func(s string) bool { return strings.IndexFunc(s, unicode.IsDigit) >= 0 }
	var desc modelDescription
	for _, raw := range candidates {
		text := strings.TrimSpace(raw)
		if text == "" || strings.EqualFold(text, "local") {
			continue
		}
		parts := strings.Split(strings.TrimRight(strings.ReplaceAll(text, `\`, "/"), "/"), "/")
		label := trimExt(parts[len(parts)-1])
		if !hasDigit(label) && len(parts) > 1 {
			if parent := trimExt(parts[len(parts)-2]); hasDigit(parent) {
				label = parent + " " + label
			}
		}
		if label != "" && (desc.title == "" || (hasDigit(label) && !hasDigit(desc.title)) || (hasDigit(label) == hasDigit(desc.title) && len([]rune(label)) > len([]rune(desc.title)))) {
			desc.title = label
		}
		if desc.quantization == "" {
			if m := quantTokenRe.FindStringSubmatch(portableBase(text)); m != nil {
				desc.quantization = strings.ToUpper(m[1])
				if lower := strings.ToLower(m[1]); strings.HasSuffix(lower, "bit") {
					desc.quantization = strings.ReplaceAll(lower, "-", "")
				}
			}
		}
		if desc.publisher == "" && repoRefRe.MatchString(text) {
			desc.publisher, _, _ = strings.Cut(text, "/")
		}
	}
	return modelDescription{truncateRunes(desc.title, 160), truncateRunes(desc.quantization, 64), truncateRunes(desc.publisher, 120)}
}
