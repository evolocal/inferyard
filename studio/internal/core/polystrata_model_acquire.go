package core

import (
	"cmp"
	"context"
	"inferyard/internal/provisioning"
	"path/filepath"
	"slices"
	"strings"
)

type PolystrataModelRequest struct {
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

func validPolystrataSourceURL(raw string) bool {
	return raw == "" || !strings.Contains(raw, "://") || validEngineSource(raw)
}

func validPolystrataOptions(ctxTokens int, backend, modelSource string) bool {
	if ctxTokens != 0 && (ctxTokens < 1 || ctxTokens > 524288) {
		return false
	}
	if backend != "" && !slices.Contains([]string{"auto", "cuda", "hip", "metal"}, backend) {
		return false
	}
	return modelSource == "" || slices.Contains([]string{"auto", "huggingface", "modelscope"}, modelSource)
}

func validatePolystrataCommon(ctxTokens int, backend, modelSource string, texts, absPaths []string) *ApiError {
	if !validPolystrataOptions(ctxTokens, backend, modelSource) {
		return Err("invalid_request")
	}
	for _, value := range texts {
		if strings.ContainsAny(value, "\x00\r\n") {
			return Err("invalid_request")
		}
	}
	for _, absPath := range absPaths {
		if absPath != "" && (!filepath.IsAbs(absPath) || strings.ContainsAny(absPath, "\x00\r\n")) {
			return Err("invalid_request")
		}
	}
	return nil
}

func validatePolystrataSetupRequest(req PolystrataSetupRequest) *ApiError {
	if req.OutName != "" && !ValidDownloadName(req.OutName) {
		return Err("invalid_request")
	}
	if err := validatePolystrataCommon(req.Context, req.Backend, req.ModelSource,
		[]string{req.Family, req.Model, req.Source, req.PrebuiltSource, req.DisplayVersion},
		[]string{req.GGUFPath, req.DataDir},
	); err != nil {
		return err
	}
	if !validPolystrataSourceURL(req.Source) || !validPolystrataSourceURL(req.PrebuiltSource) ||
		(req.PrebuiltSHA256 != "" && !isHex64(req.PrebuiltSHA256)) {
		return Err("invalid_request")
	}
	return nil
}

func polystrataDisplayName(req PolystrataSetupRequest) string {
	parts := []string{"PolyStrata"}
	if req.EngineOnly {
		if v := strings.TrimSpace(req.DisplayVersion); v != "" {
			parts = append(parts, v)
		}
		return strings.Join(parts, " · ")
	}
	for _, s := range []string{req.Family, req.Model} {
		if v := strings.TrimSpace(s); v != "" {
			parts = append(parts, v)
		}
	}
	return strings.Join(parts, " · ")
}

func samePolystrataRequest(a, b *PolystrataSetupRequest) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.EngineOnly != b.EngineOnly || a.Context != b.Context {
		return false
	}
	pairs := [][2]string{
		{a.Family, b.Family}, {a.Model, b.Model}, {a.Backend, b.Backend},
		{a.ModelSource, b.ModelSource}, {a.GGUFPath, b.GGUFPath}, {a.Source, b.Source},
		{a.PrebuiltSource, b.PrebuiltSource}, {a.OutName, b.OutName}, {a.DataDir, b.DataDir},
	}
	for _, pair := range pairs {
		if strings.TrimSpace(pair[0]) != strings.TrimSpace(pair[1]) {
			return false
		}
	}
	return true
}

func validatePolystrataModelRequest(req PolystrataModelRequest) *ApiError {
	if strings.TrimSpace(req.Family) == "" || strings.TrimSpace(req.Model) == "" {
		return Err("invalid_request")
	}
	return validatePolystrataCommon(req.Context, req.Backend, req.ModelSource,
		[]string{req.Family, req.Model, req.Title, req.CatalogID}, []string{req.Installation, req.DataDir})
}

func polystrataModelDisplayName(req PolystrataModelRequest) string {
	return cmp.Or(strings.TrimSpace(req.Title), "PolyStrata · "+strings.TrimSpace(req.Family)+" · "+strings.TrimSpace(req.Model))
}

func samePolystrataModelRequest(a, b *PolystrataModelRequest) bool {
	if a == nil || b == nil {
		return a == b
	}
	return strings.EqualFold(strings.TrimSpace(a.Family), strings.TrimSpace(b.Family)) &&
		strings.EqualFold(strings.TrimSpace(a.Model), strings.TrimSpace(b.Model)) &&
		strings.TrimSpace(a.Installation) == strings.TrimSpace(b.Installation)
}

