package catalog

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"inferyard/internal/bundles"
	"inferyard/internal/evidence"
)

const defaultEvidenceScorerVersion = "phase2.v3"

var (
	validEvidenceBackends = map[string]bool{"metal": true, "cuda": true, "hip": true, "cpu": true}
	validEvidenceEngines  = map[string]bool{
		"llama-cpp": true, "mlx-lm": true, "vllm": true, "omlx": true,
		"ninfer": true, "strata": true, "strata-poly": true,
	}
	evidenceEngineAliases = map[string]string{
		"llama-cpp": "llama-cpp", "llama.cpp": "llama-cpp", "llama_cpp": "llama-cpp",
		"llama_server_v1": "llama-cpp", "prism_llama_server_v1": "llama-cpp",
		"llama_cpp_b11146_v1": "llama-cpp", "ik-llama": "llama-cpp",
		"mlx-lm": "mlx-lm", "mlx_lm": "mlx-lm", "mlx_lm_v1": "mlx-lm",
		"vllm": "vllm", "vllm-metal": "vllm", "vllm_v1": "vllm",
		"omlx": "omlx", "omlx_v1": "omlx",
		"ninfer": "ninfer", "strata": "strata",
		"polystrata": "strata-poly", "strata-poly": "strata-poly",
	}
)

// ImportEvidenceOptions configures ImportEvidence.
type ImportEvidenceOptions struct {
	ModelsDir  string
	ArtifactID string
	Now        func() time.Time
}

// EvidenceRejection describes one skipped or rejected trial/run during evidence import.
type EvidenceRejection struct {
	ArtifactID string `json:"artifact_id"`
	Reason     string `json:"reason"`
}

// ImportEvidenceResult mirrors the return payload of ImportEvidence.
type ImportEvidenceResult struct {
	Imported    []string            `json:"imported"`
	Rejected    []EvidenceRejection `json:"rejected"`
	EvidenceDir string              `json:"evidence_dir"`
}

type extractedEvidenceRecord struct {
	artifactID string
	entry      map[string]any
}

// EvidenceSuiteVersion resolves the bundle name or ID in a Studio report label.
func EvidenceSuiteVersion(label string) (string, string) {
	base, version, _ := strings.Cut(label, "·")
	entry := bundles.CatalogEntry(strings.TrimSpace(base))
	return strings.TrimSpace(asString(entry["name"])), strings.TrimSpace(version)
}

func defaultBundleVersion(suite string) string {
	_, _, doc, err := bundles.ResolveSpec(suite)
	if err != nil || doc == nil {
		return ""
	}
	return firstTrimmedStr(doc["version"])
}

func firstTrimmedStr(values ...any) string {
	for _, v := range values {
		if s, ok := v.(string); ok {
			if t := strings.TrimSpace(s); t != "" {
				return t
			}
		}
	}
	return ""
}

func normalizeEvidenceEngine(candidates ...any) string {
	for _, raw := range candidates {
		if raw == nil {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(fmt.Sprint(raw)))
		if mapped, ok := evidenceEngineAliases[key]; ok {
			return mapped
		}
		if validEvidenceEngines[key] {
			return key
		}
	}
	return ""
}

func resolveEvidenceBackend(raw any, engine string) string {
	text := ""
	if raw != nil {
		text = strings.ToLower(strings.TrimSpace(fmt.Sprint(raw)))
	}
	if text == "rocm" {
		text = "hip"
	}
	if validEvidenceBackends[text] {
		return text
	}
	if engine == "mlx-lm" || engine == "omlx" {
		return "metal"
	}
	return ""
}

func normalizeReasoningMode(candidates ...any) string {
	for _, raw := range candidates {
		if raw == nil {
			continue
		}
		if t := strings.ToLower(strings.TrimSpace(fmt.Sprint(raw))); t == "off" || t == "on" {
			return t
		}
	}
	return ""
}

func optPosFloat64(v any) *float64 {
	if f, ok := optFloat64(v); ok && f > 0 {
		return &f
	}
	return nil
}

func optNonNegFloat64(v any) *float64 {
	if f, ok := optFloat64(v); ok && f >= 0 {
		return &f
	}
	return nil
}

func round2(v float64) float64 { return math.RoundToEven(v*100) / 100 }

func extractEvidenceSpeed(record map[string]any) (*float64, string) {
	custom := firstNonEmpty(firstTrimmedStr(record["speed_metric"]), "output_tps")
	for _, c := range []struct{ key, metric string }{
		{"decode_tokens_per_second", "decode_tps"}, {"decode_tps", "decode_tps"},
		{"output_tokens_per_second", "output_tps"}, {"output_tps", "output_tps"},
		{"speed_tps", custom}, {"tokens_per_second", "output_tps"},
	} {
		if val := optPosFloat64(record[c.key]); val != nil {
			if c.metric == "decode_tps" {
				return val, "decode_tps"
			}
			return val, "output_tps"
		}
	}
	return nil, "output_tps"
}

type reportMetricCandidates struct {
	gpuBytes, decodeTPS, outputTPS, latencyP50, latencyP95, contextSize []any
}

func firstValid[T any](candidates []any, parse func(any) *T) *T {
	for _, c := range candidates {
		if v := parse(c); v != nil {
			return v
		}
	}
	return nil
}

