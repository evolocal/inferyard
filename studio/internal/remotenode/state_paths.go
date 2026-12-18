package remotenode

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"inferyard/studio/internal/remote"
)

const (
	workspaceConfigFile  = "workspace.json"
	modelRootsConfigFile = "model_roots.json"
	managedEngineReceipt = ".inferyard-managed-engine.json"
	managedEngineDef     = "inferyard-managed-engine.v1"
)

func isRawAbsolutePath(raw string) bool {
	return strings.TrimSpace(raw) != "" && !strings.ContainsRune(raw, 0) && filepath.IsAbs(raw)
}

func validAbsolutePath(raw string) (string, bool) {
	if !isRawAbsolutePath(raw) {
		return "", false
	}
	return filepath.Clean(raw), true
}

func resolvePathLikePython(raw string) string {
	if resolved, err := filepath.EvalSymlinks(raw); err == nil {
		return resolved
	}
	vol := filepath.VolumeName(raw)
	rest := raw[len(vol):]
	sep := string(filepath.Separator)
	parts := strings.FieldsFunc(rest, func(r rune) bool {
		return r == filepath.Separator || r == '/'
	})
	cur := vol
	if strings.HasPrefix(rest, sep) || strings.HasPrefix(rest, "/") {
		cur += sep
	}
	for _, part := range parts {
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			cur = filepath.Dir(cur)
			continue
		}
		next := filepath.Join(cur, part)
		if resolved, err := filepath.EvalSymlinks(next); err == nil {
			cur = resolved
		} else {
			cur = next
		}
	}
	return filepath.Clean(cur)
}

func isPathStrictlyWithin(target, root string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == "." || rel == ".." {
		return false
	}
	return !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func isPathWithinRoots(target string, roots []string) bool {
	resolvedTarget := resolvePathLikePython(target)
	for _, root := range roots {
		resolvedRoot := resolvePathLikePython(root)
		if resolvedTarget == resolvedRoot || isPathStrictlyWithin(resolvedTarget, resolvedRoot) {
			return true
		}
	}
	return false
}

func isPlainRegularFile(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink == 0 && info.Mode().IsRegular()
}

func isExistingDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func defaultWorkspaceDir(stateDir string) string {
	abs, err := filepath.Abs(stateDir)
	if err != nil {
		return filepath.Join(filepath.Clean(stateDir), "workspace")
	}
	return filepath.Join(abs, "workspace")
}

// loadWorkspaces reads the persisted workspace roots mapping from remote-agent.db
// (migrating legacy workspace.json on first read if present).
func loadWorkspaces(stateDir string) (string, []string) {
	return loadWorkspacesWithRef(nil, stateDir)
}

func loadWorkspacesWithRef(ref *agentDBRef, stateDir string) (string, []string) {
	var doc map[string]any
	foundInDB := false
	_ = withAgentDB(ref, stateDir, false, func(db *agentDB) error {
		if db == nil {
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), agentDBTimeout)
		defer cancel()
		raw, ok, err := db.GetConfigKV(ctx, kvKeyWorkspace)
		if err != nil || !ok {
			return nil
		}
		var parsed map[string]any
		if json.Unmarshal([]byte(raw), &parsed) == nil && parsed != nil {
			doc = parsed
			foundInDB = true
		}
		return nil
	})
	if !foundInDB {
		legacyPath := filepath.Join(stateDir, workspaceConfigFile)
		if isPlainRegularFile(legacyPath) {
			if legacyDoc, err := readExistingJSONMap(legacyPath); err == nil && len(legacyDoc) > 0 {
				doc = legacyDoc
				if raw, mErr := json.Marshal(legacyDoc); mErr == nil {
					_ = withAgentDB(ref, stateDir, true, func(db *agentDB) error {
						if db == nil {
							return nil
						}
						ctx, cancel := context.WithTimeout(context.Background(), agentDBTimeout)
						defer cancel()
						return db.ImportConfigKVIfAbsent(ctx, kvKeyWorkspace, string(raw))
					})
				}
			}
		}
	}
	if doc == nil {
		return defaultWorkspaceDir(stateDir), nil
	}
	current := defaultWorkspaceDir(stateDir)
	if raw, ok := doc["path"].(string); ok {
		if valid, okValid := validAbsolutePath(raw); okValid {
			current = valid
		}
	}
	rawPrev, _ := doc["previous"].([]any)
	seen := map[string]struct{}{current: {}}
	prev := make([]string, 0, len(rawPrev))
	for _, item := range rawPrev {
		s, ok := item.(string)
		if !ok {
			continue
		}
		valid, okValid := validAbsolutePath(s)
		if !okValid {
			continue
		}
		if _, dup := seen[valid]; dup {
			continue
		}
		seen[valid] = struct{}{}
		prev = append(prev, valid)
	}
	return current, prev
}

