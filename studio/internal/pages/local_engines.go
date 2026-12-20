package pages

import (
	"inferyard/studio/internal/design"
	"slices"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func (s *viewState) selectedEngineAsset() *core.EngineAsset {
	for i := range s.registry.Engines {
		if s.registry.Engines[i].Name == s.engine {
			return &s.registry.Engines[i]
		}
	}
	return nil
}

func (s *viewState) localEngine() *core.EngineAsset {
	if e := s.selectedEngineAsset(); e != nil && e.Kind == "local_installation" {
		return e
	}
	return nil
}

func (s *viewState) selectedEnginePath() string {
	if e := s.selectedEngineAsset(); e != nil {
		return cleanMatchPath(e.Path)
	}
	return ""
}

func (s *viewState) reconcileSelectedEngine(prevEnginePath string) bool {
	if s.engine == "" || s.selectedEngineAsset() != nil {
		return false
	}
	if prevEnginePath != "" {
		for _, eng := range s.registry.Engines {
			if cleanMatchPath(eng.Path) == prevEnginePath {
				s.engine = eng.Name
				return false
			}
		}
	}
	s.engine, s.model = "", ""
	return true
}

func (s *viewState) hasLocalEngine() bool {
	return slices.ContainsFunc(s.registry.Engines, func(e core.EngineAsset) bool { return e.Kind == "local_installation" })
}

func (s *viewState) skipsLegacyDevicePreflight() bool {
	return s.hasLocalEngine() || len(s.registry.Engines) > 0
}

func (s *viewState) localCandidateRequest(bundles []string, reused *core.EngineState) *core.LocalCandidateRequest {
	if s.selectedEngineAsset() == nil {
		return nil
	}
	request := &core.LocalCandidateRequest{ModelName: s.model, EngineName: s.engine, Bundles: bundles, ReasoningMode: s.effectiveReasoningMode()}
	if reused != nil && reused.Pid > 0 && reused.Endpoint != "" {
		request.ServicePID, request.Endpoint = reused.Pid, reused.Endpoint
	}
	return request
}

func (s *viewState) compatibleModel(model core.ModelAsset) bool {
	if eng, ok := s.findEngineAsset(s.engine); ok {
		return s.compatibleBenchmarkEngineForView(model, eng)
	}
	return compatibleBenchmarkEngine(model, core.EngineAsset{})
}

func modelLabel(model core.ModelAsset) string {
	switch model.Format {
	case "directory":
		return l10n.TRf("models.label.directory", "name", model.Name)
	case "gguf":
		return model.Name + " · GGUF"
	case "strata_pack":
		return model.Name + " · PolyStrata"
	default:
		return model.Name
	}
}

func (s *viewState) hasUncheckedRegistryEngine() bool {
	if !s.checks.Supported {
		return false
	}
	for _, e := range s.registry.Engines {
		if _, ok := s.checks.Engines[e.Name]; !ok {
			return true
		}
	}
	return false
}

func (s *viewState) firstIneligibleEngine() (string, core.EngineEligibility, bool) {
	for _, e := range s.registry.Engines {
		if el := s.eligibility(e.Name); el.State == core.EngineCheckIneligible {
			return e.Name, el, true
		}
	}
	return "", core.EngineEligibility{}, false
}

func (s *viewState) localSelectionError() string {
	if s.engine == "" {
		return ""
	}
	for _, model := range s.registry.Models {
		if model.Name == s.model && !s.compatibleModel(model) {
			return l10n.TR("engine.local.error.format_mismatch")
		}
	}
	if e := s.localEngine(); e != nil {
		if s.eligibility(e.Name).State != core.EngineCheckEligible {
			return l10n.TR("engine.local.error.wait_verification")
		}
	}
	return ""
}

func (s *viewState) currentRoundTask(bundle string) *core.RunTask {
	var id string
	for taskID, name := range s.roundTaskIds() {
		if name == bundle {
			id = taskID
		}
	}
	if id == "" {
		return nil
	}
	return localPendingTask(s.tasks, id)
}

func (s *viewState) roundTaskIds() map[string]string {
	if s.task.bindings == nil || len(s.task.bindings.localTasks) == 0 {
		return nil
	}
	return s.task.bindings.localTasks
}

func (s *viewState) localSelectionView() {
	t := design.TokensOf()
	s.benchmarkReasoningView()
	reason := s.localSelectionError()
	compactNoticeReveal("local-selection-error", reason != "", t.Space.Rel.Atomic, design.StateWarning, reason)
}

func (s *viewState) localEngineRegistrationView() {
	t := design.TokensOf()
	s.localEngineWizardView()
	design.Fold(tr("engine.local.import_fold"), func() {
		design.Fold(tr("engine.local.schema_fold"), func() { ui.Text(tr("engine.local.schema_desc")) })
		validatedPathField(s, tr("engine.local.json_path_label"), "", s.browseError(browseInstallation.key, pathError(s.installationPath)), &s.installationPath, browseInstallation, nil)
		dialogActionsRow(func() {
			primaryActionButton(tr("engine.local.import_register"), s.actionBusy("install-register")).
				Disabled(s.busy || s.installationPath == "" || pathError(s.installationPath) != "").
				OnClick(func() { s.changeInstallation("register", s.installationPath) })
		})
	})
	collapseReveal("engine-installations-list", len(s.settings.Settings.EngineInstallations) > 0, t.Space.Rel.Atomic, func() {
		list := design.ApplyMaterial(ui.Column().Key("engine-installations-box").Style(style.Width(style.Fill), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle), style.Padding(t.Space.Inset.ControlY), style.Gap(t.Space.Rel.Atomic)), design.MaterialSunken)
		items := design.BeginStaggerListKeyed("local-engines-installations-list", t.Space.Rel.Atomic)
		list.Children(func() {
			for i, path := range s.settings.Settings.EngineInstallations {
				items.Item("inst-"+path, func() {
					if i > 0 {
						cardDivider()
					}
					ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.ControlY)).Children(func() {
						design.Icon(remixicon.FileText).Style(style.Width(15), style.Height(15), style.NoShrink(true), style.TextColor(t.Color.FgSecondary))
						pathText := ui.Text(path).Style(style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle().Selectable()
						design.TooltipIfTruncated(pathText, path, path, currentTheme().FontSize, false)
						outlineIconButton(remixicon.Unlink, tr("engine.local.remove_registration")).Style(style.AlignSelf(style.Center), style.NoShrink(true)).Disabled(s.busy).OnClick(func() {
							s.removeInstallationWithUndo(path)
						})
					})
				})
			}
		})
		items.End()
	})
}

