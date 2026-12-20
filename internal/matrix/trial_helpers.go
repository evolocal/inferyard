package matrix

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/engine"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/platforms"
	"inferyard/internal/preparation"
	"inferyard/internal/reporting"
	rt "inferyard/internal/runtime"
)

const dirtyRecoveryNote = "node_replaced_service_process"

// MetricsFromReport projects the single Studio run of a one-bundle job; missing values stay nil.
func MetricsFromReport(document map[string]any) map[string]any {
	runs, ok := asSliceOfMaps(document["runs"])
	if !ok || len(runs) != 1 {
		return map[string]any{}
	}
	dashboard := asMap(runs[0]["dashboard"])
	quality := asMap(dashboard["quality"])
	throughput := asMap(dashboard["throughput"])
	denom, denomOK := strictInt64(quality["denominator"])
	var passedVal, totalVal any
	if denomOK && denom > 0 {
		passedVal = quality["numerator"]
		totalVal = denom
	}
	return map[string]any{
		"passed":                   passedVal,
		"total":                    totalVal,
		"decode_tokens_per_second": throughput["decode_tokens_per_second"],
		"output_tokens_per_second": throughput["output_tokens_per_second"],
		"peak_rss_bytes":           dashboard["sampled_peak_rss_bytes"],
	}
}

func resolveEngineFamily(params map[string]any) string {
	family := strings.ToLower(strings.TrimSpace(asString(params["engine_family"])))
	if family != "" {
		return family
	}
	rawPath := strings.TrimSpace(asString(params["engine_path"]))
	if rawPath == "" {
		return ""
	}
	inst := rawPath
	if info, err := os.Stat(rawPath); err == nil && info.IsDir() {
		inst = filepath.Join(rawPath, "installation.json")
	}
	if filepath.Base(inst) != "installation.json" {
		return ""
	}
	raw, err := os.ReadFile(inst)
	if err != nil {
		return ""
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(asString(doc["family"])))
}

// UnsupportedTrialReason reports pre-execution unsupported engine/parameter combinations.
func UnsupportedTrialReason(params map[string]any) string {
	fam := resolveEngineFamily(params)
	if args, ok := asStringSlice(params["extra_args"]); ok && len(args) > 0 {
		if fam == "mlx-lm" {
			if err := engines.ValidateFormalMLXExtraArgs(args); err != nil {
				return "mlx_lm_extra_args_unsupported"
			}
		}
		if caps, ok := engine.CapabilitiesOf(fam); ok && !caps.SupportsExtraArgs {
			return strings.ReplaceAll(fam, "-", "_") + "_extra_args_unsupported"
		}
	}
	return ""
}

// RecoveryFields mirrors node/dirty_recovery.py:recovery_fields.
// It confirms recovery of a dirty host lock only when the previously recorded server
// process (and any local_service workers) are confirmed gone, and the run targets a
// different process identity.
func RecoveryFields(
	statePath string,
	endpoint map[string]any,
	ticksFn func(int) (int64, error),
) (string, string) {
	if ticksFn == nil {
		ticksFn = platforms.ProcessStartTicks
	}
	resolved, err := rt.ResolveHostStatePath(statePath)
	if err != nil {
		return "", ""
	}
	statePath = resolved
	st, err := hostlock.ReadStateFile(statePath)
	if err != nil || st == nil || !st.Dirty || st.DirtyToken == "" {
		return "", ""
	}
	if endpoint != nil {
		epPID, ok1 := strictInt64(endpoint["server_pid"])
		epTicks, ok2 := strictInt64(endpoint["process_start_ticks"])
		if ok1 && ok2 && epPID == st.ServerPID && epTicks == st.ProcessStartTicks {
			return "", ""
		}
	}
	curTicks, tErr := ticksFn(int(st.ServerPID))
	if tErr == nil {
		if curTicks == st.ProcessStartTicks {
			return "", ""
		}
	} else if !isProcessGoneError(tErr) {
		return "", ""
	}
	if st.LocalService != nil {
		if err := rt.RequireGone(st.LocalService.Service, ticksFn); err != nil {
			return "", ""
		}
	}
	return st.DirtyToken, dirtyRecoveryNote
}

func isProcessGoneError(err error) bool {
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	var pe *evidence.PreflightError
	return errors.As(err, &pe) && pe.Code == "service_process_unavailable"
}

// BuildVerifiedReport verifies raw run evidence manifests and builds the studio.json v3
// document strictly in memory without writing temporary report files to disk.
func BuildVerifiedReport(ctx context.Context, runPaths []string) (map[string]any, error) {
	for _, runPath := range runPaths {
		lims, err := evidence.VerifyManifest(runPath)
		if err != nil {
			return nil, fmt.Errorf("raw evidence verification failed: %w", err)
		}
		for _, lim := range lims {
			if lim == "manifest_missing_unsealed_run" {
				return nil, errors.New("raw evidence verification failed")
			}
		}
	}
	return reporting.BuildStudioReportContext(ctx, runPaths)
}

