package pages

import (
	"strings"

	"github.com/egoist/mygo/style"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func isMLXComponentError(e *core.ApiError) bool {
	return e != nil && (e.Code == "mlx_vlm_required" || e.Code == "tiktoken_required")
}

func (s *viewState) canRepairMLXEngineForCode(remote bool, eng core.EngineAsset, errCode string) bool {
	if !s.isMLXLMRepairable(remote, eng) {
		return false
	}
	if remote && errCode == "tiktoken_required" && !core.EngineNeedsMLXVLMRepair(eng) {
		upd, ok := s.activeEngineUpdateMap()[eng.Name]
		return ok && upd.CanOneClickUpdate()
	}
	return true
}

func (s *viewState) resolveMLXRepairTarget(modelName string, e *core.ApiError) (standaloneRepairTarget, core.EngineAsset, bool) {
	if !isMLXComponentError(e) {
		return standaloneRepairTarget{}, core.EngineAsset{}, false
	}
	var target standaloneRepairTarget
	if m := strings.TrimSpace(modelName); m != "" {
		var ok bool
		target, ok = s.standalone.lastErrorTargets[m]
		if !ok {
			return standaloneRepairTarget{}, core.EngineAsset{}, false
		}
	} else {
		target = s.standalone.bannerRepairTarget
	}
	activeNodeID := strings.TrimSpace(s.activeNodeID())
	if target.nodeID == "" || target.nodeID != activeNodeID || target.engine == "" {
		return standaloneRepairTarget{}, core.EngineAsset{}, false
	}
	remote := activeNodeID != core.LocalNodeID
	for _, eng := range s.activeRegistry().Engines {
		if eng.Name == target.engine && s.canRepairMLXEngineForCode(remote, eng, e.Code) {
			return target, eng, true
		}
	}
	return standaloneRepairTarget{}, core.EngineAsset{}, false
}

func (s *viewState) mlxRepairTaskActive(eng core.EngineAsset) bool {
	if upd, ok := s.activeEngineUpdateMap()[eng.Name]; ok && s.activeEngineUpdateTaskActive(eng, upd) {
		return true
	}
	if !s.remoteView() {
		for _, d := range s.downloads {
			if !terminal(d.State) && d.Kind == "engine_update" && d.OutName == eng.Name {
				return true
			}
		}
	}
	return false
}

func (s *viewState) startMLXComponentRepair(target standaloneRepairTarget, eng core.EngineAsset, errCode string) {
	if target.nodeID != strings.TrimSpace(s.activeNodeID()) {
		return
	}
	if s.standalone.bannerRepairTarget == target {
		s.failure, s.failurePage = nil, ""
		s.standalone.bannerRepairTarget = standaloneRepairTarget{}
	}
	if target.model != "" {
		s.standalone.setLastError(target.model, nil)
		if m, ok := s.findModelAsset(target.model); ok {
			if _, svc, _, _, _ := s.standaloneRowState(m); svc.State == "failed" {
				s.standalone.dismissSvcError(target.model, svc)
			}
		}
	}
	if target.nodeID != core.LocalNodeID {
		node := s.activeNode()
		if node.Record.NodeID != target.nodeID {
			return
		}
		if errCode == "mlx_vlm_required" || core.EngineNeedsMLXVLMRepair(eng) {
			req, err := s.buildRemoteMLXVLMRepairRequest(node, eng)
			if err != nil {
				s.submissionFailed(err)
				return
			}
			s.requestNodeDownloadWithTarget(node, req, eng.Name, nil)
			return
		}
		s.startRemoteEngineUpdateByName(node, eng.Name)
		return
	}
	s.workDownload(func() (string, *core.ApiError) {
		var err *core.ApiError
		if errCode == "mlx_vlm_required" || core.EngineNeedsMLXVLMRepair(eng) {
			_, err = s.callRepairMLXVLM(eng.Name)
		} else if s.service != nil {
			_, err = s.service.RepairMLXTiktoken(eng.Name)
		} else if s.engineUpdateRunFn != nil {
			_, err = s.engineUpdateRunFn(eng.Name)
		} else {
			err = core.Err("internal_error")
		}
		if err != nil {
			return "", err
		}
		return l10n.TRf("models.engine.toast.repair_started", "name", eng.Name), nil
	})
}

func (s *viewState) mlxRepairErrorBannerAction(e *core.ApiError) {
	target, eng, ok := s.resolveMLXRepairTarget("", e)
	if !ok {
		return
	}
	active := s.mlxRepairTaskActive(eng)
	label := tr(pick(active, "models.engine.action.repairing", "models.engine.action.repair_mlx"))
	primaryButton(label).
		Disabled(s.busy || active || !s.activeNodeOnline()).
		OnClick(func() {
			s.startMLXComponentRepair(target, eng, e.Code)
			s.notify()
		})
}

func (s *viewState) mlxRepairModelCardAction(m core.ModelAsset, e *core.ApiError) {
	target, eng, ok := s.resolveMLXRepairTarget(m.Name, e)
	if !ok {
		return
	}
	active := s.mlxRepairTaskActive(eng)
	label := tr(pick(active, "models.engine.action.repairing", "models.engine.action.repair_mlx"))
	outlineButton(label).
		Style(style.NoShrink(true)).
		Label(label + " · " + eng.Name).
		Disabled(s.busy || active || !s.activeNodeOnline()).
		OnClick(func() {
			s.startMLXComponentRepair(target, eng, e.Code)
			s.notify()
		})
}
