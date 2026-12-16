//go:build !windows

package core

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const unixDefaultPathExportHint = `export PATH="$HOME/.local/bin:$PATH"`

type unixLinkKind int

const (
	unixLinkAbsent unixLinkKind = iota
	unixLinkBundled
	unixLinkStale
	unixLinkStandalone
	unixLinkCustom
	unixLinkDir
)

func readPlatformUserPath() (string, bool, error) { return "", false, nil }
func writePlatformUserPath(string) error          { return nil }

func inspectPlatformCLILink(env resolvedCLILinkEnv) CLILinkStatus {
	bundledPath := findBundledCLI(env)
	if bundledPath == "" {
		return CLILinkStatus{State: CLILinkNotBundled}
	}

	homeDir, _ := env.homeDir()
	homeDir = strings.TrimSpace(homeDir)
	var linkDir, linkPath string
	if homeDir != "" {
		linkDir = filepath.Join(homeDir, ".local", "bin")
		linkPath = filepath.Join(linkDir, "inferyard")
	}

	pathEnv := env.pathEnv()
	inPATH := linkDir != "" && isDirInPath(linkDir, pathEnv, env.goos, homeDir)
	kind, linkResolved := classifyUnixCanonicalLink(linkPath, bundledPath, env.goos)

	status := CLILinkStatus{
		BundledPath: bundledPath,
		LinkPath:    linkPath,
		InPATH:      inPATH,
	}

	var activeResolved string
	seenEntries := map[string]bool{}
	seenConflicts := map[string]bool{}
	addConflict := func(entry CLIConflictEntry) {
		key := canonicalPathKey(entry.Path, env.goos)
		if key == "" || seenConflicts[key] {
			return
		}
		seenConflicts[key] = true
		status.Conflicts = append(status.Conflicts, entry)
	}

	for _, rawDir := range splitPathList(pathEnv, env.goos) {
		dir := expandPathDir(rawDir, env.goos, homeDir)
		cand := filepath.Clean(filepath.Join(dir, "inferyard"))
		entryKey := canonicalPathKey(cand, env.goos)
		if entryKey == "" || seenEntries[entryKey] {
			continue
		}
		seenEntries[entryKey] = true

		resolved, ok := inspectUnixRunnableBinary(cand)
		if !ok {
			continue
		}
		if status.ActivePath == "" {
			status.ActivePath = cand
			activeResolved = resolved
		}
		if sameCanonicalPath(resolved, bundledPath, env.goos) {
			continue
		}
		isCanonical := linkPath != "" && sameCanonicalPath(cand, linkPath, env.goos)
		if isCanonical && kind == unixLinkStale {
			continue
		}
		conflictKind := "custom"
		switch {
		case isCanonical && kind == unixLinkStandalone:
			conflictKind = "standalone"
		case isStudioBundledTarget(resolved, env.goos):
			conflictKind = "other_studio"
		}
		addConflict(CLIConflictEntry{
			Path:         cand,
			ResolvedPath: resolved,
			Kind:         conflictKind,
			CanTakeover:  isCanonical,
		})
	}

	if linkPath != "" {
		switch kind {
		case unixLinkStandalone:
			addConflict(CLIConflictEntry{
				Path:         linkPath,
				ResolvedPath: linkResolved,
				Kind:         "standalone",
				CanTakeover:  true,
			})
		case unixLinkCustom:
			addConflict(CLIConflictEntry{
				Path:         linkPath,
				ResolvedPath: linkResolved,
				Kind:         "custom",
				CanTakeover:  true,
			})
		}
	}

	shadowed := status.ActivePath != "" &&
		!sameCanonicalPath(activeResolved, bundledPath, env.goos) &&
		!(kind == unixLinkStale && linkPath != "" && sameCanonicalPath(status.ActivePath, linkPath, env.goos))
	hasCanonicalConflict := kind == unixLinkStandalone || kind == unixLinkCustom

	switch {
	case shadowed || hasCanonicalConflict:
		status.State = CLILinkConflict
	case kind == unixLinkStale:
		status.State = CLILinkStaleLink
	case kind == unixLinkBundled:
		if status.InPATH {
			status.State = CLILinkLinked
		} else {
			status.State = CLILinkLinkedNotInPATH
		}
	case status.ActivePath != "" && sameCanonicalPath(activeResolved, bundledPath, env.goos):
		status.InPATH = true
		status.State = CLILinkLinked
	default:
		status.State = CLILinkNotInstalled
	}

	if !status.InPATH {
		status.PathExportHint = unixDefaultPathExportHint
	}
	if status.ActivePath != "" && !sameCanonicalPath(activeResolved, bundledPath, env.goos) && env.probeVersion != nil {
		status.ActiveVersion = env.probeVersion(context.Background(), status.ActivePath)
	}
	return status
}

