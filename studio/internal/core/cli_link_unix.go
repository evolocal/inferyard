//go:build !windows

package core

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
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

	shell, _, canAutoConfig := unixShellProfileTarget(env, homeDir)
	procPath := env.pathEnv()
	var shellPath string
	if env.probeShellPath != nil {
		shellPath = env.probeShellPath(context.Background())
	}
	pathEnv := mergeUnixPathLists(env.goos, homeDir, shellPath, procPath)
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
		key := linkLocationKey(entry.Path, env.goos)
		if key == "" || seenConflicts[key] {
			return
		}
		seenConflicts[key] = true
		status.Conflicts = append(status.Conflicts, entry)
	}

	for _, rawDir := range splitPathList(pathEnv, env.goos) {
		dir := expandPathDir(rawDir, env.goos, homeDir)
		cand := filepath.Clean(filepath.Join(dir, "inferyard"))
		entryKey := linkLocationKey(cand, env.goos)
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
		if sameCLITarget(cand, bundledPath, env.goos) {
			continue
		}
		isCanonical := linkPath != "" && sameLinkLocation(cand, linkPath, env.goos)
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
			CanTakeover:  isCanonical && kind == unixLinkStandalone,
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
		case unixLinkCustom, unixLinkDir:
			addConflict(CLIConflictEntry{
				Path:         linkPath,
				ResolvedPath: linkResolved,
				Kind:         "custom",
				CanTakeover:  false,
			})
		}
	}

	shadowed := status.ActivePath != "" &&
		!sameCLITarget(activeResolved, bundledPath, env.goos) &&
		!(kind == unixLinkStale && linkPath != "" && sameLinkLocation(status.ActivePath, linkPath, env.goos))
	hasCanonicalConflict := kind == unixLinkStandalone || kind == unixLinkCustom || kind == unixLinkDir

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
	case status.ActivePath != "" && sameCLITarget(activeResolved, bundledPath, env.goos):
		status.InPATH = true
		status.State = CLILinkLinked
	default:
		status.State = CLILinkNotInstalled
	}

	if !status.InPATH {
		status.PathExportHint = unixPathExportHint(shell.Kind)
		status.CanAutoConfigurePATH = canAutoConfig
	}
	if status.ActivePath != "" && !sameCLITarget(activeResolved, bundledPath, env.goos) && env.probeVersion != nil {
		status.ActiveVersion = env.probeVersion(context.Background(), status.ActivePath)
	}
	return status
}

func resolveLinkTarget(rawTarget, linkDir string) string {
	trimmed := strings.TrimSpace(rawTarget)
	if trimmed == "" {
		return ""
	}
	if !filepath.IsAbs(trimmed) && strings.TrimSpace(linkDir) != "" {
		return filepath.Clean(filepath.Join(linkDir, trimmed))
	}
	return filepath.Clean(trimmed)
}

func looksLikeStudioCLITarget(rawTarget, linkDir string) bool {
	targetPath := resolveLinkTarget(rawTarget, linkDir)
	if targetPath == "" || !strings.EqualFold(filepath.Base(targetPath), "inferyard") {
		return false
	}
	lower := strings.ToLower(filepath.ToSlash(targetPath))
	if strings.HasSuffix(lower, "/inferyard studio.app/contents/macos/inferyard") ||
		lower == "inferyard studio.app/contents/macos/inferyard" ||
		strings.HasSuffix(lower, "/inferyard studio.app/contents/resources/bin/inferyard") ||
		lower == "inferyard studio.app/contents/resources/bin/inferyard" {
		return true
	}
	if strings.Contains(lower, "/inferyard-studio-v") || strings.HasPrefix(lower, "inferyard-studio-v") {
		return true
	}
	return regularFileExists(filepath.Join(filepath.Dir(targetPath), "inferyard-studio"))
}

func classifyUnixCanonicalLink(linkPath, bundledPath, goos string) (unixLinkKind, string) {
	if strings.TrimSpace(linkPath) == "" {
		return unixLinkAbsent, ""
	}
	linfo, err := os.Lstat(linkPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return unixLinkAbsent, ""
		}
		return unixLinkCustom, ""
	}
	if linfo.Mode()&os.ModeSymlink == 0 {
		if linfo.IsDir() {
			return unixLinkDir, evalSymlinksBestEffort(linkPath)
		}
		if sameCLITarget(linkPath, bundledPath, goos) {
			return unixLinkBundled, evalSymlinksBestEffort(linkPath)
		}
		return unixLinkStandalone, evalSymlinksBestEffort(linkPath)
	}

	rawTarget, readErr := os.Readlink(linkPath)
	resolvedTarget := resolveLinkTarget(rawTarget, filepath.Dir(linkPath))
	st, statErr := os.Stat(linkPath)
	if statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) && readErr == nil &&
			looksLikeStudioCLITarget(rawTarget, filepath.Dir(linkPath)) {
			return unixLinkStale, resolvedTarget
		}
		return unixLinkCustom, resolvedTarget
	}
	if st.IsDir() {
		return unixLinkDir, evalSymlinksBestEffort(linkPath)
	}
	resolved := evalSymlinksBestEffort(linkPath)
	if st.Mode()&0o111 != 0 && sameCLITarget(linkPath, bundledPath, goos) {
		return unixLinkBundled, resolved
	}
	if isStudioBundledTarget(resolved, goos) || (readErr == nil && looksLikeStudioCLITarget(rawTarget, filepath.Dir(linkPath))) {
		return unixLinkStale, resolved
	}
	return unixLinkCustom, resolved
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

