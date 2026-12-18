package core

import (
	"bytes"
	"context"
	"encoding/json"
	"inferyard/internal/catalog"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"io"
	"strings"
	"sync"
)

var (
	liveCatalogMu       sync.RWMutex
	liveCatalogSnapshot *inferyard.ModelCatalogSnapshot
	cachedCatalogMu       sync.RWMutex
	cachedCatalogKey      string
	cachedCatalogRaw      *catalog.RawCatalog
	cachedEvidenceRaw     map[string][]catalog.RawEvidence
	cachedCatalogSource   string
	bundledBundleFileOnce sync.Once
	bundledBundleFilePath string
)

func cachedBundledBundleFile() string {
	bundledBundleFileOnce.Do(func() {
		bundledBundleFilePath = catalog.FindBundledBundleFile()
	})
	return bundledBundleFilePath
}

func SetLiveModelCatalogSnapshot(snap *inferyard.ModelCatalogSnapshot) {
	liveCatalogMu.Lock()
	if snap == nil {
		liveCatalogSnapshot = nil
	} else {
		cp := *snap
		liveCatalogSnapshot = &cp
	}
	bumpLiveCatalogGen()
	liveCatalogMu.Unlock()
}

func LiveModelCatalogSnapshot() *inferyard.ModelCatalogSnapshot {
	liveCatalogMu.RLock()
	defer liveCatalogMu.RUnlock()
	if liveCatalogSnapshot == nil {
		return nil
	}
	cp := *liveCatalogSnapshot
	return &cp
}

func loadBestCatalogCached() (*catalog.RawCatalog, map[string][]catalog.RawEvidence, string) {
	key := catalog.CachedBundleFingerprint() + "|" + cachedBundledBundleFile()
	cachedCatalogMu.RLock()
	if cachedCatalogRaw != nil && cachedCatalogKey == key {
		doc, ev, src := cachedCatalogRaw, cachedEvidenceRaw, cachedCatalogSource
		cachedCatalogMu.RUnlock()
		return doc, ev, src
	}
	cachedCatalogMu.RUnlock()

	doc, ev, src, err := catalog.LoadBestCatalog()
	if err != nil || doc == nil {
		return nil, nil, ""
	}
	cachedCatalogMu.Lock()
	cachedCatalogKey = key
	cachedCatalogRaw = doc
	cachedEvidenceRaw = ev
	cachedCatalogSource = src
	cachedCatalogMu.Unlock()
	return doc, ev, src
}

func loadRepoModelsOnce() (*catalog.RawCatalog, map[string][]catalog.RawEvidence) {
	doc, ev, _ := loadBestCatalogCached()
	return doc, ev
}

// BundledCatalogData returns the cached catalog definition and official evidence entries.
func BundledCatalogData() (*catalog.RawCatalog, map[string][]catalog.RawEvidence) {
	doc, ev, _ := loadBestCatalogCached()
	return doc, ev
}

// RefreshModelCatalogRemote fetches the remote catalog.bundle.json with ETag validation.
func RefreshModelCatalogRemote(ctx context.Context) catalog.RefreshResult {
	res := catalog.RefreshRemote(ctx, "", nil)
	if res.Status == "updated" {
		cachedCatalogMu.Lock()
		cachedCatalogKey = ""
		cachedCatalogRaw = nil
		cachedEvidenceRaw = nil
		cachedCatalogSource = ""
		cachedCatalogMu.Unlock()
		SetLiveModelCatalogSnapshot(nil)
	}
	return res
}

func CatalogEntryFromVariant(fam inferyard.ModelCatalogFamily, v inferyard.ModelCatalogVariant, locale string) CatalogEntry {
	note := ""
	if v.Note != nil {
		note = v.Note.ForLocale(locale)
	}
	rev := ""
	if idx := strings.Index(v.URL, "/blob/"); idx >= 0 {
		rev, _, _ = strings.Cut(v.URL[idx+len("/blob/"):], "/")
	} else if idx := strings.Index(v.URL, "/tree/"); idx >= 0 {
		rev, _, _ = strings.Cut(v.URL[idx+len("/tree/"):], "/")
	}
	family := v.Engine
	homepage := v.HomepageURL
	if v.Format == "strata_pack" {
		family = "polystrata"
		if homepage == "" {
			homepage = "https://github.com/simplexai-labs/PolyStrata"
		}
	}
	return CatalogEntry{
		ID: v.ID, Kind: CatalogModel, Format: v.Format, Title: v.Title.ForLocale(locale),
		Family: family, Publisher: v.Publisher, Architecture: fam.Architecture, Parameters: fam.Params,
		Quantization: v.Quantization, RecommendedContext: v.RecommendedContext, MinRAMBytes: v.Fit.MemUsedBytes,
		Bytes: v.DownloadBytes, HomepageURL: homepage, Summary: v.Summary.ForLocale(locale),
		URL: v.URL, MirrorLabel: v.MirrorLabel, MirrorURL: v.MirrorURL, SHA256: v.SHA256,
		Revision: rev, Platform: v.Platform, PolystrataFamily: v.PolystrataFamily,
		PolystrataModel: v.PolystrataModel, Note: note,
	}
}

func catalogEntriesFromSnapshot(snap *inferyard.ModelCatalogSnapshot, locale string) []CatalogEntry {
	var out []CatalogEntry
	for _, fam := range snap.Families {
		for _, v := range fam.Variants {
			if v.URL == "" && v.MirrorURL == "" && v.Format != "strata_pack" {
				continue
			}
			out = append(out, CatalogEntryFromVariant(fam, v, locale))
		}
	}
	return out
}