// ExportVerifiedReport verifies raw run evidence manifests and writes <outDir>/studio.json.
func ExportVerifiedReport(ctx context.Context, runPaths []string, outDir string) (string, error) {
	for _, runPath := range runPaths {
		lims, err := evidence.VerifyManifest(runPath)
		if err != nil {
			return "", fmt.Errorf("raw evidence verification failed: %w", err)
		}
		for _, lim := range lims {
			if lim == "manifest_missing_unsealed_run" {
				return "", errors.New("raw evidence verification failed")
			}
		}
	}
	res, err := reporting.WriteStudioReportContext(ctx, runPaths, outDir)
	if err != nil {
		return "", err
	}
	return res.ReportPath, nil
}

func extractServiceParams(params map[string]any) map[string]any {
	keys := []string{
		"model_path", "model_name", "engine_path", "engine_name",
		"engine_family", "context_size", "gpu_layers", "extra_args",
	}
	out := make(map[string]any, len(keys))
	for _, k := range keys {
		if v, exists := params[k]; exists {
			out[k] = v
		}
	}
	return out
}

func resolveEndpointTarget(reusedEP *ServiceEndpoint) (int, *int, string, error) {
	if reusedEP == nil {
		port, err := allocateFreeLoopbackPort()
		return port, nil, "", err
	}
	port, err := urlParsePort(reusedEP.URL)
	if err != nil {
		return 0, nil, "", errors.New("invalid_reused_service_endpoint")
	}
	p := reusedEP.ServerPID
	return port, &p, reusedEP.ServedModel, nil
}

func mapJobFailure(ctx context.Context, err error) (TrialOutcome, error) {
	if errors.Is(err, context.Canceled) || (ctx != nil && ctx.Err() != nil) {
		return TrialOutcome{State: "cancelled"}, context.Canceled
	}
	msg := strings.TrimSpace(err.Error())
	if msg == "" {
		msg = "trial_failed"
	}
	return TrialOutcome{State: "failed", Reason: msg}, nil
}

func resolveInstallationForCandidate(ctx context.Context, params map[string]any, opsDir string) (string, error) {
	for _, cand := range []string{asString(params["installation"]), asString(params["engine_path"])} {
		if strings.TrimSpace(cand) == "" {
			continue
		}
		inst := cand
		if info, err := os.Stat(cand); err == nil && info.IsDir() {
			inst = filepath.Join(cand, "installation.json")
		}
		if filepath.Base(inst) == "installation.json" {
			if info, err := os.Stat(inst); err == nil && info.Mode().IsRegular() {
				return inst, nil
			}
		}
	}

	engPath := strings.TrimSpace(asString(params["engine_path"]))
	receiptRaw := strings.TrimSpace(asString(params["runtime_receipt"]))
	var exePath string
	var runtimeRoots []string
	if receiptRaw != "" {
		exePath = exeFromReceipt(receiptRaw)
	} else if info, err := os.Stat(engPath); err == nil && info.IsDir() {
		exePath = preparation.ResolveEngineDirBinary(engPath)
	} else if err == nil && info.Mode().IsRegular() {
		if filepath.Base(engPath) == "runtime-receipt.json" {
			exePath = exeFromReceipt(engPath)
		} else if foundRec := preparation.FindBinaryRuntimeReceipt(engPath); foundRec != "" {
			exePath = exeFromReceipt(foundRec)
		} else if venvRoot := engines.VenvRootFromExecutable(engPath); venvRoot != "" {
			parentInst := filepath.Join(filepath.Dir(venvRoot), "installation.json")
			if parentInstallationMatchesVenv(parentInst, asString(params["engine_family"]), engPath) {
				return parentInst, nil
			}
			exePath = filepath.Clean(engPath)
			runtimeRoots = []string{venvRoot}
		} else if resolved, rErr := evidence.ResolvePathStrict(engPath); rErr == nil {
			exePath = resolved
		}
	}
	if exePath == "" {
		return "", errors.New("engine_binary_not_found")
	}
	family := strings.TrimSpace(asString(params["engine_family"]))
	if family == "" {
		family = "llama-cpp"
	}
	instFile := filepath.Join(opsDir, "auto-installation", "installation.json")
	execRes, err := engines.InitInstallation(ctx, engines.InitInstallationOptions{
		Family:       family,
		Executable:   exePath,
		OutPath:      instFile,
		RuntimeRoots: runtimeRoots,
	})
	if err != nil {
		return "", err
	}
	if execRes == nil || execRes.ExitCode != 0 {
		reason := "engine_installation_init_failed"
		if execRes != nil && len(execRes.Limitations) > 0 && execRes.Limitations[0] != "" {
			reason = execRes.Limitations[0]
		}
		return "", errors.New(reason)
	}
	return instFile, nil
}

