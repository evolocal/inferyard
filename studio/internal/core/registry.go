package core

import (
	"cmp"
	"context"
	"encoding/json"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/platforms"
	"inferyard/internal/store"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

var (
	scanAssets        = platforms.ScanAssets
	scanAssetsStubbed bool
)

func SetTestScanAssets(fn func(context.Context, platforms.ScanAssetsOptions) (*platforms.AssetScanExecution, error)) func() {
	prev := scanAssets
	prevStubbed := scanAssetsStubbed
	scanAssets = fn
	scanAssetsStubbed = true
	return func() {
		scanAssets = prev
		scanAssetsStubbed = prevStubbed
	}
}

type AssetsState struct {
	Snapshot         json.RawMessage      `json:"snapshot"`
	Parsed           *inferyard.AssetScan `json:"-"`
	CapturedAt       *string              `json:"captured_at"`
	AssetsRefreshing bool                 `json:"refreshing"`
	AssetsError      *ApiError            `json:"last_error"`
}

// AssetScan returns the cached typed AssetScan when present, falling back to
// parsing raw wire Snapshot JSON only when Parsed has not been populated yet.
func (a AssetsState) AssetScan() (*inferyard.AssetScan, error) {
	if a.Parsed != nil {
		return a.Parsed, nil
	}
	if len(a.Snapshot) == 0 {
		return nil, nil
	}
	parsed, err := inferyard.ParseAssetScan(a.Snapshot)
	if err != nil {
		return nil, err
	}
	return &parsed, nil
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
	scan, err := execRes.TypedResult()
	if err != nil {
		return nil, nil, Err("internal_error")
	}
	var raw json.RawMessage
	if execRes.Details != nil {
		raw, err = canonicaljson.MarshalCompact(execRes.Details)
		if err != nil {
			return nil, nil, Err("internal_error")
		}
	} else {
		raw, err = json.Marshal(scan)
		if err != nil {
			return nil, nil, Err("internal_error")
		}
	}
	return raw, &scan, nil
}

func runAssetRefreshDetailed(
	ctx context.Context,
	roots []string,
	fn func(context.Context, platforms.ScanAssetsOptions) (*platforms.AssetScanExecution, error),
) (json.RawMessage, *inferyard.AssetScan, []map[string]any, *ApiError) {
	ctx = normalizeProgressCtx(ctx)
	if ctx.Err() != nil {
		return nil, nil, nil, Err("cancelled")
	}
	execRes, err := fn(ctx, platforms.ScanAssetsOptions{ModelsRoots: roots})
	if isContextCancelled(ctx, err) {
		return nil, nil, nil, Err("cancelled")
	}
	if err != nil || execRes == nil {
		return nil, nil, nil, Err("internal_error")
	}
	raw, scan, apiErr := parseAssetRefreshResult(execRes)
	return raw, scan, execRes.DiscoveredGGUFModels, apiErr
}

func runAssetRefresh(
	ctx context.Context,
	roots []string,
	fn func(context.Context, platforms.ScanAssetsOptions) (*platforms.AssetScanExecution, error),
) (json.RawMessage, *inferyard.AssetScan, *ApiError) {
	raw, scan, _, apiErr := runAssetRefreshDetailed(ctx, roots, fn)
	return raw, scan, apiErr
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
	s.evictRegistryCache()
	go func() {
		defer s.postSetupWG.Done()
		scanCtx := s.withWorkspaceModelCache(ctx)
		snapshot, parsed, failure := runAssetRefresh(scanCtx, roots, fn)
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
		s.evictRegistryCache()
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
	Name, Format, Architecture, Reason, Path          string
	SizeBytes, ResidentBytes, ContextLength, FileType *int64
	BlockCount                                        *int64   `json:"block_count,omitempty"`
	HeadCountKV                                       *int64   `json:"head_count_kv,omitempty"`
	HeadDim                                           *int64   `json:"head_dim,omitempty"`
	KVElementsPerToken                                *int64   `json:"kv_elements_per_token,omitempty"`
	QuantFormat                                       string   `json:"quant_format,omitempty"`
	PackFamily                                        string   `json:"pack_family,omitempty"`
	SourceURL                                         string   `json:"source_url,omitempty"`
	DeletePath                                        string   `json:"delete_path,omitempty"`
	Available, Deletable                              bool
	CoveredPaths                                      []string `json:"-"`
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
	models, engines    []registryEntry
	installations      []string
	watchedEnginePaths []string
	modelRoots         []string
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
	customRoots := s.getRegistryRoots()
	data := registryData{
		settings: u, refreshing: assets.AssetsRefreshing || device.Refreshing,
		modelRoots: activeModelRoots(u, s.paths), resultsRoot: s.resultsRoot(u), wsEngines: workspaceEnginesRoot(u, s.paths),
	}
	models := map[string]int{}
	scanned, snapErr := parseAssetsSnapshot(assets)
	if snapErr != nil {
		data.modelError = snapErr
	}

	rootsFor := customRoots
	if rootsFor == nil {
		rootsFor = EngineRoots
	}
	roots := rootsFor(str(u.WorkspaceRoot))
	engKey := s.makeEnginesCacheKey(u, tasks, roots)
	enginesCached := false
	var visitedDirs []string
	if cachedEng, cachedInst, cachedWatched, ok := s.lookupEnginesSnapCache(engKey); ok {
		data.engines = cachedEng
		data.installations = cachedInst
		data.watchedEnginePaths = cachedWatched
		enginesCached = true
	}

	// Run independent model discovery and cold engine discovery in parallel.
	var scanWG sync.WaitGroup
	scanWG.Add(1)
	go func() {
		defer scanWG.Done()
		data.psScope = polystrataManagedScopeFor(u, s.paths, data.wsEngines)
	}()
	if !enginesCached {
		scanWG.Add(1)
		go func() {
			defer scanWG.Done()
			data.engines, data.installations, visitedDirs = s.scanRegistryEnginesUncached(u, tasks, roots, data.wsEngines)
			data.watchedEnginePaths = visitedDirs
		}()
	}
	if scanned != nil {
		data.modelError, data.scanIncomplete = assets.AssetsError, assets.AssetsError != nil
		appendScannedRegistryModels(scanned, models, &data)
	} else {
		populateFallbackRegistryModels(device, assets, models, &data)
	}
	scanWG.Wait()

	s.mergeCompletedModelDownloads(tasks, u, models, &data)

	psModels, psScope := scanPolystrataModelConfigs(data.installations, polystrataScanDataDirs(u, s.paths, data.wsEngines))
	for _, entry := range psModels {
		if _, found := models[entry.path]; !found {
			models[entry.path] = len(data.models)
			data.models = append(data.models, entry)
		}
	}
	data.models = deduplicatePolystrataModels(data.models, psScope)
	applyModelSourceReceipts(data.models)
	nameEntries(data.models, false)
	data.totalModelBytes, data.diskFreeBytes = registryStorageMetrics(u, s.paths, data.modelRoots, data.models, scanned)
	if !enginesCached {
		watched := collectEngineOnlyWatched(roots, visitedDirs, data.wsEngines, s.paths, data.installations, data.engines)
		s.storeEnginesSnapCache(engKey, watched, data.engines, data.installations, visitedDirs)
	}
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
	applyManagedEngineMetadataWithDB(entries, wsEnginesRoot, nil)
}

func applyManagedEngineMetadataWithDB(entries []registryEntry, wsEnginesRoot string, wsDB *store.WorkspaceDB) {
	insideWorkspace := func(path string) bool {
		root, err := canonical(wsEnginesRoot)
		return wsEnginesRoot != "" && err == nil && withinCanonicalDir(root, path)
	}
	wsSource := l10n.TR("core.registry.source.workspace_engines_dir")
	userSource := l10n.TR("core.registry.source.user_engines_dir")
	for i := range entries {
		inWS := insideWorkspace(entries[i].path)
		applyManagedEntryMetadataWithDB(&entries[i], inWS, wsDB)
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

func (s *Service) Registry() Registry { return s.registryCached() }

func (e registryEntry) publicModel() ModelAsset { m := e.model; m.Path = e.path; return m }

func resolvePublicEngineBackend(e registryEntry, eng EngineAsset) string {
	if eng.Backend != "" {
		return eng.Backend
	}
	if inferyard.SupportsRuntimeConfig(eng.Family) {
		var dirs []string
		if e.installation != "" {
			dirs = append(dirs, filepath.Dir(e.installation))
		}
		if eng.Path != "" {
			dirs = append(dirs, filepath.Dir(eng.Path))
		}
		for _, dir := range uniqueCleanPaths(dirs) {
			if backend := NormalizeComputeBackend(readPolystrataBackend(dir)); backend != "" {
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
	var (
		prot        protectedPolystrataRefs
		symlinkRefs []modelSymlinkRef
		builtEng    []EngineAsset
		wg          sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		prot = collectOtherPolystrataProtectedRefs(data.settings, s.paths, data.wsEngines, "")
	}()
	go func() {
		defer wg.Done()
		delCtx := newRegistryDeletableContext(data.settings, s.paths, data.wsEngines, data.engines, data.installations)
		builtEng = make([]EngineAsset, 0, len(data.engines))
		for _, e := range data.engines {
			eng := e.publicEngine()
			eng.Deletable = delCtx.isEngineAssetDeletable(e.rawPath, e.path, eng.Kind, eng.Family, data.resultsRoot) &&
				!isReadOnlyEnginePath(e.rawPath, e.path, s.paths)
			builtEng = append(builtEng, eng)
		}
		ApplyDefaultEngineFlags(builtEng, data.settings.DefaultEngines, s.engineCheckStatesByPath())
	}()
	protectedDataDirs := protectedPolystrataDataDirs(data.settings, s.paths, data.wsEngines)
	deletableModels := deletableModelRoots(data.settings, s.paths)
	symlinkRefs = collectModelSymlinkRefs(data.modelRoots)
	wg.Wait()
	for _, e := range data.models {
		result.Models = append(result.Models, s.publicModelWithDeletable(e, data, deletableModels, protectedDataDirs, prot, symlinkRefs))
	}
	result.Engines = builtEng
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
