package tuning

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"inferyard/internal/config"
	"inferyard/internal/fileio"
	"inferyard/internal/redaction"
	"inferyard/internal/supervisor/proctree"
)

const strataTuneStatusPollInterval = 300 * time.Millisecond

// StrataCLICommand describes how to invoke Strata's built-in CLI (`strata.py` or binary fallback).
type StrataCLICommand struct {
	Executable string
	PrefixArgs []string
	TermDir    string
	WorkingDir string
	Components string
}

// StrataTuneOverlay holds sanitized, shareable tuning settings produced by Strata auto-tune.
type StrataTuneOverlay struct {
	Source           string            `json:"source,omitempty"`
	AnswerClass      string            `json:"answer_class,omitempty"`
	AnswerNotice     string            `json:"answer_notice,omitempty"`
	Mode             string            `json:"mode,omitempty"`
	Use              string            `json:"use,omitempty"`
	Goal             string            `json:"goal,omitempty"`
	GainPct          *float64          `json:"gain_pct,omitempty"`
	BaseDecodeTokS   *float64          `json:"base_decode_tok_s,omitempty"`
	ChosenDecodeTokS *float64          `json:"chosen_decode_tok_s,omitempty"`
	Pairs            int               `json:"pairs,omitempty"`
	FasterPairs      int               `json:"faster_pairs,omitempty"`
	Args             map[string]any    `json:"args,omitempty"`
	Env              map[string]string `json:"env,omitempty"`
	PerRequest       map[string]any    `json:"per_request,omitempty"`
}

// IsEmpty reports whether the overlay carries neither tuning settings nor provenance metadata.
func (o StrataTuneOverlay) IsEmpty() bool {
	return len(o.Args) == 0 && len(o.Env) == 0 && len(o.PerRequest) == 0 &&
		strings.TrimSpace(o.Source) == "" && strings.TrimSpace(o.AnswerClass) == ""
}

// HasChanges reports whether the overlay modifies any args, env, or per-request parameter.
func (o StrataTuneOverlay) HasChanges() bool {
	return len(o.Args) > 0 || len(o.Env) > 0 || len(o.PerRequest) > 0
}

// StrataTuneOptions configures native engine auto-tuning (`strata tune auto` / Splash auto-tune).
type StrataTuneOptions struct {
	Mode                  string  // quick | thorough
	Goal                  string  // speed | room | room:<MiB>
	LeaveRAM              int     // 0..50
	Use                   string  // chat | coding
	Concurrency           int     // 1..8
	AllowSmallDifferences bool
	AllowLossy            bool
	AllowNotRepeatable    bool
	Minutes               float64 // >0 passes --time / time budget
	NoQuietCheck          bool
	BootTimeoutSeconds    int    // >0 passes --boot-timeout
	WorkDir               string // optional work directory for status/presets/runs
}

// StrataTunePlanArm describes one planned tuning candidate arm.
type StrataTunePlanArm struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Knob        string `json:"knob,omitempty"`
	Value       any    `json:"value,omitempty"`
	AnswerClass string `json:"answer_class,omitempty"`
}

// StrataTunePlanSkipped describes one skipped tuning arm and why it was skipped.
type StrataTunePlanSkipped struct {
	Name   string `json:"name"`
	Reason string `json:"reason,omitempty"`
}

// StrataTunePlan captures the dry-run output of `strata tune auto --plan --output json`.
type StrataTunePlan struct {
	Supported         bool                    `json:"supported"`
	UnsupportedReason string                  `json:"unsupported_reason,omitempty"`
	ErrorCode         string                  `json:"error_code,omitempty"`
	Model             string                  `json:"model,omitempty"`
	Mode              string                  `json:"mode,omitempty"`
	Goal              string                  `json:"goal,omitempty"`
	Use               string                  `json:"use,omitempty"`
	EstimatedMinutes  *float64                `json:"estimated_minutes,omitempty"`
	Try               []StrataTunePlanArm     `json:"try,omitempty"`
	Skipped           []StrataTunePlanSkipped `json:"skipped,omitempty"`
	RawPlan           map[string]any          `json:"raw_plan,omitempty"`
}

