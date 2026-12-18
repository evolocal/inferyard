package community

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"inferyard/internal/analysis"
	"inferyard/internal/evidence"
)

const (
	mibBytes        = 1024 * 1024
	prismBuildInfo  = "b10743-adfffbe41"
	prismTimingDef  = "prism.adfffbe41.timings.v1"
	llamaTimingDef  = "llama_cpp.server.timings.v1"
	strataTimingDef = "strata.server.timings.v1"
	omlxTimingDef   = "omlx.server.timings.v1"
)

var (
	prismActualBuildRe   = regexp.MustCompile(`^b(\d+)-([0-9a-f]{7,40})$`)
	prismDeclaredBuildRe = regexp.MustCompile(`^(?:prism-)?b(\d+)-([0-9a-f]{7,40})$`)
)

type rawStudioRun struct {
	Diagnostic bool   `json:"diagnostic"`
	Model      string `json:"model"`
	Facets     struct {
		BundleLabel   string `json:"bundle_label"`
		ScorerVersion string `json:"scorer_version"`
		ReasoningMode string `json:"reasoning_mode"`
	} `json:"facets"`
	Profile struct {
		HardwareLabel string `json:"hardware_label"`
		Engine        struct {
			Adapter string `json:"adapter"`
			Family  string `json:"family"`
			Backend string `json:"backend"`
		} `json:"engine"`
		Machine struct {
			GPU              string `json:"gpu"`
			CPU              string `json:"cpu"`
			RAMLabel         string `json:"ram_label"`
			MemoryTotalBytes *int64 `json:"memory_total_bytes"`
		} `json:"machine"`
	} `json:"profile"`
	Dashboard struct {
		Quality struct {
			Numerator   *int64 `json:"numerator"`
			Denominator *int64 `json:"denominator"`
			Complete    bool   `json:"complete"`
		} `json:"quality"`
		Categories []struct {
			ID   string `json:"id"`
			Rate struct {
				Numerator   *int64 `json:"numerator"`
				Denominator *int64 `json:"denominator"`
			} `json:"rate"`
		} `json:"categories"`
		Throughput *struct {
			DecodeTokensPerSecond *float64 `json:"decode_tokens_per_second"`
			OutputTokensPerSecond *float64 `json:"output_tokens_per_second"`
		} `json:"throughput"`
		Latency struct {
			P50 *float64 `json:"p50"`
			P95 *float64 `json:"p95"`
		} `json:"latency"`
		SampledPeakRSSBytes       *float64 `json:"sampled_peak_rss_bytes"`
		SampledPeakGPUMemoryBytes *float64 `json:"sampled_peak_gpu_memory_bytes"`
	} `json:"dashboard"`
	ContextSize *int64 `json:"context_size"`
}

func (r rawStudioRun) toInput() StudioRunInput {
	in := StudioRunInput{
		Diagnostic:              r.Diagnostic,
		Model:                   r.Model,
		BundleLabel:             r.Facets.BundleLabel,
		ScorerVersion:           r.Facets.ScorerVersion,
		ReasoningMode:           r.Facets.ReasoningMode,
		EngineAdapter:           r.Profile.Engine.Adapter,
		EngineFamily:            r.Profile.Engine.Family,
		EngineBackend:           r.Profile.Engine.Backend,
		MachineGPU:              r.Profile.Machine.GPU,
		MachineCPU:              r.Profile.Machine.CPU,
		MachineRAMLabel:         r.Profile.Machine.RAMLabel,
		MachineMemoryTotalBytes: r.Profile.Machine.MemoryTotalBytes,
		ProfileHardwareLabel:    r.Profile.HardwareLabel,
		QualityComplete:         r.Dashboard.Quality.Complete,
		QualityNumerator:        r.Dashboard.Quality.Numerator,
		QualityDenominator:      r.Dashboard.Quality.Denominator,
		SampledPeakRSSBytes:     r.Dashboard.SampledPeakRSSBytes,
		SampledPeakGPUBytes:     r.Dashboard.SampledPeakGPUMemoryBytes,
		LatencyP50Ms:            r.Dashboard.Latency.P50,
		LatencyP95Ms:            r.Dashboard.Latency.P95,
		ContextSize:             r.ContextSize,
	}
	if r.Dashboard.Throughput != nil {
		in.DecodeTokensPerSecond = r.Dashboard.Throughput.DecodeTokensPerSecond
		in.OutputTokensPerSecond = r.Dashboard.Throughput.OutputTokensPerSecond
	}
	if len(r.Dashboard.Categories) > 0 {
		cats := make(map[string]CategoryScore, len(r.Dashboard.Categories))
		for _, c := range r.Dashboard.Categories {
			if c.Rate.Numerator == nil || c.Rate.Denominator == nil || *c.Rate.Denominator < 1 || *c.Rate.Numerator < 0 || *c.Rate.Numerator > *c.Rate.Denominator {
				continue
			}
			p, tot := int(*c.Rate.Numerator), int(*c.Rate.Denominator)
			cats[c.ID] = CategoryScore{
				Passed:   p,
				Total:    tot,
				PassRate: roundCategoryPassRate(p, tot),
			}
		}
		if len(cats) > 0 {
			in.CategoryScores = cats
		}
	}
	return in
}

