package matrix

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"time"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

type matrixState struct {
	StartedAt      string
	Trials         map[string]map[string]any
	Smoke          map[string]map[string]any
	CaseQualities  map[string]map[string]string
	LedgerRecorded map[string]bool
}

func nowISO(nowFn func() time.Time) string {
	if nowFn == nil {
		nowFn = time.Now
	}
	return nowFn().UTC().Format(time.RFC3339)
}

func logMatrix(w io.Writer, msg string) {
	if w == nil {
		w = os.Stderr
	}
	_, _ = fmt.Fprintf(w, "[matrix] %s\n", msg)
}

func writePrettyJSON(path string, value any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(value); err != nil {
		return err
	}
	return evidence.AtomicBytes(path, buf.Bytes())
}

func nullableNonEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func saveMatrixState(outDir string, st *matrixState) error {
	doc := map[string]any{
		"started_at": st.StartedAt,
		"trials":     st.Trials,
		"smoke":      st.Smoke,
	}
	if len(st.CaseQualities) > 0 {
		doc["case_qualities"] = st.CaseQualities
	}
	if len(st.LedgerRecorded) > 0 {
		doc["ledger_recorded"] = st.LedgerRecorded
	}
	return writePrettyJSON(filepath.Join(outDir, "state.json"), doc)
}

func openOutput(
	ctx context.Context,
	plan map[string]any,
	outDir string,
	deps MatrixDeps,
) (*matrixState, *matrixStateStore, string, error) {
	effective := make(map[string]any, len(plan)+1)
	for k, v := range plan {
		effective[k] = v
	}
	effective["reasoning_mode"] = effectiveReasoningMode(plan)
	planSHA := computePlanSHA256(effective)
	matrixID := resolveMatrixID(plan, outDir)

	frozenPath := filepath.Join(outDir, "matrix-plan.json")
	if info, err := os.Stat(frozenPath); err == nil && info.Mode().IsRegular() {
		rawFrozen, err := os.ReadFile(frozenPath)
		if err != nil {
			return nil, nil, "", err
		}
		parsedFrozen, err := canonicaljson.ParseStrict(rawFrozen)
		if err != nil {
			return nil, nil, "", &MatrixBlockedError{Reason: "matrix_plan_mismatch"}
		}
		a, err1 := canonicaljson.Marshal(normalizePlanNumbers(parsedFrozen), canonicaljson.Options{})
		b, err2 := canonicaljson.Marshal(normalizePlanNumbers(effective), canonicaljson.Options{})
		if err1 != nil || err2 != nil || !bytes.Equal(a, b) {
			return nil, nil, "", &MatrixBlockedError{Reason: "matrix_plan_mismatch"}
		}
		st, ms, err := loadExistingMatrixStateFromDiskOrDB(ctx, outDir, matrixID, planSHA, deps.Store)
		if err != nil {
			return nil, nil, "", err
		}
		return st, ms, planSHA, nil
	}

	if entries, err := os.ReadDir(outDir); err == nil {
		for _, entry := range entries {
			if !privateEntries[entry.Name()] {
				return nil, nil, "", &MatrixBlockedError{Reason: "output_not_empty"}
			}
		}
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, nil, "", err
	}
	if err := writePrettyJSON(frozenPath, effective); err != nil {
		return nil, nil, "", err
	}
	st := &matrixState{
		StartedAt:      nowISO(deps.Now),
		Trials:         map[string]map[string]any{},
		Smoke:          map[string]map[string]any{},
		CaseQualities:  map[string]map[string]string{},
		LedgerRecorded: map[string]bool{},
	}
	ms, err := openMatrixStateStore(outDir, matrixID, planSHA, deps.Store)
	if err != nil {
		return nil, nil, "", err
	}
	return st, ms, planSHA, nil
}

func normalizeContextSpeedTrialFields(m map[string]any) {
	if !isContextSpeedSuite(asString(m["suite"])) {
		return
	}
	for _, ck := range []string{
		"prefill_tokens_per_second", "prefill_time_seconds",
		"prompt_tokens", "valid_samples",
	} {
		if _, exists := m[ck]; !exists {
			m[ck] = nil
		}
	}
}

