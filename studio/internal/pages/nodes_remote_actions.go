package pages

import (
	"fmt"
	"inferyard/studio/internal/design"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func (s *viewState) performRemoteAction(action string, fn func() (string, *core.ApiError)) {
	s.performRemoteActionForNode(action, "", fn)
}

func (s *viewState) performRemoteActionForNode(action, nodeID string, fn func() (string, *core.ApiError)) {
	s.workAsForNode(action, nodeID, fn)
}

func (s *viewState) changeNodeModelRoot(node core.NodeSnapshot, dir string, remove bool) {
	dir = strings.TrimSpace(dir)
	if !node.Online || s.busy || !nodeModelDirAbsolute(node, dir) {
		return
	}
	change := pick(remove, s.nodes.removeModelRootFn, s.nodes.addModelRootFn)
	if change == nil && s.service != nil {
		change = pick(remove, s.service.RemoveNodeModelRoot, s.service.AddNodeModelRoot)
	}
	if change == nil {
		return
	}
	toast := pick(remove, "nodes.lib.toast.dir_removed", "nodes.lib.toast.dir_added")
	nodeID := node.Record.NodeID
	s.performRemoteAction("change-remote-model-root", func() (string, *core.ApiError) {
		roots, err := change(s.nodeContext(), nodeID, dir)
		if err != nil {
			return "", err
		}
		nodeSnap := s.captureNodeStateSnapshot(false)
		s.updateView(func() {
			s.applyNodeStateSnapshot(nodeSnap)
			for i := range s.nodes.snapshots {
				if rec := &s.nodes.snapshots[i].Record; rec.NodeID == nodeID {
					rec.ModelsRoot, rec.ExtraModelsRoots = roots.PrimaryRoot, roots.ExtraRoots
				}
			}
			if !remove && s.nodes.addDirNodeID == nodeID {
				s.nodes.addDirOpen, s.nodes.addDirDraft = false, ""
			}
		})
		return l10n.TRf(toast, "node", nodeDisplayName(node), "path", dir), nil
	})
}

func (s *viewState) requestNodeDownload(node core.NodeSnapshot, req core.NodeDownloadStartRequest, done func()) {
	s.requestNodeDownloadWithTarget(node, req, "", done)
}

func setNestedMap[K1, K2 comparable, V any](m *map[K1]map[K2]V, k1 K1, k2 K2, v V) {
	if *m == nil {
		*m = map[K1]map[K2]V{}
	}
	if (*m)[k1] == nil {
		(*m)[k1] = map[K2]V{}
	}
	(*m)[k1][k2] = v
}

func (s *viewState) requestNodeDownloadWithTarget(node core.NodeSnapshot, req core.NodeDownloadStartRequest, updateEngineName string, done func()) {
	if !node.Online || s.busy {
		return
	}
	start := s.nodes.startDownloadFn
	if start == nil && s.service != nil {
		start = s.service.StartNodeDownload
	}
	if start == nil {
		return
	}
	nodeID := node.Record.NodeID
	s.performRemoteAction("start-remote-download", func() (string, *core.ApiError) {
		task, err := start(s.nodeContext(), nodeID, req)
		if err != nil {
			return "", err
		}
		nodeSnap := s.captureNodeStateSnapshot(false)
		s.updateView(func() {
			if task.TaskID != "" {
				setNestedMap(&s.nodes.downloadRequests, nodeID, task.TaskID, req)
				if strings.TrimSpace(updateEngineName) != "" {
					setNestedMap(&s.nodes.engineUpdateTargets, nodeID, task.TaskID, updateEngineName)
				}
			}
			if done != nil && task.State != "failed" {
				done()
			}
			s.applyNodeStateSnapshot(nodeSnap)
		})
		if task.State == "failed" {
			return "", nil
		}
		if strings.TrimSpace(updateEngineName) != "" {
			return l10n.TRf("models.engine.toast.update_started", "name", updateEngineName), nil
		}
		return l10n.TRf("nodes.lib.toast.dl_started", "node", nodeDisplayName(node), "name", req.Title), nil
	})
}

func (s *viewState) nodeDownloadRetryRequest(node core.NodeSnapshot, task core.RemoteDownloadTask) (core.NodeDownloadStartRequest, bool) {
	if req, ok := s.nodes.downloadRequests[node.Record.NodeID][task.TaskID]; ok {
		req.Resume = req.InstallMode != "managed_venv"
		return req, true
	}
	if task.Kind == "model" && task.SourceURL != "" {
		if entry, ok := core.CatalogEntryByURL(task.SourceURL); ok {
			req := remoteCatalogModelRequest(entry, remoteModelSourceFromURL(task.SourceURL, task.Source))
			req.Resume = true
			return req, true
		}
		return core.NodeDownloadStartRequest{
			Kind: task.Kind, Title: task.Title, Format: task.Format, Source: task.Source,
			SourceURL: task.SourceURL, TotalBytes: task.TotalBytes, Resume: true,
		}, true
	}
	platform := nodeTargetPlatform(node)
	for _, family := range s.remoteEngineFamilies(node) {
		for _, release := range family.ReleasesForPlatform(platform, false) {
			for _, build := range release.Builds {
				req := remoteEngineRequest(node, family, release, build)
				if task.SourceURL != "" && task.Title == req.Title &&
					(task.SourceURL == req.SourceURL || (req.SourceURL == "" && task.SourceURL == release.ReleaseURL)) {
					req.Resume = true
					return req, true
				}
			}
		}
	}
	return core.NodeDownloadStartRequest{}, false
}

func (s *viewState) cancelRemoteDownload(node core.NodeSnapshot, taskID string) {
	if !node.Online || s.busy {
		return
	}
	cancel := s.nodes.cancelDownloadFn
	if cancel == nil && s.service != nil {
		cancel = s.service.CancelNodeDownload
	}
	if cancel == nil {
		return
	}
	s.performRemoteAction("cancel-remote-download", func() (string, *core.ApiError) {
		if _, err := cancel(s.nodeContext(), node.Record.NodeID, taskID); err != nil {
			return "", err
		}
		s.syncNodeStateFromBG(false)
		return l10n.TRf("nodes.lib.toast.dl_cancelled", "node", nodeDisplayName(node)), nil
	})
}

func (s *viewState) deleteRemoteAsset(node core.NodeSnapshot, target, kind, name string) {
	if !node.Online || s.busy {
		return
	}
	remove := s.nodes.deleteAssetFn
	if remove == nil && s.service != nil {
		remove = s.service.DeleteNodeAsset
	}
	if remove == nil {
		return
	}
	s.performRemoteAction("delete-remote-asset", func() (string, *core.ApiError) {
		if err := remove(s.nodeContext(), node.Record.NodeID, target, kind); err != nil {
			return "", err
		}
		s.syncNodeStateFromBG(false)
		return l10n.TRf("nodes.lib.toast.asset_deleted", "node", nodeDisplayName(node), "name", name), nil
	})
}

func remoteCatalogModelRequest(entry core.CatalogEntry, source string) core.NodeDownloadStartRequest {
	// A managed pack's homepage is for display only. Nodes need a direct model source.
	sourceURL := catalogPreferredURL(entry, source)
	expectedSHA := ""
	if sourceURL != "" && (sourceURL == entry.URL || sourceURL == entry.MirrorURL) {
		expectedSHA = entry.SHA256
	}
	if sourceURL == "" && entry.Format == "gguf" && entry.PolystrataFamily != "" && entry.PolystrataModel != "" {
		if spec, ok := remoteStarterGGUFRepos[entry.PolystrataFamily]; ok {
			host := pick(source == core.DownloadSourceModelScope, "modelscope.cn", "huggingface.co")
			ref := pick(source == core.DownloadSourceModelScope, "master", "main")
			sourceURL = "https://" + host + "/unsloth/" + spec[0] + "/resolve/" + ref + "/" + spec[1] + "-" + url.PathEscape(entry.PolystrataModel) + ".gguf"
			expectedSHA = entry.SHA256
		}
	}
	return core.NodeDownloadStartRequest{
		Kind: "model", Title: modelCatalogTitle(entry), Format: modelCatalogFormat(entry),
		Source: remoteModelSourceFromURL(sourceURL, source), SourceURL: sourceURL,
		TotalBytes: entry.Bytes, ExpectedSHA256: expectedSHA,
	}
}

func remoteCatalogModelInstalled(assets inferyard.AssetScan, entry core.CatalogEntry) bool {
	return remoteModelInstalled(assets, modelCatalogTitle(entry)) ||
		remoteModelInstalled(assets, remoteModelURLTitle(entry.URL))
}

func remoteModelURLTitle(raw string) string {
	if parsed, err := url.Parse(raw); err == nil {
		return path.Base(parsed.Path)
	}
	return ""
}

func remoteModelSourceFromURL(raw, fallback string) string {
	if parsed, err := url.Parse(raw); err == nil {
		switch strings.ToLower(parsed.Hostname()) {
		case "huggingface.co":
			return core.DownloadSourceHuggingFace
		case "modelscope.cn":
			return core.DownloadSourceModelScope
		}
	}
	return fallback
}

func remoteCustomModelRequest(raw, source string) (core.NodeDownloadStartRequest, bool) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
		return core.NodeDownloadStartRequest{}, false
	}
	kind, title := "gguf", path.Base(parsed.Path)
	lowerTitle := strings.ToLower(title)
	if strings.HasSuffix(lowerTitle, ".ninfer") {
		kind = "ninfer"
	} else if !strings.HasSuffix(lowerTitle, ".gguf") {
		parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
		host, ref := strings.ToLower(parsed.Hostname()), "main"
		switch host {
		case "modelscope.cn":
			ref = "master"
			if len(parts) > 0 && parts[0] == "models" {
				parts = parts[1:]
			}
		case "huggingface.co":
		default:
			return core.NodeDownloadStartRequest{}, false
		}
		if len(parts) == 2 {
			parsed.Path, parsed.RawPath = "/"+strings.Join(parts, "/")+"/tree/"+ref, ""
			raw = parsed.String()
		}
		if !core.IsSupportedModelURL(raw) || len(parts) < 2 {
			return core.NodeDownloadStartRequest{}, false
		}
		kind, title = "directory", parts[1]
	}
	return core.NodeDownloadStartRequest{
		Kind: "model", Title: title, Format: kind,
		Source: remoteModelSourceFromURL(raw, source), SourceURL: raw,
	}, true
}

