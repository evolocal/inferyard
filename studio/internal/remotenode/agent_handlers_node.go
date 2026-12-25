package remotenode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/logging"
	"inferyard/internal/platforms"
	"inferyard/internal/redaction"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/remote"
)

const (
	defaultServiceLogLimitBytes = 65536
	maxServiceLogLimitBytes     = 1024 * 1024
)

func (a *Agent) handleServiceStop(ctx context.Context, p map[string]any) any {
	sid, ok := p["service_id"].(string)
	assertRPC(ok || p["service_id"] == nil, "", "invalid service.stop params")
	var timeoutSec float64
	if raw := p["timeout_seconds"]; raw != nil {
		f, okF := jsonNumberFloat(raw)
		assertRPC(okF, "", "invalid service.stop params")
		timeoutSec = f
	}
	assertRPC(sid != "", "", "service_id is required")
	assertRPC(!a.hasActiveJobs(), "run_active", "benchmark run is active on this node")
	rec, err := a.services.Stop(ctx, sid, time.Duration(max(0, timeoutSec)*float64(time.Second)))
	switch {
	case err == nil:
		return rec
	case errors.Is(err, ErrServiceNotFound):
		checkRPC(rpcErr("not_found", err.Error()))
	case errors.Is(err, ErrProcessIdentityMismatch):
		checkRPC(rpcErr("process_identity_mismatch", err.Error()))
	case errors.Is(err, context.Canceled):
		checkRPC(cancelledRPCError())
	default:
		check(err)
	}
	return nil
}

type modelRootsResponse struct {
	PrimaryRoot   string   `json:"primary_root"`
	ExtraRoots    []string `json:"extra_roots"`
	WorkspaceRoot string   `json:"workspace_root"`
}

func (a *Agent) modelRootsResp() (modelRootsResponse, *remote.RPCError) {
	return catchRPC(func() modelRootsResponse {
		a.rootsMu.Lock()
		defer a.rootsMu.Unlock()
		primary, extra, wsRoot := reqModelRoots(a.dbRef, a.creds.StateDir)
		return modelRootsResponse{PrimaryRoot: primary, ExtraRoots: extra, WorkspaceRoot: wsRoot}
	})
}

func (a *Agent) handleModelRootsSet(params map[string]any) any {
	a.rootsMu.Lock()
	defer a.rootsMu.Unlock()
	primary, existing, wsRoot := reqModelRoots(a.dbRef, a.creds.StateDir)
	var nextExtra []string
	switch stringField(params, "action") {
	case "set":
		rawList, present := reqStringSliceParam(params, "extra_roots")
		assertRPC(present, "", "extra_roots must be a list")
		nextExtra = reqModelRootsList(rawList, primary, true)
	case "add":
		nextExtra = dedupe(append(slices.Clone(existing), reqModelRootsList([]string{stringField(params, "path")}, primary, true)...))
	case "remove":
		target := reqModelRootPath(stringField(params, "path"), false)
		nextExtra = slices.DeleteFunc(slices.Clone(existing), func(item string) bool { return item == target })
	default:
		assertRPC(false, "", "action must be add, remove, or set")
	}
	check(setConfigKVJSON(a.dbRef, a.creds.StateDir, kvKeyModelRoots, nextExtra))
	return modelRootsResponse{PrimaryRoot: primary, ExtraRoots: nextExtra, WorkspaceRoot: wsRoot}
}

func (a *Agent) handleWorkspaceSet(params map[string]any) any {
	checkRPC(a.rejectIfUpgrading())
	a.workspaceMu.Lock()
	defer a.workspaceMu.Unlock()
	assertRPC(!a.hasActiveJobs() && (a.downloads == nil || !a.downloads.HasActive()), "run_active", "benchmark run or download is active on this node")
	for _, svc := range a.receipts.ListServices() {
		assertRPC(!isActiveServiceStatus(svc.Status), "run_active", "model service is running on this node")
	}
	rawStr, ok := params["path"].(string)
	valid, okAbs := validAbsolutePath(rawStr)
	absPath, err := filepath.Abs(valid)
	assertRPC(ok && okAbs && err == nil, "", "workspace must be a non-empty absolute path")
	assertRPC(!isSymlinkPath(absPath), "", "workspace cannot be a symlink")
	if info, statErr := os.Stat(absPath); statErr == nil {
		assertRPC(info.IsDir(), "", "workspace must be a directory")
	}
	for _, subName := range []string{"engines", "models"} {
		sub := filepath.Join(absPath, subName)
		assertRPC(!isSymlinkPath(sub), "", "workspace cannot contain symlinked engines/ or models/")
		check(os.MkdirAll(sub, 0o755))
		f := must(os.CreateTemp(sub, ".inferyard-write-probe-*"))
		closeErr := f.Close()
		if rmErr := os.Remove(f.Name()); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			a.logger().Debug("remotenode_workspace_probe_remove_failed", "path", f.Name(), "error", rmErr)
		}
		check(closeErr)
	}
	cur, prev := loadWorkspaces(a.dbRef, a.creds.StateDir)
	history := slices.DeleteFunc(dedupe(append([]string{cur}, prev...)), func(s string) bool { return s == absPath })
	check(setConfigKVJSON(a.dbRef, a.creds.StateDir, kvKeyWorkspace, map[string]any{"path": absPath, "previous": history}))
	return mustRPC(a.modelRootsResp())
}

