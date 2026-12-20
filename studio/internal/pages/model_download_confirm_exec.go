package pages

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"inferyard/internal/engines"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

type modelDownloadExecHooks struct {
	createModelDownload     func(context.Context, core.CreateDownloadRequest, string) (core.DownloadTask, *core.ApiError)
	createEngineDownload    func(source, outName string) (core.DownloadTask, *core.ApiError)
	createManagedEngine     func(context.Context, core.ManagedEngineInstallRequest) (core.DownloadTask, *core.ApiError)
	repairMLXVLM            func(engineName string) (core.DownloadTask, *core.ApiError)
	createPolystrataSetup   func(core.PolystrataSetupRequest) (core.DownloadTask, *core.ApiError)
	createStrataSetup       func(core.StrataSetupRequest) (core.DownloadTask, *core.ApiError)
	createPolystrataModel   func(core.PolystrataModelRequest) (core.DownloadTask, *core.ApiError)
	buildRemoteMLXVLMRepair func(nodeID, engineName string) (core.NodeDownloadStartRequest, *core.ApiError)
}

func (s *viewState) downloadExecHooks() *modelDownloadExecHooks {
	if s.downloadsUI != nil {
		return s.downloadsUI.execHooks
	}
	return nil
}

func (s *viewState) callCreateModelDownload(ctx context.Context, req core.CreateDownloadRequest, tokenEnv string) (core.DownloadTask, *core.ApiError) {
	if h := s.downloadExecHooks(); h != nil && h.createModelDownload != nil {
		return h.createModelDownload(ctx, req, tokenEnv)
	}
	if s.service == nil {
		return core.DownloadTask{}, core.Err("internal_error")
	}
	return s.service.CreateOrResolveModelDownload(ctx, req, tokenEnv)
}

func (s *viewState) callCreateEngineDownload(source, outName string) (core.DownloadTask, *core.ApiError) {
	if h := s.downloadExecHooks(); h != nil && h.createEngineDownload != nil {
		return h.createEngineDownload(source, outName)
	}
	if s.service == nil {
		return core.DownloadTask{}, core.Err("internal_error")
	}
	return s.service.CreateEngineDownload(source, outName)
}

func (s *viewState) callCreateManagedEngine(ctx context.Context, req core.ManagedEngineInstallRequest) (core.DownloadTask, *core.ApiError) {
	if h := s.downloadExecHooks(); h != nil && h.createManagedEngine != nil {
		return h.createManagedEngine(ctx, req)
	}
	if s.service == nil {
		return core.DownloadTask{}, core.Err("internal_error")
	}
	return s.service.CreateManagedEngineInstall(ctx, req)
}

func (s *viewState) callRepairMLXVLM(engineName string) (core.DownloadTask, *core.ApiError) {
	if h := s.downloadExecHooks(); h != nil && h.repairMLXVLM != nil {
		return h.repairMLXVLM(engineName)
	}
	if s.service == nil {
		return core.DownloadTask{}, core.Err("internal_error")
	}
	return s.service.RepairMLXVLM(engineName)
}

func (s *viewState) callCreatePolystrataSetup(req core.PolystrataSetupRequest) (core.DownloadTask, *core.ApiError) {
	if h := s.downloadExecHooks(); h != nil && h.createPolystrataSetup != nil {
		return h.createPolystrataSetup(req)
	}
	if s.service == nil {
		return core.DownloadTask{}, core.Err("internal_error")
	}
	return s.service.CreatePolystrataSetup(req)
}

func (s *viewState) callCreateStrataSetup(req core.StrataSetupRequest) (core.DownloadTask, *core.ApiError) {
	if h := s.downloadExecHooks(); h != nil && h.createStrataSetup != nil {
		return h.createStrataSetup(req)
	}
	if s.service == nil {
		return core.DownloadTask{}, core.Err("internal_error")
	}
	return s.service.CreateStrataSetup(req, nil)
}

