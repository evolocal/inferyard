package core

import (
	"path/filepath"
	"runtime"
	"strings"
)

type preScannedPolystrataCfg struct {
	rawPath  string
	resolved string
	workDir  string
	dataDir  string
}

func sameCanonPath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return false
}

func canonPathWithinDir(canonDir, canonTarget string) bool {
	if canonDir == "" || canonTarget == "" {
		return false
	}
	if withinCanonicalDir(canonDir, canonTarget) {
		return true
	}
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		return withinCanonicalDir(strings.ToLower(canonDir), strings.ToLower(canonTarget))
	}
	return false
}

// registryDeletableContext precomputes engine canonical paths, referenced
// installation paths, and PolyStrata dependency scans once per buildRegistryFromData
// to avoid O(N^2) filesystem walks across engines.
type registryDeletableContext struct {
	u                 UserSettings
	paths             *BoundPaths
	wsEnginesRoot     string
	engines           []registryEntry
	allInstalls       []string
	engineCanonPaths  []string
	engineRefCanon    [][]string
	engineRefRaw      [][]string
	psInit            bool
	psKnownInstalls   []string
	psKnownCanon      []string
	psKnownRefs       [][]string
	psManagedDataDirs []string
	psConfigs         []preScannedPolystrataCfg
	psHasUnreadable   bool
	psBeforeModels    []registryEntry
}

func newRegistryDeletableContext(u UserSettings, paths *BoundPaths, wsEnginesRoot string, engines []registryEntry, allInstalls []string) *registryDeletableContext {
	ctx := &registryDeletableContext{
		u:                u,
		paths:            paths,
		wsEnginesRoot:    wsEnginesRoot,
		engines:          engines,
		allInstalls:      allInstalls,
		engineCanonPaths: make([]string, len(engines)),
		engineRefCanon:   make([][]string, len(engines)),
		engineRefRaw:     make([][]string, len(engines)),
	}
	for i, e := range engines {
		if e.path != "" {
			if c, err := canonical(e.path); err == nil {
				ctx.engineCanonPaths[i] = c
			}
		}
		if e.installation == "" {
			continue
		}
		if decl, ok := readInstallationDecl(e.installation); ok {
			refs := decl.referencedPaths()
			canonRefs := make([]string, 0, len(refs))
			rawRefs := make([]string, 0, len(refs))
			for _, raw := range refs {
				trimmed := strings.TrimSpace(raw)
				if trimmed == "" {
					continue
				}
				if c, err := canonical(trimmed); err == nil {
					canonRefs = append(canonRefs, c)
					if !sameCanonPath(c, filepath.Clean(trimmed)) {
						rawRefs = append(rawRefs, trimmed)
					}
				} else {
					rawRefs = append(rawRefs, trimmed)
				}
			}
			ctx.engineRefCanon[i] = canonRefs
			ctx.engineRefRaw[i] = rawRefs
		}
	}
	return ctx
}

func (c *registryDeletableContext) otherEngineSharesInstallDir(installDir, selfCanonPath string) bool {
	for i, other := range c.engines {
		if other.path == "" {
			continue
		}
		otherCanon := c.engineCanonPaths[i]
		if otherCanon == "" {
			continue
		}
		if sameCanonPath(otherCanon, selfCanonPath) {
			continue
		}
		if canonPathWithinDir(installDir, otherCanon) {
			return true
		}
	}
	return false
}

func (c *registryDeletableContext) managedVenvHasExternalDependents(installDir, selfCanonPath string) bool {
	if c.otherEngineSharesInstallDir(installDir, selfCanonPath) {
		return true
	}
	for i, other := range c.engines {
		if other.installation == "" {
			continue
		}
		if otherCanon := c.engineCanonPaths[i]; otherCanon != "" && sameCanonPath(otherCanon, selfCanonPath) {
			continue
		} else if otherCanon == "" && sameDirectoryEntry(other.path, selfCanonPath) {
			continue
		}
		for _, p := range c.engineRefCanon[i] {
			if canonPathWithinDir(installDir, p) {
				return true
			}
		}
		for _, p := range c.engineRefRaw[i] {
			if pathWithinDirSameFS(installDir, p) {
				return true
			}
		}
	}
	return false
}

