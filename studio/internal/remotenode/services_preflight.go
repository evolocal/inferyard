package remotenode

import (
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"

	"inferyard/internal/bundles"
	"inferyard/internal/catalog"
	"inferyard/internal/logging"
	"inferyard/internal/platforms"
	"inferyard/internal/preflight"
	"inferyard/studio/internal/remote"
)

var (
	remoteHardwareProfileFn = defaultRemoteHardwareProfile
	remoteModelSizeBytesFn  = measureRemoteModelPathBytes
	remoteDiskFreeBytesFn   = platforms.DiskFreeBytes
)

func defaultRemoteHardwareProfile() catalog.HardwareProfile {
	hw := catalog.DetectLocalHardware("")
	if hw.RAMAvailableBytes == nil {
		if avail, ok := platforms.HostAvailableMemoryBytes(); ok && avail >= 0 {
			hw.RAMAvailableBytes = &avail
		}
	}
	if hw.VRAMAvailableBytes == nil && strings.EqualFold(hw.Backend, "cuda") {
		snap := platforms.NVIDIASnapshotFresh(context.Background())
		if status, _ := snap["status"].(string); status == "observed" {
			if devs, ok := snap["devices"].([]any); ok {
				var maxFree int64
				found := false
				for _, item := range devs {
					if m, ok := item.(map[string]any); ok {
						if free, ok := jsonNumberInt64(m["memory_free_bytes"]); ok && (!found || free > maxFree) {
							maxFree, found = free, true
						}
					}
				}
				if found {
					hw.VRAMAvailableBytes = &maxFree
				}
			}
		}
	}
	return hw
}

func measureRemoteModelPathBytes(raw string) int64 {
	p := strings.TrimSpace(raw)
	if p == "" {
		return 0
	}
	info, err := os.Stat(p)
	if err != nil {
		return 0
	}
	if info.Mode().IsRegular() {
		return info.Size()
	}
	if !info.IsDir() {
		return 0
	}
	var total int64
	_ = filepath.WalkDir(p, func(_ string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return nil
		}
		if fi, sErr := d.Info(); sErr == nil && fi.Mode().IsRegular() {
			total += fi.Size()
		}
		return nil
	})
	return total
}

func roundRemoteGB(b int64) float64 {
	if b <= 0 {
		return 0
	}
	return math.Round((float64(b)/float64(catalog.GiB))*100) / 100
}

func checkRemoteHostMemoryGate(modelPath, engineFamily string, contextSize int64, gpuLayers *int, extraArgs []string, activeServices []ServiceRecord, forceOverride bool) *remote.RPCError {
	modelBytes := remoteModelSizeBytesFn(modelPath)
	if modelBytes <= 0 {
		return nil
	}
	hw := remoteHardwareProfileFn()
	if hw.RAMTotalBytes <= 0 && hw.VRAMBytes <= 0 {
		return nil
	}
	ctxSize := cmp.Or(contextSize, int64(8192))
	var managedUsed int64
	for _, svc := range activeServices {
		if isActiveServiceStatus(svc.Status) && svc.MemoryBytes != nil && *svc.MemoryBytes > 0 {
			managedUsed += *svc.MemoryBytes
		}
	}
	spec := preflight.TargetSpec{
		ModelBytes:     modelBytes,
		EngineFamily:   strings.TrimSpace(engineFamily),
		GPULayers:      gpuLayers,
		ExtraArgs:      extraArgs,
		ContextSize:    ctxSize,
		MinContextSize: ctxSize,
		Mode:           preflight.ModeRun,
		Installed:      true,
		OverrideMemory: forceOverride,
	}
	verdict := preflight.Evaluate(spec, preflight.HardwareSnapshot{
		Profile:          hw,
		ManagedUsedBytes: managedUsed,
	})
	bd := verdict.Breakdown
	if bd.HardwareCapBytes <= 0 || bd.EstimatedMemBytes <= bd.AvailableBytes {
		return nil
	}
	estGB := roundRemoteGB(bd.EstimatedMemBytes)
	availGB := roundRemoteGB(bd.AvailableBytes)
	capGB := roundRemoteGB(bd.HardwareCapBytes)
	if forceOverride {
		logging.Component("remotenode").Warn("remote_memory_override",
			"model_path", modelPath,
			"engine_family", engineFamily,
			"context_size", ctxSize,
			"required_gb", estGB,
			"remaining_gb", availGB,
			"cap_gb", capGB,
		)
		return nil
	}
	return &remote.RPCError{
		Code:    "insufficient_memory",
		Message: fmt.Sprintf("insufficient memory: estimated %.1f GiB needed, %.1f GiB available", estGB, availGB),
		Details: map[string]any{
			"required_gb":  estGB,
			"estimated_gb": estGB,
			"remaining_gb": availGB,
			"available_gb": availGB,
			"cap_gb":       capGB,
		},
	}
}

func (m *ServiceManager) checkStartMemory(parsed parsedServiceStart, plan servicePlanResult) *remote.RPCError {
	var active []ServiceRecord
	if m != nil && m.receipts != nil {
		active = m.receipts.ListServices()
	}
	return checkRemoteHostMemoryGate(plan.ModelPath, cmp.Or(plan.Family, plan.Engine), plan.ContextSize, parsed.gpuLayers, plan.ExtraArgs, active, parsed.forceMemoryOverride)
}

func candidateRunDefaultContext(bundleIDs []string, requested *int) int64 {
	if requested != nil && *requested > 0 {
		return int64(*requested)
	}
	ctxSize := int64(8192)
	for _, b := range bundleIDs {
		if rec := int64(bundles.RecommendedContextSize(nil, strings.TrimSpace(b))); rec > ctxSize {
			ctxSize = rec
		}
	}
	return ctxSize
}

func (m *JobManager) checkCandidateMemory(spec candidateRunSpec) *remote.RPCError {
	if strings.TrimSpace(spec.ReuseServiceID) != "" {
		return nil
	}
	var active []ServiceRecord
	if m != nil && m.services != nil && m.services.receipts != nil {
		active = m.services.receipts.ListServices()
	}
	ctxSize := candidateRunDefaultContext(spec.Bundles, spec.ContextSize)
	return checkRemoteHostMemoryGate(spec.ModelPath, spec.EngineFamily, ctxSize, nil, nil, active, spec.ForceMemoryOverride)
}

func checkRemoteDownloadDiskSpace(targetDir string, totalBytes int64) *remote.RPCError {
	if totalBytes <= 0 {
		return nil
	}
	minDisk := catalog.DefaultMinDiskBytes(totalBytes)
	if minDisk <= 0 {
		return nil
	}
	probe := targetDir
	for probe != "" && probe != filepath.Dir(probe) {
		if _, err := os.Stat(probe); err == nil {
			break
		}
		probe = filepath.Dir(probe)
	}
	free, err := remoteDiskFreeBytesFn(probe)
	if err != nil || free < 0 || free >= minDisk {
		return nil
	}
	return &remote.RPCError{
		Code:    "insufficient_disk_space",
		Message: fmt.Sprintf("insufficient disk space: need %d bytes, available %d bytes", minDisk, free),
		Details: map[string]any{
			"required_bytes":  minDisk,
			"available_bytes": free,
			"model_bytes":     totalBytes,
		},
	}
}