func (s *viewState) callCreatePolystrataModel(req core.PolystrataModelRequest) (core.DownloadTask, *core.ApiError) {
	if h := s.downloadExecHooks(); h != nil && h.createPolystrataModel != nil {
		return h.createPolystrataModel(req)
	}
	if s.service == nil {
		return core.DownloadTask{}, core.Err("internal_error")
	}
	return s.service.CreatePolystrataModelAcquire(req)
}

func (s *viewState) buildRemoteMLXVLMRepairRequest(node core.NodeSnapshot, eng core.EngineAsset) (core.NodeDownloadStartRequest, *core.ApiError) {
	if h := s.downloadExecHooks(); h != nil && h.buildRemoteMLXVLMRepair != nil {
		return h.buildRemoteMLXVLMRepair(node.Record.NodeID, eng.Name)
	}
	if s.service != nil {
		return s.service.BuildNodeEngineMLXVLMRepairRequest(node.Record.NodeID, eng.Name)
	}
	platform := nodeTargetPlatform(node)
	releaseVer := cmp.Or(strings.TrimSpace(eng.Version), provisioning.MLXLMVersion)
	return core.NodeDownloadStartRequest{
		Kind:           "engine",
		Title:          fmt.Sprintf("mlx-lm · mlx-vlm %s", provisioning.MLXVLMVersion),
		Family:         "mlx-lm",
		ReleaseID:      sanitizeRemoteOutName(releaseVer),
		TargetPlatform: platform,
		InstallMode:    "managed_venv",
		Upgrade:        true,
		ReplacePath:    eng.Path,
		WheelURLs:      provisioning.MLXVLMRepairWheelURLs(),
		Packages:       provisioning.MLXVLMRepairPackages(),
	}, nil
}

func (s *viewState) executeModelDownloadPlan(intent modelDownloadIntent, plan modelDownloadPlan, includeEngine bool) {
	if intent.Remote {
		s.executeRemoteModelDownload(intent, plan, includeEngine)
		return
	}
	s.executeLocalModelDownload(intent, plan, includeEngine)
}

func (s *viewState) executeLocalEnginePlanAction(plan modelDownloadPlan) *core.ApiError {
	if plan.Kind == modelDownloadRepairMLXVLM {
		_, err := s.callRepairMLXVLM(plan.RepairEngine.Name)
		return err
	}
	switch plan.Build.AcquireMode {
	case core.EngineAcquireManagedVenv:
		_, err := s.callCreateManagedEngine(s.ctx, core.ManagedEngineInstallRequest{
			Family: plan.Family.ID, ReleaseID: plan.Release.ID, BuildID: plan.Build.ID,
		})
		return err
	case core.EngineAcquireDirect:
		_, err := s.callCreateEngineDownload(plan.Build.PrimaryURL(), "")
		return err
	case core.EngineAcquireManagedSetup:
		if plan.Family.ID == inferyard.StrataFamily {
			_, err := s.callCreateStrataSetup(strataEngineRequestForBuild(plan.Release, plan.Build))
			return err
		}
		_, err := s.callCreatePolystrataSetup(polystrataEngineRequestForBuild(plan.Release, plan.Build))
		return err
	default:
		return core.Err("invalid_request")
	}
}