func allWorkspaces(stateDir string) []string {
	return allWorkspacesWithRef(nil, stateDir)
}

func allWorkspacesWithRef(ref *agentDBRef, stateDir string) []string {
	current, prev := loadWorkspacesWithRef(ref, stateDir)
	out := make([]string, 0, 1+len(prev))
	out = append(out, current)
	out = append(out, prev...)
	return out
}

func normalizeModelRootPath(raw string, requireDir bool) (string, *remote.RPCError) {
	if !isRawAbsolutePath(raw) {
		return "", &remote.RPCError{Code: "invalid_params", Message: "model root must be a non-empty absolute path"}
	}
	resolved := resolvePathLikePython(raw)
	if requireDir && !isExistingDir(resolved) {
		return "", &remote.RPCError{Code: "invalid_params", Message: "model root must be an existing directory"}
	}
	return resolved, nil
}

func normalizeModelRootsList(rawPaths []string, primary string, requireDir bool) ([]string, *remote.RPCError) {
	resolvedPrimary := resolvePathLikePython(primary)
	seen := map[string]struct{}{resolvedPrimary: {}}
	out := make([]string, 0, len(rawPaths))
	for _, raw := range rawPaths {
		resolved, rpcErr := normalizeModelRootPath(raw, requireDir)
		if rpcErr != nil {
			return nil, rpcErr
		}
		if _, dup := seen[resolved]; dup {
			continue
		}
		seen[resolved] = struct{}{}
		out = append(out, resolved)
	}
	return out, nil
}

func loadModelRoots(stateDir string) (primary string, extra []string, workspaceRoot string, rpcErr *remote.RPCError) {
	return loadModelRootsWithRef(nil, stateDir)
}

func loadModelRootsWithRef(ref *agentDBRef, stateDir string) (primary string, extra []string, workspaceRoot string, rpcErr *remote.RPCError) {
	current, _ := loadWorkspacesWithRef(ref, stateDir)
	primary = filepath.Join(current, "models")
	workspaceRoot = current

	var raw []byte
	foundInDB := false
	_ = withAgentDB(ref, stateDir, false, func(db *agentDB) error {
		if db == nil {
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), agentDBTimeout)
		defer cancel()
		val, ok, err := db.GetConfigKV(ctx, kvKeyModelRoots)
		if err == nil && ok {
			raw = []byte(val)
			foundInDB = true
		}
		return nil
	})
	if !foundInDB {
		legacyPath := filepath.Join(stateDir, modelRootsConfigFile)
		var err error
		raw, err = os.ReadFile(legacyPath)
		if errors.Is(err, os.ErrNotExist) {
			return primary, []string{}, workspaceRoot, nil
		}
		if err != nil {
			return "", nil, "", &remote.RPCError{Code: "operation_failed", Message: err.Error()}
		}
	}
	var parsed []string
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", nil, "", &remote.RPCError{Code: "invalid_params", Message: "extra_roots must be a list"}
	}
	extra, rpcErr = normalizeModelRootsList(parsed, primary, false)
	if rpcErr != nil {
		return "", nil, "", rpcErr
	}
	if !foundInDB {
		if normRaw, mErr := json.Marshal(extra); mErr == nil {
			_ = withAgentDB(ref, stateDir, true, func(db *agentDB) error {
				if db == nil {
					return nil
				}
				ctx, cancel := context.WithTimeout(context.Background(), agentDBTimeout)
				defer cancel()
				return db.ImportConfigKVIfAbsent(ctx, kvKeyModelRoots, string(normRaw))
			})
		}
	}
	return primary, extra, workspaceRoot, nil
}

