package core

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"inferyard/internal/engines"
	"inferyard/studio/internal/core/version"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

type binaryVersionCacheEntry struct {
	key     string
	version string
}

func (s *Service) probeInstalledBinaryVersion(ctx context.Context, entry registryEntry, familyID string, allowProbe bool) string {
	if familyID != "llama-cpp" && familyID != "omlx" {
		return ""
	}
	binPath := resolveEngineExecutablePath(entry)
	if binPath == "" {
		return ""
	}
	if cached, ok := s.cachedBinaryVersion(binPath); ok {
		return cached
	}
	if !allowProbe {
		return ""
	}
	if familyID == "omlx" {
		return s.probeOMLXVersion(ctx, binPath)
	}
	return s.probeLlamaServerVersion(ctx, binPath)
}

func (s *Service) extractInstalledVersion(ctx context.Context, entry registryEntry, familyID string, allowProbe bool) string {
	if familyID == "" {
		familyID = version.NormalizeCatalogFamilyID(entry.engine.Family, entry.family, entry.engine.Name, entry.path)
	}
	if familyID == "llama-cpp" {
		if ver := readLlamaPrepareSourceVersion(entry); ver != "" {
			return ver
		}
	}
	if familyID == "mlx-lm" || familyID == "vllm" || familyID == "omlx" {
		if ver := readVenvPackageVersion(entry, familyID); ver != "" {
			return ver
		}
	}
	if ver := installedVersionFromRegistryEntry(entry); ver != "" {
		return ver
	}
	return s.probeInstalledBinaryVersion(ctx, entry, familyID, allowProbe)
}

func resolveEngineExecutablePath(entry registryEntry) string {
	if entry.installation != "" {
		if decl, ok := readInstallationDecl(entry.installation); ok && strings.TrimSpace(decl.Executable) != "" {
			return filepath.Clean(strings.TrimSpace(decl.Executable))
		}
	}
	if p := strings.TrimSpace(entry.path); p != "" {
		return filepath.Clean(p)
	}
	return ""
}

func readLlamaPrepareSourceVersion(entry registryEntry) string {
	binPath := resolveEngineExecutablePath(entry)
	if binPath == "" {
		return ""
	}
	dir := filepath.Dir(binPath)
	for _, root := range uniqueCleanPaths([]string{dir, filepath.Dir(dir)}) {
		raw, err := os.ReadFile(filepath.Join(root, "engine-prepare.json"))
		if err != nil {
			continue
		}
		var doc struct {
			SourceURL string `json:"source_url"`
		}
		if json.Unmarshal(raw, &doc) == nil && strings.TrimSpace(doc.SourceURL) != "" {
			if tag := version.ExtractTagFromReleaseURL(doc.SourceURL); tag != "" {
				return tag
			}
		}
	}
	return ""
}

func readVenvPackageVersion(entry registryEntry, familyID string) string {
	venvRoot := venvRootFromEntry(entry)
	pkgNames := venvDistributionNames(familyID)
	if venvRoot == "" || len(pkgNames) == 0 {
		return ""
	}
	for _, siteDir := range venvSitePackagesDirs(venvRoot) {
		entries, err := os.ReadDir(siteDir)
		if err != nil {
			continue
		}
		for _, de := range entries {
			if !de.IsDir() || !strings.HasSuffix(strings.ToLower(de.Name()), ".dist-info") || !distInfoMatches(de.Name(), pkgNames) {
				continue
			}
			if ver := parseDistInfoMetadataVersion(filepath.Join(siteDir, de.Name(), "METADATA")); ver != "" {
				return ver
			}
		}
	}
	return ""
}

func venvDistributionNames(familyID string) []string {
	switch familyID {
	case "mlx-lm":
		return []string{"mlx_lm", "mlx-lm"}
	case "omlx":
		return []string{"omlx"}
	case "vllm":
		return []string{"vllm"}
	default:
		return nil
	}
}

func venvPackageInstallName(familyID string) string {
	if familyID == "mlx-lm" || familyID == "omlx" || familyID == "vllm" {
		return familyID
	}
	return ""
}

func distInfoMatches(dirName string, names []string) bool {
	lower := strings.ToLower(dirName)
	for _, name := range names {
		if strings.HasPrefix(lower, strings.ToLower(name)+"-") {
			return true
		}
	}
	return false
}

func parseDistInfoMetadataVersion(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for i := 0; i < 64 && scanner.Scan(); i++ {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			break
		}
		if strings.HasPrefix(strings.ToLower(line), "version:") {
			return strings.TrimSpace(line[len("version:"):])
		}
	}
	return ""
}

func venvRootFromExecutablePath(enginePath string) string {
	exe := strings.TrimSpace(enginePath)
	if exe == "" {
		return ""
	}
	if strings.EqualFold(filepath.Ext(exe), ".json") {
		decl, ok := readInstallationDecl(exe)
		if !ok || strings.TrimSpace(decl.Executable) == "" {
			return ""
		}
		exe = strings.TrimSpace(decl.Executable)
		if !filepath.IsAbs(exe) {
			exe = filepath.Join(filepath.Dir(enginePath), exe)
		}
	}
	binDir := filepath.Dir(exe)
	if base := strings.ToLower(filepath.Base(binDir)); base == "bin" || base == "scripts" {
		return filepath.Dir(binDir)
	}
	return ""
}

