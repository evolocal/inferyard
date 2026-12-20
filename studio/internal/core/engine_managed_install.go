package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"inferyard/internal/engines"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core/sysproxy"
	"inferyard/studio/internal/core/version"
	"inferyard/studio/internal/l10n"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

const (
	managedEngineDefinition      = "inferyard-managed-engine.v1"
	managedEngineReceiptName     = ".inferyard-managed-engine.json"
	managedEngineVenvInstallMode = "managed_venv"
)

type ManagedEngineInstallRequest struct {
	Family         string `json:"family"`
	ReleaseID      string `json:"release_id"`
	BuildID        string `json:"build_id"`
	TargetPlatform string `json:"target_platform,omitempty"`
}

type managedEngineReceipt struct {
	Definition  string `json:"definition"`
	Family      string `json:"family"`
	Version     string `json:"version"`
	ReleaseID   string `json:"release_id"`
	BuildID     string `json:"build_id"`
	InstallMode string `json:"install_mode"`
	SourceURL   string `json:"source_url"`
	InstalledAt string `json:"installed_at"`
}

var (
	managedEngineFindUV        = findCompatibleUV
	managedEngineDownloadUV    = downloadUV
	managedEngineCommandOutput = installCommandOutput
)

func managedEngineTargetPlatform(req ManagedEngineInstallRequest) string {
	return cmp.Or(strings.TrimSpace(req.TargetPlatform), runtime.GOOS+"/"+runtime.GOARCH)
}

func managedEngineBuild(req ManagedEngineInstallRequest) (EngineFamilyCatalog, EngineRelease, EnginePlatformBuild, *ApiError) {
	platform := managedEngineTargetPlatform(req)
	family, ok := DefaultEngineCatalog().FamilyByID(strings.TrimSpace(req.Family))
	if !ok {
		return EngineFamilyCatalog{}, EngineRelease{}, EnginePlatformBuild{}, Err("invalid_request")
	}
	for _, release := range family.ReleasesForPlatform(platform, false) {
		if release.ID != strings.TrimSpace(req.ReleaseID) {
			continue
		}
		for _, build := range release.Builds {
			if build.ID == strings.TrimSpace(req.BuildID) && build.CanManagedVenvInstallOn(platform) {
				return family, release, build, nil
			}
		}
	}
	return EngineFamilyCatalog{}, EngineRelease{}, EnginePlatformBuild{}, Err("invalid_request")
}

func managedEngineOutputName(family EngineFamilyCatalog, release EngineRelease) string {
	var b strings.Builder
	for _, r := range family.ID + "-" + strings.TrimPrefix(release.Version, "v") {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	if name := strings.Trim(b.String(), ".-"); ValidDownloadName(name) {
		return name
	}
	return family.ID
}

func managedEngineRequestFromTask(task DownloadTask) (ManagedEngineInstallRequest, bool) {
	parts := strings.Split(task.RequestedSourceUrl, ":")
	if task.Kind != "engine" || len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return ManagedEngineInstallRequest{}, false
	}
	return ManagedEngineInstallRequest{Family: parts[0], ReleaseID: parts[1], BuildID: parts[2]}, true
}

func managedEngineSourceURL(release EngineRelease, build EnginePlatformBuild) string {
	if build.ManagedSpec != nil && len(build.ManagedSpec.WheelURLs) > 0 {
		return build.ManagedSpec.WheelURLs[0]
	}
	return cmp.Or(build.PrimaryURL(), release.ReleaseURL)
}

func (s *Service) CreateManagedEngineInstall(ctx context.Context, req ManagedEngineInstallRequest) (DownloadTask, *ApiError) {
	return s.createManagedEngineInstallWithRetry(ctx, req, nil)
}

