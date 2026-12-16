package pages

import (
	"cmp"
	"slices"
	"strings"

	"inferyard/studio/internal/core"
)

type modelEngineInventory struct {
	ready, pending []core.EngineAsset
	builds         []core.EngineAsset
	releases       map[string]string
}

func engineForBuild(family string, rel core.EngineRelease, build core.EnginePlatformBuild) core.EngineAsset {
	return core.EngineAsset{
		Family: family, Version: rel.Version, Distribution: rel.Distribution, Name: build.ID, IsDefault: rel.Recommended,
		Backend: core.DetectEngineBackend(core.EngineBackendQuery{
			Family: family, Variant: build.Variant, Platform: build.Platform,
		}),
	}
}

func (s *viewState) modelNinferBuildID() string {
	snapshot, _ := parseDeviceSnapshot(s.activeDevice().Snapshot)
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
	if s.remoteView() {
		return starterNinferEngineIDForGPU(&core.StarterRecommendationGPU{Name: s.activeNode().Record.HardwareSummary})
	}
	return ""
}

// Resolve builds once per grid, using the target machine's catalog and GPU.
func (s *viewState) modelEngineInventory(engines []core.EngineAsset) modelEngineInventory {
	keyHash := s.hashEngineInventoryKey(engines)
	if ic := &s.modelsCache.engineInv; ic.valid && ic.keyHash == keyHash {
		return ic.inventory
	}
	inv := modelEngineInventory{releases: map[string]string{}}
	inv.ready, inv.pending = s.checkedStandaloneEngines(engines)
	remote, node := s.remoteView(), s.activeNode()
	var platform string
	var families []core.EngineFamilyCatalog
	var cuda bool
	if remote {
		platform, families, cuda = nodeTargetPlatform(node), s.remoteEngineFamilies(node), nodePrefersCUDA(node)
	} else {
		platform, families, cuda = s.downloadsHostPlatform(), s.engineCatalogRegistry().Families(), s.localPrefersCUDA()
	}
	for _, fam := range families {
		if fam.ExternalApp {
			continue
		}
		wantID := ""
		if fam.ID == "ninfer" && platform == "windows/amd64" {
			wantID = s.modelNinferBuildID()
		}
		for _, rel := range fam.Releases {
			builds := slices.DeleteFunc(rel.BuildsForPlatform(platform), func(b core.EnginePlatformBuild) bool {
				if fam.ID == "ninfer" && b.ID != wantID {
					return true
				}
				return !modelEngineBuildAvailable(b, platform, remote, cuda || wantID != "")
			})
			if len(builds) == 0 {
				continue
			}
			build := pickEngineBuildForIDPref(wantID, builds, cuda)
			if !remote && s.isCatalogEngineBuildInstalled(fam.ID, rel, build, platform) {
				continue
			}
			inv.builds = append(inv.builds, engineForBuild(fam.ID, rel, build))
			inv.releases[build.ID] = rel.ID
		}
	}
	s.modelsCache.engineInv = engineInventoryCache{valid: true, keyHash: keyHash, inventory: inv}
	return inv
}

func modelEngineBuildAvailable(build core.EnginePlatformBuild, platform string, remote, cuda bool) bool {
	if isCUDAEngineBuild(build) && !cuda && !slices.Contains(core.ComputeBackendList(build.Variant), "cpu") {
		return false
	}
	if remote {
		return remoteEngineBuildInstallable(build, platform)
	}
	if build.AcquireMode == core.EngineAcquireManualArchive || build.AcquireMode == core.EngineAcquireExternalPage {
		return build.PrimaryURL() != ""
	}
	return build.CanDirectDownloadOn(platform) || build.CanManagedVenvInstallOn(platform) || build.AcquireMode == core.EngineAcquireManagedSetup
}

func (s *viewState) openModelEngineInstall(eng core.EngineAsset, releaseID string) {
	if s.remoteView() {
		st := s.remoteEngineUI()
		st.drawerStableOnly = false
		st.selectedRelease[eng.Family], st.selectedBuild[eng.Family] = releaseID, eng.Name
		s.openEngineInstallDrawer(eng.Family, true)
		return
	}
	st := s.ensureDownloadsUI()
	st.drawerStableOnly = false
	st.openEngineDrawer(eng.Family, releaseID, s.downloadsHostPlatform(), eng.Name)
}

func modelEngineLabel(eng core.EngineAsset) string {
	return strings.TrimSpace(engineFamilyTitle(eng.Family, eng.Name) + " " + core.EngineVariantLabel(eng))
}

type modelEngineChoices struct {
	ready, install []core.EngineAsset
	releases       map[string]string
	checking       bool
	checkingEngine *core.EngineAsset
	evidence       core.ModelEvidenceSummary
}

func (s *viewState) isEngineChecking(engName string) bool {
	state := s.eligibility(engName).State
	return state == core.EngineCheckChecking || (state == core.EngineCheckUnknown && s.engineVerifyPending)
}

func (s *viewState) modelEngineChoices(model core.ModelAsset, inv modelEngineInventory) modelEngineChoices {
	choices := modelEngineChoices{releases: inv.releases}
	evidence := s.modelEngineEvidence(model)
	choices.evidence = evidence
	seen := map[string]bool{}
	for _, eng := range core.RankedModelEngines(model, inv.ready, evidence) {
		if !seen[eng.Family] {
			choices.ready = append(choices.ready, eng)
			seen[eng.Family] = true
		}
	}
	// Do not offer a duplicate installation while an engine is unverified.
	for _, eng := range inv.pending {
		if !core.CompatibleStandaloneEngine(model, eng) {
			continue
		}
		seen[cmp.Or(eng.Family, "llama-cpp")] = true
		if s.isEngineChecking(eng.Name) {
			choices.checking = true
			if choices.checkingEngine == nil {
				cand := eng
				choices.checkingEngine = &cand
			}
		}
	}
	if len(choices.ready) == 0 && choices.checking {
		return choices
	}
	for _, eng := range core.RankedModelEngines(model, inv.builds, core.ModelEvidenceSummary{}) {
		if !seen[eng.Family] {
			choices.install = append(choices.install, eng)
			seen[eng.Family] = true
		}
	}
	return choices
}
