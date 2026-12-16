package core

import (
	"encoding/json"
	"inferyard/internal/engines"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

type cachedManifestDoc struct {
	exists bool
	size   int64
	modNS  int64
	doc    enginesManifestFile
}

type cachedInstallDecl struct {
	size  int64
	modNS int64
	decl  installationDecl
}

type sitePackagesIndex struct {
	versions     map[string]string
	hasVLLMMetal bool
	hasVLLM      bool
	hasTiktoken  bool
}

type sitePkgTrackedFile struct {
	path   string
	exists bool
	sig    fileStatSig
}

type cachedSitePackages struct {
	modNS        int64
	trackedFiles []sitePkgTrackedFile
	index        sitePackagesIndex
}

type cachedVenvSiteDirs struct {
	libModNS   int64
	lib64ModNS int64
	dirs       []string
}

type cachedManagedReceipt struct {
	manifestGen uint64
	manifestSig fileStatSig
	dirSig      fileStatSig
	legacyPaths []string
	legacySigs  []fileStatSig
	receipt     managedEngineReceipt
	ok          bool
}

var (
	manifestCacheMu  sync.RWMutex
	manifestCache    = map[string]cachedManifestDoc{}
	manifestCacheGen atomic.Uint64

	installDeclCacheMu sync.RWMutex
	installDeclCache   = map[string]cachedInstallDecl{}

	sitePkgCacheMu   sync.RWMutex
	sitePkgCache     = map[string]cachedSitePackages{}
	venvSiteDirCache = map[string]cachedVenvSiteDirs{}

	managedReceiptCacheMu sync.RWMutex
	managedReceiptCache   = map[string]cachedManagedReceipt{}
)

func evictManifestCache(manifestPath string) {
	clean := filepath.Clean(manifestPath)
	manifestCacheMu.Lock()
	_, existed := manifestCache[clean]
	if existed {
		delete(manifestCache, clean)
	}
	manifestCacheMu.Unlock()
	if existed {
		manifestCacheGen.Add(1)
	}
}

func storeManifestCache(manifestPath string, doc enginesManifestFile) {
	clean := filepath.Clean(manifestPath)
	info, err := os.Lstat(clean)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		evictManifestCache(clean)
		return
	}
	copied := enginesManifestFile{
		Definition: doc.Definition,
		UpdatedAt:  doc.UpdatedAt,
		Engines:    make(map[string]managedEngineReceipt, len(doc.Engines)),
	}
	for k, v := range doc.Engines {
		copied.Engines[k] = v
	}
	manifestCacheGen.Add(1)
	manifestCacheMu.Lock()
	if len(manifestCache) >= 128 {
		clear(manifestCache)
	}
	manifestCache[clean] = cachedManifestDoc{
		exists: true,
		size:   info.Size(),
		modNS:  info.ModTime().UnixNano(),
		doc:    copied,
	}
	manifestCacheMu.Unlock()
}

