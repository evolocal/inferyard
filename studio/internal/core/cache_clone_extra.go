package core

import (
	"inferyard/studio/internal/inferyard"
	"slices"
)

// Explicit, zero-reflection deep-clone helpers for lightweight report projections
// and speed plan cache entries.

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

func cloneSpeedPlanRef(p SpeedPlanRef) SpeedPlanRef {
	out := p
	out.TrialIDs = slices.Clone(p.TrialIDs)
	return out
}
