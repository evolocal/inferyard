package catalog

import (
	"path"
	"strings"
)

type matrixPlanState struct {
	budget               *int64
	plannedDownloadBytes int64
	plan                 MatrixPlan
	acquireList          []AcquireItem
	skipped              []SkippedArtifact
}

func baseNameCrossOS(raw string) string {
	norm := strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/")
	norm = strings.TrimRight(norm, "/")
	if norm == "" {
		return ""
	}
	return strings.ToLower(path.Base(norm))
}

func expectedArtifactFilenames(art RawArtifact) map[string]bool {
	names := map[string]bool{}
	if art.Sources.HF != nil {
		if b := baseNameCrossOS(art.Sources.HF.Path); b != "" {
			names[b] = true
		}
	}
	if art.Sources.ModelScope != nil {
		if b := baseNameCrossOS(art.Sources.ModelScope.Path); b != "" {
			names[b] = true
		}
	}
	if art.Sources.Polystrata != nil && art.Sources.Polystrata.GGUFSources != nil {
		if b := baseNameCrossOS(art.Sources.Polystrata.GGUFSources.Filename); b != "" {
			names[b] = true
		}
	}
	return names
}

func matchesScannedFilenameAndSize(
	model map[string]any,
	rawPath string,
	wantedNames map[string]bool,
	expectedBytes int64,
) bool {
	if len(wantedNames) == 0 || expectedBytes <= 0 {
		return false
	}
	matchedName := false
	if b := baseNameCrossOS(rawPath); b != "" && wantedNames[b] {
		matchedName = true
	}
	if !matchedName {
		if name := strings.TrimSpace(asString(model["name"])); name != "" {
			if b := baseNameCrossOS(name); b != "" && wantedNames[b] {
				matchedName = true
			}
		}
	}
	if !matchedName {
		return false
	}
	scannedBytes := optInt64(model["size_bytes"])
	return scannedBytes != nil && *scannedBytes == expectedBytes
}

func matchScannedModel(art RawArtifact, assetsScan map[string]any) string {
	if assetsScan == nil {
		return ""
	}
	sha := strings.ToLower(art.SHA256)
	urlStr, _, mirrorURL, _ := ArtifactURLs(art)
	wantedURLs := map[string]bool{}
	if urlStr != "" {
		wantedURLs[urlStr] = true
	}
	if mirrorURL != "" {
		wantedURLs[mirrorURL] = true
	}
	wantedNames := expectedArtifactFilenames(art)
	for _, model := range mapSlice(assetsScan["models"]) {
		if avail, ok := model["available"].(bool); ok && !avail {
			continue
		}
		rawPath := asString(model["path"])
		if rawPath == "" {
			continue
		}
		if sha != "" && strings.ToLower(asString(model["sha256"])) == sha {
			return rawPath
		}
		if len(wantedURLs) > 0 && wantedURLs[asString(model["source_url"])] {
			return rawPath
		}
		if matchesScannedFilenameAndSize(model, rawPath, wantedNames, art.DownloadBytes) {
			return rawPath
		}
	}
	return ""
}

func matchScannedEngine(engineFamily string, assetsScan map[string]any) MatrixPlanEngine {
	if assetsScan != nil {
		for _, eng := range mapSlice(assetsScan["engines"]) {
			if asString(eng["family"]) == engineFamily {
				if p := asString(eng["path"]); p != "" {
					name := asString(eng["name"])
					if name == "" {
						name = engineFamily
					}
					return MatrixPlanEngine{Name: name, Path: p, Family: engineFamily}
				}
			}
		}
	}
	return MatrixPlanEngine{
		Name:   engineFamily,
		Path:   "<install:" + engineFamily + ">",
		Family: engineFamily,
	}
}

func resolvePlanModelPath(art RawArtifact, assetsScan map[string]any, state *matrixPlanState) (string, bool) {
	if localPath := matchScannedModel(art, assetsScan); localPath != "" {
		return localPath, true
	}
	dlBytes := art.DownloadBytes
	if state.budget != nil && state.plannedDownloadBytes+dlBytes > *state.budget {
		state.skipped = append(state.skipped, SkippedArtifact{
			ArtifactID: art.ID,
			Reason:     "disk_budget_exceeded",
		})
		return "", false
	}
	state.plannedDownloadBytes += dlBytes
	urlStr, _, mirrorURL, _ := ArtifactURLs(art)
	state.acquireList = append(state.acquireList, AcquireItem{
		ArtifactID:    art.ID,
		Format:        art.Format,
		DownloadBytes: dlBytes,
		URL:           urlStr,
		MirrorURL:     mirrorURL,
		SHA256:        art.SHA256,
	})
	return "<acquire:" + art.ID + ">", true
}

func planSingleArtifact(
	art RawArtifact,
	entries []RawEvidence,
	hw HardwareProfile,
	assetsScan map[string]any,
	state *matrixPlanState,
) {
	if hasSuiteEvidence(entries, state.plan.Suite, state.plan.ReasoningMode) {
		return
	}
	var profile RawProfile
	if len(art.Profiles) > 0 {
		profile = art.Profiles[0]
	}
	engine := profile.Engine
	if engine == "" {
		engine = "llama-cpp"
	}
	engineFamily := engine
	if engine == "strata" || engine == "strata-poly" {
		engineFamily = "strata"
	}
	fit := EvaluateArtifactFit(art, profile, hw)
	if fit.Level == FitIncompatible {
		state.skipped = append(state.skipped, SkippedArtifact{
			ArtifactID: art.ID,
			Reason:     fit.ReasonCode,
		})
		return
	}
	localPath, ok := resolvePlanModelPath(art, assetsScan, state)
	if !ok {
		return
	}
	groupID := curationSlugRE.ReplaceAllString(strings.ToLower(art.ID), "-")
	if len(groupID) > 64 {
		groupID = groupID[:64]
	}
	ctxSize := profile.EffectiveRecommendedContext()
	if ctxSize <= 0 {
		ctxSize = defaultRecommendedContext
	}
	state.plan.Groups = append(state.plan.Groups, MatrixPlanGroup{
		ID:           groupID,
		Engines:      []MatrixPlanEngine{matchScannedEngine(engineFamily, assetsScan)},
		Models:       []MatrixPlanModel{{Name: art.ID, Path: localPath}},
		ContextSizes: []int64{ctxSize},
	})
}