func addReportMetricFields(fields map[string]any, c reportMetricCandidates) {
	if v := firstValid(c.gpuBytes, optNonNegFloat64); v != nil && *v < math.MaxInt64 {
		fields["peak_gpu_mem_bytes"] = int64(*v)
	}
	if v := firstValid(c.decodeTPS, optPosFloat64); v != nil {
		fields["decode_tps"] = round2(*v)
	}
	if v := firstValid(c.outputTPS, optPosFloat64); v != nil {
		fields["output_tps"] = round2(*v)
	}
	if v := firstValid(c.latencyP50, optNonNegFloat64); v != nil {
		fields["latency_p50_ms"] = round2(*v)
	}
	if v := firstValid(c.latencyP95, optNonNegFloat64); v != nil {
		fields["latency_p95_ms"] = round2(*v)
	}
	if v := firstValid(c.contextSize, func(raw any) *int64 {
		if n := optInt64(raw); n != nil && *n >= 1 {
			return n
		}
		return nil
	}); v != nil {
		fields["context_size"] = *v
	}
}

func catalogHasArtifact(catalogDoc map[string]any, artifactID string) bool {
	for _, fam := range mapSlice(catalogDoc["models"]) {
		for _, art := range mapSlice(fam["artifacts"]) {
			if asString(art["id"]) == artifactID {
				return true
			}
		}
	}
	return false
}

func anyStringSliceEqual(a, b any) bool {
	toStrings := func(v any) ([]string, bool) {
		switch x := v.(type) {
		case []string:
			return x, true
		case []any:
			out := make([]string, len(x))
			for i, item := range x {
				s, ok := item.(string)
				if !ok {
					return nil, false
				}
				out[i] = s
			}
			return out, true
		}
		return nil, false
	}
	sa, okA := toStrings(a)
	sb, okB := toStrings(b)
	if !okA || !okB || len(sa) != len(sb) {
		return false
	}
	for i := range sa {
		if sa[i] != sb[i] {
			return false
		}
	}
	return true
}

func upsertEvidenceEntry(entries []map[string]any, newEntry map[string]any) []map[string]any {
	for i, existing := range entries {
		if asString(existing["engine"]) == asString(newEntry["engine"]) &&
			anyStringSliceEqual(existing["backends"], newEntry["backends"]) &&
			asString(existing["suite"]) == asString(newEntry["suite"]) &&
			asString(existing["reasoning_mode"]) == asString(newEntry["reasoning_mode"]) {
			entries[i] = newEntry
			return entries
		}
	}
	return append(entries, newEntry)
}

// ImportEvidence verifies and imports benchmark evidence from matrix-summary.json or studio.json.
func ImportEvidence(reportPath string, opts ImportEvidenceOptions) (ImportEvidenceResult, error) {
	if reportPath == "" {
		return ImportEvidenceResult{}, &evidence.ContractError{Field: "report", Reason: "import-evidence requires --report"}
	}
	modelsDir := firstNonEmpty(opts.ModelsDir, FindRepoModelsDir())
	if modelsDir == "" {
		return ImportEvidenceResult{}, fmt.Errorf("model catalog directory not found")
	}
	reportBytes, err := os.ReadFile(reportPath)
	if err != nil {
		return ImportEvidenceResult{}, err
	}
	reportDoc, err := decodeJSONObjectUseNumber(reportBytes)
	if err != nil {
		return ImportEvidenceResult{}, fmt.Errorf("parse report %s: %w", reportPath, err)
	}
	catBytes, err := os.ReadFile(filepath.Join(modelsDir, "catalog.json"))
	if err != nil {
		return ImportEvidenceResult{}, err
	}
	catalogDoc, err := decodeJSONObjectUseNumber(catBytes)
	if err != nil {
		return ImportEvidenceResult{}, fmt.Errorf("parse catalog.json: %w", err)
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	accepted, rejected := extractTrialsFromReport(reportDoc, filepath.Dir(reportPath), opts.ArtifactID, nowFn)
	evDir := filepath.Join(modelsDir, "evidence")
	if err := os.MkdirAll(evDir, 0o755); err != nil {
		return ImportEvidenceResult{}, err
	}
	evSchema, err := compiledEvidenceSchema()
	if err != nil {
		return ImportEvidenceResult{}, err
	}
	imported := []string{}
	if rejected == nil {
		rejected = []EvidenceRejection{}
	}
	for _, item := range accepted {
		aid := item.artifactID
		if !catalogHasArtifact(catalogDoc, aid) {
			rejected = append(rejected, EvidenceRejection{ArtifactID: aid, Reason: "unknown_artifact_id"})
			continue
		}
		evFile := filepath.Join(evDir, aid+".json")
		entries := []map[string]any{}
		if isRegularFile(evFile) {
			rawEv, err := os.ReadFile(evFile)
			if err != nil {
				return ImportEvidenceResult{}, err
			}
			existingDoc, err := decodeJSONObjectUseNumber(rawEv)
			if err != nil {
				return ImportEvidenceResult{}, err
			}
			entries = mapSlice(existingDoc["entries"])
		}
		evDoc := map[string]any{
			"schema_version": 1, "definition": "model-evidence.v1",
			"artifact_id": aid, "entries": upsertEvidenceEntry(entries, item.entry),
		}
		if normDoc, err := normalizeJSONValue(evDoc); err != nil || evSchema.Validate(normDoc) != nil {
			rejected = append(rejected, EvidenceRejection{ArtifactID: aid, Reason: "invalid_evidence_schema"})
			continue
		}
		encoded, err := marshalIndentedJSON(evDoc)
		if err != nil {
			return ImportEvidenceResult{}, err
		}
		if err := writeFileAtomic(evFile, encoded); err != nil {
			return ImportEvidenceResult{}, err
		}
		imported = append(imported, aid)
	}
	return ImportEvidenceResult{Imported: imported, Rejected: rejected, EvidenceDir: evDir}, nil
}
