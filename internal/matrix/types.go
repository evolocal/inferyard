package matrix

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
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
	// SchemaVersion is the active v3 schema version for matrix_plan and matrix_summary.
	SchemaVersion = evidence.SchemaVersion
	// MaxReportTrials is the upper bound matching studio_report's 1..100 trial limit.
	MaxReportTrials = 100
	// NodeStateDir holds the private service supervisor state inside a matrix output directory.
	NodeStateDir = ".node-state"
	// OutputLockFile is the exclusive OS lock file placed inside a matrix output directory.
	OutputLockFile = ".matrix.lock"
	// MatrixLogFile is the combined stdout/stderr log file written by detached MCP starts.
	MatrixLogFile = "matrix.log"
	// StartedMarker is printed to stderr as soon as `matrix run` acquires the output lock.
	StartedMarker = "[matrix] started"
	// StartTokenEnv passes the handshake correlation token from MCP `matrix_start` to `matrix run`.
	StartTokenEnv = "INFERYARD_MATRIX_START_TOKEN"
	// GiB is 1024^3 bytes.
	GiB = int64(1024 * 1024 * 1024)

	// Exit codes matching cli/src/inferyard/matrix/runner.py and entrypoint.py.
	ExitComplete    = 0
	ExitBlocked     = 2
	ExitPartial     = 3
	ExitError       = 4
	ExitInterrupted = 130
)

var (
	privateEntries = map[string]bool{
		NodeStateDir:   true,
		OutputLockFile: true,
		MatrixLogFile:  true,
	}
	blockingReasons = map[string]bool{
		"host_lock_unavailable": true,
	}
	terminalStatuses = map[string]bool{
		"done":          true,
		"failed":        true,
		"smoke_blocked": true,
	}
)

// MatrixBlockedError represents a structured admission, lock, or plan-integrity block (exit 2).
type MatrixBlockedError struct {
	Reason string
}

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

// EngineSpec identifies one engine entry in a matrix plan group.
type EngineSpec struct {
	Name   string
	Path   string
	Family string
}

// ModelSpec identifies one model entry in a matrix plan group.
type ModelSpec struct {
	Name string
	Path string
}

// VariantSpec identifies one extra-args variant in a matrix plan group.
type VariantSpec struct {
	Label string
	Args  []string
}

// PreflightPolicy configures host admission thresholds evaluated before every trial.
type PreflightPolicy struct {
	MinAvailableRAMGiB *float64
	MinFreeVRAMGiB     *float64
	ForbidProcesses    []string
}

// Trial is one ordered, uniquely named trial expanded from a matrix plan.
type Trial struct {
	TrialID     string
	Group       string
	Engine      EngineSpec
	Model       ModelSpec
	ContextSize int
	Variant     string
	ExtraArgs   []string
	GPULayers   *int
	MinSpeedTPS *float64
	Preflight   PreflightPolicy
}

// PairKey returns the smoke gate identity: one engine binary with one model file.
func (t Trial) PairKey() string {
	return t.Engine.Path + "\n" + t.Model.Path
}

// TrialTuningEvidence holds structured per-trial tuning signals collected from
// sealed run evidence and the trial's Studio report.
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
	State   string
	Reason  string
	RunPath string
	Metrics map[string]any
	Tuning  *TrialTuningEvidence
}

// TrialExecutor runs a single smoke or formal trial in jobDir with params.
type TrialExecutor interface {
	RunTrial(ctx context.Context, jobDir string, params map[string]any) (TrialOutcome, error)
}

// TrialFunc adapts a function to the TrialExecutor interface.
type TrialFunc func(ctx context.Context, jobDir string, params map[string]any) (TrialOutcome, error)

// RunTrial executes f.
func (f TrialFunc) RunTrial(ctx context.Context, jobDir string, params map[string]any) (TrialOutcome, error) {
	return f(ctx, jobDir, params)
}

// ReportExporter exports verified runs to outDir and returns the studio.json path.
type ReportExporter func(ctx context.Context, runPaths []string, outDir string) (string, error)

// MatrixDeps holds injectable dependencies for RunMatrix.
type MatrixDeps struct {
	Executor       TrialExecutor
	ExportReport   ReportExporter
	Probes         *Probes
	SettleDuration *time.Duration
	Version        string
	Stderr         io.Writer
	Now            func() time.Time
	Store          *store.WorkspaceDB
}