func dedupeStrings(items []string) []string {
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		if _, dup := seen[item]; dup {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	return out
}

func extractStringSliceParam(params map[string]any, key string) ([]string, bool, *remote.RPCError) {
	rawVal, present := params[key]
	if !present {
		return nil, false, nil
	}
	list, ok := rawVal.([]any)
	if !ok {
		return nil, true, &remote.RPCError{Code: "invalid_params", Message: key + " must be a list"}
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		s, okStr := item.(string)
		if !okStr {
			return nil, true, &remote.RPCError{Code: "invalid_params", Message: key + " entries must be strings"}
		}
		out = append(out, s)
	}
	return out, true, nil
}

func modelScanRoots(stateDir string, params map[string]any) ([]string, bool, *remote.RPCError) {
	if custom, present, rpcErr := extractStringSliceParam(params, "models_roots"); rpcErr != nil {
		return nil, true, rpcErr
	} else if present {
		return custom, true, nil
	}
	primary, extra, _, rpcErr := loadModelRoots(stateDir)
	if rpcErr != nil {
		return nil, false, rpcErr
	}
	_, prev := loadWorkspaces(stateDir)
	roots := make([]string, 0, 1+len(extra)+len(prev))
	roots = append(roots, primary)
	roots = append(roots, extra...)
	for _, ws := range prev {
		cand := filepath.Join(ws, "models")
		if isExistingDir(cand) {
			roots = append(roots, cand)
		}
	}
	return dedupeStrings(roots), false, nil
}

func engineScanRoots(stateDir string) []string {
	current, prev := loadWorkspaces(stateDir)
	roots := make([]string, 0, 1+len(prev))
	roots = append(roots, filepath.Join(current, "engines"))
	for _, ws := range prev {
		cand := filepath.Join(ws, "engines")
		if isExistingDir(cand) {
			roots = append(roots, cand)
		}
	}
	return dedupeStrings(roots)
}

func owningWorkspace(target string, workspaces []string) string {
	for _, ws := range workspaces {
		for _, cand := range dedupeStrings([]string{ws, resolvePathLikePython(ws)}) {
			for _, sub := range []string{"engines", "models"} {
				if isPathStrictlyWithin(target, filepath.Join(cand, sub)) {
					return cand
				}
			}
		}
	}
	return ""
}

func hasValidManagedEngineReceipt(dir string) bool {
	p := filepath.Join(dir, managedEngineReceipt)
	info, err := os.Lstat(p)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return false
	}
	doc, err := readExistingJSONMap(p)
	if err != nil || doc == nil {
		return false
	}
	def, _ := doc["definition"].(string)
	fam, _ := doc["family"].(string)
	mode, _ := doc["install_mode"].(string)
	return def == managedEngineDef && strings.TrimSpace(fam) != "" && strings.TrimSpace(mode) != ""
}

func isManagedEngineUnitDir(dir string) bool {
	if !isExistingDir(dir) {
		return false
	}
	for _, marker := range []string{"engine-prepare.json", "runtime-receipt.json", "installation.json"} {
		if isPlainRegularFile(filepath.Join(dir, marker)) {
			return true
		}
	}
	return hasValidManagedEngineReceipt(dir)
}

func managedDeleteUnit(target, workspace string) string {
	modelsRoot := filepath.Join(workspace, "models")
	if isPathStrictlyWithin(target, modelsRoot) {
		parent := filepath.Dir(target)
		if isPathStrictlyWithin(parent, modelsRoot) && isPlainRegularFile(filepath.Join(parent, "source.json")) {
			return parent
		}
	}
	enginesRoot := filepath.Join(workspace, "engines")
	if !isPathStrictlyWithin(target, enginesRoot) {
		return target
	}
	for cur := target; isPathStrictlyWithin(cur, enginesRoot); {
		if isManagedEngineUnitDir(cur) {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return target
}
