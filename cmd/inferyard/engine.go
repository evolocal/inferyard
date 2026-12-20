package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"

	"inferyard/internal/engines"
)

var validLocalEngineFamilies = map[string]bool{
	"llama-cpp":  true,
	"mlx-lm":     true,
	"vllm":       true,
	"omlx":       true,
	"polystrata": true,
	"strata":     true,
	"ninfer":     true,
}

func runEngine(args []string) int {
	if len(args) == 0 {
		return emitArgumentError("engine", "expected subcommand: acquire | prepare | prepare-venv | prepare-strata | prepare-polystrata | detect | check | init-installation | mirror-manifest")
	}
	if isHelpArg(args[0]) {
		_, _ = fmt.Fprintln(os.Stdout, "usage: inferyard engine <acquire | prepare | prepare-venv | prepare-strata | prepare-polystrata | detect | check | init-installation | mirror-manifest> [options]")
		return exitOK
	}
	switch args[0] {
	case "acquire":
		return runEngineAcquire(args[1:])
	case "prepare":
		return runEnginePrepare(args[1:])
	case "prepare-venv":
		return runEnginePrepareVenv(args[1:])
	case "prepare-strata":
		return runEnginePrepareStrata(args[1:])
	case "prepare-polystrata":
		return runEnginePreparePolystrata(args[1:])
	case "detect":
		return runEngineDetect(args[1:])
	case "check":
		return runEngineCheck(args[1:])
	case "init-installation":
		return runEngineInitInstallation(args[1:])
	case "mirror-manifest":
		return runEngineMirrorManifest(args[1:])
	default:
		return emitArgumentError("engine", "unknown subcommand: "+args[0])
	}
}

func runEngineDetect(args []string) int {
	fs := flag.NewFlagSet("engine detect", flag.ContinueOnError)
	var extraPaths stringSliceFlag
	fs.Var(&extraPaths, "extra-path", "additional executable, venv, or directory to inspect (repeatable)")
	if code, ok := parseFlagSet(fs, "engine detect", args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		return emitArgumentError("engine detect", "unexpected positional arguments")
	}

	absExtras, err := preserveLinkPaths([]string(extraPaths))
	if err != nil {
		return emitEngineIOError("engine detect", "engine detect failed: io_error")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	exec, err := engines.Detect(ctx, engines.DetectOptions{ExtraPaths: absExtras})
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) ||
		(exec != nil && exec.ExitCode == exitInterrupted) {
		return emitEngineCancelled("engine detect")
	}
	if err != nil || exec == nil {
		return emitEngineIOError("engine detect", "engine detect failed: io_error")
	}
	if exec.ExitCode == exitError {
		_, _ = fmt.Fprintln(os.Stderr, "engine detect failed: io_error")
	}
	return emitResult(exec.ExitCode, commandResult{
		Command:      "engine detect",
		Status:       exec.Status,
		Completeness: exec.Completeness,
		Limitations:  exec.Limitations,
		Details:      exec.Details,
	})
}

