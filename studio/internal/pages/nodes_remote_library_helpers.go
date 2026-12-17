package pages

import (
	"encoding/json"
	"path"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func nodeDiskFree(node core.NodeSnapshot, scan inferyard.AssetScan, hw deviceObject) *int64 {
	rootPath := nodeModelRoot(node, scan)
	for _, root := range scan.Roots {
		if root.Kind == "models" && root.Path == rootPath && root.DiskFreeBytes != nil {
			return root.DiskFreeBytes
		}
	}
	if value, ok := hw["disk_free_bytes"].(json.Number); ok {
		if bytes, err := value.Int64(); err == nil && bytes >= 0 {
			return &bytes
		}
	}
	return nil
}

func remoteDownloadDedupKey(task core.RemoteDownloadTask, targets map[string]string) string {
	return task.Kind + "\x00" + task.Title + "\x00" + task.SourceURL + "\x00" + targets[task.TaskID]
}

func visibleRemoteDownloads(tasks []core.RemoteDownloadTask, targets map[string]string) []core.RemoteDownloadTask {
	latest := map[string]core.RemoteDownloadTask{}
	for _, task := range tasks {
		key := remoteDownloadDedupKey(task, targets)
		if prev, ok := latest[key]; !ok || prev.StartedAt <= task.StartedAt {
			latest[key] = task
		}
	}
	var visible []core.RemoteDownloadTask
	for _, task := range tasks {
		if !terminal(task.State) || (task.State == "failed" && latest[remoteDownloadDedupKey(task, targets)].TaskID == task.TaskID) {
			visible = append(visible, task)
		}
	}
	return visible
}

func remoteDownloadSourceLabel(source string) string {
	for _, option := range downloadSourceOptions {
		if source == option.value {
			return option.label
		}
	}
	return pick(source == "github", "GitHub", source)
}

func remoteDownloadErrorText(e *core.ApiError, directMirror bool) string {
	if e == nil {
		return ""
	}
	headline, extraLines, detailText, _ := resolveErrorBannerParts(e)
	if directMirror {
		connErr, _ := humanKnown("connection_error")
		directErr := l10n.TR("downloads.error.connection_error_direct")
		if e.Code == "connection_error" && headline == connErr {
			headline = directErr
		}
		if slices.Contains(e.Limitations, "connection_error") {
			for i, line := range extraLines {
				if line == connErr {
					extraLines[i] = directErr
				}
			}
		}
	}
	if e.Code == "cli_blocked" && len(extraLines) > 0 {
		headline, extraLines = extraLines[0], extraLines[1:]
	}
	if cause := strings.TrimSpace(stringDetail(e.Details, "failure_cause")); cause != "" {
		if msg, ok := downloadErrorCauseCopy(cause, directMirror); ok && msg != headline && !slices.Contains(extraLines, msg) {
			extraLines = append(extraLines, msg)
		}
	}
	reason := strings.Join(append(appendNonEmpty(nil, headline), extraLines...), " · ")
	if detailText != "" && detailText != reason {
		return l10n.TRf("nodes.lib.dl_error_detail", "reason", reason, "detail", detailText)
	}
	return reason
}

func remoteDownloadStageText(dl core.RemoteDownloadTask) string {
	if dl.TotalBytes > 0 || dl.DownloadedBytes > 0 || dl.State == "done" || dl.State == "failed" || dl.State == "cancelled" {
		return ""
	}
	return downloadStageLabel(dl.Stage)
}

func isDirectoryStarterOption(opt starterOption) bool {
	return opt.ModelFormat == "directory" || opt.Engine == "mlx-lm" || opt.Engine == "omlx" || opt.Engine == "vllm"
}

func (s *viewState) isRemoteStarterOptionReady(assets inferyard.AssetScan, opt starterOption, reqTitle, reqSourceURL string) bool {
	if isDirectoryStarterOption(opt) {
		_, ok := s.matchStarterInstalledModel(opt)
		return ok
	}
	return (reqTitle != "" && remoteModelInstalled(assets, reqTitle)) ||
		(reqSourceURL != "" && remoteModelInstalled(assets, remoteModelURLTitle(reqSourceURL))) ||
		remoteModelInstalled(assets, starterOptionTitle(opt))
}

func remoteModelInstalled(assets inferyard.AssetScan, title string) bool {
	normalize := func(v string) string {
		v = strings.ToLower(strings.TrimSpace(v))
		return strings.TrimSuffix(strings.TrimSuffix(v, " (gguf)"), ".gguf")
	}
	want := normalize(title)
	for _, model := range assets.Models {
		if model.Available && (normalize(model.Name) == want || normalize(remotePathBase(model.Path)) == want) {
			return true
		}
	}
	return false
}

func remoteDownloadInFlight(node core.NodeSnapshot, title, sourceURL string) bool {
	wantURL := strings.TrimSpace(sourceURL)
	for _, task := range node.Downloads {
		if terminal(task.State) {
			continue
		}
		if wantURL != "" && strings.TrimSpace(task.SourceURL) != "" {
			if strings.EqualFold(strings.TrimSpace(task.SourceURL), wantURL) {
				return true
			}
			continue
		}
		if strings.EqualFold(task.Title, title) {
			return true
		}
	}
	return false
}

func remotePathBase(value string) string { return path.Base(strings.ReplaceAll(value, `\`, "/")) }

func (s *viewState) remoteEngineFamilies(node core.NodeSnapshot) []core.EngineFamilyCatalog {
	platform := nodeTargetPlatform(node)
	if platform == "" {
		return nil
	}
	catalog := s.nodes.catalog
	if catalog == nil {
		catalog = s.engineCatalogRegistry().Families()
	}
	var families []core.EngineFamilyCatalog
	for _, family := range catalog {
		if family.ExternalApp {
			continue
		}
		if family.Releases = family.ReleasesForPlatform(platform, false); len(family.Releases) > 0 {
			families = append(families, family)
		}
	}
	return families
}

func remoteEngineInstalled(scan inferyard.AssetScan, family string) bool {
	alias := pick(family == "llama-cpp", "llama-server", family)
	for _, engine := range scan.Engines {
		loc := strings.ToLower(engine.Path)
		if strings.Contains(loc, family) || strings.Contains(loc, alias) {
			return true
		}
	}
	return false
}

func remoteEngineBuildInstallable(build core.EnginePlatformBuild, platform string) bool {
	return build.CanDirectDownloadOn(platform) || build.CanManagedVenvInstallOn(platform)
}

func remoteEngineActionLabel(c *ui.Context, installed bool) string {
	return tr(c, pick(installed, "nodes.lib.upgrade_engine", "nodes.remote.install_engine"))
}
