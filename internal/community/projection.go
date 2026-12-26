package community

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"inferyard/internal/agentbench"
	"inferyard/internal/analysis"
	"inferyard/internal/bundles"
	"inferyard/internal/catalog"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engine"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
	"inferyard/internal/reporting"
	"inferyard/internal/scoring"
	"inferyard/internal/store"
)

const (
	MaxNoteUnits          = 280
	svgSuite              = "zh-svg-pelican"
	maxSubmissionSVGs     = 4
	maxSubmissionSVGBytes = 64 * 1024
)

var (
	suiteAliases = map[string]string{
		"zh-core-v3": "zh-core", "zh-smoke-v3": "zh-smoke", "zh-svg-pelican-v1": "zh-svg-pelican",
		"zh-os-ops-v1": "zh-os-ops", "agent-interaction-v1": "agent-interaction",
	}
	scoredCategories = map[string]bool{
		"instruction": true, "extraction": true, "qa": true, "math": true,
		"classification": true, "structured": true, "os_windows": true, "os_linux": true, "os_macos": true,
	}
	modelFileExts         = []string{".gguf", ".strata", ".safetensors", ".bin", ".mlx"}
	quantTokenRe          = regexp.MustCompile(`(?i)(?:^|[-_.\s/])((?:UD-)?I?Q\d+(?:_[A-Z0-9]+)*|MXFP4(?:-Q\d+)?|PT?Q\d+(?:_\d+)?|\d+-?bit|BF16|F16)(?:$|[-_.\s/])`)
	repoRefRe             = regexp.MustCompile(`^[A-Za-z0-9][\w.-]*/[\w.-]+$`)
	categoryScoreKeyRE    = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	submissionSVGCaseIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

type ProjectOptions struct {
	Visibility, Note, ArtifactID, ModelsDir, RunID string
	Engine, Backend, HardwareLabel, ReasoningMode  string
	TruncateNote                                   bool
	WorkspaceDB                                    *store.WorkspaceDB
}

type SubmissionSVG struct {
	CaseID string `json:"case_id"`
	SVG    string `json:"svg"`
}

// StudioRunInput carries pre-parsed fields of a Studio report run so CLI, Studio, and workspace.db share one pipeline.
type StudioRunInput struct {
	Diagnostic, QualityComplete                      bool
	Model, BundleLabel, ScorerVersion, ReasoningMode string
	EngineAdapter, EngineFamily, EngineBackend       string
	MachineGPU, MachineCPU, MachineRAMLabel          string
	ProfileHardwareLabel                             string
	MachineMemoryTotalBytes, ContextSize             *int64
	QualityNumerator, QualityDenominator             *int64
	DecodeTokensPerSecond, OutputTokensPerSecond     *float64
	SampledPeakRSSBytes, SampledPeakGPUBytes         *float64
	LatencyP50Ms, LatencyP95Ms                       *float64
	CategoryScores                                   map[string]CategoryScore
	LaunchConfig                                     *LaunchConfig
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
		Family, Name, Adapter, Backend string
		PolystrataConfigPath           string         `json:"polystrata_config_path"`
		StartupArgs                    []string       `json:"startup_args"`
		Command                        []string       `json:"command"`
		Tuning                         map[string]any `json:"tuning"`
	} `json:"engine"`
}

type manifestDoc struct {
	SchemaVersion *int   `json:"schema_version"`
	Kind          string `json:"kind"`
	Sealed        bool   `json:"sealed"`
	Files         map[string]struct {
		SHA256  string `json:"sha256"`
		Bytes   int64  `json:"bytes"`
		Derived bool   `json:"derived"`
	} `json:"files"`
}

// --- Manifest Verification ---

func safePathInRoot(runDir, rootReal, name, missingCode string, requireRegular bool) (string, error) {
	cand := filepath.Join(runDir, name)
	if !fileio.ExistsLstat(cand) {
		return "", fmt.Errorf("%s", missingCode)
	}
	rp, err := filepath.EvalSymlinks(cand)
	if err != nil {
		if !requireRegular {
			return "", fmt.Errorf("unsafe_evidence_symlink: %s", name)
		}
		return "", fmt.Errorf("%s", missingCode)
	}
	if !fileio.IsWithinRoot(rp, rootReal) {
		return "", fmt.Errorf("unsafe_evidence_symlink: %s", name)
	}
	if requireRegular && !fileio.IsRegularFile(rp) {
		return "", fmt.Errorf("%s", missingCode)
	}
	return rp, nil
}

func readAndParseManifest(runDir string) (string, []byte, manifestDoc, error) {
	if strings.TrimSpace(runDir) == "" {
		return "", nil, manifestDoc{}, fmt.Errorf("missing_run_dir")
	}
	rootReal, err := filepath.EvalSymlinks(runDir)
	if err != nil {
		return "", nil, manifestDoc{}, fmt.Errorf("run_not_sealed_missing_manifest")
	}
	manifestReal, err := safePathInRoot(runDir, rootReal, "manifest.json", "run_not_sealed_missing_manifest", true)
	if err != nil {
		return "", nil, manifestDoc{}, err
	}
	raw, err := os.ReadFile(manifestReal)
	if err != nil {
		return "", nil, manifestDoc{}, fmt.Errorf("run_not_sealed_missing_manifest")
	}
	var m manifestDoc
	if _, err := canonicaljson.ParseStrict(raw); err != nil || json.Unmarshal(raw, &m) != nil {
		return "", nil, manifestDoc{}, fmt.Errorf("run_not_sealed")
	}
	if m.SchemaVersion != nil && *m.SchemaVersion != 3 {
		return "", nil, manifestDoc{}, fmt.Errorf("unsupported_manifest_schema_version: %d", *m.SchemaVersion)
	}
	if !m.Sealed {
		return "", nil, manifestDoc{}, fmt.Errorf("run_not_sealed")
	}
	return rootReal, raw, m, nil
}

func ManifestSHA256(runDir string) (string, error) {
	_, raw, _, err := readAndParseManifest(runDir)
	if err != nil {
		return "", err
	}
	return evidence.SHA256Bytes(raw), nil
}