func (s *viewState) removeInstallationWithUndo(path string) {
	notifyUndo := func() {
		s.enqueueActionToast("undo-remove-installation", l10n.TR("engine.local.toast.removed"), l10n.TR("engine.local.toast.undo"), l10n.TR("engine.local.toast.restored"), 6*time.Second, func() {
			s.changeInstallation("register", path)
		})
	}
	if s.service == nil {
		return
	}
	s.workAs("install-remove-"+path, func() (string, *core.ApiError) {
		_, err := s.service.RemoveEngineInstallation(path)
		if err == nil {
			s.updateViewIfActive(notifyUndo)
		}
		return "", err
	})
}

func (s *viewState) changeInstallation(action, path string) {
	key := pick(action == "remove", "install-remove-"+path, "install-"+action)
	s.workAs(key, func() (string, *core.ApiError) {
		var err *core.ApiError
		message := l10n.TR("engine.local.toast.updated")
		switch action {
		case "register":
			_, err = s.service.RegisterEngineInstallation(s.ctx, path)
			message = l10n.TR("engine.local.toast.registered")
		case "remove":
			_, err = s.service.RemoveEngineInstallation(path)
			message = l10n.TR("engine.local.toast.removed")
		case "recheck":
			s.service.InvalidateEngineChecks()
			message = l10n.TR("engine.local.toast.recheck_started")
		default:
			err = core.Err("invalid_request")
		}
		return message, err
	})
}

func localPendingTask(tasks []core.RunTask, taskID string) *core.RunTask {
	for i := range tasks {
		if tasks[i].TaskId == taskID {
			return &tasks[i]
		}
	}
	return nil
}