func scanVLLMSiteDir(siteDir string) (hasMetal, hasVLLM bool) {
	entries, err := os.ReadDir(siteDir)
	if err != nil {
		return false, false
	}
	for _, de := range entries {
		if !de.IsDir() {
			continue
		}
		lower := strings.ToLower(de.Name())
		isDistInfo := strings.HasSuffix(lower, ".dist-info")
		if lower == "vllm_metal" || (isDistInfo && distInfoMatches(lower, []string{"vllm_metal", "vllm-metal"})) {
			return true, true
		}
		if lower == "vllm" || (isDistInfo && distInfoMatches(lower, []string{"vllm"})) {
			hasVLLM = true
		}
	}
	return false, hasVLLM
}

func detectVLLMVenvBackendForPlatform(enginePath, platform string) string {
	if platform != "darwin/arm64" {
		return ""
	}
	venvRoot := venvRootFromExecutablePath(enginePath)
	if venvRoot == "" {
		return ""
	}
	hasVLLM := false
	for _, siteDir := range venvSitePackagesDirs(venvRoot) {
		metal, vllm := scanVLLMSiteDir(siteDir)
		if metal {
			return "metal"
		}
		hasVLLM = hasVLLM || vllm
	}
	if hasVLLM {
		return "cpu"
	}
	return ""
}

func venvRootFromEntry(entry registryEntry) string {
	exe := resolveEngineExecutablePath(entry)
	if exe == "" {
		return ""
	}
	binDir := filepath.Dir(exe)
	if base := strings.ToLower(filepath.Base(binDir)); base == "bin" || base == "scripts" {
		return filepath.Dir(binDir)
	}
	return ""
}

func venvPythonPath(entry registryEntry) string {
	venvRoot := venvRootFromEntry(entry)
	if venvRoot == "" {
		return ""
	}
	candidates := []string{filepath.Join(venvRoot, "bin", "python"), filepath.Join(venvRoot, "bin", "python3")}
	if runtime.GOOS == "windows" {
		candidates = []string{filepath.Join(venvRoot, "Scripts", "python.exe"), filepath.Join(venvRoot, "python.exe")}
	}
	for _, cand := range candidates {
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return cand
		}
	}
	if exe := resolveEngineExecutablePath(entry); strings.HasPrefix(strings.ToLower(filepath.Base(exe)), "python") {
		return exe
	}
	return ""
}

func venvSitePackagesDirs(venvRoot string) []string {
	var dirs []string
	addIfDir := func(p string) {
		if info, err := os.Stat(p); err == nil && info.IsDir() {
			dirs = append(dirs, p)
		}
	}
	addIfDir(filepath.Join(venvRoot, "Lib", "site-packages"))
	for _, libDir := range []string{"lib", "lib64"} {
		matches, _ := filepath.Glob(filepath.Join(venvRoot, libDir, "python*", "site-packages"))
		for _, m := range matches {
			addIfDir(m)
		}
	}
	return uniqueCleanPaths(dirs)
}

func binaryFileFingerprint(binPath string) string {
	info, err := os.Stat(binPath)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d:%d", info.Size(), info.ModTime().UnixNano())
}

func (s *Service) cachedBinaryVersion(binPath string) (string, bool) {
	if s == nil || s.engineUpdater == nil {
		return "", false
	}
	fp := binaryFileFingerprint(binPath)
	if fp == "" {
		return "", false
	}
	s.engineUpdater.mu.Lock()
	defer s.engineUpdater.mu.Unlock()
	entry, ok := s.engineUpdater.binaryVersions[binPath]
	return entry.version, ok && entry.key == fp
}

func (s *Service) probeLlamaServerVersion(ctx context.Context, binPath string) string {
	fp := binaryFileFingerprint(binPath)
	if fp == "" {
		return ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	raw, _ := exec.CommandContext(probeCtx, binPath, "--version").CombinedOutput()
	ver := version.ParseLlamaServerVersionOutput(string(raw))
	if s != nil && s.engineUpdater != nil {
		s.engineUpdater.mu.Lock()
		s.engineUpdater.binaryVersions[binPath] = binaryVersionCacheEntry{key: fp, version: ver}
		s.engineUpdater.mu.Unlock()
	}
	return ver
}

func parseOMLXVersionOutput(output string) string {
	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.Contains(strings.ToLower(trimmed), "python") {
			continue
		}
		for _, field := range strings.Fields(trimmed) {
			clean := strings.Trim(field, "(),;:")
			if _, ok := version.ParseSemverVersion(clean); ok {
				return strings.TrimPrefix(clean, "v")
			}
		}
	}
	return ""
}

