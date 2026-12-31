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

func MetricsFromReport(document map[string]any) map[string]any {
	runs, ok := asSliceOfMaps(document["runs"])
	if !ok || len(runs) != 1 {
		return map[string]any{}
	}
	dash := asMap(runs[0]["dashboard"])
	quality, tp := asMap(dash["quality"]), asMap(dash["throughput"])
	var passedVal, totalVal any
	if denom, ok := strictInt64(quality["denominator"]); ok && denom > 0 {
		passedVal, totalVal = quality["numerator"], denom
	}
	return map[string]any{
		"passed": passedVal, "total": totalVal,
		"decode_tokens_per_second": tp["decode_tokens_per_second"],
		"output_tokens_per_second": tp["output_tokens_per_second"],
		"peak_rss_bytes":           dash["sampled_peak_rss_bytes"],
	}
}

func resolveEngineFamily(params map[string]any) string {
	if family := strings.ToLower(strings.TrimSpace(asString(params["engine_family"]))); family != "" {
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
	if json.Unmarshal(raw, &doc) != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(asString(doc["family"])))
}

func UnsupportedTrialReason(params map[string]any) string {
	fam := resolveEngineFamily(params)
	if args, ok := asStringSlice(params["extra_args"]); ok && len(args) > 0 {
		if caps, ok := engine.CapabilitiesOf(fam); ok {
			canon := strings.ReplaceAll(engine.CanonicalID(fam), "-", "_")
			if !caps.SupportsExtraArgs {
				return canon + "_extra_args_unsupported"
			}
			if !caps.SupportsFormalExtraArgs {
				if !caps.SupportsFormalMode || evidence.ValidateFormalMLXExtraArgs(args) != nil {
					return canon + "_extra_args_unsupported"
				}
			}
		}
	}
	return ""
}

func RecoveryFields(statePath string, endpoint map[string]any, ticksFn func(int) (int64, error)) (string, string) {
	if ticksFn == nil {
		ticksFn = platforms.ProcessStartTicks
	}
	resolved, err := rt.ResolveHostStatePath(statePath)
	if err != nil {
		return "", ""
	}
	st, err := hostlock.ReadStateFile(resolved)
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
	if curTicks, tErr := ticksFn(int(st.ServerPID)); tErr == nil {
		if curTicks == st.ProcessStartTicks {
			return "", ""
		}
	} else if !errors.Is(tErr, os.ErrNotExist) {
		var pe *evidence.PreflightError
		if !errors.As(tErr, &pe) || pe.Code != "service_process_unavailable" {
			return "", ""
		}
	}
	if st.LocalService != nil && rt.RequireGone(st.LocalService.Service, ticksFn) != nil {
		return "", ""
	}
	return st.DirtyToken, dirtyRecoveryNote
}

func verifyManifestPaths(runPaths []string) error {
	for _, runPath := range runPaths {
		lims, err := evidence.VerifyManifest(runPath)
		if err != nil {
			return fmt.Errorf("raw evidence verification failed: %w", err)
		}
		for _, lim := range lims {
			if lim == "manifest_missing_unsealed_run" {
				return errors.New("raw evidence verification failed")
			}
		}
	}
	return nil
}

func BuildVerifiedReport(ctx context.Context, runPaths []string) (map[string]any, error) {
	if err := verifyManifestPaths(runPaths); err != nil {
		return nil, err
	}
	return reporting.BuildStudioReportContext(ctx, runPaths)
}

func ExportVerifiedReport(ctx context.Context, runPaths []string, outDir string) (string, error) {
	if err := verifyManifestPaths(runPaths); err != nil {
		return "", err
	}
	res, err := reporting.WriteStudioReportContext(ctx, runPaths, outDir)
	if err != nil {
		return "", err
	}
	return res.ReportPath, nil
}

func extractServiceParams(params map[string]any) map[string]any {
	out := make(map[string]any, 8)
	for _, k := range []string{"model_path", "model_name", "engine_path", "engine_name", "engine_family", "context_size", "gpu_layers", "extra_args"} {
		if v, exists := params[k]; exists {
			out[k] = v
		}
	}
	return out
}

