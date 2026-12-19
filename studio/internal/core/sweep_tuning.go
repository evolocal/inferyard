package core

import (
	"bufio"
	"cmp"
	"compress/gzip"
	"encoding/json"
	"errors"
	"inferyard/internal/analysis"
	"inferyard/internal/tuning"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func sweepItemFamily(rec SweepRecord, it SweepItem) string {
	return cmp.Or(strings.TrimSpace(it.Family), strings.TrimSpace(rec.Family))
}

func annotateSweepItemArgs(family string, it *SweepItem) {
	if it == nil {
		return
	}
	cls := tuning.ClassifyArgs(family, it.Request.ExtraArgs)
	it.Lossy = cls.Lossy
	it.LossyReasons = cls.Reasons
}

func resetSweepItemTuning(it *SweepItem) {
	if it == nil {
		return
	}
	it.ParamMismatchCount, it.ParamUnverifiedCount = 0, 0
	it.NoiseStatus, it.NoiseReasons = "", nil
	it.PairedFlips = nil
}

var (
	sweepReadTrialFunc    = analysis.ReadTrial
	sweepReadFileFallback = os.ReadFile
)

func (s *Service) collectSweepItemTuning(rec *SweepRecord, it *SweepItem) {
	s.collectSweepItemTuningWithReport(rec, it, nil)
}

func (s *Service) collectSweepItemTuningWithReport(rec *SweepRecord, it *SweepItem, rep *sweepReport) {
	if rec == nil || it == nil {
		return
	}
	family := sweepItemFamily(*rec, *it)
	annotateSweepItemArgs(family, it)
	it.ParamMismatchCount, it.ParamUnverifiedCount = 0, 0
	it.NoiseStatus, it.NoiseReasons = "", nil

	portInterfered := it.Exclusivity == ExclusivityExternal
	runPath := strings.TrimSpace(it.RunPath)
	if isLocalNode(rec.NodeID) {
		var startupObs map[string]any
		var mc map[string]any
		if rep != nil && rep.HasTuningSnapshot {
			startupObs = rep.StartupObs
			mc = rep.MeasurementContext
		} else if runPath != "" && isExistingDir(runPath) {
			if td, err := sweepReadTrialFunc(runPath, analysis.ReadTrialOptions{AllowUnsealed: true}); err == nil && td != nil {
				if td.Evidence != nil {
					if obs, oErr := td.Evidence.Observation("startup_parameters", "pre_idle", ""); oErr == nil && len(obs) > 0 {
						startupObs = obs
					}
				}
				if td.Summary != nil {
					if rawMC, ok := td.Summary["measurement_context"].(map[string]any); ok && len(rawMC) > 0 {
						mc = rawMC
					}
				}
			}
		}
		if len(startupObs) == 0 && runPath != "" && isExistingDir(runPath) {
			startupObs = readStartupParamsObservationFile(runPath)
		}
		if len(startupObs) > 0 {
			it.ParamMismatchCount, it.ParamUnverifiedCount = startupParamCounts(startupObs)
			cls := tuning.ClassifyObserved(family, it.Request.ExtraArgs, startupObs)
			it.Lossy = cls.Lossy
			it.LossyReasons = cls.Reasons
		}
		if len(mc) > 0 {
			s.applySweepMeasurementNoise(it, mc, portInterfered)
			return
		}
	}
	if portInterfered {
		s.applySweepMeasurementNoise(it, nil, true)
	}
}

func (s *Service) applySweepMeasurementNoise(it *SweepItem, mc map[string]any, portInterfered bool) {
	assessor := tuning.AssessNoise
	if s != nil && s.noiseAssessor != nil {
		assessor = s.noiseAssessor
	}
	applySweepMeasurementNoiseWith(it, mc, portInterfered, assessor)
}

func applySweepMeasurementNoise(it *SweepItem, mc map[string]any, portInterfered bool) {
	applySweepMeasurementNoiseWith(it, mc, portInterfered, tuning.AssessNoise)
}

func applySweepMeasurementNoiseWith(it *SweepItem, mc map[string]any, portInterfered bool, assessFn func(tuning.NoiseSignals) tuning.NoiseAssessment) {
	if it == nil {
		return
	}
	sig := tuning.NoiseSignalsFromMeasurementContext(mc)
	sig.PortInterfered = portInterfered
	assess := assessFn(sig)
	it.NoiseStatus, it.NoiseReasons = assess.Status, assess.Reasons
}

func isExistingDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func readStartupParamsObservationFile(runPath string) map[string]any {
	for _, candidate := range []struct {
		name string
		gz   bool
	}{
		{"observations.jsonl", false},
		{"observations.jsonl.gz", true},
	} {
		f, err := os.Open(filepath.Join(runPath, candidate.name))
		if err != nil {
			continue
		}
		obs := scanStartupParamsJSONL(f, candidate.gz)
		_ = f.Close()
		if len(obs) > 0 {
			return obs
		}
	}
	return nil
}

func scanStartupParamsJSONL(r io.Reader, compressed bool) map[string]any {
	if compressed {
		gz, err := gzip.NewReader(r)
		if err != nil {
			return nil
		}
		defer func() { _ = gz.Close() }()
		r = gz
	}
	br := bufio.NewReader(r)
	var matched map[string]any
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			var row map[string]any
			dec := json.NewDecoder(strings.NewReader(strings.TrimSpace(string(line))))
			dec.UseNumber()
			if dec.Decode(&row) == nil {
				kind, _ := row["kind"].(string)
				stage, _ := row["stage"].(string)
				if kind == "startup_parameters" && (stage == "pre_idle" || stage == "") {
					if payload, ok := row["payload"].(map[string]any); ok && len(payload) > 0 {
						matched = payload
					}
				}
			}
		}
		if errors.Is(err, io.EOF) || err != nil {
			break
		}
	}
	return matched
}

