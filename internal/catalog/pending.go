package catalog

import (
	"sort"
	"strings"
)

// PendingCatalogItem mirrors one item produced by `cli/src/inferyard/catalog/curation.py:list_pending`.
type PendingCatalogItem struct {
	FamilyID      string `json:"family_id"`
	FamilyTitle   string `json:"family_title"`
	ArtifactID    string `json:"artifact_id"`
	Format        string `json:"format"`
	Quantization  string `json:"quantization"`
	Engine        string `json:"engine"`
	DownloadBytes int64  `json:"download_bytes"`
	QualityRank   int    `json:"quality_rank"`
	URL           string `json:"url"`
	MirrorURL     string `json:"mirror_url"`
	SHA256        string `json:"sha256"`
}

// PendingReport mirrors the details payload of `inferyard catalog pending`.
type PendingReport struct {
	Suite   string               `json:"suite"`
	Count   int                  `json:"count"`
	Pending []PendingCatalogItem `json:"pending"`
}

// ListPending loads the catalog (from modelsDir when non-empty, or LoadBestCatalog otherwise)
// and lists active artifacts missing thinking-on benchmark evidence for suite, sorted by quality_rank desc.
func ListPending(modelsDir, platform, suite string) (PendingReport, error) {
	var (
		cat   *RawCatalog
		evMap map[string][]RawEvidence
		err   error
	)
	if strings.TrimSpace(modelsDir) != "" {
		cat, evMap, err = LoadFromDir(modelsDir)
	} else {
		cat, evMap, _, err = LoadBestCatalog()
	}
	if err != nil {
		return PendingReport{}, err
	}
	return ListPendingFromCatalog(cat, evMap, platform, suite), nil
}

// ListPendingFromCatalog computes PendingReport from an already-loaded catalog and evidence map.
func ListPendingFromCatalog(cat *RawCatalog, evidence map[string][]RawEvidence, platform, suite string) PendingReport {
	targetSuite := strings.TrimSpace(suite)
	if targetSuite == "" {
		targetSuite = "zh-core"
	}
	targetPlatform := strings.TrimSpace(platform)
	items := []PendingCatalogItem{}
	if cat == nil {
		return PendingReport{Suite: targetSuite, Count: 0, Pending: items}
	}
	for _, fam := range cat.Models {
		if fam.Status != "" && fam.Status != "active" {
			continue
		}
		for _, art := range fam.Artifacts {
			if hasSuiteEvidence(evidence[art.ID], targetSuite, RecommendationReasoningMode) {
				continue
			}
			var profile RawProfile
			if len(art.Profiles) > 0 {
				profile = art.Profiles[0]
			}
			if targetPlatform != "" && !platformAllowedForArtifact(art, profile, targetPlatform) {
				continue
			}
			items = append(items, buildPendingCatalogItem(fam, art, profile))
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		return items[i].QualityRank > items[j].QualityRank
	})
	return PendingReport{
		Suite:   targetSuite,
		Count:   len(items),
		Pending: items,
	}
}

func hasSuiteEvidence(entries []RawEvidence, suite, mode string) bool {
	for _, ev := range entries {
		if ev.Suite == suite && ev.ReasoningMode == mode && IsValidEvidenceEntry(ev) {
			return true
		}
	}
	return false
}

func platformAllowedForArtifact(art RawArtifact, profile RawProfile, platform string) bool {
	if len(profile.Platforms) > 0 {
		_, ok := profile.Platforms[platform]
		return ok
	}
	artPlat := strings.ToLower(strings.TrimSpace(art.Platform))
	switch {
	case strings.HasPrefix(artPlat, "darwin"):
		return platform == "Darwin"
	case strings.HasPrefix(artPlat, "linux"):
		return platform == "Linux"
	case strings.HasPrefix(artPlat, "windows"):
		return platform == "Windows"
	default:
		return true
	}
}

func buildPendingCatalogItem(fam RawModel, art RawArtifact, profile RawProfile) PendingCatalogItem {
	urlStr, _, mirrorURL, _ := ArtifactURLs(art)
	engine := profile.Engine
	if engine == "" {
		engine = "llama-cpp"
	}
	return PendingCatalogItem{
		FamilyID:      fam.ID,
		FamilyTitle:   fam.Title,
		ArtifactID:    art.ID,
		Format:        art.Format,
		Quantization:  art.Quantization,
		Engine:        engine,
		DownloadBytes: art.DownloadBytes,
		QualityRank:   profile.QualityRank,
		URL:           urlStr,
		MirrorURL:     mirrorURL,
		SHA256:        art.SHA256,
	}
}