func (s *viewState) executeLocalModelDownload(intent modelDownloadIntent, plan modelDownloadPlan, includeEngine bool) {
	if s.busy {
		return
	}
	if intent.IsPolystrataPack {
		s.workDownload(func() (string, *core.ApiError) {
			_, err := s.callCreatePolystrataModel(intent.PolystrataReq)
			if err != nil {
				return "", err
			}
			if includeEngine {
				return l10n.TR("downloads.confirm.toast.both_queued"), nil
			}
			return l10n.TR("downloads.toast.queued"), nil
		})
		return
	}
	if !includeEngine {
		trimmed := strings.TrimSpace(intent.SourceURL)
		s.workDownload(func() (string, *core.ApiError) {
			_, err := s.callCreateModelDownload(s.ctx, core.CreateDownloadRequest{SourceUrl: trimmed}, intent.TokenEnv)
			return l10n.TR("downloads.toast.queued"), err
		})
		return
	}
	trimmed := strings.TrimSpace(intent.SourceURL)
	toastKey := pick(plan.Kind == modelDownloadRepairMLXVLM, "downloads.confirm.toast.repair_and_model_queued", "downloads.confirm.toast.both_queued")
	s.workDownload(func() (string, *core.ApiError) {
		if engErr := s.executeLocalEnginePlanAction(plan); engErr != nil {
			return "", engErr
		}
		if _, modelErr := s.callCreateModelDownload(s.ctx, core.CreateDownloadRequest{SourceUrl: trimmed}, intent.TokenEnv); modelErr != nil {
			return "", modelErr
		}
		return l10n.TR(toastKey), nil
	})
}

type remoteBundleStartResult struct {
	nodeID           string
	engReq           core.NodeDownloadStartRequest
	updateEngineName string
	engTask          core.RemoteDownloadTask
	engErr           *core.ApiError
	modelReq         core.NodeDownloadStartRequest
	modelTask        core.RemoteDownloadTask
	modelErr         *core.ApiError
	onStarted        func()
}

func (s *viewState) resolveRemoteEngineDownloadRequest(node core.NodeSnapshot, plan modelDownloadPlan) (core.NodeDownloadStartRequest, string, *core.ApiError) {
	if plan.Kind == modelDownloadRepairMLXVLM {
		req, err := s.buildRemoteMLXVLMRepairRequest(node, plan.RepairEngine)
		if err != nil {
			return core.NodeDownloadStartRequest{}, "", err
		}
		return req, plan.RepairEngine.Name, nil
	}
	return remoteEngineRequest(node, plan.Family, plan.Release, plan.Build), "", nil
}

func (s *viewState) recordRemoteBundleStart(res remoteBundleStartResult) {
	if res.engErr == nil && res.engTask.TaskID != "" {
		setNestedMap(&s.nodes.downloadRequests, res.nodeID, res.engTask.TaskID, res.engReq)
		if strings.TrimSpace(res.updateEngineName) != "" {
			setNestedMap(&s.nodes.engineUpdateTargets, res.nodeID, res.engTask.TaskID, res.updateEngineName)
		}
	}
	if res.modelErr == nil && res.modelTask.TaskID != "" {
		setNestedMap(&s.nodes.downloadRequests, res.nodeID, res.modelTask.TaskID, res.modelReq)
	}
	if res.onStarted != nil && res.modelErr == nil && res.modelTask.State != "failed" {
		res.onStarted()
	}
}

func (s *viewState) executeRemoteModelDownload(intent modelDownloadIntent, plan modelDownloadPlan, includeEngine bool) {
	node := intent.Node
	if latest, ok := s.findNode(node.Record.NodeID); ok {
		node = latest
	}
	if !node.Online || s.busy {
		return
	}
	if !includeEngine {
		s.requestNodeDownload(node, intent.RemoteReq, intent.OnRemoteStarted)
		return
	}
	start := s.nodes.startDownloadFn
	if start == nil && s.service != nil {
		start = s.service.StartNodeDownload
	}
	if start == nil {
		return
	}
	engReq, updateEngineName, err := s.resolveRemoteEngineDownloadRequest(node, plan)
	if err != nil {
		s.submissionFailed(err)
		return
	}
	nodeID := node.Record.NodeID
	toastKey := pick(plan.Kind == modelDownloadRepairMLXVLM,
		"downloads.confirm.toast.remote_repair_and_model_queued",
		"downloads.confirm.toast.remote_both_queued",
	)
	s.performRemoteAction("start-remote-download", func() (string, *core.ApiError) {
		engTask, engErr := start(s.nodeContext(), nodeID, engReq)
		var modelTask core.RemoteDownloadTask
		var modelErr *core.ApiError
		if engErr == nil {
			modelTask, modelErr = start(s.nodeContext(), nodeID, intent.RemoteReq)
		}
		nodeSnap := s.captureNodeStateSnapshot(false)
		s.updateView(func() {
			s.recordRemoteBundleStart(remoteBundleStartResult{
				nodeID: nodeID, engReq: engReq, updateEngineName: updateEngineName,
				engTask: engTask, engErr: engErr, modelReq: intent.RemoteReq,
				modelTask: modelTask, modelErr: modelErr, onStarted: intent.OnRemoteStarted,
			})
			s.applyNodeStateSnapshot(nodeSnap)
		})
		if engErr != nil {
			return "", engErr
		}
		if modelErr != nil {
			return "", modelErr
		}
		if engTask.State == "failed" || modelTask.State == "failed" {
			return "", nil
		}
		return l10n.TRf(toastKey, "machine", nodeDisplayName(node)), nil
	})
}