// ExecuteOptions configures ExecuteMatrixRun (the application-level `matrix run` entrypoint).
type ExecuteOptions struct {
	PlanPath           string
	OutDir             string
	Version            string
	Stderr             io.Writer
	HostLockPath       string
	HostStatePath      string
	PublishReportsRoot string
	PruneRaw           bool
	Deps               *MatrixDeps
}

// CommandEnvelope mirrors InferYard's structured CLI CommandResult for `matrix run`.
type CommandEnvelope struct {
	Command      string
	Status       string
	Completeness string
	EvidenceDir  *string
	Limitations  []string
	Details      map[string]any
}

type workerResultEnvelope struct {
	Command      string   `json:"command"`
	Status       string   `json:"status"`
	Completeness string   `json:"completeness"`
	RunID        *string  `json:"run_id"`
	EvidenceDir  *string  `json:"evidence_dir"`
	Limitations  []string `json:"limitations"`
	Details      any      `json:"details"`
}

// RunMatrixWorker executes the hidden `_internal matrix-run` self-exec worker entrypoint
// using the exact flag, stderr start-marker, JSON stdout envelope, and exit-code contract
// of `inferyard matrix run`.
func RunMatrixWorker(ctx context.Context, args []string, version string, stdout, stderr io.Writer) int {
	if ctx == nil {
		ctx = context.Background()
	}
	planPath, outDir, pruneRaw, code, ok := parseMatrixWorkerFlags(args, stdout, stderr)
	if !ok {
		return code
	}
	ver := strings.TrimPrefix(strings.TrimSpace(version), "v")
	exitCode, env, err := ExecuteMatrixRun(ctx, ExecuteOptions{
		PlanPath: planPath,
		OutDir:   outDir,
		Version:  ver,
		Stderr:   stderr,
		PruneRaw: pruneRaw,
	})
	if err != nil {
		return handleMatrixWorkerError(stdout, stderr, err)
	}
	return writeMatrixWorkerEnvelope(stdout, stderr, exitCode, env)
}

func parseMatrixWorkerFlags(args []string, stdout, stderr io.Writer) (string, string, bool, int, bool) {
	fs := flag.NewFlagSet("_internal matrix-run", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	planFlag := fs.String("plan", "", "path to matrix_plan JSON file (required)")
	outFlag := fs.String("out", "", "matrix output directory (required)")
	pruneRawFlag := fs.Bool("prune-raw", false, "prune raw smoke/, trials/, and .node-state/ after a complete run")
	jsonFlag := fs.Bool("json", false, "emit JSON result")
	if err := fs.Parse(args); err != nil {
		return "", "", false, emitMatrixWorkerArgError(stdout, stderr, err.Error()), false
	}
	if fs.NArg() > 0 {
		return "", "", false, emitMatrixWorkerArgError(stdout, stderr, "unexpected positional arguments"), false
	}
	setFlags := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { setFlags[f.Name] = true })
	if setFlags["json"] && !*jsonFlag {
		return "", "", false, emitMatrixWorkerArgError(stdout, stderr, "--json does not accept false"), false
	}
	if setFlags["prune-raw"] && !*pruneRawFlag {
		return "", "", false, emitMatrixWorkerArgError(stdout, stderr, "--prune-raw does not accept false"), false
	}
	if !setFlags["plan"] || *planFlag == "" {
		return "", "", false, emitMatrixWorkerArgError(stdout, stderr, "--plan is required"), false
	}
	if !setFlags["out"] || *outFlag == "" {
		return "", "", false, emitMatrixWorkerArgError(stdout, stderr, "--out is required"), false
	}
	planPath, err := evidence.ResolvePath(*planFlag)
	if err != nil {
		return "", "", false, emitMatrixWorkerIOError(stdout, stderr), false
	}
	outDir, err := evidence.ResolvePath(*outFlag)
	if err != nil {
		return "", "", false, emitMatrixWorkerIOError(stdout, stderr), false
	}
	return planPath, outDir, *pruneRawFlag, ExitComplete, true
}

func writeMatrixWorkerEnvelope(stdout, stderr io.Writer, code int, env CommandEnvelope) int {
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
	if err := enc.Encode(workerResultEnvelope{
		Command:      env.Command,
		Status:       env.Status,
		Completeness: env.Completeness,
		EvidenceDir:  env.EvidenceDir,
		Limitations:  lims,
		Details:      det,
	}); err != nil {
		_, _ = fmt.Fprintf(stderr, "encode result: %v\n", err)
		return ExitError
	}
	return code
}

