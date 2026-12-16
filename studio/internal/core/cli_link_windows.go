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

const (
	windowsEnvRegKey      = "Environment"
	windowsEnvPathValue   = "Path"
	hwndBroadcast         = uintptr(0xffff)
	wmSettingChange       = uintptr(0x001a)
	smtoAbortIfHung       = uintptr(0x0002)
	settingChangeTimeout  = uintptr(1000)
)

var (
	user32DLL           = windows.NewLazySystemDLL("user32.dll")
	sendMessageTimeoutW = user32DLL.NewProc("SendMessageTimeoutW")
)

func readPlatformUserPath() (string, bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, windowsEnvRegKey, registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	defer func() { _ = k.Close() }()

	val, _, err := k.GetStringValue(windowsEnvPathValue)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	return val, true, nil
}

func writePlatformUserPath(newVal string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, windowsEnvRegKey, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer func() { _ = k.Close() }()

	if err := k.SetExpandStringValue(windowsEnvPathValue, newVal); err != nil {
		return err
	}
	broadcastWindowsEnvironmentChange()
	return nil
}

func broadcastWindowsEnvironmentChange() {
	envPtr, err := syscall.UTF16PtrFromString("Environment")
	if err != nil {
		return
	}
	var result uintptr
	_, _, _ = sendMessageTimeoutW.Call(
		hwndBroadcast,
		wmSettingChange,
		0,
		uintptr(unsafe.Pointer(envPtr)),
		smtoAbortIfHung,
		settingChangeTimeout,
		uintptr(unsafe.Pointer(&result)),
	)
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
		if sameCanonicalPath(entry, targetDir, "windows") {
			return true
		}
		expanded := expandWindowsPathEntry(entry)
		if expanded != entry && sameCanonicalPath(expanded, targetDir, "windows") {
			return true
		}
	}
	return false
}

func windowsCanonicalStandalonePath(env resolvedCLILinkEnv) string {
	localAppData := strings.TrimSpace(env.localAppData())
	if localAppData == "" {
		return ""
	}
	return filepath.Join(localAppData, "inferyard", "bin", "inferyard.exe")
}

func inspectPlatformCLILink(env resolvedCLILinkEnv) CLILinkStatus {
	bundledPath := findBundledCLI(env)
	if bundledPath == "" {
		return CLILinkStatus{State: CLILinkNotBundled}
	}
	linkPath := bundledPath
	linkDir := filepath.Dir(linkPath)
	standalonePath := windowsCanonicalStandalonePath(env)

	procPath := env.pathEnv()
	userPath, _, _ := env.readUserPath()
	inUserPATH := isDirInWindowsPath(linkDir, userPath)
	inProcPATH := isDirInWindowsPath(linkDir, procPath)
	inPATH := inUserPATH || inProcPATH

	status := CLILinkStatus{
		BundledPath: bundledPath,
		LinkPath:    linkPath,
		InPATH:      inPATH,
	}

	var activeResolved string
	seenEntries := map[string]bool{}
	seenConflicts := map[string]bool{}
	addConflict := func(entry CLIConflictEntry) {
		key := canonicalPathKey(entry.Path, "windows")
		if key == "" || seenConflicts[key] {
			return
		}
		seenConflicts[key] = true
		status.Conflicts = append(status.Conflicts, entry)
	}

	scanPathList := func(rawList string) {
		for _, rawDir := range splitPathList(rawList, "windows") {
			dir := expandWindowsPathEntry(rawDir)
			cand := filepath.Clean(filepath.Join(dir, "inferyard.exe"))
			entryKey := canonicalPathKey(cand, "windows")
			if entryKey == "" || seenEntries[entryKey] {
				continue
			}
			seenEntries[entryKey] = true
			if !regularFileExists(cand) {
				continue
			}
			resolved := evalSymlinksBestEffort(cand)
			if status.ActivePath == "" {
				status.ActivePath = cand
				activeResolved = resolved
			}
			if sameCanonicalPath(resolved, bundledPath, "windows") {
				continue
			}
			isStandalone := standalonePath != "" && sameCanonicalPath(cand, standalonePath, "windows")
			conflictKind := "custom"
			switch {
			case isStandalone:
				conflictKind = "standalone"
			case isStudioBundledTarget(resolved, "windows"):
				conflictKind = "other_studio"
			}
			addConflict(CLIConflictEntry{
				Path:         cand,
				ResolvedPath: resolved,
				Kind:         conflictKind,
				CanTakeover:  isStandalone,
			})
		}
	}

	scanPathList(procPath)
	scanPathList(userPath)

	hasCanonicalStandalone := false
	if standalonePath != "" && regularFileExists(standalonePath) && !sameCanonicalPath(standalonePath, bundledPath, "windows") {
		hasCanonicalStandalone = true
		addConflict(CLIConflictEntry{
			Path:         standalonePath,
			ResolvedPath: evalSymlinksBestEffort(standalonePath),
			Kind:         "standalone",
			CanTakeover:  true,
		})
	}

	shadowed := status.ActivePath != "" && !sameCanonicalPath(activeResolved, bundledPath, "windows")
	switch {
	case shadowed || hasCanonicalStandalone:
		status.State = CLILinkConflict
	case inPATH:
		status.State = CLILinkLinked
		if status.ActivePath == "" {
			status.ActivePath = linkPath
		}
	default:
		status.State = CLILinkNotInstalled
		status.PathExportHint = fmt.Sprintf(`$env:PATH = "%s;$env:PATH"`, linkDir)
	}

	if status.ActivePath != "" && !sameCanonicalPath(activeResolved, bundledPath, "windows") && env.probeVersion != nil {
		status.ActiveVersion = env.probeVersion(context.Background(), status.ActivePath)
	}
	return status
}

func installPlatformCLILink(env resolvedCLILinkEnv) (CLILinkStatus, *ApiError) {
	bundledPath := findBundledCLI(env)
	if bundledPath == "" {
		return CLILinkStatus{State: CLILinkNotBundled}, apiErrorWithDetail("cli_unavailable", "bundled inferyard CLI not found")
	}
	linkDir := filepath.Dir(bundledPath)

	userPath, _, err := env.readUserPath()
	if err != nil {
		return inspectPlatformCLILink(env), apiErrorWithDetail("internal_error", fmt.Sprintf("read user PATH: %v", err))
	}
	if !isDirInWindowsPath(linkDir, userPath) {
		updated, changed := mergeWindowsUserPath(userPath, linkDir)
		if changed {
			if err := env.writeUserPath(updated); err != nil {
				return inspectPlatformCLILink(env), apiErrorWithDetail("internal_error", fmt.Sprintf("update user PATH: %v", err))
			}
		}
	}

	if standalonePath := windowsCanonicalStandalonePath(env); standalonePath != "" &&
		regularFileExists(standalonePath) &&
		!sameCanonicalPath(standalonePath, bundledPath, "windows") {
		if err := os.Remove(standalonePath); err != nil && !os.IsNotExist(err) {
			return inspectPlatformCLILink(env), apiErrorWithDetail("internal_error", fmt.Sprintf("remove standalone CLI %s: %v", standalonePath, err))
		}
	}

	return inspectPlatformCLILink(env), nil
}

func repairPlatformCLILinkIfNeeded(env resolvedCLILinkEnv) (bool, CLILinkStatus) {
	return false, inspectPlatformCLILink(env)
}
