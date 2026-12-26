package pages

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

var detectExternalAppsFn = core.DetectExternalApps

type (
	discoveredLocalEnginesState struct {
		started, detecting, loaded bool
		candidates                 []inferyard.DetectedEngine
		err                        *core.ApiError
	}
	externalAppsCacheState struct {
		key     string
		loading bool
		apps    []core.ExternalAppStatus
	}
)

func (s *viewState) triggerAutoDetectLocalEngines(st *discoveredLocalEnginesState, force bool) {
	if s.service == nil || st.detecting || (!force && st.started) {
		return
	}
	st.started, st.detecting, st.err = true, true, nil
	ctx := cmp.Or[context.Context](s.ctx, context.Background())
	run := func() {
		res, err := s.service.DetectLocalEngines(ctx)
		if ctx.Err() != nil {
			return
		}
		apply := func() {
			st.detecting, st.loaded, st.err = false, true, err
			if err == nil {
				st.candidates = res.Candidates
			}
		}
		if s.isHeadlessView() {
			apply()
		} else {
			s.runOnUI(apply)
		}
	}
	if s.isHeadlessView() {
		run()
	} else {
		go run()
	}
}

func (s *viewState) linkDetectedLocalEngine(cand inferyard.DetectedEngine) {
	if s.service == nil || s.busy {
		return
	}
	req := core.InitLocalEngineRequest{
		Family:           cand.Family,
		Executable:       strings.TrimSpace(cand.Executable),
		WorkingDirectory: strings.TrimSpace(cand.WorkingDirectory),
		RuntimeRoots:     slices.Clone(cand.RuntimeRoots),
	}
	if inferyard.SupportsDataDir(cand.Family) && cand.DataDir != nil {
		req.DataDir = strings.TrimSpace(*cand.DataDir)
	}
	s.workAs("install-init", func() (string, *core.ApiError) {
		_, err := s.service.InitAndRegisterLocalEngine(cmp.Or[context.Context](s.ctx, context.Background()), req)
		return l10n.TR("engine.wizard.toast.registered"), err
	})
}

func (s *viewState) renderDiscoveredLocalEnginesSection(reg core.Registry) {
	st := pageStateOr("engines-auto-detect-state", func() discoveredLocalEnginesState { return discoveredLocalEnginesState{} })
	if !st.started && (!s.isHeadlessView() || externalAssetsStubbed) {
		s.triggerAutoDetectLocalEngines(st, false)
	}
	unregistered := core.FilterUnregisteredLocalEngines(st.candidates, reg.Engines)
	if len(unregistered) == 0 {
		return
	}
	t := design.TokensOf()
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	keyCol("engines-discovered-local-section", g.Tight, func() {
		tipRow(g.Tight, func() {
			heading(tr("engines.discovered.heading"), 2)
			mutedNum(strconv.Itoa(len(unregistered)))
			ui.Box().Style(sy.Grow(1))
			refreshIconButton(tr("engines.discovered.refresh"), st.detecting).Disabled(st.detecting || s.busy).OnClick(s.withNotify(func() {
				s.triggerAutoDetectLocalEngines(st, true)
			}))
		}, wFill, sy.Wrap(true))
		design.ApplyMaterial(ui.Column().Key("engines-discovered-local-card").Style(fillMin0, sy.Padding(in.ControlY, 0), sy.Gap(0)), design.MaterialCard).Children(func() {
			for idx, cand := range unregistered {
				cand := cand
				emitIf(idx > 0, func() { cardDivider() })
				title := engineFamilyTitle(cand.Family, cand.Family)
				linkLabel := trf("engines.discovered.link_label", "label", title+" · "+cand.Executable)
				rowOf(g.Group, func() {
					engineIconBox(cand.Family, engineRowIconSize, t.Radius.Control)
					vGrow(g.Atomic, func() {
						mdlTxt(title, ty.Body, 600, c.FgPrimary, mdlOneLn).TruncateMiddle()
						mdlIfTip(captionNum(compactDisplayPath(cand.Executable, 2)).Style(mdlOneLine).TruncateMiddle(), cand.Executable, ty.Caption)
					}).Style(mdlMin0)
					sizedIconLabelButton(mdlBO, mdlSM, buttonIconLeading, remixicon.Link, tr("engines.discovered.link")).
						Style(noShrink).
						Label(linkLabel).
						Disabled(s.busy).
						OnClick(s.withNotify(func() { s.linkDetectedLocalEngine(cand) }))
				}, fillMin0, sy.Align(sy.Center), sy.Padding(in.NestedX, t.Card.PaddingX)).Key("discovered-local-engine-" + cand.Family + "-" + cand.Executable)
			}
		})
	})
}

func externalAppsCacheKey(roots []string, discovered *inferyard.ServiceDiscovery) string {
	var b strings.Builder
	b.WriteString(strings.Join(roots, "\x00"))
	if discovered != nil {
		b.WriteString("|")
		for _, svc := range discovered.Services {
			b.WriteString(svc.ProcessName)
			for _, ep := range svc.Endpoints {
				b.WriteString("|")
				b.WriteString(ep.URL)
				b.WriteString(":")
				b.WriteString(strconv.Itoa(len(ep.Models)))
			}
		}
	}
	return b.String()
}

