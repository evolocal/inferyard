package core

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/BurntSushi/toml"
	"inferyard/internal/catalog"
	"inferyard/internal/platforms"
	"inferyard/internal/preparation"
	"inferyard/internal/provisioning"
	"inferyard/internal/reporting"
	"inferyard/internal/supervisor/proctree"
	"inferyard/studio/internal/core/sysproxy"
	"inferyard/studio/internal/core/version"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// --- Environment Setup & Provisioning Orchestration ---

type EnvironmentPhase string

const (
	EnvPhaseIdle      EnvironmentPhase = "idle"
	EnvPhaseRunning   EnvironmentPhase = "running"
	EnvPhaseReady     EnvironmentPhase = "ready"
	EnvPhaseCancelled EnvironmentPhase = "cancelled"
	EnvPhaseFailed    EnvironmentPhase = "failed"
)

type SetupStepID string

const (
	StepDirectories SetupStepID = "directories"
	StepWorkspace   SetupStepID = "workspace"
	StepDeviceScan  SetupStepID = "device_scan"
)

type SetupStepStatus string

const (
	StepPending SetupStepStatus = "pending"
	StepRunning SetupStepStatus = "running"
	StepDone    SetupStepStatus = "done"
	StepFailed  SetupStepStatus = "failed"
	StepSkipped SetupStepStatus = "skipped"
)

type SetupStep struct {
	ID       SetupStepID     `json:"id"`
	Status   SetupStepStatus `json:"status"`
	Summary  string          `json:"summary,omitempty"`
	Detail   string          `json:"detail,omitempty"`
	Progress *float64        `json:"progress,omitempty"`
	Error    *ApiError       `json:"error,omitempty"`
}

type EnvironmentState struct {
	Seq           uint64           `json:"seq"`
	Phase         EnvironmentPhase `json:"phase"`
	Trigger       string           `json:"trigger,omitempty"`
	TargetVersion string           `json:"target_version,omitempty"`
	Steps         []SetupStep      `json:"steps"`
	Cancelable    bool             `json:"cancelable"`
	Error         *ApiError        `json:"error,omitempty"`
}

var envDeviceWaitLimit = 8 * time.Second

func envTargetVersion() string {
	v := strings.TrimPrefix(strings.TrimSpace(Version), "v")
	if _, ok := version.ParseSemver(v); ok {
		return v
	}
	return ""
}

func isReadinessComplete(r Readiness) bool {
	return r.CLI.Status == "ok" && r.Workspace.Initialized && r.Results.Exists && r.Models.Exists
}

func defaultSetupSteps(r Readiness, hasDevice bool) []SetupStep {
	st := func(done bool) SetupStepStatus {
		if done {
			return StepDone
		}
		return StepPending
	}
	return []SetupStep{
		{ID: StepDirectories, Status: st(r.Results.Exists && r.Models.Exists && r.Workspace.Configured), Summary: strings.TrimSpace(str(r.Workspace.Path))},
		{ID: StepWorkspace, Status: st(r.Workspace.Initialized)},
		{ID: StepDeviceScan, Status: st(hasDevice)},
	}
}

func cloneEnvState(st EnvironmentState) EnvironmentState {
	out := clone(st)
	if out.Phase == "" {
		out.Phase = EnvPhaseIdle
	}
	if len(out.Steps) == 0 {
		out.Steps = []SetupStep{{ID: StepDirectories, Status: StepPending}, {ID: StepWorkspace, Status: StepPending}, {ID: StepDeviceScan, Status: StepPending}}
	}
	return out
}

func (s *Service) EnvironmentStatus() EnvironmentState {
	if s == nil {
		return cloneEnvState(EnvironmentState{Phase: EnvPhaseIdle})
	}
	s.envMu.Lock()
	initialized, cur := s.envState.Phase != "", cloneEnvState(s.envState)
	s.envMu.Unlock()
	if initialized {
		return cur
	}
	r := s.Readiness()
	s.mu.Lock()
	hasDevice := s.device.CapturedAt != nil && s.device.LastError == nil
	s.mu.Unlock()
	phase := EnvPhaseIdle
	if isReadinessComplete(r) {
		phase = EnvPhaseReady
	}
	return EnvironmentState{Phase: phase, TargetVersion: envTargetVersion(), Steps: defaultSetupSteps(r, hasDevice)}
}

func (s *Service) publishEnvironmentLocked() {
	s.envState.Seq++
	if s.Bus != nil {
		_ = s.Bus.Publish("env.state", map[string]any{"environment": cloneEnvState(s.envState)})
	}
}

func (s *Service) updateEnvironmentStep(runID uint64, id SetupStepID, fn func(*SetupStep)) {
	s.envMu.Lock()
	defer s.envMu.Unlock()
	if s.envRunID != runID {
		return
	}
	for i := range s.envState.Steps {
		if s.envState.Steps[i].ID == id {
			fn(&s.envState.Steps[i])
			break
		}
	}
	s.publishEnvironmentLocked()
}

func (s *Service) finishEnvironmentLocked(runID uint64, phase EnvironmentPhase, apiErr *ApiError) bool {
	if s.envRunID != runID {
		return false
	}
	s.envCancel, s.envState.Phase, s.envState.Cancelable, s.envState.Error = nil, phase, false, clone(apiErr)
	s.publishEnvironmentLocked()
	return true
}

func (s *Service) StartAutoEnvironmentSetup() {
	if s == nil {
		return
	}
	s.envAutoOnce.Do(func() {
		s.envMu.Lock()
		s.envAutoEnabled = true
		s.envMu.Unlock()
		go func() {
			if s.ctx != nil && s.ctx.Err() != nil {
				return
			}
			r := s.Readiness()
			if s.ctx != nil && s.ctx.Err() != nil {
				return
			}
			if isReadinessComplete(r) {
				s.markReadyFromReadiness(r)
				return
			}
			_, _ = s.runEnvironmentSetup(s.ctx, "auto", false)
		}()
	})
}

func (s *Service) markReadyFromReadiness(r Readiness) {
	s.mu.Lock()
	hasDevice := s.device.CapturedAt != nil && s.device.LastError == nil
	s.mu.Unlock()
	s.envMu.Lock()
	if s.envState.Phase != EnvPhaseRunning {
		s.envRunID++
		s.envState = EnvironmentState{Seq: s.envState.Seq, Phase: EnvPhaseReady, TargetVersion: envTargetVersion(), Steps: defaultSetupSteps(r, hasDevice)}
		s.publishEnvironmentLocked()
	}
	s.envMu.Unlock()
}

func (s *Service) StartEnvironmentSetup() {
	if s == nil {
		return
	}
	s.envMu.Lock()
	running := s.envState.Phase == EnvPhaseRunning
	s.envMu.Unlock()
	if !running {
		go func() { _, _ = s.runEnvironmentSetup(s.ctx, "manual", false) }()
	}
}

func (s *Service) EnsureEnvironment(ctx context.Context) (EnvironmentState, *ApiError) {
	if s == nil {
		return cloneEnvState(EnvironmentState{Phase: EnvPhaseIdle}), Err("internal_error")
	}
	return s.runEnvironmentSetup(cmp.Or[context.Context](ctx, s.ctx, context.Background()), "manual", false)
}

func (s *Service) CancelEnvironmentSetup() EnvironmentState {
	if s == nil {
		return cloneEnvState(EnvironmentState{Phase: EnvPhaseIdle})
	}
	s.envMu.Lock()
	cancel := s.envCancel
	s.envCancel = nil
	if s.envState.Phase == EnvPhaseRunning {
		s.envRunID++
		s.envState.Phase, s.envState.Cancelable, s.envState.Error = EnvPhaseCancelled, false, nil
		for i := range s.envState.Steps {
			if s.envState.Steps[i].Status == StepRunning {
				s.envState.Steps[i].Status, s.envState.Steps[i].Detail, s.envState.Steps[i].Progress = StepPending, "", nil
			}
		}
		s.publishEnvironmentLocked()
	}
	out := cloneEnvState(s.envState)
	s.envMu.Unlock()
	if cancel != nil {
		cancel()
	}
	return out
}

func (s *Service) onEnvironmentSettingsChanged(workspaceChanged, networkChanged bool) {
	if s == nil || (!workspaceChanged && !networkChanged) {
		return
	}
	s.envMu.Lock()
	autoEnabled, phase := s.envAutoEnabled, s.envState.Phase
	s.envMu.Unlock()
	if !autoEnabled && phase == "" {
		return
	}
	r := s.Readiness()
	if isReadinessComplete(r) {
		if phase != EnvPhaseReady {
			s.CancelEnvironmentSetup()
			s.markReadyFromReadiness(r)
		} else if workspaceChanged {
			s.markReadyFromReadiness(r)
		}
		return
	}
	if phase == EnvPhaseRunning || phase == EnvPhaseFailed || phase == EnvPhaseCancelled || phase == EnvPhaseIdle || (phase == EnvPhaseReady && workspaceChanged) {
		go func() { _, _ = s.runEnvironmentSetup(s.ctx, "manual", true) }()
	}
}