func (s *Service) createManagedEngineInstallWithRetry(ctx context.Context, req ManagedEngineInstallRequest, retry *downloadRetrySpec) (DownloadTask, *ApiError) {
	if isProvisioningCancelled(ctx, nil) {
		return DownloadTask{}, Err("cancelled")
	}
	if managedEngineTargetPlatform(req) != runtime.GOOS+"/"+runtime.GOARCH {
		return DownloadTask{}, Err("invalid_request")
	}
	family, release, build, failure := managedEngineBuild(req)
	if failure != nil {
		return DownloadTask{}, failure
	}
	u, root, failure := s.prepareDownloadEnv("engine")
	if failure != nil {
		return DownloadTask{}, failure
	}
	sourceURL, identity := managedEngineSourceURL(release, build), family.ID+":"+release.ID+":"+build.ID
	s.mu.Lock()
	defer s.mu.Unlock()
	if isProvisioningCancelled(ctx, nil) {
		return DownloadTask{}, Err("cancelled")
	}
	if existing, err := s.admitDownloadWithRetryLocked(retry); err != nil || existing.TaskId != "" {
		return existing, err
	}
	retryOf := retryTaskID(retry)
	if existing, found := s.activeDownloadMatchLocked(retryOf, "engine", root, sourceURL, identity); found {
		return existing, nil
	}
	outName, outDir, _, _, failure := s.resolveOutputWithRetryLocked(root, "engine", u, sourceURL, "", managedEngineOutputName(family, release), retry)
	if failure != nil {
		return DownloadTask{}, failure
	}
	taskCtx, cancel := context.WithCancel(cmp.Or[context.Context](s.ctx, context.Background()))
	d := &downloadEntry{Task: DownloadTask{
		Kind: "engine", DisplayName: family.Name + " · " + release.Version, TaskId: uuid(),
		State: "downloading", Stage: "preparing_uv", SourceUrl: sourceURL, RequestedSourceUrl: identity,
		OutName: outName, OutDir: outDir, Step: ptr(1), StepTotal: ptr(4), StartedAt: now(),
	}, cancel: cancel, retryOf: retryOf}
	snap := s.registerDownloadLocked(d)
	go s.runManagedEngineInstall(taskCtx, d, family, release, build)
	return snap, nil
}

func managedEnginePython(venvDir string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(venvDir, "Scripts", "python.exe")
	}
	return filepath.Join(venvDir, "bin", "python3")
}

func (s *Service) runManagedEngineCommand(ctx context.Context, path string, args ...string) *ApiError {
	out, err := s.runTrackedCommandOutput(ctx, managedEngineCommandOutput, path, args...)
	if err == nil {
		return nil
	}
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return Err("cancelled")
	}
	apiErr := Err("engine_install_failed")
	apiErr.Message = l10n.TR("core.managed_engine.err.command_failed")
	if tail := summarizeLogTail(string(out), 8); tail != "" {
		apiErr.Details = map[string]any{"log_tail": tail}
	} else if detail := sanitizeErrorDetail(err.Error()); detail != "" {
		apiErr.Details = map[string]any{"detail": detail}
	}
	return apiErr
}

func (s *Service) initManagedEngineInstallation(ctx context.Context, family, installDir, venvDir string, d *downloadEntry) (string, *ApiError) {
	installationPath := filepath.Join(installDir, "installation.json")
	parsed, apiErr := runInitEngineInstallation(ctx, engines.InitInstallationOptions{
		Family:           family,
		Executable:       managedEnginePython(venvDir),
		OutPath:          installationPath,
		WorkingDirectory: installDir,
		RuntimeRoots:     []string{venvDir},
	}, "")
	if apiErr != nil {
		return "", apiErr
	}
	if !sameInstallationOutPath(parsed.Out, installationPath) {
		return "", Err("engine_init_invalid_response")
	}
	if _, failure := s.registerEngineInstallationForDownload(ctx, installationPath, d); failure != nil {
		return "", failure
	}
	return installationPath, nil
}

