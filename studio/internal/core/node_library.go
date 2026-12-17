package core

import (
	"cmp"
	"context"
	"fmt"
	"inferyard/internal/engines"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core/version"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"slices"
	"strings"
	"time"
)

func remotePathBase(raw string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), `/\`)
	if idx := strings.LastIndexAny(trimmed, `/\`); idx >= 0 {
		return trimmed[idx+1:]
	}
	return trimmed
}

func remotePathParent(raw string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), `/\`)
	if idx := strings.LastIndexAny(trimmed, `/\`); idx > 0 {
		return trimmed[:idx]
	}
	return ""
}

func remotePathInsideRoot(target, root string) bool {
	isWin := strings.Contains(target, `\`) || strings.Contains(root, `\`)
	t := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(target), `\`, "/"), "/")
	r := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(root), `\`, "/"), "/")
	if isWin {
		t, r = strings.ToLower(t), strings.ToLower(r)
	}
	return t != "" && r != "" && t != r && strings.HasPrefix(t, r+"/")
}

func remoteEngineDisplayName(eng inferyard.ScannedEngine, seen map[string]int) string {
	family := strings.TrimSpace(eng.Family)
	version := cmp.Or(strings.TrimSpace(eng.Distribution), strings.TrimSpace(eng.Version))
	var base string
	switch {
	case family != "" && version != "":
		base = family + " · " + version
	case family != "":
		base = family
	default:
		parent := remotePathBase(remotePathParent(eng.Path))
		if parent != "" && !strings.EqualFold(parent, "engine") && !strings.EqualFold(parent, "bin") {
			base = parent
		} else {
			base = remotePathBase(eng.Path)
		}
	}
	base = cmp.Or(base, eng.Path)
	seen[base]++
	if seen[base] > 1 {
		return fmt.Sprintf("%s #%d", base, seen[base])
	}
	return base
}

func remoteModelDeletable(m inferyard.ScannedModel, primaryRoot string) bool {
	if m.Deletable != nil {
		return *m.Deletable
	}
	return remotePathInsideRoot(m.Path, primaryRoot)
}

func projectScannedModels(scanned *inferyard.AssetScan, primaryRoot string, reg *Registry) {
	names, files := map[string]int{}, map[string]int{}
	for _, m := range scanned.Models {
		file := remotePathBase(m.Path)
		name := cmp.Or(strings.TrimSpace(m.Name), file)
		names[name]++
		files[file]++
		if m.SizeBytes != nil && scanned.TotalModelBytes == nil {
			reg.TotalModelBytes += *m.SizeBytes
		}
		reg.Models = append(reg.Models, ModelAsset{
			Name: name, Format: m.Format, SizeBytes: m.SizeBytes, FileType: m.FileType, QuantFormat: m.QuantFormat,
			BlockCount: m.BlockCount, HeadCountKV: m.HeadCountKV, HeadDim: m.HeadDim, KVElementsPerToken: m.KVElementsPerToken,
			Architecture: str(m.Architecture), ContextLength: m.ContextLength, Available: m.Available, Reason: str(m.Reason),
			Path: m.Path, DeletePath: strings.TrimSpace(m.DeletePath), Deletable: remoteModelDeletable(m, primaryRoot),
		})
	}

	// The launch preset identifies a model by name. GGUF quantizations often
	// share general.name, so use the filename when the display name collides.
	for i := range reg.Models {
		m := &reg.Models[i]
		if names[m.Name] > 1 {
			m.Name = remotePathBase(m.Path)
			if files[m.Name] > 1 || names[m.Name] > 0 {
				m.Name = appendPathDisambiguatorHash(m.Name, m.Path, false)
			}
		}
	}
}

func projectScannedEngine(e inferyard.ScannedEngine, platform string, seenNames map[string]int) (EngineAsset, registryEntry) {
	name := remoteEngineDisplayName(e, seenNames)
	family := cmp.Or(version.NormalizeCatalogFamilyID(e.Family, name, e.Path), strings.TrimSpace(e.Family))
	isInstallJSON := strings.EqualFold(remotePathBase(e.Path), "installation.json")
	installMode := cmp.Or(strings.TrimSpace(e.InstallMode), pickStr(isInstallJSON, "managed_venv", "binary"))
	kind := pickStr(installMode == "managed_venv" || isInstallJSON, "local_installation", "binary")
	managed, deletable := e.Managed != nil && *e.Managed, e.Deletable != nil && *e.Deletable
	source := pickStr(managed, l10n.TR("core.registry.source.managed"), l10n.TR("core.registry.source.local_engine"))
	asset := EngineAsset{
		Name: name, Family: family, Kind: kind, Source: source, Managed: managed, InstallMode: installMode,
		Python: strings.TrimSpace(e.Python), Version: strings.TrimSpace(e.Version), Distribution: strings.TrimSpace(e.Distribution),
		Backend:       cmp.Or(NormalizeComputeBackend(e.Backend), DetectEngineBackend(EngineBackendQuery{Family: family, EnginePath: e.Path, Name: name, Distribution: strings.TrimSpace(e.Distribution), Platform: platform})),
		Path:          e.Path, DeletePath: strings.TrimSpace(e.DeletePath),
		MLXVLMVersion: packageVersionFromMap(e.Packages, "mlx-vlm"),
		Deletable:     deletable,
	}
	entry := registryEntry{path: e.Path, rawPath: e.Path, family: family, receipt: str(e.Receipt), displayName: name, engine: asset}
	if kind == "local_installation" {
		entry.installation = e.Path
	}
	return asset, entry
}

func pickStr(cond bool, a, b string) string {
	if cond {
		return a
	}
	return b
}

func resolveNodeAssetScan(snap NodeSnapshot) *inferyard.AssetScan {
	if snap.AssetsSnapshot.Parsed != nil {
		return snap.AssetsSnapshot.Parsed
	}
	if len(snap.AssetsSnapshot.Snapshot) == 0 {
		return nil
	}
	if parsed, err := inferyard.ParseAssetScan(snap.AssetsSnapshot.Snapshot); err == nil {
		return &parsed
	}
	return nil
}

func nodeModelRoots(record NodeRecord) []string {
	var roots []string
	if root := strings.TrimSpace(record.ModelsRoot); root != "" {
		roots = append(roots, root)
	}
	for _, extra := range record.ExtraModelsRoots {
		if trimmed := strings.TrimSpace(extra); trimmed != "" {
			roots = append(roots, trimmed)
		}
	}
	return roots
}

func firstModelsRootFreeBytes(roots []inferyard.ScannedRoot) *int64 {
	for _, r := range roots {
		if r.Kind == "models" && r.DiskFreeBytes != nil {
			return ptr(*r.DiskFreeBytes)
		}
	}
	return nil
}

func projectNodeRegistry(snap NodeSnapshot) (Registry, []registryEntry, map[string]string) {
	reg := Registry{
		Refreshing: snap.AssetsSnapshot.AssetsRefreshing || snap.Refreshing,
		ModelError: snap.AssetsSnapshot.AssetsError,
		ModelRoots: nodeModelRoots(snap.Record),
	}
	scanned := resolveNodeAssetScan(snap)
	reg.ScanIncomplete = scanned == nil || snap.AssetsSnapshot.AssetsError != nil
	if scanned == nil {
		return reg, nil, nil
	}
	if scanned.TotalModelBytes != nil {
		reg.TotalModelBytes = *scanned.TotalModelBytes
	}
	reg.DiskFreeBytes = firstModelsRootFreeBytes(scanned.Roots)
	projectScannedModels(scanned, strings.TrimSpace(snap.Record.ModelsRoot), &reg)
	entries, versionByName, seenNames := make([]registryEntry, 0, len(scanned.Engines)), make(map[string]string, len(scanned.Engines)), map[string]int{}
	platform := strings.TrimSpace(snap.Record.Platform)
	for _, e := range scanned.Engines {
		asset, entry := projectScannedEngine(e, platform, seenNames)
		reg.Engines, entries = append(reg.Engines, asset), append(entries, entry)
		if asset.Version != "" {
			versionByName[asset.Name] = asset.Version
		}
	}
	ApplyDefaultEngineFlags(reg.Engines, nil, nil)
	if len(reg.Engines) > 0 {
		reg.DefaultEngine = reg.Engines[0].Name
		for _, eng := range reg.Engines {
			if eng.IsDefault {
				reg.DefaultEngine = eng.Name
				break
			}
		}
	}
	return reg, entries, versionByName
}

func ProjectNodeRegistry(snap NodeSnapshot) Registry {
	reg, _, _ := projectNodeRegistry(snap)
	return reg
}

func (s *Service) NodeRegistry(nodeID string) (Registry, *ApiError) {
	if isLocalNode(nodeID) {
		return s.Registry(), nil
	}
	snap, apiErr := s.Node(nodeID)
	if apiErr != nil {
		return Registry{}, apiErr
	}
	reg, _, _ := projectNodeRegistry(snap)
	return reg, nil
}

func collectNodeUpstreamTargets(entries []registryEntry, versionByName map[string]string, platform string) []engineCheckUpstreamTarget {
	seen := map[string]engineCheckUpstreamTarget{}
	for _, entry := range entries {
		fam := version.NormalizeCatalogFamilyID(entry.engine.Family, entry.family, entry.engine.Name, entry.path)
		dist, pyMinor := "", ""
		switch fam {
		case "llama-cpp":
			dist = remoteLlamaDistribution(entry, cmp.Or(strings.TrimSpace(versionByName[entry.engine.Name]), strings.TrimSpace(entry.engine.Version)))
		case "vllm", "omlx":
			pyMinor = cmp.Or(version.ParsePythonMinor(entry.engine.Python), "12")
		}
		addEngineUpstreamTarget(seen, fam, dist, platform, pyMinor)
	}
	targets := make([]engineCheckUpstreamTarget, 0, len(seen))
	for _, t := range seen {
		targets = append(targets, t)
	}
	return targets
}

func (s *Service) NodeEngineUpdates(nodeID string) EngineUpdatesStatus {
	if isLocalNode(nodeID) {
		return s.EngineUpdateStatus()
	}
	snap, apiErr := s.Node(nodeID)
	if apiErr != nil {
		return EngineUpdatesStatus{State: EngineUpdateCheckIdle, Updates: map[string]EngineUpdateInfo{}}
	}
	_, entries, versionByName := projectNodeRegistry(snap)
	var remoteReleases map[string]remoteEngineRelease
	if s.engineUpdater != nil {
		s.engineUpdater.loadCacheOnce()
		remoteReleases = s.engineUpdater.remoteSnapshot()
	}
	platform := cmp.Or(nodeRecordPlatform(snap.Record), CurrentPlatform())
	updates := evaluateEngineUpdates(engineUpdateEvalInput{
		engines: entries, versionByName: versionByName, remote: remoteReleases,
		platform: platform, remoteNode: true, defaultVLLMPyMinor: "12",
	})
	return EngineUpdatesStatus{
		State: cmp.Or(snap.EngineUpdateState, EngineUpdateCheckIdle), CheckedAt: clone(snap.EngineUpdateCheckedAt),
		UpdatableCount: countUpdatableEngineTargets(updates), Error: clone(snap.EngineUpdateErr), Updates: updates,
	}
}

func (s *Service) CheckNodeEngineUpdates(ctx context.Context, nodeID string) (EngineUpdatesStatus, *ApiError) {
	if isLocalNode(nodeID) {
		return s.CheckEngineUpdates(ctx)
	}
	if ctx == nil {
		ctx = s.ctx
	}
	snap, apiErr := s.Node(nodeID)
	if apiErr != nil {
		return EngineUpdatesStatus{}, apiErr
	}
	platform := cmp.Or(nodeRecordPlatform(snap.Record), CurrentPlatform())
	_, entries, versionByName := projectNodeRegistry(snap)
	targets := collectNodeUpstreamTargets(entries, versionByName, platform)
	var fetchErr *ApiError
	nowTime := time.Now().UTC()
	if s.engineUpdater != nil {
		nowTime = s.engineUpdater.opts.Now().UTC()
	}
	if len(targets) > 0 && s.engineUpdater != nil {
		s.engineUpdater.loadCacheOnce()
		succeeded, firstErr, apiErr := s.engineUpdater.fetchAndMergeTargets(ctx, targets, nowTime)
		if apiErr != nil {
			fetchErr = apiErr
		} else if succeeded == 0 && firstErr != nil {
			fetchErr = &ApiError{Code: "engine_update_check_failed", Message: l10n.TR("core.engine_update.err.check_failed")}
		}
	}
	if rt := s.nodes.runtime(nodeID); rt != nil {
		rt.mu.Lock()
		if fetchErr != nil {
			rt.EngineUpdateState, rt.EngineUpdateErr = EngineUpdateCheckError, clone(fetchErr)
		} else {
			nowStr := nowTime.Format(time.RFC3339)
			rt.EngineUpdateState, rt.EngineUpdateCheckedAt, rt.EngineUpdateErr = EngineUpdateCheckReady, &nowStr, nil
		}
		rt.mu.Unlock()
	}
	status := s.NodeEngineUpdates(nodeID)
	s.Bus.Publish("node.engine_updates", map[string]any{"node_id": nodeID, "status": status})
	return status, fetchErr
}

func sanitizeNodeReleaseID(raw string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return cmp.Or(strings.Trim(b.String(), "-"), "latest")
}

func matchCatalogBuildForUpdate(familyID, releaseID, platform, downloadURL string, wantCUDA bool) (string, string) {
	family, ok := DefaultEngineCatalog().FamilyByID(familyID)
	if !ok {
		return "", ""
	}
	releases := family.ReleasesForPlatform(platform, false)
	if downloadURL != "" {
		for _, rel := range releases {
			for _, build := range rel.Builds {
				for _, art := range build.Artifacts {
					if art.URL == downloadURL {
						return rel.ID, build.ID
					}
				}
			}
		}
	}
	if releaseID == "" {
		return "", ""
	}
	for _, rel := range releases {
		if rel.ID != releaseID {
			continue
		}
		for _, build := range rel.Builds {
			isCUDA := strings.Contains(strings.ToLower(build.Variant), "cuda") || strings.Contains(strings.ToLower(build.Profile), "cuda")
			if wantCUDA == isCUDA && (build.CanDirectDownloadOn(platform) || build.CanManagedVenvInstallOn(platform)) {
				return rel.ID, build.ID
			}
		}
	}
	return "", ""
}

func (s *Service) resolveNodeEngineTarget(nodeID, engineName string) (NodeSnapshot, *EngineAsset, *ApiError) {
	if !validNodeID(nodeID) || strings.TrimSpace(engineName) == "" {
		return NodeSnapshot{}, nil, Err("invalid_request")
	}
	snap, apiErr := s.Node(nodeID)
	if apiErr != nil {
		return NodeSnapshot{}, nil, apiErr
	}
	reg, _, _ := projectNodeRegistry(snap)
	for i := range reg.Engines {
		if reg.Engines[i].Name == engineName {
			return snap, &reg.Engines[i], nil
		}
	}
	return NodeSnapshot{}, nil, Err("not_found")
}

func applyNodeVenvUpdateRequest(req *NodeDownloadStartRequest, target *EngineAsset, info EngineUpdateInfo, platform string) *ApiError {
	if !target.Deletable {
		return Conflict("engine_update_not_available")
	}
	req.InstallMode, req.ReleaseID = "managed_venv", sanitizeNodeReleaseID(info.LatestVersion)
	if platform == "darwin/arm64" && len(info.WheelURLs) > 0 {
		req.WheelURLs = append([]string(nil), info.WheelURLs...)
		return nil
	}
	ver := ""
	if info.Family == "mlx-lm" {
		if trimmed := strings.TrimPrefix(strings.TrimSpace(info.LatestVersion), "v"); trimmed != "" {
			if _, ok := version.ParseSemverVersion(trimmed); ok {
				ver = trimmed
			}
		}
	}
	req.Packages = provisioning.ManagedVenvUpgradePackages(info.Family, ver)
	return nil
}

func applyNodeDownloadUpdateRequest(req *NodeDownloadStartRequest, target *EngineAsset, info EngineUpdateInfo, platform string) {
	req.InstallMode, req.Source, req.SourceURL, req.TotalBytes = "binary", "github", info.DownloadURL, info.AssetBytes
	wantCUDA := strings.Contains(strings.ToLower(target.Distribution), "cuda")
	if relID, buildID := matchCatalogBuildForUpdate(info.Family, info.ReleaseID, platform, info.DownloadURL, wantCUDA); buildID != "" {
		req.ReleaseID, req.BuildID = relID, buildID
	} else if req.ReleaseID == "" {
		req.ReleaseID = sanitizeNodeReleaseID(info.LatestVersion)
	}
	if info.Family != "llama-cpp" {
		return
	}
	if wantCUDA {
		req.OutName = sanitizeNodeReleaseID(req.Family + "-" + req.ReleaseID + "-cuda")
	} else if platform == "windows/amd64" || platform == "linux/amd64" {
		req.OutName = sanitizeNodeReleaseID(req.Family + "-" + req.ReleaseID + "-cpu")
	}
}

func (s *Service) BuildNodeEngineUpdateRequest(nodeID, engineName string) (NodeDownloadStartRequest, *ApiError) {
	snap, target, apiErr := s.resolveNodeEngineTarget(nodeID, engineName)
	if apiErr != nil {
		return NodeDownloadStartRequest{}, apiErr
	}
	info, ok := s.NodeEngineUpdates(nodeID).Updates[engineName]
	if !ok || !info.CanOneClickUpdate() {
		return NodeDownloadStartRequest{}, Conflict("engine_update_not_available")
	}
	platform := nodeRecordPlatform(snap.Record)
	req := NodeDownloadStartRequest{
		Kind: "engine", Title: strings.TrimSpace(info.Family + " " + info.LatestVersion),
		Family: info.Family, ReleaseID: info.ReleaseID, TargetPlatform: platform, Upgrade: true,
	}
	if target.Deletable {
		req.ReplacePath = target.Path
	}
	switch info.Action {
	case EngineUpdateActionVenv:
		if info.Family == "mlx-lm" && engineUpdateAtLatest(info) && slices.Contains(info.MissingComponents, "mlx-vlm") {
			return s.BuildNodeEngineMLXVLMRepairRequest(nodeID, engineName)
		}
		if err := applyNodeVenvUpdateRequest(&req, target, info, platform); err != nil {
			return NodeDownloadStartRequest{}, err
		}
	case EngineUpdateActionDownload:
		applyNodeDownloadUpdateRequest(&req, target, info, platform)
	default:
		return NodeDownloadStartRequest{}, Conflict("engine_update_not_available")
	}
	return req, nil
}

// BuildNodeEngineMLXVLMRepairRequest builds a remote in-place managed_venv
// upgrade request installing mlx-vlm into an existing remote mlx-lm venv.
func (s *Service) BuildNodeEngineMLXVLMRepairRequest(nodeID, engineName string) (NodeDownloadStartRequest, *ApiError) {
	snap, target, apiErr := s.resolveNodeEngineTarget(nodeID, engineName)
	if apiErr != nil {
		return NodeDownloadStartRequest{}, apiErr
	}
	if !strings.EqualFold(strings.TrimSpace(target.Family), "mlx-lm") ||
		target.InstallMode != "managed_venv" || !target.Deletable {
		return NodeDownloadStartRequest{}, Conflict("engine_update_not_available")
	}
	if engines.MLXVLMVersionSatisfied(target.MLXVLMVersion) {
		return NodeDownloadStartRequest{}, &ApiError{Code: "engine_up_to_date", Message: l10n.TR("core.engine_update.err.up_to_date")}
	}
	platform := nodeRecordPlatform(snap.Record)
	releaseVer := cmp.Or(strings.TrimSpace(target.Version), provisioning.MLXLMVersion)
	return NodeDownloadStartRequest{
		Kind:           "engine",
		Title:          fmt.Sprintf("mlx-lm · mlx-vlm %s", provisioning.MLXVLMVersion),
		Family:         "mlx-lm",
		ReleaseID:      sanitizeNodeReleaseID(releaseVer),
		TargetPlatform: platform,
		InstallMode:    "managed_venv",
		Upgrade:        true,
		ReplacePath:    target.Path,
		WheelURLs:      provisioning.MLXVLMRepairWheelURLs(),
		Packages:       provisioning.MLXVLMRepairPackages(),
	}, nil
}