func unixCanonicalLinkPath(env resolvedCLILinkEnv) (string, string, string, *ApiError) {
	bundledPath := findBundledCLI(env)
	if bundledPath == "" {
		return "", "", "", apiErrorWithDetail("cli_unavailable", "bundled inferyard CLI not found")
	}
	homeDir, err := env.homeDir()
	homeDir = strings.TrimSpace(homeDir)
	if err != nil || homeDir == "" {
		return bundledPath, "", "", apiErrorWithDetail("internal_error", "cannot determine user home directory")
	}
	return bundledPath, homeDir, filepath.Join(homeDir, ".local", "bin", "inferyard"), nil
}

func finalizeUnixInstallPATH(env resolvedCLILinkEnv, homeDir, linkDir string) CLILinkStatus {
	st := inspectPlatformCLILink(env)
	if st.State != CLILinkLinkedNotInPATH || st.InPATH || !st.CanAutoConfigurePATH {
		return st
	}
	profilePath, updated, err := ensureUnixShellProfilePath(env, homeDir, linkDir)
	if err != nil {
		return st
	}
	after := inspectPlatformCLILink(env)
	if updated && after.State == CLILinkLinked {
		after.PathConfigFile = profilePath
	}
	return after
}

func installPlatformCLILink(env resolvedCLILinkEnv) (CLILinkStatus, *ApiError) {
	bundledPath, homeDir, linkPath, apiErr := unixCanonicalLinkPath(env)
	if apiErr != nil {
		if bundledPath == "" {
			return CLILinkStatus{State: CLILinkNotBundled}, apiErr
		}
		return inspectPlatformCLILink(env), apiErr
	}
	kind, _ := classifyUnixCanonicalLink(linkPath, bundledPath, env.goos)
	switch kind {
	case unixLinkBundled:
		st := inspectPlatformCLILink(env)
		if st.State == CLILinkLinkedNotInPATH && !st.InPATH && st.CanAutoConfigurePATH {
			profilePath, updated, err := ensureUnixShellProfilePath(env, homeDir, filepath.Dir(linkPath))
			if err != nil {
				return st, apiErrorWithDetail("internal_error", err.Error())
			}
			after := inspectPlatformCLILink(env)
			if updated && after.State == CLILinkLinked {
				after.PathConfigFile = profilePath
			}
			return after, nil
		}
		return st, nil
	case unixLinkAbsent, unixLinkStale:
		if !sameCLITarget(linkPath, bundledPath, env.goos) {
			if err := atomicReplaceSymlink(bundledPath, linkPath); err != nil {
				return inspectPlatformCLILink(env), apiErrorWithDetail("internal_error", err.Error())
			}
		}
		return finalizeUnixInstallPATH(env, homeDir, filepath.Dir(linkPath)), nil
	default:
		return inspectPlatformCLILink(env), Conflict("cli_link_conflict")
	}
}

func takeoverPlatformCLILink(env resolvedCLILinkEnv) (CLILinkStatus, *ApiError) {
	bundledPath, homeDir, linkPath, apiErr := unixCanonicalLinkPath(env)
	if apiErr != nil {
		if bundledPath == "" {
			return CLILinkStatus{State: CLILinkNotBundled}, apiErr
		}
		return inspectPlatformCLILink(env), apiErr
	}
	kind, _ := classifyUnixCanonicalLink(linkPath, bundledPath, env.goos)
	switch kind {
	case unixLinkBundled:
		return finalizeUnixInstallPATH(env, homeDir, filepath.Dir(linkPath)), nil
	case unixLinkStandalone:
		if !sameCLITarget(linkPath, bundledPath, env.goos) {
			if err := atomicReplaceSymlink(bundledPath, linkPath); err != nil {
				return inspectPlatformCLILink(env), apiErrorWithDetail("internal_error", err.Error())
			}
		}
		return finalizeUnixInstallPATH(env, homeDir, filepath.Dir(linkPath)), nil
	default:
		return inspectPlatformCLILink(env), Conflict("cli_link_conflict")
	}
}

func repairPlatformCLILinkIfNeeded(env resolvedCLILinkEnv) (bool, CLILinkStatus) {
	bundledPath := findBundledCLI(env)
	if bundledPath == "" {
		return false, CLILinkStatus{State: CLILinkNotBundled}
	}
	homeDir, err := env.homeDir()
	if err != nil || strings.TrimSpace(homeDir) == "" {
		return false, CLILinkStatus{}
	}
	linkPath := filepath.Join(strings.TrimSpace(homeDir), ".local", "bin", "inferyard")
	kind, _ := classifyUnixCanonicalLink(linkPath, bundledPath, env.goos)
	if kind != unixLinkStale || sameCLITarget(linkPath, bundledPath, env.goos) {
		return false, CLILinkStatus{}
	}
	if err := atomicReplaceSymlink(bundledPath, linkPath); err != nil {
		return false, CLILinkStatus{}
	}
	noProbeEnv := env
	noProbeEnv.probeVersion = nil
	noProbeEnv.probeShellPath = nil
	return true, inspectPlatformCLILink(noProbeEnv)
}

func atomicReplaceSymlink(target, linkPath string) error {
	if stT, errT := os.Stat(target); errT == nil {
		if stL, errL := os.Stat(linkPath); errL == nil && os.SameFile(stT, stL) {
			return nil
		}
	}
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
