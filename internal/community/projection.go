package community

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"

	"inferyard/internal/store"
)

// ProjectOptions configures how a local run directory is projected into community-submission.v1.
type ProjectOptions struct {
	Visibility   string
	Note         string
	ArtifactID   string
	ModelsDir    string
	TruncateNote bool
	WorkspaceDB  *store.WorkspaceDB
	RunID        string
}

// StudioRunInput carries the pre-parsed fields of a Studio report run so Studio can share
// the exact same projection pipeline without internal/community importing studio packages.
type StudioRunInput struct {
	Diagnostic              bool
	Model                   string
	BundleLabel             string
	ScorerVersion           string
	ReasoningMode           string
	EngineAdapter           string
	EngineFamily            string
	EngineBackend           string
	MachineGPU              string
	MachineCPU              string
	MachineRAMLabel         string
	MachineMemoryTotalBytes *int64
	ProfileHardwareLabel    string
	DecodeTokensPerSecond   *float64
	OutputTokensPerSecond   *float64
	QualityComplete         bool
	QualityNumerator        *int64
	QualityDenominator      *int64
	CategoryScores          map[string]CategoryScore
	SampledPeakRSSBytes     *float64
	SampledPeakGPUBytes     *float64
	LatencyP50Ms            *float64
	LatencyP95Ms            *float64
	ContextSize             *int64
}

type projectedRunFields struct {
	modelCandidates []string
	engine          string
	backend         string
	suite           string
	bundleVersion   string
	scorerVersion   string
	reasoningMode   string
	speedMetric     string
	speedTPS        *float64
	passed          *int
	total           *int
	passRate        *float64
	categoryScores  map[string]CategoryScore
	peakMemBytes    *int64
	hardwareLabel   string
	metrics         reportMetrics
	svgOutputs      []SubmissionSVG
}

type frozenConfigPayload struct {
	Generation struct {
		ReasoningMode string `json:"reasoning_mode"`
	} `json:"generation"`
	Model struct {
		ArtifactID  string `json:"artifact_id"`
		LocalPath   string `json:"local_path"`
		Path        string `json:"path"`
		Repo        string `json:"repo"`
		DisplayName string `json:"display_name"`
	} `json:"model"`
	Conditions struct {
		ContextSize *int64 `json:"context_size"`
	} `json:"conditions"`
	Engine struct {
		Family  string `json:"family"`
		Name    string `json:"name"`
		Adapter string `json:"adapter"`
		Backend string `json:"backend"`
		Release string `json:"release"`
	} `json:"engine"`
}

type frozenRunPayload struct {
	DefinitionVersions struct {
		Scoring string `json:"scoring"`
	} `json:"definition_versions"`
}

// MaxNoteUnits matches the community API's UTF-16 limit.
const MaxNoteUnits = 280

// NoteUnits counts the submitted text after removing surrounding whitespace.
func NoteUnits(s string) int {
	s = strings.TrimSpace(s)
	units := 0
	for _, r := range s {
		if r >= 0x10000 {
			units += 2
		} else {
			units++
		}
	}
	return units
}

func truncateUTF16(s string, maxUnits int) string {
	var out strings.Builder
	units := 0
	for _, r := range s {
		n := len(utf16.Encode([]rune{r}))
		if units+n > maxUnits {
			break
		}
		out.WriteRune(r)
		units += n
	}
	return out.String()
}

func validateVisibilityAndNote(opts ProjectOptions) (string, string, error) {
	vis := opts.Visibility
	if vis == "" {
		vis = "public"
	}
	if vis != "public" && vis != "anonymous" {
		return "", "", fmt.Errorf("visibility must be 'public' or 'anonymous'")
	}
	trimmedNote := strings.TrimSpace(opts.Note)
	if opts.TruncateNote {
		return vis, truncateUTF16(trimmedNote, MaxNoteUnits), nil
	}
	if NoteUnits(trimmedNote) > MaxNoteUnits {
		return "", "", fmt.Errorf("note must be at most %d UTF-16 code units", MaxNoteUnits)
	}
	return vis, trimmedNote, nil
}

