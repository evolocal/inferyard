package pages

import (
	"cmp"
	"strings"

	"github.com/egoist/mygo/ui"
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

func (s *viewState) repairableMLXEngineForError(modelName string, e *core.ApiError) (core.EngineAsset, bool) {
	if !isMLXComponentError(e) {
		return core.EngineAsset{}, false
	}
	remote := s.remoteView()
	enginesList := s.activeRegistry().Engines
	prefModel := cmp.Or(strings.TrimSpace(modelName), strings.TrimSpace(s.standalone.lastModel))
	if prefEngine := strings.TrimSpace(s.standalone.lastParams[prefModel].engine); prefEngine != "" {
		for _, eng := range enginesList {
			if eng.Name == prefEngine && s.canRepairMLXEngineForCode(remote, eng, e.Code) {
				return eng, true
			}
		}
	}
	if e.Code == "mlx_vlm_required" {
		for _, eng := range enginesList {
			if core.EngineNeedsMLXVLMRepair(eng) && s.canRepairMLXEngineForCode(remote, eng, e.Code) {
				return eng, true
			}
		}
	}
	for _, eng := range enginesList {
		if s.canRepairMLXEngineForCode(remote, eng, e.Code) {
			return eng, true
		}
	}
	return core.EngineAsset{}, false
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

func (s *viewState) startMLXComponentRepair(eng core.EngineAsset, errCode, modelName string) {
	s.failure, s.failurePage = nil, ""
	targetModel := cmp.Or(strings.TrimSpace(modelName), strings.TrimSpace(s.standalone.lastModel))
	if targetModel != "" {
		s.standalone.setLastError(targetModel, nil)
		if m, ok := s.findModelAsset(targetModel); ok {
			if _, svc, _, _, _ := s.standaloneRowState(m); svc.State == "failed" {
				s.standalone.dismissSvcError(targetModel, svc)
			}
		}
	}
	if s.remoteView() {
		node := s.activeNode()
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

func (s *viewState) mlxRepairErrorBannerAction(c *ui.Context, e *core.ApiError) {
	eng, ok := s.repairableMLXEngineForError("", e)
	if !ok {
		return
	}
	active := s.mlxRepairTaskActive(eng)
	label := tr(c, pick(active, "models.engine.action.repairing", "models.engine.action.repair_mlx"))
	primaryButton(c, label).
		Disabled(s.busy || active || !s.activeNodeOnline()).
		OnClick(func() { s.startMLXComponentRepair(eng, e.Code, s.standalone.lastModel) })
}

func (s *viewState) mlxRepairModelCardAction(c *ui.Context, m core.ModelAsset, e *core.ApiError) {
	eng, ok := s.repairableMLXEngineForError(m.Name, e)
	if !ok {
		return
	}
	active := s.mlxRepairTaskActive(eng)
	label := tr(c, pick(active, "models.engine.action.repairing", "models.engine.action.repair_mlx"))
	outlineButton(c, label).
		Shrink(0).
		Label(label + " · " + eng.Name).
		Disabled(s.busy || active || !s.activeNodeOnline()).
		OnClick(func() { s.startMLXComponentRepair(eng, e.Code, m.Name) })
}
