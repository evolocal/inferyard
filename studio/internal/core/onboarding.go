package core

import (
	"context"
	"encoding/json"
	"errors"
	"inferyard/internal/reporting"
	"inferyard/studio/internal/inferyard"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
)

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

var (
	envName     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	fixedReason = regexp.MustCompile(`^[a-z][a-z0-9_]{0,127}$`)
)

func wizardArgs(command string) ([]string, map[string][]string, *ApiError) {
	args, err := inferyard.SplitCommand(command)
	if err != nil {
		return nil, nil, Err("invalid_request")
	}
	key, start := args[0], 1
	if key == "config" || key == "model" || key == "engine" {
		if len(args) < 2 {
			return nil, nil, Err("invalid_request")
		}
		key, start = key+" "+args[1], 2
	}
	allowed := map[string]string{
		"init": "--out", "model acquire": "--source --out --token-env --timeout-seconds", "engine acquire": "--source --out --timeout-seconds",
		"device-check": "--models-root --no-models-roots --disk-path --model --out --json", "config create": "--workspace --bundle --engine --runtime-receipt --preflight --results --out --port --model-source --model-repo --model-revision --reasoning-mode",
		"config bind": "--candidate --pid --endpoint --out", "run": "--config", "resume": "--from-run --endpoint-url --server-pid", "report": "--runs --out",
	}
	flags, ok := allowed[key]
	if !ok {
		return nil, nil, Err("invalid_request")
	}
	values, apiErr := parseWizardFlags(args, start, flags)
	if apiErr != nil {
		return nil, nil, apiErr
	}
	if apiErr = validateWizardFlags(key, values); apiErr != nil {
		return nil, nil, apiErr
	}
	return args, values, nil
}

func parseWizardFlags(args []string, start int, allowed string) (map[string][]string, *ApiError) {
	values := map[string][]string{}
	for i := start; i < len(args); {
		flag := args[i]
		if !strings.Contains(" "+allowed+" ", " "+flag+" ") || (values[flag] != nil && flag != "--models-root") {
			return nil, Err("invalid_request")
		}
		i++
		if flag == "--json" || flag == "--no-models-roots" {
			values[flag] = []string{}
			continue
		}
		before := len(values[flag])
		for i < len(args) && !strings.HasPrefix(args[i], "--") {
			values[flag] = append(values[flag], args[i])
			i++
			if flag != "--runs" {
				break
			}
		}
		if len(values[flag]) == before {
			return nil, Err("invalid_request")
		}
	}
	return values, nil
}

func validateWizardFlags(key string, values map[string][]string) *ApiError {
	required := map[string][]string{
		"init": {"--out"}, "model acquire": {"--source", "--out"}, "engine acquire": {"--source", "--out"},
		"device-check": {"--out"}, "config create": {"--bundle", "--out"}, "config bind": {"--candidate", "--pid", "--endpoint", "--out"},
		"run": {"--config"}, "resume": {"--from-run"}, "report": {"--runs", "--out"},
	}
	for _, flag := range required[key] {
		if len(values[flag]) == 0 || values[flag][0] == "" {
			return Err("invalid_request")
		}
	}
	if key == "resume" && (value(values, "--endpoint-url") == "") != (value(values, "--server-pid") == "") {
		return Err("invalid_request")
	}
	for _, flag := range []string{"--source", "--endpoint", "--endpoint-url"} {
		if v := values[flag]; len(v) > 0 && !validWizardURL(v[0]) {
			return Err("invalid_request")
		}
	}
	if v := values["--token-env"]; len(v) > 0 && !envName.MatchString(v[0]) {
		return Err("invalid_request")
	}
	return nil
}

func validWizardURL(raw string) bool {
	u, e := url.Parse(raw)
	return e == nil && u.User == nil && u.RawQuery == "" && u.Fragment == "" && u.Host != ""
}

func value(flags map[string][]string, name string) string {
	if len(flags[name]) == 1 {
		return flags[name][0]
	}
	return ""
}

func (s *Service) wizardPrepareConfigCreateArgs(args []string, flags map[string][]string, q WizardRequest) ([]string, *ApiError) {
	if q.EngineName != "" {
		var err *ApiError
		if args, err = s.candidateEngineArgs(args, q.EngineName, runtime.GOOS); err != nil {
			return nil, err
		}
	}
	if q.PreflightPath != "" {
		args = resourceArg(args, "--preflight", q.PreflightPath)
	}
	if value(flags, "--results") == "" {
		if res := s.resultsRoot(s.userSettings()); res != nil {
			args = resourceArg(args, "--results", *res)
		}
	}
	if value(flags, "--reasoning-mode") == "" {
		args = resourceArg(args, "--reasoning-mode", s.ReasoningMode())
	}
	return args, nil
}

