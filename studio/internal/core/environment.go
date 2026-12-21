package core

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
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

type (
	EnvironmentPhase string
	SetupStepID      string
	SetupStepStatus  string
	SetupStep        struct {
		ID       SetupStepID     `json:"id"`
		Status   SetupStepStatus `json:"status"`
		Summary  string          `json:"summary,omitempty"`
		Detail   string          `json:"detail,omitempty"`
		Progress *float64        `json:"progress,omitempty"`
		Error    *ApiError       `json:"error,omitempty"`
	}
	EnvironmentState struct {
		Seq           uint64           `json:"seq"`
		Phase         EnvironmentPhase `json:"phase"`
		Trigger       string           `json:"trigger,omitempty"`
		TargetVersion string           `json:"target_version,omitempty"`
		Steps         []SetupStep      `json:"steps"`
		Cancelable    bool             `json:"cancelable"`
		Error         *ApiError        `json:"error,omitempty"`
	}
	HFMirrorProbeResponse struct {
		provisioning.HFMirrorProbeResult
		UseHFMirror         bool   `json:"use_hf_mirror"`
		EffectiveHFEndpoint string `json:"effective_hf_endpoint"`
		HFEndpointSource    string `json:"hf_endpoint_source"`
		CheckedAt           string `json:"checked_at"`
	}
	EngineBackendQuery struct {
		Family, EnginePath, Name, Distribution, Variant, Platform string
		CheckLocalFS                                              bool
	}
	MagpieStatus struct {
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
	magpieProbeDeps struct {
		goos, gatewayBaseURL, gatewayError string
		gatewayRunning                     bool
		getenv                             func(string) string
		userHomeDir                        func() (string, error)
		readFile                           func(string) ([]byte, error)
		stat                               func(string) (os.FileInfo, error)
		lookPath                           func(string) (string, error)
		httpClient                         *http.Client
		helloURL                           func(port int) string
	}
	WizardRequest struct {
		PreflightPath string `json:"preflight_path,omitempty"`
		ModelName     string `json:"model_name,omitempty"`
		EngineName    string `json:"engine_name,omitempty"`
		Command       string `json:"command"`
	}
	WizardResult struct {
		Limitations []string             `json:"limitations,omitempty"`
		Status      inferyard.ExitStatus `json:"status"`
		ExitCode    int                  `json:"exit_code"`
		Tasks       []RunTask            `json:"tasks"`
	}
	StarterBenchmark struct {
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
	StarterAlternative struct {
		Engine                 string            `json:"engine,omitempty"`
		Backend                string            `json:"backend,omitempty"`
		ModelID                string            `json:"model_id,omitempty"`
		ModelTitle             string            `json:"model_title,omitempty"`
		Family                 *string           `json:"family,omitempty"`
		Size                   *string           `json:"size,omitempty"`
		EngineCore             *string           `json:"engine_core,omitempty"`
		ModelFormat            string            `json:"model_format,omitempty"`
		FitLevel               string            `json:"fit_level,omitempty"`
		Tier                   string            `json:"tier,omitempty"`
		RecommendedContext     int64             `json:"recommended_context,omitempty"`
		EstimatedDownloadBytes int64             `json:"estimated_download_bytes,omitempty"`
		EstimatedRAMBytes      int64             `json:"estimated_ram_bytes,omitempty"`
		Benchmark              *StarterBenchmark `json:"benchmark,omitempty"`
		RecommendedArgs        []string          `json:"recommended_args,omitempty"`
	}
	StarterRecommendationGPU struct {
		Name               string `json:"name"`
		Vendor             string `json:"vendor"`
		ArchFamily         string `json:"arch_family,omitempty"`
		VRAMBytes          *int64 `json:"vram_bytes,omitempty"`
		UnifiedMemoryBytes *int64 `json:"unified_memory_bytes,omitempty"`
		Driver             string `json:"driver_version,omitempty"`
		ComputeCap         string `json:"compute_capability,omitempty"`
	}
	StarterRecommendation struct {
		Definition string `json:"definition"`
		Status     string `json:"status"`
		StarterAlternative
		DiskFreeBytes    *int64                    `json:"disk_free_bytes,omitempty"`
		Reason           string                    `json:"reason,omitempty"`
		GPU              *StarterRecommendationGPU `json:"gpu,omitempty"`
		Notes            []string                  `json:"notes,omitempty"`
		Alternatives     []StarterAlternative      `json:"alternatives,omitempty"`
		PolystrataModels []StarterAlternative      `json:"polystrata_models,omitempty"`
		FromSnapshot     bool                      `json:"from_snapshot"`
	}
	installDownloadSourceCtxKey struct{}
)

const (
	EnvPhaseIdle, EnvPhaseRunning, EnvPhaseReady, EnvPhaseCancelled, EnvPhaseFailed   EnvironmentPhase = "idle", "running", "ready", "cancelled", "failed"
	StepDirectories, StepWorkspace, StepDeviceScan                                    SetupStepID      = "directories", "workspace", "device_scan"
	StepPending, StepRunning, StepDone, StepFailed, StepSkipped                       SetupStepStatus  = "pending", "running", "done", "failed", "skipped"
	HFEndpointSourceMirrorSetting, HFEndpointSourceEnv, HFEndpointSourceDefaultMirror                  = "mirror_setting", "env", "default_mirror"
	HFEndpointSourceOfficialSetting, StarterRecommendationDefinition, uvRelease                        = "official_setting", "starter-recommendation.v1", "0.13.6"
	MagpieProviderID, MagpieProviderName, MagpieProjectWebsiteURL, MagpieWebsiteURL                    = "inferyard", "InferYard", "https://github.com/evolocal/inferyard", "https://usemagpie.ai"
	MagpieProviderIconURL, defaultHFMirrorProbeTimeout, qwen4MinLlamaBuild                             = "https://raw.githubusercontent.com/evolocal/inferyard/3576eaefc7f728c259cf9262e10a6177f546da52/assets/logo-icon.svg", 8 * time.Second, 12969
)

var (
	envDeviceWaitLimit  = 8 * time.Second
	pinnedUVAssetSHA256 = map[string]string{
		"0.13.6/uv-aarch64-apple-darwin.tar.gz": "60fbd5c8a1ed681845eea28d9d622fcde03c51e91a43465b64a1e17db1ed3472", "0.13.6/uv-x86_64-apple-darwin.tar.gz": "63ba17fdda55ad1a230d4b37fc6017ffa10c23688c83818bd3bfdf914c652a02",
		"0.13.6/uv-x86_64-unknown-linux-gnu.tar.gz": "f29c3e94ffabd7e6f3ba521dba169a9b7ec12100bf3257087f0f24f6123f3645", "0.13.6/uv-aarch64-unknown-linux-gnu.tar.gz": "229e194255c7958d86d56e8790d969a6f74736592133f0dfd0076f754c642c1d",
		"0.13.6/uv-x86_64-pc-windows-msvc.zip": "a2a820d5eea32f08ef467ef3b7f66883a9b076d5737a2fc2fbb5f458d1bb50f",
	}
	installHTTPDo, installLookPath, installStat = sysproxy.DefaultInstallHTTPDo, exec.LookPath, os.Stat
	installCommandOutput                        = func(ctx context.Context, p string, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, p, args...)
		proctree.ConfigureSubprocessGroup(cmd)
		proxy, src := sysproxy.InstallProxyFromContext(ctx), ""
		if ctx != nil {
			src, _ = ctx.Value(installDownloadSourceCtxKey{}).(string)
		}
		env := sysproxy.StripInstallColorEnv(sysproxy.ApplyInstallProxyConfigEnv(os.Environ(), sysproxy.EffectiveSubprocessConfig(proxy)))
		cmd.Env = append(provisioning.SanitizeInstallGitEnv(applyInstallMirrorEnv(env, src, proxy)), "PYTHONUNBUFFERED=1")
		return runCombinedOutput(ctx, cmd)
	}
	probeHFMirrorMu              sync.RWMutex
	probeHFMirrorFn              = provisioning.ProbeHFMirror
	llamaReportedBuildPattern    = regexp.MustCompile(`(?i)\bbuild\s+(\d{4,})\b`)
	embeddedSemverTokenPattern   = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])v?(\d+\.\d+(?:\.\d+)?)(?:[^0-9]|$)`)
	polystrataSupportedGGUFArchs = []string{"qwen35moe", "gemma4", "lfm2moe", "flint", "glm5-next", "glm5next", "deepseek4", "kolibri1", "clover_moe"}
	magpieProbeHTTPClient        = &http.Client{Timeout: 600 * time.Millisecond, Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	envName, fixedReason         = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`), regexp.MustCompile(`^[a-z][a-z0-9_]{0,127}$`)
	wizardSpecs                  = map[string][2]string{
		"init": {"--out", "--out"}, "model acquire": {"--source --out --token-env --timeout-seconds", "--source --out"},
		"engine acquire": {"--source --out --timeout-seconds", "--source --out"}, "device-check": {"--models-root --no-models-roots --disk-path --model --out --json", "--out"},
		"config create": {"--workspace --bundle --engine --runtime-receipt --preflight --results --out --port --model-source --model-repo --model-revision --reasoning-mode", "--bundle --out"},
		"config bind":   {"--candidate --pid --endpoint --out", "--candidate --pid --endpoint --out"}, "run": {"--config", "--config"},
		"resume": {"--from-run --endpoint-url --server-pid", "--from-run"}, "report": {"--runs --out", "--runs --out"},
	}
)

