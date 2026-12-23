package core

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	iyconfig "inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engine"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	resourceWindow, maxTotalResourceSamples, maxInstallationBytes = 600, 1200, 1 << 20
	installationCheckTimeout, engineDetectTimeout                 = 5 * time.Minute, 30 * time.Second
)

type (
	InitLocalEngineRequest struct {
		Family           string   `json:"family"`
		Executable       string   `json:"executable"`
		WorkingDirectory string   `json:"working_directory,omitempty"`
		RuntimeRoots     []string `json:"runtime_roots,omitempty"`
		DataDir          string   `json:"data_dir,omitempty"`
	}
	AssetsState struct {
		Snapshot         json.RawMessage      `json:"snapshot"`
		Parsed           *inferyard.AssetScan `json:"-"`
		CapturedAt       *string              `json:"captured_at"`
		AssetsRefreshing bool                 `json:"refreshing"`
		AssetsError      *ApiError            `json:"last_error"`
	}
	Registry struct {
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
	ModelAsset struct {
		Name, Format, Architecture, Reason, Path          string
		SizeBytes, ResidentBytes, ContextLength, FileType *int64
		BlockCount                                        *int64 `json:"block_count,omitempty"`
		HeadCountKV                                       *int64 `json:"head_count_kv,omitempty"`
		HeadDim                                           *int64 `json:"head_dim,omitempty"`
		KVElementsPerToken                                *int64 `json:"kv_elements_per_token,omitempty"`
		QuantFormat                                       string `json:"quant_format,omitempty"`
		PackFamily                                        string `json:"pack_family,omitempty"`
		SourceURL                                         string `json:"source_url,omitempty"`
		SourceKind                                        string `json:"source_kind,omitempty"`
		SourceLabel                                       string `json:"source_label,omitempty"`
		DeletePath                                        string `json:"delete_path,omitempty"`
		Available, Deletable                              bool
		CoveredPaths                                      []string `json:"-"`
	}
	EngineAsset struct {
		Name, Family, Kind, Source, InstallMode, Python, Version, Distribution, Path string
		Backend                                                                      string `json:"backend,omitempty"`
		DeletePath                                                                   string `json:"delete_path,omitempty"`
		TrackKey                                                                     string `json:"track_key,omitempty"`
		MLXVLMVersion                                                                string `json:"mlx_vlm_version,omitempty"`
		Managed, LatestDownload, Deletable, IsDefault                                bool
	}
	registryEntry struct {
		path, rawPath, source, installation, family, receipt, displayName string
		assetFiles                                                        []assetFileSize
		model                                                             ModelAsset
		engine                                                            EngineAsset
		modified, downloaded                                              time.Time
	}
	registryData struct {
		settings                   UserSettings
		modelError                 *ApiError
		refreshing, scanIncomplete bool
		models, engines            []registryEntry
		installations, modelRoots  []string
		resultsRoot, diskFreeBytes *string
		wsEngines                  string
		psScope                    polystrataManagedScope
		totalModelBytes            int64
		diskFree                   *int64
	}
	SuggestedModelDir struct {
		Label, Path, Kind string
		ModelCount        int
		CountKnown        bool
	}
	AssetDeleteInfo   struct {
		Kind, Name, TargetPath, Fingerprint, Scope string
		ReclaimableBytes                           *int64
		PreservedShared, PreservedExternal         bool
		KeepsModelData                             bool
	}
	modelSymlinkRef     struct{ linkPath, targetPath string }
	splitGGUFDeletePlan struct {
		primaryPath, removeParentDir              string
		regularFiles, symlinkShards, cleanupFiles []string
		reclaimableBytes                          int64
	}
)

var (
	scanAssets               = platforms.ScanAssets
	scanAssetsStubbed        bool
	llamaCppBuildPattern     = regexp.MustCompile(`^(?:llama-cpp-|llama-)?(?:upstream-)?(prism-)?(b\d+|v\d+(?:\.\d+)*)(?:-[0-9a-f]{7,40})?(?:-\d+)?$`)
	validLocalEngineFamilies = engine.IDs()
	errUnsafeAssetTree       = errors.New("unsafe asset tree")
)

func hasKey[K comparable, V any](m map[K]V, k K) bool { _, ok := m[k]; return ok }
func SetTestScanAssets(fn func(context.Context, platforms.ScanAssetsOptions) (*platforms.AssetScanExecution, error)) func() {
	prev, prevStubbed := scanAssets, scanAssetsStubbed
	scanAssets, scanAssetsStubbed = fn, true
	return func() { scanAssets, scanAssetsStubbed = prev, prevStubbed }
}
func DiskFreeBytesForPath(p string) *int64 {
	if resolved, err := canonical(strings.TrimSpace(p)); strings.TrimSpace(p) != "" && err == nil {
		if info, err := os.Stat(resolved); err == nil && info.IsDir() {
			if free, err := platforms.DiskFreeBytes(resolved); err == nil && free >= 0 {
				return ptr(free)
			}
		}
	}
	return nil
}
func (a AssetsState) AssetScan() (*inferyard.AssetScan, error) {
	if a.Parsed != nil || len(a.Snapshot) == 0 {
		return a.Parsed, nil
	}
	parsed, err := inferyard.ParseAssetScan(a.Snapshot)
	return pick(err == nil, &parsed, (*inferyard.AssetScan)(nil)), err
}
func (s *Service) Assets() AssetsState { s.mu.Lock(); defer s.mu.Unlock(); return clone(s.assets) }
func runAssetRefreshDetailed(ctx context.Context, roots []string, fn func(context.Context, platforms.ScanAssetsOptions) (*platforms.AssetScanExecution, error)) (json.RawMessage, *inferyard.AssetScan, []map[string]any, *ApiError) {
	if ctx = normalizeProgressCtx(ctx); ctx.Err() != nil {
		return nil, nil, nil, Err("cancelled")
	}
	execRes, err := fn(ctx, platforms.ScanAssetsOptions{ModelsRoots: roots})
	if isContextCancelled(ctx, err) || (execRes != nil && execRes.ExitCode == inferyard.ExitCancelled) {
		return nil, nil, nil, Err("cancelled")
	}
	if err != nil || execRes == nil {
		return nil, nil, nil, Err("internal_error")
	}
	if execRes.ExitCode != 0 {
		e := Err(pickStr(execRes.ExitCode == inferyard.ExitBlocked, "cli_blocked", "cli_error"))
		if len(execRes.Limitations) > 0 {
			e.Limitations = slices.Clone(execRes.Limitations)
		} else if reason := strings.TrimSpace(execRes.ErrReason); reason != "" {
			e.Limitations = []string{reason}
		}
		return nil, nil, nil, e
	}
	scan, err := execRes.TypedResult()
	if err != nil {
		return nil, nil, nil, Err("internal_error")
	}
	var raw json.RawMessage
	if execRes.Details != nil {
		raw, err = canonicaljson.MarshalCompact(execRes.Details)
	} else {
		raw, err = json.Marshal(scan)
	}
	if err != nil {
		return nil, nil, nil, Err("internal_error")
	}
	return raw, &scan, execRes.DiscoveredGGUFModels, nil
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
		snapshot, parsed, _, failure := runAssetRefreshDetailed(s.withWorkspaceModelCache(ctx), roots, fn)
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
func (s *Service) snapshotRegistryInputs() (UserSettings, DeviceResponse, AssetsState, []DownloadTask) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, device, assets := clone(s.settings), s.device, clone(s.assets)
	device.Snapshot, device.LastError = append(json.RawMessage(nil), device.Snapshot...), clone(device.LastError)
	tasks := make([]DownloadTask, len(s.downloads))
	for i, d := range s.downloads {
		tasks[i] = clone(d.Task)
	}
	return u, device, assets, tasks
}
func (s *Service) registry() registryData {
	u, device, assets, tasks := s.snapshotRegistryInputs()
	roots := s.engineSearchRoots(str(u.WorkspaceRoot))
	data := registryData{settings: u, refreshing: assets.AssetsRefreshing || device.Refreshing, modelRoots: activeModelRoots(u, s.paths), resultsRoot: s.resultsRoot(u), wsEngines: workspaceEnginesRoot(u, s.paths)}
	models := map[string]int{}
	scanned, snapErr := assets.AssetScan()
	if snapErr != nil {
		data.modelError = &ApiError{Code: "cli_error", Message: l10n.TR("core.registry.err.asset_snapshot_unreadable")}
	}
	var wg sync.WaitGroup
	wg.Go(func() { data.psScope = polystrataManagedScopeFor(u, s.paths, data.wsEngines) })
	wg.Go(func() { data.engines, data.installations = s.scanRegistryEngines(u, tasks, roots, data.wsEngines) })
	if scanned != nil {
		data.modelError, data.scanIncomplete = assets.AssetsError, assets.AssetsError != nil
		for _, m := range scanned.Models {
			if p, err := canonical(m.Path); err == nil && filepath.IsAbs(p) && !hasKey(models, p) {
				disp := ""
				if trimmed := strings.TrimSpace(m.Name); trimmed != "" && (platforms.IsOllamaBlobPath(m.Path) || platforms.IsOllamaBlobPath(p) || isHFSnapshotPath(m.Path) || isHFSnapshotPath(p)) {
					disp = trimmed
				}
				models[p], data.models = len(data.models), append(data.models, registryEntry{
					path: p, rawPath: m.Path, displayName: disp, source: l10n.TR(pickStr(m.Format == "directory", "core.registry.source.model_directory", "core.registry.source.local_model")),
					model: ModelAsset{Name: cmp.Or(disp, filepath.Base(p)), Format: m.Format, SizeBytes: m.SizeBytes, FileType: m.FileType, QuantFormat: m.QuantFormat, BlockCount: m.BlockCount, HeadCountKV: m.HeadCountKV, HeadDim: m.HeadDim, KVElementsPerToken: m.KVElementsPerToken, Architecture: str(m.Architecture), ContextLength: m.ContextLength, Available: m.Available, Reason: str(m.Reason)},
				})
			}
		}
	} else {
		populateFallbackRegistryModels(device, assets, models, &data)
	}
	wg.Wait()
	for _, task := range tasks {
		if task.State == "done" && task.Kind == "model" {
			appendDownloadedModelEntries(task.OutDir, s.modelsRoot(u), models, &data.models)
		}
	}
	psModels, psScope := scanPolystrataModelConfigs(data.installations, polystrataScanDataDirs(u, s.paths, data.wsEngines))
	for _, entry := range psModels {
		if !hasKey(models, entry.path) {
			models[entry.path], data.models = len(data.models), append(data.models, entry)
		}
	}
	if len(psScope.dataDirs) > 0 {
		data.models = slices.DeleteFunc(slices.Clone(data.models), func(e registryEntry) bool { return e.model.Format == "gguf" && psScope.covers(e.path) })
	}
	for i := range data.models {
		if data.models[i].model.SourceURL == "" {
			data.models[i].model.SourceURL = readModelSourceReceiptURL(data.models[i].path, data.models[i].model.Format)
		}
	}
	nameEntries(data.models, false)
	data.totalModelBytes, data.diskFree = registryStorageMetrics(u, s.paths, data.modelRoots, data.models, scanned)
	return data
}
func populateFallbackRegistryModels(device DeviceResponse, assets AssetsState, models map[string]int, data *registryData) {
	data.modelError = device.LastError
	if data.modelError == nil && assets.AssetsError != nil && assets.AssetsError.Code != "cli_outdated" {
		data.modelError = assets.AssetsError
	}
	var rawSnap struct {
		Models []struct {
			Path, Architecture, Status, Reason string
			SizeBytes                          *int64 `json:"size_bytes"`
			ContextLength                      *int64 `json:"context_length"`
			BlockCount                         *int64 `json:"block_count"`
			HeadCountKV                        *int64 `json:"head_count_kv"`
			HeadDim                            *int64 `json:"head_dim"`
			KVElementsPerToken                 *int64 `json:"kv_elements_per_token"`
			ChatTemplateAvailable              *bool  `json:"chat_template_available"`
		}
	}
	posPtr := func(p *int64) *int64 { return cloneValPtr(pick(p != nil && *p > 0, p, (*int64)(nil))) }
	parseErr := json.Unmarshal(device.Snapshot, &rawSnap)
	if parseErr == nil {
		for _, m := range rawSnap.Models {
			if p, err := canonical(m.Path); err == nil && filepath.IsAbs(p) && !hasKey(models, p) {
				avail, reason := m.Status == "available", m.Reason
				if avail && m.ChatTemplateAvailable != nil && !*m.ChatTemplateAvailable {
					avail, reason = false, "chat_template_unavailable"
				}
				models[p], data.models = len(data.models), append(data.models, registryEntry{
					path: p, rawPath: m.Path, source: l10n.TR("core.registry.source.device_snapshot"),
					model: ModelAsset{Name: filepath.Base(p), Format: "gguf", SizeBytes: m.SizeBytes, BlockCount: posPtr(m.BlockCount), HeadCountKV: posPtr(m.HeadCountKV), HeadDim: posPtr(m.HeadDim), KVElementsPerToken: posPtr(m.KVElementsPerToken), Architecture: m.Architecture, ContextLength: m.ContextLength, Available: avail, Reason: reason},
				})
			}
		}
	}
	data.scanIncomplete = len(device.Snapshot) == 0 || parseErr != nil || device.LastError != nil || assets.AssetsError != nil
	if len(device.Snapshot) > 0 && parseErr != nil {
		data.modelError = &ApiError{Code: "cli_error", Message: l10n.TR("core.registry.err.device_snapshot_unreadable")}
	}
	for i, root := range data.modelRoots {
		local, failure := scanDirectoryModels(root)
		if i == 0 && data.modelError == nil {
			data.modelError = failure
		}
		for _, entry := range local {
			if !hasKey(models, entry.path) {
				models[entry.path], data.models = len(data.models), append(data.models, entry)
			}
		}
	}
}
func (s *Service) scanRegistryEngines(u UserSettings, tasks []DownloadTask, roots []string, wsEngines string) ([]registryEntry, []string) {
	entries := scanEngineBinaries(roots...)
	engineIdx := make(map[string]int, len(entries))
	for i, e := range entries {
		id := cleanOrCanonical(e.path)
		entries[i].path, engineIdx[id], entries[i].source = id, i, l10n.TR(pickStr(len(roots) > 0 && e.source == roots[0] && str(u.WorkspaceRoot) != "", "core.registry.source.workspace_engines_dir", "core.registry.source.user_engines_dir"))
	}
	engRoot := filepath.Join(str(workspaceRoot(u)), "engines")
	if s.paths != nil {
		engRoot = s.paths.Engines
	}
	for _, task := range tasks {
		if task.State == "done" && task.Kind == "engine" {
			if entry, p, ok := downloadedEngineEntry(task, engRoot); ok {
				if i, found := engineIdx[p]; found {
					entries[i] = entry
				} else {
					engineIdx[p], entries = len(entries), append(entries, entry)
				}
			}
		}
	}
	installations := allKnownEngineInstallations(u, wsEngines, readOnlyEngineRoots(s.paths)...)
	entries = dropInstalledBareBinaries(append(entries, installationEntries(installations)...), installations)
	sort.SliceStable(entries, func(i, j int) bool {
		return pick(!entries[i].downloaded.Equal(entries[j].downloaded), entries[i].downloaded.After(entries[j].downloaded), entries[i].modified.After(entries[j].modified))
	})
	nameEntries(entries, true)
	applyManagedEngineMetadata(entries, wsEngines)
	s.checkMu.Lock()
	for i := range entries {
		if entry, ok := s.checks[entries[i].path]; ok && entry.verified && entry.result.State == EngineCheckEligible {
			entries[i].engine = EngineWithVerifiedVersion(entries[i].engine, entry.result)
		}
	}
	s.checkMu.Unlock()
	if len(entries) > 0 && !entries[0].downloaded.IsZero() {
		entries[0].engine.LatestDownload = true
	}
	return entries, installations
}
func (s *Service) registryEngines() []registryEntry {
	u, _, _, tasks := s.snapshotRegistryInputs()
	entries, _ := s.scanRegistryEngines(u, tasks, s.engineSearchRoots(str(u.WorkspaceRoot)), workspaceEnginesRoot(u, s.paths))
	return entries
}
func (s *Service) Registry() Registry { return s.buildRegistryFromData(s.registry()) }
func (s *Service) RegistryAndEvidence(summaries []ReportSummary, history RunHistoryResponse) (Registry, map[string]ModelEvidenceSummary) {
	data := s.registry()
	return s.buildRegistryFromData(data), s.modelBenchmarkEvidenceFromData(summaries, history, data)
}
func (s *Service) resourcePath(name string, engine bool) (string, *ApiError) {
	data := s.registry()
	for _, e := range pick(engine, data.engines, data.models) {
		if (engine && e.engine.Name == name) || (!engine && e.model.Name == name && e.model.Available) {
			return e.path, nil
		}
	}
	return "", Err("not_found")
}
func (e registryEntry) publicModel() ModelAsset { m := e.model; m.Path = e.path; return m }
func (e registryEntry) publicEngine() EngineAsset {
	eng := e.engine
	eng.Path = e.path
	if strings.EqualFold(strings.TrimSpace(cmp.Or(eng.Family, e.family)), "mlx-lm") && strings.TrimSpace(eng.MLXVLMVersion) == "" {
		if vr := cmp.Or(venvRootFromEntry(e), engines.VenvRootFromExecutable(e.installation)); vr != "" {
			eng.MLXVLMVersion = engines.VenvPackageVersion(vr, "mlx-vlm")
		}
		eng.MLXVLMVersion = cmp.Or(eng.MLXVLMVersion, DetectLocalEngineMLXVLMVersion(EngineAsset{Path: e.path}))
	}
	if eng.Family == "llama-cpp" || (eng.Family == "" && strings.Contains(strings.ToLower(eng.Name), "llama")) {
		eng.Distribution = detectLlamaDistribution(e, eng.Version, "")
	}
	if eng.Backend == "" {
		if inferyard.SupportsRuntimeConfig(eng.Family) {
			for _, dir := range uniqueCleanPaths([]string{parentDirIfNonEmpty(e.installation), parentDirIfNonEmpty(eng.Path)}) {
				if backend := NormalizeComputeBackend(readPolystrataBackend(dir)); backend != "" {
					eng.Backend = backend
					break
				}
			}
		} else if hw, ok := engine.HardwareOf(eng.Family); ok && hw.SupportsAppleMetalVenv && runtime.GOOS+"/"+runtime.GOARCH == "darwin/arm64" {
			if vr := venvRootFromExecutablePath(cmp.Or(e.installation, eng.Path)); vr != "" {
				eng.Backend = pickStr(engines.HasVenvPackage(vr, "vllm-metal"), "metal", pickStr(engines.HasVenvPackage(vr, "vllm"), "cpu", ""))
			}
		}
		eng.Backend = cmp.Or(eng.Backend, DetectEngineBackend(EngineBackendQuery{Family: eng.Family, EnginePath: eng.Path, Name: eng.Name, Distribution: eng.Distribution, CheckLocalFS: true}))
	}
	eng.TrackKey = EngineDefaultTrackKey(eng)
	return eng
}
func (s *Service) buildRegistryFromData(data registryData) Registry {
	result := Registry{Models: []ModelAsset{}, Engines: []EngineAsset{}, ModelError: data.modelError, Refreshing: data.refreshing, ScanIncomplete: data.scanIncomplete, TotalModelBytes: data.totalModelBytes, DiskFreeBytes: data.diskFree, ModelRoots: data.modelRoots}
	var prot protectedPolystrataRefs
	var builtEng []EngineAsset
	var wg sync.WaitGroup
	wg.Go(func() { prot = collectOtherPolystrataProtectedRefs(data.settings, s.paths, data.wsEngines, "") })
	wg.Go(func() {
		builtEng = make([]EngineAsset, 0, len(data.engines))
		for _, e := range data.engines {
			eng := e.publicEngine()
			if !isReadOnlyEnginePath(e.rawPath, e.path, s.paths) {
				if eng.Kind != "local_installation" {
					eng.Deletable = strings.TrimSpace(data.wsEngines) != "" && isPathDeletableUnderRoots(e.rawPath, e.path, []string{data.wsEngines}, data.resultsRoot)
				} else if _, resolve, isPoly, ok := managedDirEngineSpec(eng); ok {
					installDir, rok := resolve(data.settings, s.paths, e.rawPath, e.path)
					eng.Deletable = rok && !installDirHasExternalDependents(data.settings, s.paths, data.wsEngines, e.path, installDir, data.engines, isPoly)
				}
			}
			builtEng = append(builtEng, eng)
		}
		ApplyDefaultEngineFlags(builtEng, data.settings.DefaultEngines, s.engineCheckStatesByPath())
	})
	protectedDataDirs, deletableModels, symlinkRefs := protectedPolystrataDataDirs(data.settings, s.paths, data.wsEngines), collectModelRoots(data.settings, s.paths, false), collectModelSymlinkRefs(data.modelRoots)
	primaryModelsRoot := derivedModelsRoot(data.settings, s.paths)
	roModelRoots := readOnlyModelRoots(data.settings, s.paths)
	var boundROModelRoots []string
	if s.paths != nil {
		boundROModelRoots = s.paths.ReadOnlyModels
	}
	wg.Wait()
	for _, e := range data.models {
		m := e.publicModel()
		m.SourceKind, m.SourceLabel = ClassifyModelSource(e.path, primaryModelsRoot, data.settings.ExtraModelsRoots, boundROModelRoots)
		if m.Format == "strata_pack" {
			m.Deletable = isManagedPolystrataModelDeletable(e.rawPath, e.path, data.psScope, data.resultsRoot) && !isReadOnlyModelPath(e.rawPath, e.path, data.settings, s.paths) && !isReadOnlyEnginePath(e.rawPath, e.path, s.paths)
		} else if isPathDeletableUnderRoots(e.rawPath, e.path, deletableModels, data.resultsRoot) && !isReadOnlyModelPath(e.rawPath, e.path, data.settings, s.paths) {
			target, protected := resolveModelDeleteTargetProtected(e.path, m.Format, deletableModels, protectedDataDirs, prot, symlinkRefs)
			if !protected {
				st, serr := os.Lstat(target)
				protected = serr == nil && targetOverlapsReadOnlyRoots(cleanOrCanonical(target), st.IsDir(), roModelRoots)
			}
			m.Deletable = !protected
		}
		result.Models = append(result.Models, m)
	}
	result.Engines = builtEng
	if len(builtEng) > 0 {
		result.DefaultEngine = builtEng[max(0, slices.IndexFunc(builtEng, func(eng EngineAsset) bool { return eng.IsDefault }))].Name
	}
	return result
}

func isLlamaServerBinary(bin string) bool {
	return strings.EqualFold(strings.TrimSuffix(strings.ToLower(bin), ".exe"), "llama-server")
}
func directBinaryServeFamily(bin string) (string, bool) {
	if isLlamaServerBinary(bin) {
		return "llama-cpp", true
	}
	if fam, ok := engine.InferFamilyFromBinary(bin); ok {
		if spec, okSpec := engine.UpdateSpecOf(fam); okSpec && spec.Strategy == engine.UpdateStrategyDirectBinary {
			return fam, true
		}
	}
	return "", false
}
func scanEngineBinaries(roots ...string) []registryEntry {
	entries, seen := []registryEntry{}, map[string]bool{}
	for _, root := range roots {
		if root == "" {
			continue
		}
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			rel, rerr := filepath.Rel(root, p)
			if err != nil || rerr != nil {
				return nil
			}
			depth := strings.Count(rel, string(filepath.Separator))
			if d.IsDir() {
				if rel != "." && (strings.HasPrefix(d.Name(), ".") || slices.Contains([]string{"venv", "site-packages", "__pycache__", "node_modules", "cmakefiles", "docs"}, strings.ToLower(d.Name())) || depth > 4) {
					return filepath.SkipDir
				}
				return nil
			}
			if fam, ok := directBinaryServeFamily(d.Name()); depth <= 4 && ok {
				dir := filepath.Dir(p)
				if !isLlamaServerBinary(d.Name()) {
					// Skip binaries managed by an installation.json manifest (e.g. ninfer)
					// and skip internal <outDir>/engine/<bin> payloads when a root wrapper exists.
					if isRegularNonSymlink(filepath.Join(dir, "installation.json")) || isRegularNonSymlink(filepath.Join(filepath.Dir(dir), "installation.json")) {
						return nil
					}
					if strings.EqualFold(filepath.Base(dir), "engine") && regularFileExists(filepath.Join(filepath.Dir(dir), d.Name())) {
						return nil
					}
				}
				if info, ierr := d.Info(); ierr == nil && info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode()&0o111 != 0) {
					if id, cerr := canonical(p); cerr == nil && !seen[id] {
						seen[id], entries = true, append(entries, registryEntry{path: id, family: fam, source: root, receipt: engineReceipt(id), displayName: engineReadableName(id, "", ""), modified: info.ModTime()})
					}
				}
			}
			return nil
		})
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].modified.After(entries[j].modified) })
	return entries
}
func engineReceipt(enginePath string) string {
	for _, root := range []string{filepath.Dir(enginePath), filepath.Dir(filepath.Dir(enginePath))} {
		if r := filepath.Join(root, "runtime-receipt.json"); regularFileExists(r) {
			if resolved, err := canonical(r); err == nil {
				return resolved
			}
		}
	}
	return ""
}
func llamaCppReadableLabel(folder string) (string, bool) {
	if m := llamaCppBuildPattern.FindStringSubmatch(strings.ToLower(strings.TrimSpace(folder))); m != nil {
		return pickStr(m[1] != "", "llama.cpp · PrismML · "+m[2], "llama.cpp · "+m[2]), true
	}
	return "", false
}
func engineReadableName(enginePath, folder, sourceURL string) string {
	dir, mode, release, prepareURL := filepath.Dir(enginePath), "", "", ""
	for _, root := range []string{dir, filepath.Dir(dir)} {
		var doc struct {
			Mode          string `json:"mode"`
			EngineRelease string `json:"engine_release"`
		}
		if readJSONFile(filepath.Join(root, "runtime-receipt.json"), &doc) && (doc.Mode != "" || doc.EngineRelease != "") {
			mode, release, folder = doc.Mode, doc.EngineRelease, cmp.Or(folder, filepath.Base(root))
		}
		if meta, ok := readEnginePrepareMetaCached(filepath.Join(root, "engine-prepare.json")); ok && (meta.sourceURL != "" || meta.out != "") {
			prepareURL, folder = meta.sourceURL, cmp.Or(folder, pickStr(meta.out != "", filepath.Base(meta.out), filepath.Base(root)))
		}
		if r, ok := readManagedEngineReceipt(root); ok && strings.TrimSpace(r.Version) != "" {
			release, folder = cmp.Or(release, strings.TrimSpace(r.Version)), cmp.Or(folder, filepath.Base(root))
		}
		var rj struct {
			Version string `json:"version"`
		}
		if readJSONFile(filepath.Join(root, "release.json"), &rj) && strings.TrimSpace(rj.Version) != "" {
			release, folder = cmp.Or(release, strings.TrimSpace(rj.Version)), cmp.Or(folder, filepath.Base(root))
		}
	}
	if sourceURL = cmp.Or(sourceURL, prepareURL); folder == "" && sourceURL == "" {
		return ""
	}
	entry, inCatalog := CatalogEntryByURL(sourceURL)
	prefix := folder
	if prefix == "" || prefix == "engine" {
		prefix = cmp.Or(release, pickStr(inCatalog, entry.Revision, ""), pickStr(sourceURL != "", SuggestDownloadSlug("engine", sourceURL), ""))
	}
	if prefix == "" {
		return ""
	}
	bin := filepath.Base(enginePath)
	if isLlamaServerBinary(bin) {
		if label, ok := llamaCppReadableLabel(prefix); ok {
			prefix, bin = label, ""
		}
	} else if fam, ok := directBinaryServeFamily(bin); ok && fam != "llama-cpp" {
		title := engineDisplayTitle(fam, fam)
		ver := ""
		for _, root := range []string{dir, filepath.Dir(dir)} {
			if r, ok := readManagedEngineReceipt(root); ok && strings.TrimSpace(r.Version) != "" {
				ver = strings.TrimSpace(r.Version)
				break
			}
			var rj struct {
				Version string `json:"version"`
			}
			if readJSONFile(filepath.Join(root, "release.json"), &rj) && strings.TrimSpace(rj.Version) != "" {
				ver = strings.TrimSpace(rj.Version)
				break
			}
		}
		if ver == "" && inCatalog && strings.TrimSpace(entry.Revision) != "" {
			ver = strings.TrimSpace(entry.Revision)
		}
		if ver == "" {
			lowPref := strings.ToLower(strings.TrimSpace(prefix))
			if rest, okP := strings.CutPrefix(lowPref, fam+"-"); okP && rest != "" {
				ver = strings.TrimSpace(prefix[len(fam)+1:])
			}
		}
		if ver != "" {
			prefix, bin = title+" · "+ver, ""
		} else {
			prefix, bin = title, ""
		}
	}
	parts := []string{prefix}
	if strings.EqualFold(mode, "cuda") || (inCatalog && len(entry.AllRuntimeArchives()) > 0) {
		parts = append(parts, "CUDA")
	}
	if bin != "" {
		parts = append(parts, bin)
	}
	return strings.Join(parts, " · ")
}
func installationDisplayName(instPath string, decl installationDecl) string {
	fam, title := decl.Family, engineDisplayTitle(decl.Family, decl.Family)
	switch fam {
	case "polystrata":
		if ver := readInstallationVersion(instPath); ver != "" {
			return "PolyStrata · " + ver
		}
	case "llama-cpp":
		if exe := strings.TrimSpace(decl.Executable); exe != "" {
			if label := engineReadableName(exe, "", ""); label != "" {
				return label
			}
		}
		verDisplay := func(v string) string { l, ok := llamaCppReadableLabel(v); return pickStr(ok, l, "llama.cpp · "+v) }
		for _, root := range uniqueCleanPaths([]string{filepath.Dir(instPath), strings.TrimSpace(decl.WorkingDirectory)}) {
			if r, ok := readManagedEngineReceipt(root); ok && strings.TrimSpace(r.Version) != "" {
				return verDisplay(strings.TrimSpace(r.Version))
			}
		}
		if v := strings.TrimSpace(decl.Version); v != "" {
			return verDisplay(v)
		}
		dirs := []string{strings.TrimSpace(decl.WorkingDirectory), parentDirIfNonEmpty(decl.Executable)}
		if filepath.Base(instPath) == "installation.json" {
			dirs = append(dirs, filepath.Dir(instPath))
		}
		for _, dir := range uniqueCleanPaths(dirs) {
			slug := filepath.Base(dir)
			if l, ok := llamaCppReadableLabel(slug); ok {
				return l
			}
			if strings.EqualFold(slug, "bin") {
				if l, ok := llamaCppReadableLabel(filepath.Base(filepath.Dir(dir))); ok {
					return l
				}
			} else if slug != "" && slug != "." && slug != string(filepath.Separator) && !slices.Contains([]string{"llama-cpp", "llama.cpp", "engines", "engine", "engine-installations", "venv"}, strings.ToLower(slug)) {
				return "llama.cpp · " + slug
			}
		}
		return "llama.cpp"
	default:
		var ver string
		for _, root := range uniqueCleanPaths([]string{filepath.Dir(instPath), strings.TrimSpace(decl.WorkingDirectory)}) {
			if r, ok := readManagedEngineReceipt(root); ok && strings.TrimSpace(r.Version) != "" {
				ver = strings.TrimSpace(r.Version)
				if r.InstallMode == managedEngineVenvInstallMode {
					ver = cmp.Or(readVenvPackageVersion(registryEntry{path: instPath, installation: instPath, family: fam}, fam), ver)
				}
				break
			}
		}
		ver = cmp.Or(ver, strings.TrimSpace(decl.Version))
		if ver == "" {
			if spec, ok := engine.UpdateSpecOf(fam); ok && spec.Strategy == engine.UpdateStrategyManagedVenv {
				ver = readVenvPackageVersion(registryEntry{path: instPath, installation: instPath, family: fam}, fam)
			}
		}
		if ver != "" {
			return title + " · " + ver
		}
	}
	slug := filepath.Base(filepath.Clean(cmp.Or(strings.TrimSpace(decl.WorkingDirectory), filepath.Dir(instPath))))
	if slug != "" && slug != "." && slug != string(filepath.Separator) && !strings.EqualFold(slug, fam) && !strings.EqualFold(slug, title) && !slices.Contains([]string{"engines", "engine", "bin", "venv"}, strings.ToLower(slug)) {
		return title + " · " + slug
	}
	return title
}
func inferEngineFamilyFromPath(p string) string {
	fam, _ := engine.InferFamilyFromBinary(p)
	return fam
}
func nameEntries(entries []registryEntry, isEngine bool) {
	counts := map[string]int{}
	for i := range entries {
		e := &entries[i]
		name := cmp.Or(e.displayName, filepath.Base(e.path))
		if isEngine {
			if e.displayName == "" {
				if e.installation != "" {
					name = e.family + " · " + filepath.Base(e.installation)
				} else {
					dirName, binName := filepath.Base(filepath.Dir(e.path)), filepath.Base(e.path)
					name = dirName + " · " + binName
					if isLlamaServerBinary(binName) {
						if l, ok := llamaCppReadableLabel(pickStr(strings.EqualFold(dirName, "bin"), filepath.Base(filepath.Dir(filepath.Dir(e.path))), dirName)); ok {
							name = l
						}
					} else if fam, ok := directBinaryServeFamily(binName); ok && fam != "llama-cpp" {
						title := engineDisplayTitle(fam, fam)
						ver := ""
						if rest, okP := strings.CutPrefix(strings.ToLower(strings.TrimSpace(dirName)), fam+"-"); okP && rest != "" {
							ver = strings.TrimSpace(dirName[len(fam)+1:])
						}
						name = pickStr(ver != "", title+" · "+ver, title)
					}
				}
			}
			fam := cmp.Or(e.family, inferEngineFamilyFromPath(e.path), "llama-cpp")
			e.family = fam
			e.engine = EngineAsset{Name: name, Source: e.source, Kind: pickStr(e.installation != "", "local_installation", "legacy_binary"), Family: fam}
		} else {
			e.model.Name = name
		}
		counts[name]++
	}
	labels, dups, finalDups := make([]string, len(entries)), map[string]int{}, map[string]int{}
	for i, e := range entries {
		name := pickStr(isEngine, e.engine.Name, e.model.Name)
		if counts[name] > 1 {
			if !isEngine {
				name += " · " + e.source
			} else if slug := EngineDisambiguatorLabel(EngineAsset{Path: e.path}); slug != "" && !strings.EqualFold(slug, name) {
				name += " · " + slug
			} else if e.source != "" {
				name += " · " + e.source
			}
		}
		labels[i], dups[name] = name, dups[name]+1
	}
	for i := range entries {
		if dups[labels[i]] > 1 && isEngine && entries[i].source != "" && !strings.HasSuffix(labels[i], " · "+entries[i].source) {
			labels[i] += " · " + entries[i].source
		}
		finalDups[labels[i]]++
	}
	for i := range entries {
		name := labels[i]
		if finalDups[name] > 1 {
			sum := sha256.Sum256([]byte(entries[i].path))
			name += fmt.Sprintf(" · %x", sum[:pick(isEngine, 3, 6)])
		}
		if isEngine {
			entries[i].engine.Name = name
		} else {
			entries[i].model.Name = name
		}
	}
}
func downloadedEngineEntry(task DownloadTask, root string) (registryEntry, string, bool) {
	p, err := canonical(str(task.EnginePath))
	if err != nil || !filepath.IsAbs(p) || str(task.EnginePath) == "" || isRegularNonSymlink(filepath.Join(task.OutDir, "installation.json")) {
		return registryEntry{}, "", false
	}
	if _, e1 := Resolve(root, task.OutDir); e1 != nil {
		return registryEntry{}, "", false
	}
	if _, e2 := Resolve(task.OutDir, p); e2 != nil {
		return registryEntry{}, "", false
	}
	info, err := os.Stat(p)
	if err != nil || !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode()&0o111 == 0) {
		return registryEntry{}, "", false
	}
	completed, _ := time.Parse(time.RFC3339Nano, str(task.FinishedAt))
	fam := ""
	if r, ok := readManagedEngineReceipt(task.OutDir); ok && strings.TrimSpace(r.Family) != "" {
		fam = strings.TrimSpace(r.Family)
	} else if inferred, ok := engine.InferFamilyFromBinary(p); ok {
		fam = inferred
	}
	return registryEntry{path: p, rawPath: str(task.EnginePath), family: fam, source: l10n.TRf("core.registry.source.engine_download", "dir", filepath.Base(task.OutDir)), receipt: engineReceipt(p), displayName: engineReadableName(p, filepath.Base(task.OutDir), task.SourceUrl), modified: info.ModTime(), downloaded: completed}, p, true
}
func appendDownloadedModelEntries(outDir string, modelsRoot *string, models map[string]int, dest *[]registryEntry) {
	if modelsRoot == nil {
		return
	}
	if _, err := Resolve(*modelsRoot, outDir); err != nil {
		return
	}
	entries, _ := os.ReadDir(outDir)
	for _, file := range entries {
		ext := strings.ToLower(filepath.Ext(file.Name()))
		if ext == ".gguf" {
			if _, idx, _, _, ok := parseSplitGGUF(file.Name()); ok && idx > 1 {
				continue
			}
		} else if ext != ".ninfer" {
			continue
		}
		p, err := Resolve(outDir, filepath.Join(outDir, file.Name()))
		info, serr := os.Stat(p)
		if err != nil || hasKey(models, p) || serr != nil || !info.Mode().IsRegular() {
			continue
		}
		size := info.Size()
		if ext == ".gguf" {
			if shards, _ := expandSplitGGUFShards(p, false, false, nil); len(shards) > 1 {
				size = 0
				for _, sh := range shards {
					size += sh.size
				}
			}
		}
		models[p], *dest = len(*dest), append(*dest, registryEntry{path: p, source: l10n.TR("core.registry.source.model_download"), model: ModelAsset{Name: filepath.Base(p), Format: strings.TrimPrefix(ext, "."), SizeBytes: ptr(size), Available: true}})
	}
}
func readModelSourceReceiptURL(assetPath, format string) string {
	cleaned := strings.TrimSpace(assetPath)
	var doc struct{ Platform, Repository string }
	if cleaned == "" || !readBoundedJSONFile(filepath.Join(pickStr(format == "directory", cleaned, filepath.Dir(cleaned)), "source.json"), 64*1024, &doc) {
		return ""
	}
	repo := strings.Trim(strings.TrimSpace(doc.Repository), "/")
	if repo == "" || strings.Count(repo, "/") != 1 {
		return ""
	}
	return map[string]string{"huggingface": "https://huggingface.co/" + repo, "modelscope": "https://modelscope.cn/models/" + repo}[strings.ToLower(strings.TrimSpace(doc.Platform))]
}
func dropInstalledBareBinaries(entries []registryEntry, installations []string) []registryEntry {
	var exes []string
	for _, raw := range installations {
		if decl, ok := readInstallationDecl(raw); ok && strings.TrimSpace(decl.Executable) != "" {
			exe := strings.TrimSpace(decl.Executable)
			if !filepath.IsAbs(exe) {
				exe = filepath.Join(filepath.Dir(raw), exe)
			}
			if r, err := canonical(exe); err == nil && !containsSameDirEntry(exes, r) {
				exes = append(exes, r)
			}
		}
	}
	if len(exes) == 0 {
		return entries
	}
	return slices.DeleteFunc(slices.Clone(entries), func(e registryEntry) bool {
		return e.installation == "" && e.receipt == "" && containsSameDirEntry(exes, e.path)
	})
}
func applyManagedEngineMetadata(entries []registryEntry, wsEnginesRoot string) {
	root, rootErr := canonical(wsEnginesRoot)
	wsSource, userSource := l10n.TR("core.registry.source.workspace_engines_dir"), l10n.TR("core.registry.source.user_engines_dir")
	for i := range entries {
		e := &entries[i]
		inWS, matched := wsEnginesRoot != "" && rootErr == nil && withinCanonicalDir(root, e.path), false
		e.engine.InstallMode, e.engine.Version = "external", pickStr(e.installation != "", readInstallationVersion(e.path), readLlamaPrepareSourceVersion(*e))
		for _, dir := range []string{filepath.Dir(e.path), filepath.Dir(filepath.Dir(e.path))} {
			if receipt, found := readManagedEngineReceipt(dir); found {
				e.engine.Managed, e.engine.InstallMode, matched = true, receipt.InstallMode, true
				if receipt.InstallMode == managedEngineVenvInstallMode {
					if liveVer := readVenvPackageVersion(*e, receipt.Family); liveVer != "" {
						e.engine.Version = liveVer
						break
					}
				}
				e.engine.Version = cmp.Or(receipt.Version, e.engine.Version)
				break
			}
		}
		if !matched {
			if e.engine.Kind != "local_installation" && inWS {
				e.engine.Managed, e.engine.InstallMode = true, "binary"
			} else if spec, ok := engine.UpdateSpecOf(e.family); e.installation != "" && ok && spec.Strategy == engine.UpdateStrategyManagedVenv {
				e.engine.Version = cmp.Or(e.engine.Version, readVenvPackageVersion(*e, e.family))
				if inWS && isSelfContainedEngineInstallation(filepath.Dir(e.path), e.path) {
					e.engine.Managed, e.engine.InstallMode = true, managedEngineVenvInstallMode
				}
			}
		}
		if e.engine.Managed && e.installation != "" {
			e.source, e.engine.Source = pickStr(inWS, wsSource, userSource), pickStr(inWS, wsSource, userSource)
		}
	}
}

