package main

import (
	"flag"
	"fmt"
	"strings"

	"inferyard/internal/cleanup"
)

func cmdClean(args []string) int {
	const cmd = "clean"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	workspaceFlag := fs.String("workspace", "", "InferYard workspace directory (default: ~/.inferyard/workspace)")
	matrixDirFlag := fs.String("matrix-dir", "", "matrix output directory to clean (mutually exclusive with --workspace)")
	scopeFlag := fs.String("scope", cleanup.ScopeIntermediates, "cleanup scope: intermediates (default) or all")
	dryRunFlag := fs.Bool("dry-run", false, "preview targets and reclaimable bytes without deleting anything")
	yesFlag := fs.Bool("yes", false, "confirm destructive cleanup (required for --scope all unless --dry-run)")
	fs.Bool("json", false, "emit JSON result")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{noFalse: []string{"dry-run", "yes", "json"}}); !ok {
		return code
	}
	hasWS, hasMX := flagWasSet(fs, "workspace"), flagWasSet(fs, "matrix-dir")
	if hasWS && hasMX {
		return emitArgumentError(cmd, "--workspace and --matrix-dir are mutually exclusive")
	}
	opts := cleanup.Options{Scope: strings.TrimSpace(*scopeFlag), DryRun: *dryRunFlag, Yes: *yesFlag}
	var err error
	if hasWS {
		if strings.TrimSpace(*workspaceFlag) == "" {
			return emitArgumentError(cmd, "--workspace must not be empty")
		}
		if opts.Workspace, err = preserveLinkPath(*workspaceFlag); err != nil {
			return emitIOFailure(cmd, "")
		}
	}
	if hasMX {
		if strings.TrimSpace(*matrixDirFlag) == "" {
			return emitArgumentError(cmd, "--matrix-dir must not be empty")
		}
		if opts.MatrixDir, err = preserveLinkPath(*matrixDirFlag); err != nil {
			return emitIOFailure(cmd, "")
		}
	}
	res, err := cleanup.Run(opts)
	if err != nil {
		if be, ok := cleanup.IsBlocked(err); ok {
			details := map[string]any{"reason": be.Code}
			if strings.TrimSpace(be.Message) != "" {
				details["message"] = be.Message
			}
			if strings.TrimSpace(be.Field) != "" {
				details["field"] = be.Field
			}
			return emitFailure(cmd, exitBlocked, "blocked", be.Code, fmt.Sprintf("%s blocked (%s): %s", cmd, be.Code, be.Message), details)
		}
		return emitIOError(cmd, err)
	}
	status := "cleaned"
	if res.DryRun {
		status = "dry_run"
	}
	return emitOK(cmd, status, res.ToDetails())
}