// StrataTuneProgress holds a snapshot parsed from Strata's `--status-file`.
type StrataTuneProgress struct {
	Phase          string   `json:"phase,omitempty"`
	Step           int      `json:"step,omitempty"`
	TotalSteps     int      `json:"total_steps,omitempty"`
	ElapsedSeconds float64  `json:"elapsed_seconds,omitempty"`
	ETASeconds     float64  `json:"eta_seconds,omitempty"`
	CurrentArm     string   `json:"current_arm,omitempty"`
	Message        string   `json:"message,omitempty"`
	BestGainPct    *float64 `json:"best_gain_pct,omitempty"`
	BaseTokS       *float64 `json:"base_tok_s,omitempty"`
	BestTokS       *float64 `json:"best_tok_s,omitempty"`
}

// StrataTuneResult captures the outcome and sanitized overlay from `strata tune auto`.
type StrataTuneResult struct {
	Outcome          string            `json:"outcome"` // tuned | no_gain | unsupported | cancelled | failed
	Supported        bool              `json:"supported"`
	Message          string            `json:"message,omitempty"`
	ErrorCode        string            `json:"error_code,omitempty"`
	Overlay          StrataTuneOverlay `json:"overlay"`
	GainPct          *float64          `json:"gain_pct,omitempty"`
	BaseDecodeTokS   *float64          `json:"base_decode_tok_s,omitempty"`
	ChosenDecodeTokS *float64          `json:"chosen_decode_tok_s,omitempty"`
	Pairs            int               `json:"pairs,omitempty"`
	FasterPairs      int               `json:"faster_pairs,omitempty"`
	AnswerClass      string            `json:"answer_class,omitempty"`
	AnswerNotice     string            `json:"answer_notice,omitempty"`
	RawResult        map[string]any    `json:"raw_result,omitempty"`
}

// ResolveStrataCLICommand resolves `python <termDir>/strata.py` (or `bin/strata` fallback) for a Strata installation.
func ResolveStrataCLICommand(workingDir, pythonExe string) (StrataCLICommand, error) {
	root := strings.TrimSpace(workingDir)
	if root == "" || !fileio.IsDir(root) {
		return StrataCLICommand{}, errors.New("strata_working_directory_invalid")
	}
	py := strings.TrimSpace(pythonExe)
	var cands []string
	if v := config.VersionedTerminal(root); v != "" {
		cands = append(cands, v)
	}
	for _, cand := range []string{filepath.Join(root, "terminal"), root} {
		if fileio.IsDir(cand) && !slices.Contains(cands, cand) {
			cands = append(cands, cand)
		}
	}
	components := ""
	if compDir := filepath.Join(root, "components"); fileio.IsDir(compDir) {
		components = compDir
	}
	for _, termDir := range cands {
		strataPy := filepath.Join(termDir, "strata.py")
		if fileio.IsRegularFile(strataPy) && py != "" && isUsableExecutable(py) {
			return StrataCLICommand{
				Executable: py, PrefixArgs: []string{strataPy},
				TermDir: termDir, WorkingDir: root, Components: components,
			}, nil
		}
	}
	binNames := []string{"strata"}
	if runtime.GOOS == "windows" {
		binNames = []string{"strata.exe", "strata.cmd", "strata"}
	}
	for _, termDir := range cands {
		for _, name := range binNames {
			candBin := filepath.Join(termDir, "bin", name)
			if isUsableExecutable(candBin) {
				return StrataCLICommand{
					Executable: candBin, TermDir: termDir, WorkingDir: root, Components: components,
				}, nil
			}
		}
	}
	return StrataCLICommand{}, errors.New("strata_cli_not_found")
}

