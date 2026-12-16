package pages

import (
	"cmp"
	"net/url"
	"path"
	"regexp"
	"strings"

	"inferyard/studio/internal/core"
)

var (
	modelParamSizeRe = regexp.MustCompile(`(?i)(?:^|[-_.\s])(\d+(?:\.\d+)?[BM])(?:$|[-_.\s])`)
	modelBrandCanon  = map[string]string{
		"qwen": "Qwen", "qwen2": "Qwen2", "qwen2.5": "Qwen2.5", "qwen3": "Qwen3",
		"llama": "Llama", "llama3": "Llama 3", "bonsai": "Bonsai", "ternary-bonsai": "Ternary-Bonsai",
		"smollm2": "SmolLM2", "deepseek": "DeepSeek", "deepseek2": "DeepSeek2",
		"gemma": "Gemma", "gemma2": "Gemma 2", "gemma3": "Gemma 3",
		"mistral": "Mistral", "phi": "Phi", "phi3": "Phi-3", "phi4": "Phi-4", "lfm2": "LFM2",
	}
)

func formatModelBrandArch(arch string) string {
	trimmed := strings.TrimSpace(arch)
	if trimmed == "" {
		return ""
	}
	if pretty, ok := modelBrandCanon[strings.ToLower(trimmed)]; ok {
		return pretty
	}
	return trimmed
}

func modelCatalogRepoSlug(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if strings.EqualFold(u.Host, "modelscope.cn") && len(parts) >= 3 && parts[0] == "models" {
		return parts[1] + "/" + parts[2]
	}
	if len(parts) >= 2 {
		return parts[0] + "/" + parts[1]
	}
	return u.Host
}

func modelSourceHostLabel(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return ""
	}
	switch host := strings.ToLower(u.Host); {
	case strings.Contains(host, "huggingface.co"):
		return "Hugging Face"
	case strings.Contains(host, "modelscope.cn"):
		return "ModelScope"
	default:
		return u.Host
	}
}

type modelHomepageLink struct {
	URL         string
	SourceLabel string
}

func modelHomepageSourceKey(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return ""
	}
	switch host := strings.ToLower(u.Host); {
	case strings.Contains(host, "huggingface.co"):
		return core.DownloadSourceHuggingFace
	case strings.Contains(host, "modelscope.cn"):
		return core.DownloadSourceModelScope
	default:
		return ""
	}
}

func appendModelHomepageLink(links []modelHomepageLink, rawURL, sourceLabel string) []modelHomepageLink {
	cleanURL := strings.TrimSpace(rawURL)
	if cleanURL == "" {
		return links
	}
	sourceLabel = cmp.Or(sourceLabel, modelSourceHostLabel(cleanURL))
	normURL, sourceKey := strings.TrimRight(strings.ToLower(cleanURL), "/"), modelHomepageSourceKey(cleanURL)
	for _, existing := range links {
		if strings.TrimRight(strings.ToLower(existing.URL), "/") == normURL || (sourceKey != "" && modelHomepageSourceKey(existing.URL) == sourceKey) {
			return links
		}
	}
	return append(links, modelHomepageLink{URL: cleanURL, SourceLabel: sourceLabel})
}

func modelCatalogHomepages(entry core.CatalogEntry, preferredSource string) []modelHomepageLink {
	var links []modelHomepageLink
	activeURL, activeLabel := modelCatalogSource(entry, preferredSource)
	if repo := modelCatalogRepoURL(activeURL); repo != "" {
		links = appendModelHomepageLink(links, repo, activeLabel)
	}
	if repo := modelCatalogRepoURL(entry.URL); repo != "" {
		links = appendModelHomepageLink(links, repo, cmp.Or(modelSourceHostLabel(repo), "Hugging Face"))
	}
	if entry.MirrorURL != "" {
		if repo := modelCatalogRepoURL(entry.MirrorURL); repo != "" {
			links = appendModelHomepageLink(links, repo, modelCatalogMirrorLabel(entry))
		}
	}
	if len(links) == 0 && entry.HomepageURL != "" {
		links = appendModelHomepageLink(links, entry.HomepageURL, modelSourceHostLabel(entry.HomepageURL))
	}
	return links
}

func (s *viewState) matchCatalogEntryForModel(m core.ModelAsset) (core.CatalogEntry, bool) {
	return s.cachedMatchCatalogEntryForModel(m)
}

