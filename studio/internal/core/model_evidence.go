package core

import (
	"cmp"
	"encoding/json"
	"hash/fnv"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"inferyard/internal/catalog"
)

type EngineSpeedRecord struct {
	Measurement     *catalog.RawEvidence `json:"-"`
	binaryPath      string
	Engine          string   `json:"engine"`
	TokensPerSecond float64  `json:"tokens_per_second"`
	TTFTMs          *float64 `json:"ttft_ms,omitempty"`
	ReportRef       string   `json:"report_ref"`
	Exclusivity     string   `json:"exclusivity,omitempty"`
	CreatedAt       string   `json:"created_at,omitempty"`
}

type ModelEvidenceSummary struct {
	samples       []EngineSpeedRecord
	targetContext int64
	Model         string              `json:"model"`
	Best          *EngineSpeedRecord  `json:"best,omitempty"`
	ByEngine      []EngineSpeedRecord `json:"by_engine,omitempty"`
}

type modelEvidenceBucket struct {
	samples     []EngineSpeedRecord
	displayName string
	byEngine    map[string]EngineSpeedRecord
}

func recordModelEvidence(buckets map[string]*modelEvidenceBucket, modelKey, displayName, engineKey string, rec EngineSpeedRecord) {
	bucket, ok := buckets[modelKey]
	if !ok {
		bucket = &modelEvidenceBucket{displayName: displayName, byEngine: map[string]EngineSpeedRecord{}}
		buckets[modelKey] = bucket
	}
	bucket.samples = append(bucket.samples, rec)
	existing, exists := bucket.byEngine[engineKey]
	if !exists || rec.TokensPerSecond > existing.TokensPerSecond ||
		(rec.TokensPerSecond == existing.TokensPerSecond && rec.CreatedAt > existing.CreatedAt) {
		bucket.byEngine[engineKey] = rec
	}
}

func finalizeModelEvidenceBuckets(buckets map[string]*modelEvidenceBucket) map[string]ModelEvidenceSummary {
	out := make(map[string]ModelEvidenceSummary, len(buckets))
	for modelKey, bucket := range buckets {
		if len(bucket.byEngine) == 0 {
			continue
		}
		records := make([]EngineSpeedRecord, 0, len(bucket.byEngine))
		for _, rec := range bucket.byEngine {
			records = append(records, rec)
		}
		sort.SliceStable(records, func(i, j int) bool {
			if records[i].TokensPerSecond != records[j].TokensPerSecond {
				return records[i].TokensPerSecond > records[j].TokensPerSecond
			}
			return records[i].Engine < records[j].Engine
		})
		best := records[0]
		out[modelKey] = ModelEvidenceSummary{samples: bucket.samples, Model: bucket.displayName, Best: &best, ByEngine: records}
	}
	return out
}

func NormalizeModelEvidenceKey(model string) string {
	s := strings.TrimSpace(model)
	if s == "" {
		return ""
	}
	if filepath.IsAbs(s) || strings.HasPrefix(s, "~/") {
		s = filepath.Base(s)
	}
	return strings.TrimSpace(strings.TrimSuffix(strings.ToLower(s), ".gguf"))
}

func NormalizeEvidenceEngineKey(raw string) string {
	key, _ := normalizeEvidenceEngine(raw)
	return key
}

var evidenceEngineRules = []struct {
	key, display                 string
	tokens, binaryOnly, textOnly []string
}{
	{"polystrata", "PolyStrata", []string{"polystrata", "strata-poly"}, nil, nil},
	{"strata", "Strata", []string{"strata-q4-lite", "strata-v"}, []string{"/strata/"}, nil},
	{"ninfer", "NInfer", []string{"ninfer"}, nil, nil},
	{"kvmem", "KVMem", []string{"kvmem"}, nil, nil},
	{"llama.cpp", "llama.cpp", []string{"llama-server", "llama.cpp", "llama-cpp"}, nil, []string{"llama_cpp", "prism_llama_server_v1", "llama_cpp_b11146_v1", "llama"}},
	{"omlx", "oMLX", []string{"omlx"}, nil, nil},
	{"mlx-lm", "mlx-lm", []string{"mlx_lm", "mlx-lm"}, nil, []string{"mlx"}},
	{"vllm", "vLLM", []string{"vllm"}, nil, nil},
	{"ollama", "Ollama", []string{"ollama"}, nil, nil},
}

func matchEvidenceEngine(lower string, binaryPath bool) (string, string, bool) {
	if !binaryPath && lower == "strata" {
		return "strata", "Strata", true
	}
	for _, r := range evidenceEngineRules {
		if containsAnySub(lower, r.tokens...) || (binaryPath && containsAnySub(lower, r.binaryOnly...)) || (!binaryPath && containsAnySub(lower, r.textOnly...)) {
			return r.key, r.display, true
		}
	}
	return "", "", false
}