func catalogEntryFromRepoArtifact(fam catalog.RawModel, art catalog.RawArtifact, locale string) (CatalogEntry, bool) {
	urlStr, mirrorLabel, mirrorURL, homepage := catalog.ArtifactURLs(art)
	if urlStr == "" && mirrorURL == "" && art.Format != "strata_pack" {
		return CatalogEntry{}, false
	}
	var prof catalog.RawProfile
	if len(art.Profiles) > 0 {
		prof = art.Profiles[0]
	}
	note := ""
	if art.Note != nil {
		note = art.Note.ForLocale(locale)
	}
	psFam, psModel, rev := "", "", ""
	if art.Sources.Polystrata != nil {
		psFam, psModel = art.Sources.Polystrata.Family, art.Sources.Polystrata.Size
	}
	if art.Sources.HF != nil {
		rev = art.Sources.HF.Revision
	}
	family := prof.Engine
	if art.Format == "strata_pack" {
		family = "polystrata"
		if homepage == "" {
			homepage = "https://github.com/simplexai-labs/PolyStrata"
		}
	}
	return CatalogEntry{
		ID: art.ID, Kind: CatalogModel, Format: art.Format, Title: art.Title.ForLocale(locale),
		Family: family, Publisher: art.Publisher, Architecture: fam.Architecture, Parameters: fam.Params,
		Quantization: art.Quantization, RecommendedContext: prof.EffectiveRecommendedContext(), MinRAMBytes: prof.MinRAMBytes,
		Bytes: art.DownloadBytes, HomepageURL: homepage, Summary: art.Summary.ForLocale(locale),
		URL: urlStr, MirrorLabel: mirrorLabel, MirrorURL: mirrorURL, SHA256: art.SHA256,
		Revision: rev, Platform: art.Platform, PolystrataFamily: psFam, PolystrataModel: psModel, Note: note,
	}, true
}

func catalogEntriesFromRepo(repo *catalog.RawCatalog, locale string) []CatalogEntry {
	var out []CatalogEntry
	for _, fam := range repo.Models {
		for _, art := range fam.Artifacts {
			if entry, ok := catalogEntryFromRepoArtifact(fam, art, locale); ok {
				out = append(out, entry)
			}
		}
	}
	return out
}

func unifiedModelCatalogEntries() []CatalogEntry {
	locale := l10n.CurrentLocale()
	if snap := LiveModelCatalogSnapshot(); snap != nil && len(snap.Families) > 0 {
		if out := catalogEntriesFromSnapshot(snap, locale); len(out) > 0 {
			return out
		}
	}
	repo, _ := loadRepoModelsOnce()
	if repo == nil {
		return nil
	}
	return catalogEntriesFromRepo(repo, locale)
}

func decodeHardwareJSONObject(raw json.RawMessage) (map[string]any, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, false
	}
	var doc map[string]any
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil || doc == nil {
		return nil, false
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, false
	}
	return doc, true
}

// CatalogCacheFingerprint returns the current refreshed catalog.bundle.json fingerprint, or "".
func CatalogCacheFingerprint() string {
	return catalog.CachedBundleFingerprint()
}

// EvaluateBundledModelCatalog evaluates the best available local catalog (valid refreshed cache
// bundle, packaged fallback bundle, or repo models/) in pure Go without invoking the CLI.
func EvaluateBundledModelCatalog(hardwareJSON json.RawMessage) (inferyard.ModelCatalogSnapshot, bool) {
	doc, ok := decodeHardwareJSONObject(hardwareJSON)
	if !ok {
		return inferyard.ModelCatalogSnapshot{}, false
	}
	repo, evMap, src := loadBestCatalogCached()
	if repo == nil {
		return inferyard.ModelCatalogSnapshot{}, false
	}
	hw := catalog.ExtractHardwareProfileFromMap(doc)
	snap := catalog.RecommendCatalog(repo, evMap, hw, catalog.RecommendOptions{SourceKind: src})
	return snap, true
}

func recommendCatalogFromProfile(hw catalog.HardwareProfile, updateLive bool) (inferyard.ModelCatalogSnapshot, *ApiError) {
	repo, evMap, src := loadBestCatalogCached()
	if repo == nil {
		return inferyard.ModelCatalogSnapshot{}, Err("internal_error")
	}
	snap := catalog.RecommendCatalog(repo, evMap, hw, catalog.RecommendOptions{SourceKind: src})
	if updateLive {
		SetLiveModelCatalogSnapshot(&snap)
	}
	return snap, nil
}

func (s *Service) ModelCatalogForHardware(ctx context.Context, hardwareJSON json.RawMessage) (inferyard.ModelCatalogSnapshot, *ApiError) {
	if ctx != nil && ctx.Err() != nil {
		return inferyard.ModelCatalogSnapshot{}, Err("cancelled")
	}
	trimmed := bytes.TrimSpace(hardwareJSON)
	if len(trimmed) > 0 {
		doc, ok := decodeHardwareJSONObject(trimmed)
		if !ok {
			return inferyard.ModelCatalogSnapshot{}, Err("invalid_request")
		}
		return recommendCatalogFromProfile(catalog.ExtractHardwareProfileFromMap(doc), false)
	}
	diskPath := ""
	if s != nil {
		if m := s.modelsRoot(s.userSettings()); m != nil {
			diskPath = *m
		}
	}
	return recommendCatalogFromProfile(catalog.DetectLocalHardware(diskPath), true)
}
