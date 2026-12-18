package core

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"inferyard/internal/engines"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	installationCheckTimeout = 5 * time.Minute
	maxInstallationBytes     = 1 << 20
	engineDetectTimeout      = 30 * time.Second
)

var validLocalEngineFamilies = []string{"llama-cpp", "mlx-lm", "omlx", "vllm", "polystrata", "strata", "ninfer"}

type InitLocalEngineRequest struct {
	Family           string   `json:"family"`
	Executable       string   `json:"executable"`
	WorkingDirectory string   `json:"working_directory,omitempty"`
	RuntimeRoots     []string `json:"runtime_roots,omitempty"`
	DataDir          string   `json:"data_dir,omitempty"`
}

func localInstallationReason(reason string) string {
	switch reason {
	case "local_engine_requires_darwin_arm64", "local_engine_platform_unsupported",
		"local_engine_json_unreadable", "local_engine_absolute_path_required", "local_engine_locator_missing",
		"local_engine_runtime_root_invalid", "local_engine_cwd_invalid", "local_engine_executable_invalid",
		"local_engine_data_dir_polystrata_only",
		"local_engine_data_dir_invalid", "local_engine_polystrata_server_missing",
		"local_engine_polystrata_layout_invalid", "local_engine_polystrata_engine_missing",
		"local_engine_installation_unreadable", "local_engine_non_regular_asset", "local_engine_directory_symlink",
		"local_engine_python_venv_required", "local_engine_python_probe_failed",
		"local_engine_runtime_changed_during_hash", "local_engine_runtime_unreadable",
		"local_engine_runtime_invalid", "local_engine_runtime_changed", "local_engine_python_import_path_invalid",
		"local_engine_import_root_undeclared", "local_engine_python_entrypoint_invalid",
		"local_engine_python_entrypoint_missing", "local_engine_mapping_unverified",
		"local_engine_macho_unreadable", "local_engine_mapped_library_closure_unverified":
		return reason
	default:
		return "local_engine_installation_ineligible"
	}
}

func installationBytes(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxInstallationBytes {
		return nil, errors.New("invalid installation file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info, err = f.Stat(); err != nil || !info.Mode().IsRegular() || info.Size() > maxInstallationBytes {
		return nil, errors.New("invalid installation file")
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxInstallationBytes+1))
	if err != nil || len(raw) > maxInstallationBytes {
		return nil, errors.New("invalid installation file")
	}
	return raw, nil
}

func installationKey(path string) string {
	raw, err := installationBytes(path)
	if err != nil {
		return "installation|unreadable"
	}
	hash := sha256.Sum256(raw)
	return "installation|" + hex.EncodeToString(hash[:])
}

func installationEntries(paths []string) []registryEntry {
	entries := make([]registryEntry, 0, len(paths))
	seen := make(map[string]struct{}, len(paths))
	for _, raw := range paths {
		if !filepath.IsAbs(raw) || strings.ContainsRune(raw, 0) {
			continue
		}
		path, err := canonical(raw)
		if err != nil {
			continue
		}
		key := path
		if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
			key = strings.ToLower(path)
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		family, displayName := "local", ""
		if display, ok := readInstallationDecl(path); ok && slices.Contains(validLocalEngineFamilies, display.Family) {
			family = display.Family
			switch {
			case family == "polystrata":
				displayName = polystrataInstallationDisplayName(path, display.WorkingDirectory)
			case family == "llama-cpp":
				displayName = llamaCppInstallationDisplayName(path, display.Version, display.Executable, display.WorkingDirectory)
			case filepath.Base(path) == "installation.json":
				displayName = localInstallationDisplayName(path, family, display.Version, display.WorkingDirectory)
			}
		} else if filepath.Base(path) == "installation.json" {
			displayName = localInstallationDisplayName(path, family, "", "")
		}
		entries = append(entries, registryEntry{
			path: path, rawPath: raw, installation: path, family: family, displayName: displayName,
			source: l10n.TR("core.registry.source.local_installation"), modified: installationModified(path),
		})
	}
	return entries
}

func installationModified(path string) time.Time {
	if info, err := os.Stat(path); err == nil {
		return info.ModTime()
	}
	return time.Time{}
}

func installationFamilyDisplayName(family string) string {
	switch family {
	case "mlx-lm":
		return "mlx-lm"
	case "omlx":
		return "oMLX"
	case "vllm":
		return "vLLM"
	case "llama-cpp":
		return "llama.cpp"
	case "polystrata":
		return "PolyStrata"
	case "strata":
		return "Strata"
	case "ninfer":
		return "NInfer"
	default:
		return family
	}
}

