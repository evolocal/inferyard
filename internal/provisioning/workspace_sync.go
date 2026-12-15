package provisioning

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unicode/utf8"

	"inferyard/internal/bundles"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

const maxPrepJSONBytes = 16 * 1024 * 1024

// legacyBuiltinBundleSHA256 mirrors cli/src/inferyard/config/community_workspace.py
// and internal/progress/artifacts.go for workspaces initialized before bundle_source existed.
var legacyBuiltinBundleSHA256 = map[string]map[string]bool{
	"zh-core": {
		"5296dd8c59613e1142a0e9ec887509ab8d7266f49f88a614d343188640fc15c6": true,
		"3c1b80d11ec17512b45209c2ba4220916135ae6c0730f04df41466f8412da74a": true,
		"104be7ab2aa40a5090b6b631e6a8f3ef8f210e4f3d46b2cb3daa1a70a5170759": true,
	},
	"zh-svg-pelican": {
		"c49994a632a23a33f90ccae71e7ebb5c65b54831f9c36d586ccacd49dac105b3": true,
	},
	"zh-smoke": {
		"cf7dcb52e7383791d37253e2b4df5245c8c87f91ebc5d3836e21c4d8c4790494": true,
		"ef0ca1c373066e7f5582f03dd8b2074473c2df0ec2a50293db929a42baf2bfb9": true,
		"116bd34a42c6f4f2ef52b38fbe855915d0d88d891487888dec686ecddc9a3375": true,
	},
	"zh-context-speed": {
		"5c8206b671c7896ff8f39e248b4e99f06131447e6a00887f9e25c17cc91a0311": true,
	},
}

// SyncWorkspaceBundles refreshes unmodified managed built-in bundles in an initialized workspace.
// Returns false silently on read-only filesystems (EACCES/EPERM/EROFS) or non-syncable workspaces.
func SyncWorkspaceBundles(workspace string) bool {
	return syncWorkspaceBundles(workspace, nil)
}

// SyncWorkspaceBundlePath refreshes a single workspace built-in bundle addressed via
// <workspace>/bundles/<name>.json.
func SyncWorkspaceBundlePath(bundlePath string) bool {
	if strings.TrimSpace(bundlePath) == "" {
		return false
	}
	abs, err := evidence.AbsolutePreserveLinks(bundlePath)
	if err != nil {
		return false
	}
	candidate := filepath.Clean(abs)
	if filepath.Ext(candidate) != ".json" {
		return false
	}
	parent := filepath.Dir(candidate)
	if filepath.Base(parent) != "bundles" || !isRegularFile(candidate) || !isRegularDir(parent) {
		return false
	}
	ws, err := evidence.ResolvePathStrict(filepath.Dir(parent))
	if err != nil {
		return false
	}
	wsInfo, err := os.Stat(ws)
	if err != nil || !wsInfo.IsDir() || !isRegularFile(filepath.Join(ws, "preparation.json")) {
		return false
	}
	return syncWorkspaceBundles(ws, []string{strings.TrimSuffix(filepath.Base(candidate), ".json")})
}

func syncWorkspaceBundles(workspace string, names []string) bool {
	prepPath, bundlesDir, prep, ok := loadSyncableWorkspace(workspace)
	if !ok {
		return false
	}
	knownList, err := bundles.BundleNames()
	if err != nil {
		return false
	}
	known := make(map[string]bool, len(knownList))
	for _, k := range knownList {
		known[k] = true
	}
	var selected map[string]bool
	if names != nil {
		selected = make(map[string]bool, len(names))
		for _, n := range names {
			selected[n] = true
		}
	}

	rawEntries, _ := prep["bundles"].([]any)
	updatedBundle, prepDirty := false, false
	for _, rawItem := range rawEntries {
		item, ok := rawItem.(map[string]any)
		name, okName := "", false
		if ok {
			name, okName = item["bundle"].(string)
		}
		if !okName || !known[name] || (selected != nil && !selected[name]) {
			continue
		}
		// Read-only filesystems (EACCES/EPERM/EROFS) and I/O failures silently return false.
		refreshed, dirty, sErr := syncBundleEntry(prep, item, bundlesDir, name)
		if sErr != nil {
			return false
		}
		updatedBundle = updatedBundle || refreshed
		prepDirty = prepDirty || dirty
	}
	if selected == nil {
		staged, stageDirty, sErr := stageMissingWorkspaceBundles(prep, bundlesDir)
		if sErr != nil {
			return false
		}
		updatedBundle = updatedBundle || staged
		prepDirty = prepDirty || stageDirty
	}
	if prepDirty {
		rawPrep, err := marshalIndentedJSON(prep)
		if err != nil || atomicWriteFile(prepPath, rawPrep, ".preparation.json.") != nil {
			return false
		}
	}
	return updatedBundle || prepDirty
}

