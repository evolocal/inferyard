package evidence

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
)

const (
	rawCachePerFileMaxBytes int64 = 16 << 20
	rawCacheTotalMaxBytes   int64 = 32 << 20
)

var (
	inputsContainerKeys = []string{"schema_version", "evidence_layout_version", "run_id", "documents", "configuration_source", "configuration_source_missing_reason"}
	configSourceKeys    = []string{"media_type", "encoding", "content", "sha256", "bytes"}
	obsRowKeys          = []string{"schema_version", "evidence_layout_version", "run_id", "trial_id", "seq", "kind", "stage", "key", "clock_id", "monotonic_ns", "utc", "payload", "payload_sha256"}
	prepRowKeys         = []string{"schema_version", "evidence_layout_version", "run_id", "trial_id", "request_id", "ordinal", "phase", "body", "body_sha256"}
)

type jsonlCacheEntry struct {
	records []map[string]any
	tails   []string
}

type TrialReads struct {
	root                     string
	manifest                 map[string]any
	documents                map[string]any
	hashes, physical         map[string]string
	sizes                    map[string]int64
	rawCache                 map[string][]byte
	rawCacheBytes            int64
	errors                   map[string]error
	logs                     map[string]jsonlCacheEntry
	diskReadCount, hashCount map[string]int
}

func (r *TrialReads) Hashes() map[string]string { return r.hashes }

func (r *TrialReads) physName(name string) string {
	logical := CanonicalLogName(name)
	if phys := r.physical[logical]; phys != "" {
		return phys
	}
	if isJSONLName(name) {
		if phys, _, exists, err := ResolveLogName(r.root, logical); err == nil && exists {
			return phys
		}
		if phys, ok := HasManifestFile(mapAt(r.manifest, "files"), logical); ok {
			return phys
		}
	}
	return name
}

func (r *TrialReads) fileMeta(name string) (string, int64, bool) {
	if h, ok := r.hashes[name]; ok {
		return h, r.sizes[name], true
	}
	phys := r.physName(name)
	return r.hashes[phys], r.sizes[phys], r.hashes[phys] != ""
}

func (r *TrialReads) exists(name string) (bool, error) {
	if isJSONLName(name) {
		_, _, exists, err := ResolveLogName(r.root, name)
		return exists, err
	}
	p, err := LocalFile(r.root, name)
	if err != nil {
		return false, err
	}
	_, err = os.Lstat(p)
	return err == nil, map[bool]error{false: err}[os.IsNotExist(err)]
}

func (r *TrialReads) canCacheRaw(name string, size int64) bool {
	return size >= 0 && size <= rawCachePerFileMaxBytes && r.rawCacheBytes+size <= rawCacheTotalMaxBytes &&
		(isJSONLName(name) || strings.HasSuffix(name, ".json"))
}

func (r *TrialReads) stashVerified(name, sha string, size int64, raw []byte) {
	r.hashes[name], r.sizes[name] = sha, size
	if isJSONLName(name) {
		r.physical[CanonicalLogName(name)] = name
	}
	if raw != nil {
		r.rawCacheBytes += int64(len(raw)) - int64(len(r.rawCache[name]))
		r.rawCache[name] = raw
	}
}

func (r *TrialReads) takeCachedRaw(name string) ([]byte, bool) {
	raw, ok := r.rawCache[name]
	if ok {
		delete(r.rawCache, name)
		r.rawCacheBytes -= int64(len(raw))
	}
	return raw, ok
}

func (r *TrialReads) regularPath(name, errCode string) (string, error) {
	p, err := LocalFile(r.root, name)
	if err != nil {
		return "", err
	}
	if info, err := os.Lstat(p); err != nil || !info.Mode().IsRegular() {
		return "", NewEvidenceError(errCode)
	}
	return p, nil
}

