package remotenode

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"inferyard/internal/store"
	"inferyard/studio/internal/remote"
)

var remoteWorkspaceArtifactDirs = []string{
	"candidates",
	"bound",
	"results",
	"reports",
	"context-speed-operations",
	"sweeps",
}

type stoppedServiceCleanup struct {
	id  string
	dir string
}

type workspaceOwnerReceipt struct {
	PID        int64  `json:"pid"`
	StartTicks int64  `json:"start_ticks"`
	LogFile    string `json:"log_file"`
}

func isActiveServiceRemoveErr(err error) bool {
	if err == nil {
		return false
	}
	switch err.Error() {
	case "service_still_active", "service_still_running", "service_exit_pending":
		return true
	default:
		return false
	}
}

func collectStoppedServiceCleanupTargets(stateDir string, receipts *ReceiptStore) ([]stoppedServiceCleanup, *remote.RPCError) {
	servicesRoot := filepath.Join(stateDir, servicesDirName)
	if info, err := os.Lstat(servicesRoot); err == nil {
		if isLinkOrReparse(info) {
			return nil, &remote.RPCError{Code: "invalid_params", Message: "workspace_cleanup_symlink_refused"}
		}
		if info.IsDir() {
			if entries, rErr := os.ReadDir(servicesRoot); rErr == nil {
				for _, ent := range entries {
					svcDir := filepath.Join(servicesRoot, ent.Name())
					if isSymlinkPath(svcDir) {
						return nil, &remote.RPCError{Code: "invalid_params", Message: "workspace_cleanup_symlink_refused"}
					}
				}
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, &remote.RPCError{Code: "operation_failed", Message: err.Error()}
	}
	if receipts == nil {
		receipts = NewReceiptStore(ReceiptStoreOptions{StateDir: stateDir})
	}
	records := receipts.scanReceipts()
	out := make([]stoppedServiceCleanup, 0, len(records))
	for _, rec := range records {
		sid := rec.ServiceID
		if !validServiceID(sid) {
			continue
		}
		if rec.Status != "stopped" && rec.Status != "exited" {
			continue
		}
		if receipts.isLiveIdentity(rec.PID, rec.StartTicks) {
			continue
		}
		svcDir := filepath.Join(servicesRoot, sid)
		if isSymlinkPath(svcDir) {
			return nil, &remote.RPCError{Code: "invalid_params", Message: "workspace_cleanup_symlink_refused"}
		}
		out = append(out, stoppedServiceCleanup{id: sid, dir: svcDir})
	}
	return out, nil
}

func workspaceProtectedRoots(stateDir string, workspaces []string) ([]string, *remote.RPCError) {
	_, extra, _, rpcErr := loadModelRoots(stateDir)
	if rpcErr != nil {
		return nil, rpcErr
	}
	raw := make([]string, 0, len(workspaces)*2+len(extra))
	for _, ws := range workspaces {
		raw = append(raw, filepath.Join(ws, "models"), filepath.Join(ws, "engines"))
	}
	raw = append(raw, extra...)
	resolved := make([]string, 0, len(raw))
	for _, r := range raw {
		if strings.TrimSpace(r) == "" {
			continue
		}
		resolved = append(resolved, resolvePathLikePython(r))
	}
	return dedupeStrings(resolved), nil
}

func overlapsProtectedRoots(target string, protectedRoots []string) bool {
	resolvedTarget := resolvePathLikePython(target)
	for _, root := range protectedRoots {
		if resolvedTarget == root || isPathStrictlyWithin(resolvedTarget, root) || isPathStrictlyWithin(root, resolvedTarget) {
			return true
		}
	}
	return false
}

func isWorkspaceEngineLogName(name string) bool {
	return strings.HasPrefix(name, "engine-") && strings.HasSuffix(name, ".log") && len(name) > len("engine-.log")
}

func activeServiceLogPaths(receipts *ReceiptStore) map[string]struct{} {
	active := map[string]struct{}{}
	if receipts == nil {
		return active
	}
	for _, rec := range receipts.Refresh() {
		if rec.Status != "starting" && rec.Status != "running" && rec.Status != "stopping" {
			continue
		}
		if lp := strings.TrimSpace(rec.LogPath); lp != "" {
			active[resolvePathLikePython(lp)] = struct{}{}
		}
	}
	return active
}

func activeWorkspaceOwnerLogs(ws string, receipts *ReceiptStore) (map[string]struct{}, *remote.RPCError) {
	active := map[string]struct{}{}
	inspectJSON := func(raw []byte) {
		var doc workspaceOwnerReceipt
		if json.Unmarshal(raw, &doc) != nil {
			return
		}
		logFile := strings.TrimSpace(doc.LogFile)
		if logFile == "" || filepath.Base(logFile) != logFile {
			return
		}
		if doc.PID <= 0 || doc.StartTicks <= 0 || receipts == nil || receipts.isLiveIdentity(doc.PID, doc.StartTicks) {
			active[logFile] = struct{}{}
		}
	}
	dbPath := filepath.Join(ws, store.WorkspaceDBFileName)
	info, statErr := os.Lstat(dbPath)
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return nil, &remote.RPCError{Code: "operation_failed", Message: statErr.Error()}
	}
	if statErr == nil {
		if isLinkOrReparse(info) {
			return nil, &remote.RPCError{Code: "invalid_params", Message: "workspace_cleanup_symlink_refused"}
		}
		if !info.Mode().IsRegular() {
			return nil, &remote.RPCError{Code: "operation_failed", Message: "workspace_db_not_regular"}
		}
		wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{
			RootDir:             ws,
			AllowDeleteFallback: true,
		})
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return nil, &remote.RPCError{Code: "operation_failed", Message: err.Error()}
			}
		} else {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			rows, lErr := wdb.ListServiceOwners(ctx)
			cancel()
			_ = wdb.Close()
			if lErr != nil {
				return nil, &remote.RPCError{Code: "operation_failed", Message: lErr.Error()}
			}
			for _, row := range rows {
				inspectJSON([]byte(row.OwnerJSON))
			}
		}
	}
	inspectFile := func(ownerFile string) {
		raw, err := readRegularNoSymlink(ownerFile)
		if err != nil {
			return
		}
		inspectJSON(raw)
	}
	inspectFile(filepath.Join(ws, "logs", "engine-owner.json"))
	if entries, err := os.ReadDir(filepath.Join(ws, "engine-owners")); err == nil {
		for _, ent := range entries {
			if !ent.IsDir() && strings.HasSuffix(ent.Name(), ".json") {
				inspectFile(filepath.Join(ws, "engine-owners", ent.Name()))
			}
		}
	}
	return active, nil
}

