package remotenode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"inferyard/internal/redaction"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/remote"
)

const (
	defaultServiceLogLimitBytes = 65536
	maxServiceLogLimitBytes     = 1024 * 1024
)

type modelRootsResponse struct {
	PrimaryRoot   string   `json:"primary_root"`
	ExtraRoots    []string `json:"extra_roots"`
	WorkspaceRoot string   `json:"workspace_root"`
}

type reportListEntry struct {
	Path   string   `json:"path"`
	RunIDs []string `json:"run_ids"`
	Runs   int      `json:"runs"`
}

func decodeRPCParamsObject(raw json.RawMessage) (map[string]any, *remote.RPCError) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return map[string]any{}, nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil || doc == nil {
		return nil, &remote.RPCError{Code: "invalid_params", Message: "RPC params must be an object"}
	}
	return doc, nil
}

func parseOptionalIntParam(params map[string]any, key string, fallback int, rejectNull bool) (int, *remote.RPCError) {
	raw, exists := params[key]
	if !exists {
		return fallback, nil
	}
	if raw == nil {
		if rejectNull {
			return 0, &remote.RPCError{Code: "invalid_params", Message: key + " must be an integer"}
		}
		return fallback, nil
	}
	switch v := raw.(type) {
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return int(n), nil
		}
		if f, err := v.Float64(); err == nil {
			return int(f), nil
		}
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return n, nil
		}
	}
	return 0, &remote.RPCError{Code: "invalid_params", Message: key + " must be an integer"}
}

func (a *Agent) handleModelRootsGet(rawParams json.RawMessage) (any, *remote.RPCError) {
	if _, rpcErr := decodeRPCParamsObject(rawParams); rpcErr != nil {
		return nil, rpcErr
	}
	a.rootsMu.Lock()
	defer a.rootsMu.Unlock()
	primary, extra, workspaceRoot, rpcErr := loadModelRootsWithRef(a.dbRef, a.creds.StateDir)
	if rpcErr != nil {
		return nil, rpcErr
	}
	return modelRootsResponse{
		PrimaryRoot:   primary,
		ExtraRoots:    extra,
		WorkspaceRoot: workspaceRoot,
	}, nil
}

func (a *Agent) handleModelRootsSet(rawParams json.RawMessage) (any, *remote.RPCError) {
	params, rpcErr := decodeRPCParamsObject(rawParams)
	if rpcErr != nil {
		return nil, rpcErr
	}
	a.rootsMu.Lock()
	defer a.rootsMu.Unlock()

	primary, existingExtra, workspaceRoot, rpcErr := loadModelRootsWithRef(a.dbRef, a.creds.StateDir)
	if rpcErr != nil {
		return nil, rpcErr
	}
	nextExtra, rpcErr := computeUpdatedModelRoots(params, primary, existingExtra)
	if rpcErr != nil {
		return nil, rpcErr
	}
	rawExtra, err := json.Marshal(nextExtra)
	if err != nil {
		return nil, &remote.RPCError{Code: "operation_failed", Message: err.Error()}
	}
	if err := withAgentDB(a.dbRef, a.creds.StateDir, true, func(db *agentDB) error {
		ctx, cancel := context.WithTimeout(context.Background(), agentDBTimeout)
		defer cancel()
		return db.SetConfigKV(ctx, kvKeyModelRoots, string(rawExtra))
	}); err != nil {
		return nil, &remote.RPCError{Code: "operation_failed", Message: err.Error()}
	}
	return modelRootsResponse{
		PrimaryRoot:   primary,
		ExtraRoots:    nextExtra,
		WorkspaceRoot: workspaceRoot,
	}, nil
}

func computeUpdatedModelRoots(params map[string]any, primary string, existing []string) ([]string, *remote.RPCError) {
	action, _ := params["action"].(string)
	switch action {
	case "set":
		rawList, present, rpcErr := extractStringSliceParam(params, "extra_roots")
		if rpcErr != nil {
			return nil, rpcErr
		}
		if !present {
			return nil, &remote.RPCError{Code: "invalid_params", Message: "extra_roots must be a list"}
		}
		return normalizeModelRootsList(rawList, primary, true)
	case "add":
		rawPath, _ := params["path"].(string)
		added, rpcErr := normalizeModelRootsList([]string{rawPath}, primary, true)
		if rpcErr != nil {
			return nil, rpcErr
		}
		return dedupeStrings(append(append([]string(nil), existing...), added...)), nil
	case "remove":
		rawPath, _ := params["path"].(string)
		target, rpcErr := normalizeModelRootPath(rawPath, false)
		if rpcErr != nil {
			return nil, rpcErr
		}
		filtered := make([]string, 0, len(existing))
		for _, item := range existing {
			if item != target {
				filtered = append(filtered, item)
			}
		}
		return filtered, nil
	default:
		return nil, &remote.RPCError{Code: "invalid_params", Message: "action must be add, remove, or set"}
	}
}