func (r *TrialReads) jsonObj(name string) (map[string]any, error) {
	if doc, cached := r.documents[name]; cached {
		if r.errors[name] != nil {
			return nil, r.errors[name]
		}
		if obj, ok := asMap(doc); ok {
			return obj, nil
		}
		return nil, NewEvidenceError("invalid_json_evidence")
	}
	fail := func(err error) (map[string]any, error) { r.documents[name], r.errors[name] = nil, err; return nil, err }
	raw, ok := r.takeCachedRaw(name)
	if !ok {
		p, err := r.regularPath(name, "invalid_json_evidence")
		if err != nil {
			return fail(err)
		}
		r.diskReadCount[name]++
		if raw, err = os.ReadFile(p); err != nil {
			return fail(NewEvidenceError("invalid_json_evidence"))
		}
		if _, hashed := r.hashes[name]; !hashed {
			r.hashCount[name]++
			r.hashes[name], r.sizes[name] = SHA256Bytes(raw), int64(len(raw))
		}
	}
	val, err := canonicaljson.ParseStrict(raw)
	if !utf8.Valid(raw) || err != nil {
		return fail(NewEvidenceError("invalid_json_evidence"))
	}
	r.documents[name] = val
	if obj, ok := asMap(val); ok {
		return obj, nil
	}
	return nil, NewEvidenceError("invalid_json_evidence")
}

func (r *TrialReads) readRawJSONL(logical, errCode string, cache bool) ([]map[string]any, []string, error) {
	if cache {
		if entry, cached := r.logs[logical]; cached {
			return entry.records, append([]string(nil), entry.tails...), r.errors[logical]
		}
	}
	fail := func(err error) ([]map[string]any, []string, error) {
		if cache {
			r.errors[logical] = err
		}
		return nil, nil, err
	}
	phys, compressed, exists, err := ResolveLogName(r.root, logical)
	if err != nil || !exists {
		return fail(firstErr(err, NewEvidenceError(errCode)))
	}
	var stream io.Reader
	var rawCounter *countingHash
	if cachedRaw, ok := r.takeCachedRaw(phys); ok {
		stream = bytes.NewReader(cachedRaw)
	} else {
		p, err := r.regularPath(phys, errCode)
		if err != nil {
			return fail(err)
		}
		r.diskReadCount[phys]++
		f, err := os.Open(p)
		if err != nil {
			return fail(NewEvidenceError(errCode))
		}
		defer f.Close()
		stream = f
		if _, hashed := r.hashes[phys]; !hashed {
			r.hashCount[phys]++
			rawCounter = newCountingHashReader(f)
			stream = rawCounter
		}
	}
	var gzr *gzip.Reader
	if compressed {
		if gzr, err = gzip.NewReader(stream); err != nil {
			return fail(NewEvidenceError(errCode))
		}
		defer gzr.Close()
		stream = gzr
	}
	records, tails, recErr, ioErr := parseJSONLStream(stream, false)
	if ioErr == nil && gzr != nil && gzr.Close() != nil {
		ioErr = NewEvidenceError(errCode)
	}
	if ioErr == nil && rawCounter != nil {
		if rawCounter.Drain() != nil {
			ioErr = NewEvidenceError(errCode)
		} else {
			r.hashes[phys], r.sizes[phys] = rawCounter.Digest(), rawCounter.size
		}
	}
	if ioErr != nil {
		if errCode != "corrupt_jsonl_evidence" {
			ioErr = NewEvidenceError(errCode)
		}
		if cache {
			r.errors[logical] = ioErr
		}
		return records, tails, ioErr
	}
	r.physical[logical] = phys
	if cache {
		r.errors[logical], r.logs[logical] = recErr, jsonlCacheEntry{records, tails}
	}
	return records, append([]string(nil), tails...), recErr
}

// --- TrialEvidence ---

type LoadOptions struct{ Projection, AllowUnsealed bool }
type ConfigurationSource struct {
	MediaType, MissingReason string
	Data                     []byte
}
type EngineCapabilities struct{ PrismDefinition, Sealed bool }

func (c EngineCapabilities) Verified() bool { return c.PrismDefinition && c.Sealed }

type ObservationEntry struct {
	Seq                       int64
	Kind, Stage, Key, ClockID string
	MonotonicNS               int64
	UTC, PayloadSHA256        string
	Payload, Raw              map[string]any
}
type PreparedRequestRecord struct {
	RequestID, Phase, BodySHA256 string
	Ordinal                      int64
	Body                         map[string]any
}

type TrialEvidence struct {
	root           string
	projection     bool
	layoutVersion  int
	reads          *TrialReads
	manifest       map[string]any
	inputs         map[string]any
	containerTails map[string][]string
	limitations    []string
	obsScanned     bool
	obsRecords     []ObservationEntry
	obsIndex       map[[2]string]map[string]ObservationEntry
	prepScanned    bool
	prepOrder      []string
	prepRows       map[string]PreparedRequestRecord
}