func collectWorkspaceCleanupTargets(stateDir string, receipts *ReceiptStore) ([]string, *remote.RPCError) {
	var targets []string
	reportsDir := filepath.Join(stateDir, "reports")
	if rpcErr := checkCleanupTree(reportsDir); rpcErr != nil {
		return nil, rpcErr
	}
	if entries, err := os.ReadDir(reportsDir); err == nil {
		for _, ent := range entries {
			if strings.HasPrefix(ent.Name(), "export-") {
				targets = append(targets, filepath.Join(reportsDir, ent.Name()))
			}
		}
	}
	workspaces := allWorkspaces(stateDir)
	protectedRoots, rpcErr := workspaceProtectedRoots(stateDir, workspaces)
	if rpcErr != nil {
		return nil, rpcErr
	}
	activeSvcLogs := activeServiceLogPaths(receipts)
	seenWS := make(map[string]struct{}, len(workspaces))
	for _, ws := range workspaces {
		if isSymlinkPath(ws) {
			return nil, &remote.RPCError{Code: "invalid_params", Message: "workspace_cleanup_symlink_refused"}
		}
		wsInfo, err := os.Lstat(ws)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, &remote.RPCError{Code: "operation_failed", Message: err.Error()}
		}
		if !wsInfo.IsDir() {
			return nil, &remote.RPCError{Code: "invalid_params", Message: "workspace_cleanup_invalid_root"}
		}
		resolvedWS := resolvePathLikePython(ws)
		if _, dup := seenWS[resolvedWS]; dup {
			continue
		}
		seenWS[resolvedWS] = struct{}{}

		wsTargets, wsErr := collectSingleWorkspaceTargets(ws, protectedRoots, activeSvcLogs, receipts)
		if wsErr != nil {
			return nil, wsErr
		}
		targets = append(targets, wsTargets...)
	}
	return dedupeStrings(targets), nil
}