func (s *Service) waitExistingEnvRun(ctx context.Context, waitedRunID uint64, done <-chan struct{}) (EnvironmentState, *ApiError) {
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return s.EnvironmentStatus(), Err("cancelled")
		}
	}
	s.envMu.Lock()
	curRunID, st := s.envRunID, cloneEnvState(s.envState)
	s.envMu.Unlock()
	if curRunID != waitedRunID || st.Phase == EnvPhaseRunning || st.Phase == EnvPhaseCancelled {
		return st, Err("cancelled")
	}
	if st.Phase == EnvPhaseReady {
		return st, nil
	}
	return st, cmp.Or(st.Error, Err("internal_error"))
}

func (s *Service) runEnvironmentSetup(ctx context.Context, trigger string, cancelExisting bool) (EnvironmentState, *ApiError) {
	ctx = cmp.Or[context.Context](ctx, s.ctx, context.Background())
	if s.ctx != nil && s.ctx.Err() != nil {
		return s.EnvironmentStatus(), Err("service_closing")
	}
	checkWaitLocked := func() (uint64, <-chan struct{}, bool) {
		if cancelExisting || s.envState.Phase != EnvPhaseRunning {
			return 0, nil, false
		}
		if s.envWaitHook != nil {
			s.envWaitHook(s.envRunID)
		}
		return s.envRunID, s.envDone, true
	}
	s.envMu.Lock()
	if id, done, wait := checkWaitLocked(); wait {
		s.envMu.Unlock()
		return s.waitExistingEnvRun(ctx, id, done)
	}
	s.envMu.Unlock()
	r := s.Readiness()
	s.envMu.Lock()
	if s.ctx != nil && s.ctx.Err() != nil {
		st := cloneEnvState(s.envState)
		s.envMu.Unlock()
		return st, Err("service_closing")
	}
	if id, done, wait := checkWaitLocked(); wait {
		s.envMu.Unlock()
		return s.waitExistingEnvRun(ctx, id, done)
	}
	prevCancel := s.envCancel
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	s.envRunID++
	runID := s.envRunID
	s.envCancel, s.envDone = cancel, done
	s.envState = EnvironmentState{Seq: s.envState.Seq, Phase: EnvPhaseRunning, Trigger: trigger, TargetVersion: envTargetVersion(), Steps: defaultSetupSteps(r, false), Cancelable: true}
	s.publishEnvironmentLocked()
	s.envMu.Unlock()
	defer func() {
		s.envMu.Lock()
		if s.envDone == done {
			s.envDone = nil
		}
		s.envMu.Unlock()
		close(done)
	}()
	if prevCancel != nil {
		prevCancel()
	}
	s.envExecMu.Lock()
	defer func() { s.envExecMu.Unlock(); cancel() }()

	isCurrent := func() bool { s.envMu.Lock(); defer s.envMu.Unlock(); return s.envRunID == runID }
	finishWith := func(phase EnvironmentPhase, failedStep SetupStepID, apiErr *ApiError) (EnvironmentState, *ApiError) {
		s.envMu.Lock()
		defer s.envMu.Unlock()
		if s.envRunID == runID && (phase != EnvPhaseCancelled || s.envState.Phase == EnvPhaseRunning) {
			for i := range s.envState.Steps {
				st := &s.envState.Steps[i]
				if phase == EnvPhaseCancelled && st.Status == StepRunning {
					st.Status, st.Detail, st.Progress = StepPending, "", nil
				} else if phase == EnvPhaseFailed && st.ID == failedStep {
					st.Status, st.Progress, st.Error = StepFailed, nil, clone(apiErr)
				}
			}
			s.finishEnvironmentLocked(runID, phase, apiErr)
		}
		return cloneEnvState(s.envState), apiErr
	}
	if !isCurrent() || runCtx.Err() != nil {
		return finishWith(EnvPhaseCancelled, "", Err("cancelled"))
	}
	if apiErr := s.envStepDirectories(runID, runCtx); apiErr != nil {
		return finishWith(EnvPhaseFailed, StepDirectories, apiErr)
	}
	if apiErr := s.envStepWorkspace(runID, runCtx); apiErr != nil {
		if runCtx.Err() != nil || apiErr.Code == "cancelled" {
			return finishWith(EnvPhaseCancelled, "", Err("cancelled"))
		}
		return finishWith(EnvPhaseFailed, StepWorkspace, apiErr)
	}
	s.envStepDeviceScan(runID, runCtx)
	if !isCurrent() || runCtx.Err() != nil {
		return finishWith(EnvPhaseCancelled, "", Err("cancelled"))
	}
	s.envMu.Lock()
	ok, out := s.finishEnvironmentLocked(runID, EnvPhaseReady, nil), cloneEnvState(s.envState)
	s.envMu.Unlock()
	if ok && s.Bus != nil {
		_ = s.Bus.Publish("sync.reset", map[string]string{"reason": "environment_ready"})
	}
	return out, nil
}

func (s *Service) envStepDirectories(runID uint64, ctx context.Context) *ApiError {
	if ctx.Err() != nil {
		return Err("cancelled")
	}
	r := s.Readiness()
	ws := strings.TrimSpace(str(r.Workspace.Path))
	if r.Results.Exists && r.Models.Exists && r.Workspace.Configured {
		s.updateEnvironmentStep(runID, StepDirectories, func(st *SetupStep) { st.Status, st.Summary, st.Detail, st.Error = StepDone, ws, "", nil })
		return nil
	}
	s.updateEnvironmentStep(runID, StepDirectories, func(st *SetupStep) { st.Status, st.Summary, st.Error = StepRunning, ws, nil })
	if ws != "" && !filepath.IsAbs(ws) {
		return Err("invalid_request")
	}
	if !r.Workspace.Initialized && ws != "" && !canInitWorkspaceDir(ws) {
		return Conflict("output_exists")
	}
	resp, apiErr := s.Provision()
	if apiErr != nil {
		return apiErr
	}
	ws = strings.TrimSpace(str(resp.Effective.WorkspaceRoot))
	s.updateEnvironmentStep(runID, StepDirectories, func(st *SetupStep) { st.Status, st.Summary, st.Detail, st.Error = StepDone, ws, "", nil })
	return nil
}

func (s *Service) envStepWorkspace(runID uint64, ctx context.Context) *ApiError {
	if ctx.Err() != nil {
		return Err("cancelled")
	}
	r := s.Readiness()
	if r.Workspace.Initialized {
		if ws := strings.TrimSpace(str(r.Workspace.Path)); ws != "" {
			syncWorkspaceBundles(ws)
		}
		s.updateEnvironmentStep(runID, StepWorkspace, func(st *SetupStep) { st.Status, st.Detail, st.Error = StepDone, "", nil })
		return nil
	}
	out := strings.TrimSpace(str(r.Workspace.Path))
	if out == "" || !filepath.IsAbs(out) {
		return Err("invalid_request")
	}
	s.updateEnvironmentStep(runID, StepWorkspace, func(st *SetupStep) { st.Status, st.Error = StepRunning, nil })
	if !canInitWorkspaceDir(out) {
		return Conflict("output_exists")
	}
	if os.MkdirAll(filepath.Dir(out), 0o700) != nil {
		return Err("internal_error")
	}
	if _, err := runTrackedExec(s, ctx, func(callCtx context.Context) (map[string]any, error) {
		return initWorkspace(callCtx, provisioning.InitWorkspaceOptions{OutDir: out})
	}); err != nil {
		apiErr, _ := provisioningErrorToAPI(ctx, err)
		return apiErr
	}
	if !s.Readiness().Workspace.Initialized {
		return Err("settings_incomplete")
	}
	s.updateEnvironmentStep(runID, StepWorkspace, func(st *SetupStep) { st.Status, st.Detail, st.Error = StepDone, "", nil })
	return nil
}

func (s *Service) envStepDeviceScan(runID uint64, ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	s.updateEnvironmentStep(runID, StepDeviceScan, func(st *SetupStep) { st.Status, st.Error = StepRunning, nil })
	_ = s.RefreshAssets()
	_ = s.RefreshDevice()
	deadline, ticker := time.NewTimer(envDeviceWaitLimit), time.NewTicker(80*time.Millisecond)
	defer deadline.Stop()
	defer ticker.Stop()
	for {
		s.mu.Lock()
		refreshing, captured, lastErr := s.device.Refreshing, s.device.CapturedAt != nil, s.device.LastError
		s.mu.Unlock()
		if !refreshing && (captured || lastErr != nil) {
			status := StepDone
			if lastErr != nil {
				status = StepSkipped
			}
			s.updateEnvironmentStep(runID, StepDeviceScan, func(st *SetupStep) { st.Status, st.Detail, st.Error = status, "", nil })
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-deadline.C:
			s.updateEnvironmentStep(runID, StepDeviceScan, func(st *SetupStep) { st.Status, st.Detail, st.Error = StepSkipped, "", nil })
			return
		case <-ticker.C:
		}
	}
}

// --- uv Discovery, Mirror Env & Download ---

const (
	uvRelease           = "0.13.6"
	maxFetchBytes       = 64 << 20
	cnPyPIDefaultIndex  = "https://mirrors.aliyun.com/pypi/simple/"
	cnPyPIIndexStrategy = "unsafe-first-match"
)