var remoteStarterGGUFRepos = map[string][2]string{
	"qwen36": {"Qwen3.6-35B-A3B-MTP-GGUF", "Qwen3.6-35B-A3B"},
	"lfm25":  {"LFM2.5-24B-A2B-GGUF", "LFM2.5-24B-A2B"},
	"gemma4": {"gemma-4-26B-A4B-it-GGUF", "gemma-4-26B-A4B-it"},
	"flint":  {"flint-GGUF", "flint"},
}

func remoteStarterRequest(opt starterOption, source, platform string) core.NodeDownloadStartRequest {
	if entry, ok := core.CatalogEntryByID(opt.ModelID); ok && entry.Downloadable() &&
		(entry.Platform == "any" || entry.Platform == platform) {
		req := remoteCatalogModelRequest(entry, source)
		req.Title = starterOptionTitle(opt)
		return req
	}
	req := core.NodeDownloadStartRequest{
		Kind: "model", Title: starterOptionTitle(opt), Format: opt.ModelFormat,
		Source: source, TotalBytes: opt.EstimatedDownloadBytes,
	}
	size := emptyText(opt.Size)
	spec, ok := remoteStarterGGUFRepos[emptyText(opt.Family)]
	if !ok || opt.ModelFormat != "gguf" || opt.Engine != "polystrata" || size == "" {
		return req
	}
	host := pick(source == core.DownloadSourceModelScope, "modelscope.cn", "huggingface.co")
	ref := pick(source == core.DownloadSourceModelScope, "master", "main")
	req.SourceURL = "https://" + host + "/unsloth/" + spec[0] + "/resolve/" + ref + "/" + spec[1] + "-" + url.PathEscape(size) + ".gguf"
	return req
}