func (s *viewState) externalAppsForView(reg core.Registry) []core.ExternalAppStatus {
	if s.service == nil {
		return nil
	}
	if s.isHeadlessView() && !externalAssetsStubbed {
		return nil
	}
	st := pageStateOr("engines-external-apps-cache", func() externalAppsCacheState { return externalAppsCacheState{} })
	key := externalAppsCacheKey(reg.ModelRoots, &s.discovery)
	if st.key == key {
		return st.apps
	}
	st.key = key
	roots := slices.Clone(reg.ModelRoots)
	discCopy := s.discovery
	disc := &discCopy
	ctx := cmp.Or[context.Context](s.ctx, context.Background())
	if s.isHeadlessView() {
		st.apps = detectExternalAppsFn(ctx, roots, disc)
		st.loading = false
		return st.apps
	}
	st.loading = true
	expectedKey := key
	go func() {
		apps := detectExternalAppsFn(ctx, roots, disc)
		if ctx.Err() != nil {
			return
		}
		s.runOnUI(func() {
			if st.key == expectedKey {
				st.apps, st.loading = apps, false
			}
		})
	}()
	return st.apps
}

func (s *viewState) renderExternalAppsSection(reg core.Registry) {
	apps := s.externalAppsForView(reg)
	if len(apps) == 0 {
		return
	}
	t := design.TokensOf()
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	keyCol("engines-external-apps-section", g.Tight, func() {
		tipRow(g.Tight, func() {
			heading(tr("engines.external_apps.heading"), 2)
			mutedNum(strconv.Itoa(len(apps)))
		}, wFill, sy.Wrap(true))
		design.ApplyMaterial(ui.Column().Key("engines-external-apps-card").Style(fillMin0, sy.Padding(in.ControlY, 0), sy.Gap(0)), design.MaterialCard).Children(func() {
			for idx, app := range apps {
				app := app
				emitIf(idx > 0, func() { cardDivider() })
				var metaParts []string
				if app.Running && app.Endpoint != "" {
					metaParts = append(metaParts, loopbackEndpoint(app.Endpoint))
				}
				if app.Running && len(app.RunningModels) > 0 {
					metaParts = append(metaParts, trf("engines.external_apps.models_count", "count", len(app.RunningModels)))
				} else if app.ModelDir != "" {
					if app.ModelDirMounted {
						metaParts = append(metaParts, tr("engines.external_apps.mounted"))
					} else {
						metaParts = append(metaParts, compactDisplayPath(app.ModelDir, 2))
					}
				}
				meta := strings.Join(metaParts, " · ")
				rowOf(g.Group, func() {
					engineIconBox(app.ID+" "+app.Name, engineRowIconSize, t.Radius.Control)
					vGrow(g.Atomic, func() {
						hWrapCenter(g.Tight, func() {
							mdlTxt(app.Name, ty.Body, 600, c.FgPrimary, mdlOneLn)
							if app.Running {
								smBadge(tr("engines.external_apps.running"), design.StateSuccess, badgeDot)
							} else {
								smBadge(tr("engines.external_apps.installed"), design.StateNeutral, badgeSoft)
							}
						})
						emitIf(meta != "", func() {
							mdlIfTip(captionNum(meta).Style(mdlOneLine).TruncateMiddle(), cmp.Or(app.ModelDir, app.Endpoint, meta), ty.Caption)
						})
					}).Style(mdlMin0)
					hWrapCenter(g.Atomic, func() {
						emitIf(app.Running, func() {
							sizedIconLabelButton(mdlBO, mdlSM, buttonIconLeading, remixicon.Server, tr("engines.external_apps.view_service")).
								Label(tr("engines.external_apps.view_service") + " · " + app.Name).
								OnClick(s.withNotify(func() { s.navigateTo("services", "") }))
						})
						if app.ModelDir != "" && !app.ModelDirMounted {
							mountText := tr("engines.external_apps.mount_dir")
							if app.ModelDirCount > 0 {
								mountText = trf("engines.external_apps.mount_dir_count", "count", app.ModelDirCount)
							}
							sizedIconLabelButton(mdlBO, mdlSM, buttonIconLeading, remixicon.FolderPlus, mountText).
								Label(mountText + " · " + app.Name).
								Disabled(s.busy).
								OnClick(s.withNotify(func() { s.addExtraModelsRoot(app.ModelDir) }))
						} else if app.ModelDir != "" && app.ModelDirMounted {
							sizedIconLabelButton(mdlBO, mdlSM, buttonIconLeading, remixicon.Layers, tr("engines.external_apps.view_models")).
								Label(tr("engines.external_apps.view_models") + " · " + app.Name).
								OnClick(s.withNotify(func() {
									s.browseInstalledModels("all", "")
									s.modelLibrary.installedSourceFilter = app.ID
								}))
						}
					}).Style(noShrink)
				}, wFill, sy.Align(sy.Center), sy.Padding(in.NestedX, t.Card.PaddingX)).Key("external-app-row-" + app.ID)
			}
		})
	})
}
