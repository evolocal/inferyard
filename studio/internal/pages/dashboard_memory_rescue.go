package pages

import (
	"cmp"
	"strconv"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/engine"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (w *viewState) syncBenchmarkMemoryOverrideKey(ctxSize int64) {
	key := w.activeNodeID() + "\x00" + w.model + "\x00" + w.engine + "\x00" + strconv.FormatInt(ctxSize, 10)
	if w.benchForceMemoryKey != key {
		w.benchForceMemoryKey = key
		w.benchForceMemoryOverride = false
	}
}

func (w *viewState) activeStandaloneServicesWithMemory() []core.EngineState {
	raw := w.activeStandaloneServices()
	if len(raw) == 0 {
		return nil
	}
	out := make([]core.EngineState, len(raw))
	for i, st := range raw {
		if st.EstimatedMemoryGB <= 0 && (st.RuntimeMemoryGB == nil || *st.RuntimeMemoryGB <= 0) {
			if m, ok := w.findModelAsset(cmp.Or(trim(st.ModelName), displayName(st.Model))); ok {
				if _, _, est, okEst := core.EstimateModelAssetMemory(m, cmp.Or(st.Family, "llama-cpp"), defaultServiceContextSize(st.ContextSize), 1.0); okEst && est > 0 {
					st.EstimatedMemoryGB = est
				}
			}
		}
		out[i] = st
	}
	return out
}

func (w *viewState) benchmarkReusesRunningService(checked []string) bool {
	if w.pendingExclusivityMatchesTarget() && w.pendingExclusivityMode == "isolated" {
		return false
	}
	if !w.remoteView() {
		_, ok := w.reusableStandaloneService(w.model, w.engine)
		return ok
	}
	ex, ok := w.findRunningServiceByModelEngine(w.model, w.engine)
	if !ok || ex.State != "running" {
		return false
	}
	eng, hasE := w.findEngineAsset(w.engine)
	m, hasM := w.findModelAsset(w.model)
	fam := cmp.Or(ex.Family, eng.Family, pick(hasE && eng.Kind != "local_installation", "llama-cpp", ""))
	caps, _ := engine.CapabilitiesOf(fam)
	minCtx := engineMinReusableContext(fam)
	cSz := pick(caps.RequiresRuntimeConfig && ex.ContextSize <= 0, minCtx, ex.ContextSize)
	return cSz <= 0 || cSz >= w.benchmarkDefaultContextForBundles(checked, m, hasM, minCtx)
}

func (w *viewState) assessBenchmarkCandidateMemory(checked []string) (core.DualLayerMemoryAssessment, int64, bool) {
	selM, ok := w.findModelAsset(w.model)
	if !ok || trim(w.engine) == "" {
		w.syncBenchmarkMemoryOverrideKey(0)
		return core.DualLayerMemoryAssessment{}, 0, false
	}
	ctxSz := w.benchmarkDefaultContextForBundles(checked, selM, true, defaultBenchmarkContextSize)
	w.syncBenchmarkMemoryOverrideKey(ctxSz)
	fam := w.serviceParamsEngineFamily(w.engine)
	dev := w.activeDevice()
	capturedAt := w.activeDeviceMemoryCapturedAt(false)
	excludeID := ""
	isolated := w.pendingExclusivityMatchesTarget() && w.pendingExclusivityMode == "isolated"
	if !isolated {
		if ex, okEx := w.findRunningServiceByModelEngine(selM.Name, w.engine); okEx && ex.State == "running" {
			excludeID = cmp.Or(ex.ServiceID, core.ServiceIDFor(selM.Name, w.engine))
		}
	}
	assess := core.AssessDualLayerMemory(dev.Snapshot, capturedAt, w.activeStandaloneServicesWithMemory(), selM, fam, ctxSz, nil, nil, excludeID)
	if !assess.Live.Known && !assess.Budget.Known && w.service != nil {
		if a2, _ := w.service.CheckCandidateMemoryBudget(w.activeNodeID(), selM.Name, w.engine, int(ctxSz), false); a2.Live.Known || a2.Budget.Known {
			assess = a2
		}
	}
	return assess, ctxSz, true
}

func benchmarkMemoryExceedsBudget(assess core.DualLayerMemoryAssessment) bool {
	if assess.Live.Known {
		switch assess.Live.Status {
		case core.LiveLaunchExceedsHardwareBudget, core.LiveLaunchExceedsLiveFree, core.LiveLaunchRunnableAfterStop:
			return true
		default:
			return false
		}
	}
	return assess.Budget.Known && !assess.Budget.Enough
}

func (w *viewState) benchmarkMemoryBlocked(checked []string) bool {
	if w.benchmarkReusesRunningService(checked) {
		return false
	}
	assess, _, ok := w.assessBenchmarkCandidateMemory(checked)
	return ok && benchmarkMemoryExceedsBudget(assess) && !w.benchForceMemoryOverride
}