func VerifyManifestAndHash(runDir string) (string, error) {
	rootReal, raw, m, err := readAndParseManifest(runDir)
	if err != nil {
		return "", err
	}
	if len(m.Files) == 0 {
		return "", fmt.Errorf("run_not_sealed")
	}
	for _, legacy := range []string{"requests.jsonl", "requests.jsonl.gz"} {
		if _, ok := m.Files[legacy]; ok {
			return "", fmt.Errorf("unsupported_format: %s", legacy)
		}
	}
	for name, info := range m.Files {
		if name == "manifest.json" || name == "" || name == "." || name == ".." ||
			strings.ContainsAny(name, "\x00/\\:") || filepath.IsAbs(name) || filepath.Base(name) != name || info.Bytes < 0 {
			return "", fmt.Errorf("invalid_manifest_entry: %s", name)
		}
		if info.Derived {
			if fileio.ExistsLstat(filepath.Join(runDir, name)) {
				if _, err := safePathInRoot(runDir, rootReal, name, "", false); err != nil {
					return "", err
				}
			}
			continue
		}
		realPath, err := safePathInRoot(runDir, rootReal, name, "original_evidence_missing: "+name, true)
		if err != nil {
			return "", err
		}
		if gotSHA, n, err := evidence.SHA256File(realPath); err != nil {
			return "", fmt.Errorf("original_evidence_missing: %s", name)
		} else if n != info.Bytes || gotSHA != strings.ToLower(strings.TrimSpace(info.SHA256)) {
			return "", fmt.Errorf("original_evidence_hash_mismatch: %s", name)
		}
	}
	return evidence.SHA256Bytes(raw), nil
}

// --- Catalog Binding, Model Metadata, Categories & SVGs ---

func parseBundleLabelParts(label string) (string, string) {
	raw := strings.TrimSpace(label)
	for _, sep := range []string{"·", "@"} {
		if suite, ver, ok := strings.Cut(raw, sep); ok {
			return strings.TrimSpace(suite), strings.TrimSpace(ver)
		}
	}
	return raw, ""
}

func normalizeSuiteName(raw string) string {
	base := strings.TrimSpace(raw)
	if base == "" {
		return ""
	}
	if _, ok := catalog.SupportedSuiteMajors()[base]; ok {
		return base
	}
	if mapped, ok := suiteAliases[base]; ok {
		return mapped
	}
	if entry := bundles.CatalogEntry(base); entry != nil {
		if name, _ := entry["name"].(string); strings.TrimSpace(name) != "" {
			return strings.TrimSpace(name)
		}
	}
	return base
}

func portableBase(raw string) string {
	norm := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/"), "/")
	return norm[strings.LastIndexByte(norm, '/')+1:]
}

func portableStem(raw string) string {
	base := portableBase(raw)
	if !strings.HasPrefix(base, ".") {
		if idx := strings.LastIndexByte(base, '.'); idx >= 0 {
			return base[:idx]
		}
	}
	return base
}