func normalizeEvidenceEngine(raw string) (key, display string) {
	s := strings.TrimSpace(raw)
	lower := strings.ToLower(s)
	if s == "" || lower == "local_openai_v1" {
		return "", ""
	}
	if k, d, ok := matchEvidenceEngine(lower, false); ok {
		return k, d
	}
	return lower, s
}

func engineFromReportProfile(eng ReportEngine) (key, display string) {
	if eng.Family != nil && strings.TrimSpace(*eng.Family) != "" {
		if k, d := normalizeEvidenceEngine(*eng.Family); k != "" {
			return k, d
		}
	}
	if eng.BinaryPath != nil && strings.TrimSpace(*eng.BinaryPath) != "" {
		trimmed := strings.TrimSpace(*eng.BinaryPath)
		if k, d, ok := matchEvidenceEngine(strings.ToLower(trimmed), true); ok {
			return k, d
		}
		if base := filepath.Base(strings.ReplaceAll(trimmed, "\\", "/")); base != "" && base != "." && base != "/" {
			return strings.ToLower(base), base
		}
	}
	return normalizeEvidenceEngine(eng.Adapter)
}

func ReportEngineDisplay(eng ReportEngine) string { _, d := engineFromReportProfile(eng); return d }

func (s *Service) ModelBenchmarkEvidence() map[string]ModelEvidenceSummary {
	_, summaries, apiErr := s.Reports()
	if apiErr != nil || len(summaries) == 0 {
		return map[string]ModelEvidenceSummary{}
	}
	history, _ := s.History()
	return s.ModelBenchmarkEvidenceWith(summaries, history)
}

func (s *Service) ModelBenchmarkEvidenceWith(summaries []ReportSummary, history RunHistoryResponse) map[string]ModelEvidenceSummary {
	if len(summaries) == 0 {
		return map[string]ModelEvidenceSummary{}
	}
	return s.modelBenchmarkEvidenceFromData(summaries, history, s.registry())
}