func hasLayout2Header(m map[string]any) bool {
	sv, sOk := asInt64(m["schema_version"])
	lv, lOk := asInt64(m["evidence_layout_version"])
	return sOk && sv == SchemaVersion && lOk && lv == LayoutVersionV2
}

func LoadTrialEvidence(root string, opts LoadOptions) (*TrialEvidence, error) {
	resolved, err := resolveExistingBase(root)
	if err != nil {
		return nil, NewEvidenceError("run_evidence_missing")
	}
	reads := &TrialReads{
		root: resolved, documents: map[string]any{}, hashes: map[string]string{}, sizes: map[string]int64{},
		rawCache: map[string][]byte{}, physical: map[string]string{}, errors: map[string]error{},
		logs: map[string]jsonlCacheEntry{}, diskReadCount: map[string]int{}, hashCount: map[string]int{},
	}
	if ok, err := reads.exists("manifest.json"); err != nil {
		return nil, err
	} else if ok {
		if reads.manifest, err = reads.jsonObj("manifest.json"); err != nil {
			return nil, err
		}
	}
	manifest := reads.manifest
	if manifest == nil && !opts.AllowUnsealed {
		return nil, NewEvidenceError("manifest_missing_unsealed_run")
	}
	if manifest != nil && mapAt(manifest, "files") == nil {
		return nil, NewEvidenceError("invalid_manifest")
	}
	layoutVer, idErr := IdentifyLayout(reads)
	if idErr == nil && manifest != nil {
		idErr = RequireCore(manifest, "manifest")
	}
	if idErr != nil {
		var ufe *UnsupportedFormatError
		if errors.As(idErr, &ufe) && manifest != nil {
			if _, fErr := verifyManifestFilesWithReads(resolved, manifest, false, reads); fErr != nil {
				return nil, fErr
			}
		}
		return nil, idErr
	}
	limitations := []string{"manifest_missing_unsealed_run"}
	if manifest != nil {
		limitations = nil
		if ValidateManifestDocument(manifest) != nil {
			return nil, NewEvidenceError("invalid_manifest")
		}
		if !opts.Projection {
			if limitations, err = verifyManifestFilesWithReads(resolved, manifest, false, reads); err != nil {
				return nil, err
			}
		}
	}
	inputsObj, err := reads.jsonObj("inputs.json")
	if err != nil {
		return nil, err
	}
	if err := ValidateInputsContainer(inputsObj); err != nil {
		return nil, err
	}
	if manifest != nil {
		runDoc := mapAt(mapAt(mapAt(inputsObj, "documents"), "run"), "payload")
		if v, ok := manifest["run_id"]; ok && v != inputsObj["run_id"] {
			return nil, NewEvidenceError("manifest_identity_mismatch")
		}
		defaults := map[string]string{"kind": "run", "execution_mode": "experiment"}
		for _, k := range []string{"experiment_id", "trial_id", "kind", "execution_mode"} {
			if v, ok := manifest[k]; ok && v != strOrDefault(strAt(runDoc, k), defaults[k]) {
				return nil, NewEvidenceError("manifest_identity_mismatch")
			}
		}
	}
	ev := &TrialEvidence{
		root: resolved, projection: opts.Projection, layoutVersion: layoutVer, reads: reads,
		manifest: manifest, inputs: inputsObj, containerTails: map[string][]string{}, limitations: limitations,
		obsIndex: map[[2]string]map[string]ObservationEntry{}, prepRows: map[string]PreparedRequestRecord{},
	}
	return ev, ev.checkSealed("inputs.json")
}

