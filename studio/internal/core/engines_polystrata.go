package core

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"inferyard/internal/catalog"
	"inferyard/internal/enginecatalog"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
	"inferyard/internal/supervisor/proctree"
	"inferyard/studio/internal/core/sysproxy"
	"inferyard/studio/internal/core/version"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	ManagedStrataInstallMode, strataGitHubRepo = "strata", "Niko1221/Strata"
	maxBuildJSONBytes, maxStrataConfigBytes    = 64 << 10, 16 << 20
)

var (
	polystrataDefaultSourceURL, polystrataDefaultSourceBytes, polystrataDefaultSourceSHA256, polystrataPinnedTag = provisioning.DefaultPolystrataSourceURL, provisioning.DefaultPolystrataSourceBytes, provisioning.DefaultPolystrataSourceSHA256, provisioning.PolystrataPinnedTag
)

type (
	PolystrataSetupRequest struct {
		EngineOnly     bool   `json:"engine_only,omitempty"`
		DisplayVersion string `json:"display_version,omitempty"`
		Family         string `json:"family,omitempty"`
		Model          string `json:"model,omitempty"`
		Context        int    `json:"context,omitempty"`
		Backend        string `json:"backend,omitempty"`
		ModelSource    string `json:"model_source,omitempty"`
		GGUFPath       string `json:"gguf_path,omitempty"`
		Source         string `json:"source,omitempty"`
		PrebuiltSource string `json:"prebuilt_source,omitempty"`
		PrebuiltSHA256 string `json:"prebuilt_sha256,omitempty"`
		OutName        string `json:"out_name,omitempty"`
		DataDir        string `json:"data_dir,omitempty"`
	}
	PolystrataModelRequest struct {
		CatalogID    string `json:"catalog_id,omitempty"`
		Title        string `json:"title,omitempty"`
		Family       string `json:"family"`
		Model        string `json:"model"`
		Context      int    `json:"context,omitempty"`
		Backend      string `json:"backend,omitempty"`
		ModelSource  string `json:"model_source,omitempty"`
		Installation string `json:"installation,omitempty"`
		DataDir      string `json:"data_dir,omitempty"`
		TotalBytes   int64  `json:"total_bytes,omitempty"`
	}
	StrataSetupRequest struct {
		DisplayVersion string `json:"display_version,omitempty"`
		TerminalURL    string `json:"terminal_url,omitempty"`
		TerminalSHA256 string `json:"terminal_sha256,omitempty"`
		FeedURL        string `json:"feed_url,omitempty"`
		OutName        string `json:"out_name,omitempty"`
		DataDir        string `json:"data_dir,omitempty"`
	}
	strataRuntimeReceipt struct {
		Definition      string `json:"definition"`
		Source          string `json:"source"`
		ArchiveSHA256   string `json:"archive_sha256"`
		Feed            string `json:"feed"`
		ReleaseVersion  string `json:"release_version"`
		TerminalVersion string `json:"terminal_version"`
	}
	polystrataPrebuiltSpec struct {
		Platform, Backend, Filename, URL, SHA256 string
		Bytes                                    int64
	}
	installationDecl struct {
		Family           string   `json:"family"`
		Version          string   `json:"version"`
		Executable       string   `json:"executable"`
		WorkingDirectory string   `json:"working_directory"`
		DataDir          string   `json:"data_dir"`
		RuntimeRoots     []string `json:"runtime_roots"`
	}
	assetFileSize struct {
		path string
		size int64
	}
	polystrataDedupeScope struct {
		dataDirs, coveredDirs []string
		coveredFiles          map[string]bool
	}
	polystrataManagedScope struct{ installDirs, dataDirs []string }
	strataConfigFile       struct {
		Exe, Cwd                                     string
		Args                                         []string `json:"args"`
		Context                                      *int64   `json:"context"`
		full, resolved, declFamily, workDir, dataDir string
		rawMap                                       map[string]any
	}
	protectedPolystrataRefs struct {
		fileInfos           []os.FileInfo
		files, dirs, cfgs   []string
		seenFiles, seenDirs map[string]bool
		unreadable          bool
	}
	polystrataModelDeletePlan struct {
		configPath                            string
		dataDirs, protectedPaths, files, dirs []string
		reclaimableBytes                      int64
		preservedShared, preservedExternal    bool
	}
	polystrataModelDeleteInput struct {
		rawCfgPath, canonCfgPath string
		models                   []ModelAsset
	}
)

var (
	polystrataArchiveTagPattern   = regexp.MustCompile(`(?i)/archive/(?:refs/tags/)?([^/]+?)(?:\.tar\.gz|\.tgz|\.zip)$`)
	strataReleaseDir              = regexp.MustCompile(`^strata-v(\d+(?:\.\d+)+)$`)
	polystrataVenvPythonName      = regexp.MustCompile(`(?i)^python(3(\.\d+)?)?(\.exe)?$`)
	polystrataPythonTargetName    = regexp.MustCompile(`(?i)^python(\d+(\.\d+)*)?(\.exe)?$`)
	polystrataBenchSamplePrefixes = []string{"docs/bench-results/", "bench/results/", "terminal/bench/results/"}
	polystrataBackends            = map[string]string{"metal": "metal", "apple": "metal", "cuda": "cuda", "nvidia": "cuda", "hip": "hip", "rocm": "hip", "amd": "hip"}
)