func envTargetVersion() string {
	v := strings.TrimPrefix(strings.TrimSpace(Version), "v")
	_, ok := version.ParseSemver(v)
	return pickStr(ok, v, "")
}
func isReadinessComplete(r Readiness) bool {
	return r.CLI.Status == "ok" && r.Workspace.Initialized && r.Results.Exists && r.Models.Exists
}
func defaultSetupSteps(r Readiness, hasDevice bool) []SetupStep {
	return []SetupStep{
		{ID: StepDirectories, Status: pick(r.Results.Exists && r.Models.Exists && r.Workspace.Configured, StepDone, StepPending), Summary: strings.TrimSpace(str(r.Workspace.Path))},
		{ID: StepWorkspace, Status: pick(r.Workspace.Initialized, StepDone, StepPending)},
		{ID: StepDeviceScan, Status: pick(hasDevice, StepDone, StepPending)},
	}
}
func cloneEnvState(st EnvironmentState) EnvironmentState {
	out := clone(st)
	out.Phase = cmp.Or(out.Phase, EnvPhaseIdle)
	if len(out.Steps) == 0 {
		out.Steps = []SetupStep{{ID: StepDirectories, Status: StepPending}, {ID: StepWorkspace, Status: StepPending}, {ID: StepDeviceScan, Status: StepPending}}
	}
	return out
}
func (s *Service) EnvironmentStatus() EnvironmentState {
	if s == nil {
		return cloneEnvState(EnvironmentState{})
	}
	s.envMu.Lock()
	initialized, cur := s.envState.Phase != "", cloneEnvState(s.envState)
	s.envMu.Unlock()
	if initialized {
		return cur
	}
	r := s.Readiness()
	return EnvironmentState{Phase: pick(isReadinessComplete(r), EnvPhaseReady, EnvPhaseIdle), TargetVersion: envTargetVersion(), Steps: defaultSetupSteps(r, withMu(&s.mu, func() bool { return s.device.CapturedAt != nil && s.device.LastError == nil }))}
}
func (s *Service) publishEnvironmentLocked() {
	s.envState.Seq++
	if s.Bus != nil {
		_ = s.Bus.Publish("env.state", map[string]any{"environment": cloneEnvState(s.envState)})
	}
}
func (s *Service) setEnvStep(runID uint64, id SetupStepID, status SetupStepStatus, summary string) {
	s.envMu.Lock()
	defer s.envMu.Unlock()
	if s.envRunID == runID {
		if i := slices.IndexFunc(s.envState.Steps, func(st SetupStep) bool { return st.ID == id }); i >= 0 {
			st := &s.envState.Steps[i]
			st.Status, st.Detail, st.Error, st.Summary = status, "", nil, pickStr(summary != "\x00", summary, st.Summary)
		}
		s.publishEnvironmentLocked()
	}
}
func (s *Service) markReadyFromReadiness(r Readiness) {
	hasDev := withMu(&s.mu, func() bool { return s.device.CapturedAt != nil && s.device.LastError == nil })
	s.envMu.Lock()
	defer s.envMu.Unlock()
	if s.envState.Phase != EnvPhaseRunning {
		s.envRunID++
		s.envState = EnvironmentState{Seq: s.envState.Seq, Phase: EnvPhaseReady, TargetVersion: envTargetVersion(), Steps: defaultSetupSteps(r, hasDev)}
		s.publishEnvironmentLocked()
	}
}
func (s *Service) StartAutoEnvironmentSetup() {
	if s == nil {
		return
	}
	s.envAutoOnce.Do(func() {
		withMu(&s.envMu, func() bool { s.envAutoEnabled = true; return true })
		go func() {
			if r := s.Readiness(); s.ctx == nil || s.ctx.Err() == nil {
				if isReadinessComplete(r) {
					s.markReadyFromReadiness(r)
				} else {
					_, _ = s.runEnvironmentSetup(s.ctx, "auto", false)
				}
			}
		}()
	})
}
func (s *Service) StartEnvironmentSetup() {
	if s != nil && !withMu(&s.envMu, func() bool { return s.envState.Phase == EnvPhaseRunning }) {
		go func() { _, _ = s.runEnvironmentSetup(s.ctx, "manual", false) }()
	}
}
func (s *Service) EnsureEnvironment(ctx context.Context) (EnvironmentState, *ApiError) {
	if s == nil {
		return cloneEnvState(EnvironmentState{}), Err("internal_error")
	}
	return s.runEnvironmentSetup(cmp.Or[context.Context](ctx, s.ctx, context.Background()), "manual", false)
}
func (s *Service) CancelEnvironmentSetup() EnvironmentState {
	if s == nil {
		return cloneEnvState(EnvironmentState{})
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
	auto, phase := s.envAutoEnabled, s.envState.Phase
	s.envMu.Unlock()
	if !auto && phase == "" {
		return
	}
	if r := s.Readiness(); isReadinessComplete(r) && (phase != EnvPhaseReady || workspaceChanged) {
		if phase != EnvPhaseReady {
			s.CancelEnvironmentSetup()
		}
		s.markReadyFromReadiness(r)
	} else if !isReadinessComplete(r) && (phase != EnvPhaseReady || workspaceChanged) {
		go func() { _, _ = s.runEnvironmentSetup(s.ctx, "manual", true) }()
	}
}
func (s *Service) runEnvironmentSetup(ctx context.Context, trigger string, cancelExisting bool) (EnvironmentState, *ApiError) {
	ctx = cmp.Or[context.Context](ctx, s.ctx, context.Background())
	var r Readiness
	for gotR := false; ; {
		s.envMu.Lock()
		if s.ctx != nil && s.ctx.Err() != nil {
			s.envMu.Unlock()
			return s.EnvironmentStatus(), Err("service_closing")
		}
		if !cancelExisting && s.envState.Phase == EnvPhaseRunning {
			if s.envWaitHook != nil {
				s.envWaitHook(s.envRunID)
			}
			id, done := s.envRunID, s.envDone
			s.envMu.Unlock()
			if done != nil {
				select {
				case <-done:
				case <-ctx.Done():
					return s.EnvironmentStatus(), Err("cancelled")
				}
			}
			s.envMu.Lock()
			curID, st := s.envRunID, cloneEnvState(s.envState)
			s.envMu.Unlock()
			return st, pick(curID != id || st.Phase == EnvPhaseRunning || st.Phase == EnvPhaseCancelled, Err("cancelled"), pick(st.Phase == EnvPhaseReady, (*ApiError)(nil), cmp.Or(st.Error, Err("internal_error"))))
		}
		if gotR {
			break
		}
		s.envMu.Unlock()
		r, gotR = s.Readiness(), true
	}
	prevCancel, done := s.envCancel, make(chan struct{})
	runCtx, cancel := context.WithCancel(ctx)
	s.envRunID++
	runID := s.envRunID
	s.envCancel, s.envDone, s.envState = cancel, done, EnvironmentState{Seq: s.envState.Seq, Phase: EnvPhaseRunning, Trigger: trigger, TargetVersion: envTargetVersion(), Steps: defaultSetupSteps(r, false), Cancelable: true}
	s.publishEnvironmentLocked()
	s.envMu.Unlock()
	defer func() {
		withMu(&s.envMu, func() bool { s.envDone = pick(s.envDone == done, (chan struct{})(nil), s.envDone); return true })
		close(done)
	}()
	if prevCancel != nil {
		prevCancel()
	}
	defer cancel()
	s.envExecMu.Lock()
	defer s.envExecMu.Unlock()
	isCurrent := func() bool { return withMu(&s.envMu, func() bool { return s.envRunID == runID }) }
	finish := func(phase EnvironmentPhase, failedStep SetupStepID, apiErr *ApiError) (EnvironmentState, *ApiError) {
		s.envMu.Lock()
		pub := s.envRunID == runID && (phase != EnvPhaseCancelled || s.envState.Phase == EnvPhaseRunning)
		if pub {
			for i := range s.envState.Steps {
				if st := &s.envState.Steps[i]; phase == EnvPhaseCancelled && st.Status == StepRunning {
					st.Status, st.Detail, st.Progress = StepPending, "", nil
				} else if phase == EnvPhaseFailed && st.ID == failedStep {
					st.Status, st.Progress, st.Error = StepFailed, nil, clone(apiErr)
				}
			}
			s.envCancel, s.envState.Phase, s.envState.Cancelable, s.envState.Error = nil, phase, false, clone(apiErr)
			s.publishEnvironmentLocked()
		}
		out := cloneEnvState(s.envState)
		s.envMu.Unlock()
		if pub && phase == EnvPhaseReady && s.Bus != nil {
			_ = s.Bus.Publish("sync.reset", map[string]string{"reason": "environment_ready"})
		}
		return out, apiErr
	}
	if !isCurrent() || runCtx.Err() != nil {
		return finish(EnvPhaseCancelled, "", Err("cancelled"))
	}
	if r = s.Readiness(); r.Results.Exists && r.Models.Exists && r.Workspace.Configured {
		s.setEnvStep(runID, StepDirectories, StepDone, strings.TrimSpace(str(r.Workspace.Path)))
	} else {
		ws := strings.TrimSpace(str(r.Workspace.Path))
		s.setEnvStep(runID, StepDirectories, StepRunning, ws)
		if ws != "" && !filepath.IsAbs(ws) {
			return finish(EnvPhaseFailed, StepDirectories, Err("invalid_request"))
		} else if !r.Workspace.Initialized && ws != "" && !canInitWorkspaceDir(ws) {
			return finish(EnvPhaseFailed, StepDirectories, Conflict("output_exists"))
		} else if resp, apiErr := s.Provision(); apiErr != nil {
			return finish(EnvPhaseFailed, StepDirectories, apiErr)
		} else {
			s.setEnvStep(runID, StepDirectories, StepDone, strings.TrimSpace(str(resp.Effective.WorkspaceRoot)))
		}
	}
	if runCtx.Err() != nil {
		return finish(EnvPhaseCancelled, "", Err("cancelled"))
	}
	if r = s.Readiness(); r.Workspace.Initialized {
		if out := strings.TrimSpace(str(r.Workspace.Path)); out != "" {
			syncWorkspaceBundles(out)
		}
		s.setEnvStep(runID, StepWorkspace, StepDone, "\x00")
	} else if out := strings.TrimSpace(str(r.Workspace.Path)); out == "" || !filepath.IsAbs(out) {
		return finish(EnvPhaseFailed, StepWorkspace, Err("invalid_request"))
	} else {
		s.setEnvStep(runID, StepWorkspace, StepRunning, "\x00")
		if !canInitWorkspaceDir(out) {
			return finish(EnvPhaseFailed, StepWorkspace, Conflict("output_exists"))
		} else if os.MkdirAll(filepath.Dir(out), 0o700) != nil {
			return finish(EnvPhaseFailed, StepWorkspace, Err("internal_error"))
		} else if _, err := runTrackedExec(s, runCtx, func(c context.Context) (map[string]any, error) {
			return initWorkspace(c, provisioning.InitWorkspaceOptions{OutDir: out})
		}); err != nil {
			apiErr, _ := provisioningErrorToAPI(runCtx, err)
			c := runCtx.Err() != nil || apiErr.Code == "cancelled"
			return finish(pick(c, EnvPhaseCancelled, EnvPhaseFailed), pick(c, SetupStepID(""), StepWorkspace), pick(c, Err("cancelled"), apiErr))
		} else if !s.Readiness().Workspace.Initialized {
			return finish(EnvPhaseFailed, StepWorkspace, Err("settings_incomplete"))
		}
		s.setEnvStep(runID, StepWorkspace, StepDone, "\x00")
	}
	if runCtx.Err() == nil {
		s.setEnvStep(runID, StepDeviceScan, StepRunning, "\x00")
		_ = s.RefreshAssets()
		_ = s.RefreshDevice()
		deadline, ticker := time.NewTimer(envDeviceWaitLimit), time.NewTicker(80*time.Millisecond)
		defer deadline.Stop()
		defer ticker.Stop()
		for waiting := true; waiting; {
			s.mu.Lock()
			done, failed := !s.device.Refreshing && (s.device.CapturedAt != nil || s.device.LastError != nil), s.device.LastError != nil
			s.mu.Unlock()
			if done {
				s.setEnvStep(runID, StepDeviceScan, pick(failed, StepSkipped, StepDone), "\x00")
				break
			}
			select {
			case <-runCtx.Done():
				return finish(EnvPhaseCancelled, "", Err("cancelled"))
			case <-deadline.C:
				s.setEnvStep(runID, StepDeviceScan, StepSkipped, "\x00")
				waiting = false
			case <-ticker.C:
			}
		}
	}
	cancelled := !isCurrent() || runCtx.Err() != nil
	return finish(pick(cancelled, EnvPhaseCancelled, EnvPhaseReady), "", pick(cancelled, Err("cancelled"), (*ApiError)(nil)))
}
func withInstallDownloadSource(ctx context.Context, source string) context.Context {
	return context.WithValue(ctx, installDownloadSourceCtxKey{}, NormalizeInstallMirrorSource(source))
}
func applyInstallMirrorEnv(environ []string, source, explicitProxy string) []string {
	hasEnv := func(keys ...string) bool {
		return slices.ContainsFunc(environ, func(e string) bool {
			k, v, ok := strings.Cut(e, "=")
			return ok && strings.TrimSpace(v) != "" && slices.ContainsFunc(keys, func(w string) bool { return strings.EqualFold(k, w) })
		})
	}
	if NormalizeInstallMirrorSource(source) != DownloadSourceModelScope || strings.TrimSpace(explicitProxy) != "" || hasEnv("UV_DEFAULT_INDEX", "UV_INDEX_URL", "UV_INDEX", "UV_EXTRA_INDEX_URL") {
		return environ
	}
	out := append(slices.DeleteFunc(slices.Clone(environ), func(e string) bool {
		k, v, ok := strings.Cut(e, "=")
		return ok && strings.TrimSpace(v) == "" && (strings.EqualFold(k, "UV_INDEX") || strings.EqualFold(k, "UV_INDEX_STRATEGY"))
	}), "UV_INDEX=https://mirrors.aliyun.com/pypi/simple/")
	return pick(hasEnv("UV_INDEX_STRATEGY"), out, append(out, "UV_INDEX_STRATEGY=unsafe-first-match"))
}
func uvCandidatePaths(toolsDir string) (out []string) {
	bin, cands := pickStr(runtime.GOOS == "windows", "uv.exe", "uv"), []string(nil)
	if p, err := installLookPath(bin); err == nil {
		cands = append(cands, p)
	}
	home, _ := os.UserHomeDir()
	dirs := append(append(append(pick(strings.TrimSpace(toolsDir) != "", []string{toolsDir}, nil), pick(home != "", []string{filepath.Join(home, ".local", "bin"), filepath.Join(home, ".cargo", "bin")}, nil)...), pick(runtime.GOOS == "darwin", []string{"/opt/homebrew/bin", "/usr/local/bin"}, nil)...), provisioning.MiseShimsDirs()...)
	for _, dir := range dirs {
		cands = append(cands, filepath.Join(dir, bin))
	}
	seen := map[string]bool{}
	for _, p := range cands {
		if st, err := installStat(p); err == nil && !st.IsDir() {
			abs, err := filepath.Abs(p)
			if k := pickStr(err == nil, abs, p); !seen[k] {
				seen[k], out = true, append(out, p)
			}
		}
	}
	return out
}
func FindUV(toolsDir string) string { return append(uvCandidatePaths(toolsDir), "")[0] }
func findUV(ctx context.Context, toolsDir string, requireMin bool) (string, bool) {
	minVer, hasMin := version.ParseSemver(uvRelease)
	sawBad := false
	for _, cand := range uvCandidatePaths(toolsDir) {
		if requireMin && !hasMin {
			return cand, false
		}
		pCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		out, err := installCommandOutput(pCtx, cand, "--version")
		cancel()
		if f := strings.Fields(strings.TrimSpace(string(out))); err == nil && len(f) >= 2 && (strings.EqualFold(f[0], "uv") || strings.EqualFold(f[0], "uv.exe")) {
			tok, _, _ := strings.Cut(f[1], "+")
			if ver, ok := version.ParseSemver(tok); ok && (!requireMin || version.CompareSemver(ver, minVer) >= 0) {
				return cand, sawBad
			}
		}
		sawBad = true
	}
	return "", sawBad
}
func fetchURL(ctx context.Context, rawURL string) ([]byte, *ApiError) {
	const maxBytes = 64 << 20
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
	if resp.StatusCode != http.StatusOK || resp.ContentLength > maxBytes {
		return nil, pick(resp.StatusCode != http.StatusOK, dlErr("download_failed", "core.install.err.download_failed", map[string]any{"url": rawURL, "status": resp.StatusCode}), dlErr("download_too_large", "core.install.err.download_too_large", map[string]any{"url": rawURL, "content_length": resp.ContentLength}))
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, pick(ctx != nil && ctx.Err() != nil, Err("cancelled"), dlErr("download_failed", "core.install.err.download_interrupted", map[string]any{"url": rawURL}))
	}
	return pick(int64(len(raw)) > maxBytes, []byte(nil), raw), pick(int64(len(raw)) > maxBytes, dlErr("download_too_large", "core.install.err.download_too_large", map[string]any{"url": rawURL}), (*ApiError)(nil))
}
func extractArchiveBinary(archive []byte, isZip bool, bin string) ([]byte, error) {
	if isZip {
		zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
		if err != nil {
			return nil, err
		}
		if i := slices.IndexFunc(zr.File, func(f *zip.File) bool { return filepath.Base(f.Name) == bin }); i >= 0 {
			rc, err := zr.File[i].Open()
			if err != nil {
				return nil, err
			}
			defer rc.Close()
			return io.ReadAll(rc)
		}
		return nil, nil
	}
	zr, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	for tr := tar.NewReader(zr); ; {
		if h, err := tr.Next(); err != nil {
			return nil, pick(err == io.EOF, error(nil), err)
		} else if filepath.Base(h.Name) == bin && h.Typeflag == tar.TypeReg {
			return io.ReadAll(tr)
		}
	}
}
func downloadUV(ctx context.Context, toolsDir string) (string, *ApiError) {
	plat := runtime.GOOS + "/" + runtime.GOARCH
	asset := map[string]string{"darwin/arm64": "uv-aarch64-apple-darwin.tar.gz", "darwin/amd64": "uv-x86_64-apple-darwin.tar.gz", "linux/amd64": "uv-x86_64-unknown-linux-gnu.tar.gz", "linux/arm64": "uv-aarch64-unknown-linux-gnu.tar.gz", "windows/amd64": "uv-x86_64-pc-windows-msvc.zip"}[plat]
	if asset == "" {
		return "", &ApiError{Code: "install_unsupported", Message: l10n.TR("core.install.err.unsupported_platform"), Limitations: []string{"platform:" + plat}}
	}
	base := "https://github.com/astral-sh/uv/releases/download/" + uvRelease + "/"
	archive, e := fetchURL(ctx, base+asset)
	if e != nil {
		return "", e
	}
	wantHash := pinnedUVAssetSHA256[uvRelease+"/"+asset]
	if wantHash == "" {
		if sumText, e := fetchURL(ctx, base+asset+".sha256"); e != nil {
			return "", e
		} else if wantHash = append(strings.Fields(string(sumText)), "")[0]; wantHash == "" {
			return "", errWithMsg("install_checksum_failed", l10n.TR("core.install.err.checksum_file_invalid"))
		}
	}
	if !strings.EqualFold(wantHash, fmt.Sprintf("%x", sha256.Sum256(archive))) {
		return "", errWithMsg("install_checksum_failed", l10n.TR("core.install.err.checksum_mismatch"))
	}
	bin := pickStr(runtime.GOOS == "windows", "uv.exe", "uv")
	if binBytes, err := extractArchiveBinary(archive, strings.HasSuffix(asset, ".zip"), bin); err != nil || binBytes == nil {
		return "", errWithMsg("install_unpack_failed", l10n.TR(pickStr(err != nil, "core.install.err.archive_corrupted", "core.install.err.uv_binary_missing")))
	} else if os.MkdirAll(toolsDir, 0o700) != nil {
		return "", Err("internal_error")
	} else if target, tmp := filepath.Join(toolsDir, bin), filepath.Join(toolsDir, bin+".tmp"); os.WriteFile(tmp, binBytes, 0o755) != nil {
		_ = os.Remove(tmp)
		return "", errWithMsg("install_unpack_failed", l10n.TR("core.install.err.write_tools_failed"))
	} else if os.Rename(tmp, target) != nil || os.Chmod(target, 0o755) != nil {
		_ = os.Remove(tmp)
		return "", Err("internal_error")
	} else {
		return target, nil
	}
}
func SetTestProbeHFMirror(fn func(context.Context, provisioning.HFMirrorProbeOptions) provisioning.HFMirrorProbeResult) func() {
	probeHFMirrorMu.Lock()
	prev := probeHFMirrorFn
	probeHFMirrorFn = pick(fn == nil, provisioning.ProbeHFMirror, fn)
	probeHFMirrorMu.Unlock()
	return func() { SetTestProbeHFMirror(prev) }
}
func EffectiveHFEndpointInfo(setting *bool) (string, string) {
	if setting != nil {
		return pickStr(*setting, HFMirrorEndpoint, provisioning.DefaultHFEndpoint), pickStr(*setting, HFEndpointSourceMirrorSetting, HFEndpointSourceOfficialSetting)
	}
	if base := provisioning.HFEndpointBase(); strings.TrimSpace(os.Getenv("HF_ENDPOINT")) != "" && base != provisioning.DefaultHFEndpoint {
		return base, HFEndpointSourceEnv
	}
	return HFMirrorEndpoint, HFEndpointSourceDefaultMirror
}
func (s *Service) ProbeHFMirror(ctx context.Context) (HFMirrorProbeResponse, *ApiError) {
	eff, source := EffectiveHFEndpointInfo(s.userSettings().UseHFMirror)
	target := pickStr(source == HFEndpointSourceEnv, eff, HFMirrorEndpoint)
	probeHFMirrorMu.RLock()
	fn := probeHFMirrorFn
	probeHFMirrorMu.RUnlock()
	res := fn(cmp.Or[context.Context](ctx, s.ctx, context.Background()), provisioning.HFMirrorProbeOptions{Endpoint: target, Timeout: defaultHFMirrorProbeTimeout})
	res.Endpoint = cmp.Or(res.Endpoint, target)
	return HFMirrorProbeResponse{HFMirrorProbeResult: res, UseHFMirror: s.UseHFMirror(), EffectiveHFEndpoint: eff, HFEndpointSource: source, CheckedAt: now()}, nil
}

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
	if i := slices.IndexFunc([]string{"hip", "gpu", "cpu"}, func(tok string) bool { return hasWordToken(s, tok) }); i >= 0 {
		return []string{"hip", "gpu", "cpu"}[i]
	}
	return ""
}
func ComputeBackendClass(backend string) string {
	b := NormalizeComputeBackend(backend)
	return pickStr(b == "cpu", "cpu", pickStr(b != "", "gpu", ""))
}
func ComputeBackendList(raw string) (out []string) {
	for _, part := range strings.FieldsFunc(strings.TrimSpace(raw), func(r rune) bool { return strings.ContainsRune("/,|+", r) }) {
		out = appendUniqueStr(out, NormalizeComputeBackend(part))
	}
	return pick(len(out) == 0, appendUniqueStr(out, NormalizeComputeBackend(raw)), out)
}
func ComputeBackendLabel(b string) string {
	return map[string]string{"cpu": "CPU", "cuda": "GPU · CUDA", "metal": "GPU · Metal", "hip": "GPU · HIP", "vulkan": "GPU · Vulkan", "sycl": "GPU · SYCL", "gpu": "GPU"}[NormalizeComputeBackend(b)]
}
func BackendFromEligibility(el EngineEligibility) string {
	keys := []string{"cuda", "metal", "hip", "rocm", "vulkan", "sycl", "cpu"}
	if i := slices.IndexFunc(keys, func(k string) bool { return el.Modes[k] }); NormalizeComputeBackend(el.Mode) == "" && i >= 0 {
		return NormalizeComputeBackend(keys[i])
	}
	return NormalizeComputeBackend(el.Mode)
}
func DetectEngineBackend(q EngineBackendQuery) string {
	for _, cand := range []string{q.Variant, q.Distribution, q.Name, q.EnginePath} {
		if b := NormalizeComputeBackend(cand); b != "" {
			return b
		}
	}
	if q.CheckLocalFS && q.EnginePath != "" {
		entries, _ := os.ReadDir(filepath.Dir(q.EnginePath))
		hasCPU := false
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
	plat := pickStr(q.Platform != "", q.Platform, pickStr(q.CheckLocalFS, runtime.GOOS+"/"+runtime.GOARCH, ""))
	metal := pickStr(plat == "darwin/arm64", "metal", "")
	return map[string]string{"mlx-lm": "metal", "omlx": "metal", "ninfer": "cuda", "vllm": metal, "polystrata": metal, "strata": metal, "llama-cpp": cmp.Or(metal, pickStr(q.CheckLocalFS && q.EnginePath != "" && plat != "", "cpu", ""))}[strings.ToLower(strings.TrimSpace(q.Family))]
}
func DetectServiceBackend(state EngineState, asset *EngineAsset, el *EngineEligibility) string {
	if state.GPULayers != nil && *state.GPULayers == 0 && (state.Family == "llama-cpp" || state.Family == "") {
		return "cpu"
	}
	return cmp.Or(pickStr(el != nil, BackendFromEligibility(*cmp.Or(el, &EngineEligibility{})), ""), pickStr(asset != nil, NormalizeComputeBackend(cmp.Or(asset, &EngineAsset{}).Backend), ""), DetectEngineBackend(EngineBackendQuery{Family: state.Family, EnginePath: state.Executable, Name: state.EngineName}))
}
func BackendFromConfigTOML(p string) string {
	var cfg struct{ Engine struct{ Backend string } }
	_, err := toml.DecodeFile(strings.TrimSpace(p), &cfg)
	return pickStr(err == nil, NormalizeComputeBackend(cfg.Engine.Backend), "")
}
func hasWordToken(s, token string) bool {
	al := func(b byte) bool { return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') }
	for start := 0; start < len(s); {
		idx := strings.Index(s[start:], token)
		if idx < 0 {
			return false
		}
		if pos, end := start+idx, start+idx+len(token); (pos == 0 || !al(s[pos-1])) && (end == len(s) || !al(s[end])) {
			return true
		}
		start += idx + 1
	}
	return false
}
func IsPrismOnlyGGUF(m ModelAsset) bool {
	return !slices.Contains([]string{"directory", "strata_pack", "ninfer"}, m.Format) && pick(m.FileType != nil, m.FileType != nil && (*m.FileType == 141 || *m.FileType == 143), containsAnySub(strings.ToLower(m.Name+" "+m.Path), "ptq1_0", "pq2_0"))
}
func IsNonPrismLlamaEngine(eng EngineAsset) bool {
	return !strings.EqualFold(eng.Distribution, "PrismML") && !strings.Contains(strings.ToLower(eng.Name+" "+eng.Path+" "+eng.Version), "prism") && (strings.EqualFold(eng.Distribution, "ggml-org") || eng.Kind == "local_installation" || strings.TrimSpace(eng.Version) != "")
}
func IsQwen4GGUF(m ModelAsset) bool {
	return !slices.Contains([]string{"directory", "strata_pack", "ninfer"}, m.Format) && (strings.HasPrefix(strings.ToLower(strings.TrimSpace(m.Architecture)), "qwen4") || strings.Contains(strings.ToLower(m.Name+" "+m.Path), "qwen4"))
}
func IsStrataCompatibleQwen4GGUF(m ModelAsset) bool {
	isMTP := func(raw string) bool {
		b := strings.ToLower(filepath.Base(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")))
		return strings.HasPrefix(b, "mtp-") || strings.HasPrefix(b, "mtp_")
	}
	hay := strings.ToLower(m.Name + " " + m.Path)
	return m.Format == "gguf" && IsQwen4GGUF(m) && !isMTP(m.Name) && !isMTP(m.Path) && !strings.Contains(hay, "reap") && !hasWordToken(hay, "27b")
}
func CompatibleStrataQwen4GGUF(m ModelAsset, eng EngineAsset) bool {
	hay := strings.ToLower(m.Name + " " + m.Path)
	return IsStrataCompatibleQwen4GGUF(m) && (!engineUsesMetalBackend(eng) || !strings.Contains(hay, "gsq") || !containsAnySub(hay, "iq2_s", "iq2s", "iq3_xxs", "iq3xxs", "iq3_s", "iq3s", "q2_k_xl", "q2kxl"))
}
func SupportsQwen4LlamaVersion(candidates ...string) bool {
	for _, cand := range candidates {
		s := strings.TrimSpace(cand)
		if n, ok := version.ParseBuildVersion(s); s != "" && ok {
			return n >= qwen4MinLlamaBuild
		}
		if m := llamaReportedBuildPattern.FindStringSubmatch(s); len(m) == 2 {
			if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
				return n >= qwen4MinLlamaBuild
			}
		}
		sv, ok := version.ParseSemverVersion(s)
		if m := embeddedSemverTokenPattern.FindStringSubmatch(s); !ok && len(m) == 2 {
			sv, ok = version.ParseSemverVersion(m[1])
		}
		if ok {
			return sv.Major > 1 || (sv.Major == 1 && sv.Minor >= 2)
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
	return cmp.Or(NormalizeComputeBackend(eng.Backend), DetectEngineBackend(EngineBackendQuery{Family: eng.Family, EnginePath: eng.Path, Name: eng.Name, Distribution: eng.Distribution})) == "metal"
}
func CompatibleStandaloneEngine(model ModelAsset, eng EngineAsset) bool {
	if IsPrismOnlyGGUF(model) {
		return model.Format == "gguf" && (eng.Family == "" || eng.Family == "llama-cpp") && !IsNonPrismLlamaEngine(eng)
	}
	if IsQwen4GGUF(model) {
		return pick(eng.Family == inferyard.StrataFamily, CompatibleStrataQwen4GGUF(model, eng), model.Format == "gguf" && SupportsQwen4LlamaEngine(eng))
	}
	return map[string]bool{
		"": model.Format == "gguf", "llama-cpp": model.Format == "gguf", "ninfer": model.Format == "ninfer",
		inferyard.StrataFamily:     model.Format == "strata_pack" && (model.PackFamily == "" || model.PackFamily == eng.Family),
		inferyard.PolystrataFamily: pick(model.Format == "strata_pack", model.PackFamily == "" || model.PackFamily == eng.Family, model.Format == "gguf" && slices.Contains(polystrataSupportedGGUFArchs, model.Architecture)),
		"mlx-lm":                   model.Format == "directory" && catalog.DirectoryEngineCompatible(model.QuantFormat, eng.Family, engineUsesMetalBackend(eng)),
		"omlx":                     model.Format == "directory" && catalog.DirectoryEngineCompatible(model.QuantFormat, eng.Family, engineUsesMetalBackend(eng)),
		"vllm":                     model.Format == "directory" && catalog.DirectoryEngineCompatible(model.QuantFormat, eng.Family, engineUsesMetalBackend(eng)),
	}[eng.Family]
}

func MagpieImportDeepLink(gw string) string {
	return "magpie://import?" + url.Values{"id": {MagpieProviderID}, "name": {MagpieProviderName}, "chat": {defaultGatewayBaseURL(gw)}, "models": {LocalGatewayCurrentModel}, "icon": {MagpieProviderIconURL}, "website": {MagpieProjectWebsiteURL}}.Encode()
}
func MagpieCLICommand(gw string) string {
	return fmt.Sprintf("magpie import %q", MagpieImportDeepLink(gw))
}
func (s *Service) DetectMagpie(ctx context.Context) MagpieStatus {
	deps := magpieProbeDeps{goos: runtime.GOOS, getenv: os.Getenv, userHomeDir: os.UserHomeDir, readFile: os.ReadFile, stat: os.Stat, lookPath: exec.LookPath, httpClient: magpieProbeHTTPClient, helloURL: func(port int) string { return fmt.Sprintf("http://127.0.0.1:%d/api/hello", port) }}
	if s != nil {
		gw := s.GatewayStatus()
		deps.gatewayBaseURL, deps.gatewayRunning, deps.gatewayError = gw.BaseURL, gw.Running, strings.TrimSpace(gw.Error)
	}
	return detectMagpieWithDeps(ctx, deps)
}
func DetectMagpie(ctx context.Context) MagpieStatus { return (*Service)(nil).DetectMagpie(ctx) }
func detectMagpieWithDeps(ctx context.Context, deps magpieProbeDeps) MagpieStatus {
	ctx, gwErr := normalizeProgressCtx(ctx), strings.TrimSpace(deps.gatewayError)
	st := MagpieStatus{Port: 3425, GatewayRunning: gwErr == "" && deps.gatewayRunning, GatewayError: gwErr}
	if gwErr == "" {
		st.GatewayBaseURL = defaultGatewayBaseURL(deps.gatewayBaseURL)
		st.ImportDeepLink, st.CLICommand = MagpieImportDeepLink(st.GatewayBaseURL), MagpieCLICommand(st.GatewayBaseURL)
	}
	home, xdg, settingsExists := "", "", false
	if deps.userHomeDir != nil {
		h, _ := deps.userHomeDir()
		home = strings.TrimSpace(h)
	}
	if deps.getenv != nil {
		xdg = strings.TrimSpace(deps.getenv("XDG_CONFIG_HOME"))
	}
	settingsPath := pickStr(xdg != "", filepath.Join(xdg, "magpie", "settings.json"), pickStr(home != "", filepath.Join(home, ".config", "magpie", "settings.json"), ""))
	if settingsPath != "" && deps.readFile != nil {
		if raw, err := deps.readFile(settingsPath); err == nil {
			settingsExists = true
			var cfg struct{ Port int }
			if json.Unmarshal(raw, &cfg) == nil && cfg.Port >= 1 && cfg.Port <= 65535 {
				st.Port = cfg.Port
			}
		}
		if raw, err := deps.readFile(filepath.Join(filepath.Dir(settingsPath), "providers.json")); err == nil {
			type prov struct {
				ID, Chat      string
				Off, NoModels bool
				Models        []string
			}
			var w struct{ Providers []prov }
			var list []prov
			if json.Unmarshal(raw, &w) != nil || w.Providers == nil {
				_ = json.Unmarshal(raw, &list)
			} else {
				list = w.Providers
			}
			if i := slices.IndexFunc(list, func(p prov) bool { return strings.EqualFold(strings.TrimSpace(p.ID), MagpieProviderID) }); i >= 0 {
				p, normGW := list[i], normalizeGatewayBaseURL(st.GatewayBaseURL)
				st.ProviderConfigured, st.ProviderEnabled, st.ProviderChatURL = true, !p.Off, strings.TrimSpace(p.Chat)
				st.ProviderURLMatches = gwErr == "" && normGW != "" && normalizeGatewayBaseURL(st.ProviderChatURL) == normGW
				st.ProviderCurrentExposed = !p.NoModels && (len(p.Models) == 0 || slices.ContainsFunc(p.Models, func(m string) bool { return strings.TrimSpace(m) == LocalGatewayCurrentModel }))
			}
		}
	}
	endpoint, client := pick(deps.helloURL != nil, deps.helloURL, func(p int) string { return fmt.Sprintf("http://127.0.0.1:%d/api/hello", p) })(st.Port), magpieProbeHTTPClient
	if deps.httpClient != nil {
		c := *deps.httpClient
		c.Timeout, c.CheckRedirect = min(cmp.Or(c.Timeout, 600*time.Millisecond), 600*time.Millisecond), magpieProbeHTTPClient.CheckRedirect
		client = &c
	}
	pCtx, cancel := context.WithTimeout(ctx, 600*time.Millisecond)
	defer cancel()
	if code, body, err := httpGetBounded(pCtx, client, endpoint, "application/json", "", 64*1024); err == nil && code == http.StatusOK {
		var p struct{ Name, Version string }
		if json.Unmarshal(body, &p) == nil && strings.TrimSpace(p.Name) == "magpie" {
			st.Installed, st.Running, st.Version = true, true, strings.TrimSpace(p.Version)
			return st
		}
	}
	has := func(p string) bool { _, err := deps.stat(p); return err == nil }
	st.Installed = st.ProviderConfigured || settingsExists || (deps.stat != nil && settingsPath != "" && has(settingsPath))
	if !st.Installed && deps.lookPath != nil {
		_, err := deps.lookPath("magpie")
		st.Installed = err == nil
	}
	if !st.Installed && deps.goos == "darwin" && deps.stat != nil {
		st.Installed = slices.ContainsFunc(append([]string{"/Applications/magpie.app", "/Applications/Magpie.app"}, pick(home != "", []string{filepath.Join(home, "Applications", "magpie.app"), filepath.Join(home, "Applications", "Magpie.app")}, nil)...), has)
	}
	return st
}
func ParseStarterRecommendation(snapshot json.RawMessage) (StarterRecommendation, bool) {
	var w struct {
		StarterRecommendation json.RawMessage `json:"starter_recommendation"`
	}
	var rec StarterRecommendation
	if s := bytes.TrimSpace(snapshot); len(s) == 0 || s[0] != '{' || json.Unmarshal(s, &w) != nil {
		return rec, false
	}
	if raw := bytes.TrimSpace(w.StarterRecommendation); len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, &rec) != nil || rec.Definition != StarterRecommendationDefinition || (rec.Status != "blocked" && (rec.Status != "recommended" || strings.TrimSpace(rec.Engine) == "" || strings.TrimSpace(rec.ModelID) == "")) {
		return StarterRecommendation{}, false
	}
	keep := func(b *StarterBenchmark) *StarterBenchmark {
		return pick(b != nil && b.ReasoningMode == ReasoningModeOn, b, nil)
	}
	rec.Benchmark, rec.FromSnapshot = keep(rec.Benchmark), true
	for _, list := range [][]StarterAlternative{rec.Alternatives, rec.PolystrataModels} {
		for i := range list {
			list[i].Benchmark = keep(list[i].Benchmark)
		}
	}
	return rec, true
}
func StaticFallbackStarterRecommendation() StarterRecommendation {
	primaryTitle, primaryBytes, alts := "Qwen3-0.6B-Q8_0 (GGUF)", int64(639446688), []StarterAlternative{}
	if e, ok := CatalogEntryByID("model-qwen3-0.6b-q8"); ok {
		primaryTitle, primaryBytes = e.Title, e.Bytes
	}
	for _, sp := range []struct {
		id, tier string
		ctx, ram int64
	}{{"model-qwen3-4b-q4km", "balanced", 8192, 6442450944}, {"model-smollm2-135m", "lightweight", 4096, 1073741824}} {
		if e, ok := CatalogEntryByID(sp.id); ok {
			alts = append(alts, StarterAlternative{Engine: "llama-cpp", Backend: "cpu", ModelID: e.ID, ModelTitle: e.Title, ModelFormat: "gguf", FitLevel: "fits", Tier: sp.tier, RecommendedContext: sp.ctx, EstimatedDownloadBytes: e.Bytes, EstimatedRAMBytes: sp.ram})
		}
	}
	return StarterRecommendation{Definition: StarterRecommendationDefinition, Status: "fallback_static", StarterAlternative: StarterAlternative{Engine: "llama-cpp", Backend: "cpu", ModelID: "model-qwen3-0.6b-q8", ModelTitle: primaryTitle, ModelFormat: "gguf", FitLevel: "fits", Tier: "best", RecommendedContext: 8192, EstimatedDownloadBytes: primaryBytes, EstimatedRAMBytes: 2147483648}, Reason: "device_snapshot_unavailable", Alternatives: alts}
}
func (s *Service) RecommendedStarter() StarterRecommendation {
	rec, ok := ParseStarterRecommendation(s.Device().Snapshot)
	return pick(ok, rec, StaticFallbackStarterRecommendation())
}
func wizardArgs(command string) (string, []string, map[string][]string, *ApiError) {
	bad := func() (string, []string, map[string][]string, *ApiError) { return "", nil, nil, Err("invalid_request") }
	args, err := inferyard.SplitCommand(command)
	if err != nil {
		return bad()
	}
	key, start := args[0], 1
	if slices.Contains([]string{"config", "model", "engine"}, key) {
		if len(args) < 2 {
			return bad()
		}
		key, start = key+" "+args[1], 2
	}
	spec, ok := wizardSpecs[key]
	vals := map[string][]string{}
	for i := start; ok && i < len(args); {
		flag := args[i]
		if !strings.Contains(" "+spec[0]+" ", " "+flag+" ") || (vals[flag] != nil && flag != "--models-root") {
			return bad()
		}
		if i++; flag == "--json" || flag == "--no-models-roots" {
			vals[flag] = []string{}
			continue
		}
		before := len(vals[flag])
		for i < len(args) && !strings.HasPrefix(args[i], "--") {
			vals[flag], i = append(vals[flag], args[i]), i+1
			if flag != "--runs" {
				break
			}
		}
		if len(vals[flag]) == before {
			return bad()
		}
	}
	badURL := func(f string) bool {
		if len(vals[f]) == 0 {
			return false
		}
		u, e := url.Parse(vals[f][0])
		return e != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Host == ""
	}
	if !ok || slices.ContainsFunc(strings.Fields(spec[1]), func(req string) bool { return len(vals[req]) == 0 || vals[req][0] == "" }) || (key == "resume" && (len(vals["--endpoint-url"]) == 1) != (len(vals["--server-pid"]) == 1)) || (len(vals["--token-env"]) > 0 && !envName.MatchString(vals["--token-env"][0])) || slices.ContainsFunc([]string{"--source", "--endpoint", "--endpoint-url"}, badURL) {
		return bad()
	}
	return key, args, vals, nil
}
func wizardExitResult(code int, limits ...string) WizardResult {
	return WizardResult{Tasks: []RunTask{}, Status: inferyard.MapExitCode(code), ExitCode: code, Limitations: limits}
}
func filterFixedReasons(reasons []string) (out []string) {
	for _, r := range reasons {
		if fixedReason.MatchString(r) {
			out = append(out, r)
		}
	}
	return out
}
func resourceArg(args []string, flag, val string) []string {
	if i := slices.Index(args, flag); i >= 0 && i+1 < len(args) {
		args[i+1] = val
		return args
	}
	return append(args, flag, val)
}
func (s *Service) wizardFinalizeSuccess(cmd, out string) *ApiError {
	if cmd == "init" && s.paths == nil {
		ws, _ := json.Marshal(out)
		if out == "" {
			return Err("invalid_request")
		}
		if _, err := s.UpdateSettings(map[string]json.RawMessage{"workspace_root": ws}); err != nil {
			return err
		}
	}
	if cmd == "report" {
		if report, err := s.reportSummary(out); err != nil {
			return Err("internal_error")
		} else {
			s.Bus.Publish("report.created", map[string]any{"report": report, "source": ReportEventSourceBenchmark})
		}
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
	flag1 := func(k string) string { return pickStr(len(flags[k]) == 1, append(flags[k], "")[0], "") }
	if s.paths != nil && key == "init" && flag1("--out") != s.paths.Workspace {
		return res, Conflict("paths_bound")
	}
	if ctx = normalizeProgressCtx(ctx); ctx.Err() != nil && key != "run" && key != "resume" {
		return res, Err("cancelled")
	}
	prepOut := func(cmd, out string) *ApiError {
		if out == "" {
			return nil
		}
		if !filepath.IsAbs(out) {
			return Err("invalid_request")
		}
		if _, err := os.Lstat(out); (cmd == "init" && !canInitWorkspaceDir(out)) || (cmd != "init" && !os.IsNotExist(err)) {
			return Conflict("output_exists")
		}
		return pick(os.MkdirAll(filepath.Dir(out), 0o700) != nil, Err("internal_error"), (*ApiError)(nil))
	}
	runTracked := func(cmd, out string, fn func(context.Context) (map[string]any, error)) (WizardResult, *ApiError) {
		if err := prepOut(cmd, out); err != nil {
			return res, err
		}
		if _, err := runTrackedExec(s, ctx, fn); err != nil {
			return finishWizardExecError(ctx, err)
		}
		res.Status = inferyard.MapExitCode(0)
		return res, s.wizardFinalizeSuccess(cmd, out)
	}
	badInput := func() (WizardResult, *ApiError) { return wizardExitResult(inferyard.ExitBlocked, "invalid_input"), nil }
	switch key {
	case "run":
		tasks, err := s.StartRuns(StartRunsRequest{ConfigPaths: []string{flag1("--config")}, AllowSingleBundle: ptr(true)})
		return WizardResult{Tasks: tasks, Status: inferyard.Complete}, err
	case "resume":
		req := ResumeRunRequest{FromRun: flag1("--from-run")}
		if ep := flag1("--endpoint-url"); ep != "" {
			if pid, err := strconv.ParseInt(flag1("--server-pid"), 10, 64); err != nil {
				return res, Err("invalid_request")
			} else {
				req.EndpointUrl, req.ServerPid = &ep, &pid
			}
		}
		task, err := s.Resume(req)
		return WizardResult{Tasks: pick(err == nil, []RunTask{task}, []RunTask{}), Status: inferyard.Complete}, err
	case "report":
		outDir := flag1("--out")
		if err := prepOut("report", outDir); err != nil {
			return res, err
		}
		if _, err := reporting.WriteStudioReportContext(ctx, flags["--runs"], outDir); err != nil {
			code, limits := classifyWizardReportError(err)
			return pick(isContextCancelled(ctx, err), res, wizardExitResult(code, limits...)), pick(isContextCancelled(ctx, err), Err("cancelled"), (*ApiError)(nil))
		}
		res.Status = inferyard.MapExitCode(0)
		return res, s.wizardFinalizeSuccess("report", outDir)
	case "device-check":
		if q.ModelName != "" {
			if p, err := s.resourcePath(q.ModelName, false); err != nil {
				return res, err
			} else {
				flags["--model"] = []string{p}
			}
		}
		opts := platforms.InspectDeviceOptions{NoModelsRoots: flags["--no-models-roots"] != nil, ModelsRoots: flags["--models-root"], DiskPath: flag1("--disk-path"), ModelPath: flag1("--model"), OutDir: flag1("--out")}
		if !opts.NoModelsRoots && len(opts.ModelsRoots) == 0 && opts.ModelPath == "" {
			if models := s.modelsRoot(s.userSettings()); models == nil {
				return res, Conflict("settings_incomplete")
			} else {
				opts.ModelsRoots = []string{*models}
			}
		}
		if err := prepOut("device-check", opts.OutDir); err != nil {
			return res, err
		}
		execRes, err := inspectDevice(ctx, opts)
		if isContextCancelled(ctx, err) || execRes == nil || (err != nil && execRes.ExitCode == 0) {
			return res, Err(pickStr(isContextCancelled(ctx, err), "cancelled", "internal_error"))
		}
		if res.Status, res.ExitCode = inferyard.MapExitCode(execRes.ExitCode), execRes.ExitCode; execRes.ExitCode != 0 {
			res.Limitations = filterFixedReasons(execRes.Limitations)
			return res, nil
		}
		return res, s.wizardFinalizeSuccess("device-check", "")
	case "init":
		return runTracked("init", flag1("--out"), func(c context.Context) (map[string]any, error) {
			return initWorkspace(c, provisioning.InitWorkspaceOptions{OutDir: flag1("--out")})
		})
	case "model acquire", "engine acquire":
		var timeout time.Duration
		if raw := strings.TrimSpace(flag1("--timeout-seconds")); raw != "" {
			if secs, err := strconv.ParseFloat(raw, 64); err != nil || math.IsNaN(secs) || math.IsInf(secs, 0) || secs <= 0 {
				return badInput()
			} else {
				timeout = time.Duration(secs * float64(time.Second))
			}
		}
		outDir := flag1("--out")
		return runTracked(args[0], outDir, func(c context.Context) (map[string]any, error) {
			if key == "model acquire" {
				return acquireModel(c, provisioning.ModelAcquireOptions{Source: flag1("--source"), OutDir: outDir, TokenEnv: flag1("--token-env"), Timeout: timeout, ProxyOrigin: s.downloadProxy(), HFEndpoint: s.hfEndpointOverride(), RequirePinned: true})
			}
			return acquireEngine(c, provisioning.EngineAcquireOptions{Source: flag1("--source"), OutDir: outDir, Timeout: timeout, ProxyOrigin: s.downloadProxy()})
		})
	case "config create":
		if q.EngineName != "" {
			if args, e = s.candidateEngineArgs(args, q.EngineName, runtime.GOOS); e != nil {
				return res, e
			}
		}
		for _, def := range [][2]string{{"--preflight", q.PreflightPath}, {"--results", pickStr(flag1("--results") == "", str(s.resultsRoot(s.userSettings())), "")}, {"--reasoning-mode", pickStr(flag1("--reasoning-mode") == "", s.ReasoningMode(), "")}} {
			if def[1] != "" {
				args = resourceArg(args, def[0], def[1])
			}
		}
		opts := preparation.CreateCandidateOptions{}
		targets := map[string]*string{"--workspace": &opts.Workspace, "--bundle": &opts.Bundle, "--engine": &opts.Engine, "--runtime-receipt": &opts.RuntimeReceipt, "--preflight": &opts.Preflight, "--results": &opts.Results, "--out": &opts.Out, "--model-source": &opts.ModelSourceRecord, "--model-repo": &opts.ModelRepo, "--model-revision": &opts.ModelRevision, "--reasoning-mode": &opts.ReasoningMode}
		for i := 2; i < len(args); i += 2 {
			if i+1 >= len(args) || (args[i] != "--port" && targets[args[i]] == nil) {
				return badInput()
			} else if args[i] == "--port" {
				if p, err := strconv.Atoi(args[i+1]); err != nil {
					return badInput()
				} else {
					opts.Port = &p
				}
			} else {
				*targets[args[i]] = args[i+1]
			}
		}
		return runTracked("config", opts.Out, func(c context.Context) (map[string]any, error) { return createCandidate(c, opts) })
	case "config bind":
		if pid, err := strconv.Atoi(flag1("--pid")); err != nil {
			return badInput()
		} else {
			return runTracked("config", flag1("--out"), func(c context.Context) (map[string]any, error) {
				return bindService(c, preparation.BindServiceOptions{CandidatePath: flag1("--candidate"), Endpoint: flag1("--endpoint"), OutDir: flag1("--out"), PID: pid})
			})
		}
	}
	return res, Err("invalid_request")
}
func canInitWorkspaceDir(out string) bool {
	if info, err := os.Lstat(out); os.IsNotExist(err) {
		return true
	} else if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false
	}
	entries, err := os.ReadDir(out)
	return err == nil && !slices.ContainsFunc(entries, func(e os.DirEntry) bool {
		return !slices.Contains([]string{"models", "engines", "results", "reports"}, e.Name()) || e.Type()&os.ModeSymlink != 0 || !e.IsDir()
	})
}