var pinnedUVAssetSHA256 = map[string]string{
	"0.13.6/uv-aarch64-apple-darwin.tar.gz":      "60fbd5c8a1ed681845eea28d9d622fcde03c51e91a43465b64a1e17db1ed3472",
	"0.13.6/uv-x86_64-apple-darwin.tar.gz":       "63ba17fdda55ad1a230d4b37fc6017ffa10c23688c83818bd3bfdf914c652a02",
	"0.13.6/uv-x86_64-unknown-linux-gnu.tar.gz":  "f29c3e94ffabd7e6f3ba521dba169a9b7ec12100bf3257087f0f24f6123f3645",
	"0.13.6/uv-aarch64-unknown-linux-gnu.tar.gz": "229e194255c7958d86d56e8790d969a6f74736592133f0dfd0076f754c642c1d",
	"0.13.6/uv-x86_64-pc-windows-msvc.zip":       "a2a8820d5eea32f08ef467ef3b7f66883a9b076d5737a2fc2fbb5f458d1bb50f",
}

type installDownloadSourceCtxKey struct{}

func withInstallDownloadSource(ctx context.Context, source string) context.Context {
	return context.WithValue(ctx, installDownloadSourceCtxKey{}, NormalizeInstallMirrorSource(source))
}

func installDownloadSourceFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(installDownloadSourceCtxKey{}).(string)
	return v
}

func hasNonEmptyEnv(environ []string, keys ...string) bool {
	return slices.ContainsFunc(environ, func(entry string) bool {
		k, v, ok := strings.Cut(entry, "=")
		return ok && strings.TrimSpace(v) != "" && slices.ContainsFunc(keys, func(w string) bool { return strings.EqualFold(k, w) })
	})
}

func applyInstallMirrorEnv(environ []string, source, explicitProxy string) []string {
	if NormalizeInstallMirrorSource(source) != DownloadSourceModelScope || strings.TrimSpace(explicitProxy) != "" ||
		hasNonEmptyEnv(environ, "UV_DEFAULT_INDEX", "UV_INDEX_URL", "UV_INDEX", "UV_EXTRA_INDEX_URL") {
		return environ
	}
	out := slices.DeleteFunc(slices.Clone(environ), func(entry string) bool {
		k, v, ok := strings.Cut(entry, "=")
		return ok && strings.TrimSpace(v) == "" && (strings.EqualFold(k, "UV_INDEX") || strings.EqualFold(k, "UV_INDEX_STRATEGY"))
	})
	out = append(out, "UV_INDEX="+cnPyPIDefaultIndex)
	if !hasNonEmptyEnv(environ, "UV_INDEX_STRATEGY") {
		out = append(out, "UV_INDEX_STRATEGY="+cnPyPIIndexStrategy)
	}
	return out
}

var (
	installHTTPDo        = sysproxy.DefaultInstallHTTPDo
	installLookPath      = exec.LookPath
	installStat          = os.Stat
	installCommandOutput = func(ctx context.Context, p string, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, p, args...)
		proctree.ConfigureSubprocessGroup(cmd)
		proxy := sysproxy.InstallProxyFromContext(ctx)
		env := sysproxy.StripInstallColorEnv(sysproxy.ApplyInstallProxyConfigEnv(os.Environ(), sysproxy.EffectiveSubprocessConfig(proxy)))
		cmd.Env = provisioning.SanitizeInstallGitEnv(applyInstallMirrorEnv(env, installDownloadSourceFromContext(ctx), proxy))
		return runCombinedOutput(ctx, cmd)
	}
)

func uvBinaryName() string { return pickStr(runtime.GOOS == "windows", "uv.exe", "uv") }

func uvCandidatePaths(toolsDir string) []string {
	var cands []string
	if p, err := installLookPath(uvBinaryName()); err == nil {
		cands = append(cands, p)
	}
	if strings.TrimSpace(toolsDir) != "" {
		cands = append(cands, filepath.Join(toolsDir, uvBinaryName()))
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		cands = append(cands, filepath.Join(home, ".local", "bin", uvBinaryName()), filepath.Join(home, ".cargo", "bin", uvBinaryName()))
	}
	if runtime.GOOS == "darwin" {
		cands = append(cands, "/opt/homebrew/bin/"+uvBinaryName(), "/usr/local/bin/"+uvBinaryName())
	}
	for _, dir := range provisioning.MiseShimsDirs() {
		cands = append(cands, filepath.Join(dir, uvBinaryName()))
	}
	seen, out := map[string]bool{}, []string{}
	for _, p := range cands {
		if st, err := installStat(p); err == nil && !st.IsDir() {
			abs, err := filepath.Abs(p)
			if err != nil {
				abs = p
			}
			if !seen[abs] {
				seen[abs] = true
				out = append(out, p)
			}
		}
	}
	return out
}

func FindUV(toolsDir string) string {
	if paths := uvCandidatePaths(toolsDir); len(paths) > 0 {
		return paths[0]
	}
	return ""
}

func probeUVVersion(ctx context.Context, p string) (version.Semver, bool) {
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := installCommandOutput(probeCtx, p, "--version")
	if err != nil {
		return version.Semver{}, false
	}
	fields := strings.Fields(strings.TrimSpace(string(out)))
	if len(fields) < 2 || (strings.ToLower(fields[0]) != "uv" && strings.ToLower(fields[0]) != "uv.exe") {
		return version.Semver{}, false
	}
	verToken, _, _ := strings.Cut(fields[1], "+")
	return version.ParseSemver(verToken)
}

func findUV(ctx context.Context, toolsDir string, requireMin bool) (string, bool) {
	minVer, hasMin := version.ParseSemver(uvRelease)
	sawBad := false
	for _, cand := range uvCandidatePaths(toolsDir) {
		if requireMin && !hasMin {
			return cand, false
		}
		if ver, ok := probeUVVersion(ctx, cand); ok && (!requireMin || version.CompareSemver(ver, minVer) >= 0) {
			return cand, sawBad
		}
		sawBad = true
	}
	return "", sawBad
}

func fetchURL(ctx context.Context, rawURL string) ([]byte, *ApiError) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, Err("internal_error")
	}
	dlErr := func(code, key string, details map[string]any) *ApiError {
		return &ApiError{Code: code, Message: l10n.TR(key), Details: details}
	}
	resp, err := installHTTPDo(req)
	if err != nil {
		return nil, dlErr("download_failed", "core.install.err.download_failed", map[string]any{"url": rawURL, "error": err.Error()})
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, dlErr("download_failed", "core.install.err.download_failed", map[string]any{"url": rawURL, "status": resp.StatusCode})
	}
	if resp.ContentLength > maxFetchBytes {
		return nil, dlErr("download_too_large", "core.install.err.download_too_large", map[string]any{"url": rawURL, "content_length": resp.ContentLength})
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxFetchBytes+1))
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return nil, Err("cancelled")
		}
		return nil, dlErr("download_failed", "core.install.err.download_interrupted", map[string]any{"url": rawURL})
	}
	if int64(len(raw)) > maxFetchBytes {
		return nil, dlErr("download_too_large", "core.install.err.download_too_large", map[string]any{"url": rawURL})
	}
	return raw, nil
}

func downloadUV(ctx context.Context, toolsDir string) (string, *ApiError) {
	plat := runtime.GOOS + "/" + runtime.GOARCH
	asset, ok := map[string]string{
		"darwin/arm64": "uv-aarch64-apple-darwin.tar.gz", "darwin/amd64": "uv-x86_64-apple-darwin.tar.gz",
		"linux/amd64": "uv-x86_64-unknown-linux-gnu.tar.gz", "linux/arm64": "uv-aarch64-unknown-linux-gnu.tar.gz",
		"windows/amd64": "uv-x86_64-pc-windows-msvc.zip",
	}[plat]
	if !ok {
		return "", &ApiError{Code: "install_unsupported", Message: l10n.TR("core.install.err.unsupported_platform"), Limitations: []string{"platform:" + plat}}
	}
	base := "https://github.com/astral-sh/uv/releases/download/" + uvRelease + "/"
	archive, e := fetchURL(ctx, base+asset)
	if e != nil {
		return "", e
	}
	wantHash := pinnedUVAssetSHA256[uvRelease+"/"+asset]
	if wantHash == "" {
		sumText, e := fetchURL(ctx, base+asset+".sha256")
		if e != nil {
			return "", e
		}
		fields := strings.Fields(string(sumText))
		if len(fields) == 0 {
			return "", &ApiError{Code: "install_checksum_failed", Message: l10n.TR("core.install.err.checksum_file_invalid")}
		}
		wantHash = fields[0]
	}
	sum := sha256.Sum256(archive)
	if !strings.EqualFold(wantHash, hex.EncodeToString(sum[:])) {
		return "", &ApiError{Code: "install_checksum_failed", Message: l10n.TR("core.install.err.checksum_mismatch")}
	}
	if os.MkdirAll(toolsDir, 0700) != nil {
		return "", Err("internal_error")
	}
	target := filepath.Join(toolsDir, uvBinaryName())
	unpackErr := func(key string) *ApiError { return &ApiError{Code: "install_unpack_failed", Message: l10n.TR(key)} }
	writeTarget := func(src io.Reader) *ApiError {
		tmp := target + ".tmp"
		f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
		if err != nil {
			return Err("internal_error")
		}
		_, copyErr := io.Copy(f, src)
		if closeErr := f.Close(); copyErr != nil || closeErr != nil {
			_ = os.Remove(tmp)
			return unpackErr("core.install.err.write_tools_failed")
		}
		if os.Rename(tmp, target) != nil {
			_ = os.Remove(tmp)
			return Err("internal_error")
		}
		return nil
	}
	found := false
	if strings.HasSuffix(asset, ".zip") {
		zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
		if err != nil {
			return "", unpackErr("core.install.err.archive_corrupted")
		}
		for _, f := range zr.File {
			if filepath.Base(f.Name) == uvBinaryName() {
				rc, err := f.Open()
				if err != nil {
					return "", unpackErr("core.install.err.archive_corrupted")
				}
				e, found = writeTarget(rc), true
				_ = rc.Close()
				break
			}
		}
	} else {
		zr, err := gzip.NewReader(bytes.NewReader(archive))
		if err != nil {
			return "", unpackErr("core.install.err.archive_corrupted")
		}
		defer zr.Close()
		for tr := tar.NewReader(zr); ; {
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return "", unpackErr("core.install.err.archive_corrupted")
			}
			if filepath.Base(h.Name) == uvBinaryName() && h.Typeflag == tar.TypeReg {
				e, found = writeTarget(tr), true
				break
			}
		}
	}
	if !found {
		return "", unpackErr("core.install.err.uv_binary_missing")
	}
	if e != nil {
		return "", e
	}
	if os.Chmod(target, 0755) != nil {
		return "", Err("internal_error")
	}
	return target, nil
}