func readInputsDocumentsMap(runDir string) map[string]json.RawMessage {
	raw, err := os.ReadFile(filepath.Join(runDir, "inputs.json"))
	if err != nil {
		return nil
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(raw, &top) != nil {
		return nil
	}
	if docsRaw, ok := top["documents"]; ok {
		var docs map[string]json.RawMessage
		if json.Unmarshal(docsRaw, &docs) == nil && len(docs) > 0 {
			return docs
		}
	}
	return top
}

func unwrapDocumentPayload(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var wrapper struct {
		Payload json.RawMessage `json:"payload"`
	}
	if json.Unmarshal(raw, &wrapper) == nil && len(wrapper.Payload) > 0 && string(wrapper.Payload) != "null" {
		return wrapper.Payload
	}
	return raw
}

func readFrozenConfig(runDir string) frozenConfigPayload {
	if docs := readInputsDocumentsMap(runDir); docs != nil {
		if cfgRaw := unwrapDocumentPayload(docs["config"]); len(cfgRaw) > 0 {
			var cfg frozenConfigPayload
			if json.Unmarshal(cfgRaw, &cfg) == nil {
				return cfg
			}
		}
	}
	if raw, err := os.ReadFile(filepath.Join(runDir, "config.json")); err == nil {
		var cfg frozenConfigPayload
		if json.Unmarshal(raw, &cfg) == nil {
			return cfg
		}
	}
	return frozenConfigPayload{}
}

func collectModelCandidates(runDir, runModel string) []string {
	cfg := readFrozenConfig(runDir)
	raw := []string{
		cfg.Model.ArtifactID,
		cfg.Model.LocalPath,
		cfg.Model.Path,
		cfg.Model.Repo,
		runModel,
		cfg.Model.DisplayName,
	}
	var out []string
	for _, s := range raw {
		if t := strings.TrimSpace(s); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func readRunReasoningMode(runDir, fallback string) string {
	if fb := strings.ToLower(strings.TrimSpace(fallback)); fb == "on" || fb == "off" {
		return fb
	}
	cfg := readFrozenConfig(runDir)
	if m := strings.ToLower(strings.TrimSpace(cfg.Generation.ReasoningMode)); m == "on" || m == "off" {
		return m
	}
	return "off"
}

func scorerVersionFromEvents(runDir string) string {
	f, err := openRunLog(runDir, "events.jsonl")
	if err != nil {
		return ""
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.Contains(line, `"score"`) && !strings.Contains(line, `"request_scored"`) {
			continue
		}
		var ev struct {
			EventType string `json:"event_type"`
			Data      struct {
				ScorerVersion string `json:"scorer_version"`
			} `json:"data"`
		}
		if json.Unmarshal([]byte(line), &ev) == nil && (ev.EventType == "score" || ev.EventType == "request_scored") {
			if v := strings.TrimSpace(ev.Data.ScorerVersion); v != "" {
				return v
			}
		}
	}
	return ""
}

func readRunScorerVersion(runDir, fallback string) string {
	if docs := readInputsDocumentsMap(runDir); docs != nil {
		if runRaw := unwrapDocumentPayload(docs["run"]); len(runRaw) > 0 {
			var runDoc frozenRunPayload
			if json.Unmarshal(runRaw, &runDoc) == nil {
				if v := strings.TrimSpace(runDoc.DefinitionVersions.Scoring); v != "" {
					return v
				}
			}
		}
	}
	if v := scorerVersionFromEvents(runDir); v != "" {
		return v
	}
	if v := strings.TrimSpace(fallback); v != "" {
		return v
	}
	if raw, err := os.ReadFile(filepath.Join(runDir, "summary.json")); err == nil {
		var sum struct {
			Selection struct {
				ScorerVersion string `json:"scorer_version"`
			} `json:"selection"`
		}
		if json.Unmarshal(raw, &sum) == nil && strings.TrimSpace(sum.Selection.ScorerVersion) != "" {
			return strings.TrimSpace(sum.Selection.ScorerVersion)
		}
	}
	return "phase2.v3"
}

func extractSpeed(decodeTPS, outputTPS *float64) (string, *float64) {
	if decodeTPS != nil && !math.IsNaN(*decodeTPS) && !math.IsInf(*decodeTPS, 0) && *decodeTPS > 0 {
		v := *decodeTPS
		return "decode_tps", &v
	}
	if outputTPS != nil && !math.IsNaN(*outputTPS) && !math.IsInf(*outputTPS, 0) && *outputTPS > 0 {
		v := *outputTPS
		return "output_tps", &v
	}
	return "decode_tps", nil
}

func extractQuality(rawPassed, rawTotal *int64, complete bool) (*int, *int, *float64) {
	if !complete {
		return nil, nil, nil
	}
	if rawPassed != nil && (*rawPassed < 0 || *rawPassed > math.MaxInt) {
		return nil, nil, nil
	}
	if rawTotal != nil && (*rawTotal <= 0 || *rawTotal > math.MaxInt) {
		return nil, nil, nil
	}
	if rawPassed != nil && rawTotal != nil && *rawPassed > *rawTotal {
		return nil, nil, nil
	}
	var passed, total *int
	if rawPassed != nil {
		p := int(*rawPassed)
		passed = &p
	}
	if rawTotal != nil {
		t := int(*rawTotal)
		total = &t
	}
	var passRate *float64
	if passed != nil && total != nil {
		r := math.RoundToEven(float64(*passed)/float64(*total)*1e6) / 1e6
		passRate = &r
	}
	return passed, total, passRate
}

func isSameIntegratedChip(gpu, cpu string) bool {
	if gpu == "" || cpu == "" {
		return false
	}
	if strings.EqualFold(gpu, cpu) {
		return true
	}
	if len(gpu) > len(" gpu") && strings.EqualFold(gpu[len(gpu)-4:], " gpu") {
		base := strings.TrimSpace(gpu[:len(gpu)-4])
		if strings.EqualFold(base, cpu) {
			return true
		}
	}
	return false
}

func formatHardwareLabel(gpu, cpu, ramLabel string, memBytes *int64, profileHWLabel string) string {
	g := strings.TrimSpace(gpu)
	c := strings.TrimSpace(cpu)
	var parts []string
	if g != "" && !isSameIntegratedChip(g, c) {
		parts = append(parts, g)
	}
	if c != "" {
		parts = append(parts, c)
	}
	ram := strings.TrimSpace(ramLabel)
	if ram != "" {
		parts = append(parts, ram)
	} else if memBytes != nil && *memBytes > 0 {
		gib := (*memBytes + (1 << 29)) / (1 << 30)
		parts = append(parts, fmt.Sprintf("%dGB", gib))
	}
	label := strings.Join(parts, " · ")
	if label == "" {
		label = strings.TrimSpace(profileHWLabel)
	}
	if label == "" {
		label = "Unknown Hardware"
	}
	return truncateRunes(label, 160)
}

func backfillStudioRunHardware(runDir string, in *StudioRunInput) {
	if runDir == "" {
		return
	}
	gpu := strings.TrimSpace(in.MachineGPU)
	cpu := strings.TrimSpace(in.MachineCPU)
	ram := strings.TrimSpace(in.MachineRAMLabel)
	missingMem := ram == "" && (in.MachineMemoryTotalBytes == nil || *in.MachineMemoryTotalBytes <= 0)
	if gpu != "" && cpu != "" && !missingMem {
		return
	}
	fbCPU, fbMem, fbGPU, fbRAM, _ := readFallbackObservations(runDir, "", "")
	if gpu == "" {
		in.MachineGPU = fbGPU
	}
	if cpu == "" {
		in.MachineCPU = fbCPU
	}
	if missingMem {
		in.MachineRAMLabel = fbRAM
		in.MachineMemoryTotalBytes = fbMem
	}
}

func extractFromStudioRunInput(runDir string, in StudioRunInput) (projectedRunFields, error) {
	if in.Diagnostic {
		return projectedRunFields{}, fmt.Errorf("diagnostic_run_not_eligible")
	}
	rawSuite, bver := parseBundleLabelParts(in.BundleLabel)
	speedMetric, speedTPS := extractSpeed(in.DecodeTokensPerSecond, in.OutputTokensPerSecond)
	passed, total, passRate := extractQuality(in.QualityNumerator, in.QualityDenominator, in.QualityComplete)
	peakMem := nonNegativeBytes(in.SampledPeakRSSBytes)
	engine := strings.TrimSpace(in.EngineFamily)
	if engine == "" {
		engine = strings.TrimSpace(in.EngineAdapter)
	}
	if engine == "" {
		engine = "unknown"
	}
	backend := strings.TrimSpace(in.EngineBackend)
	if backend == "" {
		backend = "unknown"
	}
	return projectedRunFields{
		modelCandidates: collectModelCandidates(runDir, in.Model),
		engine:          engine,
		backend:         backend,
		suite:           normalizeSuiteName(rawSuite),
		bundleVersion:   bver,
		scorerVersion:   readRunScorerVersion(runDir, in.ScorerVersion),
		reasoningMode:   readRunReasoningMode(runDir, in.ReasoningMode),
		speedMetric:     speedMetric,
		speedTPS:        speedTPS,
		passed:          passed,
		total:           total,
		passRate:        passRate,
		categoryScores:  sanitizeCategoryScores(in.CategoryScores, in.QualityComplete),
		peakMemBytes:    peakMem,
		hardwareLabel:   formatHardwareLabel(in.MachineGPU, in.MachineCPU, in.MachineRAMLabel, in.MachineMemoryTotalBytes, in.ProfileHardwareLabel),
		metrics:         reportMetricsFromInput(runDir, in),
	}, nil
}

func finalizeSubmission(manifestSHA string, fields projectedRunFields, visibility, note string, opts ProjectOptions) (SubmissionPayload, error) {
	wantMajor, ok := supportedSuiteMajorsMap()[fields.suite]
	major, _, _ := strings.Cut(fields.bundleVersion, ".")
	if !ok || major != wantMajor {
		return SubmissionPayload{}, fmt.Errorf("unsupported_suite_or_bundle_version: %s@%s", fields.suite, fields.bundleVersion)
	}
	boundID, confidence, err := resolveCatalogBinding(fields.modelCandidates, opts.ArtifactID, opts.ModelsDir)
	if err != nil {
		return SubmissionPayload{}, err
	}
	engine := strings.TrimSpace(fields.engine)
	if engine == "" {
		engine = "unknown"
	}
	backend := strings.TrimSpace(fields.backend)
	if backend == "" {
		backend = "unknown"
	}
	hwLabel := truncateRunes(fields.hardwareLabel, 160)
	if hwLabel == "" {
		hwLabel = "Unknown Hardware"
	}
	desc := describeModel(fields.modelCandidates)
	var svgOutputs []SubmissionSVG
	if fields.suite == svgSuite {
		svgOutputs = fields.svgOutputs
	}
	return SubmissionPayload{
		SchemaVersion:        SubmissionSchemaVersion,
		SourceManifestSHA256: manifestSHA,
		ArtifactID:           boundID,
		ModelSourceRef:       safeModelSourceRef(fields.modelCandidates),
		ModelTitle:           desc.title,
		ModelQuantization:    desc.quantization,
		ModelPublisher:       desc.publisher,
		BindingConfidence:    confidence,
		Engine:               truncateRunes(engine, 64),
		Backend:              truncateRunes(backend, 64),
		Suite:                fields.suite,
		BundleVersion:        fields.bundleVersion,
		ScorerVersion:        fields.scorerVersion,
		ReasoningMode:        fields.reasoningMode,
		SpeedMetric:          fields.speedMetric,
		SpeedTPS:             fields.speedTPS,
		Passed:               fields.passed,
		Total:                fields.total,
		PassRate:             fields.passRate,
		CategoryScores:       fields.categoryScores,
		PeakMemBytes:         fields.peakMemBytes,
		PeakGPUMemBytes:      fields.metrics.peakGPUMemBytes,
		DecodeTPS:            fields.metrics.decodeTPS,
		OutputTPS:            fields.metrics.outputTPS,
		LatencyP50Ms:         fields.metrics.latencyP50Ms,
		LatencyP95Ms:         fields.metrics.latencyP95Ms,
		ContextSize:          fields.metrics.contextSize,
		HardwareLabel:        hwLabel,
		HardwareClass:        NormalizeHardwareClass(hwLabel),
		Visibility:           visibility,
		Note:                 note,
		SVGOutputs:           svgOutputs,
	}, nil
}

// ProjectStudioRun verifies runDir's sealed manifest and projects a pre-loaded Studio run
// into community-submission.v1 using the unified projection pipeline. When the run is
// indexed and sealed in its owning workspace.db, it projects via ProjectStoreRun so
// source_manifest_sha256 equals runs.run_digest while preserving disk manifest integrity checks.
func ProjectStudioRun(runDir string, in StudioRunInput, opts ProjectOptions) (SubmissionPayload, error) {
	if in.Diagnostic {
		return SubmissionPayload{}, fmt.Errorf("diagnostic_run_not_eligible")
	}
	visibility, note, err := validateVisibilityAndNote(opts)
	if err != nil {
		return SubmissionPayload{}, err
	}
	manifestSHA, err := VerifyManifestAndHash(runDir)
	if err != nil {
		return SubmissionPayload{}, err
	}
	sub, storeDigest, ok, err := tryProjectIndexedRunDir(context.Background(), runDir, opts.RunID, opts)
	if ok || err != nil {
		return sub, err
	}
	if storeDigest != "" {
		fields, err := extractRunFields(runDir)
		if err != nil {
			return SubmissionPayload{}, err
		}
		if err := attachEvidenceSVGs(runDir, &fields); err != nil {
			return SubmissionPayload{}, err
		}
		return finalizeSubmission(storeDigest, fields, visibility, note, opts)
	}
	backfillStudioRunHardware(runDir, &in)
	fields, err := extractFromStudioRunInput(runDir, in)
	if err != nil {
		return SubmissionPayload{}, err
	}
	if err := attachEvidenceSVGs(runDir, &fields); err != nil {
		return SubmissionPayload{}, err
	}
	return finalizeSubmission(manifestSHA, fields, visibility, note, opts)
}

// ProjectRunDir verifies a sealed run directory and projects it into community-submission.v1.
// When the run is indexed and sealed in its owning workspace.db, it projects via ProjectStoreRun
// so source_manifest_sha256 equals runs.run_digest; otherwise it falls back to the 3-step
// file-based projection: report/studio.json -> inputs.json+events.jsonl -> summary.json.
func ProjectRunDir(runDir string, opts ProjectOptions) (SubmissionPayload, error) {
	visibility, note, err := validateVisibilityAndNote(opts)
	if err != nil {
		return SubmissionPayload{}, err
	}
	manifestSHA, err := VerifyManifestAndHash(runDir)
	if err != nil {
		return SubmissionPayload{}, err
	}
	sub, storeDigest, ok, err := tryProjectIndexedRunDir(context.Background(), runDir, opts.RunID, opts)
	if ok || err != nil {
		return sub, err
	}
	if storeDigest != "" {
		manifestSHA = storeDigest
	}
	fields, err := extractRunFields(runDir)
	if err != nil {
		return SubmissionPayload{}, err
	}
	if err := attachEvidenceSVGs(runDir, &fields); err != nil {
		return SubmissionPayload{}, err
	}
	return finalizeSubmission(manifestSHA, fields, visibility, note, opts)
}
