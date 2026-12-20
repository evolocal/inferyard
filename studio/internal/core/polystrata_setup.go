package core

import (
	"cmp"
	"context"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core/sysproxy"
	"inferyard/studio/internal/l10n"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

const (
	polystrataPinnedCommit        = "d62dfacbe185dfbb447e79c5fb1091ae189afc64"
	polystrataDefaultSourceURL    = "https://github.com/simplexai-labs/PolyStrata/archive/" + polystrataPinnedCommit + ".tar.gz"
	polystrataDefaultSourceBytes  = int64(50443059)
	polystrataDefaultSourceSHA256 = "7618eb62d56daec9b3d4d41155d5e5c1f90f0b3278616e3cc18a38d87c753dbf"
)

type PolystrataSetupRequest struct {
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

func (s *Service) activePolystrataSetupLocked() (*downloadEntry, bool) {
	for _, d := range s.downloads {
		if (d.Task.Kind == "polystrata" || d.Task.Kind == "polystrata_model") && d.Task.State == "downloading" {
			return d, true
		}
	}
	return nil, false
}

func (s *Service) CreatePolystrataSetup(req PolystrataSetupRequest) (DownloadTask, *ApiError) {
	preferredBase := ""
	if req.EngineOnly {
		ver := strings.TrimSpace(req.DisplayVersion)
		if ver == "" && (strings.TrimSpace(req.Source) == "" || strings.TrimSpace(req.Source) == polystrataDefaultSourceURL) {
			ver, req.DisplayVersion = polystrataPinnedTag, polystrataPinnedTag
		}
		if ver != "" {
			preferredBase = sanitizeEngineUpdateOutName("polystrata", ver)
		}
	}
	return s.createPolystrataSetup(req, preferredBase, nil, nil)
}

func (s *Service) createPolystrataSetup(req PolystrataSetupRequest, preferredBase string, replaced *replacedEngineTarget, followUp *PolystrataModelRequest) (DownloadTask, *ApiError) {
	return s.createPolystrataSetupWithRetry(req, preferredBase, replaced, followUp, nil)
}

func isDefaultPolystrataSource(raw string) bool {
	s := strings.TrimSpace(raw)
	return s == "" || s == polystrataDefaultSourceURL
}

func applyDefaultPolystrataPrebuilt(req PolystrataSetupRequest, reqBackend string) PolystrataSetupRequest {
	if strings.TrimSpace(req.PrebuiltSource) != "" || !isDefaultPolystrataSource(req.Source) {
		return req
	}
	spec, ok := defaultPolystrataPrebuilt(CurrentPlatform())
	if !ok || (reqBackend != "" && reqBackend != "auto" && reqBackend != spec.Backend) {
		return req
	}
	req.PrebuiltSource, req.PrebuiltSHA256 = spec.URL, spec.SHA256
	if reqBackend == "" {
		req.Backend = spec.Backend
	}
	return req
}

func (s *Service) normalizePolystrataEngineOnlyRequest(req PolystrataSetupRequest) (PolystrataSetupRequest, *ApiError) {
	if !req.EngineOnly {
		return req, nil
	}
	reqBackend := strings.ToLower(strings.TrimSpace(req.Backend))
	if reqBackend == "" || reqBackend == "auto" {
		if detected := detectPolystrataBackendFromSnapshot(s.Device().Snapshot); detected != "" {
			reqBackend, req.Backend = detected, detected
		}
	}
	req = applyDefaultPolystrataPrebuilt(req, reqBackend)
	if strings.TrimSpace(req.PrebuiltSource) == "" || !isHex64(req.PrebuiltSHA256) {
		return req, engineUpdateManualRequiredErr()
	}
	return req, nil
}

func (s *Service) reuseActivePolystrataLocked(root string, req *PolystrataSetupRequest, followUp *PolystrataModelRequest, retry *downloadRetrySpec) (DownloadTask, bool, *ApiError) {
	active, found := s.activePolystrataSetupLocked()
	if !found {
		return DownloadTask{}, false, nil
	}
	retryMatch := retry != nil && active.retryOf == retry.retryOf
	if active.Task.Kind != "polystrata" || (!retryMatch && !samePolystrataRequest(active.polystrata, req)) || !filepath.IsAbs(active.Task.OutDir) {
		return DownloadTask{}, true, Conflict("polystrata_setup_active")
	}
	if _, err := Resolve(root, active.Task.OutDir); err != nil {
		return DownloadTask{}, true, Conflict("polystrata_setup_active")
	}
	if followUp != nil {
		if active.followUpModel != nil && !samePolystrataModelRequest(active.followUpModel, followUp) {
			return DownloadTask{}, true, Conflict("polystrata_setup_active")
		}
		if active.followUpModel == nil {
			fc := *followUp
			active.followUpModel = &fc
			active.Task.RequestedSourceUrl = "polystrata://" + strings.TrimSpace(fc.Family) + "/" + strings.TrimSpace(fc.Model)
		}
	}
	return clone(active.Task), true, nil
}

type polystrataOutputRequest struct {
	root          string
	settings      UserSettings
	req           PolystrataSetupRequest
	preferredBase string
	sourceURL     string
	replaced      *replacedEngineTarget
	retry         *downloadRetrySpec
}

func canReuseExistingPolystrataDir(in polystrataOutputRequest) bool {
	return in.retry == nil && !in.req.EngineOnly && strings.TrimSpace(in.req.OutName) == "" &&
		strings.TrimSpace(in.preferredBase) == "" && in.replaced == nil
}

func (s *Service) resolvePolystrataDataDir(in polystrataOutputRequest, outDir string, resume bool) string {
	dataDir := strings.TrimSpace(in.req.DataDir)
	if dataDir == "" && in.retry != nil {
		dataDir = strings.TrimSpace(in.retry.dataDir)
	}
	if dataDir == "" && resume {
		dataDir = existingPolystrataDataDir(outDir)
	}
	return s.resolveManagedDataDir(in.settings, dataDir, outDir, "polystrata-data", "PolyStrata-data")
}

func (s *Service) resolvePolystrataOutputLocked(in polystrataOutputRequest) (outName, outDir, dataDir string, resume bool, failure *ApiError) {
	if canReuseExistingPolystrataDir(in) {
		if existingName, existingDir, ok := existingManagedPolystrataDir(in.root, in.settings, in.sourceURL); ok {
			outName, outDir, resume = existingName, existingDir, true
		}
	}
	if outDir == "" {
		base := "polystrata"
		if strings.TrimSpace(in.preferredBase) != "" && ValidDownloadName(in.preferredBase) {
			base = in.preferredBase
		}
		if outName, outDir, resume, _, failure = s.resolveOutputWithRetryLocked(in.root, "polystrata", in.settings, in.sourceURL, in.req.OutName, base, in.retry); failure != nil {
			return "", "", "", false, failure
		}
	}
	return outName, outDir, s.resolvePolystrataDataDir(in, outDir, resume), resume, nil
}

func (s *Service) createPolystrataSetupWithRetry(req PolystrataSetupRequest, preferredBase string, replaced *replacedEngineTarget, followUp *PolystrataModelRequest, retry *downloadRetrySpec) (DownloadTask, *ApiError) {
	req, failure := s.normalizePolystrataEngineOnlyRequest(req)
	if failure != nil {
		return DownloadTask{}, failure
	}
	if failure := validatePolystrataSetupRequest(req); failure != nil {
		return DownloadTask{}, failure
	}
	u, root, apiErr := s.prepareDownloadEnv("engine")
	if apiErr != nil {
		return DownloadTask{}, apiErr
	}
	if !req.EngineOnly && strings.TrimSpace(req.ModelSource) == "" {
		req.ModelSource = NormalizeDownloadSource(u.DownloadSource)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, err := s.admitDownloadWithRetryLocked(retry); err != nil || existing.TaskId != "" {
		return existing, err
	}
	if _, found := s.activeStrataSetupLocked(); found {
		return DownloadTask{}, Conflict("polystrata_setup_active")
	}
	if task, handled, err := s.reuseActivePolystrataLocked(root, &req, followUp, retry); handled {
		return task, err
	}
	sourceURL := cmp.Or(strings.TrimSpace(req.Source), polystrataDefaultSourceURL)
	outName, outDir, dataDir, resume, outErr := s.resolvePolystrataOutputLocked(polystrataOutputRequest{
		root: root, settings: u, req: req, preferredBase: preferredBase,
		sourceURL: sourceURL, replaced: replaced, retry: retry,
	})
	if outErr != nil {
		return DownloadTask{}, outErr
	}
	reqCopy := req
	var followUpCopy *PolystrataModelRequest
	requestedModelURI := ""
	if followUp != nil {
		fc := *followUp
		followUpCopy, requestedModelURI = &fc, "polystrata://"+strings.TrimSpace(fc.Family)+"/"+strings.TrimSpace(fc.Model)
	}
	displayName, modelSource, retryOf := polystrataDisplayName(req), strings.TrimSpace(req.ModelSource), ""
	if retry != nil {
		retryOf, displayName, modelSource = retry.retryOf, cmp.Or(retry.displayName, displayName), cmp.Or(retry.modelSource, modelSource)
	}
	ctx, cancel := context.WithCancel(s.ctx)
	d := &downloadEntry{
		Task: DownloadTask{
			Kind: "polystrata", DisplayName: displayName, TaskId: uuid(), State: "downloading", Stage: "preflight",
			ModelSource: modelSource, SourceUrl: sourceURL, RequestedSourceUrl: requestedModelURI,
			OutName: outName, OutDir: outDir, LogPath: ptr(filepath.Join(outDir, ".inferyard-setup.log")), StartedAt: now(),
		},
		cancel: cancel, resume: resume, retryOf: retryOf,
		polystrata: &reqCopy, followUpModel: followUpCopy, dataDir: dataDir, replacedEngine: replaced,
	}
	snap := s.registerDownloadLocked(d)
	go s.runPolystrataSetup(ctx, d)
	return snap, nil
}

func polystrataPrepareOptions(d *downloadEntry, proxy string, env map[string]string, emitter *provisioning.ProgressEmitter) provisioning.PolystrataPrepareOptions {
	opts := provisioning.PolystrataPrepareOptions{
		OutDir:      d.Task.OutDir,
		DataDir:     d.dataDir,
		Resume:      d.resume,
		ProxyOrigin: proxy,
		Emitter:     emitter,
		Env:         env,
	}
	req := d.polystrata
	if req != nil && req.EngineOnly {
		opts.EngineOnly = true
		opts.PrebuiltSource = strings.TrimSpace(req.PrebuiltSource)
		opts.PrebuiltExpectedSHA256 = strings.TrimSpace(req.PrebuiltSHA256)
		opts.Backend = strings.TrimSpace(req.Backend)
	} else if req != nil {
		opts.Family = strings.TrimSpace(req.Family)
		opts.ModelSize = strings.TrimSpace(req.Model)
		if req.Context > 0 {
			ctxTokens := req.Context
			opts.ContextSize = &ctxTokens
		}
		opts.Backend = strings.TrimSpace(req.Backend)
		opts.ModelSource = strings.TrimSpace(req.ModelSource)
		opts.GGUFPath = strings.TrimSpace(req.GGUFPath)
	}
	src := ""
	if req != nil {
		src = strings.TrimSpace(req.Source)
	}
	if src == "" || src == polystrataDefaultSourceURL {
		opts.Source, opts.ExpectedSHA256 = polystrataDefaultSourceURL, polystrataDefaultSourceSHA256
	} else {
		opts.Source = src
	}
	return opts
}

func pathContainsDir(pathEnv, dir string) bool {
	cleaned := strings.TrimSpace(dir)
	if cleaned == "" {
		return false
	}
	target := filepath.Clean(cleaned)
	for _, entry := range filepath.SplitList(pathEnv) {
		if strings.TrimSpace(entry) == "" {
			continue
		}
		if entryClean := filepath.Clean(entry); (runtime.GOOS == "windows" && strings.EqualFold(entryClean, target)) || entryClean == target {
			return true
		}
	}
	return false
}

var polystrataAllowUVDownload = func() bool { return !preparePolystrataMocked }

func (s *Service) toolsDir() string {
	if strings.TrimSpace(s.settingsPath) == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(s.settingsPath), "tools")
}

func (s *Service) findOrDownloadPolystrataUV(ctx context.Context, toolsDir string, allowDownload bool) (string, bool) {
	if !s.beginExec() {
		return "", false
	}
	uvPath, sawIncompatible := managedEngineFindUV(ctx, toolsDir)
	s.execWG.Done()
	if uvPath != "" {
		return uvPath, sawIncompatible
	}
	if allowDownload && toolsDir != "" && ctx.Err() == nil {
		if dlUV, failure := managedEngineDownloadUV(sysproxy.WithInstallProxy(ctx, s.downloadProxy()), toolsDir); failure == nil {
			return dlUV, sawIncompatible
		}
	}
	if sawIncompatible && ctx.Err() == nil && s.beginExec() {
		fallbackUV, sawBroken := findWorkingUV(ctx, toolsDir)
		s.execWG.Done()
		if fallbackUV != "" {
			return fallbackUV, sawBroken
		}
	}
	return "", sawIncompatible
}

func (s *Service) polystrataUVDir(ctx context.Context, allowDownload bool) string {
	ctx = cmp.Or[context.Context](ctx, context.Background())
	if ctx.Err() != nil {
		return ""
	}
	uvPath, sawIncompatible := s.findOrDownloadPolystrataUV(ctx, s.toolsDir(), allowDownload)
	if uvPath == "" {
		return ""
	}
	uvDir := filepath.Dir(uvPath)
	if !sawIncompatible && pathContainsDir(os.Getenv("PATH"), uvDir) {
		return ""
	}
	return uvDir
}

func (s *Service) runPolystrataSetup(ctx context.Context, d *downloadEntry) {
	defer d.cancel()
	emitter := provisioning.NewProgressEmitter(nil, s.newTransferProgressCallback(d, nil))
	uvDir := s.polystrataUVDir(ctx, polystrataAllowUVDownload())
	if ctx.Err() != nil {
		s.finishProvisioningSetupFailure(ctx, d, ctx.Err(), ".inferyard-setup.log")
		return
	}
	opts := polystrataPrepareOptions(d, s.downloadProxy(), s.polystrataProvisionEnv(uvDir), emitter)
	details, prepErr := s.runProvisioning(ctx, func(callCtx context.Context) (map[string]any, error) {
		return preparePolystrata(provisioning.WithInstallerEmitter(callCtx, emitter), opts)
	})
	if prepErr != nil && s.polystrataMirrorRetryEligible(ctx, prepErr, opts.ModelSource, opts.EngineOnly) {
		// One-shot retry of the same model against the official endpoint. The first attempt
		// already passed output-directory checks and prepared the runtime tree before failing
		// in downloading_model, so Resume=true reuses this task's runtime instead of tripping
		// output_exists while setup.py re-runs the model download against the official hub.
		cause := mirrorFallbackCauseOf(prepErr)
		retryOpts := opts
		retryOpts.Resume = true
		retryOpts.Env = s.polystrataOfficialRetryEnv(uvDir)
		details, prepErr = s.runProvisioning(ctx, func(callCtx context.Context) (map[string]any, error) {
			return preparePolystrata(provisioning.WithInstallerEmitter(callCtx, emitter), retryOpts)
		})
		if prepErr == nil {
			s.recordMirrorFallback(d, HFMirrorEndpoint, cause)
		}
	}
	if prepErr == nil {
		if instPath := strings.TrimSpace(mapString(details, "installation_path")); instPath != "" {
			s.finishInstalledEngineSetup(ctx, d, installedEngineArtifacts{instPath, mapString(details, "model_config_path"), mapString(details, "log_path")},
				func(registeredPath string) {
					s.cleanupReplacedManagedPolystrataEngine(d.replacedEngine, registeredPath)
					s.VerifyEngines()
				},
				func(asyncCtx context.Context, registeredPath string, followUp *PolystrataModelRequest) {
					if asyncCtx.Err() != nil {
						return
					}
					_ = s.RefreshAssets()
					s.publishEngineUpdatesEvent(false)
					if followUp != nil && asyncCtx.Err() == nil {
						nextReq := *followUp
						nextReq.Installation = registeredPath
						if _, err := s.CreatePolystrataModelAcquire(nextReq); err != nil {
							s.recordFailedPolystrataModelTask(nextReq, err)
						}
					}
				},
			)
			return
		}
	}
	s.finishProvisioningSetupFailure(ctx, d, prepErr, ".inferyard-setup.log")
}

// installedEngineArtifacts are the raw paths a finished setup reports back.
type installedEngineArtifacts struct {
	instPath, modelCfgPath, logPath string
}

func (s *Service) removeCancelledEngineDeclaration(rawInstPath, outDir string) {
	if strings.TrimSpace(rawInstPath) == "" || filepath.Base(rawInstPath) != "installation.json" {
		return
	}
	info, err := os.Lstat(rawInstPath)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return
	}
	if strings.TrimSpace(outDir) != "" {
		canonOut, err1 := canonical(outDir)
		canonParent, err2 := canonical(filepath.Dir(rawInstPath))
		if err1 != nil || err2 != nil || (!sameFileOrPath(canonOut, canonParent) && !withinCanonicalDir(canonOut, canonParent)) {
			return
		}
	}
	canonInst, err := canonical(rawInstPath)
	if err != nil {
		return
	}
	s.settingsMu.Lock()
	registered := slices.Contains(s.userSettings().EngineInstallations, canonInst)
	s.settingsMu.Unlock()
	if !registered {
		_ = os.Remove(rawInstPath)
	}
}

func (s *Service) finishInstalledEngineSetup(
	ctx context.Context, d *downloadEntry, art installedEngineArtifacts,
	onRegistered func(string), onDoneAsync func(context.Context, string, *PolystrataModelRequest),
) {
	rawInstPath, rawModelCfgPath, logPath := art.instPath, art.modelCfgPath, art.logPath
	instPath := cleanOrCanonical(rawInstPath)
	var regErr *ApiError
	committed := false
	if ctx.Err() == nil {
		s.applyTransferProgress(d, transferProgressLine{
			Stage: "verifying_installation", Step: ptr(4), StepTotal: ptr(4),
			Detail: ptr(l10n.TR("core.polystrata.setup.verifying_installation")),
		})
		_, regErr = s.registerEngineInstallationForDownload(ctx, rawInstPath, d)
		committed = regErr == nil
	}
	if !committed && ctx.Err() != nil {
		s.removeCancelledEngineDeclaration(rawInstPath, d.Task.OutDir)
	}
	s.mu.Lock()
	d.Task.FinishedAt = ptr(now())
	if committed || ctx.Err() == nil {
		d.Task.InstallationPath = ptr(instPath)
	}
	if logPath != "" {
		d.Task.LogPath = ptr(logPath)
	}
	if rawModelCfgPath != "" {
		d.Task.ModelConfigPath = ptr(cleanOrCanonical(rawModelCfgPath))
	}
	switch {
	case committed:
		d.Task.State, d.Task.Stage, d.Task.Percent, d.Task.EnginePath = "done", "", ptr(100.0), ptr(instPath)
		advanceDownloadProgress(&d.Task, d.Task)
	case ctx.Err() != nil:
		d.Task.State = "cancelled"
	default:
		d.Task.State, d.Task.Error = "failed", regErr
	}
	doneOK, taskSnap, followUp := d.Task.State == "done", clone(d.Task), clone(d.followUpModel)
	s.mu.Unlock()
	if doneOK && onRegistered != nil {
		onRegistered(instPath)
	}
	s.Bus.Publish("download.state", map[string]any{"task": taskSnap})
	if doneOK && onDoneAsync != nil {
		s.goPostSetup(func(asyncCtx context.Context) {
			onDoneAsync(asyncCtx, instPath, followUp)
		})
	}
}

func (s *Service) finishProvisioningSetupFailure(ctx context.Context, d *downloadEntry, prepErr error, fallbackLogName string) {
	apiErr, errLogPath := provisioningErrorToAPI(ctx, prepErr)
	s.mu.Lock()
	if errLogPath != "" {
		d.Task.LogPath = ptr(errLogPath)
	}
	if fallbackLogName != "" && d.Task.LogPath == nil && d.Task.OutDir != "" {
		d.Task.LogPath = ptr(filepath.Join(d.Task.OutDir, fallbackLogName))
	}
	if d.Task.LogPath != nil && !isRegularNonSymlink(*d.Task.LogPath) {
		d.Task.LogPath = nil
	}
	d.Task.FinishedAt, d.Task.BytesPerSecond = ptr(now()), nil
	if isProvisioningCancelled(ctx, prepErr) {
		d.Task.State = "cancelled"
	} else {
		d.Task.State, d.Task.Error = "failed", apiErr
	}
	snap := clone(d.Task)
	s.mu.Unlock()
	s.Bus.Publish("download.state", map[string]any{"task": snap})
}