func (s *Service) cleanupPartialManagedInstall(outDir string) {
	info, err := os.Lstat(outDir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return
	}
	enginesRoot := workspaceEnginesRoot(s.userSettings(), s.paths)
	if enginesRoot == "" {
		return
	}
	canonOut, err := canonical(outDir)
	if err != nil {
		return
	}
	if _, ok := strictlyInsideAnyRoot(canonOut, []string{enginesRoot}); ok {
		_ = os.RemoveAll(canonOut)
		_ = removeEngineManifestEntry(canonOut)
	}
}

func (s *Service) ensureManagedEngineUV(ctx context.Context, toolsDir string) (string, *ApiError) {
	if !s.beginExec() {
		return "", Err("cancelled")
	}
	uvPath, _ := managedEngineFindUV(ctx, toolsDir)
	s.execWG.Done()
	if uvPath != "" {
		return uvPath, nil
	}
	return managedEngineDownloadUV(ctx, toolsDir)
}

func (s *Service) runManagedEngineInstall(ctx context.Context, d *downloadEntry, family EngineFamilyCatalog, release EngineRelease, build EnginePlatformBuild) {
	defer d.cancel()
	ctx = sysproxy.WithInstallProxy(ctx, s.downloadProxy())
	ctx = withInstallDownloadSource(ctx, s.DownloadSource())
	uvPath, failure := s.ensureManagedEngineUV(ctx, filepath.Join(filepath.Dir(s.settingsPath), "tools"))
	if failure != nil || ctx.Err() != nil {
		s.finishManagedEngineInstall(ctx, d, "", failure)
		return
	}
	if err := os.MkdirAll(d.Task.OutDir, 0o700); err != nil {
		s.finishManagedEngineInstall(ctx, d, "", Err("internal_error"))
		return
	}
	s.setManagedEngineStage(d, "creating_venv", 2)
	venvDir := filepath.Join(d.Task.OutDir, "venv")
	if failure := s.runManagedEngineCommand(ctx, uvPath, "venv", "--python", cmp.Or(strings.TrimSpace(build.ManagedSpec.Python), "3.12"), venvDir); failure != nil || ctx.Err() != nil {
		s.cleanupPartialManagedInstall(d.Task.OutDir)
		s.finishManagedEngineInstall(ctx, d, "", failure)
		return
	}
	s.setManagedEngineStage(d, "installing_packages", 3)
	wheelSpecs, wheelCleanup, failure := s.stageManagedInstallWheels(ctx, build.ManagedSpec.WheelURLs)
	if wheelCleanup != nil {
		defer wheelCleanup()
	}
	if failure != nil || ctx.Err() != nil {
		s.cleanupPartialManagedInstall(d.Task.OutDir)
		s.finishManagedEngineInstall(ctx, d, "", failure)
		return
	}
	args := append([]string{"pip", "install", "--python", managedEnginePython(venvDir)}, wheelSpecs...)
	args = append(args, build.ManagedSpec.Packages...)
	installCtx, cancel := context.WithTimeout(withInstallLineSink(ctx, s.managedInstallerSink(d)), 30*time.Minute)
	failure = s.runManagedEngineCommand(installCtx, uvPath, args...)
	cancel()
	if wheelCleanup != nil {
		wheelCleanup()
		wheelCleanup = nil
	}
	if failure != nil || ctx.Err() != nil {
		s.cleanupPartialManagedInstall(d.Task.OutDir)
		s.finishManagedEngineInstall(ctx, d, "", failure)
		return
	}
	receipt := managedEngineReceipt{
		Definition: managedEngineDefinition, Family: family.ID, Version: release.Version, ReleaseID: release.ID,
		BuildID: build.ID, InstallMode: managedEngineVenvInstallMode, SourceURL: managedEngineSourceURL(release, build), InstalledAt: now(),
	}
	if failure := writeManagedEngineReceipt(d.Task.OutDir, receipt); failure != nil || ctx.Err() != nil {
		s.cleanupPartialManagedInstall(d.Task.OutDir)
		s.finishManagedEngineInstall(ctx, d, "", failure)
		return
	}
	s.setManagedEngineStage(d, "registering_engine", 4)
	installationPath, failure := s.initManagedEngineInstallation(ctx, family.ID, d.Task.OutDir, venvDir, d)
	if failure != nil && installationPath == "" {
		s.cleanupPartialManagedInstall(d.Task.OutDir)
	}
	doneOK := s.finishManagedEngineInstall(ctx, d, installationPath, failure)
	if doneOK {
		s.VerifyEngines()
		_ = s.RefreshAssets()
		s.publishEngineUpdatesEvent(false)
	}
}

