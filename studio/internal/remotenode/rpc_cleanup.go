package remotenode

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"inferyard/studio/internal/remote"
)

func validateAssetDeleteRequest(params map[string]any, stateDir string) (string, string, *remote.RPCError) {
	if rawKind, present := params["kind"]; present {
		kind, ok := rawKind.(string)
		if !ok || (kind != "model" && kind != "engine") {
			return "", "", &remote.RPCError{Code: "invalid_params", Message: "kind must be model or engine"}
		}
	}
	rawTarget, ok := params["target"].(string)
	if !ok || strings.TrimSpace(rawTarget) == "" || strings.ContainsRune(rawTarget, 0) {
		return "", "", &remote.RPCError{Code: "invalid_params", Message: "asset_delete_not_found"}
	}
	owner := owningWorkspace(filepath.Clean(rawTarget), allWorkspaces(stateDir))
	if owner == "" || hasParentTraversalSegment(rawTarget) {
		return "", "", &remote.RPCError{Code: "invalid_params", Message: "asset_delete_outside_allowed_roots"}
	}
	if rpcErr := checkNoSymlinkAncestors(rawTarget, owner, "asset_delete_symlink_refused"); rpcErr != nil {
		return "", "", rpcErr
	}
	return managedDeleteUnit(filepath.Clean(rawTarget), owner), owner, nil
}

func (a *Agent) handleAssetDelete(rawParams json.RawMessage) (any, *remote.RPCError) {
	if rpcErr := a.rejectIfUpgrading(); rpcErr != nil {
		return nil, rpcErr
	}
	params, rpcErr := decodeRPCParamsObject(rawParams)
	if rpcErr != nil {
		return nil, rpcErr
	}
	a.assetOpMu.Lock()
	defer a.assetOpMu.Unlock()
	if a.hasActiveJobs() {
		return nil, &remote.RPCError{Code: "run_active", Message: "benchmark run is active on this node"}
	}
	target, owner, rpcErr := validateAssetDeleteRequest(params, a.creds.StateDir)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if _, err := os.Lstat(target); err == nil && isEngineDirInUse(target, a.receipts) {
		return nil, &remote.RPCError{Code: "service_active", Message: "asset is in use by an active service"}
	}
	if removed, handled, rpcErr := deleteManagedEngineDir(target, owner); handled {
		if rpcErr != nil {
			return nil, rpcErr
		}
		return map[string]any{"deleted": true, "removed": removed}, nil
	}
	allowedRoots := []string{filepath.Join(owner, "engines"), filepath.Join(owner, "models")}
	protectedRoots := []string{filepath.Join(a.creds.StateDir, "jobs"), filepath.Join(a.creds.StateDir, "services")}
	deleted, _, rpcErr := deleteAssetSafely(target, allowedRoots, protectedRoots)
	if rpcErr != nil {
		return nil, rpcErr
	}
	return map[string]any{"deleted": true, "removed": deleted}, nil
}

func (a *Agent) handleWorkspaceClean(rawParams json.RawMessage) (any, *remote.RPCError) {
	if rpcErr := a.rejectIfUpgrading(); rpcErr != nil {
		return nil, rpcErr
	}
	params, rpcErr := decodeRPCParamsObject(rawParams)
	if rpcErr != nil {
		return nil, rpcErr
	}
	a.assetOpMu.Lock()
	defer a.assetOpMu.Unlock()
	if a.hasActiveJobs() {
		return nil, &remote.RPCError{Code: "run_active", Message: "benchmark run is active on this node"}
	}
	if _, hasTarget := params["target"]; !hasTarget {
		return a.handleManagedWorkspaceCleanLocked()
	}
	return a.handleTargetedWorkspaceClean(params["target"])
}

func (a *Agent) handleManagedWorkspaceClean() (any, *remote.RPCError) {
	a.assetOpMu.Lock()
	defer a.assetOpMu.Unlock()
	return a.handleManagedWorkspaceCleanLocked()
}

func checkCleanupTargetAncestors(target, stateDir string, workspaces []string) *remote.RPCError {
	cleanTarget := filepath.Clean(target)
	cleanState := filepath.Clean(stateDir)
	checked := false
	if isPathStrictlyWithin(cleanTarget, cleanState) {
		checked = true
		if rpcErr := checkNoSymlinkAncestors(cleanTarget, cleanState, "workspace_cleanup_symlink_refused"); rpcErr != nil {
			return rpcErr
		}
	}
	for _, ws := range workspaces {
		cleanWS := filepath.Clean(ws)
		if isPathStrictlyWithin(cleanTarget, cleanWS) {
			checked = true
			if rpcErr := checkNoSymlinkAncestors(cleanTarget, cleanWS, "workspace_cleanup_symlink_refused"); rpcErr != nil {
				return rpcErr
			}
		}
	}
	if !checked {
		return &remote.RPCError{Code: "invalid_params", Message: "workspace_cleanup_invalid_root"}
	}
	return nil
}

