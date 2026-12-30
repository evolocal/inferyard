package runtime

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/evidence"
	"inferyard/internal/store"
)

func TestSingleRunSealsMemoryOverrideIntoManifestAndStore(t *testing.T) {
	ctx := context.Background()
	env := setupPrismTestEnv(t, 1)
	wsDir := t.TempDir()
	wdb, err := store.OpenWorkspaceDB(wsDir, store.OpenOptions{RootDir: wsDir})
	mustNoErr(t, err)
	defer func() { _ = wdb.Close() }()

	res := ExecuteSingleRun(ctx, env.singleOpts(func(o *SingleRunOptions) {
		o.MemoryOverride = true
		o.WorkspaceDB = wdb
	}))
	assertT(t, res.ExitCode == 0 && res.EvidenceDir != nil && res.RunID != nil, "single run failed: %+v", res)

	manifest, err := evidence.ReadJSONObject(filepath.Join(*res.EvidenceDir, "manifest.json"))
	mustNoErr(t, err)
	assertT(t, manifest["memory_override"] == true, "expected manifest.memory_override=true, got %+v", manifest)
	mustNoErr(t, evidence.ValidateManifestDocument(manifest))

	stored, found, err := wdb.GetRun(ctx, *res.RunID)
	mustNoErr(t, err)
	assertT(t, found && stored.MemoryOverride && strings.Contains(stored.ConfigSnapshotJSON, `"memory_override":true`),
		"expected store run to preserve memory_override: found=%v flag=%v cfg=%s", found, stored.MemoryOverride, stored.ConfigSnapshotJSON)
}
