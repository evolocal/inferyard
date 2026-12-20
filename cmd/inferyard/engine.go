package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"

	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/provisioning"
)

var validLocalEngineFamilies = map[string]bool{
	"llama-cpp": true, "mlx-lm": true, "vllm": true, "omlx": true,
	"polystrata": true, "strata": true, "ninfer": true,
}

func runEngine(args []string) int {
	return dispatchSubcommand("engine", args,
		"acquire | prepare | prepare-venv | prepare-strata | prepare-polystrata | detect | check | init-installation | mirror-manifest",
		map[string]func([]string) int{
			"acquire": runEngineAcquire, "prepare": runEnginePrepare, "prepare-venv": runEnginePrepareVenv,
			"prepare-strata": runEnginePrepareStrata, "prepare-polystrata": runEnginePreparePolystrata,
			"detect": runEngineDetect, "check": runEngineCheck,
			"init-installation": runEngineInitInstallation, "mirror-manifest": runEngineMirrorManifest,
		})
}

func runEngineDetect(args []string) int {
	const cmd = "engine detect"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	var extraPaths stringSliceFlag
	fs.Var(&extraPaths, "extra-path", "additional executable, venv, or directory to inspect (repeatable)")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{}); !ok {
		return code
	}
	absExtras, err := preserveLinkPaths([]string(extraPaths))
	if err != nil {
		return emitIOFailure(cmd, "engine detect failed: io_error")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	exec, err := engines.Detect(ctx, engines.DetectOptions{ExtraPaths: absExtras})
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) || (exec != nil && exec.ExitCode == exitInterrupted) {
		return emitCancelled(cmd)
	}
	if err != nil || exec == nil {
		return emitIOFailure(cmd, "engine detect failed: io_error")
	}
	if exec.ExitCode == exitError {
		_, _ = fmt.Fprintln(os.Stderr, "engine detect failed: io_error")
	}
	return emitResult(exec.ExitCode, commandResult{
		Command: cmd, Status: exec.Status, Completeness: exec.Completeness, Limitations: exec.Limitations, Details: exec.Details,
	})
}

func runEngineCheck(args []string) int {
	const cmd = "engine check"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	engineFlag := fs.String("engine", "", "local llama-server binary path (macOS arm64)")
	receiptFlag := fs.String("runtime-receipt", "", "prepared runtime receipt path (Windows x64)")
	installFlag := fs.String("installation", "", "local-engine-installation.v1 JSON path")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{}); !ok {
		return code
	}
	cfg := cmdErrCfg{label: "engine check failed", catchOSError: true}
	ep, rp, ip, code, ok := resolveEngineSourceFlags(fs, cmd, *engineFlag, *receiptFlag, *installFlag, cfg)
	if !ok {
		return code
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	exec, err := engines.Check(ctx, engines.CheckOptions{EnginePath: ep, RuntimeReceiptPath: rp, InstallationPath: ip})
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) || (exec != nil && exec.ExitCode == exitInterrupted) {
		return emitCancelled(cmd)
	}
	if err != nil || exec == nil {
		return emitIOFailure(cmd, "engine check failed: io_error")
	}
	if exec.ExitCode == exitOK && exec.Status == "checked" && exec.Details != nil {
		if _, isLocalV2 := exec.Details["definition"]; !isLocalV2 {
			if elig, ok := exec.Details["eligible"].(bool); ok && !elig {
				if reason, _ := exec.Details["reason"].(string); reason != "" {
					_, _ = fmt.Fprintf(os.Stderr, "engine ineligible: %s\n", reason)
				}
			}
		}
	} else if exec.ExitCode == exitBlocked && exec.Details != nil && stringField(exec.Details, "field") != "" {
		_, _ = fmt.Fprintf(os.Stderr, "%s: %s\n", stringField(exec.Details, "field"), stringField(exec.Details, "reason"))
	} else if (exec.ExitCode == exitBlocked || exec.ExitCode == exitError) && len(exec.Limitations) > 0 {
		_, _ = fmt.Fprintf(os.Stderr, "engine check failed: %s\n", exec.Limitations[0])
	}
	return emitResult(exec.ExitCode, commandResult{
		Command: cmd, Status: exec.Status, Completeness: exec.Completeness, Limitations: exec.Limitations, Details: exec.Details,
	})
}

