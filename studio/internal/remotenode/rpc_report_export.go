package remotenode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"inferyard/internal/analysis"
	"inferyard/internal/bundles"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/reporting"
	"inferyard/studio/internal/remote"
)

var validReportIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]{0,127}$`)

func validReportID(id string) bool {
	return id != "." && id != ".." && validReportIDPattern.MatchString(id)
}

type reportExportRequest struct {
	stateDir           string
	runPath            string
	runPaths           []string
	reportPath         string
	out                string
	fromJobRecords     bool
	allowedInputRoots  []string
	allowedOutputRoots []string
}

func (a *Agent) handleReportExport(ctx context.Context, rawParams json.RawMessage) (any, *remote.RPCError) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return nil, cancelledRPCError()
	}
	params, rpcErr := decodeRPCParamsObject(rawParams)
	if rpcErr != nil {
		return nil, rpcErr
	}
	req, rpcErr := a.buildReportExportRequest(params)
	if rpcErr != nil {
		return nil, rpcErr
	}
	return exportReportDirect(ctx, req)
}

func (a *Agent) buildReportExportRequest(params map[string]any) (reportExportRequest, *remote.RPCError) {
	runPath, _ := params["run_path"].(string)
	runPaths := coerceReportStringList(params["run_paths"])
	reportPath, _ := params["report_path"].(string)
	outPath, _ := params["out"].(string)
	fromJobRecords := false

	hasDirect := runPath != "" || len(runPaths) > 0 || reportPath != ""
	if !hasDirect {
		var rpcErr *remote.RPCError
		reportPath, runPaths, fromJobRecords, rpcErr = a.resolveReportIDSource(params)
		if rpcErr != nil {
			return reportExportRequest{}, rpcErr
		}
	}
	currentWS, _ := loadWorkspaces(a.creds.StateDir)
	var inputRoots []string
	if !fromJobRecords {
		inputRoots = []string{a.creds.StateDir, currentWS}
	}
	return reportExportRequest{
		stateDir:           a.creds.StateDir,
		runPath:            runPath,
		runPaths:           runPaths,
		reportPath:         reportPath,
		out:                outPath,
		fromJobRecords:     fromJobRecords,
		allowedInputRoots:  inputRoots,
		allowedOutputRoots: []string{filepath.Join(a.creds.StateDir, "reports"), filepath.Join(currentWS, "reports")},
	}, nil
}

func (a *Agent) resolveReportIDSource(params map[string]any) (string, []string, bool, *remote.RPCError) {
	rawID := params["remote_report_id"]
	if !isTruthyJSONValue(rawID) {
		rawID = params["report_id"]
	}
	idStr, ok := rawID.(string)
	if !ok {
		return "", nil, false, nil
	}
	if !validReportID(idStr) {
		return "", nil, false, &remote.RPCError{Code: "invalid_params", Message: "invalid report_id"}
	}
	candidate := filepath.Join(a.creds.StateDir, "reports", idStr)
	if isPlainRegularFile(filepath.Join(candidate, "studio.json")) {
		return candidate, nil, false, nil
	}
	if resolved := a.resolveJobRunPaths(idStr); len(resolved) > 0 {
		return "", resolved, true, nil
	}
	return candidate, nil, false, nil
}

func exportReportDirect(ctx context.Context, req reportExportRequest) (map[string]any, *remote.RPCError) {
	rawInputs, resolvedReport, rpcErr := resolveReportExportInputs(req)
	if rpcErr != nil {
		return nil, rpcErr
	}
	verifiedFromRaw := len(rawInputs) > 0
	doc, reportFile, rpcErr := executeReportExportIO(ctx, req, rawInputs, resolvedReport, verifiedFromRaw)
	if rpcErr != nil {
		return nil, rpcErr
	}
	sourcePaths := extractExportSourcePaths(doc, rawInputs, verifiedFromRaw)
	resumable, rerunnable := classifyReportRunPaths(sourcePaths)
	verification := "schema_only"
	if verifiedFromRaw {
		verification = "raw_evidence"
	}
	out := map[string]any{
		"report":               doc,
		"verified_from_raw":    verifiedFromRaw,
		"verification":         verification,
		"remote_run_paths":     sourcePaths,
		"resumable_run_paths":  resumable,
		"rerunnable_run_paths": rerunnable,
	}
	if reportFile != "" {
		out["path"] = reportFile
	}
	if req.reportPath != "" && req.out == "" {
		overlayReportProvenance(out, req.reportPath)
	}
	return out, nil
}

func resolveReportExportInputs(req reportExportRequest) ([]string, string, *remote.RPCError) {
	candidates := req.runPaths
	if len(candidates) == 0 && req.runPath != "" {
		candidates = []string{req.runPath}
	}
	rawInputs := make([]string, 0, len(candidates))
	for _, p := range candidates {
		resolved, rpcErr := requireWithinAllowedRoots(p, req.allowedInputRoots, "run_path")
		if rpcErr != nil {
			return nil, "", rpcErr
		}
		rawInputs = append(rawInputs, resolved)
	}
	if (len(rawInputs) > 0) == (req.reportPath != "") {
		return nil, "", &remote.RPCError{
			Code:    "invalid_params",
			Message: "exactly one run_path/run_paths or report_path is required",
		}
	}
	resolvedReport := ""
	if req.reportPath != "" {
		var rpcErr *remote.RPCError
		resolvedReport, rpcErr = requireWithinAllowedRoots(req.reportPath, req.allowedInputRoots, "report_path")
		if rpcErr != nil {
			return nil, "", rpcErr
		}
	}
	return rawInputs, resolvedReport, nil
}

func executeReportExportIO(
	ctx context.Context, req reportExportRequest, rawInputs []string, resolvedReport string, verifiedFromRaw bool,
) (map[string]any, string, *remote.RPCError) {
	if !verifiedFromRaw && req.out == "" {
		return readExistingStudioReport(resolvedReport)
	}
	destination, ephemeral, rpcErr := resolveExportDestination(req)
	if rpcErr != nil {
		return nil, "", rpcErr
	}
	if ephemeral {
		defer removeEphemeralExportDir(req.stateDir, destination)
	}
	if verifiedFromRaw {
		doc, err := writeVerifiedRawReport(ctx, rawInputs, destination)
		if err != nil {
			return nil, "", mapReportExportError(ctx, err)
		}
		if ephemeral {
			return doc, "", nil
		}
		return doc, filepath.Join(destination, "studio.json"), nil
	}
	doc, err := copyExistingStudioReport(resolvedReport, destination)
	if err != nil {
		return nil, "", mapReportExportError(ctx, err)
	}
	if ephemeral {
		return doc, "", nil
	}
	return doc, filepath.Join(destination, "studio.json"), nil
}

func resolveExportDestination(req reportExportRequest) (string, bool, *remote.RPCError) {
	if req.out != "" {
		dest, rpcErr := requireWithinAllowedRoots(req.out, req.allowedOutputRoots, "out")
		return dest, false, rpcErr
	}
	return filepath.Join(req.stateDir, "reports", "export-"+randomHexID()), true, nil
}

func removeEphemeralExportDir(stateDir, target string) {
	if strings.TrimSpace(stateDir) == "" || strings.TrimSpace(target) == "" {
		return
	}
	base := filepath.Base(filepath.Clean(target))
	if !strings.HasPrefix(base, "export-") {
		return
	}
	_ = removeDirectChildDir(filepath.Join(stateDir, "reports"), target)
}

func readExistingStudioReport(resolvedReport string) (map[string]any, string, *remote.RPCError) {
	doc, err := reporting.ReadStudioReport(resolvedReport)
	if err != nil {
		return nil, "", mapReportExportError(context.Background(), err)
	}
	reportDir := resolvedReport
	if !isExistingDir(resolvedReport) {
		reportDir = filepath.Dir(resolvedReport)
	}
	return doc, filepath.Join(reportDir, "studio.json"), nil
}

func copyExistingStudioReport(resolvedReport, destination string) (map[string]any, error) {
	doc, err := reporting.ReadStudioReport(resolvedReport)
	if err != nil {
		return nil, err
	}
	raw, err := canonicaljson.MarshalCompact(doc)
	if err != nil {
		return nil, err
	}
	if err := reporting.WriteFiles(destination, []string{resolvedReport}, map[string][]byte{"studio.json": raw}); err != nil {
		return nil, err
	}
	return doc, nil
}

func writeVerifiedRawReport(ctx context.Context, sources []string, destination string) (map[string]any, error) {
	for _, src := range sources {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		res, err := analysis.VerifyRun(src)
		verified, _ := res.Details["verified"].(bool)
		if err != nil || res.ExitCode != 0 || !verified {
			return nil, errRawVerificationFailed
		}
	}
	written, err := reporting.WriteStudioReportContext(ctx, sources, destination)
	if err != nil {
		return nil, err
	}
	return written.Document, nil
}

var errRawVerificationFailed = errors.New("raw evidence verification failed")

func mapReportExportError(ctx context.Context, err error) *remote.RPCError {
	if (ctx != nil && ctx.Err() != nil) || errors.Is(err, context.Canceled) {
		return cancelledRPCError()
	}
	if errors.Is(err, errRawVerificationFailed) {
		return &remote.RPCError{Code: "invalid_params", Message: err.Error()}
	}
	if _, ok := errors.AsType[*evidence.ContractError](err); ok {
		return &remote.RPCError{Code: "invalid_params", Message: sanitizeOrFallback(err.Error(), "invalid RPC parameters")}
	}
	if _, ok := errors.AsType[*bundles.ContractError](err); ok {
		return &remote.RPCError{Code: "invalid_params", Message: sanitizeOrFallback(err.Error(), "invalid RPC parameters")}
	}
	return &remote.RPCError{
		Code:    "operation_failed",
		Message: sanitizeOrFallback(err.Error(), "operation_failed"),
	}
}

func requireWithinAllowedRoots(rawPath string, roots []string, label string) (string, *remote.RPCError) {
	resolved := resolvePathLikePython(rawPath)
	if roots == nil {
		return resolved, nil
	}
	for _, root := range roots {
		if root == "" {
			continue
		}
		resolvedRoot := resolvePathLikePython(root)
		if resolved != resolvedRoot && isPathStrictlyWithin(resolved, resolvedRoot) {
			return resolved, nil
		}
	}
	return "", &remote.RPCError{
		Code:    "invalid_params",
		Message: label + "_outside_allowed_roots",
	}
}

func coerceReportStringList(raw any) []string {
	switch list := raw.(type) {
	case []string:
		return append([]string(nil), list...)
	case []any:
		out := make([]string, 0, len(list))
		for _, item := range list {
			out = append(out, fmt.Sprint(item))
		}
		return out
	default:
		return nil
	}
}

func isTruthyJSONValue(v any) bool {
	if v == nil {
		return false
	}
	switch x := v.(type) {
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case []string:
		return len(x) > 0
	case bool:
		return x
	default:
		return true
	}
}

func (a *Agent) resolveJobRunPaths(reportID string) []string {
	jobFile := filepath.Join(a.creds.StateDir, "jobs", reportID, "job.json")
	if doc, err := readExistingJSONMap(jobFile); err == nil && doc != nil {
		if paths := extractJobRunPaths(doc); len(paths) > 0 {
			return paths
		}
	}
	resultsDir := filepath.Join(a.creds.StateDir, "jobs", reportID, "results")
	if !isExistingDir(resultsDir) {
		return nil
	}
	return iterJobRunDirs(resultsDir, 0)
}

func extractBatchRunDirs(doc map[string]any) []string {
	res, ok := doc["result"].(map[string]any)
	if !ok {
		return nil
	}
	details, ok := res["details"].(map[string]any)
	if !ok {
		return nil
	}
	runs, ok := details["runs"].([]any)
	if !ok {
		return nil
	}
	batch := make([]string, 0, len(runs))
	for _, item := range runs {
		if p, okStr := item.(string); okStr && isExistingDir(p) {
			batch = append(batch, p)
		}
	}
	return batch
}

func extractJobRunPaths(doc map[string]any) []string {
	if batch := extractBatchRunDirs(doc); len(batch) > 0 {
		return batch
	}
	raw, _ := doc["evidence_dir"].(string)
	if raw == "" {
		raw, _ = doc["run_path"].(string)
	}
	if raw == "" {
		return nil
	}
	if isPlainRegularFile(filepath.Join(raw, "inputs.json")) || isPlainRegularFile(filepath.Join(raw, "manifest.json")) {
		return []string{raw}
	}
	if isExistingDir(raw) {
		return iterJobRunDirs(raw, 0)
	}
	return nil
}

func iterJobRunDirs(dir string, depth int) []string {
	return iterJobRunDirsWithMarkers(dir, depth, []string{"inputs.json"})
}

func iterJobRunDirsWithMarkers(dir string, depth int, markers []string) []string {
	if !isExistingDir(dir) || isSymlinkPath(dir) {
		return nil
	}
	for _, marker := range markers {
		if isPlainRegularFile(filepath.Join(dir, marker)) {
			return []string{dir}
		}
	}
	if depth >= 3 {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, ent := range entries {
		if !ent.IsDir() || ent.Type()&os.ModeSymlink != 0 {
			continue
		}
		out = append(out, iterJobRunDirsWithMarkers(filepath.Join(dir, ent.Name()), depth+1, markers)...)
	}
	return out
}
