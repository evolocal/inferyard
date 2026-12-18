package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/platforms"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"path/filepath"
	"sync"
)

const DefaultBenchmarkPort = 48857

var (
	inspectDevice          = platforms.InspectDevice
	reservePortFunc        = listenLoopbackPort
	reservePortOnHostFunc  = listenPortOnHost
	processReservedPortsMu sync.Mutex
	processReservedPorts   = map[int]bool{}
	errCodeMsgKey          = map[string]string{
		"invalid_request":       "core.err.invalid_request",
		"not_found":             "core.err.not_found",
		"conflict":              "core.err.conflict",
		"cli_blocked":           "core.err.cli_blocked",
		"internal_error":        "core.err.internal_error",
		"cli_error":             "core.err.cli_error",
		"cli_unavailable":       "core.err.cli_unavailable",
		"cli_outdated":          "core.err.cli_outdated",
		"node_offline":          "core.err.node_offline",
		"node_platform_unknown": "core.err.node_platform_unknown",
		"remote_rpc_failed":     "core.err.remote_rpc_failed",
	}
)

func Err(code string) *ApiError {
	if code == "output_name_exhausted" {
		return &ApiError{Code: code, Message: l10n.TR("core.err.output_name_exhausted")}
	}
	msg := ""
	if key, ok := errCodeMsgKey[code]; ok {
		msg = l10n.TR(key)
	}
	return &ApiError{Code: code, Message: msg, Limitations: []string{}}
}

func Conflict(reason string) *ApiError {
	e := Err("conflict")
	e.Details = map[string]any{"reason": reason}
	if reason == "output_exists" {
		e.Message = l10n.TR("core.err.output_exists")
	}
	return e
}

func (e *ApiError) Error() string {
	if e == nil {
		return ""
	}
	return cmp.Or(e.Message, e.Code)
}

func exitError(out CommandOutput, err error) *ApiError {
	if err != nil {
		return apiErrorWithDetail("internal_error", cmp.Or(summarizeStderr(out.Stderr), sanitizeErrorDetail(err.Error())))
	}
	if out.ExitCode == 0 || out.ExitCode == 3 || out.ExitCode == 130 {
		return nil
	}
	code := "cli_error"
	if out.ExitCode == 2 {
		code = "cli_blocked"
	}
	e := Err(code)
	if r, p := inferyard.Parse(out.Stdout); p == nil {
		populateCLIExecutionError(e, &r, out.Stderr)
	} else {
		populateCLIExecutionError(e, nil, out.Stderr)
	}
	return e
}

func (s *Service) Status() StatusResponse {
	p := builtinCLIProbe()
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.activeUpdateWorkloadsLocked()
	return StatusResponse{Status: "ok", Version: Version, Inferyard: p, ActiveRunTasks: int64(w.ActiveRuns), ActiveDownloads: int64(w.ActiveDownloads)}
}

func (s *Service) Device() DeviceResponse { s.mu.Lock(); defer s.mu.Unlock(); return clone(s.device) }

func (s *Service) beginRefreshLocked(flag *bool) (UserSettings, []string, bool, *ApiError) {
	if s.closing || (s.ctx != nil && s.ctx.Err() != nil) {
		return UserSettings{}, nil, false, nil
	}
	if *flag {
		return UserSettings{}, nil, false, Conflict("refresh_in_progress")
	}
	u := clone(s.settings)
	roots := s.allModelsRoots(u)
	if len(roots) == 0 {
		return UserSettings{}, nil, false, Conflict("settings_incomplete")
	}
	*flag = true
	s.postSetupWG.Add(1)
	return u, roots, true, nil
}

func deviceCheckEnvelope(execRes *platforms.DeviceCheckExecution) ([]byte, error) {
	if execRes == nil {
		return nil, errors.New("empty device-check execution")
	}
	var evidenceDir any
	if execRes.EvidenceDir != "" {
		evidenceDir = execRes.EvidenceDir
	}
	limits := execRes.Limitations
	if limits == nil {
		limits = []string{}
	}
	return canonicaljson.MarshalCompact(map[string]any{
		"command": "device-check", "status": execRes.Status, "completeness": execRes.Completeness,
		"run_id": nil, "evidence_dir": evidenceDir, "limitations": limits, "details": execRes.Details,
	})
}

func parseDeviceRefreshResult(execRes *platforms.DeviceCheckExecution) (json.RawMessage, *ApiError) {
	if execRes == nil {
		return nil, Err("internal_error")
	}
	if execRes.ExitCode != 0 && execRes.ExitCode != 2 {
		raw, err := deviceCheckEnvelope(execRes)
		if err != nil {
			return nil, Err("internal_error")
		}
		return nil, cmp.Or(exitError(CommandOutput{ExitCode: execRes.ExitCode, Stdout: raw}, nil), Err("cli_error"))
	}
	if execRes.Status == "" || execRes.Completeness == "" || execRes.Details == nil {
		return nil, Err("internal_error")
	}
	detailsRaw, err := canonicaljson.MarshalCompact(execRes.Details)
	if err != nil {
		return nil, Err("internal_error")
	}
	res := inferyard.CommandResult{
		Command:      "device-check",
		Status:       execRes.Status,
		Completeness: execRes.Completeness,
		Details:      detailsRaw,
	}
	if _, err = inferyard.ParseDeviceCheck(res); err != nil {
		return nil, Err("internal_error")
	}
	return detailsRaw, nil
}