// PlanStrataTune runs `strata tune auto <config> --plan --output json` without booting the model.
func PlanStrataTune(ctx context.Context, inst map[string]any, configPath string, opts StrataTuneOptions) (StrataTunePlan, error) {
	cliCmd, cfg, err := prepareStrataCLI(inst, configPath)
	if err != nil {
		return StrataTunePlan{}, err
	}
	workDir, cleanup, err := prepareTuneWorkDir(opts.WorkDir)
	if err != nil {
		return StrataTunePlan{}, err
	}
	defer cleanup()

	args := append(slices.Clone(cliCmd.PrefixArgs), "tune", "auto", cfg, "--plan", "--output", "json")
	args = appendStrataTuneCommonArgs(args, opts, false)
	stdout, stderr, runErr := runStrataSubprocess(ctx, cliCmd, inst, workDir, args, "", nil)
	if ctx != nil && ctx.Err() != nil {
		return StrataTunePlan{}, ctx.Err()
	}
	doc, parseErr := decodeFirstJSONObject(stdout)
	if parseErr != nil {
		doc, parseErr = decodeFirstJSONObject(stderr)
	}
	if parseErr != nil {
		return StrataTunePlan{}, fmt.Errorf("strata tune plan failed: %w", cmp.Or(runErr, parseErr))
	}
	exitCode := strataExitCode(runErr)
	if okVal, _ := doc["ok"].(bool); !okVal {
		code, msg := extractStrataError(doc)
		if isStrataExplicitUnsupported(code, msg, exitCode) {
			return StrataTunePlan{Supported: false, ErrorCode: code, UnsupportedReason: msg}, nil
		}
		return StrataTunePlan{}, fmt.Errorf("strata tune plan failed: %s", cmp.Or(msg, code, fmt.Sprint(runErr)))
	}
	if runErr != nil {
		return StrataTunePlan{}, fmt.Errorf("strata tune plan failed: %w", runErr)
	}
	planObj, _ := doc["plan"].(map[string]any)
	if planObj == nil {
		planObj = doc
	}
	return parseStrataPlanObj(planObj, opts), nil
}

// RunStrataTune runs `strata tune auto <config> --no-save` with isolated preset/work dirs and live status polling.
func RunStrataTune(ctx context.Context, inst map[string]any, configPath string, opts StrataTuneOptions, onProgress func(StrataTuneProgress)) (StrataTuneResult, error) {
	cliCmd, cfg, err := prepareStrataCLI(inst, configPath)
	if err != nil {
		return StrataTuneResult{}, err
	}
	workDir, cleanup, err := prepareTuneWorkDir(opts.WorkDir)
	if err != nil {
		return StrataTuneResult{}, err
	}
	defer cleanup()

	statusFile := filepath.Join(workDir, "status.json")
	runsDir := filepath.Join(workDir, "runs")
	if err := os.MkdirAll(runsDir, 0o755); err != nil {
		return StrataTuneResult{}, err
	}
	args := append(slices.Clone(cliCmd.PrefixArgs), "tune", "auto", cfg, "--no-save", "--status-file", statusFile, "--work-dir", runsDir, "--output", "json")
	args = appendStrataTuneCommonArgs(args, opts, true)

	stdout, stderr, runErr := runStrataSubprocess(ctx, cliCmd, inst, workDir, args, statusFile, onProgress)
	if ctx != nil && ctx.Err() != nil {
		return StrataTuneResult{Outcome: "cancelled", Supported: true, Message: "cancelled"}, nil
	}
	doc, parseErr := decodeFirstJSONObject(stdout)
	if parseErr != nil {
		doc, parseErr = decodeFirstJSONObject(stderr)
	}
	if parseErr != nil {
		return StrataTuneResult{Outcome: "failed", Message: redaction.RedactSensitiveText(strings.TrimSpace(string(stderr)))}, fmt.Errorf("strata tune auto failed: %w", cmp.Or(runErr, parseErr))
	}
	exitCode := strataExitCode(runErr)
	if okVal, _ := doc["ok"].(bool); !okVal {
		code, msg := extractStrataError(doc)
		if isStrataExplicitUnsupported(code, msg, exitCode) {
			return StrataTuneResult{Outcome: "unsupported", Supported: false, ErrorCode: code, Message: msg}, nil
		}
		errMsg := cmp.Or(msg, func() string {
			if runErr != nil {
				return runErr.Error()
			}
			return "strata tune auto failed"
		}())
		return StrataTuneResult{Outcome: "failed", Supported: true, ErrorCode: code, Message: errMsg}, errors.New(errMsg)
	}
	resObj, _ := doc["result"].(map[string]any)
	if resObj == nil {
		resObj = doc
	}
	return parseStrataTuneResultObj(resObj, opts, exitCode)
}

