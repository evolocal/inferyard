package main

import (
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	installOwnershipStudio     = "studio"
	installOwnershipStandalone = "standalone"
	installOwnershipDev        = "dev"
)

type installInfo struct {
	ExecutablePath string `json:"executable_path"`
	ResolvedPath   string `json:"resolved_path"`
	ManagedBy      string `json:"managed_by"`
}

func detectCurrentInstallInfo() installInfo {
	exePath, err := os.Executable()
	if err != nil || strings.TrimSpace(exePath) == "" {
		exePath = os.Args[0]
		if abs, absErr := filepath.Abs(exePath); absErr == nil {
			exePath = abs
		}
	}
	exePath = filepath.Clean(exePath)
	resolvedPath, err := filepath.EvalSymlinks(exePath)
	if err != nil || strings.TrimSpace(resolvedPath) == "" {
		resolvedPath = exePath
	} else {
		resolvedPath = filepath.Clean(resolvedPath)
	}
	return installInfo{
		ExecutablePath: exePath,
		ResolvedPath:   resolvedPath,
		ManagedBy:      detectInstallOwnership(resolvedPath, runtime.GOOS, effectiveVersion(), installSource, pathIsNonDir),
	}
}

func pathIsNonDir(p string) bool {
	if strings.TrimSpace(p) == "" {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func detectInstallOwnership(resolvedPath, goos, ver, buildSource string, exists func(string) bool) string {
	src := strings.ToLower(strings.TrimSpace(buildSource))
	if src == installOwnershipDev || strings.EqualFold(strings.TrimSpace(ver), "dev") {
		return installOwnershipDev
	}
	if src == installOwnershipStudio {
		return installOwnershipStudio
	}
	if exists == nil {
		exists = func(string) bool { return false }
	}
	if isDevBuildPath(resolvedPath, goos, exists) {
		return installOwnershipDev
	}
	if isStudioBundledPath(resolvedPath, goos, exists) {
		return installOwnershipStudio
	}
	return installOwnershipStandalone
}

func isDevBuildPath(resolvedPath, goos string, exists func(string) bool) bool {
	norm := strings.ReplaceAll(strings.TrimSpace(resolvedPath), `\`, "/")
	if norm == "" {
		return false
	}
	if strings.Contains(strings.ToLower(norm), "/inferyard studio dev.app/") {
		return true
	}
	prefix := ""
	switch {
	case strings.HasPrefix(norm, "//"):
		prefix = "//"
	case strings.HasPrefix(norm, "/"):
		prefix = "/"
	}
	var segs []string
	for _, part := range strings.Split(norm, "/") {
		if part != "" {
			segs = append(segs, part)
		}
	}
	joinPrefix := func(n int) string {
		p := prefix + strings.Join(segs[:n], "/")
		if goos == "windows" {
			return strings.ReplaceAll(p, "/", `\`)
		}
		return p
	}
	for i, seg := range segs {
		low := strings.ToLower(seg)
		if strings.HasPrefix(low, "go-build") {
			return true
		}
		if low == "build" && i > 0 {
			parent := joinPrefix(i)
			if exists(joinOSPath(parent, "go.mod", goos)) || exists(joinOSPath(joinOSPath(parent, "studio", goos), "VERSION", goos)) {
				return true
			}
			if i > 1 && strings.EqualFold(segs[i-1], "studio") && exists(joinOSPath(joinPrefix(i-1), "go.mod", goos)) {
				return true
			}
		}
	}
	return false
}

func isStudioBundledPath(resolvedPath, goos string, exists func(string) bool) bool {
	if strings.TrimSpace(resolvedPath) == "" {
		return false
	}
	dir := osDirName(resolvedPath, goos)
	switch goos {
	case "darwin":
		low := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(resolvedPath), `\`, "/"))
		if strings.Contains(low, "/inferyard studio.app/contents/macos/") || strings.Contains(low, "/inferyard studio.app/contents/resources/bin/") {
			return true
		}
		return exists(joinOSPath(dir, "inferyard-studio", goos))
	case "windows":
		if exists(joinOSPath(dir, "inferyard-studio.exe", goos)) {
			return true
		}
		if strings.EqualFold(osBaseName(dir, goos), "bin") {
			parent := osDirName(dir, goos)
			return parent != "" && parent != dir && exists(joinOSPath(parent, "inferyard-studio.exe", goos))
		}
		return false
	default:
		return exists(joinOSPath(dir, "inferyard-studio", goos))
	}
}

func knownStudioPathsForOS(goos, homeDir, localAppData, programFiles string, extra []string, ignoreSystem bool) []string {
	out := append([]string{}, extra...)
	if ignoreSystem {
		return out
	}
	switch goos {
	case "darwin":
		out = append(out,
			"/Applications/InferYard Studio.app/Contents/MacOS/inferyard",
			"/Applications/InferYard Studio.app/Contents/Resources/bin/inferyard",
		)
		if homeDir != "" {
			out = append(out,
				filepath.Join(homeDir, "Applications", "InferYard Studio.app", "Contents", "MacOS", "inferyard"),
				filepath.Join(homeDir, "Applications", "InferYard Studio.app", "Contents", "Resources", "bin", "inferyard"),
			)
		}
	case "windows":
		if localAppData != "" {
			out = append(out, filepath.Join(localAppData, "Programs", "InferYard Studio", "bin", "inferyard.exe"))
		}
		if programFiles != "" {
			out = append(out, filepath.Join(programFiles, "InferYard Studio", "bin", "inferyard.exe"))
		}
	case "linux":
		if homeDir != "" {
			out = append(out, filepath.Join(homeDir, ".local", "bin", "inferyard"))
		}
	}
	return out
}

func canonicalCompareKey(p, goos string) string {
	clean := filepath.Clean(strings.TrimSpace(p))
	if clean == "." || clean == "" {
		return ""
	}
	if goos == "windows" || goos == "darwin" {
		return strings.ToLower(clean)
	}
	return clean
}

func osDirName(p, goos string) string {
	if goos != "windows" {
		return path.Dir(p)
	}
	clean := strings.TrimRight(strings.ReplaceAll(p, "/", `\`), `\`)
	idx := strings.LastIndex(clean, `\`)
	switch {
	case idx < 0:
		return "."
	case idx == 0:
		return `\`
	case idx == 2 && len(clean) >= 2 && clean[1] == ':':
		return clean[:3]
	default:
		return clean[:idx]
	}
}

func osBaseName(p, goos string) string {
	if goos != "windows" {
		return path.Base(p)
	}
	clean := strings.TrimRight(strings.ReplaceAll(p, "/", `\`), `\`)
	if idx := strings.LastIndex(clean, `\`); idx >= 0 {
		return clean[idx+1:]
	}
	return clean
}

func joinOSPath(dir, elem, goos string) string {
	if goos != "windows" {
		return path.Join(dir, elem)
	}
	if dir == "" || dir == "." {
		return elem
	}
	return strings.TrimRight(dir, `\/`) + `\` + strings.TrimLeft(elem, `\/`)
}

func cliBinaryNameForOS(goos string) string {
	if goos == "windows" {
		return "inferyard.exe"
	}
	return "inferyard"
}