func reqPlatformDetails(ctx context.Context, err error, label string, exitCode int, lims []string, details map[string]any, okExit bool) []byte {
	if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		checkRPC(cancelledRPCError())
	}
	if err != nil {
		_, isC := errors.AsType[*evidence.ContractError](err)
		checkRPC(pick(isC, rpcErrInvalid(err.Error()), rpcErrFailed(err.Error())))
	}
	if !okExit || details == nil {
		checkRPC(pick(slices.Contains(lims, "invalid_input"), rpcErrInvalid(fmt.Sprintf("%s invalid input (exit=%d)", label, exitCode)), rpcErrFailed(label+" failed")))
	}
	return bytes.TrimSpace(must(canonicaljson.MarshalCompact(details)))
}

func (a *Agent) handleDeviceCheck(ctx context.Context, params map[string]any) any {
	ctx = ctxOrBg(ctx)
	scanRoots, explicitRoots := reqModelScanRoots(a.dbRef, a.creds.StateDir, params)
	curWS, _ := loadWorkspaces(a.dbRef, a.creds.StateDir)
	noRoots := explicitRoots && len(scanRoots) == 0
	opts := platforms.InspectDeviceOptions{DiskPath: curWS, ModelsRoots: pick[[]string](noRoots, nil, scanRoots), NoModelsRoots: noRoots}
	if rawModel := params["model_path"]; rawModel != nil {
		mp, ok := rawModel.(string)
		assertRPC(ok, "", "model_path must be a string")
		opts.ModelPath = strings.TrimSpace(mp)
	}
	res, iErr := platforms.InspectDevice(ctx, opts)
	if res == nil {
		res = &platforms.DeviceCheckExecution{ExitCode: 1}
	}
	return json.RawMessage(reqPlatformDetails(ctx, iErr, "device-check", res.ExitCode, res.Limitations, res.Details, res.ExitCode == 0 || res.ExitCode == 2))
}

func (a *Agent) handleAssetsScan(ctx context.Context, params map[string]any) any {
	scanRoots, _ := reqModelScanRoots(a.dbRef, a.creds.StateDir, params)
	defaultEngineRoots := workspaceSubRoots(a.dbRef, a.creds.StateDir, "engines", nil)
	engineRoots, customEngines := reqStringSliceParam(params, "engine_roots")
	includeMeta, ctx := boolField(params, "include_engine_meta"), ctxOrBg(ctx)
	res, sErr := platforms.ScanAssets(ctx, platforms.ScanAssetsOptions{ModelsRoots: scanRoots, EngineRoots: pick(customEngines, engineRoots, defaultEngineRoots), IncludeEngineMeta: includeMeta})
	if res == nil {
		res = &platforms.AssetScanExecution{ExitCode: 1}
	}
	raw := reqPlatformDetails(ctx, sErr, "assets scan", res.ExitCode, res.Limitations, res.Details, res.ExitCode == 0)
	if !includeMeta {
		return json.RawMessage(raw)
	}
	doc, wss := cloneMapShallow(res.Details), mapSlice(allWorkspaces(a.dbRef, a.creds.StateDir), resolvePathLikePython)
	for _, bucket := range []string{"models", "engines"} {
		for _, item := range extractAnyMapSlice(doc[bucket]) {
			if rawPath := trimField(item, "path"); rawPath != "" {
				resolved := resolvePathLikePython(rawPath)
				owner := owningWorkspace(resolved, wss)
				item["deletable"] = (bucket == "models" && owner != "") || (bucket == "engines" && boolField(item, "managed") && isPathWithinRoots(resolved, defaultEngineRoots))
				if owner != "" {
					if unit := managedDeleteUnit(resolved, owner); unit != resolved {
						item["delete_path"] = unit
					}
				}
			}
		}
	}
	return doc
}

type reportListEntry struct {
	Path   string   `json:"path"`
	RunIDs []string `json:"run_ids"`
	Runs   int      `json:"runs"`
}

