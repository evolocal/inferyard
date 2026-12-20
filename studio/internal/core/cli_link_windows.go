//go:build windows

package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	user32DLL           = windows.NewLazySystemDLL("user32.dll")
	sendMessageTimeoutW = user32DLL.NewProc("SendMessageTimeoutW")
)

func readPlatformUserPath() (string, bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, "Environment", registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	defer func() { _ = k.Close() }()
	val, _, err := k.GetStringValue("Path")
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	return val, true, nil
}

func writePlatformUserPath(newVal string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, "Environment", registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer func() { _ = k.Close() }()
	if err := k.SetExpandStringValue("Path", newVal); err != nil {
		return err
	}
	if envPtr, err := syscall.UTF16PtrFromString("Environment"); err == nil {
		var result uintptr
		_, _, _ = sendMessageTimeoutW.Call(0xffff, 0x001a, 0, uintptr(unsafe.Pointer(envPtr)), 0x0002, 1000, uintptr(unsafe.Pointer(&result)))
	}
	return nil
}

func expandWindowsPathEntry(entry string) string {
	if !strings.Contains(entry, "%") {
		return entry
	}
	if expanded, err := registry.ExpandString(entry); err == nil && strings.TrimSpace(expanded) != "" {
		return expanded
	}
	return entry
}

func isDirInWindowsPath(targetDir, rawPath string) bool {
	if strings.TrimSpace(targetDir) == "" || strings.TrimSpace(rawPath) == "" {
		return false
	}
	for _, entry := range splitPathList(rawPath, "windows") {
		if sameCanonicalPath(entry, targetDir, "windows") || sameCanonicalPath(expandWindowsPathEntry(entry), targetDir, "windows") {
			return true
		}
	}
	return false
}

func windowsCanonicalStandalonePath(env CLILinkEnv) string {
	if lad := strings.TrimSpace(env.LocalAppData()); lad != "" {
		return filepath.Join(lad, "inferyard", "bin", "inferyard.exe")
	}
	return ""
}

func isWindowsStandaloneFile(path, bundledPath string) bool {
	if strings.TrimSpace(path) == "" || sameCLITarget(path, bundledPath, "windows") {
		return false
	}
	linfo, err := os.Lstat(path)
	return err == nil && linfo.Mode().IsRegular()
}

func inspectPlatformCLILink(env CLILinkEnv) CLILinkStatus {
	bundledPath := findBundledCLI(env)
	if bundledPath == "" {
		return CLILinkStatus{State: CLILinkNotBundled}
	}
	linkDir, standalonePath := filepath.Dir(bundledPath), windowsCanonicalStandalonePath(env)
	procPath := env.PathEnv()
	userPath, _, _ := env.ReadUserPath()
	inPATH := isDirInWindowsPath(linkDir, userPath) || isDirInWindowsPath(linkDir, procPath)
	status := CLILinkStatus{BundledPath: bundledPath, LinkPath: bundledPath, InPATH: inPATH}

	var activeResolved string
	seenEntries, seenConflicts := map[string]bool{}, map[string]bool{}
	addConflict := func(entry CLIConflictEntry) {
		if key := linkLocationKey(entry.Path, "windows"); key != "" && !seenConflicts[key] {
			seenConflicts[key] = true
			status.Conflicts = append(status.Conflicts, entry)
		}
	}
	for _, rawList := range []string{procPath, userPath} {
		for _, rawDir := range splitPathList(rawList, "windows") {
			cand := filepath.Clean(filepath.Join(expandWindowsPathEntry(rawDir), "inferyard.exe"))
			ek := linkLocationKey(cand, "windows")
			if ek == "" || seenEntries[ek] || !regularFileExists(cand) {
				continue
			}
			seenEntries[ek] = true
			resolved := evalSymlinksBestEffort(cand)
			if status.ActivePath == "" {
				status.ActivePath, activeResolved = cand, resolved
			}
			if sameCLITarget(cand, bundledPath, "windows") {
				continue
			}
			isStandalone := standalonePath != "" && sameLinkLocation(cand, standalonePath, "windows") && isWindowsStandaloneFile(cand, bundledPath)
			kind := "custom"
			if isStandalone {
				kind = "standalone"
			} else if isStudioBundledTarget(resolved, "windows") {
				kind = "other_studio"
			}
			addConflict(CLIConflictEntry{Path: cand, ResolvedPath: resolved, Kind: kind, CanTakeover: isStandalone})
		}
	}
	hasStandalone := isWindowsStandaloneFile(standalonePath, bundledPath)
	if hasStandalone {
		addConflict(CLIConflictEntry{Path: standalonePath, ResolvedPath: evalSymlinksBestEffort(standalonePath), Kind: "standalone", CanTakeover: true})
	}
	switch {
	case (status.ActivePath != "" && !sameCLITarget(activeResolved, bundledPath, "windows")) || hasStandalone:
		status.State = CLILinkConflict
	case inPATH:
		status.State = CLILinkLinked
		if status.ActivePath == "" {
			status.ActivePath = bundledPath
		}
	default:
		status.State = CLILinkNotInstalled
		status.PathExportHint = fmt.Sprintf(`$env:PATH = "%s;$env:PATH"`, linkDir)
	}
	if status.ActivePath != "" && !sameCLITarget(activeResolved, bundledPath, "windows") && env.ProbeVersion != nil {
		status.ActiveVersion = env.ProbeVersion(context.Background(), status.ActivePath)
	}
	return status
}

func applyWindowsCLILink(env CLILinkEnv, takeover bool) (CLILinkStatus, *ApiError) {
	bundledPath := findBundledCLI(env)
	if bundledPath == "" {
		return CLILinkStatus{State: CLILinkNotBundled}, apiErrorWithDetail("cli_unavailable", "bundled inferyard CLI not found")
	}
	standalonePath := windowsCanonicalStandalonePath(env)
	if isWindowsStandaloneFile(standalonePath, bundledPath) != takeover {
		return inspectPlatformCLILink(env), Conflict("cli_link_conflict")
	}
	userPath, _, err := env.ReadUserPath()
	if err != nil {
		return inspectPlatformCLILink(env), apiErrorWithDetail("internal_error", fmt.Sprintf("read user PATH: %v", err))
	}
	linkDir := filepath.Dir(bundledPath)
	if !isDirInWindowsPath(linkDir, userPath) {
		if updated, changed := mergeWindowsUserPath(userPath, linkDir); changed {
			if err := env.WriteUserPath(updated); err != nil {
				return inspectPlatformCLILink(env), apiErrorWithDetail("internal_error", fmt.Sprintf("update user PATH: %v", err))
			}
		}
	}
	if takeover {
		if err := os.Remove(standalonePath); err != nil && !os.IsNotExist(err) {
			return inspectPlatformCLILink(env), apiErrorWithDetail("internal_error", fmt.Sprintf("remove standalone CLI %s: %v", standalonePath, err))
		}
	}
	return inspectPlatformCLILink(env), nil
}

func installPlatformCLILink(env CLILinkEnv) (CLILinkStatus, *ApiError) {
	return applyWindowsCLILink(env, false)
}
func takeoverPlatformCLILink(env CLILinkEnv) (CLILinkStatus, *ApiError) {
	return applyWindowsCLILink(env, true)
}
func repairPlatformCLILinkIfNeeded(CLILinkEnv) (bool, CLILinkStatus) { return false, CLILinkStatus{} }
