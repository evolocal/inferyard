package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"inferyard/internal/evidence"
	"inferyard/internal/reporting"
)

type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func runVerify(args []string) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	targetPath := fs.String("path", "", "artifact directory or file to verify (required)")
	var sourceRoots stringSliceFlag
	fs.Var(&sourceRoots, "source-root", "remap source path OLD=NEW (repeatable)")
	if code, ok := parseFlagSet(fs, "verify", args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		return emitArgumentError("verify", "unexpected positional arguments")
	}
	target := canonicalPath(*targetPath)
	if target == "" {
		return emitArgumentError("verify", "--path is required")
	}
	return dispatchVerify(target, []string(sourceRoots))
}

func acceptsSourceRoots(kinds map[string]bool) bool {
	for k := range kinds {
		if k != "comparison" && k != "engine-comparison" {
			return false
		}
	}
	return len(kinds) > 0
}

func isRelativeTo(path, base string) bool {
	rel, err := filepath.Rel(base, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func parseVerifySourceRoots(values []string) ([][2]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	roots := make([][2]string, 0, len(values))
	for _, entry := range values {
		oldRaw, newRaw, ok := strings.Cut(entry, "=")
		if !ok || oldRaw == "" || newRaw == "" {
			return nil, &evidence.ContractError{Field: "source_root", Reason: "expected OLD=NEW"}
		}
		resolvedOld, err := evidence.ResolvePath(oldRaw)
		if err != nil {
			return nil, err
		}
		resolvedNew, err := evidence.ResolvePath(newRaw)
		if err != nil {
			return nil, err
		}
		for _, prev := range roots {
			if isRelativeTo(resolvedOld, prev[0]) || isRelativeTo(prev[0], resolvedOld) {
				return nil, &evidence.ContractError{Field: "source_root", Reason: "overlapping source roots"}
			}
		}
		roots = append(roots, [2]string{resolvedOld, resolvedNew})
	}
	return roots, nil
}

func cloneTopMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m)+1)
	for k, v := range m {
		out[k] = v
	}
	return out
}

func runReport(args []string) int {
	if hasHelpFlag(args) {
		_, _ = fmt.Fprintln(os.Stdout, "usage: inferyard report --runs <path...> --out <dir>")
		return exitOK
	}
	var runs []string
	var outDir string
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--runs":
			i++
			start := len(runs)
			for i < len(args) && !strings.HasPrefix(args[i], "--") {
				runs = append(runs, args[i])
				i++
			}
			i--
			if len(runs) == start {
				return emitArgumentError("report", "--runs requires at least one path")
			}
		case strings.HasPrefix(args[i], "--runs="):
			val := strings.TrimPrefix(args[i], "--runs=")
			if val == "" {
				return emitArgumentError("report", "--runs requires a non-empty path")
			}
			runs = append(runs, val)
		case args[i] == "--out":
			if i+1 >= len(args) {
				return emitArgumentError("report", "--out requires a directory path")
			}
			i++
			outDir = args[i]
		case strings.HasPrefix(args[i], "--out="):
			outDir = strings.TrimPrefix(args[i], "--out=")
		default:
			return emitArgumentError("report", "unexpected argument: "+args[i])
		}
	}
	if len(runs) == 0 {
		return emitArgumentError("report", "--runs is required")
	}
	outPath := canonicalPath(outDir)
	if outPath == "" {
		return emitArgumentError("report", "--out is required")
	}
	resolvedRuns := make([]string, len(runs))
	for i, r := range runs {
		resolvedRuns[i] = canonicalPath(r)
	}
	res, err := reporting.WriteStudioReport(resolvedRuns, outPath)
	if err != nil {
		return handleContractOrIOError("report", err)
	}
	return emitResult(exitOK, commandResult{
		Command:      "report",
		Status:       "generated",
		Completeness: "complete",
		EvidenceDir:  &outPath,
		Limitations:  res.Limitations,
		Details:      res.Details,
	})
}

func stringSliceFromAny(v any) []string {
	raw, ok := v.([]any)
	if !ok {
		if ss, ok := v.([]string); ok && ss != nil {
			return ss
		}
		return []string{}
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