func runEngineInitInstallation(args []string) int {
	const cmd = "engine init-installation"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	familyFlag := fs.String("family", "", "local engine family (required)")
	exeFlag := fs.String("executable", "", "engine executable path (required)")
	outFlag := fs.String("out", "", "output installation JSON path (required)")
	wdFlag := fs.String("working-directory", "", "optional working directory path")
	var runtimeRoots stringSliceFlag
	fs.Var(&runtimeRoots, "runtime-root", "optional runtime root directory (repeatable)")
	dataDirFlag := fs.String("data-dir", "", "optional data directory (polystrata/strata only)")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{required: []string{"family", "executable", "out"}}); !ok {
		return code
	}
	if !validLocalEngineFamilies[*familyFlag] {
		return emitArgumentError(cmd, "invalid --family: "+*familyFlag)
	}
	const ioMsg = "engine installation init failed: io_error"
	var err error
	opts := engines.InitInstallationOptions{Family: *familyFlag}
	if opts.Executable, err = preserveLinkPath(*exeFlag); err != nil {
		return emitIOFailure(cmd, ioMsg)
	}
	if opts.OutPath, err = preserveLinkPath(*outFlag); err != nil {
		return emitIOFailure(cmd, ioMsg)
	}
	if flagWasSet(fs, "working-directory") {
		if opts.WorkingDirectory, err = preserveLinkPath(*wdFlag); err != nil {
			return emitIOFailure(cmd, ioMsg)
		}
	}
	if len(runtimeRoots) > 0 {
		if opts.RuntimeRoots, err = preserveLinkPaths([]string(runtimeRoots)); err != nil {
			return emitIOFailure(cmd, ioMsg)
		}
	}
	if flagWasSet(fs, "data-dir") {
		if opts.DataDir, err = preserveLinkPath(*dataDirFlag); err != nil {
			return emitIOFailure(cmd, ioMsg)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	exec, err := engines.InitInstallation(ctx, opts)
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) || (exec != nil && exec.ExitCode == exitInterrupted) {
		return emitCancelled(cmd)
	}
	if err != nil || exec == nil {
		return emitIOFailure(cmd, ioMsg)
	}
	if exec.ExitCode == exitError {
		_, _ = fmt.Fprintln(os.Stderr, ioMsg)
	}
	return emitResult(exec.ExitCode, commandResult{
		Command: cmd, Status: exec.Status, Completeness: exec.Completeness, Limitations: exec.Limitations, Details: exec.Details,
	})
}

func runEngineMirrorManifest(args []string) int {
	const cmd = "engine mirror-manifest"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	mirrorBaseFlag := fs.String("mirror-base", provisioning.DefaultEngineMirrorBase, "mirror base URL")
	outFlag := fs.String("out", "", "optional output JSON file path (writes to stdout if omitted)")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{}); !ok {
		return code
	}
	base, ok := provisioning.ValidateEngineMirrorBase(*mirrorBaseFlag)
	if !ok {
		return emitArgumentError(cmd, "invalid --mirror-base URL")
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(provisioning.BuildTier2MirrorManifest(base)); err != nil {
		return emitIOError(cmd, err)
	}
	if flagWasSet(fs, "out") {
		outPath := strings.TrimSpace(*outFlag)
		if outPath == "" {
			return emitArgumentError(cmd, "--out cannot be empty")
		}
		absOut, err := preserveLinkPath(outPath)
		if err != nil {
			return emitIOError(cmd, err)
		}
		if err := evidence.AtomicBytes(absOut, buf.Bytes()); err != nil {
			return emitIOError(cmd, err)
		}
		return exitOK
	}
	if _, err := os.Stdout.Write(buf.Bytes()); err != nil {
		return emitIOError(cmd, err)
	}
	return exitOK
}
