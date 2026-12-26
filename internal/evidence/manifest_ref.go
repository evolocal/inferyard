package evidence

import (
	"bytes"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/schemas"
)

const (
	presentationSealDef  = "presentation-seal.v1"
	presentationSealFile = "artifact-manifest.json"
)

var (
	manifestSchemaOnce sync.Once
	manifestSchema     *jsonschema.Schema
	manifestSchemaErr  error
	blockIntervalKeys  = []string{"count", "min_ms", "p50_ms", "p95_ms", "max_ms"}
	blockSummaryKeys   = []string{"interval_count", "request_count", "min_ms", "p50_ms", "p95_ms", "max_ms"}
)

func isDerivedManifestName(name string) bool { return name == "summary.json" || name == "report.html" }

func verifyManifestFilesWithReads(root string, manifest map[string]any, skipDerived bool, reads *TrialReads) ([]string, error) {
	files := mapAt(manifest, "files")
	if manifest["sealed"] != true || len(files) == 0 {
		return nil, NewEvidenceError("invalid_manifest")
	}
	var limitations []string
	for _, name := range slices.Sorted(maps.Keys(files)) {
		info := mapAt(files, name)
		expBytes, bytesOk := asNonNegInt(info["bytes"])
		if name == "manifest.json" || info == nil || !bytesOk {
			return nil, NewEvidenceError("invalid_manifest_entry")
		}
		p, err := LocalFile(root, name)
		if err != nil {
			return nil, err
		}
		isDerived := isDerivedManifestName(name)
		if skipDerived && (isDerived || info["derived"] == true) {
			continue
		}
		expSHA, valid := strAt(info, "sha256"), false
		if reads != nil && reads.hashes[name] != "" {
			valid = reads.sizes[name] == expBytes && reads.hashes[name] == expSHA
		} else if st, err := os.Lstat(p); err == nil && st.Mode().IsRegular() && st.Size() == expBytes {
			var gotSHA string
			var gotBytes int64
			var raw []byte
			if reads != nil {
				reads.diskReadCount[name]++
			}
			if reads != nil && !isDerived && reads.canCacheRaw(name, st.Size()) {
				if raw, err = os.ReadFile(p); err == nil {
					gotSHA, gotBytes = SHA256Bytes(raw), int64(len(raw))
				}
			} else {
				gotSHA, gotBytes, err = SHA256File(p)
			}
			if err == nil {
				if reads != nil {
					reads.hashCount[name]++
				}
				if valid = gotBytes == expBytes && gotSHA == expSHA; valid && reads != nil {
					reads.stashVerified(name, gotSHA, gotBytes, raw)
				}
			}
		}
		if !valid {
			if !isDerived {
				return nil, NewEvidenceError("original_evidence_hash_mismatch")
			}
			limitations = append(limitations, "derived_evidence_damaged:"+name)
		}
	}
	return limitations, nil
}

func ValidateManifestDocument(manifest map[string]any) error {
	if manifest == nil {
		return &ContractError{Field: "manifest", Reason: "invalid type or non-finite number"}
	}
	for _, k := range []string{"schema_version", "evidence_layout_version"} {
		if v, ok := manifest[k]; ok && !isStrictInt(v) {
			return &ContractError{Field: "manifest." + k, Reason: "invalid type or non-finite number"}
		}
	}
	for name, rawEntry := range mapAt(manifest, "files") {
		entry, ok := asMap(rawEntry)
		if !ok {
			continue
		}
		if b, exists := entry["bytes"]; exists && !isStrictInt(b) {
			return &ContractError{Field: "manifest.files.bytes", Reason: "invalid type or non-finite number"}
		}
		if name == "manifest.json" {
			return &ContractError{Field: "manifest.files", Reason: "manifest cannot contain itself"}
		}
		if err := ValidateArtifactReference(map[string]any{"path": name}, "manifest.files"); err != nil {
			return err
		}
		if derived, _ := entry["derived"].(bool); derived != (isDerivedManifestName(name) || CanonicalLogName(name) == "requests.jsonl") {
			return &ContractError{Field: "manifest.files.derived", Reason: "artifact classification is code-owned"}
		}
	}
	present := 0
	for _, k := range []string{"kind", "execution_mode", "origin", "experiment_id", "trial_id"} {
		if _, ok := manifest[k]; ok {
			present++
		}
	}
	if present > 0 && present < 5 {
		return &ContractError{Field: "manifest", Reason: "run identity must be complete when supplied"}
	}
	manifestSchemaOnce.Do(func() { manifestSchema, manifestSchemaErr = schemas.Compile("manifest") })
	if manifestSchemaErr != nil {
		return manifestSchemaErr
	}
	raw, err := canonicaljson.Marshal(manifest, canonicaljson.Options{})
	if err != nil {
		return &ContractError{Field: "manifest", Reason: "invalid type or non-finite number"}
	}
	if doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw)); err != nil || manifestSchema.Validate(doc) != nil {
		return &ContractError{Field: "manifest", Reason: "schema validation failed"}
	}
	return nil
}

