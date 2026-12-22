package pages

import (
	"cmp"
	"context"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

const (
	installedSourceAll         = "all"
	installedSourceExternalAll = "external_all"
)

var (
	suggestModelDirsWithCountsFn = core.SuggestLocalModelDirsWithCounts
	externalAssetsStubbed        bool
)

type suggestedDirsCacheState struct {
	key     string
	loading bool
	dirs    []core.SuggestedModelDir
}

func (st *modelLibraryUIState) normalizeInstalledSourceFilter() string {
	if st == nil {
		return installedSourceAll
	}
	st.installedSourceFilter = cmp.Or(mdlTrim(st.installedSourceFilter), installedSourceAll)
	return st.installedSourceFilter
}

func modelSourceKind(m core.ModelAsset) string {
	return cmp.Or(strings.TrimSpace(m.SourceKind), core.ModelSourceManaged)
}

func modelIsExternalSource(m core.ModelAsset) bool {
	return modelSourceKind(m) != core.ModelSourceManaged
}

func modelSourceDisplayLabel(m core.ModelAsset) string {
	switch modelSourceKind(m) {
	case core.ModelSourceManaged:
		return tr("models.source.managed")
	case core.ModelSourceOllama:
		return "Ollama"
	case core.ModelSourceHuggingFace:
		return "Hugging Face"
	case core.ModelSourceLMStudio:
		return "LM Studio"
	case core.ModelSourceModelScope:
		return "ModelScope"
	case core.ModelSourceOMLX:
		return "oMLX"
	default:
		return cmp.Or(strings.TrimSpace(m.SourceLabel), tr("models.source.external_other"))
	}
}

func installedModelMatchesSource(m core.ModelAsset, filter string) bool {
	switch cmp.Or(strings.TrimSpace(filter), installedSourceAll) {
	case installedSourceAll:
		return true
	case installedSourceExternalAll:
		return modelIsExternalSource(m)
	case core.ModelSourceManaged:
		return !modelIsExternalSource(m)
	default:
		return modelSourceKind(m) == filter
	}
}

func sourceFilterOptionLabel(kind string) string {
	switch kind {
	case installedSourceAll:
		return tr("models.source.all")
	case core.ModelSourceManaged:
		return tr("models.source.managed")
	case installedSourceExternalAll:
		return tr("models.source.external_all")
	case core.ModelSourceOllama:
		return "Ollama"
	case core.ModelSourceHuggingFace:
		return "Hugging Face"
	case core.ModelSourceLMStudio:
		return "LM Studio"
	case core.ModelSourceModelScope:
		return "ModelScope"
	case core.ModelSourceOMLX:
		return "oMLX"
	default:
		return tr("models.source.external_other")
	}
}

func (s *viewState) hasExternalInstalledModels(models []core.ModelAsset) bool {
	return slices.ContainsFunc(models, modelIsExternalSource)
}

func (s *viewState) renderInstalledSourceSelect(models []core.ModelAsset) {
	act := s.modelLibrary.normalizeInstalledSourceFilter()
	if act == installedSourceAll && !s.hasExternalInstalledModels(models) {
		return
	}
	t := design.TokensOf()
	c := t.Color
	present := map[string]bool{}
	for _, m := range models {
		present[modelSourceKind(m)] = true
	}
	order := []string{
		installedSourceAll,
		core.ModelSourceManaged,
		installedSourceExternalAll,
		core.ModelSourceOllama,
		core.ModelSourceHuggingFace,
		core.ModelSourceLMStudio,
		core.ModelSourceModelScope,
		core.ModelSourceOMLX,
		core.ModelSourceExternal,
	}
	opts := make([]richSelectOption[string], 0, len(order))
	maxW := float32(0)
	for _, kind := range order {
		keep := kind == installedSourceAll || kind == act ||
			(kind == installedSourceExternalAll && s.hasExternalInstalledModels(models)) ||
			present[kind]
		if !keep {
			continue
		}
		lbl := sourceFilterOptionLabel(kind)
		maxW = max(maxW, cachedMeasureTextWidth(lbl, t.Type.Body, 0, false))
		icon := remixicon.Folder
		switch kind {
		case installedSourceAll:
			icon = remixicon.Layers
		case core.ModelSourceManaged:
			icon = remixicon.HardDrive
		}
		kIcon := icon
		opts = append(opts, richSelectOption[string]{
			Value:   kind,
			Label:   lbl,
			Leading: func() { mdlIcon(kIcon, 14, c.FgSecondary) },
		})
	}
	w := min(float32(176), max(float32(124), float32(math.Ceil(float64(maxW)))+58+t.Space.Rel.Tight))
	ml := &s.modelLibrary
	spec := studioSelectSpec[string]{
		Key:       "installed-source-select",
		Name:      tr("models.source.label"),
		Selected:  &ml.installedSourceFilter,
		Options:   opts,
		MinPopupW: 152,
		Rich:      true,
	}
	boxOf(mdlDo(func() {
		bindSignal(&ml.installedSourceFilter, true, func(string) { ml.installedPage = 0 })
	}, func() {
		renderStudioSelect(spec)
	}), sy.Width(w), mdlFullW, mdlNoShr).Key("installed-source-select-wrap")
}

func (s *viewState) renderInstalledModelSourceFooter(isRem bool, m core.ModelAsset) {
	t := design.TokensOf()
	g, c, ty := t.Space.Rel, t.Color, t.Type
	if isRem || strings.TrimSpace(m.SourceKind) == "" {
		d := path.Dir(strings.TrimRight(strings.ReplaceAll(mdlTrim(m.Path), `\`, "/"), "/"))
		b := path.Base(d)
		lbl := pick(d != "" && d != "." && d != "/" && b != "" && b != "." && b != "/", trf("models.card.local_badge_dir", "dir", b), tr("models.card.local_file"))
		var el ui.Element
		row := rowOf(g.Atomic, mdlDo(func() { mdlIcon(remixicon.HardDrive, 13, c.FgTertiary) }, func() { el = secondaryCaption(lbl).Style(mdlOneLine).TruncateMiddle() }), mdlMin0, mdlFullW, sy.MinHeight(t.Control.SM))
		tooltipOnParentIfCut(row, el, lbl, cmp.Or(mdlTrim(m.Path), lbl), ty.Caption)
		return
	}
	lbl := modelSourceDisplayLabel(m)
	ext := modelIsExternalSource(m)
	icon := pick(ext, remixicon.Folder, remixicon.HardDrive)
	var el ui.Element
	row := rowOf(g.Atomic, mdlDo(
		func() { mdlIcon(icon, 13, c.FgTertiary) },
		func() { el = secondaryCaption(lbl).Style(mdlOneLine).TruncateMiddle() },
		mdlFn(ext && !m.Deletable, func() { smBadge(tr("models.source.readonly_badge"), mdlSN, badgeSoft) }),
	), mdlMin0, mdlFullW, sy.MinHeight(t.Control.SM))
	tip := cmp.Or(mdlTrim(m.Path), lbl)
	tooltipOnParentIfCut(row, el, lbl, tip, ty.Caption)
}

func (s *viewState) suggestedDirsForView() []core.SuggestedModelDir {
	if s.service == nil {
		return nil
	}
	st := pageStateOr("models-suggested-dirs-cache", func() suggestedDirsCacheState { return suggestedDirsCacheState{} })
	key := strings.Join(s.registry.ModelRoots, "\x00") + "|" + strconv.Itoa(s.modelLibrary.suggestedDirsGen)
	if st.key == key && len(st.dirs) > 0 {
		return st.dirs
	}
	if st.key != key {
		st.key = key
		if !s.isHeadlessView() || externalAssetsStubbed {
			roots := slices.Clone(s.registry.ModelRoots)
			if s.isHeadlessView() {
				st.dirs = suggestModelDirsWithCountsFn(cmp.Or[context.Context](s.ctx, context.Background()), roots)
				st.loading = false
				return st.dirs
			}
			st.dirs = core.SuggestLocalModelDirs(roots)
			st.loading = true
			ctx := cmp.Or[context.Context](s.ctx, context.Background())
			expectedKey := key
			go func() {
				dirs := suggestModelDirsWithCountsFn(ctx, roots)
				if ctx.Err() != nil {
					return
				}
				s.runOnUI(func() {
					if st.key == expectedKey {
						st.dirs, st.loading = dirs, false
					}
				})
			}()
			return st.dirs
		}
		st.dirs = core.SuggestLocalModelDirs(s.registry.ModelRoots)
	}
	return st.dirs
}

func suggestedDirButtonText(d core.SuggestedModelDir) string {
	if d.CountKnown && d.ModelCount > 0 {
		return "+ " + d.Label + " (" + strconv.Itoa(d.ModelCount) + ")"
	}
	return "+ " + d.Label
}

func (s *viewState) renderInstalledExternalServicesBar() {
	entries := s.externalDiscoveredEntries()
	if len(entries) == 0 {
		return
	}
	t := design.TokensOf()
	g, in, c := t.Space.Rel, t.Space.Inset, t.Color
	parts := make([]string, 0, len(entries))
	seen := map[string]bool{}
	for _, entry := range entries {
		name := displayName(entry.s.ProcessName)
		if name == "" {
			name = entry.e.URL
		}
		key := strings.ToLower(name) + "|" + entry.e.URL
		if seen[key] {
			continue
		}
		seen[key] = true
		parts = append(parts, trf("models.external_services.item", "name", name, "count", len(entry.e.Models)))
	}
	if len(parts) == 0 {
		return
	}
	summary := trf("models.external_services.summary", "summary", strings.Join(parts, " · "))
	rowS := sy.Of(wFill, sy.MinWidth(0), sy.Padding(in.NestedY, in.NestedX), sy.Radius(t.Radius.Inset), sy.Background(c.Sunken), sy.BorderWidth(1), sy.BorderColor(c.BorderSubtle), sy.Wrap(true), sy.Align(sy.Center), sy.Justify(sy.SpaceBetween))
	rowOf(g.Tight, func() {
		hCenter(g.Atomic, func() {
			mdlIcon(remixicon.Server, 14, c.FgSecondary)
			secondaryCaption(summary).Style(mdlMin0)
		}).Style(growMin0)
		inlineButton(design.ButtonGhost, tr("models.external_services.view")+" →").Style(noShrink).OnClick(s.withNotify(func() {
			s.navigateTo("services", "")
		}))
	}, rowS).Key("installed-external-services-bar")
}
