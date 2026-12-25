package remotenode

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/remote"
)

func validAbsolutePath(raw string) (string, bool) {
	if strings.TrimSpace(raw) == "" || strings.ContainsRune(raw, 0) || !filepath.IsAbs(raw) {
		return "", false
	}
	return filepath.Clean(raw), true
}

func isSymlinkPath(path string) bool      { return fileio.IsLinkedPath(path) }
func isPlainRegularFile(path string) bool { return fileio.IsRegularNonSymlink(path) }
func isExistingDir(path string) bool      { return fileio.IsDir(path) }

func resolvePathLikePython(raw string) string {
	if resolved, err := evidence.ResolvePath(raw); err == nil {
		return resolved
	}
	return filepath.Clean(raw)
}

func isPathStrictlyWithin(target, root string) bool {
	rel, err := filepath.Rel(root, target)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func pathWithin(target, root string) bool {
	return target == root || isPathStrictlyWithin(target, root)
}

func pathsOverlap(a, b string) bool {
	return a == b || isPathStrictlyWithin(a, b) || isPathStrictlyWithin(b, a)
}

func isPathWithinRoots(target string, roots []string) bool {
	rt := resolvePathLikePython(target)
	return slices.ContainsFunc(roots, func(root string) bool { return pathWithin(rt, resolvePathLikePython(root)) })
}

func hasParentTraversalSegment(raw string) bool {
	return slices.Contains(strings.FieldsFunc(raw, func(r rune) bool { return r == filepath.Separator || r == '/' }), "..")
}

func checkNoSymlinkAncestors(target, root, errMsg string) *remote.RPCError {
	cleanRoot, cleanTarget := filepath.Clean(root), filepath.Clean(target)
	if isSymlinkPath(cleanRoot) || isSymlinkPath(cleanTarget) {
		return rpcErrInvalid(errMsg)
	}
	for cur := filepath.Dir(cleanTarget); cur != cleanRoot && isPathStrictlyWithin(cur, cleanRoot); cur = filepath.Dir(cur) {
		if isSymlinkPath(cur) {
			return rpcErrInvalid(errMsg)
		}
	}
	return nil
}

func loadWorkspaces(ref *agentDBRef, stateDir string) (string, []string) {
	base := filepath.Clean(stateDir)
	if abs, err := filepath.Abs(stateDir); err == nil {
		base = abs
	}
	current := filepath.Join(base, "workspace")
	raw, ok := getConfigKV(ref, stateDir, kvKeyWorkspace)
	doc, err := decodeJSONObject([]byte(raw))
	if !ok || err != nil {
		return current, nil
	}
	if valid, ok := validAbsolutePath(stringField(doc, "path")); ok {
		current = valid
	}
	var prev []string
	for _, s := range coerceStrings(doc["previous"]) {
		if valid, ok := validAbsolutePath(s); ok && valid != current {
			prev = append(prev, valid)
		}
	}
	return current, dedupe(prev)
}

func allWorkspaces(ref *agentDBRef, stateDir string) []string {
	cur, prev := loadWorkspaces(ref, stateDir)
	return append([]string{cur}, prev...)
}

func reqModelRootPath(raw string, requireDir bool) string {
	_, ok := validAbsolutePath(raw)
	assertRPC(ok, "", "model root must be a non-empty absolute path")
	resolved := resolvePathLikePython(raw)
	assertRPC(!requireDir || isExistingDir(resolved), "", "model root must be an existing directory")
	return resolved
}

func reqModelRootsList(rawPaths []string, primary string, requireDir bool) []string {
	pReal, out := resolvePathLikePython(primary), make([]string, 0, len(rawPaths))
	for _, raw := range rawPaths {
		if resolved := reqModelRootPath(raw, requireDir); resolved != pReal {
			out = append(out, resolved)
		}
	}
	return dedupe(out)
}

func reqModelRoots(ref *agentDBRef, stateDir string) (string, []string, string) {
	cur, _ := loadWorkspaces(ref, stateDir)
	primary := filepath.Join(cur, "models")
	raw, found := getConfigKV(ref, stateDir, kvKeyModelRoots)
	if !found {
		return primary, []string{}, cur
	}
	var parsed []string
	assertRPC(json.Unmarshal([]byte(raw), &parsed) == nil, "", "extra_roots must be a list")
	return primary, reqModelRootsList(parsed, primary, false), cur
}

func workspaceSubRoots(ref *agentDBRef, stateDir, sub string, extra []string) []string {
	cur, prev := loadWorkspaces(ref, stateDir)
	roots := append([]string{filepath.Join(cur, sub)}, extra...)
	for _, ws := range prev {
		if cand := filepath.Join(ws, sub); isExistingDir(cand) {
			roots = append(roots, cand)
		}
	}
	return dedupe(roots)
}

func reqModelScanRoots(ref *agentDBRef, stateDir string, params map[string]any) ([]string, bool) {
	if custom, present := reqStringSliceParam(params, "models_roots"); present {
		return custom, true
	}
	_, extra, _ := reqModelRoots(ref, stateDir)
	return workspaceSubRoots(ref, stateDir, "models", extra), false
}

func owningWorkspace(target string, workspaces []string) string {
	for _, ws := range workspaces {
		for _, cand := range dedupe([]string{ws, resolvePathLikePython(ws)}) {
			if isPathStrictlyWithin(target, filepath.Join(cand, "engines")) || isPathStrictlyWithin(target, filepath.Join(cand, "models")) {
				return cand
			}
		}
	}
	return ""
}

func managedDeleteUnit(target, workspace string) string {
	if modelsRoot := filepath.Join(workspace, "models"); isPathStrictlyWithin(target, modelsRoot) {
		if parent := filepath.Dir(target); isPathStrictlyWithin(parent, modelsRoot) && isPlainRegularFile(filepath.Join(parent, "source.json")) {
			return parent
		}
	}
	for cur, enginesRoot := target, filepath.Join(workspace, "engines"); isPathStrictlyWithin(cur, enginesRoot); cur = filepath.Dir(cur) {
		if isExistingDir(cur) && (isPlainRegularFile(filepath.Join(cur, "engine-prepare.json")) || isPlainRegularFile(filepath.Join(cur, "runtime-receipt.json")) ||
			isPlainRegularFile(filepath.Join(cur, "installation.json")) || provisioning.ReadManagedEngineReceipt(cur) != nil) {
			return cur
		}
	}
	return target
}

func decodeJSONObject(raw []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil || doc == nil {
		return nil, cmp.Or(err, errors.New("expected JSON object"))
	}
	return doc, nil
}

func readExistingJSONMap(path string) (map[string]any, error) {
	raw, err := readRegularNoSymlink(path)
	if errors.Is(err, os.ErrNotExist) || (err == nil && len(bytes.TrimSpace(raw)) == 0) {
		return map[string]any{}, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeJSONObject(raw)
}

func writeAtomicPrivateFile(path string, data []byte, perm os.FileMode) error {
	if err := evidence.AtomicBytes(path, data); err != nil {
		return err
	}
	if runtime.GOOS != "windows" && perm != 0o600 {
		return os.Chmod(path, perm)
	}
	return nil
}

func writeAtomicPrivateJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return evidence.AtomicBytes(path, append(data, '\n'))
}