// --- HF Mirror Probe ---

const (
	HFEndpointSourceMirrorSetting   = "mirror_setting"
	HFEndpointSourceEnv             = "env"
	HFEndpointSourceDefaultMirror   = "default_mirror"
	HFEndpointSourceOfficialSetting = "official_setting"
	defaultHFMirrorProbeTimeout     = 8 * time.Second
)

type HFMirrorProbeResponse struct {
	provisioning.HFMirrorProbeResult
	UseHFMirror         bool   `json:"use_hf_mirror"`
	EffectiveHFEndpoint string `json:"effective_hf_endpoint"`
	HFEndpointSource    string `json:"hf_endpoint_source"`
	CheckedAt           string `json:"checked_at"`
}

var (
	probeHFMirrorMu sync.RWMutex
	probeHFMirrorFn = provisioning.ProbeHFMirror
)

func SetTestProbeHFMirror(fn func(context.Context, provisioning.HFMirrorProbeOptions) provisioning.HFMirrorProbeResult) func() {
	probeHFMirrorMu.Lock()
	prev := probeHFMirrorFn
	if fn == nil {
		probeHFMirrorFn = provisioning.ProbeHFMirror
	} else {
		probeHFMirrorFn = fn
	}
	probeHFMirrorMu.Unlock()
	return func() { probeHFMirrorMu.Lock(); probeHFMirrorFn = prev; probeHFMirrorMu.Unlock() }
}

func EffectiveHFEndpointInfo(setting *bool) (string, string) {
	if setting != nil {
		if *setting {
			return HFMirrorEndpoint, HFEndpointSourceMirrorSetting
		}
		return provisioning.DefaultHFEndpoint, HFEndpointSourceOfficialSetting
	}
	if strings.TrimSpace(os.Getenv("HF_ENDPOINT")) != "" {
		if base := provisioning.HFEndpointBase(); base != provisioning.DefaultHFEndpoint {
			return base, HFEndpointSourceEnv
		}
	}
	return HFMirrorEndpoint, HFEndpointSourceDefaultMirror
}

func (s *Service) ProbeHFMirror(ctx context.Context) (HFMirrorProbeResponse, *ApiError) {
	ctx = cmp.Or[context.Context](ctx, s.ctx, context.Background())
	useMirror := s.UseHFMirror()
	effEndpoint, source := EffectiveHFEndpointInfo(s.userSettings().UseHFMirror)
	target := pickStr(source == HFEndpointSourceEnv, effEndpoint, HFMirrorEndpoint)
	probeHFMirrorMu.RLock()
	fn := probeHFMirrorFn
	probeHFMirrorMu.RUnlock()
	res := fn(ctx, provisioning.HFMirrorProbeOptions{Endpoint: target, Timeout: defaultHFMirrorProbeTimeout})
	res.Endpoint = cmp.Or(res.Endpoint, target)
	return HFMirrorProbeResponse{
		HFMirrorProbeResult: res, UseHFMirror: useMirror,
		EffectiveHFEndpoint: effEndpoint, HFEndpointSource: source, CheckedAt: now(),
	}, nil
}

// --- Compute Backends & Model-Engine Compatibility ---

const qwen4MinLlamaBuild = 12969

