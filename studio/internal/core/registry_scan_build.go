package core

import (
	"cmp"
	"encoding/json"
	"inferyard/internal/store"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

func parseAssetsSnapshot(assets AssetsState) (*inferyard.AssetScan, *ApiError) {
	if assets.Parsed != nil {
		return assets.Parsed, nil
	}
	if len(assets.Snapshot) == 0 {
		return nil, nil
	}
	parsed, err := inferyard.ParseAssetScan(assets.Snapshot)
	if err != nil {
		return nil, &ApiError{Code: "cli_error", Message: l10n.TR("core.registry.err.asset_snapshot_unreadable")}
	}
	return &parsed, nil
}

func appendScannedRegistryModels(scanned *inferyard.AssetScan, models map[string]int, data *registryData) {
	for _, model := range scanned.Models {
		path, err := canonical(model.Path)
		if err != nil || !filepath.IsAbs(path) {
			continue
		}
		if _, found := models[path]; found {
			continue
		}
		source := l10n.TR("core.registry.source.local_model")
		if model.Format == "directory" {
			source = l10n.TR("core.registry.source.model_directory")
		}
		models[path] = len(data.models)
		data.models = append(data.models, registryEntry{
			path: path, rawPath: model.Path, source: source,
			model: ModelAsset{
				Name: filepath.Base(path), Format: model.Format, SizeBytes: model.SizeBytes, FileType: model.FileType, QuantFormat: model.QuantFormat,
				BlockCount: model.BlockCount, HeadCountKV: model.HeadCountKV, HeadDim: model.HeadDim, KVElementsPerToken: model.KVElementsPerToken,
				Architecture: str(model.Architecture), ContextLength: model.ContextLength, Available: model.Available, Reason: str(model.Reason),
			},
		})
	}
}

func positiveInt64Ptr(p *int64) *int64 {
	if p == nil || *p <= 0 {
		return nil
	}
	v := *p
	return &v
}

func appendDeviceSnapshotModels(raw []byte, models map[string]int, data *registryData) error {
	var snapshot struct {
		Models []struct {
			Path                  string
			SizeBytes             *int64 `json:"size_bytes"`
			Architecture          string
			ContextLength         *int64 `json:"context_length"`
			BlockCount            *int64 `json:"block_count"`
			HeadCountKV           *int64 `json:"head_count_kv"`
			HeadDim               *int64 `json:"head_dim"`
			KVElementsPerToken    *int64 `json:"kv_elements_per_token"`
			Status, Reason        string
			ChatTemplateAvailable *bool `json:"chat_template_available"`
		}
	}
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return err
	}
	for _, model := range snapshot.Models {
		path, err := canonical(model.Path)
		if err != nil || !filepath.IsAbs(path) {
			continue
		}
		if _, found := models[path]; found {
			continue
		}
		available, reason := model.Status == "available", model.Reason
		if available && model.ChatTemplateAvailable != nil && !*model.ChatTemplateAvailable {
			available, reason = false, "chat_template_unavailable"
		}
		models[path] = len(data.models)
		data.models = append(data.models, registryEntry{
			path: path, rawPath: model.Path, source: l10n.TR("core.registry.source.device_snapshot"),
			model: ModelAsset{
				Name: filepath.Base(path), Format: "gguf", SizeBytes: model.SizeBytes,
				BlockCount: positiveInt64Ptr(model.BlockCount), HeadCountKV: positiveInt64Ptr(model.HeadCountKV), HeadDim: positiveInt64Ptr(model.HeadDim),
				KVElementsPerToken: positiveInt64Ptr(model.KVElementsPerToken),
				Architecture: model.Architecture, ContextLength: model.ContextLength, Available: available, Reason: reason,
			},
		})
	}
	return nil
}

func appendScannedDirModels(modelRoots []string, models map[string]int, data *registryData) {
	for i, root := range modelRoots {
		local, failure := scanDirectoryModels(root)
		if i == 0 && data.modelError == nil {
			data.modelError = failure
		}
		for _, entry := range local {
			if _, found := models[entry.path]; !found {
				models[entry.path] = len(data.models)
				data.models = append(data.models, entry)
			}
		}
	}
}

func populateFallbackRegistryModels(device DeviceResponse, assets AssetsState, models map[string]int, data *registryData) {
	data.modelError = device.LastError
	if data.modelError == nil && assets.AssetsError != nil && assets.AssetsError.Code != "cli_outdated" {
		data.modelError = assets.AssetsError
	}
	parseErr := appendDeviceSnapshotModels(device.Snapshot, models, data)
	data.scanIncomplete = len(device.Snapshot) == 0 || parseErr != nil || device.LastError != nil || assets.AssetsError != nil
	if len(device.Snapshot) > 0 && parseErr != nil {
		data.modelError = &ApiError{Code: "cli_error", Message: l10n.TR("core.registry.err.device_snapshot_unreadable")}
	}
	appendScannedDirModels(data.modelRoots, models, data)
}

