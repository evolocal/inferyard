package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"inferyard/internal/evidence"
	"inferyard/internal/matrix"
)

func runMatrix(args []string) int {
	return dispatchSubcommand("matrix", args, "run", map[string]func([]string) int{"run": runMatrixRun})
}

func runMatrixRun(args []string) int {
	const cmd = "matrix run"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	planFlag := fs.String("plan", "", "path to matrix_plan JSON file (required)")
	outFlag := fs.String("out", "", "new directory, or the same one to resume (required)")
	reportsRootFlag := fs.String("reports-root", "", "optional Studio shared reports root to mirror report/studio.json into")
	pruneRawFlag := fs.Bool("prune-raw", false, "prune raw smoke/, trials/, and .node-state/ after a complete matrix run")
	fs.Bool("json", false, "emit JSON result")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{required: []string{"plan", "out"}, noFalse: []string{"json", "prune-raw"}}); !ok {
		return code
	}
	resolvedPlan, err := evidence.ResolvePath(*planFlag)
	if err != nil {
		return emitIOFailure(cmd, "")
	}
	resolvedOut, err := evidence.ResolvePath(*outFlag)
	if err != nil {
		return emitIOFailure(cmd, "")
	}
	publishReportsRoot := ""
	if flagWasSet(fs, "reports-root") {
		if trimmed := strings.TrimSpace(*reportsRootFlag); trimmed != "" {
			if publishReportsRoot, err = evidence.ResolvePath(trimmed); err != nil {
				return emitIOFailure(cmd, "")
			}
		}
	} else if !isUnderTempDir(resolvedOut) {
		publishReportsRoot = defaultStudioReportsRoot()
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	code, env, err := matrix.ExecuteMatrixRun(ctx, matrix.ExecuteOptions{
		PlanPath: resolvedPlan, OutDir: resolvedOut, Version: effectiveVersion(),
		Stderr: os.Stderr, PublishReportsRoot: publishReportsRoot, PruneRaw: *pruneRawFlag,
	})
	if err != nil {
		return emitCmdError(cmd, err, cmdErrCfg{})
	}
	var det any
	if len(env.Details) > 0 {
		det = env.Details
	}
	return emitResult(code, commandResult{
		Command: env.Command, Status: env.Status, Completeness: env.Completeness,
		EvidenceDir: env.EvidenceDir, Limitations: env.Limitations, Details: det,
	})
}

func runMCP(args []string) int {
	const cmd = "mcp"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	if code, ok := parseFlags(fs, cmd, args, flagSpec{}); !ok {
		return code
	}
	if err := matrix.NewMCPServer(effectiveVersion()).Serve(os.Stdin, os.Stdout); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "mcp server error: %v\n", err)
		return exitError
	}
	return exitOK
}

func isUnderTempDir(p string) bool {
	tmpDir := filepath.Clean(os.TempDir())
	if r, err := filepath.EvalSymlinks(tmpDir); err == nil {
		tmpDir = filepath.Clean(r)
	}
	clean := filepath.Clean(p)
	if r, err := filepath.EvalSymlinks(clean); err == nil {
		clean = filepath.Clean(r)
	}
	rel, err := filepath.Rel(tmpDir, clean)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func defaultStudioReportsRoot() string {
	if cfgDir, err := os.UserConfigDir(); err == nil && strings.TrimSpace(cfgDir) != "" {
		if raw, rErr := os.ReadFile(filepath.Join(cfgDir, "InferYard Studio", "settings.json")); rErr == nil {
			var settings struct {
				WorkspaceRoot string `json:"workspace_root"`
				ReportsRoot   string `json:"reports_root"`
			}
			if json.Unmarshal(raw, &settings) == nil {
				if r := strings.TrimSpace(settings.ReportsRoot); r != "" {
					return canonicalPath(r)
				}
				if ws := strings.TrimSpace(settings.WorkspaceRoot); ws != "" {
					return filepath.Join(canonicalPath(ws), "reports")
				}
			}
		}
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return filepath.Join(home, ".inferyard", "workspace", "reports")
	}
	return ""
}