func remoteEngineRequest(node core.NodeSnapshot, family core.EngineFamilyCatalog, release core.EngineRelease, build core.EnginePlatformBuild) core.NodeDownloadStartRequest {
	platform := nodeTargetPlatform(node)
	req := core.NodeDownloadStartRequest{
		Kind: "engine", Title: family.Name + " · " + release.Version, Format: family.ModelFormat,
		Source: "github", SourceURL: build.PrimaryURL(), TotalBytes: build.TotalBytes(),
		Family: family.ID, ReleaseID: release.ID, BuildID: build.ID, TargetPlatform: platform,
		InstallMode: string(build.AcquireMode),
	}
	if family.ID == "llama-cpp" && release.ID != "" {
		wantCUDA := strings.Contains(strings.ToLower(build.Variant), "cuda") || strings.Contains(strings.ToLower(build.Profile), "cuda")
		if wantCUDA {
			req.OutName = sanitizeRemoteOutName(family.ID + "-" + release.ID + "-cuda")
		} else if platform == "windows/amd64" || platform == "linux/amd64" {
			req.OutName = sanitizeRemoteOutName(family.ID + "-" + release.ID + "-cpu")
		}
	}
	return req
}

func sidebarQueueLeading(running bool) {
	col := stateColor(stateActive)
	if running {
		dotMatrix(dotMatrixOptions{
			Key: "sidebar-queue-equalizer", Pattern: dots.PatternEqualizer, Lattice: dots.LatticeRounded,
			Size: 15, Grid: 5, Color: col, Decorative: true,
		})
		return
	}
	design.Icon(remixicon.Activity).Style(style.Width(15), style.Height(15), style.TextColor(col)).Role(ui.RoleNone)
}

