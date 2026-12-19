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

type downloadModelSpec struct {
	model       core.ModelAsset
	title       string
	qwen4Dir    bool
	needsMLXVLM bool
}

func inferDirectoryQuantFormat(format, quantFormat, pref, hay string) string {
	if format != "directory" || quantFormat != "" {
		return quantFormat
	}
	if strings.EqualFold(pref, "mlx-lm") || strings.Contains(strings.ToLower(hay), "mlx") {
		return "mlx"
	}
	return ""
}

func modelAssetForDownloadIntent(intent modelDownloadIntent) downloadModelSpec {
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
	pref := strings.TrimSpace(intent.PreferredEngine)
	quantFormat := inferDirectoryQuantFormat(
		format,
		strings.TrimSpace(intent.QuantFormat),
		pref,
		intent.ModelID+" "+title+" "+intent.SourceURL+" "+pref,
	)
	model := core.ModelAsset{
		Name:         strings.Join(nonEmptyStrings(intent.ModelID, title, intent.SourceURL), " "),
		Format:       format,
		Architecture: strings.ToLower(strings.TrimSpace(intent.Architecture)),
		QuantFormat:  quantFormat,
		PackFamily:   packFamily,
		SourceURL:    strings.TrimSpace(intent.SourceURL),
		Available:    true,
	}
	qwen4Dir := format == "directory" &&
		engines.ModelNeedsMLXVLMByMeta(intent.ModelID, title+" "+intent.SourceURL, intent.Architecture)
	targetsMLX := strings.EqualFold(pref, "mlx-lm") || strings.EqualFold(quantFormat, "mlx")
	return downloadModelSpec{
		model:       model,
		title:       title,
		qwen4Dir:    qwen4Dir,
		needsMLXVLM: qwen4Dir && targetsMLX,
	}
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

func filterEnginesForDownloadModel(list []core.EngineAsset, qwen4Dir bool) []core.EngineAsset {
	if !qwen4Dir {
		return list
	}
	out := make([]core.EngineAsset, 0, len(list))
	for _, eng := range list {
		if strings.EqualFold(strings.TrimSpace(eng.Family), "mlx-lm") && !core.EngineHasMLXVLM(eng) {
			continue
		}
		out = append(out, eng)
	}
	return out
}

func (s *viewState) hasCompatibleInstalledOrPendingEngine(
	intent modelDownloadIntent,
	spec downloadModelSpec,
	ready, pending []core.EngineAsset,
	families []core.EngineFamilyCatalog,
) bool {
	if spec.needsMLXVLM {
		return hasReadyMLXVLM(ready) || hasReadyMLXVLM(pending) || s.hasInFlightCompatibleEngine(intent, spec.model, true, families)
	}
	readyAvail := filterEnginesForDownloadModel(ready, spec.qwen4Dir)
	if len(core.RankedModelEngines(spec.model, readyAvail, core.ModelEvidenceSummary{})) > 0 {
		return true
	}
	for _, eng := range filterEnginesForDownloadModel(pending, spec.qwen4Dir) {
		if core.CompatibleStandaloneEngine(spec.model, eng) {
			return true
		}
	}
	return s.hasInFlightCompatibleEngine(intent, spec.model, false, families)
}

func canAttemptMLXVLMRepair(spec downloadModelSpec, intent modelDownloadIntent) bool {
	return spec.needsMLXVLM || (spec.qwen4Dir && strings.TrimSpace(intent.PreferredEngine) == "")
}

func candNeedsMLXVLM(spec downloadModelSpec, cand *catalogEngineCandidate) bool {
	return spec.needsMLXVLM || (spec.qwen4Dir && cand != nil && cand.family.ID == "mlx-lm")
}

func (s *viewState) resolveModelDownloadPlan(intent modelDownloadIntent) modelDownloadPlan {
	spec := modelAssetForDownloadIntent(intent)
	platform, ready, pending, families, preferCUDA := s.targetMachineEngines(intent.Remote, intent.Node)

	if s.hasCompatibleInstalledOrPendingEngine(intent, spec, ready, pending, families) {
		return modelDownloadPlan{Kind: modelDownloadProceedDirect, ModelTitle: spec.title, NeedsMLXVLM: spec.needsMLXVLM}
	}
	if canAttemptMLXVLMRepair(spec, intent) {
		if eng, ok := s.findRepairableMLXLMIn(intent.Remote, ready, pending); ok {
			return modelDownloadPlan{
				Kind:           modelDownloadRepairMLXVLM,
				ModelTitle:     spec.title,
				EngineLabel:    "mlx-vlm " + engines.MinMLXVLMVersion,
				RepairEngine:   eng,
				NeedsMLXVLM:    true,
				AllowModelOnly: true,
			}
		}
	}

	autoCand, manualCand := s.pickCompatibleCatalogEngine(intent, spec.model, spec.needsMLXVLM, platform, families, preferCUDA)
	if autoCand != nil {
		return modelDownloadPlan{
			Kind:           modelDownloadInstallEngine,
			ModelTitle:     spec.title,
			EngineLabel:    formatCatalogEngineLabel(autoCand.family, autoCand.release, autoCand.build),
			Family:         autoCand.family,
			Release:        autoCand.release,
			Build:          autoCand.build,
			NeedsMLXVLM:    candNeedsMLXVLM(spec, autoCand),
			AllowModelOnly: !intent.IsPolystrataPack,
		}
	}
	engineLabel := fallbackManualEngineLabel(intent, spec.model, spec.needsMLXVLM)
	if manualCand != nil {
		engineLabel = formatCatalogEngineLabel(manualCand.family, manualCand.release, manualCand.build)
	}
	return modelDownloadPlan{
		Kind:           modelDownloadManualEngine,
		ModelTitle:     spec.title,
		EngineLabel:    engineLabel,
		NeedsMLXVLM:    candNeedsMLXVLM(spec, manualCand),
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
		if model.Format == "gguf" && fam.ID == inferyard.StrataFamily && strings.TrimSpace(intent.PreferredEngine) != inferyard.StrataFamily {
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
