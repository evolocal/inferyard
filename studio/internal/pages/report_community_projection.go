package pages

import (
	"math"
	"path/filepath"
	"strings"

	"inferyard/internal/community"
	"inferyard/studio/internal/core"
)

func (s *viewState) resolveLocalRunDirForReport(ref string, run core.ReportRun) string {
	if _, _, remote := remoteReportReferenceParts(ref); remote || run.Diagnostic {
		return ""
	}
	dir := strings.TrimSpace(run.Source.Path)
	if dir == "" || filepath.IsAbs(dir) {
		return cleanMatchPath(dir)
	}
	if !filepath.IsLocal(dir) {
		return ""
	}
	if !filepath.IsAbs(ref) {
		if s.service == nil {
			return ""
		}
		path, err := s.service.ReportFile(ref + "/studio.json")
		if err != nil {
			return ""
		}
		ref = filepath.Dir(path)
	}
	resolved, err := core.Resolve(ref, dir)
	if err != nil {
		return ""
	}
	return resolved
}

func resolveCatalogBindingForRun(candidates []string) (string, string) {
	artID, binding, _ := community.ResolveCatalogBinding(candidates, "", "")
	return artID, binding
}

func buildSubmissionFromReportRun(runDir string, run core.ReportRun, visibility, note string) (community.SubmissionPayload, error) {
	in := community.StudioRunInput{
		Diagnostic:              run.Diagnostic,
		Model:                   run.Model,
		BundleLabel:             run.Facets.BundleLabel,
		EngineAdapter:           run.Profile.Engine.Adapter,
		EngineBackend:           run.Profile.Engine.Backend,
		MachineMemoryTotalBytes: run.Profile.Machine.MemoryTotalBytes,
		QualityComplete:         run.Dashboard.Quality.Complete,
		SampledPeakRSSBytes:     run.Dashboard.SampledPeakRSSBytes,
		SampledPeakGPUBytes:     run.Dashboard.SampledPeakGPUMemoryBytes,
		LatencyP50Ms:            run.Dashboard.Latency.P50,
		LatencyP95Ms:            run.Dashboard.Latency.P95,
		ContextSize:             run.ContextSize,
	}
	if run.Profile.Engine.Family != nil {
		in.EngineFamily = *run.Profile.Engine.Family
	}
	if run.Profile.Machine.GPU != nil {
		in.MachineGPU = *run.Profile.Machine.GPU
	}
	if run.Profile.Machine.CPU != nil {
		in.MachineCPU = *run.Profile.Machine.CPU
	}
	if run.Dashboard.Throughput != nil {
		in.DecodeTokensPerSecond = run.Dashboard.Throughput.DecodeTokensPerSecond
		in.OutputTokensPerSecond = run.Dashboard.Throughput.OutputTokensPerSecond
	}
	if run.Dashboard.Quality.Numerator != nil {
		v := int64(*run.Dashboard.Quality.Numerator)
		in.QualityNumerator = &v
	}
	if run.Dashboard.Quality.Denominator != nil {
		v := int64(*run.Dashboard.Quality.Denominator)
		in.QualityDenominator = &v
	}
	if len(run.Dashboard.Categories) > 0 {
		cats := make(map[string]community.CategoryScore, len(run.Dashboard.Categories))
		for _, c := range run.Dashboard.Categories {
			if c.Rate.Numerator == nil || c.Rate.Denominator == nil || *c.Rate.Denominator < 1 || *c.Rate.Numerator < 0 || *c.Rate.Numerator > *c.Rate.Denominator {
				continue
			}
			p, tot := int(*c.Rate.Numerator), int(*c.Rate.Denominator)
			cats[c.ID] = community.CategoryScore{
				Passed:   p,
				Total:    tot,
				PassRate: math.Round(float64(p)/float64(tot)*10000) / 10000,
			}
		}
		if len(cats) > 0 {
			in.CategoryScores = cats
		}
	}
	if visibility != "anonymous" {
		visibility = "public"
	}
	return community.ProjectStudioRun(runDir, in, community.ProjectOptions{
		Visibility:   visibility,
		Note:         note,
		TruncateNote: true,
	})
}