func (a *aggregate) applyResourceMap(seq int64, m object) (ResourceSample, bool) {
	metric := str(text(m["metric_name"]))
	start, end := integer(m["read_started_ns"]), integer(m["read_finished_ns"])
	if !slices.Contains([]string{"system_mem_available", "service_rss", "temperature", "service_cpu_ticks", "service_gpu_memory"}, metric) || (metric == "service_cpu_ticks" && m["capture"] != "periodic") || start == nil || end == nil || *start < 0 || *end < *start {
		return ResourceSample{}, false
	}
	point := ResourceSample{
		Source: ResourceSource{Metric: metric, Collector: str(text(m["collector"])), Name: str(text(m["source"])), ClockID: str(text(m["clock_id"])), Unit: str(text(m["unit"])), Semantics: str(text(m["semantics"]))},
		Seq:    seq, Utc: str(text(m["utc"])), ReadStartedNs: *start, ReadFinishedNs: *end, Phase: str(text(m["phase"])), RequestID: text(m["request_id"]), Value: number(m["value"]), MissingReason: text(m["missing_reason"]),
	}
	if metric == "service_cpu_ticks" {
		previous := a.cpuPrevious[point.Source]
		a.cpuPrevious[point.Source] = m
		point.Value, point.MissingReason = cpuPercent(m, previous, int64(a.resourceGap))
		point.Source.Metric, point.Source.Unit = "service_cpu_percent", "%"
	}
	if point.MissingReason != nil {
		point.Value = nil
	}
	if point.Phase == "baseline" && a.Progress.Done == 0 && a.Progress.CurrentCaseId == nil && a.stop == nil && str(a.Progress.Phase) != "formal" && str(a.Progress.Phase) != "finalizing" {
		a.Progress.Phase = ptr("baseline")
	}
	return point, true
}
func (a *aggregate) resources(records []evidence.Record) (points []ResourceSample) {
	points = []ResourceSample{}
	for _, r := range records {
		if pt, ok := a.applyResourceMap(r.Seq, document(r.Raw)); ok {
			points = append(points, pt)
		}
	}
	return points
}
func cpuPercent(current, previous object, maximumGap int64) (*float64, *string) {
	if reason := text(current["missing_reason"]); reason != nil {
		return nil, reason
	}
	if previous == nil || previous["missing_reason"] != nil || previous["value"] == nil {
		return nil, ptr("baseline_required")
	}
	for _, k := range []string{"collector", "clock_id", "source", "server_pid", "process_start_ticks", "boot_id", "clock_ticks_per_second"} {
		a, b := current[k], previous[k]
		if fa, fb := number(a), number(b); a == nil || b == nil || (a != b && (fa == nil || fb == nil || *fa != *fb)) {
			return nil, ptr("source_changed")
		}
	}
	v, old, hz, start, end, oldStart, oldEnd := number(current["value"]), number(previous["value"]), number(current["clock_ticks_per_second"]), number(current["read_started_ns"]), number(current["read_finished_ns"]), number(previous["read_started_ns"]), number(previous["read_finished_ns"])
	if v == nil || old == nil || hz == nil || *hz <= 0 || start == nil || end == nil || oldStart == nil || oldEnd == nil {
		return nil, ptr("invalid_counter")
	}
	if *end < *start || *oldEnd < *oldStart || *start < *oldEnd {
		return nil, ptr("overlapping_counter_reads")
	}
	if *v < *old {
		return nil, ptr("counter_reset")
	}
	for _, k := range []string{"user_ticks", "system_ticks"} {
		val, last := number(obj(current["raw_cpu"])[k]), number(obj(previous["raw_cpu"])[k])
		if val == nil || last == nil {
			return nil, ptr("invalid_counter")
		}
		if *val < *last {
			return nil, ptr("counter_reset")
		}
	}
	delta := (*start + *end - *oldStart - *oldEnd) / 2
	if delta <= 0 || delta > float64(maximumGap) {
		return nil, ptr("sampling_gap")
	}
	return ptr((*v - *old) / *hz / (delta / 1e9) * 100), nil
}
func appendResources(dst, points []ResourceSample) []ResourceSample {
	all := append(dst, points...)
	counts, keep, kept := map[ResourceSource]int{}, make([]bool, len(all)), 0
	for i := len(all) - 1; i >= 0 && kept < maxTotalResourceSamples; i-- {
		if counts[all[i].Source] < resourceWindow {
			counts[all[i].Source], keep[i], kept = counts[all[i].Source]+1, true, kept+1
		}
	}
	retained := all[:0]
	for i, pt := range all {
		if keep[i] {
			retained = append(retained, pt)
		}
	}
	return pick(cap(retained) > maxTotalResourceSamples*2, slices.Clone(retained), retained)
}

