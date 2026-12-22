package core

import (
	"cmp"
	"net/url"
	"path"
	"strings"

	"inferyard/internal/catalog"
	"inferyard/internal/engine"
)

// NormalizeModelSourceKey extracts a canonical (repoKey, relPath, isDir) tuple for supported
// Hugging Face / ModelScope URLs so revision-agnostic links (e.g. /tree/main or /resolve/main/...)
// match their pinned catalog artifacts without conflating distinct files in the same repo.
func NormalizeModelSourceKey(rawURL string) (repoKey, relPath string, isDir bool, ok bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Hostname() == "" {
		return "", "", false, false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	isHF := host == "huggingface.co" || host == "www.huggingface.co" || host == "hf-mirror.com" || host == "www.hf-mirror.com"
	isMS := host == "modelscope.cn" || host == "www.modelscope.cn"
	if !isHF && !isMS {
		return "", "", false, false
	}
	trimmed := strings.Trim(u.Path, "/")
	if trimmed == "" {
		return "", "", false, false
	}
	parts := strings.Split(trimmed, "/")
	if isMS && len(parts) > 0 && strings.EqualFold(parts[0], "models") {
		parts = parts[1:]
	}
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return "", "", false, false
	}
	repoKey = strings.ToLower(parts[0] + "/" + parts[1])
	rest := parts[2:]
	if len(rest) == 0 {
		return repoKey, "", true, true
	}
	mode := strings.ToLower(rest[0])
	switch mode {
	case "tree":
		if len(rest) <= 2 {
			return repoKey, "", true, true
		}
		return repoKey, strings.ToLower(path.Clean(strings.Join(rest[2:], "/"))), true, true
	case "files":
		if len(rest) == 1 {
			return repoKey, "", true, true
		}
		return repoKey, strings.ToLower(path.Clean(strings.Join(rest[1:], "/"))), false, true
	case "blob", "resolve":
		if len(rest) < 3 {
			return "", "", false, false
		}
		return repoKey, strings.ToLower(path.Clean(strings.Join(rest[2:], "/"))), false, true
	default:
		// ModelScope file download API: /api/v1/models/<owner>/<repo>/repo?Revision=...&FilePath=...
		return "", "", false, false
	}
}

func catalogSourceKeyMatches(catalogURL, format, rawURL string) bool {
	catalogURL, rawURL = strings.TrimSpace(catalogURL), strings.TrimSpace(rawURL)
	if catalogURL == "" || rawURL == "" {
		return false
	}
	if catalogURL == rawURL {
		return true
	}
	cRepo, cRel, cDir, cOK := NormalizeModelSourceKey(catalogURL)
	rRepo, rRel, rDir, rOK := NormalizeModelSourceKey(rawURL)
	if !cOK || !rOK || cRepo != rRepo {
		return false
	}
	wantDir := format == "directory" || cDir
	if wantDir != rDir {
		return false
	}
	return cRel == rRel
}

// CatalogURLMatches returns true when rawURL targets the same catalog artifact (either by exact URL
// or by canonical Hugging Face / ModelScope repo + relative path, ignoring branch/commit revision).
func CatalogURLMatches(urlStr, mirrorURL, format, rawURL string) bool {
	return catalogSourceKeyMatches(urlStr, format, rawURL) || catalogSourceKeyMatches(mirrorURL, format, rawURL)
}

func catalogArtifactAssetBasenames(art catalog.RawArtifact, urlStr, mirrorURL string) []string {
	var out []string
	add := func(s string) {
		s = strings.ToLower(strings.TrimSpace(s))
		if s != "" && s != "." && s != "/" && !catalogContainsFold(out, s) {
			out = append(out, s)
		}
	}
	for _, raw := range []string{urlStr, mirrorURL} {
		repoKey, relPath, isDir, ok := NormalizeModelSourceKey(raw)
		if !ok {
			continue
		}
		if art.Format == "directory" || isDir {
			if _, repo, okRepo := strings.Cut(repoKey, "/"); okRepo {
				add(repo)
			}
		} else if relPath != "" {
			add(path.Base(relPath))
		}
	}
	return out
}

func catalogContainsFold(items []string, target string) bool {
	for _, item := range items {
		if strings.EqualFold(item, target) {
			return true
		}
	}
	return false
}

