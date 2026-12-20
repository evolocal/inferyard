package config

import (
	"os"
	"path/filepath"

	"inferyard/internal/evidence"
)

// ResolveStrataServerScript locates serve/server.py inside an official Strata
// Terminal installation (preferring versioned terminal/<ver>/serve/server.py).
func ResolveStrataServerScript(root string) string {
	return resolveStrataScript(root, "serve", "server.py")
}

// ResolveStrataSetupScript locates setup.py inside an official Strata root.
func ResolveStrataSetupScript(root string) string {
	return resolveStrataScript(root, "setup.py")
}

func resolveStrataScript(root string, parts ...string) string {
	var cands []string
	if term := VersionedTerminal(root); term != "" {
		cands = append(cands, filepath.Join(append([]string{term}, parts...)...))
	}
	cands = append(cands,
		filepath.Join(append([]string{root, "terminal"}, parts...)...),
		filepath.Join(append([]string{root}, parts...)...),
	)
	for _, c := range cands {
		if isRegularFileNoSymlink(c) && !isSymlinkPath(filepath.Dir(c)) {
			return c
		}
	}
	return ""
}

// FindStrataEngineBinaries finds only official Strata binaries (strata and
// q4_lite shape engine components), deliberately ignoring PolyStrata's
// strata-poly binary so the two runtimes stay isolated.
func FindStrataEngineBinaries(root, system, backend string) map[string]string {
	if system == "" {
		system = currentPlatformSystem()
	}
	suffix := ""
	if system == "Windows" {
		suffix = ".exe"
	}
	var strataCands []string
	for _, parts := range strataRelPaths {
		last := parts[len(parts)-1]
		if system == "Windows" && last != "strata" {
			continue
		}
		segs := append([]string{root}, parts[:len(parts)-1]...)
		segs = append(segs, last+suffix)
		strataCands = append(strataCands, filepath.Join(segs...))
	}
	found := map[string]string{}
	for _, cand := range strataCands {
		parent := filepath.Dir(cand)
		if !isSymlinkPath(parent) && !isSymlinkPath(filepath.Dir(parent)) && isUsableBinary(cand, system) {
			if res, ok := safeResolveStrict(cand); ok {
				found["strata"] = res
				break
			}
		}
	}
	for role, cand := range findQ4LiteBinaries(root, system, backend) {
		if _, exists := found[role]; !exists {
			found[role] = cand
		}
	}
	return found
}

// ValidateStrataLayout validates an official Strata Terminal installation
// without falling back to PolyStrata binaries or layouts.
func ValidateStrataLayout(root, executable, system string) (map[string]string, error) {
	if system == "" {
		system = currentPlatformSystem()
	}
	if ResolveStrataServerScript(root) == "" {
		return nil, &evidence.PreflightError{Code: "local_engine_polystrata_server_missing"}
	}
	strataPy := filepath.Join(root, "strata.py")
	strataInfo, strataErr := os.Stat(strataPy)
	if ResolveStrataSetupScript(root) == "" && VersionedTerminal(root) == "" && (strataErr != nil || !strataInfo.Mode().IsRegular()) {
		return nil, &evidence.PreflightError{Code: "local_engine_polystrata_layout_invalid"}
	}
	if !isUsableBinary(executable, system) {
		return nil, &evidence.PreflightError{Code: "local_engine_executable_invalid"}
	}
	bins := FindStrataEngineBinaries(root, system, "")
	if len(bins) == 0 {
		return nil, &evidence.PreflightError{Code: "local_engine_polystrata_engine_missing"}
	}
	return bins, nil
}

// FindPolystrataOnlyEngineBinaries locates PolyStrata's own binaries
// (strata-poly and legacy strata build outputs) without scanning official
// Strata Terminal q4_lite shape-engine components.
func FindPolystrataOnlyEngineBinaries(root, system, _ string) map[string]string {
	if system == "" {
		system = currentPlatformSystem()
	}
	suffix := ""
	if system == "Windows" {
		suffix = ".exe"
	}
	var polyCands, strataCands []string
	for _, parts := range polyRelDirs {
		segs := append([]string{root}, parts...)
		segs = append(segs, "strata-poly"+suffix)
		polyCands = append(polyCands, filepath.Join(segs...))
	}
	for _, parts := range strataRelPaths {
		last := parts[len(parts)-1]
		if system == "Windows" && last != "strata" {
			continue
		}
		segs := append([]string{root}, parts[:len(parts)-1]...)
		segs = append(segs, last+suffix)
		strataCands = append(strataCands, filepath.Join(segs...))
	}
	found := map[string]string{}
	for _, group := range []struct {
		role  string
		cands []string
	}{{"poly", polyCands}, {"strata", strataCands}} {
		for _, cand := range group.cands {
			parent := filepath.Dir(cand)
			if !isSymlinkPath(parent) && !isSymlinkPath(filepath.Dir(parent)) && isUsableBinary(cand, system) {
				if res, ok := safeResolveStrict(cand); ok {
					found[group.role] = res
					break
				}
			}
		}
	}
	return found
}

// ValidatePolystrataOnlyLayout validates a PolyStrata installation without
// accepting official Strata Terminal q4_lite components as PolyStrata engines.
func ValidatePolystrataOnlyLayout(root, executable, system string) (map[string]string, error) {
	if system == "" {
		system = currentPlatformSystem()
	}
	if ResolvePolystrataServerScript(root) == "" {
		return nil, &evidence.PreflightError{Code: "local_engine_polystrata_server_missing"}
	}
	polyPy := filepath.Join(root, "polystrata.py")
	polyInfo, polyErr := os.Stat(polyPy)
	if ResolvePolystrataSetupScript(root) == "" && (polyErr != nil || !polyInfo.Mode().IsRegular()) {
		return nil, &evidence.PreflightError{Code: "local_engine_polystrata_layout_invalid"}
	}
	if !isUsableBinary(executable, system) {
		return nil, &evidence.PreflightError{Code: "local_engine_executable_invalid"}
	}
	bins := FindPolystrataOnlyEngineBinaries(root, system, "")
	if len(bins) == 0 {
		return nil, &evidence.PreflightError{Code: "local_engine_polystrata_engine_missing"}
	}
	return bins, nil
}
