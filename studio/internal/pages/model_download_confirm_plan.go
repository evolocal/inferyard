package pages

import (
	"cmp"
	"slices"
	"strings"

	"inferyard/internal/engines"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

type catalogEngineCandidate struct {
	family  core.EngineFamilyCatalog
	release core.EngineRelease
	build   core.EnginePlatformBuild
	asset   core.EngineAsset
}

func modelAssetForDownloadIntent(intent modelDownloadIntent) (core.ModelAsset, bool, string) {
	format := strings.TrimSpace(intent.Format)
	if format == "" {
		inferred, _ := inferCustomModelFormatAndTitle(intent.SourceURL, nil)
		format = inferred
	}
	title := cmp.Or(strings.TrimSpace(intent.Title), remoteModelURLTitle(intent.SourceURL), intent.ModelID)
	packFamily := strings.TrimSpace(intent.PackFamily)
	if intent.IsPolystrataPack || format == "strata_pack" {
		format = "strata_pack"
		packFamily = cmp.Or(packFamily, inferyard.PolystrataFamily)
	}
	quantFormat := strings.TrimSpace(intent.QuantFormat)
	if format == "directory" && quantFormat == "" {
		hay := strings.ToLower(intent.ModelID + " " + title + " " + intent.SourceURL + " " + intent.PreferredEngine)
		if intent.PreferredEngine == "mlx-lm" || strings.Contains(hay, "mlx") {
			quantFormat = "mlx"
		}
	}
	model := core.ModelAsset{
		Name:         strings.Join(nonEmptyStrings(intent.ModelID, title, intent.SourceURL), " "),
		Format:       format,
		Architecture: strings.ToLower(strings.TrimSpace(intent.Architecture)),
		QuantFormat:  quantFormat,
		PackFamily:   packFamily,
		SourceURL:    strings.TrimSpace(intent.SourceURL),
		Available:    true,
	}
	needsMLXVLM := format == "directory" &&
		engines.ModelNeedsMLXVLMByMeta(intent.ModelID, title+" "+intent.SourceURL, intent.Architecture) &&
		(intent.PreferredEngine == "" || intent.PreferredEngine == "mlx-lm" || quantFormat == "mlx")
	return model, needsMLXVLM, title
}

func (s *viewState) targetMachineEngines(remote bool, node core.NodeSnapshot) (
	platform string,
	ready, pending []core.EngineAsset,
	families []core.EngineFamilyCatalog,
	preferCUDA bool,
) {
	if remote {
		reg := core.ProjectNodeRegistry(node)
		return nodeTargetPlatform(node), reg.Engines, nil, s.remoteEngineFamilies(node), nodePrefersCUDA(node)
	}
	for _, raw := range s.registry.Engines {
		eng := s.localEngineAssetForCompat(raw)
		if eng.Name != "" && s.eligibility(eng.Name).State == core.EngineCheckEligible {
			ready = append(ready, eng)
		} else if s.eligibility(eng.Name).State != core.EngineCheckIneligible {
			pending = append(pending, eng)
		}
	}
	return s.downloadsHostPlatform(), ready, pending, s.engineCatalogRegistry().Families(), s.localPrefersCUDA()
}

func (s *viewState) localEngineAssetForCompat(eng core.EngineAsset) core.EngineAsset {
	if eng.Name == "" {
		return eng
	}
	el := s.eligibility(eng.Name)
	if el.State == core.EngineCheckEligible {
		if eng.Family == "" {
			eng.Family = el.Family
		}
		if backend := core.BackendFromEligibility(el); backend != "" {
			eng.Backend = backend
		}
	}
	return core.EngineWithVerifiedVersion(eng, el)
}

func (s *viewState) modelNinferBuildIDForTarget(remote bool, node core.NodeSnapshot) string {
	var rawSnap []byte
	if remote {
		rawSnap = node.DeviceSnapshot.Snapshot
	} else {
		rawSnap = s.device.Snapshot
	}
	snapshot, _ := parseDeviceSnapshot(rawSnap)
	buildFor := func(gpu deviceObject) string {
		return starterNinferEngineIDForGPU(&core.StarterRecommendationGPU{
			Name: gpu.valueWithMissing("name", ""), ComputeCap: gpu.valueWithMissing("compute_capability", ""),
		})
	}
	if id := buildFor(snapshot.object("starter_recommendation").object("gpu")); id != "" {
		return id
	}
	for _, device := range nodeHardware(snapshot).object("gpu").list("devices") {
		if id := buildFor(deviceItem(device)); id != "" {
			return id
		}
	}
	if remote {
		return starterNinferEngineIDForGPU(&core.StarterRecommendationGPU{Name: node.Record.HardwareSummary})
	}
	return ""
}

func (s *viewState) resolveModelDownloadPlan(intent modelDownloadIntent) modelDownloadPlan {
	model, needsMLXVLM, title := modelAssetForDownloadIntent(intent)
	platform, ready, pending, families, preferCUDA := s.targetMachineEngines(intent.Remote, intent.Node)

	if needsMLXVLM {
		if hasReadyMLXVLM(ready) || hasReadyMLXVLM(pending) || s.hasInFlightCompatibleEngine(intent, model, true, families) {
			return modelDownloadPlan{Kind: modelDownloadProceedDirect, ModelTitle: title, NeedsMLXVLM: true}
		}
		if eng, ok := s.findRepairableMLXLMIn(intent.Remote, ready, pending); ok {
			return modelDownloadPlan{
				Kind:           modelDownloadRepairMLXVLM,
				ModelTitle:     title,
				EngineLabel:    "mlx-vlm " + engines.MinMLXVLMVersion,
				RepairEngine:   eng,
				NeedsMLXVLM:    true,
				AllowModelOnly: true,
			}
		}
	} else {
		if len(core.RankedModelEngines(model, ready, core.ModelEvidenceSummary{})) > 0 {
			return modelDownloadPlan{Kind: modelDownloadProceedDirect, ModelTitle: title}
		}
		for _, eng := range pending {
			if core.CompatibleStandaloneEngine(model, eng) {
				return modelDownloadPlan{Kind: modelDownloadProceedDirect, ModelTitle: title}
			}
		}
		if s.hasInFlightCompatibleEngine(intent, model, false, families) {
			return modelDownloadPlan{Kind: modelDownloadProceedDirect, ModelTitle: title}
		}
	}

	autoCand, manualCand := s.pickCompatibleCatalogEngine(intent, model, needsMLXVLM, platform, families, preferCUDA)
	if autoCand != nil {
		return modelDownloadPlan{
			Kind:           modelDownloadInstallEngine,
			ModelTitle:     title,
			EngineLabel:    formatCatalogEngineLabel(autoCand.family, autoCand.release, autoCand.build),
			Family:         autoCand.family,
			Release:        autoCand.release,
			Build:          autoCand.build,
			NeedsMLXVLM:    needsMLXVLM,
			AllowModelOnly: !intent.IsPolystrataPack,
		}
	}
	engineLabel := fallbackManualEngineLabel(intent, model, needsMLXVLM)
	if manualCand != nil {
		engineLabel = formatCatalogEngineLabel(manualCand.family, manualCand.release, manualCand.build)
	}
	return modelDownloadPlan{
		Kind:           modelDownloadManualEngine,
		ModelTitle:     title,
		EngineLabel:    engineLabel,
		NeedsMLXVLM:    needsMLXVLM,
		AllowModelOnly: !intent.IsPolystrataPack,
	}
}

func strictEngineBuildAutoInstallable(build core.EnginePlatformBuild, platform string, remote, cuda bool) bool {
	if isCUDAEngineBuild(build) && !cuda && !slices.Contains(core.ComputeBackendList(build.Variant), "cpu") {
		return false
	}
	if remote {
		return remoteEngineBuildInstallable(build, platform)
	}
	return build.CanDirectDownloadOn(platform) ||
		build.CanManagedVenvInstallOn(platform) ||
		(build.AcquireMode == core.EngineAcquireManagedSetup && (build.Platform == platform || build.Platform == "any"))
}

type catalogBuildPickOpts struct {
	model        core.ModelAsset
	platform     string
	remote       bool
	preferCUDA   bool
	wantNinferID string
}

func classifyReleaseBuilds(
	familyID string,
	builds []core.EnginePlatformBuild,
	opts catalogBuildPickOpts,
) (autoBuilds, manualBuilds []core.EnginePlatformBuild) {
	allowCUDA := opts.preferCUDA || opts.wantNinferID != ""
	for _, b := range builds {
		if familyID == "ninfer" && b.ID != opts.wantNinferID {
			continue
		}
		if strictEngineBuildAutoInstallable(b, opts.platform, opts.remote, allowCUDA) {
			autoBuilds = append(autoBuilds, b)
		} else if !isCUDAEngineBuild(b) || opts.preferCUDA || slices.Contains(core.ComputeBackendList(b.Variant), "cpu") {
			manualBuilds = append(manualBuilds, b)
		}
	}
	return autoBuilds, manualBuilds
}

func pickCatalogReleaseCandidate(
	fam core.EngineFamilyCatalog,
	rel core.EngineRelease,
	opts catalogBuildPickOpts,
) (cand catalogEngineCandidate, isAuto, ok bool) {
	autoBuilds, manualBuilds := classifyReleaseBuilds(fam.ID, rel.BuildsForPlatform(opts.platform), opts)
	builds := autoBuilds
	isAuto = len(autoBuilds) > 0
	if !isAuto {
		builds = manualBuilds
	}
	if len(builds) == 0 {
		return catalogEngineCandidate{}, false, false
	}
	b := pickEngineBuildForIDPref(opts.wantNinferID, builds, opts.preferCUDA)
	asset := engineForBuild(fam.ID, rel, b)
	if !core.CompatibleStandaloneEngine(opts.model, asset) {
		return catalogEngineCandidate{}, false, false
	}
	return catalogEngineCandidate{family: fam, release: rel, build: b, asset: asset}, isAuto, true
}

func (s *viewState) pickCompatibleCatalogEngine(
	intent modelDownloadIntent,
	model core.ModelAsset,
	needsMLXVLM bool,
	platform string,
	families []core.EngineFamilyCatalog,
	preferCUDA bool,
) (autoBest, manualBest *catalogEngineCandidate) {
	if platform == "" {
		return nil, nil
	}
	opts := catalogBuildPickOpts{
		model:      model,
		platform:   platform,
		remote:     intent.Remote,
		preferCUDA: preferCUDA,
	}
	if model.Format == "ninfer" && platform == "windows/amd64" {
		opts.wantNinferID = s.modelNinferBuildIDForTarget(intent.Remote, intent.Node)
	}
	var autoList, manualList []catalogEngineCandidate
	for _, fam := range families {
		if fam.ExternalApp || (needsMLXVLM && fam.ID != "mlx-lm") {
			continue
		}
		for _, rel := range fam.ReleasesForPlatform(platform, false) {
			cand, isAuto, ok := pickCatalogReleaseCandidate(fam, rel, opts)
			if !ok {
				continue
			}
			if isAuto {
				autoList = append(autoList, cand)
			} else {
				manualList = append(manualList, cand)
			}
		}
	}
	return rankCatalogEngineCandidates(model, intent.PreferredEngine, autoList),
		rankCatalogEngineCandidates(model, intent.PreferredEngine, manualList)
}

func rankCatalogEngineCandidates(model core.ModelAsset, preferredFamily string, cands []catalogEngineCandidate) *catalogEngineCandidate {
	if len(cands) == 0 {
		return nil
	}
	byBuildID := make(map[string]catalogEngineCandidate, len(cands))
	assets := make([]core.EngineAsset, 0, len(cands))
	for _, c := range cands {
		key := c.family.ID + ":" + c.release.ID + ":" + c.build.ID
		a := c.asset
		a.Name = key
		byBuildID[key] = c
		assets = append(assets, a)
	}
	ranked := core.RankedModelEngines(model, assets, core.ModelEvidenceSummary{})
	if len(ranked) == 0 {
		return nil
	}
	if pref := strings.TrimSpace(preferredFamily); pref != "" {
		for _, r := range ranked {
			if r.Family == pref {
				if chosen, ok := byBuildID[r.Name]; ok {
					return &chosen
				}
			}
		}
	}
	if chosen, ok := byBuildID[ranked[0].Name]; ok {
		return &chosen
	}
	return nil
}

func formatCatalogEngineLabel(fam core.EngineFamilyCatalog, rel core.EngineRelease, _ core.EnginePlatformBuild) string {
	name := cmp.Or(strings.TrimSpace(fam.Name), engineFamilyTitle(fam.ID, fam.ID))
	if fam.ID == "llama-cpp" && strings.EqualFold(rel.Distribution, "PrismML") {
		name = l10n.TR("downloads.engine.label.llama_prismml")
	}
	if ver := strings.TrimSpace(rel.Version); ver != "" {
		return name + " · " + ver
	}
	return name
}

func fallbackManualEngineLabel(intent modelDownloadIntent, model core.ModelAsset, needsMLXVLM bool) string {
	if needsMLXVLM {
		return "mlx-lm"
	}
	if pref := strings.TrimSpace(intent.PreferredEngine); pref != "" {
		return engineFamilyTitle(pref, pref)
	}
	switch model.Format {
	case "gguf":
		if core.IsPrismOnlyGGUF(model) {
			return l10n.TR("downloads.engine.label.llama_prismml")
		}
		return "llama.cpp"
	case "strata_pack":
		return engineFamilyTitle(cmp.Or(model.PackFamily, inferyard.PolystrataFamily), "PolyStrata")
	case "ninfer":
		return "NInfer"
	case "directory":
		if model.QuantFormat == "mlx" {
			return "mlx-lm"
		}
		return "vLLM"
	default:
		return l10n.TR("common.engine")
	}
}