func (s *viewState) resolveStarterManagedVenvPlan(opt starterOption) (string, *core.ManagedEngineInstallRequest) {
	needsMLXVLM := opt.Engine == "mlx-lm" && engines.ModelNeedsMLXVLMByMeta(opt.ModelID, opt.ModelTitle, "")
	if needsMLXVLM {
		_, ready, pending, _, _ := s.targetMachineEngines(false, core.NodeSnapshot{})
		if eng, ok := s.findRepairableMLXLMIn(false, ready, pending); ok {
			return eng.Name, nil
		}
	}
	if fam, rel, build, ok := s.starterManagedVenvTarget(opt.Engine); ok {
		return "", &core.ManagedEngineInstallRequest{Family: fam.ID, ReleaseID: rel.ID, BuildID: build.ID}
	}
	return "", nil
}

func (s *viewState) runStarterManagedVenvBundle(
	repairEngineName string,
	managedReq *core.ManagedEngineInstallRequest,
	modelURL string,
) (string, *core.ApiError) {
	var engErr, modelErr *core.ApiError
	switch {
	case repairEngineName != "":
		_, engErr = s.callRepairMLXVLM(repairEngineName)
	case managedReq != nil:
		_, engErr = s.callCreateManagedEngine(s.ctx, *managedReq)
	}
	if engErr != nil {
		return "", engErr
	}
	if modelURL != "" {
		_, modelErr = s.callCreateModelDownload(s.ctx, core.CreateDownloadRequest{SourceUrl: modelURL}, "")
	}
	if modelErr != nil {
		return "", modelErr
	}
	if (repairEngineName != "" || managedReq != nil) && modelURL != "" {
		return l10n.TR("downloads.toast.starter_queued"), nil
	}
	return l10n.TR("downloads.toast.queued"), nil
}

func (s *viewState) startStarterManagedVenvBundle(opt starterOption, navigateToDownloads bool) {
	st := s.ensureDownloadsUI()
	engineInstalled, modelInstalled := s.isStarterEngineInstalled(opt), s.isStarterModelInstalled(opt)
	if engineInstalled && modelInstalled {
		return
	}
	var repairEngineName string
	var managedReq *core.ManagedEngineInstallRequest
	if !engineInstalled {
		repairEngineName, managedReq = s.resolveStarterManagedVenvPlan(opt)
	}
	modelURL := ""
	if !modelInstalled {
		modelURL = strings.TrimSpace(starterModelURLForOption(opt, st.modelSource))
	}
	if repairEngineName == "" && managedReq == nil && modelURL == "" {
		return
	}
	s.collapseStarterAndOpenOverview(navigateToDownloads)
	s.workDownload(func() (string, *core.ApiError) {
		return s.runStarterManagedVenvBundle(repairEngineName, managedReq, modelURL)
	})
}

