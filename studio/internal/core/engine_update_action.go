package core

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"inferyard/internal/engine"
	"inferyard/internal/engines"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core/version"
	"inferyard/studio/internal/l10n"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func sanitizeEngineUpdateOutName(prefix, version string) string {
	var b strings.Builder
	b.WriteString(prefix)
	trimmed := strings.TrimSpace(version)
	if prefix == "llama-cpp-prism" && len(trimmed) >= len("prism-") && strings.EqualFold(trimmed[:len("prism-")], "prism-") {
		trimmed = strings.TrimSpace(trimmed[len("prism-"):])
	}
	if trimmed != "" {
		b.WriteByte('-')
		for _, r := range trimmed {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
				b.WriteRune(r)
			} else {
				b.WriteByte('-')
			}
		}
	}
	out := strings.Trim(b.String(), "-._")
	if out == "" || !ValidDownloadName(out) {
		return prefix
	}
	return out
}

func engineUpdateDisplayTitle(familyID, engineName string) string {
	if drv, ok := engine.Lookup(familyID); ok {
		if name := strings.TrimSpace(drv.Meta().DisplayName); name != "" {
			return name
		}
	}
	if title, ok := map[string]string{
		"llama-cpp": "llama.cpp", "polystrata": "PolyStrata", "strata": "Strata", "mlx-lm": "mlx-lm", "omlx": "oMLX", "vllm": "vLLM", "ninfer": "NInfer",
	}[familyID]; ok {
		return title
	}
	return cmp.Or(strings.TrimSpace(engineName), familyID)
}

func engineUpdateManualRequiredErr() *ApiError {
	return &ApiError{Code: "engine_update_manual_required", Message: l10n.TR("core.engine_update.err.manual_required")}
}

func readPolystrataBackend(dir string) string {
	for _, sub := range polystrataBuildJSONSubpaths() {
		raw, err := os.ReadFile(filepath.Join(dir, sub))
		if err != nil {
			continue
		}
		var doc struct {
			Backend string `json:"backend"`
		}
		if json.Unmarshal(raw, &doc) == nil {
			if b := strings.ToLower(strings.TrimSpace(doc.Backend)); b == "cuda" || b == "hip" || b == "metal" {
				return b
			}
		}
	}
	return "auto"
}

