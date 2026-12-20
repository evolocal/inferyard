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
	resourceWindow           = 600
	maxTotalResourceSamples  = 1200
	installationCheckTimeout = 5 * time.Minute
	maxInstallationBytes     = 1 << 20
	engineDetectTimeout      = 30 * time.Second
)

var (
	scanAssets               = platforms.ScanAssets
	scanAssetsStubbed        bool
	llamaCppBuildPattern     = regexp.MustCompile(`^(?:llama-cpp-|llama-)?(?:upstream-)?(prism-)?(b\d+|v\d+(?:\.\d+)*)(?:-[0-9a-f]{7,40})?(?:-\d+)?$`)
	validLocalEngineFamilies = []string{"llama-cpp", "mlx-lm", "omlx", "vllm", "polystrata", "strata", "ninfer"}
)

type InitLocalEngineRequest struct {
	Family           string   `json:"family"`
	Executable       string   `json:"executable"`
	WorkingDirectory string   `json:"working_directory,omitempty"`
	RuntimeRoots     []string `json:"runtime_roots,omitempty"`
	DataDir          string   `json:"data_dir,omitempty"`
}

func SetTestScanAssets(fn func(context.Context, platforms.ScanAssetsOptions) (*platforms.AssetScanExecution, error)) func() {
	prev, prevStubbed := scanAssets, scanAssetsStubbed
	scanAssets, scanAssetsStubbed = fn, true
	return func() { scanAssets, scanAssetsStubbed = prev, prevStubbed }
}

type AssetsState struct {
	Snapshot         json.RawMessage      `json:"snapshot"`
	Parsed           *inferyard.AssetScan `json:"-"`
	CapturedAt       *string              `json:"captured_at"`
	AssetsRefreshing bool                 `json:"refreshing"`
	AssetsError      *ApiError            `json:"last_error"`
}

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