func collectSingleWorkspaceTargets(
	ws string,
	protectedRoots []string,
	activeSvcLogs map[string]struct{},
	receipts *ReceiptStore,
) ([]string, *remote.RPCError) {
	var targets []string
	for _, name := range remoteWorkspaceArtifactDirs {
		root := filepath.Join(ws, name)
		if rpcErr := checkCleanupTree(root); rpcErr != nil {
			return nil, rpcErr
		}
		info, err := os.Lstat(root)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, &remote.RPCError{Code: "operation_failed", Message: err.Error()}
		}
		if !info.IsDir() {
			return nil, &remote.RPCError{Code: "invalid_params", Message: "workspace_cleanup_invalid_root"}
		}
		if overlapsProtectedRoots(root, protectedRoots) {
			return nil, &remote.RPCError{Code: "invalid_params", Message: "workspace_cleanup_protected_root"}
		}
		children, err := os.ReadDir(root)
		if err != nil {
			return nil, &remote.RPCError{Code: "operation_failed", Message: err.Error()}
		}
		for _, child := range children {
			targets = append(targets, filepath.Join(root, child.Name()))
		}
	}
	logTargets, rpcErr := collectWorkspaceLogTargets(ws, protectedRoots, activeSvcLogs, receipts)
	if rpcErr != nil {
		return nil, rpcErr
	}
	return append(targets, logTargets...), nil
}

func collectWorkspaceLogTargets(
	ws string,
	protectedRoots []string,
	activeSvcLogs map[string]struct{},
	receipts *ReceiptStore,
) ([]string, *remote.RPCError) {
	logsDir := filepath.Join(ws, "logs")
	logsInfo, err := os.Lstat(logsDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, &remote.RPCError{Code: "operation_failed", Message: err.Error()}
	}
	if isLinkOrReparse(logsInfo) {
		return nil, &remote.RPCError{Code: "invalid_params", Message: "workspace_cleanup_symlink_refused"}
	}
	if !logsInfo.IsDir() {
		return nil, &remote.RPCError{Code: "invalid_params", Message: "workspace_cleanup_invalid_root"}
	}
	var targets []string
	csTasks := filepath.Join(logsDir, "context-speed-tasks")
	if rpcErr := checkCleanupTree(csTasks); rpcErr != nil {
		return nil, rpcErr
	}
	if csInfo, statErr := os.Lstat(csTasks); statErr == nil {
		if !csInfo.IsDir() {
			return nil, &remote.RPCError{Code: "invalid_params", Message: "workspace_cleanup_invalid_root"}
		}
		if overlapsProtectedRoots(csTasks, protectedRoots) {
			return nil, &remote.RPCError{Code: "invalid_params", Message: "workspace_cleanup_protected_root"}
		}
		targets = append(targets, csTasks)
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return nil, &remote.RPCError{Code: "operation_failed", Message: statErr.Error()}
	}

	entries, err := os.ReadDir(logsDir)
	if err != nil {
		return nil, &remote.RPCError{Code: "operation_failed", Message: err.Error()}
	}
	activeOwnerLogs, rpcErr := activeWorkspaceOwnerLogs(ws, receipts)
	if rpcErr != nil {
		return nil, rpcErr
	}
	for _, ent := range entries {
		name := ent.Name()
		if !isWorkspaceEngineLogName(name) {
			continue
		}
		full := filepath.Join(logsDir, name)
		info, lErr := os.Lstat(full)
		if errors.Is(lErr, os.ErrNotExist) {
			continue
		}
		if lErr != nil {
			return nil, &remote.RPCError{Code: "operation_failed", Message: lErr.Error()}
		}
		if isLinkOrReparse(info) {
			return nil, &remote.RPCError{Code: "invalid_params", Message: "workspace_cleanup_symlink_refused"}
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if _, isActiveOwner := activeOwnerLogs[name]; isActiveOwner {
			continue
		}
		if _, isActiveSvc := activeSvcLogs[resolvePathLikePython(full)]; isActiveSvc {
			continue
		}
		targets = append(targets, full)
	}
	return targets, nil
}
