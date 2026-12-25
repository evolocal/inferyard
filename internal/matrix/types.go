package matrix

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"inferyard/internal/embedded"
	"inferyard/internal/evidence"
	"inferyard/internal/redaction"
	"inferyard/internal/store"
)

// DefaultVersion matches studio/VERSION (or embedded.VersionOverride at link time).
var DefaultVersion = embedded.ToolVersion()

const (
	SchemaVersion   = evidence.SchemaVersion
	MaxReportTrials = 100
	NodeStateDir    = ".node-state"
	OutputLockFile  = ".matrix.lock"
	MatrixLogFile   = "matrix.log"
	StartedMarker   = "[matrix] started"
	StartTokenEnv   = "INFERYARD_MATRIX_START_TOKEN"
	GiB             = int64(1024 * 1024 * 1024)

	ExitComplete    = 0
	ExitBlocked     = 2
	ExitPartial     = 3
	ExitError       = 4
	ExitInterrupted = 130
)

var (
	privateEntries   = map[string]bool{NodeStateDir: true, OutputLockFile: true, MatrixLogFile: true}
	blockingReasons  = map[string]bool{"host_lock_unavailable": true}
	terminalStatuses = map[string]bool{"done": true, "failed": true, "smoke_blocked": true}
)

// MatrixBlockedError represents a structured admission, lock, or plan-integrity block (exit 2).
type MatrixBlockedError struct{ Reason string }

func (e *MatrixBlockedError) Error() string {
	if e == nil {
		return ""
	}
	return e.Reason
}

// IsBlocked reports whether err wraps *MatrixBlockedError and returns its reason.
func IsBlocked(err error) (string, bool) {
	var target *MatrixBlockedError
	if errors.As(err, &target) && target != nil {
		return target.Reason, true
	}
	return "", false
}

type EngineSpec struct{ Name, Path, Family string }
type ModelSpec struct{ Name, Path string }
type VariantSpec struct {
	Label string
	Args  []string
}
type PreflightPolicy struct {
	MinAvailableRAMGiB *float64
	MinFreeVRAMGiB     *float64
	ForbidProcesses    []string
}

// Trial is one ordered, uniquely named trial expanded from a matrix plan.
type Trial struct {
	TrialID, Group, Variant string
	Engine                  EngineSpec
	Model                   ModelSpec
	ContextSize             int
	ExtraArgs               []string
	GPULayers               *int
	MinSpeedTPS             *float64
	AgentID                 string
	ScenarioID              string
	Repeats                 int
	Preflight               PreflightPolicy
}

// PairKey returns the smoke gate identity: one engine binary with one model file.
func (t Trial) PairKey() string { return t.Engine.Path + "\n" + t.Model.Path }

// TrialTuningEvidence holds structured per-trial tuning signals.
type TrialTuningEvidence struct {
	EngineFamily               string
	Lossy                      *bool
	LossyReasons               []string
	StartupParamsStatus        *string
	StartupParamsMismatchCount *int64
	NoiseStatus                *string
	NoiseReasons               []string
	CaseQualities              map[string]string
}

// TrialOutcome captures the terminal result of one smoke or formal trial execution.
type TrialOutcome struct {
	State, Reason, RunPath string
	Metrics                map[string]any
	Tuning                 *TrialTuningEvidence
}

// ReportExporter exports verified runs to outDir and returns the studio.json path.
type ReportExporter func(ctx context.Context, runPaths []string, outDir string) (string, error)

// MatrixDeps holds dependencies for RunMatrix.
// Production runs pass Executor; tests may pass RunTrial directly without a supervisor.
type MatrixDeps struct {
	Executor       *NodeTrialExecutor
	RunTrial       func(ctx context.Context, jobDir string, params map[string]any) (TrialOutcome, error)
	ExportReport   ReportExporter
	Probes         *Probes
	SettleDuration *time.Duration
	Version        string
	Stderr         io.Writer
	Now            func() time.Time
	Store          *store.WorkspaceDB
}

func (d MatrixDeps) runTrial(ctx context.Context, jobDir string, params map[string]any) (TrialOutcome, error) {
	if d.RunTrial != nil {
		return d.RunTrial(ctx, jobDir, params)
	}
	return d.Executor.RunTrial(ctx, jobDir, params)
}

// ExecuteOptions configures ExecuteMatrixRun.
type ExecuteOptions struct {
	PlanPath, OutDir, Version, HostLockPath, HostStatePath, PublishReportsRoot string
	Stderr                                                                     io.Writer
	PruneRaw                                                                   bool
	Deps                                                                       *MatrixDeps
}

// CommandEnvelope mirrors InferYard's structured CLI CommandResult for `matrix run`.
type CommandEnvelope struct {
	Command, Status, Completeness string
	EvidenceDir                   *string
	Limitations                   []string
	Details                       map[string]any
}

