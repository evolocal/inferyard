package main

import (
	"os"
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
	exePath, resolvedPath := resolveCurrentExecutable()
	managedBy := detectInstallOwnership(resolvedPath, runtime.GOOS, effectiveVersion(), installSource, pathIsNonDir)
	return installInfo{
		ExecutablePath: exePath,
		ResolvedPath:   resolvedPath,
		ManagedBy:      managedBy,
	}
}

func resolveCurrentExecutable() (string, string) {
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
	return exePath, resolvedPath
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
	norm := normalizeSlashPath(resolvedPath)
	if norm == "" {
		return false
	}
	if strings.Contains(strings.ToLower(norm), "/inferyard studio dev.app/") {
		return true
	}
	segments := splitSlashSegments(norm)
	for i, seg := range segments {
		segLower := strings.ToLower(seg)
		if strings.HasPrefix(segLower, "go-build") {
			return true
		}
		if segLower == "build" && i > 0 {
			parent := joinSlashPrefix(resolvedPath, segments[:i], goos)
			if exists(joinOSPath(parent, "go.mod", goos)) ||
				exists(joinOSPath(joinOSPath(parent, "studio", goos), "VERSION", goos)) {
				return true
			}
			if i > 1 && strings.EqualFold(segments[i-1], "studio") {
				grandparent := joinSlashPrefix(resolvedPath, segments[:i-1], goos)
				if exists(joinOSPath(grandparent, "go.mod", goos)) {
					return true
				}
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
		lower := strings.ToLower(normalizeSlashPath(resolvedPath))
		if strings.Contains(lower, "/inferyard studio.app/contents/macos/") ||
			strings.Contains(lower, "/inferyard studio.app/contents/resources/bin/") {
			return true
		}
		return exists(joinOSPath(dir, "inferyard-studio", goos))
	case "linux":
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

func splitPathListForOS(pathEnv, goos string) []string {
	sep := ":"
	if goos == "windows" {
		sep = ";"
	}
	var out []string
	for _, d := range strings.Split(pathEnv, sep) {
		if d = strings.TrimSpace(d); d != "" {
			out = append(out, d)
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

func normalizeSlashPath(p string) string {
	return strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
}

func splitSlashSegments(norm string) []string {
	var out []string
	for _, part := range strings.Split(norm, "/") {
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func joinSlashPrefix(orig string, segments []string, goos string) string {
	if len(segments) == 0 {
		return ""
	}
	sep := "/"
	if goos == "windows" {
		sep = `\`
	}
	norm := normalizeSlashPath(orig)
	switch {
	case strings.HasPrefix(norm, "//"):
		return sep + sep + strings.Join(segments, sep)
	case strings.HasPrefix(norm, "/"):
		return sep + strings.Join(segments, sep)
	default:
		return strings.Join(segments, sep)
	}
}

func osDirName(p, goos string) string {
	if goos != "windows" {
		return filepath.Dir(p)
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
		return filepath.Base(p)
	}
	clean := strings.TrimRight(strings.ReplaceAll(p, "/", `\`), `\`)
	if idx := strings.LastIndex(clean, `\`); idx >= 0 {
		return clean[idx+1:]
	}
	return clean
}

func joinOSPath(dir, elem, goos string) string {
	if goos != "windows" {
		return filepath.Join(dir, elem)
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
