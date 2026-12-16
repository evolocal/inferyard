package pages

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func modelsStorageSummaryText(reg core.Registry) string {
	free := "—"
	if reg.DiskFreeBytes != nil {
		free = compactAssetBytes(*reg.DiskFreeBytes)
	}
	return l10n.TRf("models.storage.summary", "used", compactAssetBytes(reg.TotalModelBytes), "free", free)
}

func sameModelRoot(a, b string) bool {
	ca, cb := filepath.Clean(strings.TrimSpace(a)), filepath.Clean(strings.TrimSpace(b))
	if ca == cb {
		return true
	}
	ea, errA := filepath.EvalSymlinks(ca)
	eb, errB := filepath.EvalSymlinks(cb)
	return errA == nil && errB == nil && ea == eb
}

func (s *viewState) isExtraModelRootDir(dir, primaryRoot string) bool {
	if strings.TrimSpace(primaryRoot) == "" {
		return true
	}
	return !sameModelRoot(dir, primaryRoot)
}

func (s *viewState) suggestedModelDirs() []core.SuggestedModelDir {
	if s.service == nil {
		return nil
	}
	return core.SuggestLocalModelDirs(s.registry.ModelRoots)
}

func (s *viewState) mutateExtraModelsRoot(dir string, remove bool) {
	if dir = strings.TrimSpace(dir); dir == "" {
		return
	}
	applyRoots := func() {
		if remove {
			s.registry.ModelRoots = slices.DeleteFunc(s.registry.ModelRoots, func(r string) bool { return sameModelRoot(r, dir) })
		} else if !slices.ContainsFunc(s.registry.ModelRoots, func(r string) bool { return sameModelRoot(r, dir) }) {
			s.registry.ModelRoots = append(s.registry.ModelRoots, dir)
		}
	}
	if s.service == nil {
		return
	}
	action, toastKey, call := "add-models-root", "models.roots.toast.added", s.service.AddExtraModelsRoot
	if remove {
		action, toastKey, call = "remove-models-root", "models.roots.toast.removed", s.service.RemoveExtraModelsRoot
	}
	toast := l10n.TRf(toastKey, "dir", dir)
	if s.win != nil || s.updateWindow != nil {
		s.workAs(action, func() (string, *core.ApiError) {
			v, err := call(dir)
			if err != nil {
				return "", err
			}
			s.updateViewIfActive(func() {
				s.settings = v
				applyRoots()
			})
			return toast, nil
		})
		return
	}
	v, err := call(dir)
	if err != nil {
		s.submissionFailed(err)
		return
	}
	s.settings = v
	applyRoots()
	s.enqueueStatusToast(toast)
}

func (s *viewState) addExtraModelsRoot(dir string)    { s.mutateExtraModelsRoot(dir, false) }
func (s *viewState) removeExtraModelsRoot(dir string) { s.mutateExtraModelsRoot(dir, true) }

func (s *viewState) pickExtraModelsRoot(defaultPath string) {
	open := s.openDialog
	if open == nil {
		if s.win == nil {
			return
		}
		open = mygo.Dialog.Open
	}
	options := mygo.OpenDialogOptions{
		Parent: s.win, Title: l10n.TR("browse.title.models"),
		DefaultPath: defaultPath, Directory: true, CreateDirectories: true,
	}
	apply := func(paths []string, err error) {
		switch {
		case err != nil:
			s.enqueueErrorToast(browseFailureText())
		case len(paths) > 0 && strings.TrimSpace(paths[0]) != "":
			s.addExtraModelsRoot(paths[0])
		}
	}
	if s.win == nil && s.updateWindow == nil {
		apply(open(options))
		return
	}
	go func() {
		paths, err := open(options)
		s.updateViewIfActive(func() { apply(paths, err) })
	}()
}

func (s *viewState) modelStorageAndRootsView(c *ui.Context) {
	t, primaryRoot := tokens(c), emptyText(s.settings.Effective.ModelsRoot)
	var extraRoots []string
	for _, rawDir := range s.registry.ModelRoots {
		if s.isExtraModelRootDir(rawDir, primaryRoot) {
			extraRoots = append(extraRoots, rawDir)
		}
	}
	vStack(c, t.Space.Rel.Tight, func() {
		hCenter(c, t.Space.Rel.Atomic, func() {
			components.Icon(c, remixicon.HardDrive).Size(14, 14).TextColor(t.Color.FgSecondary)
			captionNum(c, modelsStorageSummaryText(s.registry))
		})
		collapseReveal(c, "model-extra-roots-row", len(extraRoots) > 0, 0, func() {
			ui.Row(c.Key("model-extra-roots-chips")).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Transition(sizeHeightTransition(c)).Children(func() {
				for _, dir := range extraRoots {
					chip := ui.Row(c.Key("extra-model-root-"+dir)).MaxWidth(320).MaxWidthPercent(100).MinWidth(0).MinHeight(26).Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX).
						AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Radius(t.Radius.Full).Background(t.Color.Sunken).Border(1, t.Color.BorderSubtle)
					chip.Children(func() {
						components.Icon(c, remixicon.Folder).Size(12, 12).Shrink(0).TextColor(t.Color.FgSecondary)
						dirEl := ui.Text(c, dir).FontSize(t.Type.ShellLabel).FontFeatures("tnum").TextColor(t.Color.FgPrimary).Grow(1).MinWidth(0).SingleLine().TruncateMiddle()
						studioTooltipIfTruncated(c, dirEl, dir, dir, t.Type.ShellLabel, false)
						rmBtn := ui.Box(c.Key("remove-extra-root-"+dir)).Size(18, 18).Radius(t.Radius.Full).Shrink(0).
							AlignItems(ui.Center).Justify(ui.Center).Role(ui.RoleButton).Focusable().
							Label(trf(c, "models.roots.remove_label", "dir", dir)).Disabled(s.busy)
						tint := hoverPressColor(rmBtn, t.Color.FgTertiary, t.Color.FgPrimary, t.Color.FgPrimary, false)
						applyHoverPressBg(rmBtn, ui.Color{}, t.Color.SurfaceHover, t.Color.SurfacePressed, false).Children(func() {
							components.Icon(c, remixicon.X).Size(11, 11).TextColor(tint)
						})
						studioTooltipVisual(c, rmBtn, tr(c, "models.roots.remove"))
						if rmBtn.Clicked() {
							s.removeExtraModelsRoot(dir)
						}
					})
				}
			})
		})
		suggestions := s.suggestedModelDirs()
		collapseReveal(c, "model-suggested-dirs-row", len(suggestions) > 0, 0, func() {
			ui.Row(c.Key("model-suggested-dirs-chips")).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Transition(sizeHeightTransition(c)).Children(func() {
				secondaryCaption(c, tr(c, "models.roots.suggested"))
				for _, dir := range suggestions {
					btn := sizedButton(c, components.ButtonOutline, sizeSM, "+ "+dir.Label).
						Label(trf(c, "models.roots.add_suggested_label", "label", dir.Label)).
						Description(dir.Path).Disabled(s.busy)
					studioTooltip(c, btn, dir.Path)
					btn.OnClick(func() { s.addExtraModelsRoot(dir.Path) })
				}
			})
		})
	})
}
