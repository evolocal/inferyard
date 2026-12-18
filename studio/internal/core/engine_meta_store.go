package core

import (
	"context"
	"encoding/json"
	"fmt"
	"inferyard/internal/store"
	"path/filepath"
	"strings"
	"time"
)

type persistedEngineMetaPayload struct {
	HasReceipt bool                 `json:"has_receipt"`
	Receipt    managedEngineReceipt `json:"receipt,omitempty"`
}

func formatEngineStatSig(manifestSig, dirSig fileStatSig, legacyPaths []string, legacySigs []fileStatSig) string {
	var b strings.Builder
	fmt.Fprintf(&b, "m:%t:%t:%d:%d|d:%t:%d", manifestSig.exists, manifestSig.regular, manifestSig.size, manifestSig.modTime, dirSig.exists, dirSig.modTime)
	for i, p := range legacyPaths {
		s := legacySigs[i]
		fmt.Fprintf(&b, "|l:%s:%t:%d:%d", filepath.Base(p), s.regular, s.size, s.modTime)
	}
	return b.String()
}

// readManagedEngineReceiptPersistent checks in-memory cache first, then workspace.db `engines`
// by (dir_path, stat_sig) on cold start, and persists misses back to SQLite.
func readManagedEngineReceiptPersistent(wsDB *store.WorkspaceDB, installDir string) (managedEngineReceipt, bool) {
	if wsDB == nil {
		return readManagedEngineReceiptCached(installDir)
	}
	cleanDir := filepath.Clean(strings.TrimSpace(installDir))
	if cleanDir == "" || cleanDir == "." {
		return managedEngineReceipt{}, false
	}
	manifestPath, _, hasManifestPath := engineManifestPathAndKey(cleanDir)
	if !hasManifestPath {
		manifestPath = ""
	}
	mgen := manifestCacheGen.Load()
	managedReceiptCacheMu.RLock()
	cached, hit := managedReceiptCache[cleanDir]
	managedReceiptCacheMu.RUnlock()
	if hit && managedReceiptCacheMatches(cached, manifestPath, cleanDir, mgen) {
		return cached.receipt, cached.ok
	}

	var msig fileStatSig
	if manifestPath != "" {
		msig, _ = lstatSig(manifestPath)
	}
	dsig, dErr := lstatSig(cleanDir)
	var legacyPaths []string
	var legacySigs []fileStatSig
	if dErr == nil && dsig.exists {
		for _, name := range legacyManagedReceiptFilenames {
			p := filepath.Join(cleanDir, name)
			if sig, err := lstatSig(p); err == nil && sig.exists {
				legacyPaths = append(legacyPaths, p)
				legacySigs = append(legacySigs, sig)
			}
		}
	}

	statSig := formatEngineStatSig(msig, dsig, legacyPaths, legacySigs)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	if dErr == nil && dsig.exists {
		if row, found, err := wsDB.GetEngineMeta(ctx, cleanDir, statSig); err == nil && found {
			var payload persistedEngineMetaPayload
			if json.Unmarshal([]byte(row.MetadataJSON), &payload) == nil {
				entry := cachedManagedReceipt{
					manifestGen: manifestCacheGen.Load(),
					manifestSig: msig,
					dirSig:      dsig,
					legacyPaths: legacyPaths,
					legacySigs:  legacySigs,
					receipt:     payload.Receipt,
					ok:          payload.HasReceipt,
				}
				managedReceiptCacheMu.Lock()
				if len(managedReceiptCache) >= 512 {
					clear(managedReceiptCache)
				}
				managedReceiptCache[cleanDir] = entry
				managedReceiptCacheMu.Unlock()
				return payload.Receipt, payload.HasReceipt
			}
		}
	}

	receipt, ok := readManagedEngineReceiptUncached(cleanDir)
	if dErr == nil && dsig.exists {
		entry := cachedManagedReceipt{
			manifestGen: manifestCacheGen.Load(),
			manifestSig: msig,
			dirSig:      dsig,
			legacyPaths: legacyPaths,
			legacySigs:  legacySigs,
			receipt:     receipt,
			ok:          ok,
		}
		managedReceiptCacheMu.Lock()
		if len(managedReceiptCache) >= 512 {
			clear(managedReceiptCache)
		}
		managedReceiptCache[cleanDir] = entry
		managedReceiptCacheMu.Unlock()

		if raw, err := json.Marshal(persistedEngineMetaPayload{HasReceipt: ok, Receipt: receipt}); err == nil {
			_ = wsDB.UpsertEngineMeta(ctx, store.EngineMetaRow{
				DirPath:      cleanDir,
				StatSig:      statSig,
				Family:       receipt.Family,
				Version:      receipt.Version,
				ReleaseID:    receipt.ReleaseID,
				BuildID:      receipt.BuildID,
				InstallMode:  receipt.InstallMode,
				SourceURL:    receipt.SourceURL,
				InstalledAt:  receipt.InstalledAt,
				Managed:      ok,
				MetadataJSON: string(raw),
			})
		}
	}
	return receipt, ok
}

// clearManagedEngineMemoryCache resets in-process engine receipt/manifest caches (for cold-start tests).
func clearManagedEngineMemoryCache() {
	managedReceiptCacheMu.Lock()
	clear(managedReceiptCache)
	managedReceiptCacheMu.Unlock()
	manifestCacheMu.Lock()
	clear(manifestCache)
	manifestCacheMu.Unlock()
}

func (s *Service) workspaceDBForEngineCache() *store.WorkspaceDB {
	ws := s.currentWorkspaceRoot()
	if !canUseWorkspaceAssetCache(ws) {
		return nil
	}
	wdb, _, err := s.workspaceDBFor(ws, true)
	if err != nil {
		return nil
	}
	return wdb
}
