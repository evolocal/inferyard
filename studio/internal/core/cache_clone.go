package core

import (
	"inferyard/studio/internal/inferyard"
	"maps"
	"slices"
)

// Explicit, zero-reflection deep-clone helpers for hot serviceCaches payloads.
// Every cached entry inserted into serviceCaches is cloned before insertion and
// treated as immutable afterwards, allowing readers to clone outside s.caches.mu.

func cloneStudioCounts(c inferyard.StudioCounts) inferyard.StudioCounts {
	return inferyard.StudioCounts{
		Numerator:   cloneValPtr(c.Numerator),
		Denominator: cloneValPtr(c.Denominator),
		Excluded:    cloneValPtr(c.Excluded),
	}
}

func cloneStudioThroughput(t *inferyard.StudioThroughput) *inferyard.StudioThroughput {
	if t == nil {
		return nil
	}
	return &inferyard.StudioThroughput{
		RequestsPerSecond:           cloneValPtr(t.RequestsPerSecond),
		RequestsPerSecondReason:     cloneValPtr(t.RequestsPerSecondReason),
		OutputTokensPerSecond:       cloneValPtr(t.OutputTokensPerSecond),
		OutputTokensPerSecondReason: cloneValPtr(t.OutputTokensPerSecondReason),
		GoodputPerSecond:            cloneValPtr(t.GoodputPerSecond),
		GoodputPerSecondReason:      cloneValPtr(t.GoodputPerSecondReason),
		DecodeTokensPerSecond:       cloneValPtr(t.DecodeTokensPerSecond),
		DecodeTokensPerSecondReason: cloneValPtr(t.DecodeTokensPerSecondReason),
	}
}

func cloneStudioOutputBlockIntervals(iv *inferyard.StudioOutputBlockIntervals) *inferyard.StudioOutputBlockIntervals {
	if iv == nil {
		return nil
	}
	return &inferyard.StudioOutputBlockIntervals{
		IntervalCount: iv.IntervalCount,
		RequestCount:  iv.RequestCount,
		Min:           cloneValPtr(iv.Min),
		P50:           cloneValPtr(iv.P50),
		P95:           cloneValPtr(iv.P95),
		P95Reason:     cloneValPtr(iv.P95Reason),
		Max:           cloneValPtr(iv.Max),
		Reason:        cloneValPtr(iv.Reason),
	}
}

func cloneStudioDashboard(d inferyard.StudioDashboard) inferyard.StudioDashboard {
	out := inferyard.StudioDashboard{
		Quality: inferyard.StudioQuality{
			StudioCounts: cloneStudioCounts(d.Quality.StudioCounts),
			Complete:     d.Quality.Complete,
			Reason:       cloneValPtr(d.Quality.Reason),
		},
		Latency: inferyard.StudioLatency{
			SampleCount: cloneValPtr(d.Latency.SampleCount),
			Excluded:    cloneValPtr(d.Latency.Excluded),
			Min:         cloneValPtr(d.Latency.Min),
			P50:         cloneValPtr(d.Latency.P50),
			P95:         cloneValPtr(d.Latency.P95),
			Max:         cloneValPtr(d.Latency.Max),
		},
		SampledPeakRSSBytes:          cloneValPtr(d.SampledPeakRSSBytes),
		SampledPeakRSSReason:         cloneValPtr(d.SampledPeakRSSReason),
		SampledMinimumAvailableBytes: cloneValPtr(d.SampledMinimumAvailableBytes),
		MinimumAvailableReason:       cloneValPtr(d.MinimumAvailableReason),
		SampledPeakGPUMemoryBytes:    cloneValPtr(d.SampledPeakGPUMemoryBytes),
		SampledPeakGPUMemoryReason:   cloneValPtr(d.SampledPeakGPUMemoryReason),
		Throughput:                   cloneStudioThroughput(d.Throughput),
		OutputBlockIntervals:         cloneStudioOutputBlockIntervals(d.OutputBlockIntervals),
	}
	if d.Categories != nil {
		cats := make([]inferyard.StudioCategory, len(d.Categories))
		for i, c := range d.Categories {
			cats[i] = inferyard.StudioCategory{ID: c.ID, Label: c.Label, Rate: cloneStudioCounts(c.Rate)}
		}
		out.Categories = cats
	}
	return out
}

