package main

import (
	"flag"
	"fmt"
	"os"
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
	jsonFlag := fs.Bool("json", false, "emit JSON result")

	if code, ok := parseFlagSet(fs, cmd, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		return emitArgumentError(cmd, "unexpected positional arguments")
	}
	if code, ok := rejectExplicitFalseFlags(
		fs, cmd,
		boolFlagCheck{"dry-run", dryRunFlag},
		boolFlagCheck{"yes", yesFlag},
		boolFlagCheck{"json", jsonFlag},
	); !ok {
		return code
	}

	hasWS := flagWasSet(fs, "workspace")
	hasMX := flagWasSet(fs, "matrix-dir")
	if hasWS && hasMX {
		return emitArgumentError(cmd, "--workspace and --matrix-dir are mutually exclusive")
	}

	opts := cleanup.Options{
		Scope:  strings.TrimSpace(*scopeFlag),
		DryRun: *dryRunFlag,
		Yes:    *yesFlag,
	}
	if hasWS {
		if strings.TrimSpace(*workspaceFlag) == "" {
			return emitArgumentError(cmd, "--workspace must not be empty")
		}
		absWS, err := preserveLinkPath(*workspaceFlag)
		if err != nil {
			return emitExecIOError(cmd)
		}
		opts.Workspace = absWS
	}
	if hasMX {
		if strings.TrimSpace(*matrixDirFlag) == "" {
			return emitArgumentError(cmd, "--matrix-dir must not be empty")
		}
		absMX, err := preserveLinkPath(*matrixDirFlag)
		if err != nil {
			return emitExecIOError(cmd)
		}
		opts.MatrixDir = absMX
	}

	res, err := cleanup.Run(opts)
	if err != nil {
		if be, ok := cleanup.IsBlocked(err); ok {
			_, _ = fmt.Fprintf(os.Stderr, "%s blocked (%s): %s\n", cmd, be.Code, be.Message)
			details := map[string]any{"reason": be.Code}
			if strings.TrimSpace(be.Message) != "" {
				details["message"] = be.Message
			}
			if strings.TrimSpace(be.Field) != "" {
				details["field"] = be.Field
			}
			return emitResult(exitBlocked, commandResult{
				Command:      cmd,
				Status:       "blocked",
				Completeness: "incomplete",
				Limitations:  []string{be.Code},
				Details:      details,
			})
		}
		return emitIOError(cmd, err)
	}

	status := "cleaned"
	if res.DryRun {
		status = "dry_run"
	}
	return emitOK(cmd, status, res.ToDetails())
}
