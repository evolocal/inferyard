package core

import (
	"cmp"
	"net/url"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"inferyard/internal/catalog"
	"inferyard/internal/engine"
	"inferyard/studio/internal/inferyard"
)

const catalogFingerprintStatInterval = 500 * time.Millisecond

var (
	catalogFingerprintMu        sync.RWMutex
	catalogFingerprintDir       string
	catalogFingerprintValue     string
	catalogFingerprintCheckedAt time.Time
	catalogFingerprintStatCount atomic.Int64

	catalogArtifactIdxMu  sync.RWMutex
	catalogArtifactIdxPtr *catalog.RawCatalog
	catalogArtifactIdx    *catalogArtifactIndex
)

type catalogNormalizedSourceKey struct {
	repo  string
	rel   string
	isDir bool
}

type catalogArtifactIndex struct {
	artifacts  []catalog.RawArtifact
	byID       map[string][]int
	byExactURL map[string][]int
	byNormKey  map[catalogNormalizedSourceKey][]int
	byBaseName map[string][]int
}

func CatalogFingerprintStatCount() int64 {
	return catalogFingerprintStatCount.Load()
}

func cachedCatalogBundleFingerprint() string {
	dir := catalog.CacheDir()
	now := time.Now()
	catalogFingerprintMu.RLock()
	hit := catalogFingerprintDir == dir && !catalogFingerprintCheckedAt.IsZero() && now.Sub(catalogFingerprintCheckedAt) < catalogFingerprintStatInterval
	val := catalogFingerprintValue
	catalogFingerprintMu.RUnlock()
	if hit {
		return val
	}
	catalogFingerprintMu.Lock()
	defer catalogFingerprintMu.Unlock()
	now = time.Now()
	if catalogFingerprintDir == dir && !catalogFingerprintCheckedAt.IsZero() && now.Sub(catalogFingerprintCheckedAt) < catalogFingerprintStatInterval {
		return catalogFingerprintValue
	}
	catalogFingerprintStatCount.Add(1)
	val = catalog.CachedBundleFingerprint()
	catalogFingerprintDir, catalogFingerprintValue, catalogFingerprintCheckedAt = dir, val, now
	return val
}

func invalidateBestCatalogCache() {
	catalogFingerprintMu.Lock()
	catalogFingerprintDir, catalogFingerprintValue, catalogFingerprintCheckedAt = "", "", time.Time{}
	catalogFingerprintMu.Unlock()
	cachedCatalogMu.Lock()
	cachedCatalogKey, cachedCatalogRaw, cachedEvidenceRaw, cachedCatalogSource = "", nil, nil, ""
	cachedCatalogMu.Unlock()
	catalogArtifactIdxMu.Lock()
	catalogArtifactIdxPtr, catalogArtifactIdx = nil, nil
	catalogArtifactIdxMu.Unlock()
	SetLiveModelCatalogSnapshot(nil)
}

func buildCatalogArtifactIndex(repo *catalog.RawCatalog) *catalogArtifactIndex {
	idx := &catalogArtifactIndex{
		byID:       map[string][]int{},
		byExactURL: map[string][]int{},
		byNormKey:  map[catalogNormalizedSourceKey][]int{},
		byBaseName: map[string][]int{},
	}
	addInt := func(m map[string][]int, k string, v int) {
		if k == "" {
			return
		}
		if list := m[k]; len(list) > 0 && list[len(list)-1] == v {
			return
		}
		m[k] = append(m[k], v)
	}
	addNorm := func(k catalogNormalizedSourceKey, v int) {
		if list := idx.byNormKey[k]; len(list) > 0 && list[len(list)-1] == v {
			return
		}
		idx.byNormKey[k] = append(idx.byNormKey[k], v)
	}
	for _, fam := range repo.Models {
		for _, art := range fam.Artifacts {
			pos := len(idx.artifacts)
			idx.artifacts = append(idx.artifacts, art)
			addInt(idx.byID, strings.ToLower(strings.TrimSpace(art.ID)), pos)
			urlStr, _, mirrorURL, _ := catalog.ArtifactURLs(art)
			for _, raw := range []string{strings.TrimSpace(urlStr), strings.TrimSpace(mirrorURL)} {
				if raw == "" {
					continue
				}
				addInt(idx.byExactURL, raw, pos)
				if repoKey, relPath, isDir, ok := NormalizeModelSourceKey(raw); ok {
					wantDir := art.Format == "directory" || isDir
					addNorm(catalogNormalizedSourceKey{repo: repoKey, rel: relPath, isDir: wantDir}, pos)
				}
			}
			for _, base := range catalogArtifactAssetBasenames(art, urlStr, mirrorURL) {
				addInt(idx.byBaseName, strings.ToLower(base), pos)
			}
		}
	}
	return idx
}