func modelAssetCandidateNames(m ModelAsset) []string {
	var out []string
	add := func(s string) {
		s = strings.ToLower(strings.TrimSpace(s))
		if s != "" && s != "." && s != "/" && !catalogContainsFold(out, s) {
			out = append(out, s)
		}
	}
	add(m.Name)
	if p := strings.ReplaceAll(strings.TrimSpace(m.Path), "\\", "/"); p != "" {
		add(path.Base(strings.TrimRight(p, "/")))
	}
	return out
}

func matchCatalogProfileForAsset(m ModelAsset, engineFamily string) (catalog.RawArtifact, catalog.RawProfile, bool) {
	repo, _ := BundledCatalogData()
	if repo == nil {
		return catalog.RawArtifact{}, catalog.RawProfile{}, false
	}
	srcURL := strings.TrimSpace(m.SourceURL)
	name := strings.TrimSpace(m.Name)
	normEngine := strings.ToLower(strings.TrimSpace(engineFamily))
	pickProfile := func(art catalog.RawArtifact) (catalog.RawProfile, bool) {
		var fallback catalog.RawProfile
		hasFallback := false
		for _, p := range art.Profiles {
			pe := strings.ToLower(strings.TrimSpace(p.Engine))
			if caps, ok := engine.CapabilitiesOf(pe); ok && caps.RequiresRuntimeConfig {
				continue
			}
			if normEngine != "" && pe == normEngine {
				return p, true
			}
			if !hasFallback {
				fallback, hasFallback = p, true
			}
		}
		return fallback, hasFallback
	}
	for _, fam := range repo.Models {
		for _, art := range fam.Artifacts {
			urlStr, _, mirrorURL, _ := catalog.ArtifactURLs(art)
			matched := (srcURL != "" && CatalogURLMatches(urlStr, mirrorURL, art.Format, srcURL)) ||
				(name != "" && strings.EqualFold(name, art.ID))
			if !matched {
				continue
			}
			if prof, ok := pickProfile(art); ok {
				return art, prof, true
			}
		}
	}
	// Remote node projections and directory-scanned assets may omit SourceURL and use
	// the upstream repo name (directory) or filename (single-file). Require an unambiguous match.
	candNames := modelAssetCandidateNames(m)
	if len(candNames) == 0 {
		return catalog.RawArtifact{}, catalog.RawProfile{}, false
	}
	var uniqueArt catalog.RawArtifact
	var uniqueProf catalog.RawProfile
	matches := 0
	for _, fam := range repo.Models {
		for _, art := range fam.Artifacts {
			if m.Format != "" && art.Format != "" && !strings.EqualFold(m.Format, art.Format) {
				continue
			}
			urlStr, _, mirrorURL, _ := catalog.ArtifactURLs(art)
			bases := catalogArtifactAssetBasenames(art, urlStr, mirrorURL)
			matched := false
			for _, cn := range candNames {
				if catalogContainsFold(bases, cn) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
			if prof, ok := pickProfile(art); ok {
				uniqueArt, uniqueProf = art, prof
				matches++
				if matches > 1 {
					return catalog.RawArtifact{}, catalog.RawProfile{}, false
				}
			}
		}
	}
	if matches == 1 {
		return uniqueArt, uniqueProf, true
	}
	return catalog.RawArtifact{}, catalog.RawProfile{}, false
}

// EstimateModelAssetMemory shares the calibrated catalog memory estimation with launch drawers,
// quick launch, and backend service budget checks, falling back to EstimateModelMemoryWithArch
// for unknown models or uncalibrated/underestimated profiles.
func EstimateModelAssetMemory(m ModelAsset, engineFamily string, contextSize int64, kvFactor float64) (weightsGB, kvGB, totalGB float64, ok bool) {
	mb := m.EffectiveMemoryBytes()
	sizeBytes := int64Val(mb)
	if art, prof, found := matchCatalogProfileForAsset(m, engineFamily); found {
		dlBytes := cmp.Or(art.DownloadBytes, sizeBytes)
		if w, kv, tot, calOK := catalog.EstimateCalibratedModelMemoryGB(
			dlBytes, prof.EstimatedMemBytes, prof.EffectiveRecommendedContext(), contextSize,
			catalog.ExtraArgsKVFactor(prof.Engine, prof.RecommendedArgs), kvFactor,
		); calOK {
			return w, kv, tot, true
		}
	}
	if sizeBytes <= 0 {
		return 0, 0, 0, false
	}
	return catalog.EstimateModelMemoryWithArch(sizeBytes, contextSize, kvFactor, m.KVArch())
}