func (s *Service) stageManagedInstallWheels(ctx context.Context, wheelURLs []string) ([]string, func(), *ApiError) {
	if !provisioning.HasPinnedTier2Wheel(wheelURLs) {
		return wheelURLs, nil, nil
	}
	stageDir, err := os.MkdirTemp("", "inferyard-wheels-*")
	if err != nil {
		return wheelURLs, nil, nil
	}
	cleanup := func() { _ = os.RemoveAll(stageDir) }
	staged, err := provisioning.StagePinnedWheels(ctx, wheelURLs, stageDir, provisioning.StagePinnedWheelsOptions{
		ProxyOrigin: s.downloadProxy(),
	})
	if err == nil {
		return staged, cleanup, nil
	}
	cleanup()
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return nil, nil, Err("cancelled")
	}
	if provisioning.IsWheelStageNetworkError(ctx, err) {
		return wheelURLs, nil, nil
	}
	apiErr := Err("engine_install_failed")
	apiErr.Message = l10n.TR("core.managed_engine.err.command_failed")
	if detail := sanitizeErrorDetail(err.Error()); detail != "" {
		apiErr.Details = map[string]any{"detail": detail}
	}
	return nil, nil, apiErr
}

func (s *Service) finishManagedEngineInstall(ctx context.Context, d *downloadEntry, installationPath string, failure *ApiError) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	d.Task.FinishedAt, d.Task.Stage = ptr(now()), ""
	switch {
	case failure == nil && d.commitSealed:
		d.Task.State, d.Task.Percent, d.Task.InstallationPath, d.Task.EnginePath = "done", ptr(100.0), ptr(installationPath), ptr(installationPath)
		advanceDownloadProgress(&d.Task, d.Task)
	case ctx.Err() != nil || (failure != nil && failure.Code == "cancelled"):
		d.Task.State = "cancelled"
	case failure != nil:
		d.Task.State, d.Task.Error = "failed", failure
	default:
		d.Task.State, d.Task.Percent, d.Task.InstallationPath, d.Task.EnginePath = "done", ptr(100.0), ptr(installationPath), ptr(installationPath)
		advanceDownloadProgress(&d.Task, d.Task)
	}
	doneOK := d.Task.State == "done"
	s.pruneTerminalDownloadsLocked()
	s.Bus.Publish("download.state", map[string]any{"task": clone(d.Task)})
	return doneOK
}

func writeManagedEngineReceipt(installDir string, receipt managedEngineReceipt) *ApiError {
	receiptPath := filepath.Join(installDir, managedEngineReceiptName)
	if isSymlinkPath(installDir) || isSymlinkPath(receiptPath) {
		return Err("internal_error")
	}
	clean, err := sanitizeManagedReceiptForWrite(receipt)
	if err != nil {
		return Err("internal_error")
	}
	raw, err := json.MarshalIndent(clean, "", "  ")
	if err != nil {
		return Err("internal_error")
	}
	if writeFileAtomicPath(receiptPath, append(raw, '\n'), 0o700, 0o600) != nil {
		return Err("internal_error")
	}
	if upsertEngineManifestEntry(installDir, clean) != nil {
		return Err("internal_error")
	}
	return nil
}

func readManagedEngineReceipt(installDir string) (managedEngineReceipt, bool) {
	return readManagedEngineReceiptCached(installDir)
}