func runAssetRefreshDetailed(
	ctx context.Context, roots []string,
	fn func(context.Context, platforms.ScanAssetsOptions) (*platforms.AssetScanExecution, error),
) (json.RawMessage, *inferyard.AssetScan, []map[string]any, *ApiError) {
	ctx = normalizeProgressCtx(ctx)
	if ctx.Err() != nil {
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
	BlockCount                                        *int64 `json:"block_count,omitempty"`
	HeadCountKV                                       *int64 `json:"head_count_kv,omitempty"`
	HeadDim                                           *int64 `json:"head_dim,omitempty"`
	KVElementsPerToken                                *int64 `json:"kv_elements_per_token,omitempty"`
	QuantFormat                                       string `json:"quant_format,omitempty"`
	PackFamily                                        string `json:"pack_family,omitempty"`
	SourceURL                                         string `json:"source_url,omitempty"`
	DeletePath                                        string `json:"delete_path,omitempty"`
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
	models, engines []registryEntry
	installations   []string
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
	device.Snapshot, device.LastError = append(json.RawMessage(nil), device.Snapshot...), clone(device.LastError)
	tasks := make([]DownloadTask, len(s.downloads))
	for i, d := range s.downloads {
		tasks[i] = clone(d.Task)
	}
	return u, device, assets, tasks
}

func (s *Service) registry() registryData {
	u, device, assets, tasks := s.snapshotRegistryInputs()
	rootsFor := s.getRegistryRoots()
	if rootsFor == nil {
		rootsFor = EngineRoots
	}
	roots := rootsFor(str(u.WorkspaceRoot))
	data := registryData{
		settings: u, refreshing: assets.AssetsRefreshing || device.Refreshing,
		modelRoots: activeModelRoots(u, s.paths), resultsRoot: s.resultsRoot(u), wsEngines: workspaceEnginesRoot(u, s.paths),
	}
	models := map[string]int{}
	scanned, snapErr := assets.AssetScan()
	if snapErr != nil {
		data.modelError = &ApiError{Code: "cli_error", Message: l10n.TR("core.registry.err.asset_snapshot_unreadable")}
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); data.psScope = polystrataManagedScopeFor(u, s.paths, data.wsEngines) }()
	go func() {
		defer wg.Done()
		data.engines, data.installations = s.scanRegistryEngines(u, tasks, roots, data.wsEngines)
	}()
	if scanned != nil {
		data.modelError, data.scanIncomplete = assets.AssetsError, assets.AssetsError != nil
		for _, m := range scanned.Models {
			path, err := canonical(m.Path)
			if err != nil || !filepath.IsAbs(path) {
				continue
			}
			if _, found := models[path]; found {
				continue
			}
			models[path] = len(data.models)
			data.models = append(data.models, registryEntry{
				path: path, rawPath: m.Path, source: l10n.TR(pickStr(m.Format == "directory", "core.registry.source.model_directory", "core.registry.source.local_model")),
				model: ModelAsset{
					Name: filepath.Base(path), Format: m.Format, SizeBytes: m.SizeBytes, FileType: m.FileType, QuantFormat: m.QuantFormat,
					BlockCount: m.BlockCount, HeadCountKV: m.HeadCountKV, HeadDim: m.HeadDim, KVElementsPerToken: m.KVElementsPerToken,
					Architecture: str(m.Architecture), ContextLength: m.ContextLength, Available: m.Available, Reason: str(m.Reason),
				},
			})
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
		if _, found := models[entry.path]; !found {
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
	data.totalModelBytes, data.diskFreeBytes = registryStorageMetrics(u, s.paths, data.modelRoots, data.models, scanned)
	return data
}

func populateFallbackRegistryModels(device DeviceResponse, assets AssetsState, models map[string]int, data *registryData) {
	data.modelError = device.LastError
	if data.modelError == nil && assets.AssetsError != nil && assets.AssetsError.Code != "cli_outdated" {
		data.modelError = assets.AssetsError
	}
	var snapshot struct {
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
	posPtr := func(p *int64) *int64 {
		if p != nil && *p > 0 {
			return ptr(*p)
		}
		return nil
	}
	parseErr := json.Unmarshal(device.Snapshot, &snapshot)
	if parseErr == nil {
		for _, m := range snapshot.Models {
			path, err := canonical(m.Path)
			if err != nil || !filepath.IsAbs(path) || hasKey(models, path) {
				continue
			}
			avail, reason := m.Status == "available", m.Reason
			if avail && m.ChatTemplateAvailable != nil && !*m.ChatTemplateAvailable {
				avail, reason = false, "chat_template_unavailable"
			}
			models[path] = len(data.models)
			data.models = append(data.models, registryEntry{
				path: path, rawPath: m.Path, source: l10n.TR("core.registry.source.device_snapshot"),
				model: ModelAsset{
					Name: filepath.Base(path), Format: "gguf", SizeBytes: m.SizeBytes,
					BlockCount: posPtr(m.BlockCount), HeadCountKV: posPtr(m.HeadCountKV), HeadDim: posPtr(m.HeadDim),
					KVElementsPerToken: posPtr(m.KVElementsPerToken), Architecture: m.Architecture,
					ContextLength: m.ContextLength, Available: avail, Reason: reason,
				},
			})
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

func hasKey[K comparable, V any](m map[K]V, k K) bool { _, ok := m[k]; return ok }

func (s *Service) scanRegistryEngines(u UserSettings, tasks []DownloadTask, roots []string, wsEngines string) ([]registryEntry, []string) {
	entries := scanEngineBinaries(roots...)
	engineIdx := make(map[string]int, len(entries))
	for i, e := range entries {
		id := cleanOrCanonical(e.path)
		entries[i].path, engineIdx[id] = id, i
		entries[i].source = l10n.TR(pickStr(len(roots) > 0 && e.source == roots[0] && str(u.WorkspaceRoot) != "", "core.registry.source.workspace_engines_dir", "core.registry.source.user_engines_dir"))
	}
	engRoot := filepath.Join(str(workspaceRoot(u)), "engines")
	if s.paths != nil {
		engRoot = s.paths.Engines
	}
	for _, task := range tasks {
		if task.State == "done" && task.Kind == "engine" {
			if entry, path, ok := downloadedEngineEntry(task, engRoot); ok {
				if i, found := engineIdx[path]; found {
					entries[i] = entry
				} else {
					engineIdx[path], entries = len(entries), append(entries, entry)
				}
			}
		}
	}
	installations := allKnownEngineInstallations(u, wsEngines, readOnlyEngineRoots(s.paths)...)
	entries = dropInstalledBareBinaries(append(entries, installationEntries(installations)...), installations)
	sort.SliceStable(entries, func(i, j int) bool {
		if !entries[i].downloaded.Equal(entries[j].downloaded) {
			return entries[i].downloaded.After(entries[j].downloaded)
		}
		return entries[i].modified.After(entries[j].modified)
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
	rootsFor := s.getRegistryRoots()
	if rootsFor == nil {
		rootsFor = EngineRoots
	}
	entries, _ := s.scanRegistryEngines(u, tasks, rootsFor(str(u.WorkspaceRoot)), workspaceEnginesRoot(u, s.paths))
	return entries
}

func (s *Service) Registry() Registry { return s.buildRegistryFromData(s.registry()) }

func (s *Service) RegistryAndEvidence(summaries []ReportSummary, history RunHistoryResponse) (Registry, map[string]ModelEvidenceSummary) {
	data := s.registry()
	return s.buildRegistryFromData(data), s.modelBenchmarkEvidenceFromData(summaries, history, data)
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
		switch {
		case inferyard.SupportsRuntimeConfig(eng.Family):
			var dirs []string
			if e.installation != "" {
				dirs = append(dirs, filepath.Dir(e.installation))
			}
			if eng.Path != "" {
				dirs = append(dirs, filepath.Dir(eng.Path))
			}
			for _, dir := range uniqueCleanPaths(dirs) {
				if backend := NormalizeComputeBackend(readPolystrataBackend(dir)); backend != "" {
					eng.Backend = backend
					break
				}
			}
		case eng.Family == "vllm" && runtime.GOOS+"/"+runtime.GOARCH == "darwin/arm64":
			if vr := venvRootFromExecutablePath(cmp.Or(e.installation, eng.Path)); vr != "" {
				eng.Backend = pickStr(engines.HasVenvPackage(vr, "vllm-metal"), "metal", pickStr(engines.HasVenvPackage(vr, "vllm"), "cpu", ""))
			}
		}
		if eng.Backend == "" {
			eng.Backend = DetectEngineBackend(EngineBackendQuery{Family: eng.Family, EnginePath: eng.Path, Name: eng.Name, Distribution: eng.Distribution, CheckLocalFS: true})
		}
	}
	eng.TrackKey = EngineDefaultTrackKey(eng)
	return eng
}

func (s *Service) buildRegistryFromData(data registryData) Registry {
	result := Registry{
		Models: []ModelAsset{}, Engines: []EngineAsset{}, ModelError: data.modelError,
		Refreshing: data.refreshing, ScanIncomplete: data.scanIncomplete,
		TotalModelBytes: data.totalModelBytes, DiskFreeBytes: data.diskFreeBytes, ModelRoots: data.modelRoots,
	}
	var prot protectedPolystrataRefs
	var builtEng []EngineAsset
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		prot = collectOtherPolystrataProtectedRefs(data.settings, s.paths, data.wsEngines, "")
	}()
	go func() {
		defer wg.Done()
		builtEng = make([]EngineAsset, 0, len(data.engines))
		for _, e := range data.engines {
			eng := e.publicEngine()
			deletable := false
			if !isReadOnlyEnginePath(e.rawPath, e.path, s.paths) {
				if eng.Kind != "local_installation" {
					deletable = strings.TrimSpace(data.wsEngines) != "" && isPathDeletableUnderRoots(e.rawPath, e.path, []string{data.wsEngines}, data.resultsRoot)
				} else {
					switch eng.Family {
					case "strata":
						installDir, ok := managedStrataInstallDir(e.rawPath, e.path, data.wsEngines, data.resultsRoot)
						deletable = ok && !managedVenvHasExternalDependents(installDir, e.path, data.engines)
					case "polystrata":
						installDir, ok := managedPolystrataInstallDir(e.rawPath, e.path, data.wsEngines, data.resultsRoot)
						deletable = ok && !polystrataInstallHasExternalDependents(data.settings, s.paths, data.wsEngines, e.path, installDir, data.engines)
					default:
						installDir, _, ok := managedVenvInstallDir(e.rawPath, e.path, data.wsEngines, data.resultsRoot)
						deletable = ok && !managedVenvHasExternalDependents(installDir, e.path, data.engines)
					}
				}
			}
			eng.Deletable = deletable
			builtEng = append(builtEng, eng)
		}
		ApplyDefaultEngineFlags(builtEng, data.settings.DefaultEngines, s.engineCheckStatesByPath())
	}()
	protectedDataDirs, deletableModels, symlinkRefs := protectedPolystrataDataDirs(data.settings, s.paths, data.wsEngines), deletableModelRoots(data.settings, s.paths), collectModelSymlinkRefs(data.modelRoots)
	wg.Wait()
	for _, e := range data.models {
		m := e.publicModel()
		if m.Format == "strata_pack" {
			m.Deletable = isManagedPolystrataModelDeletable(e.rawPath, e.path, data.psScope, data.resultsRoot) &&
				!isReadOnlyModelPath(e.rawPath, e.path, s.paths) && !isReadOnlyEnginePath(e.rawPath, e.path, s.paths)
		} else {
			m.Deletable = isPathDeletableUnderRoots(e.rawPath, e.path, deletableModels, data.resultsRoot) && !isReadOnlyModelPath(e.rawPath, e.path, s.paths)
			if m.Deletable {
				if _, protected := resolveModelDeleteTargetProtected(e.path, m.Format, deletableModels, protectedDataDirs, prot, symlinkRefs); protected {
					m.Deletable = false
				}
			}
		}
		result.Models = append(result.Models, m)
	}
	result.Engines = builtEng
	if len(builtEng) > 0 {
		result.DefaultEngine = builtEng[0].Name
		if i := slices.IndexFunc(builtEng, func(eng EngineAsset) bool { return eng.IsDefault }); i >= 0 {
			result.DefaultEngine = builtEng[i].Name
		}
	}
	return result
}

// --- Scanning, Receipts & Naming ---

func isLlamaServerBinary(bin string) bool {
	return strings.EqualFold(strings.TrimSuffix(strings.ToLower(bin), ".exe"), "llama-server")
}

func scanEngineBinaries(roots ...string) []registryEntry {
	entries, seen := []registryEntry{}, map[string]bool{}
	for _, root := range roots {
		if root == "" {
			continue
		}
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return nil
			}
			depth := strings.Count(rel, string(filepath.Separator))
			if d.IsDir() {
				if rel != "." && (strings.HasPrefix(d.Name(), ".") || slices.Contains([]string{"venv", "site-packages", "__pycache__", "node_modules", "cmakefiles", "docs"}, strings.ToLower(d.Name())) || depth > 4) {
					return filepath.SkipDir
				}
				return nil
			}
			if depth > 4 || !isLlamaServerBinary(d.Name()) {
				return nil
			}
			info, err := d.Info()
			if err != nil || !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode()&0o111 == 0) {
				return nil
			}
			id, err := canonical(p)
			if err != nil || seen[id] {
				return nil
			}
			seen[id] = true
			entries = append(entries, registryEntry{path: id, source: root, receipt: engineReceipt(id), displayName: engineReadableName(id, "", ""), modified: info.ModTime()})
			return nil
		})
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].modified.After(entries[j].modified) })
	return entries
}

func engineReceipt(enginePath string) string {
	dir := filepath.Dir(enginePath)
	for _, root := range []string{dir, filepath.Dir(dir)} {
		r := filepath.Join(root, "runtime-receipt.json")
		if regularFileExists(r) {
			if resolved, err := canonical(r); err == nil {
				return resolved
			}
		}
	}
	return ""
}

func llamaCppReadableLabel(folder string) (string, bool) {
	m := llamaCppBuildPattern.FindStringSubmatch(strings.ToLower(strings.TrimSpace(folder)))
	if m == nil {
		return "", false
	}
	if m[1] != "" {
		return "llama.cpp · PrismML · " + m[2], true
	}
	return "llama.cpp · " + m[2], true
}

func engineReadableName(enginePath, folder, sourceURL string) string {
	dir := filepath.Dir(enginePath)
	var mode, release, prepareURL string
	for _, root := range []string{dir, filepath.Dir(dir)} {
		if raw, err := os.ReadFile(filepath.Join(root, "runtime-receipt.json")); err == nil {
			var doc struct {
				Mode          string `json:"mode"`
				EngineRelease string `json:"engine_release"`
			}
			if json.Unmarshal(raw, &doc) == nil && (doc.Mode != "" || doc.EngineRelease != "") {
				mode, release, folder = doc.Mode, doc.EngineRelease, cmp.Or(folder, filepath.Base(root))
			}
		}
		if meta, ok := readEnginePrepareMetaCached(filepath.Join(root, "engine-prepare.json")); ok && (meta.sourceURL != "" || meta.out != "") {
			prepareURL, folder = meta.sourceURL, cmp.Or(folder, pickStr(meta.out != "", filepath.Base(meta.out), filepath.Base(root)))
		}
	}
	sourceURL = cmp.Or(sourceURL, prepareURL)
	if folder == "" && sourceURL == "" {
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

func llamaCppInstallationDisplayName(instPath, declVersion, executable, workingDir string) string {
	if exe := strings.TrimSpace(executable); exe != "" {
		if label := engineReadableName(exe, "", ""); label != "" {
			return label
		}
	}
	verDisplay := func(v string) string {
		if l, ok := llamaCppReadableLabel(v); ok {
			return l
		}
		return "llama.cpp · " + v
	}
	for _, root := range uniqueCleanPaths([]string{filepath.Dir(instPath), strings.TrimSpace(workingDir)}) {
		if receipt, ok := readManagedEngineReceipt(root); ok && strings.TrimSpace(receipt.Version) != "" {
			return verDisplay(strings.TrimSpace(receipt.Version))
		}
	}
	if v := strings.TrimSpace(declVersion); v != "" {
		return verDisplay(v)
	}
	dirs := []string{strings.TrimSpace(workingDir)}
	if exe := strings.TrimSpace(executable); exe != "" {
		dirs = append(dirs, filepath.Dir(exe))
	}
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
			continue
		}
		if slug != "" && slug != "." && slug != string(filepath.Separator) &&
			!slices.Contains([]string{"llama-cpp", "llama.cpp", "engines", "engine", "engine-installations", "venv"}, strings.ToLower(slug)) {
			return "llama.cpp · " + slug
		}
	}
	return "llama.cpp"
}

func nameEntries(entries []registryEntry, engine bool) {
	counts := map[string]int{}
	for i := range entries {
		e := &entries[i]
		name := cmp.Or(e.displayName, filepath.Base(e.path))
		if engine {
			if e.displayName == "" {
				if e.installation != "" {
					name = e.family + " · " + filepath.Base(e.installation)
				} else {
					dirName, binName := filepath.Base(filepath.Dir(e.path)), filepath.Base(e.path)
					name = dirName + " · " + binName
					if isLlamaServerBinary(binName) {
						cand := pickStr(strings.EqualFold(dirName, "bin"), filepath.Base(filepath.Dir(filepath.Dir(e.path))), dirName)
						if l, ok := llamaCppReadableLabel(cand); ok {
							name = l
						}
					}
				}
			}
			e.engine = EngineAsset{Name: name, Source: e.source, Kind: pickStr(e.installation != "", "local_installation", "legacy_binary"), Family: pickStr(e.installation != "", e.family, "llama-cpp")}
		} else {
			e.model.Name = name
		}
		counts[name]++
	}
	labels, dups, finalDups := make([]string, len(entries)), map[string]int{}, map[string]int{}
	for i, e := range entries {
		name := pickStr(engine, e.engine.Name, e.model.Name)
		if counts[name] > 1 {
			if !engine {
				name += " · " + e.source
			} else if slug := EngineDisambiguatorLabel(EngineAsset{Path: e.path}); slug != "" && !strings.EqualFold(slug, name) {
				name += " · " + slug
			} else if e.source != "" {
				name += " · " + e.source
			}
		}
		labels[i] = name
		dups[name]++
	}
	for i := range entries {
		if dups[labels[i]] > 1 && engine && entries[i].source != "" && !strings.HasSuffix(labels[i], " · "+entries[i].source) {
			labels[i] += " · " + entries[i].source
		}
		finalDups[labels[i]]++
	}
	for i := range entries {
		name := labels[i]
		if finalDups[name] > 1 {
			sum := sha256.Sum256([]byte(entries[i].path))
			name += fmt.Sprintf(" · %x", sum[:pick(engine, 3, 6)])
		}
		if engine {
			entries[i].engine.Name = name
		} else {
			entries[i].model.Name = name
		}
	}
}

func downloadedEngineEntry(task DownloadTask, root string) (registryEntry, string, bool) {
	path, err := canonical(str(task.EnginePath))
	if err != nil || !filepath.IsAbs(path) || str(task.EnginePath) == "" {
		return registryEntry{}, "", false
	}
	if _, err := Resolve(root, task.OutDir); err != nil {
		return registryEntry{}, "", false
	}
	if _, err := Resolve(task.OutDir, path); err != nil || isRegularNonSymlink(filepath.Join(task.OutDir, "installation.json")) {
		return registryEntry{}, "", false
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode()&0o111 == 0) {
		return registryEntry{}, "", false
	}
	completed, _ := time.Parse(time.RFC3339Nano, str(task.FinishedAt))
	return registryEntry{
		path: path, rawPath: str(task.EnginePath), source: l10n.TRf("core.registry.source.engine_download", "dir", filepath.Base(task.OutDir)),
		receipt: engineReceipt(path), displayName: engineReadableName(path, filepath.Base(task.OutDir), task.SourceUrl),
		modified: info.ModTime(), downloaded: completed,
	}, path, true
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
		path, err := Resolve(outDir, filepath.Join(outDir, file.Name()))
		if err != nil {
			continue
		}
		if _, found := models[path]; found {
			continue
		}
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		size := info.Size()
		if ext == ".gguf" {
			if shards := expandSplitGGUFShardsLenient(path); len(shards) > 1 {
				size = 0
				for _, sh := range shards {
					size += sh.size
				}
			}
		}
		models[path] = len(*dest)
		*dest = append(*dest, registryEntry{
			path: path, source: l10n.TR("core.registry.source.model_download"),
			model: ModelAsset{Name: filepath.Base(path), Format: strings.TrimPrefix(ext, "."), SizeBytes: ptr(size), Available: true},
		})
	}
}

