package core

import (
	"bytes"
	"inferyard/studio/internal/inferyard"
	"maps"
	"slices"
)

// Explicit, zero-reflection deep-clone helpers for lightweight report projections,
// remote report metadata, sweep records, context-speed tasks, and exclusivity stores.

func cloneStudioQuality(q inferyard.StudioQuality) inferyard.StudioQuality {
	return inferyard.StudioQuality{
		StudioCounts: cloneStudioCounts(q.StudioCounts),
		Complete:     q.Complete,
		Reason:       cloneValPtr(q.Reason),
	}
}

func cloneStudioCategories(in []inferyard.StudioCategory) []inferyard.StudioCategory {
	if in == nil {
		return nil
	}
	out := make([]inferyard.StudioCategory, len(in))
	for i, c := range in {
		out[i] = inferyard.StudioCategory{ID: c.ID, Label: c.Label, Rate: cloneStudioCounts(c.Rate)}
	}
	return out
}

func cloneReportListRun(r ReportListRun) ReportListRun {
	return ReportListRun{
		RunID:        r.RunID,
		Model:        r.Model,
		Engine:       r.Engine,
		BundleLabel:  r.BundleLabel,
		Backend:      r.Backend,
		ContextSize:  cloneValPtr(r.ContextSize),
		Title:        cloneValPtr(r.Title),
		Quality:      cloneStudioQuality(r.Quality),
		Categories:   cloneStudioCategories(r.Categories),
		DecodeTPS:    cloneValPtr(r.DecodeTPS),
		OutputTPS:    cloneValPtr(r.OutputTPS),
		LatencyP50MS: cloneValPtr(r.LatencyP50MS),
		PeakRSSBytes: cloneValPtr(r.PeakRSSBytes),
	}
}

func cloneReportListRuns(in []ReportListRun) []ReportListRun {
	if in == nil {
		return nil
	}
	out := make([]ReportListRun, len(in))
	for i, r := range in {
		out[i] = cloneReportListRun(r)
	}
	return out
}

// cloneStudioRunLight clones all non-Request, non-SVG fields of a StudioRun.
func cloneStudioRunLight(run inferyard.StudioRun) inferyard.StudioRun {
	return inferyard.StudioRun{
		Source:      run.Source,
		Model:       run.Model,
		Threads:     cloneValPtr(run.Threads),
		ContextSize: cloneValPtr(run.ContextSize),
		Diagnostic:  run.Diagnostic,
		Facets:      run.Facets,
		Profile: inferyard.StudioProfile{
			Title: cloneValPtr(run.Profile.Title),
			Engine: inferyard.StudioEngine{
				BinaryPath: cloneValPtr(run.Profile.Engine.BinaryPath),
				Adapter:    run.Profile.Engine.Adapter,
				Backend:    run.Profile.Engine.Backend,
				Family:     cloneValPtr(run.Profile.Engine.Family),
			},
			Machine: inferyard.StudioMachine{
				CPU:              cloneValPtr(run.Profile.Machine.CPU),
				GPU:              cloneValPtr(run.Profile.Machine.GPU),
				LogicalCPUs:      cloneValPtr(run.Profile.Machine.LogicalCPUs),
				MemoryTotalBytes: cloneValPtr(run.Profile.Machine.MemoryTotalBytes),
			},
		},
		Summary: inferyard.StudioSummary{
			CompletionRate: cloneStudioCounts(run.Summary.CompletionRate),
			StopReason:     run.Summary.StopReason,
		},
		Dashboard: cloneStudioDashboard(run.Dashboard),
	}
}

func cloneStudioReportMeta(m cachedStudioReportMeta) cachedStudioReportMeta {
	out := cachedStudioReportMeta{
		summaryRuns:    cloneReportListRuns(m.summaryRuns),
		runIDs:         slices.Clone(m.runIDs),
		runSourcePaths: slices.Clone(m.runSourcePaths),
	}
	if m.evidenceRuns != nil {
		out.evidenceRuns = make([]inferyard.StudioRun, len(m.evidenceRuns))
		for i, run := range m.evidenceRuns {
			out.evidenceRuns[i] = cloneStudioRunLight(run)
		}
	}
	return out
}