func readEngineManifestEntryCached(engineDir string) (managedEngineReceipt, bool) {
	manifestPath, key, ok := engineManifestPathAndKey(engineDir)
	if !ok {
		return managedEngineReceipt{}, false
	}
	clean := filepath.Clean(manifestPath)
	info, err := os.Lstat(clean)
	if err != nil {
		if os.IsNotExist(err) {
			evictManifestCache(clean)
		}
		return managedEngineReceipt{}, false
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > maxEngineManifestBytes {
		evictManifestCache(clean)
		return managedEngineReceipt{}, false
	}
	size, modNS := info.Size(), info.ModTime().UnixNano()
	manifestCacheMu.RLock()
	cached, hit := manifestCache[clean]
	if hit && cached.exists && cached.size == size && cached.modNS == modNS {
		entry, found := cached.doc.Engines[key]
		manifestCacheMu.RUnlock()
		return validateManifestReceiptEntry(entry, found)
	}
	manifestCacheMu.RUnlock()

	engineManifestMu.Lock()
	doc, exists, loadErr := loadEngineManifestLocked(clean)
	if exists && loadErr == nil {
		storeManifestCache(clean, doc)
	} else {
		evictManifestCache(clean)
	}
	engineManifestMu.Unlock()
	if !exists || loadErr != nil {
		return managedEngineReceipt{}, false
	}
	entry, found := doc.Engines[key]
	return validateManifestReceiptEntry(entry, found)
}

func validateManifestReceiptEntry(entry managedEngineReceipt, found bool) (managedEngineReceipt, bool) {
	if !found {
		return managedEngineReceipt{}, false
	}
	entry.SourceURL = sanitizeReceiptSourceURL(entry.SourceURL)
	if !isValidManagedReceipt(entry) {
		return managedEngineReceipt{}, false
	}
	return entry, true
}

func cloneInstallDecl(d installationDecl) installationDecl {
	if len(d.RuntimeRoots) > 0 {
		d.RuntimeRoots = slices.Clone(d.RuntimeRoots)
	}
	return d
}

func readInstallationDeclCached(path string) (installationDecl, bool) {
	clean := filepath.Clean(strings.TrimSpace(path))
	if clean == "" || clean == "." {
		return installationDecl{}, false
	}
	info, err := os.Lstat(clean)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxInstallationBytes {
		return installationDecl{}, false
	}
	size, modNS := info.Size(), info.ModTime().UnixNano()
	installDeclCacheMu.RLock()
	cached, hit := installDeclCache[clean]
	installDeclCacheMu.RUnlock()
	if hit && cached.size == size && cached.modNS == modNS {
		return cloneInstallDecl(cached.decl), true
	}
	raw, err := installationBytes(clean)
	if err != nil {
		return installationDecl{}, false
	}
	var decl installationDecl
	if json.Unmarshal(raw, &decl) != nil {
		return installationDecl{}, false
	}
	stored := cachedInstallDecl{size: size, modNS: modNS, decl: cloneInstallDecl(decl)}
	installDeclCacheMu.Lock()
	if len(installDeclCache) >= 512 {
		clear(installDeclCache)
	}
	installDeclCache[clean] = stored
	installDeclCacheMu.Unlock()
	return decl, true
}

func normalizeKnownDistPkg(name string) string {
	norm := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(name)), "-", "_")
	switch norm {
	case "mlx_lm", "mlx_vlm", "tiktoken", "vllm", "vllm_metal", "omlx":
		return norm
	default:
		return ""
	}
}

func trackedDistInfoPkg(dirName string) (string, string, bool) {
	lower := strings.ToLower(dirName)
	if !strings.HasSuffix(lower, ".dist-info") {
		return "", "", false
	}
	base := dirName[:len(dirName)-len(".dist-info")]
	idx := strings.LastIndexByte(base, '-')
	if idx <= 0 || idx >= len(base)-1 {
		return "", "", false
	}
	pkg := normalizeKnownDistPkg(base[:idx])
	if pkg == "" {
		return "", "", false
	}
	return pkg, strings.TrimSpace(base[idx+1:]), true
}

func sitePkgTrackedFilesValid(files []sitePkgTrackedFile) bool {
	for _, f := range files {
		sig, err := lstatSig(f.path)
		if (err == nil) != f.exists || (f.exists && sig != f.sig) {
			return false
		}
	}
	return true
}