func readModelSourceReceiptURL(assetPath, format string) string {
	cleaned := strings.TrimSpace(assetPath)
	if cleaned == "" {
		return ""
	}
	dir := pickStr(format == "directory", cleaned, filepath.Dir(cleaned))
	raw, err := os.ReadFile(filepath.Join(dir, "source.json"))
	var doc struct{ Platform, Repository string }
	if err != nil || len(raw) == 0 || len(raw) > 64*1024 || json.Unmarshal(raw, &doc) != nil {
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
	}
	return ""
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
		inWS := wsEnginesRoot != "" && rootErr == nil && withinCanonicalDir(root, e.path)
		e.engine.InstallMode = "external"
		if e.installation != "" {
			e.engine.Version = readInstallationVersion(e.path)
		} else {
			e.engine.Version = readLlamaPrepareSourceVersion(*e)
		}
		matched := false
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
			switch {
			case e.installation != "" && hasPolystrataRuntimeReceipt(filepath.Dir(e.path)):
				e.engine.Managed, e.engine.InstallMode = true, "polystrata"
			case e.installation != "" && hasStrataRuntimeReceipt(filepath.Dir(e.path)):
				e.engine.Managed, e.engine.InstallMode = true, ManagedStrataInstallMode
				if r, ok := readStrataRuntimeReceipt(filepath.Dir(e.path)); ok && strings.TrimSpace(r.ReleaseVersion) != "" {
					e.engine.Version = strings.TrimSpace(r.ReleaseVersion)
				}
			case e.engine.Kind != "local_installation" && inWS:
				e.engine.Managed, e.engine.InstallMode = true, "binary"
			case e.installation != "" && slices.Contains([]string{"vllm", "mlx-lm", "omlx"}, e.family):
				e.engine.Version = cmp.Or(e.engine.Version, readVenvPackageVersion(*e, e.family))
				if inWS && isSelfContainedEngineInstallation(filepath.Dir(e.path), e.path) {
					e.engine.Managed, e.engine.InstallMode = true, managedEngineVenvInstallMode
				}
			}
		}
		if e.engine.Managed && e.installation != "" {
			src := pickStr(inWS, wsSource, userSource)
			e.source, e.engine.Source = src, src
		}
	}
}

// --- Resource Metrics Aggregation (merged from resources.go) ---