func scanDirectoryModels(root string) ([]registryEntry, *ApiError) {
	root, err := canonical(root)
	if err != nil || !filepath.IsAbs(root) {
		return nil, Err("model_discovery_unreadable")
	}
	if _, err := os.Stat(root); os.IsNotExist(err) {
		return nil, nil
	} else if err != nil {
		return nil, Err("model_discovery_unreadable")
	}
	execRes, err := platforms.ScanAssets(context.Background(), platforms.ScanAssetsOptions{ModelsRoots: []string{root}})
	if err != nil || execRes == nil {
		return nil, Err("model_discovery_unreadable")
	}
	scan, err := execRes.TypedResult()
	if err != nil {
		return nil, Err("model_discovery_unreadable")
	}
	result := make([]registryEntry, 0, len(scan.Models))
	for _, m := range scan.Models {
		if m.Format == "directory" {
			if p, err := canonical(m.Path); err == nil && filepath.IsAbs(p) {
				result = append(result, registryEntry{path: p, source: l10n.TR("core.registry.source.model_directory"), model: ModelAsset{Format: "directory", Available: m.Available}})
			}
		}
	}
	return result, nil
}
func withinCanonicalDir(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
func installationBytes(p string) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, errors.New("invalid installation file")
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() || info.Size() > maxInstallationBytes {
		return nil, errors.New("invalid installation file")
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxInstallationBytes+1))
	if err != nil || len(raw) > maxInstallationBytes {
		return nil, errors.New("invalid installation file")
	}
	return raw, nil
}
func installationKey(p string) string {
	raw, err := installationBytes(p)
	return pickStr(err == nil, "installation|"+sha256HexString(string(raw)), "installation|unreadable")
}
func installationEntries(paths []string) []registryEntry {
	entries, seen := make([]registryEntry, 0, len(paths)), map[string]bool{}
	for _, raw := range paths {
		if !filepath.IsAbs(raw) || strings.ContainsRune(raw, 0) {
			continue
		}
		p, err := canonical(raw)
		key := pickStr(runtime.GOOS == "darwin" || runtime.GOOS == "windows", strings.ToLower(p), p)
		if err != nil || seen[key] {
			continue
		}
		seen[key] = true
		family, displayName := "local", ""
		if decl, ok := readInstallationDecl(p); ok && slices.Contains(validLocalEngineFamilies, decl.Family) {
			family = decl.Family
			if family == "polystrata" || family == "llama-cpp" || filepath.Base(p) == "installation.json" {
				displayName = installationDisplayName(p, decl)
			}
		} else if filepath.Base(p) == "installation.json" {
			displayName = installationDisplayName(p, installationDecl{Family: family})
		}
		var mod time.Time
		if info, err := os.Stat(p); err == nil {
			mod = info.ModTime()
		}
		entries = append(entries, registryEntry{path: p, rawPath: raw, installation: p, family: family, displayName: displayName, source: l10n.TR("core.registry.source.local_installation"), modified: mod})
	}
	return entries
}
func installationPath(p string) (string, *ApiError) {
	if p == "" || strings.ContainsRune(p, 0) {
		return "", Err("invalid_request")
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", Err("invalid_request")
	}
	resolved, err := canonical(abs)
	return pickStr(err == nil, resolved, ""), pick(err == nil, (*ApiError)(nil), Err("local_engine_installation_unreadable"))
}
func (s *Service) RegisterEngineInstallation(ctx context.Context, p string) (SettingsResponse, *ApiError) {
	return s.registerEngineInstallationForDownload(ctx, p, nil)
}
func (s *Service) registerEngineInstallationForDownload(ctx context.Context, p string, d *downloadEntry) (SettingsResponse, *ApiError) {
	ctx = normalizeProgressCtx(ctx)
	p, failure := installationPath(p)
	if failure != nil {
		return SettingsResponse{}, failure
	}
	key := installationKey(p)
	if key == "installation|unreadable" {
		return SettingsResponse{}, Err("local_engine_installation_unreadable")
	}
	cliKey, checkGen := s.captureCheckGeneration()
	ctx, cancel := context.WithTimeout(ctx, installationCheckTimeout)
	defer cancel()
	result, failure := checkInstallationDirect(ctx, currentCheckEngine(), p)
	if failure != nil || !result.Eligible {
		return SettingsResponse{}, cmp.Or(failure, Err(str(result.Reason)))
	}
	s.settingsMu.Lock()
	var resp SettingsResponse
	var saveErr *ApiError
	switch {
	case ctx.Err() != nil:
		saveErr = Err("cancelled")
	case installationKey(p) != key:
		saveErr = Err("local_engine_installation_changed")
	case d != nil && !s.sealDownloadCommit(ctx, d):
		saveErr = Err("cancelled")
	default:
		if u := s.userSettings(); slices.Contains(u.EngineInstallations, p) {
			resp = s.Settings()
		} else {
			u.EngineInstallations = append(u.EngineInstallations, p)
			resp, saveErr = s.saveSettings(u)
		}
		if saveErr != nil && d != nil {
			s.mu.Lock()
			d.commitSealed = false
			s.mu.Unlock()
		}
	}
	s.settingsMu.Unlock()
	if saveErr != nil {
		return SettingsResponse{}, saveErr
	}
	s.cacheInstallationCheck(cliKey, checkGen, p, key, result)
	return resp, nil
}
func (s *Service) RemoveEngineInstallation(p string) (SettingsResponse, *ApiError) {
	p, failure := installationPath(p)
	if failure != nil {
		return SettingsResponse{}, failure
	}
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	u := s.userSettings()
	u.EngineInstallations = slices.DeleteFunc(u.EngineInstallations, func(x string) bool { return x == p })
	pruneDefaultEngines(&u, p)
	return s.saveSettings(u)
}
func (s *Service) InvalidateEngineChecks() {
	s.checkMu.Lock()
	s.resetEngineCheckCacheLocked(s.checkCLI)
	s.checkMu.Unlock()
	s.VerifyEngines()
}
func (s *Service) DetectLocalEngines(ctx context.Context) (inferyard.EngineDetectResult, *ApiError) {
	if ctx = normalizeProgressCtx(ctx); ctx.Err() != nil {
		return inferyard.EngineDetectResult{}, Err("cancelled")
	}
	cmdCtx, cancel := context.WithTimeout(ctx, engineDetectTimeout)
	defer cancel()
	execRes, err := detectLocalEngines(cmdCtx, engines.DetectOptions{})
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return inferyard.EngineDetectResult{}, Err("cancelled")
	}
	if err != nil || execRes == nil {
		return inferyard.EngineDetectResult{}, &ApiError{Code: "engine_detect_error", Message: l10n.TR("core.local_engine.err.detect_failed")}
	}
	return parseDetectLocalEnginesResult(ctx, cmdCtx, execRes)
}
func isValidAbsCleanPath(p string) bool {
	return p != "" && filepath.IsAbs(p) && !strings.ContainsRune(p, 0)
}
func nextInstallationFilePath(workspace, family, executable string) (string, *ApiError) {
	if workspace == "" {
		return "", Conflict("settings_incomplete")
	}
	dir, err := Resolve(workspace, "engine-installations")
	if err != nil {
		return "", Err("invalid_request")
	}
	if os.MkdirAll(dir, 0o700) != nil {
		return "", Err("internal_error")
	}
	cand := filepath.Base(executable)
	if filepath.Base(filepath.Dir(executable)) == "bin" {
		if grand := filepath.Base(filepath.Dir(filepath.Dir(executable))); grand != "" && grand != "." && grand != string(filepath.Separator) {
			cand = grand
		}
	}
	slug := strings.Trim(strings.Map(func(r rune) rune {
		return pick((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.', r, '-')
	}, cand), "-.")
	if slug == "" || !ValidDownloadName(slug) {
		slug = "engine"
	}
	for i := 1; i <= 1000; i++ {
		p, err := Resolve(workspace, filepath.Join("engine-installations", family+"-"+slug+pickStr(i > 1, "-"+strconv.Itoa(i), "")+".json"))
		if err != nil {
			return "", Err("invalid_request")
		}
		if _, err := os.Lstat(p); os.IsNotExist(err) {
			return p, nil
		} else if err != nil {
			return "", Err("internal_error")
		}
	}
	return "", Err("output_name_exhausted")
}
func (s *Service) InitAndRegisterLocalEngine(ctx context.Context, req InitLocalEngineRequest) (SettingsResponse, *ApiError) {
	ctx, family, exe, wd, dataDir := normalizeProgressCtx(ctx), strings.TrimSpace(req.Family), strings.TrimSpace(req.Executable), strings.TrimSpace(req.WorkingDirectory), strings.TrimSpace(req.DataDir)
	if !slices.Contains(validLocalEngineFamilies, family) || !isValidAbsCleanPath(exe) || (wd != "" && !isValidAbsCleanPath(wd)) {
		return SettingsResponse{}, Err("invalid_request")
	}
	if dataDir != "" {
		if !inferyard.SupportsDataDir(family) {
			return SettingsResponse{}, &ApiError{Code: "local_engine_data_dir_polystrata_only", Message: l10n.TR("core.local_engine.err.data_dir_polystrata_only")}
		}
		if !isValidAbsCleanPath(dataDir) {
			return SettingsResponse{}, Err("invalid_request")
		}
	}
	roots := make([]string, 0, len(req.RuntimeRoots))
	for _, root := range req.RuntimeRoots {
		if trimmed := strings.TrimSpace(root); !isValidAbsCleanPath(trimmed) {
			return SettingsResponse{}, Err("invalid_request")
		} else {
			roots = append(roots, trimmed)
		}
	}
	ws := workspaceRoot(s.userSettings())
	if ws == nil || strings.TrimSpace(*ws) == "" {
		return SettingsResponse{}, Conflict("settings_incomplete")
	}
	outPath, failure := nextInstallationFilePath(*ws, family, exe)
	if failure != nil {
		return SettingsResponse{}, failure
	}
	parsed, apiErr := runInitEngineInstallation(ctx, engines.InitInstallationOptions{Family: family, Executable: exe, OutPath: outPath, WorkingDirectory: wd, RuntimeRoots: roots, DataDir: dataDir}, l10n.TR("core.local_engine.err.init_invalid_response"))
	if apiErr != nil {
		return SettingsResponse{}, apiErr
	}
	return s.RegisterEngineInstallation(ctx, parsed.Out)
}

func isSymlinkPath(p string) bool {
	info, err := os.Lstat(strings.TrimSpace(p))
	return strings.TrimSpace(p) != "" && err == nil && info.Mode()&os.ModeSymlink != 0
}
func isNonSymlinkDir(p string) bool {
	info, err := os.Lstat(p)
	return err == nil && info.Mode()&os.ModeSymlink == 0 && info.IsDir()
}
func isRegularNonSymlink(p string) bool {
	info, err := os.Lstat(p)
	return err == nil && info.Mode().IsRegular()
}
func canonicalNonSymlinkDir(raw string) (string, bool) {
	if t := strings.TrimSpace(raw); t != "" && isNonSymlinkDir(t) {
		if canon, err := canonical(t); err == nil && filepath.IsAbs(canon) {
			return canon, true
		}
	}
	return "", false
}
func cleanOrCanonical(raw string) string {
	t := strings.TrimSpace(raw)
	if t == "" {
		return ""
	}
	c, err := canonical(t)
	return pickStr(err == nil, c, filepath.Clean(t))
}
func uniqueCleanPaths(raw []string) []string {
	out, seen := make([]string, 0, len(raw)), map[string]bool{}
	for _, item := range raw {
		if t := strings.TrimSpace(item); t != "" {
			if c := filepath.Clean(t); !seen[c] {
				seen[c], out = true, append(out, c)
			}
		}
	}
	return out
}
func sameFileOrPath(a, b string) bool {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return false
	}
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if ca == cb {
		return true
	}
	ia, errA := os.Lstat(ca)
	ib, errB := os.Lstat(cb)
	return errA == nil && errB == nil && os.SameFile(ia, ib)
}
func sameDirectoryEntry(a, b string) bool {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return false
	}
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	return ca == cb || (sameFileOrPath(ca, cb) && sameFileOrPath(filepath.Dir(ca), filepath.Dir(cb)) && strings.EqualFold(filepath.Base(ca), filepath.Base(cb)))
}
func containsSameDirEntry(list []string, target string) bool {
	return slices.ContainsFunc(list, func(prev string) bool { return sameDirectoryEntry(prev, target) })
}
func appendUniqueSamePath(list *[]string, cand string) bool {
	if slices.ContainsFunc(*list, func(prev string) bool { return sameFileOrPath(prev, cand) }) {
		return false
	}
	*list = append(*list, cand)
	return true
}
func pathWithinDirSameFS(dir, target string) bool {
	if strings.TrimSpace(dir) == "" || strings.TrimSpace(target) == "" {
		return false
	}
	if withinCanonicalDir(dir, target) {
		return true
	}
	dirInfo, err := os.Lstat(dir)
	if err != nil || !dirInfo.IsDir() {
		return false
	}
	for cur := filepath.Clean(target); ; {
		if info, lerr := os.Lstat(cur); lerr == nil && os.SameFile(dirInfo, info) {
			return true
		}
		if parent := filepath.Dir(cur); parent == cur {
			return false
		} else {
			cur = parent
		}
	}
}
func touchesSameOrWithin(dir, target string) bool {
	return sameFileOrPath(dir, target) || pathWithinDirSameFS(dir, target)
}
func pathStrictlyInsideDirSameFS(p, dir string) bool {
	return !sameFileOrPath(p, dir) && pathWithinDirSameFS(dir, p)
}
func pathStrictlyInsideAnySameFS(p string, d []string) bool {
	return slices.ContainsFunc(d, func(dir string) bool { return pathStrictlyInsideDirSameFS(p, dir) })
}
func strictlyInsideAnyRoot(canonPath string, roots []string) (string, bool) {
	if canonPath != "" && filepath.IsAbs(canonPath) {
		for _, root := range roots {
			if strings.TrimSpace(root) != "" {
				if canonRoot, err := canonical(root); err == nil && filepath.IsAbs(canonRoot) && canonPath != canonRoot && withinCanonicalDir(canonRoot, canonPath) {
					return canonRoot, true
				}
			}
		}
	}
	return "", false
}
func overlapsResultsRoot(canonTarget string, resultsRoot *string) bool {
	if resultsRoot == nil || strings.TrimSpace(*resultsRoot) == "" {
		return false
	}
	canonResults, err := canonical(*resultsRoot)
	return err != nil || canonTarget == canonResults || withinCanonicalDir(canonResults, canonTarget) || withinCanonicalDir(canonTarget, canonResults)
}
func isSealedEvidenceMarker(name string) bool {
	return name == "manifest.json" || name == "events.jsonl" || name == "events.jsonl.gz" || name == "studio.json" || name == "run-result.json"
}
func verifyAssetTreeSafe(target string, isDir bool) error {
	return verifyAssetTreeSafeOpts(target, isDir, nil, false, false)
}
func verifyAssetTreeSafeOpts(target string, isDir bool, resultsRoot *string, allowVenvPython, allowBenchSamples bool) error {
	if !isDir {
		return pick(isSealedEvidenceMarker(filepath.Base(target)), errUnsafeAssetTree, error(nil))
	}
	canonTarget, err := canonical(target)
	if err != nil {
		return errUnsafeAssetTree
	}
	return filepath.WalkDir(canonTarget, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !d.IsDir() && isSealedEvidenceMarker(d.Name()) {
			if allowBenchSamples && d.Type().IsRegular() && (d.Name() == "events.jsonl" || d.Name() == "manifest.json") {
				if rel, err := filepath.Rel(canonTarget, p); err == nil && slices.ContainsFunc(polystrataBenchSamplePrefixes, func(pre string) bool { return strings.HasPrefix(filepath.ToSlash(rel), pre) }) {
					return nil
				}
			}
			return errUnsafeAssetTree
		}
		if d.Type()&os.ModeSymlink != 0 {
			if allowVenvPython && polystrataVenvPythonName.MatchString(filepath.Base(p)) {
				parent := filepath.Dir(p)
				if slices.ContainsFunc([]string{filepath.Join(canonTarget, ".venv"), filepath.Join(canonTarget, "terminal", ".venv")}, func(vd string) bool {
					return isNonSymlinkDir(vd) && isRegularNonSymlink(filepath.Join(vd, "pyvenv.cfg")) && (parent == filepath.Join(vd, "bin") || parent == filepath.Join(vd, "Scripts"))
				}) {
					if resolved, err := filepath.EvalSymlinks(p); err == nil && !isSealedEvidenceMarker(filepath.Base(resolved)) && !overlapsResultsRoot(resolved, resultsRoot) && polystrataPythonTargetName.MatchString(filepath.Base(resolved)) {
						return nil
					} else if errors.Is(err, os.ErrNotExist) {
						if rawT, rerr := os.Readlink(p); rerr == nil && polystrataPythonTargetName.MatchString(filepath.Base(rawT)) {
							return nil
						}
					}
				}
			}
			if resolved, linkErr := filepath.EvalSymlinks(p); linkErr != nil || !withinCanonicalDir(canonTarget, resolved) || isSealedEvidenceMarker(filepath.Base(resolved)) || overlapsResultsRoot(resolved, resultsRoot) {
				return errUnsafeAssetTree
			}
		}
		return nil
	})
}
func statNonSymlinkCanonical(p string) (os.FileInfo, string, *ApiError) {
	info, err := os.Lstat(p)
	if err != nil {
		return nil, "", pick(os.IsNotExist(err), Err("not_found"), errAssetNotDeletable())
	}
	if canon, cerr := canonical(p); info.Mode()&os.ModeSymlink != 0 || cerr != nil {
		return nil, "", errAssetNotDeletable()
	} else {
		return info, canon, nil
	}
}