func localInstallationVersionLabel(instPath, family, declVersion, workingDir string) string {
	for _, root := range uniqueCleanPaths([]string{filepath.Dir(instPath), strings.TrimSpace(workingDir)}) {
		if receipt, ok := readManagedEngineReceipt(root); ok && strings.TrimSpace(receipt.Version) != "" {
			ver := strings.TrimSpace(receipt.Version)
			if receipt.InstallMode == managedEngineVenvInstallMode {
				return cmp.Or(readVenvPackageVersion(registryEntry{path: instPath, installation: instPath, family: family}, family), ver)
			}
			return ver
		}
	}
	if ver := strings.TrimSpace(declVersion); ver != "" {
		return ver
	}
	if family == "vllm" || family == "mlx-lm" || family == "omlx" {
		return readVenvPackageVersion(registryEntry{path: instPath, installation: instPath, family: family}, family)
	}
	return ""
}

func localInstallationDisplayName(instPath, family, declVersion, workingDir string) string {
	title := installationFamilyDisplayName(family)
	if ver := localInstallationVersionLabel(instPath, family, declVersion, workingDir); ver != "" {
		return title + " · " + ver
	}
	slug := filepath.Base(filepath.Clean(cmp.Or(strings.TrimSpace(workingDir), filepath.Dir(instPath))))
	if slug != "" && slug != "." && slug != string(filepath.Separator) &&
		!strings.EqualFold(slug, family) && !strings.EqualFold(slug, title) &&
		!slices.Contains([]string{"engines", "engine", "bin", "venv"}, strings.ToLower(slug)) {
		return title + " · " + slug
	}
	return title
}

func installationPath(path string) (string, *ApiError) {
	if path == "" || strings.ContainsRune(path, 0) {
		return "", Err("invalid_request")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", Err("invalid_request")
	}
	resolved, err := canonical(absolute)
	if err != nil {
		return "", Err("local_engine_installation_unreadable")
	}
	return resolved, nil
}

func (s *Service) RegisterEngineInstallation(ctx context.Context, path string) (SettingsResponse, *ApiError) {
	return s.registerEngineInstallationForDownload(ctx, path, nil)
}

func (s *Service) registerEngineInstallationForDownload(ctx context.Context, path string, d *downloadEntry) (SettingsResponse, *ApiError) {
	ctx = normalizeProgressCtx(ctx)
	path, failure := installationPath(path)
	if failure != nil {
		return SettingsResponse{}, failure
	}
	key := installationKey(path)
	if key == "installation|unreadable" {
		return SettingsResponse{}, Err("local_engine_installation_unreadable")
	}
	cliKey, checkGen := s.captureCheckGeneration()
	ctx, cancel := context.WithTimeout(ctx, installationCheckTimeout)
	defer cancel()
	result, failure := checkInstallationDirect(ctx, currentCheckEngine(), path)
	if failure != nil {
		return SettingsResponse{}, failure
	}
	if !result.Eligible {
		return SettingsResponse{}, Err(str(result.Reason))
	}
	s.settingsMu.Lock()
	var resp SettingsResponse
	var saveErr *ApiError
	switch {
	case ctx.Err() != nil:
		saveErr = Err("cancelled")
	case installationKey(path) != key:
		saveErr = Err("local_engine_installation_changed")
	case d != nil && !s.sealDownloadCommit(ctx, d):
		saveErr = Err("cancelled")
	default:
		u := s.userSettings()
		if slices.Contains(u.EngineInstallations, path) {
			resp = s.Settings()
		} else {
			u.EngineInstallations = append(u.EngineInstallations, path)
			resp, saveErr = s.saveSettings(u)
		}
		if saveErr != nil && d != nil {
			s.unsealDownloadCommit(d)
		}
	}
	s.settingsMu.Unlock()
	if saveErr != nil {
		return SettingsResponse{}, saveErr
	}
	s.cacheInstallationCheck(cliKey, checkGen, path, key, result)
	return resp, nil
}

func (s *Service) RemoveEngineInstallation(path string) (SettingsResponse, *ApiError) {
	path, failure := installationPath(path)
	if failure != nil {
		return SettingsResponse{}, failure
	}
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	u := s.userSettings()
	u.EngineInstallations = slices.DeleteFunc(u.EngineInstallations, func(p string) bool { return p == path })
	pruneDefaultEngines(&u, path)
	return s.saveSettings(u)
}

func (s *Service) InvalidateEngineChecks() {
	s.checkMu.Lock()
	s.checkGeneration++
	s.checks, s.checkInflight, s.checkSupported = map[string]engineCheckEntry{}, map[string]bool{}, true
	s.checkMutSeq.Add(1)
	s.checkMu.Unlock()
	s.evictRegistryCache()
	s.VerifyEngines()
}

func (s *Service) DetectLocalEngines(ctx context.Context) (inferyard.EngineDetectResult, *ApiError) {
	ctx = normalizeProgressCtx(ctx)
	if ctx.Err() != nil {
		return inferyard.EngineDetectResult{}, Err("cancelled")
	}
	cmdCtx, cancel := context.WithTimeout(ctx, engineDetectTimeout)
	defer cancel()
	execRes, err := detectLocalEngines(cmdCtx, engines.DetectOptions{})
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return inferyard.EngineDetectResult{}, Err("cancelled")
	}
	if err != nil || execRes == nil {
		return inferyard.EngineDetectResult{}, &ApiError{Code: "engine_detect_error", Message: l10n.TR("core.local_engine.err.detect_failed")}
	}
	return parseDetectLocalEnginesResult(ctx, cmdCtx, execRes)
}

