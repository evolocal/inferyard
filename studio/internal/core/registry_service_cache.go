package core

import (
	"hash"
	"hash/fnv"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"
	"unsafe"

	"inferyard/studio/internal/l10n"
)

const registryCacheTTL = 2 * time.Second

type registryWatchedPath struct {
	path      string
	exists    bool
	isDir     bool
	mode      fs.FileMode
	size      int64
	modTimeNs int64
}

type registryInputKey struct {
	settingsHash  uint64
	assetsHash    uint64
	deviceHash    uint64
	downloadsHash uint64
	checksHash    uint64
	manifestGen   uint64
	rootsFnPtr    uintptr
	sourceLabels  string
}

type cachedRegistryEntry struct {
	key     registryInputKey
	watched []registryWatchedPath
	builtAt time.Time
	result  Registry
	data    registryData
}

func fnvWriteStr(h hash.Hash64, s string) {
	_, _ = h.Write([]byte(s))
	_, _ = h.Write([]byte{0})
}

func fnvWriteU64(h hash.Hash64, v uint64) {
	var buf [8]byte
	for i := range 8 {
		buf[i] = byte(v >> (i * 8))
	}
	_, _ = h.Write(buf[:])
}

func fnvWriteBool(h hash.Hash64, b bool) {
	if b {
		_, _ = h.Write([]byte{1})
	} else {
		_, _ = h.Write([]byte{0})
	}
}

func fnvWriteOptStr(h hash.Hash64, p *string) {
	if p == nil {
		_, _ = h.Write([]byte{0})
		return
	}
	_, _ = h.Write([]byte{1})
	fnvWriteStr(h, *p)
}

func fnvWriteAPIError(h hash.Hash64, e *ApiError) {
	if e == nil {
		_, _ = h.Write([]byte{0})
		return
	}
	_, _ = h.Write([]byte{1})
	fnvWriteStr(h, e.Code)
	fnvWriteStr(h, e.Message)
	fnvWriteU64(h, uint64(len(e.Limitations)))
	for _, lim := range e.Limitations {
		fnvWriteStr(h, lim)
	}
}