func cloneStudioRun(run inferyard.StudioRun) inferyard.StudioRun {
	out := cloneStudioRunLight(run)
	if run.Requests != nil {
		nStr, nF64 := 0, 0
		for _, req := range run.Requests {
			if req.Quality != nil {
				nStr++
			}
			if req.Prompt != nil {
				nStr++
			}
			if req.Response != nil {
				nStr++
			}
			if req.ReferenceAnswer != nil {
				nStr++
			}
			if req.LatencyMS != nil {
				nF64++
			}
		}
		strPool := make([]string, nStr)
		f64Pool := make([]float64, nF64)
		si, fi := 0, 0
		copyStr := func(p *string) *string {
			if p == nil {
				return nil
			}
			strPool[si] = *p
			ptrVal := &strPool[si]
			si++
			return ptrVal
		}
		reqs := make([]inferyard.StudioRequest, len(run.Requests))
		for i, req := range run.Requests {
			var lat *float64
			if req.LatencyMS != nil {
				f64Pool[fi] = *req.LatencyMS
				lat = &f64Pool[fi]
				fi++
			}
			reqs[i] = inferyard.StudioRequest{
				CaseID:          req.CaseID,
				CategoryLabel:   req.CategoryLabel,
				State:           req.State,
				Quality:         copyStr(req.Quality),
				LatencyMS:       lat,
				Prompt:          copyStr(req.Prompt),
				Response:        copyStr(req.Response),
				ReferenceAnswer: copyStr(req.ReferenceAnswer),
			}
		}
		out.Requests = reqs
	}
	if run.SVGOutputs != nil {
		nSVG := 0
		for _, item := range run.SVGOutputs {
			if item.SVG != nil {
				nSVG++
			}
		}
		svgPool := make([]string, nSVG)
		si := 0
		svgs := make([]inferyard.StudioSVGOutput, len(run.SVGOutputs))
		for i, item := range run.SVGOutputs {
			var svgPtr *string
			if item.SVG != nil {
				svgPool[si] = *item.SVG
				svgPtr = &svgPool[si]
				si++
			}
			svgs[i] = inferyard.StudioSVGOutput{
				CaseID: item.CaseID,
				Prompt: item.Prompt,
				Status: item.Status,
				SVG:    svgPtr,
				Bytes:  item.Bytes,
			}
		}
		out.SVGOutputs = svgs
	}
	return out
}

func cloneStudioReport(r inferyard.StudioReport) inferyard.StudioReport {
	out := inferyard.StudioReport{SchemaVersion: r.SchemaVersion, Kind: r.Kind}
	if r.Runs != nil {
		out.Runs = make([]inferyard.StudioRun, len(r.Runs))
		for i, run := range r.Runs {
			out.Runs[i] = cloneStudioRun(run)
		}
	}
	return out
}

func cloneSpeedRef(ref inferyard.SpeedRef) inferyard.SpeedRef {
	return inferyard.SpeedRef{Path: ref.Path, SHA256: ref.SHA256, Member: slices.Clone(ref.Member)}
}

func cloneSpeedRefPtr(ref *inferyard.SpeedRef) *inferyard.SpeedRef {
	if ref == nil {
		return nil
	}
	cp := cloneSpeedRef(*ref)
	return &cp
}

func cloneSpeedRefs(refs []inferyard.SpeedRef) []inferyard.SpeedRef {
	if refs == nil {
		return nil
	}
	out := make([]inferyard.SpeedRef, len(refs))
	for i, ref := range refs {
		out[i] = cloneSpeedRef(ref)
	}
	return out
}

func cloneSpeedValue[T any](v inferyard.SpeedValue[T]) inferyard.SpeedValue[T] {
	return inferyard.SpeedValue[T]{
		Value:         cloneValPtr(v.Value),
		MissingReason: cloneValPtr(v.MissingReason),
		EvidenceRefs:  cloneSpeedRefs(v.EvidenceRefs),
	}
}

func cloneSpeedTiming(t inferyard.SpeedTiming) inferyard.SpeedTiming {
	return inferyard.SpeedTiming{
		Definition:    t.Definition,
		Final:         t.Final,
		Speculative:   t.Speculative,
		MissingReason: cloneValPtr(t.MissingReason),
		CacheN:        cloneValPtr(t.CacheN),
		PromptN:       cloneValPtr(t.PromptN),
		PredictedN:    cloneValPtr(t.PredictedN),
		PromptMS:      cloneValPtr(t.PromptMS),
		PredictedMS:   cloneValPtr(t.PredictedMS),
	}
}

