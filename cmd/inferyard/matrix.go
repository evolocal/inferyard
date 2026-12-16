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

	"inferyard/internal/matrix"
)

func runMatrix(args []string) int {
	if len(args) == 0 {
		return emitArgumentError("matrix", "expected subcommand: run")
	}
	if isHelpArg(args[0]) {
		_, _ = fmt.Fprintln(os.Stdout, "usage: inferyard matrix <run> [options]")
		return exitOK
	}
	switch args[0] {
	case "run":
		return runMatrixRun(args[1:])
	default:
		return emitArgumentError("matrix", "unknown subcommand: "+args[0])
	}
}

func runMatrixRun(args []string) int {
	const cmd = "matrix run"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	planFlag := fs.String("plan", "", "path to matrix_plan JSON file (required)")
	outFlag := fs.String("out", "", "new directory, or the same one to resume (required)")
	reportsRootFlag := fs.String("reports-root", "", "optional Studio shared reports root to mirror report/studio.json into")
	pruneRawFlag := fs.Bool("prune-raw", false, "prune raw smoke/, trials/, and .node-state/ after a complete matrix run")
	jsonFlag := fs.Bool("json", false, "emit JSON result")
	if code, ok := parseFlagSet(fs, cmd, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		return emitArgumentError(cmd, "unexpected positional arguments")
	}
	if code, ok := rejectExplicitFalseFlags(fs, cmd, boolFlagCheck{"json", jsonFlag}, boolFlagCheck{"prune-raw", pruneRawFlag}); !ok {
		return code
	}
	if !flagWasSet(fs, "plan") {
		return emitArgumentError(cmd, "--plan is required")
	}
	if !flagWasSet(fs, "out") {
		return emitArgumentError(cmd, "--out is required")
	}

	resolvedPlan, err := resolveExecPath(*planFlag)
	if err != nil {
		return emitExecIOError(cmd)
	}
	resolvedOut, err := resolveExecPath(*outFlag)
	if err != nil {
		return emitExecIOError(cmd)
	}

	publishReportsRoot := ""
	if flagWasSet(fs, "reports-root") {
		if trimmed := strings.TrimSpace(*reportsRootFlag); trimmed != "" {
			resolvedReports, rErr := resolveExecPath(trimmed)
			if rErr != nil {
				return emitExecIOError(cmd)
			}
			publishReportsRoot = resolvedReports
		}
	} else if !isUnderTempDir(resolvedOut) {
		publishReportsRoot = defaultStudioReportsRoot()
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	ver := strings.TrimPrefix(strings.TrimSpace(version), "v")
	code, env, err := matrix.ExecuteMatrixRun(ctx, matrix.ExecuteOptions{
		PlanPath:           resolvedPlan,
		OutDir:             resolvedOut,
		Version:            ver,
		Stderr:             os.Stderr,
		PublishReportsRoot: publishReportsRoot,
		PruneRaw:           *pruneRawFlag,
	})
	if err != nil {
		return handleExecutionError(cmd, err)
	}
	var det any
	if len(env.Details) > 0 {
		det = env.Details
	}
	return emitResult(code, commandResult{
		Command:      env.Command,
		Status:       env.Status,
		Completeness: env.Completeness,
		EvidenceDir:  env.EvidenceDir,
		Limitations:  env.Limitations,
		Details:      det,
	})
}

func isUnderTempDir(p string) bool {
	tmpDir := filepath.Clean(os.TempDir())
	if resolved, err := filepath.EvalSymlinks(tmpDir); err == nil {
		tmpDir = filepath.Clean(resolved)
	}
	clean := filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		clean = filepath.Clean(resolved)
	}
	rel, err := filepath.Rel(tmpDir, clean)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func defaultStudioReportsRoot() string {
	if cfgDir, err := os.UserConfigDir(); err == nil && strings.TrimSpace(cfgDir) != "" {
		settingsPath := filepath.Join(cfgDir, "InferYard Studio", "settings.json")
		if raw, rErr := os.ReadFile(settingsPath); rErr == nil {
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