func VerifyManifest(root string) ([]string, error) {
	manifestPath, err := LocalFile(root, "manifest.json")
	if err != nil {
		return nil, err
	}
	if _, statErr := os.Lstat(manifestPath); os.IsNotExist(statErr) {
		return []string{"manifest_missing_unsealed_run"}, nil
	}
	manifest, err := ReadJSONObject(manifestPath)
	if err != nil {
		return nil, err
	}
	limitations, err := verifyManifestFilesWithReads(root, manifest, false, nil)
	if err != nil {
		return nil, err
	}
	if err := RequireCore(manifest, "manifest"); err != nil {
		return nil, err
	}
	if ValidateManifestDocument(manifest) != nil {
		return nil, NewEvidenceError("invalid_manifest")
	}
	manifestFiles := mapAt(manifest, "files")
	if legacyName, hasLegacy := HasManifestFile(manifestFiles, "requests.jsonl"); hasLegacy {
		return nil, &UnsupportedFormatError{Artifact: "run.source", SavedVersion: legacyName, SupportedLabels: []string{"events.jsonl"}, Message: "unsupported_format"}
	}
	for reqFile := range BaseFiles {
		if _, ok := HasManifestFile(manifestFiles, reqFile); !ok {
			return nil, NewEvidenceError("incomplete_layout_manifest")
		}
	}
	for _, name := range slices.Sorted(maps.Keys(manifestFiles)) {
		if isJSONLName(name) {
			if phys, _, exists, rErr := ResolveLogName(root, name); rErr != nil {
				return nil, rErr
			} else if !exists || phys != name {
				return nil, NewEvidenceError("original_evidence_hash_mismatch")
			}
		}
	}
	return limitations, nil
}

func CheckPresentationSeal(root string, names []string) error {
	p, err := LocalFile(root, presentationSealFile)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(p); os.IsNotExist(err) {
		return nil
	}
	saved, err := ReadJSONObject(p)
	if err != nil {
		return err
	}
	savedFiles := mapAt(saved, "files")
	if len(saved) != 2 || saved["definition"] != presentationSealDef || savedFiles == nil {
		return NewEvidenceError("presentation_seal_invalid")
	}
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		if _, dup := seen[name]; dup {
			return NewEvidenceError("presentation_seal_invalid")
		}
		if _, ok := savedFiles[name]; !ok {
			return NewEvidenceError("presentation_seal_invalid")
		}
		seen[name] = struct{}{}
	}
	if len(seen) != len(savedFiles) {
		return NewEvidenceError("presentation_seal_invalid")
	}
	for _, name := range slices.Sorted(maps.Keys(savedFiles)) {
		if _, ok := seen[name]; !ok {
			return NewEvidenceError("presentation_seal_invalid")
		}
		fp, err := LocalFile(root, name)
		if err != nil {
			return err
		}
		if got, _, err := SHA256File(fp); err != nil || savedFiles[name] != got {
			return NewEvidenceError("presentation_bytes_changed")
		}
	}
	return nil
}

// --- Evidence References & Message Snapshots ---

