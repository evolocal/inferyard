package tuning

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"inferyard/internal/engine"
)

const maxAdaptiveTuneArms = 64

// ExternalTuneArm describes one candidate CLI tuning arm produced by an
// external auto-tune strategy.
type ExternalTuneArm struct {
	Plan AutoTunePlanArm
	Args map[string]any
}

// ExternalTuneObservation captures the measured outcome of one baseline or
// candidate arm for iterative / adaptive external strategies.
type ExternalTuneObservation struct {
	ArmName       string         `json:"arm_name"`
	Args          map[string]any `json:"args,omitempty"`
	ThroughputTPS float64        `json:"throughput_tps"`
	PeakMemBytes  int64          `json:"peak_mem_bytes"`
	AnswerClass   string         `json:"answer_class,omitempty"`
	Error         string         `json:"error,omitempty"`
}

// ExternalTuneStrategy is the public contract implemented by external / plugin
// CLI auto-tune strategies.
type ExternalTuneStrategy interface {
	SourceID() string
	Engines() []string
	Plan(ctx context.Context, req CLITuneRequest) (AutoTunePlan, []ExternalTuneArm, error)
	SanitizeOverlay(ov AutoTuneOverlay) (AutoTuneOverlay, error)
}

// AdaptiveTuneStrategy is an optional iterative tuner interface for Bayesian or
// adaptive search strategies that propose the next candidate arm from prior
// observations.
type AdaptiveTuneStrategy interface {
	ExternalTuneStrategy
	SuggestNextArm(ctx context.Context, req CLITuneRequest, history []ExternalTuneObservation) (*ExternalTuneArm, bool, error)
}

type externalTuneTable struct {
	byFamily map[string]cliTuneStrategy
	families []string
}

var externalTuneStrategies atomic.Pointer[externalTuneTable]

// SetExternalTuneStrategies atomically replaces the registered external CLI
// auto-tune strategies table. Passing nil or an empty slice clears all external
// strategies.
//
// Each strategy must declare a non-empty SourceID and at least one valid
// canonical engine ID. Built-in CLI auto-tune strategies cannot be overridden:
// any engine already present in the built-in table is rejected with an error.
// Duplicate external registrations for the same canonical engine ID are also
// rejected while keeping the first valid registration.
func SetExternalTuneStrategies(strategies []ExternalTuneStrategy) []error {
	if len(strategies) == 0 {
		externalTuneStrategies.Store(nil)
		return nil
	}

	byFamily := make(map[string]cliTuneStrategy)
	var errs []error

	for _, strat := range strategies {
		if strat == nil {
			errs = append(errs, errors.New("tuning: external strategy is nil"))
			continue
		}
		sourceID := strings.TrimSpace(strat.SourceID())
		if sourceID == "" {
			errs = append(errs, errors.New("tuning: external strategy requires non-empty SourceID"))
			continue
		}
		rawEngines := strat.Engines()
		if len(rawEngines) == 0 {
			errs = append(errs, fmt.Errorf("tuning: external strategy %q must declare at least one engine", sourceID))
			continue
		}

		for _, rawEng := range rawEngines {
			fam := engine.CanonicalID(rawEng)
			if _, builtin := cliTuneStrategies[fam]; builtin {
				errs = append(errs, fmt.Errorf("tuning: external strategy %q cannot override built-in strategy for engine %q", sourceID, fam))
				continue
			}
			if !engine.IsValidCanonicalID(fam) {
				errs = append(errs, fmt.Errorf("tuning: external strategy %q declares invalid engine ID %q", sourceID, rawEng))
				continue
			}
			if _, dup := byFamily[fam]; dup {
				errs = append(errs, fmt.Errorf("tuning: duplicate external strategy for engine %q (source %q)", fam, sourceID))
				continue
			}
			byFamily[fam] = &externalTuneAdapter{
				family:   fam,
				sourceID: sourceID,
				strategy: strat,
			}
		}
	}

	if len(byFamily) == 0 {
		externalTuneStrategies.Store(nil)
		return errs
	}

	families := slices.Sorted(maps.Keys(byFamily))
	externalTuneStrategies.Store(&externalTuneTable{
		byFamily: byFamily,
		families: families,
	})
	return errs
}