func classifyUnixCanonicalLink(linkPath, bundledPath, goos string) (unixLinkKind, string) {
	if strings.TrimSpace(linkPath) == "" {
		return unixLinkAbsent, ""
	}
	linfo, err := os.Lstat(linkPath)
	if err != nil {
		if os.IsNotExist(err) {
			return unixLinkAbsent, ""
		}
		return unixLinkAbsent, ""
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		st, statErr := os.Stat(linkPath)
		if statErr != nil {
			// Dangling symlink at canonical location -> stale link, safe to auto-repair.
			return unixLinkStale, ""
		}
		if st.IsDir() {
			return unixLinkDir, evalSymlinksBestEffort(linkPath)
		}
		resolved := evalSymlinksBestEffort(linkPath)
		if st.Mode()&0o111 != 0 && sameCanonicalPath(resolved, bundledPath, goos) {
			return unixLinkBundled, resolved
		}
		if isStudioBundledTarget(resolved, goos) {
			return unixLinkStale, resolved
		}
		return unixLinkCustom, resolved
	}
	if linfo.IsDir() {
		return unixLinkDir, evalSymlinksBestEffort(linkPath)
	}
	return unixLinkStandalone, evalSymlinksBestEffort(linkPath)
}

func inspectUnixRunnableBinary(path string) (string, bool) {
	linfo, err := os.Lstat(path)
	if err != nil {
		return "", false
	}
	st := linfo
	if linfo.Mode()&os.ModeSymlink != 0 {
		st, err = os.Stat(path)
		if err != nil {
			return "", false
		}
	}
	if !st.Mode().IsRegular() || st.Mode()&0o111 == 0 {
		return "", false
	}
	return evalSymlinksBestEffort(path), true
}

func installPlatformCLILink(env resolvedCLILinkEnv) (CLILinkStatus, *ApiError) {
	bundledPath := findBundledCLI(env)
	if bundledPath == "" {
		return CLILinkStatus{State: CLILinkNotBundled}, apiErrorWithDetail("cli_unavailable", "bundled inferyard CLI not found")
	}
	homeDir, err := env.homeDir()
	if err != nil || strings.TrimSpace(homeDir) == "" {
		return inspectPlatformCLILink(env), apiErrorWithDetail("internal_error", "cannot determine user home directory")
	}
	linkPath := filepath.Join(strings.TrimSpace(homeDir), ".local", "bin", "inferyard")
	if err := atomicReplaceSymlink(bundledPath, linkPath); err != nil {
		return inspectPlatformCLILink(env), apiErrorWithDetail("internal_error", err.Error())
	}
	return inspectPlatformCLILink(env), nil
}

func repairPlatformCLILinkIfNeeded(env resolvedCLILinkEnv) (bool, CLILinkStatus) {
	status := inspectPlatformCLILink(env)
	if status.State != CLILinkStaleLink || status.BundledPath == "" || status.LinkPath == "" {
		return false, status
	}
	if err := atomicReplaceSymlink(status.BundledPath, status.LinkPath); err != nil {
		return false, status
	}
	return true, inspectPlatformCLILink(env)
}

func atomicReplaceSymlink(target, linkPath string) error {
	linkDir := filepath.Dir(linkPath)
	if err := os.MkdirAll(linkDir, 0o755); err != nil {
		return fmt.Errorf("create link directory %s: %w", linkDir, err)
	}
	if linfo, err := os.Lstat(linkPath); err == nil && linfo.IsDir() {
		return fmt.Errorf("link destination is an existing directory: %s", linkPath)
	}
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return fmt.Errorf("generate temporary link name: %w", err)
	}
	tmpPath := filepath.Join(linkDir, ".inferyard.link."+hex.EncodeToString(suffix[:]))
	if err := os.Symlink(target, tmpPath); err != nil {
		return fmt.Errorf("create temporary symlink: %w", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := os.Rename(tmpPath, linkPath); err != nil {
		return fmt.Errorf("replace CLI link %s: %w", linkPath, err)
	}
	cleanup = false
	return nil
}
