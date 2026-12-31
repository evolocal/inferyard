package pages

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"inferyard/studio/internal/core"
)

func (s *viewState) activeDeviceMemoryCapturedAt(forceHost bool) *string {
	hw := s.localHardwareMemoryBudget(forceHost)
	dev := s.activeDevice()
	return pick(hw.UsingHostPool && dev.HostMemoryCapturedAt != nil, dev.HostMemoryCapturedAt, dev.CapturedAt)
}

func (s *viewState) activeManagedServicesWithMemory() []core.EngineState {
	raw := s.activeManagedServices()
	if len(raw) == 0 {
		return nil
	}
	out := make([]core.EngineState, len(raw))
	for i, st := range raw {
		if st.EstimatedMemoryGB <= 0 && (st.RuntimeMemoryGB == nil || *st.RuntimeMemoryGB <= 0) {
			if m, ok := s.findModelAsset(cmp.Or(strings.TrimSpace(st.ModelName), displayName(st.Model))); ok {
				if _, _, est, okEst := core.EstimateModelAssetMemory(m, cmp.Or(st.Family, "llama-cpp"), defaultServiceContextSize(st.ContextSize), 1.0); okEst && est > 0 {
					st.EstimatedMemoryGB = est
				}
			}
		}
		out[i] = st
	}
	return out
}

func (s *viewState) assessDualLayerMemoryFor(
	m core.ModelAsset,
	engineName string,
	contextSize int64,
	gpuLayers *int,
	extraArgs []string,
	excludeServiceID string,
) core.DualLayerMemoryAssessment {
	dev := s.activeDevice()
	fam := s.serviceParamsEngineFamily(engineName)
	svcs := s.activeManagedServicesWithMemory()
	capturedAt := s.activeDeviceMemoryCapturedAt(gpuLayers != nil && *gpuLayers == 0)
	assess := core.AssessDualLayerMemory(dev.Snapshot, capturedAt, svcs, m, fam, defaultServiceContextSize(contextSize), gpuLayers, extraArgs, excludeServiceID)
	if !assess.Live.Known && !s.remoteView() && s.memorySummary.Known {
		kvFactor := core.ExtraArgsKVFactor(fam, extraArgs)
		b, wGB, kvGB := s.modelMemoryBudget(m.EffectiveMemoryBytes(), m.Name, engineName, defaultServiceContextSize(contextSize), gpuLayers, kvFactor)
		if b.Known {
			capGB := b.AvailableGB
			if capGB <= 0 {
				capGB = b.TotalGB
			}
			hwStatus, hwFits := core.HardwareFitFits, true
			switch {
			case capGB > 0 && b.EstimatedGB > capGB+1e-6:
				hwStatus, hwFits = core.HardwareFitExceeds, false
			case capGB > 0 && b.EstimatedGB/capGB >= 0.85:
				hwStatus = core.HardwareFitTight
			case capGB > 0 && capGB >= b.EstimatedGB*1.35:
				hwStatus = core.HardwareFitOptimal
			}
			var ids []string
			for _, st := range svcs {
				if (st.State != "running" && st.State != "starting") || st.LeaseProtected {
					continue
				}
				id := cmp.Or(st.ServiceID, core.ServiceIDFor(st.ModelName, st.EngineName))
				if id != "" && id != excludeServiceID {
					ids = append(ids, id)
				}
			}
			reclaimGB := roundUIMemoryGB(max(0.0, b.AvailableGB-b.RemainingGB))
			if len(ids) == 0 {
				reclaimGB = 0
			}
			liveStatus := core.LiveLaunchExceedsLiveFree
			runNow, runAfter := false, false
			switch {
			case !hwFits:
				liveStatus = core.LiveLaunchExceedsHardwareBudget
			case b.EstimatedGB <= b.RemainingGB+1e-6:
				liveStatus, runNow, runAfter = core.LiveLaunchRunnableNow, true, true
			case b.EstimatedGB <= b.AvailableGB+1e-6 && len(ids) > 0 && reclaimGB > 0:
				liveStatus, runAfter = core.LiveLaunchRunnableAfterStop, true
			}
			assess = core.DualLayerMemoryAssessment{
				Hardware: core.HardwareFit{
					Status:      hwStatus,
					Known:       true,
					Fits:        hwFits,
					TotalGB:     b.TotalGB,
					CapGB:       capGB,
					EstimatedGB: b.EstimatedGB,
					WeightsGB:   wGB,
					KVGB:        kvGB,
					HeadroomGB:  roundUIMemoryGB(max(0.0, capGB-b.EstimatedGB)),
				},
				Live: core.LiveLaunchability{
					Status:                liveStatus,
					Known:                 true,
					RunnableNow:           runNow,
					RunnableAfterStop:     runAfter,
					EstimatedGB:           b.EstimatedGB,
					LiveFreeGB:            b.RemainingGB,
					AvailableAfterStopGB:  b.AvailableGB,
					ManagedUsedGB:         b.UsedGB,
					ReclaimableGB:         reclaimGB,
					ShortfallNowGB:        roundUIMemoryGB(max(0.0, b.EstimatedGB-b.RemainingGB)),
					ShortfallAfterStopGB:  roundUIMemoryGB(max(0.0, b.EstimatedGB-b.AvailableGB)),
					ReclaimableServiceIDs: ids,
				},
				Budget: b,
			}
		}
	}
	return assess
}