func (w *viewState) findLighterBenchmarkModel(excludeModel, preferredEngine string, ctxSize int64) core.DefaultModelSelection {
	reg := w.activeRegistry()
	if len(reg.Models) == 0 || len(reg.Engines) == 0 {
		return core.DefaultModelSelection{}
	}
	usableEngines := make([]core.EngineAsset, 0, len(reg.Engines))
	for _, raw := range orderEnginesWithinTracks(reg.Engines) {
		e := w.engineAssetForCompat(raw)
		if e.Name != "" && w.isBenchmarkEngineUsable(e.Name) {
			usableEngines = append(usableEngines, e)
		}
	}
	if len(usableEngines) == 0 {
		return core.DefaultModelSelection{}
	}
	excl := trim(excludeModel)
	cands := make([]core.ModelAsset, 0, len(reg.Models))
	for _, m := range reg.Models {
		if m.Available && m.Name != excl {
			cands = append(cands, m)
		}
	}
	if len(cands) == 0 {
		return core.DefaultModelSelection{}
	}
	dev := w.activeDevice()
	opts := core.DefaultModelSelectOptions{
		PreferredEngine: trim(preferredEngine),
		ContextSize:     ctxSize,
		Snapshot:        dev.Snapshot,
		CapturedAt:      w.activeDeviceMemoryCapturedAt(false),
		ActiveServices:  w.activeStandaloneServicesWithMemory(),
		Compatible: func(m core.ModelAsset, e core.EngineAsset) bool {
			return w.compatibleBenchmarkEngineForView(m, e)
		},
	}
	sel := core.SelectDefaultRunnableModel(cands, usableEngines, opts)
	if !sel.Found || !sel.Assessment.Live.RunnableNow {
		return core.DefaultModelSelection{}
	}
	return sel
}

func (w *viewState) renderBenchmarkMemoryRescueBar(checked []string, assess core.DualLayerMemoryAssessment, ctxSz int64) {
	if w.benchmarkReusesRunningService(checked) || !benchmarkMemoryExceedsBudget(assess) {
		return
	}
	t := design.TokensOf()
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	isDanger := assess.Live.Status == core.LiveLaunchExceedsHardwareBudget
	sc := design.StateScale(pick(isDanger && !w.benchForceMemoryOverride, design.StateDanger, design.StateWarning))
	detail := liveLaunchDetailText(assess)
	reclaimIDs := assess.Live.ReclaimableServiceIDs
	lighter := w.findLighterBenchmarkModel(w.model, w.engine, ctxSz)

	box := ui.Column().Key("dashboard-memory-rescue-bar").Style(
		fillMin0, sy.Gap(g.Tight), sy.Padding(in.NestedY, in.NestedX), sy.Radius(t.Radius.Control),
	)
	hcBorderOr(box, t.Radius.Control, sc.Solid, sc.SubtleBg, sc.Border)
	box.Children(func() {
		hCenter(g.Atomic, func() {
			svgGlyph(remixicon.TriangleAlert, 14, semanticAccentColor(sc))
			txtOf(tr("dashboard.memory_rescue.title"), ty.Caption, sc.Fg, sy.FontWeight(600), growMin0)
		}).Style(fillMin0)
		emitIf(detail != "", func() {
			capTxt(detail, c.FgSecondary, sy.FontFeatures("tnum"), sy.Pretty(true))
		})
		hWrapCenter(g.Atomic, func() {
			emitIf(len(reclaimIDs) > 0 && assess.Live.ReclaimableGB > 0, func() {
				sizedIconLabelButton(design.ButtonSecondary, design.SizeSM, buttonIconLeading, remixicon.Square, trf("dashboard.memory_rescue.stop_services", "gb", formatMemoryGiB(assess.Live.ReclaimableGB))).
					Key("dashboard-rescue-stop-services").
					Disabled(w.busy || w.stoppingForHandoff).
					OnClick(w.act(func() { w.reclaimRunningServicesForLaunch(reclaimIDs) }))
			})
			emitIf(lighter.Found, func() {
				btn := sizedIconLabelButton(design.ButtonSecondary, design.SizeSM, buttonIconLeading, remixicon.Layers, tr("dashboard.memory_rescue.switch_lighter")).
					Key("dashboard-rescue-switch-lighter").
					OnClick(w.act(func() {
						w.model = lighter.Model.Name
						w.engine = lighter.Engine.Name
						w.benchForceMemoryOverride = false
					}))
				design.Tooltip(btn, trf("dashboard.memory_rescue.switch_lighter_tip", "model", lighter.Model.Name))
			})
			emitIf(!lighter.Found, func() {
				sizedIconLabelButton(design.ButtonSecondary, design.SizeSM, buttonIconLeading, remixicon.Layers, tr("dashboard.memory_rescue.browse_smaller")).
					Key("dashboard-rescue-browse-smaller").
					OnClick(w.act(func() {
						w.markModelsTabManual(modelsTabRecommended)
						w.navigateTo("models", "")
					}))
			})
		}).Style(fillMin0)
		cbSig := bindSignal(&w.benchForceMemoryOverride, true)
		design.Checkbox(cbSig, tr("dashboard.memory_rescue.force_override"))
	})
}