func readOnlyEngineRoots(paths *BoundPaths) []string {
	if paths == nil {
		return nil
	}
	return paths.ReadOnlyEngines
}
func workspaceEnginesRoot(u UserSettings, paths *BoundPaths) string {
	if paths != nil && strings.TrimSpace(paths.Engines) != "" {
		return filepath.Clean(paths.Engines)
	}
	if u.WorkspaceRoot != nil && strings.TrimSpace(*u.WorkspaceRoot) != "" {
		return filepath.Join(filepath.Clean(*u.WorkspaceRoot), "engines")
	}
	return ""
}
func collectModelRoots(u UserSettings, paths *BoundPaths, includeReadOnly bool) []string {
	var roRoots []string
	if paths != nil {
		roRoots = paths.ReadOnlyModels
	}
	roots, seen := []string{}, map[string]bool{}
	add := func(raw string, checkRO bool) {
		if t := strings.TrimSpace(raw); t != "" && !strings.ContainsRune(t, 0) {
			clean, key := filepath.Clean(t), cleanOrCanonical(filepath.Clean(t))
			if checkRO && slices.ContainsFunc(roRoots, func(r string) bool {
				cr := cleanOrCanonical(r)
				return cr != "" && (sameFileOrPath(key, cr) || withinCanonicalDir(cr, key))
			}) {
				return
			}
			if !seen[key] {
				seen[key], roots = true, append(roots, clean)
			}
		}
	}
	if m := derivedModelsRoot(u, paths); m != nil {
		add(*m, !includeReadOnly)
	}
	if includeReadOnly {
		for _, extra := range u.ExtraModelsRoots {
			add(extra, false)
		}
		for _, ro := range roRoots {
			add(ro, false)
		}
	}
	return roots
}
func activeModelRoots(u UserSettings, paths *BoundPaths) []string {
	return collectModelRoots(u, paths, true)
}
func readOnlyModelRoots(u UserSettings, paths *BoundPaths) []string {
	var out []string
	seen := map[string]bool{}
	add := func(raw string) {
		if c := cleanOrCanonical(strings.TrimSpace(raw)); c != "" && !seen[c] {
			seen[c], out = true, append(out, c)
		}
	}
	if paths != nil {
		for _, r := range paths.ReadOnlyModels {
			add(r)
		}
	}
	for _, r := range u.ExtraModelsRoots {
		add(r)
	}
	return out
}
func targetOverlapsReadOnlyRoots(canonTarget string, targetIsDir bool, roRoots []string) bool {
	ct := cleanOrCanonical(canonTarget)
	if ct == "" || len(roRoots) == 0 {
		return false
	}
	return slices.ContainsFunc(roRoots, func(r string) bool {
		cr := cleanOrCanonical(r)
		if cr == "" {
			return false
		}
		if sameFileOrPath(ct, cr) || withinCanonicalDir(cr, ct) {
			return true
		}
		return targetIsDir && withinCanonicalDir(ct, cr)
	})
}
func isPathInReadOnlyRoots(rawPath, canonPath string, roots []string) bool {
	return len(roots) > 0 && slices.ContainsFunc([]string{canonPath, cleanOrCanonical(rawPath)}, func(c string) bool {
		if c == "" {
			return false
		}
		return slices.ContainsFunc(roots, func(r string) bool {
			cr := cleanOrCanonical(r)
			return cr != "" && (sameFileOrPath(c, cr) || withinCanonicalDir(cr, c))
		})
	})
}
func isReadOnlyModelPath(raw, canon string, u UserSettings, paths *BoundPaths) bool {
	return isPathInReadOnlyRoots(raw, canon, readOnlyModelRoots(u, paths))
}
func isReadOnlyEnginePath(raw, canon string, paths *BoundPaths) bool {
	return isPathInReadOnlyRoots(raw, canon, readOnlyEngineRoots(paths))
}
func isPathDeletableUnderRoots(rawPath, canonPath string, roots []string, resultsRoot *string) bool {
	_, ok := strictlyInsideAnyRoot(canonPath, roots)
	return ok && !isSymlinkPath(rawPath) && !isSymlinkPath(canonPath) && !overlapsResultsRoot(canonPath, resultsRoot)
}
func polystrataScanDataDirs(u UserSettings, paths *BoundPaths, wsEnginesRoot string) []string {
	out := defaultManagedPolystrataDataDirs(u, paths, wsEnginesRoot)
	addSub := func(roots, subs []string) {
		for _, r := range roots {
			for _, sub := range subs {
				if strings.TrimSpace(r) != "" {
					if canon, ok := canonicalNonSymlinkDir(filepath.Join(r, sub)); ok {
						appendUniqueSamePath(&out, canon)
					}
				}
			}
		}
	}
	if paths != nil {
		addSub(paths.ReadOnlyModels, []string{"polystrata", "PolyStrata"})
		addSub(paths.ReadOnlyEngines, []string{"PolyStrata-data", "polystrata-data"})
	}
	return out
}
func protectedPolystrataDataDirs(u UserSettings, paths *BoundPaths, wsEnginesRoot string) []string {
	out := defaultManagedPolystrataDataDirs(u, paths, wsEnginesRoot)
	for _, rawInst := range u.EngineInstallations {
		if decl, ok := readInstallationDecl(rawInst); ok && decl.Family == "polystrata" {
			if canonDir, ok := canonicalNonSymlinkDir(decl.DataDir); ok {
				appendUniqueSamePath(&out, canonDir)
			}
		}
	}
	return out
}
func collectModelSymlinkRefs(modelRoots []string) (refs []modelSymlinkRef) {
	seenRoots := map[string]bool{}
	for _, rawRoot := range modelRoots {
		canonRoot, err := canonical(strings.TrimSpace(rawRoot))
		if strings.TrimSpace(rawRoot) == "" || err != nil || seenRoots[canonRoot] {
			continue
		}
		if info, err := os.Stat(canonRoot); err != nil || !info.IsDir() {
			continue
		}
		seenRoots[canonRoot] = true
		type qItem struct {
			dir   string
			depth int
		}
		for pending := []qItem{{canonRoot, 0}}; len(pending) > 0; pending = pending[1:] {
			cur := pending[0]
			entries, _ := os.ReadDir(cur.dir)
			for _, ent := range entries {
				name, entryPath := ent.Name(), filepath.Join(cur.dir, ent.Name())
				if ent.Type()&os.ModeSymlink != 0 {
					if resolved, err := filepath.EvalSymlinks(entryPath); err == nil {
						refs = append(refs, modelSymlinkRef{entryPath, filepath.Clean(resolved)})
					}
				} else if ent.IsDir() && cur.depth < platforms.ModelScanDepth && !strings.HasPrefix(name, ".") && !platforms.SkipDirectories[name] {
					pending = append(pending, qItem{entryPath, cur.depth + 1})
				}
			}
		}
	}
	return refs
}
func isTargetReferencedByOtherModelSymlink(canonAsset, canonTarget string, targetIsDir bool, refs []modelSymlinkRef) bool {
	return slices.ContainsFunc(refs, func(ref modelSymlinkRef) bool {
		return !sameFileOrPath(ref.linkPath, canonTarget) && !(targetIsDir && pathWithinDirSameFS(canonTarget, ref.linkPath)) &&
			(sameFileOrPath(ref.targetPath, canonAsset) || sameFileOrPath(ref.targetPath, canonTarget) || (targetIsDir && pathWithinDirSameFS(canonTarget, ref.targetPath)))
	})
}
func addNonStrataProtectedRefs(prot *protectedPolystrataRefs, models []ModelAsset, modelRoots, dataDirs []string) {
	shardRoots := uniqueCleanPaths(append(slices.Clone(modelRoots), dataDirs...))
	for _, m := range models {
		if m.Format == "strata_pack" || strings.TrimSpace(m.Path) == "" {
			continue
		}
		cp := cleanOrCanonical(m.Path)
		if m.Format == "gguf" {
			prot.addFile(cp)
			shards, _ := expandSplitGGUFShards(m.Path, false, true, shardRoots)
			for _, sh := range shards {
				prot.addFile(sh.path)
			}
		} else if info, err := os.Lstat(cp); err == nil && info.IsDir() {
			prot.addDir(cp)
		} else {
			prot.addFile(cp)
		}
	}
}
func reclaimableDiskBytes(dirs, files []string) (total int64) {
	var uniqueDirs, seenFiles []string
	for _, d := range dirs {
		if strings.TrimSpace(d) != "" && !slices.ContainsFunc(uniqueDirs, func(prev string) bool { return touchesSameOrWithin(prev, d) }) {
			uniqueDirs = append(slices.DeleteFunc(uniqueDirs, func(prev string) bool { return pathWithinDirSameFS(d, prev) }), d)
		}
	}
	for _, d := range uniqueDirs {
		sz, _, _ := inspectDirTree(d)
		total += sz
	}
	for _, f := range files {
		if strings.TrimSpace(f) != "" && !slices.ContainsFunc(uniqueDirs, func(d string) bool { return pathWithinDirSameFS(d, f) }) && !containsSameDirEntry(seenFiles, f) {
			seenFiles = append(seenFiles, f)
			if info, err := os.Lstat(f); err == nil && info.Mode().IsRegular() {
				total += info.Size()
			}
		}
	}
	return total
}
func sha256HexString(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}
func fileStatToken(p string) string {
	info, err := os.Lstat(p)
	if err != nil {
		return "missing"
	}
	return fmt.Sprintf("%t|%d|%d", info.Mode()&os.ModeSymlink != 0, info.Size(), info.ModTime().UnixNano())
}
func hashPathTokens(paths []string, tok func(string) string) string {
	sorted := slices.Clone(paths)
	slices.Sort(sorted)
	for i, p := range sorted {
		sorted[i] = p + ":" + tok(p)
	}
	return strings.Join(sorted, ",")
}
func standardAssetDeleteSummary(kind, canonTarget string) (string, *int64) {
	info, err := os.Lstat(canonTarget)
	if err != nil {
		return "", nil
	}
	if info.IsDir() {
		reclaimable, manifestHash, _ := inspectDirTree(canonTarget)
		return sha256HexString(fmt.Sprintf("%s|%s|true|%d|%s", kind, canonTarget, reclaimable, manifestHash)), ptr(reclaimable)
	}
	reclaimable := reclaimableDiskBytes(nil, []string{canonTarget})
	return sha256HexString(fmt.Sprintf("%s|%s|false|%d|%d|%d", kind, canonTarget, reclaimable, info.Size(), info.ModTime().UnixNano())), pick(info.Mode().IsRegular(), ptr(reclaimable), (*int64)(nil))
}
func polystrataModelDeleteFingerprint(plan polystrataModelDeletePlan) string {
	dirTok := func(d string) string { _, h, _ := inspectDirTree(d); return h }
	return sha256HexString(fmt.Sprintf("%s:%s|%d|%s|%s|%t|%t", plan.configPath, fileStatToken(plan.configPath), plan.reclaimableBytes, hashPathTokens(plan.dirs, dirTok), hashPathTokens(plan.files, fileStatToken), plan.preservedShared, plan.preservedExternal))
}
func splitGGUFDeleteFingerprint(plan splitGGUFDeletePlan) string {
	return sha256HexString(fmt.Sprintf("model|%s|%d|%s|%s|%s|%s", plan.primaryPath, plan.reclaimableBytes, hashPathTokens(plan.regularFiles, fileStatToken), hashPathTokens(plan.symlinkShards, fileStatToken), hashPathTokens(plan.cleanupFiles, fileStatToken), plan.removeParentDir))
}
func registryStorageMetrics(u UserSettings, paths *BoundPaths, modelRoots []string, models []registryEntry, scanned *inferyard.AssetScan) (int64, *int64) {
	var total int64
	counted := map[string]bool{}
	addFile := func(p string, sz int64) {
		if p != "" && sz > 0 && !counted[p] {
			counted[p], total = true, total+sz
		}
	}
	for _, e := range models {
		if e.model.Format == "strata_pack" {
			if len(e.assetFiles) == 0 && e.model.SizeBytes != nil && *e.model.SizeBytes > 0 {
				total += *e.model.SizeBytes
			}
			for _, f := range e.assetFiles {
				addFile(f.path, f.size)
			}
			continue
		}
		if e.path != "" && e.model.Format == "gguf" {
			if shards, _ := expandSplitGGUFShards(e.path, false, true, modelRoots); len(shards) > 0 {
				for _, sh := range shards {
					addFile(sh.path, sh.size)
				}
				continue
			}
			if comp := iyconfig.ResolveModelCompanions(e.path); len(comp.PresentPaths) > 0 {
				for _, p := range append([]string{e.path}, comp.PresentPaths...) {
					if key := cleanOrCanonical(p); !counted[key] {
						if info, err := os.Stat(key); err == nil && info.Mode().IsRegular() {
							addFile(key, info.Size())
						}
					}
				}
				continue
			}
		}
		if cp := cleanOrCanonical(e.path); cp != "" {
			if counted[cp] {
				continue
			}
			counted[cp] = true
		}
		if e.model.SizeBytes != nil && *e.model.SizeBytes > 0 {
			total += *e.model.SizeBytes
		}
	}
	if total == 0 && scanned != nil && scanned.TotalModelBytes != nil {
		total = *scanned.TotalModelBytes
	}
	primary, roots := derivedModelsRoot(u, paths), modelRoots
	if primary != nil && strings.TrimSpace(*primary) != "" {
		roots = append([]string{*primary}, modelRoots...)
	}
	for _, root := range roots {
		if free := DiskFreeBytesForPath(root); free != nil {
			return total, free
		}
	}
	if scanned != nil {
		primaryCanon, fallback := "", (*int64)(nil)
		if primary != nil {
			primaryCanon, _ = canonical(*primary)
		}
		for _, r := range scanned.Roots {
			if r.Kind != "models" || r.DiskFreeBytes == nil {
				continue
			}
			if primaryCanon != "" {
				if c, err := canonical(r.Path); err == nil && c == primaryCanon {
					return total, ptr(*r.DiskFreeBytes)
				}
			}
			fallback = cmp.Or(fallback, ptr(*r.DiskFreeBytes))
		}
		return total, fallback
	}
	return total, nil
}