func ValidateInputsContainer(inputs map[string]any) error {
	inv := NewEvidenceError("invalid_inputs_container")
	runID, docs := strAt(inputs, "run_id"), mapAt(inputs, "documents")
	if !hasExactKeys(inputs, inputsContainerKeys) || !hasLayout2Header(inputs) || !isIdentifier(runID) || len(docs) != len(InputKinds) {
		return inv
	}
	for _, kind := range InputKinds {
		member := mapAt(docs, kind)
		payload, sha := mapAt(member, "payload"), strAt(member, "sha256")
		if len(member) != 2 || payload == nil || !isHex(sha, 64) {
			return inv
		}
		if err := RequireCore(payload, "run.input"); err != nil {
			var ufe *UnsupportedFormatError
			if errors.As(err, &ufe) {
				return err
			}
			return inv
		}
		if got, err := canonicaljson.Digest(payload, true); err != nil || got != sha {
			return inv
		}
	}
	runDoc, selDoc := mapAt(mapAt(docs, "run"), "payload"), mapAt(mapAt(docs, "selection"), "payload")
	cfgSrc, miss := inputs["configuration_source"], inputs["configuration_source_missing_reason"]
	if runDoc["run_id"] != runID || selDoc["run_id"] != runID || selDoc["trial_id"] != runDoc["trial_id"] ||
		selDoc["config_sha256"] != mapAt(docs, "config")["sha256"] || selDoc["bundle_sha256"] != mapAt(docs, "bundle")["sha256"] ||
		(cfgSrc == nil) != (miss != nil) || (miss != nil && !isLabel(miss)) {
		return inv
	}
	if cfgSrc != nil {
		s := mapAt(inputs, "configuration_source")
		mt := strAt(s, "media_type")
		n, nOk := asNonNegInt(s["bytes"])
		decoded, err := base64.StdEncoding.Strict().DecodeString(strAt(s, "content"))
		if !hasExactKeys(s, configSourceKeys) || (mt != "application/json" && mt != "application/toml") || s["encoding"] != "base64" ||
			!isHex(s["sha256"], 64) || !nOk || err != nil || int64(len(decoded)) != n || SHA256Bytes(decoded) != s["sha256"] {
			return inv
		}
	}
	return nil
}

func (t *TrialEvidence) Root() string                     { return t.root }
func (t *TrialEvidence) LayoutVersion() int               { return t.layoutVersion }
func (t *TrialEvidence) Projection() bool                 { return t.projection }
func (t *TrialEvidence) Sealed() bool                     { return t.manifest["sealed"] == true }
func (t *TrialEvidence) Manifest() map[string]any         { return t.manifest }
func (t *TrialEvidence) Reads() *TrialReads               { return t.reads }
func (t *TrialEvidence) Limitations() []string            { return append([]string(nil), t.limitations...) }
func (t *TrialEvidence) Exists(name string) (bool, error) { return t.reads.exists(name) }
func (t *TrialEvidence) LogSHA256(n string) (string, bool) {
	h, _, ok := t.reads.fileMeta(n)
	return h, ok
}
func (t *TrialEvidence) RunID() string {
	return strOrDefault(strAt(t.inputs, "run_id"), strAt(t.manifest, "run_id"))
}
func (t *TrialEvidence) JSONL(n string) ([]map[string]any, []string, error) {
	return t.readLog(n, false)
}
func (t *TrialEvidence) CheckedJSONL(n string) ([]map[string]any, []string, error) {
	return t.readLog(n, true)
}
func (t *TrialEvidence) Events() ([]map[string]any, []string, error) {
	return t.CheckedJSONL("events.jsonl")
}
func (t *TrialEvidence) MemorySamples() ([]map[string]any, []string, error) {
	return t.CheckedJSONL("memory.jsonl")
}
func (t *TrialEvidence) ObservationSealed(kind, stage, key string) (bool, error) {
	return ObservationSealed(t, kind, stage, key, mapAt(t.manifest, "files"))
}
func (t *TrialEvidence) BoundCapabilities() (EngineCapabilities, error) {
	return BoundCapabilities(t.root, mapAt(t.manifest, "files"), t)
}

func (t *TrialEvidence) CheckInputErrors() error {
	for _, name := range slices.Sorted(maps.Keys(t.reads.errors)) {
		if !Sidecars[CanonicalLogName(name)] && t.reads.errors[name] != nil {
			return t.reads.errors[name]
		}
	}
	return nil
}

func (t *TrialEvidence) ContainerTails() map[string][]string {
	out := make(map[string][]string, len(t.containerTails))
	for k, v := range t.containerTails {
		out[k] = append([]string(nil), v...)
	}
	return out
}

func (t *TrialEvidence) inputMember(kind string) (map[string]any, error) {
	if !slices.Contains(InputKinds, kind) {
		return nil, NewEvidenceError("invalid_input_kind")
	}
	return mapAt(mapAt(t.inputs, "documents"), kind), nil
}

func (t *TrialEvidence) Input(kind string) (map[string]any, error) {
	m, err := t.inputMember(kind)
	return mapAt(m, "payload"), err
}

func (t *TrialEvidence) InputDigest(kind string) (string, error) {
	m, err := t.inputMember(kind)
	return strAt(m, "sha256"), err
}