func readManagedEngineReceiptUncached(installDir string) (managedEngineReceipt, bool) {
	if entry, ok := readEngineManifestEntry(installDir); ok {
		if managedReceiptHasMissingFields(entry) {
			if legacy, ok := readLegacyEngineFallback(installDir); ok && (legacy.Family == "" || legacy.Family == entry.Family) {
				entry = mergeManagedReceiptMissing(entry, legacy)
			}
		}
		return entry, true
	}
	return readLegacyEngineFallback(installDir)
}

func isSelfContainedEngineInstallation(dir, instPath string) bool {
	decl, ok := readInstallationDecl(instPath)
	if !ok || !slices.Contains(validLocalEngineFamilies, decl.Family) || strings.TrimSpace(decl.Executable) == "" {
		return false
	}
	exe := strings.TrimSpace(decl.Executable)
	if !filepath.IsAbs(exe) {
		exe = filepath.Join(dir, exe)
	}
	if _, err := os.Stat(exe); err != nil {
		return false
	}
	canonDir, err := canonical(dir)
	if err != nil {
		return false
	}
	canonExeParent, err := canonical(filepath.Dir(exe))
	return err == nil && (sameFileOrPath(canonDir, canonExeParent) || withinCanonicalDir(canonDir, canonExeParent))
}

func populateFallbackVenvMetadata(entry *registryEntry, insideWS bool) {
	if entry.installation == "" || (entry.family != "vllm" && entry.family != "mlx-lm" && entry.family != "omlx") {
		return
	}
	if entry.engine.Version == "" {
		entry.engine.Version = readVenvPackageVersion(*entry, entry.family)
	}
	if insideWS && isSelfContainedEngineInstallation(filepath.Dir(entry.path), entry.path) {
		entry.engine.Managed, entry.engine.InstallMode = true, managedEngineVenvInstallMode
	}
}

func shouldDiscoverEngineInstallation(dir, path string) bool {
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	receipt, managed := readManagedEngineReceipt(dir)
	if managed && (receipt.InstallMode == managedEngineVenvInstallMode || receipt.Family == "ninfer") {
		return true
	}
	return hasPolystrataRuntimeReceipt(dir) || hasStrataRuntimeReceipt(dir) || isSelfContainedEngineInstallation(dir, path)
}

func discoverManagedEngineInstallations(root string) []string {
	if strings.TrimSpace(root) == "" {
		return nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var out []string
	for _, entry := range entries {
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		dir := filepath.Join(root, entry.Name())
		path := filepath.Join(dir, "installation.json")
		if shouldDiscoverEngineInstallation(dir, path) {
			out = append(out, path)
		}
	}
	return out
}

func managedBinaryReceipt(sourceURL string) managedEngineReceipt {
	sourceURL = sanitizeReceiptSourceURL(sourceURL)
	receipt := managedEngineReceipt{
		Definition: managedEngineDefinition, Family: "llama-cpp", InstallMode: "binary", SourceURL: sourceURL, InstalledAt: now(),
	}
	for _, family := range DefaultEngineCatalog().Families() {
		for _, release := range family.Releases {
			for _, build := range release.Builds {
				if build.AcquireMode == EngineAcquireDirect && build.PrimaryURL() == sourceURL {
					receipt.Family, receipt.Version, receipt.ReleaseID, receipt.BuildID = family.ID, release.Version, release.ID, build.ID
					return receipt
				}
			}
		}
	}
	if tag := cmp.Or(version.ExtractTagFromReleaseURL(sourceURL), version.ExtractRawTagFromReleaseURL(sourceURL)); tag != "" {
		receipt.Version = tag
	}
	lowerURL := strings.ToLower(sourceURL)
	if strings.Contains(lowerURL, "prismml-eng/llama.cpp") || strings.Contains(lowerURL, "ggml-org/llama.cpp") {
		receipt.Family = "llama-cpp"
	} else if strings.Contains(lowerURL, "kvmem/kvmem") {
		receipt.Family = "ninfer"
	}
	return receipt
}
