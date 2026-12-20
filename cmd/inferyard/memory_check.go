package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"

	"inferyard/internal/platforms"
)

type intSliceFlag []int

func (s *intSliceFlag) String() string {
	parts := make([]string, len(*s))
	for i, n := range *s {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, ",")
}

func (s *intSliceFlag) Set(raw string) error {
	n, err := strconv.Atoi(raw)
	if err != nil {
		return fmt.Errorf("invalid integer %q", raw)
	}
	*s = append(*s, n)
	return nil
}

func resolveExplicitPath(raw string) string {
	if raw == "" {
		return canonicalPath(".")
	}
	return canonicalPath(raw)
}

func runMemoryCheck(args []string) int {
	const cmd = "memory-check"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	var protectPIDs intSliceFlag
	fs.Var(&protectPIDs, "protect-pid", "process ID to mark as protected (repeatable positive integer)")
	outFlag := fs.String("out", "", "save diagnostic JSON to a new directory")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{}); !ok {
		return code
	}
	for _, pid := range protectPIDs {
		if pid <= 0 {
			return emitArgumentError(cmd, "protected PID must be positive")
		}
	}
	outDir := ""
	if flagWasSet(fs, "out") {
		outDir = resolveExplicitPath(*outFlag)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	exec, err := platforms.RunMemoryCheck(ctx, platforms.MemoryCheckOptions{ProtectPIDs: []int(protectPIDs), OutDir: outDir})
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return emitCancelled(cmd)
	}
	if err != nil {
		return emitCmdError(cmd, err, cmdErrCfg{rawIOStderr: true, unknownBlocked: true})
	}
	if exec == nil {
		return emitIOError(cmd, errors.New("empty memory-check result"))
	}
	if exec.ExitCode == exitError {
		_, _ = fmt.Fprintln(os.Stderr, "local input/output error; check file accessibility")
	}
	var evDir *string
	if exec.EvidenceDir != "" {
		dir := exec.EvidenceDir
		evDir = &dir
	}
	return emitResult(exec.ExitCode, commandResult{
		Command: cmd, Status: exec.Status, Completeness: exec.Completeness,
		EvidenceDir: evDir, Limitations: exec.Limitations, Details: exec.Details,
	})
}