func hashRegistrySettings(u UserSettings) uint64 {
	h := fnv.New64a()
	fnvWriteOptStr(h, u.WorkspaceRoot)
	fnvWriteU64(h, uint64(len(u.ExtraModelsRoots)))
	for _, r := range u.ExtraModelsRoots {
		fnvWriteStr(h, r)
	}
	fnvWriteU64(h, uint64(len(u.EngineInstallations)))
	for _, inst := range u.EngineInstallations {
		fnvWriteStr(h, inst)
	}
	if len(u.DefaultEngines) > 0 {
		keys := make([]string, 0, len(u.DefaultEngines))
		for k := range u.DefaultEngines {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		fnvWriteU64(h, uint64(len(keys)))
		for _, k := range keys {
			fnvWriteStr(h, k)
			fnvWriteStr(h, u.DefaultEngines[k])
		}
	}
	fnvWriteStr(h, u.Language)
	return h.Sum64()
}

func (s *Service) currentRegistryInputKey() registryInputKey {
	rootsFn := s.getRegistryRoots()
	var rootsFnPtr uintptr
	if rootsFn != nil {
		rootsFnPtr = reflect.ValueOf(rootsFn).Pointer()
	}

	s.mu.Lock()
	settingsHash := hashRegistrySettings(s.settings)

	ah := fnv.New64a()
	fnvWriteU64(ah, s.assetsGen)
	fnvWriteBool(ah, s.assets.AssetsRefreshing)
	fnvWriteOptStr(ah, s.assets.CapturedAt)
	fnvWriteAPIError(ah, s.assets.AssetsError)
	fnvWriteU64(ah, uint64(len(s.assets.Snapshot)))
	if s.assets.Parsed != nil {
		fnvWriteU64(ah, uint64(uintptr(unsafe.Pointer(s.assets.Parsed))))
	} else {
		_, _ = ah.Write(s.assets.Snapshot)
	}
	assetsHash := ah.Sum64()

	dh := fnv.New64a()
	fnvWriteU64(dh, s.deviceGeneration)
	fnvWriteBool(dh, s.device.Refreshing)
	fnvWriteOptStr(dh, s.device.CapturedAt)
	fnvWriteAPIError(dh, s.device.LastError)
	fnvWriteU64(dh, uint64(len(s.device.Snapshot)))
	if s.assets.Parsed == nil && len(s.assets.Snapshot) == 0 {
		_, _ = dh.Write(s.device.Snapshot)
	}
	deviceHash := dh.Sum64()

	dlh := fnv.New64a()
	fnvWriteU64(dlh, uint64(len(s.downloads)))
	for _, d := range s.downloads {
		t := d.Task
		fnvWriteStr(dlh, t.TaskId)
		fnvWriteStr(dlh, t.Kind)
		fnvWriteStr(dlh, t.State)
		fnvWriteStr(dlh, t.OutDir)
		fnvWriteStr(dlh, t.OutName)
		fnvWriteOptStr(dlh, t.FileName)
		fnvWriteOptStr(dlh, t.EnginePath)
		fnvWriteOptStr(dlh, t.InstallationPath)
		fnvWriteOptStr(dlh, t.ModelConfigPath)
		fnvWriteStr(dlh, t.SourceUrl)
		fnvWriteOptStr(dlh, t.FinishedAt)
		fnvWriteStr(dlh, t.DisplayName)
	}
	downloadsHash := dlh.Sum64()
	s.mu.Unlock()

	ch := fnv.New64a()
	s.checkMu.Lock()
	fnvWriteU64(ch, s.checkGeneration)
	fnvWriteU64(ch, uint64(len(s.checks)))
	if len(s.checks) > 0 {
		keys := make([]string, 0, len(s.checks))
		for k := range s.checks {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			entry := s.checks[k]
			fnvWriteStr(ch, k)
			fnvWriteBool(ch, entry.verified)
			fnvWriteStr(ch, entry.result.State)
			fnvWriteStr(ch, entry.result.Version)
			fnvWriteStr(ch, entry.result.Release)
			fnvWriteStr(ch, entry.result.Mode)
		}
	}
	s.checkMu.Unlock()

	return registryInputKey{
		settingsHash:  settingsHash,
		assetsHash:    assetsHash,
		deviceHash:    deviceHash,
		downloadsHash: downloadsHash,
		checksHash:    ch.Sum64(),
		manifestGen:   manifestCacheGen.Load(),
		rootsFnPtr:    rootsFnPtr,
		sourceLabels:  l10n.TR("core.registry.source.workspace_engines_dir") + "|" + l10n.TR("core.registry.source.user_engines_dir"),
	}
}

func statWatchedPath(path string) registryWatchedPath {
	info, err := os.Lstat(path)
	if err != nil {
		return registryWatchedPath{path: path, exists: false}
	}
	return registryWatchedPath{
		path:      path,
		exists:    true,
		isDir:     info.IsDir(),
		mode:      info.Mode(),
		size:      info.Size(),
		modTimeNs: info.ModTime().UnixNano(),
	}
}

func watchedPathsUnchanged(watched []registryWatchedPath) bool {
	for _, w := range watched {
		if statWatchedPath(w.path) != w {
			return false
		}
	}
	return true
}

func collectRegistryWatchedPaths(s *Service, data registryData) []registryWatchedPath {
	seen := make(map[string]struct{}, 32)
	watched := make([]registryWatchedPath, 0, 32)
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		if _, ok := seen[clean]; ok {
			return
		}
		seen[clean] = struct{}{}
		watched = append(watched, statWatchedPath(clean))
	}

	rootsFor := s.getRegistryRoots()
	if rootsFor == nil {
		rootsFor = EngineRoots
	}
	engineRoots := rootsFor(str(data.settings.WorkspaceRoot))
	for _, root := range engineRoots {
		add(root)
		add(filepath.Join(root, enginesManifestFilename))
		if entries, err := os.ReadDir(root); err == nil {
			for _, ent := range entries {
				if ent.IsDir() {
					add(filepath.Join(root, ent.Name()))
				}
			}
		}
	}
	if data.wsEngines != "" {
		add(data.wsEngines)
		add(filepath.Join(data.wsEngines, enginesManifestFilename))
	}
	for _, p := range data.watchedEnginePaths {
		add(p)
	}
	for _, root := range readOnlyEngineRoots(s.paths) {
		add(root)
		add(filepath.Join(root, enginesManifestFilename))
	}
	for _, root := range data.modelRoots {
		add(root)
	}
	for _, dir := range polystrataScanDataDirs(data.settings, s.paths, data.wsEngines) {
		add(dir)
	}
	for _, inst := range data.settings.EngineInstallations {
		add(inst)
	}
	for _, e := range data.engines {
		add(e.path)
		add(e.installation)
		dir := filepath.Dir(e.path)
		add(dir)
		add(filepath.Join(dir, "runtime-receipt.json"))
		add(filepath.Join(dir, "engine-prepare.json"))
		add(filepath.Join(dir, ".inferyard-runtime.json"))
		add(filepath.Join(dir, managedEngineReceiptName))
		parent := filepath.Dir(dir)
		if parent != dir {
			add(filepath.Join(parent, "runtime-receipt.json"))
			add(filepath.Join(parent, "engine-prepare.json"))
			add(filepath.Join(parent, ".inferyard-runtime.json"))
			add(filepath.Join(parent, managedEngineReceiptName))
		}
		if venvRoot := venvRootFromEntry(e); venvRoot != "" {
			add(filepath.Join(venvRoot, "lib"))
			add(filepath.Join(venvRoot, "lib64"))
			for _, siteDir := range venvSitePackagesDirsCached(venvRoot) {
				add(siteDir)
			}
		}
	}
	for _, m := range data.models {
		dir := filepath.Dir(m.path)
		if m.model.Format == "directory" {
			dir = m.path
		}
		add(filepath.Join(dir, "source.json"))
	}
	return watched
}