func startupParamCounts(obs map[string]any) (mismatch, unverified int) {
	if summary, ok := obs["summary"].(map[string]any); ok {
		m, okM := tuningInt(summary["mismatch_count"])
		u, okU := tuningInt(summary["unverified_count"])
		if okM || okU {
			return max(m, 0), max(u, 0)
		}
	}
	params, ok := obs["parameters"].(map[string]any)
	if !ok {
		return 0, 0
	}
	for _, raw := range params {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		switch entry["status"] {
		case "mismatch":
			mismatch++
		case "unverified":
			unverified++
		}
	}
	return mismatch, unverified
}

func tuningInt(raw any) (int, bool) {
	switch v := raw.(type) {
	case int:
		return v, true
	case int64:
		return int(v), true
	case int32:
		return int(v), true
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Trunc(v) != v {
			return 0, false
		}
		return int(v), true
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return int(n), true
		}
		if f, err := strconv.ParseFloat(v.String(), 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && math.Trunc(f) == f {
			return int(f), true
		}
	}
	return 0, false
}

func (s *Service) resolveSweepReportStudioPath(reportPath string) string {
	ref := strings.TrimSpace(reportPath)
	if ref == "" {
		return ""
	}
	if s != nil {
		if strings.HasPrefix(ref, remoteReportRefPrefix) {
			parts := strings.Split(strings.TrimPrefix(ref, remoteReportRefPrefix), "/")
			if len(parts) == 2 {
				if dir, apiErr := s.remoteReportDir(parts[0], parts[1], false); apiErr == nil {
					return filepath.Join(dir, "studio.json")
				}
			}
		} else if p, apiErr := s.resolveReportStudioJSON(ref); apiErr == nil {
			return p
		}
	}
	if info, err := os.Stat(ref); err == nil {
		if info.IsDir() {
			return filepath.Join(ref, "studio.json")
		}
		if strings.HasSuffix(strings.ToLower(ref), ".json") {
			return ref
		}
	}
	return ""
}

func sweepRunIndexByID(runIDs []string, runID string) int {
	want := strings.TrimSpace(runID)
	if want != "" {
		for i, id := range runIDs {
			if strings.TrimSpace(id) == want {
				return i
			}
		}
	}
	return 0
}

func selectSweepCaseQualities(runIDs []string, qualities []map[string]string, runID string) map[string]string {
	if len(qualities) == 0 {
		return nil
	}
	idx := sweepRunIndexByID(runIDs, runID)
	if idx < 0 || idx >= len(qualities) {
		return nil
	}
	return qualities[idx]
}

func parseLightSweepCaseQualities(raw []byte) ([]string, []map[string]string, bool) {
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil || doc == nil {
		return nil, nil, false
	}
	rawRuns, hasRuns := doc["runs"].([]any)
	if !hasRuns {
		return []string{""}, []map[string]string{tuning.CaseQualitiesFromStudioReport(doc, 0)}, true
	}
	runIDs := make([]string, len(rawRuns))
	qualities := make([]map[string]string, len(rawRuns))
	for i, item := range rawRuns {
		if run, ok := item.(map[string]any); ok {
			if src, ok := run["source"].(map[string]any); ok {
				if id, _ := src["run_id"].(string); id != "" {
					runIDs[i] = strings.TrimSpace(id)
				}
			}
		}
		qualities[i] = tuning.CaseQualitiesFromStudioReport(doc, i)
	}
	return runIDs, qualities, true
}