func VerifyReference(root string, ref map[string]any, trial *TrialEvidence) error {
	pathVal, shaVal := strAt(ref, "path"), strAt(ref, "sha256")
	member, hasMember := ref["member"]
	m, mOk := asMap(member)
	kind := strAt(m, "kind")
	validMember := !hasMember || (mOk && len(m) == 3 && isHex(m["sha256"], 64) &&
		((kind == "input" && slices.Contains(InputKinds, strAt(m, "name"))) ||
			(kind == "observation" && isPos(m["seq"])) || (kind == "request" && isIdentifier(m["request_id"]))))
	if len(ref) != map[bool]int{false: 2, true: 3}[hasMember] || !isLabel(pathVal) || !isHex(shaVal, 64) ||
		ValidateArtifactReference(ref, "evidence_reference.path") != nil || !validMember {
		return NewEvidenceError("invalid_evidence_reference")
	}
	resolvedRoot, err := resolveExistingBase(root)
	if err != nil {
		return NewEvidenceError("invalid_evidence_reference")
	}
	targetPath, err := LocalFile(resolvedRoot, pathVal)
	if err != nil {
		return err
	}
	if trial != nil && (trial.root != resolvedRoot || trial.projection) {
		return NewEvidenceError("invalid_evidence_reference")
	}
	if !hasMember {
		digest := ""
		if trial != nil {
			if rel, rErr := filepath.Rel(trial.root, targetPath); rErr == nil {
				digest = trial.reads.hashes[filepath.ToSlash(rel)]
			}
		}
		if digest == "" {
			if digest, _, err = SHA256File(targetPath); err != nil {
				return NewEvidenceError("evidence_reference_missing")
			}
		}
		if digest != shaVal {
			return NewEvidenceError("evidence_reference_hash_mismatch")
		}
		return nil
	}
	if CanonicalLogName(filepath.Base(targetPath)) != map[string]string{"input": "inputs.json", "observation": "observations.jsonl", "request": "request-bodies.jsonl"}[kind] {
		return NewEvidenceError("evidence_reference_member_container_mismatch")
	}
	parentDir, ev := filepath.Dir(targetPath), trial
	if ev == nil {
		if ev, err = LoadTrialEvidence(parentDir, LoadOptions{AllowUnsealed: true}); err != nil {
			return err
		}
	}
	if ev.root != parentDir || ev.projection {
		return NewEvidenceError("invalid_evidence_reference")
	}
	var actual map[string]any
	switch kind {
	case "input":
		actual, err = ev.InputDocumentRef(strAt(m, "name"))
	case "observation":
		seq, _ := asPosInt(m["seq"])
		if err = ev.scanObservations(); err == nil && int(seq) <= len(ev.obsRecords) {
			row := ev.obsRecords[seq-1]
			actual, err = ev.ObservationRef(row.Kind, row.Stage, row.Key)
		}
	case "request":
		if err = ev.scanPrepared(); err == nil {
			if rec, ok := ev.prepRows[strAt(m, "request_id")]; ok {
				runDoc, _ := ev.Input("run")
				actual, err = ev.RequestRef(map[string]any{"run_id": runDoc["run_id"], "trial_id": runDoc["trial_id"], "request_id": rec.RequestID, "phase": rec.Phase})
			}
		}
	}
	switch {
	case err != nil:
		return err
	case actual == nil || !ValuesEqual(actual["member"], m):
		return NewEvidenceError("evidence_reference_member_mismatch")
	case actual["path"] != filepath.Base(targetPath):
		return NewEvidenceError("evidence_reference_member_container_mismatch")
	case actual["sha256"] != shaVal:
		return NewEvidenceError("evidence_reference_hash_mismatch")
	}
	return nil
}

func FileReference(root, relPath string) (map[string]any, error) {
	p, err := LocalFile(root, relPath)
	if err != nil {
		return nil, err
	}
	digest, _, err := SHA256File(p)
	return map[string]any{"path": relPath, "sha256": digest}, err
}

func MessagesSHA256(messages any) (string, error) { return canonicaljson.Digest(messages, true) }

func VerifyMessageSnapshotsWithEvents(trial *TrialEvidence, events []map[string]any) error {
	for _, event := range events {
		if event["event_type"] != "request_started" {
			continue
		}
		body := mapAt(mapAt(event, "data"), "body")
		snapshot, err := trial.RequestBody(event)
		if err != nil {
			return err
		}
		expected := strAt(body, "messages_sha256")
		if expected == "" {
			if expected, err = MessagesSHA256(body["messages"]); err != nil {
				return NewEvidenceError("request_messages_hash_mismatch")
			}
		}
		if actual, err := MessagesSHA256(snapshot["messages"]); err != nil || actual != expected {
			return NewEvidenceError("request_messages_hash_mismatch")
		}
	}
	return nil
}

// --- Block Interval Collector ---

type BlockIntervalCollector struct {
	blockCount, firstBlockNS, lastBlockNS int64
	smallNS                               []uint32
	overflowNS                            []int64
}

func NewBlockIntervalCollector() *BlockIntervalCollector { return &BlockIntervalCollector{} }

func (c *BlockIntervalCollector) appendDelta(delta int64) {
	if delta <= math.MaxUint32 {
		c.smallNS = append(c.smallNS, uint32(delta))
	} else {
		c.overflowNS = append(c.overflowNS, delta)
	}
}