func loadSyncableWorkspace(workspace string) (string, string, map[string]any, bool) {
	if strings.TrimSpace(workspace) == "" {
		return "", "", nil, false
	}
	ws, err := evidence.ResolvePathStrict(workspace)
	if err != nil {
		return "", "", nil, false
	}
	if info, sErr := os.Stat(ws); sErr != nil || !info.IsDir() {
		return "", "", nil, false
	}
	prepPath, bundlesDir := filepath.Join(ws, "preparation.json"), filepath.Join(ws, "bundles")
	if !isRegularFile(prepPath) || !isRegularDir(bundlesDir) {
		return "", "", nil, false
	}
	val, err := readPrepJSON(prepPath)
	if err != nil {
		return "", "", nil, false
	}
	prep, ok := val.(map[string]any)
	if !ok || prep["kind"] != communityInitKind {
		return "", "", nil, false
	}
	if _, ok := prep["bundles"].([]any); !ok {
		return "", "", nil, false
	}
	return prepPath, bundlesDir, prep, true
}

func readPrepJSON(target string) (any, error) {
	f, err := os.Open(target)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxPrepJSONBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxPrepJSONBytes || !utf8.Valid(raw) {
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	val, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	return val, nil
}

func recordedBundleSHA(prep, item map[string]any, name string) (string, bool) {
	if recorded, ok := item["bundle_sha256"].(string); ok {
		return recorded, true
	}
	if topName, _ := prep["bundle"].(string); topName == name {
		if top, ok := prep["bundle_sha256"].(string); ok {
			return top, true
		}
	}
	return "", false
}

func updatePrepSHA(prep, item map[string]any, name, expectedSHA string) bool {
	dirty := false
	if cur, ok := item["bundle_sha256"].(string); !ok || cur != expectedSHA {
		item["bundle_sha256"] = expectedSHA
		dirty = true
	}
	if topName, _ := prep["bundle"].(string); topName == name {
		if top, ok := prep["bundle_sha256"].(string); !ok || top != expectedSHA {
			prep["bundle_sha256"] = expectedSHA
			dirty = true
		}
	}
	return dirty
}

func isManagedBuiltinCopy(prep, item map[string]any, name, currentSHA string) bool {
	recorded, ok := recordedBundleSHA(prep, item, name)
	if !ok || currentSHA != recorded {
		return false
	}
	source, exists := item["bundle_source"]
	if source == "builtin" {
		return true
	}
	if exists && source != nil {
		return false
	}
	return legacyBuiltinBundleSHA256[name][currentSHA]
}

func syncBundleEntry(prep, item map[string]any, bundlesDir, name string) (bool, bool, error) {
	target := filepath.Join(bundlesDir, name+".json")
	if !isRegularFile(target) {
		return false, false, nil
	}
	expectedRaw, err := bundles.BundleBytes(name)
	if err != nil {
		return false, false, err
	}
	expectedSHA := evidence.SHA256Bytes(expectedRaw)
	currentRaw, err := os.ReadFile(target)
	if err != nil {
		return false, false, err
	}
	currentSHA := evidence.SHA256Bytes(currentRaw)
	if currentSHA == expectedSHA {
		return false, updatePrepSHA(prep, item, name, expectedSHA), nil
	}
	if !isManagedBuiltinCopy(prep, item, name, currentSHA) {
		return false, false, nil
	}
	if err := atomicWriteFile(target, expectedRaw, "."+filepath.Base(target)+"."); err != nil {
		return false, false, err
	}
	item["bundle_source"] = "builtin"
	updatePrepSHA(prep, item, name, expectedSHA)
	return true, true, nil
}

func atomicWriteFile(target string, data []byte, prefix string) error {
	dir := filepath.Dir(target)
	tmp, err := os.CreateTemp(dir, prefix+"*.tmp")
	if err != nil {
		return err
	}
	tmpName, cleanup := tmp.Name(), true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	_, err = tmp.Write(data)
	if sErr := tmp.Sync(); err == nil {
		err = sErr
	}
	if cErr := tmp.Close(); err == nil {
		err = cErr
	}
	if err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(tmpName, 0o600); err != nil {
			return err
		}
	}
	if err := renamePathWithRetry(tmpName, target, false); err != nil {
		return err
	}
	cleanup = false
	if runtime.GOOS != "windows" {
		if err := os.Chmod(target, 0o600); err != nil {
			return err
		}
		if f, err := os.Open(dir); err == nil {
			_ = f.Sync()
			_ = f.Close()
		}
	}
	return nil
}

