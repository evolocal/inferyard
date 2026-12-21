//go:build windows

package core

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var sendMessageTimeoutW = windows.NewLazySystemDLL("user32.dll").NewProc("SendMessageTimeoutW")

func installPlatformCLILink(env CLILinkEnv) (CLILinkStatus, *ApiError) {
	return applyWindowsCLILink(env, false)
}
func takeoverPlatformCLILink(env CLILinkEnv) (CLILinkStatus, *ApiError) {
	return applyWindowsCLILink(env, true)
}
func repairPlatformCLILinkIfNeeded(CLILinkEnv) (bool, CLILinkStatus) { return false, CLILinkStatus{} }

func readPlatformUserPath() (string, bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, "Environment", registry.QUERY_VALUE)
	if err != nil {
		return "", false, pick(errors.Is(err, registry.ErrNotExist), error(nil), err)
	}
	defer func() { _ = k.Close() }()
	val, _, err := k.GetStringValue("Path")
	return pickStr(err == nil, val, ""), err == nil, pick(errors.Is(err, registry.ErrNotExist), error(nil), err)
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
	if strings.Contains(entry, "%") {
		if expanded, err := registry.ExpandString(entry); err == nil && strings.TrimSpace(expanded) != "" {
			return expanded
		}
	}
	return entry
}
func isDirInWindowsPath(targetDir, rawPath string) bool {
	return strings.TrimSpace(targetDir) != "" && slices.ContainsFunc(splitPathList(rawPath, "windows"), func(e string) bool {
		return samePathKey(e, targetDir, "windows", canonicalPathKey) || samePathKey(expandWindowsPathEntry(e), targetDir, "windows", canonicalPathKey)
	})
}
func windowsStandalone(env CLILinkEnv, bundledPath string) (string, bool) {
	lad := strings.TrimSpace(env.LocalAppData())
	p := pickStr(lad != "", filepath.Join(lad, "inferyard", "bin", "inferyard.exe"), "")
	linfo, err := os.Lstat(p)
	return p, p != "" && err == nil && linfo.Mode().IsRegular() && !sameCLITarget(p, bundledPath, "windows")
}
func inspectPlatformCLILink(env CLILinkEnv) CLILinkStatus {
	bundledPath := findBundledCLI(env)
	if bundledPath == "" {
		return CLILinkStatus{State: CLILinkNotBundled}
	}
	linkDir, procPath := filepath.Dir(bundledPath), env.PathEnv()
	userPath, _, _ := env.ReadUserPath()
	standalonePath, hasStandalone := windowsStandalone(env, bundledPath)
	var extra *CLIConflictEntry
	if hasStandalone {
		extra = &CLIConflictEntry{Path: standalonePath, ResolvedPath: cliResolvedPath(standalonePath), Kind: "standalone", CanTakeover: true}
	}
	status := CLILinkStatus{BundledPath: bundledPath, LinkPath: bundledPath, InPATH: isDirInWindowsPath(linkDir, userPath) || isDirInWindowsPath(linkDir, procPath)}
	activeResolved := scanCLIPathEntries(env, &status, "inferyard.exe", []string{procPath, userPath}, expandWindowsPathEntry, extra, func(cand string) (bool, string, bool) {
		return false, pickStr(hasStandalone && samePathKey(cand, standalonePath, "windows", linkLocationKey), "standalone", ""), hasStandalone && samePathKey(cand, standalonePath, "windows", linkLocationKey)
	})
	switch {
	case (status.ActivePath != "" && !sameCLITarget(activeResolved, bundledPath, "windows")) || hasStandalone:
		status.State = CLILinkConflict
	case status.InPATH:
		status.State, status.ActivePath = CLILinkLinked, pickStr(status.ActivePath != "", status.ActivePath, bundledPath)
	default:
		status.State, status.PathExportHint = CLILinkNotInstalled, fmt.Sprintf(`$env:PATH = "%s;$env:PATH"`, linkDir)
	}
	return status
}
func applyWindowsCLILink(env CLILinkEnv, takeover bool) (CLILinkStatus, *ApiError) {
	bundledPath := findBundledCLI(env)
	if bundledPath == "" {
		return CLILinkStatus{State: CLILinkNotBundled}, apiErrorWithDetail("cli_unavailable", "bundled inferyard CLI not found")
	}
	standalonePath, hasStandalone := windowsStandalone(env, bundledPath)
	if hasStandalone != takeover {
		return inspectPlatformCLILink(env), Conflict("cli_link_conflict")
	}
	userPath, _, err := env.ReadUserPath()
	if err != nil {
		return inspectPlatformCLILink(env), apiErrorWithDetail("internal_error", fmt.Sprintf("read user PATH: %v", err))
	}
	if linkDir := filepath.Dir(bundledPath); !isDirInWindowsPath(linkDir, userPath) {
		if normTarget := normalizeWindowsPathEntry(linkDir); normTarget != "" {
			parts := slices.DeleteFunc(strings.Split(userPath, ";"), func(p string) bool { return strings.TrimSpace(p) == "" })
			if !slices.ContainsFunc(parts, func(p string) bool { return strings.EqualFold(normalizeWindowsPathEntry(p), normTarget) }) {
				if err := env.WriteUserPath(strings.Join(append(parts, normTarget), ";")); err != nil {
					return inspectPlatformCLILink(env), apiErrorWithDetail("internal_error", fmt.Sprintf("update user PATH: %v", err))
				}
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