func (s *Service) readSweepItemCaseQualities(it SweepItem) map[string]string {
	studioPath := s.resolveSweepReportStudioPath(it.ReportPath)
	if studioPath == "" {
		return nil
	}
	cleanPath := reportCacheKey(studioPath)
	st, err := os.Stat(cleanPath)
	if err != nil || !st.Mode().IsRegular() {
		return nil
	}
	size, modTime := st.Size(), st.ModTime().UnixNano()
	if s != nil {
		s.caches.mu.Lock()
		if cached, ok := s.caches.sweepCaseQualities[cleanPath]; ok && cached.size == size && cached.modTime == modTime {
			s.caches.mu.Unlock()
			return selectSweepCaseQualities(cached.runIDs, cached.qualities, it.RunID)
		}
		if metaEntry, ok := s.caches.reportMetas[cleanPath]; ok && metaEntry.size == size && metaEntry.modTime == modTime {
			s.caches.mu.Unlock()
			return selectSweepCaseQualities(metaEntry.meta.runIDs, metaEntry.meta.caseQualities, it.RunID)
		}
		s.caches.mu.Unlock()
		if meta, _, loadErr := s.loadStudioReportMeta(cleanPath, st, true, false); loadErr == nil {
			return selectSweepCaseQualities(meta.runIDs, meta.caseQualities, it.RunID)
		}
	}
	raw, err := sweepReadFileFallback(cleanPath)
	if err != nil {
		return nil
	}
	runIDs, qualities, ok := parseLightSweepCaseQualities(raw)
	if !ok {
		return nil
	}
	if s != nil {
		s.caches.mu.Lock()
		if s.caches.sweepCaseQualities == nil {
			s.caches.sweepCaseQualities = map[string]cachedSweepCaseQualities{}
		} else if len(s.caches.sweepCaseQualities) >= maxCachedSweepCaseQuality {
			clear(s.caches.sweepCaseQualities)
		}
		s.caches.sweepCaseQualities[cleanPath] = cachedSweepCaseQualities{
			size: size, modTime: modTime, runIDs: runIDs, qualities: qualities,
		}
		s.caches.mu.Unlock()
	}
	return selectSweepCaseQualities(runIDs, qualities, it.RunID)
}

func singleSweepBaselineIndex(items []SweepItem, usable func(SweepItem) bool) (int, bool) {
	noArgsIdx, hasNoArgs := -1, false
	zeroIdx, hasZero := -1, false
	for _, it := range items {
		if !usable(it) {
			continue
		}
		noArgs := len(it.Request.ExtraArgs) == 0
		if it.Index == 0 && noArgs {
			return it.Index, true
		}
		if noArgs && (!hasNoArgs || it.Index < noArgsIdx) {
			noArgsIdx, hasNoArgs = it.Index, true
		}
		if it.Index == 0 {
			zeroIdx, hasZero = it.Index, true
		}
	}
	if hasNoArgs {
		return noArgsIdx, true
	}
	if hasZero {
		return zeroIdx, true
	}
	return 0, false
}

func comboSweepBaselineIndex(items []SweepItem, target SweepItem, usable func(SweepItem) bool) (int, bool) {
	sameCombo := func(it SweepItem) bool {
		return it.Request.Engine == target.Request.Engine && it.Request.Model == target.Request.Model
	}
	if target.Parent != nil {
		for _, it := range items {
			if it.Index == *target.Parent && it.Index != target.Index && sameCombo(it) && usable(it) {
				return it.Index, true
			}
		}
	}
	if target.Round == sweepComboRound {
		return 0, false
	}
	bestR1, hasR1 := -1, false
	bestNoArgs, hasNoArgs := -1, false
	for _, it := range items {
		if it.Index == target.Index || !sameCombo(it) || !usable(it) {
			continue
		}
		if it.Round == sweepComboRound && (!hasR1 || it.Index < bestR1) {
			bestR1, hasR1 = it.Index, true
		}
		if len(it.Request.ExtraArgs) == 0 && (!hasNoArgs || it.Index < bestNoArgs) {
			bestNoArgs, hasNoArgs = it.Index, true
		}
	}
	if hasR1 {
		return bestR1, true
	}
	if hasNoArgs {
		return bestNoArgs, true
	}
	return 0, false
}

func (s *Service) refreshSweepPairedFlips(rec *SweepRecord) {
	if rec == nil || len(rec.Items) == 0 {
		return
	}
	casesByIndex := make(map[int]map[string]string, len(rec.Items))
	for _, it := range rec.Items {
		if it.Status != SweepItemDone {
			continue
		}
		if cases := s.readSweepItemCaseQualities(it); len(cases) > 0 {
			casesByIndex[it.Index] = cases
		}
	}
	usable := func(it SweepItem) bool {
		return it.Status == SweepItemDone && len(casesByIndex[it.Index]) > 0
	}
	if !rec.IsCombo() {
		baseIdx, hasBase := singleSweepBaselineIndex(rec.Items, usable)
		for i := range rec.Items {
			it := &rec.Items[i]
			if it.Status != SweepItemDone {
				continue
			}
			if !hasBase || it.Index == baseIdx {
				it.PairedFlips = nil
				continue
			}
			it.PairedFlips = tuning.ComputePairedFlips(casesByIndex[baseIdx], casesByIndex[it.Index])
		}
		return
	}
	for i := range rec.Items {
		it := &rec.Items[i]
		if it.Status != SweepItemDone {
			continue
		}
		baseIdx, hasBase := comboSweepBaselineIndex(rec.Items, *it, usable)
		if !hasBase || it.Index == baseIdx {
			it.PairedFlips = nil
			continue
		}
		it.PairedFlips = tuning.ComputePairedFlips(casesByIndex[baseIdx], casesByIndex[it.Index])
	}
}