// RunMatrixWorker executes the hidden `_internal matrix-run` self-exec worker entrypoint.
func RunMatrixWorker(ctx context.Context, args []string, version string, stdout, stderr io.Writer) int {
	if ctx == nil {
		ctx = context.Background()
	}
	emit := func(code int, env CommandEnvelope) int {
		lims := env.Limitations
		if lims == nil {
			lims = []string{}
		}
		var det any
		if len(env.Details) > 0 {
			det = env.Details
		}
		enc := json.NewEncoder(stdout)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(struct {
			Command      string   `json:"command"`
			Status       string   `json:"status"`
			Completeness string   `json:"completeness"`
			RunID        *string  `json:"run_id"`
			EvidenceDir  *string  `json:"evidence_dir"`
			Limitations  []string `json:"limitations"`
			Details      any      `json:"details"`
		}{env.Command, env.Status, env.Completeness, nil, env.EvidenceDir, lims, det}); err != nil {
			_, _ = fmt.Fprintf(stderr, "encode result: %v\n", err)
			return ExitError
		}
		return code
	}
	argErr := func(reason string) int {
		clean := strings.TrimSpace(reason)
		if clean == "" {
			clean = "invalid arguments"
		}
		_, _ = fmt.Fprintf(stderr, "invalid arguments: %s\n", clean)
		return emit(ExitBlocked, CommandEnvelope{
			Command: "matrix run", Status: "blocked", Completeness: "incomplete",
			Limitations: []string{"invalid_input"}, Details: map[string]any{"reason": clean},
		})
	}
	ioErr := func() int {
		_, _ = fmt.Fprintln(stderr, "local input/output error; check file accessibility")
		return emit(ExitError, CommandEnvelope{
			Command: "matrix run", Status: "error", Completeness: "incomplete", Limitations: []string{"io_error"},
		})
	}

	fs := flag.NewFlagSet("_internal matrix-run", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	planFlag := fs.String("plan", "", "path to matrix_plan JSON file (required)")
	outFlag := fs.String("out", "", "matrix output directory (required)")
	pruneRawFlag := fs.Bool("prune-raw", false, "prune raw artifacts after complete run")
	jsonFlag := fs.Bool("json", false, "emit JSON result")
	if err := fs.Parse(args); err != nil {
		return argErr(err.Error())
	}
	if fs.NArg() > 0 {
		return argErr("unexpected positional arguments")
	}
	setFlags := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { setFlags[f.Name] = true })
	if setFlags["json"] && !*jsonFlag {
		return argErr("--json does not accept false")
	}
	if setFlags["prune-raw"] && !*pruneRawFlag {
		return argErr("--prune-raw does not accept false")
	}
	if !setFlags["plan"] || *planFlag == "" {
		return argErr("--plan is required")
	}
	if !setFlags["out"] || *outFlag == "" {
		return argErr("--out is required")
	}
	planPath, err := evidence.ResolvePath(*planFlag)
	if err != nil {
		return ioErr()
	}
	outDir, err := evidence.ResolvePath(*outFlag)
	if err != nil {
		return ioErr()
	}

	exitCode, env, err := ExecuteMatrixRun(ctx, ExecuteOptions{
		PlanPath: planPath, OutDir: outDir,
		Version: strings.TrimPrefix(strings.TrimSpace(version), "v"),
		Stderr:  stderr, PruneRaw: *pruneRawFlag,
	})
	if err == nil {
		return emit(exitCode, env)
	}
	var uf *evidence.UnsupportedFormatError
	var ce *evidence.ContractError
	var pe *evidence.PreflightError
	var ee *evidence.EvidenceError
	switch {
	case errors.As(err, &uf):
		_, _ = fmt.Fprintln(stderr, "unsupported_format; use the original project for historical data")
		return emit(ExitBlocked, CommandEnvelope{
			Command: "matrix run", Status: "blocked", Completeness: "incomplete", Limitations: []string{"unsupported_format"},
			Details: map[string]any{"artifact": uf.Artifact, "saved_version": uf.SavedVersion},
		})
	case errors.As(err, &ce):
		reason := redaction.RedactSensitiveText(strings.TrimSpace(ce.Reason))
		if reason == "" {
			reason = "invalid_input"
		}
		_, _ = fmt.Fprintln(stderr, redaction.RedactSensitiveText(ce.Error()))
		return emit(ExitBlocked, CommandEnvelope{
			Command: "matrix run", Status: "blocked", Completeness: "incomplete", Limitations: []string{"invalid_input"},
			Details: map[string]any{"field": ce.Field, "reason": reason},
		})
	case errors.As(err, &pe):
		code := strings.TrimSpace(pe.Code)
		if code == "" {
			code = "preflight_blocked"
		}
		_, _ = fmt.Fprintln(stderr, "preflight blocked; verify configuration, identity and service readiness")
		return emit(ExitBlocked, CommandEnvelope{Command: "matrix run", Status: "blocked", Completeness: "incomplete", Limitations: []string{code}})
	case errors.As(err, &ee):
		code := strings.TrimSpace(ee.Code)
		if code == "" {
			code = "evidence_error"
		}
		_, _ = fmt.Fprintln(stderr, "evidence integrity or storage error")
		return emit(ExitError, CommandEnvelope{Command: "matrix run", Status: "error", Completeness: "incomplete", Limitations: []string{code}})
	case errors.Is(err, context.Canceled):
		_, _ = fmt.Fprintln(stderr, "cancelled")
		return emit(ExitInterrupted, CommandEnvelope{Command: "matrix run", Status: "interrupted", Completeness: "incomplete", Limitations: []string{"cancelled"}})
	case isIOError(err):
		return ioErr()
	default:
		detail := redaction.RedactSensitiveText(strings.TrimSpace(err.Error()))
		_, _ = fmt.Fprintf(stderr, "internal tool error: %s\n", detail)
		return emit(ExitError, CommandEnvelope{
			Command: "matrix run", Status: "error", Completeness: "incomplete",
			Limitations: []string{"tool_internal_error"}, Details: map[string]any{"detail": detail},
		})
	}
}
