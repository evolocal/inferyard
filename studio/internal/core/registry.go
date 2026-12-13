package core

import (
	"cmp"
	"context"
	"encoding/json"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/platforms"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

var scanAssets = platforms.ScanAssets

func SetTestScanAssets(fn func(context.Context, platforms.ScanAssetsOptions) (*platforms.AssetScanExecution, error)) func() {
	prev := scanAssets
	scanAssets = fn
	return func() { scanAssets = prev }
}

type AssetsState struct {
	Snapshot         json.RawMessage      `json:"snapshot"`
	Parsed           *inferyard.AssetScan `json:"-"`
	CapturedAt       *string              `json:"captured_at"`
	AssetsRefreshing bool                 `json:"refreshing"`
	AssetsError      *ApiError            `json:"last_error"`
}

func (s *Service) Assets() AssetsState { s.mu.Lock(); defer s.mu.Unlock(); return clone(s.assets) }

func assetScanExitError(execRes *platforms.AssetScanExecution) *ApiError {
	code := "cli_error"
	if execRes.ExitCode == inferyard.ExitBlocked {
		code = "cli_blocked"
	}
	e := Err(code)
	if len(execRes.Limitations) > 0 {
		e.Limitations = append([]string(nil), execRes.Limitations...)
	} else if reason := strings.TrimSpace(execRes.ErrReason); reason != "" {
		e.Limitations = []string{reason}
	}
	return e
}

func parseAssetRefreshResult(execRes *platforms.AssetScanExecution) (json.RawMessage, *inferyard.AssetScan, *ApiError) {
	if execRes.ExitCode == inferyard.ExitCancelled {
		return nil, nil, Err("cancelled")
	}
	if execRes.ExitCode != 0 {
		return nil, nil, assetScanExitError(execRes)
	}
	if execRes.Details == nil {
		return nil, nil, Err("internal_error")
	}
	raw, err := canonicaljson.MarshalCompact(execRes.Details)
	if err != nil {
		return nil, nil, Err("internal_error")
	}
	scan, err := inferyard.ParseAssetScan(raw)
	if err != nil {
		return nil, nil, Err("internal_error")
	}
	return raw, &scan, nil
}

func runAssetRefresh(
	ctx context.Context,
	roots []string,
	fn func(context.Context, platforms.ScanAssetsOptions) (*platforms.AssetScanExecution, error),
) (json.RawMessage, *inferyard.AssetScan, *ApiError) {
	ctx = normalizeProgressCtx(ctx)
	if ctx.Err() != nil {
		return nil, nil, Err("cancelled")
	}
	execRes, err := fn(ctx, platforms.ScanAssetsOptions{ModelsRoots: roots})
	if isContextCancelled(ctx, err) {
		return nil, nil, Err("cancelled")
	}
	if err != nil || execRes == nil {
		return nil, nil, Err("internal_error")
	}
	return parseAssetRefreshResult(execRes)
}

func (s *Service) RefreshAssets() *ApiError {
	s.mu.Lock()
	_, roots, ok, apiErr := s.beginRefreshLocked(&s.assets.AssetsRefreshing)
	if !ok {
		s.mu.Unlock()
		return apiErr
	}
	gen, ctx, fn := s.assetsGen, s.ctx, scanAssets
	s.mu.Unlock()
	go func() {
		defer s.postSetupWG.Done()
		snapshot, parsed, failure := runAssetRefresh(ctx, roots, fn)
		s.mu.Lock()
		defer s.mu.Unlock()
		if gen != s.assetsGen {
			return
		}
		s.assets.AssetsRefreshing = false
		if failure == nil {
			s.assets.Snapshot, s.assets.Parsed, s.assets.CapturedAt, s.assets.AssetsError = snapshot, parsed, ptr(now()), nil
		} else {
			s.assets.AssetsError = failure
		}
		s.Bus.Publish("assets.updated", map[string]any{"snapshot": s.assets.Snapshot, "captured_at": s.assets.CapturedAt, "error": s.assets.AssetsError})
	}()
	return nil
}

type Registry struct {
	ModelError      *ApiError
	Refreshing      bool
	ScanIncomplete  bool
	Models          []ModelAsset
	Engines         []EngineAsset
	DefaultEngine   string
	TotalModelBytes int64
	DiskFreeBytes   *int64
	ModelRoots      []string
}

type ModelAsset struct {
	Name, Format, Architecture, Reason, Path        string
	SizeBytes, ResidentBytes, ContextLength, FileType *int64
	QuantFormat                                     string   `json:"quant_format,omitempty"`
	PackFamily                                      string   `json:"pack_family,omitempty"`
	SourceURL                                       string   `json:"source_url,omitempty"`
	DeletePath                                      string   `json:"delete_path,omitempty"`
	Available, Deletable                            bool
	CoveredPaths                                    []string `json:"-"`
}

type EngineAsset struct {
	Name, Family, Kind, Source, InstallMode, Python, Version, Distribution, Path string
	Backend                                                                      string `json:"backend,omitempty"`
	DeletePath                                                                   string `json:"delete_path,omitempty"`
	TrackKey                                                                     string `json:"track_key,omitempty"`
	MLXVLMVersion                                                                string `json:"mlx_vlm_version,omitempty"`
	Managed, LatestDownload, Deletable, IsDefault                                bool
}

type registryEntry struct {
	path, rawPath, source, installation, family, receipt, displayName string
	assetFiles                                                        []assetFileSize
	model                                                             ModelAsset
	engine                                                            EngineAsset
	modified, downloaded                                              time.Time
}

type registryData struct {
	settings        UserSettings
	modelError      *ApiError
	refreshing      bool
	scanIncomplete  bool
	models, engines []registryEntry
	modelRoots      []string
	resultsRoot     *string
	wsEngines       string
	psScope         polystrataManagedScope
	totalModelBytes int64
	diskFreeBytes   *int64
}

func (s *Service) snapshotRegistryInputs() (UserSettings, DeviceResponse, AssetsState, []DownloadTask) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, device, assets := clone(s.settings), s.device, clone(s.assets)
	device.Snapshot = append(json.RawMessage(nil), device.Snapshot...)
	device.LastError = clone(device.LastError)
	tasks := make([]DownloadTask, len(s.downloads))
	for i, d := range s.downloads {
		tasks[i] = clone(d.Task)
	}
	return u, device, assets, tasks
}

