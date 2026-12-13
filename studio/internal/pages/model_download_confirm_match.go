package pages

import (
	"cmp"
	"strings"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
)

func (s *viewState) hasInFlightCompatibleEngine(
	intent modelDownloadIntent,
	model core.ModelAsset,
	needsMLXVLM bool,
	families []core.EngineFamilyCatalog,
) bool {
	if intent.Remote {
		for _, task := range intent.Node.Downloads {
			if !terminal(task.State) && (isEngineDownloadKind(task.Kind) || task.Kind == "engine_install") {
				if s.remoteEngineTaskMatchesModel(intent.Node, task, model, needsMLXVLM, families) {
					return true
				}
			}
		}
		return false
	}
	for _, task := range s.downloads {
		if !terminal(task.State) && (isEngineDownloadKind(task.Kind) || task.Kind == "engine_install") {
			if s.localEngineTaskMatchesModel(task, model, needsMLXVLM, families) {
				return true
			}
		}
	}
	return false
}

func buildMatchesSourceURL(b core.EnginePlatformBuild, src string) bool {
	if strings.EqualFold(b.PrimaryURL(), src) {
		return true
	}
	for _, art := range b.Artifacts {
		if strings.EqualFold(art.URL, src) {
			return true
		}
	}
	return false
}

func findCatalogEngineByIdentity(families []core.EngineFamilyCatalog, familyID, releaseID, buildID string) (core.EngineAsset, bool) {
	for _, fam := range families {
		if fam.ID != familyID {
			continue
		}
		for _, rel := range fam.Releases {
			if rel.ID != releaseID {
				continue
			}
			for _, b := range rel.Builds {
				if b.ID == buildID {
					return engineForBuild(fam.ID, rel, b), true
				}
			}
		}
	}
	return core.EngineAsset{}, false
}

func findCatalogEngineBySourceURL(families []core.EngineFamilyCatalog, src string) (core.EngineAsset, bool) {
	for _, fam := range families {
		for _, rel := range fam.Releases {
			for _, b := range rel.Builds {
				if buildMatchesSourceURL(b, src) {
					return engineForBuild(fam.ID, rel, b), true
				}
			}
		}
	}
	return core.EngineAsset{}, false
}

func catalogEngineAssetForTask(families []core.EngineFamilyCatalog, reqIdentity, sourceURL string) (core.EngineAsset, bool) {
	if parts := strings.Split(strings.TrimSpace(reqIdentity), ":"); len(parts) == 3 {
		if asset, ok := findCatalogEngineByIdentity(families, parts[0], parts[1], parts[2]); ok {
			return asset, true
		}
	}
	if src := strings.TrimSpace(sourceURL); src != "" {
		return findCatalogEngineBySourceURL(families, src)
	}
	return core.EngineAsset{}, false
}

func inferEngineAssetFromText(kind, name, sourceURL string) core.EngineAsset {
	hay := strings.ToLower(name + " " + sourceURL)
	eng := core.EngineAsset{Name: name, Path: sourceURL}
	switch {
	case kind == "polystrata" || strings.Contains(hay, "polystrata"):
		eng.Family = inferyard.PolystrataFamily
	case kind == core.ManagedStrataInstallMode || strings.Contains(hay, "strata"):
		eng.Family = inferyard.StrataFamily
	case strings.Contains(hay, "mlx-lm") || strings.Contains(hay, "mlx-vlm"):
		eng.Family = "mlx-lm"
	case strings.Contains(hay, "omlx"):
		eng.Family = "omlx"
	case strings.Contains(hay, "vllm"):
		eng.Family = "vllm"
	case strings.Contains(hay, "ninfer"):
		eng.Family = "ninfer"
	case strings.Contains(hay, "llama"):
		eng.Family = "llama-cpp"
		if strings.Contains(hay, "prism") {
			eng.Distribution = "PrismML"
		}
	}
	return eng
}

func textMentionsMLX(text string) bool {
	hay := strings.ToLower(text)
	return strings.Contains(hay, "mlx-lm") || strings.Contains(hay, "mlx-vlm")
}

func hasMLXEngineNamed(list []core.EngineAsset, name string) bool {
	if name == "" {
		return false
	}
	for _, eng := range list {
		if eng.Name == name && strings.EqualFold(eng.Family, "mlx-lm") {
			return true
		}
	}
	return false
}

func (s *viewState) localEngineTaskMatchesModel(
	task core.DownloadTask,
	model core.ModelAsset,
	needsMLXVLM bool,
	families []core.EngineFamilyCatalog,
) bool {
	if (task.Kind == "engine" || task.Kind == "engine_install") && !s.downloadTaskInCurrentWorkspace(task) {
		return false
	}
	if needsMLXVLM {
		if textMentionsMLX(task.RequestedSourceUrl + " " + task.DisplayName + " " + task.OutName + " " + task.SourceUrl) {
			return true
		}
		return task.Kind == "engine_update" && hasMLXEngineNamed(s.registry.Engines, task.OutName)
	}
	if synth, ok := catalogEngineAssetForTask(families, task.RequestedSourceUrl, task.SourceUrl); ok {
		return core.CompatibleStandaloneEngine(model, synth)
	}
	synth := inferEngineAssetFromText(task.Kind, cmp.Or(task.DisplayName, task.OutName), task.SourceUrl)
	return synth.Family != "" && core.CompatibleStandaloneEngine(model, synth)
}

func (s *viewState) remoteTaskMatchesMLXVLM(
	node core.NodeSnapshot,
	task core.RemoteDownloadTask,
	req core.NodeDownloadStartRequest,
	tracked bool,
) bool {
	if tracked && strings.EqualFold(req.Family, "mlx-lm") {
		return true
	}
	if textMentionsMLX(task.Title + " " + task.SourceURL) {
		return true
	}
	targetEng := s.nodes.engineUpdateTargets[node.Record.NodeID][task.TaskID]
	return targetEng != "" && hasMLXEngineNamed(core.ProjectNodeRegistry(node).Engines, targetEng)
}

func remoteTaskCatalogIdentity(req core.NodeDownloadStartRequest, tracked bool) string {
	if tracked && req.Family != "" && req.ReleaseID != "" && req.BuildID != "" {
		return req.Family + ":" + req.ReleaseID + ":" + req.BuildID
	}
	return ""
}

func (s *viewState) remoteEngineTaskMatchesModel(
	node core.NodeSnapshot,
	task core.RemoteDownloadTask,
	model core.ModelAsset,
	needsMLXVLM bool,
	families []core.EngineFamilyCatalog,
) bool {
	req, tracked := s.nodes.downloadRequests[node.Record.NodeID][task.TaskID]
	if needsMLXVLM {
		return s.remoteTaskMatchesMLXVLM(node, task, req, tracked)
	}
	reqIdentity := remoteTaskCatalogIdentity(req, tracked)
	if synth, ok := catalogEngineAssetForTask(families, reqIdentity, cmp.Or(task.SourceURL, req.SourceURL)); ok {
		return core.CompatibleStandaloneEngine(model, synth)
	}
	if tracked && req.Family != "" {
		synth := core.EngineAsset{
			Family: req.Family, Version: req.ReleaseID,
			Name: cmp.Or(req.Title, task.Title), Path: cmp.Or(req.SourceURL, task.SourceURL),
		}
		return core.CompatibleStandaloneEngine(model, synth)
	}
	synth := inferEngineAssetFromText(task.Kind, task.Title, task.SourceURL)
	return synth.Family != "" && core.CompatibleStandaloneEngine(model, synth)
}