func tryExtractFromStudioJSON(runDir string) (projectedRunFields, bool, error) {
	studioPath := filepath.Join(runDir, "report", "studio.json")
	if !isRegularFile(studioPath) {
		return projectedRunFields{}, false, nil
	}
	raw, err := os.ReadFile(studioPath)
	if err != nil {
		return projectedRunFields{}, false, err
	}
	var doc struct {
		Runs []json.RawMessage `json:"runs"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return projectedRunFields{}, false, err
	}
	if len(doc.Runs) == 0 {
		return projectedRunFields{}, false, nil
	}
	if !strings.HasPrefix(strings.TrimSpace(string(doc.Runs[0])), "{") {
		return projectedRunFields{}, false, nil
	}
	var run rawStudioRun
	if err := json.Unmarshal(doc.Runs[0], &run); err != nil {
		return projectedRunFields{}, false, err
	}
	in := run.toInput()
	backfillStudioRunHardware(runDir, &in)
	fields, err := extractFromStudioRunInput(runDir, in)
	return fields, true, err
}

func extractRunFields(runDir string) (projectedRunFields, error) {
	if fields, ok, err := tryExtractFromStudioJSON(runDir); ok || err != nil {
		return fields, err
	}
	if isRegularFile(filepath.Join(runDir, "inputs.json")) && hasRegularLogFile(runDir, "events.jsonl") {
		if fields, ok, err := tryExtractFromEventsFallback(runDir); ok || err != nil {
			return fields, err
		}
	}
	if isRegularFile(filepath.Join(runDir, "summary.json")) {
		return extractFromSummaryFile(runDir)
	}
	return projectedRunFields{}, fmt.Errorf("missing_studio_or_summary_report")
}

func extractFromSummaryFile(runDir string) (projectedRunFields, error) {
	raw, err := os.ReadFile(filepath.Join(runDir, "summary.json"))
	if err != nil {
		return projectedRunFields{}, err
	}
	var summary struct {
		HardwareLabel string `json:"hardware_label"`
		Selection     struct {
			Bundle        string `json:"bundle"`
			BundleVersion string `json:"bundle_version"`
			ScorerVersion string `json:"scorer_version"`
		} `json:"selection"`
		Performance struct {
			DecodeTokensPerSecond *float64 `json:"decode_tokens_per_second"`
			OutputTokensPerSecond *float64 `json:"output_tokens_per_second"`
		} `json:"performance"`
		QualitySummary struct {
			Passed   *int64 `json:"passed"`
			Total    *int64 `json:"total"`
			Complete *bool  `json:"complete"`
		} `json:"quality_summary"`
	}
	if err := json.Unmarshal(raw, &summary); err != nil {
		return projectedRunFields{}, err
	}
	cfg := readFrozenConfig(runDir)
	speedMetric, speedTPS := extractSpeed(summary.Performance.DecodeTokensPerSecond, summary.Performance.OutputTokensPerSecond)
	complete := summary.QualitySummary.Complete == nil || *summary.QualitySummary.Complete
	passed, total, passRate := extractQuality(summary.QualitySummary.Passed, summary.QualitySummary.Total, complete)
	engine := strings.TrimSpace(cfg.Engine.Family)
	if engine == "" {
		engine = strings.TrimSpace(cfg.Engine.Name)
	}
	if engine == "" {
		engine = "unknown"
	}
	backend := strings.TrimSpace(cfg.Engine.Backend)
	if backend == "" {
		backend = "unknown"
	}
	hwLabel := strings.TrimSpace(summary.HardwareLabel)
	if hwLabel == "" {
		fbCPU, fbMem, fbGPU, fbRAM, _ := readFallbackObservations(runDir, "", "")
		hwLabel = formatHardwareLabel(fbGPU, fbCPU, fbRAM, fbMem, "")
	}
	return projectedRunFields{
		modelCandidates: collectModelCandidates(runDir, ""),
		engine:          engine,
		backend:         backend,
		suite:           normalizeSuiteName(summary.Selection.Bundle),
		bundleVersion:   strings.TrimSpace(summary.Selection.BundleVersion),
		scorerVersion:   readRunScorerVersion(runDir, summary.Selection.ScorerVersion),
		reasoningMode:   readRunReasoningMode(runDir, ""),
		speedMetric:     speedMetric,
		speedTPS:        speedTPS,
		passed:          passed,
		total:           total,
		passRate:        passRate,
		peakMemBytes:    nil,
		hardwareLabel:   truncateRunes(hwLabel, 160),
		metrics: reportMetricsFromInput(runDir, StudioRunInput{
			DecodeTokensPerSecond: summary.Performance.DecodeTokensPerSecond,
			OutputTokensPerSecond: summary.Performance.OutputTokensPerSecond,
		}),
	}, nil
}

func openRunLog(runDir, logicalName string) (io.ReadCloser, error) {
	rc, _, err := evidence.OpenLog(runDir, logicalName)
	return rc, err
}

func hasRegularLogFile(runDir, logicalName string) bool {
	phys, _, exists, err := evidence.ResolveLogName(runDir, logicalName)
	if err != nil || !exists {
		return false
	}
	return isRegularFile(filepath.Join(runDir, phys))
}

func readJSONLLines(runDir, logicalName string) ([][]byte, bool, error) {
	rc, _, err := evidence.OpenLog(runDir, logicalName)
	if err != nil {
		return nil, false, err
	}
	reader := bufio.NewReaderSize(rc, 64*1024)
	var lines [][]byte
	truncated := false
	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 {
			if line[len(line)-1] != '\n' {
				truncated = true
			} else {
				lines = append(lines, line[:len(line)-1])
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			_ = rc.Close()
			return nil, false, readErr
		}
	}
	if err := rc.Close(); err != nil {
		return nil, false, err
	}
	return lines, truncated, nil
}

func manifestHasFile(runDir, name string) bool {
	raw, err := os.ReadFile(filepath.Join(runDir, "manifest.json"))
	if err != nil {
		return false
	}
	var m struct {
		Files map[string]any `json:"files"`
	}
	if json.Unmarshal(raw, &m) != nil {
		return false
	}
	_, ok := evidence.HasManifestFile(m.Files, name)
	return ok
}

func matchesPrismBuild(declaredRelease, actualBuildInfo string) bool {
	actual := prismActualBuildRe.FindStringSubmatch(actualBuildInfo)
	if actual == nil || strings.TrimSpace(declaredRelease) == "" {
		return false
	}
	declared := prismDeclaredBuildRe.FindStringSubmatch(declaredRelease)
	if declared == nil {
		return actualBuildInfo == prismBuildInfo
	}
	if declared[1] != actual[1] {
		return false
	}
	return strings.HasPrefix(actual[2], declared[2]) || strings.HasPrefix(declared[2], actual[2])
}

func isPrismBuildMatch(adapter, release, buildInfo string) bool {
	if buildInfo == prismBuildInfo {
		return true
	}
	return adapter == "prism_llama_server_v1" && matchesPrismBuild(release, buildInfo)
}

type fallbackEnvPayload struct {
	CPUModel         string          `json:"cpu_model"`
	MemoryTotalBytes *int64          `json:"memory_total_bytes"`
	GPU              json.RawMessage `json:"gpu"`
	RAMLabel         string          `json:"ram_label"`
}

func extractEnvironmentGPU(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var decoded any
	if err := json.Unmarshal(trimmed, &decoded); err != nil {
		return ""
	}
	return analysis.EnvironmentGPUSummary(decoded)
}

func extractFallbackEnvFields(env fallbackEnvPayload) (cpu string, mem *int64, gpu, ram string) {
	return strings.TrimSpace(env.CPUModel), env.MemoryTotalBytes, extractEnvironmentGPU(env.GPU), strings.TrimSpace(env.RAMLabel)
}

func hasFallbackHardware(cpu string, mem *int64, gpu, ram string) bool {
	return cpu != "" || mem != nil || gpu != "" || ram != ""
}

func readFallbackObservations(runDir, adapter, release string) (cpu string, mem *int64, gpu, ram string, buildVerified bool) {
	obsSealed := manifestHasFile(runDir, "observations.jsonl")
	if obsLines, _, err := readJSONLLines(runDir, "observations.jsonl"); err == nil {
		for _, line := range obsLines {
			var obs struct {
				Kind    string          `json:"kind"`
				Stage   string          `json:"stage"`
				Payload json.RawMessage `json:"payload"`
			}
			if json.Unmarshal(line, &obs) != nil {
				continue
			}
			switch {
			case obs.Kind == "environment" && obs.Stage == "start":
				var env fallbackEnvPayload
				if json.Unmarshal(obs.Payload, &env) == nil {
					cpu, mem, gpu, ram = extractFallbackEnvFields(env)
				}
			case obs.Kind == "service_properties" && obsSealed:
				var props struct {
					BuildInfo string `json:"build_info"`
				}
				if json.Unmarshal(obs.Payload, &props) == nil && isPrismBuildMatch(adapter, release, props.BuildInfo) {
					buildVerified = true
				}
			}
		}
		if hasFallbackHardware(cpu, mem, gpu, ram) {
			return cpu, mem, gpu, ram, buildVerified
		}
	}
	if raw, err := os.ReadFile(filepath.Join(runDir, "environment.start.json")); err == nil {
		var env fallbackEnvPayload
		if json.Unmarshal(raw, &env) == nil {
			c, m, g, r := extractFallbackEnvFields(env)
			if hasFallbackHardware(c, m, g, r) {
				return c, m, g, r, buildVerified
			}
		}
	}
	if envLines, _, err := readJSONLLines(runDir, "environment.jsonl"); err == nil {
		for _, line := range envLines {
			var env struct {
				CPUModel         string              `json:"cpu_model"`
				MemoryTotalBytes *int64              `json:"memory_total_bytes"`
				GPU              json.RawMessage     `json:"gpu"`
				RAMLabel         string              `json:"ram_label"`
				Snapshot         *fallbackEnvPayload `json:"snapshot"`
				Payload          *fallbackEnvPayload `json:"payload"`
			}
			if json.Unmarshal(line, &env) != nil {
				continue
			}
			candidates := make([]fallbackEnvPayload, 0, 3)
			if env.Snapshot != nil {
				candidates = append(candidates, *env.Snapshot)
			}
			candidates = append(candidates, fallbackEnvPayload{
				CPUModel:         env.CPUModel,
				MemoryTotalBytes: env.MemoryTotalBytes,
				GPU:              env.GPU,
				RAMLabel:         env.RAMLabel,
			})
			if env.Payload != nil {
				candidates = append(candidates, *env.Payload)
			}
			for _, cand := range candidates {
				c, m, g, r := extractFallbackEnvFields(cand)
				if hasFallbackHardware(c, m, g, r) {
					return c, m, g, r, buildVerified
				}
			}
		}
	}
	return cpu, mem, gpu, ram, buildVerified
}