func (a *aggregate) applyResourceMap(seq int64, m object) (ResourceSample, bool) {
	metric := str(text(m["metric_name"]))
	if (metric != "system_mem_available" && metric != "service_rss" && metric != "temperature" && metric != "service_cpu_ticks" && metric != "service_gpu_memory") ||
		(metric == "service_cpu_ticks" && m["capture"] != "periodic") {
		return ResourceSample{}, false
	}
	start, end := integer(m["read_started_ns"]), integer(m["read_finished_ns"])
	if start == nil || end == nil || *start < 0 || *end < *start {
		return ResourceSample{}, false
	}
	point := ResourceSample{
		Source: ResourceSource{
			Metric: metric, Collector: str(text(m["collector"])), Name: str(text(m["source"])),
			ClockID: str(text(m["clock_id"])), Unit: str(text(m["unit"])), Semantics: str(text(m["semantics"])),
		},
		Seq: seq, Utc: str(text(m["utc"])), ReadStartedNs: *start, ReadFinishedNs: *end,
		Phase: str(text(m["phase"])), RequestID: text(m["request_id"]), Value: number(m["value"]), MissingReason: text(m["missing_reason"]),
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
	if point.Phase == "baseline" && a.Progress.Done == 0 && a.Progress.CurrentCaseId == nil && a.stop == nil {
		if prev := str(a.Progress.Phase); prev != "formal" && prev != "finalizing" {
			a.Progress.Phase = ptr("baseline")
		}
	}
	return point, true
}

func (a *aggregate) resources(records []evidence.Record) []ResourceSample {
	points := []ResourceSample{}
	for _, r := range records {
		if pt, ok := a.applyResourceMap(r.Seq, document(r.Raw)); ok {
			points = append(points, pt)
		}
	}
	return points
}

func cpuPercent(current, previous object, maximumGap int64) (*float64, *string) {
	missing := func(r string) (*float64, *string) { return nil, ptr(r) }
	if reason := text(current["missing_reason"]); reason != nil {
		return nil, reason
	}
	if previous == nil || previous["missing_reason"] != nil || previous["value"] == nil {
		return missing("baseline_required")
	}
	for _, k := range []string{"collector", "clock_id", "source", "server_pid", "process_start_ticks", "boot_id", "clock_ticks_per_second"} {
		a, b := current[k], previous[k]
		fa, fb := number(a), number(b)
		if a == nil || b == nil || (a != b && (fa == nil || fb == nil || *fa != *fb)) {
			return missing("source_changed")
		}
	}
	v, old, hz := number(current["value"]), number(previous["value"]), number(current["clock_ticks_per_second"])
	start, end, oldStart, oldEnd := number(current["read_started_ns"]), number(current["read_finished_ns"]), number(previous["read_started_ns"]), number(previous["read_finished_ns"])
	if v == nil || old == nil || hz == nil || *hz <= 0 || start == nil || end == nil || oldStart == nil || oldEnd == nil {
		return missing("invalid_counter")
	}
	if *end < *start || *oldEnd < *oldStart || *start < *oldEnd {
		return missing("overlapping_counter_reads")
	}
	if *v < *old {
		return missing("counter_reset")
	}
	for _, k := range []string{"user_ticks", "system_ticks"} {
		val, last := number(obj(current["raw_cpu"])[k]), number(obj(previous["raw_cpu"])[k])
		if val == nil || last == nil {
			return missing("invalid_counter")
		}
		if *val < *last {
			return missing("counter_reset")
		}
	}
	delta := (*start + *end - *oldStart - *oldEnd) / 2
	if delta <= 0 || delta > float64(maximumGap) {
		return missing("sampling_gap")
	}
	return ptr((*v - *old) / *hz / (delta / 1e9) * 100), nil
}

func appendResources(dst, points []ResourceSample) []ResourceSample {
	all := append(dst, points...)
	counts, keep, kept := map[ResourceSource]int{}, make([]bool, len(all)), 0
	for i := len(all) - 1; i >= 0 && kept < maxTotalResourceSamples; i-- {
		if counts[all[i].Source] < resourceWindow {
			counts[all[i].Source]++
			keep[i] = true
			kept++
		}
	}
	retained := all[:0]
	for i, point := range all {
		if keep[i] {
			retained = append(retained, point)
		}
	}
	if cap(retained) > maxTotalResourceSamples*2 {
		return slices.Clone(retained)
	}
	return retained
}

// --- Directory Model Discovery ---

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

// --- Local Engine Installations & Detection ---

var knownLocalInstallationReasons = map[string]bool{
	"local_engine_requires_darwin_arm64": true, "local_engine_platform_unsupported": true, "local_engine_json_unreadable": true,
	"local_engine_absolute_path_required": true, "local_engine_locator_missing": true, "local_engine_runtime_root_invalid": true,
	"local_engine_cwd_invalid": true, "local_engine_executable_invalid": true, "local_engine_data_dir_polystrata_only": true,
	"local_engine_data_dir_invalid": true, "local_engine_polystrata_server_missing": true, "local_engine_polystrata_layout_invalid": true,
	"local_engine_polystrata_engine_missing": true, "local_engine_installation_unreadable": true, "local_engine_non_regular_asset": true,
	"local_engine_directory_symlink": true, "local_engine_python_venv_required": true, "local_engine_python_probe_failed": true,
	"local_engine_runtime_changed_during_hash": true, "local_engine_runtime_unreadable": true, "local_engine_runtime_invalid": true,
	"local_engine_runtime_changed": true, "local_engine_python_import_path_invalid": true, "local_engine_import_root_undeclared": true,
	"local_engine_python_entrypoint_invalid": true, "local_engine_python_entrypoint_missing": true, "local_engine_mapping_unverified": true,
	"local_engine_macho_unreadable": true, "local_engine_mapped_library_closure_unverified": true,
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
	if err != nil {
		return "installation|unreadable"
	}
	hash := sha256.Sum256(raw)
	return "installation|" + hex.EncodeToString(hash[:])
}

func localInstallationDisplayName(instPath, family, declVersion, workingDir string) string {
	title := cmp.Or(map[string]string{"mlx-lm": "mlx-lm", "omlx": "oMLX", "vllm": "vLLM", "llama-cpp": "llama.cpp", "polystrata": "PolyStrata", "strata": "Strata", "ninfer": "NInfer"}[family], family)
	var ver string
	for _, root := range uniqueCleanPaths([]string{filepath.Dir(instPath), strings.TrimSpace(workingDir)}) {
		if receipt, ok := readManagedEngineReceipt(root); ok && strings.TrimSpace(receipt.Version) != "" {
			ver = strings.TrimSpace(receipt.Version)
			if receipt.InstallMode == managedEngineVenvInstallMode {
				ver = cmp.Or(readVenvPackageVersion(registryEntry{path: instPath, installation: instPath, family: family}, family), ver)
			}
			break
		}
	}
	if ver == "" {
		ver = strings.TrimSpace(declVersion)
	}
	if ver == "" && (family == "vllm" || family == "mlx-lm" || family == "omlx") {
		ver = readVenvPackageVersion(registryEntry{path: instPath, installation: instPath, family: family}, family)
	}
	if ver != "" {
		return title + " · " + ver
	}
	slug := filepath.Base(filepath.Clean(cmp.Or(strings.TrimSpace(workingDir), filepath.Dir(instPath))))
	if slug != "" && slug != "." && slug != string(filepath.Separator) && !strings.EqualFold(slug, family) && !strings.EqualFold(slug, title) &&
		!slices.Contains([]string{"engines", "engine", "bin", "venv"}, strings.ToLower(slug)) {
		return title + " · " + slug
	}
	return title
}

func installationEntries(paths []string) []registryEntry {
	entries, seen := make([]registryEntry, 0, len(paths)), make(map[string]struct{}, len(paths))
	for _, raw := range paths {
		if !filepath.IsAbs(raw) || strings.ContainsRune(raw, 0) {
			continue
		}
		p, err := canonical(raw)
		if err != nil {
			continue
		}
		key := pickStr(runtime.GOOS == "darwin" || runtime.GOOS == "windows", strings.ToLower(p), p)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		family, displayName := "local", ""
		if display, ok := readInstallationDecl(p); ok && slices.Contains(validLocalEngineFamilies, display.Family) {
			family = display.Family
			switch {
			case family == "polystrata":
				displayName = polystrataInstallationDisplayName(p, display.WorkingDirectory)
			case family == "llama-cpp":
				displayName = llamaCppInstallationDisplayName(p, display.Version, display.Executable, display.WorkingDirectory)
			case filepath.Base(p) == "installation.json":
				displayName = localInstallationDisplayName(p, family, display.Version, display.WorkingDirectory)
			}
		} else if filepath.Base(p) == "installation.json" {
			displayName = localInstallationDisplayName(p, family, "", "")
		}
		var mod time.Time
		if info, err := os.Stat(p); err == nil {
			mod = info.ModTime()
		}
		entries = append(entries, registryEntry{
			path: p, rawPath: raw, installation: p, family: family, displayName: displayName,
			source: l10n.TR("core.registry.source.local_installation"), modified: mod,
		})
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
	if err != nil {
		return "", Err("local_engine_installation_unreadable")
	}
	return resolved, nil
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
	if failure != nil {
		return SettingsResponse{}, failure
	}
	if !result.Eligible {
		return SettingsResponse{}, Err(str(result.Reason))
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
		u := s.userSettings()
		if slices.Contains(u.EngineInstallations, p) {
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
	s.checkGeneration++
	s.checks, s.checkInflight, s.checkSupported = map[string]engineCheckEntry{}, map[string]bool{}, true
	s.checkMutSeq.Add(1)
	s.checkMu.Unlock()
	s.VerifyEngines()
}

func (s *Service) DetectLocalEngines(ctx context.Context) (inferyard.EngineDetectResult, *ApiError) {
	ctx = normalizeProgressCtx(ctx)
	if ctx.Err() != nil {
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
	if os.MkdirAll(dir, 0700) != nil {
		return "", Err("internal_error")
	}
	cand := filepath.Base(executable)
	if filepath.Base(filepath.Dir(executable)) == "bin" {
		if grand := filepath.Base(filepath.Dir(filepath.Dir(executable))); grand != "" && grand != "." && grand != string(filepath.Separator) {
			cand = grand
		}
	}
	slug := strings.Trim(strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			return r
		}
		return '-'
	}, cand), "-.")
	if slug == "" || !ValidDownloadName(slug) {
		slug = "engine"
	}
	for i := 1; i <= 1000; i++ {
		name := family + "-" + slug + ".json"
		if i > 1 {
			name = family + "-" + slug + "-" + strconv.Itoa(i) + ".json"
		}
		p, err := Resolve(workspace, filepath.Join("engine-installations", name))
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
	ctx = normalizeProgressCtx(ctx)
	family, exe, wd, dataDir := strings.TrimSpace(req.Family), strings.TrimSpace(req.Executable), strings.TrimSpace(req.WorkingDirectory), strings.TrimSpace(req.DataDir)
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
	var roots []string
	for _, root := range req.RuntimeRoots {
		trimmed := strings.TrimSpace(root)
		if !isValidAbsCleanPath(trimmed) {
			return SettingsResponse{}, Err("invalid_request")
		}
		roots = append(roots, trimmed)
	}
	ws := workspaceRoot(s.userSettings())
	if ws == nil || strings.TrimSpace(*ws) == "" {
		return SettingsResponse{}, Conflict("settings_incomplete")
	}
	outPath, failure := nextInstallationFilePath(*ws, family, exe)
	if failure != nil {
		return SettingsResponse{}, failure
	}
	parsed, apiErr := runInitEngineInstallation(ctx, engines.InitInstallationOptions{
		Family: family, Executable: exe, OutPath: outPath, WorkingDirectory: wd, RuntimeRoots: roots, DataDir: dataDir,
	}, l10n.TR("core.local_engine.err.init_invalid_response"))
	if apiErr != nil {
		return SettingsResponse{}, apiErr
	}
	return s.RegisterEngineInstallation(ctx, parsed.Out)
}

// --- Asset Safety, Storage Metrics & Managed Deletion ---

type SuggestedModelDir struct{ Label, Path string }

type AssetDeleteInfo struct {
	Kind, Name, TargetPath, Fingerprint, Scope string
	ReclaimableBytes                           *int64
	PreservedShared, PreservedExternal         bool
	KeepsModelData                             bool
}

var errUnsafeAssetTree = errors.New("unsafe asset tree")

// --- Path & Filesystem Safety Helpers ---

func isSymlinkPath(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

func isNonSymlinkDir(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink == 0 && info.IsDir()
}

func isRegularNonSymlink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

func canonicalNonSymlinkDir(raw string) (string, bool) {
	if trimmed := strings.TrimSpace(raw); trimmed != "" && isNonSymlinkDir(trimmed) {
		if canon, err := canonical(trimmed); err == nil && filepath.IsAbs(canon) {
			return canon, true
		}
	}
	return "", false
}

func cleanOrCanonical(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if c, err := canonical(trimmed); err == nil {
		return c
	}
	return filepath.Clean(trimmed)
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
	if ca == cb {
		return true
	}
	return sameFileOrPath(ca, cb) && sameFileOrPath(filepath.Dir(ca), filepath.Dir(cb)) && strings.EqualFold(filepath.Base(ca), filepath.Base(cb))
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
func pathStrictlyInsideDirSameFS(path, dir string) bool {
	return !sameFileOrPath(path, dir) && pathWithinDirSameFS(dir, path)
}
func pathStrictlyInsideAnySameFS(path string, dirs []string) bool {
	return slices.ContainsFunc(dirs, func(dir string) bool { return pathStrictlyInsideDirSameFS(path, dir) })
}

func strictlyInsideAnyRoot(canonPath string, roots []string) (string, bool) {
	if canonPath == "" || !filepath.IsAbs(canonPath) {
		return "", false
	}
	for _, root := range roots {
		if strings.TrimSpace(root) != "" {
			if canonRoot, err := canonical(root); err == nil && filepath.IsAbs(canonRoot) && canonPath != canonRoot && withinCanonicalDir(canonRoot, canonPath) {
				return canonRoot, true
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
	if err != nil {
		return true
	}
	return canonTarget == canonResults || withinCanonicalDir(canonResults, canonTarget) || withinCanonicalDir(canonTarget, canonResults)
}

func isSealedEvidenceMarker(name string) bool {
	return name == "manifest.json" || name == "events.jsonl" || name == "events.jsonl.gz" || name == "studio.json" || name == "run-result.json"
}

func verifyAssetTreeSafe(target string, isDir bool) error {
	return verifyAssetTreeSafeOpts(target, isDir, nil, false, false)
}

func verifyAssetTreeSafeOpts(target string, isDir bool, resultsRoot *string, allowVenvPython, allowBenchSamples bool) error {
	if !isDir {
		if isSealedEvidenceMarker(filepath.Base(target)) {
			return errUnsafeAssetTree
		}
		return nil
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
			if allowVenvPython {
				parent := filepath.Dir(p)
				inVenvBin := slices.ContainsFunc([]string{filepath.Join(canonTarget, ".venv"), filepath.Join(canonTarget, "terminal", ".venv")}, func(vd string) bool {
					return isNonSymlinkDir(vd) && isRegularNonSymlink(filepath.Join(vd, "pyvenv.cfg")) && (parent == filepath.Join(vd, "bin") || parent == filepath.Join(vd, "Scripts"))
				})
				if inVenvBin && polystrataVenvPythonName.MatchString(filepath.Base(p)) {
					if resolved, err := filepath.EvalSymlinks(p); err == nil && !isSealedEvidenceMarker(filepath.Base(resolved)) && !overlapsResultsRoot(resolved, resultsRoot) && polystrataPythonTargetName.MatchString(filepath.Base(resolved)) {
						return nil
					} else if errors.Is(err, os.ErrNotExist) {
						if rawT, rerr := os.Readlink(p); rerr == nil && polystrataPythonTargetName.MatchString(filepath.Base(rawT)) {
							return nil
						}
					}
				}
			}
			resolved, linkErr := filepath.EvalSymlinks(p)
			if linkErr != nil || !withinCanonicalDir(canonTarget, resolved) || isSealedEvidenceMarker(filepath.Base(resolved)) || overlapsResultsRoot(resolved, resultsRoot) {
				return errUnsafeAssetTree
			}
		}
		return nil
	})
}

func statNonSymlinkCanonical(path string) (os.FileInfo, string, *ApiError) {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, "", Err("not_found")
		}
		return nil, "", errAssetNotDeletable()
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, "", errAssetNotDeletable()
	}
	canon, err := canonical(path)
	if err != nil {
		return nil, "", errAssetNotDeletable()
	}
	return info, canon, nil
}

// --- Roots & Read-Only Scope ---

func readOnlyModelRoots(paths *BoundPaths) []string {
	if paths == nil {
		return nil
	}
	return paths.ReadOnlyModels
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
	roots, seen, roRoots := []string{}, map[string]bool{}, readOnlyModelRoots(paths)
	add := func(raw string, checkRO bool) {
		if t := strings.TrimSpace(raw); t != "" && !strings.ContainsRune(t, 0) {
			clean := filepath.Clean(t)
			key := cleanOrCanonical(clean)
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
	for _, extra := range u.ExtraModelsRoots {
		add(extra, !includeReadOnly)
	}
	if includeReadOnly {
		for _, ro := range roRoots {
			add(ro, false)
		}
	}
	return roots
}

func activeModelRoots(u UserSettings, paths *BoundPaths) []string {
	return collectModelRoots(u, paths, true)
}
func deletableModelRoots(u UserSettings, paths *BoundPaths) []string {
	return collectModelRoots(u, paths, false)
}

func isPathInReadOnlyRoots(rawPath, canonPath string, roots []string) bool {
	return len(roots) > 0 && slices.ContainsFunc([]string{canonPath, cleanOrCanonical(rawPath)}, func(c string) bool {
		_, ok := strictlyInsideAnyRoot(c, roots)
		return c != "" && ok
	})
}
func isReadOnlyModelPath(raw, canon string, paths *BoundPaths) bool {
	return isPathInReadOnlyRoots(raw, canon, readOnlyModelRoots(paths))
}
func isReadOnlyEnginePath(raw, canon string, paths *BoundPaths) bool {
	return isPathInReadOnlyRoots(raw, canon, readOnlyEngineRoots(paths))
}

func isPathDeletableUnderRoots(rawPath, canonPath string, roots []string, resultsRoot *string) bool {
	if isSymlinkPath(rawPath) || isSymlinkPath(canonPath) {
		return false
	}
	_, ok := strictlyInsideAnyRoot(canonPath, roots)
	return ok && !overlapsResultsRoot(canonPath, resultsRoot)
}

func polystrataScanDataDirs(u UserSettings, paths *BoundPaths, wsEnginesRoot string) []string {
	out := defaultManagedPolystrataDataDirs(u, paths, wsEnginesRoot)
	tryAdd := func(base, sub string) {
		if strings.TrimSpace(base) != "" {
			if canon, ok := canonicalNonSymlinkDir(filepath.Join(base, sub)); ok {
				appendUniqueSamePath(&out, canon)
			}
		}
	}
	for _, r := range readOnlyModelRoots(paths) {
		tryAdd(r, "polystrata")
		tryAdd(r, "PolyStrata")
	}
	for _, r := range readOnlyEngineRoots(paths) {
		tryAdd(r, "PolyStrata-data")
		tryAdd(r, "polystrata-data")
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

func SuggestLocalModelDirs(existing []string) []SuggestedModelDir {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return nil
	}
	seen := map[string]bool{}
	for _, raw := range existing {
		if t := strings.TrimSpace(raw); t != "" {
			seen[filepath.Clean(t)], seen[cleanOrCanonical(t)] = true, true
		}
	}
	out := []SuggestedModelDir{}
	for _, c := range []SuggestedModelDir{
		{"oMLX", filepath.Join(home, ".omlx", "models")},
		{"Hugging Face", filepath.Join(home, ".cache", "huggingface", "hub")},
		{"Ollama", filepath.Join(home, ".ollama", "models")},
		{"~/models", filepath.Join(home, "models")},
	} {
		if canon, ok := canonicalNonSymlinkDir(c.Path); ok && !seen[canon] {
			seen[canon], out = true, append(out, SuggestedModelDir{Label: c.Label, Path: canon})
		}
	}
	return out
}

// --- Symlinks, Split GGUF & Companion Models ---

type modelSymlinkRef struct{ linkPath, targetPath string }

func parseSplitGGUF(name string) (prefix string, index, total int, ext string, ok bool) {
	m := splitGGUFPattern.FindStringSubmatch(name)
	if m == nil {
		return "", 0, 0, "", false
	}
	idx, e1 := strconv.Atoi(m[2])
	tot, e2 := strconv.Atoi(m[3])
	if e1 != nil || e2 != nil || tot < 2 || tot > 256 || idx < 1 || idx > tot {
		return "", 0, 0, "", false
	}
	return m[1], idx, tot, m[4], true
}

func expandSplitGGUFShardsFollowSymlinks(modelPath string, modelRoots []string) []assetFileSize {
	prefix, _, total, ext, ok := parseSplitGGUF(filepath.Base(modelPath))
	if !ok {
		return nil
	}
	dir := filepath.Dir(modelPath)
	allowedRoots, shards := platforms.AllowedModelFileRoots(dir, modelRoots), make([]assetFileSize, 0, total)
	for i := 1; i <= total; i++ {
		sp := filepath.Join(dir, fmt.Sprintf("%s-%05d-of-%05d%s", prefix, i, total, ext))
		linfo, err := os.Lstat(sp)
		if err != nil {
			continue
		}
		if linfo.Mode().IsRegular() {
			shards = append(shards, assetFileSize{path: cleanOrCanonical(sp), size: linfo.Size()})
		} else if linfo.Mode()&os.ModeSymlink != 0 {
			if target, err := canonical(sp); err == nil && slices.ContainsFunc(allowedRoots, func(r string) bool { return pathWithinDirSameFS(r, target) }) {
				if info, err := os.Stat(target); err == nil && info.Mode().IsRegular() {
					shards = append(shards, assetFileSize{path: target, size: info.Size()})
				}
			}
		}
	}
	return shards
}

func collectModelSymlinkRefs(modelRoots []string) []modelSymlinkRef {
	var refs []modelSymlinkRef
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
		for pending := []qItem{{canonRoot, 0}}; len(pending) > 0; {
			cur := pending[0]
			pending = pending[1:]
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
		if sameFileOrPath(ref.linkPath, canonTarget) || (targetIsDir && pathWithinDirSameFS(canonTarget, ref.linkPath)) {
			return false
		}
		return sameFileOrPath(ref.targetPath, canonAsset) || sameFileOrPath(ref.targetPath, canonTarget) || (targetIsDir && pathWithinDirSameFS(canonTarget, ref.targetPath))
	})
}

func addNonStrataProtectedRefs(prot *protectedPolystrataRefs, models []ModelAsset, modelRoots, dataDirs []string) {
	seenFiles, seenDirs := make(map[string]bool, len(prot.files)), make(map[string]bool, len(prot.dirs))
	for _, f := range prot.files {
		seenFiles[f] = true
	}
	for _, d := range prot.dirs {
		seenDirs[d] = true
	}
	recFile := func(p string) {
		if p != "" && !seenFiles[p] {
			seenFiles[p], prot.files = true, append(prot.files, p)
			if info, err := os.Lstat(p); err == nil {
				prot.fileInfos = append(prot.fileInfos, info)
			}
		}
	}
	shardRoots := uniqueCleanPaths(append(slices.Clone(modelRoots), dataDirs...))
	for _, m := range models {
		if m.Format == "strata_pack" || strings.TrimSpace(m.Path) == "" {
			continue
		}
		cp := cleanOrCanonical(m.Path)
		if m.Format == "gguf" {
			recFile(cp)
			for _, sh := range expandSplitGGUFShardsFollowSymlinks(m.Path, shardRoots) {
				recFile(sh.path)
			}
		} else if info, err := os.Lstat(cp); err == nil && info.IsDir() {
			if !seenDirs[cp] {
				seenDirs[cp], prot.dirs = true, append(prot.dirs, cp)
			}
		} else {
			recFile(cp)
		}
	}
}

// --- Storage Metrics & Fingerprints ---

func reclaimableDiskBytes(dirs, files []string) int64 {
	var uniqueDirs []string
	for _, d := range dirs {
		if strings.TrimSpace(d) != "" && !slices.ContainsFunc(uniqueDirs, func(prev string) bool { return touchesSameOrWithin(prev, d) }) {
			uniqueDirs = append(slices.DeleteFunc(uniqueDirs, func(prev string) bool { return pathWithinDirSameFS(d, prev) }), d)
		}
	}
	counter := newInodeByteCounter()
	for _, d := range uniqueDirs {
		_ = filepath.WalkDir(d, func(p string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil || entry == nil || entry.Type()&os.ModeSymlink != 0 {
				if entry != nil && entry.Type()&os.ModeSymlink != 0 && entry.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if entry.Type().IsRegular() {
				if info, err := entry.Info(); err == nil {
					counter.add(p, info)
				}
			}
			return nil
		})
	}
	var seenFiles []string
	for _, f := range files {
		if strings.TrimSpace(f) != "" && !slices.ContainsFunc(uniqueDirs, func(d string) bool { return pathWithinDirSameFS(d, f) }) && !containsSameDirEntry(seenFiles, f) {
			seenFiles = append(seenFiles, f)
			if info, err := os.Lstat(f); err == nil {
				counter.add(f, info)
			}
		}
	}
	return counter.total()
}

func sha256HexString(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func fileStatToken(path string) string {
	info, err := os.Lstat(path)
	if err != nil {
		return "missing"
	}
	return fmt.Sprintf("%t|%d|%d", info.Mode()&os.ModeSymlink != 0, info.Size(), info.ModTime().UnixNano())
}

func standardAssetDeleteSummary(kind, canonTarget string) (string, *int64) {
	info, err := os.Lstat(canonTarget)
	if err != nil {
		return "", nil
	}
	var sig string
	var sizePtr *int64
	if info.IsDir() {
		reclaimable, manifestHash, _ := inspectDirTree(canonTarget)
		sig, sizePtr = fmt.Sprintf("%d|%s", reclaimable, manifestHash), ptr(reclaimable)
	} else {
		reclaimable := reclaimableDiskBytes(nil, []string{canonTarget})
		sig = fmt.Sprintf("%d|%d|%d", reclaimable, info.Size(), info.ModTime().UnixNano())
		if info.Mode().IsRegular() {
			sizePtr = ptr(reclaimable)
		}
	}
	return sha256HexString(fmt.Sprintf("%s|%s|%t|%s", kind, canonTarget, info.IsDir(), sig)), sizePtr
}

func standardAssetDeleteFingerprint(kind, canonTarget string) string {
	fp, _ := standardAssetDeleteSummary(kind, canonTarget)
	return fp
}

func polystrataEngineDeleteSummary(installDir, canonInstPath string) (string, int64) {
	reclaimable, manifestHash, _ := inspectDirTree(installDir)
	info, err := os.Lstat(canonInstPath)
	if err != nil {
		return "", reclaimable
	}
	return sha256HexString(fmt.Sprintf("%s|%s|%d|%d|%s", installDir, canonInstPath, reclaimable, info.ModTime().UnixNano(), manifestHash)), reclaimable
}

func polystrataModelDeleteFingerprint(plan polystrataModelDeletePlan) string {
	dirEntries, fileEntries := slices.Clone(plan.dirs), slices.Clone(plan.files)
	slices.Sort(dirEntries)
	for i, d := range dirEntries {
		_, h, _ := inspectDirTree(d)
		dirEntries[i] = d + ":" + h
	}
	slices.Sort(fileEntries)
	for i, f := range fileEntries {
		fileEntries[i] = f + ":" + fileStatToken(f)
	}
	return sha256HexString(fmt.Sprintf("%s:%s|%d|%s|%s|%t|%t",
		plan.configPath, fileStatToken(plan.configPath), plan.reclaimableBytes,
		strings.Join(dirEntries, ","), strings.Join(fileEntries, ","), plan.preservedShared, plan.preservedExternal))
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
			continue
		}
		if e.path != "" && e.model.Format == "gguf" {
			if shards := expandSplitGGUFShardsFollowSymlinks(e.path, modelRoots); len(shards) > 0 {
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
	for _, e := range models {
		if e.model.Format != "strata_pack" {
			continue
		}
		if len(e.assetFiles) == 0 && e.model.SizeBytes != nil && *e.model.SizeBytes > 0 {
			total += *e.model.SizeBytes
		}
		for _, f := range e.assetFiles {
			addFile(f.path, f.size)
		}
	}
	if total == 0 && scanned != nil && scanned.TotalModelBytes != nil {
		total = *scanned.TotalModelBytes
	}
	primary := derivedModelsRoot(u, paths)
	roots := modelRoots
	if primary != nil && strings.TrimSpace(*primary) != "" {
		roots = append([]string{*primary}, modelRoots...)
	}
	for _, root := range roots {
		if free := DiskFreeBytesForPath(root); free != nil {
			return total, free
		}
	}
	if scanned != nil {
		primaryCanon := ""
		if primary != nil {
			primaryCanon, _ = canonical(*primary)
		}
		var fallback *int64
		for _, r := range scanned.Roots {
			if r.Kind != "models" || r.DiskFreeBytes == nil {
				continue
			}
			if primaryCanon != "" {
				if c, err := canonical(r.Path); err == nil && c == primaryCanon {
					return total, ptr(*r.DiskFreeBytes)
				}
			}
			if fallback == nil {
				fallback = ptr(*r.DiskFreeBytes)
			}
		}
		return total, fallback
	}
	return total, nil
}

// --- Reveal, Inspect & Delete Managed Assets ---

func errAssetNotDeletable() *ApiError {
	return &ApiError{Code: "asset_not_deletable", Message: l10n.TR("core.asset.err.not_deletable"), Limitations: []string{}}
}
func deleteTargetChangedError() *ApiError {
	err := Conflict("delete_target_changed")
	err.Message = l10n.TR("core.asset.err.delete_target_changed")
	return err
}
func workspaceBusyError() *ApiError {
	err := Conflict("workspace_busy")
	err.Message = l10n.TR("core.asset.err.workspace_busy")
	return err
}

func (s *Service) assetWorkspaceBusyLocked() bool {
	return s.orphan != nil || len(s.orphanedServices) > 0 || len(s.preparingServices) > 0 ||
		s.deletingAssets > 0 || s.activeSweep != "" || s.runsActiveLocked() || s.hasActiveServicesLocked() ||
		slices.ContainsFunc(s.downloads, func(d *downloadEntry) bool { return d.Task.State == "downloading" })
}

func (s *Service) findAssetRawPath(kind, name, canonPath string) string {
	data := s.registry()
	entries := data.models
	if kind == "engine" {
		entries = data.engines
	}
	for _, e := range entries {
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
	if OpenPathInOS(pickStr(info.IsDir(), assetPath, filepath.Dir(assetPath))) != nil {
		return Err("internal_error")
	}
	return nil
}

func resolveEngineDeleteTarget(canonAsset, wsEnginesCanon, name string, engines []EngineAsset) string {
	rel, err := filepath.Rel(wsEnginesCanon, canonAsset)
	if err != nil {
		return canonAsset
	}
	parts := strings.Split(rel, string(filepath.Separator))
	if len(parts) < 2 {
		return canonAsset
	}
	topChild := filepath.Join(wsEnginesCanon, parts[0])
	if len(parts) == 2 || (len(parts) == 3 && parts[1] == "bin") {
		return topChild
	}
	if !slices.ContainsFunc(engines, func(o EngineAsset) bool {
		if o.Name == name || o.Path == "" {
			return false
		}
		oc, err := canonical(o.Path)
		return err == nil && withinCanonicalDir(topChild, oc)
	}) {
		return topChild
	}
	parent := filepath.Dir(canonAsset)
	if filepath.Base(parent) == "bin" && filepath.Dir(parent) != wsEnginesCanon {
		return filepath.Dir(parent)
	}
	if parent != wsEnginesCanon {
		return parent
	}
	return canonAsset
}

func resolveStandardModelDeleteTarget(canonAsset, matchedRoot string, assetIsDir bool, protectedDataDirs []string) string {
	if assetIsDir || !strings.HasSuffix(strings.ToLower(canonAsset), ".gguf") {
		return canonAsset
	}
	parent := filepath.Dir(canonAsset)
	if parent == matchedRoot || filepath.Dir(parent) != matchedRoot || isSymlinkPath(parent) ||
		isProtectedPolystrataContainer(parent, protectedDataDirs) ||
		slices.ContainsFunc(protectedDataDirs, func(dd string) bool { return touchesSameOrWithin(parent, dd) }) {
		return canonAsset
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		return canonAsset
	}
	ggufName := filepath.Base(canonAsset)
	for _, entry := range entries {
		n := entry.Name()
		if entry.Type()&os.ModeSymlink != 0 || entry.IsDir() || (n != ggufName && n != "source.json" && !strings.HasSuffix(n, ".part")) {
			return canonAsset
		}
	}
	return parent
}

func isStandardModelProtectedByPolystrata(canonAsset, canonTarget string, targetIsDir bool, protectedDataDirs []string, prot protectedPolystrataRefs) bool {
	if isProtectedPolystrataContainer(canonAsset, protectedDataDirs) || isProtectedPolystrataContainer(canonTarget, protectedDataDirs) {
		return true
	}
	return slices.ContainsFunc(protectedDataDirs, func(dd string) bool {
		return sameFileOrPath(canonAsset, dd) || sameFileOrPath(canonTarget, dd) || (targetIsDir && pathWithinDirSameFS(canonTarget, dd))
	}) || prot.touchesFile(canonAsset) || prot.touchesFile(canonTarget) || (targetIsDir && prot.touchesDir(canonTarget))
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
	protected := isStandardModelProtectedByPolystrata(modelPath, target, targetIsDir, protectedDataDirs, prot) ||
		isTargetReferencedByOtherModelSymlink(modelPath, target, targetIsDir, symlinkRefs) ||
		(targetExists && verifyAssetTreeSafe(target, targetIsDir) != nil)
	return target, protected
}

type splitGGUFDeletePlan struct {
	primaryPath                               string
	regularFiles, symlinkShards, cleanupFiles []string
	removeParentDir                           string
	reclaimableBytes                          int64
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
	matchedRoot, _ := strictlyInsideAnyRoot(canonTarget, deletableModelRoots(u, paths))
	protectedDataDirs := protectedPolystrataDataDirs(u, paths, wsEngines)
	prot, symlinkRefs := collectOtherPolystrataProtectedRefs(u, paths, wsEngines, ""), collectModelSymlinkRefs(activeModelRoots(u, paths))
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
			if !overlapsResultsRoot(sib, resultsRoot) {
				plan.symlinkShards = append(plan.symlinkShards, filepath.Clean(sib))
			}
		} else if sinfo.Mode().IsRegular() {
			if cs := cleanOrCanonical(sib); !isSealedEvidenceMarker(filepath.Base(cs)) && !overlapsResultsRoot(cs, resultsRoot) &&
				!isStandardModelProtectedByPolystrata(cs, cs, false, protectedDataDirs, prot) &&
				!isTargetReferencedByOtherModelSymlink(cs, cs, false, symlinkRefs) {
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
	if matchedRoot != "" && parent != matchedRoot && filepath.Dir(parent) == matchedRoot && !isSymlinkPath(parent) &&
		!overlapsResultsRoot(parent, resultsRoot) && !isProtectedPolystrataContainer(parent, protectedDataDirs) &&
		!slices.ContainsFunc(protectedDataDirs, func(dd string) bool { return touchesSameOrWithin(parent, dd) }) &&
		!prot.touchesDir(parent) && !isTargetReferencedByOtherModelSymlink(parent, parent, true, symlinkRefs) {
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

func splitGGUFDeleteFingerprint(plan splitGGUFDeletePlan) string {
	tokens := func(paths []string) string {
		sorted := slices.Clone(paths)
		slices.Sort(sorted)
		for i, p := range sorted {
			sorted[i] = p + ":" + fileStatToken(p)
		}
		return strings.Join(sorted, ",")
	}
	return sha256HexString(fmt.Sprintf("model|%s|%d|%s|%s|%s|%s",
		plan.primaryPath, plan.reclaimableBytes, tokens(plan.regularFiles), tokens(plan.symlinkShards), tokens(plan.cleanupFiles), plan.removeParentDir))
}

func (s *Service) InspectDeleteAsset(kind, name string) (AssetDeleteInfo, *ApiError) {
	if (kind != "model" && kind != "engine") || strings.TrimSpace(name) == "" {
		return AssetDeleteInfo{}, Err("invalid_request")
	}
	s.mu.Lock()
	u, paths := clone(s.settings), s.paths
	s.mu.Unlock()
	reg, wsEngines := s.Registry(), workspaceEnginesRoot(u, paths)
	if kind == "engine" {
		idx := slices.IndexFunc(reg.Engines, func(e EngineAsset) bool { return e.Name == name })
		if idx < 0 {
			return AssetDeleteInfo{}, Err("not_found")
		}
		eng := reg.Engines[idx]
		if !eng.Deletable {
			return AssetDeleteInfo{}, errAssetNotDeletable()
		}
		if eng.Kind == "local_installation" {
			switch {
			case eng.InstallMode == ManagedStrataInstallMode:
				return s.inspectManagedDirEngineDelete(u, paths, eng, managedStrataScope, managedStrataInstallDirResolver)
			case eng.InstallMode == managedEngineVenvInstallMode || (eng.InstallMode == "binary" && eng.Family == "ninfer"):
				return s.inspectManagedDirEngineDelete(u, paths, eng, managedVenvScope, managedVenvInstallDirResolver)
			case eng.Family == "polystrata":
				installDir, verifyErr := s.verifyPolystrataEngineDeleteTarget(u, paths, s.findAssetRawPath("engine", name, eng.Path), eng.Path)
				if verifyErr != nil {
					return AssetDeleteInfo{}, verifyErr
				}
				fp, reclaimable := polystrataEngineDeleteSummary(installDir, eng.Path)
				_, dd := readInstallationDirs(eng.Path)
				dd = cmp.Or(dd, existingPolystrataDataDir(installDir))
				keepsData := false
				if cdd, err := canonical(dd); dd != "" && err == nil && !pathWithinDirSameFS(installDir, cdd) {
					keepsData = slices.ContainsFunc(defaultManagedPolystrataDataDirs(u, paths, wsEngines), func(mdd string) bool {
						return sameFileOrPath(cdd, mdd) && reclaimableDiskBytes([]string{cdd}, nil) > 0
					})
				}
				return AssetDeleteInfo{Kind: "engine", Name: name, TargetPath: installDir, Fingerprint: fp, ReclaimableBytes: ptr(reclaimable), Scope: "polystrata_engine", KeepsModelData: keepsData}, nil
			}
		}
		target := eng.Path
		if canonWS, err := canonical(wsEngines); wsEngines != "" && err == nil {
			target = resolveEngineDeleteTarget(eng.Path, canonWS, name, reg.Engines)
		}
		fp, sizePtr := standardAssetDeleteSummary("engine", target)
		return AssetDeleteInfo{Kind: "engine", Name: name, TargetPath: target, Fingerprint: fp, ReclaimableBytes: sizePtr, Scope: "standard"}, nil
	}
	idx := slices.IndexFunc(reg.Models, func(m ModelAsset) bool { return m.Name == name })
	if idx < 0 {
		return AssetDeleteInfo{}, Err("not_found")
	}
	m := reg.Models[idx]
	if !m.Deletable {
		return AssetDeleteInfo{}, errAssetNotDeletable()
	}
	if m.Format == "strata_pack" {
		plan, err := planPolystrataModelDelete(u, paths, wsEngines, polystrataModelDeleteInput{rawCfgPath: s.findAssetRawPath("model", name, m.Path), canonCfgPath: m.Path, models: reg.Models})
		if err != nil {
			return AssetDeleteInfo{}, err
		}
		return AssetDeleteInfo{
			Kind: "model", Name: name, TargetPath: plan.configPath, Fingerprint: polystrataModelDeleteFingerprint(plan), ReclaimableBytes: ptr(plan.reclaimableBytes),
			Scope: pickStr(len(plan.files) > 0 || len(plan.dirs) > 0, "polystrata_model", "polystrata_model_config_only"), PreservedShared: plan.preservedShared, PreservedExternal: plan.preservedExternal,
		}, nil
	}
	target, protected := resolveModelDeleteTargetProtected(m.Path, m.Format, deletableModelRoots(u, paths),
		protectedPolystrataDataDirs(u, paths, wsEngines), collectOtherPolystrataProtectedRefs(u, paths, wsEngines, ""), collectModelSymlinkRefs(activeModelRoots(u, paths)))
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
		var assetPath string
		if kind == "engine" {
			idx := slices.IndexFunc(reg.Engines, func(e EngineAsset) bool { return e.Name == name })
			if idx < 0 {
				return Err("not_found")
			}
			eng := reg.Engines[idx]
			if !eng.Deletable {
				return errAssetNotDeletable()
			}
			if eng.Kind == "local_installation" {
				delegate = func() *ApiError {
					return s.deleteManagedLocalInstallationEngine(name, eng, expectedTargetPath, expectedFingerprint)
				}
				return nil
			}
			assetPath = eng.Path
		} else {
			idx := slices.IndexFunc(reg.Models, func(m ModelAsset) bool { return m.Name == name })
			if idx < 0 {
				return Err("not_found")
			}
			mod := reg.Models[idx]
			if !mod.Deletable {
				return errAssetNotDeletable()
			}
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
			if isReadOnlyModelPath(assetPath, canonAsset, paths) {
				return errAssetNotDeletable()
			}
			allowedRoots, protectedDataDirs, prot = deletableModelRoots(u, paths), protectedPolystrataDataDirs(u, paths, wsEngines), collectOtherPolystrataProtectedRefs(u, paths, wsEngines, "")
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
		deleteTarget := resolveEngineDeleteTarget(canonAsset, matchedRoot, name, reg.Engines)
		if kind == "model" {
			deleteTarget = resolveStandardModelDeleteTarget(canonAsset, matchedRoot, assetInfo.IsDir(), protectedDataDirs)
		}
		targetInfo, cDel, statErr := statNonSymlinkCanonical(deleteTarget)
		if statErr != nil {
			return statErr
		}
		canonDelete = cDel
		if _, ok := strictlyInsideAnyRoot(canonDelete, allowedRoots); !ok ||
			overlapsResultsRoot(canonDelete, derivedResultsRoot(u, paths)) ||
			verifyAssetTreeSafe(canonDelete, targetInfo.IsDir()) != nil ||
			(kind == "model" && (isStandardModelProtectedByPolystrata(canonAsset, canonDelete, targetInfo.IsDir(), protectedDataDirs, prot) ||
				isTargetReferencedByOtherModelSymlink(canonAsset, canonDelete, targetInfo.IsDir(), collectModelSymlinkRefs(activeModelRoots(u, paths))))) {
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
				removed := []string{plan.primaryPath}
				var firstErr error
				for _, list := range [][]string{plan.regularFiles, plan.symlinkShards, plan.cleanupFiles} {
					for _, p := range list {
						if sameDirectoryEntry(p, plan.primaryPath) {
							continue
						}
						if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
							firstErr = cmp.Or(firstErr, err)
						} else {
							removed = append(removed, p)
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
				if firstErr != nil {
					refresh = len(removed) > 0
					return Err(pickStr(os.IsNotExist(firstErr), "not_found", "internal_error"))
				}
				refresh = true
				return nil
			}
		}
		if expectedTargetPath != "" && (!sameFileOrPath(canonDelete, expectedTargetPath) || (expectedFingerprint != "" && standardAssetDeleteFingerprint(kind, canonDelete) != expectedFingerprint)) {
			return deleteTargetChangedError()
		}
		rmErr := pick(targetInfo.IsDir(), os.RemoveAll, os.Remove)(canonDelete)
		if rmErr != nil {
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
