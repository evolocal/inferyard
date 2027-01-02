package core

import (
	"cmp"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"inferyard/internal/bundles"
	"inferyard/internal/catalog"
	"inferyard/internal/supervisor"
	"inferyard/studio/internal/l10n"
)

var localDiskFreeBytesFn = DiskFreeBytesForPath

func SetTestLocalDiskFreeBytes(fn func(string) *int64) func() {
	return swapHook(&localDiskFreeBytesFn, pick(fn != nil, fn, DiskFreeBytesForPath))
}

func insufficientDiskSpaceError(modelBytes, freeBytes int64) *ApiError {
	minDisk := catalog.DefaultMinDiskBytes(modelBytes)
	return &ApiError{
		Code:    "insufficient_disk_space",
		Message: l10n.TR("device.label.insufficient_disk"),
		Details: map[string]any{
			"required_bytes":  minDisk,
			"available_bytes": freeBytes,
			"model_bytes":     modelBytes,
		},
	}
}

func localDiskFreeForRoot(root string, fallback *int64) *int64 {
	if strings.TrimSpace(root) != "" {
		if free := localDiskFreeBytesFn(root); free != nil {
			return free
		}
		if free := localDiskFreeBytesFn(filepath.Dir(root)); free != nil {
			return free
		}
	}
	return fallback
}

func (s *Service) localModelDiskFreeBytes() *int64 {
	u := s.userSettings()
	if root := s.modelsRoot(u); root != nil && strings.TrimSpace(*root) != "" {
		if free := localDiskFreeForRoot(*root, nil); free != nil {
			return free
		}
	}
	return s.Registry().DiskFreeBytes
}

func (s *Service) LocalModelDiskFreeBytes() *int64 {
	return s.localModelDiskFreeBytes()
}

func CheckCombinedDiskSpaceWithFree(free *int64, modelBytes, engineBytes int64) *ApiError {
	totalBytes := max(int64(0), modelBytes) + max(int64(0), engineBytes)
	if totalBytes <= 0 || free == nil || *free < 0 {
		return nil
	}
	if *free < catalog.DefaultMinDiskBytes(totalBytes) {
		err := insufficientDiskSpaceError(totalBytes, *free)
		if engineBytes > 0 {
			err.Details["engine_bytes"] = engineBytes
			err.Details["model_bytes"] = max(int64(0), modelBytes)
		}
		return err
	}
	return nil
}

func (s *Service) checkLocalModelDiskSpace(sourceURL string, knownBytes int64) *ApiError {
	return checkLocalModelDiskSpaceWithFree(s.localModelDiskFreeBytes(), sourceURL, knownBytes, 0)
}

func checkLocalModelDiskSpaceWithFree(free *int64, sourceURL string, knownBytes, existingPartBytes int64) *ApiError {
	totalBytes := knownBytes
	if totalBytes <= 0 && strings.TrimSpace(sourceURL) != "" {
		totalBytes = int64Val(catalogTotalBytes(sourceURL))
	}
	if totalBytes <= 0 || free == nil || *free < 0 {
		return nil
	}
	effectiveBytes := totalBytes
	if existingPartBytes > 0 {
		if existingPartBytes >= totalBytes {
			return nil
		}
		effectiveBytes = totalBytes - existingPartBytes
	}
	if *free < catalog.DefaultMinDiskBytes(effectiveBytes) {
		return insufficientDiskSpaceError(effectiveBytes, *free)
	}
	return nil
}

func findActivePartFile(dir string) (string, int64, bool) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if n := e.Name(); strings.HasSuffix(n, ".part") && !strings.HasSuffix(n, ".json.part") {
			if info, err := e.Info(); err == nil && info.Mode().IsRegular() {
				return n, info.Size(), true
			}
		}
	}
	return "", 0, false
}

func extractJSONDiskFreeBytes(raw json.RawMessage) *int64 {
	return catalog.ExtractHardwareProfile(raw).DiskFreeBytes
}

func (s *Service) checkRemoteDownloadDiskSpace(nodeID string, req NodeDownloadStartRequest) *ApiError {
	if req.Kind != "model" {
		return nil
	}
	totalBytes := req.TotalBytes
	if totalBytes <= 0 && strings.TrimSpace(req.SourceURL) != "" {
		totalBytes = int64Val(catalogTotalBytes(req.SourceURL))
	}
	if totalBytes <= 0 {
		return nil
	}
	snap, err := s.Node(nodeID)
	if err != nil {
		return nil
	}
	diskFree := ProjectNodeRegistry(snap).DiskFreeBytes
	if diskFree == nil {
		diskFree = extractJSONDiskFreeBytes(snap.DeviceSnapshot.Snapshot)
	}
	if diskFree == nil || *diskFree < 0 {
		return nil
	}
	if *diskFree < catalog.DefaultMinDiskBytes(totalBytes) {
		return insufficientDiskSpaceError(totalBytes, *diskFree)
	}
	return nil
}