// --- Shared filesystem & path-preservation helpers ---

func splitParentPreserveLinks(raw string) (string, string, string, error) {
	abs, err := evidence.AbsolutePreserveLinks(raw)
	if err != nil {
		return "", "", "", err
	}
	vol := filepath.VolumeName(abs)
	rest, sep, root := abs[len(vol):], string(os.PathSeparator), vol
	if len(rest) > 0 && isPathSepByte(rest[0]) {
		root = vol + sep
		for len(rest) > 0 && isPathSepByte(rest[0]) {
			rest = rest[1:]
		}
	}
	var segs []string
	start := 0
	for i := 0; i <= len(rest); i++ {
		if i == len(rest) || isPathSepByte(rest[i]) {
			if seg := rest[start:i]; seg != "" && seg != "." {
				segs = append(segs, seg)
			}
			start = i + 1
		}
	}
	if len(segs) == 0 {
		return root, root, "", nil
	}
	norm := root + strings.Join(segs, sep)
	if len(segs) == 1 {
		return norm, root, segs[0], nil
	}
	return norm, root + strings.Join(segs[:len(segs)-1], sep), segs[len(segs)-1], nil
}

func resolveOutputUnderParent(parent, name string) (string, error) {
	resolvedParent, err := evidence.ResolvePathStrict(parent)
	if err != nil {
		return "", err
	}
	pInfo, err := os.Stat(resolvedParent)
	if err != nil {
		return "", err
	}
	if !pInfo.IsDir() {
		return "", &os.PathError{Op: "stat", Path: resolvedParent, Err: syscall.ENOTDIR}
	}
	if name == "" {
		return resolvedParent, nil
	}
	return filepath.Join(resolvedParent, name), nil
}

func validateNewPath(rawOut string, inputs []string) (string, error) {
	norm, parent, name, err := splitParentPreserveLinks(rawOut)
	if err != nil {
		return "", err
	}
	if _, lErr := os.Lstat(norm); lErr == nil {
		return "", NewPrepError("output_exists", 2, nil)
	} else if !errors.Is(lErr, os.ErrNotExist) {
		return "", lErr
	}
	resolved, err := resolveOutputUnderParent(parent, name)
	if err != nil {
		return "", err
	}
	for _, src := range inputs {
		if src == "" {
			continue
		}
		resolvedSrc, rErr := evidence.ResolvePath(src)
		if rErr != nil {
			return "", rErr
		}
		if isRelativeTo(resolvedSrc, resolved) {
			return "", NewPrepError("invalid_input", 2, nil)
		}
	}
	return resolved, nil
}

func createNewDir(rawOut string, inputs []string) (*outputDir, error) {
	resolved, err := validateNewPath(rawOut, inputs)
	if err != nil {
		return nil, err
	}
	return openAnchoredDir(resolved, true)
}

func isPathSepByte(b byte) bool       { return b == '/' || (runtime.GOOS == "windows" && b == '\\') }
func isLinkedInfo(i os.FileInfo) bool { return i.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 }

func isRegularFile(p string) bool {
	info, err := os.Lstat(p)
	return err == nil && !isLinkedInfo(info) && info.Mode().IsRegular()
}

func isRegularDir(p string) bool {
	info, err := os.Lstat(p)
	return err == nil && !isLinkedInfo(info) && info.IsDir()
}

func isRelativeTo(target, root string) bool {
	rel, err := filepath.Rel(root, target)
	return err == nil && (rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))))
}

func mapOutputTreeErr(err error) error {
	if errors.Is(err, os.ErrExist) || errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) {
		return NewPrepError("output_exists", 2, nil)
	}
	return err
}

func marshalIndentedJSON(value any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