var (
	llamaReportedBuildPattern    = regexp.MustCompile(`(?i)\bbuild\s+(\d{4,})\b`)
	embeddedSemverTokenPattern   = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])v?(\d+\.\d+(?:\.\d+)?)(?:[^0-9]|$)`)
	polystrataSupportedGGUFArchs = []string{"qwen35moe", "gemma4", "lfm2moe", "flint", "glm5-next", "glm5next", "deepseek4", "kolibri1", "clover_moe"}
)

func NormalizeComputeBackend(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if slices.Contains([]string{"", "cuda", "metal", "hip", "vulkan", "sycl", "gpu", "cpu"}, s) {
		return s
	}
	for _, r := range [][2]string{{"cuda", "cuda"}, {"rocm", "hip"}, {"vulkan", "vulkan"}, {"sycl", "sycl"}, {"metal", "metal"}} {
		if strings.Contains(s, r[0]) {
			return r[1]
		}
	}
	for _, tok := range []string{"hip", "gpu", "cpu"} {
		if hasWordToken(s, tok) {
			return tok
		}
	}
	return ""
}

func ComputeBackendClass(backend string) string {
	switch NormalizeComputeBackend(backend) {
	case "cpu":
		return "cpu"
	case "cuda", "metal", "hip", "vulkan", "sycl", "gpu":
		return "gpu"
	}
	return ""
}

func ComputeBackendList(raw string) []string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	seen, out := map[string]bool{}, []string{}
	for _, part := range strings.FieldsFunc(s, func(r rune) bool { return r == '/' || r == ',' || r == '|' || r == '+' }) {
		if b := NormalizeComputeBackend(part); b != "" && !seen[b] {
			seen[b] = true
			out = append(out, b)
		}
	}
	if len(out) == 0 {
		if b := NormalizeComputeBackend(s); b != "" {
			return []string{b}
		}
	}
	return out
}

func ComputeBackendLabel(backend string) string {
	return map[string]string{
		"cpu": "CPU", "cuda": "GPU · CUDA", "metal": "GPU · Metal", "hip": "GPU · HIP",
		"vulkan": "GPU · Vulkan", "sycl": "GPU · SYCL", "gpu": "GPU",
	}[NormalizeComputeBackend(backend)]
}

func BackendFromEligibility(el EngineEligibility) string {
	if b := NormalizeComputeBackend(el.Mode); b != "" {
		return b
	}
	for _, key := range []string{"cuda", "metal", "hip", "rocm", "vulkan", "sycl", "cpu"} {
		if el.Modes[key] {
			return NormalizeComputeBackend(key)
		}
	}
	return ""
}

type EngineBackendQuery struct {
	Family, EnginePath, Name, Distribution, Variant, Platform string
	CheckLocalFS                                              bool
}

func DetectEngineBackend(q EngineBackendQuery) string {
	for _, cand := range []string{q.Variant, q.Distribution, q.Name, q.EnginePath} {
		if b := NormalizeComputeBackend(cand); b != "" {
			return b
		}
	}
	if q.CheckLocalFS && q.EnginePath != "" {
		if entries, err := os.ReadDir(filepath.Dir(q.EnginePath)); err == nil {
			var hasCPU bool
			for _, e := range entries {
				l := strings.ToLower(e.Name())
				for _, r := range [][2]string{{"ggml-cuda", "cuda"}, {"ggml-metal", "metal"}, {"ggml-hip", "hip"}, {"amdhip", "hip"}, {"ggml-vulkan", "vulkan"}, {"ggml-sycl", "sycl"}} {
					if strings.Contains(l, r[0]) {
						return r[1]
					}
				}
				if strings.HasPrefix(l, "cudart") {
					return "cuda"
				}
				hasCPU = hasCPU || strings.Contains(l, "ggml-cpu")
			}
			if hasCPU {
				return "cpu"
			}
		}
	}
	platform := pickStr(q.Platform != "", q.Platform, pickStr(q.CheckLocalFS, runtime.GOOS+"/"+runtime.GOARCH, ""))
	switch strings.ToLower(strings.TrimSpace(q.Family)) {
	case "mlx-lm", "omlx":
		return "metal"
	case "ninfer":
		return "cuda"
	case "llama-cpp":
		if platform == "darwin/arm64" {
			return "metal"
		}
		if q.CheckLocalFS && q.EnginePath != "" && platform != "" {
			return "cpu"
		}
	case "vllm", "polystrata", "strata":
		if platform == "darwin/arm64" {
			return "metal"
		}
	}
	return ""
}

func DetectServiceBackend(state EngineState, asset *EngineAsset, el *EngineEligibility) string {
	if state.GPULayers != nil && *state.GPULayers == 0 && (state.Family == "llama-cpp" || state.Family == "") {
		return "cpu"
	}
	if el != nil {
		if b := BackendFromEligibility(*el); b != "" {
			return b
		}
	}
	if asset != nil {
		if b := NormalizeComputeBackend(asset.Backend); b != "" {
			return b
		}
	}
	return DetectEngineBackend(EngineBackendQuery{Family: state.Family, EnginePath: state.Executable, Name: state.EngineName})
}

func BackendFromConfigTOML(p string) string {
	var cfg struct {
		Engine struct {
			Backend string `toml:"backend"`
		} `toml:"engine"`
	}
	if _, err := toml.DecodeFile(strings.TrimSpace(p), &cfg); err != nil {
		return ""
	}
	return NormalizeComputeBackend(cfg.Engine.Backend)
}

func hasWordToken(s, token string) bool {
	isAlnum := func(b byte) bool { return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') }
	for start := 0; ; {
		idx := strings.Index(s[start:], token)
		if idx < 0 {
			return false
		}
		pos, end := start+idx, start+idx+len(token)
		if (pos == 0 || !isAlnum(s[pos-1])) && (end == len(s) || !isAlnum(s[end])) {
			return true
		}
		start = pos + 1
	}
}

func IsPrismOnlyGGUF(model ModelAsset) bool {
	if model.Format == "directory" || model.Format == "strata_pack" || model.Format == "ninfer" {
		return false
	}
	if model.FileType != nil {
		return *model.FileType == 141 || *model.FileType == 143
	}
	hay := strings.ToLower(model.Name + " " + model.Path)
	return strings.Contains(hay, "ptq1_0") || strings.Contains(hay, "pq2_0")
}

func IsNonPrismLlamaEngine(eng EngineAsset) bool {
	if strings.EqualFold(eng.Distribution, "PrismML") {
		return false
	}
	if strings.EqualFold(eng.Distribution, "ggml-org") {
		return true
	}
	if strings.Contains(strings.ToLower(eng.Name+" "+eng.Path+" "+eng.Version), "prism") {
		return false
	}
	return eng.Kind == "local_installation" || strings.TrimSpace(eng.Version) != ""
}

func IsQwen4GGUF(model ModelAsset) bool {
	if model.Format == "directory" || model.Format == "strata_pack" || model.Format == "ninfer" {
		return false
	}
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(model.Architecture)), "qwen4") ||
		strings.Contains(strings.ToLower(model.Name+" "+model.Path), "qwen4")
}

func isMTPSidecarFilename(raw string) bool {
	base := strings.ToLower(filepath.Base(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")))
	return strings.HasPrefix(base, "mtp-") || strings.HasPrefix(base, "mtp_")
}

func IsStrataCompatibleQwen4GGUF(model ModelAsset) bool {
	if model.Format != "gguf" || !IsQwen4GGUF(model) || isMTPSidecarFilename(model.Name) || isMTPSidecarFilename(model.Path) {
		return false
	}
	hay := strings.ToLower(model.Name + " " + model.Path)
	return !strings.Contains(hay, "reap") && !hasWordToken(hay, "27b")
}

func CompatibleStrataQwen4GGUF(model ModelAsset, eng EngineAsset) bool {
	if !IsStrataCompatibleQwen4GGUF(model) {
		return false
	}
	if engineUsesMetalBackend(eng) {
		hay := strings.ToLower(model.Name + " " + model.Path)
		if strings.Contains(hay, "gsq") && containsAnySub(hay, "iq2_s", "iq2s", "iq3_xxs", "iq3xxs", "iq3_s", "iq3s", "q2_k_xl", "q2kxl") {
			return false
		}
	}
	return true
}

func SupportsQwen4LlamaVersion(candidates ...string) bool {
	semOK := func(sv version.Semver) bool { return sv.Major > 1 || (sv.Major == 1 && sv.Minor >= 2) }
	for _, cand := range candidates {
		s := strings.TrimSpace(cand)
		if s == "" {
			continue
		}
		if n, ok := version.ParseBuildVersion(s); ok {
			return n >= qwen4MinLlamaBuild
		}
		if m := llamaReportedBuildPattern.FindStringSubmatch(s); len(m) == 2 {
			if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
				return n >= qwen4MinLlamaBuild
			}
		}
		if sv, ok := version.ParseSemverVersion(s); ok {
			return semOK(sv)
		}
		if m := embeddedSemverTokenPattern.FindStringSubmatch(s); len(m) == 2 {
			if sv, ok := version.ParseSemverVersion(m[1]); ok {
				return semOK(sv)
			}
		}
	}
	return false
}

func EngineWithVerifiedVersion(eng EngineAsset, el EngineEligibility) EngineAsset {
	if strings.TrimSpace(eng.Version) == "" && el.State == EngineCheckEligible {
		eng.Version = cmp.Or(strings.TrimSpace(el.Release), strings.TrimSpace(el.Version))
	}
	return eng
}

func SupportsQwen4LlamaEngine(eng EngineAsset) bool {
	return (eng.Family == "" || eng.Family == "llama-cpp") && SupportsQwen4LlamaVersion(eng.Version, eng.Name, eng.Path)
}

func engineUsesMetalBackend(eng EngineAsset) bool {
	if b := NormalizeComputeBackend(eng.Backend); b != "" {
		return b == "metal"
	}
	return DetectEngineBackend(EngineBackendQuery{Family: eng.Family, EnginePath: eng.Path, Name: eng.Name, Distribution: eng.Distribution}) == "metal"
}

func CompatibleStandaloneEngine(model ModelAsset, eng EngineAsset) bool {
	if IsPrismOnlyGGUF(model) {
		return model.Format == "gguf" && (eng.Family == "" || eng.Family == "llama-cpp") && !IsNonPrismLlamaEngine(eng)
	}
	if IsQwen4GGUF(model) {
		if eng.Family == inferyard.StrataFamily {
			return CompatibleStrataQwen4GGUF(model, eng)
		}
		return model.Format == "gguf" && SupportsQwen4LlamaEngine(eng)
	}
	switch eng.Family {
	case "", "llama-cpp":
		return model.Format == "gguf"
	case inferyard.StrataFamily, inferyard.PolystrataFamily:
		if model.Format == "strata_pack" {
			return model.PackFamily == "" || model.PackFamily == eng.Family
		}
		return eng.Family == inferyard.PolystrataFamily && model.Format == "gguf" && model.Architecture != "" && slices.Contains(polystrataSupportedGGUFArchs, model.Architecture)
	case "mlx-lm", "omlx", "vllm":
		return model.Format == "directory" && catalog.DirectoryEngineCompatible(model.QuantFormat, eng.Family, engineUsesMetalBackend(eng))
	case "ninfer":
		return model.Format == "ninfer"
	}
	return false
}

// --- Magpie Integration & Detection ---

const (
	MagpieProviderID        = "inferyard"
	MagpieProviderName      = "InferYard"
	MagpieProviderIconURL   = "https://raw.githubusercontent.com/evolocal/inferyard/3576eaefc7f728c259cf9262e10a6177f546da52/assets/logo-icon.svg"
	MagpieProjectWebsiteURL = "https://github.com/evolocal/inferyard"
	MagpieWebsiteURL        = "https://usemagpie.ai"
	magpieDefaultPort       = 3425
	magpieProbeTimeout      = 600 * time.Millisecond
	magpieHelloMaxBytes     = 64 * 1024
)

type MagpieStatus struct {
	Installed              bool   `json:"installed"`
	Running                bool   `json:"running"`
	Version                string `json:"version,omitempty"`
	Port                   int    `json:"port"`
	ProviderConfigured     bool   `json:"provider_configured"`
	ProviderEnabled        bool   `json:"provider_enabled"`
	ProviderChatURL        string `json:"provider_chat_url,omitempty"`
	ProviderURLMatches     bool   `json:"provider_url_matches"`
	ProviderCurrentExposed bool   `json:"provider_current_exposed"`
	GatewayBaseURL         string `json:"gateway_base_url"`
	GatewayRunning         bool   `json:"gateway_running"`
	GatewayError           string `json:"gateway_error,omitempty"`
	ImportDeepLink         string `json:"import_deep_link"`
	CLICommand             string `json:"cli_command"`
}

func MagpieImportDeepLink(gatewayBaseURL string) string {
	params := url.Values{
		"id": {MagpieProviderID}, "name": {MagpieProviderName}, "chat": {defaultGatewayBaseURL(gatewayBaseURL)},
		"models": {LocalGatewayCurrentModel}, "icon": {MagpieProviderIconURL}, "website": {MagpieProjectWebsiteURL},
	}
	return "magpie://import?" + params.Encode()
}

func MagpieCLICommand(gatewayBaseURL string) string {
	return fmt.Sprintf("magpie import %q", MagpieImportDeepLink(gatewayBaseURL))
}

type magpieProbeDeps struct {
	goos           string
	getenv         func(string) string
	userHomeDir    func() (string, error)
	readFile       func(string) ([]byte, error)
	stat           func(string) (os.FileInfo, error)
	lookPath       func(string) (string, error)
	httpClient     *http.Client
	helloURL       func(port int) string
	gatewayBaseURL string
	gatewayRunning bool
	gatewayError   string
}

var magpieProbeHTTPClient = &http.Client{
	Timeout:       magpieProbeTimeout,
	Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func defaultMagpieProbeDeps(gatewayBaseURL string, gatewayRunning bool, gatewayError string) magpieProbeDeps {
	return magpieProbeDeps{
		goos: runtime.GOOS, getenv: os.Getenv, userHomeDir: os.UserHomeDir, readFile: os.ReadFile, stat: os.Stat, lookPath: exec.LookPath,
		httpClient: magpieProbeHTTPClient, gatewayBaseURL: gatewayBaseURL, gatewayRunning: gatewayRunning, gatewayError: strings.TrimSpace(gatewayError),
		helloURL: func(port int) string { return fmt.Sprintf("http://127.0.0.1:%d/api/hello", port) },
	}
}

func (s *Service) DetectMagpie(ctx context.Context) MagpieStatus {
	if s == nil {
		return DetectMagpie(ctx)
	}
	gw := s.GatewayStatus()
	return detectMagpieWithDeps(ctx, defaultMagpieProbeDeps(gw.BaseURL, gw.Running, gw.Error))
}

func DetectMagpie(ctx context.Context) MagpieStatus {
	return detectMagpieWithDeps(ctx, defaultMagpieProbeDeps("", false, ""))
}

func detectMagpieWithDeps(ctx context.Context, deps magpieProbeDeps) MagpieStatus {
	ctx, gwErr := normalizeProgressCtx(ctx), strings.TrimSpace(deps.gatewayError)
	var gatewayBaseURL, importDeepLink, cliCommand string
	if gwErr == "" {
		gatewayBaseURL = defaultGatewayBaseURL(deps.gatewayBaseURL)
		importDeepLink, cliCommand = MagpieImportDeepLink(gatewayBaseURL), MagpieCLICommand(gatewayBaseURL)
	}
	home := ""
	if deps.userHomeDir != nil {
		if h, err := deps.userHomeDir(); err == nil {
			home = strings.TrimSpace(h)
		}
	}
	var settingsPath string
	if deps.getenv != nil {
		if xdg := strings.TrimSpace(deps.getenv("XDG_CONFIG_HOME")); xdg != "" {
			settingsPath = filepath.Join(xdg, "magpie", "settings.json")
		}
	}
	if settingsPath == "" && home != "" {
		settingsPath = filepath.Join(home, ".config", "magpie", "settings.json")
	}
	port, settingsExists := magpieDefaultPort, false
	var configured, enabled, urlMatches, currentExposed bool
	var chatURL string
	if settingsPath != "" && deps.readFile != nil {
		if raw, err := deps.readFile(settingsPath); err == nil {
			settingsExists = true
			var cfg struct {
				Port int `json:"port"`
			}
			if json.Unmarshal(raw, &cfg) == nil && cfg.Port >= 1 && cfg.Port <= 65535 {
				port = cfg.Port
			}
		}
		if raw, err := deps.readFile(filepath.Join(filepath.Dir(settingsPath), "providers.json")); err == nil {
			type provEntry struct {
				ID, Chat      string
				Off, NoModels bool
				Models        []string
			}
			var wrapped struct {
				Providers []provEntry `json:"providers"`
			}
			var list []provEntry
			if json.Unmarshal(raw, &wrapped) == nil && wrapped.Providers != nil {
				list = wrapped.Providers
			} else {
				_ = json.Unmarshal(raw, &list)
			}
			normGW := normalizeGatewayBaseURL(gatewayBaseURL)
			if i := slices.IndexFunc(list, func(p provEntry) bool { return strings.EqualFold(strings.TrimSpace(p.ID), MagpieProviderID) }); i >= 0 {
				p := list[i]
				configured, enabled, chatURL = true, !p.Off, strings.TrimSpace(p.Chat)
				urlMatches = normGW != "" && normalizeGatewayBaseURL(chatURL) == normGW
				currentExposed = !p.NoModels && (len(p.Models) == 0 || slices.ContainsFunc(p.Models, func(m string) bool { return strings.TrimSpace(m) == LocalGatewayCurrentModel }))
			}
		}
	}
	status := MagpieStatus{
		Port: port, ProviderConfigured: configured, ProviderEnabled: enabled, ProviderChatURL: chatURL,
		ProviderURLMatches: gwErr == "" && urlMatches, ProviderCurrentExposed: currentExposed,
		GatewayBaseURL: gatewayBaseURL, GatewayRunning: gwErr == "" && deps.gatewayRunning, GatewayError: gwErr,
		ImportDeepLink: importDeepLink, CLICommand: cliCommand,
	}
	endpoint := fmt.Sprintf("http://127.0.0.1:%d/api/hello", port)
	if deps.helloURL != nil {
		endpoint = deps.helloURL(port)
	}
	client := magpieProbeHTTPClient
	if deps.httpClient != nil {
		cloned := *deps.httpClient
		cloned.Timeout = min(cmp.Or(cloned.Timeout, magpieProbeTimeout), magpieProbeTimeout)
		cloned.CheckRedirect = magpieProbeHTTPClient.CheckRedirect
		client = &cloned
	}
	pCtx, cancel := context.WithTimeout(ctx, magpieProbeTimeout)
	if req, err := http.NewRequestWithContext(pCtx, http.MethodGet, endpoint, nil); err == nil {
		req.Header.Set("Accept", "application/json")
		if resp, err := client.Do(req); err == nil {
			body, rerr := io.ReadAll(io.LimitReader(resp.Body, magpieHelloMaxBytes))
			_ = resp.Body.Close()
			var payload struct{ Name, Version string }
			if resp.StatusCode == http.StatusOK && rerr == nil && json.Unmarshal(body, &payload) == nil && strings.TrimSpace(payload.Name) == "magpie" {
				cancel()
				status.Installed, status.Running, status.Version = true, true, strings.TrimSpace(payload.Version)
				return status
			}
		}
	}
	cancel()
	pathExists := func(p string) bool {
		_, err := deps.stat(p)
		return deps.stat != nil && strings.TrimSpace(p) != "" && err == nil
	}
	status.Installed = configured || settingsExists || pathExists(settingsPath)
	if !status.Installed && deps.lookPath != nil {
		_, err := deps.lookPath("magpie")
		status.Installed = err == nil
	}
	if !status.Installed && deps.goos == "darwin" && deps.stat != nil {
		cands := []string{"/Applications/magpie.app", "/Applications/Magpie.app"}
		if home != "" {
			cands = append(cands, filepath.Join(home, "Applications", "magpie.app"), filepath.Join(home, "Applications", "Magpie.app"))
		}
		status.Installed = slices.ContainsFunc(cands, pathExists)
	}
	return status
}

// --- Onboarding, Starter Recommendations & Wizard Execution ---

const StarterRecommendationDefinition = "starter-recommendation.v1"

type WizardRequest struct {
	PreflightPath string `json:"preflight_path,omitempty"`
	ModelName     string `json:"model_name,omitempty"`
	EngineName    string `json:"engine_name,omitempty"`
	Command       string `json:"command"`
}

type WizardResult struct {
	Limitations []string             `json:"limitations,omitempty"`
	Status      inferyard.ExitStatus `json:"status"`
	ExitCode    int                  `json:"exit_code"`
	Tasks       []RunTask            `json:"tasks"`
}

type StarterBenchmark struct {
	ReasoningMode string  `json:"reasoning_mode,omitempty"`
	ReferenceOnly bool    `json:"reference_only,omitempty"`
	Suite         string  `json:"suite,omitempty"`
	Passed        int     `json:"passed,omitempty"`
	Total         int     `json:"total,omitempty"`
	PassRate      float64 `json:"pass_rate,omitempty"`
	SpeedTPS      float64 `json:"speed_tps,omitempty"`
	SpeedMetric   string  `json:"speed_metric,omitempty"`
	PeakMemBytes  *int64  `json:"peak_mem_bytes,omitempty"`
	HardwareLabel string  `json:"hardware_label,omitempty"`
}

type StarterAlternative struct {
	Engine                 string            `json:"engine"`
	Backend                string            `json:"backend"`
	ModelID                string            `json:"model_id"`
	ModelTitle             string            `json:"model_title"`
	Family                 *string           `json:"family,omitempty"`
	Size                   *string           `json:"size,omitempty"`
	EngineCore             *string           `json:"engine_core,omitempty"`
	ModelFormat            string            `json:"model_format"`
	FitLevel               string            `json:"fit_level"`
	Tier                   string            `json:"tier,omitempty"`
	RecommendedContext     int64             `json:"recommended_context"`
	EstimatedDownloadBytes int64             `json:"estimated_download_bytes"`
	EstimatedRAMBytes      int64             `json:"estimated_ram_bytes"`
	Benchmark              *StarterBenchmark `json:"benchmark,omitempty"`
	RecommendedArgs        []string          `json:"recommended_args,omitempty"`
}

type StarterRecommendationGPU struct {
	Name               string `json:"name"`
	Vendor             string `json:"vendor"`
	ArchFamily         string `json:"arch_family,omitempty"`
	VRAMBytes          *int64 `json:"vram_bytes,omitempty"`
	UnifiedMemoryBytes *int64 `json:"unified_memory_bytes,omitempty"`
	Driver             string `json:"driver_version,omitempty"`
	ComputeCap         string `json:"compute_capability,omitempty"`
}

type StarterRecommendation struct {
	Definition             string                    `json:"definition"`
	Status                 string                    `json:"status"`
	Engine                 string                    `json:"engine,omitempty"`
	Backend                string                    `json:"backend,omitempty"`
	ModelID                string                    `json:"model_id,omitempty"`
	ModelTitle             string                    `json:"model_title,omitempty"`
	Family                 *string                   `json:"family,omitempty"`
	Size                   *string                   `json:"size,omitempty"`
	EngineCore             *string                   `json:"engine_core,omitempty"`
	ModelFormat            string                    `json:"model_format,omitempty"`
	FitLevel               string                    `json:"fit_level,omitempty"`
	Tier                   string                    `json:"tier,omitempty"`
	RecommendedContext     int64                     `json:"recommended_context,omitempty"`
	EstimatedDownloadBytes int64                     `json:"estimated_download_bytes,omitempty"`
	EstimatedRAMBytes      int64                     `json:"estimated_ram_bytes,omitempty"`
	Benchmark              *StarterBenchmark         `json:"benchmark,omitempty"`
	RecommendedArgs        []string                  `json:"recommended_args,omitempty"`
	DiskFreeBytes          *int64                    `json:"disk_free_bytes,omitempty"`
	Reason                 string                    `json:"reason,omitempty"`
	GPU                    *StarterRecommendationGPU `json:"gpu,omitempty"`
	Notes                  []string                  `json:"notes,omitempty"`
	Alternatives           []StarterAlternative      `json:"alternatives,omitempty"`
	PolystrataModels       []StarterAlternative      `json:"polystrata_models,omitempty"`
	FromSnapshot           bool                      `json:"from_snapshot"`
}

func ParseStarterRecommendation(snapshot json.RawMessage) (StarterRecommendation, bool) {
	var wrapper struct {
		StarterRecommendation json.RawMessage `json:"starter_recommendation"`
	}
	var rec StarterRecommendation
	if s := bytes.TrimSpace(snapshot); len(s) == 0 || s[0] != '{' || json.Unmarshal(s, &wrapper) != nil {
		return rec, false
	}
	if raw := bytes.TrimSpace(wrapper.StarterRecommendation); len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, &rec) != nil || rec.Definition != StarterRecommendationDefinition {
		return StarterRecommendation{}, false
	}
	if rec.Status != "blocked" && (rec.Status != "recommended" || strings.TrimSpace(rec.Engine) == "" || strings.TrimSpace(rec.ModelID) == "") {
		return StarterRecommendation{}, false
	}
	keepThinking := func(b *StarterBenchmark) *StarterBenchmark {
		if b != nil && b.ReasoningMode == ReasoningModeOn {
			return b
		}
		return nil
	}
	rec.Benchmark, rec.FromSnapshot = keepThinking(rec.Benchmark), true
	for _, list := range [][]StarterAlternative{rec.Alternatives, rec.PolystrataModels} {
		for i := range list {
			list[i].Benchmark = keepThinking(list[i].Benchmark)
		}
	}
	return rec, true
}

func StaticFallbackStarterRecommendation() StarterRecommendation {
	primaryTitle, primaryBytes := "Qwen3-0.6B-Q8_0 (GGUF)", int64(639446688)
	if entry, ok := CatalogEntryByID("model-qwen3-0.6b-q8"); ok {
		primaryTitle, primaryBytes = entry.Title, entry.Bytes
	}
	alts := []StarterAlternative{}
	for _, sp := range []struct {
		id, tier string
		ctx, ram int64
	}{{"model-qwen3-4b-q4km", "balanced", 8192, 6442450944}, {"model-smollm2-135m", "lightweight", 4096, 1073741824}} {
		if entry, ok := CatalogEntryByID(sp.id); ok {
			alts = append(alts, StarterAlternative{Engine: "llama-cpp", Backend: "cpu", ModelID: entry.ID, ModelTitle: entry.Title, ModelFormat: "gguf", FitLevel: "fits", Tier: sp.tier, RecommendedContext: sp.ctx, EstimatedDownloadBytes: entry.Bytes, EstimatedRAMBytes: sp.ram})
		}
	}
	return StarterRecommendation{
		Definition: StarterRecommendationDefinition, Status: "fallback_static", Engine: "llama-cpp", Backend: "cpu",
		ModelID: "model-qwen3-0.6b-q8", ModelTitle: primaryTitle, ModelFormat: "gguf", FitLevel: "fits", Tier: "best",
		RecommendedContext: 8192, EstimatedDownloadBytes: primaryBytes, EstimatedRAMBytes: 2147483648, Reason: "device_snapshot_unavailable", Alternatives: alts,
	}
}

func (s *Service) RecommendedStarter() StarterRecommendation {
	if rec, ok := ParseStarterRecommendation(s.Device().Snapshot); ok {
		return rec
	}
	return StaticFallbackStarterRecommendation()
}

var (
	envName     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	fixedReason = regexp.MustCompile(`^[a-z][a-z0-9_]{0,127}$`)
	wizardSpecs = map[string][2]string{
		"init":           {"--out", "--out"},
		"model acquire":  {"--source --out --token-env --timeout-seconds", "--source --out"},
		"engine acquire": {"--source --out --timeout-seconds", "--source --out"},
		"device-check":   {"--models-root --no-models-roots --disk-path --model --out --json", "--out"},
		"config create":  {"--workspace --bundle --engine --runtime-receipt --preflight --results --out --port --model-source --model-repo --model-revision --reasoning-mode", "--bundle --out"},
		"config bind":    {"--candidate --pid --endpoint --out", "--candidate --pid --endpoint --out"},
		"run":            {"--config", "--config"},
		"resume":         {"--from-run --endpoint-url --server-pid", "--from-run"},
		"report":         {"--runs --out", "--runs --out"},
	}
)

func wizardArgs(command string) (string, []string, map[string][]string, *ApiError) {
	args, err := inferyard.SplitCommand(command)
	if err != nil {
		return "", nil, nil, Err("invalid_request")
	}
	key, start := args[0], 1
	if key == "config" || key == "model" || key == "engine" {
		if len(args) < 2 {
			return "", nil, nil, Err("invalid_request")
		}
		key, start = key+" "+args[1], 2
	}
	spec, ok := wizardSpecs[key]
	if !ok {
		return "", nil, nil, Err("invalid_request")
	}
	vals := map[string][]string{}
	for i := start; i < len(args); {
		flag := args[i]
		if !strings.Contains(" "+spec[0]+" ", " "+flag+" ") || (vals[flag] != nil && flag != "--models-root") {
			return "", nil, nil, Err("invalid_request")
		}
		i++
		if flag == "--json" || flag == "--no-models-roots" {
			vals[flag] = []string{}
			continue
		}
		before := len(vals[flag])
		for i < len(args) && !strings.HasPrefix(args[i], "--") {
			vals[flag] = append(vals[flag], args[i])
			i++
			if flag != "--runs" {
				break
			}
		}
		if len(vals[flag]) == before {
			return "", nil, nil, Err("invalid_request")
		}
	}
	for req := range strings.FieldsSeq(spec[1]) {
		if len(vals[req]) == 0 || vals[req][0] == "" {
			return "", nil, nil, Err("invalid_request")
		}
	}
	val1 := func(k string) string {
		if len(vals[k]) == 1 {
			return vals[k][0]
		}
		return ""
	}
	if key == "resume" && (val1("--endpoint-url") == "") != (val1("--server-pid") == "") {
		return "", nil, nil, Err("invalid_request")
	}
	for _, flag := range []string{"--source", "--endpoint", "--endpoint-url"} {
		if v := vals[flag]; len(v) > 0 {
			if u, e := url.Parse(v[0]); e != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Host == "" {
				return "", nil, nil, Err("invalid_request")
			}
		}
	}
	if v := vals["--token-env"]; len(v) > 0 && !envName.MatchString(v[0]) {
		return "", nil, nil, Err("invalid_request")
	}
	return key, args, vals, nil
}

func wizardExitResult(code int, limits ...string) WizardResult {
	return WizardResult{Tasks: []RunTask{}, Status: inferyard.MapExitCode(code), ExitCode: code, Limitations: limits}
}

func filterFixedReasons(reasons []string) []string {
	var out []string
	for _, r := range reasons {
		if fixedReason.MatchString(r) {
			out = append(out, r)
		}
	}
	return out
}

func resourceArg(args []string, flag, val string) []string {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			args[i+1] = val
			return args
		}
	}
	return append(args, flag, val)
}

func (s *Service) wizardFinalizeSuccess(cmd, out string) *ApiError {
	if cmd == "init" && s.paths == nil {
		if out == "" {
			return Err("invalid_request")
		}
		ws, _ := json.Marshal(out)
		if _, err := s.UpdateSettings(map[string]json.RawMessage{"workspace_root": ws}); err != nil {
			return err
		}
	}
	if cmd == "report" {
		report, err := s.reportSummary(out)
		if err != nil {
			return Err("internal_error")
		}
		s.Bus.Publish("report.created", map[string]any{"report": report, "source": ReportEventSourceBenchmark})
	}
	s.Bus.Publish("sync.reset", map[string]string{"reason": "workspace_changed"})
	return nil
}

func (s *Service) WizardExecute(ctx context.Context, q WizardRequest) (WizardResult, *ApiError) {
	res := WizardResult{Tasks: []RunTask{}}
	if s.Closing() {
		return res, Err("service_closing")
	}
	key, args, flags, e := wizardArgs(q.Command)
	if e != nil {
		return res, e
	}
	flag1 := func(k string) string {
		if len(flags[k]) == 1 {
			return flags[k][0]
		}
		return ""
	}
	if s.paths != nil && key == "init" && flag1("--out") != s.paths.Workspace {
		return res, Conflict("paths_bound")
	}
	ctx = normalizeProgressCtx(ctx)
	if ctx.Err() != nil && key != "run" && key != "resume" {
		return res, Err("cancelled")
	}
	prepOut := func(cmd, out string) *ApiError {
		if out == "" {
			return nil
		}
		if !filepath.IsAbs(out) {
			return Err("invalid_request")
		}
		if cmd == "init" {
			if !canInitWorkspaceDir(out) {
				return Conflict("output_exists")
			}
		} else if _, err := os.Lstat(out); !os.IsNotExist(err) {
			return Conflict("output_exists")
		}
		if os.MkdirAll(filepath.Dir(out), 0700) != nil {
			return Err("internal_error")
		}
		return nil
	}
	runOut := func(cmd, out string, fn func() error) (WizardResult, *ApiError) {
		if err := prepOut(cmd, out); err != nil {
			return res, err
		}
		if err := fn(); err != nil {
			return finishWizardExecError(ctx, err)
		}
		res.Status = inferyard.MapExitCode(0)
		return res, s.wizardFinalizeSuccess(cmd, out)
	}
	switch key {
	case "run":
		tasks, err := s.StartRuns(StartRunsRequest{ConfigPaths: []string{flag1("--config")}, AllowSingleBundle: ptr(true)})
		return WizardResult{Tasks: tasks, Status: inferyard.Complete}, err
	case "resume":
		req := ResumeRunRequest{FromRun: flag1("--from-run")}
		if ep := flag1("--endpoint-url"); ep != "" {
			pid, err := strconv.ParseInt(flag1("--server-pid"), 10, 64)
			if err != nil {
				return res, Err("invalid_request")
			}
			req.EndpointUrl, req.ServerPid = &ep, &pid
		}
		task, err := s.Resume(req)
		if err == nil {
			res.Tasks = append(res.Tasks, task)
		}
		res.Status = inferyard.Complete
		return res, err
	case "report":
		outDir := flag1("--out")
		if err := prepOut("report", outDir); err != nil {
			return res, err
		}
		if _, err := reporting.WriteStudioReportContext(ctx, flags["--runs"], outDir); err != nil {
			if isContextCancelled(ctx, err) {
				return res, Err("cancelled")
			}
			code, limits := classifyWizardReportError(err)
			return wizardExitResult(code, limits...), nil
		}
		res.Status = inferyard.MapExitCode(0)
		return res, s.wizardFinalizeSuccess("report", outDir)
	case "device-check":
		if q.ModelName != "" {
			p, err := s.resourcePath(q.ModelName, false)
			if err != nil {
				return res, err
			}
			args, flags["--model"] = resourceArg(args, "--model", p), []string{p}
		}
		opts := platforms.InspectDeviceOptions{NoModelsRoots: flags["--no-models-roots"] != nil, ModelsRoots: flags["--models-root"], DiskPath: flag1("--disk-path"), ModelPath: flag1("--model"), OutDir: flag1("--out")}
		if !opts.NoModelsRoots && len(opts.ModelsRoots) == 0 && opts.ModelPath == "" {
			models := s.modelsRoot(s.userSettings())
			if models == nil {
				return res, Conflict("settings_incomplete")
			}
			opts.ModelsRoots = []string{*models}
		}
		if err := prepOut("device-check", opts.OutDir); err != nil {
			return res, err
		}
		execRes, err := inspectDevice(ctx, opts)
		if isContextCancelled(ctx, err) {
			return res, Err("cancelled")
		}
		if execRes == nil || (err != nil && execRes.ExitCode == 0) {
			return res, Err("internal_error")
		}
		res.Status, res.ExitCode = inferyard.MapExitCode(execRes.ExitCode), execRes.ExitCode
		if execRes.ExitCode != 0 {
			res.Limitations = filterFixedReasons(execRes.Limitations)
			return res, nil
		}
		return res, s.wizardFinalizeSuccess("device-check", "")
	case "init":
		outDir := flag1("--out")
		return runOut("init", outDir, func() error {
			_, err := runTrackedExec(s, ctx, func(c context.Context) (map[string]any, error) {
				return initWorkspace(c, provisioning.InitWorkspaceOptions{OutDir: outDir})
			})
			return err
		})
	case "model acquire", "engine acquire":
		var timeout time.Duration
		if raw := strings.TrimSpace(flag1("--timeout-seconds")); raw != "" {
			secs, err := strconv.ParseFloat(raw, 64)
			if err != nil || math.IsNaN(secs) || math.IsInf(secs, 0) || secs <= 0 {
				return wizardExitResult(inferyard.ExitBlocked, "invalid_input"), nil
			}
			timeout = time.Duration(secs * float64(time.Second))
		}
		outDir := flag1("--out")
		return runOut(args[0], outDir, func() error {
			_, err := runTrackedExec(s, ctx, func(c context.Context) (map[string]any, error) {
				if key == "model acquire" {
					return acquireModel(c, provisioning.ModelAcquireOptions{Source: flag1("--source"), OutDir: outDir, TokenEnv: flag1("--token-env"), Timeout: timeout, ProxyOrigin: s.downloadProxy(), HFEndpoint: s.hfEndpointOverride(), RequirePinned: true})
				}
				return acquireEngine(c, provisioning.EngineAcquireOptions{Source: flag1("--source"), OutDir: outDir, Timeout: timeout, ProxyOrigin: s.downloadProxy()})
			})
			return err
		})
	case "config create":
		if q.EngineName != "" {
			if args, e = s.candidateEngineArgs(args, q.EngineName, runtime.GOOS); e != nil {
				return res, e
			}
		}
		if q.PreflightPath != "" {
			args = resourceArg(args, "--preflight", q.PreflightPath)
		}
		if flag1("--results") == "" {
			if r := s.resultsRoot(s.userSettings()); r != nil {
				args = resourceArg(args, "--results", *r)
			}
		}
		if flag1("--reasoning-mode") == "" {
			args = resourceArg(args, "--reasoning-mode", s.ReasoningMode())
		}
		opts := preparation.CreateCandidateOptions{}
		targets := map[string]*string{
			"--workspace": &opts.Workspace, "--bundle": &opts.Bundle, "--engine": &opts.Engine, "--runtime-receipt": &opts.RuntimeReceipt,
			"--preflight": &opts.Preflight, "--results": &opts.Results, "--out": &opts.Out, "--model-source": &opts.ModelSourceRecord,
			"--model-repo": &opts.ModelRepo, "--model-revision": &opts.ModelRevision, "--reasoning-mode": &opts.ReasoningMode,
		}
		for i := 2; i < len(args); i += 2 {
			if i+1 >= len(args) {
				return wizardExitResult(inferyard.ExitBlocked, "invalid_input"), nil
			}
			if args[i] == "--port" {
				p, pErr := strconv.Atoi(args[i+1])
				if pErr != nil {
					return wizardExitResult(inferyard.ExitBlocked, "invalid_input"), nil
				}
				opts.Port = &p
			} else if dst, ok := targets[args[i]]; ok {
				*dst = args[i+1]
			} else {
				return wizardExitResult(inferyard.ExitBlocked, "invalid_input"), nil
			}
		}
		return runOut("config", opts.Out, func() error {
			_, err := runTrackedExec(s, ctx, func(c context.Context) (map[string]any, error) { return createCandidate(c, opts) })
			return err
		})
	case "config bind":
		pid, pErr := strconv.Atoi(flag1("--pid"))
		if pErr != nil {
			return wizardExitResult(inferyard.ExitBlocked, "invalid_input"), nil
		}
		opts := preparation.BindServiceOptions{CandidatePath: flag1("--candidate"), Endpoint: flag1("--endpoint"), OutDir: flag1("--out"), PID: pid}
		return runOut("config", opts.OutDir, func() error {
			_, err := runTrackedExec(s, ctx, func(c context.Context) (map[string]any, error) { return bindService(c, opts) })
			return err
		})
	}
	return res, Err("invalid_request")
}

func canInitWorkspaceDir(out string) bool {
	info, err := os.Lstat(out)
	if os.IsNotExist(err) {
		return true
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false
	}
	entries, err := os.ReadDir(out)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		switch entry.Name() {
		case "models", "engines", "results", "reports":
			if entry.Type()&os.ModeSymlink != 0 || !entry.IsDir() {
				return false
			}
		default:
			return false
		}
	}
	return true
}