func newPolystrataModelEntry(req PolystrataModelRequest, state, instPath, dataDir string, cancel context.CancelFunc, apiErr *ApiError) *downloadEntry {
	reqCopy, ts := req, now()
	var instPtr *string
	if trimmed := strings.TrimSpace(instPath); trimmed != "" {
		instPtr = ptr(trimmed)
	}
	task := DownloadTask{
		Kind: "polystrata_model", DisplayName: polystrataModelDisplayName(req), TaskId: uuid(),
		State: state, Stage: "preflight", ModelSource: strings.TrimSpace(req.ModelSource),
		SourceUrl: "polystrata://" + strings.TrimSpace(req.Family) + "/" + strings.TrimSpace(req.Model),
		OutName:   sanitizeEngineUpdateOutName("polystrata", strings.TrimSpace(req.Family)+"-"+strings.TrimSpace(req.Model)),
		OutDir:    strings.TrimSpace(dataDir), TotalBytes: optPositiveInt64(req.TotalBytes), InstallationPath: instPtr, StartedAt: ts, Error: apiErr,
	}
	if apiErr != nil {
		task.FinishedAt = ptr(ts)
	}
	return &downloadEntry{Task: task, cancel: cancel, polystrataModel: &reqCopy, dataDir: strings.TrimSpace(dataDir)}
}

func (s *Service) findInstalledPolystrataInstallation() (instPath, dataDir string) {
	reg, checks := s.registry(), s.EngineChecks()
	var fallbackInst, fallbackData string
	for _, entry := range reg.engines {
		if entry.engine.Family != "polystrata" || strings.TrimSpace(entry.installation) == "" {
			continue
		}
		declWorkDir, declDataDir := readPolystrataInstallDirs(entry.installation)
		resolvedData := strings.TrimSpace(declDataDir)
		if resolvedData == "" || !filepath.IsAbs(resolvedData) {
			resolvedData = existingPolystrataDataDir(cmp.Or(strings.TrimSpace(declWorkDir), filepath.Dir(entry.installation)))
		}
		if elig, ok := checks.Engines[entry.engine.Name]; ok && elig.State == EngineCheckEligible {
			return entry.installation, resolvedData
		}
		if fallbackInst == "" {
			fallbackInst, fallbackData = entry.installation, resolvedData
		}
	}
	return fallbackInst, fallbackData
}

func (s *Service) createPolystrataModelViaSetup(req PolystrataModelRequest, dataDir string, retry *downloadRetrySpec) (DownloadTask, *ApiError) {
	reqBackend := strings.ToLower(strings.TrimSpace(req.Backend))
	if reqBackend == "" || reqBackend == "auto" {
		if detected := detectPolystrataBackendFromSnapshot(s.Device().Snapshot); detected != "" {
			reqBackend, req.Backend = detected, detected
		}
	}
	if spec, ok := defaultPolystrataPrebuilt(CurrentPlatform()); ok && (reqBackend == "" || reqBackend == "auto" || reqBackend == spec.Backend) {
		reqCopy := req
		return s.createPolystrataSetupWithRetry(PolystrataSetupRequest{
			EngineOnly: true, DisplayVersion: polystrataPinnedTag, Backend: strings.TrimSpace(req.Backend), DataDir: dataDir,
		}, sanitizeEngineUpdateOutName("polystrata", polystrataPinnedTag), nil, &reqCopy, retry)
	}
	return s.createPolystrataSetupWithRetry(PolystrataSetupRequest{
		Family: strings.TrimSpace(req.Family), Model: strings.TrimSpace(req.Model),
		Context: req.Context, Backend: strings.TrimSpace(req.Backend), ModelSource: strings.TrimSpace(req.ModelSource), DataDir: dataDir,
	}, "", nil, nil, retry)
}

func (s *Service) CreatePolystrataModelAcquire(req PolystrataModelRequest) (DownloadTask, *ApiError) {
	return s.createPolystrataModelAcquireWithRetry(req, nil)
}

func (s *Service) createPolystrataModelAcquireWithRetry(req PolystrataModelRequest, retry *downloadRetrySpec) (DownloadTask, *ApiError) {
	if failure := validatePolystrataModelRequest(req); failure != nil {
		return DownloadTask{}, failure
	}
	u := s.userSettings()
	req.ModelSource = cmp.Or(strings.TrimSpace(req.ModelSource), NormalizeDownloadSource(u.DownloadSource))
	instPath, dataDir := strings.TrimSpace(req.Installation), strings.TrimSpace(req.DataDir)
	if instPath == "" {
		var detectedData string
		instPath, detectedData = s.findInstalledPolystrataInstallation()
		dataDir = cmp.Or(dataDir, detectedData)
	}
	if instPath == "" {
		return s.createPolystrataModelViaSetup(req, dataDir, retry)
	}
	req.Installation = instPath
	if dataDir == "" {
		if _, declData := readPolystrataInstallDirs(instPath); strings.TrimSpace(declData) != "" && filepath.IsAbs(strings.TrimSpace(declData)) {
			dataDir = strings.TrimSpace(declData)
		}
	}
	dataDir = s.resolveManagedDataDir(u, dataDir, filepath.Dir(instPath), "polystrata-data", "PolyStrata-data")
	req.DataDir = dataDir
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, err := s.admitDownloadWithRetryLocked(retry); err != nil || existing.TaskId != "" {
		return existing, err
	}
	if _, found := s.activeStrataSetupLocked(); found {
		return DownloadTask{}, Conflict("polystrata_setup_active")
	}
	if existing, found := s.activePolystrataSetupLocked(); found {
		if existing.Task.Kind == "polystrata_model" && samePolystrataModelRequest(existing.polystrataModel, &req) {
			return clone(existing.Task), nil
		}
		return DownloadTask{}, Conflict("polystrata_setup_active")
	}
	ctx, cancel := context.WithCancel(s.ctx)
	d := newPolystrataModelEntry(req, "downloading", instPath, dataDir, cancel, nil)
	d.retryOf = retryTaskID(retry)
	snap := s.registerDownloadLocked(d)
	go s.runPolystrataModelAcquire(ctx, d)
	return snap, nil
}

