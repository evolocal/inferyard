package evidence

import "errors"

// LoadOptions configures LoadTrialEvidence behavior.
type LoadOptions struct {
	Projection    bool
	AllowUnsealed bool
}

// ConfigurationSource holds the original raw configuration input captured in a trial.
type ConfigurationSource struct {
	MediaType     string
	Data          []byte
	MissingReason string
}

// EngineCapabilities captures verified Prism engine identity and seal status.
type EngineCapabilities struct {
	PrismDefinition bool
	Sealed          bool
}

// Verified reports whether both Prism engine definition and seal are verified.
func (c EngineCapabilities) Verified() bool {
	return c.PrismDefinition && c.Sealed
}

// TrialEvidence provides a unified v1 + v2 domain view over physical trial evidence.
type TrialEvidence struct {
	root           string
	projection     bool
	layoutVersion  int
	reads          *TrialReads
	manifest       map[string]any
	inputs         map[string]any
	observations   *Observations
	prepared       *PreparedRequests
	containerTails map[string][]string
	limitations    []string
}

// LoadTrialEvidence opens and validates a layout-1 or layout-2 trial evidence directory.
func LoadTrialEvidence(root string, opts LoadOptions) (*TrialEvidence, error) {
	resolved, err := resolveExistingBase(root)
	if err != nil {
		return nil, NewEvidenceError("run_evidence_missing")
	}
	reads, err := NewTrialReads(resolved)
	if err != nil {
		return nil, err
	}
	return loadTrialEvidenceWithReads(resolved, reads, opts)
}

func loadTrialEvidenceWithReads(resolved string, reads *TrialReads, opts LoadOptions) (*TrialEvidence, error) {
	if err := reads.errors["manifest.json"]; err != nil {
		return nil, err
	}
	manifest := reads.manifest
	if manifest == nil && !opts.AllowUnsealed {
		return nil, NewEvidenceError("manifest_missing_unsealed_run")
	}
	if manifest != nil {
		if _, filesOk := asMap(manifest["files"]); !filesOk {
			return nil, NewEvidenceError("invalid_manifest")
		}
	}
	layoutVer, idErr := IdentifyLayout(reads)
	if idErr == nil && manifest != nil {
		idErr = RequireCore(manifest, "manifest")
	}
	if idErr != nil {
		var ufe *UnsupportedFormatError
		if errors.As(idErr, &ufe) && manifest != nil {
			if _, fErr := verifyManifestFilesObserved(resolved, manifest, false, reads.observedMap()); fErr != nil {
				return nil, fErr
			}
		}
		return nil, idErr
	}
	var limitations []string
	if manifest == nil {
		limitations = append(limitations, "manifest_missing_unsealed_run")
	} else {
		if err := ValidateManifestDocument(manifest); err != nil {
			return nil, NewEvidenceError("invalid_manifest")
		}
		if !opts.Projection {
			lims, err := verifyManifestFilesObserved(resolved, manifest, false, reads.observedMap())
			if err != nil {
				return nil, err
			}
			limitations = append(limitations, lims...)
		}
	}
	ev := &TrialEvidence{
		root:           resolved,
		projection:     opts.Projection,
		layoutVersion:  layoutVer,
		reads:          reads,
		manifest:       manifest,
		containerTails: map[string][]string{},
		limitations:    limitations,
	}
	if layoutVer == LayoutVersionV2 {
		inputsObj, err := reads.CheckedJSONObject("inputs.json")
		if err != nil {
			return nil, err
		}
		if err := ValidateInputsContainer(inputsObj); err != nil {
			return nil, err
		}
		ev.inputs = inputsObj
		if err := ev.checkSealed("inputs.json"); err != nil {
			return nil, err
		}
	}
	ev.observations = newObservations(ev)
	ev.prepared = newPreparedRequests(ev)
	return ev, nil
}

func (t *TrialEvidence) Root() string             { return t.root }
func (t *TrialEvidence) LayoutVersion() int       { return t.layoutVersion }
func (t *TrialEvidence) Projection() bool         { return t.projection }
func (t *TrialEvidence) Sealed() bool             { return t.manifest != nil && t.manifest["sealed"] == true }
func (t *TrialEvidence) Manifest() map[string]any { return t.manifest }
func (t *TrialEvidence) Reads() *TrialReads       { return t.reads }

// RunID returns the run_id from inputs.json (v2) or run.json (v1).
func (t *TrialEvidence) RunID() string {
	if t.layoutVersion == LayoutVersionV2 && t.inputs != nil {
		s, _ := t.inputs["run_id"].(string)
		return s
	}
	if run, err := t.Run(); err == nil && run != nil {
		s, _ := run["run_id"].(string)
		return s
	}
	if t.manifest != nil {
		s, _ := t.manifest["run_id"].(string)
		return s
	}
	return ""
}