func (a *Agent) handleReportList() any {
	reportsRoot := filepath.Join(a.creds.StateDir, "reports")
	if rootInfo, err := os.Lstat(reportsRoot); errors.Is(err, os.ErrNotExist) {
		return map[string]any{"reports": []reportListEntry{}}
	} else {
		assertRPC(err == nil && !isLinkOrReparse(rootInfo) && rootInfo.IsDir(), "operation_failed", "reports root must be a regular directory")
	}
	dirEntries := must(os.ReadDir(reportsRoot))
	entries := make([]reportListEntry, 0, len(dirEntries))
	for _, ent := range dirEntries {
		subDir, marker := filepath.Join(reportsRoot, ent.Name()), filepath.Join(reportsRoot, ent.Name(), "studio.json")
		if subInfo, sErr := os.Lstat(subDir); sErr != nil || isLinkOrReparse(subInfo) || !subInfo.IsDir() || !isPlainRegularFile(marker) || !isPathStrictlyWithin(resolvePathLikePython(marker), resolvePathLikePython(subDir)) {
			continue
		}
		raw, rErr := os.ReadFile(marker)
		if rErr != nil {
			a.logger().Debug("remotenode_report_list_entry_skipped", "path", marker, "stage", "read", "error", rErr)
			continue
		}
		doc, pErr := inferyard.ParseStudioReport(raw)
		if pErr != nil {
			a.logger().Debug("remotenode_report_list_entry_skipped", "path", marker, "stage", "parse", "error", pErr)
			continue
		}
		entries = append(entries, reportListEntry{Path: marker, RunIDs: mapSlice(doc.Runs, func(r inferyard.StudioRun) string { return r.Source.RunID }), Runs: len(doc.Runs)})
	}
	return map[string]any{"reports": entries}
}

func (a *Agent) handleServiceLogs(params map[string]any) any {
	serviceID, ok := params["service_id"].(string)
	assertRPC(ok && validServiceID(serviceID), "", "service_id is required")
	parseIntParam := func(key string, fallback int, rejectNull bool) int {
		raw, exists := params[key]
		if !exists || (raw == nil && !rejectNull) {
			return fallback
		}
		if f, ok := jsonNumberFloat(raw); ok {
			return int(f)
		}
		s, ok := raw.(string)
		n, err := strconv.Atoi(strings.TrimSpace(s))
		assertRPC(ok && err == nil, "", key+" must be an integer")
		return n
	}
	limitBytes, maxLines := parseIntParam("limit_bytes", defaultServiceLogLimitBytes, true), parseIntParam("max_lines", 0, false)
	rec, err := a.receipts.GetService(serviceID)
	if errors.Is(err, ErrServiceNotFound) {
		checkRPC(rpcErrInvalid("unknown service_id"))
	}
	check(err)
	clamped := min(max(limitBytes, 1), maxServiceLogLimitBytes)
	if strings.TrimSpace(rec.LogPath) != "" {
		curWS, _ := loadWorkspaces(a.dbRef, a.creds.StateDir)
		reqWithinAllowedRoots(rec.LogPath, []string{filepath.Join(a.creds.StateDir, servicesDirName), filepath.Join(curWS, "logs")}, "log_path")
		assertRPC(!isSymlinkPath(rec.LogPath), "operation_failed", "service log path must not be a symlink")
	}
	text := redaction.SanitizeText(must(readLogTail(rec.LogPath, clamped)), clamped, false)
	if maxLines > 0 && text != "" {
		if lines := strings.Split(strings.TrimSuffix(strings.ReplaceAll(text, "\r", "\n"), "\n"), "\n"); len(lines) > maxLines {
			text = strings.Join(lines[len(lines)-maxLines:], "\n")
		}
	}
	return map[string]any{"service_id": serviceID, "logs": text}
}

func readLogTail(path string, limit int) (string, error) {
	return catchVal(func() string {
		if strings.TrimSpace(path) == "" {
			return ""
		}
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return ""
		}
		check(err)
		mustErr(!isLinkOrReparse(info) && info.Mode().IsRegular(), "service log path must be a regular file")
		f, err := os.Open(path)
		if errors.Is(err, os.ErrNotExist) {
			return ""
		}
		check(err)
		defer func() {
			if cErr := f.Close(); cErr != nil {
				logging.Component("remotenode").Debug("remotenode_log_file_close_failed", "path", path, "error", cErr)
			}
		}()
		size := must(f.Seek(0, io.SeekEnd))
		must(f.Seek(max(size-int64(limit), 0), io.SeekStart))
		return strings.ReplaceAll(strings.ToValidUTF8(string(must(io.ReadAll(io.LimitReader(f, int64(limit))))), "\uFFFD"), "\r\n", "\n")
	})
}
