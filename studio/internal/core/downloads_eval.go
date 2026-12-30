package core

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"inferyard/internal/engine"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/inferyard"
)

const (
	urlEvalModelRefreshTimeout = 20 * time.Second
	urlEvalEventKind           = "url_eval.state"
	urlEvalDefaultContextSize  = int64(8192)
)

var inspectModelSource = provisioning.InspectModelSource

type URLEvalRequest struct {
	NodeID              string   `json:"node_id,omitempty"`
	SourceURL           string   `json:"source_url"`
	Variant             string   `json:"variant,omitempty"`
	Mode                string   `json:"mode,omitempty"`
	Suites              []string `json:"suites,omitempty"`
	ContextSize         int64    `json:"context_size,omitempty"`
	Engine              string   `json:"engine,omitempty"`
	TokenEnv            string   `json:"token_env,omitempty"`
	OutName             string   `json:"out_name,omitempty"`
	AllowUnsafeModel    bool     `json:"allow_unsafe_model,omitempty"`
	ForceMemoryOverride bool     `json:"force_memory_override,omitempty"`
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
	return s.InspectModelURLForNode(ctx, LocalNodeID, rawURL, tokenEnv, suites)
}

func (s *Service) InspectModelURLForNode(ctx context.Context, nodeID, rawURL, tokenEnv string, suites []string) (inferyard.ModelInspectResult, *ApiError) {
	proxy := s.downloadProxy()
	if !IsSupportedModelURL(rawURL) || (tokenEnv != "" && !envName.MatchString(tokenEnv)) || (proxy != "" && !ValidateDownloadProxy(proxy)) {
		return inferyard.ModelInspectResult{}, Err("invalid_request")
	}
	if ctx = normalizeProgressCtx(ctx); ctx.Err() != nil {
		return inferyard.ModelInspectResult{}, Err("cancelled")
	}
	opts := provisioning.ModelInspectOptions{
		URL: rawURL, Kind: pickStr(strings.Contains(rawURL, "/tree/"), "directory", ""),
		TokenEnv: tokenEnv, ProxyOrigin: proxy, HFEndpoint: s.hfEndpointOverride(), Suites: suites,
	}
	if canonNode := CanonicalNodeID(nodeID); canonNode == LocalNodeID {
		if root := s.modelsRoot(s.userSettings()); root != nil {
			opts.DiskPath = *root
		}
	} else {
		hw, apiErr := s.remoteInspectHardware(canonNode)
		if apiErr != nil {
			return inferyard.ModelInspectResult{}, apiErr
		}
		opts.Hardware = &hw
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
	nodeID := CanonicalNodeID(req.NodeID)
	suites := normalizeURLEvalSuites(req.Suites)
	inspect, apiErr := s.InspectModelURLForNode(ctx, nodeID, rawURL, req.TokenEnv, suites)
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
	verdict := s.EvaluateURLEvalVerdict(nodeID, inspect, variant, mode, int(req.ContextSize), req.AllowUnsafeModel, req.ForceMemoryOverride)
	if blockErr := urlEvalVerdictBlockError(verdict, inspect, mode, req.ForceMemoryOverride); blockErr != nil {
		return URLEvalResult{}, blockErr
	}
	if strings.TrimSpace(variant.PinnedURL) == "" {
		return URLEvalResult{}, Err("internal_error")
	}
	if nodeID != LocalNodeID {
		return s.startRemoteURLEval(ctx, nodeID, req, mode, inspect, variant, suites)
	}
	task, apiErr := s.createModelDownload(CreateDownloadRequest{SourceUrl: variant.PinnedURL, OutName: req.OutName, TotalBytes: variant.Bytes}, "", req.TokenEnv, req.AllowUnsafeModel)
	if apiErr != nil {
		return URLEvalResult{}, apiErr
	}
	res := URLEvalResult{NodeID: LocalNodeID, Mode: mode, Suites: suites, Inspect: inspect, SelectedVariant: variant, DownloadTask: task, FollowUpPending: mode != "download"}
	if mode != "download" {
		s.publishURLEvalState(LocalNodeID, task.TaskId, "downloading", task.OutDir, nil, map[string]any{
			"model": variant.Filename, "mode": mode, "suites": suites,
			"context_size": cmp.Or(req.ContextSize, urlEvalDefaultContextSize), "memory_override": req.ForceMemoryOverride,
		})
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
	ctxSize := cmp.Or(req.ContextSize, urlEvalDefaultContextSize)
	fields := map[string]any{"model": modelName, "engine": engineName, "mode": mode, "context_size": ctxSize, "memory_override": req.ForceMemoryOverride}
	if mode == "run" {
		effCtx, autoAdjusted, memErr := s.adjustLocalURLEvalRunContext(modelName, engineName, ctxSize, req.ForceMemoryOverride)
		if memErr != nil {
			s.publishURLEvalState(LocalNodeID, task.TaskId, "failed", task.OutDir, memErr, fields)
			return
		}
		if autoAdjusted > 0 {
			ctxSize = effCtx
			fields["context_size"] = effCtx
			fields["auto_adjusted_context"] = autoAdjusted
		}
		s.publishURLEvalState(LocalNodeID, task.TaskId, "starting_service", task.OutDir, nil, fields)
		st, err := s.StartTargetService(ctx, LocalNodeID, StandaloneStartRequest{
			Model: modelName, Engine: engineName, ContextSize: ctxSize,
			AllowUnsafeModel: req.AllowUnsafeModel, ForceMemoryOverride: req.ForceMemoryOverride,
		})
		if err != nil {
			s.publishURLEvalState(LocalNodeID, task.TaskId, "failed", task.OutDir, err, fields)
			return
		}
		s.finishURLEvalRunService(ctx, LocalNodeID, task.TaskId, task.OutDir, st, fields)
		return
	}
	s.publishURLEvalState(LocalNodeID, task.TaskId, "starting_benchmark", task.OutDir, nil, fields)
	cands, apiErr := s.PrepareLocalCandidates(ctx, LocalCandidateRequest{
		ModelName: modelName, EngineName: engineName, Bundles: suites,
		AllowUnsafeModel: req.AllowUnsafeModel, ForceMemoryOverride: req.ForceMemoryOverride,
	})
	if apiErr != nil {
		s.publishURLEvalState(LocalNodeID, task.TaskId, "failed", task.OutDir, apiErr, fields)
		return
	}
	tasks, apiErr := s.StartCandidateRuns(CandidateRunsRequest{
		Candidates: cands, AllowSingleBundle: true, AutoReport: true, ForceMemoryOverride: req.ForceMemoryOverride,
	})
	if apiErr != nil {
		s.publishURLEvalState(LocalNodeID, task.TaskId, "failed", task.OutDir, apiErr, fields)
		return
	}
	ids := make([]string, len(tasks))
	for i, t := range tasks {
		ids[i] = t.TaskId
	}
	fields["task_ids"] = ids
	s.publishURLEvalState(LocalNodeID, task.TaskId, "done", task.OutDir, nil, fields)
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
		return "", false
	}
	if defaultEngine = strings.TrimSpace(defaultEngine); defaultEngine != "" {
		if i := slices.IndexFunc(engines, func(e EngineAsset) bool { return e.Name == defaultEngine }); i >= 0 {
			return engines[i].Name, true
		}
	}
	return "", false
}

func (s *Service) publishURLEvalState(nodeID, taskID, stage, outDir string, err *ApiError, extra map[string]any) {
	job := s.recordURLEvalJob(nodeID, taskID, stage, outDir, err, extra)
	payload := map[string]any{"node_id": job.NodeID, "task_id": taskID, "stage": stage, "utc": job.UpdatedAt, "job": job}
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
		coreLog().Warn("url_eval_state", "node_id", job.NodeID, "task_id", taskID, "stage", stage, "out_dir", outDir, "err_code", err.Code, "err_msg", err.Message, "extra", extra)
	} else {
		coreLog().Info("url_eval_state", "node_id", job.NodeID, "task_id", taskID, "stage", stage, "out_dir", outDir, "extra", extra)
	}
	_ = s.Bus.Publish(urlEvalEventKind, payload)
}
