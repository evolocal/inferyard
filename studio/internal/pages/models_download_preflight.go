package pages

import (
	"strings"

	"inferyard/internal/catalog"
	"inferyard/studio/internal/core"
)

const (
	managedVenvDefaultEstimateBytes = int64(512 << 20)
	managedVenvVLLMEstimateBytes    = int64(2 * catalog.GiB)
	mlxVLMRepairEstimateBytes       = int64(256 << 20)
)

func estimateCatalogEntryDownloadBytes(entry core.CatalogEntry) int64 {
	total := max(int64(0), entry.Bytes)
	for _, rt := range entry.AllRuntimeArchives() {
		total += max(int64(0), rt.Bytes)
	}
	return total
}

func estimateIntentModelDownloadBytes(intent modelDownloadIntent) int64 {
	if intent.EstimatedBytes > 0 {
		return intent.EstimatedBytes
	}
	if intent.IsPolystrataPack && intent.PolystrataReq.TotalBytes > 0 {
		return intent.PolystrataReq.TotalBytes
	}
	if id := strings.TrimSpace(intent.ModelID); id != "" {
		if entry, ok := core.CatalogEntryByID(id); ok {
			if total := estimateCatalogEntryDownloadBytes(entry); total > 0 {
				return total
			}
		}
		if _, art := findCatalogArtifactByID(id); art != nil && art.DownloadBytes > 0 {
			return art.DownloadBytes
		}
	}
	if src := strings.TrimSpace(intent.SourceURL); src != "" {
		if entry, ok := core.CatalogEntryByURL(src); ok {
			if total := estimateCatalogEntryDownloadBytes(entry); total > 0 {
				return total
			}
		}
	}
	if intent.RemoteReq.TotalBytes > 0 {
		return intent.RemoteReq.TotalBytes
	}
	return 0
}

func estimatePlanEngineDownloadBytes(plan modelDownloadPlan) int64 {
	if plan.Kind == modelDownloadRepairMLXVLM {
		return mlxVLMRepairEstimateBytes
	}
	if total := plan.Build.TotalBytes(); total > 0 {
		return total
	}
	switch plan.Build.AcquireMode {
	case core.EngineAcquireManagedVenv:
		if strings.EqualFold(strings.TrimSpace(plan.Family.ID), "vllm") {
			return managedVenvVLLMEstimateBytes
		}
		return managedVenvDefaultEstimateBytes
	case core.EngineAcquireManagedSetup:
		return managedVenvDefaultEstimateBytes
	default:
		return 0
	}
}

func (s *viewState) availableLocalDiskFreeBytes() *int64 {
	if s.service != nil {
		if free := s.service.LocalModelDiskFreeBytes(); free != nil {
			return free
		}
	}
	if s.registry.DiskFreeBytes != nil {
		return s.registry.DiskFreeBytes
	}
	if prof := catalog.ExtractHardwareProfile(s.device.Snapshot); prof.DiskFreeBytes != nil {
		return prof.DiskFreeBytes
	}
	return nil
}

func (s *viewState) checkCombinedLocalDownloadDiskSpace(intent modelDownloadIntent, plan modelDownloadPlan) *core.ApiError {
	modelBytes := estimateIntentModelDownloadBytes(intent)
	engineBytes := estimatePlanEngineDownloadBytes(plan)
	if modelBytes <= 0 && engineBytes <= 0 {
		return nil
	}
	return core.CheckCombinedDiskSpaceWithFree(s.availableLocalDiskFreeBytes(), modelBytes, engineBytes)
}