func (s *Service) wizardDispatchTask(args []string, flags map[string][]string) (WizardResult, bool, *ApiError) {
	result := WizardResult{Tasks: []RunTask{}}
	if args[0] == "run" {
		tasks, err := s.StartRuns(StartRunsRequest{ConfigPaths: []string{value(flags, "--config")}, AllowSingleBundle: ptr(true)})
		result.Tasks, result.Status = tasks, inferyard.Complete
		return result, true, err
	}
	if args[0] != "resume" {
		return result, false, nil
	}
	req := ResumeRunRequest{FromRun: value(flags, "--from-run")}
	if endpoint := value(flags, "--endpoint-url"); endpoint != "" {
		pid, err := strconv.ParseInt(value(flags, "--server-pid"), 10, 64)
		if err != nil {
			return result, true, Err("invalid_request")
		}
		req.EndpointUrl, req.ServerPid = &endpoint, &pid
	}
	task, err := s.Resume(req)
	if err == nil {
		result.Tasks = append(result.Tasks, task)
	}
	result.Status = inferyard.Complete
	return result, true, err
}

func wizardPrepareOutputPath(cmd, out string) *ApiError {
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

func (s *Service) wizardFinalizeSuccess(cmd string, flags map[string][]string) *ApiError {
	if cmd == "init" && s.paths == nil {
		root := value(flags, "--out")
		if root == "" {
			return Err("invalid_request")
		}
		workspace, _ := json.Marshal(root)
		if _, err := s.UpdateSettings(map[string]json.RawMessage{"workspace_root": workspace}); err != nil {
			return err
		}
	}
	if cmd == "report" {
		report, err := s.reportSummary(value(flags, "--out"))
		if err != nil {
			return Err("internal_error")
		}
		s.Bus.Publish("report.created", map[string]any{"report": report, "source": ReportEventSourceBenchmark})
	}
	s.Bus.Publish("sync.reset", map[string]string{"reason": "workspace_changed"})
	return nil
}

func (s *Service) wizardPrepareCLIArgs(args []string, flags map[string][]string, q WizardRequest) ([]string, *ApiError) {
	if s.paths != nil && args[0] == "init" && value(flags, "--out") != s.paths.Workspace {
		return nil, Conflict("paths_bound")
	}
	if args[0] == "device-check" && q.ModelName != "" {
		path, err := s.resourcePath(q.ModelName, false)
		if err != nil {
			return nil, err
		}
		args, flags["--model"] = resourceArg(args, "--model", path), []string{path}
	}
	if len(args) > 1 && args[0] == "config" && args[1] == "create" {
		return s.wizardPrepareConfigCreateArgs(args, flags, q)
	}
	return args, nil
}

func (s *Service) wizardExecuteReport(ctx context.Context, flags map[string][]string) (WizardResult, *ApiError) {
	result := WizardResult{Tasks: []RunTask{}}
	if ctx.Err() != nil {
		return result, Err("cancelled")
	}
	outDir := value(flags, "--out")
	if err := wizardPrepareOutputPath("report", outDir); err != nil {
		return result, err
	}
	if _, err := reporting.WriteStudioReportContext(ctx, flags["--runs"], outDir); err != nil {
		if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return result, Err("cancelled")
		}
		code, limits := classifyWizardReportError(err)
		result.Status, result.ExitCode, result.Limitations = inferyard.MapExitCode(code), code, limits
		return result, nil
	}
	result.Status, result.ExitCode = inferyard.MapExitCode(0), 0
	return result, s.wizardFinalizeSuccess("report", flags)
}

func (s *Service) wizardExecuteDeviceCheck(ctx context.Context, args []string) (WizardResult, *ApiError) {
	result := WizardResult{Tasks: []RunTask{}}
	if ctx = normalizeProgressCtx(ctx); ctx.Err() != nil {
		return result, Err("cancelled")
	}
	opts, apiErr := s.resolveWizardDeviceCheckOptions(args[1:])
	if apiErr != nil {
		return result, apiErr
	}
	if err := wizardPrepareOutputPath("device-check", opts.OutDir); err != nil {
		return result, err
	}
	execRes, err := inspectDevice(ctx, opts)
	if isContextCancelled(ctx, err) {
		return result, Err("cancelled")
	}
	return s.finishWizardDeviceCheck(execRes, err)
}

func (s *Service) WizardExecute(ctx context.Context, q WizardRequest) (WizardResult, *ApiError) {
	result := WizardResult{Tasks: []RunTask{}}
	if s.isClosing() {
		return result, Err("service_closing")
	}
	args, flags, e := wizardArgs(q.Command)
	if e != nil {
		return result, e
	}
	if args, e = s.wizardPrepareCLIArgs(args, flags, q); e != nil {
		return result, e
	}
	if dispatched, ok, err := s.wizardDispatchTask(args, flags); ok {
		return dispatched, err
	}
	if args[0] == "report" {
		return s.wizardExecuteReport(ctx, flags)
	}
	if args[0] == "device-check" {
		return s.wizardExecuteDeviceCheck(ctx, args)
	}
	if res, ok, err := s.wizardExecuteProvisioning(ctx, args, flags); ok {
		return res, err
	}
	if res, ok, err := s.wizardExecutePreparation(ctx, args, flags); ok {
		return res, err
	}
	return result, Err("invalid_request")
}

func (s *Service) isClosing() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.closing }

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

func resourceArg(args []string, flag, val string) []string {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			args[i+1] = val
			return args
		}
	}
	return append(args, flag, val)
}
