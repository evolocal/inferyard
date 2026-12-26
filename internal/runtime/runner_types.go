package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"runtime/debug"
	"sync"

	"inferyard/internal/adapters"
	"inferyard/internal/analysis"
	"inferyard/internal/config"
	"inferyard/internal/embedded"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
	"inferyard/internal/store"
)

type M = map[string]any

const hostLockDirEnv = "INFERYARD_HOST_LOCK_DIR"

var (
	backendLabels = [][2]string{
		{"cuda", "GPU · CUDA"}, {"rocm", "GPU · HIP"}, {"hip", "GPU · HIP"}, {"vulkan", "GPU · Vulkan"},
		{"sycl", "GPU · SYCL"}, {"metal", "GPU · Metal"}, {"gpu", "GPU"}, {"cpu", "CPU"},
	}
	validBatchStates = map[string]bool{
		"finished": true, "resumed_subset": true, "awaiting_handoff": true, "resume_required": true,
		"duration_requires_new_window": true, "budget_exhausted": true, "capacity_scan_stopped": true,
		"comparison_history_stopped": true, "interrupted": true, "blocked": true, "error": true,
	}
	requiredHandoffFlags = []string{"--workload", "--endpoint-url", "--server-pid", "--handoff-note"}
	runtimeToolVersion   = embedded.ToolVersion()
	defaultToolSourceID  = sync.OnceValue(func() string {
		h := sha256.New()
		if info, ok := debug.ReadBuildInfo(); ok && info != nil {
			_, _ = h.Write([]byte(info.Main.Path + "\x00" + info.Main.Version))
			for _, s := range info.Settings {
				if s.Key == "vcs.revision" || s.Key == "vcs.time" || s.Key == "vcs.modified" {
					_, _ = h.Write([]byte("\x00" + s.Key + "=" + s.Value))
				}
			}
		} else {
			_, _ = h.Write([]byte("inferyard-go-runtime"))
		}
		return hex.EncodeToString(h.Sum(nil))
	})
)

type (
	AdapterFactoryFunc func(cfg M, opts adapters.Options) (adapters.Adapter, error)
	SamplerFactoryFunc func(sink platforms.TrialSamplerSink, cfg M, startEnv M, batch bool) platforms.LiveSampler
	PreflightFunc      func(ctx context.Context, cfg M, opts PreflightOptions) (PreflightResult, error)
	GuardFunc          func(ctx context.Context, cfg M, files []config.FileIdentity) error
	EnvironmentFunc    func(ctx context.Context) (M, error)
	ScorerFunc         func(caseDoc M, answer string, policy M) (M, error)
	requestGuardFunc   func(ctx context.Context, cfg M, files []config.FileIdentity, checkService bool) error
)

type RunResult struct {
	ExitCode                     int
	Status, Completeness, Stderr string
	RunID, EvidenceDir           *string
	Limitations                  []string
	Details                      M
}

type SingleRunOptions struct {
	ConfigPath, OutputRoot, Kind, RecoveryToken, RecoveryNote, RerunFrom string
	EndpointURL, APIKeyEnv, ServiceBinding, HandoffNote                  string
	LockPath, StatePath, EngineLogPath, SourceIdentity                   string
	Loaded                                                               *config.LoadedConfig
	ServerPID                                                            *int
	Diagnostic, RecoveryConfirm, SecurityOverride                        bool
	LiveEvents                                                           *evidence.LiveEventEmitter
	WorkspaceDB                                                          *store.WorkspaceDB
	AdapterFactory                                                       AdapterFactoryFunc
	SamplerFactory                                                       SamplerFactoryFunc
	PreflightFn                                                          PreflightFunc
	GuardFn                                                              GuardFunc
	EnvironmentFn                                                        EnvironmentFunc
	ScorerFn                                                             ScorerFunc
	ProcessStartTicksFn                                                  func(pid int) (int64, error)
}

type BatchRunOptions struct {
	PlanDir, OutputRoot, ResumeFrom, Workload, EndpointURL, APIKeyEnv string
	ServiceBinding, HandoffNote, RecoveryToken, RecoveryNote          string
	LockPath, StatePath, EngineLogPath, SourceIdentity                string
	ServerPID                                                         *int
	Diagnostic, RecoveryConfirm                                       bool
	LiveEvents                                                        *evidence.LiveEventEmitter
	WorkspaceDB                                                       *store.WorkspaceDB
	AdapterFactory                                                    AdapterFactoryFunc
	SamplerFactory                                                    SamplerFactoryFunc
	PreflightFn                                                       PreflightFunc
	GuardFn                                                           GuardFunc
	EnvironmentFn                                                     EnvironmentFunc
	ScorerFn                                                          ScorerFunc
	ProcessStartTicksFn                                               func(pid int) (int64, error)
	Stderr                                                            io.Writer
}

type BatchState struct {
	Root, BatchFile, FrozenDir, RunsDir, PlanSHA256, SourceID, ResumeFrom string
	FrozenPlan                                                            *config.FrozenPlan
	Metadata, Plan                                                        M
	Workloads                                                             map[string]*config.LoadedConfig
	Diagnostic                                                            bool
}

type BatchOpenOptions struct {
	PlanDir, OutputRoot, ResumeFrom, SourceIdentity string
	Diagnostic                                      bool
}

type PlanHistory struct {
	Root           string
	Runs           []*analysis.BatchRun
	Diagnostics    []M
	ComparisonStop M
}

type HandoffOptions struct {
	Resume                                                                       bool
	FromRun, WorkloadID, EndpointURL, APIKeyEnv, ServiceBindingPath, HandoffNote string
	ServerPID                                                                    *int
	Workloads                                                                    map[string]*config.LoadedConfig
}

type NextTrialDecision struct {
	ExitCode                                int
	State, WorkloadID                       string
	Trial, ComparisonStop, NextTrialPayload M
	SelectedTrials                          []M
	SameWorkload, FreshProcess              bool
	PreviousRun, InterruptedRun             *analysis.BatchRun
	ResumeCaseIDs                           []string
	RemainingBudgetSeconds                  float64
}

type batchOutcome struct {
	code                            int
	root, state, stderr             string
	plan, nextTrial, comparisonStop M
	runs                            []*analysis.BatchRun
}

type serviceBindOptions struct {
	endpointURL, apiKeyEnv, serviceBindingPath string
	serverPID                                  *int
	processStartTicks                          func(pid int) (int64, error)
}

type trialOutcome struct {
	code                 int
	runID, path, reason  string
	summary, observation M
	trial                *analysis.TrialData
}