func (s *Service) recordFailedPolystrataModelTask(req PolystrataModelRequest, apiErr *ApiError) {
	if apiErr == nil {
		return
	}
	d := newPolystrataModelEntry(req, "failed", req.Installation, req.DataDir, nil, apiErr)
	s.mu.Lock()
	s.registerDownloadLocked(d)
	s.mu.Unlock()
}

func polystrataModelAcquireOptions(req *PolystrataModelRequest, dataDir, proxy string, env map[string]string, emitter *provisioning.ProgressEmitter) provisioning.PolystrataModelAcquireOptions {
	opts := provisioning.PolystrataModelAcquireOptions{
		DataDir:     dataDir,
		ProxyOrigin: proxy,
		Emitter:     emitter,
		Env:         env,
	}
	if req != nil {
		opts.InstallationPath = strings.TrimSpace(req.Installation)
		opts.Family = strings.TrimSpace(req.Family)
		opts.ModelSize = strings.TrimSpace(req.Model)
		if req.Context > 0 {
			ctxTokens := req.Context
			opts.ContextSize = &ctxTokens
		}
		opts.Backend = strings.TrimSpace(req.Backend)
		opts.ModelSource = strings.TrimSpace(req.ModelSource)
	}
	return opts
}

func (s *Service) finishPolystrataModelSuccess(d *downloadEntry, cfgRaw, instRaw, logPath string) {
	cfgPath, instPath := cleanOrCanonical(cfgRaw), cleanOrCanonical(instRaw)
	s.mu.Lock()
	d.Task.FinishedAt = ptr(now())
	d.Task.State, d.Task.Stage, d.Task.Percent, d.Task.ModelConfigPath = "done", "", ptr(100.0), ptr(cfgPath)
	advanceDownloadProgress(&d.Task, d.Task)
	if instPath != "" {
		d.Task.InstallationPath = ptr(instPath)
	}
	if logPath != "" && isRegularNonSymlink(logPath) {
		d.Task.LogPath = ptr(logPath)
	}
	taskSnap := clone(d.Task)
	s.mu.Unlock()
	s.Bus.Publish("download.state", map[string]any{"task": taskSnap})
	s.goPostSetup(func(asyncCtx context.Context) {
		if asyncCtx.Err() == nil {
			_ = s.RefreshAssets()
		}
	})
}

func (s *Service) runPolystrataModelAcquire(ctx context.Context, d *downloadEntry) {
	defer d.cancel()
	emitter := provisioning.NewProgressEmitter(nil, s.newTransferProgressCallback(d, nil))
	uvDir := s.polystrataUVDir(ctx, false)
	opts := polystrataModelAcquireOptions(d.polystrataModel, d.dataDir, s.downloadProxy(), s.polystrataProvisionEnv(uvDir), emitter)
	details, prepErr := s.runProvisioning(ctx, func(callCtx context.Context) (map[string]any, error) {
		return acquirePolystrataModel(callCtx, opts)
	})
	if prepErr != nil && s.polystrataMirrorRetryEligible(ctx, prepErr, opts.ModelSource, false) {
		// One-shot retry of the same model against the official endpoint. The upstream
		// setup.py owns its own resume logic, so this restarts the model download there.
		cause := mirrorFallbackCauseOf(prepErr)
		retryOpts := opts
		retryOpts.Env = s.polystrataOfficialRetryEnv(uvDir)
		details, prepErr = s.runProvisioning(ctx, func(callCtx context.Context) (map[string]any, error) {
			return acquirePolystrataModel(callCtx, retryOpts)
		})
		if prepErr == nil {
			s.recordMirrorFallback(d, HFMirrorEndpoint, cause)
		}
	}
	if prepErr == nil && ctx.Err() == nil {
		if cfgRaw := strings.TrimSpace(mapString(details, "model_config_path")); cfgRaw != "" {
			s.finishPolystrataModelSuccess(d, cfgRaw, mapString(details, "installation_path"), mapString(details, "log_path"))
			return
		}
	}
	s.finishProvisioningSetupFailure(ctx, d, prepErr, "")
}