func (c *BlockIntervalCollector) Record(tsNS int64) {
	if c == nil {
		return
	}
	if c.blockCount == 0 {
		c.firstBlockNS, c.lastBlockNS, c.blockCount = tsNS, tsNS, 1
		return
	}
	c.appendDelta(max(tsNS-c.lastBlockNS, 0))
	c.lastBlockNS, c.blockCount = tsNS, c.blockCount+1
}

func (c *BlockIntervalCollector) AppendTurn(turn *BlockIntervalCollector) {
	if c == nil || turn == nil || turn.blockCount == 0 {
		return
	}
	if c.blockCount == 0 {
		c.firstBlockNS = turn.firstBlockNS
	} else {
		c.appendDelta(max(turn.firstBlockNS-c.lastBlockNS, 0))
	}
	c.smallNS, c.overflowNS = append(c.smallNS, turn.smallNS...), append(c.overflowNS, turn.overflowNS...)
	c.lastBlockNS, c.blockCount = turn.lastBlockNS, c.blockCount+turn.blockCount
}

func (c *BlockIntervalCollector) MergeIntervals(other *BlockIntervalCollector) {
	if c != nil && other != nil && other.IntervalCount() > 0 {
		c.smallNS, c.overflowNS = append(c.smallNS, other.smallNS...), append(c.overflowNS, other.overflowNS...)
	}
}

func (c *BlockIntervalCollector) IntervalCount() int {
	if c == nil {
		return 0
	}
	return len(c.smallNS) + len(c.overflowNS)
}

func (c *BlockIntervalCollector) Reset() {
	if c != nil {
		*c = BlockIntervalCollector{}
	}
}

func (c *BlockIntervalCollector) quantiles() (int, any, any, any, any) {
	count := c.IntervalCount()
	if count == 0 {
		return 0, nil, nil, nil, nil
	}
	slices.Sort(c.smallNS)
	slices.Sort(c.overflowNS)
	at := func(i int) float64 {
		if i < len(c.smallNS) {
			return float64(c.smallNS[i]) / 1e6
		}
		return float64(c.overflowNS[i-len(c.smallNS)]) / 1e6
	}
	var p95 any
	if count >= 20 {
		p95 = at(int(math.Ceil(float64(count)*0.95)) - 1)
	}
	return count, at(0), at(int(math.Ceil(float64(count)*0.5)) - 1), p95, at(count - 1)
}

func (c *BlockIntervalCollector) RequestSummary() map[string]any {
	cnt, minMS, p50, p95, maxMS := c.quantiles()
	return map[string]any{"count": int64(cnt), "min_ms": minMS, "p50_ms": p50, "p95_ms": p95, "max_ms": maxMS}
}

func (c *BlockIntervalCollector) PooledSummary(requestCount int) map[string]any {
	cnt, minMS, p50, p95, maxMS := c.quantiles()
	return map[string]any{"interval_count": int64(cnt), "request_count": int64(requestCount), "min_ms": minMS, "p50_ms": p50, "p95_ms": p95, "max_ms": maxMS}
}

func validateOrderedBlockQuantiles(count int64, m map[string]any) bool {
	if count == 0 {
		return m["min_ms"] == nil && m["p50_ms"] == nil && m["p95_ms"] == nil && m["max_ms"] == nil
	}
	minV, okMin := asFloat64(m["min_ms"])
	p50V, okP50 := asFloat64(m["p50_ms"])
	maxV, okMax := asFloat64(m["max_ms"])
	if !okMin || !okP50 || !okMax || minV < 0 || p50V < minV || maxV < p50V {
		return false
	}
	if count < 20 {
		return m["p95_ms"] == nil
	}
	p95V, okP95 := asFloat64(m["p95_ms"])
	return okP95 && p95V >= p50V && p95V <= maxV
}

func validateRequestBlockIntervals(raw any) error {
	m, ok := asMap(raw)
	cnt, okCnt := asNonNegInt(m["count"])
	if !ok || !hasExactKeys(m, blockIntervalKeys) || !okCnt || !validateOrderedBlockQuantiles(cnt, m) {
		return NewEvidenceError("invalid_event")
	}
	return nil
}

func validateBlockIntervalsSummaryPayload(m map[string]any) error {
	cnt, okCnt := asNonNegInt(m["interval_count"])
	reqCnt, okReq := asNonNegInt(m["request_count"])
	if !hasExactKeys(m, blockSummaryKeys) || !okCnt || !okReq || (cnt == 0) != (reqCnt == 0) || !validateOrderedBlockQuantiles(cnt, m) {
		return NewEvidenceError("invalid_observation_record")
	}
	return nil
}
