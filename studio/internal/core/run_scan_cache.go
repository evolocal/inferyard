package core

import (
	"cmp"
	"inferyard/internal/evidence"
	"os"
	"path/filepath"
	"strings"
)

type runScanSigs struct {
	inputsSig   fileStatSig
	manifestSig fileStatSig
	eventsSig   fileStatSig
}

func lstatEventsLogSig(dir string) (fileStatSig, error) {
	plainSig, plainErr := lstatSig(filepath.Join(dir, "events.jsonl"))
	if plainErr != nil {
		return fileStatSig{}, plainErr
	}
	gzSig, gzErr := lstatSig(filepath.Join(dir, "events.jsonl.gz"))
	if gzErr != nil {
		return fileStatSig{}, gzErr
	}
	if plainSig.exists && gzSig.exists {
		return fileStatSig{}, evidence.NewEvidenceError("mixed_evidence_layout")
	}
	if gzSig.exists {
		gzSig.compressed = true
		return gzSig, nil
	}
	if plainSig.exists {
		return plainSig, nil
	}
	return fileStatSig{}, nil
}

func (s *Service) lookupCachedRunScan(dir, batch string) (cachedRunScan, runScanSigs, bool, bool) {
	inSig, inErr := lstatSig(filepath.Join(dir, "inputs.json"))
	if inErr != nil || !inSig.exists || !inSig.regular {
		return cachedRunScan{}, runScanSigs{}, false, false
	}
	manSig, manErr := lstatSig(filepath.Join(dir, "manifest.json"))
	if manErr != nil || (manSig.exists && !manSig.regular) {
		return cachedRunScan{}, runScanSigs{}, false, false
	}
	evSig, evErr := lstatEventsLogSig(dir)
	if evErr != nil || (evSig.exists && !evSig.regular) {
		return cachedRunScan{}, runScanSigs{}, false, false
	}
	sigs := runScanSigs{inputsSig: inSig, manifestSig: manSig, eventsSig: evSig}
	s.caches.mu.Lock()
	entry, hit := s.caches.runs[dir]
	s.caches.mu.Unlock()
	if hit && entry.batchPath == batch && entry.inputsSig == inSig && entry.manifestSig == manSig && entry.eventsSig == evSig {
		return cloneCachedRunScan(entry), sigs, true, true
	}
	return cachedRunScan{}, sigs, false, true
}

func (s *Service) scanRunCached(dir, batch string) (cachedRunScan, bool) {
	entry, sigs, hit, valid := s.lookupCachedRunScan(dir, batch)
	if !valid {
		return cachedRunScan{}, false
	}
	if hit {
		return entry, true
	}
	return s.scanRunMiss(dir, batch, sigs)
}

func (s *Service) scanRunMiss(dir, batch string, sigs runScanSigs) (cachedRunScan, bool) {
	entry, _, ok := s.scanRunMissWithCfg(dir, batch, sigs)
	return entry, ok
}

func (s *Service) scanRunMissWithCfg(dir, batch string, sigs runScanSigs) (cachedRunScan, cachedRunInputs, bool) {
	r, err := evidence.ReadRun(dir, batch)
	if err != nil {
		return cachedRunScan{}, cachedRunInputs{}, false
	}
	in, ok := parseRunInputsFast(r.Inputs)
	if !ok {
		entry, ok := s.scanRunLegacy(r, dir, batch, sigs)
		return entry, cachedRunInputs{}, ok
	}
	cfgInfo := cachedRunInputs{
		engineFamily:  strings.TrimSpace(in.engineFamily.s),
		reasoningMode: in.reasoningMode,
		contextSize:   in.contextSize,
		modelPath:     cmp.Or(strings.TrimSpace(in.modelPath.s), strings.TrimSpace(in.modelName.s)),
	}
	s.primeRunInputsConfigCache(filepath.Join(dir, "inputs.json"), sigs.inputsSig, cfgInfo)
	if in.isContextSpeed {
		entry := cachedRunScan{
			batchPath: batch, inputsSig: sigs.inputsSig, manifestSig: sigs.manifestSig, eventsSig: sigs.eventsSig,
			isContextSpeed: true, id: r.ID, path: dir,
		}
		s.storeCachedRunScan(dir, entry)
		return entry, cfgInfo, true
	}
	ev, evErr := scanRunEventsFast(r.Path, in)
	if evErr != nil {
		return cachedRunScan{}, cachedRunInputs{}, false
	}
	resumableByEvents := in.selectionTotal != nil && ev.done < *in.selectionTotal
	if !resumableByEvents {
		resumableByEvents = ev.durationStarted && !ev.durationComplete
	}
	sealed := r.State == evidence.Sealed
	v := RunSummary{
		RunId: r.ID, Path: r.Path, Status: "partial", Sealed: sealed,
		StopReason: ev.stop, StartedAt: ev.started, FinishedAt: ev.finished,
		Relation: in.relation.ptr(), ParentRunId: in.parentRunID.ptr(),
		ModelName: in.modelName.ptr(), ModelPath: in.modelPath.ptr(),
		Engine: in.engine.ptr(), EngineFamily: in.engineFamily.ptr(),
		Backend: in.backend.ptr(), ServedModel: in.servedModel.ptr(),
		Bundle: in.bundleID.ptr(),
	}
	if r.BatchPath != "" {
		v.BatchId = ptr(filepath.Base(r.BatchPath))
	}
	if ev.stop != nil {
		if runCompleteFast(in.selectionTotal, ev.done, ev.cases, sealed, in, ev.stop) {
			v.Completeness = ptr("complete")
		} else {
			v.Completeness = ptr("incomplete")
		}
	}
	if score, hasScore := runScore(ev.cases, in.categories, str(v.Completeness) == "complete"); hasScore {
		v.Score = &score
	}
	entry := cachedRunScan{
		batchPath: batch, inputsSig: sigs.inputsSig, manifestSig: sigs.manifestSig, eventsSig: sigs.eventsSig,
		id: r.ID, path: r.Path, sealed: v.Sealed,
		trialID: in.trialID, relation: in.relation.s, parentRunID: in.parentRunID.s,
		planTrialIDs: in.planTrials, baseSummary: v, resumableByEvents: resumableByEvents,
	}
	s.storeCachedRunScan(dir, entry)
	return entry, cfgInfo, true
}