func (t *TrialEvidence) ConfigurationSource() (*ConfigurationSource, error) {
	if t.inputs["configuration_source"] == nil {
		return &ConfigurationSource{MissingReason: strAt(t.inputs, "configuration_source_missing_reason")}, nil
	}
	src := mapAt(t.inputs, "configuration_source")
	raw, err := base64.StdEncoding.Strict().DecodeString(strAt(src, "content"))
	if err != nil {
		return nil, NewEvidenceError("invalid_inputs_container")
	}
	return &ConfigurationSource{MediaType: strAt(src, "media_type"), Data: raw}, nil
}

func (t *TrialEvidence) unsealedMissing(logical string) (bool, error) {
	if t.manifest != nil {
		return false, nil
	}
	ok, err := t.Exists(logical)
	return !ok && err == nil, err
}

func (t *TrialEvidence) readLog(name string, checked bool) ([]map[string]any, []string, error) {
	logical := CanonicalLogName(name)
	if logical == "request-bodies.jsonl" {
		return nil, nil, NewEvidenceError("prepared_requests_require_identity_query")
	}
	if miss, err := t.unsealedMissing(logical); err != nil || miss {
		return []map[string]any{}, nil, err
	}
	recs, tails, err := t.reads.readRawJSONL(logical, "corrupt_jsonl_evidence", true)
	if !checked {
		return recs, tails, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if len(tails) > 0 && t.manifest != nil {
		return nil, nil, NewEvidenceError("sealed_jsonl_truncated")
	}
	return recs, tails, nil
}

func (t *TrialEvidence) ref(name string, member map[string]any) map[string]any {
	phys := t.reads.physName(name)
	sha, _, _ := t.reads.fileMeta(phys)
	r := map[string]any{"path": phys, "sha256": sha}
	if member != nil {
		r["member"] = member
	}
	return r
}

func (t *TrialEvidence) InputDocumentRef(name string) (map[string]any, error) {
	sha, err := t.InputDigest(name)
	if err != nil {
		return nil, err
	}
	return t.ref("inputs.json", map[string]any{"kind": "input", "name": name, "sha256": sha}), nil
}

func (t *TrialEvidence) ObservationRef(kind, stage, key string) (map[string]any, error) {
	rec, err := t.getObservation(kind, stage, key)
	if err != nil || rec == nil {
		return nil, err
	}
	return t.ref("observations.jsonl", map[string]any{"kind": "observation", "seq": rec.Seq, "sha256": rec.PayloadSHA256}), nil
}

func (t *TrialEvidence) RequestRef(event map[string]any) (map[string]any, error) {
	rec, err := t.preparedRow(event)
	if err != nil {
		return nil, err
	}
	return t.ref("request-bodies.jsonl", map[string]any{"kind": "request", "request_id": rec.RequestID, "sha256": rec.BodySHA256}), nil
}

func (t *TrialEvidence) LogRef(name string) (map[string]any, error) {
	logical := CanonicalLogName(name)
	if !strings.HasSuffix(logical, ".jsonl") {
		return nil, NewEvidenceError("invalid_log_reference")
	}
	var err error
	if logical == "request-bodies.jsonl" {
		err = t.scanPrepared()
	} else {
		_, _, err = t.CheckedJSONL(logical)
	}
	if err != nil {
		return nil, err
	}
	return t.ref(logical, nil), nil
}

func (t *TrialEvidence) checkIdentity(row map[string]any) error {
	runDoc, _ := t.Input("run")
	if row["run_id"] != runDoc["run_id"] || row["trial_id"] != runDoc["trial_id"] {
		return NewEvidenceError("evidence_record_identity_mismatch")
	}
	return nil
}

func (t *TrialEvidence) checkSealed(name string) error {
	if t.manifest == nil || t.projection {
		return nil
	}
	phys := t.reads.physName(name)
	info, ok := asMap(mapAt(t.manifest, "files")[phys])
	if !ok {
		return NewEvidenceError("original_evidence_unsealed")
	}
	expBytes, bOk := asNonNegInt(info["bytes"])
	gotSHA, gotBytes, hasMeta := t.reads.fileMeta(phys)
	if !hasMeta || info["sha256"] != gotSHA || !bOk || expBytes != gotBytes {
		return NewEvidenceError("original_evidence_hash_mismatch")
	}
	return nil
}

func ObservationSealed(trial *TrialEvidence, kind, stage, key string, manifestFiles map[string]any) (bool, error) {
	if manifestFiles == nil || trial == nil {
		return false, nil
	}
	ref, err := trial.ObservationRef(kind, stage, key)
	if IsEvidenceCode(err, "original_evidence_unsealed") {
		return false, nil
	}
	return ref != nil && manifestFiles[filepath.ToSlash(strAt(ref, "path"))] != nil, err
}

func BoundCapabilities(root string, manifestFiles map[string]any, trial *TrialEvidence) (EngineCapabilities, error) {
	own := trial == nil
	if own {
		var err error
		if trial, err = LoadTrialEvidence(root, LoadOptions{AllowUnsealed: true}); err != nil {
			return EngineCapabilities{}, err
		}
	}
	props, err := trial.Observation("service_properties", "", "")
	if err != nil {
		if IsEvidenceCode(err, "original_evidence_unsealed") || (own && IsEvidenceCode(err, "original_evidence_hash_mismatch")) {
			return EngineCapabilities{}, nil
		}
		return EngineCapabilities{}, err
	}
	buildInfo := props["build_info"]
	prismOK := buildInfo == PrismBuild
	if !prismOK && isStr(buildInfo) {
		if cfg, cErr := trial.Input("config"); cErr == nil && mapAt(cfg, "engine")["adapter"] == "prism_llama_server_v1" {
			prismOK = MatchesPrismBuild(strAt(mapAt(cfg, "engine"), "release"), buildInfo)
		}
	}
	sealed, err := ObservationSealed(trial, "service_properties", "", "", manifestFiles)
	return EngineCapabilities{prismOK, sealed}, err
}

// --- Observations & Prepared Requests ---

var (
	ObservationStages = map[string][]string{
		"parent": {"prepare"}, "service_binding": {"prepare"}, "service_reuse": {"prepare"},
		"safety_policy": {"prepare"}, "token_budgets": {"prepare"}, "input_target_check": {"prepare"},
		"collector": {"prepare"}, "observer": {"prepare"}, "boundary_observer": {"prepare"},
		"environment": {"start", "end"}, "service_properties": {"pre_idle", "post_idle"},
		"engine_capabilities": {"pre_idle"}, "startup_parameters": {"pre_idle"}, "recovery": {"post_idle"},
		"effective_parameters": {"ordinary", "stream"}, "identity": {"post_probe", "finalizing"},
		"native_clean_receipt": {"client_complete"}, "safety_check": {"finalizing"},
		"execution_budget": {"finalizing"}, "block_intervals_summary": {"finalizing"},
	}
	MultiStageObservations = map[string]bool{"environment": true, "effective_parameters": true}
)

func ValidateObservationQuery(kind, stage, key string) error {
	if stages, ok := ObservationStages[kind]; !ok || (stage != "" && !slices.Contains(stages, stage)) || ((kind == "native_clean_receipt") != (key != "")) {
		return NewEvidenceError("invalid_observation_query")
	}
	return nil
}

func validateObservationRecordWithTrustedIDs(row map[string]any, full, trustedIDs bool) (ObservationEntry, error) {
	inv := NewEvidenceError("invalid_observation_record")
	seq, seqOk := asPosInt(row["seq"])
	mono, monoOk := asNonNegInt(row["monotonic_ns"])
	kind, stage, clockID, utc, sha := strAt(row, "kind"), strAt(row, "stage"), strAt(row, "clock_id"), strAt(row, "utc"), strAt(row, "payload_sha256")
	payload, keyStr := mapAt(row, "payload"), strAt(row, "key")
	idsOK := trustedIDs || (isIdentifier(row["run_id"]) && isIdentifier(row["trial_id"]) && isIdentifier(clockID))
	if !hasExactKeys(row, obsRowKeys) || !hasLayout2Header(row) || !seqOk || !monoOk || !idsOK ||
		!slices.Contains(ObservationStages[kind], stage) || clockID == "" || utc == "" || payload == nil || !isHex(sha, 64) ||
		(kind == "native_clean_receipt" && !isIdentifier(row["key"])) || (kind != "native_clean_receipt" && row["key"] != nil) {
		return ObservationEntry{}, inv
	}
	if full {
		if got, err := canonicaljson.Digest(payload, true); err != nil || got != sha ||
			(kind == "native_clean_receipt" && (payload["request_id"] != keyStr || payload["run_id"] != row["run_id"])) ||
			(kind == "block_intervals_summary" && validateBlockIntervalsSummaryPayload(payload) != nil) {
			return ObservationEntry{}, inv
		}
	}
	return ObservationEntry{seq, kind, stage, keyStr, clockID, mono, utc, sha, payload, row}, nil
}

func (t *TrialEvidence) scanObservations() error {
	if t.obsScanned {
		return nil
	}
	if miss, err := t.unsealedMissing("observations.jsonl"); err != nil || miss {
		t.obsScanned = err == nil
		return err
	}
	rows, tails, err := t.CheckedJSONL("observations.jsonl")
	if err != nil {
		return err
	}
	t.containerTails["observations.jsonl"] = append([]string(nil), tails...)
	slots, records := map[observationSlot]bool{}, make([]ObservationEntry, 0, len(rows))
	for idx, row := range rows {
		entry, err := validateObservationRecordWithTrustedIDs(row, !t.projection, false)
		if err != nil {
			return err
		}
		if err := t.checkIdentity(row); err != nil {
			return err
		}
		if entry.Seq != int64(idx+1) {
			return NewEvidenceError("observation_sequence_mismatch")
		}
		if entry.Kind == "service_properties" {
			cfg, _ := t.Input("config")
			if entry.Stage != map[bool]string{false: "post_idle", true: "pre_idle"}[ObservesBeforeIdle(strAt(mapAt(cfg, "engine"), "adapter"))] {
				return NewEvidenceError("service_properties_stage_mismatch")
			}
		}
		slot := observationSlot{entry.Kind, map[bool]string{true: entry.Stage}[MultiStageObservations[entry.Kind]], entry.Key}
		if slots[slot] {
			return NewEvidenceError("duplicate_observation_slot")
		}
		slots[slot], records = true, append(records, entry)
		k := [2]string{entry.Kind, entry.Key}
		if t.obsIndex[k] == nil {
			t.obsIndex[k] = map[string]ObservationEntry{}
		}
		t.obsIndex[k][entry.Stage] = entry
	}
	if err := t.checkSealed("observations.jsonl"); err != nil {
		return err
	}
	t.obsRecords, t.obsScanned = records, true
	return nil
}

func (t *TrialEvidence) getObservation(kind, stage, key string) (*ObservationEntry, error) {
	if err := ValidateObservationQuery(kind, stage, key); err != nil {
		return nil, err
	}
	if err := t.scanObservations(); err != nil {
		return nil, err
	}
	group := t.obsIndex[[2]string{kind, key}]
	var rec *ObservationEntry
	if stage != "" {
		if e, ok := group[stage]; ok {
			rec = &e
		}
	} else if len(group) > 1 {
		return nil, NewEvidenceError("ambiguous_observation_query")
	} else {
		for _, e := range group {
			e := e
			rec = &e
		}
	}
	if rec != nil && t.projection {
		if _, err := validateObservationRecordWithTrustedIDs(rec.Raw, true, false); err != nil {
			return nil, err
		}
	}
	return rec, nil
}

func (t *TrialEvidence) Observation(kind, stage, key string) (map[string]any, error) {
	rec, err := t.getObservation(kind, stage, key)
	if err != nil || rec == nil {
		return nil, err
	}
	return rec.Payload, nil
}

func (t *TrialEvidence) HasObservation(kind, stage, key string) (bool, error) {
	obs, err := t.Observation(kind, stage, key)
	return obs != nil, err
}

func (t *TrialEvidence) observationKeys(kind, stage string) ([]string, error) {
	if err := ValidateObservationQuery(kind, stage, map[bool]string{true: "query"}[kind == "native_clean_receipt"]); err != nil {
		return nil, err
	}
	if err := t.scanObservations(); err != nil {
		return nil, err
	}
	var keys []string
	for _, rec := range t.obsRecords {
		if rec.Kind == kind && (stage == "" || rec.Stage == stage) {
			keys = append(keys, rec.Key)
		}
	}
	return keys, nil
}

func (t *TrialEvidence) AllObservations() ([]ObservationEntry, error) {
	if err := t.scanObservations(); err != nil {
		return nil, err
	}
	return append([]ObservationEntry(nil), t.obsRecords...), nil
}

func validateMessagesValue(v any) error {
	sl, ok := asSlice(v)
	if !ok || len(sl) < 1 {
		return &ContractError{Field: "messages", Reason: "too few items"}
	}
	for _, item := range sl {
		m, ok := asMap(item)
		role := strAt(m, "role")
		if !ok || len(m) != 2 || !isStr(m["content"]) || (role != "system" && role != "user" && role != "assistant") {
			return &ContractError{Field: "messages", Reason: "invalid message fields"}
		}
	}
	return nil
}

func validatePreparedRequestRecord(rec map[string]any) (PreparedRequestRecord, error) {
	inv := NewEvidenceError("invalid_prepared_request")
	ord, ordOk := asPosInt(rec["ordinal"])
	reqID, phase, sha, body := strAt(rec, "request_id"), strAt(rec, "phase"), strAt(rec, "body_sha256"), mapAt(rec, "body")
	if !hasExactKeys(rec, prepRowKeys) || !hasLayout2Header(rec) || !ordOk ||
		!isIdentifier(rec["run_id"]) || !isIdentifier(rec["trial_id"]) || !isIdentifier(reqID) ||
		(phase != "probe" && phase != "warmup" && phase != "formal") || body == nil || !isHex(sha, 64) || validateMessagesValue(body["messages"]) != nil {
		return PreparedRequestRecord{}, inv
	}
	if gotHash, err := canonicaljson.Digest(body, true); err != nil || gotHash != sha {
		return PreparedRequestRecord{}, inv
	}
	return PreparedRequestRecord{reqID, phase, sha, ord, body}, nil
}

func (t *TrialEvidence) scanPrepared() error {
	if t.prepScanned {
		return nil
	}
	if err := t.reads.errors["request-bodies.jsonl"]; err != nil {
		return err
	}
	fail := func(err error) error {
		t.reads.errors["request-bodies.jsonl"] = err
		return err
	}
	if miss, err := t.unsealedMissing("request-bodies.jsonl"); err != nil || miss {
		if err != nil {
			return fail(err)
		}
		t.prepScanned = true
		return nil
	}
	recs, tails, err := t.reads.readRawJSONL("request-bodies.jsonl", "invalid_prepared_request", false)
	if err != nil {
		if IsEvidenceCode(err, "corrupt_jsonl_evidence") || IsEvidenceCode(err, "invalid_jsonl_record") {
			return fail(NewEvidenceError("invalid_prepared_request"))
		}
		return fail(err)
	}
	rows, order := make(map[string]PreparedRequestRecord, len(recs)), make([]string, 0, len(recs))
	var prevOrd int64
	for _, recMap := range recs {
		rec, err := validatePreparedRequestRecord(recMap)
		if err != nil {
			return fail(err)
		}
		if err := t.checkIdentity(recMap); err != nil {
			return fail(err)
		}
		if _, dup := rows[rec.RequestID]; dup || rec.Ordinal <= prevOrd {
			return fail(NewEvidenceError("duplicate_or_misordered_prepared_request"))
		}
		rows[rec.RequestID], order, prevOrd = rec, append(order, rec.RequestID), rec.Ordinal
	}
	t.containerTails["request-bodies.jsonl"] = append([]string(nil), tails...)
	if len(tails) > 0 && t.manifest != nil {
		return fail(NewEvidenceError("sealed_jsonl_truncated"))
	}
	if err := t.checkSealed("request-bodies.jsonl"); err != nil {
		return fail(err)
	}
	t.prepRows, t.prepOrder, t.prepScanned = rows, order, true
	return nil
}

func (t *TrialEvidence) preparedRow(event map[string]any) (*PreparedRequestRecord, error) {
	if err := t.scanPrepared(); err != nil {
		return nil, err
	}
	if err := t.checkIdentity(event); err != nil {
		return nil, err
	}
	rec, ok := t.prepRows[strAt(event, "request_id")]
	if !ok {
		return nil, NewEvidenceError("request_snapshot_missing")
	}
	if event["phase"] != rec.Phase {
		return nil, NewEvidenceError("request_body_identity_mismatch")
	}
	return &rec, nil
}

func (t *TrialEvidence) RequestBody(ev map[string]any) (map[string]any, error) {
	rec, err := t.preparedRow(ev)
	if err != nil {
		return nil, err
	}
	return rec.Body, nil
}

func (t *TrialEvidence) PreparedRequestIDs() ([]string, error) {
	if err := t.scanPrepared(); err != nil {
		return nil, err
	}
	return append([]string(nil), t.prepOrder...), nil
}
