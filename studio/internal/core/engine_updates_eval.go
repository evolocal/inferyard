package core

import (
	"cmp"
	"inferyard/internal/engines"
	"inferyard/studio/internal/core/version"
	"path/filepath"
	"slices"
	"strings"
)

type engineUpdateEvalInput struct {
	engines            []registryEntry
	versionByName      map[string]string
	checks             EngineCheckOverview
	remote             map[string]remoteEngineRelease
	platform           string
	remoteNode         bool
	defaultVLLMPyMinor string
	defaultPyMinors    map[string]string
}

type engineUpdateEvalContext struct {
	input        engineUpdateEvalInput
	entryByName  map[string]registryEntry
	familyByName map[string]string
	catalog      *EngineCatalogRegistry
}

type engineEvalCandidate struct {
	name             string
	familyID         string
	family           EngineFamilyCatalog
	entry            registryEntry
	hasEntry         bool
	candidates       []string
	dist             string
	remoteKey        string
	wantCUDA         bool
	pyMinor          string
	installedBackend string
	matchedCatalog   bool
	llamaAsset       remoteReleaseAsset
	hasLlamaAsset    bool
	info             EngineUpdateInfo
}

func evaluateEngineUpdates(input engineUpdateEvalInput) map[string]EngineUpdateInfo {
	ec := engineUpdateEvalContext{
		input:        input,
		entryByName:  make(map[string]registryEntry, len(input.engines)),
		familyByName: make(map[string]string, len(input.engines)),
		catalog:      DefaultEngineCatalog(),
	}
	for _, entry := range input.engines {
		ec.entryByName[entry.engine.Name] = entry
		if fam := version.NormalizeCatalogFamilyID(entry.engine.Family, entry.family, entry.engine.Name, entry.path); fam != "" {
			ec.familyByName[entry.engine.Name] = fam
		}
	}
	out := map[string]EngineUpdateInfo{}
	for name, elig := range input.checks.Engines {
		if info, ok := ec.evaluateOne(name, elig); ok {
			out[name] = info
		}
	}
	for _, entry := range input.engines {
		name := entry.engine.Name
		if name == "" {
			continue
		}
		if _, exists := out[name]; exists {
			continue
		}
		if info, ok := ec.evaluateOne(name, EngineEligibility{Family: entry.engine.Family}); ok {
			out[name] = info
		}
	}
	markSideBySideLatestInstalled(out)
	return out
}

func (ec *engineUpdateEvalContext) evaluateOne(name string, elig EngineEligibility) (EngineUpdateInfo, bool) {
	familyID := version.NormalizeCatalogFamilyID(elig.Family, ec.familyByName[name], name)
	family, ok := ec.catalog.FamilyByID(familyID)
	if familyID == "" || !ok {
		return EngineUpdateInfo{}, false
	}
	cand := ec.buildCandidate(name, familyID, family, elig)
	ec.populateCatalogBaseline(&cand)
	ec.applyRemoteRelease(&cand)
	if len(cand.info.MissingComponents) > 0 && isVenvUpgradeReady(cand.entry, cand.hasEntry, ec.input.remoteNode) &&
		(slices.Contains(cand.info.MissingComponents, "mlx-vlm") || slices.Contains(cand.info.MissingComponents, "tiktoken")) {
		cand.info.HasUpdate = true
	}
	cand.info.ReleaseVersion = cand.info.LatestVersion
	cand.info.Action, cand.info.HintCommand = resolveEngineUpdateAction(cand.info, cand.entry, cand.hasEntry, ec.input.platform, ec.input.remoteNode)
	return cand.info, true
}