func (s *Service) scanRunLegacy(r evidence.Run, dir, batch string, sigs runScanSigs) (cachedRunScan, bool) {
	if evidence.IsContextSpeedRun(r.Inputs) {
		entry := cachedRunScan{
			batchPath: batch, inputsSig: sigs.inputsSig, manifestSig: sigs.manifestSig, eventsSig: sigs.eventsSig,
			isContextSpeed: true, id: r.ID, path: dir,
		}
		s.storeCachedRunScan(dir, entry)
		return entry, true
	}

	a := newAggregate(r.Inputs)
	rows, _, tailErr := evidence.TailLog(r.Path, "events.jsonl", evidence.Cursor{})
	if tailErr != nil && !os.IsNotExist(tailErr) {
		return cachedRunScan{}, false
	}
	a.events(rows)

	resumableByEvents := a.Progress.Total != nil && a.Progress.Done < *a.Progress.Total
	if !resumableByEvents {
		durationStarted, durationComplete := false, false
		for _, rec := range rows {
			if rec.EventType == "duration_started" {
				durationStarted = true
			} else if rec.EventType == "duration_closed" {
				durationComplete = str(text(obj(document(rec.Raw)["data"])["reason"])) == "duration_elapsed"
			}
		}
		resumableByEvents = durationStarted && !durationComplete
	}

	docs := obj(document(r.Inputs)["documents"])
	runDoc, configDoc, bundleDoc, planDoc := obj(obj(docs["run"])["payload"]), obj(obj(docs["config"])["payload"]), obj(obj(docs["bundle"])["payload"]), obj(obj(docs["plan"])["payload"])
	var planTrials []string
	if rawTrials, ok := planDoc["trials"].([]any); ok {
		planTrials = make([]string, 0, len(rawTrials))
		for _, tr := range rawTrials {
			planTrials = append(planTrials, str(text(obj(tr)["trial_id"])))
		}
	}

	modelDoc, engineDoc := obj(configDoc["model"]), obj(configDoc["engine"])
	v := RunSummary{
		RunId: r.ID, Path: r.Path, Status: "partial", Sealed: r.State == evidence.Sealed,
		StopReason: a.stop, StartedAt: a.started, FinishedAt: a.finished,
		Relation: text(runDoc["relation"]), ParentRunId: text(runDoc["parent_run_id"]),
		ModelName: text(modelDoc["display_name"]), ModelPath: text(modelDoc["local_path"]),
		Engine: text(engineDoc["adapter"]), EngineFamily: text(engineDoc["family"]),
		Backend: text(engineDoc["backend"]), ServedModel: text(engineDoc["served_model"]),
		Bundle: text(bundleDoc["bundle_id"]),
	}
	if r.BatchPath != "" {
		v.BatchId = ptr(filepath.Base(r.BatchPath))
	}
	if a.stop != nil {
		if runComplete(a.Progress, r, runDoc, a.stop) {
			v.Completeness = ptr("complete")
		} else {
			v.Completeness = ptr("incomplete")
		}
	}
	if score, ok := runScore(a.Progress.Cases, caseCategories(r.Inputs), str(v.Completeness) == "complete"); ok {
		v.Score = &score
	}
	entry := cachedRunScan{
		batchPath: batch, inputsSig: sigs.inputsSig, manifestSig: sigs.manifestSig, eventsSig: sigs.eventsSig,
		id: r.ID, path: r.Path, sealed: v.Sealed,
		trialID: str(text(runDoc["trial_id"])), relation: str(text(runDoc["relation"])), parentRunID: str(text(runDoc["parent_run_id"])),
		planTrialIDs: planTrials, baseSummary: v, resumableByEvents: resumableByEvents,
	}
	s.storeCachedRunScan(dir, entry)
	return entry, true
}

func (s *Service) storeCachedRunScan(dir string, entry cachedRunScan) {
	copied := cloneCachedRunScan(entry)
	s.caches.mu.Lock()
	defer s.caches.mu.Unlock()
	if s.caches.runs == nil {
		s.caches.runs = map[string]cachedRunScan{}
	} else if len(s.caches.runs) >= 2048 {
		clear(s.caches.runs)
	}
	s.caches.runs[dir] = copied
}