func errAssetNotDeletable() *ApiError {
	return &ApiError{Code: "asset_not_deletable", Message: l10n.TR("core.asset.err.not_deletable"), Limitations: []string{}}
}
func deleteTargetChangedError() *ApiError {
	e := Conflict("delete_target_changed")
	e.Message = l10n.TR("core.asset.err.delete_target_changed")
	return e
}
func workspaceBusyError() *ApiError {
	e := Conflict("workspace_busy")
	e.Message = l10n.TR("core.asset.err.workspace_busy")
	return e
}
func (s *Service) assetWorkspaceBusyLocked() bool {
	return len(s.orphanedServices) > 0 || len(s.preparingServices) > 0 || s.deletingAssets > 0 || s.activeSweep != "" || s.runsActiveLocked() || s.hasActiveServicesLocked() ||
		slices.ContainsFunc(s.downloads, func(d *downloadEntry) bool { return d.Task.State == "downloading" })
}
func (s *Service) findAssetRawPath(kind, name, canonPath string) string {
	data := s.registry()
	for _, e := range pick(kind == "engine", data.engines, data.models) {
		if (kind == "engine" && e.engine.Name == name) || (kind == "model" && e.model.Name == name) {
			return cmp.Or(e.rawPath, e.path)
		}
	}
	return canonPath
}
func (s *Service) RevealAsset(kind, name string) *ApiError {
	if (kind != "model" && kind != "engine") || strings.TrimSpace(name) == "" {
		return Err("invalid_request")
	}
	reg, assetPath := s.Registry(), ""
	if kind == "model" {
		if i := slices.IndexFunc(reg.Models, func(m ModelAsset) bool { return m.Name == name }); i >= 0 {
			assetPath = reg.Models[i].Path
		}
	} else if i := slices.IndexFunc(reg.Engines, func(e EngineAsset) bool { return e.Name == name }); i >= 0 {
		assetPath = reg.Engines[i].Path
	}
	if assetPath == "" {
		return Err("not_found")
	}
	info, err := os.Stat(assetPath)
	if err != nil {
		return Err(pickStr(os.IsNotExist(err), "not_found", "internal_error"))
	}
	return pick(OpenPathInOS(pickStr(info.IsDir(), assetPath, filepath.Dir(assetPath))) != nil, Err("internal_error"), (*ApiError)(nil))
}
func resolveEngineDeleteTarget(canonAsset, wsEnginesCanon, name string, engines []EngineAsset) string {
	rel, err := filepath.Rel(wsEnginesCanon, canonAsset)
	parts := strings.Split(rel, string(filepath.Separator))
	if err != nil || len(parts) < 2 {
		return canonAsset
	}
	topChild := filepath.Join(wsEnginesCanon, parts[0])
	if len(parts) == 2 || (len(parts) == 3 && parts[1] == "bin") || !slices.ContainsFunc(engines, func(o EngineAsset) bool {
		oc, err := canonical(o.Path)
		return o.Name != name && o.Path != "" && err == nil && withinCanonicalDir(topChild, oc)
	}) {
		return topChild
	}
	parent := filepath.Dir(canonAsset)
	if filepath.Base(parent) == "bin" && filepath.Dir(parent) != wsEnginesCanon {
		return filepath.Dir(parent)
	}
	return pickStr(parent != wsEnginesCanon, parent, canonAsset)
}
func resolveStandardModelDeleteTarget(canonAsset, matchedRoot string, assetIsDir bool, protectedDataDirs []string) string {
	if assetIsDir || !strings.HasSuffix(strings.ToLower(canonAsset), ".gguf") {
		return canonAsset
	}
	parent := filepath.Dir(canonAsset)
	if parent == matchedRoot || filepath.Dir(parent) != matchedRoot || isSymlinkPath(parent) || isProtectedPolystrataContainer(parent, protectedDataDirs) || slices.ContainsFunc(protectedDataDirs, func(dd string) bool { return touchesSameOrWithin(parent, dd) }) {
		return canonAsset
	}
	entries, err := os.ReadDir(parent)
	ggufName := filepath.Base(canonAsset)
	if err != nil || slices.ContainsFunc(entries, func(e os.DirEntry) bool {
		return e.Type()&os.ModeSymlink != 0 || e.IsDir() || (e.Name() != ggufName && e.Name() != "source.json" && !strings.HasSuffix(e.Name(), ".part"))
	}) {
		return canonAsset
	}
	return parent
}
func isStandardModelProtectedByPolystrata(canonAsset, canonTarget string, targetIsDir bool, protectedDataDirs []string, prot protectedPolystrataRefs) bool {
	return isProtectedPolystrataContainer(canonAsset, protectedDataDirs) || isProtectedPolystrataContainer(canonTarget, protectedDataDirs) ||
		slices.ContainsFunc(protectedDataDirs, func(dd string) bool {
			return sameFileOrPath(canonAsset, dd) || sameFileOrPath(canonTarget, dd) || (targetIsDir && pathWithinDirSameFS(canonTarget, dd))
		}) ||
		prot.touchesFile(canonAsset) || prot.touchesFile(canonTarget) || (targetIsDir && prot.touchesDir(canonTarget))
}
func resolveModelDeleteTargetProtected(modelPath, format string, modelRoots, protectedDataDirs []string, prot protectedPolystrataRefs, symlinkRefs []modelSymlinkRef) (string, bool) {
	target, targetIsDir, targetExists := modelPath, format == "directory", false
	if info, err := os.Lstat(modelPath); err == nil {
		targetIsDir, targetExists = info.IsDir(), true
		if matchedRoot, ok := strictlyInsideAnyRoot(modelPath, modelRoots); ok {
			target = resolveStandardModelDeleteTarget(modelPath, matchedRoot, targetIsDir, protectedDataDirs)
		}
		if tInfo, tErr := os.Lstat(target); tErr == nil {
			targetIsDir, targetExists = tInfo.IsDir(), true
		}
	}
	return target, isStandardModelProtectedByPolystrata(modelPath, target, targetIsDir, protectedDataDirs, prot) || isTargetReferencedByOtherModelSymlink(modelPath, target, targetIsDir, symlinkRefs) || (targetExists && verifyAssetTreeSafe(target, targetIsDir) != nil)
}
func planSplitGGUFDelete(u UserSettings, paths *BoundPaths, target string) (splitGGUFDeletePlan, bool) {
	info, err := os.Lstat(target)
	if err != nil || info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return splitGGUFDeletePlan{}, false
	}
	canonTarget := cleanOrCanonical(target)
	prefix, _, total, ext, isSplit := parseSplitGGUF(filepath.Base(canonTarget))
	comp := iyconfig.ResolveModelCompanions(canonTarget)
	if !isSplit && len(comp.Declared) == 0 {
		return splitGGUFDeletePlan{}, false
	}
	wsEngines, resultsRoot := workspaceEnginesRoot(u, paths), derivedResultsRoot(u, paths)
	roModelRoots := readOnlyModelRoots(u, paths)
	matchedRoot, _ := strictlyInsideAnyRoot(canonTarget, collectModelRoots(u, paths, false))
	protectedDataDirs, prot, symlinkRefs := protectedPolystrataDataDirs(u, paths, wsEngines), collectOtherPolystrataProtectedRefs(u, paths, wsEngines, ""), collectModelSymlinkRefs(activeModelRoots(u, paths))
	plan, parent := splitGGUFDeletePlan{primaryPath: canonTarget, regularFiles: []string{canonTarget}}, filepath.Dir(canonTarget)
	addSib := func(sib string) {
		if sameDirectoryEntry(sib, plan.primaryPath) || containsSameDirEntry(plan.regularFiles, sib) || containsSameDirEntry(plan.symlinkShards, sib) {
			return
		}
		sinfo, err := os.Lstat(sib)
		if err != nil {
			return
		}
		if sinfo.Mode()&os.ModeSymlink != 0 {
			if !overlapsResultsRoot(sib, resultsRoot) && !isPathInReadOnlyRoots(sib, cleanOrCanonical(sib), roModelRoots) {
				plan.symlinkShards = append(plan.symlinkShards, filepath.Clean(sib))
			}
		} else if sinfo.Mode().IsRegular() {
			if cs := cleanOrCanonical(sib); !isSealedEvidenceMarker(filepath.Base(cs)) && !overlapsResultsRoot(cs, resultsRoot) && !isPathInReadOnlyRoots(sib, cs, roModelRoots) && !isStandardModelProtectedByPolystrata(cs, cs, false, protectedDataDirs, prot) && !isTargetReferencedByOtherModelSymlink(cs, cs, false, symlinkRefs) {
				plan.regularFiles = append(plan.regularFiles, cs)
			}
		}
	}
	if isSplit {
		for i := 1; i <= total; i++ {
			addSib(filepath.Join(parent, fmt.Sprintf("%s-%05d-of-%05d%s", prefix, i, total, ext)))
		}
	}
	for _, c := range comp.Declared {
		if rel := strings.TrimSpace(c.Path); iyconfig.IsSafeCompanionFilename(rel) {
			addSib(filepath.Join(parent, rel))
		}
	}
	if matchedRoot != "" && parent != matchedRoot && filepath.Dir(parent) == matchedRoot && !isSymlinkPath(parent) && !overlapsResultsRoot(parent, resultsRoot) && !targetOverlapsReadOnlyRoots(parent, true, roModelRoots) && !isProtectedPolystrataContainer(parent, protectedDataDirs) && !slices.ContainsFunc(protectedDataDirs, func(dd string) bool { return touchesSameOrWithin(parent, dd) }) && !prot.touchesDir(parent) && !isTargetReferencedByOtherModelSymlink(parent, parent, true, symlinkRefs) {
		if entries, rerr := os.ReadDir(parent); rerr == nil {
			var cleanup []string
			ok := true
			for _, ent := range entries {
				ep := filepath.Join(parent, ent.Name())
				if containsSameDirEntry(plan.regularFiles, ep) || containsSameDirEntry(plan.symlinkShards, ep) {
					continue
				}
				if ent.Type()&os.ModeSymlink != 0 || ent.IsDir() || (ent.Name() != "source.json" && !strings.HasSuffix(ent.Name(), ".part")) {
					ok = false
					break
				}
				cleanup = append(cleanup, cleanOrCanonical(ep))
			}
			if ok {
				plan.cleanupFiles, plan.removeParentDir = cleanup, parent
			}
		}
	}
	plan.reclaimableBytes = reclaimableDiskBytes(nil, append(slices.Clone(plan.regularFiles), plan.cleanupFiles...))
	return plan, true
}
func (s *Service) lookupDeletableAsset(reg Registry, kind, name string) (eng *EngineAsset, mod *ModelAsset, err *ApiError) {
	if (kind != "model" && kind != "engine") || strings.TrimSpace(name) == "" {
		return nil, nil, Err("invalid_request")
	}
	if kind == "engine" {
		i := slices.IndexFunc(reg.Engines, func(e EngineAsset) bool { return e.Name == name })
		if i < 0 {
			return nil, nil, Err("not_found")
		}
		return &reg.Engines[i], nil, pick(reg.Engines[i].Deletable, (*ApiError)(nil), errAssetNotDeletable())
	}
	i := slices.IndexFunc(reg.Models, func(m ModelAsset) bool { return m.Name == name })
	if i < 0 {
		return nil, nil, Err("not_found")
	}
	return nil, &reg.Models[i], pick(reg.Models[i].Deletable, (*ApiError)(nil), errAssetNotDeletable())
}
func (s *Service) InspectDeleteAsset(kind, name string) (AssetDeleteInfo, *ApiError) {
	s.mu.Lock()
	u, paths := clone(s.settings), s.paths
	s.mu.Unlock()
	reg, wsEngines := s.Registry(), workspaceEnginesRoot(u, paths)
	eng, m, err := s.lookupDeletableAsset(reg, kind, name)
	if err != nil {
		return AssetDeleteInfo{}, err
	}
	if eng != nil {
		if eng.Kind == "local_installation" {
			if scope, resolve, isPoly, ok := managedDirEngineSpec(*eng); ok {
				return s.inspectManagedDirEngineDelete(u, paths, *eng, scope, resolve, isPoly)
			}
		}
		target := eng.Path
		if canonWS, cerr := canonical(wsEngines); wsEngines != "" && cerr == nil {
			target = resolveEngineDeleteTarget(eng.Path, canonWS, name, reg.Engines)
		}
		fp, sizePtr := standardAssetDeleteSummary("engine", target)
		return AssetDeleteInfo{Kind: "engine", Name: name, TargetPath: target, Fingerprint: fp, ReclaimableBytes: sizePtr, Scope: "standard"}, nil
	}
	if m.Format == "strata_pack" {
		plan, perr := planPolystrataModelDelete(u, paths, wsEngines, polystrataModelDeleteInput{rawCfgPath: s.findAssetRawPath("model", name, m.Path), canonCfgPath: m.Path, models: reg.Models})
		if perr != nil {
			return AssetDeleteInfo{}, perr
		}
		return AssetDeleteInfo{Kind: "model", Name: name, TargetPath: plan.configPath, Fingerprint: polystrataModelDeleteFingerprint(plan), ReclaimableBytes: ptr(plan.reclaimableBytes), Scope: pickStr(len(plan.files) > 0 || len(plan.dirs) > 0, "polystrata_model", "polystrata_model_config_only"), PreservedShared: plan.preservedShared, PreservedExternal: plan.preservedExternal}, nil
	}
	target, protected := resolveModelDeleteTargetProtected(m.Path, m.Format, collectModelRoots(u, paths, false), protectedPolystrataDataDirs(u, paths, wsEngines), collectOtherPolystrataProtectedRefs(u, paths, wsEngines, ""), collectModelSymlinkRefs(activeModelRoots(u, paths)))
	if !protected {
		if st, serr := os.Lstat(target); serr == nil && targetOverlapsReadOnlyRoots(cleanOrCanonical(target), st.IsDir(), readOnlyModelRoots(u, paths)) {
			protected = true
		}
	}
	if protected {
		return AssetDeleteInfo{}, errAssetNotDeletable()
	}
	if plan, ok := planSplitGGUFDelete(u, paths, target); ok {
		return AssetDeleteInfo{Kind: "model", Name: name, TargetPath: plan.primaryPath, Fingerprint: splitGGUFDeleteFingerprint(plan), ReclaimableBytes: ptr(plan.reclaimableBytes), Scope: "standard"}, nil
	}
	fp, computedSize := standardAssetDeleteSummary("model", target)
	return AssetDeleteInfo{Kind: "model", Name: name, TargetPath: target, Fingerprint: fp, ReclaimableBytes: cmp.Or(computedSize, clone(m.SizeBytes)), Scope: "standard"}, nil
}
func (s *Service) DeleteManagedAsset(kind, name string) *ApiError {
	return s.DeleteManagedAssetVerified(kind, name, "", "")
}
func (s *Service) DeleteManagedAssetVerified(kind, name, expectedTargetPath, expectedFingerprint string) *ApiError {
	if (kind != "model" && kind != "engine") || strings.TrimSpace(name) == "" {
		return Err("invalid_request")
	}
	var delegate func() *ApiError
	var canonDelete string
	var pruneDefault, refresh bool
	delErr := func() *ApiError {
		s.settingsMu.Lock()
		defer s.settingsMu.Unlock()
		u, paths, done, busyErr := s.beginAssetDelete(nil)
		if busyErr != nil {
			return busyErr
		}
		defer done()
		reg := s.Registry()
		eng, mod, err := s.lookupDeletableAsset(reg, kind, name)
		if err != nil {
			return err
		}
		assetPath := ""
		if eng != nil {
			if eng.Kind == "local_installation" {
				delegate = func() *ApiError {
					return s.deleteManagedLocalInstallationEngine(*eng, expectedTargetPath, expectedFingerprint)
				}
				return nil
			}
			assetPath = eng.Path
		} else {
			if mod.Format == "strata_pack" {
				in := polystrataModelDeleteInput{rawCfgPath: s.findAssetRawPath("model", name, mod.Path), canonCfgPath: mod.Path, models: reg.Models}
				delegate = func() *ApiError {
					mutated, err := s.runDeleteManagedPolystrataModel(in, expectedTargetPath, expectedFingerprint)
					if mutated || err == nil {
						_ = s.RefreshAssets()
					}
					return err
				}
				return nil
			}
			assetPath = mod.Path
		}
		assetInfo, canonAsset, statErr := statNonSymlinkCanonical(assetPath)
		if statErr != nil {
			return statErr
		}
		wsEngines := workspaceEnginesRoot(u, paths)
		var allowedRoots, protectedDataDirs []string
		var prot protectedPolystrataRefs
		if kind == "model" {
			if isReadOnlyModelPath(assetPath, canonAsset, u, paths) {
				return errAssetNotDeletable()
			}
			allowedRoots, protectedDataDirs, prot = collectModelRoots(u, paths, false), protectedPolystrataDataDirs(u, paths, wsEngines), collectOtherPolystrataProtectedRefs(u, paths, wsEngines, "")
		} else {
			if isReadOnlyEnginePath(assetPath, canonAsset, paths) {
				return errAssetNotDeletable()
			}
			if wsEngines != "" {
				allowedRoots = []string{wsEngines}
			}
		}
		matchedRoot, ok := strictlyInsideAnyRoot(canonAsset, allowedRoots)
		if !ok {
			return errAssetNotDeletable()
		}
		targetInfo, cDel, statErr := statNonSymlinkCanonical(pickStr(kind == "model", resolveStandardModelDeleteTarget(canonAsset, matchedRoot, assetInfo.IsDir(), protectedDataDirs), resolveEngineDeleteTarget(canonAsset, matchedRoot, name, reg.Engines)))
		if statErr != nil {
			return statErr
		}
		canonDelete = cDel
		if _, ok := strictlyInsideAnyRoot(canonDelete, allowedRoots); !ok || overlapsResultsRoot(canonDelete, derivedResultsRoot(u, paths)) || verifyAssetTreeSafe(canonDelete, targetInfo.IsDir()) != nil ||
			(kind == "model" && (targetOverlapsReadOnlyRoots(canonDelete, targetInfo.IsDir(), readOnlyModelRoots(u, paths)) || isStandardModelProtectedByPolystrata(canonAsset, canonDelete, targetInfo.IsDir(), protectedDataDirs, prot) || isTargetReferencedByOtherModelSymlink(canonAsset, canonDelete, targetInfo.IsDir(), collectModelSymlinkRefs(activeModelRoots(u, paths))))) {
			return errAssetNotDeletable()
		}
		if kind == "model" && !targetInfo.IsDir() {
			if plan, ok := planSplitGGUFDelete(u, paths, canonDelete); ok {
				if expectedTargetPath != "" && (!sameFileOrPath(canonDelete, expectedTargetPath) || (expectedFingerprint != "" && splitGGUFDeleteFingerprint(plan) != expectedFingerprint)) {
					return deleteTargetChangedError()
				}
				if err := os.Remove(plan.primaryPath); err != nil {
					return Err(pickStr(os.IsNotExist(err), "not_found", "internal_error"))
				}
				removed, firstErr := []string{plan.primaryPath}, error(nil)
				for _, list := range [][]string{plan.regularFiles, plan.symlinkShards, plan.cleanupFiles} {
					for _, p := range list {
						if !sameDirectoryEntry(p, plan.primaryPath) {
							if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
								firstErr = cmp.Or(firstErr, err)
							} else {
								removed = append(removed, p)
							}
						}
					}
				}
				if plan.removeParentDir != "" && os.Remove(plan.removeParentDir) == nil {
					removed = append(removed, plan.removeParentDir)
				}
				s.mu.Lock()
				for _, p := range removed {
					s.pruneAssetSnapshotLocked("model", p)
				}
				s.mu.Unlock()
				refresh = len(removed) > 0
				if firstErr != nil {
					return Err(pickStr(os.IsNotExist(firstErr), "not_found", "internal_error"))
				}
				return nil
			}
		}
		if expectedTargetPath != "" {
			if fp, _ := standardAssetDeleteSummary(kind, canonDelete); !sameFileOrPath(canonDelete, expectedTargetPath) || (expectedFingerprint != "" && fp != expectedFingerprint) {
				return deleteTargetChangedError()
			}
		}
		if rmErr := pick(targetInfo.IsDir(), os.RemoveAll, os.Remove)(canonDelete); rmErr != nil {
			return Err(pickStr(os.IsNotExist(rmErr), "not_found", "internal_error"))
		}
		s.mu.Lock()
		s.pruneAssetSnapshotLocked(kind, canonDelete)
		s.mu.Unlock()
		pruneDefault, refresh = kind == "engine", true
		return nil
	}()
	if delegate != nil {
		return delegate()
	}
	if pruneDefault {
		s.pruneDefaultEnginePath(canonDelete)
	}
	if refresh {
		_ = s.RefreshAssets()
	}
	return delErr
}
func (s *Service) pruneAssetSnapshotLocked(kind, canonDelete string) {
	if s.assets.Parsed == nil {
		if parsed, err := s.assets.AssetScan(); err == nil && parsed != nil {
			s.assets.Parsed = parsed
		}
	}
	if s.assets.Parsed == nil {
		return
	}
	matches := func(raw string) bool {
		c := cleanOrCanonical(raw)
		return c == canonDelete || withinCanonicalDir(canonDelete, c)
	}
	if kind == "model" {
		s.assets.Parsed.Models = slices.DeleteFunc(s.assets.Parsed.Models, func(m inferyard.ScannedModel) bool { return matches(m.Path) })
		if s.assets.Parsed.TotalModelBytes != nil {
			var total int64
			for _, m := range s.assets.Parsed.Models {
				if m.SizeBytes != nil && *m.SizeBytes > 0 {
					total += *m.SizeBytes
				}
			}
			s.assets.Parsed.TotalModelBytes = &total
		}
	} else {
		s.assets.Parsed.Engines = slices.DeleteFunc(s.assets.Parsed.Engines, func(e inferyard.ScannedEngine) bool { return matches(e.Path) })
	}
	s.assets.Snapshot = nil
}