func runEngineCheck(args []string) int {
	fs := flag.NewFlagSet("engine check", flag.ContinueOnError)
	engineFlag := fs.String("engine", "", "local llama-server binary path (macOS arm64)")
	receiptFlag := fs.String("runtime-receipt", "", "prepared runtime receipt path (Windows x64)")
	installFlag := fs.String("installation", "", "local-engine-installation.v1 JSON path")
	if code, ok := parseFlagSet(fs, "engine check", args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		return emitArgumentError("engine check", "unexpected positional arguments")
	}

	hasEngine := flagWasSet(fs, "engine")
	hasReceipt := flagWasSet(fs, "runtime-receipt")
	hasInstall := flagWasSet(fs, "installation")
	setCount := 0
	if hasEngine {
		setCount++
	}
	if hasReceipt {
		setCount++
	}
	if hasInstall {
		setCount++
	}
	if setCount == 0 {
		return emitArgumentError("engine check", "one of the arguments --engine --runtime-receipt --installation is required")
	}
	if setCount > 1 {
		return emitArgumentError("engine check", "arguments --engine, --runtime-receipt, and --installation are mutually exclusive")
	}

	var opts engines.CheckOptions
	var err error
	if hasEngine {
		if opts.EnginePath, err = preserveLinkPath(*engineFlag); err != nil {
			return emitEngineIOError("engine check", "engine check failed: io_error")
		}
	}
	if hasReceipt {
		if opts.RuntimeReceiptPath, err = preserveLinkPath(*receiptFlag); err != nil {
			return emitEngineIOError("engine check", "engine check failed: io_error")
		}
	}
	if hasInstall {
		if opts.InstallationPath, err = preserveLinkPath(*installFlag); err != nil {
			return emitEngineIOError("engine check", "engine check failed: io_error")
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	exec, err := engines.Check(ctx, opts)
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) ||
		(exec != nil && exec.ExitCode == exitInterrupted) {
		return emitEngineCancelled("engine check")
	}
	if err != nil || exec == nil {
		return emitEngineIOError("engine check", "engine check failed: io_error")
	}
	writeEngineCheckStderr(exec)
	return emitResult(exec.ExitCode, commandResult{
		Command:      "engine check",
		Status:       exec.Status,
		Completeness: exec.Completeness,
		Limitations:  exec.Limitations,
		Details:      exec.Details,
	})
}

func writeEngineCheckStderr(exec *engines.CheckExecution) {
	if exec.ExitCode == exitOK && exec.Status == "checked" && exec.Details != nil {
		if _, isLocalV2 := exec.Details["definition"]; !isLocalV2 {
			if elig, ok := exec.Details["eligible"].(bool); ok && !elig {
				if reason, _ := exec.Details["reason"].(string); reason != "" {
					_, _ = fmt.Fprintf(os.Stderr, "engine ineligible: %s\n", reason)
				}
			}
		}
		return
	}
	if exec.ExitCode == exitBlocked && exec.Details != nil {
		if field, ok := exec.Details["field"].(string); ok && field != "" {
			reason, _ := exec.Details["reason"].(string)
			_, _ = fmt.Fprintf(os.Stderr, "%s: %s\n", field, reason)
			return
		}
	}
	if (exec.ExitCode == exitBlocked || exec.ExitCode == exitError) && len(exec.Limitations) > 0 {
		_, _ = fmt.Fprintf(os.Stderr, "engine check failed: %s\n", exec.Limitations[0])
	}
}

func runEngineInitInstallation(args []string) int {
	fs := flag.NewFlagSet("engine init-installation", flag.ContinueOnError)
	familyFlag := fs.String("family", "", "local engine family (required)")
	exeFlag := fs.String("executable", "", "engine executable path (required)")
	outFlag := fs.String("out", "", "output installation JSON path (required)")
	wdFlag := fs.String("working-directory", "", "optional working directory path")
	var runtimeRoots stringSliceFlag
	fs.Var(&runtimeRoots, "runtime-root", "optional runtime root directory (repeatable)")
	dataDirFlag := fs.String("data-dir", "", "optional data directory (polystrata/strata only)")
	if code, ok := parseFlagSet(fs, "engine init-installation", args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		return emitArgumentError("engine init-installation", "unexpected positional arguments")
	}
	if !flagWasSet(fs, "family") {
		return emitArgumentError("engine init-installation", "--family is required")
	}
	if !validLocalEngineFamilies[*familyFlag] {
		return emitArgumentError("engine init-installation", "invalid --family: "+*familyFlag)
	}
	if !flagWasSet(fs, "executable") {
		return emitArgumentError("engine init-installation", "--executable is required")
	}
	if !flagWasSet(fs, "out") {
		return emitArgumentError("engine init-installation", "--out is required")
	}

	var err error
	opts := engines.InitInstallationOptions{Family: *familyFlag}
	if opts.Executable, err = preserveLinkPath(*exeFlag); err != nil {
		return emitEngineIOError("engine init-installation", "engine installation init failed: io_error")
	}
	if opts.OutPath, err = preserveLinkPath(*outFlag); err != nil {
		return emitEngineIOError("engine init-installation", "engine installation init failed: io_error")
	}
	if flagWasSet(fs, "working-directory") {
		if opts.WorkingDirectory, err = preserveLinkPath(*wdFlag); err != nil {
			return emitEngineIOError("engine init-installation", "engine installation init failed: io_error")
		}
	}
	if len(runtimeRoots) > 0 {
		if opts.RuntimeRoots, err = preserveLinkPaths([]string(runtimeRoots)); err != nil {
			return emitEngineIOError("engine init-installation", "engine installation init failed: io_error")
		}
	}
	if flagWasSet(fs, "data-dir") {
		if opts.DataDir, err = preserveLinkPath(*dataDirFlag); err != nil {
			return emitEngineIOError("engine init-installation", "engine installation init failed: io_error")
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	exec, err := engines.InitInstallation(ctx, opts)
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) ||
		(exec != nil && exec.ExitCode == exitInterrupted) {
		return emitEngineCancelled("engine init-installation")
	}
	if err != nil || exec == nil {
		return emitEngineIOError("engine init-installation", "engine installation init failed: io_error")
	}
	if exec.ExitCode == exitError {
		_, _ = fmt.Fprintln(os.Stderr, "engine installation init failed: io_error")
	}
	return emitResult(exec.ExitCode, commandResult{
		Command:      "engine init-installation",
		Status:       exec.Status,
		Completeness: exec.Completeness,
		Limitations:  exec.Limitations,
		Details:      exec.Details,
	})
}

func emitEngineCancelled(cmd string) int {
	_, _ = fmt.Fprintln(os.Stderr, "cancelled")
	return emitResult(exitInterrupted, commandResult{
		Command:      cmd,
		Status:       "interrupted",
		Completeness: "incomplete",
		Limitations:  []string{"cancelled"},
		Details:      nil,
	})
}

func emitEngineIOError(cmd, stderrMsg string) int {
	_, _ = fmt.Fprintln(os.Stderr, stderrMsg)
	return emitResult(exitError, commandResult{
		Command:      cmd,
		Status:       "error",
		Completeness: "incomplete",
		Limitations:  []string{"io_error"},
		Details:      nil,
	})
}