// Limitations returns a copy of accumulated verification limitations.
func (t *TrialEvidence) Limitations() []string {
	return append([]string(nil), t.limitations...)
}

// ContainerTails returns truncated tail notes recorded on layout-2 containers.
func (t *TrialEvidence) ContainerTails() map[string][]string {
	out := make(map[string][]string, len(t.containerTails))
	for k, v := range t.containerTails {
		out[k] = append([]string(nil), v...)
	}
	return out
}

func (t *TrialEvidence) Exists(name string) (bool, error) { return t.reads.Exists(name) }

// LogSHA256 returns the cached physical SHA-256 digest of a log by physical or logical name.
func (t *TrialEvidence) LogSHA256(name string) (string, bool) { return t.reads.FileHash(name) }

// Input returns one of the 5 frozen input documents ("run", "plan", "selection", "config", "bundle").
func (t *TrialEvidence) Input(kind string) (map[string]any, error) {
	fileName, ok := InputFiles[kind]
	if !ok {
		return nil, NewEvidenceError("invalid_input_kind")
	}
	if t.layoutVersion == LayoutVersionV2 {
		docs, _ := asMap(t.inputs["documents"])
		member, _ := asMap(docs[kind])
		payload, _ := asMap(member["payload"])
		return payload, nil
	}
	return t.reads.CheckedJSONObject(fileName)
}

// InputDigest returns the canonical SHA-256 digest of a frozen input document.
func (t *TrialEvidence) InputDigest(kind string) (string, error) {
	if _, err := t.Input(kind); err != nil {
		return "", err
	}
	if t.layoutVersion == LayoutVersionV2 {
		docs, _ := asMap(t.inputs["documents"])
		member, _ := asMap(docs[kind])
		sha, _ := member["sha256"].(string)
		return sha, nil
	}
	return t.reads.hashes[InputFiles[kind]], nil
}

func (t *TrialEvidence) Run() (map[string]any, error)       { return t.Input("run") }
func (t *TrialEvidence) Plan() (map[string]any, error)      { return t.Input("plan") }
func (t *TrialEvidence) Selection() (map[string]any, error) { return t.Input("selection") }
func (t *TrialEvidence) Config() (map[string]any, error)    { return t.Input("config") }
func (t *TrialEvidence) Bundle() (map[string]any, error)    { return t.Input("bundle") }

// JSONL reads a JSONL stream under the trial directory.
func (t *TrialEvidence) JSONL(name string) ([]map[string]any, []string, error) {
	logical := CanonicalLogName(name)
	if logical == "request-bodies.jsonl" && t.layoutVersion == LayoutVersionV2 {
		return nil, nil, NewEvidenceError("prepared_requests_require_identity_query")
	}
	if t.layoutVersion == LayoutVersionV2 && t.manifest == nil {
		ok, err := t.Exists(logical)
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			return []map[string]any{}, nil, nil
		}
	}
	recs, tails := t.reads.JSONL(logical)
	return recs, tails, nil
}

// CheckedJSONL reads a JSONL stream, rejecting corrupt records and truncated sealed layout-2 logs.
func (t *TrialEvidence) CheckedJSONL(name string) ([]map[string]any, []string, error) {
	logical := CanonicalLogName(name)
	if logical == "request-bodies.jsonl" && t.layoutVersion == LayoutVersionV2 {
		return nil, nil, NewEvidenceError("prepared_requests_require_identity_query")
	}
	if t.layoutVersion == LayoutVersionV2 && t.manifest == nil {
		ok, err := t.Exists(logical)
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			return []map[string]any{}, nil, nil
		}
	}
	recs, tails, err := t.reads.CheckedJSONL(logical)
	if err != nil {
		return nil, nil, err
	}
	if len(tails) > 0 && t.manifest != nil && t.layoutVersion == LayoutVersionV2 {
		return nil, nil, NewEvidenceError("sealed_jsonl_truncated")
	}
	return recs, tails, nil
}

func (t *TrialEvidence) Events() ([]map[string]any, []string, error) {
	return t.CheckedJSONL("events.jsonl")
}

func (t *TrialEvidence) MemorySamples() ([]map[string]any, []string, error) {
	return t.CheckedJSONL("memory.jsonl")
}

func (t *TrialEvidence) EnvironmentSamples() ([]map[string]any, []string, error) {
	ok, err := t.Exists("environment.jsonl")
	if err != nil || !ok {
		return []map[string]any{}, nil, err
	}
	return t.CheckedJSONL("environment.jsonl")
}

func (t *TrialEvidence) ScheduleSamples() ([]map[string]any, []string, error) {
	ok, err := t.Exists("schedule.jsonl")
	if err != nil || !ok {
		return []map[string]any{}, nil, err
	}
	return t.CheckedJSONL("schedule.jsonl")
}

// CheckInputErrors reports any non-sidecar file read error accumulated on Reads.
func (t *TrialEvidence) CheckInputErrors() error { return t.reads.CheckInputErrors() }