func (s *viewState) overviewMemoryAssessment() core.DualLayerMemoryAssessment {
	dev := s.activeDevice()
	svcs := s.activeManagedServicesWithMemory()
	assess := core.AssessDualLayerMemory(dev.Snapshot, s.activeDeviceMemoryCapturedAt(false), svcs, core.ModelAsset{}, "", 8192, nil, nil, "")
	if assess.Hardware.TotalGB <= 0 && !s.remoteView() && s.memorySummary.Known {
		sum := s.currentMemorySummary()
		assess.Hardware.TotalGB = sum.TotalGB
		assess.Hardware.CapGB = sum.AvailableGB
		assess.Budget = sum
		assess.Live.ManagedUsedGB = sum.UsedGB
		assess.Live.LiveFreeGB = sum.RemainingGB
		assess.Live.AvailableAfterStopGB = sum.AvailableGB
	}
	return assess
}

func (s *viewState) defaultModelSelectOptions(preferredModel, preferredEngine string, ctxSize int64) core.DefaultModelSelectOptions {
	dev := s.activeDevice()
	return core.DefaultModelSelectOptions{
		PreferredModel:  strings.TrimSpace(preferredModel),
		PreferredEngine: strings.TrimSpace(preferredEngine),
		ContextSize:     ctxSize,
		Snapshot:        dev.Snapshot,
		CapturedAt:      s.activeDeviceMemoryCapturedAt(false),
		ActiveServices:  s.activeManagedServicesWithMemory(),
		Compatible: func(m core.ModelAsset, e core.EngineAsset) bool {
			return s.compatibleStandaloneEngine(m, e)
		},
	}
}

func (s *viewState) readyStandaloneEnginesOrdered() []core.EngineAsset {
	var ready []core.EngineAsset
	for _, raw := range orderEnginesWithinTracks(s.activeRegistry().Engines) {
		e := s.engineAssetForCompat(raw)
		if e.Name != "" && s.isStandaloneEngineUsable(e) {
			ready = append(ready, e)
		}
	}
	return ready
}

func (s *viewState) selectDefaultRunnableModel(preferredModel, preferredEngine string, ctxSize int64) core.DefaultModelSelection {
	reg := s.activeRegistry()
	engines := s.readyStandaloneEnginesOrdered()
	if len(engines) == 0 || len(reg.Models) == 0 {
		return core.DefaultModelSelection{}
	}
	return core.SelectDefaultRunnableModel(reg.Models, engines, s.defaultModelSelectOptions(preferredModel, preferredEngine, ctxSize))
}