func (s *Service) probeOMLXVersion(ctx context.Context, binPath string) string {
	if strings.HasPrefix(strings.ToLower(filepath.Base(binPath)), "python") {
		return ""
	}
	fp := binaryFileFingerprint(binPath)
	if fp == "" {
		return ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	raw, _ := exec.CommandContext(probeCtx, binPath, "--version").CombinedOutput()
	ver := parseOMLXVersionOutput(string(raw))
	if s != nil && s.engineUpdater != nil {
		s.engineUpdater.mu.Lock()
		s.engineUpdater.binaryVersions[binPath] = binaryVersionCacheEntry{key: fp, version: ver}
		s.engineUpdater.mu.Unlock()
	}
	return ver
}

func isHomebrewEnginePath(binPath string) bool {
	if strings.TrimSpace(binPath) == "" {
		return false
	}
	candidates := []string{filepath.Clean(binPath)}
	if resolved, err := filepath.EvalSymlinks(binPath); err == nil && resolved != "" {
		candidates = append(candidates, filepath.Clean(resolved))
	}
	for _, cand := range candidates {
		slash := filepath.ToSlash(strings.ToLower(cand))
		if strings.HasPrefix(slash, "/opt/homebrew/") || containsAnySub(slash, "/cellar/llama.cpp/", "/homebrew/cellar/") {
			return true
		}
	}
	return false
}

func detectLlamaDistribution(entry registryEntry, installedVersion, eligRelease string) string {
	for _, sample := range []string{installedVersion, eligRelease, entry.engine.Name, entry.displayName, entry.path, entry.receipt} {
		if strings.Contains(strings.ToLower(sample), "prism") {
			return "PrismML"
		}
	}
	if binPath := resolveEngineExecutablePath(entry); binPath != "" {
		dir := filepath.Dir(binPath)
		for _, root := range uniqueCleanPaths([]string{dir, filepath.Dir(dir)}) {
			if raw, err := os.ReadFile(filepath.Join(root, "engine-prepare.json")); err == nil && strings.Contains(strings.ToLower(string(raw)), "prismml") {
				return "PrismML"
			}
		}
	}
	return "ggml-org"
}

func isCUDAEngineEntry(entry registryEntry) bool {
	if strings.Contains(strings.ToLower(entry.displayName), "cuda") || strings.Contains(strings.ToLower(entry.engine.Name), "cuda") {
		return true
	}
	if entry.receipt != "" {
		if raw, err := os.ReadFile(entry.receipt); err == nil {
			var doc struct {
				Mode string `json:"mode"`
			}
			return json.Unmarshal(raw, &doc) == nil && strings.EqualFold(strings.TrimSpace(doc.Mode), "cuda")
		}
	}
	return false
}

func packageVersionFromMap(pkgs map[string]string, pkgName string) string {
	if len(pkgs) == 0 {
		return ""
	}
	want := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(pkgName)), "_", "-")
	for k, v := range pkgs {
		norm := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(k)), "_", "-")
		if norm == want {
			if trimmed := strings.TrimSpace(v); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func readLocalMLXVLMVersion(entry registryEntry) string {
	venvRoot := cmp.Or(
		venvRootFromEntry(entry),
		engines.VenvRootFromExecutable(entry.installation),
	)
	if venvRoot != "" {
		if v := engines.VenvPackageVersion(venvRoot, "mlx-vlm"); v != "" {
			return v
		}
	}
	return DetectLocalEngineMLXVLMVersion(EngineAsset{Path: entry.path})
}

func localMLXEntryMissingTiktoken(entry registryEntry) bool {
	venvRoot := cmp.Or(
		venvRootFromEntry(entry),
		engines.VenvRootFromExecutable(entry.installation),
	)
	return venvRoot != "" && !engines.HasVenvPackage(venvRoot, "tiktoken")
}

// DetectLocalEngineMLXVLMVersion returns the installed mlx-vlm version for a
// local mlx-lm engine, checking EngineAsset.MLXVLMVersion first and falling
// back to local venv inspection at entry.Path. Never call for remote engines.
func DetectLocalEngineMLXVLMVersion(entry EngineAsset) string {
	if v := strings.TrimSpace(entry.MLXVLMVersion); v != "" {
		return v
	}
	venvRoot := cmp.Or(
		venvRootFromExecutablePath(entry.Path),
		engines.VenvRootFromExecutable(entry.Path),
	)
	if venvRoot == "" {
		return ""
	}
	return engines.VenvPackageVersion(venvRoot, "mlx-vlm")
}

// EngineMLXVLMVersion returns the recorded mlx-vlm version on entry without
// inspecting the local host filesystem.
func EngineMLXVLMVersion(entry EngineAsset) string {
	return strings.TrimSpace(entry.MLXVLMVersion)
}

// EngineHasMLXVLM reports whether eng has mlx-vlm >= MinMLXVLMVersion recorded.
func EngineHasMLXVLM(eng EngineAsset) bool {
	return engines.MLXVLMVersionSatisfied(EngineMLXVLMVersion(eng))
}

// EngineNeedsMLXVLMRepair reports whether eng is an mlx-lm installation missing
// a compatible mlx-vlm (>= MinMLXVLMVersion) package.
func EngineNeedsMLXVLMRepair(entry EngineAsset) bool {
	if !strings.EqualFold(strings.TrimSpace(entry.Family), "mlx-lm") {
		return false
	}
	return !EngineHasMLXVLM(entry)
}
