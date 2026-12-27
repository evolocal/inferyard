package pages

import (
	"cmp"
	"slices"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func (s *viewState) recentPresetEngineUnavailable(p core.ServicePreset) bool {
	eng := trim(p.Engine)
	if eng == "" {
		return false
	}
	ea, ok := s.findEngineAsset(eng)
	return !ok || !s.isStandaloneEngineUsable(ea)
}

func (s *viewState) openRecentServiceParamsDrawer(p core.ServicePreset) {
	s.openServiceParamsDrawerForPreset(p)
	if s.recentPresetEngineUnavailable(p) {
		s.serviceParams.engineNotice = trim(p.Engine)
	}
}

func (s *viewState) startFromRecentPreset(p core.ServicePreset, restartID string) {
	if s.recentPresetEngineUnavailable(p) {
		s.openRecentServiceParamsDrawer(p)
		return
	}
	s.startFromPresetWithRestart(p, restartID)
}

func (s *viewState) renderServiceParamsEngineNotice(gap float32) {
	st := &s.serviceParams
	msg := ""
	if st.engineNotice != "" {
		msg = pick(trim(st.engine) != "", trf("services.recent.engine_missing.drawer_notice", "engine", st.engineNotice, "current", st.engine), trf("services.recent.engine_missing.drawer_notice_no_engine", "engine", st.engineNotice))
	}
	compactNoticeReveal("service-params-engine-missing", msg != "", gap, svcSW, msg)
}

func (s *viewState) clearServiceLaunchFailure(orig string) {
	if s.failure != nil && (s.failurePage == orig || s.failurePage == "services" || s.standalone.bannerRepairTarget != (standaloneRepairTarget{})) {
		s.failure, s.failurePage = nil, ""
	}
	s.standalone.bannerRepairTarget = standaloneRepairTarget{}
}

func (s *viewState) finishStandaloneLaunchSuccess(orig string, req core.StandaloneStartRequest, st core.EngineState) {
	s.standalone.setLastError(req.Model, nil)
	s.clearServiceLaunchFailure(orig)
	s.markServiceExpanded(serviceKey(st))
	s.enqueueStatusToast(l10n.TR("models.serve.toast.started"))
}

func standaloneMissingTargetError(e *core.ApiError) bool {
	return e != nil && (e.Code == "not_found" || e.Code == "model_unavailable")
}

func (s *viewState) standaloneLaunchSourceKey(req core.StandaloneStartRequest) string {
	hit := slices.ContainsFunc(s.activeRecentServices(), func(p svcSP) bool {
		return trim(p.Model) == trim(req.Model) && trim(p.Engine) == trim(req.Engine) && (trim(req.PresetName) == "" || trim(p.PresetName) == trim(req.PresetName))
	})
	return pick(hit, "services.recent.source.record", "services.recent.source.manual")
}

func (s *viewState) annotateStandaloneStartError(req core.StandaloneStartRequest, err *core.ApiError) *core.ApiError {
	if !standaloneMissingTargetError(err) {
		return err
	}
	mapped := *err
	mapped.Details = cloneErrorDetails(err.Details)
	mapped.Message = trf("err.launch_target_missing", "model", cmp.Or(trim(req.Model), tr("common.unknown")), "engine", cmp.Or(trim(req.Engine), tr("common.unknown")), "source", tr(s.standaloneLaunchSourceKey(req)))
	return &mapped
}

func (s *viewState) missingLaunchErrorBannerAction(e *core.ApiError) {
	tgt := s.standalone.bannerRepairTarget
	if !standaloneMissingTargetError(e) || trim(tgt.model) == "" {
		return
	}
	outlineButton(tr("services.recent.engine_missing.action.reselect")).OnClick(s.withNotify(func() {
		s.openRecentServiceParamsDrawer(core.ServicePreset{Model: tgt.model, Engine: tgt.engine})
	}))
}
