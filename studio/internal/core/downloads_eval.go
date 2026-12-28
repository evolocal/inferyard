package core

import (
	"cmp"
	"context"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"inferyard/internal/engine"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

const (
	urlEvalModelRefreshTimeout = 20 * time.Second
	urlEvalEventKind           = "url_eval.state"
	urlEvalDefaultContextSize  = int64(8192)
)

var inspectModelSource = provisioning.InspectModelSource

type URLEvalRequest struct {
	NodeID           string   `json:"node_id,omitempty"`
	SourceURL        string   `json:"source_url"`
	Variant          string   `json:"variant,omitempty"`
	Mode             string   `json:"mode,omitempty"`
	Suites           []string `json:"suites,omitempty"`
	ContextSize      int64    `json:"context_size,omitempty"`
	Engine           string   `json:"engine,omitempty"`
	TokenEnv         string   `json:"token_env,omitempty"`
	OutName          string   `json:"out_name,omitempty"`
	AllowUnsafeModel bool     `json:"allow_unsafe_model,omitempty"`
}

type URLEvalResult struct {
	NodeID          string                        `json:"node_id"`
	Mode            string                        `json:"mode"`
	Suites          []string                      `json:"suites"`
	Inspect         inferyard.ModelInspectResult  `json:"inspect"`
	SelectedVariant inferyard.ModelInspectVariant `json:"selected_variant"`
	DownloadTask    DownloadTask                  `json:"download_task"`
	FollowUpPending bool                          `json:"follow_up_pending"`
}

func (s *Service) InspectModelURL(ctx context.Context, rawURL, tokenEnv string, suites []string) (inferyard.ModelInspectResult, *ApiError) {
	proxy := s.downloadProxy()
	if !IsSupportedModelURL(rawURL) || (tokenEnv != "" && !envName.MatchString(tokenEnv)) || (proxy != "" && !ValidateDownloadProxy(proxy)) {
		return inferyard.ModelInspectResult{}, Err("invalid_request")
	}
	if ctx = normalizeProgressCtx(ctx); ctx.Err() != nil {
		return inferyard.ModelInspectResult{}, Err("cancelled")
	}
	diskPath := ""
	if root := s.modelsRoot(s.userSettings()); root != nil {
		diskPath = *root
	}
	opts := provisioning.ModelInspectOptions{
		URL: rawURL, Kind: pickStr(strings.Contains(rawURL, "/tree/"), "directory", ""),
		TokenEnv: tokenEnv, ProxyOrigin: proxy, HFEndpoint: s.hfEndpointOverride(),
		DiskPath: diskPath, Suites: suites,
	}
	res, err := runTrackedExec(s, ctx, func(c context.Context) (inferyard.ModelInspectResult, error) {
		return inspectModelSource(c, opts)
	})
	if err != nil {
		apiErr, _ := provisioningErrorToAPI(ctx, err)
		return inferyard.ModelInspectResult{}, apiErr
	}
	return res, nil
}

func (s *Service) StartURLEval(ctx context.Context, req URLEvalRequest) (URLEvalResult, *ApiError) {
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = "eval"
	}
	if !slices.Contains([]string{"download", "run", "eval"}, mode) {
		return URLEvalResult{}, Err("invalid_request")
	}
	rawURL := strings.TrimSpace(req.SourceURL)
	if rawURL == "" {
		return URLEvalResult{}, Err("invalid_request")
	}
	suites := normalizeURLEvalSuites(req.Suites)
	inspect, apiErr := s.InspectModelURL(ctx, rawURL, req.TokenEnv, suites)
	if apiErr != nil {
		return URLEvalResult{}, apiErr
	}
	if inspect.Security.Blocked() && (!inspect.Security.CanOverride || !req.AllowUnsafeModel) {
		return URLEvalResult{}, urlEvalBlockedError(inspect.Security)
	}
	variant, err := provisioning.SelectInspectVariant(inspect, req.Variant)
	if err != nil {
		return URLEvalResult{}, errWithMsg("not_found", err.Error())
	}
	if !variant.DiskOK {
		return URLEvalResult{}, errWithMsg("insufficient_disk_space", l10n.TR("device.label.insufficient_disk"))
	}
	if strings.TrimSpace(variant.PinnedURL) == "" {
		return URLEvalResult{}, Err("internal_error")
	}
	nodeID := CanonicalNodeID(req.NodeID)
	if nodeID != LocalNodeID {
		return s.startRemoteURLEval(ctx, nodeID, req, mode, inspect, variant, suites)
	}
	task, apiErr := s.createModelDownload(CreateDownloadRequest{SourceUrl: variant.PinnedURL, OutName: req.OutName}, "", req.TokenEnv, req.AllowUnsafeModel)
	if apiErr != nil {
		return URLEvalResult{}, apiErr
	}
	res := URLEvalResult{NodeID: LocalNodeID, Mode: mode, Suites: suites, Inspect: inspect, SelectedVariant: variant, DownloadTask: task, FollowUpPending: mode != "download"}
	if mode != "download" {
		s.publishURLEvalState(LocalNodeID, task.TaskId, "downloading", task.OutDir, nil, map[string]any{"model": variant.Filename, "mode": mode, "suites": suites})
		s.goPostSetup(func(c context.Context) { s.followUpLocalURLEval(c, req, mode, task, variant, suites) })
	}
	return res, nil
}