func appendModelSourceLink(links []modelHomepageLink, matched **core.CatalogEntry, rawURL string) []modelHomepageLink {
	if repo := modelCatalogRepoURL(rawURL); repo != "" {
		links = appendModelHomepageLink(links, repo, modelSourceHostLabel(repo))
	}
	if *matched == nil {
		if entry, ok := core.CatalogEntryByURL(rawURL); ok {
			e := entry
			*matched = &e
		}
	}
	return links
}

func (s *viewState) finalizeModelHomepages(m core.ModelAsset, preferredSource string, links []modelHomepageLink, matched *core.CatalogEntry) ([]modelHomepageLink, *core.CatalogEntry) {
	if matched == nil {
		if entry, ok := s.matchCatalogEntryForModel(m); ok {
			e := entry
			matched = &e
		}
	}
	if matched != nil {
		for _, link := range modelCatalogHomepages(*matched, preferredSource) {
			links = appendModelHomepageLink(links, link.URL, link.SourceLabel)
		}
	}
	return links, matched
}

func (s *viewState) installedModelHomepages(m core.ModelAsset, preferredSource string) (links []modelHomepageLink, matched *core.CatalogEntry) {
	if m.SourceURL != "" {
		links = appendModelSourceLink(links, &matched, m.SourceURL)
	}
	for _, task := range s.downloads {
		if task.Kind != "model" || !modelAssetMatchesOutDir(m.Path, task.OutDir) {
			continue
		}
		for _, src := range []string{task.SourceUrl, task.RequestedSourceUrl} {
			if modelCatalogRepoURL(src) != "" {
				links = appendModelSourceLink(links, &matched, src)
			}
		}
	}
	return s.finalizeModelHomepages(m, preferredSource, links, matched)
}

func (s *viewState) remoteInstalledModelHomepages(node core.NodeSnapshot, m core.ModelAsset, preferredSource string) (links []modelHomepageLink, matched *core.CatalogEntry) {
	if m.SourceURL != "" {
		links = appendModelSourceLink(links, &matched, m.SourceURL)
	}
	if len(links) == 0 {
		for i := len(node.Downloads) - 1; i >= 0; i-- {
			task := node.Downloads[i]
			if task.Kind == "model" && task.State == "done" && remoteModelAssetMatchesOutPath(m.Path, task.OutPath) && modelCatalogRepoURL(task.SourceURL) != "" {
				links = appendModelSourceLink(links, &matched, task.SourceURL)
				break
			}
		}
	}
	return s.finalizeModelHomepages(m, preferredSource, links, matched)
}

func remoteModelAssetMatchesOutPath(assetPath, outPath string) bool {
	norm := func(raw string) string {
		return strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/"), "/")
	}
	a, o := norm(assetPath), norm(outPath)
	if a == "" || o == "" {
		return false
	}
	if strings.EqualFold(a, o) {
		return true
	}
	if len(o) >= 2 && o[1] == ':' {
		return strings.HasPrefix(strings.ToLower(a), strings.ToLower(o)+"/")
	}
	return strings.HasPrefix(a, o+"/")
}

func inferModelParamBadge(name string) string {
	if m := modelParamSizeRe.FindStringSubmatch(name); len(m) >= 2 {
		return strings.ToUpper(m[1])
	}
	return ""
}

func inferModelQuantBadge(name string) string {
	upper := strings.ToUpper(name)
	for _, tag := range []string{
		"PTQ1_0", "PQ2_0", "IQ2_XXS", "IQ3_XXS", "IQ4_XS",
		"Q2_K", "Q3_K_XL", "Q3_K_M", "Q4_K_M", "Q4_K_S", "Q4_0",
		"Q5_K_M", "Q5_K_S", "Q6_K", "Q8_0", "FP16", "BF16", "4BIT", "4-BIT", "8BIT", "8-BIT",
	} {
		if strings.Contains(upper, tag) {
			if tag == "4BIT" {
				return "4-bit"
			}
			if tag == "8BIT" {
				return "8-bit"
			}
			return tag
		}
	}
	return ""
}

func localModelParentDirName(p string) string {
	cleaned := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(p), `\`, "/"), "/")
	if cleaned == "" {
		return ""
	}
	if dir := path.Dir(cleaned); dir != "" && dir != "." && dir != "/" {
		if base := path.Base(dir); base != "" && base != "." && base != "/" {
			return base
		}
	}
	return ""
}