func (s *viewState) selectDefaultRunnableModelForEngine(eng core.EngineAsset, preferredModel string, ctxSize int64) core.DefaultModelSelection {
	reg := s.activeRegistry()
	if eng.Name == "" || len(reg.Models) == 0 {
		return core.DefaultModelSelection{}
	}
	return core.SelectDefaultModelForEngine(reg.Models, s.engineAssetForCompat(eng), s.defaultModelSelectOptions(preferredModel, eng.Name, ctxSize))
}

func (s *viewState) findLighterRunnableModel(excludeModel, preferredEngine string, ctxSize int64) core.DefaultModelSelection {
	reg := s.activeRegistry()
	engines := s.readyStandaloneEnginesOrdered()
	if len(engines) == 0 || len(reg.Models) == 0 {
		return core.DefaultModelSelection{}
	}
	excl := strings.TrimSpace(excludeModel)
	cands := make([]core.ModelAsset, 0, len(reg.Models))
	for _, m := range reg.Models {
		if m.Available && m.Name != excl {
			cands = append(cands, m)
		}
	}
	if len(cands) == 0 {
		return core.DefaultModelSelection{}
	}
	sel := core.SelectDefaultRunnableModel(cands, engines, s.defaultModelSelectOptions("", preferredEngine, ctxSize))
	if !sel.Found || !sel.Assessment.Live.RunnableNow {
		return core.DefaultModelSelection{}
	}
	return sel
}

func nextLowerContextStep(cur int64) int64 {
	switch {
	case cur > 4096:
		return 4096
	case cur > 2048:
		return 2048
	case cur > 1024:
		return 1024
	default:
		return 0
	}
}

func (s *viewState) reclaimRunningServicesForLaunch(ids []string) {
	cleanIDs := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, raw := range ids {
		if id := strings.TrimSpace(raw); id != "" && !seen[id] {
			seen[id] = true
			cleanIDs = append(cleanIDs, id)
		}
	}
	if len(cleanIDs) == 0 {
		return
	}
	if s.remoteView() {
		nid, fn := s.activeNodeID(), ndFn3E(s, s.nodes.stopTargetServiceFn, (*core.Service).StopTargetService)
		if nid != "" && fn != nil {
			s.workAsForNode("reclaim-launch-services", nid, func() (string, *core.ApiError) {
				stopCtx, cancel := context.WithTimeout(s.nodeContext(), 30*time.Second)
				defer cancel()
				var firstErr *core.ApiError
				for _, sid := range cleanIDs {
					if _, err := fn(stopCtx, nid, sid); err != nil && firstErr == nil {
						firstErr = err
					}
				}
				s.applyNodeSnapUI(false, func() { s.refreshDrawerMemorySnapshot() })
				return pick(firstErr != nil, "", dlTR("models.serve.toast.stopping")), firstErr
			})
		}
		return
	}
	if s.service != nil {
		s.workAsWithRefresh("reclaim-launch-services", refreshCore, func() (string, *core.ApiError) {
			pCtx := pick(s.ctx != nil, s.ctx, context.Background())
			stopCtx, cancel := context.WithTimeout(pCtx, 30*time.Second)
			defer cancel()
			var firstErr *core.ApiError
			for _, sid := range cleanIDs {
				if err := s.service.ReclaimManagedServiceAndWait(stopCtx, sid); err != nil && firstErr == nil {
					firstErr = err
				}
			}
			s.runOnUI(func() {
				s.managedServices, s.engineState = s.service.ManagedServices(), s.service.Engine()
				s.refreshDrawerMemorySnapshot()
			})
			return pick(firstErr != nil, "", dlTR("models.serve.toast.stopping")), firstErr
		})
		return
	}
	s.managedServices = slices.DeleteFunc(s.managedServices, func(st core.EngineState) bool {
		if st.LeaseProtected {
			return false
		}
		id := cmp.Or(st.ServiceID, core.ServiceIDFor(st.ModelName, st.EngineName))
		return seen[st.ServiceID] || seen[id]
	})
	if curID := cmp.Or(s.engineState.ServiceID, core.ServiceIDFor(s.engineState.ModelName, s.engineState.EngineName)); seen[s.engineState.ServiceID] || seen[curID] {
		s.engineState = core.EngineState{}
	}
	s.notify()
}