func safeModelSourceRef(candidates []string) string {
	for _, raw := range candidates {
		if text := strings.TrimSpace(raw); text != "" && !strings.EqualFold(text, "local") {
			if strings.ContainsAny(text, `/\`) {
				text = portableBase(text)
			}
			return truncateRunes(text, 320)
		}
	}
	return "local-model"
}

func ResolveCatalogBinding(candidates []string, explicitArtifactID, modelsDir string) (string, string, error) {
	var doc *catalog.RawCatalog
	if trimmed := strings.TrimSpace(modelsDir); trimmed != "" {
		var err error
		if doc, _, err = catalog.LoadFromDir(trimmed); err != nil {
			return "", "", err
		}
	} else {
		doc, _, _, _ = catalog.LoadBestCatalog()
	}
	known, byBase, ambiguous := map[string]bool{}, map[string]string{}, map[string]bool{}
	if doc != nil {
		for _, fam := range doc.Models {
			for _, art := range fam.Artifacts {
				if art.ID != "" {
					known[art.ID] = true
					for _, src := range []*catalog.RawSource{art.Sources.HF, art.Sources.ModelScope} {
						if src != nil && src.Path != "" {
							key := strings.ToLower(portableBase(src.Path))
							if prev, ok := byBase[key]; !ok {
								byBase[key] = art.ID
							} else if prev != art.ID {
								ambiguous[key] = true
							}
						}
					}
				}
			}
		}
		for k := range ambiguous {
			delete(byBase, k)
		}
	}
	if aid := strings.TrimSpace(explicitArtifactID); aid != "" {
		if known[aid] {
			return aid, "catalog_matched", nil
		}
		return aid, "unmatched_local", nil
	}
	for _, cand := range candidates {
		if text := strings.TrimSpace(cand); text != "" && !strings.EqualFold(text, "local") {
			if known[text] {
				return text, "catalog_matched", nil
			}
			if aid, ok := byBase[strings.ToLower(portableBase(text))]; ok {
				return aid, "catalog_matched", nil
			}
		}
	}
	fallback := safeModelSourceRef(candidates)
	return truncateRunes(cmp.Or(portableStem(fallback), fallback, "local-model"), 160), "unmatched_local", nil
}

type modelDescription struct{ title, quantization, publisher string }

func describeModel(candidates []string) modelDescription {
	trimExt := func(base string) string {
		for _, ext := range modelFileExts {
			if len(base) > len(ext) && strings.EqualFold(base[len(base)-len(ext):], ext) {
				return base[:len(base)-len(ext)]
			}
		}
		return base
	}
	hasDigit := func(s string) bool { return strings.IndexFunc(s, unicode.IsDigit) >= 0 }
	var desc modelDescription
	for _, raw := range candidates {
		text := strings.TrimSpace(raw)
		if text == "" || strings.EqualFold(text, "local") {
			continue
		}
		parts := strings.Split(strings.TrimRight(strings.ReplaceAll(text, `\`, "/"), "/"), "/")
		label := trimExt(parts[len(parts)-1])
		if !hasDigit(label) && len(parts) > 1 {
			if parent := trimExt(parts[len(parts)-2]); hasDigit(parent) {
				label = parent + " " + label
			}
		}
		if label != "" && (desc.title == "" || (hasDigit(label) && !hasDigit(desc.title)) || (hasDigit(label) == hasDigit(desc.title) && len([]rune(label)) > len([]rune(desc.title)))) {
			desc.title = label
		}
		if desc.quantization == "" {
			if m := quantTokenRe.FindStringSubmatch(portableBase(text)); m != nil {
				desc.quantization = strings.ToUpper(m[1])
				if lower := strings.ToLower(m[1]); strings.HasSuffix(lower, "bit") {
					desc.quantization = strings.ReplaceAll(lower, "-", "")
				}
			}
		}
		if desc.publisher == "" && repoRefRe.MatchString(text) {
			desc.publisher, _, _ = strings.Cut(text, "/")
		}
	}
	return modelDescription{truncateRunes(desc.title, 160), truncateRunes(desc.quantization, 64), truncateRunes(desc.publisher, 120)}
}

func roundCategoryPassRate(passed, total int) float64 {
	return math.Round(float64(passed)/float64(total)*10000) / 10000
}

func sanitizeCategoryScores(in map[string]CategoryScore, complete bool) map[string]CategoryScore {
	if !complete || len(in) == 0 {
		return nil
	}
	out := make(map[string]CategoryScore, min(len(in), 16))
	for _, rawKey := range slices.Sorted(maps.Keys(in)) {
		key, sc := strings.TrimSpace(rawKey), in[rawKey]
		if !categoryScoreKeyRE.MatchString(key) || sc.Passed < 0 || sc.Total < 1 || sc.Total > 100000 || sc.Passed > sc.Total {
			continue
		}
		if _, exists := out[key]; !exists && len(out) >= 16 {
			break
		}
		out[key] = CategoryScore{Passed: sc.Passed, Total: sc.Total, PassRate: roundCategoryPassRate(sc.Passed, sc.Total)}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func selectSubmissionSVGs(outputs []analysis.SVGRequestOutput) []SubmissionSVG {
	var out []SubmissionSVG
	seen := map[string]bool{}
	for _, item := range outputs {
		if len(out) == maxSubmissionSVGs {
			break
		}
		if item.Status == "ok" && item.SVG != nil && *item.SVG != "" && len(*item.SVG) <= maxSubmissionSVGBytes &&
			submissionSVGCaseIDRe.MatchString(item.CaseID) && !seen[item.CaseID] {
			seen[item.CaseID] = true
			out = append(out, SubmissionSVG{CaseID: item.CaseID, SVG: *item.SVG})
		}
	}
	return out
}

func SharesSVG(bundleLabel string) bool {
	suite, _ := parseBundleLabelParts(bundleLabel)
	return normalizeSuiteName(suite) == svgSuite
}

func ShareableSVGCount(bundleLabel string, outputs []analysis.SVGRequestOutput) int {
	if !SharesSVG(bundleLabel) {
		return 0
	}
	return len(selectSubmissionSVGs(outputs))
}

// --- Shared Projection Pipeline (Disk + Studio + WorkspaceDB) ---

func NoteUnits(s string) int {
	units := 0
	for _, r := range strings.TrimSpace(s) {
		if r >= 0x10000 {
			units += 2
		} else {
			units++
		}
	}
	return units
}

func validateVisibilityAndNote(opts ProjectOptions) (string, string, error) {
	vis := cmp.Or(opts.Visibility, "public")
	if vis != "public" && vis != "anonymous" {
		return "", "", fmt.Errorf("visibility must be 'public' or 'anonymous'")
	}
	trimmed := strings.TrimSpace(opts.Note)
	if opts.TruncateNote {
		var out strings.Builder
		units := 0
		for _, r := range trimmed {
			n := 1
			if r >= 0x10000 {
				n = 2
			}
			if units+n > MaxNoteUnits {
				break
			}
			out.WriteRune(r)
			units += n
		}
		return vis, out.String(), nil
	}
	if NoteUnits(trimmed) > MaxNoteUnits {
		return "", "", fmt.Errorf("note must be at most %d UTF-16 code units", MaxNoteUnits)
	}
	return vis, trimmed, nil
}

func derefStr(p *string) string {
	if p != nil {
		return *p
	}
	return ""
}

func StudioRunInputFromReportRun(r reporting.StudioRun) StudioRunInput {
	in := StudioRunInput{
		Diagnostic: r.Diagnostic, Model: r.Model, BundleLabel: r.Facets.BundleLabel,
		EngineAdapter: r.Profile.Engine.Adapter, EngineFamily: derefStr(r.Profile.Engine.Family), EngineBackend: r.Profile.Engine.Backend,
		MachineCPU: derefStr(r.Profile.Machine.CPU), MachineGPU: derefStr(r.Profile.Machine.GPU),
		MachineMemoryTotalBytes: r.Profile.Machine.MemoryTotalBytes,
		QualityComplete:         r.Dashboard.Quality.Complete, QualityNumerator: r.Dashboard.Quality.Numerator,
		QualityDenominator: r.Dashboard.Quality.Denominator, SampledPeakRSSBytes: r.Dashboard.SampledPeakRSSBytes,
		SampledPeakGPUBytes: r.Dashboard.SampledPeakGPUMemoryBytes, LatencyP50Ms: r.Dashboard.Latency.P50,
		LatencyP95Ms: r.Dashboard.Latency.P95, ContextSize: r.ContextSize,
	}
	if r.Dashboard.Throughput != nil {
		in.DecodeTokensPerSecond, in.OutputTokensPerSecond = r.Dashboard.Throughput.DecodeTokensPerSecond, r.Dashboard.Throughput.OutputTokensPerSecond
	}
	if len(r.Dashboard.Categories) > 0 {
		cats := make(map[string]CategoryScore, len(r.Dashboard.Categories))
		for _, c := range r.Dashboard.Categories {
			if c.Rate.Numerator != nil && c.Rate.Denominator != nil && *c.Rate.Denominator >= 1 && *c.Rate.Numerator >= 0 && *c.Rate.Numerator <= *c.Rate.Denominator {
				cats[c.ID] = CategoryScore{Passed: int(*c.Rate.Numerator), Total: int(*c.Rate.Denominator), PassRate: roundCategoryPassRate(int(*c.Rate.Numerator), int(*c.Rate.Denominator))}
			}
		}
		if len(cats) > 0 {
			in.CategoryScores = cats
		}
	}
	return in
}

func readInputsDoc(runDir, key string) json.RawMessage {
	raw, err := os.ReadFile(filepath.Join(runDir, "inputs.json"))
	if err != nil {
		return nil
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(raw, &top) != nil {
		return nil
	}
	if docsRaw, ok := top["documents"]; ok {
		var nested map[string]json.RawMessage
		if json.Unmarshal(docsRaw, &nested) == nil && len(nested) > 0 {
			top = nested
		}
	}
	entry := top[key]
	var wrapper struct{ Payload json.RawMessage }
	if len(entry) > 0 && json.Unmarshal(entry, &wrapper) == nil && len(wrapper.Payload) > 0 && string(wrapper.Payload) != "null" {
		return wrapper.Payload
	}
	return entry
}

func scanRunJSONL(runDir, name string, fn func(line []byte) bool) error {
	rc, _, err := evidence.OpenLog(runDir, name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer rc.Close()
	r := bufio.NewReaderSize(rc, 64*1024)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if len(line) > 0 {
			if fn(bytes.TrimRight(line, "\r\n")) {
				return nil
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
	}
}

func readRunScorerVersion(runDir, fallback string) (string, error) {
	var d struct {
		DefinitionVersions struct{ Scoring string } `json:"definition_versions"`
	}
	if runRaw := readInputsDoc(runDir, "run"); len(runRaw) > 0 && json.Unmarshal(runRaw, &d) == nil && strings.TrimSpace(d.DefinitionVersions.Scoring) != "" {
		return strings.TrimSpace(d.DefinitionVersions.Scoring), nil
	}
	found := ""
	if err := scanRunJSONL(runDir, "events.jsonl", func(line []byte) bool {
		var ev struct {
			EventType string `json:"event_type"`
			Data      struct {
				ScorerVersion string `json:"scorer_version"`
			} `json:"data"`
		}
		if (bytes.Contains(line, []byte(`"score"`)) || bytes.Contains(line, []byte(`"request_scored"`))) && json.Unmarshal(line, &ev) == nil && (ev.EventType == "score" || ev.EventType == "request_scored") {
			found = strings.TrimSpace(ev.Data.ScorerVersion)
			return found != ""
		}
		return false
	}); err != nil {
		return "", fmt.Errorf("read_run_scorer_version: %w", err)
	}
	return cmp.Or(found, strings.TrimSpace(fallback), "phase2.v3"), nil
}

func collectNonEmpty(items ...string) []string {
	var out []string
	for _, s := range items {
		if t := strings.TrimSpace(s); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func finiteFloat(v *float64, positiveOnly bool) *float64 {
	if v != nil && !math.IsNaN(*v) && !math.IsInf(*v, 0) && (*v > 0 || (!positiveOnly && *v >= 0)) {
		f := *v
		return &f
	}
	return nil
}

func nonNegativeBytes(v *float64) *int64 {
	if f := finiteFloat(v, false); f != nil && *f < math.MaxInt64 {
		n := int64(*f)
		return &n
	}
	return nil
}

func extractSpeed(decodeTPS, outputTPS *float64) (string, *float64) {
	if f := finiteFloat(decodeTPS, true); f != nil {
		return "decode_tps", f
	}
	if f := finiteFloat(outputTPS, true); f != nil {
		return "output_tps", f
	}
	return "decode_tps", nil
}

func extractQuality(rawPassed, rawTotal *int64, complete bool) (*int, *int, *float64) {
	if !complete || (rawPassed != nil && (*rawPassed < 0 || *rawPassed > math.MaxInt)) ||
		(rawTotal != nil && (*rawTotal <= 0 || *rawTotal > math.MaxInt)) ||
		(rawPassed != nil && rawTotal != nil && *rawPassed > *rawTotal) {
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
	if passed != nil && total != nil {
		r := math.RoundToEven(float64(*passed)/float64(*total)*1e6) / 1e6
		return passed, total, &r
	}
	return passed, total, nil
}

func formatHardwareLabel(gpu, cpu, ramLabel string, memBytes *int64, profileHWLabel string) string {
	g, c, ram := strings.TrimSpace(gpu), strings.TrimSpace(cpu), strings.TrimSpace(ramLabel)
	if g != "" && c != "" && (strings.EqualFold(g, c) || (len(g) > 4 && strings.EqualFold(g[len(g)-4:], " gpu") && strings.EqualFold(strings.TrimSpace(g[:len(g)-4]), c))) {
		g = ""
	}
	if ram == "" && memBytes != nil && *memBytes > 0 {
		ram = fmt.Sprintf("%dGB", (*memBytes+(1<<29))/(1<<30))
	}
	return truncateRunes(cmp.Or(strings.Join(collectNonEmpty(g, c, ram), " · "), strings.TrimSpace(profileHWLabel), "Unknown Hardware"), 160)
}

func extractEnvironmentGPU(raw json.RawMessage) string {
	if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		var decoded any
		if json.Unmarshal(trimmed, &decoded) == nil {
			return analysis.EnvironmentGPUSummary(decoded)
		}
	}
	return ""
}

type fallbackEnvPayload struct {
	CPUModel         string          `json:"cpu_model"`
	MemoryTotalBytes *int64          `json:"memory_total_bytes"`
	GPU              json.RawMessage `json:"gpu"`
	RAMLabel         string          `json:"ram_label"`
}

func backfillStudioRunHardware(runDir string, in *StudioRunInput) {
	gpu, cpu, ram := strings.TrimSpace(in.MachineGPU), strings.TrimSpace(in.MachineCPU), strings.TrimSpace(in.MachineRAMLabel)
	missingMem := ram == "" && (in.MachineMemoryTotalBytes == nil || *in.MachineMemoryTotalBytes <= 0)
	if runDir == "" || (gpu != "" && cpu != "" && !missingMem) {
		return
	}
	var fbCPU, fbGPU, fbRAM string
	var fbMem *int64
	found := false
	pick := func(e fallbackEnvPayload) bool {
		if c, m, g, r := strings.TrimSpace(e.CPUModel), e.MemoryTotalBytes, extractEnvironmentGPU(e.GPU), strings.TrimSpace(e.RAMLabel); c != "" || m != nil || g != "" || r != "" {
			fbCPU, fbMem, fbGPU, fbRAM, found = c, m, g, r, true
			return true
		}
		return false
	}
	_ = scanRunJSONL(runDir, "observations.jsonl", func(line []byte) bool {
		var obs struct {
			Kind, Stage string
			Payload     fallbackEnvPayload
		}
		if json.Unmarshal(line, &obs) == nil && obs.Kind == "environment" && obs.Stage == "start" {
			pick(obs.Payload)
		}
		return false
	})
	if !found {
		_ = scanRunJSONL(runDir, "environment.jsonl", func(line []byte) bool {
			var env struct {
				fallbackEnvPayload
				Snapshot, Payload *fallbackEnvPayload
			}
			return json.Unmarshal(line, &env) == nil && slices.ContainsFunc([]*fallbackEnvPayload{env.Snapshot, &env.fallbackEnvPayload, env.Payload}, func(c *fallbackEnvPayload) bool { return c != nil && pick(*c) })
		})
	}
	in.MachineGPU, in.MachineCPU = cmp.Or(gpu, fbGPU), cmp.Or(cpu, fbCPU)
	if missingMem {
		in.MachineRAMLabel, in.MachineMemoryTotalBytes = fbRAM, fbMem
	}
}

func buildSubmission(
	manifestSHA, runDir string, in StudioRunInput, extraModelCandidates []string,
	exactPeakMem, exactPeakGPU *int64, preloadedSVGs []SubmissionSVG,
	visibility, note string, opts ProjectOptions,
) (SubmissionPayload, error) {
	if in.Diagnostic {
		return SubmissionPayload{}, fmt.Errorf("diagnostic_run_not_eligible")
	}
	rawSuite, bver := parseBundleLabelParts(in.BundleLabel)
	if bundles.IsExternalName(rawSuite) || strings.HasPrefix(strings.ToLower(strings.TrimSpace(rawSuite)), bundles.ExternalPrefix) {
		return SubmissionPayload{}, fmt.Errorf("external_extension_not_submittable: suite %s", strings.TrimSpace(rawSuite))
	}
	suite := normalizeSuiteName(rawSuite)
	wantMajor, ok := catalog.SupportedSuiteMajors()[suite]
	if major, _, _ := strings.Cut(bver, "."); !ok || major != wantMajor {
		return SubmissionPayload{}, fmt.Errorf("unsupported_suite_or_bundle_version: %s@%s", suite, bver)
	}
	var cfg frozenConfigPayload
	if runDir != "" {
		if raw := readInputsDoc(runDir, "config"); len(raw) == 0 || json.Unmarshal(raw, &cfg) != nil {
			if raw, err := os.ReadFile(filepath.Join(runDir, "config.json")); err == nil {
				_ = json.Unmarshal(raw, &cfg)
			}
		}
	}
	modelCandidates := append(append(collectNonEmpty(cfg.Model.ArtifactID, cfg.Model.LocalPath, cfg.Model.Path, cfg.Model.Repo), extraModelCandidates...), collectNonEmpty(in.Model, cfg.Model.DisplayName)...)
	boundID, confidence, err := ResolveCatalogBinding(modelCandidates, opts.ArtifactID, opts.ModelsDir)
	if err != nil {
		return SubmissionPayload{}, err
	}
	reasoning := "off"
	for _, raw := range []string{in.ReasoningMode, cfg.Generation.ReasoningMode} {
		if m := strings.ToLower(strings.TrimSpace(raw)); m == "on" || m == "off" {
			reasoning = m
			break
		}
	}
	scorerVer := cmp.Or(strings.TrimSpace(in.ScorerVersion), "phase2.v3")
	if runDir != "" {
		var err error
		scorerVer, err = readRunScorerVersion(runDir, in.ScorerVersion)
		if err != nil {
			return SubmissionPayload{}, err
		}
	}
	if bundles.IsExternalName(scorerVer) || strings.HasPrefix(strings.ToLower(strings.TrimSpace(scorerVer)), bundles.ExternalPrefix) {
		return SubmissionPayload{}, fmt.Errorf("external_extension_not_submittable: scorer %s", scorerVer)
	}
	speedMetric, speedTPS := extractSpeed(in.DecodeTokensPerSecond, in.OutputTokensPerSecond)
	passed, total, passRate := extractQuality(in.QualityNumerator, in.QualityDenominator, in.QualityComplete)
	peakMem, peakGPU := cmp.Or(exactPeakMem, nonNegativeBytes(in.SampledPeakRSSBytes)), cmp.Or(exactPeakGPU, nonNegativeBytes(in.SampledPeakGPUBytes))
	ctx := in.ContextSize
	if ctx == nil || *ctx < 1 {
		ctx = cfg.Conditions.ContextSize
	}
	if ctx != nil && *ctx < 1 {
		ctx = nil
	}
	svgOutputs := preloadedSVGs
	if suite == svgSuite && preloadedSVGs == nil && runDir != "" {
		data, err := analysis.ReadTrial(runDir, analysis.ReadTrialOptions{})
		if err != nil {
			return SubmissionPayload{}, fmt.Errorf("svg_outputs_unavailable: %w", err)
		}
		svgOutputs = selectSubmissionSVGs(analysis.InspectSVGRequests(data))
	} else if suite != svgSuite {
		svgOutputs = nil
	}
	hwLabel := formatHardwareLabel(in.MachineGPU, in.MachineCPU, in.MachineRAMLabel, in.MachineMemoryTotalBytes, in.ProfileHardwareLabel)
	desc := describeModel(modelCandidates)
	engineName := truncateRunes(cmp.Or(strings.TrimSpace(in.EngineFamily), strings.TrimSpace(in.EngineAdapter), "unknown"), 64)
	launchCfg := SanitizeLaunchConfig(in.LaunchConfig)
	if launchCfg == nil {
		launchCfg = BuildLaunchConfigFromRunEngineWithTuning(engineName, cfg.Engine.Command, cfg.Engine.StartupArgs, cfg.Engine.PolystrataConfigPath, ctx, cfg.Engine.Tuning)
	}
	return SubmissionPayload{
		SchemaVersion: SubmissionSchemaVersion, SourceManifestSHA256: manifestSHA,
		ArtifactID: boundID, ModelSourceRef: safeModelSourceRef(modelCandidates),
		ModelTitle: desc.title, ModelQuantization: desc.quantization, ModelPublisher: desc.publisher,
		BindingConfidence: confidence,
		Engine:            engineName,
		Backend:           truncateRunes(cmp.Or(strings.TrimSpace(in.EngineBackend), "unknown"), 64),
		Suite:             suite, BundleVersion: bver, ScorerVersion: scorerVer, ReasoningMode: reasoning,
		SpeedMetric: speedMetric, SpeedTPS: speedTPS, Passed: passed, Total: total, PassRate: passRate,
		CategoryScores: sanitizeCategoryScores(in.CategoryScores, in.QualityComplete),
		PeakMemBytes:   peakMem, PeakGPUMemBytes: peakGPU,
		DecodeTPS: finiteFloat(in.DecodeTokensPerSecond, true), OutputTPS: finiteFloat(in.OutputTokensPerSecond, true),
		LatencyP50Ms: finiteFloat(in.LatencyP50Ms, false), LatencyP95Ms: finiteFloat(in.LatencyP95Ms, false),
		ContextSize: ctx, HardwareLabel: hwLabel, HardwareClass: NormalizeHardwareClass(hwLabel),
		Visibility: visibility, Note: note, SVGOutputs: svgOutputs, LaunchConfig: launchCfg,
	}, nil
}

func loadStudioRunFromDisk(runDir string) (StudioRunInput, error) {
	if studioPath := filepath.Join(runDir, "report", "studio.json"); fileio.IsRegularFile(studioPath) {
		raw, err := os.ReadFile(studioPath)
		if err != nil {
			return StudioRunInput{}, err
		}
		var doc struct{ Runs []json.RawMessage }
		if err := json.Unmarshal(raw, &doc); err != nil {
			return StudioRunInput{}, err
		}
		if len(doc.Runs) > 0 && bytes.HasPrefix(bytes.TrimSpace(doc.Runs[0]), []byte("{")) {
			var run reporting.StudioRun
			if err := json.Unmarshal(doc.Runs[0], &run); err != nil {
				return StudioRunInput{}, err
			}
			return StudioRunInputFromReportRun(run), nil
		}
	}
	doc, err := reporting.BuildStudioReport([]string{runDir})
	if err != nil {
		return StudioRunInput{}, err
	}
	rep, err := reporting.StudioReportFromMap(doc)
	if err != nil || len(rep.Runs) == 0 {
		return StudioRunInput{}, fmt.Errorf("missing_studio_report")
	}
	return StudioRunInputFromReportRun(rep.Runs[0]), nil
}

// ProjectAgentInteractionRun verifies a sealed agent-interaction run directory via
// agentbench.AnalyzeRun (fail-closed) and builds a SubmissionPayload matching website-2's contract.
func ProjectAgentInteractionRun(runDir string, opts ProjectOptions) (SubmissionPayload, error) {
	visibility, note, err := validateVisibilityAndNote(opts)
	if err != nil {
		return SubmissionPayload{}, err
	}
	res, err := agentbench.AnalyzeRun(runDir)
	if err != nil {
		return SubmissionPayload{}, err
	}
	if res == nil || res.ReadState != agentbench.ReadStateReadable || !res.Sealed || res.ManifestSHA256 == nil || !store.IsValidHexSHA256(*res.ManifestSHA256) {
		return SubmissionPayload{}, fmt.Errorf("run_not_sealed")
	}
	metrics := res.ToCommunityMetrics()
	if metrics == nil || res.Agent == nil || strings.TrimSpace(res.Agent.ID) == "" {
		return SubmissionPayload{}, fmt.Errorf("agent_metrics_missing")
	}
	agentID := strings.TrimSpace(res.Agent.ID)
	metrics.AgentID = agentID

	var modelDisplay, servedModel string
	if res.Model != nil {
		modelDisplay = strings.TrimSpace(res.Model.DisplayName)
		servedModel = strings.TrimSpace(res.Model.ServedModel)
	}
	modelCandidates := collectNonEmpty(opts.ArtifactID, modelDisplay, servedModel)
	boundID, confidence, err := ResolveCatalogBinding(modelCandidates, opts.ArtifactID, opts.ModelsDir)
	if err != nil {
		return SubmissionPayload{}, err
	}
	desc := describeModel(modelCandidates)

	var engAdapter string
	if res.Engine != nil {
		engAdapter = strings.TrimSpace(res.Engine.Adapter)
	}
	engName := strings.TrimSpace(opts.Engine)
	if engName == "" {
		engName = engine.CanonicalID(engAdapter)
	}
	if engName == "" {
		engName = cmp.Or(engAdapter, "unknown")
	}
	engName = truncateRunes(engName, 64)
	backend := truncateRunes(cmp.Or(strings.TrimSpace(opts.Backend), "unknown"), 64)

	reasoning := "off"
	if m := strings.ToLower(strings.TrimSpace(opts.ReasoningMode)); m == "on" || m == "off" {
		reasoning = m
	}

	var passed, total *int
	var passRate *float64
	if res.Verification != nil && res.Verification.TotalCount > 0 && res.Verification.PassedCount >= 0 && res.Verification.PassedCount <= res.Verification.TotalCount {
		p, t := res.Verification.PassedCount, res.Verification.TotalCount
		r := math.RoundToEven(float64(p)/float64(t)*1e6) / 1e6
		passed, total, passRate = &p, &t, &r
	}

	decodeTPS := finiteFloat(metrics.DecodeTPSMedian, true)
	latP50 := finiteFloat(metrics.WarmTTFTP50MS, false)
	latP95 := finiteFloat(metrics.WarmTTFTP95MS, false)
	if latP50 != nil && latP95 != nil && *latP95 < *latP50 {
		v := *latP50
		latP95 = &v
	}

	var ctxSize *int64
	if res.Scenario != nil && res.Scenario.ContextTier >= 1 {
		c := res.Scenario.ContextTier
		ctxSize = &c
	} else if metrics.ContextTier >= 1 {
		c := metrics.ContextTier
		ctxSize = &c
	}

	var peakMem, peakGPU *int64
	if res.Resources != nil {
		peakMem = nonNegInt64Ptr(res.Resources.PeakRSSBytes)
		peakGPU = nonNegInt64Ptr(res.Resources.PeakVRAMBytes)
	}

	hwLabel := formatHardwareLabel("", "", "", nil, opts.HardwareLabel)
	agentIDCopy := agentID
	return SubmissionPayload{
		SchemaVersion:        SubmissionSchemaVersion,
		SourceManifestSHA256: strings.ToLower(strings.TrimSpace(*res.ManifestSHA256)),
		ArtifactID:           boundID,
		ModelSourceRef:       safeModelSourceRef(modelCandidates),
		ModelTitle:           desc.title,
		ModelQuantization:    desc.quantization,
		ModelPublisher:       desc.publisher,
		BindingConfidence:    confidence,
		Engine:               engName,
		Backend:              backend,
		Suite:                agentbench.SuiteID,
		BundleVersion:        agentbench.BundleVersion,
		ScorerVersion:        "phase2.v3",
		ReasoningMode:        reasoning,
		SpeedMetric:          "decode_tps",
		SpeedTPS:             decodeTPS,
		Passed:               passed,
		Total:                total,
		PassRate:             passRate,
		PeakMemBytes:         peakMem,
		PeakGPUMemBytes:      peakGPU,
		DecodeTPS:            decodeTPS,
		OutputTPS:            nil,
		LatencyP50Ms:         latP50,
		LatencyP95Ms:         latP95,
		ContextSize:          ctxSize,
		HardwareLabel:        hwLabel,
		HardwareClass:        NormalizeHardwareClass(hwLabel),
		Visibility:           visibility,
		Note:                 note,
		AgentID:              &agentIDCopy,
		AgentMetrics:         metrics,
	}, nil
}

func isAgentInteractionRunDir(runDir string) bool {
	_, _, m, err := readAndParseManifest(runDir)
	return err == nil && m.Kind == agentbench.ManifestKind
}

func projectVerifiedRun(runDir string, preloaded *StudioRunInput, opts ProjectOptions) (SubmissionPayload, error) {
	if preloaded != nil && preloaded.Diagnostic {
		return SubmissionPayload{}, fmt.Errorf("diagnostic_run_not_eligible")
	}
	if preloaded == nil && isAgentInteractionRunDir(runDir) {
		return ProjectAgentInteractionRun(runDir, opts)
	}
	visibility, note, err := validateVisibilityAndNote(opts)
	if err != nil {
		return SubmissionPayload{}, err
	}
	manifestSHA, err := VerifyManifestAndHash(runDir)
	if err != nil {
		return SubmissionPayload{}, err
	}
	if wdb, rec, closeFn, found := findSealedStoreRun(context.Background(), opts.WorkspaceDB, runDir, opts.RunID); found {
		defer closeFn()
		if rec.Diagnostic {
			return SubmissionPayload{}, fmt.Errorf("diagnostic_run_not_eligible")
		}
		if rec.TelemetryIndexed {
			return ProjectStoreRun(context.Background(), wdb, rec.RunID, opts)
		}
		manifestSHA, preloaded = rec.RunDigest, nil
	}
	var in StudioRunInput
	if preloaded != nil {
		in = *preloaded
	} else if in, err = loadStudioRunFromDisk(runDir); err != nil {
		return SubmissionPayload{}, err
	}
	backfillStudioRunHardware(runDir, &in)
	return buildSubmission(manifestSHA, runDir, in, nil, nil, nil, nil, visibility, note, opts)
}

func ProjectStudioRun(runDir string, in StudioRunInput, opts ProjectOptions) (SubmissionPayload, error) {
	return projectVerifiedRun(runDir, &in, opts)
}

func ProjectRunDir(runDir string, opts ProjectOptions) (SubmissionPayload, error) {
	return projectVerifiedRun(runDir, nil, opts)
}

// --- WorkspaceDB Projection & Share Digest ---

func ResolveRunShareDigest(ctx context.Context, wsDB *store.WorkspaceDB, runDir, runID string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	trimmedDir := strings.TrimSpace(runDir)
	if trimmedDir != "" && !strings.HasPrefix(trimmedDir, "db://") && !fileio.ExistsLstat(filepath.Join(trimmedDir, "manifest.json")) {
		return ManifestSHA256(trimmedDir)
	}
	if _, rec, closeFn, found := findSealedStoreRun(ctx, wsDB, trimmedDir, runID); found {
		defer closeFn()
		if rec.Diagnostic {
			return "", fmt.Errorf("diagnostic_run_not_eligible")
		}
		return rec.RunDigest, nil
	}
	if trimmedDir == "" {
		return "", fmt.Errorf("missing_run_dir")
	}
	return ManifestSHA256(trimmedDir)
}

func findSealedStoreRun(ctx context.Context, provided *store.WorkspaceDB, runDir, runID string) (*store.WorkspaceDB, store.RunRecord, func(), bool) {
	if provided != nil {
		if rec, found, err := lookupSealedStoreRun(ctx, provided, runDir, runID); err == nil && found {
			return provided, rec, func() {}, true
		}
	}
	wsDir := discoverOwningWorkspaceDir(runDir)
	if wsDir == "" || (provided != nil && provided.DB() != nil && canonicalDirPath(filepath.Dir(provided.DB().Path())) == canonicalDirPath(wsDir)) {
		return nil, store.RunRecord{}, func() {}, false
	}
	wdb, err := store.OpenWorkspaceDB(wsDir, store.OpenOptions{RootDir: wsDir, AllowDeleteFallback: true})
	if err != nil {
		return nil, store.RunRecord{}, func() {}, false
	}
	if rec, found, err := lookupSealedStoreRun(ctx, wdb, runDir, runID); err == nil && found {
		return wdb, rec, func() { _ = wdb.Close() }, true
	}
	_ = wdb.Close()
	return nil, store.RunRecord{}, func() {}, false
}

func lookupSealedStoreRun(ctx context.Context, wdb *store.WorkspaceDB, runDir, runID string) (store.RunRecord, bool, error) {
	canonDir := canonicalDirPath(runDir)
	for _, p := range collectNonEmpty(canonDir, filepath.Clean(strings.TrimSpace(runDir))) {
		if p != "." {
			if rec, found, err := wdb.GetRunByPath(ctx, p); err != nil {
				return store.RunRecord{}, false, err
			} else if found {
				return rec, rec.Sealed && store.IsValidHexSHA256(rec.RunDigest), nil
			}
		}
	}
	if trimmedID := strings.TrimSpace(runID); trimmedID != "" {
		if cand, ok, err := wdb.GetRun(ctx, trimmedID); err != nil {
			return store.RunRecord{}, false, err
		} else if ok && (canonDir == "" || strings.HasPrefix(cand.RunPath, "db://") || canonicalDirPath(cand.RunPath) == canonDir) {
			return cand, cand.Sealed && store.IsValidHexSHA256(cand.RunDigest), nil
		}
	}
	return store.RunRecord{}, false, nil
}

func discoverOwningWorkspaceDir(runDir string) string {
	for cur, i := canonicalDirPath(runDir), 0; i < 4 && cur != "" && filepath.Dir(cur) != cur; i++ {
		cur = filepath.Dir(cur)
		prepPath := filepath.Join(cur, "preparation.json")
		if fileio.IsRegularNonSymlink(prepPath) && fileio.IsRegularNonSymlink(filepath.Join(cur, store.WorkspaceDBFileName)) {
			var doc struct{ Kind string }
			if raw, err := os.ReadFile(prepPath); err == nil && json.Unmarshal(raw, &doc) == nil && doc.Kind == "community_init.v1" {
				return cur
			}
		}
	}
	return ""
}

func canonicalDirPath(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" || strings.HasPrefix(trimmed, "db://") {
		return ""
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return filepath.Clean(trimmed)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	return filepath.Clean(abs)
}

func unmarshalNonEmptyJSON(s string, dst any) {
	if t := strings.TrimSpace(s); t != "" && t != "{}" {
		_ = json.Unmarshal([]byte(t), dst)
	}
}

func nonNegInt64Ptr(p *int64) *int64 {
	if p == nil || *p < 0 {
		return nil
	}
	v := *p
	return &v
}

func ProjectStoreRun(ctx context.Context, wsDB *store.WorkspaceDB, runID string, opts ProjectOptions) (SubmissionPayload, error) {
	if wsDB == nil {
		return SubmissionPayload{}, fmt.Errorf("missing_workspace_db")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	visibility, note, err := validateVisibilityAndNote(opts)
	if err != nil {
		return SubmissionPayload{}, err
	}
	run, found, err := wsDB.GetRun(ctx, runID)
	switch {
	case err != nil:
		return SubmissionPayload{}, err
	case !found:
		return SubmissionPayload{}, fmt.Errorf("run_not_found")
	case !run.Sealed || !store.IsValidHexSHA256(run.RunDigest):
		return SubmissionPayload{}, fmt.Errorf("run_not_sealed")
	case run.Diagnostic:
		return SubmissionPayload{}, fmt.Errorf("diagnostic_run_not_eligible")
	}
	bundleID, bundleVer := strings.TrimSpace(run.BundleID), strings.TrimSpace(run.BundleVersion)
	if bundleVer == "" && run.BundleSHA256 != "" {
		if bRec, ok, bErr := wsDB.GetBundle(ctx, run.BundleSHA256); bErr == nil && ok {
			bundleID, bundleVer = cmp.Or(bundleID, strings.TrimSpace(bRec.BundleID)), strings.TrimSpace(bRec.Version)
		}
	}
	if bundleVer == "" {
		if rawSuite, parsedVer := parseBundleLabelParts(bundleID); parsedVer != "" {
			bundleID, bundleVer = rawSuite, parsedVer
		}
	}
	suite := normalizeSuiteName(bundleID)
	var indexedCats map[string]CategoryScore
	unmarshalNonEmptyJSON(run.CategoryScoresJSON, &indexedCats)
	indexedCats = sanitizeCategoryScores(indexedCats, true)
	var cases []store.RunCaseRecord
	if suite == svgSuite || finiteFloat(run.LatencyP50MS, false) == nil || len(indexedCats) == 0 {
		if cases, err = wsDB.ListRunCases(ctx, runID, store.Budget{}); err != nil {
			return SubmissionPayload{}, err
		}
	}
	var cfg frozenConfigPayload
	unmarshalNonEmptyJSON(run.ConfigSnapshotJSON, &cfg)
	var envSnap struct {
		fallbackEnvPayload
		GPUModel      string `json:"gpu_model"`
		GPUName       string `json:"gpu_name"`
		MemTotalBytes *int64 `json:"mem_total_bytes"`
	}
	unmarshalNonEmptyJSON(run.EnvSnapshotJSON, &envSnap)
	memTotal := cmp.Or(envSnap.MemoryTotalBytes, envSnap.MemTotalBytes)
	qualityComplete := run.Completeness == "complete" && !run.Diagnostic && (run.Kind == "" || run.Kind == "run" || run.Kind == "agent_interaction") && run.Relation != "resume" && run.ValidCases > 0
	var qNum, qDen *int64
	if qualityComplete {
		n, d := run.PassedCases, run.ValidCases
		qNum, qDen = &n, &d
	}
	latP50, latP95 := finiteFloat(run.LatencyP50MS, false), finiteFloat(run.LatencyP95MS, false)
	if latP50 == nil && len(cases) > 0 {
		latP50, latP95 = storeCasesLatency(cases)
	}
	ctxSize := cfg.Conditions.ContextSize
	if run.ContextSize > 0 {
		v := run.ContextSize
		ctxSize = &v
	}
	var svgs []SubmissionSVG
	if suite == svgSuite {
		outputs := make([]analysis.SVGRequestOutput, 0, len(cases))
		for _, rc := range cases {
			if rc.Category == "svg" {
				insp := scoring.InspectSVGContent(rc.ResponseText)
				outputs = append(outputs, analysis.SVGRequestOutput{CaseID: rc.CaseID, Status: insp.Status, SVG: insp.SVG, Bytes: insp.Bytes})
			}
		}
		svgs = selectSubmissionSVGs(outputs)
	}
	cats := indexedCats
	if !qualityComplete {
		cats = nil
	} else if len(cats) == 0 {
		cats = extractStoreCategoryScores(cases)
	}
	engineName := cmp.Or(strings.TrimSpace(run.EngineFamily), strings.TrimSpace(cfg.Engine.Family), strings.TrimSpace(run.EngineName), strings.TrimSpace(cfg.Engine.Adapter))
	in := StudioRunInput{
		Diagnostic: run.Diagnostic, Model: run.ModelName, BundleLabel: suite + " · " + bundleVer,
		ScorerVersion: cmp.Or(strings.TrimSpace(run.ScorerVersion), scoring.ScorerVersion),
		ReasoningMode: cmp.Or(run.ReasoningMode, cfg.Generation.ReasoningMode),
		EngineFamily:  cmp.Or(strings.TrimSpace(run.EngineFamily), strings.TrimSpace(cfg.Engine.Family)),
		EngineAdapter: cmp.Or(strings.TrimSpace(run.EngineName), strings.TrimSpace(cfg.Engine.Adapter)),
		EngineBackend: cmp.Or(strings.TrimSpace(run.Backend), strings.TrimSpace(cfg.Engine.Backend), strings.TrimSpace(opts.Backend)),
		MachineGPU:    cmp.Or(extractEnvironmentGPU(envSnap.GPU), strings.TrimSpace(envSnap.GPUModel), strings.TrimSpace(envSnap.GPUName)),
		MachineCPU:    envSnap.CPUModel, MachineRAMLabel: envSnap.RAMLabel, MachineMemoryTotalBytes: memTotal,
		ProfileHardwareLabel:  opts.HardwareLabel,
		DecodeTokensPerSecond: run.DecodeTPS, OutputTokensPerSecond: run.OutputTPS,
		QualityComplete: qualityComplete, QualityNumerator: qNum, QualityDenominator: qDen, CategoryScores: cats,
		LatencyP50Ms: latP50, LatencyP95Ms: latP95, ContextSize: ctxSize,
		LaunchConfig: BuildLaunchConfigFromRunEngineWithTuning(engineName, cfg.Engine.Command, cfg.Engine.StartupArgs, cfg.Engine.PolystrataConfigPath, ctxSize, cfg.Engine.Tuning),
	}
	extraCands := collectNonEmpty(cfg.Model.ArtifactID, cfg.Model.LocalPath, cfg.Model.Path, cfg.Model.Repo, run.ModelPath, run.ModelName, cfg.Model.DisplayName)
	sub, err := buildSubmission(run.RunDigest, "", in, extraCands, nonNegInt64Ptr(run.PeakMemoryBytes), nonNegInt64Ptr(run.PeakGPUMemoryBytes), svgs, visibility, note, opts)
	if err != nil {
		return SubmissionPayload{}, err
	}
	if suite == agentbench.SuiteID || run.IsAgentBench {
		aid := strings.TrimSpace(run.AgentID)
		var am agentbench.CommunityAgentMetrics
		if strings.TrimSpace(run.AgentMetricsJSON) != "" && strings.TrimSpace(run.AgentMetricsJSON) != "{}" {
			if err := json.Unmarshal([]byte(run.AgentMetricsJSON), &am); err != nil {
				return SubmissionPayload{}, fmt.Errorf("agent_metrics_invalid: %w", err)
			}
		} else {
			return SubmissionPayload{}, fmt.Errorf("agent_metrics_missing")
		}
		if aid == "" {
			aid = strings.TrimSpace(am.AgentID)
		}
		if aid == "" {
			return SubmissionPayload{}, fmt.Errorf("agent_id_missing")
		}
		am.AgentID = aid
		sub.AgentID = &aid
		sub.AgentMetrics = &am
	} else {
		sub.AgentID = nil
		sub.AgentMetrics = nil
	}
	return sub, nil
}

func extractStoreCategoryScores(cases []store.RunCaseRecord) map[string]CategoryScore {
	if len(cases) == 0 {
		return nil
	}
	groups := map[string]CategoryScore{}
	for _, rc := range cases {
		if !scoredCategories[rc.Category] {
			continue
		}
		if rc.ExecutionState != "completed" && rc.ExecutionState != "failed" {
			return nil
		}
		g := groups[rc.Category]
		g.Total++
		if rc.ExecutionState == "completed" {
			if rc.QualityState != "pass" && rc.QualityState != "fail" {
				return nil
			}
			if rc.QualityState == "pass" {
				g.Passed++
			}
		}
		groups[rc.Category] = g
	}
	return sanitizeCategoryScores(groups, true)
}

func storeCasesLatency(cases []store.RunCaseRecord) (*float64, *float64) {
	var vals []float64
	for _, rc := range cases {
		if rc.ExecutionState == "completed" {
			if f := finiteFloat(rc.DurationMS, false); f != nil {
				vals = append(vals, *f)
			} else if rc.TSendNS != nil && rc.TTerminalNS != nil && *rc.TTerminalNS >= *rc.TSendNS {
				vals = append(vals, float64(*rc.TTerminalNS-*rc.TSendNS)/1e6)
			}
		}
	}
	if len(vals) == 0 {
		return nil, nil
	}
	dist := analysis.Distribution(vals)
	toPtr := func(k string) *float64 {
		if f, ok := dist[k].(float64); ok {
			return finiteFloat(&f, false)
		}
		return nil
	}
	return toPtr("p50"), toPtr("p95")
}