func (ec *engineUpdateEvalContext) buildCandidate(name, familyID string, family EngineFamilyCatalog, elig EngineEligibility) engineEvalCandidate {
	entry, hasEntry := ec.entryByName[name]
	verifiedRelease := ""
	if elig.State == EngineCheckEligible {
		verifiedRelease = strings.TrimSpace(elig.Release)
	}
	dist, remoteKey := "", familyID
	if familyID == "llama-cpp" {
		instHint := cmp.Or(strings.TrimSpace(ec.input.versionByName[name]), strings.TrimSpace(entry.engine.Version))
		dist = detectLlamaDistForEval(entry, instHint, verifiedRelease, ec.input.remoteNode)
		remoteKey = "llama-cpp:" + dist
	}
	entryPyMinor := ""
	if !ec.input.remoteNode && hasEntry {
		entryPyMinor = venvPythonMinorFromEntry(entry)
	}
	familyDefaultPyMinor := strings.TrimSpace(ec.input.defaultPyMinors[familyID])
	if familyDefaultPyMinor == "" && (familyID == "vllm" || len(ec.input.defaultPyMinors) == 0) {
		familyDefaultPyMinor = strings.TrimSpace(ec.input.defaultVLLMPyMinor)
	}
	return engineEvalCandidate{
		name: name, familyID: familyID, family: family, entry: entry, hasEntry: hasEntry,
		candidates: []string{strings.TrimSpace(elig.Version), strings.TrimSpace(ec.input.versionByName[name]), strings.TrimSpace(entry.engine.Version), verifiedRelease},
		dist:       dist, remoteKey: remoteKey,
		wantCUDA: detectEvalWantCUDA(entry, hasEntry, ec.input.remoteNode),
		pyMinor:  cmp.Or(version.ParsePythonMinor(entry.engine.Python), entryPyMinor, familyDefaultPyMinor, "12"),
	}
}

func detectLlamaDistForEval(entry registryEntry, instHint, verifiedRelease string, remoteNode bool) string {
	if remoteNode {
		return remoteLlamaDistribution(entry, instHint)
	}
	return detectLlamaDistribution(entry, instHint, verifiedRelease)
}

func detectEvalWantCUDA(entry registryEntry, hasEntry, remoteNode bool) bool {
	if !hasEntry {
		return false
	}
	if remoteNode {
		return strings.Contains(strings.ToLower(entry.engine.Distribution), "cuda")
	}
	return isCUDAEngineEntry(entry)
}

func resolveCatalogVersionMatch(cand *engineEvalCandidate, platform string) (installed, latest, releaseID string, hasUpdate, matched bool) {
	for _, c := range cand.candidates {
		if c == "" {
			continue
		}
		if installed == "" {
			installed = c
		}
		if l, rID, upd, comparable := latestComparableCatalogVersion(cand.family, c, cand.dist, platform); comparable {
			return c, l, rID, upd, true
		}
	}
	latest, releaseID, hasUpdate, _ = latestComparableCatalogVersion(cand.family, installed, cand.dist, platform)
	return installed, latest, releaseID, hasUpdate, false
}

func (ec *engineUpdateEvalContext) populateCatalogBaseline(cand *engineEvalCandidate) {
	platform := ec.input.platform
	installed, latest, releaseID, hasUpdate, matched := resolveCatalogVersionMatch(cand, platform)
	cand.matchedCatalog = matched
	variant := ""
	if cand.familyID == "llama-cpp" {
		variant = "cpu"
		if cand.wantCUDA {
			variant = "cuda"
		}
	}
	dlURL, assetName, assetBytes, relURL := catalogDirectArtifactFor(cand.family, releaseID, platform, cand.wantCUDA)
	info := EngineUpdateInfo{
		Engine: cand.name, Family: cand.familyID, InstalledVersion: installed, LatestVersion: latest,
		ReleaseID: releaseID, ReleaseURL: relURL, DownloadURL: dlURL,
		AssetName: assetName, AssetBytes: assetBytes, Distribution: cand.dist, Variant: variant,
		Source: "catalog", HasUpdate: hasUpdate,
	}
	ec.populateFamilySpecificBaseline(cand, &info)
	cand.info = info
}

