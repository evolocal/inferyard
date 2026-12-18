package progress

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"

	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/evidence"
)

var (
	candidateKinds = []string{"config_candidate.v1", "local-engine-candidate.v1"}
	bindingKinds   = []string{"config_binding.v1", "local-engine-binding-output.v1"}

	legacyBuiltinBundleSHA256 = map[string]map[string]bool{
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
)

type prepRecord struct {
	dir    string
	record map[string]any
}

func preflightFiles(workspace string) ([]string, error) {
	root := filepath.Join(workspace, "preflight")
	info, err := os.Stat(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, unreadableErr(err)
	}
	if !info.IsDir() {
		return nil, unreadableErr(errors.New("preflight root is not a directory"))
	}
	var out []string
	direct := filepath.Join(root, "device-preflight.json")
	if pathExists(direct) {
		out = append(out, direct)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var nested []string
	for _, entry := range entries {
		child := filepath.Join(root, entry.Name())
		if !isDir(child) {
			continue
		}
		cand := filepath.Join(child, "device-preflight.json")
		if pathExists(cand) {
			nested = append(nested, cand)
		}
	}
	sort.Slice(nested, func(i, j int) bool {
		return comparePathParts(nested[i], nested[j]) < 0
	})
	return append(out, nested...), nil
}

func validateWorkspacePreflights(ctx context.Context, workspace string) error {
	files, err := preflightFiles(workspace)
	if err != nil {
		return err
	}
	for _, p := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		val, err := readPrepJSON(p)
		if err != nil {
			return err
		}
		rec, ok := val.(map[string]any)
		if !ok {
			return unreadableErr(errors.New("preflight must be JSON object"))
		}
		kind, _ := rec["kind"].(string)
		hw, okHW := rec["hardware"].(map[string]any)
		recom, okRec := rec["recommendation"].(map[string]any)
		if kind != "device_preflight.v1" || !okHW || hw == nil || !okRec || recom == nil {
			return unreadableErr(errors.New("invalid preflight document"))
		}
	}
	return nil
}

func latestPreflight(workspace string) (string, error) {
	files, err := preflightFiles(workspace)
	if err != nil {
		return "", err
	}
	return latestPath(files)
}

func loadPrepRecords(
	ctx context.Context,
	root string,
	kinds []string,
	requiredKeys []string,
	readableKey string,
) ([]prepRecord, error) {
	markers, err := artifactPaths(root, "preparation.json")
	if err != nil {
		return nil, err
	}
	records := make([]prepRecord, 0, len(markers))
	for _, marker := range markers {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rec, err := readPreparation(marker, kinds...)
		if err != nil {
			return nil, err
		}
		for _, key := range requiredKeys {
			if _, err := requiredPath(rec, key); err != nil {
				return nil, err
			}
		}
		target, err := requiredPath(rec, readableKey)
		if err != nil {
			return nil, err
		}
		if _, err := os.ReadFile(target); err != nil {
			return nil, err
		}
		records = append(records, prepRecord{dir: filepath.Dir(marker), record: rec})
	}
	return records, nil
}

func loadCandidates(ctx context.Context, workspace string) ([]prepRecord, error) {
	return loadPrepRecords(ctx, filepath.Join(workspace, "candidates"), candidateKinds, []string{"bundle"}, "candidate")
}

func loadBindings(ctx context.Context, workspace string) ([]prepRecord, error) {
	return loadPrepRecords(ctx, filepath.Join(workspace, "bound"), bindingKinds, []string{"candidate"}, "config")
}

func loadSyncableWorkspace(workspace string) (string, map[string]any, bool) {
	ws, err := resolveStrict(workspace)
	if err != nil {
		return "", nil, false
	}
	prepPath := filepath.Join(ws, "preparation.json")
	bundlesDir := filepath.Join(ws, "bundles")
	if !isDir(ws) || !isRegularFile(prepPath) || !isRegularDir(bundlesDir) {
		return "", nil, false
	}
	val, err := readPrepJSON(prepPath)
	if err != nil {
		return "", nil, false
	}
	prep, ok := val.(map[string]any)
	if !ok || prep["kind"] != "community_init.v1" {
		return "", nil, false
	}
	if _, ok := prep["bundles"].([]any); !ok {
		return "", nil, false
	}
	return bundlesDir, prep, true
}

func recordedBundleSHA(prep, item map[string]any, name string) (string, bool) {
	if recorded, ok := item["bundle_sha256"].(string); ok {
		return recorded, true
	}
	if prepName, _ := prep["bundle"].(string); prepName == name {
		if top, ok := prep["bundle_sha256"].(string); ok {
			return top, true
		}
	}
	return "", false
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

func pendingWorkspaceBundleBytes(workspace, name string) []byte {
	bundlesDir, prep, ok := loadSyncableWorkspace(workspace)
	if !ok {
		return nil
	}
	knownNames, err := bundles.BundleNames()
	if err != nil || !slices.Contains(knownNames, name) {
		return nil
	}
	rawEntries, _ := prep["bundles"].([]any)
	for _, rawItem := range rawEntries {
		item, ok := rawItem.(map[string]any)
		if !ok {
			continue
		}
		entryName, ok := item["bundle"].(string)
		if !ok || entryName != name {
			continue
		}
		target := filepath.Join(bundlesDir, entryName+".json")
		if !isRegularFile(target) {
			return nil
		}
		expectedRaw, err := bundles.BundleBytes(entryName)
		if err != nil {
			return nil
		}
		currentRaw, err := os.ReadFile(target)
		if err != nil {
			return nil
		}
		currentSHA := evidence.SHA256Bytes(currentRaw)
		if currentSHA != evidence.SHA256Bytes(expectedRaw) && isManagedBuiltinCopy(prep, item, entryName, currentSHA) {
			return expectedRaw
		}
	}
	return nil
}

func candidateVersionMatches(record map[string]any, expectedVersion string) bool {
	candPath, _ := record["candidate"].(string)
	raw, err := os.ReadFile(candPath)
	if err != nil {
		return true
	}
	parsed, err := config.ParseTOML(raw, "candidate", "invalid")
	if err != nil {
		return true
	}
	declared, ok := parsed["bundle"].(map[string]any)
	if !ok {
		return true
	}
	declaredVersion, ok := declared["version"].(string)
	return !ok || declaredVersion == expectedVersion
}

func matchingBundleCandidates(
	records []prepRecord,
	workspace, name, bundlePath string,
) ([]prepRecord, error) {
	if pendingWorkspaceBundleBytes(workspace, name) != nil {
		out := make([]prepRecord, 0, len(records))
		for _, rec := range records {
			bStr, _ := rec.record["bundle"].(string)
			resolved, err := resolveNonStrict(bStr)
			if err != nil || resolved != bundlePath {
				out = append(out, rec)
			}
		}
		return out, nil
	}
	bundleVal, err := readPrepJSON(bundlePath)
	if err != nil {
		return nil, err
	}
	bundleMap, ok := bundleVal.(map[string]any)
	if !ok {
		return records, nil
	}
	expectedVersion, ok := bundleMap["version"].(string)
	if !ok {
		return records, nil
	}
	out := make([]prepRecord, 0, len(records))
	for _, rec := range records {
		bStr, _ := rec.record["bundle"].(string)
		resolved, err := resolveNonStrict(bStr)
		if err != nil || resolved != bundlePath || candidateVersionMatches(rec.record, expectedVersion) {
			out = append(out, rec)
		}
	}
	return out, nil
}

func pathInWorkspace(workspace string, raw any) bool {
	s, ok := raw.(string)
	if !ok || s == "" || !filepath.IsAbs(s) {
		return false
	}
	resolved, err := resolveNonStrict(s)
	if err != nil {
		return false
	}
	return isRelativeTo(resolved, workspace)
}

func planBelongsToWorkspace(workspace string, plan any) bool {
	planMap, ok := plan.(map[string]any)
	if !ok {
		return false
	}
	rawBindings, ok := planMap["runtime_bindings"].([]any)
	if !ok {
		return false
	}
	for _, item := range rawBindings {
		bm, ok := item.(map[string]any)
		if ok && pathInWorkspace(workspace, bm["source_directory"]) {
			return true
		}
	}
	return false
}

func runBelongsToWorkspace(workspace, bundlePath string, plan, cfg map[string]any) bool {
	if planBelongsToWorkspace(workspace, plan) {
		return true
	}
	bundleCfg, ok := cfg["bundle"].(map[string]any)
	if !ok {
		return false
	}
	raw, ok := bundleCfg["path"].(string)
	if !ok || raw == "" || !filepath.IsAbs(raw) {
		return false
	}
	resolved, err := resolveNonStrict(raw)
	if err != nil {
		return false
	}
	return resolved == bundlePath || isRelativeTo(resolved, workspace)
}

func runMetaBelongsToWorkspace(workspace, bundlePath string, runtimeBindings []string, cfgBundlePath string) bool {
	for _, sd := range runtimeBindings {
		if pathInWorkspace(workspace, sd) {
			return true
		}
	}
	if cfgBundlePath == "" || !filepath.IsAbs(cfgBundlePath) {
		return false
	}
	resolved, err := resolveNonStrict(cfgBundlePath)
	if err != nil {
		return false
	}
	return resolved == bundlePath || isRelativeTo(resolved, workspace)
}
