package progress

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"inferyard/internal/bundles"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

func buildBundleState(
	ctx context.Context,
	workspace, name, bundlePath, preflight string,
	candidateRecords, boundRecords []prepRecord,
	runs []runRecord,
	resultsRoot string,
) (map[string]any, []string, error) {
	bundleVal, err := readPrepJSON(bundlePath)
	if err != nil {
		return nil, nil, err
	}
	bundleMap, _ := bundleVal.(map[string]any)
	bundleSHA := ""
	if rawBundle, mErr := canonicaljson.MarshalCompact(bundleVal); mErr == nil && len(rawBundle) > 0 {
		bundleSHA = evidence.SHA256Bytes(rawBundle)
	}

	candByDir := make(map[string]map[string]any)
	candDirs := make([]string, 0)
	for _, rec := range candidateRecords {
		bStr, _ := rec.record["bundle"].(string)
		if resolved, err := resolveNonStrict(bStr); err == nil && resolved == bundlePath {
			candByDir[rec.dir] = rec.record
			candDirs = append(candDirs, rec.dir)
		}
	}
	candidatePath, err := latestPath(candDirs)
	if err != nil {
		return nil, nil, err
	}
	candidate := candByDir[candidatePath]

	boundByDir := make(map[string]map[string]any)
	boundDirs := make([]string, 0)
	if candidate != nil {
		candFile, _ := candidate["candidate"].(string)
		candResolved, candErr := resolveNonStrict(candFile)
		if candErr == nil {
			for _, rec := range boundRecords {
				refFile, _ := rec.record["candidate"].(string)
				if resolved, err := resolveNonStrict(refFile); err == nil && resolved == candResolved {
					boundByDir[rec.dir] = rec.record
					boundDirs = append(boundDirs, rec.dir)
				}
			}
		}
	}
	boundPath, err := latestPath(boundDirs)
	if err != nil {
		return nil, nil, err
	}
	bound := boundByDir[boundPath]

	externalResults := resultsRoot != "" && resultsRoot != filepath.Join(workspace, "results")
	matching := make([]runRecord, 0)
	for _, rec := range runs {
		if !rec.hasDiagnostic {
			return nil, nil, unreadableErr(errors.New("run diagnostic flag missing"))
		}
		if rec.diagnostic {
			continue
		}
		if rec.bundleSHA256 != "" && bundleSHA != "" {
			if rec.bundleSHA256 != bundleSHA {
				continue
			}
		} else if rec.data == nil || !evidence.ValuesEqual(rec.data.Bundle, bundleVal) {
			continue
		}
		if externalResults {
			belongs := false
			if rec.data != nil {
				belongs = runBelongsToWorkspace(workspace, bundlePath, rec.data.Plan, rec.data.Config)
			} else {
				belongs = runMetaBelongsToWorkspace(workspace, bundlePath, rec.planRuntimeBindings, rec.configBundlePath)
			}
			if !belongs {
				continue
			}
		}
		matching = append(matching, rec)
	}

	runSummaries := make([]map[string]any, len(matching))
	for i, rec := range matching {
		runSummaries[i] = rec.summary
	}
	result := map[string]any{
		"bundle":         name,
		"phase":          "preflight_missing",
		"candidate_path": strOrNil(candidatePath),
		"bound_path":     strOrNil(boundPath),
		"runs":           runSummaries,
		"next_action":    "device_check",
		"next_command":   any(nil),
		"blocked_reason": any(nil),
	}
	var reportRuns []string

	switch {
	case preflight == "":
		result["next_command"] = deviceCommand(workspace)
	case candidate == nil:
		if err := populateCandidateMissing(result, workspace, name, preflight, resultsRoot, externalResults); err != nil {
			return nil, nil, err
		}
	case bound == nil:
		candFile, err := requiredPath(candidate, "candidate")
		if err != nil {
			return nil, nil, err
		}
		result["phase"] = "bound_missing"
		result["next_action"] = "bind"
		result["next_command"] = formatCommand("config", "bind", "--candidate", candFile) +
			` --pid "${INFERYARD_SERVER_PID:?Set the externally started service PID}"` +
			` --endpoint "${INFERYARD_ENDPOINT:?Set the local service endpoint}" ` +
			shlexJoin([]string{"--out", newOutput(filepath.Join(workspace, "bound"), name)})
	case len(matching) == 0:
		cfgFile, err := requiredPath(bound, "config")
		if err != nil {
			return nil, nil, err
		}
		result["phase"] = "run_missing"
		result["next_action"] = "run"
		result["next_command"] = formatCommand("run", "--config", cfgFile)
	default:
		groups, err := groupRunsByPlan(matching)
		if err != nil {
			return nil, nil, err
		}
		latestGroup := groups[len(groups)-1]
		complete, err := isGroupComplete(latestGroup)
		if err != nil {
			return nil, nil, err
		}
		if complete {
			result["phase"] = "run_complete"
			result["next_action"] = "none"
			for _, rec := range latestGroup {
				if c, _ := rec.summary["complete"].(bool); c {
					if rp, ok := rec.summary["path"].(string); ok {
						reportRuns = append(reportRuns, rp)
					}
				}
			}
		} else {
			attempt, err := unfinishedAttempt(latestGroup)
			if err != nil {
				return nil, nil, err
			}
			if attempt == nil {
				last := latestGroup[len(latestGroup)-1]
				attempt = &last
			}
			action, cmdText, blocked, err := buildResumeCommand(attempt, bound)
			if err != nil {
				return nil, nil, err
			}
			result["phase"] = "run_incomplete"
			result["next_action"] = action
			result["next_command"] = cmdText
			if blocked != "" {
				result["blocked_reason"] = blocked
			}
		}
	}

	if bundleMap != nil {
		meta := bundles.EffectiveMetadata(bundleMap, name)
		for _, field := range []string{"display_name", "description"} {
			if val, exists := meta[field]; exists && val != nil {
				result[field] = val
			}
		}
	}
	if bundles.IsContextSpeedBundle(bundleMap, name) {
		if err := updateContextSpeed(ctx, workspace, result, bundleVal, bound, resultsRoot); err != nil {
			return nil, nil, err
		}
		return result, nil, nil
	}
	return result, reportRuns, nil
}

