package evidence

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/fileio"
	"inferyard/internal/hostlock"
)

func SHA256Bytes(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }

func SHA256File(path string) (string, int64, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", 0, err
	}
	if !info.Mode().IsRegular() {
		return "", 0, NewEvidenceError("unsafe_evidence_symlink")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := fileio.CopyHashFile(nil, h, f, info.Size())
	return hex.EncodeToString(h.Sum(nil)), n, err
}

func resolveExistingBase(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	clean := filepath.Clean(abs)
	var tail []string
	for cur := clean; ; {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			slices.Reverse(tail)
			return filepath.Clean(filepath.Join(append([]string{resolved}, tail...)...)), nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return clean, nil
		}
		tail, cur = append(tail, filepath.Base(cur)), parent
	}
}

func hasWindowsDrive(name string) bool {
	return len(name) >= 2 && isASCIIAlpha(name[0]) && name[1] == ':'
}

func LocalFile(root, name string) (string, error) {
	if name == "" || strings.ContainsRune(name, '\x00') || strings.Contains(name, `\`) ||
		strings.HasPrefix(name, "/") || hasWindowsDrive(name) || filepath.IsAbs(name) {
		return "", NewEvidenceError("unsafe_evidence_path")
	}
	var parts []string
	for _, p := range strings.Split(name, "/") {
		if p == ".." {
			return "", NewEvidenceError("unsafe_evidence_path")
		}
		if p != "" && p != "." {
			parts = append(parts, p)
		}
	}
	resolvedRoot, err := resolveExistingBase(root)
	if len(parts) == 0 || err != nil {
		return "", NewEvidenceError("unsafe_evidence_path")
	}
	cur := resolvedRoot
	for _, part := range parts {
		cur = filepath.Join(cur, part)
		if info, lErr := os.Lstat(cur); (lErr == nil && info.Mode()&os.ModeSymlink != 0) || (lErr != nil && !os.IsNotExist(lErr)) {
			return "", NewEvidenceError("unsafe_evidence_symlink")
		}
	}
	if resolvedTarget, err := resolveExistingBase(cur); err != nil || !fileio.IsWithinRoot(resolvedTarget, resolvedRoot) {
		return "", NewEvidenceError("unsafe_evidence_symlink")
	}
	return cur, nil
}

func AtomicBytes(path string, data []byte) error {
	return atomicBytesWithOptions(path, data, true, true)
}
func AtomicBytesWithOverwrite(path string, data []byte, overwrite bool) error {
	return atomicBytesWithOptions(path, data, overwrite, true)
}

func atomicBytesWithOptions(path string, data []byte, overwrite, syncDisk bool) error {
	fail := NewEvidenceError("atomic_write_failed")
	suffix, err := randomHex32()
	if (!overwrite && fileio.ExistsLstat(path)) || err != nil {
		return fail
	}
	dir := filepath.Dir(path)
	tmp := filepath.Join(dir, "."+suffix+".tmp")
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fail
	}
	_, wErr := f.Write(data)
	var sErr error
	if wErr == nil && syncDisk {
		sErr = f.Sync()
	}
	if cErr := f.Close(); firstErr(wErr, sErr, cErr) != nil || (!overwrite && fileio.ExistsLstat(path)) || os.Rename(tmp, path) != nil {
		_ = os.Remove(tmp)
		return fail
	}
	if syncDisk {
		_ = syncDir(dir)
	}
	return nil
}

func NewOutput(path string, inputs []string) error {
	if path == "" {
		return NewEvidenceError("unsafe_evidence_path")
	}
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return NewEvidenceError("unsafe_evidence_symlink")
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	resolvedOut, err := resolveExistingBase(path)
	if err != nil {
		return err
	}
	for _, input := range inputs {
		if resolvedIn, err := resolveExistingBase(input); input != "" && err == nil && fileio.IsWithinRoot(resolvedOut, resolvedIn) {
			return NewEvidenceError("report_output_inside_original_evidence")
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.Mkdir(path, 0o700)
}

func ReadJSON(path string) (any, error) {
	if !fileio.IsRegularNonSymlink(path) {
		return nil, NewEvidenceError("invalid_json_evidence")
	}
	raw, err := os.ReadFile(path)
	if err != nil || !utf8.Valid(raw) {
		return nil, NewEvidenceError("invalid_json_evidence")
	}
	val, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return nil, NewEvidenceError("invalid_json_evidence")
	}
	return val, nil
}

func ReadJSONObject(path string) (map[string]any, error) {
	val, err := ReadJSON(path)
	if err != nil {
		return nil, err
	}
	if obj, ok := asMap(val); ok {
		return obj, nil
	}
	return nil, NewEvidenceError("invalid_json_evidence")
}

func ReadJSONL(path string, allowTruncated bool) ([]map[string]any, bool, error) {
	return readJSONLPath(path, strings.HasSuffix(path, ".jsonl.gz"), allowTruncated)
}

func RelativeSource(path, out string) string {
	if rel, err := filepath.Rel(out, path); err == nil {
		return filepath.ToSlash(rel)
	}
	if resolved, err := resolveExistingBase(path); err == nil {
		return resolved
	}
	return path
}

func ResolveSource(path string, remaps [][2]string) (string, error) {
	resolved, err := resolveExistingBase(path)
	if path == "" || strings.ContainsRune(path, '\x00') || err != nil {
		return "", NewEvidenceError("invalid_source_locator")
	}
	var matched [][2]string
	for _, pair := range remaps {
		if oldRoot, err := resolveExistingBase(pair[0]); err == nil && fileio.IsWithinRoot(resolved, oldRoot) {
			newRoot, nErr := resolveExistingBase(pair[1])
			if nErr != nil {
				newRoot = filepath.Clean(pair[1])
			}
			matched = append(matched, [2]string{oldRoot, newRoot})
		}
	}
	if len(matched) > 1 {
		return "", NewEvidenceError("ambiguous_source_root")
	}
	if len(matched) == 1 {
		rel, err := filepath.Rel(matched[0][0], resolved)
		if err != nil {
			return "", NewEvidenceError("invalid_source_locator")
		}
		return filepath.Clean(filepath.Join(matched[0][1], rel)), nil
	}
	return resolved, nil
}

func ResolveSourceFrom(root, value string, remaps [][2]string) (string, error) {
	if value == "" || strings.ContainsRune(value, '\x00') {
		return "", NewEvidenceError("invalid_source_locator")
	}
	if !filepath.IsAbs(value) && !hasWindowsDrive(value) {
		value = filepath.Join(root, value)
	}
	return ResolveSource(value, remaps)
}

// --- Host Lock / Dirty State ---

func HostStatePath() (string, error) { return hostlock.ResolveDefaultStatePath() }

type DirtyProcess struct {
	PID        int64 `json:"pid"`
	StartTicks int64 `json:"start_ticks"`
}
type DirtyState struct {
	DirtyToken, RunID, Kind      string
	ServerPID, ProcessStartTicks int64
	LocalProcesses               []DirtyProcess
}

func ReadDirtyRunID(path string) (string, error) {
	st, err := ReadDirtyState(path)
	if err != nil || st == nil || st.Kind != "run" {
		return "", err
	}
	return st.RunID, nil
}

func ReadDirtyState(path string) (*DirtyState, error) {
	raw, err := hostlock.ReadStateBytes(path)
	if err != nil || raw == nil {
		return nil, err
	}
	obj, err := hostlock.DecodeRawState(raw)
	if err != nil {
		return nil, err
	}
	ver, vOk := asInt64(obj["schema_version"])
	dirty, dOk := obj["dirty"].(bool)
	if !vOk || ver < 1 || ver > hostlock.SchemaVersion || !dOk {
		return nil, errors.New("invalid host marker")
	}
	if !dirty {
		return nil, nil
	}
	runID, kind := strAt(obj, "run_id"), strAt(obj, "kind")
	if runID == "" || kind == "" {
		return nil, errors.New("invalid host marker")
	}
	pid, _ := asInt64(obj["server_pid"])
	ticks, _ := asInt64(obj["process_start_ticks"])
	out := &DirtyState{strAt(obj, "dirty_token"), runID, kind, pid, ticks, nil}
	if obj["local_service"] != nil {
		svc := mapAt(mapAt(obj, "local_service"), "service")
		mp, pOk := asPosInt(svc["pid"])
		mt, tOk := asPosInt(svc["start_ticks"])
		workers, wOk := asSlice(svc["workers"])
		if !pOk || !tOk || !wOk {
			return nil, errors.New("invalid local service marker")
		}
		out.LocalProcesses = append(make([]DirtyProcess, 0, 1+len(workers)), DirtyProcess{mp, mt})
		for _, item := range workers {
			w, ok := asMap(item)
			wp, wpOk := asPosInt(w["pid"])
			wt, wtOk := asPosInt(w["start_ticks"])
			if !ok || !wpOk || !wtOk {
				return nil, errors.New("invalid local worker marker")
			}
			out.LocalProcesses = append(out.LocalProcesses, DirtyProcess{wp, wt})
		}
	}
	return out, nil
}

func RunStatus(sealed bool, completeness, stopReason string, dirty bool) string {
	switch {
	case dirty:
		return "dirty"
	case stopReason == "user_cancelled":
		return "cancelled"
	case !sealed || completeness != "complete":
		return "partial"
	default:
		return "complete"
	}
}

// --- Run/Batch Index & Context Speed ---

type SealState string

const (
	Sealed  SealState = "sealed"
	Partial SealState = "partial"
)

type Run struct {
	ID, Path, BatchPath string
	State               SealState
	Inputs, Manifest    json.RawMessage
}
type Batch struct {
	Path     string
	Metadata json.RawMessage
	Runs     []Run
}
type ResultIndex struct {
	Runs    []Run
	Batches []Batch
	Skipped int
	Error   error
}

type inputsDocHeader struct {
	SchemaVersion int                                          `json:"schema_version"`
	Layout        int                                          `json:"evidence_layout_version"`
	RunID         string                                       `json:"run_id"`
	Documents     map[string]struct{ Payload json.RawMessage } `json:"documents"`
}
type planDocHeader struct {
	Version    int    `json:"schema_version"`
	Hash       string `json:"plan_sha256"`
	Experiment struct {
		Profile   *string           `json:"profile"`
		Workloads []json.RawMessage `json:"workloads"`
	} `json:"experiment"`
	Trials []json.RawMessage `json:"trials"`
}

func (p planDocHeader) isSpeed() bool {
	return p.Experiment.Profile != nil && *p.Experiment.Profile == "context-speed.v1"
}

func Index(root string) ResultIndex {
	var index ResultIndex
	recErr := func(err error) {
		index.Skipped++
		if err != nil && !os.IsNotExist(err) && index.Error == nil {
			index.Error = err
		}
	}
	var walk func(string, string)
	walk = func(dir, batch string) {
		if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
			recErr(err)
			return
		}
		if fileio.ExistsLstat(filepath.Join(dir, "inputs.json")) {
			if run, err := ReadRun(dir, batch); err != nil {
				index.Skipped++
			} else {
				index.Runs = append(index.Runs, run)
			}
			return
		}
		if fileio.ExistsLstat(filepath.Join(dir, "batch.json")) {
			if raw, err := ReadRegularJSONObject(filepath.Join(dir, "batch.json")); err != nil {
				index.Skipped++
			} else {
				start := len(index.Runs)
				walk(filepath.Join(dir, "runs"), dir)
				index.Batches = append(index.Batches, Batch{dir, raw, append([]Run(nil), index.Runs[start:]...)})
			}
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			recErr(err)
			return
		}
		children := 0
		for _, e := range entries {
			if e.IsDir() {
				children++
				walk(filepath.Join(dir, e.Name()), batch)
			} else if e.Type()&os.ModeSymlink != 0 {
				index.Skipped++
			}
		}
		if children == 0 {
			index.Skipped++
		}
	}
	walk(root, "")
	return index
}

func ReadRegularJSONObject(path string) (json.RawMessage, error) {
	if !fileio.IsRegularNonSymlink(path) {
		return nil, fmt.Errorf("not a regular file: %s", path)
	}
	raw, err := os.ReadFile(path)
	var obj map[string]json.RawMessage
	if err != nil || json.Unmarshal(raw, &obj) != nil || obj == nil {
		return nil, firstErr(err, fmt.Errorf("not an object: %s", path))
	}
	return raw, nil
}

func ReadRun(dir, batch string) (Run, error) {
	run := Run{Path: dir, BatchPath: batch, State: Partial}
	raw, err := ReadRegularJSONObject(filepath.Join(dir, "inputs.json"))
	var in inputsDocHeader
	if err != nil || json.Unmarshal(raw, &in) != nil || in.SchemaVersion != 3 || in.Layout != 2 || in.RunID == "" || len(in.Documents["run"].Payload) == 0 {
		return run, firstErr(err, fmt.Errorf("invalid layout2 inputs"))
	}
	run.ID, run.Inputs = in.RunID, raw
	if !fileio.ExistsLstat(filepath.Join(dir, "manifest.json")) {
		return run, nil
	}
	raw, err = ReadRegularJSONObject(filepath.Join(dir, "manifest.json"))
	var man struct {
		SchemaVersion int    `json:"schema_version"`
		Layout        int    `json:"evidence_layout_version"`
		RunID         string `json:"run_id"`
		Sealed        *bool  `json:"sealed"`
	}
	if err != nil || json.Unmarshal(raw, &man) != nil || man.SchemaVersion != 3 || man.Layout != 2 || man.RunID != run.ID || man.Sealed == nil {
		return run, firstErr(err, fmt.Errorf("invalid manifest identity or seal"))
	}
	run.Manifest = raw
	if *man.Sealed {
		run.State = Sealed
	}
	return run, nil
}

func readContainedPlan(batchDir, boundRoot string) (planDocHeader, bool) {
	planPath := filepath.Join(batchDir, "frozen-plan", "plan.json")
	resolved, e1 := filepath.EvalSymlinks(planPath)
	raw, e2 := ReadRegularJSONObject(planPath)
	var p planDocHeader
	return p, firstErr(e1, e2) == nil && fileio.IsWithinRoot(resolved, boundRoot) && json.Unmarshal(raw, &p) == nil
}

func ContextSpeedBatchPaths(root string) ([]string, error) {
	paths := []string{}
	resolvedRoot, err := filepath.EvalSymlinks(filepath.Clean(root))
	if err != nil {
		return paths, map[bool]error{false: err}[os.IsNotExist(err)]
	}
	resolvedRoot = filepath.Clean(resolvedRoot)
	err = filepath.WalkDir(resolvedRoot, func(path string, d fs.DirEntry, err error) error {
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil || !d.IsDir() {
			return err
		}
		if path != resolvedRoot {
			if slices.ContainsFunc([]string{"inputs.json", "run.json", "events.jsonl", "events.jsonl.gz"}, func(m string) bool { return fileio.ExistsLstat(filepath.Join(path, m)) }) {
				return filepath.SkipDir
			}
			if rel, rErr := filepath.Rel(resolvedRoot, path); rErr == nil && strings.Count(rel, string(filepath.Separator)) >= 2 && !fileio.ExistsLstat(filepath.Join(path, "batch.json")) {
				return filepath.SkipDir
			}
		}
		if !fileio.ExistsLstat(filepath.Join(path, "batch.json")) {
			return nil
		}
		p, ok := readContainedPlan(path, resolvedRoot)
		if !ok || p.isSpeed() || p.Version != 3 || len(p.Hash) != 64 || p.Experiment.Profile != nil || len(p.Experiment.Workloads) == 0 || len(p.Trials) == 0 {
			paths = append(paths, path)
		}
		return filepath.SkipDir
	})
	return paths, err
}

func IsContextSpeedRun(raw []byte) bool {
	var in inputsDocHeader
	var p planDocHeader
	return json.Unmarshal(raw, &in) == nil && json.Unmarshal(in.Documents["plan"].Payload, &p) == nil && p.isSpeed()
}

func IsContextSpeedBatch(path string) bool {
	root, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	p, ok := readContainedPlan(path, root)
	return ok && p.isSpeed()
}

func ContextSpeedRuns(root, planHash string, trials []string) ([]Run, error) {
	index := Index(root)
	if index.Error != nil {
		return nil, index.Error
	}
	allowed, seen, selected := make(map[string]bool, len(trials)), map[string]bool{}, []Run{}
	for _, id := range trials {
		allowed[id] = true
	}
	for _, run := range index.Runs {
		var in inputsDocHeader
		var p planDocHeader
		var id struct {
			ID    string `json:"run_id"`
			Trial string `json:"trial_id"`
			Plan  string `json:"plan_sha256"`
		}
		if json.Unmarshal(run.Inputs, &in) != nil || json.Unmarshal(in.Documents["run"].Payload, &id) != nil ||
			json.Unmarshal(in.Documents["plan"].Payload, &p) != nil || !p.isSpeed() ||
			id.ID != run.ID || id.Plan != planHash || !allowed[id.Trial] || seen[id.Trial] {
			return nil, errors.New("context_speed_run_ownership_mismatch")
		}
		seen[id.Trial], selected = true, append(selected, run)
	}
	return selected, nil
}
