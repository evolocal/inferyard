package core

import (
	"encoding/json"
	"inferyard/internal/catalog"
	"inferyard/studio/internal/inferyard"
)

// BuildFallbackModelCatalogSnapshotFromDevice evaluates root models/ in-memory using the
// canonical internal/catalog hardware extractor on the raw device snapshot JSON.
func BuildFallbackModelCatalogSnapshotFromDevice(rawDeviceJSON json.RawMessage) inferyard.ModelCatalogSnapshot {
	repo, evMap := loadRepoModelsOnce()
	hw := catalog.ExtractHardwareProfile(rawDeviceJSON)
	snap := catalog.RecommendCatalog(repo, evMap, hw, catalog.RecommendOptions{SourceKind: "bundled"})
	return snap
}

// BuildFallbackModelCatalogSnapshot evaluates root models/ in-memory for tests and preview mode
// by delegating directly to the shared internal/catalog evaluator.
func BuildFallbackModelCatalogSnapshot(platform, backend string, vramBytes, ramBytes, diskFreeBytes int64, gpuLabel string) inferyard.ModelCatalogSnapshot {
	repo, evMap := loadRepoModelsOnce()
	hw := catalog.HardwareProfile{
		Platform:      platform,
		Backend:       backend,
		RAMTotalBytes: ramBytes,
		VRAMBytes:     vramBytes,
		GPULabel:      gpuLabel,
	}
	if diskFreeBytes > 0 {
		hw.DiskFreeBytes = &diskFreeBytes
	}
	snap := catalog.RecommendCatalog(repo, evMap, hw, catalog.RecommendOptions{SourceKind: "bundled"})
	return snap
}