func pick[T any](cond bool, a, b T) T {
	if cond {
		return a
	}
	return b
}
func defaultPolystrataPrebuilt(plat string) (polystrataPrebuiltSpec, bool) {
	_, rel, ok := enginecatalog.Active().Track("polystrata")
	if !ok {
		return polystrataPrebuiltSpec{}, false
	}
	b, found := rel.FindBuild(strings.TrimSpace(plat), "")
	if !found {
		return polystrataPrebuiltSpec{}, false
	}
	art, hasArt := b.PrimaryArtifact()
	if !hasArt {
		return polystrataPrebuiltSpec{}, false
	}
	return polystrataPrebuiltSpec{
		Platform: b.Platform, Backend: b.Backend, Filename: art.Filename,
		URL: art.URL, SHA256: art.SHA256, Bytes: art.Bytes,
	}, true
}
func isHex64(v string) bool {
	s := strings.TrimSpace(strings.ToLower(v))
	return len(s) == 64 && !strings.ContainsFunc(s, func(r rune) bool { return !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) })
}
func matchPolystrataPrebuiltAsset(assets []remoteReleaseAsset, platform, backend string) (remoteReleaseAsset, bool) {
	plat, b := strings.TrimSpace(platform), strings.ToLower(strings.TrimSpace(backend))
	for _, a := range assets {
		name := strings.ToLower(cmp.Or(strings.TrimSpace(a.Name), path.Base(strings.TrimSpace(a.URL))))
		isTar := strings.HasSuffix(name, ".tar.gz") || strings.HasSuffix(name, ".tgz")
		if b != "hip" && b != "rocm" && strings.TrimSpace(a.URL) != "" && ((plat == "darwin/arm64" && strings.HasPrefix(name, "strata-poly-macos-arm64-") && isTar) || (plat == "linux/amd64" && strings.HasPrefix(name, "strata-poly-linux-x64-cuda") && !containsAnySub(name, "-hip-", "-rocm-") && isTar) || (plat == "windows/amd64" && strings.HasPrefix(name, "strata-poly-windows-x64-") && !containsAnySub(name, "-hip-", "-rocm-") && strings.HasSuffix(name, ".zip"))) {
			return a, true
		}
	}
	return remoteReleaseAsset{}, false
}
func strataTerminalArtifact(platform string) (EngineArtifact, bool) {
	_, rel, ok := enginecatalog.Active().Track("strata")
	if !ok {
		return EngineArtifact{}, false
	}
	b, found := rel.FindBuild(strings.TrimSpace(platform), "")
	if !found {
		return EngineArtifact{}, false
	}
	art, hasArt := b.PrimaryArtifact()
	if !hasArt {
		return EngineArtifact{}, false
	}
	return EngineArtifact{
		Role: art.Role, Label: l10n.TR("core.engine_catalog.artifact.strata_terminal"),
		Version: rel.Version, Filename: art.Filename,
		URL: art.URL, Bytes: art.Bytes, SHA256: art.SHA256,
	}, true
}
func matchStrataTerminalAsset(assets []remoteReleaseAsset, platform string) (best remoteReleaseAsset, ok bool) {
	marker := map[string]string{"darwin/arm64": "macos-arm64", "linux/amd64": "linux-x86_64", "windows/amd64": "windows-x86_64"}[strings.TrimSpace(platform)]
	parseVer := func(name string) (out []int) {
		for p := range strings.SplitSeq(strings.SplitN(strings.TrimPrefix(strings.ToLower(strings.TrimSpace(name)), "strata-control-"), "-", 2)[0], ".") {
			if n, err := strconv.Atoi(p); err != nil {
				return nil
			} else {
				out = append(out, n)
			}
		}
		return out
	}
	for _, a := range assets {
		if name := strings.ToLower(cmp.Or(strings.TrimSpace(a.Name), path.Base(strings.TrimSpace(a.URL)))); marker != "" && strings.HasPrefix(name, "strata-control-") && (strings.HasSuffix(name, ".tar.gz") || strings.HasSuffix(name, ".zip")) && strings.Contains(name, marker) && (!ok || slices.Compare(parseVer(a.Name), parseVer(best.Name)) > 0) {
			best, ok = a, true
		}
	}
	return best, ok
}
func (s *Service) resolvePolystrataBackend(backend string) string {
	b := strings.ToLower(strings.TrimSpace(backend))
	if b != "" && b != "auto" {
		return b
	}
	snap := s.Device().Snapshot
	if rec, ok := ParseStarterRecommendation(snap); ok {
		for _, c := range append(slices.Clone(rec.Frontier), rec.PolystrataModels...) {
			if det := polystrataBackends[strings.ToLower(strings.TrimSpace(c.Backend))]; c.Engine == "polystrata" && det != "" {
				return det
			}
		}
		if rec.GPU != nil && polystrataBackends[strings.ToLower(strings.TrimSpace(rec.GPU.Vendor))] != "" {
			return polystrataBackends[strings.ToLower(strings.TrimSpace(rec.GPU.Vendor))]
		}
	}
	return cmp.Or(polystrataBackends[strings.ToLower(strings.TrimSpace(catalog.ExtractHardwareProfile(snap).Backend))], b)
}
func validatePolystrataCommon(ctxTokens int, backend, modelSource string, texts, absPaths []string) *ApiError {
	return pick((ctxTokens != 0 && (ctxTokens < 1 || ctxTokens > 524288)) || (backend != "" && !slices.Contains([]string{"auto", "cuda", "hip", "metal"}, backend)) || (modelSource != "" && !slices.Contains([]string{"auto", "huggingface", "modelscope"}, modelSource)) || slices.ContainsFunc(texts, func(v string) bool { return strings.ContainsAny(v, "\x00\r\n") }) || slices.ContainsFunc(absPaths, func(p string) bool { return p != "" && (!filepath.IsAbs(p) || strings.ContainsAny(p, "\x00\r\n")) }), Err("invalid_request"), (*ApiError)(nil))
}
func (s *Service) admitProvisioningLocked(retry *downloadRetrySpec, kinds []string, conflictCode string, match func(*downloadEntry) bool) (DownloadTask, *ApiError) {
	if existing, err := s.admitDownloadWithRetryLocked(retry); err != nil || existing.TaskId != "" {
		return existing, err
	}
	for _, d := range s.downloads {
		if d.Task.State == "downloading" && slices.Contains(kinds, d.Task.Kind) {
			if match(d) {
				return clone(d.Task), nil
			}
			return DownloadTask{}, Conflict(conflictCode)
		}
	}
	return DownloadTask{}, nil
}
func (s *Service) runProvisioningAsync(ctx context.Context, d *downloadEntry, fallbackLog string, cleanupSync bool, prep func() (map[string]any, error)) {
	defer d.cancel()
	details, prepErr := prep()
	if instPath := strings.TrimSpace(mapString(details, "installation_path")); prepErr == nil && instPath != "" {
		s.finishInstalledEngineSetup(ctx, d, instPath, pickStr(cleanupSync, mapString(details, "model_config_path"), ""), pickStr(cleanupSync, mapString(details, "log_path"), ""), cleanupSync)
	} else {
		s.finishProvisioningSetupFailure(ctx, d, prepErr, fallbackLog)
	}
}
func (s *Service) toolsDir() string {
	return pickStr(strings.TrimSpace(s.settingsPath) != "", filepath.Join(filepath.Dir(s.settingsPath), "tools"), "")
}
func (s *Service) resolveUVForSetup(ctx context.Context, allowDownload bool, pipFallbackPython string) (uvPath string, sawIncompat bool, dlErr *ApiError) {
	if ctx = normalizeProgressCtx(ctx); ctx.Err() != nil {
		return "", false, Err("cancelled")
	}
	toolsDir := s.toolsDir()
	if s.beginExec() {
		uvPath, sawIncompat = findUV(ctx, toolsDir, true)
		s.execWG.Done()
	}
	if uvPath == "" && allowDownload && toolsDir != "" && ctx.Err() == nil {
		if pipFallbackPython != "" && s.beginExec() {
			pctx, pcancel := context.WithTimeout(ctx, 5*time.Second)
			cmd := exec.CommandContext(pctx, pipFallbackPython, "-m", "pip", "--version")
			proctree.ConfigureSubprocessGroup(cmd)
			ok := cmd.Run() == nil
			pcancel()
			s.execWG.Done()
			if ok {
				return "", sawIncompat, nil
			}
		}
		uvPath, dlErr = downloadUV(sysproxy.WithInstallProxy(ctx, s.downloadProxy()), toolsDir)
	}
	return uvPath, sawIncompat, dlErr
}
func (s *Service) polystrataUVDir(ctx context.Context, allowDownload bool) string {
	uvPath, sawIncompat, _ := s.resolveUVForSetup(ctx, allowDownload, "")
	if uvPath == "" && sawIncompat && ctx.Err() == nil && s.beginExec() {
		uvPath, sawIncompat = findUV(ctx, s.toolsDir(), false)
		s.execWG.Done()
	}
	if uvPath == "" {
		return ""
	}
	uvDir := filepath.Clean(filepath.Dir(uvPath))
	return pickStr(!sawIncompat && slices.ContainsFunc(filepath.SplitList(os.Getenv("PATH")), func(e string) bool {
		return strings.TrimSpace(e) != "" && (filepath.Clean(strings.TrimSpace(e)) == uvDir || (runtime.GOOS == "windows" && strings.EqualFold(filepath.Clean(strings.TrimSpace(e)), uvDir)))
	}), "", uvDir)
}
func (s *Service) CreatePolystrataSetup(req PolystrataSetupRequest) (DownloadTask, *ApiError) {
	if req.EngineOnly && strings.TrimSpace(req.DisplayVersion) == "" && (strings.TrimSpace(req.Source) == "" || strings.TrimSpace(req.Source) == polystrataDefaultSourceURL) {
		req.DisplayVersion = polystrataPinnedTag
	}
	return s.createPolystrataSetupWithRetry(req, pickStr(req.EngineOnly && strings.TrimSpace(req.DisplayVersion) != "", sanitizeEngineUpdateOutName("polystrata", req.DisplayVersion), ""), nil, nil, nil)
}
func (s *Service) createPolystrataSetupWithRetry(req PolystrataSetupRequest, preferredBase string, replaced *replacedEngineTarget, followUp *PolystrataModelRequest, retry *downloadRetrySpec) (DownloadTask, *ApiError) {
	if req.EngineOnly {
		b := s.resolvePolystrataBackend(req.Backend)
		req.Backend = cmp.Or(b, req.Backend)
		if spec, ok := defaultPolystrataPrebuilt(CurrentPlatform()); strings.TrimSpace(req.PrebuiltSource) == "" && (strings.TrimSpace(req.Source) == "" || strings.TrimSpace(req.Source) == polystrataDefaultSourceURL) && ok && (b == "" || b == "auto" || b == spec.Backend) {
			req.PrebuiltSource, req.PrebuiltSHA256, req.Backend = spec.URL, spec.SHA256, cmp.Or(req.Backend, spec.Backend)
		}
		if strings.TrimSpace(req.PrebuiltSource) == "" || !isHex64(req.PrebuiltSHA256) {
			return DownloadTask{}, engineUpdateManualRequiredErr()
		}
	}
	if validURL := func(raw string) bool { return raw == "" || !strings.Contains(raw, "://") || validEngineSource(raw) }; (req.OutName != "" && !ValidDownloadName(req.OutName)) || !validURL(req.Source) || !validURL(req.PrebuiltSource) || (req.PrebuiltSHA256 != "" && !isHex64(req.PrebuiltSHA256)) {
		return DownloadTask{}, Err("invalid_request")
	} else if err := validatePolystrataCommon(req.Context, req.Backend, req.ModelSource, []string{req.Family, req.Model, req.Source, req.PrebuiltSource, req.DisplayVersion}, []string{req.GGUFPath, req.DataDir}); err != nil {
		return DownloadTask{}, err
	}
	u, root, apiErr := s.prepareDownloadEnv("engine")
	if apiErr != nil {
		return DownloadTask{}, apiErr
	}
	req.ModelSource = pickStr(!req.EngineOnly && strings.TrimSpace(req.ModelSource) == "", NormalizeDownloadSource(u.DownloadSource), req.ModelSource)
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, err := s.admitProvisioningLocked(retry, []string{"polystrata", "polystrata_model"}, "polystrata_setup_active", func(a *downloadEntry) bool {
		if _, rerr := Resolve(root, a.Task.OutDir); a.Task.Kind != "polystrata" || (!(retry != nil && a.retryOf == retry.retryOf) && !(a.polystrata != nil && *a.polystrata == req)) || !filepath.IsAbs(a.Task.OutDir) || rerr != nil || (followUp != nil && a.followUpModel != nil && (!strings.EqualFold(strings.TrimSpace(a.followUpModel.Family), strings.TrimSpace(followUp.Family)) || !strings.EqualFold(strings.TrimSpace(a.followUpModel.Model), strings.TrimSpace(followUp.Model)))) {
			return false
		}
		if followUp != nil && a.followUpModel == nil {
			a.followUpModel, a.Task.RequestedSourceUrl = cloneValPtr(followUp), "polystrata://"+strings.TrimSpace(followUp.Family)+"/"+strings.TrimSpace(followUp.Model)
		}
		return true
	}); err != nil || existing.TaskId != "" {
		return existing, err
	}
	sourceURL, outName, outDir, resume, rv := cmp.Or(strings.TrimSpace(req.Source), polystrataDefaultSourceURL), "", "", false, downloadRetrySpec{}
	if retry != nil {
		rv = *retry
	}
	if retry == nil && !req.EngineOnly && strings.TrimSpace(req.OutName) == "" && strings.TrimSpace(preferredBase) == "" && replaced == nil {
		if i := slices.IndexFunc(u.EngineInstallations, func(r string) bool { return isManagedPolystrataDir(root, u, filepath.Dir(r), sourceURL) }); i >= 0 {
			outDir = cleanOrCanonical(filepath.Dir(u.EngineInstallations[i]))
			outName, resume = filepath.Base(outDir), true
		}
	}
	if outDir == "" {
		if outName, outDir, resume, _, apiErr = s.resolveOutputWithRetryLocked(root, "polystrata", u, sourceURL, req.OutName, pickStr(strings.TrimSpace(preferredBase) != "" && ValidDownloadName(preferredBase), preferredBase, "polystrata"), retry); apiErr != nil {
			return DownloadTask{}, apiErr
		}
	}
	dataDir := cmp.Or(strings.TrimSpace(req.DataDir), strings.TrimSpace(rv.dataDir))
	if dataDir == "" && resume {
		dataDir = existingPolystrataDataDir(outDir)
	}
	displayName, reqCopy := "PolyStrata"+pickStr(req.EngineOnly, pickStr(strings.TrimSpace(req.DisplayVersion) != "", " · "+strings.TrimSpace(req.DisplayVersion), ""), pickStr(strings.TrimSpace(req.Family) != "", " · "+strings.TrimSpace(req.Family), "")+pickStr(strings.TrimSpace(req.Model) != "", " · "+strings.TrimSpace(req.Model), "")), req
	ctx, cancel := context.WithCancel(s.ctx)
	d := &downloadEntry{Task: DownloadTask{Kind: "polystrata", DisplayName: cmp.Or(rv.displayName, displayName), TaskId: uuid(), State: "downloading", Stage: "preflight", ModelSource: cmp.Or(rv.modelSource, strings.TrimSpace(req.ModelSource)), SourceUrl: sourceURL, OutName: outName, OutDir: outDir, LogPath: ptr(filepath.Join(outDir, ".inferyard-setup.log")), StartedAt: now()}, cancel: cancel, resume: resume, retryOf: retryTaskID(retry), polystrata: &reqCopy, followUpModel: cloneValPtr(followUp), dataDir: s.resolveManagedDataDir(u, dataDir, outDir, "polystrata-data", "PolyStrata-data"), replacedEngine: replaced}
	if followUp != nil {
		d.Task.RequestedSourceUrl = "polystrata://" + strings.TrimSpace(followUp.Family) + "/" + strings.TrimSpace(followUp.Model)
	}
	snap := s.registerDownloadLocked(d)
	go s.runProvisioningAsync(ctx, d, ".inferyard-setup.log", true, func() (map[string]any, error) {
		emitter, uvDir := provisioning.NewProgressEmitter(nil, s.newTransferProgressCallback(d, nil)), s.polystrataUVDir(ctx, !preparePolystrataMocked)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		src := cmp.Or(strings.TrimSpace(reqCopy.Source), polystrataDefaultSourceURL)
		opts := provisioning.PolystrataPrepareOptions{OutDir: d.Task.OutDir, DataDir: d.dataDir, Resume: d.resume, ProxyOrigin: s.downloadProxy(), Emitter: emitter, Backend: strings.TrimSpace(reqCopy.Backend), EngineOnly: reqCopy.EngineOnly, Source: src, ExpectedSHA256: pickStr(src == polystrataDefaultSourceURL, polystrataDefaultSourceSHA256, ""), PrebuiltSource: pickStr(reqCopy.EngineOnly, strings.TrimSpace(reqCopy.PrebuiltSource), ""), PrebuiltExpectedSHA256: pickStr(reqCopy.EngineOnly, strings.TrimSpace(reqCopy.PrebuiltSHA256), ""), Family: pickStr(!reqCopy.EngineOnly, strings.TrimSpace(reqCopy.Family), ""), ModelSize: pickStr(!reqCopy.EngineOnly, strings.TrimSpace(reqCopy.Model), ""), ModelSource: pickStr(!reqCopy.EngineOnly, strings.TrimSpace(reqCopy.ModelSource), ""), GGUFPath: pickStr(!reqCopy.EngineOnly, strings.TrimSpace(reqCopy.GGUFPath), ""), ContextSize: pick(!reqCopy.EngineOnly && reqCopy.Context > 0, ptr(reqCopy.Context), (*int)(nil))}
		return s.runWithPolystrataMirrorRetry(ctx, d, uvDir, opts.ModelSource, opts.EngineOnly, func(c context.Context, env map[string]string, isRetry bool) (map[string]any, error) {
			opts.Env, opts.Resume = env, opts.Resume || isRetry
			return preparePolystrata(provisioning.WithInstallerEmitter(c, emitter), opts)
		})
	})
	return snap, nil
}
func (s *Service) runWithPolystrataMirrorRetry(ctx context.Context, d *downloadEntry, uvDir, modelSource string, engineOnly bool, run func(c context.Context, env map[string]string, retry bool) (map[string]any, error)) (map[string]any, error) {
	details, err := runTrackedExec(s, ctx, func(c context.Context) (map[string]any, error) { return run(c, s.polystrataProvisionEnv(uvDir), false) })
	if err != nil && s.polystrataMirrorRetryEligible(ctx, err, modelSource, engineOnly) {
		cause := mirrorFallbackCauseOf(err)
		if details, err = runTrackedExec(s, ctx, func(c context.Context) (map[string]any, error) {
			return run(c, s.polystrataOfficialRetryEnv(uvDir), true)
		}); err == nil {
			s.recordMirrorFallback(d, HFMirrorEndpoint, cause)
		}
	}
	return details, err
}
func (s *Service) finishInstalledEngineSetup(ctx context.Context, d *downloadEntry, rawInstPath, rawModelCfgPath, logPath string, cleanupSync bool) {
	instPath, committed, regErr := cleanOrCanonical(rawInstPath), false, (*ApiError)(nil)
	if ctx.Err() == nil {
		s.applyTransferProgress(d, transferProgressLine{Stage: "verifying_installation", Step: ptr(4), StepTotal: ptr(4), Detail: ptr(l10n.TR("core.polystrata.setup.verifying_installation"))})
		_, regErr = s.registerEngineInstallationForDownload(ctx, rawInstPath, d)
		committed = regErr == nil
	}
	if !committed && ctx.Err() != nil && filepath.Base(rawInstPath) == "installation.json" && isRegularNonSymlink(rawInstPath) {
		if canonInst, err := canonical(rawInstPath); err == nil && (d.Task.OutDir == "" || touchesSameOrWithin(cleanOrCanonical(d.Task.OutDir), filepath.Dir(canonInst))) && !withMu(&s.settingsMu, func() bool { return slices.Contains(s.userSettings().EngineInstallations, canonInst) }) {
			_ = os.Remove(rawInstPath)
		}
	}
	s.mu.Lock()
	d.Task.InstallationPath, d.Task.LogPath, d.Task.ModelConfigPath = pick(committed || ctx.Err() == nil, ptr(instPath), d.Task.InstallationPath), cmp.Or(optStrPtr(logPath), d.Task.LogPath), cmp.Or(optStrPtr(cleanOrCanonical(rawModelCfgPath)), d.Task.ModelConfigPath)
	d.Task.FinishedAt, d.Task.BytesPerSecond, d.Task.State, d.Task.Error = ptr(now()), nil, pickStr(committed, "done", pickStr(ctx.Err() != nil, "cancelled", "failed")), pick(committed || ctx.Err() != nil, (*ApiError)(nil), regErr)
	if committed {
		d.Task.Percent, d.Task.EnginePath, d.Task.Stage = ptr(100.0), ptr(instPath), ""
		advanceDownloadProgress(&d.Task, d.Task)
	}
	snap, followUp := clone(d.Task), clone(d.followUpModel)
	s.mu.Unlock()
	if committed && cleanupSync {
		s.cleanupReplacedManagedInstallEngine(d.replacedEngine, instPath)
		s.VerifyEngines()
	}
	s.Bus.Publish("download.state", map[string]any{"task": snap})
	if committed {
		s.goPostSetup(func(asyncCtx context.Context) {
			if asyncCtx.Err() != nil {
				return
			}
			if !cleanupSync {
				s.cleanupReplacedManagedInstallEngine(d.replacedEngine, instPath)
				s.VerifyEngines()
			}
			_ = s.RefreshAssets()
			s.publishEngineUpdatesEvent(false)
			if followUp != nil && asyncCtx.Err() == nil {
				followUp.Installation = instPath
				if _, err := s.CreatePolystrataModelAcquire(*followUp); err != nil {
					s.mu.Lock()
					s.registerDownloadLocked(newPolystrataModelEntry(*followUp, "failed", instPath, followUp.DataDir, nil, err))
					s.mu.Unlock()
				}
			}
		})
	}
}
func (s *Service) finishProvisioningSetupFailure(ctx context.Context, d *downloadEntry, prepErr error, fallbackLogName string) {
	apiErr, errLogPath := provisioningErrorToAPI(ctx, prepErr)
	s.mu.Lock()
	if d.Task.LogPath = pick(errLogPath != "", ptr(errLogPath), pick(fallbackLogName != "" && d.Task.LogPath == nil && d.Task.OutDir != "", ptr(filepath.Join(d.Task.OutDir, fallbackLogName)), d.Task.LogPath)); d.Task.LogPath != nil && !isRegularNonSymlink(*d.Task.LogPath) {
		d.Task.LogPath = nil
	}
	cancelled := isProvisioningCancelled(ctx, prepErr)
	s.finishDownloadTaskLocked(d, pickStr(cancelled, "cancelled", "failed"), pick(cancelled, (*ApiError)(nil), apiErr))
	s.mu.Unlock()
}
func newPolystrataModelEntry(req PolystrataModelRequest, state, instPath, dataDir string, cancel context.CancelFunc, apiErr *ApiError) *downloadEntry {
	reqCopy, ts := req, now()
	return &downloadEntry{Task: DownloadTask{Kind: "polystrata_model", DisplayName: cmp.Or(strings.TrimSpace(req.Title), "PolyStrata · "+strings.TrimSpace(req.Family)+" · "+strings.TrimSpace(req.Model)), TaskId: uuid(), State: state, Stage: "preflight", ModelSource: strings.TrimSpace(req.ModelSource), SourceUrl: "polystrata://" + strings.TrimSpace(req.Family) + "/" + strings.TrimSpace(req.Model), OutName: sanitizeEngineUpdateOutName("polystrata", strings.TrimSpace(req.Family)+"-"+strings.TrimSpace(req.Model)), OutDir: strings.TrimSpace(dataDir), TotalBytes: optPositiveInt64(req.TotalBytes), InstallationPath: optStrPtr(strings.TrimSpace(instPath)), StartedAt: ts, FinishedAt: pick(apiErr != nil, ptr(ts), (*string)(nil)), Error: apiErr}, cancel: cancel, polystrataModel: &reqCopy, dataDir: strings.TrimSpace(dataDir)}
}
func (s *Service) CreatePolystrataModelAcquire(req PolystrataModelRequest) (DownloadTask, *ApiError) {
	return s.createPolystrataModelAcquireWithRetry(req, nil)
}
func (s *Service) createPolystrataModelAcquireWithRetry(req PolystrataModelRequest, retry *downloadRetrySpec) (DownloadTask, *ApiError) {
	if strings.TrimSpace(req.Family) == "" || strings.TrimSpace(req.Model) == "" {
		return DownloadTask{}, Err("invalid_request")
	} else if err := validatePolystrataCommon(req.Context, req.Backend, req.ModelSource, []string{req.Family, req.Model, req.Title, req.CatalogID}, []string{req.Installation, req.DataDir}); err != nil {
		return DownloadTask{}, err
	}
	u, instPath, dataDir := s.userSettings(), strings.TrimSpace(req.Installation), strings.TrimSpace(req.DataDir)
	req.ModelSource = cmp.Or(strings.TrimSpace(req.ModelSource), NormalizeDownloadSource(u.DownloadSource))
	if instPath == "" {
		checks := s.EngineChecks()
		for _, e := range s.registry().engines {
			if e.engine.Family == "polystrata" && strings.TrimSpace(e.installation) != "" && (instPath == "" || checks.Engines[e.engine.Name].State == EngineCheckEligible) {
				wd, dd := readInstallationDirs(e.installation)
				if dd == "" || !filepath.IsAbs(dd) {
					dd = existingPolystrataDataDir(cmp.Or(wd, filepath.Dir(e.installation)))
				}
				instPath, dataDir = e.installation, cmp.Or(strings.TrimSpace(req.DataDir), dd)
				if checks.Engines[e.engine.Name].State == EngineCheckEligible {
					break
				}
			}
		}
	}
	if instPath == "" {
		b := s.resolvePolystrataBackend(req.Backend)
		req.Backend = cmp.Or(b, req.Backend)
		if spec, ok := defaultPolystrataPrebuilt(CurrentPlatform()); ok && (b == "" || b == "auto" || b == spec.Backend) {
			return s.createPolystrataSetupWithRetry(PolystrataSetupRequest{EngineOnly: true, DisplayVersion: polystrataPinnedTag, Backend: strings.TrimSpace(req.Backend), DataDir: dataDir}, sanitizeEngineUpdateOutName("polystrata", polystrataPinnedTag), nil, cloneValPtr(&req), retry)
		}
		return s.createPolystrataSetupWithRetry(PolystrataSetupRequest{Family: strings.TrimSpace(req.Family), Model: strings.TrimSpace(req.Model), Context: req.Context, Backend: strings.TrimSpace(req.Backend), ModelSource: strings.TrimSpace(req.ModelSource), DataDir: dataDir}, "", nil, nil, retry)
	}
	if req.Installation = instPath; dataDir == "" {
		_, dd := readInstallationDirs(instPath)
		dataDir = pickStr(filepath.IsAbs(dd), dd, "")
	}
	req.DataDir = s.resolveManagedDataDir(u, dataDir, filepath.Dir(instPath), "polystrata-data", "PolyStrata-data")
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, err := s.admitProvisioningLocked(retry, []string{"polystrata", "polystrata_model"}, "polystrata_setup_active", func(a *downloadEntry) bool {
		return a.Task.Kind == "polystrata_model" && a.polystrataModel != nil && strings.EqualFold(strings.TrimSpace(a.polystrataModel.Family), strings.TrimSpace(req.Family)) && strings.EqualFold(strings.TrimSpace(a.polystrataModel.Model), strings.TrimSpace(req.Model)) && strings.TrimSpace(a.polystrataModel.Installation) == strings.TrimSpace(req.Installation)
	}); err != nil || existing.TaskId != "" {
		return existing, err
	}
	ctx, cancel := context.WithCancel(s.ctx)
	d := newPolystrataModelEntry(req, "downloading", instPath, req.DataDir, cancel, nil)
	d.retryOf = retryTaskID(retry)
	snap := s.registerDownloadLocked(d)
	go func() {
		defer d.cancel()
		opts := provisioning.PolystrataModelAcquireOptions{DataDir: d.dataDir, ProxyOrigin: s.downloadProxy(), Emitter: provisioning.NewProgressEmitter(nil, s.newTransferProgressCallback(d, nil)), InstallationPath: strings.TrimSpace(req.Installation), Family: strings.TrimSpace(req.Family), ModelSize: strings.TrimSpace(req.Model), Backend: strings.TrimSpace(req.Backend), ModelSource: strings.TrimSpace(req.ModelSource), ContextSize: pick(req.Context > 0, ptr(req.Context), (*int)(nil))}
		details, prepErr := s.runWithPolystrataMirrorRetry(ctx, d, s.polystrataUVDir(ctx, false), opts.ModelSource, false, func(c context.Context, env map[string]string, _ bool) (map[string]any, error) {
			opts.Env = env
			return acquirePolystrataModel(c, opts)
		})
		if cfgRaw := strings.TrimSpace(mapString(details, "model_config_path")); prepErr == nil && ctx.Err() == nil && cfgRaw != "" {
			s.mu.Lock()
			lp := mapString(details, "log_path")
			d.Task.Percent, d.Task.ModelConfigPath, d.Task.InstallationPath, d.Task.LogPath = ptr(100.0), ptr(cleanOrCanonical(cfgRaw)), cmp.Or(optStrPtr(cleanOrCanonical(mapString(details, "installation_path"))), d.Task.InstallationPath), pick(lp != "" && isRegularNonSymlink(lp), optStrPtr(lp), d.Task.LogPath)
			s.finishDownloadTaskLocked(d, "done", nil)
			s.mu.Unlock()
			s.goPostSetup(func(asyncCtx context.Context) {
				if asyncCtx.Err() == nil {
					_ = s.RefreshAssets()
				}
			})
		} else {
			s.finishProvisioningSetupFailure(ctx, d, prepErr, "")
		}
	}()
	return snap, nil
}
func (s *Service) CreateStrataSetup(req StrataSetupRequest, replaced *replacedEngineTarget) (DownloadTask, *ApiError) {
	return s.createStrataSetup(req, replaced, nil)
}
func (s *Service) createStrataSetup(req StrataSetupRequest, replaced *replacedEngineTarget, retry *downloadRetrySpec) (DownloadTask, *ApiError) {
	if a, ok := strataTerminalArtifact(CurrentPlatform()); strings.TrimSpace(req.TerminalURL) == "" && ok {
		req.TerminalURL, req.TerminalSHA256, req.DisplayVersion = a.URL, a.SHA256, cmp.Or(req.DisplayVersion, a.Version)
	}
	defaultFeed := strings.TrimRight(provisioning.StrataPinnedFeed, "/") + "/"
	if _, sRel, ok := enginecatalog.Active().Track("strata"); ok && strings.TrimSpace(sRel.FeedBaseURL) != "" {
		defaultFeed = strings.TrimRight(sRel.FeedBaseURL, "/") + "/"
	}
	if req.FeedURL = cmp.Or(strings.TrimSpace(req.FeedURL), defaultFeed); req.TerminalURL == "" || !isHex64(req.TerminalSHA256) {
		return DownloadTask{}, engineUpdateManualRequiredErr()
	} else if (req.OutName != "" && !ValidDownloadName(req.OutName)) || strings.ContainsAny(req.DisplayVersion+req.FeedURL, "\x00\r\n") || !validEngineSource(req.TerminalURL) || (req.FeedURL != "" && !validEngineSource(req.FeedURL)) || (req.DataDir != "" && (!filepath.IsAbs(req.DataDir) || strings.ContainsAny(req.DataDir, "\x00\r\n"))) {
		return DownloadTask{}, Err("invalid_request")
	}
	u, root, apiErr := s.prepareDownloadEnv(ManagedStrataInstallMode)
	if apiErr != nil {
		return DownloadTask{}, apiErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, err := s.admitProvisioningLocked(retry, []string{ManagedStrataInstallMode}, "strata_setup_active", func(a *downloadEntry) bool {
		_, err := Resolve(root, a.Task.OutDir)
		return a.strata != nil && *a.strata == req && filepath.IsAbs(a.Task.OutDir) && err == nil
	}); err != nil || existing.TaskId != "" {
		return existing, err
	}
	outName, outDir, resume := "", "", false
	if retry != nil && strings.TrimSpace(retry.prevOutDir) != "" {
		if prev, err := Resolve(root, retry.prevOutDir); err == nil && ValidDownloadName(retry.prevOutName) && retry.prevOutName == filepath.Base(prev) && !s.isEngineDirInUseLocked(prev) && !slices.ContainsFunc(s.downloads, func(o *downloadEntry) bool {
			return sameFileOrPath(o.Task.OutDir, prev) && (o.Task.State == "downloading" || o.Task.State == "done")
		}) {
			if ok, _ := inspectResumeDirectory(prev); ok || isResumableStrataDir(prev, u, req) {
				outName, outDir, resume = retry.prevOutName, prev, true
			}
		}
	}
	if outDir == "" {
		if outName, outDir, apiErr = s.downloadOutputLocked(root, req.OutName, pickStr(strings.TrimSpace(req.DisplayVersion) != "", sanitizeEngineUpdateOutName("strata", req.DisplayVersion), "strata")); apiErr != nil {
			return DownloadTask{}, apiErr
		}
	}
	reqCopy := req
	ctx, cancel := context.WithCancel(s.ctx)
	d := &downloadEntry{Task: DownloadTask{Kind: ManagedStrataInstallMode, DisplayName: pickStr(strings.TrimSpace(req.DisplayVersion) != "", "Strata · "+strings.TrimSpace(req.DisplayVersion), "Strata"), TaskId: uuid(), State: "downloading", Stage: "preflight", SourceUrl: req.TerminalURL, OutName: outName, OutDir: outDir, StartedAt: now()}, cancel: cancel, resume: resume, retryOf: retryTaskID(retry), strata: &reqCopy, dataDir: s.resolveManagedDataDir(u, req.DataDir, outDir, "Strata-data", "Strata-data"), replacedEngine: replaced}
	snap := s.registerDownloadLocked(d)
	go s.runProvisioningAsync(ctx, d, "", false, func() (map[string]any, error) {
		return runTrackedExec(s, ctx, func(c context.Context) (map[string]any, error) {
			return prepareStrata(c, provisioning.StrataPrepareOptions{OutDir: d.Task.OutDir, DataDir: d.dataDir, Resume: d.resume, ProxyOrigin: s.downloadProxy(), Emitter: provisioning.NewProgressEmitter(nil, s.newTransferProgressCallback(d, nil)), TerminalSource: strings.TrimSpace(reqCopy.TerminalURL), ExpectedSHA256: strings.TrimSpace(reqCopy.TerminalSHA256), FeedURL: strings.TrimSpace(reqCopy.FeedURL), ReleaseVersion: strings.TrimSpace(reqCopy.DisplayVersion)})
		})
	})
	return snap, nil
}
func (d installationDecl) referencedPaths() []string {
	return append([]string{d.Executable, d.WorkingDirectory, d.DataDir}, d.RuntimeRoots...)
}
func readInstallationDecl(p string) (decl installationDecl, ok bool) {
	if clean := filepath.Clean(strings.TrimSpace(p)); clean != "" && clean != "." {
		raw, err := installationBytes(clean)
		return decl, err == nil && json.Unmarshal(raw, &decl) == nil
	}
	return decl, false
}
func readInstallationDirs(p string) (string, string) {
	decl, ok := readInstallationDecl(p)
	return pickStr(ok, strings.TrimSpace(decl.WorkingDirectory), ""), pickStr(ok, strings.TrimSpace(decl.DataDir), "")
}
func readRuntimeReceiptFile(dir, wantDef string) (r strataRuntimeReceipt, ok bool) {
	return r, readBoundedJSONFile(filepath.Join(dir, ".inferyard-runtime.json"), maxInstallationBytes, &r) && r.Definition == wantDef
}
func readStrataRuntimeReceipt(dir string) (strataRuntimeReceipt, bool) {
	r, ok := readRuntimeReceiptFile(dir, "strata-runtime.v1")
	return r, ok && isHex64(r.ArchiveSHA256) && strings.TrimSpace(r.TerminalVersion) != ""
}
func isResumableStrataDir(dir string, u UserSettings, req StrataSetupRequest) bool {
	target, ok := canonicalNonSymlinkDir(dir)
	if !ok || isRegularNonSymlink(filepath.Join(target, "installation.json")) {
		return false
	}
	if slices.ContainsFunc(u.EngineInstallations, func(r string) bool { return sameFileOrPath(filepath.Dir(cleanOrCanonical(r)), target) }) {
		return false
	}
	r, ok := readStrataRuntimeReceipt(target)
	if !ok {
		return false
	}
	wantURL, wantSHA, wantFeed := strings.TrimSpace(req.TerminalURL), strings.ToLower(strings.TrimSpace(req.TerminalSHA256)), strings.TrimRight(strings.TrimSpace(req.FeedURL), "/")
	termDir := filepath.Join(target, "terminal", r.TerminalVersion)
	return strings.TrimSpace(r.Source) == wantURL && strings.EqualFold(strings.TrimSpace(r.ArchiveSHA256), wantSHA) && strings.TrimRight(strings.TrimSpace(r.Feed), "/") == wantFeed && isNonSymlinkDir(termDir) && isRegularNonSymlink(filepath.Join(termDir, "serve", "server.py"))
}
func readPolystrataRuntimeReceipt(dir string) (string, string, bool) {
	r, ok := readRuntimeReceiptFile(dir, provisioning.PolystrataRuntimeReceiptDef)
	return strings.TrimSpace(r.Source), strings.TrimSpace(r.ArchiveSHA256), ok
}
func hasPolystrataRuntimeReceipt(dir string) bool {
	_, _, ok := readPolystrataRuntimeReceipt(dir)
	return ok
}
func readPolystrataReceiptVersion(dir string) string {
	if src, _, ok := readPolystrataRuntimeReceipt(dir); !ok || src == "" {
		return ""
	} else if src == polystrataDefaultSourceURL || (provisioning.PolystrataPinnedCommit != "" && strings.Contains(src, provisioning.PolystrataPinnedCommit)) {
		return polystrataPinnedTag
	} else if m := polystrataArchiveTagPattern.FindStringSubmatch(src); len(m) >= 2 {
		if _, ok := version.ParseSemverVersion(strings.TrimSpace(m[1])); ok {
			return strings.TrimSpace(m[1])
		}
	}
	return ""
}
func existingPolystrataDataDir(dir string) string {
	for _, rel := range []string{".inferyard-config/polystrata/settings.json", ".inferyard-config/PolyStrata/settings.json", "installation.json"} {
		var doc map[string]any
		if readBoundedJSONFile(filepath.Join(dir, filepath.FromSlash(rel)), maxInstallationBytes, &doc) && filepath.IsAbs(strings.TrimSpace(mapString(doc, "data_dir"))) {
			return strings.TrimSpace(mapString(doc, "data_dir"))
		}
	}
	return ""
}
func isManagedPolystrataDir(root string, u UserSettings, dir, sourceURL string) bool {
	target := cleanOrCanonical(dir)
	src, sha, ok := readPolystrataRuntimeReceipt(target)
	return sourceURL == polystrataDefaultSourceURL && filepath.Dir(target) == cleanOrCanonical(root) && isNonSymlinkDir(target) && isRegularNonSymlink(filepath.Join(target, "installation.json")) && slices.ContainsFunc(u.EngineInstallations, func(r string) bool { return filepath.Dir(cleanOrCanonical(r)) == target }) && ok && src == sourceURL && sha == polystrataDefaultSourceSHA256
}
func polystrataBuildJSONSubpaths() (out []string) {
	for _, d := range []string{"terminal/engine-poly", "terminal/engine", "terminal/engine-cuda12", "engine/build-metal", "engine-poly", "engine", "build-metal", ""} {
		out = append(out, filepath.Join(filepath.FromSlash(d), "BUILD.json"), filepath.Join(filepath.FromSlash(d), "BUILD-poly.json"), filepath.Join(filepath.FromSlash(d), "BUILD-q36.json"))
	}
	return out
}
func readBuildJSONVersion(p string) string {
	var doc map[string]any
	for _, key := range pick(readBoundedJSONFile(p, maxBuildJSONBytes, &doc), []string{"version", "release", "tag", "commit"}, nil) {
		if t := strings.Join(strings.Fields(mapString(doc, key)), " "); t != "" {
			return pickStr(key == "commit" && len(t) > 12, t[:min(8, len(t))], t)
		}
	}
	return ""
}
func managedEngineInstallDir(rawInstPath, canonInstPath, wsEnginesRoot string, resultsRoot *string) (string, bool) {
	canonWS, err := canonical(wsEnginesRoot)
	installDir := filepath.Dir(canonInstPath)
	ok := strings.TrimSpace(wsEnginesRoot) != "" && canonInstPath != "" && filepath.IsAbs(canonInstPath) && !isSymlinkPath(rawInstPath) && !isSymlinkPath(canonInstPath) && (strings.TrimSpace(rawInstPath) == "" || !isSymlinkPath(filepath.Dir(strings.TrimSpace(rawInstPath)))) && err == nil && filepath.IsAbs(canonWS) && !sameFileOrPath(installDir, canonWS) && sameFileOrPath(filepath.Dir(installDir), canonWS) && isNonSymlinkDir(installDir) && !overlapsResultsRoot(installDir, resultsRoot) && !overlapsResultsRoot(canonInstPath, resultsRoot)
	return pickStr(ok, installDir, ""), ok
}
func managedPolystrataInstallDir(raw, canon, ws string, res *string) (string, bool) {
	if hasPolystrataRuntimeReceipt(filepath.Dir(strings.TrimSpace(canon))) {
		return managedEngineInstallDir(raw, canon, ws, res)
	}
	return "", false
}
func managedStrataInstallDir(raw, canon, ws string, res *string) (string, bool) {
	if _, ok := readStrataRuntimeReceipt(filepath.Dir(strings.TrimSpace(canon))); ok {
		return managedEngineInstallDir(raw, canon, ws, res)
	}
	return "", false
}
func anyDirContains(dirs []string, p string) bool {
	return slices.ContainsFunc(dirs, func(d string) bool { return pathWithinDirSameFS(d, p) })
}
func (s polystrataDedupeScope) covers(canonPath string) bool {
	if canonPath == "" || len(s.dataDirs) == 0 {
		return false
	} else if (strings.EqualFold(filepath.Base(filepath.Dir(canonPath)), "mtp") && strings.HasPrefix(strings.ToLower(filepath.Base(canonPath)), "mtp-")) || platforms.IsPolystrataAuxiliaryGGUF(canonPath) {
		return true
	} else if !pathStrictlyInsideAnySameFS(canonPath, s.dataDirs) {
		return false
	} else if s.coveredFiles[canonPath] || anyDirContains(s.coveredDirs, canonPath) {
		return true
	}
	for cf := range s.coveredFiles {
		if sameFileOrPath(canonPath, cf) {
			return true
		}
	}
	for _, dir := range s.dataDirs {
		if rel, err := filepath.Rel(dir, canonPath); pathStrictlyInsideDirSameFS(canonPath, dir) && err == nil {
			if segs := strings.Split(filepath.ToSlash(rel), "/"); strings.EqualFold(segs[0], "packs") || slices.ContainsFunc(segs[:len(segs)-1], func(seg string) bool {
				return strings.EqualFold(seg, "mtp") || strings.HasPrefix(strings.ToLower(seg), "mtp-")
			}) {
				return true
			}
		}
	}
	return false
}
func extractAllStrataArgValues(args []string, flag string) (out []string) {
	for i, item := range args {
		if item == flag && i+1 < len(args) && strings.TrimSpace(args[i+1]) != "" {
			out = append(out, strings.TrimSpace(args[i+1]))
		} else if after, ok := strings.CutPrefix(item, flag+"="); ok && strings.TrimSpace(after) != "" {
			out = append(out, strings.TrimSpace(after))
		}
	}
	return out
}
func parseSplitGGUF(name string) (string, int, int, string, bool) {
	p, idx, tot, matched := platforms.ParseGGUFShardFilename(name)
	ok := matched && tot <= 256
	return pickStr(ok, p, ""), pick(ok, idx, 0), pick(ok, tot, 0), pickStr(ok, filepath.Ext(name), ""), ok
}
func expandSplitGGUFShards(canonPath string, strict, followSymlinks bool, modelRoots []string) ([]assetFileSize, bool) {
	if prefix, _, tot, ext, ok := parseSplitGGUF(filepath.Base(canonPath)); ok {
		dir, shards, allowedRoots := filepath.Dir(canonPath), make([]assetFileSize, 0, tot), pick(followSymlinks, platforms.AllowedModelFileRoots(filepath.Dir(canonPath), modelRoots), nil)
		for i := 1; i <= tot; i++ {
			sp := filepath.Join(dir, fmt.Sprintf("%s-%05d-of-%05d%s", prefix, i, tot, ext))
			info, err := os.Lstat(sp)
			var cand assetFileSize
			if err == nil && info.Mode().IsRegular() {
				cand = assetFileSize{cleanOrCanonical(sp), info.Size()}
			} else if err == nil && followSymlinks && info.Mode()&os.ModeSymlink != 0 {
				if target, cerr := canonical(sp); cerr == nil && anyDirContains(allowedRoots, target) {
					if tinfo, serr := os.Stat(target); serr == nil && tinfo.Mode().IsRegular() {
						cand = assetFileSize{target, tinfo.Size()}
					}
				}
			} else if strict {
				return nil, false
			}
			if cand.path != "" && !slices.ContainsFunc(shards, func(ex assetFileSize) bool { return sameDirectoryEntry(ex.path, cand.path) }) {
				shards = append(shards, cand)
			}
		}
		return shards, true
	} else if _, _, tot, matched := platforms.ParseGGUFShardFilename(filepath.Base(canonPath)); !followSymlinks && !(strict && matched && tot > 256) {
		if info, err := pick(strict, os.Stat, os.Lstat)(canonPath); err == nil && info.Mode().IsRegular() {
			return []assetFileSize{{canonPath, info.Size()}}, true
		}
	}
	return nil, false
}
func expandSplitGGUFShardsMode(canonPath string, strict bool) ([]assetFileSize, bool) {
	return expandSplitGGUFShards(canonPath, strict, false, nil)
}
func collectNonSymlinkDirFiles(root string, maxDepth int) (files []assetFileSize) {
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&os.ModeSymlink != 0 {
			return pick(d != nil && d.Type()&os.ModeSymlink != 0 && d.IsDir(), filepath.SkipDir, error(nil))
		} else if rel, rerr := filepath.Rel(root, p); rerr == nil && d.IsDir() && rel != "." && strings.Count(rel, string(filepath.Separator))+1 > maxDepth {
			return filepath.SkipDir
		} else if info, ierr := d.Info(); !d.IsDir() && d.Type().IsRegular() && ierr == nil {
			files = append(files, assetFileSize{cleanOrCanonical(p), info.Size()})
		}
		return nil
	})
	return files
}
func resolveStrataConfigAssets(args []string, rawMap map[string]any, cwd, workDir, cfgDir, dataDir string, strict bool) ([]assetFileSize, []string, int64, bool) {
	c, bases := strings.TrimSpace(cwd), []string(nil)
	for _, d := range []string{pickStr(c == "", "", pickStr(filepath.IsAbs(c), c, filepath.Join(cmp.Or(strings.TrimSpace(workDir), cfgDir), c))), workDir, cfgDir, dataDir} {
		if d = strings.TrimSpace(d); d != "" {
			if info, err := os.Stat(d); err == nil && info.IsDir() {
				bases = append(bases, d)
			}
		}
	}
	bases = uniqueCleanPaths(bases)
	candsFor := func(rel string) (out []string) {
		if filepath.IsAbs(rel) {
			return []string{rel}
		}
		for _, b := range bases {
			out = append(out, filepath.Join(b, rel))
		}
		return out
	}
	fileSizes, dirSeen, pleFiles, resolvedDirs, packDirs, mtpDirs, refCount, failed := map[string]int64{}, map[string]bool{}, map[string]bool{}, []string{}, []string{}, []string{}, 0, false
	addFiles := func(fs []assetFileSize) {
		for _, f := range fs {
			fileSizes[f.path] = f.size
		}
	}
	handleRef := func(raw, flag string, expandShards, allowDir bool) {
		if failed {
			return
		}
		refCount++
		canonPath, isDir, ok := "", false, false
		if ref := strings.TrimSpace(raw); ref != "" && !strings.ContainsRune(ref, 0) {
			for _, cand := range candsFor(ref) {
				if info, err := os.Lstat(cand); err == nil && info.Mode()&os.ModeSymlink == 0 && (info.IsDir() || info.Mode().IsRegular()) {
					if cp, cerr := canonical(cand); cerr == nil {
						canonPath, isDir, ok = cp, info.IsDir(), true
						break
					}
				}
			}
		}
		if ok && isDir && allowDir {
			p := filepath.Dir(canonPath)
			expanded := pickStr(strings.EqualFold(filepath.Base(canonPath), "rt") && strings.EqualFold(filepath.Base(p), "mtp") && !isSymlinkPath(p) && (isRegularNonSymlink(filepath.Join(p, "mtp-manifest.json")) || isNonSymlinkDir(filepath.Join(p, "tensors"))), p, canonPath)
			if flag == "--pack" {
				packDirs = append(packDirs, canonPath)
			} else if flag == "--mtp" {
				mtpDirs = append(mtpDirs, expanded)
			}
			if !dirSeen[expanded] {
				dirSeen[expanded], resolvedDirs = true, append(resolvedDirs, expanded)
				if strict {
					addFiles(collectNonSymlinkDirFiles(expanded, 6))
				}
			}
		} else if ok && !isDir && expandShards {
			if rf, ok := expandSplitGGUFShards(canonPath, strict, false, nil); ok {
				addFiles(rf)
			} else {
				failed = strict
			}
		} else if ok && !isDir {
			if fi, err := os.Stat(canonPath); err == nil && fi.Mode().IsRegular() && (strict || isRegularNonSymlink(canonPath)) {
				fileSizes[canonPath], pleFiles[canonPath] = fi.Size(), pleFiles[canonPath] || flag == "--ple-gguf"
			} else {
				failed = strict
			}
		} else {
			failed = strict
			if _, _, _, _, isSplit := parseSplitGGUF(filepath.Base(raw)); !ok && !strict && expandShards && isSplit {
				for _, d := range candsFor(filepath.Dir(raw)) {
					if cd, ok := canonicalNonSymlinkDir(d); ok {
						shards, _ := expandSplitGGUFShards(filepath.Join(cd, filepath.Base(raw)), false, false, nil)
						addFiles(shards)
					}
				}
			}
		}
	}
	for fl, opt := range map[string][2]bool{"--model": {true, false}, "--native": {true, false}, "--native-dense-gguf": {true, false}, "--draft-model": {true, false}, "--ple-gguf": {}, "--embd-gguf": {}, "--mmproj": {}, "--pack": {false, true}, "--mtp": {false, true}} {
		for _, v := range extractAllStrataArgValues(args, fl) {
			if _, err := strconv.Atoi(v); fl != "--mtp" || err != nil {
				handleRef(v, fl, opt[0], opt[1])
			}
		}
	}
	for k, opt := range map[string][2]bool{"gguf": {true, false}, "gguf_path": {true, false}, "model_path": {true, false}, "weights_path": {true, false}, "model_dir": {true, true}, "pack_dir": {true, true}, "weights_dir": {true, true}, "tokenizer": {false, true}, "tokenizer_path": {false, true}, "tokenizer_dir": {false, true}, "qwen4_mtp": {false, true}, "qwen4_loop": {false, true}, "vision": {}} {
		if v := strings.TrimSpace(mapString(pick(k == "vision", obj(rawMap["vision"]), rawMap), pickStr(k == "vision", "mmproj", k))); v != "" {
			handleRef(v, "", opt[0], opt[1])
		}
	}
	if failed {
		return nil, nil, 0, false
	} else if refCount == 0 {
		canonDir, err := canonical(cfgDir)
		if err != nil || (!isRegularNonSymlink(filepath.Join(cfgDir, "tokenizer_config.json")) && !isRegularNonSymlink(filepath.Join(cfgDir, "chat_template.jinja"))) {
			return nil, nil, 0, false
		}
		resolvedDirs = []string{canonDir}
		if strict {
			addFiles(collectNonSymlinkDirFiles(canonDir, 6))
		}
	}
	outFiles, resident := make([]assetFileSize, 0, len(fileSizes)), int64(0)
	for p, sz := range fileSizes {
		outFiles = append(outFiles, assetFileSize{p, sz})
	}
	slices.SortFunc(outFiles, func(a, b assetFileSize) int { return cmp.Compare(a.path, b.path) })
	slices.Sort(resolvedDirs)
	if strict {
		mmap := slices.Contains(args, "--mmap-experts")
		for _, f := range outFiles {
			if lower, inMTP := strings.ToLower(filepath.Base(f.path)), anyDirContains(mtpDirs, f.path); f.size > 0 && !pleFiles[f.path] && !(inMTP && strings.HasSuffix(lower, ".gguf")) {
				resident += pick(mmap && ((inMTP && strings.Contains(lower, ".experts.")) || (!inMTP && !anyDirContains(packDirs, f.path) && strings.HasSuffix(lower, ".gguf"))), (f.size+4)/5, f.size)
			}
		}
	}
	return outFiles, resolvedDirs, resident, len(outFiles) > 0 || len(resolvedDirs) > 0
}
func polystrataConfigSearchDirs(workingDir, dataDir string) (dirs []string) {
	if workingDir != "" {
		dirs = append(dirs, workingDir, filepath.Join(workingDir, "install"))
		if td := filepath.Join(workingDir, "terminal"); isNonSymlinkDir(td) {
			dirs = append(dirs, td)
		}
	}
	if md := filepath.Join(dataDir, "models"); dataDir != "" {
		dirs = append(dirs, dataDir, md)
		subs, _ := os.ReadDir(md)
		for _, sub := range subs {
			if sub.Type()&os.ModeSymlink == 0 && sub.IsDir() {
				dirs = append(dirs, filepath.Join(md, sub.Name()))
			}
		}
	}
	return dirs
}
func collectStrataConfigs(installPaths, extraDataDirs []string, allStrataFamilies bool) (cfgs []strataConfigFile, dataDirs []string, unreadable bool) {
	var seen []string
	scanRoot := func(fam, wd, dd string) {
		for _, dir := range polystrataConfigSearchDirs(wd, dd) {
			entries, _ := os.ReadDir(dir)
			for _, item := range entries {
				if full := filepath.Join(dir, item.Name()); item.IsDir() || !strings.HasPrefix(item.Name(), "strata-") || !strings.HasSuffix(item.Name(), ".json") {
					continue
				} else if info, err := os.Lstat(full); err != nil || !info.Mode().IsRegular() {
					continue
				} else if resolved, rerr := canonical(full); info.Size() > maxStrataConfigBytes || rerr != nil {
					unreadable = true
				} else if !containsSameDirEntry(seen, resolved) {
					cfg := strataConfigFile{full: full, resolved: resolved, declFamily: fam, workDir: wd, dataDir: dd}
					if raw, err := os.ReadFile(full); err != nil || json.Unmarshal(raw, &cfg) != nil || json.Unmarshal(raw, &cfg.rawMap) != nil {
						unreadable = true
					} else {
						seen, cfgs = append(seen, resolved), append(cfgs, cfg)
					}
				}
			}
		}
	}
	for _, inst := range installPaths {
		if decl, ok := readInstallationDecl(inst); ok && ((allStrataFamilies && inferyard.SupportsRuntimeConfig(decl.Family)) || (!allStrataFamilies && decl.Family == "polystrata")) {
			if c, ok := canonicalNonSymlinkDir(decl.DataDir); ok {
				appendUniqueSamePath(&dataDirs, c)
			}
			scanRoot(decl.Family, decl.WorkingDirectory, decl.DataDir)
		}
	}
	for _, dd := range extraDataDirs {
		if c, ok := canonicalNonSymlinkDir(dd); ok {
			appendUniqueSamePath(&dataDirs, c)
			scanRoot(inferStrataFamilyFromPath(c), "", c)
		}
	}
	return cfgs, dataDirs, unreadable
}
func inferStrataFamilyFromPath(raw string) string {
	parts := strings.Split(strings.ToLower(filepath.ToSlash(strings.TrimSpace(raw))), "/")
	for _, seg := range parts {
		if seg == "polystrata" || seg == "polystrata-data" || strings.HasPrefix(seg, "polystrata-") || seg == "engine-poly" {
			return inferyard.PolystrataFamily
		} else if seg == "strata-data" || strings.HasPrefix(seg, "strata-v") {
			return inferyard.StrataFamily
		}
	}
	return pickStr(slices.Contains(parts, "components") && slices.Contains(parts, "q4_lite"), inferyard.StrataFamily, "")
}
func inferStrataPackFamily(declFamily, resolvedPath string, rawMap map[string]any) string {
	exe := strings.TrimSpace(mapString(rawMap, "exe"))
	exeStem := strings.ToLower(strings.TrimSuffix(filepath.Base(exe), filepath.Ext(exe)))
	if strings.TrimSpace(mapString(rawMap, "arch")) == "qwen4exp_q4_lite" || strings.HasPrefix(strings.ToLower(strings.TrimSpace(mapString(rawMap, "model_name"))), "qwen4-35b-a3b-") || strings.HasPrefix(exe, "component:strata-q4-lite") {
		return inferyard.StrataFamily
	} else if strings.TrimSpace(mapString(rawMap, "engine")) == "strata-poly" || exeStem == "strata-poly" || exeStem == "strata-glm" {
		return inferyard.PolystrataFamily
	}
	return cmp.Or(inferStrataFamilyFromPath(exe), inferStrataFamilyFromPath(strings.TrimSpace(mapString(rawMap, "cwd"))), inferStrataFamilyFromPath(resolvedPath), pickStr(inferyard.SupportsRuntimeConfig(declFamily), declFamily, ""))
}
func scanPolystrataModelConfigs(installPaths, extraDataDirs []string) ([]registryEntry, polystrataDedupeScope) {
	cfgs, dataDirs, _ := collectStrataConfigs(installPaths, extraDataDirs, true)
	entries, scope := []registryEntry{}, polystrataDedupeScope{dataDirs: dataDirs, coveredFiles: map[string]bool{}}
	for _, cfg := range cfgs {
		if strings.TrimSpace(cfg.Exe) == "" || cfg.Args == nil {
			continue
		}
		packFam, base := inferStrataPackFamily(cfg.declFamily, cfg.resolved, cfg.rawMap), filepath.Base(cfg.resolved)
		assetFiles, resolvedDirs, resident, assetOK := resolveStrataConfigAssets(cfg.Args, cfg.rawMap, cfg.Cwd, cfg.workDir, filepath.Dir(cfg.full), cfg.dataDir, true)
		total, coveredPaths := int64(0), []string(nil)
		if assetOK = assetOK && (packFam != inferyard.StrataFamily || validateStrataConfigForScan(cfg, packFam)); assetOK {
			for _, f := range assetFiles {
				total, scope.coveredFiles[f.path], coveredPaths = total+f.size, true, append(coveredPaths, f.path)
			}
			scope.coveredDirs = append(scope.coveredDirs, resolvedDirs...)
		} else {
			assetFiles = nil
		}
		ctxLen := pick(cfg.Context != nil && *cfg.Context > 0, cloneValPtr(cfg.Context), (*int64)(nil))
		for _, fl := range []string{"--max-context", "--max-ctx"} {
			if vals := extractAllStrataArgValues(cfg.Args, fl); len(vals) > 0 {
				if parsed, err := strconv.ParseInt(vals[0], 10, 64); err == nil && parsed > 0 {
					ctxLen = ptr(parsed)
					break
				}
			}
		}
		disp := cmp.Or(strings.Join(strings.Fields(mapString(cfg.rawMap, "display_name")), " "), strings.Join(strings.Fields(mapString(cfg.rawMap, "model_name")), " "), strings.TrimSuffix(base, filepath.Ext(base)), base)
		entries = append(entries, registryEntry{path: cfg.resolved, rawPath: cfg.full, source: l10n.TR("core.registry.source.polystrata_config"), displayName: disp, assetFiles: assetFiles, model: ModelAsset{Name: disp, Format: "strata_pack", PackFamily: packFam, SizeBytes: optPositiveInt64(total), ResidentBytes: pick(assetOK && resident > 0 && resident < total, ptr(resident), (*int64)(nil)), ContextLength: ctxLen, Available: assetOK, Reason: pickStr(assetOK, "", "polystrata_config_model_missing"), CoveredPaths: coveredPaths}})
	}
	return entries, scope
}
func defaultManagedPolystrataDataDirs(u UserSettings, paths *BoundPaths, wsEnginesRoot string) (out []string) {
	resultsRoot, pairs := derivedResultsRoot(u, paths), [][2]string{{wsEnginesRoot, "PolyStrata-data"}, {wsEnginesRoot, "polystrata-data"}}
	if models := derivedModelsRoot(u, paths); models != nil {
		pairs = append([][2]string{{*models, "polystrata-data"}}, pairs...)
	}
	for _, p := range pairs {
		if cParent, err := canonical(strings.TrimSpace(p[0])); strings.TrimSpace(p[0]) != "" && err == nil && filepath.IsAbs(cParent) {
			if cCand, ok := canonicalNonSymlinkDir(filepath.Join(cParent, p[1])); ok && pathStrictlyInsideDirSameFS(cCand, cParent) && !overlapsResultsRoot(cCand, resultsRoot) {
				appendUniqueSamePath(&out, cCand)
			}
		}
	}
	return out
}
func polystrataManagedScopeFor(u UserSettings, paths *BoundPaths, wsEnginesRoot string) polystrataManagedScope {
	resultsRoot, scope := derivedResultsRoot(u, paths), polystrataManagedScope{dataDirs: defaultManagedPolystrataDataDirs(u, paths, wsEnginesRoot)}
	for _, rawInst := range u.EngineInstallations {
		if decl, ok := readInstallationDecl(rawInst); filepath.IsAbs(rawInst) && !strings.ContainsRune(rawInst, 0) && ok && decl.Family == "polystrata" {
			if canonInst, err := canonical(rawInst); err == nil {
				if installDir, ok := managedPolystrataInstallDir(rawInst, canonInst, wsEnginesRoot, resultsRoot); ok {
					appendUniqueSamePath(&scope.installDirs, installDir)
					if canonDD, ok := canonicalNonSymlinkDir(decl.DataDir); ok && !overlapsResultsRoot(canonDD, resultsRoot) && pathStrictlyInsideDirSameFS(canonDD, installDir) {
						appendUniqueSamePath(&scope.dataDirs, canonDD)
					}
				}
			}
		}
	}
	return scope
}
func isManagedPolystrataModelDeletable(rawPath, canonPath string, scope polystrataManagedScope, resultsRoot *string) bool {
	return !isSymlinkPath(rawPath) && !isSymlinkPath(canonPath) && !overlapsResultsRoot(canonPath, resultsRoot) && (pathStrictlyInsideAnySameFS(canonPath, scope.installDirs) || pathStrictlyInsideAnySameFS(canonPath, scope.dataDirs))
}
func (p *protectedPolystrataRefs) addFile(path string) {
	if path != "" && !p.seenFiles[path] {
		mapPut(&p.seenFiles, path, true)
		p.files = append(p.files, path)
		if info, err := os.Lstat(path); err == nil {
			p.fileInfos = append(p.fileInfos, info)
		}
	}
}
func (p *protectedPolystrataRefs) addDir(dir string) {
	if dir != "" && !p.seenDirs[dir] {
		mapPut(&p.seenDirs, dir, true)
		p.dirs = append(p.dirs, dir)
	}
}
func (p protectedPolystrataRefs) touchesFile(path string) bool {
	info, err := os.Lstat(path)
	return p.unreadable || anyDirContains(p.dirs, path) || slices.ContainsFunc(p.files, func(pf string) bool { return sameFileOrPath(pf, path) }) || (err == nil && slices.ContainsFunc(p.fileInfos, func(pf os.FileInfo) bool { return os.SameFile(info, pf) }))
}
func (p protectedPolystrataRefs) touchesDir(dir string) bool {
	return p.unreadable || slices.ContainsFunc(p.cfgs, func(c string) bool { return pathWithinDirSameFS(dir, c) }) || slices.ContainsFunc(p.dirs, func(pd string) bool { return touchesSameOrWithin(dir, pd) || pathWithinDirSameFS(pd, dir) }) || slices.ContainsFunc(p.files, func(pf string) bool { return pathWithinDirSameFS(dir, pf) })
}
func collectOtherPolystrataProtectedRefs(u UserSettings, paths *BoundPaths, wsEnginesRoot, targetCanonCfg string) protectedPolystrataRefs {
	cfgs, _, unreadable := collectStrataConfigs(allKnownEngineInstallations(u, wsEnginesRoot), defaultManagedPolystrataDataDirs(u, paths, wsEnginesRoot), false)
	prot := protectedPolystrataRefs{unreadable: unreadable}
	for _, cfg := range cfgs {
		if targetCanonCfg != "" && sameDirectoryEntry(cfg.resolved, targetCanonCfg) {
			continue
		}
		for _, c := range []string{cfg.resolved, filepath.Clean(cfg.full)} {
			if !containsSameDirEntry(prot.cfgs, c) {
				prot.cfgs = append(prot.cfgs, c)
			}
			prot.addFile(c)
		}
		files, dirs, _, _ := resolveStrataConfigAssets(cfg.Args, cfg.rawMap, cfg.Cwd, cfg.workDir, filepath.Dir(cfg.resolved), cfg.dataDir, false)
		for _, d := range dirs {
			prot.addDir(d)
			files = append(files, collectNonSymlinkDirFiles(d, 6)...)
		}
		for _, f := range files {
			prot.addFile(f.path)
		}
	}
	return prot
}
func allKnownEngineInstallations(u UserSettings, wsEnginesRoot string, extraEngineRoots ...string) []string {
	out, seenExec, cands := make([]string, 0, len(u.EngineInstallations)+4), map[string]bool{}, slices.Clone(u.EngineInstallations)
	regCount := len(cands)
	for _, root := range append([]string{wsEnginesRoot}, extraEngineRoots...) {
		cands = append(cands, discoverManagedEngineInstallations(root)...)
	}
	for i, raw := range cands {
		t, ek := strings.TrimSpace(raw), ""
		if t == "" || containsSameDirEntry(out, t) {
			continue
		}
		if decl, ok := readInstallationDecl(t); ok && strings.TrimSpace(decl.Family) != "" && strings.TrimSpace(decl.Executable) != "" {
			fam, exe := strings.ToLower(strings.TrimSpace(decl.Family)), strings.TrimSpace(decl.Executable)
			exe = pickStr(filepath.IsAbs(exe), exe, filepath.Join(filepath.Dir(t), exe))
			base := strings.ToLower(filepath.Base(filepath.Dir(exe)))
			ek = fam + "|" + cleanOrCanonical(pickStr((fam == "vllm" || fam == "mlx-lm" || fam == "omlx") && (base == "bin" || base == "scripts"), filepath.Dir(filepath.Dir(exe)), exe))
		}
		if i < regCount || ek == "" || !seenExec[ek] {
			out, seenExec[ek] = append(out, t), ek != "" || seenExec[ek]
		}
	}
	return out
}
func registeredInstallationProtectedPaths(u UserSettings, paths *BoundPaths, wsEnginesRoot string) []string {
	out := protectedPolystrataDataDirs(u, paths, wsEnginesRoot)
	for _, rawInst := range u.EngineInstallations {
		decl, ok := readInstallationDecl(rawInst)
		for _, raw := range append([]string{rawInst}, pick(ok, decl.referencedPaths(), nil)...) {
			if t := strings.TrimSpace(raw); t != "" && !strings.ContainsRune(t, 0) && !containsSameDirEntry(out, cleanOrCanonical(t)) {
				out = append(out, cleanOrCanonical(t))
			}
		}
	}
	return out
}
func installDirHasExternalDependents(u UserSettings, paths *BoundPaths, wsEnginesRoot, canonInstPath, installDir string, engines []registryEntry, checkStrataConfigs bool) bool {
	declTouches := func(inst string) bool {
		decl, ok := readInstallationDecl(inst)
		for _, r := range pick(ok, decl.referencedPaths(), nil) {
			if t := strings.TrimSpace(r); t != "" && (pathWithinDirSameFS(installDir, t) || pathWithinDirSameFS(installDir, cleanOrCanonical(t))) {
				return true
			}
		}
		return false
	}
	for _, o := range engines {
		if c, err := canonical(o.path); o.path != "" && !sameDirectoryEntry(o.path, canonInstPath) && ((err == nil && pathWithinDirSameFS(installDir, c)) || (o.installation != "" && declTouches(o.installation))) {
			return true
		}
	}
	if !checkStrataConfigs {
		return false
	}
	knownInstalls := allKnownEngineInstallations(u, wsEnginesRoot)
	for _, rawInst := range knownInstalls {
		if c, err := canonical(rawInst); err == nil && !sameDirectoryEntry(c, canonInstPath) && (pathWithinDirSameFS(installDir, c) || declTouches(c)) {
			return true
		}
	}
	cfgs, _, unreadable := collectStrataConfigs(knownInstalls, defaultManagedPolystrataDataDirs(u, paths, wsEnginesRoot), false)
	for _, cfg := range pick(unreadable, nil, cfgs) {
		if !pathWithinDirSameFS(installDir, cfg.resolved) {
			files, dirs, _, _ := resolveStrataConfigAssets(cfg.Args, cfg.rawMap, cfg.Cwd, cfg.workDir, filepath.Dir(cfg.resolved), cfg.dataDir, false)
			if slices.ContainsFunc(files, func(f assetFileSize) bool { return pathWithinDirSameFS(installDir, f.path) }) || slices.ContainsFunc(dirs, func(d string) bool { return touchesSameOrWithin(installDir, d) }) {
				return true
			}
		}
	}
	return unreadable
}
func isProtectedPolystrataContainer(canonDir string, managedDataDirs []string) bool {
	return slices.ContainsFunc(managedDataDirs, func(dd string) bool {
		return sameFileOrPath(canonDir, dd) || sameFileOrPath(canonDir, filepath.Join(dd, "models")) || sameFileOrPath(canonDir, filepath.Join(dd, "packs"))
	})
}
func planPolystrataModelDelete(u UserSettings, paths *BoundPaths, wsEnginesRoot string, input polystrataModelDeleteInput) (polystrataModelDeletePlan, *ApiError) {
	resultsRoot, scope := derivedResultsRoot(u, paths), polystrataManagedScopeFor(u, paths, wsEnginesRoot)
	roModelRoots := readOnlyModelRoots(u, paths)
	if !isManagedPolystrataModelDeletable(input.rawCfgPath, input.canonCfgPath, scope, resultsRoot) || isReadOnlyModelPath(input.rawCfgPath, input.canonCfgPath, u, paths) {
		return polystrataModelDeletePlan{}, errAssetNotDeletable()
	} else if cfgInfo, err := os.Lstat(input.canonCfgPath); err != nil || !cfgInfo.Mode().IsRegular() || isSealedEvidenceMarker(filepath.Base(input.canonCfgPath)) {
		return polystrataModelDeletePlan{}, pick(err != nil && os.IsNotExist(err), Err("not_found"), errAssetNotDeletable())
	}
	cfgDir, workDir, dataDir := filepath.Dir(input.canonCfgPath), "", ""
	for _, r := range allKnownEngineInstallations(u, wsEnginesRoot) {
		if decl, ok := readInstallationDecl(r); ok && decl.Family == "polystrata" && slices.ContainsFunc(polystrataConfigSearchDirs(decl.WorkingDirectory, decl.DataDir), func(dir string) bool { cd, err := canonical(dir); return err == nil && sameFileOrPath(cd, cfgDir) }) {
			workDir, dataDir = decl.WorkingDirectory, decl.DataDir
		}
	}
	var targetFiles []assetFileSize
	var targetDirs []string
	if raw, err := os.ReadFile(input.canonCfgPath); err == nil {
		var cfg strataConfigFile
		if json.Unmarshal(raw, &cfg) == nil {
			_ = json.Unmarshal(raw, &cfg.rawMap)
			targetFiles, targetDirs, _, _ = resolveStrataConfigAssets(cfg.Args, cfg.rawMap, cfg.Cwd, workDir, cfgDir, dataDir, false)
		}
	}
	modelRoots, prot := activeModelRoots(u, paths), collectOtherPolystrataProtectedRefs(u, paths, wsEnginesRoot, input.canonCfgPath)
	addNonStrataProtectedRefs(&prot, input.models, modelRoots, scope.dataDirs)
	protectedPaths, symlinkRefs, inManagedInstall := append(registeredInstallationProtectedPaths(u, paths, wsEnginesRoot), roModelRoots...), collectModelSymlinkRefs(uniqueCleanPaths(append(slices.Clone(modelRoots), scope.dataDirs...))), pathStrictlyInsideAnySameFS(input.canonCfgPath, scope.installDirs)
	plan := polystrataModelDeletePlan{configPath: input.canonCfgPath, dataDirs: scope.dataDirs, protectedPaths: append(slices.Clone(protectedPaths), prot.dirs...)}
	targets := append(slices.Clone(targetDirs), make([]string, len(targetFiles))...)
	for i, f := range targetFiles {
		targets[len(targetDirs)+i] = f.path
	}
	for i, p := range targets {
		isDir := i < len(targetDirs)
		if anyDirContains(plan.dirs, p) || (isDir && isProtectedPolystrataContainer(p, scope.dataDirs)) {
			continue
		} else if !pathStrictlyInsideAnySameFS(p, scope.dataDirs) || targetOverlapsReadOnlyRoots(p, isDir, roModelRoots) {
			plan.preservedExternal = plan.preservedExternal || !(isDir && len(targetFiles) == 0 && len(targetDirs) == 1 && sameFileOrPath(p, cfgDir) && inManagedInstall)
		} else if pick(isDir, prot.touchesDir, prot.touchesFile)(p) || slices.ContainsFunc(protectedPaths, func(pp string) bool { return pick(isDir, touchesSameOrWithin, sameFileOrPath)(p, pp) }) || isTargetReferencedByOtherModelSymlink(p, p, isDir, symlinkRefs) {
			plan.preservedShared = true
		} else if isSymlinkPath(p) || overlapsResultsRoot(p, resultsRoot) || (isDir && verifyAssetTreeSafe(p, true) != nil) || (!isDir && isSealedEvidenceMarker(filepath.Base(p))) {
			return polystrataModelDeletePlan{}, errAssetNotDeletable()
		} else if isDir {
			plan.dirs = append(plan.dirs, p)
		} else {
			plan.files = append(plan.files, p)
			if dm := p + ".done"; isRegularNonSymlink(dm) && !prot.touchesFile(dm) && !overlapsResultsRoot(dm, resultsRoot) {
				plan.files = append(plan.files, dm)
			}
		}
	}
	plan.reclaimableBytes = reclaimableDiskBytes(plan.dirs, pick(anyDirContains(plan.dirs, input.canonCfgPath), plan.files, append(slices.Clone(plan.files), plan.configPath)))
	return plan, nil
}
func (s *Service) runDeleteManagedPolystrataModel(input polystrataModelDeleteInput, expectedTarget, expectedFP string) (bool, *ApiError) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	u, paths, done, busyErr := s.beginAssetDelete(nil)
	if busyErr != nil {
		return false, busyErr
	}
	defer done()
	plan, err := planPolystrataModelDelete(u, paths, workspaceEnginesRoot(u, paths), input)
	if err != nil {
		return false, err
	} else if expectedTarget != "" && (!sameFileOrPath(plan.configPath, expectedTarget) || (expectedFP != "" && polystrataModelDeleteFingerprint(plan) != expectedFP)) {
		return false, deleteTargetChangedError()
	}
	items := pick(anyDirContains(plan.dirs, plan.configPath), []string(nil), []string{plan.configPath})
	dirStart, dirEnd := len(items), len(items)+len(plan.dirs)
	items = append(append(items, plan.dirs...), plan.files...)
	var staged [][2]string
	for _, orig := range items {
		sp := filepath.Join(filepath.Dir(orig), ".inferyard-del-"+uuid()+"-"+filepath.Base(orig))
		if rerr := os.Rename(orig, sp); rerr != nil {
			for i := len(staged) - 1; i >= 0; i-- {
				_ = os.Rename(staged[i][1], staged[i][0])
			}
			return false, Err(pickStr(os.IsNotExist(rerr), "not_found", "internal_error"))
		}
		staged = append(staged, [2]string{orig, sp})
	}
	var removeErr error
	var pruneDirs, removedOrigs []string
	for idx, e := range staged {
		if isDir := idx >= dirStart && idx < dirEnd; true {
			if rmErr := pick(isDir, os.RemoveAll, os.Remove)(e[1]); rmErr != nil && !os.IsNotExist(rmErr) {
				removeErr = cmp.Or(removeErr, rmErr)
			} else {
				removedOrigs = append(removedOrigs, e[0])
				if isDir || !sameFileOrPath(e[0], plan.configPath) || pathStrictlyInsideAnySameFS(plan.configPath, plan.dataDirs) {
					pruneDirs = append(pruneDirs, filepath.Dir(e[0]))
				}
			}
		}
	}
	resultsRoot := derivedResultsRoot(u, paths)
	for _, start := range pruneDirs {
		for cur := filepath.Clean(start); pathStrictlyInsideAnySameFS(cur, plan.dataDirs) && !isProtectedPolystrataContainer(cur, plan.dataDirs) && !isSymlinkPath(cur) && !overlapsResultsRoot(cur, resultsRoot) && !slices.ContainsFunc(plan.protectedPaths, func(p string) bool { return touchesSameOrWithin(cur, p) }); cur = filepath.Dir(cur) {
			if entries, rerr := os.ReadDir(cur); rerr != nil || len(entries) != 0 || os.Remove(cur) != nil {
				break
			}
		}
	}
	s.mu.Lock()
	for _, orig := range append(removedOrigs, plan.configPath) {
		s.pruneAssetSnapshotLocked("model", orig)
	}
	s.mu.Unlock()
	return true, pick(removeErr != nil, Err("internal_error"), (*ApiError)(nil))
}