func populateCandidateMissing(
	result map[string]any,
	workspace, name, preflight, resultsRoot string,
	externalResults bool,
) error {
	result["phase"] = "candidate_missing"
	result["next_action"] = "prepare_candidate"
	val, err := readPrepJSON(preflight)
	if err != nil {
		return err
	}
	report, ok := val.(map[string]any)
	if !ok {
		return unreadableErr(errors.New("preflight must be object"))
	}
	hw, ok := report["hardware"].(map[string]any)
	if !ok {
		return unreadableErr(errors.New("preflight hardware missing"))
	}
	platVal, exists := hw["platform"]
	if !exists {
		return unreadableErr(errors.New("preflight hardware.platform missing"))
	}
	system, _ := platVal.(string)
	option, variable := "--engine", "INFERYARD_ENGINE"
	if system == "Windows" {
		option, variable = "--runtime-receipt", "INFERYARD_RUNTIME_RECEIPT"
	}
	createParts := []string{"config", "create", "--workspace", workspace, "--bundle", name}
	if externalResults {
		createParts = append(createParts, "--results", resultsRoot)
	}
	result["next_command"] = formatCommand(createParts...) +
		fmt.Sprintf(` %s "${%s:?Set %s to the existing local asset}" `, option, variable, variable) +
		shlexJoin([]string{"--out", newOutput(filepath.Join(workspace, "candidates"), name)})

	recom, _ := report["recommendation"].(map[string]any)
	if recom["status"] != "recommended" {
		if reason := recom["reason"]; isTruthy(reason) {
			result["blocked_reason"] = reason
		} else {
			result["blocked_reason"] = "device_preflight_blocked"
		}
	}
	if system != "Darwin" && system != "Windows" {
		result["blocked_reason"] = "unsupported_platform"
	}
	return nil
}
