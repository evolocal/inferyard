package remotenode

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"inferyard/internal/agentbench"
	"inferyard/internal/analysis"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/logging"
	"inferyard/internal/reporting"
	rt "inferyard/internal/runtime"
	"inferyard/studio/internal/remote"
)

var (
	validReportIDPattern     = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]{0,127}$`)
	errRawVerificationFailed = errors.New("raw evidence verification failed")
)

func (a *Agent) handleReportExport(ctx context.Context, rawParams json.RawMessage) (any, *remote.RPCError) {
	return catchRPC(func() any {
		ctx = ctxOrBg(ctx)
		checkCtxRPC(ctx)
		params := mustRPC(decodeRPCParamsObject(rawParams))
		runPath, reportPath, outPath, runPaths := stringField(params, "run_path"), stringField(params, "report_path"), stringField(params, "out"), coerceStrings(params["run_paths"])
		if runPath == "" && len(runPaths) == 0 && reportPath == "" {
			if rawID := firstNonEmptyString(params["remote_report_id"], params["report_id"]); rawID != "" {
				assertRPC(rawID != "." && rawID != ".." && validReportIDPattern.MatchString(rawID), "", "invalid report_id")
				cand := filepath.Join(a.creds.StateDir, "reports", rawID)
				if !isPlainRegularFile(filepath.Join(cand, "studio.json")) {
					if resolved := a.resolveJobRunPaths(rawID); len(resolved) > 0 {
						runPaths, cand = resolved, ""
					}
				}
				reportPath = cand
			}
		}
		curWS, _ := loadWorkspaces(a.dbRef, a.creds.StateDir)
		return mustRPC(exportReportDirect(ctx, runPath, runPaths, reportPath, outPath,
			[]string{a.creds.StateDir, curWS}, []string{filepath.Join(a.creds.StateDir, "reports"), filepath.Join(curWS, "reports")}))
	})
}

func exportReportDirect(ctx context.Context, runPath string, runPaths []string, reportPath, outPath string, inRoots, outRoots []string) (map[string]any, *remote.RPCError) {
	return catchRPC(func() map[string]any {
		if len(runPaths) == 0 && runPath != "" {
			runPaths = []string{runPath}
		}
		rawInputs := mapSlice(runPaths, func(p string) string { return reqWithinAllowedRoots(p, inRoots, "run_path") })
		assertRPC((len(rawInputs) > 0) != (reportPath != ""), "", "exactly one run_path/run_paths or report_path is required")
		verifiedFromRaw := len(rawInputs) > 0
		var doc map[string]any
		var reportFile, dest string
		if outPath != "" {
			dest = reqWithinAllowedRoots(outPath, outRoots, "out")
			reportFile = filepath.Join(dest, "studio.json")
		}
		err := catchErr(func() {
			if verifiedFromRaw {
				for _, src := range rawInputs {
					res, vErr := analysis.VerifyRun(src)
					check(ctx.Err())
					if v, _ := res.Details["verified"].(bool); vErr != nil || res.ExitCode != 0 || !v {
						check(errRawVerificationFailed)
					}
				}
				if dest == "" {
					doc = must(reporting.BuildStudioReportContext(ctx, rawInputs))
				} else {
					doc = must(reporting.WriteStudioReportContext(ctx, rawInputs, dest)).Document
				}
				return
			}
			resolvedReport := reqWithinAllowedRoots(reportPath, inRoots, "report_path")
			doc = must(reporting.ReadStudioReport(resolvedReport))
			if dest == "" {
				reportFile = filepath.Join(pick(isExistingDir(resolvedReport), resolvedReport, filepath.Dir(resolvedReport)), "studio.json")
			} else {
				check(reporting.WriteFiles(dest, []string{resolvedReport}, map[string][]byte{"studio.json": must(canonicaljson.MarshalCompact(doc))}))
			}
		})
		if err != nil {
			if re, ok := errors.AsType[*remote.RPCError](err); ok {
				checkRPC(re)
			}
			checkRPC(pick(errors.Is(err, errRawVerificationFailed), rpcErrInvalid(err.Error()), mapJobPrepareError(ctx, err)))
		}
		sourcePaths := slices.Clone(rawInputs)
		if !verifiedFromRaw {
			for _, run := range extractAnyMapSlice(doc["runs"]) {
				if p := stringField(subMap(run, "source"), "path"); p != "" {
					sourcePaths = append(sourcePaths, p)
				}
			}
		}
		resumable, rerunnable := classifyReportRunPaths(sourcePaths)
		out := map[string]any{
			"report": doc, "verified_from_raw": verifiedFromRaw, "verification": pick(verifiedFromRaw, "raw_evidence", "schema_only"),
			"remote_run_paths": sourcePaths, "resumable_run_paths": resumable, "rerunnable_run_paths": rerunnable,
		}
		setNonEmpty(out, "path", reportFile)
		if reportPath != "" && outPath == "" {
			provPath := filepath.Join(reportPath, "provenance.json")
			if prov, pErr := readExistingJSONMap(provPath); pErr != nil {
				logging.Component("remotenode").Debug("remotenode_report_provenance_read_failed", "path", provPath, "error", pErr)
			} else if len(prov) > 0 {
				if prov["verified_from_raw"] == true && len(sourcePaths) > 0 && !slices.ContainsFunc(sourcePaths, func(p string) bool { return !isExistingDir(p) }) {
					out["verified_from_raw"], out["verification"] = true, "raw_evidence"
				}
				setNonEmpty(out, "exclusivity", stringField(prov, "exclusivity"))
			}
		}
		return out
	})
}

func reqWithinAllowedRoots(rawPath string, roots []string, label string) string {
	resolved := resolvePathLikePython(rawPath)
	assertRPC(roots == nil || slices.ContainsFunc(roots, func(root string) bool {
		return root != "" && isPathStrictlyWithin(resolved, resolvePathLikePython(root))
	}), "", label+"_outside_allowed_roots")
	return resolved
}

func (a *Agent) resolveJobRunPaths(reportID string) []string {
	if a.jobs != nil {
		if doc := a.jobs.readNormalizedJob(reportID); doc != nil {
			var batch []string
			for _, p := range coerceStrings(subMap(subMap(doc, "result"), "details")["runs"]) {
				if isExistingDir(p) {
					batch = append(batch, p)
				}
			}
			if len(batch) > 0 {
				return batch
			}
			if raw := firstNonEmptyString(doc["evidence_dir"], doc["run_path"]); raw != "" {
				if isPlainRegularFile(filepath.Join(raw, "inputs.json")) || isPlainRegularFile(filepath.Join(raw, "manifest.json")) {
					return []string{raw}
				}
				return findJobRunDirs(raw, 0)
			}
		}
	}
	return findJobRunDirs(filepath.Join(a.creds.StateDir, jobsDirName, reportID, "results"), 0)
}

func findJobRunDirs(dir string, depth int) []string {
	if !isExistingDir(dir) || isSymlinkPath(dir) {
		return nil
	}
	if isPlainRegularFile(filepath.Join(dir, "inputs.json")) {
		return []string{dir}
	}
	if depth >= 3 {
		return nil
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		logging.Component("remotenode").Debug("remotenode_find_job_runs_readdir_failed", "dir", dir, "error", err)
		return nil
	}
	var out []string
	for _, e := range ents {
		if child := filepath.Join(dir, e.Name()); isExistingDir(child) && !isSymlinkPath(child) {
			out = append(out, findJobRunDirs(child, depth+1)...)
		}
	}
	return out
}

func classifyReportRunPaths(paths []string) ([]string, []string) {
	resumable, rerunnable := []string{}, []string{}
	for _, raw := range paths {
		if !isExistingDir(raw) {
			continue
		}
		manifestPath := filepath.Join(raw, "manifest.json")
		if isPlainRegularFile(manifestPath) {
			if mDoc, mErr := readExistingJSONMap(manifestPath); mErr != nil {
				logging.Component("remotenode").Debug("remotenode_run_manifest_read_failed", "path", manifestPath, "error", mErr)
			} else if stringField(mDoc, "kind") == agentbench.ManifestKind {
				continue
			}
			if trial, err := analysis.ReadTrial(raw, analysis.ReadTrialOptions{}); err == nil && trial != nil &&
				stringField(trial.Run, "execution_mode") == "single" && stringField(trial.Run, "kind") == "run" {
				rerunnable = append(rerunnable, raw)
			}
		}
		if ok, err := catchVal(func() bool {
			mustErr(filepath.Base(filepath.Dir(raw)) == "runs", "")
			batchRoot := filepath.Dir(filepath.Dir(raw))
			meta := must(readExistingJSONMap(filepath.Join(batchRoot, "batch.json")))
			mustErr(len(meta) > 0, "")
			state := must(rt.OpenOrCreateBatchStateWithOptions(rt.BatchOpenOptions{OutputRoot: resolvePathLikePython(batchRoot), Diagnostic: boolField(meta, "diagnostic")}))
			dec := must(rt.NextTrialSelection(state.Plan, must(rt.LoadPlanHistory(state)), rt.HandoffOptions{Workloads: state.Workloads}))
			return dec.State == "resume_required" && dec.InterruptedRun != nil && resolvePathLikePython(dec.InterruptedRun.Path) == resolvePathLikePython(raw)
		}); err == nil && ok {
			resumable = append(resumable, raw)
		}
	}
	return resumable, rerunnable
}