func loadSitePackagesIndex(siteDir string) (sitePackagesIndex, bool) {
	clean := filepath.Clean(strings.TrimSpace(siteDir))
	if clean == "" || clean == "." {
		return sitePackagesIndex{}, false
	}
	info, err := os.Stat(clean)
	if err != nil || !info.IsDir() {
		return sitePackagesIndex{}, false
	}
	modNS := info.ModTime().UnixNano()
	sitePkgCacheMu.RLock()
	cached, hit := sitePkgCache[clean]
	sitePkgCacheMu.RUnlock()
	if hit && cached.modNS == modNS && sitePkgTrackedFilesValid(cached.trackedFiles) {
		return cached.index, true
	}
	entries, err := os.ReadDir(clean)
	if err != nil {
		return sitePackagesIndex{}, false
	}
	idx := sitePackagesIndex{versions: map[string]string{}}
	var tracked []sitePkgTrackedFile
	trackFile := func(p string) {
		sig, serr := lstatSig(p)
		tracked = append(tracked, sitePkgTrackedFile{path: p, exists: serr == nil, sig: sig})
	}
	for _, de := range entries {
		name := de.Name()
		lower := strings.ToLower(name)
		if !de.IsDir() {
			if lower == "tiktoken.py" {
				idx.hasTiktoken = true
				trackFile(filepath.Join(clean, name))
			}
			continue
		}
		switch lower {
		case "vllm_metal":
			idx.hasVLLMMetal, idx.hasVLLM = true, true
			continue
		case "vllm":
			idx.hasVLLM = true
			continue
		case "tiktoken":
			initPath := filepath.Join(clean, name, "__init__.py")
			trackFile(initPath)
			if st, serr := os.Stat(initPath); serr == nil && st.Mode().IsRegular() {
				idx.hasTiktoken = true
			}
			continue
		}
		pkg, suffixVer, ok := trackedDistInfoPkg(name)
		if !ok {
			continue
		}
		if pkg == "vllm_metal" {
			idx.hasVLLMMetal, idx.hasVLLM = true, true
		} else if pkg == "vllm" {
			idx.hasVLLM = true
		} else if pkg == "tiktoken" {
			idx.hasTiktoken = true
		}
		metaPath := filepath.Join(clean, name, "METADATA")
		trackFile(metaPath)
		ver := parseDistInfoMetadataVersion(metaPath)
		if ver == "" {
			ver = suffixVer
		}
		if ver != "" {
			if prev := idx.versions[pkg]; prev == "" || engines.CompareSimpleSemver(ver, prev) > 0 {
				idx.versions[pkg] = ver
			}
		}
	}
	sitePkgCacheMu.Lock()
	if len(sitePkgCache) >= 256 {
		clear(sitePkgCache)
	}
	sitePkgCache[clean] = cachedSitePackages{modNS: modNS, trackedFiles: tracked, index: idx}
	sitePkgCacheMu.Unlock()
	return idx, true
}

func venvSitePackagesDirsCached(venvRoot string) []string {
	clean := filepath.Clean(strings.TrimSpace(venvRoot))
	if clean == "" || clean == "." {
		return nil
	}
	if runtime.GOOS == "windows" {
		return venvSitePackagesDirsUncached(clean)
	}
	var libModNS, lib64ModNS int64
	if info, err := os.Stat(filepath.Join(clean, "lib")); err == nil && info.IsDir() {
		libModNS = info.ModTime().UnixNano()
	}
	if info, err := os.Stat(filepath.Join(clean, "lib64")); err == nil && info.IsDir() {
		lib64ModNS = info.ModTime().UnixNano()
	}
	if libModNS == 0 && lib64ModNS == 0 {
		return nil
	}
	sitePkgCacheMu.RLock()
	cached, hit := venvSiteDirCache[clean]
	sitePkgCacheMu.RUnlock()
	if hit && cached.libModNS == libModNS && cached.lib64ModNS == lib64ModNS {
		return cached.dirs
	}
	dirs := venvSitePackagesDirsUncached(clean)
	sitePkgCacheMu.Lock()
	if len(venvSiteDirCache) >= 256 {
		clear(venvSiteDirCache)
	}
	venvSiteDirCache[clean] = cachedVenvSiteDirs{libModNS: libModNS, lib64ModNS: lib64ModNS, dirs: dirs}
	sitePkgCacheMu.Unlock()
	return dirs
}