func (ec *engineUpdateEvalContext) populatePolystrataBaseline(cand *engineEvalCandidate, info *EngineUpdateInfo, platform string) {
	if !ec.input.remoteNode && cand.hasEntry && cand.entry.installation != "" {
		declWorkDir, _ := readPolystrataInstallDirs(cand.entry.installation)
		cand.installedBackend = readPolystrataBackend(cmp.Or(strings.TrimSpace(declWorkDir), filepath.Dir(cand.entry.installation)))
	}
	if spec, ok := defaultPolystrataPrebuilt(platform); ok && cand.installedBackend != "hip" {
		info.PrebuiltURL, info.PrebuiltSHA256 = spec.URL, spec.SHA256
	}
}

func (ec *engineUpdateEvalContext) populateMLXLMBaseline(cand *engineEvalCandidate, info *EngineUpdateInfo) {
	if !cand.hasEntry {
		return
	}
	var vlmVer string
	if ec.input.remoteNode {
		vlmVer = EngineMLXVLMVersion(cand.entry.engine)
	} else {
		vlmVer = DetectLocalEngineMLXVLMVersion(cand.entry.publicEngine())
	}
	venvReady := isVenvUpgradeReady(cand.entry, cand.hasEntry, ec.input.remoteNode)
	if !engines.MLXVLMVersionSatisfied(vlmVer) {
		info.MissingComponents = append(info.MissingComponents, "mlx-vlm")
		if venvReady {
			info.HasUpdate = true
		}
	}
	if !ec.input.remoteNode && venvReady && localMLXEntryMissingTiktoken(cand.entry) {
		info.MissingComponents = append(info.MissingComponents, "tiktoken")
		info.HasUpdate = true
	}
}

func (ec *engineUpdateEvalContext) populateFamilySpecificBaseline(cand *engineEvalCandidate, info *EngineUpdateInfo) {
	platform := ec.input.platform
	switch cand.familyID {
	case "strata":
		if art, ok := strataTerminalArtifact(platform); ok {
			info.ArchiveSHA256 = art.SHA256
		}
	case "polystrata":
		ec.populatePolystrataBaseline(cand, info, platform)
	case "mlx-lm":
		ec.populateMLXLMBaseline(cand, info)
	case "vllm":
		if info.HasUpdate && (platform != "darwin/arm64" || cand.pyMinor == "12") {
			info.WheelURLs = catalogManagedWheelURLs(cand.family, info.ReleaseID, platform)
		}
	case "omlx":
		if info.HasUpdate && platform == "darwin/arm64" && cand.pyMinor == "12" {
			info.WheelURLs = catalogManagedWheelURLs(cand.family, info.ReleaseID, platform)
		}
	}
}

func lookupRemoteReleaseForEval(remote map[string]remoteEngineRelease, cand *engineEvalCandidate, platform string) (remoteEngineRelease, bool) {
	switch cand.familyID {
	case "vllm":
		return resolveVLLMRemoteRelease(remote, platform, cand.pyMinor)
	case "omlx":
		if key := version.OMLXCacheKey(platform, cand.pyMinor); key != "" {
			rem, ok := remote[key]
			return rem, ok
		}
		return remoteEngineRelease{}, false
	default:
		rem, ok := remote[cand.remoteKey]
		return rem, ok
	}
}

func isMissingDarwinRemoteWheels(familyID, platform string, rem remoteEngineRelease, isHomebrewEntry bool) bool {
	if platform != "darwin/arm64" || len(rem.WheelURLs) > 0 {
		return false
	}
	return familyID == "vllm" || (familyID == "omlx" && !isHomebrewEntry)
}