func buildTrialParams(plan map[string]any, trial Trial, suite string) map[string]any {
	params := map[string]any{
		"model_path": trial.Model.Path, "model_name": trial.Model.Name,
		"engine_path": trial.Engine.Path, "engine_name": trial.Engine.Name,
		"bundles": []string{suite}, "context_size": trial.ContextSize,
		"reasoning_mode": effectiveReasoningMode(plan),
	}
	if trial.Engine.Family != "" {
		params["engine_family"] = trial.Engine.Family
	}
	if trial.GPULayers != nil {
		params["gpu_layers"] = *trial.GPULayers
	}
	if len(trial.ExtraArgs) > 0 {
		params["extra_args"] = cloneStrings(trial.ExtraArgs)
	}
	if trial.AgentID != "" {
		params["agent_id"] = trial.AgentID
	}
	if trial.ScenarioID != "" {
		params["scenario_id"] = trial.ScenarioID
	}
	if trial.Repeats > 0 {
		params["repeats"] = trial.Repeats
	}
	if trial.MemoryOverride {
		params["memory_override"] = true
	}
	return params
}

func resolveEndpointTarget(ctx context.Context, sup *ServiceSupervisor, reusedEP *ServiceEndpoint) (int, *int, string, error) {
	if reusedEP == nil {
		if sup != nil {
			port, err := sup.pickAvailablePort(ctx)
			return port, nil, "", err
		}
		port, err := allocateFreeLoopbackPort()
		return port, nil, "", err
	}
	idx := strings.LastIndexByte(reusedEP.URL, ':')
	var port int
	if idx < 0 || func() bool {
		_, err := fmt.Sscanf(strings.TrimSuffix(reusedEP.URL[idx+1:], "/"), "%d", &port)
		return err != nil || port < 1 || port > 65535
	}() {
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

	engPath, receiptRaw := strings.TrimSpace(asString(params["engine_path"])), strings.TrimSpace(asString(params["runtime_receipt"]))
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
			exePath, runtimeRoots = filepath.Clean(engPath), []string{venvRoot}
		} else if resolved, rErr := evidence.ResolvePathStrict(engPath); rErr == nil {
			exePath = resolved
		}
	}
	if exePath == "" {
		return "", errors.New("engine_binary_not_found")
	}
	family := strings.TrimSpace(asString(params["engine_family"]))
	if family == "" {
		if inferred, ok := engine.InferFamilyFromBinary(exePath); ok {
			family = inferred
		} else if ids := engine.CatalogOrderedIDs(); len(ids) > 0 {
			family = ids[0]
		}
	}
	instFile := filepath.Join(opsDir, "auto-installation", "installation.json")
	execRes, err := engines.InitInstallation(ctx, engines.InitInstallationOptions{
		Family: family, Executable: exePath, OutPath: instFile, RuntimeRoots: runtimeRoots,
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
	if info, err := os.Stat(instPath); err != nil || !info.Mode().IsRegular() {
		return false
	}
	doc, err := evidence.ReadJSONObject(instPath)
	if err != nil {
		return false
	}
	gotFam, declaredExe := strings.TrimSpace(asString(doc["family"])), strings.TrimSpace(asString(doc["executable"]))
	if gotFam == "" || declaredExe == "" || (strings.TrimSpace(family) != "" && gotFam != strings.TrimSpace(family)) {
		return false
	}
	a, b := canonicalPreserveLeaf(declaredExe), canonicalPreserveLeaf(engPath)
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
	if resolvedDir, err := filepath.EvalSymlinks(filepath.Dir(cleaned)); err == nil {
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
	resolved, err := evidence.ResolvePathStrict(filepath.Join(filepath.Dir(recFile), filepath.FromSlash(rel)))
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
		"argv": argv, "working_directory": asString(launch["working_directory"]), "environment": env,
		"endpoint": asString(asMap(desc["endpoint"])["url"]), "family": asString(desc["family"]), "adapter": adapter,
		"model_path": asString(asMap(asMap(desc["assets"])["model"])["path"]), "context_size": asMap(desc["conditions"])["context_size"],
	}, nil
}

func removeMatrixDirectChild(parentDir, targetDir string) error {
	parent, target := strings.TrimSpace(parentDir), strings.TrimSpace(targetDir)
	if parent == "" || target == "" {
		return nil
	}
	cleanParent, cleanTarget := filepath.Clean(parent), filepath.Clean(target)
	base := filepath.Base(cleanTarget)
	if base == "" || base == "." || base == ".." || filepath.Dir(cleanTarget) != cleanParent {
		return fmt.Errorf("refusing to remove path outside %s", cleanParent)
	}
	if parentInfo, err := os.Lstat(cleanParent); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	} else if parentInfo.Mode()&os.ModeSymlink != 0 || !parentInfo.IsDir() {
		return fmt.Errorf("refusing to remove child under invalid parent %s", cleanParent)
	}
	if targetInfo, err := os.Lstat(cleanTarget); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	} else if targetInfo.Mode()&os.ModeSymlink != 0 || !targetInfo.IsDir() {
		return fmt.Errorf("refusing to remove non-directory or symlink %s", cleanTarget)
	}
	return os.RemoveAll(cleanTarget)
}