func cachedVenvPackageVersion(venvRoot, pkgName string) string {
	norm := normalizeKnownDistPkg(pkgName)
	if norm == "" {
		return engines.VenvPackageVersion(venvRoot, pkgName)
	}
	best := ""
	for _, siteDir := range venvSitePackagesDirsCached(venvRoot) {
		idx, ok := loadSitePackagesIndex(siteDir)
		if !ok {
			continue
		}
		if ver := idx.versions[norm]; ver != "" && (best == "" || engines.CompareSimpleSemver(ver, best) > 0) {
			best = ver
		}
	}
	return best
}

func cachedVenvHasTiktoken(venvRoot string) bool {
	for _, siteDir := range venvSitePackagesDirsCached(venvRoot) {
		if idx, ok := loadSitePackagesIndex(siteDir); ok && idx.hasTiktoken {
			return true
		}
	}
	return false
}

func cachedVenvVLLMFlags(venvRoot string) (hasMetal, hasVLLM bool) {
	for _, siteDir := range venvSitePackagesDirsCached(venvRoot) {
		idx, ok := loadSitePackagesIndex(siteDir)
		if !ok {
			continue
		}
		if idx.hasVLLMMetal {
			return true, true
		}
		hasVLLM = hasVLLM || idx.hasVLLM
	}
	return false, hasVLLM
}

var legacyManagedReceiptFilenames = []string{
	managedEngineReceiptName,
	"engine-prepare.json",
	"runtime-receipt.json",
	"installation.json",
	".inferyard-runtime.json",
	".inferyard-strata-runtime.json",
}

func managedReceiptCacheMatches(c cachedManagedReceipt, manifestPath, cleanDir string, mgen uint64) bool {
	if c.manifestGen != mgen {
		return false
	}
	if manifestPath != "" {
		msig, err := lstatSig(manifestPath)
		if err != nil || msig != c.manifestSig {
			return false
		}
	}
	dsig, err := lstatSig(cleanDir)
	if err != nil || dsig != c.dirSig {
		return false
	}
	for i, p := range c.legacyPaths {
		sig, err := lstatSig(p)
		if err != nil || sig != c.legacySigs[i] {
			return false
		}
	}
	return true
}

func readManagedEngineReceiptCached(installDir string) (managedEngineReceipt, bool) {
	cleanDir := filepath.Clean(strings.TrimSpace(installDir))
	if cleanDir == "" || cleanDir == "." {
		return managedEngineReceipt{}, false
	}
	manifestPath, _, hasManifestPath := engineManifestPathAndKey(cleanDir)
	if !hasManifestPath {
		manifestPath = ""
	}
	mgen := manifestCacheGen.Load()
	managedReceiptCacheMu.RLock()
	cached, hit := managedReceiptCache[cleanDir]
	managedReceiptCacheMu.RUnlock()
	if hit && managedReceiptCacheMatches(cached, manifestPath, cleanDir, mgen) {
		return cached.receipt, cached.ok
	}

	var msig fileStatSig
	if manifestPath != "" {
		msig, _ = lstatSig(manifestPath)
	}
	dsig, dErr := lstatSig(cleanDir)
	var legacyPaths []string
	var legacySigs []fileStatSig
	if dErr == nil && dsig.exists {
		for _, name := range legacyManagedReceiptFilenames {
			p := filepath.Join(cleanDir, name)
			if sig, err := lstatSig(p); err == nil && sig.exists {
				legacyPaths = append(legacyPaths, p)
				legacySigs = append(legacySigs, sig)
			}
		}
	}

	receipt, ok := readManagedEngineReceiptUncached(cleanDir)
	if dErr == nil && dsig.exists {
		entry := cachedManagedReceipt{
			manifestGen: manifestCacheGen.Load(),
			manifestSig: msig,
			dirSig:      dsig,
			legacyPaths: legacyPaths,
			legacySigs:  legacySigs,
			receipt:     receipt,
			ok:          ok,
		}
		managedReceiptCacheMu.Lock()
		if len(managedReceiptCache) >= 512 {
			clear(managedReceiptCache)
		}
		managedReceiptCache[cleanDir] = entry
		managedReceiptCacheMu.Unlock()
	}
	return receipt, ok
}