func hasReadyMLXVLM(list []core.EngineAsset) bool {
	for _, eng := range list {
		if strings.EqualFold(strings.TrimSpace(eng.Family), "mlx-lm") && core.EngineHasMLXVLM(eng) {
			return true
		}
	}
	return false
}

func (s *viewState) findRepairableMLXLMIn(remote bool, lists ...[]core.EngineAsset) (core.EngineAsset, bool) {
	for _, list := range lists {
		for _, eng := range list {
			if core.EngineNeedsMLXVLMRepair(eng) && s.isMLXLMRepairable(remote, eng) {
				return eng, true
			}
		}
	}
	return core.EngineAsset{}, false
}

func (s *viewState) isMLXLMRepairable(remote bool, eng core.EngineAsset) bool {
	if !strings.EqualFold(strings.TrimSpace(eng.Family), "mlx-lm") {
		return false
	}
	if remote {
		return eng.InstallMode == "managed_venv" && eng.Deletable
	}
	return s.localMLXLMRepairable(eng)
}

func isHomebrewEnginePath(p string) bool {
	slash := filepath.ToSlash(strings.ToLower(p))
	return strings.HasPrefix(slash, "/opt/homebrew/") || strings.Contains(slash, "/homebrew/cellar/")
}

func isPathWithinReadOnlyEngines(p string, readOnlyRoots []string) bool {
	cleaned := filepath.Clean(p)
	for _, ro := range readOnlyRoots {
		if ro == "" {
			continue
		}
		rel, err := filepath.Rel(filepath.Clean(ro), cleaned)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func (s *viewState) localMLXLMRepairable(eng core.EngineAsset) bool {
	if p := strings.TrimSpace(eng.Path); p != "" {
		if isHomebrewEnginePath(p) {
			return false
		}
		if s.service != nil && s.service.BoundPaths() != nil && isPathWithinReadOnlyEngines(p, s.service.BoundPaths().ReadOnlyEngines) {
			return false
		}
		if _, err := os.Stat(p); err == nil {
			return localVenvHasPython(p)
		}
	}
	return eng.InstallMode == "managed_venv" || eng.Managed || eng.Deletable || eng.Kind == "local_installation"
}

func resolveLocalVenvExecutable(enginePath string) (string, bool) {
	exe := strings.TrimSpace(enginePath)
	if !strings.EqualFold(filepath.Ext(exe), ".json") {
		return exe, true
	}
	raw, err := os.ReadFile(exe)
	if err != nil {
		return "", false
	}
	var decl struct {
		Executable string `json:"executable"`
	}
	if json.Unmarshal(raw, &decl) != nil || strings.TrimSpace(decl.Executable) == "" {
		return "", false
	}
	exe = strings.TrimSpace(decl.Executable)
	if !filepath.IsAbs(exe) {
		exe = filepath.Join(filepath.Dir(enginePath), exe)
	}
	return exe, true
}

func localVenvHasPython(enginePath string) bool {
	exe, ok := resolveLocalVenvExecutable(enginePath)
	if !ok {
		return false
	}
	venvRoot := engines.VenvRootFromExecutable(exe)
	if venvRoot == "" {
		binDir := filepath.Dir(exe)
		if base := strings.ToLower(filepath.Base(binDir)); base == "bin" || base == "scripts" {
			venvRoot = filepath.Dir(binDir)
		}
	}
	if venvRoot == "" {
		return false
	}
	cands := []string{filepath.Join(venvRoot, "bin", "python"), filepath.Join(venvRoot, "bin", "python3")}
	if runtime.GOOS == "windows" {
		cands = []string{filepath.Join(venvRoot, "Scripts", "python.exe"), filepath.Join(venvRoot, "python.exe")}
	}
	for _, cand := range cands {
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return true
		}
	}
	return strings.HasPrefix(strings.ToLower(filepath.Base(exe)), "python")
}
