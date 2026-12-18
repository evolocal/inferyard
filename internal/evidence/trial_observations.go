package evidence

// Observation retrieves the payload map for (kind, stage, key), or (nil, nil) if absent.
func (t *TrialEvidence) Observation(kind, stage, key string) (map[string]any, error) {
	rec, err := t.observations.Get(kind, stage, key)
	if err != nil || rec == nil {
		return nil, err
	}
	return rec.Payload, nil
}

// HasObservation reports whether an observation exists for (kind, stage, key).
func (t *TrialEvidence) HasObservation(kind, stage, key string) (bool, error) {
	obs, err := t.Observation(kind, stage, key)
	return obs != nil, err
}

// ObservationKeys returns keys (or empty string markers for keyless kinds) present for kind/stage.
func (t *TrialEvidence) ObservationKeys(kind, stage string) ([]string, error) {
	probeKey := ""
	if kind == "native_clean_receipt" {
		probeKey = "query"
	}
	if err := ValidateObservationQuery(kind, stage, probeKey); err != nil {
		return nil, err
	}
	if err := t.observations.Scan(); err != nil {
		return nil, err
	}
	var keys []string
	for _, rec := range t.observations.records {
		if rec.Kind == kind && (stage == "" || rec.Stage == stage) {
			keys = append(keys, rec.Key)
		}
	}
	return keys, nil
}

// ObservationsByKind returns all observation entries matching kind.
func (t *TrialEvidence) ObservationsByKind(kind string) ([]ObservationEntry, error) {
	if _, ok := ObservationStages[kind]; !ok {
		return nil, NewEvidenceError("invalid_observation_query")
	}
	if err := t.observations.Scan(); err != nil {
		return nil, err
	}
	var out []ObservationEntry
	for _, rec := range t.observations.records {
		if rec.Kind == kind {
			out = append(out, rec)
		}
	}
	return out, nil
}

// AllObservations returns all observations in sequence order.
func (t *TrialEvidence) AllObservations() ([]ObservationEntry, error) {
	return t.observations.Records()
}