func cloneStringSlicePtr(in *[]string) *[]string {
	if in == nil {
		return nil
	}
	cp := slices.Clone(*in)
	return &cp
}

func cloneRemoteReportImportMeta(m RemoteReportImportMeta) RemoteReportImportMeta {
	out := m
	out.RemoteRunIDs = slices.Clone(m.RemoteRunIDs)
	out.RemoteRunPaths = slices.Clone(m.RemoteRunPaths)
	out.ResumableRunPaths = cloneStringSlicePtr(m.ResumableRunPaths)
	out.RerunnableRunPaths = cloneStringSlicePtr(m.RerunnableRunPaths)
	return out
}

func cloneApiErrorPtr(e *ApiError) *ApiError {
	if e == nil {
		return nil
	}
	cp := *e
	cp.Limitations = slices.Clone(e.Limitations)
	if e.Details != nil {
		cp.Details = clone(e.Details)
	}
	return &cp
}

func cloneStandaloneStartRequest(r StandaloneStartRequest) StandaloneStartRequest {
	out := r
	out.GPULayers = cloneValPtr(r.GPULayers)
	out.Threads = cloneValPtr(r.Threads)
	out.ExtraArgs = slices.Clone(r.ExtraArgs)
	return out
}

func cloneRunParams(p RunParams) RunParams {
	out := p
	out.GPULayers = cloneValPtr(p.GPULayers)
	out.Threads = cloneValPtr(p.Threads)
	out.ExtraArgs = slices.Clone(p.ExtraArgs)
	return out
}

func cloneSweepAxes(axes []SweepAxis) []SweepAxis {
	if axes == nil {
		return nil
	}
	out := make([]SweepAxis, len(axes))
	for i, ax := range axes {
		out[i] = SweepAxis{Field: ax.Field, Values: slices.Clone(ax.Values)}
	}
	return out
}

func cloneReportCompareMetricsPtr(m *ReportCompareMetrics) *ReportCompareMetrics {
	if m == nil {
		return nil
	}
	return &ReportCompareMetrics{
		Passed:                cloneValPtr(m.Passed),
		Valid:                 cloneValPtr(m.Valid),
		Rate:                  cloneValPtr(m.Rate),
		QualityComplete:       cloneValPtr(m.QualityComplete),
		LatencyP50Ms:          cloneValPtr(m.LatencyP50Ms),
		LatencyP95Ms:          cloneValPtr(m.LatencyP95Ms),
		DecodeTokensPerSecond: cloneValPtr(m.DecodeTokensPerSecond),
		OutputTokensPerSecond: cloneValPtr(m.OutputTokensPerSecond),
		PeakMemoryBytes:       cloneValPtr(m.PeakMemoryBytes),
		Categories:            cloneStudioCategories(m.Categories),
	}
}

func cloneSweepItem(it SweepItem) SweepItem {
	out := it
	out.Values = maps.Clone(it.Values)
	out.Params = cloneRunParams(it.Params)
	out.Request = cloneStandaloneStartRequest(it.Request)
	out.EstimatedGB = cloneValPtr(it.EstimatedGB)
	out.AvailableGB = cloneValPtr(it.AvailableGB)
	out.Command = slices.Clone(it.Command)
	out.Parent = cloneValPtr(it.Parent)
	out.PriorTaskIDs = slices.Clone(it.PriorTaskIDs)
	out.PriorRunIDs = slices.Clone(it.PriorRunIDs)
	out.PriorRunPaths = slices.Clone(it.PriorRunPaths)
	out.Metrics = cloneReportCompareMetricsPtr(it.Metrics)
	out.Error = cloneApiErrorPtr(it.Error)
	out.LogTail = slices.Clone(it.LogTail)
	return out
}