func parentInstallationMatchesVenv(instPath, family, engPath string) bool {
	info, err := os.Stat(instPath)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	doc, err := evidence.ReadJSONObject(instPath)
	if err != nil {
		return false
	}
	gotFam := strings.TrimSpace(asString(doc["family"]))
	if gotFam == "" {
		return false
	}
	if wantFam := strings.TrimSpace(family); wantFam != "" && gotFam != wantFam {
		return false
	}
	declaredExe := strings.TrimSpace(asString(doc["executable"]))
	if declaredExe == "" {
		return false
	}
	a := canonicalPreserveLeaf(declaredExe)
	b := canonicalPreserveLeaf(engPath)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func canonicalPreserveLeaf(raw string) string {
	cleaned := filepath.Clean(strings.TrimSpace(raw))
	if abs, err := filepath.Abs(cleaned); err == nil {
		cleaned = abs
	}
	dir := filepath.Dir(cleaned)
	if resolvedDir, err := filepath.EvalSymlinks(dir); err == nil {
		return filepath.Clean(filepath.Join(resolvedDir, filepath.Base(cleaned)))
	}
	return cleaned
}

func exeFromReceipt(recFile string) string {
	doc, err := evidence.ReadJSONObject(recFile)
	if err != nil {
		return ""
	}
	rel := asString(doc["engine_binary"])
	if rel == "" {
		return ""
	}
	cand := filepath.Join(filepath.Dir(recFile), filepath.FromSlash(rel))
	resolved, err := evidence.ResolvePathStrict(cand)
	if err != nil {
		return ""
	}
	return resolved
}

func buildTempServicePlan(ctx context.Context, candidateTOML string) (map[string]any, error) {
	desc, err := config.DescribeCandidate(ctx, candidateTOML, config.DescribeOptions{})
	if err != nil {
		return nil, err
	}
	launch := asMap(desc["launch"])
	ep := asMap(desc["endpoint"])
	assets := asMap(desc["assets"])
	model := asMap(assets["model"])
	conds := asMap(desc["conditions"])
	argv, ok := asStringSlice(launch["argv"])
	if !ok || len(argv) == 0 {
		return nil, errors.New("serve plan has invalid argv")
	}
	env := asMap(launch["environment"])
	if env == nil {
		env = map[string]any{}
	}
	adapter := asString(desc["adapter"])
	if adapter == "" {
		adapter = config.LocalAdapter
	}
	return map[string]any{
		"argv":              argv,
		"working_directory": asString(launch["working_directory"]),
		"environment":       env,
		"endpoint":          asString(ep["url"]),
		"family":            asString(desc["family"]),
		"adapter":           adapter,
		"model_path":        asString(model["path"]),
		"context_size":      conds["context_size"],
	}, nil
}

func urlParsePort(rawURL string) (int, error) {
	idx := strings.LastIndexByte(rawURL, ':')
	if idx < 0 {
		return 0, errors.New("missing port")
	}
	portStr := strings.TrimSuffix(rawURL[idx+1:], "/")
	var port int
	_, err := fmt.Sscanf(portStr, "%d", &port)
	if err != nil || port < 1 || port > 65535 {
		return 0, errors.New("invalid port")
	}
	return port, nil
}

func removeMatrixDirectChild(parentDir, targetDir string) error {
	parent := strings.TrimSpace(parentDir)
	target := strings.TrimSpace(targetDir)
	if parent == "" || target == "" {
		return nil
	}
	cleanParent := filepath.Clean(parent)
	cleanTarget := filepath.Clean(target)
	base := filepath.Base(cleanTarget)
	if base == "" || base == "." || base == ".." || filepath.Dir(cleanTarget) != cleanParent {
		return fmt.Errorf("refusing to remove path outside %s", cleanParent)
	}
	parentInfo, err := os.Lstat(cleanParent)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if parentInfo.Mode()&os.ModeSymlink != 0 || !parentInfo.IsDir() {
		return fmt.Errorf("refusing to remove child under invalid parent %s", cleanParent)
	}
	targetInfo, err := os.Lstat(cleanTarget)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if targetInfo.Mode()&os.ModeSymlink != 0 || !targetInfo.IsDir() {
		return fmt.Errorf("refusing to remove non-directory or symlink %s", cleanTarget)
	}
	return os.RemoveAll(cleanTarget)
}