func cloneInt64Ptr(p *int64) *int64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneAPIErrorFast(e *ApiError) *ApiError {
	if e == nil {
		return nil
	}
	cp := *e
	if e.Limitations != nil {
		cp.Limitations = append([]string(nil), e.Limitations...)
	}
	return &cp
}

func cloneRegistry(r Registry) Registry {
	out := r
	out.ModelError = cloneAPIErrorFast(r.ModelError)
	out.DiskFreeBytes = cloneInt64Ptr(r.DiskFreeBytes)
	if r.ModelRoots != nil {
		out.ModelRoots = append([]string(nil), r.ModelRoots...)
	}
	if r.Models != nil {
		out.Models = make([]ModelAsset, len(r.Models))
		for i, m := range r.Models {
			m.SizeBytes = cloneInt64Ptr(m.SizeBytes)
			m.ResidentBytes = cloneInt64Ptr(m.ResidentBytes)
			m.ContextLength = cloneInt64Ptr(m.ContextLength)
			m.BlockCount = cloneInt64Ptr(m.BlockCount)
			m.HeadCountKV = cloneInt64Ptr(m.HeadCountKV)
			m.HeadDim = cloneInt64Ptr(m.HeadDim)
			m.KVElementsPerToken = cloneInt64Ptr(m.KVElementsPerToken)
			m.FileType = cloneInt64Ptr(m.FileType)
			if m.CoveredPaths != nil {
				m.CoveredPaths = append([]string(nil), m.CoveredPaths...)
			}
			out.Models[i] = m
		}
	}
	if r.Engines != nil {
		out.Engines = make([]EngineAsset, len(r.Engines))
		copy(out.Engines, r.Engines)
	}
	return out
}

func (s *Service) evictRegistryCache() {
	s.caches.mu.Lock()
	s.caches.registry = nil
	s.caches.enginesSnap = nil
	s.caches.mu.Unlock()
}

func (s *Service) registryAndDataCached() (Registry, registryData) {
	key := s.currentRegistryInputKey()
	s.caches.mu.Lock()
	entry := s.caches.registry
	s.caches.mu.Unlock()

	if entry != nil && entry.key == key && time.Since(entry.builtAt) < registryCacheTTL && watchedPathsUnchanged(entry.watched) {
		return cloneRegistry(entry.result), entry.data
	}

	data := s.registry()
	res := s.buildRegistryFromData(data)
	watched := collectRegistryWatchedPaths(s, data)
	stored := &cachedRegistryEntry{
		key:     key,
		watched: watched,
		builtAt: time.Now(),
		result:  cloneRegistry(res),
		data:    data,
	}
	s.caches.mu.Lock()
	s.caches.registry = stored
	s.caches.mu.Unlock()
	return res, data
}

func (s *Service) registryCached() Registry {
	res, _ := s.registryAndDataCached()
	return res
}