func queueTaskIndicator(running bool) {
	ui.Box().Style(style.Width(12), style.Height(12), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
		if running {
			dotLoader(dots.PatternOrbit, 12, stateColor(stateActive), "")
			return
		}
		staticStatusDot(stateColor(stateNeutral))
	})
}

func (s *viewState) sidebarRemoteServiceRow() {
	running := 0
	for _, service := range s.activeNode().Services {
		if service.State == "running" || service.State == "starting" {
			running++
		}
	}
	label, kind, badgeText, dot := tr("sidebar.status.service_idle"), stateNeutral, "", false
	if running > 0 {
		label, kind, dot = trf("sidebar.status.services_running_count", "count", running), stateSuccess, running == 1
		if running > 1 {
			badgeText = fmt.Sprintf("%d", running)
		}
	}
	s.sidebarStatusRow(sidebarStatusSpec{
		key: "sidebar-remote-engine-status", label: label, ariaLabel: label,
		badgeText: badgeText, dot: dot, kind: kind, progress: -1,
		onClick: func() { s.navigateTo("services", ""); s.notify() },
		leading: func() {
			design.Icon(remixicon.Server).Style(style.Width(15), style.Height(15), style.TextColor(stateColor(kind))).Role(ui.RoleNone)
		},
	})
}

func remoteNodeHasActiveJob(node core.NodeSnapshot) bool {
	return slices.ContainsFunc(node.Jobs, func(j core.RemoteNodeJob) bool { return !terminal(j.Task.State) })
}

func (s *viewState) openRemoteServiceLog(nodeID string, service core.EngineState) {
	s.nodes.logReqSeq++
	seq := s.nodes.logReqSeq
	s.nodes.logTitle = s.serviceModelTitle(service)
	s.nodes.logText = tr("reports.list.loading")
	s.nodes.logOpen = true
	fetch := s.nodes.fetchRemoteServiceLogs
	if fetch == nil && s.service != nil {
		fetch = func(nodeID, serviceID string) (string, *core.ApiError) {
			return s.service.TargetServiceLogs(s.nodeContext(), nodeID, serviceID, 200)
		}
	}
	if fetch == nil {
		s.nodes.logText = core.Err("not_found").Message
		return
	}
	apply := func(logs string, err *core.ApiError) {
		if err != nil {
			s.nodes.logText = err.Message
			return
		}
		s.nodes.logText = logs
	}
	go func() {
		logs, err := fetch(nodeID, service.ServiceID)
		s.updateView(func() {
			if s.nodes.logOpen && s.nodes.logReqSeq == seq && s.activeNodeID() == nodeID {
				apply(logs, err)
			}
		})
	}()
}