func strataExitCode(err error) int {
	if err == nil {
		return 0
	}
	if ee, ok := errors.AsType[*exec.ExitError](err); ok && ee != nil {
		return ee.ExitCode()
	}
	return -1
}

func prepareStrataCLI(inst map[string]any, configPath string) (StrataCLICommand, string, error) {
	cfg := strings.TrimSpace(configPath)
	if cfg == "" || !fileio.IsRegularFile(cfg) {
		return StrataCLICommand{}, "", errors.New("strata_config_missing")
	}
	wd, _ := inst["working_directory"].(string)
	py, _ := inst["executable"].(string)
	cliCmd, err := ResolveStrataCLICommand(wd, py)
	if err != nil {
		return StrataCLICommand{}, "", err
	}
	return cliCmd, cfg, nil
}

func prepareTuneWorkDir(explicit string) (string, func(), error) {
	if trimmed := strings.TrimSpace(explicit); trimmed != "" {
		if err := os.MkdirAll(trimmed, 0o755); err != nil {
			return "", func() {}, err
		}
		return trimmed, func() {}, nil
	}
	dir, err := os.MkdirTemp("", "inferyard-strata-tune-*")
	if err != nil {
		return "", func() {}, err
	}
	return dir, func() { _ = os.RemoveAll(dir) }, nil
}

func appendStrataTuneCommonArgs(args []string, opts StrataTuneOptions, isRun bool) []string {
	if mode := strings.ToLower(strings.TrimSpace(opts.Mode)); mode != "" {
		args = append(args, "--mode", mode)
	}
	if goal := strings.TrimSpace(opts.Goal); goal != "" {
		args = append(args, "--goal", goal)
	}
	if opts.LeaveRAM > 0 {
		args = append(args, "--leave-ram", strconv.Itoa(opts.LeaveRAM))
	}
	if use := strings.ToLower(strings.TrimSpace(opts.Use)); use != "" {
		args = append(args, "--use", use)
	}
	if opts.Concurrency > 0 {
		args = append(args, "--concurrency", strconv.Itoa(opts.Concurrency))
	}
	if opts.AllowSmallDifferences {
		args = append(args, "--allow-small-differences")
	}
	if opts.AllowNotRepeatable {
		args = append(args, "--allow-not-repeatable")
	}
	if isFinite(opts.Minutes) && opts.Minutes > 0 {
		args = append(args, "--time", strconv.FormatFloat(opts.Minutes, 'f', -1, 64))
	}
	if isRun {
		if opts.NoQuietCheck {
			args = append(args, "--no-quiet-check")
		}
		if opts.BootTimeoutSeconds > 0 {
			args = append(args, "--boot-timeout", strconv.Itoa(opts.BootTimeoutSeconds))
		}
	}
	return args
}

func buildStrataTuneEnv(cliCmd StrataCLICommand, inst map[string]any, workDir string) []string {
	presetsDir := filepath.Join(workDir, "presets")
	_ = os.MkdirAll(presetsDir, 0o755)
	envMap := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok && !proctree.IsBlockedEnv(k, v) {
			envMap[k] = v
		}
	}
	if rawEnv, ok := inst["environment"].(map[string]any); ok {
		for k, v := range rawEnv {
			if s, ok := v.(string); ok && !proctree.IsBlockedEnv(k, s) {
				envMap[k] = s
			}
		}
	} else if rawEnvStr, ok := inst["environment"].(map[string]string); ok {
		for k, v := range rawEnvStr {
			if !proctree.IsBlockedEnv(k, v) {
				envMap[k] = v
			}
		}
	}
	pyPath := cliCmd.TermDir
	if cur := strings.TrimSpace(envMap["PYTHONPATH"]); cur != "" {
		pyPath += string(os.PathListSeparator) + cur
	}
	envMap["PYTHONPATH"], envMap["STRATA_NO_PRESET"], envMap["STRATA_PRESET_DIR"], envMap["PYTHONUNBUFFERED"] = pyPath, "1", presetsDir, "1"
	if cliCmd.Components != "" {
		envMap["STRATA_COMPONENTS_DIR"] = cliCmd.Components
	}
	for k, v := range map[string]string{"HF_HUB_OFFLINE": "1", "TRANSFORMERS_OFFLINE": "1", "HF_HUB_DISABLE_TELEMETRY": "1"} {
		if strings.TrimSpace(envMap[k]) == "" {
			envMap[k] = v
		}
	}
	out := make([]string, 0, len(envMap))
	for _, k := range slices.Sorted(maps.Keys(envMap)) {
		out = append(out, k+"="+envMap[k])
	}
	return out
}

