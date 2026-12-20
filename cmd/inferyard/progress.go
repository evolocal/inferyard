package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/progress"
)

func runProgress(args []string) int {
	fs := flag.NewFlagSet("progress", flag.ContinueOnError)
	workspaceFlag := fs.String("workspace", "", "initialized onboarding workspace directory (required)")
	resultsFlag := fs.String("results", "", "optional results root directory override")
	reportsFlag := fs.String("reports", "", "optional reports root directory override")
	if code, ok := parseFlags(fs, "progress", args, flagSpec{}); !ok {
		return normalizeProgressExit(code)
	}
	workspace := canonicalPath(*workspaceFlag)
	if workspace == "" {
		return normalizeProgressExit(emitArgumentError("progress", "--workspace is required"))
	}
	doc, err := progress.InspectWorkspace(context.Background(), progress.InspectOptions{
		Workspace: workspace, Results: canonicalPath(*resultsFlag), Reports: canonicalPath(*reportsFlag),
	})
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return normalizeProgressExit(emitCancelled("progress"))
		}
		return normalizeProgressExit(emitFailure("progress", exitBlocked, "blocked", "workspace_artifact_unreadable", "progress blocked: workspace_artifact_unreadable", nil))
	}
	raw, err := canonicaljson.MarshalCompact(doc)
	if err != nil {
		_ = emitFailure("progress", exitBlocked, "error", "tool_internal_error", "internal tool error: "+err.Error(), map[string]any{"detail": err.Error()})
		return exitBlocked
	}
	if _, err := os.Stdout.Write(raw); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "write result: %v\n", err)
		return exitBlocked
	}
	return exitOK
}

func normalizeProgressExit(code int) int {
	if code == exitOK || code == exitInterrupted {
		return code
	}
	return exitBlocked
}
