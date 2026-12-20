package main

import (
	"context"
	"errors"
	"flag"
	"os"
	"os/signal"

	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
)

func runService(args []string) int {
	return dispatchSubcommand("service", args, "discover", map[string]func([]string) int{"discover": runServiceDiscover})
}

func runServiceDiscover(args []string) int {
	const cmd = "service discover"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	if code, ok := parseFlags(fs, cmd, args, flagSpec{}); !ok {
		return code
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	exec, err := platforms.DiscoverServices(ctx)
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) || (exec != nil && exec.ExitCode == exitInterrupted) {
		return emitCancelled(cmd)
	}
	if err != nil || exec == nil {
		return emitFailure(cmd, exitError, "error", "service_discovery_error", "", map[string]any{
			"services": []any{}, "model_requests_sent": 0,
		})
	}
	return emitResult(exec.ExitCode, commandResult{
		Command: cmd, Status: exec.Status, Completeness: exec.Completeness, Limitations: exec.Limitations, Details: exec.Details,
	})
}

func runRuntime(args []string) int {
	return dispatchSubcommand("runtime", args, "prepare", map[string]func([]string) int{"prepare": runRuntimePrepare})
}

func runRuntimePrepare(args []string) int {
	const cmd = "runtime prepare"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	profileFlag := fs.String("profile", "", "pinned Windows runtime profile name (required)")
	archiveFlag := fs.String("archive", "", "local pinned engine archive path (required)")
	runtimeArchiveFlag := fs.String("runtime-archive", "", "optional local pinned companion runtime archive path")
	outFlag := fs.String("out", "", "new output directory path (required)")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{required: []string{"profile", "archive", "out"}}); !ok {
		return code
	}
	cfg := cmdErrCfg{label: "preparation failed", successStatus: "prepared"}
	absArchive, err := preserveLinkPath(*archiveFlag)
	if err != nil {
		return emitProvisionedIOError(cmd, cfg)
	}
	absOut, err := preserveLinkPath(*outFlag)
	if err != nil {
		return emitProvisionedIOError(cmd, cfg)
	}
	absRuntimeArchive := ""
	if flagWasSet(fs, "runtime-archive") {
		if absRuntimeArchive, err = preserveLinkPath(*runtimeArchiveFlag); err != nil {
			return emitProvisionedIOError(cmd, cfg)
		}
	}
	return runProvisioned(cmd, cfg, func(ctx context.Context) (map[string]any, error) {
		return provisioning.PrepareRuntime(ctx, provisioning.RuntimePrepareOptions{
			Profile: *profileFlag, Archive: absArchive, RuntimeArchive: absRuntimeArchive, OutDir: absOut,
		})
	})
}