func (s *Service) registry() registryData {
	u, device, assets, tasks := s.snapshotRegistryInputs()
	data := registryData{
		settings: u, refreshing: assets.AssetsRefreshing || device.Refreshing,
		modelRoots: activeModelRoots(u, s.paths), resultsRoot: s.resultsRoot(u), wsEngines: workspaceEnginesRoot(u, s.paths),
	}
	data.psScope = polystrataManagedScopeFor(u, s.paths, data.wsEngines)
	models := map[string]int{}
	scanned, snapErr := parseAssetsSnapshot(assets)
	if snapErr != nil {
		data.modelError = snapErr
	}
	if scanned != nil {
		data.modelError, data.scanIncomplete = assets.AssetsError, assets.AssetsError != nil
		appendScannedRegistryModels(scanned, models, &data)
	} else {
		populateFallbackRegistryModels(device, assets, models, &data)
	}
	rootsFor := s.getRegistryRoots()
	if rootsFor == nil {
		rootsFor = EngineRoots
	}
	roots := rootsFor(str(u.WorkspaceRoot))
	data.engines = scanEngineBinaries(roots...)
	engines := indexScannedEngines(data.engines, roots, u)
	s.mergeCompletedDownloadTasks(tasks, u, models, engines, &data)

	installations := allKnownEngineInstallations(u, data.wsEngines, readOnlyEngineRoots(s.paths)...)
	psModels, psScope := scanPolystrataModelConfigs(installations, polystrataScanDataDirs(u, s.paths, data.wsEngines))
	for _, entry := range psModels {
		if _, found := models[entry.path]; !found {
			models[entry.path] = len(data.models)
			data.models = append(data.models, entry)
		}
	}
	data.models = deduplicatePolystrataModels(data.models, psScope)
	applyModelSourceReceipts(data.models)
	data.engines = dropInstalledBareBinaries(append(data.engines, installationEntries(installations)...), installations)
	sort.SliceStable(data.engines, func(i, j int) bool {
		a, b := data.engines[i], data.engines[j]
		if !a.downloaded.Equal(b.downloaded) {
			return a.downloaded.After(b.downloaded)
		}
		return a.modified.After(b.modified)
	})
	nameEntries(data.models, false)
	nameEntries(data.engines, true)
	applyManagedEngineMetadata(data.engines, data.wsEngines)
	s.applyVerifiedEngineChecks(data.engines)
	if len(data.engines) > 0 && !data.engines[0].downloaded.IsZero() {
		data.engines[0].engine.LatestDownload = true
	}
	data.totalModelBytes, data.diskFreeBytes = registryStorageMetrics(u, s.paths, data.modelRoots, data.models, scanned)
	return data
}

