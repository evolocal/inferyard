package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"inferyard/internal/logging"
	"inferyard/internal/redaction"
)

func runtimeLogger() *slog.Logger {
	return logging.Component("runtime")
}

func diagnosticDetails(reason, rawDetail string) M {
	det := M{}
	if r := strings.TrimSpace(reason); r != "" {
		det["reason"] = r
	}
	if clean := redaction.SanitizeText(rawDetail, 512, true); clean != "" && clean != reason {
		det["cause"] = clean
	}
	return det
}

func redactRuntimeErr(r *redaction.Redactor, err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if r != nil {
		msg = r.Text(msg)
	}
	return redaction.RedactSensitiveText(msg)
}

func logRuntimeWarn(event string, r *redaction.Redactor, err error, attrs ...any) {
	fields := make([]any, 0, len(attrs)+2)
	fields = append(fields, attrs...)
	if err != nil {
		fields = append(fields, "error", redactRuntimeErr(r, err))
	}
	runtimeLogger().Warn(event, fields...)
}

func logRuntimeError(event string, r *redaction.Redactor, err error, attrs ...any) {
	fields := make([]any, 0, len(attrs)+2)
	fields = append(fields, attrs...)
	if err != nil {
		fields = append(fields, "error", redactRuntimeErr(r, err))
	}
	runtimeLogger().Error(event, fields...)
}

func closeReadOnlyFile(c io.Closer, path string) {
	if c == nil {
		return
	}
	if err := c.Close(); err != nil {
		logRuntimeWarn("runtime_file_close_failed", nil, err, "path", path)
	}
}

func logRuntimeRunStarted(mode, kind string, diagnostic bool, configPath, rerunFrom string) {
	attrs := []any{
		"mode", mode,
		"kind", kind,
		"diagnostic", diagnostic,
	}
	if configPath != "" {
		attrs = append(attrs, "config_path", configPath)
	}
	if rerunFrom != "" {
		attrs = append(attrs, "rerun_from", rerunFrom)
	}
	runtimeLogger().Info("runtime_run_started", attrs...)
}

func logRuntimeRunFinished(mode, kind string, res RunResult, elapsedMS int64) {
	attrs := []any{
		"mode", mode,
		"kind", kind,
		"status", res.Status,
		"completeness", res.Completeness,
		"exit_code", res.ExitCode,
		"elapsed_ms", elapsedMS,
	}
	if res.RunID != nil && *res.RunID != "" {
		attrs = append(attrs, "run_id", *res.RunID)
	}
	if len(res.Limitations) > 0 {
		attrs = append(attrs, "limitations", res.Limitations)
	}
	if res.ExitCode == 0 {
		runtimeLogger().Info("runtime_run_finished", attrs...)
		return
	}
	runtimeLogger().Warn("runtime_run_finished", attrs...)
}

func logRuntimeBatchStarted(opts BatchRunOptions) {
	attrs := []any{
		"diagnostic", opts.Diagnostic,
	}
	if opts.PlanDir != "" {
		attrs = append(attrs, "plan_dir", opts.PlanDir)
	}
	if opts.OutputRoot != "" {
		attrs = append(attrs, "output_root", opts.OutputRoot)
	}
	if opts.ResumeFrom != "" {
		attrs = append(attrs, "resume_from", opts.ResumeFrom)
	}
	if opts.Workload != "" {
		attrs = append(attrs, "workload", opts.Workload)
	}
	runtimeLogger().Info("runtime_batch_started", attrs...)
}

func logRuntimeBatchFinished(res RunResult, elapsedMS int64) {
	attrs := []any{
		"status", res.Status,
		"completeness", res.Completeness,
		"exit_code", res.ExitCode,
		"elapsed_ms", elapsedMS,
	}
	if res.RunID != nil && *res.RunID != "" {
		attrs = append(attrs, "run_id", *res.RunID)
	}
	if res.EvidenceDir != nil && *res.EvidenceDir != "" {
		attrs = append(attrs, "evidence_dir", *res.EvidenceDir)
	}
	if len(res.Limitations) > 0 {
		attrs = append(attrs, "limitations", res.Limitations)
	}
	if res.ExitCode == 0 {
		runtimeLogger().Info("runtime_batch_finished", attrs...)
		return
	}
	runtimeLogger().Warn("runtime_batch_finished", attrs...)
}

func logRuntimeTrialStarted(tr *trialRun) {
	if tr == nil || tr.store == nil {
		return
	}
	runtimeLogger().Info(
		"runtime_trial_started",
		"run_id", tr.store.RunID(),
		"trial_id", tr.trialID,
		"mode", pick(tr.single, "single", "experiment"),
		"kind", tr.effectiveKind(),
		"adapter", asString(asMap(tr.cfg["engine"])["adapter"]),
		"diagnostic", tr.diagnostic,
	)
}

func logRuntimeTrialFinished(tr *trialRun, elapsedMS int64) {
	if tr == nil || tr.store == nil {
		return
	}
	attrs := []any{
		"run_id", tr.store.RunID(),
		"trial_id", tr.trialID,
		"mode", pick(tr.single, "single", "experiment"),
		"kind", tr.effectiveKind(),
		"status", statusFromCode(tr.code),
		"exit_code", tr.code,
		"reason", tr.reason,
		"elapsed_ms", elapsedMS,
	}
	if tr.code == 0 {
		runtimeLogger().Info("runtime_trial_finished", attrs...)
		return
	}
	runtimeLogger().Warn("runtime_trial_finished", attrs...)
}

func logRuntimeRunFailed(err error, res RunResult) {
	if err == nil {
		return
	}
	attrs := []any{
		"error_type", fmt.Sprintf("%T", err),
		"exit_code", res.ExitCode,
		"status", res.Status,
		"limitations", res.Limitations,
		"error", redactRuntimeErr(nil, err),
	}
	if res.RunID != nil && *res.RunID != "" {
		attrs = append(attrs, "run_id", *res.RunID)
	}
	if errors.Is(err, context.Canceled) {
		runtimeLogger().Warn("runtime_run_failed", attrs...)
		return
	}
	runtimeLogger().Error("runtime_run_failed", attrs...)
}