func (s *Service) checkRemoteServiceMemoryGate(nodeID, modelName, engineName string, req StandaloneStartRequest) *ApiError {
	_, err := s.checkMemoryBudgetGate(nodeID, modelName, engineName, req.ContextSize, req.GPULayers, req.ExtraArgs, req.ForceMemoryOverride, false)
	return err
}

func candidateBenchmarkDefaultContext(bundleIDs []string, requested int64) int64 {
	if requested > 0 {
		return requested
	}
	ctxSize := int64(8192)
	for _, b := range bundleIDs {
		if rec := int64(bundles.RecommendedContextSize(nil, strings.TrimSpace(b))); rec > ctxSize {
			ctxSize = rec
		}
	}
	return ctxSize
}

func (s *Service) checkRemoteCandidateMemoryGate(nodeID, modelName, engineName string, req RemoteCandidateBenchmarkRequest) *ApiError {
	if strings.TrimSpace(req.ReuseServiceID) != "" {
		return nil
	}
	ctxSize := candidateBenchmarkDefaultContext(req.Bundles, req.ContextSize)
	_, err := s.CheckCandidateMemoryBudget(nodeID, modelName, engineName, int(ctxSize), req.ForceMemoryOverride)
	return err
}

func normalizeRemoteServiceError(apiErr *ApiError, rawErr string, exitHint string, logTail []string) *ApiError {
	code := ""
	detail := ""
	if apiErr != nil {
		code = strings.TrimSpace(apiErr.Code)
	}
	if trimmed := strings.TrimSpace(rawErr); trimmed != "" {
		if fCode := supervisor.ExtractFailureCode(trimmed); fCode != "" {
			if fCode == supervisor.FailureTimeout {
				code = "engine_start_timeout"
			} else {
				code = string(fCode)
			}
			if _, rest, ok := strings.Cut(trimmed, ":"); ok {
				detail = sanitizeErrorDetail(rest)
			}
		} else if code == "" {
			code = sanitizeErrorDetail(trimmed)
		}
	}
	if apiErr == nil && code == "" {
		return nil
	}
	if apiErr == nil {
		apiErr = Err(code)
	} else if code != "" && apiErr.Code != code {
		apiErr.Code = code
	}
	if apiErr.Message == "" {
		switch apiErr.Code {
		case "engine_oom":
			apiErr.Message = l10n.TR("core.engine.err.oom")
		case "model_preload_failed":
			apiErr.Message = l10n.TRf("core.engine.err.model_preload_failed", "detail", cmp.Or(detail, "preload failed"))
		case "engine_start_timeout", "startup_timeout":
			apiErr.Code = "engine_start_timeout"
			apiErr.Message = l10n.TR("core.engine.err.start_timeout")
		}
	}
	if detail != "" {
		mapPut(&apiErr.Details, "failure_detail", any(detail))
	}
	if len(logTail) > 0 {
		mapPut(&apiErr.Details, "log_tail", any(strings.Join(logTail, "\n")))
	}
	hint := cmp.Or(strings.TrimSpace(exitHint), detectServiceExitHintFromInput(nil, "", logTail, false, false))
	if hint == "" && apiErr.Code == "engine_oom" {
		hint = ExitHintOOM
	}
	if hint != "" {
		mapPut(&apiErr.Details, "exit_hint", any(hint))
	}
	return apiErr
}

func parseRemoteLogTail(raw json.RawMessage) []string {
	if lines, ok := unjson[[]string](raw); ok && len(lines) > 0 {
		return lines
	}
	if s, ok := unjson[string](raw); ok && s != "" {
		return strings.Split(s, "\n")
	}
	return nil
}

func resolveRemoteExitNoticeHint(existingHint, errCode string, exitCode *int, logTail []string) string {
	if h := strings.TrimSpace(existingHint); h != "" {
		return h
	}
	if supervisor.ExtractFailureCode(errCode) == supervisor.FailureOOM || strings.TrimSpace(errCode) == "engine_oom" {
		return ExitHintOOM
	}
	return detectServiceExitHintFromInput(exitCode, "", logTail, false, false)
}
