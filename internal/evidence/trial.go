package evidence

import (
	"errors"
	"slices"
)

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

// TrialEvidence provides a Layout v2 domain view over physical trial evidence.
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

// LoadTrialEvidence opens and validates a layout-2 trial evidence directory.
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
			if _, fErr := verifyManifestFilesWithReads(resolved, manifest, false, nil, reads); fErr != nil {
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
			lims, err := verifyManifestFilesWithReads(resolved, manifest, false, nil, reads)
			if err != nil {
				return nil, err
			}
			limitations = append(limitations, lims...)
		}
	}
	inputsObj, err := reads.CheckedJSONObject("inputs.json")
	if err != nil {
		return nil, err
	}
	if err := ValidateInputsContainer(inputsObj); err != nil {
		return nil, err
	}
	if manifest != nil {
		if err := verifyManifestInputsIdentity(manifest, inputsObj); err != nil {
			return nil, err
		}
	}
	ev := &TrialEvidence{
		root:           resolved,
		projection:     opts.Projection,
		layoutVersion:  layoutVer,
		reads:          reads,
		manifest:       manifest,
		inputs:         inputsObj,
		containerTails: map[string][]string{},
		limitations:    limitations,
	}
	if err := ev.checkSealed("inputs.json"); err != nil {
		return nil, err
	}
	ev.observations = newObservations(ev)
	ev.prepared = newPreparedRequests(ev)
	return ev, nil
}

func verifyManifestInputsIdentity(manifest, inputs map[string]any) error {
	if rawRunID, ok := manifest["run_id"]; ok {
		if rid, isStr := rawRunID.(string); !isStr || rid != inputs["run_id"] {
			return NewEvidenceError("manifest_identity_mismatch")
		}
	}
	docs, _ := asMap(inputs["documents"])
	runMember, _ := asMap(docs["run"])
	runDoc, _ := asMap(runMember["payload"])
	for _, key := range []string{"experiment_id", "trial_id", "kind", "execution_mode"} {
		rawVal, present := manifest[key]
		if !present {
			continue
		}
		mVal, isStr := rawVal.(string)
		if !isStr {
			return NewEvidenceError("manifest_identity_mismatch")
		}
		iVal, _ := runDoc[key].(string)
		if iVal == "" {
			if key == "kind" {
				iVal = "run"
			} else if key == "execution_mode" {
				iVal = "experiment"
			}
		}
		if mVal != iVal {
			return NewEvidenceError("manifest_identity_mismatch")
		}
	}
	return nil
}

func (t *TrialEvidence) Root() string             { return t.root }
func (t *TrialEvidence) LayoutVersion() int       { return t.layoutVersion }
func (t *TrialEvidence) Projection() bool         { return t.projection }
func (t *TrialEvidence) Sealed() bool             { return t.manifest != nil && t.manifest["sealed"] == true }
func (t *TrialEvidence) Manifest() map[string]any { return t.manifest }
func (t *TrialEvidence) Reads() *TrialReads       { return t.reads }

// RunID returns the run_id from inputs.json.
func (t *TrialEvidence) RunID() string {
	if t.inputs != nil {
		s, _ := t.inputs["run_id"].(string)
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
	if !slices.Contains(InputKinds, kind) {
		return nil, NewEvidenceError("invalid_input_kind")
	}
	docs, _ := asMap(t.inputs["documents"])
	member, _ := asMap(docs[kind])
	payload, _ := asMap(member["payload"])
	return payload, nil
}

// InputDigest returns the canonical SHA-256 digest of a frozen input document.
func (t *TrialEvidence) InputDigest(kind string) (string, error) {
	if _, err := t.Input(kind); err != nil {
		return "", err
	}
	docs, _ := asMap(t.inputs["documents"])
	member, _ := asMap(docs[kind])
	sha, _ := member["sha256"].(string)
	return sha, nil
}

func (t *TrialEvidence) Run() (map[string]any, error)       { return t.Input("run") }
func (t *TrialEvidence) Plan() (map[string]any, error)      { return t.Input("plan") }
func (t *TrialEvidence) Selection() (map[string]any, error) { return t.Input("selection") }
func (t *TrialEvidence) Config() (map[string]any, error)    { return t.Input("config") }
func (t *TrialEvidence) Bundle() (map[string]any, error)    { return t.Input("bundle") }

// JSONL reads a JSONL stream under the trial directory.
func (t *TrialEvidence) JSONL(name string) ([]map[string]any, []string, error) {
	logical := CanonicalLogName(name)
	if logical == "request-bodies.jsonl" {
		return nil, nil, NewEvidenceError("prepared_requests_require_identity_query")
	}
	if t.manifest == nil {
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
	if logical == "request-bodies.jsonl" {
		return nil, nil, NewEvidenceError("prepared_requests_require_identity_query")
	}
	if t.manifest == nil {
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
	if len(tails) > 0 && t.manifest != nil {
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