func (s *Service) modelBenchmarkEvidenceFromData(summaries []ReportSummary, history RunHistoryResponse, reg registryData) map[string]ModelEvidenceSummary {
	if len(summaries) == 0 {
		return map[string]ModelEvidenceSummary{}
	}
	runAliases, regAliases := buildRunModelKeyAliasesFromHistory(history), buildRegistryModelKeyAliases(reg)
	exclStore := s.loadExclusivityStore()
	var canonReportsRoot string
	if root := s.reportsRoot(s.userSettings()); root != nil {
		if resolved, err := canonical(*root); err == nil {
			canonReportsRoot = resolved
		}
	}

	buckets := map[string]*modelEvidenceBucket{}
	for _, summary := range summaries {
		if summary.Unreadable || summary.ReportId == "" {
			continue
		}
		var meta cachedStudioReportMeta
		loaded := false
		if canonReportsRoot != "" && !strings.ContainsAny(summary.ReportId, `/\`) && !strings.ContainsRune(summary.ReportId, 0) && summary.ReportId != "." && summary.ReportId != ".." {
			dir := filepath.Join(canonReportsRoot, summary.ReportId)
			studioPath := filepath.Join(dir, "studio.json")
			if isNonSymlinkDir(dir) {
				if st, err := os.Lstat(studioPath); err == nil && st.Mode().IsRegular() {
					if m, _, loadErr := s.loadStudioReportMeta(studioPath, st, true, true); loadErr == nil {
						meta, loaded = m, true
					}
				}
			}
		}
		if !loaded {
			m, err := s.reportMeta(summary.ReportId)
			if err != nil {
				continue
			}
			meta = m
		}
		for _, run := range meta.evidenceRuns {
			if !completeMeasurement(run) {
				continue
			}
			inputs := s.readRunInputsConfigCached(run.Source.Path, summary.Path)
			modelKeys := collectRunModelKeys(run, inputs.modelPath, runAliases, regAliases)
			rec, engineKey := measurementRecord(run, inputs, summary, exclStore)
			if engineKey == "" {
				continue
			}
			modelDisplay := strings.TrimSpace(run.Model)
			for _, modelKey := range modelKeys {
				recordModelEvidence(buckets, modelKey, modelDisplay, engineKey, rec)
			}
		}
	}
	return finalizeModelEvidenceBuckets(buckets)
}

func completeMeasurement(run ReportRun) bool {
	if run.Diagnostic || run.Summary.StopReason != "completed" || !run.Dashboard.Quality.Complete {
		return false
	}
	tp := run.Dashboard.Throughput
	return tp != nil && (validReportSpeed(tp.DecodeTokensPerSecond) || validReportSpeed(tp.OutputTokensPerSecond))
}

func validReportSpeed(speed *float64) bool {
	return speed != nil && *speed > 0 && !math.IsInf(*speed, 0)
}

func measurementRecord(run ReportRun, inputs cachedRunInputs, summary ReportSummary, store exclusivityStore) (EngineSpeedRecord, string) {
	key, display := normalizeEvidenceEngine(inputs.engineFamily)
	if key == "" {
		key, display = engineFromReportProfile(run.Profile.Engine)
	}
	m := localMeasurement(run, key, inputs)
	speed := m.OutputTPS
	if !validReportSpeed(speed) {
		speed = m.SpeedTPS
	}
	return EngineSpeedRecord{
		Engine: display, TokensPerSecond: *speed, ReportRef: summary.ReportId,
		binaryPath: str(run.Profile.Engine.BinaryPath), Measurement: m,
		Exclusivity: exclusivityFromStore(store, run.Source.RunID, summary.ReportId), CreatedAt: str(summary.ModifiedAt),
	}, key
}

func exclusivityFromStore(store exclusivityStore, runID, reportRef string) string {
	if runID != "" {
		if st, ok := store.Runs[runID]; ok && validExclusivityStatus(st) {
			return st
		}
	}
	if reportRef != "" {
		if st, ok := store.Reports[reportRef]; ok && validExclusivityStatus(st) {
			return st
		}
	}
	return ExclusivityUnknown
}

func buildRunModelKeyAliasesFromHistory(history RunHistoryResponse) map[string][]string {
	aliases := map[string][]string{}
	addRun := func(r RunSummary) {
		if r.RunId == "" {
			return
		}
		var keys []string
		for _, raw := range []string{str(r.ModelName), str(r.ModelPath)} {
			if k := NormalizeModelEvidenceKey(raw); k != "" {
				keys = append(keys, k)
			}
		}
		if len(keys) > 0 {
			aliases[r.RunId] = keys
		}
	}
	for _, b := range history.Batches {
		for _, r := range b.Runs {
			addRun(r)
		}
	}
	for _, r := range history.StandaloneRuns {
		addRun(r)
	}
	return aliases
}

func buildRegistryModelKeyAliases(reg registryData) map[string][]string {
	aliases := map[string][]string{}
	for _, entry := range reg.models {
		rawNames := []string{entry.model.Name, entry.displayName}
		if entry.path != "" {
			rawNames = append(rawNames, filepath.Base(entry.path))
		}
		if entry.rawPath != "" {
			rawNames = append(rawNames, filepath.Base(entry.rawPath))
		}
		seen, group := map[string]bool{}, []string{}
		for _, raw := range rawNames {
			if k := NormalizeModelEvidenceKey(raw); k != "" && !seen[k] {
				seen[k] = true
				group = append(group, k)
			}
		}
		if len(group) < 2 {
			continue
		}
		for _, k := range group {
			aliases[k] = append(aliases[k], group...)
		}
	}
	return aliases
}

func collectRunModelKeys(run ReportRun, inputsModelPath string, runAliases, regAliases map[string][]string) []string {
	seen, out := map[string]bool{}, []string{}
	add := func(k string) {
		if k != "" && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	add(NormalizeModelEvidenceKey(run.Model))
	if run.Source.RunID != "" {
		for _, k := range runAliases[run.Source.RunID] {
			add(k)
		}
	}
	if inputsModelPath != "" {
		add(NormalizeModelEvidenceKey(filepath.Base(inputsModelPath)))
		add(NormalizeModelEvidenceKey(inputsModelPath))
	}
	for i := 0; i < len(out); i++ {
		for _, alias := range regAliases[out[i]] {
			add(alias)
		}
	}
	return out
}

func readRunInputsConfig(path string) cachedRunInputs {
	var inputs cachedRunInputs
	raw, err := os.ReadFile(path)
	if err != nil {
		return inputs
	}
	var doc struct {
		Documents struct {
			Config struct {
				Payload struct {
					Engine struct {
						Family optString `json:"family"`
					} `json:"engine"`
					Generation struct {
						ReasoningMode optString `json:"reasoning_mode"`
					} `json:"generation"`
					Conditions struct {
						ContextSize *float64 `json:"context_size"`
					} `json:"conditions"`
					Model struct {
						LocalPath   optString `json:"local_path"`
						DisplayName optString `json:"display_name"`
					} `json:"model"`
				} `json:"payload"`
			} `json:"config"`
		} `json:"documents"`
		ModelPath string `json:"model_path"`
		Model     struct {
			Path string `json:"path"`
			Name string `json:"name"`
		} `json:"model"`
	}
	if json.Unmarshal(raw, &doc) == nil {
		cfg := doc.Documents.Config.Payload
		inputs.engineFamily = strings.TrimSpace(cfg.Engine.Family.s)
		inputs.reasoningMode = strings.TrimSpace(cfg.Generation.ReasoningMode.s)
		if cfg.Conditions.ContextSize != nil && int64(*cfg.Conditions.ContextSize) > 0 {
			inputs.contextSize = int64(*cfg.Conditions.ContextSize)
		}
		inputs.modelPath = cmp.Or(strings.TrimSpace(cfg.Model.LocalPath.s), strings.TrimSpace(cfg.Model.DisplayName.s))
		if inputs.modelPath == "" {
			inputs.modelPath = cmp.Or(strings.TrimSpace(doc.ModelPath), strings.TrimSpace(doc.Model.Path), doc.Model.Name)
		}
		return inputs
	}
	if cfg := payload(raw, "config"); cfg != nil {
		inputs.engineFamily = strings.TrimSpace(str(text(obj(cfg["engine"])["family"])))
		inputs.reasoningMode = strings.TrimSpace(str(text(obj(cfg["generation"])["reasoning_mode"])))
		if ctx := integer(obj(cfg["conditions"])["context_size"]); ctx != nil && *ctx > 0 {
			inputs.contextSize = *ctx
		}
		model := obj(cfg["model"])
		inputs.modelPath = cmp.Or(strings.TrimSpace(str(text(model["local_path"]))), strings.TrimSpace(str(text(model["display_name"]))))
	}
	return inputs
}

func bestSpeedFromEvidence(ev map[string]ModelEvidenceSummary, modelKey, engine string) (*EngineSpeedRecord, bool) {
	summary, ok := ev[modelKey]
	if !ok || summary.Best == nil {
		return nil, false
	}
	engineKey, _ := normalizeEvidenceEngine(engine)
	if engineKey == "" {
		best := *summary.Best
		return &best, true
	}
	for _, rec := range summary.ByEngine {
		if recKey, _ := normalizeEvidenceEngine(rec.Engine); recKey == engineKey {
			copied := rec
			return &copied, true
		}
	}
	return nil, false
}

func (s *Service) BestSpeedFor(model, engine string) (*EngineSpeedRecord, bool) {
	if modelKey := NormalizeModelEvidenceKey(model); modelKey != "" {
		return bestSpeedFromEvidence(s.ModelBenchmarkEvidence(), modelKey, engine)
	}
	return nil, false
}

// RecommendationFingerprint returns a content hash over all recommendation-relevant
// evidence records (including every sample used by RecommendationRecord, not just
// the per-engine fastest summary in ByEngine).
func (e ModelEvidenceSummary) RecommendationFingerprint() uint64 {
	h := fnv.New64a()
	fnvWriteStr(h, e.Model)
	fnvWriteU64(h, uint64(e.targetContext))
	hashRec := func(rec EngineSpeedRecord) {
		fnvWriteStr(h, rec.Engine)
		fnvWriteStr(h, rec.binaryPath)
		fnvWriteStr(h, rec.ReportRef)
		fnvWriteStr(h, rec.Exclusivity)
		fnvWriteStr(h, rec.CreatedAt)
		fnvWriteU64(h, math.Float64bits(rec.TokensPerSecond))
		if rec.Measurement != nil {
			fnvWriteStr(h, rec.Measurement.Suite)
			fnvWriteStr(h, rec.Measurement.MeasuredAt)
			for _, b := range rec.Measurement.Backends {
				fnvWriteStr(h, b)
			}
			if rec.Measurement.ContextSize != nil {
				fnvWriteU64(h, uint64(*rec.Measurement.ContextSize))
			}
			if rec.Measurement.SpeedTPS != nil {
				fnvWriteU64(h, math.Float64bits(*rec.Measurement.SpeedTPS))
			}
			if rec.Measurement.PassRate != nil {
				fnvWriteU64(h, math.Float64bits(*rec.Measurement.PassRate))
			}
		}
	}
	fnvWriteU64(h, uint64(len(e.samples)))
	for _, rec := range e.samples {
		hashRec(rec)
	}
	fnvWriteU64(h, uint64(len(e.ByEngine)))
	for _, rec := range e.ByEngine {
		hashRec(rec)
	}
	return h.Sum64()
}