func emitMatrixWorkerArgError(stdout, stderr io.Writer, reason string) int {
	clean := strings.TrimSpace(reason)
	if clean == "" {
		clean = "invalid arguments"
	}
	_, _ = fmt.Fprintf(stderr, "invalid arguments: %s\n", clean)
	return writeMatrixWorkerEnvelope(stdout, stderr, ExitBlocked, CommandEnvelope{
		Command:      "matrix run",
		Status:       "blocked",
		Completeness: "incomplete",
		Limitations:  []string{"invalid_input"},
		Details:      map[string]any{"reason": clean},
	})
}

func emitMatrixWorkerIOError(stdout, stderr io.Writer) int {
	_, _ = fmt.Fprintln(stderr, "local input/output error; check file accessibility")
	return writeMatrixWorkerEnvelope(stdout, stderr, ExitError, CommandEnvelope{
		Command:      "matrix run",
		Status:       "error",
		Completeness: "incomplete",
		Limitations:  []string{"io_error"},
	})
}

func handleMatrixWorkerError(stdout, stderr io.Writer, err error) int {
	if code, env, msg, handled := classifyMatrixWorkerError(err); handled {
		_, _ = fmt.Fprintln(stderr, msg)
		return writeMatrixWorkerEnvelope(stdout, stderr, code, env)
	}
	if errors.Is(err, context.Canceled) {
		_, _ = fmt.Fprintln(stderr, "cancelled")
		return writeMatrixWorkerEnvelope(stdout, stderr, ExitInterrupted, CommandEnvelope{
			Command:      "matrix run",
			Status:       "interrupted",
			Completeness: "incomplete",
			Limitations:  []string{"cancelled"},
		})
	}
	if isMatrixWorkerIOError(err) {
		return emitMatrixWorkerIOError(stdout, stderr)
	}
	detail := redaction.RedactSensitiveText(strings.TrimSpace(err.Error()))
	_, _ = fmt.Fprintf(stderr, "internal tool error: %s\n", detail)
	return writeMatrixWorkerEnvelope(stdout, stderr, ExitError, CommandEnvelope{
		Command:      "matrix run",
		Status:       "error",
		Completeness: "incomplete",
		Limitations:  []string{"tool_internal_error"},
		Details:      map[string]any{"detail": detail},
	})
}

func classifyMatrixWorkerError(err error) (int, CommandEnvelope, string, bool) {
	var uf *evidence.UnsupportedFormatError
	if errors.As(err, &uf) {
		return ExitBlocked, CommandEnvelope{
			Command: "matrix run", Status: "blocked", Completeness: "incomplete",
			Limitations: []string{"unsupported_format"},
			Details:     map[string]any{"artifact": uf.Artifact, "saved_version": uf.SavedVersion},
		}, "unsupported_format; use the original project for historical data", true
	}
	var ce *evidence.ContractError
	if errors.As(err, &ce) {
		reason := redaction.RedactSensitiveText(strings.TrimSpace(ce.Reason))
		if reason == "" {
			reason = "invalid_input"
		}
		return ExitBlocked, CommandEnvelope{
			Command: "matrix run", Status: "blocked", Completeness: "incomplete",
			Limitations: []string{"invalid_input"},
			Details:     map[string]any{"field": ce.Field, "reason": reason},
		}, redaction.RedactSensitiveText(ce.Error()), true
	}
	var pe *evidence.PreflightError
	if errors.As(err, &pe) {
		code := strings.TrimSpace(pe.Code)
		if code == "" {
			code = "preflight_blocked"
		}
		return ExitBlocked, CommandEnvelope{
			Command: "matrix run", Status: "blocked", Completeness: "incomplete",
			Limitations: []string{code},
		}, "preflight blocked; verify configuration, identity and service readiness", true
	}
	var ee *evidence.EvidenceError
	if errors.As(err, &ee) {
		code := strings.TrimSpace(ee.Code)
		if code == "" {
			code = "evidence_error"
		}
		return ExitError, CommandEnvelope{
			Command: "matrix run", Status: "error", Completeness: "incomplete",
			Limitations: []string{code},
		}, "evidence integrity or storage error", true
	}
	return 0, CommandEnvelope{}, "", false
}

func isMatrixWorkerIOError(err error) bool {
	var pathErr *os.PathError
	var linkErr *os.LinkError
	var syscallErr *os.SyscallError
	return errors.As(err, &pathErr) || errors.As(err, &linkErr) || errors.As(err, &syscallErr) ||
		errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) || errors.Is(err, os.ErrExist)
}