func indexScannedEngines(entries []registryEntry, roots []string, u UserSettings) map[string]int {
	engines := make(map[string]int, len(entries))
	for i, e := range entries {
		identity := e.path
		if resolved, err := canonical(e.path); err == nil {
			identity = resolved
		}
		entries[i].path, engines[identity] = identity, i
		source := l10n.TR("core.registry.source.user_engines_dir")
		if len(roots) > 0 && e.source == roots[0] && str(u.WorkspaceRoot) != "" {
			source = l10n.TR("core.registry.source.workspace_engines_dir")
		}
		entries[i].source = source
	}
	return engines
}

func downloadedEngineEntry(task DownloadTask, root string) (registryEntry, string, bool) {
	path, err := canonical(str(task.EnginePath))
	if err != nil || !filepath.IsAbs(path) || str(task.EnginePath) == "" {
		return registryEntry{}, "", false
	}
	if _, err := Resolve(root, task.OutDir); err != nil {
		return registryEntry{}, "", false
	}
	if _, err := Resolve(task.OutDir, path); err != nil {
		return registryEntry{}, "", false
	}
	if instInfo, instErr := os.Lstat(filepath.Join(task.OutDir, "installation.json")); instErr == nil && instInfo.Mode().IsRegular() {
		return registryEntry{}, "", false
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode()&0o111 == 0) {
		return registryEntry{}, "", false
	}
	completed, _ := time.Parse(time.RFC3339Nano, str(task.FinishedAt))
	return registryEntry{
		path: path, rawPath: str(task.EnginePath),
		source:      l10n.TRf("core.registry.source.engine_download", "dir", filepath.Base(task.OutDir)),
		receipt:     engineReceipt(path),
		displayName: engineReadableName(path, filepath.Base(task.OutDir), task.SourceUrl),
		modified:    info.ModTime(), downloaded: completed,
	}, path, true
}

func (s *Service) mergeCompletedModelDownloads(tasks []DownloadTask, u UserSettings, models map[string]int, data *registryData) {
	for _, task := range tasks {
		if task.State != "done" || task.Kind != "model" {
			continue
		}
		appendDownloadedModelEntries(task.OutDir, s.modelsRoot(u), models, &data.models)
	}
}

func applyManagedEntryMetadata(entry *registryEntry, insideWS bool) {
	applyManagedEntryMetadataWithDB(entry, insideWS, nil)
}

func applyManagedEntryMetadataWithDB(entry *registryEntry, insideWS bool, wsDB *store.WorkspaceDB) {
	entry.engine.InstallMode = "external"
	if entry.installation != "" {
		entry.engine.Version = readInstallationVersion(entry.path)
	} else {
		entry.engine.Version = readLlamaPrepareSourceVersion(*entry)
	}
	for _, dir := range []string{filepath.Dir(entry.path), filepath.Dir(filepath.Dir(entry.path))} {
		if receipt, found := readManagedEngineReceiptPersistent(wsDB, dir); found {
			entry.engine.Managed, entry.engine.InstallMode = true, receipt.InstallMode
			if receipt.InstallMode == managedEngineVenvInstallMode {
				if liveVer := readVenvPackageVersion(*entry, receipt.Family); liveVer != "" {
					entry.engine.Version = liveVer
					return
				}
			}
			entry.engine.Version = cmp.Or(receipt.Version, entry.engine.Version)
			return
		}
	}
	applyFallbackManagedEntry(entry, insideWS)
}

func applyFallbackManagedEntry(entry *registryEntry, insideWS bool) {
	if entry.installation != "" && hasPolystrataRuntimeReceipt(filepath.Dir(entry.path)) {
		entry.engine.Managed, entry.engine.InstallMode = true, "polystrata"
		return
	}
	if entry.installation != "" && hasStrataRuntimeReceipt(filepath.Dir(entry.path)) {
		entry.engine.Managed, entry.engine.InstallMode = true, ManagedStrataInstallMode
		if r, ok := readStrataRuntimeReceipt(filepath.Dir(entry.path)); ok && strings.TrimSpace(r.ReleaseVersion) != "" {
			entry.engine.Version = strings.TrimSpace(r.ReleaseVersion)
		}
		return
	}
	if entry.engine.Kind != "local_installation" && insideWS {
		entry.engine.Managed, entry.engine.InstallMode = true, "binary"
		return
	}
	populateFallbackVenvMetadata(entry, insideWS)
}