func (c *registryDeletableContext) ensurePolystrataContext() {
	if c.psInit {
		return
	}
	c.psInit = true
	if len(readOnlyEngineRoots(c.paths)) == 0 && len(c.allInstalls) > 0 {
		c.psKnownInstalls = c.allInstalls
	} else {
		c.psKnownInstalls = allKnownEngineInstallations(c.u, c.wsEnginesRoot)
	}
	c.psKnownCanon = make([]string, len(c.psKnownInstalls))
	c.psKnownRefs = make([][]string, len(c.psKnownInstalls))
	for i, rawInst := range c.psKnownInstalls {
		canonOther, err := canonical(rawInst)
		if err != nil {
			continue
		}
		c.psKnownCanon[i] = canonOther
		if decl, ok := readInstallationDecl(canonOther); ok {
			refs := decl.referencedPaths()
			resolved := make([]string, 0, len(refs))
			for _, rawRef := range refs {
				if r := cleanOrCanonical(rawRef); r != "" {
					resolved = append(resolved, r)
				}
			}
			c.psKnownRefs[i] = resolved
		}
	}
	c.psManagedDataDirs = defaultManagedPolystrataDataDirs(c.u, c.paths, c.wsEnginesRoot)
	walkPolystrataConfigFiles(c.psKnownInstalls, c.psManagedDataDirs,
		func(string) bool { return false },
		func() bool { c.psHasUnreadable = true; return true },
		func(rawPath, resolved, workDir, dataDir string) bool {
			c.psConfigs = append(c.psConfigs, preScannedPolystrataCfg{
				rawPath: rawPath, resolved: resolved, workDir: workDir, dataDir: dataDir,
			})
			return true
		},
	)
	c.psBeforeModels, _ = scanPolystrataModelConfigs(c.psKnownInstalls, c.psManagedDataDirs)
}

func (c *registryDeletableContext) polystrataInstallHasExternalDependents(canonInstPath, installDir string) bool {
	if c.otherEngineSharesInstallDir(installDir, canonInstPath) {
		return true
	}
	c.ensurePolystrataContext()
	for i := range c.psKnownInstalls {
		canonOther := c.psKnownCanon[i]
		if canonOther == "" || sameCanonPath(canonOther, canonInstPath) {
			continue
		}
		if canonPathWithinDir(installDir, canonOther) {
			return true
		}
		for _, resolved := range c.psKnownRefs[i] {
			if canonPathWithinDir(installDir, resolved) {
				return true
			}
		}
	}
	if c.psHasUnreadable {
		hasDependent := false
		walkPolystrataConfigFiles(c.psKnownInstalls, c.psManagedDataDirs,
			func(p string) bool { return pathWithinDirSameFS(installDir, p) },
			func() bool { hasDependent = true; return false },
			func(_, resolved, workDir, dataDir string) bool {
				if survivingPolystrataConfigDependsOnInstallDir(resolved, workDir, dataDir, installDir) {
					hasDependent = true
					return false
				}
				return true
			},
		)
		if hasDependent {
			return true
		}
	} else {
		for _, cfg := range c.psConfigs {
			if canonPathWithinDir(installDir, cfg.resolved) {
				continue
			}
			if cfg.rawPath != cfg.resolved && pathWithinDirSameFS(installDir, cfg.rawPath) {
				continue
			}
			if survivingPolystrataConfigDependsOnInstallDir(cfg.resolved, cfg.workDir, cfg.dataDir, installDir) {
				return true
			}
		}
	}
	hasOutsideModel := false
	for _, mb := range c.psBeforeModels {
		if !canonPathWithinDir(installDir, mb.path) {
			hasOutsideModel = true
			break
		}
	}
	if !hasOutsideModel {
		return false
	}
	afterInstalls := make([]string, 0, len(c.psKnownInstalls))
	for i, rawInst := range c.psKnownInstalls {
		if canonOther := c.psKnownCanon[i]; canonOther != "" && (sameCanonPath(canonOther, canonInstPath) || canonPathWithinDir(installDir, canonOther)) {
			continue
		}
		afterInstalls = append(afterInstalls, rawInst)
	}
	afterModels, _ := scanPolystrataModelConfigs(afterInstalls, c.psManagedDataDirs)
	for _, mb := range c.psBeforeModels {
		if canonPathWithinDir(installDir, mb.path) {
			continue
		}
		for _, ma := range afterModels {
			if sameCanonPath(ma.path, mb.path) {
				if mb.model.Available != ma.model.Available || !sameAssetFileSets(mb.assetFiles, ma.assetFiles) {
					return true
				}
				break
			}
		}
	}
	return false
}

func (c *registryDeletableContext) isEngineAssetDeletable(rawPath, canonPath, kind, family string, resultsRoot *string) bool {
	if kind != "local_installation" {
		return isEngineDeletable(rawPath, canonPath, kind, c.wsEnginesRoot, resultsRoot)
	}
	switch family {
	case "strata":
		installDir, ok := managedStrataInstallDir(rawPath, canonPath, c.wsEnginesRoot, resultsRoot)
		return ok && !c.managedVenvHasExternalDependents(installDir, canonPath)
	case "polystrata":
		installDir, ok := managedPolystrataInstallDir(rawPath, canonPath, c.wsEnginesRoot, resultsRoot)
		return ok && !c.polystrataInstallHasExternalDependents(canonPath, installDir)
	default:
		installDir, _, ok := managedVenvInstallDir(rawPath, canonPath, c.wsEnginesRoot, resultsRoot)
		return ok && !c.managedVenvHasExternalDependents(installDir, canonPath)
	}
}
