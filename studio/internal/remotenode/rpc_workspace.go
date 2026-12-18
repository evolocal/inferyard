package remotenode

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"

	"inferyard/studio/internal/remote"
)

func (a *Agent) handleWorkspaceSet(rawParams json.RawMessage) (any, *remote.RPCError) {
	if rpcErr := a.rejectIfUpgrading(); rpcErr != nil {
		return nil, rpcErr
	}
	params, rpcErr := decodeRPCParamsObject(rawParams)
	if rpcErr != nil {
		return nil, rpcErr
	}
	a.workspaceMu.Lock()
	defer a.workspaceMu.Unlock()
	if rpcErr := a.requireNodeIdle(); rpcErr != nil {
		return nil, rpcErr
	}
	newWS, rpcErr := prepareWorkspaceDir(params["path"])
	if rpcErr != nil {
		return nil, rpcErr
	}
	if rpcErr := saveWorkspaceConfigWithRef(a.dbRef, a.creds.StateDir, newWS); rpcErr != nil {
		return nil, rpcErr
	}
	return a.handleModelRootsGet(nil)
}

func (a *Agent) requireNodeIdle() *remote.RPCError {
	if a.hasActiveJobs() {
		return &remote.RPCError{Code: "run_active", Message: "benchmark run is active on this node"}
	}
	for _, svc := range a.receipts.Refresh() {
		if svc.Status == "starting" || svc.Status == "running" || svc.Status == "stopping" {
			return &remote.RPCError{Code: "run_active", Message: "model service is running on this node"}
		}
	}
	if a.downloads != nil && a.downloads.HasActive() {
		return &remote.RPCError{Code: "run_active", Message: "download is active on this node"}
	}
	return nil
}

func prepareWorkspaceDir(raw any) (string, *remote.RPCError) {
	rawStr, ok := raw.(string)
	if !ok {
		return "", &remote.RPCError{Code: "invalid_params", Message: "workspace must be a non-empty absolute path"}
	}
	valid, okAbs := validAbsolutePath(rawStr)
	if !okAbs {
		return "", &remote.RPCError{Code: "invalid_params", Message: "workspace must be a non-empty absolute path"}
	}
	absPath, err := filepath.Abs(valid)
	if err != nil {
		return "", &remote.RPCError{Code: "invalid_params", Message: "workspace must be a non-empty absolute path"}
	}
	if isSymlinkPath(absPath) {
		return "", &remote.RPCError{Code: "invalid_params", Message: "workspace cannot be a symlink"}
	}
	if info, statErr := os.Stat(absPath); statErr == nil && !info.IsDir() {
		return "", &remote.RPCError{Code: "invalid_params", Message: "workspace must be a directory"}
	}
	for _, name := range []string{"engines", "models"} {
		sub := filepath.Join(absPath, name)
		if isSymlinkPath(sub) {
			return "", &remote.RPCError{Code: "invalid_params", Message: "workspace cannot contain symlinked engines/ or models/"}
		}
		if err := os.MkdirAll(sub, 0o755); err != nil {
			return "", &remote.RPCError{Code: "operation_failed", Message: err.Error()}
		}
		if err := probeWritableDir(sub); err != nil {
			return "", &remote.RPCError{Code: "operation_failed", Message: err.Error()}
		}
	}
	return absPath, nil
}

func probeWritableDir(dir string) error {
	f, err := os.CreateTemp(dir, ".inferyard-write-probe-*")
	if err != nil {
		return err
	}
	name := f.Name()
	closeErr := f.Close()
	_ = os.Remove(name)
	return closeErr
}

func saveWorkspaceConfig(stateDir, newWS string) *remote.RPCError {
	return saveWorkspaceConfigWithRef(nil, stateDir, newWS)
}

func saveWorkspaceConfigWithRef(ref *agentDBRef, stateDir, newWS string) *remote.RPCError {
	current, previous := loadWorkspacesWithRef(ref, stateDir)
	history := make([]string, 0, len(previous)+1)
	seen := map[string]struct{}{newWS: {}}
	for _, cand := range append([]string{current}, previous...) {
		if _, dup := seen[cand]; dup {
			continue
		}
		seen[cand] = struct{}{}
		history = append(history, cand)
	}
	payload := map[string]any{
		"path":     newWS,
		"previous": history,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return &remote.RPCError{Code: "operation_failed", Message: err.Error()}
	}
	if err := withAgentDB(ref, stateDir, true, func(db *agentDB) error {
		ctx, cancel := context.WithTimeout(context.Background(), agentDBTimeout)
		defer cancel()
		return db.SetConfigKV(ctx, kvKeyWorkspace, string(raw))
	}); err != nil {
		return &remote.RPCError{Code: "operation_failed", Message: err.Error()}
	}
	return nil
}