func cloneSweepRecord(rec SweepRecord) SweepRecord {
	out := rec
	out.Base = cloneStandaloneStartRequest(rec.Base)
	out.Axes = cloneSweepAxes(rec.Axes)
	out.Hardware.Hardware = bytes.Clone(rec.Hardware.Hardware)
	out.Hardware.EngineVersions = maps.Clone(rec.Hardware.EngineVersions)
	if rec.Items != nil {
		out.Items = make([]SweepItem, len(rec.Items))
		for i, it := range rec.Items {
			out.Items[i] = cloneSweepItem(it)
		}
	}
	if rec.Combo != nil {
		c := *rec.Combo
		c.Engines = slices.Clone(rec.Combo.Engines)
		c.Models = slices.Clone(rec.Combo.Models)
		c.Promoted = slices.Clone(rec.Combo.Promoted)
		if rec.Combo.Round2Axes != nil {
			c.Round2Axes = make([]SweepFamilyAxes, len(rec.Combo.Round2Axes))
			for i, fa := range rec.Combo.Round2Axes {
				c.Round2Axes[i] = SweepFamilyAxes{Family: fa.Family, Axes: cloneSweepAxes(fa.Axes)}
			}
		}
		out.Combo = &c
	}
	if rec.Recommendation != nil {
		r := *rec.Recommendation
		r.Index = cloneValPtr(rec.Recommendation.Index)
		r.Nearest = slices.Clone(rec.Recommendation.Nearest)
		out.Recommendation = &r
	}
	return out
}

func cloneSpeedPlanRef(p SpeedPlanRef) SpeedPlanRef {
	out := p
	out.TrialIDs = slices.Clone(p.TrialIDs)
	return out
}

func cloneRunTask(t RunTask) RunTask {
	out := t
	out.CandidatePath = cloneValPtr(t.CandidatePath)
	out.ConfigPath = cloneValPtr(t.ConfigPath)
	out.ResumeFrom = cloneValPtr(t.ResumeFrom)
	out.Bundle = cloneValPtr(t.Bundle)
	out.RunId = cloneValPtr(t.RunId)
	out.RunPath = cloneValPtr(t.RunPath)
	out.StartedAt = cloneValPtr(t.StartedAt)
	out.FinishedAt = cloneValPtr(t.FinishedAt)
	if t.Exit != nil {
		ex := *t.Exit
		ex.CliStatus = cloneValPtr(t.Exit.CliStatus)
		ex.Completeness = cloneValPtr(t.Exit.Completeness)
		ex.StopReason = cloneValPtr(t.Exit.StopReason)
		ex.Limitations = slices.Clone(t.Exit.Limitations)
		out.Exit = &ex
	}
	out.Error = cloneApiErrorPtr(t.Error)
	if t.ContextSpeed != nil {
		cs := *t.ContextSpeed
		if t.ContextSpeed.Plan != nil {
			p := cloneSpeedPlanRef(*t.ContextSpeed.Plan)
			cs.Plan = &p
		}
		if t.ContextSpeed.Batch != nil {
			b := SpeedBatchRef{Path: t.ContextSpeed.Batch.Path}
			if t.ContextSpeed.Batch.Runs != nil {
				b.Runs = make([]inferyard.SpeedRunRef, len(t.ContextSpeed.Batch.Runs))
				for i, r := range t.ContextSpeed.Batch.Runs {
					b.Runs[i] = inferyard.SpeedRunRef{
						Path:           r.Path,
						RunID:          r.RunID,
						Inputs:         cloneSpeedRef(r.Inputs),
						ManifestSHA256: cloneValPtr(r.ManifestSHA256),
						Integrity:      r.Integrity,
					}
				}
			}
			cs.Batch = &b
		}
		out.ContextSpeed = &cs
	}
	return out
}

func cloneExclusivityStore(st exclusivityStore) exclusivityStore {
	out := exclusivityStore{
		Runs:    make(map[string]string, len(st.Runs)),
		Reports: make(map[string]string, len(st.Reports)),
		Details: make(map[string]ExclusivityEvidence, len(st.Details)),
	}
	maps.Copy(out.Runs, st.Runs)
	maps.Copy(out.Reports, st.Reports)
	for k, v := range st.Details {
		out.Details[k] = cloneExclusivityEvidence(v)
	}
	return out
}