func runStrataSubprocess(
	ctx context.Context, cliCmd StrataCLICommand, inst map[string]any, workDir string,
	args []string, statusFile string, onProgress func(StrataTuneProgress),
) ([]byte, []byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	cmd := exec.Command(cliCmd.Executable, args...)
	cmd.Dir = cliCmd.WorkingDir
	cmd.Env = buildStrataTuneEnv(cliCmd, inst, workDir)
	proctree.ConfigureGroup(cmd)
	proctree.ApplyNoWindow(cmd)
	var stdoutBuf, stderrBuf proctree.BoundedOutput
	cmd.Stdout, cmd.Stderr = &stdoutBuf, &stderrBuf
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()

	var ticker *time.Ticker
	var tickCh <-chan time.Time
	if statusFile != "" && onProgress != nil {
		ticker = time.NewTicker(strataTuneStatusPollInterval)
		tickCh = ticker.C
		defer ticker.Stop()
	}
	var lastSig string
	poll := func() {
		if statusFile == "" || onProgress == nil {
			return
		}
		if prog, sig, ok := readStrataStatusFile(statusFile); ok && sig != lastSig {
			lastSig = sig
			onProgress(prog)
		}
	}
	for {
		select {
		case runErr := <-waitCh:
			poll()
			return stdoutBuf.Bytes(), stderrBuf.Bytes(), runErr
		case <-ctx.Done():
			proctree.TerminateGroup(cmd, 0)
			<-waitCh
			return stdoutBuf.Bytes(), stderrBuf.Bytes(), ctx.Err()
		case <-tickCh:
			poll()
		}
	}
}

func readStrataStatusFile(path string) (StrataTuneProgress, string, bool) {
	raw, err := os.ReadFile(path)
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		return StrataTuneProgress{}, "", false
	}
	doc, err := decodeFirstJSONObject(raw)
	if err != nil {
		return StrataTuneProgress{}, "", false
	}
	prog := StrataTuneProgress{
		Phase:      firstStr(doc, "phase", "stage", "state"),
		Step:       int(firstInt(doc, "step", "runs_done", "done", "completed")),
		TotalSteps: int(firstInt(doc, "total_steps", "runs_planned", "total")),
		CurrentArm: firstStr(doc, "current_arm", "arm", "trying"),
		Message:    redaction.RedactSensitiveText(firstStr(doc, "message", "status", "detail")),
	}
	if el, ok := firstFloat(doc, "elapsed_seconds", "elapsed_s", "elapsed"); ok {
		prog.ElapsedSeconds = el
	}
	if eta, ok := firstFloat(doc, "eta_seconds", "eta_s", "remaining_seconds", "remaining_s"); ok && eta > 0 {
		prog.ETASeconds = eta
	}
	setFloatPtr := func(dst **float64, keys ...string) {
		if v, ok := firstFloat(doc, keys...); ok {
			*dst = &v
		}
	}
	setFloatPtr(&prog.BestGainPct, "best_gain_pct", "gain_pct")
	setFloatPtr(&prog.BaseTokS, "base_tok_s", "base_decode_tok_s")
	setFloatPtr(&prog.BestTokS, "best_tok_s", "best_decode_tok_s")
	sigBytes, _ := json.Marshal(prog)
	return prog, string(sigBytes), true
}

func isUsableExecutable(p string) bool {
	if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() {
		return runtime.GOOS == "windows" || info.Mode().Perm()&0o111 != 0
	}
	if !strings.ContainsAny(p, `/\`) {
		_, err := exec.LookPath(p)
		return err == nil
	}
	return false
}
