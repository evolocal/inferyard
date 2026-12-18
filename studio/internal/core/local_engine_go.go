package core

import (
	"cmp"
	"context"
	"inferyard/internal/engines"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"path/filepath"
)

var (
	detectLocalEngines     = engines.Detect
	initEngineInstallation = engines.InitInstallation
)

func SetTestDetectLocalEngines(fn func(context.Context, engines.DetectOptions) (*engines.DetectExecution, error)) func() {
	prev := detectLocalEngines
	detectLocalEngines = fn
	return func() { detectLocalEngines = prev }
}

func SetTestInitEngineInstallation(fn func(context.Context, engines.InitInstallationOptions) (*engines.InitInstallationExecution, error)) func() {
	prev := initEngineInstallation
	initEngineInstallation = fn
	return func() { initEngineInstallation = prev }
}

func parseDetectLocalEnginesResult(
	callerCtx, cmdCtx context.Context,
	execRes *engines.DetectExecution,
) (inferyard.EngineDetectResult, *ApiError) {
	if callerCtx.Err() != nil {
		return inferyard.EngineDetectResult{}, Err("cancelled")
	}
	if cmdCtx.Err() != nil {
		return inferyard.EngineDetectResult{}, &ApiError{Code: "engine_detect_error", Message: l10n.TR("core.local_engine.err.detect_failed")}
	}
	if execRes.ExitCode == inferyard.ExitCancelled {
		return inferyard.EngineDetectResult{}, Err("cancelled")
	}
	if execRes.ExitCode != inferyard.ExitComplete {
		return inferyard.EngineDetectResult{}, cmp.Or(directExitError(execRes.ExitCode, execRes.Limitations, execRes.Details), Err("cli_error"))
	}
	result, err := execRes.TypedResult()
	if err != nil {
		return inferyard.EngineDetectResult{}, &ApiError{Code: "engine_detect_invalid_response", Message: l10n.TR("core.local_engine.err.detect_invalid_response")}
	}
	return result, nil
}

func initInvalidResponseError(msg string) *ApiError {
	if msg != "" {
		return &ApiError{Code: "engine_init_invalid_response", Message: msg}
	}
	return Err("engine_init_invalid_response")
}

func runInitEngineInstallation(
	ctx context.Context,
	opts engines.InitInstallationOptions,
	invalidMsg string,
) (inferyard.InitInstallationResult, *ApiError) {
	ctx = normalizeProgressCtx(ctx)
	if ctx.Err() != nil {
		return inferyard.InitInstallationResult{}, Err("cancelled")
	}
	initCtx, cancel := context.WithTimeout(ctx, installationCheckTimeout)
	defer cancel()
	execRes, err := initEngineInstallation(initCtx, opts)
	if isContextCancelled(initCtx, err) {
		return inferyard.InitInstallationResult{}, Err("cancelled")
	}
	if err != nil || execRes == nil {
		return inferyard.InitInstallationResult{}, Err("internal_error")
	}
	if execRes.ExitCode != inferyard.ExitComplete {
		return inferyard.InitInstallationResult{}, cmp.Or(directExitError(execRes.ExitCode, execRes.Limitations, execRes.Details), Err("cli_error"))
	}
	parsed, err := execRes.TypedResult()
	if err != nil {
		return inferyard.InitInstallationResult{}, initInvalidResponseError(invalidMsg)
	}
	return parsed, nil
}

func sameInstallationOutPath(got, want string) bool {
	if sameFileOrPath(got, want) || sameDirPath(got, want) {
		return true
	}
	gotParent, errA := canonical(filepath.Dir(got))
	wantParent, errB := canonical(filepath.Dir(want))
	return errA == nil && errB == nil && gotParent == wantParent && filepath.Base(got) == filepath.Base(want)
}
