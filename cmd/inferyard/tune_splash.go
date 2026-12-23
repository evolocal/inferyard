package main

import (
	"context"

	"inferyard/internal/tuning"
)

// Test-injectable hooks preserved for Splash CLI unit tests.
var (
	splashTunePlanFn = tuning.PlanSplashTune
	splashTuneRunFn  = tuning.RunSplashTune
)

func handleTuneSplash(args []string) int {
	planFn := func(ctx context.Context, req tuning.CLITuneRequest) (tuning.AutoTunePlan, error) {
		return splashTunePlanFn(ctx, tuning.CLITuneRequestToSplash(req))
	}
	runFn := func(ctx context.Context, req tuning.CLITuneRequest, onProgress func(tuning.AutoTuneProgress)) (tuning.AutoTuneResult, error) {
		return splashTuneRunFn(ctx, tuning.CLITuneRequestToSplash(req), onProgress)
	}
	return handleTuneCLI("splash", args, planFn, runFn)
}
