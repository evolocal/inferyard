package provisioning

import (
	"errors"
	"os"
	"path/filepath"

	"inferyard/internal/bundles"
	"inferyard/internal/evidence"
)

func stageMissingWorkspaceBundles(prep map[string]any, bundlesDir string) (bool, bool, error) {
	wsBundles, err := bundles.WorkspaceBundles()
	if err != nil || len(wsBundles) == 0 {
		return false, false, err
	}
	defBundles, err := bundles.DefaultBundles()
	if err != nil {
		return false, false, err
	}
	rawEntries, ok := prep["bundles"].([]any)
	if !ok || !isStandardManagedWorkspace(prep, rawEntries, defBundles) {
		return false, false, nil
	}
	present := make(map[string]bool, len(rawEntries))
	for _, rawItem := range rawEntries {
		if item, ok := rawItem.(map[string]any); ok {
			if name, okName := item["bundle"].(string); okName {
				present[name] = true
			}
		}
	}

	stagedAny, dirty := false, false
	for _, name := range wsBundles {
		if present[name] {
			continue
		}
		entry, wrote, okStage, err := stageOneWorkspaceBundle(bundlesDir, name)
		if err != nil {
			return false, false, err
		}
		if !okStage {
			continue
		}
		rawEntries = append(rawEntries, entry)
		present[name] = true
		stagedAny = stagedAny || wrote
		dirty = true
	}
	if dirty {
		prep["bundles"] = rawEntries
	}
	return stagedAny, dirty, nil
}

func isStandardManagedWorkspace(prep map[string]any, rawEntries []any, defBundles []string) bool {
	if len(rawEntries) == 0 {
		return false
	}
	if rawDef, exists := prep["default_bundles"]; exists {
		if !matchesStringList(rawDef, defBundles) {
			return false
		}
	}
	names := make([]string, 0, len(rawEntries))
	for _, rawItem := range rawEntries {
		item, ok := rawItem.(map[string]any)
		if !ok {
			return false
		}
		name, okName := item["bundle"].(string)
		if !okName || !isBuiltinEntrySource(prep, item, name) {
			return false
		}
		names = append(names, name)
	}
	return bundles.IsStandardWorkspaceBundleSet(names)
}

func matchesStringList(raw any, want []string) bool {
	items, ok := raw.([]any)
	if !ok || len(items) != len(want) {
		return false
	}
	for i, item := range items {
		s, okStr := item.(string)
		if !okStr || s != want[i] {
			return false
		}
	}
	return true
}

func isBuiltinEntrySource(prep, item map[string]any, name string) bool {
	source, exists := item["bundle_source"]
	if source == "builtin" {
		return true
	}
	if exists && source != nil {
		return false
	}
	recorded, ok := recordedBundleSHA(prep, item, name)
	if !ok {
		return false
	}
	if legacyBuiltinBundleSHA256[name][recorded] {
		return true
	}
	expectedRaw, err := bundles.BundleBytes(name)
	return err == nil && recorded == evidence.SHA256Bytes(expectedRaw)
}

func stageOneWorkspaceBundle(bundlesDir, name string) (map[string]any, bool, bool, error) {
	expectedRaw, err := bundles.BundleBytes(name)
	if err != nil {
		return nil, false, false, err
	}
	expectedSHA := evidence.SHA256Bytes(expectedRaw)
	target := filepath.Join(bundlesDir, name+".json")

	info, statErr := os.Lstat(target)
	switch {
	case statErr == nil:
		if isLinkedInfo(info) || !info.Mode().IsRegular() {
			return nil, false, false, nil
		}
		existingRaw, rErr := os.ReadFile(target)
		if rErr != nil {
			return nil, false, false, rErr
		}
		if evidence.SHA256Bytes(existingRaw) != expectedSHA {
			return nil, false, false, nil
		}
		return newBuiltinPrepEntry(name, target, expectedSHA), false, true, nil
	case !errors.Is(statErr, os.ErrNotExist):
		return nil, false, false, statErr
	}

	if err := atomicWriteFile(target, expectedRaw, "."+filepath.Base(target)+"."); err != nil {
		return nil, false, false, err
	}
	return newBuiltinPrepEntry(name, target, expectedSHA), true, true, nil
}

func newBuiltinPrepEntry(name, target, sha string) map[string]any {
	return map[string]any{
		"bundle":        name,
		"bundle_path":   target,
		"bundle_sha256": sha,
		"bundle_source": "builtin",
	}
}
