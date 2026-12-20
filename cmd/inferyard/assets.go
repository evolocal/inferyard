package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"

	"inferyard/internal/platforms"
)

func runAssets(args []string) int {
	return dispatchSubcommand("assets", args, "scan", map[string]func([]string) int{"scan": runAssetsScan})
}

func runAssetsScan(args []string) int {
	const cmd = "assets scan"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	var modelsRoots, engineRoots stringSliceFlag
	fs.Var(&modelsRoots, "models-root", "local model root directory to scan (repeatable)")
	fs.Var(&engineRoots, "engine-root", "local engine root directory to scan (repeatable)")
	includeMeta := fs.Bool("include-engine-meta", false, "include normalized family, version, distribution, and managed metadata for engines")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{noFalse: []string{"include-engine-meta"}}); !ok {
		return code
	}
	absModels, err := preserveLinkPaths([]string(modelsRoots))
	if err != nil {
		return emitIOFailure(cmd, "asset scan failed: io_error")
	}
	absEngines, err := preserveLinkPaths([]string(engineRoots))
	if err != nil {
		return emitIOFailure(cmd, "asset scan failed: io_error")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	exec, err := platforms.ScanAssets(ctx, platforms.ScanAssetsOptions{
		ModelsRoots: absModels, EngineRoots: absEngines, IncludeEngineMeta: *includeMeta,
	})
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return emitCancelled(cmd)
	}
	if err != nil || exec == nil {
		return emitIOFailure(cmd, "asset scan failed: io_error")
	}
	if exec.ExitCode == exitError {
		_, _ = fmt.Fprintf(os.Stderr, "asset scan failed: %s\n", cmp.Or(strings.TrimSpace(exec.ErrReason), "io_error"))
	}
	return emitResult(exec.ExitCode, commandResult{
		Command: cmd, Status: exec.Status, Completeness: exec.Completeness, Limitations: exec.Limitations, Details: exec.Details,
	})
}