func normalizeURLEvalSuites(in []string) []string {
	out := []string{}
	for _, v := range in {
		if v = strings.TrimSpace(v); v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	if len(out) == 0 {
		out = []string{provisioning.DefaultEvalSuite}
	}
	return out
}

func urlEvalBlockedError(rep inferyard.ModelSecurityReport) *ApiError {
	e := Err("model_security_blocked")
	preserveModelSecurityError(e, nil, map[string]any{"security_report": rep.ToMap()})
	return e
}

func (s *Service) followUpLocalURLEval(ctx context.Context, req URLEvalRequest, mode string, task DownloadTask, variant inferyard.ModelInspectVariant, suites []string) {
	final, ok := s.waitDownloadTerminal(ctx, task.TaskId)
	if !ok {
		s.publishURLEvalState(LocalNodeID, task.TaskId, "cancelled", task.OutDir, nil, nil)
		return
	}
	if final.State != "done" {
		s.publishURLEvalState(LocalNodeID, task.TaskId, pickStr(final.State == "cancelled", "cancelled", "failed"), task.OutDir, final.Error, nil)
		return
	}
	engineName, cancelled, engErr := s.ensureLocalURLEvalEngine(ctx, task.TaskId, task.OutDir, req.Engine, variant.EngineFamily)
	if cancelled {
		s.publishURLEvalState(LocalNodeID, task.TaskId, "cancelled", task.OutDir, nil, nil)
		return
	}
	if engErr != nil {
		s.publishURLEvalState(LocalNodeID, task.TaskId, "failed", task.OutDir, engErr, map[string]any{"detail": "no compatible engine available"})
		return
	}
	modelName, ok := s.resolveURLEvalModel(ctx, task.OutDir)
	if !ok {
		s.publishURLEvalState(LocalNodeID, task.TaskId, "failed", task.OutDir, Err("not_found"), map[string]any{"detail": "downloaded model is not available in registry", "engine": engineName})
		return
	}
	fields := map[string]any{"model": modelName, "engine": engineName}
	ctxSize := cmp.Or(req.ContextSize, urlEvalDefaultContextSize)
	if mode == "run" {
		s.publishURLEvalState(LocalNodeID, task.TaskId, "starting_service", task.OutDir, nil, fields)
		if _, err := s.StartTargetService(ctx, LocalNodeID, StandaloneStartRequest{Model: modelName, Engine: engineName, ContextSize: ctxSize, AllowUnsafeModel: req.AllowUnsafeModel}); err != nil {
			s.publishURLEvalState(LocalNodeID, task.TaskId, "failed", task.OutDir, err, fields)
		}
		return
	}
	cands, apiErr := s.PrepareLocalCandidates(ctx, LocalCandidateRequest{ModelName: modelName, EngineName: engineName, Bundles: suites})
	if apiErr != nil {
		s.publishURLEvalState(LocalNodeID, task.TaskId, "failed", task.OutDir, apiErr, fields)
		return
	}
	tasks, apiErr := s.StartCandidateRuns(CandidateRunsRequest{Candidates: cands, AllowSingleBundle: true, AutoReport: true})
	if apiErr != nil {
		s.publishURLEvalState(LocalNodeID, task.TaskId, "failed", task.OutDir, apiErr, fields)
		return
	}
	ids := make([]string, len(tasks))
	for i, t := range tasks {
		ids[i] = t.TaskId
	}
	fields["task_ids"] = ids
	s.publishURLEvalState(LocalNodeID, task.TaskId, "benchmark_started", task.OutDir, nil, fields)
}

func (s *Service) startRemoteURLEval(ctx context.Context, nodeID string, req URLEvalRequest, mode string, inspect inferyard.ModelInspectResult, variant inferyard.ModelInspectVariant, suites []string) (URLEvalResult, *ApiError) {
	dreq := NodeDownloadStartRequest{
		Kind: "model", Title: cmp.Or(inspect.Filename, variant.Filename, "model"), Format: variant.Kind,
		SourceURL: variant.PinnedURL, OutName: req.OutName, TotalBytes: variant.Bytes,
	}
	rt, apiErr := s.StartNodeDownload(ctx, nodeID, dreq)
	if apiErr != nil {
		return URLEvalResult{}, apiErr
	}
	res := URLEvalResult{NodeID: nodeID, Mode: mode, Suites: suites, Inspect: inspect, SelectedVariant: variant, DownloadTask: downloadTaskFromRemote(rt), FollowUpPending: mode != "download"}
	if mode != "download" {
		s.publishURLEvalState(nodeID, rt.TaskID, "downloading", rt.OutPath, nil, map[string]any{"model": variant.Filename, "mode": mode, "suites": suites})
		s.goPostSetup(func(c context.Context) { s.followUpRemoteURLEval(c, nodeID, req, mode, variant, suites, rt.TaskID) })
	}
	return res, nil
}

func (s *Service) followUpRemoteURLEval(ctx context.Context, nodeID string, req URLEvalRequest, mode string, variant inferyard.ModelInspectVariant, suites []string, taskID string) {
	task, ok := s.waitRemoteDownload(ctx, nodeID, taskID)
	if !ok {
		s.publishURLEvalState(nodeID, taskID, "cancelled", "", nil, nil)
		return
	}
	if task.State != "done" {
		s.publishURLEvalState(nodeID, taskID, pickStr(task.State == "cancelled", "cancelled", "failed"), task.OutPath, task.Error, nil)
		return
	}
	_, _ = s.RefreshNodeAssets(ctx, nodeID)
	snap, apiErr := s.Node(nodeID)
	if apiErr != nil {
		s.publishURLEvalState(nodeID, taskID, "failed", task.OutPath, apiErr, nil)
		return
	}
	reg := ProjectNodeRegistry(snap)
	modelName, ok := matchModelAssetPath(reg.Models, task.OutPath)
	if !ok {
		s.publishURLEvalState(nodeID, taskID, "failed", task.OutPath, Err("not_found"), map[string]any{"detail": "downloaded model is not available in registry"})
		return
	}
	engineName, ok := selectURLEvalEngine(reg.Engines, reg.DefaultEngine, req.Engine, variant.EngineFamily)
	if !ok {
		s.publishURLEvalState(nodeID, taskID, "failed", task.OutPath, Err("not_found"), map[string]any{"detail": "no compatible engine available", "model": modelName})
		return
	}
	fields := map[string]any{"model": modelName, "engine": engineName}
	ctxSize := cmp.Or(req.ContextSize, urlEvalDefaultContextSize)
	if mode == "run" {
		s.publishURLEvalState(nodeID, taskID, "starting_service", task.OutPath, nil, fields)
		if _, err := s.StartTargetService(ctx, nodeID, StandaloneStartRequest{Model: modelName, Engine: engineName, ContextSize: ctxSize, AllowUnsafeModel: req.AllowUnsafeModel}); err != nil {
			s.publishURLEvalState(nodeID, taskID, "failed", task.OutPath, err, fields)
		}
		return
	}
	job, apiErr := s.StartNodeCandidateBenchmark(ctx, nodeID, RemoteCandidateBenchmarkRequest{ModelName: modelName, EngineName: engineName, Bundles: suites, ContextSize: ctxSize})
	if apiErr != nil {
		s.publishURLEvalState(nodeID, taskID, "failed", task.OutPath, apiErr, fields)
		return
	}
	fields["task_ids"] = []string{job.TaskId}
	s.publishURLEvalState(nodeID, taskID, "benchmark_started", task.OutPath, nil, fields)
}

func (s *Service) waitDownloadTerminal(ctx context.Context, taskID string) (DownloadTask, bool) {
	wake, unsub, _ := s.Bus.Subscribe()
	defer unsub()
	for {
		for _, d := range s.Downloads() {
			if d.TaskId == taskID && terminal(d.State) {
				return d, true
			}
		}
		select {
		case <-ctx.Done():
			return DownloadTask{}, false
		case <-wake:
		}
	}
}

func (s *Service) waitRemoteDownload(ctx context.Context, nodeID, taskID string) (RemoteDownloadTask, bool) {
	wake, unsub, _ := s.Bus.Subscribe()
	defer unsub()
	for {
		snap, apiErr := s.Node(nodeID)
		if apiErr == nil {
			if i := slices.IndexFunc(snap.Downloads, func(t RemoteDownloadTask) bool { return t.TaskID == taskID }); i >= 0 && terminal(snap.Downloads[i].State) {
				return snap.Downloads[i], true
			}
		} else if apiErr.Code == "not_found" {
			return RemoteDownloadTask{}, false
		}
		select {
		case <-ctx.Done():
			return RemoteDownloadTask{}, false
		case <-wake:
		}
	}
}

func (s *Service) resolveURLEvalModel(ctx context.Context, outDir string) (string, bool) {
	deadline := time.Now().Add(urlEvalModelRefreshTimeout)
	refreshed := false
	for {
		reg := s.Registry()
		if !reg.Refreshing {
			if !refreshed {
				refreshed = true
				if apiErr := s.RefreshAssets(); apiErr == nil {
					continue
				}
			}
			if name, ok := matchModelAssetPath(reg.Models, outDir); ok {
				return name, true
			}
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			return "", false
		}
		if !reg.Refreshing {
			_ = s.RefreshAssets()
		}
		select {
		case <-ctx.Done():
			return "", false
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func matchModelAssetPath(models []ModelAsset, outDir string) (string, bool) {
	for _, m := range models {
		if m.Available && strings.TrimSpace(m.Name) != "" && modelPathUnderOutDir(m.Path, outDir) {
			return m.Name, true
		}
	}
	return "", false
}

func modelPathUnderOutDir(modelPath, outDir string) bool {
	mp, od := strings.TrimSpace(modelPath), strings.TrimSpace(outDir)
	if mp == "" || od == "" {
		return false
	}
	mp = strings.TrimRight(strings.ReplaceAll(cleanOrCanonical(mp), `\`, "/"), "/")
	od = strings.TrimRight(strings.ReplaceAll(cleanOrCanonical(od), `\`, "/"), "/")
	return mp != "" && od != "" && (mp == od || strings.HasPrefix(mp, od+"/"))
}

func pickURLEvalEngineBuild(family, plat string) (EngineFamilyCatalog, EngineRelease, EnginePlatformBuild, bool) {
	fam, ok := DefaultEngineCatalog().FamilyByID(strings.TrimSpace(family))
	if !ok {
		return EngineFamilyCatalog{}, EngineRelease{}, EnginePlatformBuild{}, false
	}
	rels := fam.ReleasesForPlatform(plat, false)
	if len(rels) == 0 {
		return EngineFamilyCatalog{}, EngineRelease{}, EnginePlatformBuild{}, false
	}
	rel := rels[0]
	for _, r := range rels {
		if r.Recommended {
			rel = r
			break
		}
	}
	if len(rel.Builds) == 0 {
		return EngineFamilyCatalog{}, EngineRelease{}, EnginePlatformBuild{}, false
	}
	return fam, rel, rel.Builds[0], true
}

func (s *Service) activeEngineDownloadForFamily(family string) (DownloadTask, bool) {
	want := strings.ToLower(strings.TrimSpace(family))
	if want == "" {
		return DownloadTask{}, false
	}
	tokens := []string{want}
	if drv, ok := engine.Lookup(want); ok {
		for _, raw := range append(drv.Aliases(), drv.Meta().DisplayName, drv.Protocol().ServeBinaryHint) {
			if tok := strings.ToLower(strings.TrimSpace(raw)); tok != "" {
				tokens = append(tokens, tok)
			}
		}
	}
	for _, d := range s.Downloads() {
		if terminal(d.State) || (d.Kind != "engine" && d.Kind != "engine_update") {
			continue
		}
		hay := strings.ToLower(strings.Join([]string{d.DisplayName, d.OutName, d.RequestedSourceUrl, d.SourceUrl}, " "))
		if slices.ContainsFunc(tokens, func(tok string) bool { return strings.Contains(hay, tok) }) {
			return d, true
		}
	}
	return DownloadTask{}, false
}

func (s *Service) ensureLocalURLEvalEngine(ctx context.Context, taskID, outDir, requested, family string) (string, bool, *ApiError) {
	reg := s.Registry()
	if name, ok := selectURLEvalEngine(reg.Engines, reg.DefaultEngine, requested, family); ok {
		return name, false, nil
	}
	if strings.TrimSpace(requested) != "" || strings.TrimSpace(family) == "" {
		return "", false, Err("not_found")
	}
	engTask, inFlight := s.activeEngineDownloadForFamily(family)
	if !inFlight {
		plat := CurrentPlatform()
		fam, rel, build, ok := pickURLEvalEngineBuild(family, plat)
		if !ok {
			return "", false, Err("not_found")
		}
		var apiErr *ApiError
		if build.CanManagedVenvInstallOn(plat) {
			engTask, apiErr = s.CreateManagedEngineInstall(ctx, ManagedEngineInstallRequest{Family: fam.ID, ReleaseID: rel.ID, BuildID: build.ID, TargetPlatform: plat})
		} else if src := strings.TrimSpace(build.PrimaryURL()); src != "" {
			engTask, apiErr = s.CreateEngineDownload(src, "")
		} else {
			return "", false, Err("not_found")
		}
		if apiErr != nil {
			return "", false, apiErr
		}
	}
	s.publishURLEvalState(LocalNodeID, taskID, "installing_engine", outDir, nil, map[string]any{"engine_family": family, "engine_task_id": engTask.TaskId})
	final, ok := s.waitDownloadTerminal(ctx, engTask.TaskId)
	if !ok || final.State == "cancelled" {
		return "", true, nil
	}
	if final.State != "done" {
		return "", false, cmp.Or(final.Error, Err("engine_install_failed"))
	}
	deadline := time.Now().Add(urlEvalModelRefreshTimeout)
	for {
		reg = s.Registry()
		if name, found := selectURLEvalEngine(reg.Engines, reg.DefaultEngine, "", family); found {
			return name, false, nil
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			return "", false, Err("not_found")
		}
		if !reg.Refreshing {
			_ = s.RefreshAssets()
		}
		select {
		case <-ctx.Done():
			return "", true, nil
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func selectURLEvalEngine(engines []EngineAsset, defaultEngine, requested, family string) (string, bool) {
	if requested = strings.TrimSpace(requested); requested != "" {
		if i := slices.IndexFunc(engines, func(e EngineAsset) bool { return e.Name == requested || e.Path == requested }); i >= 0 {
			return engines[i].Name, true
		}
		return "", false
	}
	if family = strings.TrimSpace(family); family != "" {
		if i := slices.IndexFunc(engines, func(e EngineAsset) bool { return e.Name != "" && strings.EqualFold(e.Family, family) && e.IsDefault }); i >= 0 {
			return engines[i].Name, true
		}
		if i := slices.IndexFunc(engines, func(e EngineAsset) bool { return e.Name != "" && strings.EqualFold(e.Family, family) }); i >= 0 {
			return engines[i].Name, true
		}
	}
	if defaultEngine = strings.TrimSpace(defaultEngine); defaultEngine != "" {
		if i := slices.IndexFunc(engines, func(e EngineAsset) bool { return e.Name == defaultEngine }); i >= 0 {
			return engines[i].Name, true
		}
	}
	return "", false
}

func downloadTaskFromRemote(t RemoteDownloadTask) DownloadTask {
	var total *int64
	if t.TotalBytes > 0 {
		total = ptr(t.TotalBytes)
	}
	return DownloadTask{
		Kind: cmp.Or(t.Kind, "model"), DisplayName: t.Title, TaskId: t.TaskID, State: t.State,
		SourceUrl: t.SourceURL, OutName: filepath.Base(t.OutPath), OutDir: t.OutPath,
		DownloadedBytes: t.DownloadedBytes, TotalBytes: total, Percent: cloneValPtr(t.Percent),
		Stage: t.Stage, StartedAt: t.StartedAt, FinishedAt: cloneValPtr(t.FinishedAt), Error: clone(t.Error),
	}
}

func (s *Service) publishURLEvalState(nodeID, taskID, stage, outDir string, err *ApiError, extra map[string]any) {
	payload := map[string]any{"node_id": cmp.Or(nodeID, LocalNodeID), "task_id": taskID, "stage": stage, "utc": now()}
	if outDir = strings.TrimSpace(outDir); outDir != "" {
		payload["out_dir"] = outDir
	}
	if err != nil {
		payload["error"] = err
	}
	for k, v := range extra {
		payload[k] = v
	}
	if err != nil {
		coreLog().Warn("url_eval_state", "node_id", cmp.Or(nodeID, LocalNodeID), "task_id", taskID, "stage", stage, "out_dir", outDir, "err_code", err.Code, "err_msg", err.Message, "extra", extra)
	} else {
		coreLog().Info("url_eval_state", "node_id", cmp.Or(nodeID, LocalNodeID), "task_id", taskID, "stage", stage, "out_dir", outDir, "extra", extra)
	}
	_ = s.Bus.Publish(urlEvalEventKind, payload)
}