func engineSlugFromExecutable(executable string) string {
	candidate := filepath.Base(executable)
	if filepath.Base(filepath.Dir(executable)) == "bin" {
		if grand := filepath.Base(filepath.Dir(filepath.Dir(executable))); grand != "" && grand != "." && grand != string(filepath.Separator) {
			candidate = grand
		}
	}
	var b strings.Builder
	for _, r := range candidate {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	if slug := strings.Trim(b.String(), "-."); slug != "" && ValidDownloadName(slug) {
		return slug
	}
	return "engine"
}

func nextInstallationFilePath(workspace, family, executable string) (string, *ApiError) {
	if workspace == "" {
		return "", Conflict("settings_incomplete")
	}
	dir, err := Resolve(workspace, "engine-installations")
	if err != nil {
		return "", Err("invalid_request")
	}
	if os.MkdirAll(dir, 0700) != nil {
		return "", Err("internal_error")
	}
	slug := engineSlugFromExecutable(executable)
	for i := 1; i <= 1000; i++ {
		name := family + "-" + slug + ".json"
		if i > 1 {
			name = family + "-" + slug + "-" + strconv.Itoa(i) + ".json"
		}
		path, err := Resolve(workspace, filepath.Join("engine-installations", name))
		if err != nil {
			return "", Err("invalid_request")
		}
		if _, err := os.Lstat(path); os.IsNotExist(err) {
			return path, nil
		} else if err != nil {
			return "", Err("internal_error")
		}
	}
	return "", Err("output_name_exhausted")
}

func isValidAbsCleanPath(p string) bool {
	return p != "" && filepath.IsAbs(p) && !strings.ContainsRune(p, 0)
}

type validatedInitLocalEngine struct {
	family       string
	executable   string
	workingDir   string
	dataDir      string
	runtimeRoots []string
}

func validateInitLocalEngineRequest(req InitLocalEngineRequest) (validatedInitLocalEngine, *ApiError) {
	v := validatedInitLocalEngine{
		family:     strings.TrimSpace(req.Family),
		executable: strings.TrimSpace(req.Executable),
		workingDir: strings.TrimSpace(req.WorkingDirectory),
		dataDir:    strings.TrimSpace(req.DataDir),
	}
	if !slices.Contains(validLocalEngineFamilies, v.family) || !isValidAbsCleanPath(v.executable) || (v.workingDir != "" && !isValidAbsCleanPath(v.workingDir)) {
		return validatedInitLocalEngine{}, Err("invalid_request")
	}
	if v.dataDir != "" {
		if !inferyard.IsStrataServerFamily(v.family) {
			return validatedInitLocalEngine{}, &ApiError{Code: "local_engine_data_dir_polystrata_only", Message: l10n.TR("core.local_engine.err.data_dir_polystrata_only")}
		}
		if !isValidAbsCleanPath(v.dataDir) {
			return validatedInitLocalEngine{}, Err("invalid_request")
		}
	}
	for _, root := range req.RuntimeRoots {
		trimmed := strings.TrimSpace(root)
		if !isValidAbsCleanPath(trimmed) {
			return validatedInitLocalEngine{}, Err("invalid_request")
		}
		v.runtimeRoots = append(v.runtimeRoots, trimmed)
	}
	return v, nil
}

func (s *Service) InitAndRegisterLocalEngine(ctx context.Context, req InitLocalEngineRequest) (SettingsResponse, *ApiError) {
	ctx = normalizeProgressCtx(ctx)
	v, failure := validateInitLocalEngineRequest(req)
	if failure != nil {
		return SettingsResponse{}, failure
	}
	workspace := workspaceRoot(s.userSettings())
	if workspace == nil || strings.TrimSpace(*workspace) == "" {
		return SettingsResponse{}, Conflict("settings_incomplete")
	}
	outPath, failure := nextInstallationFilePath(*workspace, v.family, v.executable)
	if failure != nil {
		return SettingsResponse{}, failure
	}
	parsed, apiErr := runInitEngineInstallation(ctx, engines.InitInstallationOptions{
		Family:           v.family,
		Executable:       v.executable,
		OutPath:          outPath,
		WorkingDirectory: v.workingDir,
		RuntimeRoots:     v.runtimeRoots,
		DataDir:          v.dataDir,
	}, l10n.TR("core.local_engine.err.init_invalid_response"))
	if apiErr != nil {
		return SettingsResponse{}, apiErr
	}
	return s.RegisterEngineInstallation(ctx, parsed.Out)
}