var inspectDeviceStubbed bool

func SetTestInspectDevice(fn func(context.Context, platforms.InspectDeviceOptions) (*platforms.DeviceCheckExecution, error)) func() {
	prev := inspectDevice
	prevStubbed := inspectDeviceStubbed
	inspectDevice = fn
	inspectDeviceStubbed = true
	return func() {
		inspectDevice = prev
		inspectDeviceStubbed = prevStubbed
	}
}

func runDeviceRefresh(
	ctx context.Context,
	roots []string,
	fn func(context.Context, platforms.InspectDeviceOptions) (*platforms.DeviceCheckExecution, error),
	onPreliminary func(json.RawMessage),
) (json.RawMessage, *ApiError) {
	return runDeviceRefreshWithModels(ctx, roots, nil, fn, onPreliminary)
}

func runDeviceRefreshWithModels(
	ctx context.Context,
	roots []string,
	preScannedModels []map[string]any,
	fn func(context.Context, platforms.InspectDeviceOptions) (*platforms.DeviceCheckExecution, error),
	onPreliminary func(json.RawMessage),
) (json.RawMessage, *ApiError) {
	ctx = normalizeProgressCtx(ctx)
	if ctx.Err() != nil {
		return nil, Err("cancelled")
	}
	var hook func(map[string]any)
	if onPreliminary != nil {
		hook = func(details map[string]any) {
			if raw, err := canonicaljson.MarshalCompact(details); err == nil && len(raw) > 0 {
				onPreliminary(raw)
			}
		}
	}
	execRes, err := fn(ctx, platforms.InspectDeviceOptions{
		ModelsRoots:      roots,
		NoModelsRoots:    len(roots) == 0,
		OnPreliminary:    hook,
		PreScannedModels: preScannedModels,
	})
	if isContextCancelled(ctx, err) {
		return nil, Err("cancelled")
	}
	if err != nil {
		return nil, Err("internal_error")
	}
	return parseDeviceRefreshResult(execRes)
}

func parseWizardDeviceCheckArgs(args []string) (platforms.InspectDeviceOptions, *ApiError) {
	var opts platforms.InspectDeviceOptions
	for i := 0; i < len(args); i++ {
		flag := args[i]
		if flag == "--json" {
			continue
		}
		if flag == "--no-models-roots" {
			opts.NoModelsRoots = true
			continue
		}
		if i+1 >= len(args) {
			return opts, Err("invalid_request")
		}
		i++
		if !applyDeviceCheckValueFlag(&opts, flag, args[i]) {
			return opts, Err("invalid_request")
		}
	}
	return opts, nil
}

func applyDeviceCheckValueFlag(opts *platforms.InspectDeviceOptions, flag, val string) bool {
	switch flag {
	case "--models-root":
		opts.ModelsRoots = append(opts.ModelsRoots, val)
	case "--disk-path":
		opts.DiskPath = val
	case "--model":
		opts.ModelPath = val
	case "--out":
		opts.OutDir = val
	default:
		return false
	}
	return true
}

func (s *Service) resolveWizardDeviceCheckOptions(args []string) (platforms.InspectDeviceOptions, *ApiError) {
	opts, apiErr := parseWizardDeviceCheckArgs(args)
	if apiErr != nil {
		return opts, apiErr
	}
	if !opts.NoModelsRoots && len(opts.ModelsRoots) == 0 && opts.ModelPath == "" {
		models := s.modelsRoot(s.userSettings())
		if models == nil {
			return opts, Conflict("settings_incomplete")
		}
		opts.ModelsRoots = []string{*models}
	}
	return opts, nil
}

func filterFixedReasons(reasons []string) []string {
	var out []string
	for _, reason := range reasons {
		if fixedReason.MatchString(reason) {
			out = append(out, reason)
		}
	}
	return out
}

func (s *Service) finishWizardDeviceCheck(execRes *platforms.DeviceCheckExecution, err error) (WizardResult, *ApiError) {
	result := WizardResult{Tasks: []RunTask{}}
	if execRes == nil || (err != nil && execRes.ExitCode == 0) {
		return result, Err("internal_error")
	}
	result.Status, result.ExitCode = inferyard.MapExitCode(execRes.ExitCode), execRes.ExitCode
	if execRes.ExitCode != 0 {
		result.Limitations = filterFixedReasons(execRes.Limitations)
		return result, nil
	}
	return result, s.wizardFinalizeSuccess("device-check", nil)
}