func loadMatrixState(path string) (*matrixState, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	parsed, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return nil, err
	}
	doc, ok := parsed.(map[string]any)
	if !ok {
		return nil, errors.New("invalid state.json")
	}
	st := &matrixState{
		StartedAt:      asString(doc["started_at"]),
		Trials:         map[string]map[string]any{},
		Smoke:          map[string]map[string]any{},
		CaseQualities:  map[string]map[string]string{},
		LedgerRecorded: map[string]bool{},
	}
	for k, v := range asMap(doc["trials"]) {
		if m := asMap(v); m != nil {
			normalizeContextSpeedTrialFields(m)
			st.Trials[k] = m
		}
	}
	for k, v := range asMap(doc["smoke"]) {
		if m := asMap(v); m != nil {
			st.Smoke[k] = m
		}
	}
	for tid, rawMap := range asMap(doc["case_qualities"]) {
		if cm := asMap(rawMap); len(cm) > 0 {
			qual := make(map[string]string, len(cm))
			for cid, qv := range cm {
				if qs := asString(qv); qs != "" {
					qual[cid] = qs
				}
			}
			if len(qual) > 0 {
				st.CaseQualities[tid] = qual
			}
		}
	}
	for tid, rawVal := range asMap(doc["ledger_recorded"]) {
		if asBool(rawVal) {
			st.LedgerRecorded[tid] = true
		}
	}
	return st, nil
}

func buildTrialParams(plan map[string]any, trial Trial, suite string) map[string]any {
	reasoning := effectiveReasoningMode(plan)
	params := map[string]any{
		"model_path":     trial.Model.Path,
		"model_name":     trial.Model.Name,
		"engine_path":    trial.Engine.Path,
		"engine_name":    trial.Engine.Name,
		"bundles":        []string{suite},
		"context_size":   trial.ContextSize,
		"reasoning_mode": reasoning,
	}
	if trial.Engine.Family != "" {
		params["engine_family"] = trial.Engine.Family
	}
	if trial.GPULayers != nil {
		params["gpu_layers"] = *trial.GPULayers
	}
	if len(trial.ExtraArgs) > 0 {
		extra := make([]string, len(trial.ExtraArgs))
		copy(extra, trial.ExtraArgs)
		params["extra_args"] = extra
	}
	return params
}

func nextAttemptDir(root string) (string, error) {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", err
	}
	highest := 0
	for _, entry := range entries {
		name := entry.Name()
		if len(name) > len("attempt-") && name[:len("attempt-")] == "attempt-" {
			suffix := name[len("attempt-"):]
			n := 0
			valid := true
			for i := 0; i < len(suffix); i++ {
				if suffix[i] < '0' || suffix[i] > '9' {
					valid = false
					break
				}
				n = n*10 + int(suffix[i]-'0')
			}
			if valid && n > highest {
				highest = n
			}
		}
	}
	return filepath.Join(root, fmt.Sprintf("attempt-%d", highest+1)), nil
}

func normalizePlanNumbers(v any) any {
	switch val := v.(type) {
	case map[string]any:
		if val == nil {
			return nil
		}
		out := make(map[string]any, len(val))
		for k, item := range val {
			out[k] = normalizePlanNumbers(item)
		}
		return out
	case []any:
		if val == nil {
			return nil
		}
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = normalizePlanNumbers(item)
		}
		return out
	case float64:
		return normalizePlanFloat(val)
	default:
		return v
	}
}

func normalizePlanFloat(f float64) any {
	if math.IsNaN(f) || math.IsInf(f, 0) || math.Trunc(f) != f {
		return f
	}
	if f == 0 {
		return int64(0)
	}
	if i, acc := new(big.Float).SetFloat64(f).Int(nil); acc == big.Exact {
		return i
	}
	return f
}

func evalSpeed(trial Trial, metrics map[string]any) (any, any) {
	for _, metric := range []string{"decode_tokens_per_second", "output_tokens_per_second"} {
		if val, ok := asFloat64(metrics[metric]); ok {
			if trial.MinSpeedTPS != nil {
				return metric, val < *trial.MinSpeedTPS
			}
			return metric, nil
		}
	}
	return nil, nil
}

func initialTrialRecord(plan map[string]any, trial Trial) map[string]any {
	extra := make([]string, len(trial.ExtraArgs))
	copy(extra, trial.ExtraArgs)
	suite := asString(plan["suite"])
	rec := map[string]any{
		"trial_id":                 trial.TrialID,
		"group":                    trial.Group,
		"engine":                   trial.Engine.Name,
		"model":                    trial.Model.Name,
		"context_size":             trial.ContextSize,
		"variant":                  trial.Variant,
		"extra_args":               extra,
		"suite":                    suite,
		"status":                   "pending",
		"reason":                   nil,
		"passed":                   nil,
		"total":                    nil,
		"decode_tokens_per_second": nil,
		"output_tokens_per_second": nil,
		"speed_metric":             nil,
		"below_speed_floor":        nil,
		"peak_rss_bytes":           nil,
		"run_path":                 nil,
	}
	if isContextSpeedSuite(suite) {
		rec["prefill_tokens_per_second"] = nil
		rec["prefill_time_seconds"] = nil
		rec["prompt_tokens"] = nil
		rec["valid_samples"] = nil
	}
	return rec
}
