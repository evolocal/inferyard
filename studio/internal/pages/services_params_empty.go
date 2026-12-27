package pages

import (
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) handleServiceParamsDay0Empty(st *serviceParamsDrawerState, eOpts []selectOpt) bool {
	if st.mode != serviceParamsModeNew || len(eOpts) > 0 || len(s.activeRegistry().Models) > 0 {
		return false
	}
	if !s.remoteView() && (s.checks.Checking > 0 || s.engineVerifyPending) {
		return false
	}
	st.engine, st.model = "", ""
	t := design.TokensOf()
	emptyGuideCard(emptyGuideOptions{
		Icon:        remixicon.Box,
		Title:       tr("services.params.empty.title"),
		Description: tr("services.params.empty.desc"),
		Surface:     emptySunken,
		Action: func() {
			hWrapCenter(t.Space.Rel.Tight, func() {
				primaryButton(tr("services.params.empty.browse")).OnClick(s.act(func() {
					st.open = false
					s.markModelsTabManual(modelsTabRecommended)
					s.modelsReturn = s.modelsReturnToServiceDrawer()
					s.navigateTo("models", "")
				}))
				emitIf(!s.remoteView(), func() {
					sizedIconLabelButton(design.ButtonSecondary, design.SizeMD, buttonIconLeading, remixicon.FolderPlus, tr("models.action.add_model_dir")).Disabled(s.busy).OnClick(s.act(func() {
						st.open = false
						s.openLocalModelDirModal()
					}))
				})
				outlineButton(tr("services.params.go_engines")).OnClick(s.act(func() {
					st.open = false
					s.navigateTo("engines", "")
				}))
			})
		},
	})
	return true
}