func (a *Agent) handleReportList(rawParams json.RawMessage) (any, *remote.RPCError) {
	if _, rpcErr := decodeRPCParamsObject(rawParams); rpcErr != nil {
		return nil, rpcErr
	}
	reportsRoot := filepath.Join(a.creds.StateDir, "reports")
	rootInfo, rootErr := os.Lstat(reportsRoot)
	if errors.Is(rootErr, os.ErrNotExist) {
		return map[string]any{"reports": []reportListEntry{}}, nil
	}
	if rootErr != nil {
		return nil, &remote.RPCError{Code: "operation_failed", Message: rootErr.Error()}
	}
	if isLinkOrReparse(rootInfo) || !rootInfo.IsDir() {
		return nil, &remote.RPCError{Code: "operation_failed", Message: "reports root must be a regular directory"}
	}
	dirEntries, err := os.ReadDir(reportsRoot)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]any{"reports": []reportListEntry{}}, nil
	}
	if err != nil {
		return nil, &remote.RPCError{Code: "operation_failed", Message: err.Error()}
	}
	names := make([]string, 0, len(dirEntries))
	for _, ent := range dirEntries {
		names = append(names, ent.Name())
	}
	sort.Strings(names)
	entries := make([]reportListEntry, 0, len(names))
	for _, name := range names {
		subDir := filepath.Join(reportsRoot, name)
		subInfo, statErr := os.Lstat(subDir)
		if statErr != nil || isLinkOrReparse(subInfo) || !subInfo.IsDir() {
			continue
		}
		marker := filepath.Join(subDir, "studio.json")
		if _, statErr := os.Lstat(marker); errors.Is(statErr, os.ErrNotExist) {
			continue
		}
		entry, rpcErr := readReportListEntry(marker, subDir)
		if rpcErr != nil {
			continue
		}
		entries = append(entries, entry)
	}
	return map[string]any{"reports": entries}, nil
}

func readReportListEntry(markerPath, reportDir string) (reportListEntry, *remote.RPCError) {
	info, err := os.Lstat(markerPath)
	if err != nil {
		return reportListEntry{}, &remote.RPCError{Code: "operation_failed", Message: err.Error()}
	}
	if isLinkOrReparse(info) || !info.Mode().IsRegular() || !isPathStrictlyWithin(resolvePathLikePython(markerPath), resolvePathLikePython(reportDir)) {
		return reportListEntry{}, &remote.RPCError{Code: "operation_failed", Message: "report studio.json must be a regular file inside its report directory"}
	}
	raw, err := os.ReadFile(markerPath)
	if err != nil {
		return reportListEntry{}, &remote.RPCError{Code: "operation_failed", Message: err.Error()}
	}
	doc, err := inferyard.ParseStudioReport(raw)
	if err != nil {
		return reportListEntry{}, &remote.RPCError{Code: "invalid_params", Message: err.Error()}
	}
	runIDs := make([]string, 0, len(doc.Runs))
	for _, run := range doc.Runs {
		runIDs = append(runIDs, run.Source.RunID)
	}
	return reportListEntry{
		Path:   markerPath,
		RunIDs: runIDs,
		Runs:   len(doc.Runs),
	}, nil
}

func (a *Agent) handleServiceLogs(rawParams json.RawMessage) (any, *remote.RPCError) {
	params, rpcErr := decodeRPCParamsObject(rawParams)
	if rpcErr != nil {
		return nil, rpcErr
	}
	serviceID, ok := params["service_id"].(string)
	if !ok || !validServiceID(serviceID) {
		return nil, &remote.RPCError{Code: "invalid_params", Message: "service_id is required"}
	}
	limitBytes, rpcErr := parseOptionalIntParam(params, "limit_bytes", defaultServiceLogLimitBytes, true)
	if rpcErr != nil {
		return nil, rpcErr
	}
	maxLines, rpcErr := parseOptionalIntParam(params, "max_lines", 0, false)
	if rpcErr != nil {
		return nil, rpcErr
	}
	rec, err := a.receipts.GetService(serviceID)
	if err != nil {
		if errors.Is(err, ErrServiceNotFound) {
			return nil, &remote.RPCError{Code: "invalid_params", Message: "unknown service_id"}
		}
		return nil, &remote.RPCError{Code: "operation_failed", Message: err.Error()}
	}
	clamped := min(max(limitBytes, 1), maxServiceLogLimitBytes)
	if strings.TrimSpace(rec.LogPath) != "" {
		currentWS, _ := loadWorkspacesWithRef(a.dbRef, a.creds.StateDir)
		allowedRoots := []string{
			filepath.Join(a.creds.StateDir, servicesDirName),
			filepath.Join(currentWS, "logs"),
		}
		if _, rpcErr := requireWithinAllowedRoots(rec.LogPath, allowedRoots, "log_path"); rpcErr != nil {
			return nil, rpcErr
		}
		if isSymlinkPath(rec.LogPath) {
			return nil, &remote.RPCError{Code: "operation_failed", Message: "service log path must not be a symlink"}
		}
	}
	text, err := readLogTail(rec.LogPath, clamped)
	if err != nil {
		return nil, &remote.RPCError{Code: "operation_failed", Message: err.Error()}
	}
	text = redaction.SanitizeText(text, clamped, false)
	if maxLines > 0 {
		text = tailLogLines(text, maxLines)
	}
	return map[string]any{"service_id": serviceID, "logs": text}, nil
}

func readLogTail(path string, limit int) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", nil
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if isLinkOrReparse(info) || !info.Mode().IsRegular() {
		return "", errors.New("service log path must be a regular file")
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()

	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return "", err
	}
	start := max(size-int64(limit), 0)
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return "", err
	}
	raw, err := io.ReadAll(io.LimitReader(f, int64(limit)))
	if err != nil {
		return "", err
	}
	text := strings.ToValidUTF8(string(raw), "\uFFFD")
	return strings.ReplaceAll(text, "\r\n", "\n"), nil
}

func tailLogLines(text string, maxLines int) string {
	if text == "" {
		return ""
	}
	normalized := strings.ReplaceAll(text, "\r", "\n")
	trimmed := strings.TrimSuffix(normalized, "\n")
	if trimmed == "" {
		return ""
	}
	lines := strings.Split(trimmed, "\n")
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.Join(lines, "\n")
}