func (ec *engineUpdateEvalContext) applyRemoteRelease(cand *engineEvalCandidate) {
	platform := ec.input.platform
	rem, hasRem := lookupRemoteReleaseForEval(ec.input.remote, cand, platform)
	isHomebrewEntry := !ec.input.remoteNode && cand.hasEntry && isHomebrewEnginePath(resolveEngineExecutablePath(cand.entry))
	if !hasRem || strings.TrimSpace(rem.Version) == "" || isMissingDarwinRemoteWheels(cand.familyID, platform, rem, isHomebrewEntry) {
		return
	}
	if cand.familyID == "llama-cpp" {
		cand.llamaAsset, cand.hasLlamaAsset = matchLlamaReleaseAsset(rem.Assets, platform, cand.wantCUDA)
		if !cand.hasLlamaAsset && !isHomebrewEntry {
			return
		}
	}
	ec.applyComparableRemoteVersion(cand, rem)
}

func (ec *engineUpdateEvalContext) applyComparableRemoteVersion(cand *engineEvalCandidate, rem remoteEngineRelease) {
	remVer := strings.TrimSpace(rem.Version)
	for _, c := range cand.candidates {
		if c == "" {
			continue
		}
		cmpVal, comparable := version.CompareEngineVersions(c, remVer)
		if !comparable {
			continue
		}
		if shouldPreferRemoteRelease(cand.matchedCatalog, cand.info.LatestVersion, remVer) {
			ec.applyMatchedRemoteFields(cand, rem, c, remVer, cmpVal < 0)
		}
		return
	}
}

func shouldPreferRemoteRelease(matchedCatalog bool, catalogLatest, remVer string) bool {
	if !matchedCatalog {
		return true
	}
	if catalogLatest == "" {
		return false
	}
	rCmp, ok := version.CompareEngineVersions(catalogLatest, remVer)
	return ok && rCmp <= 0
}

func (ec *engineUpdateEvalContext) applyMatchedRemoteFields(
	cand *engineEvalCandidate, rem remoteEngineRelease, installed, remVer string, hasUpdate bool,
) {
	info, platform := &cand.info, ec.input.platform
	info.InstalledVersion, info.LatestVersion, info.HasUpdate, info.Source = installed, remVer, hasUpdate, "remote"
	info.ReleaseID = matchingCatalogReleaseID(cand.family, remVer, platform)
	info.ReleaseURL = cmp.Or(strings.TrimSpace(rem.ReleaseURL), info.ReleaseURL)
	info.Distribution = cmp.Or(strings.TrimSpace(rem.Distribution), info.Distribution)
	if len(rem.WheelURLs) > 0 && platform == "darwin/arm64" {
		info.WheelURLs = append([]string(nil), rem.WheelURLs...)
	}
	applyRemoteFamilyAssets(info, cand, rem, platform)
}

func applyRemoteFamilyAssets(info *EngineUpdateInfo, cand *engineEvalCandidate, rem remoteEngineRelease, platform string) {
	switch cand.familyID {
	case "llama-cpp":
		info.DownloadURL, info.AssetName, info.AssetBytes = "", "", 0
		if cand.hasLlamaAsset {
			info.DownloadURL, info.AssetName, info.AssetBytes = cand.llamaAsset.URL, cand.llamaAsset.Name, cand.llamaAsset.Bytes
		}
	case "polystrata":
		applyRemotePolystrataAssets(info, cand, rem, platform)
	case "strata":
		info.ArchiveSHA256 = ""
		if asset, ok := matchStrataTerminalAsset(rem.Assets, platform); ok {
			info.DownloadURL, info.AssetName, info.AssetBytes, info.ArchiveSHA256 = asset.URL, asset.Name, asset.Bytes, asset.SHA256
		}
	}
}

func applyRemotePolystrataAssets(info *EngineUpdateInfo, cand *engineEvalCandidate, rem remoteEngineRelease, platform string) {
	dl := strings.TrimSpace(rem.DownloadURL)
	if info.ReleaseID != "" || dl == "" {
		return
	}
	info.DownloadURL, info.AssetName, info.AssetBytes = dl, filepath.Base(dl), 0
	info.PrebuiltURL, info.PrebuiltSHA256 = "", ""
	if pb, ok := matchPolystrataPrebuiltAsset(rem.Assets, platform, cand.installedBackend); ok {
		info.PrebuiltURL, info.PrebuiltSHA256, info.AssetName, info.AssetBytes = pb.URL, pb.SHA256, pb.Name, pb.Bytes
	}
}