func (s *Service) makeDevicePreliminaryHook(gen uint64, capturedAt string, needsPrelim bool) func(json.RawMessage) {
	if !needsPrelim {
		return nil
	}
	return func(prelim json.RawMessage) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if gen != s.deviceGeneration || len(s.device.Snapshot) > 0 {
			return
		}
		s.device.Snapshot, s.device.CapturedAt = prelim, ptr(capturedAt)
		s.Bus.Publish("device.updated", map[string]any{"snapshot": s.device.Snapshot, "captured_at": s.device.CapturedAt, "error": nil})
	}
}

func (s *Service) commitDeviceRefresh(gen uint64, capturedAt string, snapshot json.RawMessage, failure *ApiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if gen != s.deviceGeneration {
		return
	}
	s.device.Refreshing = false
	if failure == nil {
		s.device.Snapshot, s.device.CapturedAt, s.device.HostMemoryCapturedAt = snapshot, ptr(capturedAt), nil
	}
	s.device.LastError = failure
	s.Bus.Publish("device.updated", map[string]any{"snapshot": s.device.Snapshot, "captured_at": s.device.CapturedAt, "error": failure})
}

func (s *Service) RefreshDevice() *ApiError {
	s.mu.Lock()
	_, roots, ok, apiErr := s.beginRefreshLocked(&s.device.Refreshing)
	if !ok {
		s.mu.Unlock()
		return apiErr
	}
	gen, capturedAt, ctx, fn, needsPrelim := s.deviceGeneration, now(), s.ctx, inspectDevice, len(s.device.Snapshot) == 0
	s.mu.Unlock()
	onPreliminary := s.makeDevicePreliminaryHook(gen, capturedAt, needsPrelim)
	go func() {
		defer s.postSetupWG.Done()
		devCtx := s.withWorkspaceModelCache(ctx)
		snapshot, failure := runDeviceRefresh(devCtx, roots, fn, onPreliminary)
		s.commitDeviceRefresh(gen, capturedAt, snapshot, failure)
	}()
	return nil
}

// refreshDeviceAndAssets runs a single model-root walk via scanAssets and feeds
// the discovered GGUF inventory into inspectDevice so startup and root changes
// do not traverse model directories twice concurrently.
func (s *Service) refreshDeviceAndAssets() {
	if scanAssetsStubbed || inspectDeviceStubbed {
		_ = s.RefreshDevice()
		_ = s.RefreshAssets()
		return
	}
	s.mu.Lock()
	if s.closing || (s.ctx != nil && s.ctx.Err() != nil) {
		s.mu.Unlock()
		return
	}
	if s.assets.AssetsRefreshing || s.device.Refreshing {
		s.mu.Unlock()
		_ = s.RefreshAssets()
		_ = s.RefreshDevice()
		return
	}
	u := clone(s.settings)
	roots := s.allModelsRoots(u)
	if len(roots) == 0 {
		s.mu.Unlock()
		return
	}
	s.assets.AssetsRefreshing = true
	s.device.Refreshing = true
	s.postSetupWG.Add(1)
	assetsGen, deviceGen := s.assetsGen, s.deviceGeneration
	capturedAt, ctx := now(), s.ctx
	scanFn, inspectFn := scanAssets, inspectDevice
	needsPrelim := len(s.device.Snapshot) == 0
	s.mu.Unlock()
	s.evictRegistryCache()

	onPreliminary := s.makeDevicePreliminaryHook(deviceGen, capturedAt, needsPrelim)
	go func() {
		defer s.postSetupWG.Done()
		cachedCtx := s.withWorkspaceModelCache(ctx)
		assetSnap, parsed, ggufModels, assetFailure := runAssetRefreshDetailed(cachedCtx, roots, scanFn)
		s.mu.Lock()
		if assetsGen == s.assetsGen {
			s.assets.AssetsRefreshing = false
			if assetFailure == nil {
				s.assets.Snapshot, s.assets.Parsed, s.assets.CapturedAt, s.assets.AssetsError = assetSnap, parsed, ptr(now()), nil
			} else {
				s.assets.AssetsError = assetFailure
			}
			s.evictRegistryCache()
			s.Bus.Publish("assets.updated", map[string]any{"snapshot": s.assets.Snapshot, "captured_at": s.assets.CapturedAt, "error": s.assets.AssetsError})
		}
		s.mu.Unlock()

		var preScanned []map[string]any
		if assetFailure == nil {
			preScanned = ggufModels
		}
		devSnap, devFailure := runDeviceRefreshWithModels(cachedCtx, roots, preScanned, inspectFn, onPreliminary)
		s.commitDeviceRefresh(deviceGen, capturedAt, devSnap, devFailure)
	}()
}

func (s *Service) ConfigDir() string { return filepath.Dir(s.settingsPath) }

func terminal(state string) bool { return state == "done" || state == "failed" || state == "cancelled" }