// AutoTuneSpecFor returns the AutoTuneSpec for family from either the built-in
// engine driver or a registered external CLI tune strategy (built-in wins).
func AutoTuneSpecFor(family string) (engine.AutoTuneSpec, bool) {
	fam := engine.CanonicalID(family)
	if spec, ok := engine.AutoTuneSpecOf(fam); ok && spec.Supported {
		return spec, true
	}
	if tbl := externalTuneStrategies.Load(); tbl != nil {
		if strat, ok := tbl.byFamily[fam]; ok {
			return engine.AutoTuneSpec{
				Supported:         true,
				SourceID:          strat.SourceID(),
				DefaultPresetName: fam + "-tuned",
			}, true
		}
	}
	return engine.AutoTuneSpec{}, false
}

// ExternalTuneStrategyFamilies returns a sorted copy of canonical engine IDs
// currently registered in the external CLI auto-tune table.
func ExternalTuneStrategyFamilies() []string {
	tbl := externalTuneStrategies.Load()
	if tbl == nil || len(tbl.families) == 0 {
		return nil
	}
	return slices.Clone(tbl.families)
}

func lookupExternalTuneStrategy(family string) (cliTuneStrategy, bool) {
	tbl := externalTuneStrategies.Load()
	if tbl == nil {
		return nil, false
	}
	strat, ok := tbl.byFamily[family]
	return strat, ok
}

type externalTuneAdapter struct {
	family   string
	sourceID string
	strategy ExternalTuneStrategy
}

func (a *externalTuneAdapter) SourceID() string {
	return a.sourceID
}

func (a *externalTuneAdapter) Plan(ctx context.Context, req CLITuneRequest) (AutoTunePlan, []cliPlannedArm, error) {
	plan, extArms, err := a.strategy.Plan(ctx, req)
	if err != nil {
		return AutoTunePlan{}, nil, err
	}
	planned := make([]cliPlannedArm, 0, len(extArms))
	for i, arm := range extArms {
		planned = append(planned, externalArmToPlanned(arm, i+1))
	}
	if len(plan.Try) == 0 && len(planned) > 0 {
		plan.Try = extractPlanArms(planned)
	}
	return plan, planned, nil
}

func (a *externalTuneAdapter) SanitizeOverlay(ov AutoTuneOverlay) (AutoTuneOverlay, error) {
	return a.strategy.SanitizeOverlay(ov)
}