func cloneContextSpeedResult(r inferyard.ContextSpeedResult) inferyard.ContextSpeedResult {
	out := r
	if r.ReadError != nil {
		out.ReadError = &inferyard.SpeedReadError{
			Code:       r.ReadError.Code,
			SourcePath: cloneValPtr(r.ReadError.SourcePath),
		}
	}
	out.Source = inferyard.SpeedSource{
		BatchMetadata: cloneSpeedRef(r.Source.BatchMetadata),
		Plan:          cloneSpeedRef(r.Source.Plan),
		Config:        cloneSpeedRef(r.Source.Config),
		Bundle:        cloneSpeedRef(r.Source.Bundle),
		PlanSHA256:    r.Source.PlanSHA256,
		ExperimentID:  r.Source.ExperimentID,
		WorkloadID:    r.Source.WorkloadID,
	}
	out.Execution.StopReason = cloneSpeedValue(r.Execution.StopReason)
	out.Measurement.Reasons = slices.Clone(r.Measurement.Reasons)
	if r.Samples != nil {
		samples := make([]inferyard.SpeedSample, len(r.Samples))
		for i, s := range r.Samples {
			cp := s
			if s.Run != nil {
				cp.Run = &inferyard.SpeedRunRef{
					Path:           s.Run.Path,
					RunID:          s.Run.RunID,
					Inputs:         cloneSpeedRef(s.Run.Inputs),
					ManifestSHA256: cloneValPtr(s.Run.ManifestSHA256),
					Integrity:      s.Run.Integrity,
				}
			}
			cp.RequestID = cloneValPtr(s.RequestID)
			cp.ErrorCategory = cloneValPtr(s.ErrorCategory)
			cp.StopReason = cloneSpeedValue(s.StopReason)
			cp.Measurement.Reasons = slices.Clone(s.Measurement.Reasons)
			cp.Measurement.CohortSHA256 = cloneValPtr(s.Measurement.CohortSHA256)
			cp.Columns = inferyard.SpeedColumns{
				Context:      cloneSpeedValue(s.Columns.Context),
				PromptLength: cloneSpeedValue(s.Columns.PromptLength),
				Time:         cloneSpeedValue(s.Columns.Time),
				Prefill:      cloneSpeedValue(s.Columns.Prefill),
				Decode:       cloneSpeedValue(s.Columns.Decode),
			}
			cp.Proof = inferyard.SpeedProof{
				Identity:    cloneSpeedRefs(s.Proof.Identity),
				TokenBudget: cloneSpeedRefPtr(s.Proof.TokenBudget),
				Request:     cloneSpeedRefPtr(s.Proof.Request),
				FixedOutput: cloneSpeedRefs(s.Proof.FixedOutput),
			}
			if s.Proof.FinalTiming != nil {
				ft := *s.Proof.FinalTiming
				ft.File = cloneSpeedRef(ft.File)
				ft.Record = cloneSpeedTiming(ft.Record)
				cp.Proof.FinalTiming = &ft
			}
			samples[i] = cp
		}
		out.Samples = samples
	}
	if r.Summary != nil {
		sum := *r.Summary
		sum.TrialIDs = slices.Clone(r.Summary.TrialIDs)
		sum.Columns.Context = cloneSpeedValue(r.Summary.Columns.Context)
		sum.Columns.PromptLength = cloneSpeedValue(r.Summary.Columns.PromptLength)
		out.Summary = &sum
	}
	return out
}

func cloneCandidateDescription(d inferyard.CandidateDescription) inferyard.CandidateDescription {
	out := d
	out.Launch.Argv = slices.Clone(d.Launch.Argv)
	out.Launch.WorkingDirectory = cloneValPtr(d.Launch.WorkingDirectory)
	out.Launch.Environment = maps.Clone(d.Launch.Environment)
	out.Assets.Installation = cloneValPtr(d.Assets.Installation)
	out.Assets.Engine = cloneValPtr(d.Assets.Engine)
	return out
}

func cloneRunSummary(r RunSummary) RunSummary {
	out := r
	out.BatchId = cloneValPtr(r.BatchId)
	out.Completeness = cloneValPtr(r.Completeness)
	out.StopReason = cloneValPtr(r.StopReason)
	out.ModelName = cloneValPtr(r.ModelName)
	out.ModelPath = cloneValPtr(r.ModelPath)
	out.Engine = cloneValPtr(r.Engine)
	out.EngineFamily = cloneValPtr(r.EngineFamily)
	out.Backend = cloneValPtr(r.Backend)
	out.ServedModel = cloneValPtr(r.ServedModel)
	out.Bundle = cloneValPtr(r.Bundle)
	out.Relation = cloneValPtr(r.Relation)
	out.ParentRunId = cloneValPtr(r.ParentRunId)
	out.StartedAt = cloneValPtr(r.StartedAt)
	out.FinishedAt = cloneValPtr(r.FinishedAt)
	if r.Score != nil {
		sc := *r.Score
		sc.Rate = cloneValPtr(r.Score.Rate)
		out.Score = &sc
	}
	return out
}

func cloneCachedRunScan(entry cachedRunScan) cachedRunScan {
	copied := entry
	copied.planTrialIDs = slices.Clone(entry.planTrialIDs)
	copied.baseSummary = cloneRunSummary(entry.baseSummary)
	return copied
}

func cloneProgressResponse(r ProgressResponse) ProgressResponse {
	out := r
	if r.Progress == nil {
		return out
	}
	p := *r.Progress
	p.DevicePreflight.Path = cloneValPtr(r.Progress.DevicePreflight.Path)
	p.NextCommand = cloneValPtr(r.Progress.NextCommand)
	p.Report.Path = cloneValPtr(r.Progress.Report.Path)
	p.Report.Runs = slices.Clone(r.Progress.Report.Runs)
	if r.Progress.Bundles != nil {
		bundles := make([]inferyard.BundleProgress, len(r.Progress.Bundles))
		for i, b := range r.Progress.Bundles {
			cp := b
			cp.DisplayName = slices.Clone(b.DisplayName)
			cp.Description = slices.Clone(b.Description)
			cp.CandidatePath = cloneValPtr(b.CandidatePath)
			cp.BoundPath = cloneValPtr(b.BoundPath)
			cp.Runs = slices.Clone(b.Runs)
			cp.NextCommand = cloneValPtr(b.NextCommand)
			cp.BlockedReason = cloneValPtr(b.BlockedReason)
			bundles[i] = cp
		}
		p.Bundles = bundles
	}
	out.Progress = &p
	return out
}