func applyModelSourceReceipts(entries []registryEntry) {
	for i := range entries {
		if entries[i].model.SourceURL == "" {
			entries[i].model.SourceURL = readModelSourceReceiptURL(entries[i].path, entries[i].model.Format)
		}
	}
}

func readModelSourceReceiptURL(assetPath, format string) string {
	cleaned := strings.TrimSpace(assetPath)
	if cleaned == "" {
		return ""
	}
	dir := filepath.Dir(cleaned)
	if format == "directory" {
		dir = cleaned
	}
	raw, err := os.ReadFile(filepath.Join(dir, "source.json"))
	if err != nil || len(raw) == 0 || len(raw) > 64*1024 {
		return ""
	}
	var doc struct {
		Platform, Repository string
	}
	if json.Unmarshal(raw, &doc) != nil {
		return ""
	}
	repo := strings.Trim(strings.TrimSpace(doc.Repository), "/")
	if repo == "" || strings.Count(repo, "/") != 1 {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(doc.Platform)) {
	case "huggingface":
		return "https://huggingface.co/" + repo
	case "modelscope":
		return "https://modelscope.cn/models/" + repo
	default:
		return ""
	}
}

func applyManagedEngineMetadata(entries []registryEntry, wsEnginesRoot string) {
	insideWorkspace := func(path string) bool {
		root, err := canonical(wsEnginesRoot)
		return wsEnginesRoot != "" && err == nil && withinCanonicalDir(root, path)
	}
	wsSource := l10n.TR("core.registry.source.workspace_engines_dir")
	userSource := l10n.TR("core.registry.source.user_engines_dir")
	for i := range entries {
		inWS := insideWorkspace(entries[i].path)
		applyManagedEntryMetadata(&entries[i], inWS)
		if entries[i].engine.Managed && entries[i].installation != "" {
			src := userSource
			if inWS {
				src = wsSource
			}
			entries[i].source = src
			entries[i].engine.Source = src
		}
	}
}

func (s *Service) Registry() Registry { return s.buildRegistryFromData(s.registry()) }

func (e registryEntry) publicModel() ModelAsset { m := e.model; m.Path = e.path; return m }

func resolvePublicEngineBackend(e registryEntry, eng EngineAsset) string {
	if eng.Backend != "" {
		return eng.Backend
	}
	if inferyard.IsStrataServerFamily(eng.Family) {
		if e.installation != "" {
			if backend := NormalizeComputeBackend(readPolystrataBackend(filepath.Dir(e.installation))); backend != "" {
				return backend
			}
		}
		if eng.Path != "" {
			if backend := NormalizeComputeBackend(readPolystrataBackend(filepath.Dir(eng.Path))); backend != "" {
				return backend
			}
		}
	}
	if eng.Family == "vllm" {
		if backend := detectVLLMVenvBackendForPlatform(cmp.Or(e.installation, eng.Path), runtime.GOOS+"/"+runtime.GOARCH); backend != "" {
			return backend
		}
	}
	return DetectEngineBackend(EngineBackendQuery{Family: eng.Family, EnginePath: eng.Path, Name: eng.Name, Distribution: eng.Distribution, CheckLocalFS: true})
}