func isVenvUpgradeReady(entry registryEntry, hasEntry, remoteNode bool) bool {
	if !hasEntry {
		return false
	}
	if remoteNode {
		return entry.engine.InstallMode == "managed_venv" && entry.engine.Deletable
	}
	return venvPythonPath(entry) != ""
}

func resolveLlamaUpdateAction(info EngineUpdateInfo, entry registryEntry, hasEntry bool, platform string, remoteNode bool) (EngineUpdateAction, string) {
	if !remoteNode && hasEntry && isHomebrewEnginePath(resolveEngineExecutablePath(entry)) {
		return EngineUpdateActionDrawer, "brew upgrade llama.cpp"
	}
	if strings.TrimSpace(info.DownloadURL) == "" {
		return EngineUpdateActionDrawer, ""
	}
	if platform == "windows/amd64" {
		if catEntry, ok := CatalogEntryByURL(info.DownloadURL); !ok || strings.TrimSpace(catEntry.Profile) == "" {
			return EngineUpdateActionDrawer, ""
		}
	}
	return EngineUpdateActionDownload, ""
}

func resolveOMLXUpdateAction(info EngineUpdateInfo, entry registryEntry, hasEntry bool, platform string, remoteNode bool) (EngineUpdateAction, string) {
	if !remoteNode && hasEntry && isHomebrewEnginePath(resolveEngineExecutablePath(entry)) {
		return EngineUpdateActionDrawer, "brew upgrade omlx"
	}
	if isVenvUpgradeReady(entry, hasEntry, remoteNode) && platform == "darwin/arm64" && len(info.WheelURLs) > 0 {
		return EngineUpdateActionVenv, ""
	}
	return EngineUpdateActionDrawer, ""
}

func resolveVenvUpdateAction(info EngineUpdateInfo, entry registryEntry, hasEntry bool, platform string, remoteNode bool) (EngineUpdateAction, string) {
	if !isVenvUpgradeReady(entry, hasEntry, remoteNode) {
		return EngineUpdateActionDrawer, ""
	}
	if venvUpgradeSupported(info.Family, platform) || (info.Family == "vllm" && platform == "darwin/arm64" && len(info.WheelURLs) > 0) {
		return EngineUpdateActionVenv, ""
	}
	return EngineUpdateActionDrawer, ""
}

func resolveManagedArchiveUpdateAction(remoteNode bool, downloadURL, sha256 string) (EngineUpdateAction, string) {
	if !remoteNode && strings.TrimSpace(downloadURL) != "" && isHex64(sha256) {
		return EngineUpdateActionManaged, ""
	}
	return EngineUpdateActionDrawer, ""
}

func resolveEngineUpdateAction(info EngineUpdateInfo, entry registryEntry, hasEntry bool, platform string, remoteNode bool) (EngineUpdateAction, string) {
	if !info.HasUpdate || info.LatestInstalled {
		return EngineUpdateActionNone, ""
	}
	switch info.Family {
	case "llama-cpp":
		return resolveLlamaUpdateAction(info, entry, hasEntry, platform, remoteNode)
	case "polystrata":
		if strings.TrimSpace(info.PrebuiltURL) == "" {
			return EngineUpdateActionDrawer, ""
		}
		return resolveManagedArchiveUpdateAction(remoteNode, info.DownloadURL, info.PrebuiltSHA256)
	case "mlx-lm", "vllm":
		return resolveVenvUpdateAction(info, entry, hasEntry, platform, remoteNode)
	case "omlx":
		return resolveOMLXUpdateAction(info, entry, hasEntry, platform, remoteNode)
	case "strata":
		return resolveManagedArchiveUpdateAction(remoteNode, info.DownloadURL, info.ArchiveSHA256)
	case "ninfer":
		return EngineUpdateActionDrawer, ""
	}
	return EngineUpdateActionDrawer, ""
}