func (a *externalTuneAdapter) DefaultProbe(ctx context.Context, req CLITuneRequest, _ string, armArgs map[string]any, pairs int) (CLITuneProbeResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return CLITuneProbeResult{}, ctx.Err()
	}

	fam := cmp.Or(engine.CanonicalID(req.Family), a.family)
	famSlug := strings.ReplaceAll(fam, "-", "_")
	label := cmp.Or(engine.DisplayName(fam), fam)

	exe := strings.TrimSpace(req.Executable)
	if exe == "" || !isUsableExecutable(exe) {
		return CLITuneProbeResult{}, fmt.Errorf("%s_executable_not_found", famSlug)
	}
	modelPath := strings.TrimSpace(req.ModelPath)
	if modelPath == "" {
		return CLITuneProbeResult{}, fmt.Errorf("%s_model_path_required", famSlug)
	}

	port, err := allocateLoopbackPort()
	if err != nil {
		return CLITuneProbeResult{}, fmt.Errorf("allocate %s probe port: %w", label, err)
	}
	ctxSize := req.ContextSize
	if ctxSize <= 0 {
		ctxSize = cliDefaultContextSize
	}
	served := cmp.Or(strings.TrimSpace(req.ServedModel), filepath.Base(modelPath))
	sys := cmp.Or(strings.TrimSpace(req.System), defaultHostSystem())
	backend := strings.ToLower(strings.TrimSpace(req.Backend))
	if backend == "" {
		backend = inferDefaultBackend(fam, sys)
	}

	drv, ok := engine.Lookup(fam)
	if !ok {
		return CLITuneProbeResult{}, fmt.Errorf("%s_driver_not_registered", famSlug)
	}
	builder, ok := engine.As[engine.LaunchArgBuilder](drv)
	if !ok {
		return CLITuneProbeResult{}, fmt.Errorf("%s_launch_builder_unavailable", famSlug)
	}

	baseLaunchArgs, err := builder.BuildLaunchArgs(engine.LaunchArgRequest{
		Executable:       exe,
		WorkingDirectory: req.WorkingDir,
		ModelPath:        modelPath,
		ServedModel:      served,
		ContextSize:      ctxSize,
		NetworkArgs:      []string{"--host", "127.0.0.1", "--port", strconv.Itoa(port)},
		System:           sys,
		Backend:          backend,
		Standalone:       false,
	})
	if err != nil {
		return CLITuneProbeResult{}, fmt.Errorf("build %s launch args: %w", label, err)
	}
	launchArgs := mergeCLIFlags(baseLaunchArgs, req.BaseExtraArgs, armArgs, nil, nil)

	bootTimeout := cliDefaultBootTimeout
	if req.Options.BootTimeoutSeconds > 0 {
		bootTimeout = time.Duration(req.Options.BootTimeoutSeconds) * time.Second
	}

	return runStandardServerProbe(ctx, cliServerProbeSpec{
		EngineLabel: label,
		Executable:  exe,
		WorkingDir:  req.WorkingDir,
		LaunchArgs:  launchArgs,
		Env:         buildStandardProbeEnv(drv, nil),
		Port:        port,
		ReadyPaths:  externalProbeReadyPaths(drv),
		BootTimeout: bootTimeout,
		ServedModel: served,
		Use:         req.Options.Use,
		ContextSize: ctxSize,
		Pairs:       pairs,
		Stream:      true,
		IncludeVRAM: backend == "cuda",
	})
}

func externalProbeReadyPaths(drv engine.Driver) []string {
	if drv == nil {
		return []string{"/health", "/v1/models"}
	}
	health := drv.Protocol().Health
	paths := []string{cmp.Or(strings.TrimSpace(health.Path), "/health")}
	if health.AllowModelsFallback && !slices.Contains(paths, "/v1/models") {
		paths = append(paths, "/v1/models")
	}
	return paths
}

func asAdaptiveTuneStrategy(strat cliTuneStrategy) (AdaptiveTuneStrategy, bool) {
	adapter, ok := strat.(*externalTuneAdapter)
	if !ok || adapter == nil {
		return nil, false
	}
	adaptive, ok := adapter.strategy.(AdaptiveTuneStrategy)
	return adaptive, ok
}

func externalArmToPlanned(arm ExternalTuneArm, fallbackIdx int) cliPlannedArm {
	planArm := arm.Plan
	if strings.TrimSpace(planArm.Name) == "" {
		planArm.Name = fmt.Sprintf("arm_%d", fallbackIdx)
	}
	return cliPlannedArm{
		Arm:  planArm,
		Args: maps.Clone(arm.Args),
	}
}

func buildExternalObservation(armName string, args map[string]any, answerClass string, res CLITuneProbeResult, errMsg string) ExternalTuneObservation {
	var peakBytes int64
	if isFinite(res.PeakMemoryMiB) && res.PeakMemoryMiB > 0 {
		peakBytes = int64(math.Round(res.PeakMemoryMiB * 1024 * 1024))
	}
	return ExternalTuneObservation{
		ArmName:       armName,
		Args:          maps.Clone(args),
		ThroughputTPS: res.DecodeTokS,
		PeakMemBytes:  peakBytes,
		AnswerClass:   answerClass,
		Error:         errMsg,
	}
}

func cloneExternalObservations(in []ExternalTuneObservation) []ExternalTuneObservation {
	if len(in) == 0 {
		return nil
	}
	out := make([]ExternalTuneObservation, len(in))
	for i, obs := range in {
		obs.Args = maps.Clone(obs.Args)
		out[i] = obs
	}
	return out
}