func (a *Agent) handleManagedWorkspaceCleanLocked() (any, *remote.RPCError) {
	if a.hasActiveJobs() {
		return nil, &remote.RPCError{Code: "run_active", Message: "benchmark run is active on this node"}
	}
	jobTargets, rpcErr := listFinishedJobCleanupTargetsWithRef(a.dbRef, a.creds.StateDir)
	if rpcErr != nil {
		return nil, rpcErr
	}
	workspaces := allWorkspacesWithRef(a.dbRef, a.creds.StateDir)
	wsTargets, rpcErr := collectWorkspaceCleanupTargets(a.creds.StateDir, a.receipts)
	if rpcErr != nil {
		return nil, rpcErr
	}
	stoppedServices, rpcErr := collectStoppedServiceCleanupTargets(a.creds.StateDir, a.receipts)
	if rpcErr != nil {
		return nil, rpcErr
	}
	for _, target := range jobTargets {
		if rpcErr := checkNoSymlinkAncestors(target, a.creds.StateDir, "workspace_cleanup_symlink_refused"); rpcErr != nil {
			return nil, rpcErr
		}
	}
	unique := dedupeStrings(append(jobTargets, wsTargets...))
	for _, target := range unique {
		if rpcErr := checkCleanupTargetAncestors(target, a.creds.StateDir, workspaces); rpcErr != nil {
			return nil, rpcErr
		}
		if rpcErr := checkCleanupTree(target); rpcErr != nil {
			return nil, rpcErr
		}
	}
	for _, svc := range stoppedServices {
		if rpcErr := checkNoSymlinkAncestors(svc.dir, a.creds.StateDir, "workspace_cleanup_symlink_refused"); rpcErr != nil {
			return nil, rpcErr
		}
		if rpcErr := checkCleanupTree(svc.dir); rpcErr != nil {
			return nil, rpcErr
		}
	}
	removed := make([]string, 0, len(unique)+len(stoppedServices))
	for _, target := range unique {
		if rpcErr := checkCleanupTargetAncestors(target, a.creds.StateDir, workspaces); rpcErr != nil {
			return nil, rpcErr
		}
		if _, err := os.Lstat(target); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, &remote.RPCError{Code: "operation_failed", Message: err.Error()}
		}
		if err := os.RemoveAll(target); err != nil {
			return nil, &remote.RPCError{Code: "operation_failed", Message: err.Error()}
		}
		removed = append(removed, target)
	}
	servicesRoot := filepath.Join(a.creds.StateDir, servicesDirName)
	for _, svc := range stoppedServices {
		if a.services != nil {
			if err := a.services.RemoveStopped(svc.id); err != nil {
				if isActiveServiceRemoveErr(err) {
					continue
				}
				return nil, &remote.RPCError{Code: "operation_failed", Message: err.Error()}
			}
			removed = append(removed, svc.dir)
			continue
		}
		if a.receipts != nil {
			_ = a.receipts.DeleteService(svc.id)
		}
		if err := removeDirectChildDir(servicesRoot, svc.dir); err != nil {
			return nil, &remote.RPCError{Code: "operation_failed", Message: err.Error()}
		}
		removed = append(removed, svc.dir)
	}
	return map[string]any{"removed": removed}, nil
}

func collectCleanCheckTargets(absTarget, rawTarget, stateDir string) []string {
	targets := []string{absTarget}
	owner := owningWorkspace(absTarget, allWorkspaces(stateDir))
	if owner == "" || hasParentTraversalSegment(rawTarget) {
		return targets
	}
	if checkNoSymlinkAncestors(absTarget, owner, "asset_delete_symlink_refused") != nil {
		return targets
	}
	if unit := managedDeleteUnit(absTarget, owner); unit != absTarget {
		targets = append(targets, unit)
	}
	return targets
}

func (a *Agent) handleTargetedWorkspaceClean(rawTarget any) (any, *remote.RPCError) {
	targetStr, ok := rawTarget.(string)
	if !ok || strings.TrimSpace(targetStr) == "" || strings.ContainsRune(targetStr, 0) {
		return nil, &remote.RPCError{Code: "invalid_params", Message: "asset_delete_not_found"}
	}
	targetPath := targetStr
	if !filepath.IsAbs(targetPath) {
		absTarget, err := filepath.Abs(targetStr)
		if err != nil {
			return nil, &remote.RPCError{Code: "invalid_params", Message: "asset_delete_not_found"}
		}
		targetPath = absTarget
	}
	for _, cand := range collectCleanCheckTargets(filepath.Clean(targetPath), targetStr, a.creds.StateDir) {
		if !isSymlinkPath(cand) && isEngineDirInUse(cand, a.receipts) {
			return nil, &remote.RPCError{Code: "service_active", Message: "asset is in use by an active service"}
		}
	}
	currentWS, _ := loadWorkspaces(a.creds.StateDir)
	allowedRoots := []string{filepath.Join(currentWS, "engines"), filepath.Join(currentWS, "models")}
	protectedRoots := []string{filepath.Join(a.creds.StateDir, "jobs"), filepath.Join(a.creds.StateDir, "services")}
	deleted, reclaimed, rpcErr := deleteAssetSafely(targetPath, allowedRoots, protectedRoots)
	if rpcErr != nil {
		return nil, rpcErr
	}
	return map[string]any{"deleted": deleted, "reclaimed_bytes": reclaimed}, nil
}