func (e registryEntry) publicEngine() EngineAsset {
	eng := e.engine
	eng.Path = e.path
	if strings.EqualFold(strings.TrimSpace(cmp.Or(eng.Family, e.family)), "mlx-lm") && strings.TrimSpace(eng.MLXVLMVersion) == "" {
		eng.MLXVLMVersion = readLocalMLXVLMVersion(e)
	}
	if eng.Family == "llama-cpp" || (eng.Family == "" && strings.Contains(strings.ToLower(eng.Name), "llama")) {
		eng.Distribution = detectLlamaDistribution(e, eng.Version, "")
	}
	eng.Backend = resolvePublicEngineBackend(e, eng)
	eng.TrackKey = EngineDefaultTrackKey(eng)
	return eng
}

func firstDefaultEngineName(engines []EngineAsset) string {
	if len(engines) == 0 {
		return ""
	}
	for _, eng := range engines {
		if eng.IsDefault {
			return eng.Name
		}
	}
	return engines[0].Name
}

func (s *Service) buildRegistryFromData(data registryData) Registry {
	result := Registry{
		Models: []ModelAsset{}, Engines: []EngineAsset{}, ModelError: data.modelError,
		Refreshing: data.refreshing, ScanIncomplete: data.scanIncomplete,
		TotalModelBytes: data.totalModelBytes, DiskFreeBytes: data.diskFreeBytes, ModelRoots: data.modelRoots,
	}
	protectedDataDirs := protectedPolystrataDataDirs(data.settings, s.paths, data.wsEngines)
	prot := collectOtherPolystrataProtectedRefs(data.settings, s.paths, data.wsEngines, "")
	deletableModels := deletableModelRoots(data.settings, s.paths)
	symlinkRefs := collectModelSymlinkRefs(data.modelRoots)
	for _, e := range data.models {
		result.Models = append(result.Models, s.publicModelWithDeletable(e, data, deletableModels, protectedDataDirs, prot, symlinkRefs))
	}
	for _, e := range data.engines {
		eng := e.publicEngine()
		eng.Deletable = isEngineAssetDeletable(data.settings, s.paths, e.rawPath, e.path, eng.Kind, eng.Family, data.wsEngines, data.resultsRoot, data.engines) &&
			!isReadOnlyEnginePath(e.rawPath, e.path, s.paths)
		result.Engines = append(result.Engines, eng)
	}
	ApplyDefaultEngineFlags(result.Engines, data.settings.DefaultEngines, s.engineCheckStatesByPath())
	result.DefaultEngine = firstDefaultEngineName(result.Engines)
	return result
}

func (s *Service) publicModelWithDeletable(
	e registryEntry, data registryData, deletableModels, protectedDataDirs []string, prot protectedPolystrataRefs, symlinkRefs []modelSymlinkRef,
) ModelAsset {
	m := e.publicModel()
	if m.Format == "strata_pack" {
		m.Deletable = isManagedPolystrataModelDeletable(e.rawPath, e.path, data.psScope, data.resultsRoot) &&
			!isReadOnlyModelPath(e.rawPath, e.path, s.paths) && !isReadOnlyEnginePath(e.rawPath, e.path, s.paths)
		return m
	}
	m.Deletable = isModelDeletable(e.rawPath, e.path, deletableModels, data.resultsRoot) &&
		!isReadOnlyModelPath(e.rawPath, e.path, s.paths)
	if m.Deletable {
		if _, protected := resolveModelDeleteTargetProtected(e.path, m.Format, deletableModels, protectedDataDirs, prot, symlinkRefs); protected {
			m.Deletable = false
		}
	}
	return m
}

func (s *Service) resourcePath(name string, engine bool) (string, *ApiError) {
	data := s.registry()
	entries := data.models
	if engine {
		entries = data.engines
	}
	for _, entry := range entries {
		if (engine && entry.engine.Name == name) || (!engine && entry.model.Name == name && entry.model.Available) {
			return entry.path, nil
		}
	}
	return "", Err("not_found")
}