func getCatalogArtifactIndex(repo *catalog.RawCatalog) *catalogArtifactIndex {
	if repo == nil {
		return nil
	}
	catalogArtifactIdxMu.RLock()
	if catalogArtifactIdxPtr == repo && catalogArtifactIdx != nil {
		idx := catalogArtifactIdx
		catalogArtifactIdxMu.RUnlock()
		return idx
	}
	catalogArtifactIdxMu.RUnlock()
	idx := buildCatalogArtifactIndex(repo)
	catalogArtifactIdxMu.Lock()
	if catalogArtifactIdxPtr == repo && catalogArtifactIdx != nil {
		idx = catalogArtifactIdx
	} else {
		catalogArtifactIdxPtr, catalogArtifactIdx = repo, idx
	}
	catalogArtifactIdxMu.Unlock()
	return idx
}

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
	idx := getCatalogArtifactIndex(repo)
	if idx == nil {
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
	bestPos := -1
	var bestProf catalog.RawProfile
	consider := func(positions []int) {
		for _, pos := range positions {
			if bestPos >= 0 && pos >= bestPos {
				continue
			}
			if prof, ok := pickProfile(idx.artifacts[pos]); ok {
				bestPos, bestProf = pos, prof
			}
		}
	}
	if srcURL != "" {
		consider(idx.byExactURL[srcURL])
		if rRepo, rRel, rDir, rOK := NormalizeModelSourceKey(srcURL); rOK {
			consider(idx.byNormKey[catalogNormalizedSourceKey{repo: rRepo, rel: rRel, isDir: rDir}])
		}
	}
	if name != "" {
		consider(idx.byID[strings.ToLower(name)])
	}
	if bestPos >= 0 {
		return idx.artifacts[bestPos], bestProf, true
	}
	candNames := modelAssetCandidateNames(m)
	if len(candNames) == 0 {
		return catalog.RawArtifact{}, catalog.RawProfile{}, false
	}
	var uniqueArt catalog.RawArtifact
	var uniqueProf catalog.RawProfile
	seenPos := map[int]bool{}
	matches := 0
	for _, cn := range candNames {
		for _, pos := range idx.byBaseName[strings.ToLower(cn)] {
			if seenPos[pos] {
				continue
			}
			seenPos[pos] = true
			art := idx.artifacts[pos]
			if m.Format != "" && art.Format != "" && !strings.EqualFold(m.Format, art.Format) {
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

const splashHotKVCacheCapGB = 1.0

func applyEngineKVMemoryCap(engineFamily string, weightsGB, kvGB, totalGB float64) (float64, float64, float64) {
	if strings.EqualFold(strings.TrimSpace(engineFamily), "splash") && kvGB > splashHotKVCacheCapGB {
		kvGB = splashHotKVCacheCapGB
		totalGB = roundMemoryGB(max(0.1, weightsGB+kvGB))
	}
	return weightsGB, kvGB, totalGB
}

func EstimateModelAssetMemory(m ModelAsset, engineFamily string, contextSize int64, kvFactor float64) (weightsGB, kvGB, totalGB float64, ok bool) {
	mb := m.EffectiveMemoryBytes()
	sizeBytes := int64Val(mb)
	if art, prof, found := matchCatalogProfileForAsset(m, engineFamily); found {
		dlBytes := cmp.Or(art.DownloadBytes, sizeBytes)
		if w, kv, tot, calOK := catalog.EstimateCalibratedModelMemoryGB(
			dlBytes, prof.EstimatedMemBytes, prof.EffectiveRecommendedContext(), contextSize,
			ExtraArgsKVFactor(prof.Engine, prof.RecommendedArgs), kvFactor,
		); calOK {
			w, kv, tot = applyEngineKVMemoryCap(engineFamily, w, kv, tot)
			return w, kv, tot, true
		}
	}
	if sizeBytes <= 0 {
		return 0, 0, 0, false
	}
	w, kv, tot, estOK := catalog.EstimateModelMemoryWithArch(sizeBytes, contextSize, kvFactor, m.KVArch())
	if !estOK {
		return 0, 0, 0, false
	}
	w, kv, tot = applyEngineKVMemoryCap(engineFamily, w, kv, tot)
	return w, kv, tot, true
}

func EstimateCatalogVariantLaunchGB(m ModelAsset, v inferyard.ModelCatalogVariant, engineFamily string, contextSize int64, kvFactor float64) float64 {
	fam := cmp.Or(strings.TrimSpace(engineFamily), CatalogVariantEngineFamily(v))
	fit := v.HardwareFit()
	if fit.Level == catalog.FitHybrid {
		return v.EstimatedLaunchGBFor(contextSize, kvFactor)
	}
	if int64Val(m.EffectiveMemoryBytes()) <= 0 && v.DownloadBytes > 0 {
		sz := v.DownloadBytes
		m.SizeBytes = &sz
	}
	if strings.TrimSpace(m.SourceURL) == "" {
		m.SourceURL = cmp.Or(v.URL, v.MirrorURL)
	}
	if strings.TrimSpace(m.Name) == "" {
		m.Name = v.ID
	}
	if _, _, total, ok := EstimateModelAssetMemory(m, fam, contextSize, kvFactor); ok && total > 0 {
		return total
	}
	return v.EstimatedLaunchGBFor(contextSize, kvFactor)
}
