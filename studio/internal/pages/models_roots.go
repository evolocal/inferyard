package pages

import (
	"inferyard/studio/internal/design"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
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
	return s.cachedSuggestedModelDirs()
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
		s.invalidateModelRootsCache()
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

func (s *viewState) modelStorageAndRootsView() {
	t, primaryRoot := design.TokensOf(), emptyText(s.settings.Effective.ModelsRoot)
	extraRoots := s.cachedExtraModelRoots(primaryRoot)
	vStack(t.Space.Rel.Tight, func() {
		hCenter(t.Space.Rel.Atomic, func() {
			design.Icon(remixicon.HardDrive).Style(style.Width(14), style.Height(14), style.TextColor(t.Color.FgSecondary))
			captionNum(modelsStorageSummaryText(s.registry))
		})
		collapseReveal("model-extra-roots-row", len(extraRoots) > 0, 0, func() {
			ui.Row().Key("model-extra-roots-chips").Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), sizeHeightTransition()).Children(func() {
				for _, dir := range extraRoots {
					chip := ui.Row().Key("extra-model-root-"+dir).Style(style.MaxWidth(style.Percent(100)), style.MinWidth(0), style.MinHeight(26), style.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), style.Radius(t.Radius.Full), style.Background(t.Color.Sunken), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle))
					chip.Children(func() {
						design.Icon(remixicon.Folder).Style(style.Width(12), style.Height(12), style.NoShrink(true), style.TextColor(t.Color.FgSecondary))
						dirEl := ui.Text(dir).Style(style.FontSize(t.Type.ShellLabel), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
						design.TooltipIfTruncated(dirEl, dir, dir, t.Type.ShellLabel, false)
						rmBtn := ui.Box().Key("remove-extra-root-"+dir).Style(style.Width(18), style.Height(18), style.Radius(t.Radius.Full), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Group().Role(ui.RoleButton).Focusable().
							Label(trf("models.roots.remove_label", "dir", dir)).Disabled(s.busy)
						applyHoverPressBg(rmBtn, style.Transparent, t.Color.SurfaceHover, t.Color.SurfacePressed, false).Children(func() {
							design.Icon(remixicon.X).Style(
								style.Width(11), style.Height(11), style.TextColor(t.Color.FgTertiary),
								style.GroupHover(style.TextColor(t.Color.FgPrimary)),
								style.GroupPressed(style.TextColor(t.Color.FgPrimary)),
							)
						})
						design.TooltipVisual(rmBtn, tr("models.roots.remove"))
						rmBtn.OnClick(func() {
							s.removeExtraModelsRoot(dir)
							s.notify()
						})
					})
				}
			})
		})
		suggestions := s.suggestedModelDirs()
		collapseReveal("model-suggested-dirs-row", len(suggestions) > 0, 0, func() {
			ui.Row().Key("model-suggested-dirs-chips").Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), sizeHeightTransition()).Children(func() {
				secondaryCaption(tr("models.roots.suggested"))
				for _, dir := range suggestions {
					btn := sizedButton(design.ButtonOutline, design.SizeSM, "+ "+dir.Label).
						Label(trf("models.roots.add_suggested_label", "label", dir.Label)).
						Description(dir.Path).Disabled(s.busy)
					design.Tooltip(btn, dir.Path)
					btn.OnClick(func() {
						s.addExtraModelsRoot(dir.Path)
						s.notify()
					})
				}
			})
		})
	})
}