func pathWithinRel(base, target string) bool {
	if base == "" || base == "." || !filepath.IsAbs(target) {
		return false
	}
	rel, err := filepath.Rel(base, target)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (s *Service) isEngineActiveLocked(engineName string, entry registryEntry) bool {
	entryExe := filepath.Clean(strings.TrimSpace(resolveEngineExecutablePath(entry)))
	entryPath := filepath.Clean(strings.TrimSpace(entry.path))
	entryInst := filepath.Clean(strings.TrimSpace(entry.installation))
	entryVenv := filepath.Clean(strings.TrimSpace(venvRootFromEntry(entry)))
	matchesPath := func(raw string) bool {
		cand := filepath.Clean(strings.TrimSpace(raw))
		if cand == "" || cand == "." {
			return false
		}
		if (entryExe != "" && cand == entryExe) || (entryPath != "" && cand == entryPath) || (entryInst != "" && cand == entryInst) {
			return true
		}
		return pathWithinRel(entryVenv, cand)
	}
	matchesEntry := func(e *engineEntry) bool {
		return e != nil && isActiveServiceState(e.state.State) && (strings.TrimSpace(e.state.EngineName) == engineName || matchesPath(e.state.Executable) || (e.cmd != nil && matchesPath(e.cmd.Path)))
	}
	for _, svc := range s.services {
		if matchesEntry(svc) {
			return true
		}
	}
	if s.runsActiveLocked() {
		for _, r := range s.runs {
			if r == nil || terminal(r.Task.State) {
				continue
			}
			if r.Task.CandidatePath != nil {
				cand := filepath.Clean(strings.TrimSpace(*r.Task.CandidatePath))
				if (entryPath != "" && cand == entryPath) || (entryInst != "" && cand == entryInst) {
					return true
				}
			}
			if strings.TrimSpace(r.Task.EngineFamily) != "" && strings.EqualFold(r.Task.EngineFamily, entry.engine.Family) {
				return true
			}
		}
	}
	return false
}

func (s *Service) hasActiveVenvUpgradeLocked() bool {
	for _, d := range s.downloads {
		if d != nil && d.Task.Kind == "engine_update" && d.Task.State == "downloading" {
			return true
		}
	}
	return false
}

func (s *Service) isEngineUpgradingLocked(engineName, exePath string) bool {
	cleanExe := filepath.Clean(strings.TrimSpace(exePath))
	for _, d := range s.downloads {
		if d == nil || d.Task.Kind != "engine_update" || d.Task.State != "downloading" {
			continue
		}
		if (engineName != "" && d.Task.OutName == engineName) || (cleanExe != "" && d.Task.OutDir != "" && pathWithinRel(filepath.Clean(d.Task.OutDir), cleanExe)) {
			return true
		}
	}
	return false
}

func engineUpdatingError() *ApiError {
	return &ApiError{Code: "engine_updating", Message: l10n.TR("core.engine_update.err.engine_updating")}
}

func (s *Service) UpdateEngine(engineName string) (DownloadTask, *ApiError) {
	name := strings.TrimSpace(engineName)
	if name == "" {
		return DownloadTask{}, Err("invalid_request")
	}
	info, ok := s.EngineUpdates()[name]
	if !ok {
		return DownloadTask{}, Err("not_found")
	}
	if !info.HasUpdate || info.LatestInstalled {
		return DownloadTask{}, &ApiError{Code: "engine_up_to_date", Message: l10n.TR("core.engine_update.err.up_to_date")}
	}
	reg := s.registry()
	entry, hasEntry := findRegistryEngineByName(reg.engines, name)
	switch info.Action {
	case EngineUpdateActionDownload:
		return s.startDownloadEngineUpdate(name, info, entry, hasEntry, reg.engines)
	case EngineUpdateActionManaged:
		return s.startManagedEngineUpdate(name, info, entry, hasEntry)
	case EngineUpdateActionVenv:
		if info.Family == "mlx-lm" && engineUpdateAtLatest(info) {
			if slices.Contains(info.MissingComponents, "mlx-vlm") {
				return s.RepairMLXVLM(name)
			}
			if slices.Contains(info.MissingComponents, "tiktoken") {
				return s.RepairMLXTiktoken(name)
			}
		}
		return s.startVenvUpdateIfWritable(name, info, entry, hasEntry)
	default:
		return DownloadTask{}, engineUpdateManualRequiredErr()
	}
}

func findRegistryEngineByName(engines []registryEntry, name string) (registryEntry, bool) {
	for _, e := range engines {
		if e.engine.Name == name {
			return e, true
		}
	}
	return registryEntry{}, false
}

func (s *Service) startDownloadEngineUpdate(
	name string, info EngineUpdateInfo, entry registryEntry, hasEntry bool, engines []registryEntry,
) (DownloadTask, *ApiError) {
	if strings.TrimSpace(info.DownloadURL) == "" {
		return DownloadTask{}, engineUpdateManualRequiredErr()
	}
	if existing, found := s.activeEngineDownloadForURL(info.DownloadURL); found {
		return existing, nil
	}
	prefix := "llama-cpp"
	if strings.EqualFold(info.Distribution, "PrismML") {
		prefix = "llama-cpp-prism"
	}
	var replaced *replacedEngineTarget
	if hasEntry && entry.installation == "" {
		replaced = s.resolveReplacedManagedBinaryTarget(name, entry, engines)
	}
	displayName := fmt.Sprintf("%s · %s", engineUpdateDisplayTitle(info.Family, name), info.LatestVersion)
	return s.createEngineDownloadTask(info.DownloadURL, "", sanitizeEngineUpdateOutName(prefix, info.LatestVersion), displayName, info.AssetBytes, replaced)
}

func (s *Service) startManagedEngineUpdate(
	name string, info EngineUpdateInfo, entry registryEntry, hasEntry bool,
) (DownloadTask, *ApiError) {
	switch info.Family {
	case "strata":
		return s.startStrataEngineUpdate(name, info, entry, hasEntry)
	case "polystrata":
		return s.startPolystrataEngineUpdate(name, info, entry, hasEntry)
	default:
		return DownloadTask{}, engineUpdateManualRequiredErr()
	}
}

func (s *Service) startPolystrataEngineUpdate(
	name string, info EngineUpdateInfo, entry registryEntry, hasEntry bool,
) (DownloadTask, *ApiError) {
	if strings.TrimSpace(info.DownloadURL) == "" || strings.TrimSpace(info.PrebuiltURL) == "" {
		return DownloadTask{}, engineUpdateManualRequiredErr()
	}
	var dataDir, backend string
	var replaced *replacedEngineTarget
	if hasEntry && entry.installation != "" {
		declWorkDir, declDataDir := readPolystrataInstallDirs(entry.installation)
		instDir := cmp.Or(strings.TrimSpace(declWorkDir), filepath.Dir(entry.installation))
		backend = readPolystrataBackend(instDir)
		if !isReadOnlyEnginePath(entry.rawPath, entry.path, s.paths) {
			dataDir = strings.TrimSpace(declDataDir)
			if dataDir == "" || !filepath.IsAbs(dataDir) {
				dataDir = existingPolystrataDataDir(instDir)
			}
			replaced = s.resolveReplacedManagedPolystrataTarget(name, entry)
		}
	}
	return s.createPolystrataSetup(PolystrataSetupRequest{
		EngineOnly: true, DisplayVersion: info.LatestVersion, Source: info.DownloadURL,
		PrebuiltSource: info.PrebuiltURL, PrebuiltSHA256: info.PrebuiltSHA256, DataDir: dataDir, Backend: backend,
	}, sanitizeEngineUpdateOutName("polystrata", info.LatestVersion), replaced, nil)
}

func (s *Service) startStrataEngineUpdate(
	name string, info EngineUpdateInfo, entry registryEntry, hasEntry bool,
) (DownloadTask, *ApiError) {
	if strings.TrimSpace(info.DownloadURL) == "" || !isHex64(info.ArchiveSHA256) {
		return DownloadTask{}, engineUpdateManualRequiredErr()
	}
	var dataDir string
	var replaced *replacedEngineTarget
	if hasEntry && entry.installation != "" && !isReadOnlyEnginePath(entry.rawPath, entry.path, s.paths) {
		_, declDataDir := readInstallationDirs(entry.installation)
		dataDir = strings.TrimSpace(declDataDir)
		replaced = s.resolveReplacedManagedStrataTarget(name, entry)
	}
	return s.CreateStrataSetup(StrataSetupRequest{
		DisplayVersion: info.LatestVersion, TerminalURL: info.DownloadURL, TerminalSHA256: info.ArchiveSHA256,
		FeedURL: strataFeedURL(info.DownloadURL), DataDir: dataDir,
	}, replaced)
}

func (s *Service) startVenvUpdateIfWritable(
	name string, info EngineUpdateInfo, entry registryEntry, hasEntry bool,
) (DownloadTask, *ApiError) {
	if !hasEntry {
		return DownloadTask{}, Err("not_found")
	}
	if isReadOnlyEnginePath(entry.rawPath, entry.path, s.paths) {
		return DownloadTask{}, engineUpdateManualRequiredErr()
	}
	venvPython, pkg := venvPythonPath(entry), venvPackageInstallName(info.Family)
	if venvPython == "" || (pkg == "" && len(info.WheelURLs) == 0) {
		return DownloadTask{}, engineUpdateManualRequiredErr()
	}
	return s.startVenvEngineUpgrade(name, entry, info, venvPython, pkg)
}

func (s *Service) activeEngineDownloadForURL(sourceURL string) (DownloadTask, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.downloads {
		if d.Task.Kind == "engine" && d.Task.State == "downloading" && d.Task.SourceUrl == sourceURL {
			return clone(d.Task), true
		}
	}
	return DownloadTask{}, false
}

func (s *Service) startVenvEngineUpgrade(engineName string, entry registryEntry, info EngineUpdateInfo, venvPython, pkg string) (DownloadTask, *ApiError) {
	title := engineUpdateDisplayTitle(info.Family, engineName)
	displayName := fmt.Sprintf("%s · %s", title, info.LatestVersion)
	if info.InstalledVersion != "" && info.LatestVersion != "" {
		displayName = fmt.Sprintf("%s · %s -> %s", title, info.InstalledVersion, info.LatestVersion)
	}
	return s.startVenvEngineUpgradeWithDisplayName(engineName, entry, info, venvPython, pkg, displayName)
}

func (s *Service) startVenvEngineUpgradeWithDisplayName(engineName string, entry registryEntry, info EngineUpdateInfo, venvPython, pkg, displayName string) (DownloadTask, *ApiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if apiErr := s.admitDownloadLocked(); apiErr != nil {
		return DownloadTask{}, apiErr
	}
	if s.isEngineActiveLocked(engineName, entry) {
		return DownloadTask{}, &ApiError{Code: "engine_in_use", Message: l10n.TR("core.engine_update.err.engine_in_use")}
	}
	for _, existing := range s.downloads {
		if existing.Task.Kind == "engine_update" && existing.Task.State == "downloading" && existing.Task.OutName == engineName {
			return clone(existing.Task), nil
		}
	}

	ctx, cancel := context.WithCancel(s.ctx)
	d := &downloadEntry{
		Task: DownloadTask{
			Kind: "engine_update", DisplayName: displayName, TaskId: uuid(), State: "downloading", Stage: "preparing_uv",
			SourceUrl: info.ReleaseURL, OutName: engineName, OutDir: venvRootFromEntry(entry),
			Step: ptr(1), StepTotal: ptr(len(VenvEngineUpdateStages)), StartedAt: now(),
		},
		cancel: cancel,
	}
	advanceDownloadProgress(&d.Task, d.Task)
	s.downloads = append(s.downloads, d)
	s.Bus.Publish("download.state", map[string]any{"task": clone(d.Task)})
	s.postSetupWG.Add(1)
	go s.runVenvEngineUpgrade(ctx, d, entry, info, venvPython, pkg)
	return clone(d.Task), nil
}

func (s *Service) resolveLocalMLXRepairTarget(engineName string) (string, registryEntry, EngineAsset, string, *ApiError) {
	name := strings.TrimSpace(engineName)
	if name == "" {
		return "", registryEntry{}, EngineAsset{}, "", Err("invalid_request")
	}
	reg := s.registry()
	entry, hasEntry := findRegistryEngineByName(reg.engines, name)
	if !hasEntry {
		return "", registryEntry{}, EngineAsset{}, "", Err("not_found")
	}
	familyID := version.NormalizeCatalogFamilyID(entry.engine.Family, entry.family, entry.engine.Name, entry.path)
	if familyID != "mlx-lm" || isReadOnlyEnginePath(entry.rawPath, entry.path, s.paths) {
		return "", registryEntry{}, EngineAsset{}, "", engineUpdateManualRequiredErr()
	}
	venvPython := venvPythonPath(entry)
	if venvPython == "" {
		return "", registryEntry{}, EngineAsset{}, "", engineUpdateManualRequiredErr()
	}
	return name, entry, entry.publicEngine(), venvPython, nil
}

// RepairMLXVLM installs the pinned mlx-vlm wheel into an existing local mlx-lm
// virtual environment in place, reusing the active-engine safety guard and venv
// upgrade runner, then refreshes assets and triggers engine verification.
func (s *Service) RepairMLXVLM(engineName string) (DownloadTask, *ApiError) {
	name, entry, pub, venvPython, apiErr := s.resolveLocalMLXRepairTarget(engineName)
	if apiErr != nil {
		return DownloadTask{}, apiErr
	}
	if engines.MLXVLMVersionSatisfied(DetectLocalEngineMLXVLMVersion(pub)) {
		return DownloadTask{}, &ApiError{Code: "engine_up_to_date", Message: l10n.TR("core.engine_update.err.up_to_date")}
	}
	installedVer := cmp.Or(readVenvPackageVersion(entry, "mlx-lm"), strings.TrimSpace(pub.Version), provisioning.MLXLMVersion)
	info := EngineUpdateInfo{
		Engine:           name,
		Family:           "mlx-lm",
		InstalledVersion: installedVer,
		LatestVersion:    installedVer,
		ReleaseURL:       "https://pypi.org/project/mlx-vlm/" + provisioning.MLXVLMVersion + "/",
		WheelURLs:        provisioning.MLXVLMRepairWheelURLs(),
		Packages:         provisioning.MLXVLMRepairPackages(),
		Action:           EngineUpdateActionVenv,
	}
	displayName := fmt.Sprintf("mlx-lm · mlx-vlm %s", provisioning.MLXVLMVersion)
	return s.startVenvEngineUpgradeWithDisplayName(name, entry, info, venvPython, "mlx-lm", displayName)
}

// RepairMLXTiktoken installs tiktoken into an existing local mlx-lm virtual
// environment in place when missing, reusing the active-engine safety guard
// and venv upgrade runner.
func (s *Service) RepairMLXTiktoken(engineName string) (DownloadTask, *ApiError) {
	name, entry, pub, venvPython, apiErr := s.resolveLocalMLXRepairTarget(engineName)
	if apiErr != nil {
		return DownloadTask{}, apiErr
	}
	venvRoot := cmp.Or(
		venvRootFromEntry(entry),
		engines.VenvRootFromExecutable(entry.installation),
		engines.VenvRootFromExecutable(venvPython),
	)
	if venvRoot != "" && engines.HasVenvPackage(venvRoot, "tiktoken") {
		return DownloadTask{}, &ApiError{Code: "engine_up_to_date", Message: l10n.TR("core.engine_update.err.up_to_date")}
	}
	installedVer := cmp.Or(readVenvPackageVersion(entry, "mlx-lm"), strings.TrimSpace(pub.Version), provisioning.MLXLMVersion)
	info := EngineUpdateInfo{
		Engine:           name,
		Family:           "mlx-lm",
		InstalledVersion: installedVer,
		LatestVersion:    installedVer,
		ReleaseURL:       "https://pypi.org/project/tiktoken/",
		Packages:         provisioning.ManagedVenvInstallPackages("mlx-lm"),
		Action:           EngineUpdateActionVenv,
	}
	return s.startVenvEngineUpgradeWithDisplayName(name, entry, info, venvPython, "mlx-lm", "mlx-lm · tiktoken")
}
